package sheetscore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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
	aiColumnMaxCols     = 104 // A..CZ (0..103)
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
	Overwrite bool   `json:"overwrite,omitempty"`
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
	OK              bool                 `json:"ok"`
	Sheet           string               `json:"sheet"`
	ColLetter       string               `json:"colLetter"`
	Header          string               `json:"header"`
	Revision        int                  `json:"revision"`
	FilledCount     int                  `json:"filledCount"`
	NotFoundCount   int                  `json:"notFoundCount"`
	FailedCount     int                  `json:"failedCount"`
	SkippedLocked   int                  `json:"skippedLocked"`
	SkippedConflict int                  `json:"skippedConflict,omitempty"`
	Rows            []AIColumnRowPreview `json:"rows"`
	State           map[string]any       `json:"state,omitempty"`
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

func (h *Host) reinitSheetIDsUnlocked() {
	if h.sheetIDs == nil {
		h.sheetIDs = make(map[string]uint64)
	}
	clear(h.sheetIDs)
	if h.wb == nil {
		return
	}
	for _, sh := range h.wb.Sheets {
		h.allocateSheetIDUnlocked(sh.Name)
	}
}

func (h *Host) allocateSheetIDUnlocked(sheetName string) uint64 {
	if h.sheetIDs == nil {
		h.sheetIDs = make(map[string]uint64)
	}
	h.nextSheetID++
	id := h.nextSheetID
	h.sheetIDs[strings.ToLower(strings.TrimSpace(sheetName))] = id
	return id
}

func (h *Host) sheetIDForUnlocked(sheetName string) uint64 {
	if h.sheetIDs == nil {
		h.sheetIDs = make(map[string]uint64)
	}
	key := strings.ToLower(strings.TrimSpace(sheetName))
	if id, ok := h.sheetIDs[key]; ok && id > 0 {
		return id
	}
	return h.allocateSheetIDUnlocked(sheetName)
}

func (h *Host) applySheetMutationsToWebsetsUnlocked(muts []sheetMetaMutation) {
	if len(muts) == 0 {
		return
	}
	dirty := false
	for _, m := range muts {
		switch m.kind {
		case "add":
			h.allocateSheetIDUnlocked(m.newName)

		case "rename":
			oldKey := strings.ToLower(strings.TrimSpace(m.oldName))
			newKey := strings.ToLower(strings.TrimSpace(m.newName))
			if id, ok := h.sheetIDs[oldKey]; ok {
				delete(h.sheetIDs, oldKey)
				h.sheetIDs[newKey] = id
			} else {
				h.allocateSheetIDUnlocked(m.newName)
			}
			for i := range h.websets.Columns {
				if strings.EqualFold(strings.TrimSpace(h.websets.Columns[i].Sheet), m.oldName) {
					h.websets.Columns[i].Sheet = m.newName
					dirty = true
				}
			}
			if len(h.websets.Cells) > 0 {
				nextCells := make(map[string]AICellMeta, len(h.websets.Cells))
				for k, v := range h.websets.Cells {
					sn, ref, hasSep := strings.Cut(k, "!")
					if hasSep && strings.EqualFold(strings.TrimSpace(sn), m.oldName) {
						nextCells[websetsCellKey(m.newName, ref)] = v
						dirty = true
					} else {
						nextCells[k] = v
					}
				}
				h.websets.Cells = nextCells
			}

		case "delete":
			delete(h.sheetIDs, strings.ToLower(strings.TrimSpace(m.oldName)))
			h.workbookGen++
			if h.invalidateWebsetsForSheetUnlocked(m.oldName) {
				dirty = true
			}
		}
	}
	if dirty {
		_ = h.persistWebsetsUnlocked()
	}
}

func (h *Host) invalidateWebsetsForSheetUnlocked(sheetName string) bool {
	target := strings.TrimSpace(sheetName)
	if target == "" {
		return false
	}
	changed := false
	if len(h.websets.Columns) > 0 {
		kept := h.websets.Columns[:0]
		for _, spec := range h.websets.Columns {
			if strings.EqualFold(strings.TrimSpace(spec.Sheet), target) {
				changed = true
				continue
			}
			kept = append(kept, spec)
		}
		h.websets.Columns = kept
	}
	for k := range h.websets.Cells {
		sn, _, hasSep := strings.Cut(k, "!")
		if hasSep && strings.EqualFold(strings.TrimSpace(sn), target) {
			delete(h.websets.Cells, k)
			changed = true
		}
	}
	return changed
}

func (h *Host) isTrackedAIColumnUnlocked(sheetName, colLetter string) bool {
	for _, spec := range h.websets.Columns {
		if strings.EqualFold(strings.TrimSpace(spec.Sheet), strings.TrimSpace(sheetName)) &&
			strings.EqualFold(strings.TrimSpace(spec.ColLetter), strings.TrimSpace(colLetter)) {
			return true
		}
	}
	return false
}

func sheetColumnHasAnyContent(sh *Sheet, colIdx int) bool {
	for coord, cell := range sh.Cells {
		if coord.Col != colIdx || cell == nil || cell.IsBlank() {
			continue
		}
		if cell.Formula != "" || strings.TrimSpace(cell.EffectiveValue().RawString()) != "" {
			return true
		}
	}
	return false
}

func (h *Host) checkAIColumnOccupancyUnlocked(sh *Sheet, colIdx int, colLetter string, overwrite bool) error {
	if overwrite || h.isTrackedAIColumnUnlocked(sh.Name, colLetter) {
		return nil
	}
	firstRow := -1
	for coord, cell := range sh.Cells {
		if coord.Col != colIdx || coord.Row < 1 || cell == nil || cell.IsBlank() {
			continue
		}
		if cell.Formula == "" && strings.TrimSpace(cell.EffectiveValue().RawString()) == "" {
			continue
		}
		key := websetsCellKey(sh.Name, FormatCellRef(coord.Row, coord.Col))
		if _, isAICell := h.websets.Cells[key]; isAICell {
			continue
		}
		if firstRow < 0 || coord.Row < firstRow {
			firstRow = coord.Row
		}
	}
	if firstRow >= 0 {
		ref := FormatCellRef(firstRow, colIdx)
		return fmt.Errorf("列 %s 已存在非 AI 数据单元格（如 %s），为避免覆盖原有数据已中止；请改选空列或显式开启覆盖（overwrite=true）", colLetter, ref)
	}
	return nil
}

func (h *Host) resolveAIColumnTargetUnlocked(sh *Sheet, colLetter, header string) (int, string, error) {
	colLetter = strings.ToUpper(strings.TrimSpace(colLetter))
	if colLetter != "" {
		idx, ok := ColNameToIndex(colLetter)
		if !ok || idx < 0 || idx >= aiColumnMaxCols {
			return 0, "", fmt.Errorf("invalid colLetter %q", colLetter)
		}
		return idx, ColIndexToName(idx), nil
	}
	// If header matches an existing AI column spec on this sheet, reuse that column.
	if hTrim := strings.TrimSpace(header); hTrim != "" {
		for _, spec := range h.websets.Columns {
			if strings.EqualFold(spec.Sheet, sh.Name) && strings.EqualFold(strings.TrimSpace(spec.Header), hTrim) {
				if idx, ok := ColNameToIndex(spec.ColLetter); ok && idx >= 0 && idx < aiColumnMaxCols {
					return idx, ColIndexToName(idx), nil
				}
			}
		}
	}
	// Otherwise choose the next empty column after current ValueBounds, falling back to any free column.
	_, maxC, hasVal := sh.ValueBounds()
	nextCol := 0
	if hasVal {
		nextCol = maxC + 1
	}
	if nextCol < aiColumnMaxCols {
		return nextCol, ColIndexToName(nextCol), nil
	}
	for c := 0; c < aiColumnMaxCols; c++ {
		cand := ColIndexToName(c)
		if !sheetColumnHasAnyContent(sh, c) && !h.isTrackedAIColumnUnlocked(sh.Name, cand) {
			return c, cand, nil
		}
	}
	return 0, "", errors.New("工作表已无空列，请先释放空列或手动指定列")
}

func hashSheetRowInput(sh *Sheet, rowIdx, targetCol int) string {
	cols := make([]int, 0, 8)
	for coord, cell := range sh.Cells {
		if coord.Row != rowIdx || coord.Col == targetCol || cell == nil || cell.IsBlank() {
			continue
		}
		cols = append(cols, coord.Col)
	}
	sort.Ints(cols)
	h := sha256.New()
	for _, c := range cols {
		cell := sh.Cells[CellCoord{Row: rowIdx, Col: c}]
		_, _ = io.WriteString(h, strconv.Itoa(c))
		_, _ = io.WriteString(h, "\x1f")
		_, _ = io.WriteString(h, cell.Formula)
		_, _ = io.WriteString(h, "\x1f")
		_, _ = io.WriteString(h, cell.EffectiveValue().RawString())
		_, _ = io.WriteString(h, "\x1e")
	}
	return hex.EncodeToString(h.Sum(nil))
}

func hashSheetCellValue(sh *Sheet, rowIdx, colIdx int) string {
	h := sha256.New()
	cell := sh.Cells[CellCoord{Row: rowIdx, Col: colIdx}]
	if cell == nil || cell.IsBlank() {
		_, _ = io.WriteString(h, "<empty>")
	} else {
		_, _ = io.WriteString(h, cell.Formula)
		_, _ = io.WriteString(h, "\x1f")
		_, _ = io.WriteString(h, cell.Raw.RawString())
		_, _ = io.WriteString(h, "\x1f")
		_, _ = io.WriteString(h, cell.EffectiveValue().RawString())
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (h *Host) upsertAIColumnSpecUnlocked(sheetName, colLetter, header, prompt, now string) {
	spec := AIColumnSpec{
		Sheet:     sheetName,
		ColLetter: colLetter,
		Header:    header,
		Prompt:    prompt,
		CreatedAt: now,
	}
	for i := range h.websets.Columns {
		if strings.EqualFold(h.websets.Columns[i].Sheet, sheetName) &&
			strings.EqualFold(h.websets.Columns[i].ColLetter, colLetter) {
			if h.websets.Columns[i].CreatedAt != "" {
				spec.CreatedAt = h.websets.Columns[i].CreatedAt
			}
			h.websets.Columns[i] = spec
			return
		}
	}
	h.websets.Columns = append(h.websets.Columns, spec)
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
// skips ManualLocked and stale/conflicting cells via CAS, writes results into the workbook,
// and persists sheet/websets.json.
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
	if err := h.checkAIColumnOccupancyUnlocked(sh, colIdx, colLetter, req.Overwrite); err != nil {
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
	sheetName := sh.Name
	startNow := time.Now().UTC().Format(time.RFC3339)

	// Register AIColumnSpec BEFORE launching concurrent workers so manual edits
	// landing during the first fill immediately acquire ManualLocked.
	h.upsertAIColumnSpecUnlocked(sheetName, colLetter, header, prompt, startNow)
	if err := h.persistWebsetsUnlocked(); err != nil {
		h.mu.Unlock()
		return AIColumnFillResponse{}, err
	}

	allInputs := collectDataRowInputs(sh, colIdx, colLetter, header, prompt)
	eval := h.evaluatorUnlocked()
	startGen := h.workbookGen
	startSheetID := h.sheetIDForUnlocked(sheetName)
	lockedKeys := make(map[string]AICellMeta, len(h.websets.Cells))
	for k, v := range h.websets.Cells {
		if v.ManualLocked {
			lockedKeys[k] = v
		}
	}
	rowHashes := make([]string, len(allInputs))
	destHashes := make([]string, len(allInputs))
	for i, in := range allInputs {
		rowHashes[i] = hashSheetRowInput(sh, in.RowIdx, colIdx)
		destHashes[i] = hashSheetCellValue(sh, in.RowIdx, colIdx)
	}
	h.mu.Unlock()

	type rowOutcome struct {
		input    AICellEvalInput
		rowHash  string
		destHash string
		res      AICellEvalResult
		skipped  bool
		locked   bool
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
					outcomes[idx] = rowOutcome{
						input:    in,
						rowHash:  rowHashes[idx],
						destHash: destHashes[idx],
						skipped:  true,
						locked:   true,
					}
					continue
				}
				outcomes[idx] = rowOutcome{
					input:    in,
					rowHash:  rowHashes[idx],
					destHash: destHashes[idx],
					res:      runEvalSafe(ctx, eval, in),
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

	resp := AIColumnFillResponse{
		OK:        true,
		Sheet:     sheetName,
		ColLetter: colLetter,
		Header:    header,
		Rows:      make([]AIColumnRowPreview, 0, len(outcomes)),
	}

	sh = h.wb.SheetByName(sheetName)
	sheetReplaced := h.workbookGen != startGen || sh == nil || h.sheetIDForUnlocked(sh.Name) != startSheetID
	if sheetReplaced {
		for _, oc := range outcomes {
			ref := FormatCellRef(oc.input.RowIdx, colIdx)
			resp.SkippedConflict++
			resp.Rows = append(resp.Rows, AIColumnRowPreview{
				RowIdx:    oc.input.RowIdx,
				RowNumber: oc.input.RowIdx + 1,
				CellRef:   ref,
				Entity:    oc.input.Entity,
				Status:    AICellIdle,
				Note:      "工作簿或工作表在调研期间已被替换/删除，已跳过过期写入",
				Skipped:   true,
			})
		}
		resp.Revision = h.wb.Revision
		resp.State = h.stateSnapshotUnlocked()
		return resp, nil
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

	// Re-ensure AIColumnSpec stays registered.
	h.upsertAIColumnSpecUnlocked(sheetName, colLetter, header, prompt, now)

	for _, oc := range outcomes {
		ref := FormatCellRef(oc.input.RowIdx, colIdx)
		key := websetsCellKey(sheetName, ref)
		curVal := ""
		if c := sh.Cells[CellCoord{Row: oc.input.RowIdx, Col: colIdx}]; c != nil {
			curVal = c.EffectiveValue().RawString()
		}
		curMeta, hasCurMeta := h.websets.Cells[key]

		// Re-check manual lock under lock in case a manual edit landed during evaluation.
		if oc.locked || (hasCurMeta && curMeta.ManualLocked) {
			resp.SkippedLocked++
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

		// CAS check: row inputs and destination cell must still match pre-eval snapshots.
		if hashSheetRowInput(sh, oc.input.RowIdx, colIdx) != oc.rowHash {
			resp.SkippedConflict++
			resp.Rows = append(resp.Rows, AIColumnRowPreview{
				RowIdx:    oc.input.RowIdx,
				RowNumber: oc.input.RowIdx + 1,
				CellRef:   ref,
				Entity:    oc.input.Entity,
				Value:     curVal,
				Status:    curMeta.Status,
				Source:    curMeta.Source,
				Note:      "该行输入在调研期间已变更，已跳过过期写入",
				Skipped:   true,
			})
			continue
		}
		if hashSheetCellValue(sh, oc.input.RowIdx, colIdx) != oc.destHash {
			resp.SkippedConflict++
			resp.Rows = append(resp.Rows, AIColumnRowPreview{
				RowIdx:    oc.input.RowIdx,
				RowNumber: oc.input.RowIdx + 1,
				CellRef:   ref,
				Entity:    oc.input.Entity,
				Value:     curVal,
				Status:    curMeta.Status,
				Source:    curMeta.Source,
				Note:      "目标单元格在调研期间已被修改，已跳过过期写入",
				Skipped:   true,
			})
			continue
		}

		coord := CellCoord{Row: oc.input.RowIdx, Col: colIdx}
		switch oc.res.Status {
		case AICellFound:
			resp.FilledCount++
			setSheetCellScalar(sh, coord, oc.res.Value)
			h.websets.Cells[key] = AICellMeta{
				Status:       AICellFound,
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
				Status:    AICellFound,
				Source:    oc.res.Source,
				Note:      oc.res.Note,
			})

		case AICellNotFound:
			resp.NotFoundCount++
			clearSheetCellScalar(sh, coord)
			h.websets.Cells[key] = AICellMeta{
				Status:       AICellNotFound,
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
				Value:     "",
				Status:    AICellNotFound,
				Source:    oc.res.Source,
				Note:      oc.res.Note,
			})

		default:
			resp.FailedCount++
			// Preserve prior verified cell value and provenance on failure/cancel.
			if hasCurMeta && curMeta.Status == AICellFound {
				resp.Rows = append(resp.Rows, AIColumnRowPreview{
					RowIdx:    oc.input.RowIdx,
					RowNumber: oc.input.RowIdx + 1,
					CellRef:   ref,
					Entity:    oc.input.Entity,
					Value:     curVal,
					Status:    AICellFailed,
					Source:    curMeta.Source,
					Note:      oc.res.Note,
				})
			} else {
				h.websets.Cells[key] = AICellMeta{
					Status:       AICellFailed,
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
					Value:     "",
					Status:    AICellFailed,
					Source:    oc.res.Source,
					Note:      oc.res.Note,
				})
			}
		}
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
	startGen := h.workbookGen
	startSheetID := h.sheetIDForUnlocked(sheetName)
	rowHash := hashSheetRowInput(sh, rowIdx, colIdx)
	destHash := hashSheetCellValue(sh, rowIdx, colIdx)
	h.mu.Unlock()

	res := runEvalSafe(ctx, eval, *targetInput)
	now := time.Now().UTC().Format(time.RFC3339)

	h.mu.Lock()
	defer h.mu.Unlock()

	skipRetry := func(curVal string, curMeta AICellMeta, conflictNote string) AIRetryCellResponse {
		return AIRetryCellResponse{
			OK:       true,
			Sheet:    sheetName,
			CellRef:  cellRef,
			Revision: h.wb.Revision,
			Row: AIColumnRowPreview{
				RowIdx:       rowIdx,
				RowNumber:    rowIdx + 1,
				CellRef:      cellRef,
				Entity:       targetInput.Entity,
				Value:        curVal,
				Status:       curMeta.Status,
				Source:       curMeta.Source,
				Note:         conflictNote,
				ManualLocked: curMeta.ManualLocked,
				Skipped:      true,
			},
			State: h.stateSnapshotUnlocked(),
		}
	}

	sh = h.wb.SheetByName(sheetName)
	if h.workbookGen != startGen || sh == nil || h.sheetIDForUnlocked(sh.Name) != startSheetID {
		return skipRetry("", AICellMeta{Status: AICellIdle}, "工作簿或工作表在重查期间已被替换/删除，已跳过过期写入"), nil
	}
	curVal := ""
	if c := sh.Cells[CellCoord{Row: rowIdx, Col: colIdx}]; c != nil {
		curVal = c.EffectiveValue().RawString()
	}
	curMeta, hasCurMeta := h.websets.Cells[key]
	if hasCurMeta && curMeta.ManualLocked && !req.Force {
		return skipRetry(curVal, curMeta, "目标单元格在重查期间已被手动修改锁定，已跳过过期写入"), nil
	}
	if hashSheetRowInput(sh, rowIdx, colIdx) != rowHash {
		return skipRetry(curVal, curMeta, "该行输入在重查期间已变更，已跳过过期写入"), nil
	}
	if hashSheetCellValue(sh, rowIdx, colIdx) != destHash {
		return skipRetry(curVal, curMeta, "目标单元格在重查期间已被修改，已跳过过期写入"), nil
	}

	coord := CellCoord{Row: rowIdx, Col: colIdx}
	rowOut := AIColumnRowPreview{
		RowIdx:    rowIdx,
		RowNumber: rowIdx + 1,
		CellRef:   cellRef,
		Entity:    targetInput.Entity,
		Value:     res.Value,
		Status:    res.Status,
		Source:    res.Source,
		Note:      res.Note,
	}

	switch res.Status {
	case AICellFound:
		setSheetCellScalar(sh, coord, res.Value)
		h.websets.Cells[key] = AICellMeta{
			Status:       AICellFound,
			Source:       strings.TrimSpace(res.Source),
			Note:         strings.TrimSpace(res.Note),
			UpdatedAt:    now,
			ManualLocked: false,
		}
	case AICellNotFound:
		clearSheetCellScalar(sh, coord)
		rowOut.Value = ""
		h.websets.Cells[key] = AICellMeta{
			Status:       AICellNotFound,
			Source:       strings.TrimSpace(res.Source),
			Note:         strings.TrimSpace(res.Note),
			UpdatedAt:    now,
			ManualLocked: false,
		}
	default:
		// Preserve prior verified value & provenance on failed/canceled retry.
		if hasCurMeta && curMeta.Status == AICellFound {
			rowOut.Value = curVal
			rowOut.Source = curMeta.Source
			return AIRetryCellResponse{
				OK:       true,
				Sheet:    sheetName,
				CellRef:  cellRef,
				Revision: h.wb.Revision,
				Row:      rowOut,
				State:    h.stateSnapshotUnlocked(),
			}, nil
		}
		rowOut.Value = ""
		h.websets.Cells[key] = AICellMeta{
			Status:       AICellFailed,
			Source:       strings.TrimSpace(res.Source),
			Note:         strings.TrimSpace(res.Note),
			UpdatedAt:    now,
			ManualLocked: false,
		}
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
		Row:      rowOut,
		State:    h.stateSnapshotUnlocked(),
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

func clearSheetCellScalar(sh *Sheet, coord CellCoord) {
	cell := sh.Cells[coord]
	if cell == nil {
		return
	}
	cell.Formula = ""
	cell.Raw = EmptyVal()
	cell.Cached = EmptyVal()
	if cell.IsBlank() {
		delete(sh.Cells, coord)
	}
}

type editedCellTarget struct {
	sheetName string
	coord     CellCoord
}

// extractCellWriteTargets extracts all cell coordinates mutated by any supported cell-write
// edit alias (writeCells, putCells, setCells, setCell, writeCell, putCell; via "kind" or "op").
func (h *Host) extractCellWriteTargetsUnlocked(ed map[string]any) []editedCellTarget {
	kind := strings.ToLower(strings.TrimSpace(firstNonEmpty(asString(ed["kind"]), asString(ed["op"]))))
	switch kind {
	case "writecells", "putcells", "setcells":
		sheetName := strings.TrimSpace(asString(ed["sheet"]))
		topLeft := strings.TrimSpace(firstNonEmpty(asString(ed["topLeft"]), asString(ed["start"]), asString(ed["cell"]), asString(ed["range"])))
		if qSheet, loc := SplitSheetQualifier(topLeft); qSheet != "" {
			if sheetName == "" {
				sheetName = qSheet
			}
			topLeft = loc
		}
		if colon := strings.IndexByte(topLeft, ':'); colon > 0 {
			topLeft = topLeft[:colon]
		}
		if topLeft == "" {
			topLeft = "A1"
		}
		sh := h.resolveSheetUnlocked(sheetName)
		if sh == nil {
			return nil
		}
		if cellsMap, hasMap := asMap(ed["cells"]); hasMap && len(cellsMap) > 0 {
			out := make([]editedCellTarget, 0, len(cellsMap))
			for ref := range cellsMap {
				tSh := sh
				loc := ref
				if qSheet, l := SplitSheetQualifier(ref); qSheet != "" {
					if cand := h.wb.SheetByName(qSheet); cand != nil {
						tSh = cand
					}
					loc = l
				}
				if r, c, ok := ParseCellRef(loc); ok {
					out = append(out, editedCellTarget{sheetName: tSh.Name, coord: CellCoord{Row: r, Col: c}})
				}
			}
			return out
		}
		r0, c0, ok := ParseCellRef(topLeft)
		if !ok {
			return nil
		}
		rows2D, rok := as2DAnySlice(ed["rows"])
		if !rok {
			for _, alias := range []string{"values", "data", "grid"} {
				if rows2D, rok = as2DAnySlice(ed[alias]); rok {
					break
				}
			}
		}
		if !rok {
			return nil
		}
		out := make([]editedCellTarget, 0, len(rows2D))
		for dr, row := range rows2D {
			for dc := range row {
				out = append(out, editedCellTarget{sheetName: sh.Name, coord: CellCoord{Row: r0 + dr, Col: c0 + dc}})
			}
		}
		return out

	case "setcell", "writecell", "putcell":
		_, hasFmtField := asMap(firstNonNil(ed["style"], ed["format"]))
		hasFormula := strings.TrimSpace(firstNonEmpty(asString(ed["formula"]), asString(ed["f"]))) != ""
		_, hasVal := lookupFirstMapKey(ed, "value", "v", "input", "raw", "text", "content", "val")
		if hasFmtField && !hasFormula && !hasVal {
			return nil
		}
		sheetName := strings.TrimSpace(asString(ed["sheet"]))
		cellRef := strings.TrimSpace(firstNonEmpty(asString(ed["cell"]), asString(ed["addr"]), asString(ed["ref"]), asString(ed["a1"])))
		if qSheet, loc := SplitSheetQualifier(cellRef); qSheet != "" {
			if sheetName == "" {
				sheetName = qSheet
			}
			cellRef = loc
		}
		r, c, ok := ParseCellRef(cellRef)
		if !ok {
			if rr, rok := asInt(ed["row"]); rok {
				if cc, cok := asInt(ed["col"]); cok && rr >= 0 && cc >= 0 {
					r, c, ok = rr, cc, true
				}
			}
		}
		if !ok {
			return nil
		}
		sh := h.resolveSheetUnlocked(sheetName)
		if sh == nil {
			return nil
		}
		return []editedCellTarget{{sheetName: sh.Name, coord: CellCoord{Row: r, Col: c}}}

	default:
		return nil
	}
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
		for _, target := range h.extractCellWriteTargetsUnlocked(ed) {
			if target.coord.Row < 1 {
				continue
			}
			colMap := aiCols[strings.ToLower(strings.TrimSpace(target.sheetName))]
			if len(colMap) == 0 || !colMap[target.coord.Col] {
				continue
			}
			key := websetsCellKey(target.sheetName, FormatCellRef(target.coord.Row, target.coord.Col))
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

func allocateUniqueSourcesSheetName(wb *Workbook) string {
	if wb.SheetByName("Sources") == nil {
		return "Sources"
	}
	if wb.SheetByName("Sources (AI)") == nil {
		return "Sources (AI)"
	}
	for n := 2; ; n++ {
		cand := fmt.Sprintf("Sources (AI %d)", n)
		if wb.SheetByName(cand) == nil {
			return cand
		}
	}
}

// buildWorkbookWithSourcesSheetUnlocked clones the workbook and appends a clean unique `Sources` sheet
// listing every AI-researched cell's provenance without modifying Sheet 1, any existing user `Sources`
// sheet, or disk workbook.xlsx.
func (h *Host) buildWorkbookWithSourcesSheetUnlocked() *Workbook {
	cp := h.wb.Clone()
	if len(h.websets.Cells) == 0 {
		return cp
	}
	srcName := allocateUniqueSourcesSheetName(cp)
	srcSheet := NewSheet(srcName)
	cp.Sheets = append(cp.Sheets, srcSheet)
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
		if !v.IsOwner {
			writeJSON(http.StatusForbidden, map[string]any{"code": "not_granted", "message": "仅文档创建者可使用 AI 调研列。"})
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
		if !v.IsOwner {
			writeJSON(http.StatusForbidden, map[string]any{"code": "not_granted", "message": "仅文档创建者可使用 AI 调研列。"})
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
		if !v.IsOwner {
			writeJSON(http.StatusForbidden, map[string]any{"code": "not_granted", "message": "仅文档创建者可使用 AI 调研列。"})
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
