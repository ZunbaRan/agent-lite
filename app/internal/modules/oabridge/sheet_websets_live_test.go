package oabridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"agentlite/internal/modelbroker"
	"agentlite/internal/modules/oabridge/docscore"
	"agentlite/internal/modules/oabridge/sheetscore"
)

type stubWebsetsBroker struct {
	calls atomic.Int32
	fn    func(ctx context.Context, req modelbroker.ChatRequest) (modelbroker.ChatResponse, error)
}

func (b *stubWebsetsBroker) Complete(ctx context.Context, _ modelbroker.Caller, req modelbroker.ChatRequest) (modelbroker.ChatResponse, error) {
	b.calls.Add(1)
	return b.fn(ctx, req)
}

func (b *stubWebsetsBroker) Stream(_ context.Context, _ modelbroker.Caller, _ modelbroker.ChatRequest, _ func(modelbroker.ChatEvent) error) error {
	return nil
}

func (b *stubWebsetsBroker) Capabilities(_ context.Context, _ modelbroker.Caller) modelbroker.Capabilities {
	return modelbroker.Capabilities{Available: true, Tiers: []modelbroker.TierInfo{{Tier: modelbroker.TierFast}}}
}

func (b *stubWebsetsBroker) Usage(moduleID string, dailyLimit int) modelbroker.UsageSnapshot {
	return modelbroker.UsageSnapshot{ModuleID: moduleID, DailyTokenLimit: dailyLimit}
}

func TestSheetsWebsetsLiveBrokerAndWebSearchWiring(t *testing.T) {
	root := t.TempDir()
	if err := sheetscore.Scaffold(root, "竞品调研"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}

	broker := &stubWebsetsBroker{
		fn: func(_ context.Context, req modelbroker.ChatRequest) (modelbroker.ChatResponse, error) {
			userText := req.Messages[0].Content
			if strings.Contains(userText, "Linear") && strings.Contains(userText, "https://linear.app/pricing") {
				return modelbroker.ChatResponse{
					Model: "deepseek-v4-flash",
					Text:  `{"value":"$8/席/月","status":"found","source":"https://linear.app/pricing","note":"官网定价页核实"}`,
				}, nil
			}
			return modelbroker.ChatResponse{
				Model: "deepseek-v4-flash",
				Text:  `{"value":"","status":"not_found","source":"","note":"官网未公开价格"}`,
			}, nil
		},
	}

	srv := NewServer(broker, t.TempDir(), nil)
	defer srv.Close()

	var qMu sync.Mutex
	var searchQueries []string
	srv.SetWebSearchFunc(func(_ context.Context, query string, _ int) (string, string, error) {
		qMu.Lock()
		searchQueries = append(searchQueries, query)
		qMu.Unlock()
		if strings.Contains(query, "Linear") {
			return "[1] Linear Pricing\nhttps://linear.app/pricing\nStandard plan starts at $8 per user/month.", "https://linear.app/pricing", nil
		}
		return "", "", nil
	})

	res, err := srv.Open(OpenRequest{Root: root, Type: TypeSheets, Title: "竞品调研"})
	if err != nil {
		t.Fatalf("open sheets: %v", err)
	}
	srv.mu.RLock()
	art := srv.byID[res.ID]
	srv.mu.RUnlock()
	if art == nil || art.Sheet == nil {
		t.Fatal("expected mounted Sheet host")
	}
	if _, err := art.Sheet.AgentUpdate(map[string]any{
		"edits": []any{
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Sheet1",
				"topLeft": "A1",
				"rows": [][]any{
					{"产品", "官网"},
					{"Linear", "linear.app"},
					{"UnknownStartupXYZ", "unknown.example"},
				},
			},
		},
	}); err != nil {
		t.Fatalf("seed sheet: %v", err)
	}

	fillRes, err := art.Sheet.FillAIColumn(context.Background(), sheetscore.AIColumnRequest{
		Sheet:     "Sheet1",
		ColLetter: "C",
		Header:    "月费定价",
		Prompt:    "查询基础付费版月费定价",
	})
	if err != nil {
		t.Fatalf("FillAIColumn: %v", err)
	}
	if broker.calls.Load() != 2 {
		t.Fatalf("expected 2 live broker calls, got %d", broker.calls.Load())
	}
	qMu.Lock()
	numQueries := len(searchQueries)
	qMu.Unlock()
	if numQueries != 2 {
		t.Fatalf("expected 2 live web search calls, got %d", numQueries)
	}
	if len(fillRes.Rows) != 2 {
		t.Fatalf("expected 2 rows filled, got %d", len(fillRes.Rows))
	}
	r0, r1 := fillRes.Rows[0], fillRes.Rows[1]
	if r0.Status != sheetscore.AICellFound || r0.Value != "$8/席/月" || r0.Source != "https://linear.app/pricing" {
		t.Fatalf("unexpected verified row 0: %+v", r0)
	}
	if r1.Status != sheetscore.AICellNotFound || r1.Value != "" {
		t.Fatalf("expected not_found with empty value for row 1, got %+v", r1)
	}

	// When broker is nil, live evaluator MUST return a clean error ("未配置可用模型")
	// instead of fabricating fake "found" values.
	srvNoModel := NewServer(nil, t.TempDir(), nil)
	defer srvNoModel.Close()
	res2, err := srvNoModel.Open(OpenRequest{Root: root, Type: TypeSheets, Title: "无模型测试"})
	if err != nil {
		t.Fatalf("open offline sheets: %v", err)
	}
	srvNoModel.mu.RLock()
	art2 := srvNoModel.byID[res2.ID]
	srvNoModel.mu.RUnlock()
	prev, err := art2.Sheet.PreviewAIColumn(context.Background(), sheetscore.AIColumnRequest{
		Sheet:     "Sheet1",
		ColLetter: "D",
		Header:    "备注",
		Prompt:    "总结定位",
	})
	if err != nil || len(prev.Rows) == 0 {
		t.Fatalf("unexpected preview error: prev=%+v err=%v", prev, err)
	}
	for _, r := range prev.Rows {
		if r.Status != sheetscore.AICellFailed || r.Value != "" || !strings.Contains(r.Note, "未配置可用模型") {
			t.Fatalf("expected failed status with unconfigured-model error when broker==nil, got %+v", r)
		}
	}

	// Tests that explicitly opt in to DefaultAICellEvaluator still work cleanly.
	art2.Sheet.SetAICellEvaluator(sheetscore.DefaultAICellEvaluator)
	prevOptIn, err := art2.Sheet.PreviewAIColumn(context.Background(), sheetscore.AIColumnRequest{
		Sheet:     "Sheet1",
		ColLetter: "D",
		Header:    "备注",
		Prompt:    "总结定位",
	})
	if err != nil || len(prevOptIn.Rows) == 0 || !strings.HasPrefix(prevOptIn.Rows[0].Source, "offline:") {
		t.Fatalf("expected explicit DefaultAICellEvaluator opt-in to work, got prev=%+v err=%v", prevOptIn, err)
	}
}

func TestSheetsWebsetsOwnerOnlyAccess(t *testing.T) {
	root := t.TempDir()
	if err := sheetscore.Scaffold(root, "配额保护表"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	broker := &stubWebsetsBroker{
		fn: func(_ context.Context, _ modelbroker.ChatRequest) (modelbroker.ChatResponse, error) {
			return modelbroker.ChatResponse{
				Model: "test-model",
				Text:  `{"value":"$10/mo","status":"found","source":"https://example.com/pricing","note":"ok"}`,
			}, nil
		},
	}
	srv := NewServer(broker, t.TempDir(), nil)
	defer srv.Close()

	openRes, err := srv.Open(OpenRequest{Root: root, Type: TypeSheets, Title: "配额保护表"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	srv.mu.RLock()
	art := srv.byID[openRes.ID]
	srv.mu.RUnlock()
	if _, err := art.Sheet.AgentUpdate(map[string]any{
		"edits": []any{
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Sheet1",
				"topLeft": "A1",
				"rows": [][]any{
					{"公司", "官网"},
					{"Linear", "linear.app"},
				},
			},
		},
	}); err != nil {
		t.Fatalf("seed sheet: %v", err)
	}

	// Enable LAN share with RoleEditor (co-editing enabled) and join as a LAN guest.
	shareInfo, err := srv.SetLANShare(root, true, RoleEditor, false)
	if err != nil {
		t.Fatalf("SetLANShare: %v", err)
	}
	lanHandler := srv.LANHandler(9788)
	joinReq := httptest.NewRequest(http.MethodPost, "http://192.168.1.20:9788/s/"+shareInfo.Token, strings.NewReader("name="+url.QueryEscape("协作同事")))
	joinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	joinRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(joinRec, joinReq)
	if joinRec.Code != http.StatusSeeOther {
		t.Fatalf("LAN join status = %d, want 303", joinRec.Code)
	}
	cookies := joinRec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected guest cookie after LAN join")
	}

	lanBase := "http://192.168.1.20:9788/sheets/" + openRes.Token + "/"
	guestBodies := map[string]string{
		"_api/sheet/ai-column/preview": `{"sheet":"Sheet1","colLetter":"C","header":"定价","prompt":"查价格"}`,
		"_api/sheet/ai-column/fill":    `{"sheet":"Sheet1","colLetter":"C","header":"定价","prompt":"查价格"}`,
		"_api/sheet/ai-column/retry":   `{"sheet":"Sheet1","cellRef":"C2","prompt":"查价格"}`,
		"api/ai-column/preview":        `{"sheet":"Sheet1","colLetter":"C","header":"定价","prompt":"查价格"}`,
		"api/ai-column/fill":           `{"sheet":"Sheet1","colLetter":"C","header":"定价","prompt":"查价格"}`,
		"api/ai-column/retry":          `{"sheet":"Sheet1","cellRef":"C2","prompt":"查价格"}`,
	}
	for route, payload := range guestBodies {
		req := httptest.NewRequest(http.MethodPost, lanBase+route, strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		lanHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("LAN RoleEditor on %s got status %d (body=%s), want 403 Forbidden", route, rec.Code, rec.Body.String())
		}
	}
	if broker.calls.Load() != 0 {
		t.Fatalf("LAN RoleEditor must NEVER invoke owner broker, got %d calls", broker.calls.Load())
	}

	// Owner on loopback succeeds across BOTH route families.
	lbHandler := srv.LoopbackHandler(8788)
	ownerBase := "http://127.0.0.1:8788/sheets/" + openRes.Token + "/"
	ownerChecks := []struct {
		route   string
		payload string
	}{
		{"api/ai-column/preview", `{"sheet":"Sheet1","colLetter":"C","header":"定价","prompt":"查价格"}`},
		{"_api/sheet/ai-column/fill", `{"sheet":"Sheet1","colLetter":"C","header":"定价","prompt":"查价格"}`},
		{"api/ai-column/retry", `{"sheet":"Sheet1","cellRef":"C2"}`},
	}
	for _, tc := range ownerChecks {
		req := httptest.NewRequest(http.MethodPost, ownerBase+tc.route, strings.NewReader(tc.payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		lbHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("RoleOwner on %s got status %d (body=%s), want 200 OK", tc.route, rec.Code, rec.Body.String())
		}
	}
	if broker.calls.Load() != 3 {
		t.Fatalf("expected 3 owner broker calls (preview + fill + retry), got %d", broker.calls.Load())
	}
}

func TestSheetsWebsetsStrictJSONValidation(t *testing.T) {
	badOutputs := []struct {
		name string
		text string
	}{
		{"truncated_json", `{"value":"$8/mo","status":`},
		{"plain_prose", `Linear Standard plan costs $8 per user per month.`},
		{"missing_status", `{"value":"$8/mo","source":"https://linear.app"}`},
		{"unrecognized_status", `{"value":"$8/mo","status":"maybe"}`},
		{"found_empty_value", `{"value":"","status":"found","source":"https://linear.app"}`},
		{"trailing_garbage", `{"value":"$8/mo","status":"found"} trailing explanation`},
		{"json_array", `[{"value":"$8/mo","status":"found"}]`},
	}

	for _, tc := range badOutputs {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := sheetscore.Scaffold(root, "严格JSON校验"); err != nil {
				t.Fatal(err)
			}
			broker := &stubWebsetsBroker{
				fn: func(_ context.Context, _ modelbroker.ChatRequest) (modelbroker.ChatResponse, error) {
					return modelbroker.ChatResponse{Model: "stub", Text: tc.text}, nil
				},
			}
			srv := NewServer(broker, t.TempDir(), nil)
			defer srv.Close()
			srv.SetWebSearchFunc(func(_ context.Context, _ string, _ int) (string, string, error) {
				return "snippet text", "https://should-not-be-substituted.example/pricing", nil
			})
			res, err := srv.Open(OpenRequest{Root: root, Type: TypeSheets})
			if err != nil {
				t.Fatal(err)
			}
			srv.mu.RLock()
			art := srv.byID[res.ID]
			srv.mu.RUnlock()
			_, _ = art.Sheet.AgentUpdate(map[string]any{
				"edits": []any{map[string]any{"kind": "writeCells", "sheet": "Sheet1", "topLeft": "A1", "rows": [][]any{{"公司"}, {"Linear"}}}},
			})
			fill, err := art.Sheet.FillAIColumn(context.Background(), sheetscore.AIColumnRequest{
				Sheet: "Sheet1", ColLetter: "B", Header: "定价", Prompt: "查询定价",
			})
			if err != nil {
				t.Fatalf("FillAIColumn err: %v", err)
			}
			if fill.FailedCount != 1 || fill.FilledCount != 0 || len(fill.Rows) != 1 {
				t.Fatalf("case %s expected FailedCount=1 FilledCount=0, got %+v", tc.name, fill)
			}
			r := fill.Rows[0]
			if r.Status != sheetscore.AICellFailed || r.Value != "" || strings.Contains(r.Source, "should-not-be-substituted") {
				t.Fatalf("case %s must fail without substituting URL or marking found, got %+v", tc.name, r)
			}
		})
	}

	// Valid fenced JSON object with explicit "found" and non-empty value still succeeds.
	root := t.TempDir()
	_ = sheetscore.Scaffold(root, "FencedJSON")
	broker := &stubWebsetsBroker{
		fn: func(_ context.Context, _ modelbroker.ChatRequest) (modelbroker.ChatResponse, error) {
			return modelbroker.ChatResponse{
				Model: "stub",
				Text:  "```json\n{\"value\":\"$12/mo\",\"status\":\"found\",\"source\":\"https://linear.app/pricing\",\"note\":\"verified\"}\n```",
			}, nil
		},
	}
	srv := NewServer(broker, t.TempDir(), nil)
	defer srv.Close()
	res, err := srv.Open(OpenRequest{Root: root, Type: TypeSheets})
	if err != nil {
		t.Fatal(err)
	}
	srv.mu.RLock()
	art := srv.byID[res.ID]
	srv.mu.RUnlock()
	_, _ = art.Sheet.AgentUpdate(map[string]any{
		"edits": []any{map[string]any{"kind": "writeCells", "sheet": "Sheet1", "topLeft": "A1", "rows": [][]any{{"公司"}, {"Linear"}}}},
	})
	fill, err := art.Sheet.FillAIColumn(context.Background(), sheetscore.AIColumnRequest{
		Sheet: "Sheet1", ColLetter: "B", Header: "定价", Prompt: "查询定价",
	})
	if err != nil || fill.FilledCount != 1 || fill.Rows[0].Value != "$12/mo" {
		t.Fatalf("expected fenced valid JSON to succeed, got fill=%+v err=%v", fill, err)
	}
}

func TestAgentDocWriteRespectsLockedParagraphs(t *testing.T) {
	root := t.TempDir()
	if err := docscore.Scaffold(root, "合同定稿"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	srv := NewServer(nil, t.TempDir(), nil)
	defer srv.Close()

	if _, err := srv.Open(OpenRequest{Root: root, Type: TypeDocs, Title: "合同定稿"}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	initial := strings.Join([]string{
		"<!-- al:lock -->",
		"## 违约责任",
		"违约金按日万分之二计算，法务终审定稿不可改写。",
		"",
		"## 项目排期",
		"初版排期：Q2 上线。",
		"",
	}, "\n")
	if _, err := srv.AgentDocWrite(root, "main", "正文", initial); err != nil {
		t.Fatalf("initial AgentDocWrite: %v", err)
	}

	// AI whole-tab rewrite tries to overwrite locked section while updating unlocked section.
	rewritten := strings.Join([]string{
		"## 违约责任",
		"AI 擅自把违约金改成千分之五。",
		"",
		"## 项目排期",
		"更新排期：Q3 分两阶段上线。",
		"",
	}, "\n")
	rawRes, err := srv.AgentDocWrite(root, "main", "正文", rewritten)
	if err != nil {
		t.Fatalf("AgentDocWrite safe rewrite: %v", err)
	}
	writeRes, ok := rawRes.(AgentDocWriteResult)
	if !ok {
		t.Fatalf("expected AgentDocWriteResult, got %T", rawRes)
	}
	if writeRes.SkippedLocked != 1 || len(writeRes.SkippedBlocks) != 1 || writeRes.SkippedBlocks[0] != "违约责任" {
		t.Fatalf("unexpected skipped lock metadata: %+v", writeRes)
	}
	// Ensure JSON representation exposes skippedLocked and skippedBlocks for tool consumers.
	encoded, _ := json.Marshal(writeRes)
	if !bytes.Contains(encoded, []byte(`"skippedLocked":1`)) || !bytes.Contains(encoded, []byte(`"违约责任"`)) {
		t.Fatalf("JSON output missing skippedLocked metadata: %s", string(encoded))
	}
	md := writeRes.Tabs[0].Markdown
	if !strings.Contains(md, "违约金按日万分之二计算，法务终审定稿不可改写。") {
		t.Fatalf("locked section was overwritten by AgentDocWrite:\n%s", md)
	}
	if strings.Contains(md, "千分之五") {
		t.Fatalf("AI tampering leaked into locked section:\n%s", md)
	}
	if !strings.Contains(md, "更新排期：Q3 分两阶段上线。") {
		t.Fatalf("unlocked section was not updated:\n%s", md)
	}
}

