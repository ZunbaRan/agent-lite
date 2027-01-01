package oabridge

import (
	"context"
	"strings"
	"testing"

	"agentlite/internal/modelbroker"
	"agentlite/internal/modules/oabridge/sheetscore"
)

type stubWebsetsBroker struct {
	calls int
	fn    func(ctx context.Context, req modelbroker.ChatRequest) (modelbroker.ChatResponse, error)
}

func (b *stubWebsetsBroker) Complete(ctx context.Context, _ modelbroker.Caller, req modelbroker.ChatRequest) (modelbroker.ChatResponse, error) {
	b.calls++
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

	var searchQueries []string
	srv.SetWebSearchFunc(func(_ context.Context, query string, _ int) (string, string, error) {
		searchQueries = append(searchQueries, query)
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
	if broker.calls != 2 {
		t.Fatalf("expected 2 live broker calls, got %d", broker.calls)
	}
	if len(searchQueries) != 2 {
		t.Fatalf("expected 2 live web search calls, got %d", len(searchQueries))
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

	// Verify graceful fallback when broker is nil.
	srvOffline := NewServer(nil, t.TempDir(), nil)
	defer srvOffline.Close()
	res2, err := srvOffline.Open(OpenRequest{Root: root, Type: TypeSheets, Title: "离线测试"})
	if err != nil {
		t.Fatalf("open offline sheets: %v", err)
	}
	srvOffline.mu.RLock()
	art2 := srvOffline.byID[res2.ID]
	srvOffline.mu.RUnlock()
	prev, err := art2.Sheet.PreviewAIColumn(context.Background(), sheetscore.AIColumnRequest{
		Sheet:     "Sheet1",
		ColLetter: "D",
		Header:    "备注",
		Prompt:    "总结定位",
	})
	if err != nil || len(prev.Rows) == 0 || !strings.HasPrefix(prev.Rows[0].Source, "offline:") {
		t.Fatalf("expected offline fallback when broker==nil, got prev=%+v err=%v", prev, err)
	}
}
