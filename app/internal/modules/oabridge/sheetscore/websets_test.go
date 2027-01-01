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
	"sync"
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

func TestWebsetsFirstFillManualLockAliasesAndCASProtection(t *testing.T) {
	h, _ := setupWebsetsTestHost(t)

	// Gate inside the first fill so we can apply concurrent manual edits & input mutations.
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	h.SetAICellEvaluator(func(_ context.Context, in AICellEvalInput) (AICellEvalResult, error) {
		once.Do(func() { close(started) })
		<-release
		return AICellEvalResult{
			Value:  "AI:" + in.Entity,
			Status: AICellFound,
			Source: "https://example.com/" + in.Entity,
		}, nil
	})

	var fillResp AIColumnFillResponse
	var fillErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		fillResp, fillErr = h.FillAIColumn(context.Background(), AIColumnRequest{
			Sheet:     "Sheet1",
			ColLetter: "C",
			Header:    "价格",
			Prompt:    "查询价格",
		})
	}()

	<-started
	// 1. Concurrent manual edit during the VERY FIRST fill via alias `putCells` on C2
	//    and `writeCell` on C3 MUST acquire ManualLocked immediately because AIColumnSpec
	//    was registered BEFORE workers launched!
	if ans := h.PageSend(map[string]any{
		"edits": []any{
			map[string]any{
				"kind":    "putCells",
				"sheet":   "Sheet1",
				"topLeft": "C2",
				"rows":    [][]any{{"手工覆盖C2"}},
			},
			map[string]any{
				"op":    "writeCell",
				"cell":  "Sheet1!C3",
				"value": "手工覆盖C3",
			},
		},
	}, Viewer{ID: "owner", CanEdit: true, IsOwner: true}); ans["kind"] != "saved" {
		t.Fatalf("concurrent manual edit failed: %+v", ans)
	}

	// 2. Concurrent row-input mutation on row 4 (A4: "UnknownCo" -> "Asana") MUST trigger
	//    CAS mismatch for C4 and skip writing stale "AI:UnknownCo"!
	if ans := h.PageSend(map[string]any{
		"edits": []any{
			map[string]any{
				"kind":  "setCell",
				"sheet": "Sheet1",
				"cell":  "A4",
				"value": "Asana",
			},
		},
	}, Viewer{ID: "owner", CanEdit: true, IsOwner: true}); ans["kind"] != "saved" {
		t.Fatalf("concurrent row input edit failed: %+v", ans)
	}

	close(release)
	<-done

	if fillErr != nil {
		t.Fatalf("FillAIColumn err: %v", fillErr)
	}
	if fillResp.SkippedLocked != 2 {
		t.Fatalf("expected SkippedLocked=2 (C2 putCells + C3 writeCell during first fill), got %+v", fillResp)
	}
	if fillResp.SkippedConflict != 1 {
		t.Fatalf("expected SkippedConflict=1 (A4 mutated during eval), got %+v", fillResp)
	}
	if fillResp.FilledCount != 2 {
		t.Fatalf("expected FilledCount=2 (Stripe + Figma untouched), got %+v", fillResp)
	}

	// Verify C2, C3 preserved manual values, C4 stayed empty (stale write skipped), C5 & C6 filled.
	readRes, err := h.AgentRead(map[string]any{"kind": "readCells", "sheet": "Sheet1", "range": "C2:C6"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	vals := readRes["values"].([][]any)
	if vals[0][0] != "手工覆盖C2" || vals[1][0] != "手工覆盖C3" {
		t.Fatalf("manual edits during first fill were overwritten: %+v", vals)
	}
	if vals[2][0] != nil && vals[2][0] != "" {
		t.Fatalf("expected C4 stale write to be skipped, got %v", vals[2][0])
	}
	if vals[3][0] != "AI:Stripe" || vals[4][0] != "AI:Figma" {
		t.Fatalf("expected untouched rows C5/C6 filled, got %+v", vals)
	}
	// Check C4 row metadata reports Skipped=true with conflict note.
	foundC4Conflict := false
	for _, r := range fillResp.Rows {
		if r.CellRef == "C4" && r.Skipped && strings.Contains(r.Note, "跳过过期写入") {
			foundC4Conflict = true
		}
	}
	if !foundC4Conflict {
		t.Fatalf("expected C4 row to report Skipped=true with conflict note, got %+v", fillResp.Rows)
	}

	// 3. Test RetryAICell CAS protection when workbook is replaced via ImportCSV mid-flight.
	rStarted := make(chan struct{})
	rRelease := make(chan struct{})
	h.SetAICellEvaluator(func(_ context.Context, in AICellEvalInput) (AICellEvalResult, error) {
		close(rStarted)
		<-rRelease
		return AICellEvalResult{Value: "STALE_RETRY", Status: AICellFound, Source: "https://stale.example"}, nil
	})
	var retryResp AIRetryCellResponse
	var retryErr error
	rDone := make(chan struct{})
	go func() {
		defer close(rDone)
		retryResp, retryErr = h.RetryAICell(context.Background(), AIRetryCellRequest{
			Sheet:   "Sheet1",
			CellRef: "C5",
		})
	}()
	<-rStarted
	if err := h.ImportCSV("Sheet1", []byte("公司,赛道,价格\nNewCo,SaaS,NEW_VAL\n")); err != nil {
		t.Fatalf("ImportCSV: %v", err)
	}
	close(rRelease)
	<-rDone
	if retryErr != nil {
		t.Fatalf("RetryAICell err: %v", retryErr)
	}
	if !retryResp.Row.Skipped || !strings.Contains(retryResp.Row.Note, "跳过过期写入") {
		t.Fatalf("expected RetryAICell to skip stale write after workbook replace, got %+v", retryResp)
	}
	// Confirm imported CSV value and clean websets were NOT clobbered.
	afterCSV, _ := h.AgentRead(map[string]any{"kind": "readCells", "sheet": "Sheet1", "range": "A1:C2"}, nil)
	csvVals := afterCSV["values"].([][]any)
	if csvVals[1][2] != "NEW_VAL" {
		t.Fatalf("imported CSV cell clobbered: %+v", csvVals)
	}
	if ws := h.WebsetsSnapshot(); len(ws.Cells) != 0 {
		t.Fatalf("expected ImportCSV replacing Sheet1 to invalidate stale websets cells, got %+v", ws.Cells)
	}
}

func TestWebsetsColumnCapacityAndOccupancyGuard(t *testing.T) {
	h, _ := setupWebsetsTestHost(t)

	// 1. Occupancy guard: targeting column B (which has non-AI user data "项目管理" etc.)
	//    without Overwrite=true MUST fail with a clear occupancy error!
	_, err := h.FillAIColumn(context.Background(), AIColumnRequest{
		Sheet:     "Sheet1",
		ColLetter: "B",
		Header:    "覆盖测试",
		Prompt:    "查询信息",
	})
	if err == nil || !strings.Contains(err.Error(), "已存在非 AI 数据单元格") {
		t.Fatalf("expected non-AI occupancy error on col B, got err=%v", err)
	}
	// Confirm user data in B2 stayed intact.
	rB2, _ := h.AgentRead(map[string]any{"kind": "readCells", "sheet": "Sheet1", "range": "B2:B2"}, nil)
	if rB2["values"].([][]any)[0][0] != "项目管理" {
		t.Fatalf("col B data was modified despite occupancy guard: %+v", rB2)
	}
	// Explicit Overwrite=true succeeds.
	if _, err := h.FillAIColumn(context.Background(), AIColumnRequest{
		Sheet:     "Sheet1",
		ColLetter: "B",
		Header:    "覆盖测试",
		Prompt:    "查询信息",
		Overwrite: true,
	}); err != nil {
		t.Fatalf("expected Overwrite=true to succeed, got %v", err)
	}

	// 2. Column capacity guard: occupy all 104 columns A..CZ (0..103), then request auto-selected column.
	row := make([]any, aiColumnMaxCols)
	for c := 0; c < aiColumnMaxCols; c++ {
		row[c] = "col"
	}
	if _, err := h.AgentUpdate(map[string]any{
		"edits": []any{
			map[string]any{"kind": "writeCells", "sheet": "Sheet1", "topLeft": "A1", "rows": [][]any{row}},
		},
	}); err != nil {
		t.Fatalf("fill all 104 cols: %v", err)
	}
	_, capErr := h.FillAIColumn(context.Background(), AIColumnRequest{
		Sheet:  "Sheet1",
		Header: "第105列",
		Prompt: "查信息",
	})
	if capErr == nil || !strings.Contains(capErr.Error(), "工作表已无空列，请先释放空列或手动指定列") {
		t.Fatalf("expected clear full-sheet error instead of clamping to CZ, got %v", capErr)
	}
}

func TestWebsetsRenameNotFoundFailedSemanticsAndUniqueSourcesExport(t *testing.T) {
	h, _ := setupWebsetsTestHost(t)

	mode := "initial"
	h.SetAICellEvaluator(func(ctx context.Context, in AICellEvalInput) (AICellEvalResult, error) {
		if ctx.Err() != nil {
			return AICellEvalResult{}, ctx.Err()
		}
		switch mode {
		case "initial":
			return AICellEvalResult{
				Value:  "V1:" + in.Entity,
				Status: AICellFound,
				Source: "https://verified.example/" + in.Entity,
				Note:   "初版核实",
			}, nil
		case "refill_mixed":
			if in.Entity == "Notion" {
				return AICellEvalResult{Value: "", Status: AICellNotFound, Source: "web:none", Note: "已下架报价"}, nil
			}
			if in.Entity == "Figma" {
				return AICellEvalResult{}, errors.New("503 upstream timeout")
			}
			return AICellEvalResult{Value: "V2:" + in.Entity, Status: AICellFound, Source: "https://v2.example/" + in.Entity}, nil
		default:
			return AICellEvalResult{}, errors.New("canceled")
		}
	})

	// Initial fill on Sheet1!C
	if _, err := h.FillAIColumn(context.Background(), AIColumnRequest{
		Sheet: "Sheet1", ColLetter: "C", Header: "报价", Prompt: "查报价",
	}); err != nil {
		t.Fatalf("initial fill: %v", err)
	}
	// Lock C2 via setCell edit alias
	if _, err := h.AgentUpdate(map[string]any{
		"edits": []any{map[string]any{"kind": "setCell", "sheet": "Sheet1", "cell": "C2", "value": "手工锁定Linear"}},
	}); err != nil {
		t.Fatalf("manual edit C2: %v", err)
	}

	// 1. Sheet rename MUST migrate websets.Columns and websets.Cells (locks + provenance survive!)
	if _, err := h.AgentUpdate(map[string]any{
		"edits": []any{map[string]any{"kind": "renameSheet", "sheet": "Sheet1", "newName": "竞品清单"}},
	}); err != nil {
		t.Fatalf("renameSheet: %v", err)
	}
	ws := h.WebsetsSnapshot()
	if len(ws.Columns) != 1 || ws.Columns[0].Sheet != "竞品清单" {
		t.Fatalf("expected websets column migrated to 竞品清单, got %+v", ws.Columns)
	}
	if !ws.Cells["竞品清单!C2"].ManualLocked {
		t.Fatalf("expected manual lock migrated to 竞品清单!C2, got %+v", ws.Cells)
	}
	if _, stale := ws.Cells["Sheet1!C2"]; stale {
		t.Fatalf("stale Sheet1!C2 key should be removed after rename")
	}
	if ws.Cells["竞品清单!C6"].Source != "https://verified.example/Figma" {
		t.Fatalf("expected Figma provenance migrated, got %+v", ws.Cells["竞品清单!C6"])
	}

	// 2. Refill:
	//    - C2 (Linear) is ManualLocked -> skipped & preserved!
	//    - C3 (Notion) returns not_found -> MUST clear stale old value "V1:Notion"!
	//    - C6 (Figma) returns failed -> MUST preserve prior verified value "V1:Figma" & verified provenance!
	mode = "refill_mixed"
	refill, err := h.FillAIColumn(context.Background(), AIColumnRequest{
		Sheet: "竞品清单", ColLetter: "C", Header: "报价", Prompt: "查报价",
	})
	if err != nil {
		t.Fatalf("refill: %v", err)
	}
	if refill.SkippedLocked != 1 || refill.NotFoundCount != 1 || refill.FailedCount != 1 {
		t.Fatalf("unexpected refill counts: %+v", refill)
	}
	readAfter, _ := h.AgentRead(map[string]any{"kind": "readCells", "sheet": "竞品清单", "range": "C2:C6"}, nil)
	vals := readAfter["values"].([][]any)
	if vals[0][0] != "手工锁定Linear" {
		t.Fatalf("locked C2 overwritten after rename: %v", vals[0][0])
	}
	if vals[1][0] != nil && vals[1][0] != "" {
		t.Fatalf("not_found refill MUST clear stale old value in C3, got %v", vals[1][0])
	}
	if vals[4][0] != "V1:Figma" {
		t.Fatalf("failed refill MUST preserve prior verified value in C6, got %v", vals[4][0])
	}
	wsAfter := h.WebsetsSnapshot()
	if wsAfter.Cells["竞品清单!C3"].Status != AICellNotFound {
		t.Fatalf("expected C3 status not_found, got %+v", wsAfter.Cells["竞品清单!C3"])
	}
	if wsAfter.Cells["竞品清单!C6"].Status != AICellFound || wsAfter.Cells["竞品清单!C6"].Source != "https://verified.example/Figma" {
		t.Fatalf("failed refill clobbered good provenance on C6: %+v", wsAfter.Cells["竞品清单!C6"])
	}

	// 3. Canceled retry on C6 also preserves prior verified value & provenance.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.RetryAICell(cctx, AIRetryCellRequest{Sheet: "竞品清单", CellRef: "C6"}); err != nil {
		t.Fatalf("canceled RetryAICell: %v", err)
	}
	wsCancel := h.WebsetsSnapshot()
	if wsCancel.Cells["竞品清单!C6"].Status != AICellFound || wsCancel.Cells["竞品清单!C6"].Source != "https://verified.example/Figma" {
		t.Fatalf("canceled retry clobbered prior verified provenance: %+v", wsCancel.Cells["竞品清单!C6"])
	}

	// 4. ExportXLSXWithSources MUST NEVER overwrite an existing user worksheet named "Sources" (or "Sources (AI)")!
	if _, err := h.AgentUpdate(map[string]any{
		"edits": []any{
			map[string]any{"kind": "addSheet", "name": "Sources"},
			map[string]any{"kind": "writeCells", "sheet": "Sources", "topLeft": "A1", "rows": [][]any{{"用户自定义来源表"}, {"保留原数据"}}},
			map[string]any{"kind": "addSheet", "name": "Sources (AI)"},
			map[string]any{"kind": "writeCells", "sheet": "Sources (AI)", "topLeft": "A1", "rows": [][]any{{"已有AI来源表"}}},
		},
	}); err != nil {
		t.Fatalf("add user Sources sheets: %v", err)
	}
	xlsxBytes, err := h.ExportXLSXWithSources()
	if err != nil {
		t.Fatalf("ExportXLSXWithSources: %v", err)
	}
	expWB, err := ReadXLSXBytes(xlsxBytes)
	if err != nil {
		t.Fatalf("ReadXLSXBytes: %v", err)
	}
	userSources := expWB.SheetByName("Sources")
	if userSources == nil || userSources.Cells[CellCoord{Row: 0, Col: 0}].EffectiveValue().RawString() != "用户自定义来源表" {
		t.Fatalf("existing user Sources sheet was overwritten!")
	}
	userSourcesAI := expWB.SheetByName("Sources (AI)")
	if userSourcesAI == nil || userSourcesAI.Cells[CellCoord{Row: 0, Col: 0}].EffectiveValue().RawString() != "已有AI来源表" {
		t.Fatalf("existing Sources (AI) sheet was overwritten!")
	}
	allocSheet := expWB.SheetByName("Sources (AI 2)")
	if allocSheet == nil {
		t.Fatalf("expected unique provenance sheet 'Sources (AI 2)' to be allocated")
	}
	if allocSheet.Cells[CellCoord{Row: 0, Col: 0}].EffectiveValue().RawString() != "Sheet" {
		t.Fatalf("unexpected header in allocated provenance sheet")
	}
}

