package sheetscore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// WebsetsRelPath is the sidecar JSON storing AI research column specs and cell provenance
	// so canonical workbook.xlsx stays pure OOXML without provenance clutter.
	WebsetsRelPath = "sheet/websets.json"

	AICellIdle     = "idle"
	AICellFound    = "found"
	AICellNotFound = "not_found"
	AICellFailed   = "failed"

	aiColumnMaxWorkers  = 4
	aiColumnPreviewRows = 3
)

// AIColumnSpec defines one AI Research Column ("Websets") bound to a sheet column.
type AIColumnSpec struct {
	Sheet     string `json:"sheet"`
	ColLetter string `json:"colLetter"`
	Header    string `json:"header"`
	Prompt    string `json:"prompt"`
	CreatedAt string `json:"createdAt"`
}

// AICellMeta stores provenance, verification status, and manual lock state for a researched cell.
type AICellMeta struct {
	Status       string `json:"status"` // "idle" | "found" | "not_found" | "failed"
	Source       string `json:"source,omitempty"`
	Note         string `json:"note,omitempty"`
	UpdatedAt    string `json:"updatedAt,omitempty"`
	ManualLocked bool   `json:"manualLocked,omitempty"`
}

// WebsetsState is persisted to sheet/websets.json.
type WebsetsState struct {
	V       int                   `json:"v"`
	Columns []AIColumnSpec        `json:"columns"`
	Cells   map[string]AICellMeta `json:"cells"` // key: "<Sheet>!<CellRef>", e.g. "Sheet1!C2"
}

// AICellEvalInput provides the row context and column prompt to a pluggable AICellEvaluator.
type AICellEvalInput struct {
	Sheet     string            `json:"sheet"`
	RowIdx    int               `json:"rowIdx"` // 0-based row index in worksheet
	ColLetter string            `json:"colLetter"`
	Header    string            `json:"header"`
	Prompt    string            `json:"prompt"`
	Entity    string            `json:"entity"`
	RowValues map[string]string `json:"rowValues"`
	RowCells  []string          `json:"rowCells"`
}

// AICellEvalResult is the structured result returned by an AICellEvaluator.
type AICellEvalResult struct {
	Value  string `json:"value"`
	Status string `json:"status"` // "found" | "not_found" | "failed"
	Source string `json:"source,omitempty"`
	Note   string `json:"note,omitempty"`
}

// AICellEvaluator evaluates one row for an AI Research Column.
type AICellEvaluator func(ctx context.Context, in AICellEvalInput) (AICellEvalResult, error)

// AIColumnRequest is the request payload for preview and fill endpoints.
type AIColumnRequest struct {
	Sheet     string `json:"sheet"`
	ColLetter string `json:"colLetter"`
	Header    string `json:"header"`
	Prompt    string `json:"prompt"`
}

// AIColumnRowPreview describes one evaluated row in preview/fill responses.
type AIColumnRowPreview struct {
	RowIdx       int    `json:"rowIdx"` // 0-based row index
	RowNumber    int    `json:"rowNumber"`
	CellRef      string `json:"cellRef"`
	Entity       string `json:"entity"`
	Value        string `json:"value"`
	Status       string `json:"status"`
	Source       string `json:"source,omitempty"`
	Note         string `json:"note,omitempty"`
	ManualLocked bool   `json:"manualLocked,omitempty"`
	Skipped      bool   `json:"skipped,omitempty"`
}

// AIColumnPreviewResponse is returned by POST /api/ai-column/preview.
type AIColumnPreviewResponse struct {
	OK        bool                 `json:"ok"`
	Sheet     string               `json:"sheet"`
	ColLetter string               `json:"colLetter"`
	Header    string               `json:"header"`
	Prompt    string               `json:"prompt"`
	TotalRows int                  `json:"totalRows"`
	Rows      []AIColumnRowPreview `json:"rows"`
}

// AIColumnFillResponse is returned by POST /api/ai-column/fill.
type AIColumnFillResponse struct {
	OK            bool                 `json:"ok"`
	Sheet         string               `json:"sheet"`
	ColLetter     string               `json:"colLetter"`
	Header        string               `json:"header"`
	Revision      int                  `json:"revision"`
	FilledCount   int                  `json:"filledCount"`
	NotFoundCount int                  `json:"notFoundCount"`
	FailedCount   int                  `json:"failedCount"`
	SkippedLocked int                  `json:"skippedLocked"`
	Rows          []AIColumnRowPreview `json:"rows"`
	State         map[string]any       `json:"state,omitempty"`
}

// AIRetryCellRequest is the request payload for POST /api/ai-column/retry.
type AIRetryCellRequest struct {
	Sheet     string `json:"sheet"`
	ColLetter string `json:"colLetter"`
	RowIdx    *int   `json:"rowIdx,omitempty"` // 0-based row index
	Row       int    `json:"row,omitempty"`    // optional 1-based row number
	CellRef   string `json:"cellRef,omitempty"`
	Prompt    string `json:"prompt,omitempty"`
	Header    string `json:"header,omitempty"`
	Force     bool   `json:"force,omitempty"`
}

// AIRetryCellResponse is returned by POST /api/ai-column/retry.
type AIRetryCellResponse struct {
	OK       bool               `json:"ok"`
	Sheet    string             `json:"sheet"`
	CellRef  string             `json:"cellRef"`
	Revision int                `json:"revision"`
	Row      AIColumnRowPreview `json:"row"`
	State    map[string]any     `json:"state,omitempty"`
}

func emptyWebsetsState() WebsetsState {
	return WebsetsState{
		V:       1,
		Columns: []AIColumnSpec{},
		Cells:   map[string]AICellMeta{},
	}
}

func websetsCellKey(sheetName, cellRef string) string {
	return strings.TrimSpace(sheetName) + "!" + strings.ToUpper(strings.TrimSpace(cellRef))
}

func cloneWebsetsState(in WebsetsState) WebsetsState {
	out := WebsetsState{
		V:       1,
		Columns: make([]AIColumnSpec, len(in.Columns)),
		Cells:   make(map[string]AICellMeta, len(in.Cells)),
	}
	if in.V > 0 {
		out.V = in.V
	}
	copy(out.Columns, in.Columns)
	for k, v := range in.Cells {
		out.Cells[k] = v
	}
	return out
}

func normalizeAICellStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case AICellFound, "ok", "verified":
		return AICellFound
	case AICellNotFound, "missing", "none", "empty":
		return AICellNotFound
	case AICellFailed, "error", "err":
		return AICellFailed
	default:
		return AICellIdle
	}
}

// defaultAICellEvaluator provides a deterministic offline/test fallback when no LLM is wired.
func defaultAICellEvaluator(_ context.Context, in AICellEvalInput) (AICellEvalResult, error) {
	entity := strings.TrimSpace(in.Entity)
	if entity == "" && len(in.RowCells) > 0 {
		entity = strings.TrimSpace(in.RowCells[0])
	}
	upper := strings.ToUpper(entity)
	if entity == "" || upper == "N/A" || upper == "TBD" || entity == "?" || entity == "-" {
		return AICellEvalResult{
			Status: AICellNotFound,
			Source: "offline:row-context",
			Note:   "缺少有效主体信息，查无此项",
		}, nil
	}
	promptSummary := strings.TrimSpace(in.Header)
	if promptSummary == "" {
		promptSummary = strings.TrimSpace(in.Prompt)
	}
	runes := []rune(promptSummary)
	if len(runes) > 20 {
		promptSummary = string(runes[:20]) + "…"
	}
	return AICellEvalResult{
		Value:  fmt.Sprintf("%s（%s）", entity, promptSummary),
		Status: AICellFound,
		Source: fmt.Sprintf("offline:%s!R%d", in.Sheet, in.RowIdx+1),
		Note:   "离线上下文推演结果",
	}, nil
}

// DefaultAICellEvaluator provides a deterministic offline/test fallback when no LLM is wired.
func DefaultAICellEvaluator(ctx context.Context, in AICellEvalInput) (AICellEvalResult, error) {
	return defaultAICellEvaluator(ctx, in)
}

// SetAICellEvaluator wires a custom LLM/web-research evaluator for AI research columns.
func (h *Host) SetAICellEvaluator(fn AICellEvaluator) {
	h.mu.Lock()
	h.aiEval = fn
	h.mu.Unlock()
}

// WebsetsSnapshot returns a deep copy of the AI research column specs and cell provenance.
func (h *Host) WebsetsSnapshot() WebsetsState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return cloneWebsetsState(h.websets)
}

// SetAICellManualLock explicitly locks or unlocks an AI column cell against bulk overwrite.
func (h *Host) SetAICellManualLock(sheetName, cellRef string, locked bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	sh := h.resolveSheetUnlocked(sheetName)
	if sh == nil {
		return fmt.Errorf("sheet %q not found", sheetName)
	}
	row, col, ok := ParseCellRef(cellRef)
	if !ok {
		return fmt.Errorf("invalid cell ref %q", cellRef)
	}
	key := websetsCellKey(sh.Name, FormatCellRef(row, col))
	meta := h.websets.Cells[key]
	if meta.Status == "" {
		meta.Status = AICellIdle
	}
	meta.ManualLocked = locked
	meta.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	h.websets.Cells[key] = meta
	if err := h.persistWebsetsUnlocked(); err != nil {
		return err
	}
	h.notifyMutatedUnlocked("owner")
	return nil
}

func (h *Host) loadWebsetsUnlocked() {
	h.websets = emptyWebsetsState()
	raw, err := os.ReadFile(filepath.Join(h.root, filepath.FromSlash(WebsetsRelPath)))
	if err != nil {
		return
	}
	var loaded WebsetsState
	if json.Unmarshal(raw, &loaded) != nil {
		return
	}
	if loaded.V <= 0 {
		loaded.V = 1
	}
	if loaded.Columns == nil {
		loaded.Columns = []AIColumnSpec{}
	}
	if loaded.Cells == nil {
		loaded.Cells = map[string]AICellMeta{}
	}
	h.websets = loaded
}

func (h *Host) persistWebsetsUnlocked() error {
	if h.websets.V <= 0 {
		h.websets.V = 1
	}
	if h.websets.Columns == nil {
		h.websets.Columns = []AIColumnSpec{}
	}
	if h.websets.Cells == nil {
		h.websets.Cells = map[string]AICellMeta{}
	}
	raw, err := json.MarshalIndent(h.websets, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(h.root, filepath.FromSlash(WebsetsRelPath))
	return writeFileAtomic(p, append(raw, '\n'), 0o644)
}

func (h *Host) resolveSheetUnlocked(sheetName string) *Sheet {
	if strings.TrimSpace(sheetName) != "" {
		return h.wb.SheetByName(sheetName)
	}
	if len(h.wb.Sheets) > 0 {
		return h.wb.Sheets[0]
	}
	return nil
}

func (h *Host) resolveAIColumnTargetUnlocked(sh *Sheet, colLetter, header string) (int, string, error) {
	colLetter = strings.ToUpper(strings.TrimSpace(colLetter))
	if colLetter != "" {
		idx, ok := ColNameToIndex(colLetter)
		if !ok || idx < 0 || idx >= 104 {
			return 0, "", fmt.Errorf("invalid colLetter %q", colLetter)
		}
		return idx, ColIndexToName(idx), nil
	}
	// If header matches an existing AI column spec on this sheet, reuse that column.
	if hTrim := strings.TrimSpace(header); hTrim != "" {
		for _, spec := range h.websets.Columns {
			if strings.EqualFold(spec.Sheet, sh.Name) && strings.EqualFold(strings.TrimSpace(spec.Header), hTrim) {
				if idx, ok := ColNameToIndex(spec.ColLetter); ok {
					return idx, ColIndexToName(idx), nil
				}
			}
		}
	}
	// Otherwise choose the next empty column after current ValueBounds.
	_, maxC, hasVal := sh.ValueBounds()
	nextCol := 0
	if hasVal {
		nextCol = maxC + 1
	}
	if nextCol >= 104 {
		nextCol = 103
	}
	return nextCol, ColIndexToName(nextCol), nil
}

func collectDataRowInputs(sh *Sheet, targetCol int, colLetter, header, prompt string) []AICellEvalInput {
	maxR, maxC, hasVal := sh.ValueBounds()
	if !hasVal {
		return nil
	}
	if targetCol > maxC {
		maxC = targetCol
	}
	// Extract row-0 headers.
	headers := make(map[int]string, maxC+1)
	for c := 0; c <= maxC; c++ {
		if cell := sh.Cells[CellCoord{Row: 0, Col: c}]; cell != nil {
			if txt := strings.TrimSpace(cell.EffectiveValue().RawString()); txt != "" {
				headers[c] = txt
			}
		}
	}
	startRow := 1
	if maxR == 0 {
		startRow = 0
	}
	inputs := make([]AICellEvalInput, 0, maxR)
	for r := startRow; r <= maxR; r++ {
		rowVals := map[string]string{}
		var rowCells []string
		entity := ""
		hasContext := false
		for c := 0; c <= maxC; c++ {
			if c == targetCol {
				continue
			}
			cell := sh.Cells[CellCoord{Row: r, Col: c}]
			if cell == nil {
				continue
			}
			txt := strings.TrimSpace(cell.EffectiveValue().RawString())
			if txt == "" {
				continue
			}
			hasContext = true
			if entity == "" {
				entity = txt
			}
			rowCells = append(rowCells, txt)
			key := headers[c]
			if key == "" {
				key = ColIndexToName(c)
			}
			rowVals[key] = txt
		}
		if !hasContext {
			continue
		}
		inputs = append(inputs, AICellEvalInput{
			Sheet:     sh.Name,
			RowIdx:    r,
			ColLetter: colLetter,
			Header:    header,
			Prompt:    prompt,
			Entity:    entity,
			RowValues: rowVals,
			RowCells:  rowCells,
		})
	}
	return inputs
}

func (h *Host) evaluatorUnlocked() AICellEvaluator {
	if h.aiEval != nil {
		return h.aiEval
	}
	return defaultAICellEvaluator
}

func runEvalSafe(ctx context.Context, eval AICellEvaluator, in AICellEvalInput) AICellEvalResult {
	res, err := eval(ctx, in)
	if err != nil {
		return AICellEvalResult{
			Status: AICellFailed,
			Note:   err.Error(),
		}
	}
	status := normalizeAICellStatus(res.Status)
	if status == AICellIdle {
		if strings.TrimSpace(res.Value) != "" {
			status = AICellFound
		} else {
			status = AICellNotFound
		}
	}
	res.Status = status
	return res
}

// PreviewAIColumn evaluates the AI column prompt on the first 3 non-empty data rows
// WITHOUT mutating workbook.xlsx or sheet/websets.json.
func (h *Host) PreviewAIColumn(ctx context.Context, req AIColumnRequest) (AIColumnPreviewResponse, error) {
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return AIColumnPreviewResponse{}, errors.New("prompt is required")
	}

	h.mu.Lock()
	sh := h.resolveSheetUnlocked(req.Sheet)
	if sh == nil {
		h.mu.Unlock()
		return AIColumnPreviewResponse{}, fmt.Errorf("sheet %q not found", req.Sheet)
	}
	colIdx, colLetter, err := h.resolveAIColumnTargetUnlocked(sh, req.ColLetter, req.Header)
	if err != nil {
		h.mu.Unlock()
		return AIColumnPreviewResponse{}, err
	}
	header := strings.TrimSpace(req.Header)
	if header == "" {
		if c0 := sh.Cells[CellCoord{Row: 0, Col: colIdx}]; c0 != nil {
			header = strings.TrimSpace(c0.EffectiveValue().RawString())
		}
	}
	if header == "" {
		header = "AI 调研"
	}
	allInputs := collectDataRowInputs(sh, colIdx, colLetter, header, prompt)
	eval := h.evaluatorUnlocked()
	sheetName := sh.Name
	websetsCopy := cloneWebsetsState(h.websets)
	h.mu.Unlock()

	sample := allInputs
	if len(sample) > aiColumnPreviewRows {
		sample = sample[:aiColumnPreviewRows]
	}

	rows := make([]AIColumnRowPreview, len(sample))
	for i, in := range sample {
		res := runEvalSafe(ctx, eval, in)
		ref := FormatCellRef(in.RowIdx, colIdx)
		meta := websetsCopy.Cells[websetsCellKey(sheetName, ref)]
		rows[i] = AIColumnRowPreview{
			RowIdx:       in.RowIdx,
			RowNumber:    in.RowIdx + 1,
			CellRef:      ref,
			Entity:       in.Entity,
			Value:        res.Value,
			Status:       res.Status,
			Source:       res.Source,
			Note:         res.Note,
			ManualLocked: meta.ManualLocked,
		}
	}

	return AIColumnPreviewResponse{
		OK:        true,
		Sheet:     sheetName,
		ColLetter: colLetter,
		Header:    header,
		Prompt:    prompt,
		TotalRows: len(allInputs),
		Rows:      rows,
	}, nil
}

// FillAIColumn evaluates all unlocked data rows using a bounded worker pool (max 4 concurrent),
// skips ManualLocked cells, writes results into the workbook, and persists sheet/websets.json.
func (h *Host) FillAIColumn(ctx context.Context, req AIColumnRequest) (AIColumnFillResponse, error) {
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return AIColumnFillResponse{}, errors.New("prompt is required")
	}

	h.mu.Lock()
	sh := h.resolveSheetUnlocked(req.Sheet)
	if sh == nil {
		h.mu.Unlock()
		return AIColumnFillResponse{}, fmt.Errorf("sheet %q not found", req.Sheet)
	}
	colIdx, colLetter, err := h.resolveAIColumnTargetUnlocked(sh, req.ColLetter, req.Header)
	if err != nil {
		h.mu.Unlock()
		return AIColumnFillResponse{}, err
	}
	header := strings.TrimSpace(req.Header)
	if header == "" {
		if c0 := sh.Cells[CellCoord{Row: 0, Col: colIdx}]; c0 != nil {
			header = strings.TrimSpace(c0.EffectiveValue().RawString())
		}
	}
	if header == "" {
		header = "AI 调研"
	}
	allInputs := collectDataRowInputs(sh, colIdx, colLetter, header, prompt)
	eval := h.evaluatorUnlocked()
	sheetName := sh.Name
	lockedKeys := make(map[string]AICellMeta, len(h.websets.Cells))
	for k, v := range h.websets.Cells {
		if v.ManualLocked {
			lockedKeys[k] = v
		}
	}
	h.mu.Unlock()

	type rowOutcome struct {
		input   AICellEvalInput
		res     AICellEvalResult
		skipped bool
		locked  bool
	}
	outcomes := make([]rowOutcome, len(allInputs))

	// Bounded worker pool (max 4 concurrent evaluations).
	jobs := make(chan int, len(allInputs))
	var wg sync.WaitGroup
	workers := aiColumnMaxWorkers
	if len(allInputs) < workers {
		workers = len(allInputs)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				in := allInputs[idx]
				ref := FormatCellRef(in.RowIdx, colIdx)
				key := websetsCellKey(sheetName, ref)
				if _, isLocked := lockedKeys[key]; isLocked {
					outcomes[idx] = rowOutcome{input: in, skipped: true, locked: true}
					continue
				}
				outcomes[idx] = rowOutcome{
					input: in,
					res:   runEvalSafe(ctx, eval, in),
				}
			}
		}()
	}
	for i := range allInputs {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	now := time.Now().UTC().Format(time.RFC3339)

	h.mu.Lock()
	defer h.mu.Unlock()

	sh = h.wb.SheetByName(sheetName)
	if sh == nil {
		return AIColumnFillResponse{}, fmt.Errorf("sheet %q not found", sheetName)
	}

	// Set header at row 0 (with bold styling if blank).
	if header != "" {
		hdrCoord := CellCoord{Row: 0, Col: colIdx}
		cell := sh.Cells[hdrCoord]
		if cell == nil {
			cell = &Cell{Style: CellStyle{Bold: true}}
			sh.Cells[hdrCoord] = cell
		}
		cell.Formula = ""
		cell.Raw = StrVal(header)
		cell.Cached = cell.Raw
	}

	// Upsert AIColumnSpec.
	spec := AIColumnSpec{
		Sheet:     sheetName,
		ColLetter: colLetter,
		Header:    header,
		Prompt:    prompt,
		CreatedAt: now,
	}
	updatedSpec := false
	for i := range h.websets.Columns {
		if strings.EqualFold(h.websets.Columns[i].Sheet, sheetName) &&
			strings.EqualFold(h.websets.Columns[i].ColLetter, colLetter) {
			if h.websets.Columns[i].CreatedAt != "" {
				spec.CreatedAt = h.websets.Columns[i].CreatedAt
			}
			h.websets.Columns[i] = spec
			updatedSpec = true
			break
		}
	}
	if !updatedSpec {
		h.websets.Columns = append(h.websets.Columns, spec)
	}

	resp := AIColumnFillResponse{
		OK:        true,
		Sheet:     sheetName,
		ColLetter: colLetter,
		Header:    header,
		Rows:      make([]AIColumnRowPreview, 0, len(outcomes)),
	}

	for _, oc := range outcomes {
		ref := FormatCellRef(oc.input.RowIdx, colIdx)
		key := websetsCellKey(sheetName, ref)
		// Re-check manual lock under lock in case a manual edit landed during evaluation.
		if curMeta, exists := h.websets.Cells[key]; exists && curMeta.ManualLocked {
			oc.skipped = true
			oc.locked = true
		}
		if oc.skipped {
			resp.SkippedLocked++
			curVal := ""
			if c := sh.Cells[CellCoord{Row: oc.input.RowIdx, Col: colIdx}]; c != nil {
				curVal = c.EffectiveValue().RawString()
			}
			curMeta := h.websets.Cells[key]
			resp.Rows = append(resp.Rows, AIColumnRowPreview{
				RowIdx:       oc.input.RowIdx,
				RowNumber:    oc.input.RowIdx + 1,
				CellRef:      ref,
				Entity:       oc.input.Entity,
				Value:        curVal,
				Status:       curMeta.Status,
				Source:       curMeta.Source,
				Note:         curMeta.Note,
				ManualLocked: true,
				Skipped:      true,
			})
			continue
		}

		coord := CellCoord{Row: oc.input.RowIdx, Col: colIdx}
		switch oc.res.Status {
		case AICellFound:
			resp.FilledCount++
			setSheetCellScalar(sh, coord, oc.res.Value)
		case AICellNotFound:
			resp.NotFoundCount++
			if strings.TrimSpace(oc.res.Value) != "" {
				setSheetCellScalar(sh, coord, oc.res.Value)
			}
		default:
			resp.FailedCount++
		}

		h.websets.Cells[key] = AICellMeta{
			Status:       oc.res.Status,
			Source:       strings.TrimSpace(oc.res.Source),
			Note:         strings.TrimSpace(oc.res.Note),
			UpdatedAt:    now,
			ManualLocked: false,
		}
		resp.Rows = append(resp.Rows, AIColumnRowPreview{
			RowIdx:    oc.input.RowIdx,
			RowNumber: oc.input.RowIdx + 1,
			CellRef:   ref,
			Entity:    oc.input.Entity,
			Value:     oc.res.Value,
			Status:    oc.res.Status,
			Source:    oc.res.Source,
			Note:      oc.res.Note,
		})
	}

	h.wb.Recalculate()
	h.wb.Revision++
	h.wb.UpdatedAt = now
	if err := h.persistUnlocked(); err != nil {
		return AIColumnFillResponse{}, err
	}
	if err := h.persistWebsetsUnlocked(); err != nil {
		return AIColumnFillResponse{}, err
	}
	h.notifyMutatedUnlocked("ai-column")

	resp.Revision = h.wb.Revision
	resp.State = h.stateSnapshotUnlocked()
	return resp, nil
}

// RetryAICell re-evaluates ONLY a single row in an AI research column, leaving all other rows
// and manually locked cells untouched.
func (h *Host) RetryAICell(ctx context.Context, req AIRetryCellRequest) (AIRetryCellResponse, error) {
	h.mu.Lock()
	sh := h.resolveSheetUnlocked(req.Sheet)
	if sh == nil {
		h.mu.Unlock()
		return AIRetryCellResponse{}, fmt.Errorf("sheet %q not found", req.Sheet)
	}

	var rowIdx, colIdx int
	var colLetter string
	if ref := strings.TrimSpace(req.CellRef); ref != "" {
		r, c, ok := ParseCellRef(ref)
		if !ok {
			h.mu.Unlock()
			return AIRetryCellResponse{}, fmt.Errorf("invalid cellRef %q", ref)
		}
		rowIdx, colIdx = r, c
		colLetter = ColIndexToName(c)
	} else {
		var err error
		colIdx, colLetter, err = h.resolveAIColumnTargetUnlocked(sh, req.ColLetter, req.Header)
		if err != nil {
			h.mu.Unlock()
			return AIRetryCellResponse{}, err
		}
		if req.RowIdx != nil {
			rowIdx = *req.RowIdx
		} else if req.Row > 0 {
			rowIdx = req.Row - 1
		} else {
			h.mu.Unlock()
			return AIRetryCellResponse{}, errors.New("rowIdx or cellRef is required")
		}
	}
	if rowIdx < 0 {
		h.mu.Unlock()
		return AIRetryCellResponse{}, errors.New("rowIdx must be >= 0")
	}

	sheetName := sh.Name
	cellRef := FormatCellRef(rowIdx, colIdx)
	key := websetsCellKey(sheetName, cellRef)

	if curMeta, ok := h.websets.Cells[key]; ok && curMeta.ManualLocked && !req.Force {
		h.mu.Unlock()
		return AIRetryCellResponse{}, fmt.Errorf("cell %s is manually locked", key)
	}

	prompt := strings.TrimSpace(req.Prompt)
	header := strings.TrimSpace(req.Header)
	for _, spec := range h.websets.Columns {
		if strings.EqualFold(spec.Sheet, sheetName) && strings.EqualFold(spec.ColLetter, colLetter) {
			if prompt == "" {
				prompt = spec.Prompt
			}
			if header == "" {
				header = spec.Header
			}
			break
		}
	}
	if prompt == "" {
		h.mu.Unlock()
		return AIRetryCellResponse{}, fmt.Errorf("no AI column prompt configured for %s!%s", sheetName, colLetter)
	}
	if header == "" {
		header = "AI 调研"
	}

	allInputs := collectDataRowInputs(sh, colIdx, colLetter, header, prompt)
	var targetInput *AICellEvalInput
	for i := range allInputs {
		if allInputs[i].RowIdx == rowIdx {
			in := allInputs[i]
			targetInput = &in
			break
		}
	}
	if targetInput == nil {
		targetInput = &AICellEvalInput{
			Sheet:     sheetName,
			RowIdx:    rowIdx,
			ColLetter: colLetter,
			Header:    header,
			Prompt:    prompt,
			RowValues: map[string]string{},
		}
	}
	eval := h.evaluatorUnlocked()
	h.mu.Unlock()

	res := runEvalSafe(ctx, eval, *targetInput)
	now := time.Now().UTC().Format(time.RFC3339)

	h.mu.Lock()
	defer h.mu.Unlock()
	sh = h.wb.SheetByName(sheetName)
	if sh == nil {
		return AIRetryCellResponse{}, fmt.Errorf("sheet %q not found", sheetName)
	}
	if curMeta, ok := h.websets.Cells[key]; ok && curMeta.ManualLocked && !req.Force {
		return AIRetryCellResponse{}, fmt.Errorf("cell %s is manually locked", key)
	}

	if res.Status == AICellFound || (res.Status == AICellNotFound && strings.TrimSpace(res.Value) != "") {
		setSheetCellScalar(sh, CellCoord{Row: rowIdx, Col: colIdx}, res.Value)
	}
	h.websets.Cells[key] = AICellMeta{
		Status:       res.Status,
		Source:       strings.TrimSpace(res.Source),
		Note:         strings.TrimSpace(res.Note),
		UpdatedAt:    now,
		ManualLocked: false,
	}

	h.wb.Recalculate()
	h.wb.Revision++
	h.wb.UpdatedAt = now
	if err := h.persistUnlocked(); err != nil {
		return AIRetryCellResponse{}, err
	}
	if err := h.persistWebsetsUnlocked(); err != nil {
		return AIRetryCellResponse{}, err
	}
	h.notifyMutatedUnlocked("ai-column-retry")

	return AIRetryCellResponse{
		OK:       true,
		Sheet:    sheetName,
		CellRef:  cellRef,
		Revision: h.wb.Revision,
		Row: AIColumnRowPreview{
			RowIdx:    rowIdx,
			RowNumber: rowIdx + 1,
			CellRef:   cellRef,
			Entity:    targetInput.Entity,
			Value:     res.Value,
			Status:    res.Status,
			Source:    res.Source,
			Note:      res.Note,
		},
		State: h.stateSnapshotUnlocked(),
	}, nil
}

func setSheetCellScalar(sh *Sheet, coord CellCoord, val string) {
	cell := sh.Cells[coord]
	if cell == nil {
		cell = &Cell{}
		sh.Cells[coord] = cell
	}
	cell.Formula = ""
	cell.Raw = StrVal(val)
	cell.Cached = cell.Raw
}

// markManualLocksForEditsUnlocked marks any manually edited cells that belong to a tracked
// AI research column (data rows >= 1) as ManualLocked=true so bulk Fill skips them.
func (h *Host) markManualLocksForEditsUnlocked(edits []map[string]any, actor string) {
	if len(h.websets.Columns) == 0 || actor == "ai-column" || actor == "ai-column-retry" {
		return
	}
	// Map sheetName(lower) -> colIdx -> true
	aiCols := map[string]map[int]bool{}
	for _, spec := range h.websets.Columns {
		idx, ok := ColNameToIndex(spec.ColLetter)
		if !ok {
			continue
		}
		sn := strings.ToLower(strings.TrimSpace(spec.Sheet))
		if aiCols[sn] == nil {
			aiCols[sn] = map[int]bool{}
		}
		aiCols[sn][idx] = true
	}
	now := time.Now().UTC().Format(time.RFC3339)
	dirty := false
	for _, ed := range edits {
		kind := strings.ToLower(strings.TrimSpace(asString(ed["kind"])))
		if kind != "writecells" && kind != "setcells" && kind != "setcell" {
			continue
		}
		sh := h.resolveSheetUnlocked(asString(ed["sheet"]))
		if sh == nil {
			continue
		}
		colMap := aiCols[strings.ToLower(sh.Name)]
		if len(colMap) == 0 {
			continue
		}
		topLeft := firstNonEmpty(asString(ed["topLeft"]), asString(ed["cell"]), asString(ed["ref"]), "A1")
		r0, c0, ok := ParseCellRef(topLeft)
		if !ok {
			continue
		}
		if rows, rok := as2DAnySlice(ed["rows"]); rok {
			for dr, row := range rows {
				r := r0 + dr
				if r < 1 {
					continue
				}
				for dc := range row {
					c := c0 + dc
					if !colMap[c] {
						continue
					}
					key := websetsCellKey(sh.Name, FormatCellRef(r, c))
					meta := h.websets.Cells[key]
					if meta.Status == "" {
						meta.Status = AICellFound
					}
					meta.ManualLocked = true
					meta.Note = firstNonEmpty(meta.Note, "用户手动修改已锁定")
					meta.UpdatedAt = now
					h.websets.Cells[key] = meta
					dirty = true
				}
			}
		} else if r0 >= 1 && colMap[c0] {
			key := websetsCellKey(sh.Name, FormatCellRef(r0, c0))
			meta := h.websets.Cells[key]
			if meta.Status == "" {
				meta.Status = AICellFound
			}
			meta.ManualLocked = true
			meta.Note = firstNonEmpty(meta.Note, "用户手动修改已锁定")
			meta.UpdatedAt = now
			h.websets.Cells[key] = meta
			dirty = true
		}
	}
	if dirty {
		_ = h.persistWebsetsUnlocked()
	}
}

// buildWorkbookWithSourcesSheetUnlocked clones the workbook and appends a clean `Sources` sheet
// listing every AI-researched cell's provenance without modifying Sheet 1 or disk workbook.xlsx.
func (h *Host) buildWorkbookWithSourcesSheetUnlocked() *Workbook {
	cp := h.wb.Clone()
	if len(h.websets.Cells) == 0 {
		return cp
	}
	srcSheet := cp.EnsureSheet("Sources")
	headers := []string{"Sheet", "Cell", "Column", "Status", "Value", "Source", "Note", "Locked", "UpdatedAt"}
	for c, hdr := range headers {
		srcSheet.Cells[CellCoord{Row: 0, Col: c}] = &Cell{
			Raw:    StrVal(hdr),
			Cached: StrVal(hdr),
			Style:  CellStyle{Bold: true},
		}
	}
	colHeaders := map[string]string{}
	for _, spec := range h.websets.Columns {
		colHeaders[strings.ToLower(spec.Sheet)+"!"+strings.ToUpper(spec.ColLetter)] = spec.Header
	}
	keys := make([]string, 0, len(h.websets.Cells))
	for k := range h.websets.Cells {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	row := 1
	for _, key := range keys {
		meta := h.websets.Cells[key]
		sheetName, cellRef, _ := strings.Cut(key, "!")
		colHeader := ""
		valStr := ""
		if sh := cp.SheetByName(sheetName); sh != nil {
			if rIdx, cIdx, ok := ParseCellRef(cellRef); ok {
				if cell := sh.Cells[CellCoord{Row: rIdx, Col: cIdx}]; cell != nil {
					valStr = cell.EffectiveValue().RawString()
				}
				colHeader = colHeaders[strings.ToLower(sheetName)+"!"+ColIndexToName(cIdx)]
			}
		}
		lockedStr := "false"
		if meta.ManualLocked {
			lockedStr = "true"
		}
		vals := []string{sheetName, cellRef, colHeader, meta.Status, valStr, meta.Source, meta.Note, lockedStr, meta.UpdatedAt}
		for c, v := range vals {
			srcSheet.Cells[CellCoord{Row: row, Col: c}] = &Cell{
				Raw:    StrVal(v),
				Cached: StrVal(v),
			}
		}
		row++
	}
	return cp
}

// ExportXLSXWithSources exports the workbook as `.xlsx` with a dedicated `Sources` provenance sheet
// (leaving Sheet 1 and canonical disk workbook.xlsx untouched).
func (h *Host) ExportXLSXWithSources() ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	wb := h.buildWorkbookWithSourcesSheetUnlocked()
	return WriteXLSXBytes(wb)
}

func (h *Host) serveAIColumnAPI(route string, w http.ResponseWriter, r *http.Request, v Viewer) (bool, string, error) {
	clean := strings.TrimPrefix(strings.TrimSpace(route), "/")
	writeJSON := func(status int, body any) {
		raw, _ := json.Marshal(body)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_, _ = w.Write(raw)
	}

	switch clean {
	case "api/ai-column/state", "_api/sheet/ai-column/state":
		writeJSON(http.StatusOK, map[string]any{
			"ok":      true,
			"websets": h.WebsetsSnapshot(),
		})
		return true, "", nil

	case "api/ai-column/preview", "_api/sheet/ai-column/preview":
		if r.Method != http.MethodPost {
			writeJSON(http.StatusMethodNotAllowed, map[string]any{"code": "invalid", "message": "POST only."})
			return true, "", nil
		}
		var req AIColumnRequest
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if json.Unmarshal(raw, &req) != nil {
			writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": "Invalid JSON body."})
			return true, "", nil
		}
		resp, err := h.PreviewAIColumn(r.Context(), req)
		if err != nil {
			writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": err.Error()})
			return true, "", nil
		}
		writeJSON(http.StatusOK, resp)
		return true, "", nil

	case "api/ai-column/fill", "_api/sheet/ai-column/fill":
		if r.Method != http.MethodPost {
			writeJSON(http.StatusMethodNotAllowed, map[string]any{"code": "invalid", "message": "POST only."})
			return true, "", nil
		}
		if !v.CanEdit {
			writeJSON(http.StatusForbidden, map[string]any{"code": "not_writer", "message": "只读模式下无法填充 AI 调研列。"})
			return true, "", nil
		}
		var req AIColumnRequest
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if json.Unmarshal(raw, &req) != nil {
			writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": "Invalid JSON body."})
			return true, "", nil
		}
		resp, err := h.FillAIColumn(r.Context(), req)
		if err != nil {
			writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": err.Error()})
			return true, "", nil
		}
		writeJSON(http.StatusOK, resp)
		return true, fmt.Sprintf("填充了 AI 调研列「%s」(%s)", resp.Header, resp.ColLetter), nil

	case "api/ai-column/retry", "_api/sheet/ai-column/retry":
		if r.Method != http.MethodPost {
			writeJSON(http.StatusMethodNotAllowed, map[string]any{"code": "invalid", "message": "POST only."})
			return true, "", nil
		}
		if !v.CanEdit {
			writeJSON(http.StatusForbidden, map[string]any{"code": "not_writer", "message": "只读模式下无法重查单元格。"})
			return true, "", nil
		}
		var req AIRetryCellRequest
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if json.Unmarshal(raw, &req) != nil {
			writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": "Invalid JSON body."})
			return true, "", nil
		}
		resp, err := h.RetryAICell(r.Context(), req)
		if err != nil {
			writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": err.Error()})
			return true, "", nil
		}
		writeJSON(http.StatusOK, resp)
		return true, fmt.Sprintf("重查了单元格 %s!%s", resp.Sheet, resp.CellRef), nil
	}

	return false, "", nil
}
