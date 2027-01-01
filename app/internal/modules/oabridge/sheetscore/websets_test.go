package sheetscore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func setupWebsetsTestHost(t *testing.T) (*Host, string) {
	t.Helper()
	dir := t.TempDir()
	if err := Scaffold(dir, "竞品调研表"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	h, err := NewHost(dir)
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	t.Cleanup(h.Close)

	_, err = h.AgentUpdate(map[string]any{
		"edits": []any{
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Sheet1",
				"topLeft": "A1",
				"rows": [][]any{
					{"公司", "赛道"},
					{"Linear", "项目管理"},
					{"Notion", "协同文档"},
					{"UnknownCo", "待定"},
					{"Stripe", "支付基础设施"},
					{"Figma", "协同设计"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("seed rows: %v", err)
	}
	return h, dir
}

func TestWebsetsPreviewDoesNotMutateSheet(t *testing.T) {
	h, dir := setupWebsetsTestHost(t)
	revBefore := h.Revision()

	// Offline deterministic fallback (no evaluator wired).
	body, _ := json.Marshal(AIColumnRequest{
		Sheet:  "Sheet1",
		Header: "定价模式",
		Prompt: "提取公开 SaaS 定价区间",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/ai-column/preview", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	handled, _, err := h.ServeAPI("/api/ai-column/preview", rec, req, Viewer{ID: "owner", CanEdit: true, IsOwner: true})
	if !handled || err != nil || rec.Code != http.StatusOK {
		t.Fatalf("preview HTTP failed: handled=%v err=%v code=%d body=%s", handled, err, rec.Code, rec.Body.String())
	}

	var resp AIColumnPreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if !resp.OK || resp.ColLetter != "C" || resp.TotalRows != 5 {
		t.Fatalf("unexpected preview meta: %+v", resp)
	}
	if len(resp.Rows) != 3 {
		t.Fatalf("expected 3 preview rows, got %d (%+v)", len(resp.Rows), resp.Rows)
	}
	if resp.Rows[0].Entity != "Linear" || resp.Rows[1].Entity != "Notion" || resp.Rows[2].Entity != "UnknownCo" {
		t.Fatalf("unexpected preview row order: %+v", resp.Rows)
	}
	if resp.Rows[0].Status != AICellFound || resp.Rows[0].Value == "" {
		t.Fatalf("expected deterministic offline result for row 1, got %+v", resp.Rows[0])
	}

	// Verify preview did NOT mutate workbook, revision, or persist websets.json.
	if h.Revision() != revBefore {
		t.Fatalf("preview mutated revision: before=%d after=%d", revBefore, h.Revision())
	}
	if _, statErr := os.Stat(filepath.Join(dir, filepath.FromSlash(WebsetsRelPath))); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("preview should not write sheet/websets.json, statErr=%v", statErr)
	}
	snap := h.StateSnapshot()
	sheets := snap["sheets"].([]map[string]any)
	cells := sheets[0]["cells"].(map[string]any)
	if _, exists := cells["C1"]; exists {
		t.Fatalf("preview must not write header C1")
	}
	if _, exists := cells["C2"]; exists {
		t.Fatalf("preview must not write cell C2")
	}
}

func TestWebsetsParallelFillManualLockSingleRetryAndSourcesExport(t *testing.T) {
	h, dir := setupWebsetsTestHost(t)

	var activeWorkers int32
	var maxConcurrent int32
	var retryCount int32

	h.SetAICellEvaluator(func(_ context.Context, in AICellEvalInput) (AICellEvalResult, error) {
		cur := atomic.AddInt32(&activeWorkers, 1)
		for {
			prev := atomic.LoadInt32(&maxConcurrent)
			if cur <= prev || atomic.CompareAndSwapInt32(&maxConcurrent, prev, cur) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		atomic.AddInt32(&activeWorkers, -1)

		switch in.Entity {
		case "Linear":
			return AICellEvalResult{Value: "$8/seat/mo", Status: AICellFound, Source: "https://linear.app/pricing", Note: "Standard plan"}, nil
		case "Notion":
			return AICellEvalResult{Value: "$10/seat/mo", Status: AICellFound, Source: "https://notion.so/pricing"}, nil
		case "UnknownCo":
			return AICellEvalResult{Value: "", Status: AICellNotFound, Source: "web:no-official-pricing", Note: "未公开报价"}, nil
		case "Stripe":
			if atomic.AddInt32(&retryCount, 1) == 1 {
				return AICellEvalResult{}, errors.New("upstream rate limit")
			}
			return AICellEvalResult{Value: "2.9% + 30¢", Status: AICellFound, Source: "https://stripe.com/pricing", Note: "Retried OK"}, nil
		case "Figma":
			return AICellEvalResult{Value: "$15/editor/mo", Status: AICellFound, Source: "https://figma.com/pricing"}, nil
		default:
			return AICellEvalResult{Status: AICellNotFound}, nil
		}
	})

	// 1. Parallel Fill via POST /api/ai-column/fill
	fillBody, _ := json.Marshal(AIColumnRequest{
		Sheet:     "Sheet1",
		ColLetter: "C",
		Header:    "公开定价",
		Prompt:    "查询各公司官方公开定价",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/ai-column/fill", bytes.NewReader(fillBody))
	rec := httptest.NewRecorder()
	handled, _, err := h.ServeAPI("/api/ai-column/fill", rec, req, Viewer{ID: "owner", CanEdit: true, IsOwner: true})
	if !handled || err != nil || rec.Code != http.StatusOK {
		t.Fatalf("fill HTTP failed: handled=%v err=%v code=%d body=%s", handled, err, rec.Code, rec.Body.String())
	}

	var fillResp AIColumnFillResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &fillResp); err != nil {
		t.Fatalf("decode fill: %v", err)
	}
	if !fillResp.OK || fillResp.FilledCount != 3 || fillResp.NotFoundCount != 1 || fillResp.FailedCount != 1 {
		t.Fatalf("unexpected fill counts: %+v", fillResp)
	}
	if gotMax := atomic.LoadInt32(&maxConcurrent); gotMax < 2 || gotMax > aiColumnMaxWorkers {
		t.Fatalf("expected bounded concurrency in [2..%d], got %d", aiColumnMaxWorkers, gotMax)
	}

	// Verify sidecar sheet/websets.json persisted cleanly and workbook.xlsx stays valid OOXML.
	if _, statErr := os.Stat(filepath.Join(dir, filepath.FromSlash(WebsetsRelPath))); statErr != nil {
		t.Fatalf("expected sheet/websets.json to exist: %v", statErr)
	}
	if findings := Check(dir); len(findings) != 0 {
		t.Fatalf("Check(dir) reported findings: %+v", findings)
	}

	// 2. Manual user edit on C2 ("Linear") automatically locks C2 against subsequent fill.
	ans := h.PageSend(map[string]any{
		"edits": []any{
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Sheet1",
				"topLeft": "C2",
				"rows":    [][]any{{"$12/seat (手工核定)"}},
			},
		},
	}, Viewer{ID: "owner", CanEdit: true, IsOwner: true})
	if ans["kind"] != "saved" {
		t.Fatalf("manual edit failed: %+v", ans)
	}
	ws := h.WebsetsSnapshot()
	if !ws.Cells["Sheet1!C2"].ManualLocked {
		t.Fatalf("expected manual edit on C2 to set ManualLocked=true, got %+v", ws.Cells["Sheet1!C2"])
	}

	// Re-running Fill must skip C2 and preserve the manual override!
	req2 := httptest.NewRequest(http.MethodPost, "/api/ai-column/fill", bytes.NewReader(fillBody))
	rec2 := httptest.NewRecorder()
	_, _, _ = h.ServeAPI("/api/ai-column/fill", rec2, req2, Viewer{ID: "owner", CanEdit: true, IsOwner: true})
	var fillResp2 AIColumnFillResponse
	_ = json.Unmarshal(rec2.Body.Bytes(), &fillResp2)
	if fillResp2.SkippedLocked != 1 {
		t.Fatalf("expected SkippedLocked=1 on re-fill, got %+v", fillResp2)
	}
	readRes, err := h.AgentRead(map[string]any{"kind": "readCells", "sheet": "Sheet1", "range": "C2:C2"}, nil)
	if err != nil {
		t.Fatalf("AgentRead C2: %v", err)
	}
	vals := readRes["values"].([][]any)
	if vals[0][0] != "$12/seat (手工核定)" {
		t.Fatalf("manual-locked C2 was overwritten: got %v", vals[0][0])
	}

	// 3. Reset C5 ("Stripe") to failed and verify POST /api/ai-column/retry ONLY evaluates rowIdx=4 (C5).
	// First put a spy evaluator that counts calls and fails if any row != 4 is touched.
	var retriedRows []int
	h.SetAICellEvaluator(func(_ context.Context, in AICellEvalInput) (AICellEvalResult, error) {
		retriedRows = append(retriedRows, in.RowIdx)
		return AICellEvalResult{Value: "2.9% + 30¢ (重试核实)", Status: AICellFound, Source: "https://stripe.com/pricing/v2"}, nil
	})
	rowIdx4 := 4
	retryBody, _ := json.Marshal(AIRetryCellRequest{
		Sheet:     "Sheet1",
		ColLetter: "C",
		RowIdx:    &rowIdx4,
	})
	retryReq := httptest.NewRequest(http.MethodPost, "/api/ai-column/retry", bytes.NewReader(retryBody))
	retryRec := httptest.NewRecorder()
	handled, _, err = h.ServeAPI("/api/ai-column/retry", retryRec, retryReq, Viewer{ID: "owner", CanEdit: true, IsOwner: true})
	if !handled || err != nil || retryRec.Code != http.StatusOK {
		t.Fatalf("retry HTTP failed: handled=%v err=%v code=%d body=%s", handled, err, retryRec.Code, retryRec.Body.String())
	}
	var retryResp AIRetryCellResponse
	if err := json.Unmarshal(retryRec.Body.Bytes(), &retryResp); err != nil {
		t.Fatalf("decode retry: %v", err)
	}
	if len(retriedRows) != 1 || retriedRows[0] != 4 {
		t.Fatalf("retry must evaluate ONLY rowIdx 4, got %v", retriedRows)
	}
	if retryResp.CellRef != "C5" || retryResp.Row.Status != AICellFound || retryResp.Row.Value != "2.9% + 30¢ (重试核实)" {
		t.Fatalf("unexpected retry response: %+v", retryResp)
	}
	// Ensure C2 manual edit is still untouched after single-cell retry.
	readAfterRetry, _ := h.AgentRead(map[string]any{"kind": "readCells", "sheet": "Sheet1", "range": "C2:C5"}, nil)
	rvals := readAfterRetry["values"].([][]any)
	if rvals[0][0] != "$12/seat (手工核定)" || rvals[3][0] != "2.9% + 30¢ (重试核实)" {
		t.Fatalf("unexpected values after retry: %+v", rvals)
	}

	// 4. Verify XLSX export includes dedicated `Sources` sheet without polluting Sheet1!
	xlsxBytes, err := h.ExportXLSXWithSources()
	if err != nil {
		t.Fatalf("ExportXLSXWithSources: %v", err)
	}
	exportedWB, err := ReadXLSXBytes(xlsxBytes)
	if err != nil {
		t.Fatalf("ReadXLSXBytes: %v", err)
	}
	if exportedWB.SheetByName("Sheet1") == nil || exportedWB.SheetByName("Sources") == nil {
		t.Fatalf("expected Sheet1 and Sources sheets in exported XLSX, got %d sheets", len(exportedWB.Sheets))
	}
	srcSheet := exportedWB.SheetByName("Sources")
	foundStripeSource := false
	for r := 1; r <= 10; r++ {
		if c := srcSheet.Cells[CellCoord{Row: r, Col: 5}]; c != nil && strings.Contains(c.EffectiveValue().RawString(), "https://stripe.com/pricing/v2") {
			foundStripeSource = true
			break
		}
	}
	if !foundStripeSource {
		t.Fatalf("expected Sources sheet to contain Stripe provenance URL")
	}
	// Confirm canonical workbook.xlsx on disk still has ONLY Sheet1 (not polluted by Sources).
	diskWB, err := ReadXLSXFile(filepath.Join(dir, WorkbookRelPath))
	if err != nil {
		t.Fatalf("ReadXLSXFile disk: %v", err)
	}
	if diskWB.SheetByName("Sources") != nil {
		t.Fatalf("disk workbook.xlsx should not be polluted with Sources sheet")
	}

	// 5. Verify reloading Host restores websets.json cleanly.
	h2, err := NewHost(dir)
	if err != nil {
		t.Fatalf("reload NewHost: %v", err)
	}
	defer h2.Close()
	ws2 := h2.WebsetsSnapshot()
	if len(ws2.Columns) != 1 || ws2.Cells["Sheet1!C5"].Source != "https://stripe.com/pricing/v2" || !ws2.Cells["Sheet1!C2"].ManualLocked {
		t.Fatalf("reloaded websets mismatch: %+v", ws2)
	}

	// 6. Verify Studio Sheets UI HTML contains Websets UI affordances.
	html := EditorHTML()
	for _, tok := range []string{"✦ AI 调研列", "试跑前 3 行预览", "并行填满整列", "重查此格", "_api/sheet/ai-column/preview"} {
		if !strings.Contains(html, tok) {
			t.Errorf("sheets EditorHTML missing token %q", tok)
		}
	}
}
