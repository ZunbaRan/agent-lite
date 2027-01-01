package sheetscore

import (
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

//go:embed sheets_ui/index.html
var embeddedEditorHTML string

// EditorHTML returns the self-owned Chinese 4-skin Canvas 2D + SVG Chart web editor HTML.
func EditorHTML() string {
	return composedEditorHTML
}

// Finding represents a validation error or warning produced by Check.
type Finding struct {
	File    string `json:"file"`
	Level   string `json:"level"` // "error" | "warning" | "info"
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

// Viewer describes who is reading or mutating a Sheet via HTTP/SSE endpoints.
type Viewer struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	CanEdit bool   `json:"canEdit"`
	IsOwner bool   `json:"isOwner"`
}

type storedEditLine struct {
	Revision int    `json:"revision"`
	V        int    `json:"v"`
	Base     int    `json:"base"`
	Ops      []any  `json:"ops,omitempty"`
	Edits    []any  `json:"edits,omitempty"`
	OpID     string `json:"opId,omitempty"`
	By       string `json:"by,omitempty"`
	At       string `json:"at,omitempty"`
}

// IsSheetsFolder reports whether absRoot contains the explicit `sheet/sheet.json` marker file.
func IsSheetsFolder(absRoot string) bool {
	if strings.TrimSpace(absRoot) == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(absRoot, filepath.FromSlash(MarkerRelPath)))
	return err == nil && !st.IsDir()
}

// ReadTitle extracts the workbook title from `sheet/sheet.json`.
func ReadTitle(absRoot string) string {
	raw, err := os.ReadFile(filepath.Join(absRoot, filepath.FromSlash(MarkerRelPath)))
	if err == nil {
		var m struct {
			Title string `json:"title"`
		}
		if json.Unmarshal(raw, &m) == nil && strings.TrimSpace(m.Title) != "" {
			return strings.TrimSpace(m.Title)
		}
	}
	base := filepath.Base(strings.TrimSpace(absRoot))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "未命名工作簿"
	}
	return base
}

// Scaffold initializes `<absRoot>/sheet/sheet.json` (valid UUID id, title, v: 2, revision: 1, charts: [])
// AND writes a valid `<absRoot>/workbook.xlsx` containing `Sheet1`.
func Scaffold(absRoot, title string) error {
	root, err := filepath.Abs(strings.TrimSpace(absRoot))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(root, "sheet"), 0o755); err != nil {
		return err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		base := filepath.Base(root)
		if base != "" && base != "." && base != string(filepath.Separator) {
			title = base
		} else {
			title = "未命名工作簿"
		}
	}

	wb := NewWorkbook(title)
	markerPath := filepath.Join(root, filepath.FromSlash(MarkerRelPath))
	if raw, rerr := os.ReadFile(markerPath); rerr == nil {
		var existing SheetManifest
		if json.Unmarshal(raw, &existing) == nil && isValidUUID(existing.ID) {
			wb.ID = existing.ID
			if strings.TrimSpace(existing.Title) != "" {
				wb.Title = strings.TrimSpace(existing.Title)
			}
			if existing.Revision >= 1 {
				wb.Revision = existing.Revision
			}
			if existing.CreatedAt != "" {
				wb.CreatedAt = existing.CreatedAt
			}
			if existing.Charts != nil {
				wb.Charts = existing.Charts
			}
		}
	}

	xlsxPath := filepath.Join(root, WorkbookRelPath)
	if _, serr := os.Stat(xlsxPath); errors.Is(serr, os.ErrNotExist) {
		if err := WriteXLSXFile(xlsxPath, wb); err != nil {
			return err
		}
	}

	manifest := SheetManifest{
		ID:        wb.ID,
		Title:     wb.Title,
		V:         2,
		Revision:  wb.Revision,
		CreatedAt: wb.CreatedAt,
		UpdatedAt: wb.UpdatedAt,
		Charts:    nonNilCharts(wb.Charts),
	}
	rawManifest, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(markerPath, append(rawManifest, '\n'), 0o644)
}

// Check validates `sheet/sheet.json` (UUID id present) and `<absRoot>/workbook.xlsx`
// (valid OOXML zip with `xl/workbook.xml`, plus legacy `sheet/edits.jsonl` check only if `workbook.xlsx` is absent).
func Check(absRoot string) []Finding {
	findings := []Finding{}
	root, err := filepath.Abs(strings.TrimSpace(absRoot))
	if err != nil {
		return append(findings, Finding{
			File:    MarkerRelPath,
			Level:   "error",
			Message: fmt.Sprintf("Invalid root path: %v", err),
		})
	}

	markerPath := filepath.Join(root, filepath.FromSlash(MarkerRelPath))
	rawMarker, err := os.ReadFile(markerPath)
	if err != nil {
		findings = append(findings, Finding{
			File:    MarkerRelPath,
			Level:   "error",
			Message: "Missing sheet/sheet.json.",
		})
	} else {
		var m SheetManifest
		if jerr := json.Unmarshal(rawMarker, &m); jerr != nil {
			findings = append(findings, Finding{
				File:    MarkerRelPath,
				Level:   "error",
				Message: fmt.Sprintf("sheet/sheet.json is not valid JSON: %v", jerr),
			})
		} else if !isValidUUID(m.ID) {
			findings = append(findings, Finding{
				File:    MarkerRelPath,
				Level:   "error",
				Message: "sheet/sheet.json must contain a valid UUID id.",
			})
		}
	}

	xlsxPath := filepath.Join(root, WorkbookRelPath)
	if st, serr := os.Stat(xlsxPath); serr == nil && !st.IsDir() {
		if _, rerr := ReadXLSXFile(xlsxPath); rerr != nil {
			findings = append(findings, Finding{
				File:    WorkbookRelPath,
				Level:   "error",
				Message: fmt.Sprintf("Invalid workbook.xlsx OOXML archive: %v", rerr),
			})
		}
		return findings
	}

	// Legacy fallback check when workbook.xlsx is absent
	editsPath := filepath.Join(root, filepath.FromSlash(LegacyEditsRelPath))
	if rawEdits, rerr := os.ReadFile(editsPath); rerr == nil {
		rev := 0
		for idx, line := range strings.Split(string(rawEdits), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var obj map[string]any
			if json.Unmarshal([]byte(line), &obj) != nil {
				findings = append(findings, Finding{
					File:    LegacyEditsRelPath,
					Level:   "error",
					Line:    idx + 1,
					Message: fmt.Sprintf("Corrupt edit JSON at line %d.", idx+1),
				})
				break
			}
			if lineRev, hasRev := asInt(obj["revision"]); hasRev {
				if lineRev != rev+1 {
					findings = append(findings, Finding{
						File:    LegacyEditsRelPath,
						Level:   "error",
						Line:    idx + 1,
						Message: fmt.Sprintf("Corrupt edit revision %d at line %d (expected %d).", lineRev, idx+1, rev+1),
					})
					break
				}
				rev++
			}
		}
	} else {
		findings = append(findings, Finding{
			File:    WorkbookRelPath,
			Level:   "error",
			Message: "Missing workbook.xlsx.",
		})
	}

	return findings
}

// Host manages a Studio Sheets project rooted at absRoot with canonical `.xlsx` persistence.
type Host struct {
	mu          sync.Mutex
	root        string
	wb          *Workbook
	workbookGen uint64
	nextSheetID uint64
	sheetIDs    map[string]uint64
	onMutate    []func()
	onFrame     func(map[string]any)
	recentOpIDs map[string]int
	peopleNames map[string]string
	versionName map[int]string
	websets     WebsetsState
	aiEval      AICellEvaluator
}

// NewHost opens or migrates a Studio Sheets folder rooted at absRoot.
// If `workbook.xlsx` does not exist yet (or only `sheet/edits.jsonl` exists),
// it seamlessly replays `sheet/edits.jsonl`, evaluates all formulas, and writes `workbook.xlsx` + `sheet/sheet.json`.
func NewHost(absRoot string, onMutate ...func()) (*Host, error) {
	root, err := filepath.Abs(strings.TrimSpace(absRoot))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(root, "sheet"), 0o755); err != nil {
		return nil, err
	}

	h := &Host{
		root:        root,
		workbookGen: 1,
		sheetIDs:    make(map[string]uint64),
		onMutate:    onMutate,
		recentOpIDs: make(map[string]int),
		peopleNames: map[string]string{"owner": "Owner"},
		versionName: make(map[int]string),
		websets:     emptyWebsetsState(),
	}
	if err := h.loadOrMigrateUnlocked(); err != nil {
		return nil, err
	}
	h.reinitSheetIDsUnlocked()
	h.loadWebsetsUnlocked()
	return h, nil
}

// SetFrameCallback registers an optional SSE/WebSocket frame emitter (`event: "sheet"`).
func (h *Host) SetFrameCallback(fn func(map[string]any)) {
	h.mu.Lock()
	h.onFrame = fn
	h.mu.Unlock()
}

// Close releases any host resources (no-op for pure-Go Host; kept for 100% caller compatibility).
func (h *Host) Close() {}

// Root returns the absolute folder path of the Studio Sheets project.
func (h *Host) Root() string {
	return h.root
}

// Title returns the workbook's human-readable title.
func (h *Host) Title() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wb.Title
}

// SetTitle updates and persists the workbook title.
func (h *Host) SetTitle(title string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := strings.TrimSpace(title)
	if t == "" || t == h.wb.Title {
		return nil
	}
	h.wb.Title = t
	h.wb.Revision++
	h.wb.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := h.persistUnlocked(); err != nil {
		return err
	}
	h.notifyMutatedUnlocked("owner")
	return nil
}

// Revision returns the workbook's current monotonic revision number.
func (h *Host) Revision() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wb.Revision
}

func (h *Host) loadOrMigrateUnlocked() error {
	markerPath := filepath.Join(h.root, filepath.FromSlash(MarkerRelPath))
	xlsxPath := filepath.Join(h.root, WorkbookRelPath)
	editsPath := filepath.Join(h.root, filepath.FromSlash(LegacyEditsRelPath))

	var manifest SheetManifest
	hasManifest := false
	if raw, err := os.ReadFile(markerPath); err == nil {
		if json.Unmarshal(raw, &manifest) == nil && strings.TrimSpace(manifest.ID) != "" {
			hasManifest = true
		}
	}
	if !isValidUUID(manifest.ID) {
		manifest.ID = newUUIDv4()
	}
	if strings.TrimSpace(manifest.Title) == "" {
		manifest.Title = ReadTitle(h.root)
	}
	if manifest.CreatedAt == "" {
		manifest.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if manifest.Revision < 1 {
		manifest.Revision = 1
	}

	// Load optional named versions
	if rawNames, nerr := os.ReadFile(filepath.Join(h.root, "sheet", "version-names.json")); nerr == nil {
		var m map[string]string
		if json.Unmarshal(rawNames, &m) == nil {
			for k, v := range m {
				if rev, err := strconv.Atoi(k); err == nil && v != "" {
					h.versionName[rev] = v
				}
			}
		}
	}

	if st, err := os.Stat(xlsxPath); err == nil && !st.IsDir() {
		wb, rerr := ReadXLSXFile(xlsxPath)
		if rerr != nil {
			return rerr
		}
		wb.ID = manifest.ID
		if strings.TrimSpace(manifest.Title) != "" {
			wb.Title = strings.TrimSpace(manifest.Title)
		} else if strings.TrimSpace(wb.Title) == "" {
			wb.Title = "未命名工作簿"
		}
		wb.Revision = manifest.Revision
		wb.CreatedAt = manifest.CreatedAt
		wb.UpdatedAt = manifest.UpdatedAt
		if wb.UpdatedAt == "" {
			wb.UpdatedAt = wb.CreatedAt
		}
		wb.Charts = nonNilCharts(manifest.Charts)
		wb.Recalculate()
		h.wb = wb
		if !hasManifest || manifest.V < 2 {
			return h.persistUnlocked()
		}
		return nil
	}

	// Seamless migration / recovery when workbook.xlsx does not exist yet
	wb := NewWorkbook(manifest.Title)
	wb.ID = manifest.ID
	wb.CreatedAt = manifest.CreatedAt
	wb.Revision = manifest.Revision
	wb.Charts = nonNilCharts(manifest.Charts)

	if rawEdits, err := os.ReadFile(editsPath); err == nil && len(bytesTrimSpace(rawEdits)) > 0 {
		replayed := replayEditsJSONL(wb, string(rawEdits))
		if replayed > wb.Revision {
			wb.Revision = replayed
		} else if replayed > 0 && wb.Revision < 2 {
			wb.Revision = replayed + 1
		}
	}

	if len(wb.Sheets) == 0 {
		wb.Sheets = []*Sheet{NewSheet("Sheet1")}
	}
	wb.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	wb.Recalculate()
	h.wb = wb
	return h.persistUnlocked()
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func nonNilCharts(c []ChartSpec) []ChartSpec {
	if c == nil {
		return []ChartSpec{}
	}
	return c
}

func (h *Host) persistUnlocked() error {
	xlsxPath := filepath.Join(h.root, WorkbookRelPath)
	if err := WriteXLSXFile(xlsxPath, h.wb); err != nil {
		return err
	}
	manifest := SheetManifest{
		ID:        h.wb.ID,
		Title:     h.wb.Title,
		V:         2,
		Revision:  h.wb.Revision,
		CreatedAt: h.wb.CreatedAt,
		UpdatedAt: h.wb.UpdatedAt,
		Charts:    nonNilCharts(h.wb.Charts),
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	markerPath := filepath.Join(h.root, filepath.FromSlash(MarkerRelPath))
	return writeFileAtomic(markerPath, append(raw, '\n'), 0o644)
}

func (h *Host) appendJournalUnlocked(base int, edits []map[string]any, opID, by string) {
	if len(edits) == 0 {
		return
	}
	ops := make([]any, len(edits))
	for i, e := range edits {
		ops[i] = e
	}
	rec := storedEditLine{
		Revision: h.wb.Revision,
		V:        2,
		Base:     base,
		Ops:      ops,
		OpID:     opID,
		By:       by,
		At:       h.wb.UpdatedAt,
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	editsPath := filepath.Join(h.root, filepath.FromSlash(LegacyEditsRelPath))
	_ = os.MkdirAll(filepath.Dir(editsPath), 0o755)
	f, err := os.OpenFile(editsPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}

func (h *Host) resetJournalFromWorkbookUnlocked(by string) {
	var ops []any
	for sIdx, sh := range h.wb.Sheets {
		if sIdx > 0 || sh.Name != "Sheet1" {
			ops = append(ops, map[string]any{"kind": "addSheet", "name": sh.Name})
		}
		maxR, maxC, hasAny := sh.ValueBounds()
		if hasAny {
			rows := make([][]any, maxR+1)
			for r := 0; r <= maxR; r++ {
				row := make([]any, maxC+1)
				for c := 0; c <= maxC; c++ {
					cell := sh.Cells[CellCoord{Row: r, Col: c}]
					if cell == nil {
						row[c] = nil
					} else if cell.Formula != "" {
						row[c] = cell.Formula
					} else {
						row[c] = cell.Raw.ToJSONAny()
					}
				}
				rows[r] = row
			}
			ops = append(ops, map[string]any{
				"kind":    "writeCells",
				"sheet":   sh.Name,
				"topLeft": "A1",
				"rows":    rows,
			})
		}
	}
	for _, ch := range h.wb.Charts {
		ops = append(ops, map[string]any{
			"kind":  "addChart",
			"id":    ch.ID,
			"sheet": ch.Sheet,
			"type":  ch.Type,
			"title": ch.Title,
			"range": ch.Range,
			"x":     ch.X,
			"y":     ch.Y,
			"w":     ch.W,
			"h":     ch.H,
		})
	}
	rec := storedEditLine{
		Revision: 1,
		V:        2,
		Base:     0,
		Ops:      ops,
		By:       by,
		At:       h.wb.UpdatedAt,
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	editsPath := filepath.Join(h.root, filepath.FromSlash(LegacyEditsRelPath))
	_ = writeFileAtomic(editsPath, append(line, '\n'), 0o644)
}

func (h *Host) notifyMutatedUnlocked(by string) {
	snap := h.stateSnapshotUnlocked()
	snap["by"] = by
	if h.onFrame != nil {
		h.onFrame(snap)
	}
	for _, fn := range h.onMutate {
		if fn != nil {
			fn()
		}
	}
}

// ---------- StateSnapshot & AgentRead ----------

// StateSnapshot returns the complete workbook snapshot (sheets, cells, styles, colWidths, freeze, charts).
func (h *Host) StateSnapshot() map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stateSnapshotUnlocked()
}

func (h *Host) stateSnapshotUnlocked() map[string]any {
	sheetsOut := make([]map[string]any, len(h.wb.Sheets))
	for i, sh := range h.wb.Sheets {
		sheetsOut[i] = serializeSheetFull(sh, i, h.wb.Charts)
	}
	return map[string]any{
		"phase":               "snapshot",
		"kind":                "state",
		"id":                  h.wb.ID,
		"workbookId":          h.wb.ID,
		"title":               h.wb.Title,
		"revision":            h.wb.Revision,
		"v":                   2,
		"newestFormatVersion": 2,
		"createdAt":           h.wb.CreatedAt,
		"updatedAt":           h.wb.UpdatedAt,
		"sheets":              sheetsOut,
		"charts":              nonNilCharts(h.wb.Charts),
		"websets":             cloneWebsetsState(h.websets),
	}
}

func serializeCellMapEntry(c *Cell) map[string]any {
	val := c.EffectiveValue()
	m := map[string]any{
		"v": val.ToJSONAny(),
		"t": val.TypeCode(),
	}
	if c.Formula != "" {
		m["f"] = c.Formula
	}
	if c.Style.NumFmt != "" && val.Kind == ValNumber {
		m["w"] = FormatCellValue(val, c.Style.NumFmt)
	} else if val.Kind != ValEmpty {
		m["w"] = val.RawString()
	}
	if !c.Style.IsZero() {
		m["s"] = c.Style
	}
	return m
}

func serializeSheetFull(sh *Sheet, idx int, allCharts []ChartSpec) map[string]any {
	maxR, maxC, hasAny := sh.Bounds()
	usedRange := "A1"
	rowCount, colCount := 0, 0
	if hasAny {
		usedRange = FormatRangeRef(0, 0, maxR, maxC)
		rowCount = maxR + 1
		colCount = maxC + 1
	}

	cellsMap := make(map[string]any, len(sh.Cells))
	nonEmptyCount := 0
	formulaCount := 0
	errorCount := 0
	for coord, cell := range sh.Cells {
		if cell == nil || cell.IsBlank() {
			continue
		}
		ref := FormatCellRef(coord.Row, coord.Col)
		cellsMap[ref] = serializeCellMapEntry(cell)
		val := cell.EffectiveValue()
		if val.Kind != ValEmpty || cell.Formula != "" {
			nonEmptyCount++
		}
		if cell.Formula != "" {
			formulaCount++
		}
		if val.Kind == ValError {
			errorCount++
		}
	}

	colWidths := map[string]float64{}
	for c, w := range sh.ColWidths {
		if w > 0 {
			colWidths[strconv.Itoa(c)] = w
		}
	}
	rowHeights := map[string]float64{}
	for r, hgt := range sh.RowHeights {
		if hgt > 0 {
			rowHeights[strconv.Itoa(r)] = hgt
		}
	}

	var sheetCharts []ChartSpec
	for _, ch := range allCharts {
		if strings.EqualFold(ch.Sheet, sh.Name) || (ch.Sheet == "" && idx == 0) {
			sheetCharts = append(sheetCharts, ch)
		}
	}
	if sheetCharts == nil {
		sheetCharts = []ChartSpec{}
	}

	return map[string]any{
		"name":          sh.Name,
		"index":         idx,
		"rowCount":      rowCount,
		"colCount":      colCount,
		"usedRange":     usedRange,
		"nonEmptyCells": nonEmptyCount,
		"formulaCells":  formulaCount,
		"errorCells":    errorCount,
		"frozenRows":    sh.FrozenRows,
		"frozenCols":    sh.FrozenCols,
		"colWidths":     colWidths,
		"rowHeights":    rowHeights,
		"cells":         cellsMap,
		"charts":        sheetCharts,
	}
}

func serializeSheetSummary(sh *Sheet, idx int, allCharts []ChartSpec) map[string]any {
	full := serializeSheetFull(sh, idx, allCharts)
	delete(full, "cells")
	return full
}

func (h *Host) sheetsSummaryUnlocked() []map[string]any {
	out := make([]map[string]any, len(h.wb.Sheets))
	for i, sh := range h.wb.Sheets {
		out[i] = serializeSheetSummary(sh, i, h.wb.Charts)
	}
	return out
}

func (h *Host) formulaErrorsUnlocked() []map[string]any {
	var errs []map[string]any
	for _, sh := range h.wb.Sheets {
		for coord, cell := range sh.Cells {
			if cell == nil {
				continue
			}
			val := cell.EffectiveValue()
			if val.Kind == ValError {
				errs = append(errs, map[string]any{
					"sheet":   sh.Name,
					"cell":    FormatCellRef(coord.Row, coord.Col),
					"error":   val.Str,
					"formula": cell.Formula,
				})
			}
		}
	}
	sort.Slice(errs, func(i, j int) bool {
		if errs[i]["sheet"] != errs[j]["sheet"] {
			return errs[i]["sheet"].(string) < errs[j]["sheet"].(string)
		}
		return errs[i]["cell"].(string) < errs[j]["cell"].(string)
	})
	if errs == nil {
		errs = []map[string]any{}
	}
	return errs
}

// AgentRead queries sheets overview, summaries, or cell ranges/formulas/charts.
func (h *Host) AgentRead(payload any, atRev *int) (map[string]any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	_ = atRev // canonical .xlsx stores latest state

	req := normalizeReadPayload(payload)
	kind, _ := req["kind"].(string)
	sheetArg, _ := req["sheet"].(string)
	rangeArg, _ := req["range"].(string)
	rangesSlice, hasRanges := asStringSlice(req["ranges"])

	if kind == "" {
		if rangeArg != "" || hasRanges || sheetArg != "" {
			kind = "readCells"
		} else {
			kind = "readSheets"
		}
	}

	switch kind {
	case "state", "snapshot", "full":
		return h.stateSnapshotUnlocked(), nil

	case "readSheets", "sheets", "summary":
		return map[string]any{
			"kind":     "sheets",
			"revision": h.wb.Revision,
			"title":    h.wb.Title,
			"sheets":   h.sheetsSummaryUnlocked(),
			"charts":   nonNilCharts(h.wb.Charts),
			"errors":   h.formulaErrorsUnlocked(),
		}, nil

	case "readCells", "readRange", "cells", "range", "readCellFormats":
		sh := h.wb.SheetByName(sheetArg)
		if sh == nil {
			return nil, fmt.Errorf("sheet %q not found", sheetArg)
		}
		if rangeArg == "" && hasRanges && len(rangesSlice) > 0 {
			rangeArg = rangesSlice[0]
		}
		// Allow "Sheet2!A1:C5" inside rangeArg when sheetArg was omitted
		if qSheet, local := SplitSheetQualifier(rangeArg); qSheet != "" {
			if target := h.wb.SheetByName(qSheet); target != nil {
				sh = target
			}
			rangeArg = local
		}

		maxR, maxC, hasAny := sh.Bounds()
		r1, c1, r2, c2 := 0, 0, maxR, maxC
		if strings.TrimSpace(rangeArg) != "" {
			pr1, pc1, pr2, pc2, ok := ParseRangeRef(rangeArg, maxR, maxC)
			if !ok {
				return nil, fmt.Errorf("invalid cell range %q", rangeArg)
			}
			r1, c1, r2, c2 = pr1, pc1, pr2, pc2
		} else if !hasAny {
			r1, c1, r2, c2 = 0, 0, 0, 0
		}

		res := readSheetRangeMap(sh, r1, c1, r2, c2, hasAny || strings.TrimSpace(rangeArg) != "")
		res["kind"] = "cells"
		res["revision"] = h.wb.Revision
		res["title"] = h.wb.Title
		res["charts"] = nonNilCharts(h.wb.Charts)
		res["sheets"] = h.sheetsSummaryUnlocked()

		if hasRanges && len(rangesSlice) > 1 {
			multi := map[string]any{}
			for _, rngStr := range rangesSlice {
				tSh := sh
				localRng := rngStr
				if qSheet, loc := SplitSheetQualifier(rngStr); qSheet != "" {
					if cand := h.wb.SheetByName(qSheet); cand != nil {
						tSh = cand
					}
					localRng = loc
				}
				mr, mc, mHas := tSh.Bounds()
				if rr1, cc1, rr2, cc2, rok := ParseRangeRef(localRng, mr, mc); rok {
					multi[rngStr] = readSheetRangeMap(tSh, rr1, cc1, rr2, cc2, mHas || true)
				}
			}
			res["ranges"] = multi
		}
		return res, nil

	default:
		// Graceful fallback to sheets summary + full state
		return map[string]any{
			"kind":     "sheets",
			"revision": h.wb.Revision,
			"title":    h.wb.Title,
			"sheets":   h.sheetsSummaryUnlocked(),
			"charts":   nonNilCharts(h.wb.Charts),
		}, nil
	}
}

func normalizeReadPayload(payload any) map[string]any {
	if payload == nil {
		return map[string]any{"kind": "readSheets"}
	}
	if s, ok := payload.(string); ok {
		s = strings.TrimSpace(s)
		if s == "" {
			return map[string]any{"kind": "readSheets"}
		}
		var m map[string]any
		if json.Unmarshal([]byte(s), &m) == nil && m != nil {
			return m
		}
		if strings.Contains(s, "!") || strings.Contains(s, ":") {
			return map[string]any{"kind": "readRange", "range": s}
		}
		return map[string]any{"kind": s}
	}
	if m, ok := asMap(payload); ok {
		return m
	}
	return map[string]any{"kind": "readSheets"}
}

func readSheetRangeMap(sh *Sheet, r1, c1, r2, c2 int, nonEmpty bool) map[string]any {
	if !nonEmpty {
		return map[string]any{
			"sheet":    sh.Name,
			"range":    "A1",
			"rows":     [][]any{},
			"values":   [][]any{},
			"formulas": [][]any{},
			"cells":    map[string]any{},
			"formats":  map[string]any{},
			"errors":   []any{},
		}
	}
	numRows := r2 - r1 + 1
	numCols := c2 - c1 + 1
	if numRows > 10000 {
		numRows = 10000
		r2 = r1 + numRows - 1
	}
	if numCols > 256 {
		numCols = 256
		c2 = c1 + numCols - 1
	}

	rows := make([][]any, numRows)
	formulas := make([][]any, numRows)
	cells := map[string]any{}
	formats := map[string]any{}
	var errs []map[string]any

	for dr := 0; dr < numRows; dr++ {
		r := r1 + dr
		valRow := make([]any, numCols)
		fRow := make([]any, numCols)
		for dc := 0; dc < numCols; dc++ {
			c := c1 + dc
			cell := sh.Cells[CellCoord{Row: r, Col: c}]
			if cell == nil || cell.IsBlank() {
				valRow[dc] = nil
				fRow[dc] = nil
				continue
			}
			ref := FormatCellRef(r, c)
			ev := cell.EffectiveValue()
			valRow[dc] = ev.ToJSONAny()
			if cell.Formula != "" {
				fRow[dc] = cell.Formula
			} else {
				fRow[dc] = nil
			}
			cells[ref] = serializeCellMapEntry(cell)
			if !cell.Style.IsZero() {
				formats[ref] = cell.Style
			}
			if ev.Kind == ValError {
				errs = append(errs, map[string]any{
					"cell":    ref,
					"error":   ev.Str,
					"formula": cell.Formula,
				})
			}
		}
		rows[dr] = valRow
		formulas[dr] = fRow
	}
	if errs == nil {
		errs = []map[string]any{}
	}
	return map[string]any{
		"sheet":    sh.Name,
		"range":    FormatRangeRef(r1, c1, r2, c2),
		"rows":     rows,
		"values":   rows,
		"formulas": formulas,
		"cells":    cells,
		"formats":  formats,
		"errors":   errs,
	}
}

// ---------- AgentUpdate & Structured Edit Application ----------

// AgentUpdate applies structured workbook edits, recalculates all formulas, and atomically persists `workbook.xlsx` + `sheet/sheet.json`.
func (h *Host) AgentUpdate(payload map[string]any) (map[string]any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.applyUpdateUnlocked(payload, "", "agent", false)
}

func (h *Host) applyUpdateUnlocked(payload map[string]any, opID, actor string, strictBase bool) (map[string]any, error) {
	if payload == nil {
		return nil, errors.New("empty update payload")
	}
	if opID != "" {
		if prevRev, exists := h.recentOpIDs[opID]; exists {
			return map[string]any{"kind": "saved", "revision": prevRev}, nil
		}
	}

	base, hasBase := asInt(payload["base"])
	if hasBase {
		if base == 0 && h.wb.Revision <= 1 && !strictBase {
			base = h.wb.Revision
		} else if base != h.wb.Revision {
			return nil, fmt.Errorf("baseIsNotTheRevision: sheet is at revision %d, not %d", h.wb.Revision, base)
		}
	} else {
		base = h.wb.Revision
	}

	edits, err := extractEditMaps(payload)
	if err != nil {
		return nil, err
	}
	if len(edits) == 0 {
		return map[string]any{
			"kind":           "saved",
			"revision":       h.wb.Revision,
			"changedNothing": []int{},
		}, nil
	}

	// Work on a clone so failed validation leaves live state clean
	draft := h.wb.Clone()
	var changedNothing []int
	var sheetMuts []sheetMetaMutation
	anyChanged := false

	for idx, ed := range edits {
		changed, aerr := applySingleEditTracked(draft, ed, &sheetMuts)
		if aerr != nil {
			return nil, fmt.Errorf("edit #%d (%v): %w", idx+1, ed["kind"], aerr)
		}
		if changed {
			anyChanged = true
		} else {
			changedNothing = append(changedNothing, idx)
		}
	}

	if !anyChanged {
		res := map[string]any{
			"kind":     "saved",
			"revision": h.wb.Revision,
			"title":    h.wb.Title,
		}
		if len(changedNothing) > 0 {
			res["changedNothing"] = changedNothing
		}
		return res, nil
	}

	draft.Recalculate()
	draft.Revision = h.wb.Revision + 1
	draft.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	h.wb = draft

	if err := h.persistUnlocked(); err != nil {
		return nil, err
	}
	h.applySheetMutationsToWebsetsUnlocked(sheetMuts)
	h.markManualLocksForEditsUnlocked(edits, actor)
	h.appendJournalUnlocked(base, edits, opID, actor)
	if opID != "" {
		h.recentOpIDs[opID] = h.wb.Revision
	}
	h.notifyMutatedUnlocked(actor)

	sheetNames := make([]string, len(h.wb.Sheets))
	for i, sh := range h.wb.Sheets {
		sheetNames[i] = sh.Name
	}
	res := map[string]any{
		"kind":     "saved",
		"revision": h.wb.Revision,
		"title":    h.wb.Title,
		"sheets":   sheetNames,
		"errors":   h.formulaErrorsUnlocked(),
	}
	if len(changedNothing) > 0 {
		res["changedNothing"] = changedNothing
	}
	return res, nil
}

func extractEditMaps(payload map[string]any) ([]map[string]any, error) {
	if rawEdits, hasEdits := payload["edits"]; hasEdits && rawEdits != nil {
		list, ok := asAnySlice(rawEdits)
		if !ok {
			return nil, errors.New("payload.edits must be an array")
		}
		out := make([]map[string]any, 0, len(list))
		for _, item := range list {
			m, mok := asMap(item)
			if !mok {
				return nil, errors.New("each edit in payload.edits must be an object")
			}
			out = append(out, m)
		}
		return out, nil
	}
	if rawOps, hasOps := payload["ops"]; hasOps && rawOps != nil {
		list, ok := asAnySlice(rawOps)
		if !ok {
			return nil, errors.New("payload.ops must be an array")
		}
		out := make([]map[string]any, 0, len(list))
		for _, item := range list {
			if m, mok := asMap(item); mok {
				out = append(out, m)
			}
		}
		return out, nil
	}
	if kind, _ := payload["kind"].(string); kind != "" && kind != "applyEdits" {
		return []map[string]any{payload}, nil
	}
	return nil, errors.New("payload.edits is required")
}

type sheetMetaMutation struct {
	kind    string // "add" | "rename" | "delete"
	oldName string
	newName string
}

func applySingleEdit(wb *Workbook, ed map[string]any) (bool, error) {
	return applySingleEditTracked(wb, ed, nil)
}

func applySingleEditTracked(wb *Workbook, ed map[string]any, muts *[]sheetMetaMutation) (bool, error) {
	kind, _ := ed["kind"].(string)
	if kind == "" {
		kind, _ = ed["op"].(string)
	}
	switch kind {
	case "setTitle":
		title := strings.TrimSpace(asString(ed["title"]))
		if title == "" || title == wb.Title {
			return false, nil
		}
		wb.Title = title
		return true, nil

	case "addSheet", "createSheet":
		name := strings.TrimSpace(firstNonEmpty(asString(ed["name"]), asString(ed["title"]), asString(ed["sheet"])))
		if name == "" {
			name = fmt.Sprintf("Sheet%d", len(wb.Sheets)+1)
		}
		if wb.SheetIndex(name) >= 0 {
			return false, nil
		}
		wb.Sheets = append(wb.Sheets, NewSheet(name))
		if muts != nil {
			*muts = append(*muts, sheetMetaMutation{kind: "add", newName: name})
		}
		return true, nil

	case "renameSheet":
		oldName := strings.TrimSpace(firstNonEmpty(asString(ed["sheet"]), asString(ed["oldName"]), asString(ed["from"])))
		newName := strings.TrimSpace(firstNonEmpty(asString(ed["name"]), asString(ed["newName"]), asString(ed["to"])))
		if newName == "" {
			return false, errors.New("renameSheet requires new name")
		}
		idx := wb.SheetIndex(oldName)
		if idx < 0 && oldName == "" && len(wb.Sheets) > 0 {
			idx = 0
		}
		if idx < 0 {
			return false, fmt.Errorf("sheet %q not found", oldName)
		}
		actualOld := wb.Sheets[idx].Name
		if actualOld == newName {
			return false, nil
		}
		if existing := wb.SheetIndex(newName); existing >= 0 && existing != idx {
			return false, fmt.Errorf("sheet %q already exists", newName)
		}
		wb.Sheets[idx].Name = newName
		// Update cross-sheet formulas and chart bindings
		for _, sh := range wb.Sheets {
			for _, cell := range sh.Cells {
				if cell != nil && cell.Formula != "" {
					cell.Formula = RewriteSheetRefsInFormula(cell.Formula, actualOld, newName)
				}
			}
		}
		for i := range wb.Charts {
			if strings.EqualFold(wb.Charts[i].Sheet, actualOld) {
				wb.Charts[i].Sheet = newName
			}
			wb.Charts[i].Range = strings.TrimPrefix(
				RewriteSheetRefsInFormula("="+wb.Charts[i].Range, actualOld, newName), "=",
			)
		}
		if muts != nil {
			*muts = append(*muts, sheetMetaMutation{kind: "rename", oldName: actualOld, newName: newName})
		}
		return true, nil

	case "deleteSheet", "removeSheet":
		target := strings.TrimSpace(firstNonEmpty(asString(ed["sheet"]), asString(ed["name"])))
		idx := wb.SheetIndex(target)
		if idx < 0 {
			return false, fmt.Errorf("sheet %q not found", target)
		}
		if len(wb.Sheets) <= 1 {
			return false, errors.New("cannot delete the last remaining worksheet")
		}
		removedName := wb.Sheets[idx].Name
		wb.Sheets = append(wb.Sheets[:idx], wb.Sheets[idx+1:]...)
		filteredCharts := wb.Charts[:0]
		for _, ch := range wb.Charts {
			if !strings.EqualFold(ch.Sheet, removedName) {
				filteredCharts = append(filteredCharts, ch)
			}
		}
		wb.Charts = filteredCharts
		if muts != nil {
			*muts = append(*muts, sheetMetaMutation{kind: "delete", oldName: removedName})
		}
		return true, nil

	case "writeCells", "putCells", "setCells":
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
		startR, startC, ok := ParseCellRef(topLeft)
		if !ok {
			return false, fmt.Errorf("invalid topLeft cell %q", topLeft)
		}
		sh := wb.EnsureSheet(sheetName)

		// Support both 2D `rows` array and map `cells: {"A1": val}`
		if cellsMap, hasMap := asMap(ed["cells"]); hasMap && len(cellsMap) > 0 {
			for ref, rawVal := range cellsMap {
				r, c, pok := ParseCellRef(ref)
				if !pok {
					continue
				}
				setCellValuePreservingStyle(sh, r, c, rawVal)
			}
			return true, nil
		}

		rows2D, ok := as2DAnySlice(ed["rows"])
		if !ok {
			for _, alias := range []string{"values", "data", "grid"} {
				if rows2D, ok = as2DAnySlice(ed[alias]); ok {
					break
				}
			}
		}
		if !ok {
			return false, errors.New("writeCells requires rows array")
		}
		for dr, row := range rows2D {
			for dc, val := range row {
				setCellValuePreservingStyle(sh, startR+dr, startC+dc, val)
			}
		}
		return true, nil

	case "setCell", "writeCell", "putCell":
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
			return false, fmt.Errorf("invalid cell reference %q", cellRef)
		}
		sh := wb.EnsureSheet(sheetName)
		_, hasFmtField := asMap(firstNonNil(ed["style"], ed["format"]))
		if fStr := strings.TrimSpace(firstNonEmpty(asString(ed["formula"]), asString(ed["f"]))); fStr != "" {
			if !strings.HasPrefix(fStr, "=") {
				fStr = "=" + fStr
			}
			setCellValuePreservingStyle(sh, r, c, fStr)
		} else if val, hasVal := lookupFirstMapKey(ed, "value", "v", "input", "raw", "text", "content", "val"); hasVal {
			setCellValuePreservingStyle(sh, r, c, val)
		} else if !hasFmtField {
			setCellValuePreservingStyle(sh, r, c, nil)
		}
		if fmtMap, hasFmt := asMap(firstNonNil(ed["style"], ed["format"])); hasFmt {
			coord := CellCoord{Row: r, Col: c}
			cur := sh.Cells[coord]
			if cur == nil {
				cur = &Cell{}
			}
			applyStylePatch(&cur.Style, fmtMap)
			if cur.IsBlank() {
				delete(sh.Cells, coord)
			} else {
				sh.Cells[coord] = cur
			}
		}
		return true, nil

	case "clearRange", "clearCells", "clear":
		sheetName := strings.TrimSpace(asString(ed["sheet"]))
		sh := wb.SheetByName(sheetName)
		if sh == nil {
			return false, fmt.Errorf("sheet %q not found", sheetName)
		}
		clearFormats, _ := ed["clearFormats"].(bool)
		if allFlag, _ := ed["all"].(bool); allFlag {
			clearFormats = true
		}
		ranges := collectRangesFromEdit(ed)
		if len(ranges) == 0 {
			return false, errors.New("clearRange requires range or ranges")
		}
		maxR, maxC, _ := sh.Bounds()
		for _, rngStr := range ranges {
			tSh := sh
			loc := rngStr
			if qSheet, l := SplitSheetQualifier(rngStr); qSheet != "" {
				if cand := wb.SheetByName(qSheet); cand != nil {
					tSh = cand
				}
				loc = l
			}
			r1, c1, r2, c2, ok := ParseRangeRef(loc, maxR, maxC)
			if !ok {
				return false, fmt.Errorf("invalid range %q", rngStr)
			}
			for r := r1; r <= r2; r++ {
				for c := c1; c <= c2; c++ {
					coord := CellCoord{Row: r, Col: c}
					if clearFormats {
						delete(tSh.Cells, coord)
					} else if existing := tSh.Cells[coord]; existing != nil {
						existing.Raw = EmptyVal()
						existing.Formula = ""
						existing.Cached = EmptyVal()
						if existing.IsBlank() {
							delete(tSh.Cells, coord)
						}
					}
				}
			}
		}
		return true, nil

	case "formatCells", "setNumberFormat", "styleCells":
		sheetName := strings.TrimSpace(asString(ed["sheet"]))
		sh := wb.EnsureSheet(sheetName)
		ranges := collectRangesFromEdit(ed)
		if len(ranges) == 0 {
			if cellRef := asString(ed["cell"]); cellRef != "" {
				ranges = []string{cellRef}
			} else {
				ranges = []string{"A1"}
			}
		}
		fmtPatch := map[string]any{}
		for k, v := range ed {
			if k != "kind" && k != "sheet" && k != "range" && k != "ranges" && k != "format" && k != "style" {
				fmtPatch[k] = v
			}
		}
		if kind == "setNumberFormat" {
			if nf, ok := ed["format"]; ok {
				fmtPatch["numFmt"] = nf
			}
		} else {
			if sub, ok := asMap(ed["format"]); ok {
				for k, v := range sub {
					fmtPatch[k] = v
				}
			}
			if sub, ok := asMap(ed["style"]); ok {
				for k, v := range sub {
					fmtPatch[k] = v
				}
			}
		}

		maxR, maxC, _ := sh.Bounds()
		for _, rngStr := range ranges {
			tSh := sh
			loc := rngStr
			if qSheet, l := SplitSheetQualifier(rngStr); qSheet != "" {
				tSh = wb.EnsureSheet(qSheet)
				loc = l
			}
			r1, c1, r2, c2, ok := ParseRangeRef(loc, maxR, maxC)
			if !ok {
				return false, fmt.Errorf("invalid formatCells range %q", rngStr)
			}
			if (r2-r1+1)*(c2-c1+1) > 100000 {
				r2 = min(r2, max(maxR, r1+200))
			}
			for r := r1; r <= r2; r++ {
				for c := c1; c <= c2; c++ {
					coord := CellCoord{Row: r, Col: c}
					cell := tSh.Cells[coord]
					if cell == nil {
						cell = &Cell{}
					}
					applyStylePatch(&cell.Style, fmtPatch)
					if cell.IsBlank() {
						delete(tSh.Cells, coord)
					} else {
						tSh.Cells[coord] = cell
					}
				}
			}
		}
		return true, nil

	case "setColWidth", "resizeColumn", "setColumnWidth":
		sheetName := strings.TrimSpace(asString(ed["sheet"]))
		sh := wb.EnsureSheet(sheetName)
		width, ok := asFloat(firstNonNil(ed["width"], ed["w"], ed["px"]))
		if !ok || width <= 0 {
			return false, errors.New("setColWidth requires positive width")
		}
		// Values < 45 without explicit px key represent Excel character widths
		if _, hasPx := ed["px"]; !hasPx && width < 45 && asString(ed["unit"]) != "px" {
			width = excelColWidthToPx(width)
		}
		width = math.Max(40, math.Min(1200, math.Round(width)))

		cols, cerr := resolveEditColumnIndices(ed, sh)
		if cerr != nil {
			return false, cerr
		}
		for _, c := range cols {
			sh.ColWidths[c] = width
		}
		return true, nil

	case "fitColumns", "autoFitColumns":
		sheetName := strings.TrimSpace(asString(ed["sheet"]))
		sh := wb.EnsureSheet(sheetName)
		cols, err := resolveEditColumnIndices(ed, sh)
		if err != nil || len(cols) == 0 {
			_, maxC, hasAny := sh.Bounds()
			if !hasAny {
				return false, nil
			}
			cols = make([]int, maxC+1)
			for i := 0; i <= maxC; i++ {
				cols[i] = i
			}
		}
		wb.Recalculate()
		for _, c := range cols {
			bestPx := 76.0
			for coord, cell := range sh.Cells {
				if coord.Col != c || cell == nil {
					continue
				}
				disp := FormatCellValue(cell.EffectiveValue(), cell.Style.NumFmt)
				if disp == "" {
					continue
				}
				// CJK characters count ~15px, ASCII ~8.2px + 22px cell padding
				w := estimateDisplayWidthPx(disp, cell.Style.Bold)
				if w > bestPx {
					bestPx = w
				}
			}
			if bestPx > 380 {
				bestPx = 380
			}
			sh.ColWidths[c] = math.Round(bestPx)
		}
		return true, nil

	case "setFreeze", "freezePanes":
		sheetName := strings.TrimSpace(asString(ed["sheet"]))
		sh := wb.EnsureSheet(sheetName)
		rows, _ := asInt(firstNonNil(ed["rows"], ed["frozenRows"], ed["row"]))
		cols, _ := asInt(firstNonNil(ed["cols"], ed["frozenCols"], ed["col"]))
		if rows < 0 {
			rows = 0
		}
		if cols < 0 {
			cols = 0
		}
		sh.FrozenRows = rows
		sh.FrozenCols = cols
		return true, nil

	case "addChart", "updateChart", "setChart":
		ced := ed
		for _, subKey := range []string{"chart", "spec", "config"} {
			if cm, ok := asMap(ed[subKey]); ok && len(cm) > 0 {
				merged := make(map[string]any, len(cm)+len(ed))
				for k, v := range cm {
					merged[k] = v
				}
				for k, v := range ed {
					merged[k] = v
				}
				ced = merged
				break
			}
		}
		id := strings.TrimSpace(asString(ced["id"]))
		if id == "" {
			id = randomShortID("chart_")
		}
		sheetName := strings.TrimSpace(asString(ced["sheet"]))
		if sheetName == "" && len(wb.Sheets) > 0 {
			sheetName = wb.Sheets[0].Name
		}
		chartType := strings.ToLower(strings.TrimSpace(firstNonEmpty(asString(ced["type"]), asString(ced["chartType"]))))
		switch chartType {
		case "line", "area":
			chartType = "line"
		case "pie", "donut", "doughnut":
			chartType = "pie"
		default:
			chartType = "bar"
		}
		rng := strings.TrimSpace(firstNonEmpty(asString(ced["range"]), asString(ced["dataRange"]), asString(ced["source"])))
		if rng == "" {
			sh := wb.EnsureSheet(sheetName)
			mr, mc, has := sh.ValueBounds()
			if has {
				rng = sh.Name + "!" + FormatRangeRef(0, 0, mr, mc)
			} else {
				rng = sh.Name + "!A1:D5"
			}
		} else if qSheet, _ := SplitSheetQualifier(rng); qSheet == "" {
			rng = sheetName + "!" + rng
		}
		title := strings.TrimSpace(asString(ced["title"]))

		offset := float64(len(wb.Charts) % 5)
		x := floatOrDefault(ced["x"], 460+offset*24)
		y := floatOrDefault(ced["y"], 36+offset*24)
		w := math.Max(220, floatOrDefault(ced["w"], floatOrDefault(ced["width"], 450)))
		h := math.Max(160, floatOrDefault(ced["h"], floatOrDefault(ced["height"], 285)))

		spec := ChartSpec{
			ID:    id,
			Sheet: sheetName,
			Type:  chartType,
			Title: title,
			Range: rng,
			X:     x,
			Y:     y,
			W:     w,
			H:     h,
		}
		for i := range wb.Charts {
			if wb.Charts[i].ID == id {
				// Partial update preserves unset coordinates/fields if omitted
				if _, hasT := ed["type"]; !hasT && ed["chartType"] == nil {
					spec.Type = wb.Charts[i].Type
				}
				if _, hasTi := ed["title"]; !hasTi {
					spec.Title = wb.Charts[i].Title
				}
				if _, hasR := ed["range"]; !hasR && ed["dataRange"] == nil {
					spec.Range = wb.Charts[i].Range
				}
				if _, hasX := ed["x"]; !hasX {
					spec.X = wb.Charts[i].X
				}
				if _, hasY := ed["y"]; !hasY {
					spec.Y = wb.Charts[i].Y
				}
				if _, hasW := ed["w"]; !hasW && ed["width"] == nil {
					spec.W = wb.Charts[i].W
				}
				if _, hasH := ed["h"]; !hasH && ed["height"] == nil {
					spec.H = wb.Charts[i].H
				}
				wb.Charts[i] = spec
				return true, nil
			}
		}
		wb.Charts = append(wb.Charts, spec)
		return true, nil

	case "deleteChart", "removeChart":
		id := strings.TrimSpace(firstNonEmpty(asString(ed["id"]), asString(ed["chartId"])))
		if id == "" {
			return false, errors.New("deleteChart requires id")
		}
		for i, ch := range wb.Charts {
			if ch.ID == id {
				wb.Charts = append(wb.Charts[:i], wb.Charts[i+1:]...)
				return true, nil
			}
		}
		return false, nil

	default:
		// Ignore harmless metadata ops like adoptTimeZone / setTimeZone during migration
		if kind == "adoptTimeZone" || kind == "setTimeZone" || kind == "" {
			return false, nil
		}
		return false, fmt.Errorf("unsupported sheet edit kind %q", kind)
	}
}

func setCellValuePreservingStyle(sh *Sheet, r, c int, val any) {
	if r < 0 || c < 0 {
		return
	}
	coord := CellCoord{Row: r, Col: c}
	var prevStyle CellStyle
	if existing := sh.Cells[coord]; existing != nil {
		prevStyle = existing.Style
	}
	// Accept structured cell object {"v": ..., "f": ..., "s": ...}
	if m, isObj := asMap(val); isObj {
		cell := &Cell{Style: prevStyle}
		if f := strings.TrimSpace(asString(m["f"])); f != "" {
			if !strings.HasPrefix(f, "=") {
				f = "=" + f
			}
			cell.Formula = f
		} else if f2 := strings.TrimSpace(asString(m["formula"])); f2 != "" {
			if !strings.HasPrefix(f2, "=") {
				f2 = "=" + f2
			}
			cell.Formula = f2
		} else if v, hasV := m["v"]; hasV {
			cell = ParseInputToCell(v, prevStyle)
		} else if v2, hasVal := m["value"]; hasVal {
			cell = ParseInputToCell(v2, prevStyle)
		}
		if sm, hasS := asMap(firstNonNil(m["s"], m["style"], m["format"])); hasS {
			applyStylePatch(&cell.Style, sm)
		}
		if cell.IsBlank() {
			delete(sh.Cells, coord)
		} else {
			sh.Cells[coord] = cell
		}
		return
	}

	cell := ParseInputToCell(val, prevStyle)
	if cell.IsBlank() {
		delete(sh.Cells, coord)
	} else {
		sh.Cells[coord] = cell
	}
}

func applyStylePatch(dst *CellStyle, patch map[string]any) {
	if dst == nil || patch == nil {
		return
	}
	if fontMap, ok := asMap(patch["font"]); ok {
		if b, bok := fontMap["bold"].(bool); bok {
			dst.Bold = b
		}
		if it, iok := fontMap["italic"].(bool); iok {
			dst.Italic = it
		}
		if u, uok := fontMap["underline"].(bool); uok {
			dst.Underline = u
		}
		if sz, sok := asFloat(firstNonNil(fontMap["size"], fontMap["fontSize"])); sok && sz >= 0 {
			dst.FontSize = sz
		}
		if col, hasCol := fontMap["color"]; hasCol {
			dst.FontColor = extractColorHex(col)
		}
	}
	if b, bok := patch["bold"].(bool); bok {
		dst.Bold = b
	}
	if it, iok := patch["italic"].(bool); iok {
		dst.Italic = it
	}
	if u, uok := patch["underline"].(bool); uok {
		dst.Underline = u
	}
	if sz, sok := asFloat(firstNonNil(patch["fontSize"], patch["size"])); sok && sz >= 0 {
		dst.FontSize = sz
	}
	for _, ck := range []string{"color", "fontColor", "textColor"} {
		if col, has := patch[ck]; has {
			dst.FontColor = extractColorHex(col)
		}
	}
	for _, fk := range []string{"bg", "bgColor", "fill", "fillColor", "background"} {
		if fill, has := patch[fk]; has {
			dst.FillColor = extractColorHex(fill)
		}
	}
	if alignMap, ok := asMap(patch["alignment"]); ok {
		if h := strings.ToLower(strings.TrimSpace(asString(alignMap["horizontal"]))); h != "" {
			if h == "left" || h == "center" || h == "right" {
				dst.Align = h
			} else if h == "none" || h == "general" {
				dst.Align = ""
			}
		}
	}
	for _, ak := range []string{"align", "horizontalAlign"} {
		if rawA, has := patch[ak]; has {
			a := strings.ToLower(strings.TrimSpace(asString(rawA)))
			if a == "left" || a == "center" || a == "right" {
				dst.Align = a
			} else if a == "" || a == "none" || a == "general" {
				dst.Align = ""
			}
		}
	}
	for _, nk := range []string{"numFmt", "numberFormat"} {
		if rawNF, has := patch[nk]; has {
			if rawNF == nil {
				dst.NumFmt = ""
			} else if s, sok := rawNF.(string); sok {
				if strings.EqualFold(strings.TrimSpace(s), "general") || strings.EqualFold(strings.TrimSpace(s), "none") {
					dst.NumFmt = ""
				} else {
					dst.NumFmt = strings.TrimSpace(s)
				}
			} else if m, mok := asMap(rawNF); mok {
				pat := strings.TrimSpace(firstNonEmpty(asString(m["pattern"]), asString(m["format"]), asString(m["code"])))
				if strings.EqualFold(pat, "general") {
					pat = ""
				}
				dst.NumFmt = pat
			}
		}
	}
}

var standardHuePalette = map[string]string{
	"gray":    "#edf0f4",
	"red":     "#fce8e6",
	"orange":  "#fdecc8",
	"yellow":  "#fef7cd",
	"green":   "#ddf3e4",
	"teal":    "#d7f4f2",
	"blue":    "#e3edfd",
	"purple":  "#ede7fb",
	"magenta": "#fbe5f2",
}

func extractColorHex(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		low := strings.ToLower(strings.TrimSpace(s))
		if low == "" || low == "none" || low == "transparent" || low == "clear" {
			return ""
		}
		if pal, pok := standardHuePalette[low]; pok {
			return pal
		}
		return NormalizeHexColor(s)
	}
	if m, ok := asMap(v); ok {
		kind := strings.ToLower(strings.TrimSpace(asString(m["kind"])))
		if kind == "none" {
			return ""
		}
		if hexS := asString(m["hex"]); hexS != "" {
			return NormalizeHexColor(hexS)
		}
		if colS := asString(m["color"]); colS != "" {
			return extractColorHex(colS)
		}
		if hue := strings.ToLower(strings.TrimSpace(asString(m["hue"]))); hue != "" {
			if pal, pok := standardHuePalette[hue]; pok {
				return pal
			}
		}
	}
	return ""
}

func collectRangesFromEdit(ed map[string]any) []string {
	if list, ok := asStringSlice(ed["ranges"]); ok && len(list) > 0 {
		return list
	}
	if list, ok := asStringSlice(ed["range"]); ok && len(list) > 0 {
		return list
	}
	if s := strings.TrimSpace(asString(ed["range"])); s != "" {
		return []string{s}
	}
	return nil
}

func resolveEditColumnIndices(ed map[string]any, sh *Sheet) ([]int, error) {
	if colInt, ok := asInt(firstNonNil(ed["col"], ed["column"])); ok && colInt >= 0 {
		return []int{colInt}, nil
	}
	colStr := strings.TrimSpace(firstNonEmpty(asString(ed["columns"]), asString(ed["col"]), asString(ed["column"]), asString(ed["range"])))
	if colStr == "" {
		return nil, errors.New("missing column specification")
	}
	if strings.Contains(colStr, ":") {
		maxR, maxC, _ := sh.Bounds()
		_, c1, _, c2, ok := ParseRangeRef(colStr, maxR, maxC)
		if !ok {
			return nil, fmt.Errorf("invalid column range %q", colStr)
		}
		out := make([]int, 0, c2-c1+1)
		for c := c1; c <= c2; c++ {
			out = append(out, c)
		}
		return out, nil
	}
	if idx, ok := ColNameToIndex(colStr); ok {
		return []int{idx}, nil
	}
	return nil, fmt.Errorf("invalid column %q", colStr)
}

func estimateDisplayWidthPx(s string, bold bool) float64 {
	px := 22.0
	for _, r := range s {
		if r > 0x2E80 {
			px += 14.5
		} else {
			px += 8.2
		}
	}
	if bold {
		px *= 1.07
	}
	return px
}

// ---------- Legacy `sheet/edits.jsonl` Replay ----------

func replayEditsJSONL(wb *Workbook, content string) int {
	maxRev := 0
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(line), &obj) != nil {
			continue
		}
		if rev, ok := asInt(obj["revision"]); ok && rev > maxRev {
			maxRev = rev
		}
		if edits, err := extractEditMaps(obj); err == nil {
			for _, ed := range edits {
				_, _ = applySingleEdit(wb, ed)
			}
			continue
		}
		_, _ = applySingleEdit(wb, obj)
	}
	return maxRev
}

// ---------- Export & Import (.xlsx / .csv) ----------

var unsafeFilenameCharsRe = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]+`)

func safeExportStem(name, fallback string) string {
	s := strings.TrimSpace(unsafeFilenameCharsRe.ReplaceAllString(name, "-"))
	s = strings.Trim(s, ". -")
	if s == "" {
		return fallback
	}
	return s
}

// ExportBytes serializes the workbook as `.xlsx` or a single sheet as `.csv`.
func (h *Host) ExportBytes(format, sheetName string) (fileName, contentType string, data []byte, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.exportBytesUnlocked(format, sheetName)
}

func (h *Host) exportBytesUnlocked(format, sheetName string) (string, string, []byte, error) {
	return h.exportBytesWithOptionsUnlocked(format, sheetName, len(h.websets.Cells) > 0)
}

// ExportBytesWithSources serializes the workbook as `.xlsx` (optionally including a `Sources` provenance sheet)
// or a single sheet as `.csv`.
func (h *Host) ExportBytesWithSources(format, sheetName string, includeSources bool) (fileName, contentType string, data []byte, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.exportBytesWithOptionsUnlocked(format, sheetName, includeSources)
}

func (h *Host) exportBytesWithOptionsUnlocked(format, sheetName string, includeSources bool) (string, string, []byte, error) {
	fmtNorm := strings.ToLower(strings.TrimSpace(format))
	if fmtNorm == "" {
		fmtNorm = "xlsx"
	}
	switch fmtNorm {
	case "xlsx":
		wbToExport := h.wb
		if includeSources && len(h.websets.Cells) > 0 {
			wbToExport = h.buildWorkbookWithSourcesSheetUnlocked()
		}
		raw, err := WriteXLSXBytes(wbToExport)
		if err != nil {
			return "", "", nil, err
		}
		fn := safeExportStem(h.wb.Title, "workbook") + ".xlsx"
		return fn, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", raw, nil

	case "csv":
		sh := h.wb.SheetByName(sheetName)
		if sh == nil {
			return "", "", nil, fmt.Errorf("sheet %q not found", sheetName)
		}
		raw, err := ExportSheetCSV(sh)
		if err != nil {
			return "", "", nil, err
		}
		fn := safeExportStem(sh.Name, "Sheet1") + ".csv"
		return fn, "text/csv; charset=utf-8", raw, nil

	default:
		return "", "", nil, fmt.Errorf("unsupported export format %q (expected xlsx or csv)", format)
	}
}

// AgentExport writes the workbook to `.xlsx` or `.csv` on disk (at `outFile` or `<root>/exports/<name>`).
func (h *Host) AgentExport(format, sheetName, outFile string) (string, error) {
	fileName, _, data, err := h.ExportBytes(format, sheetName)
	if err != nil {
		return "", err
	}
	dst := strings.TrimSpace(outFile)
	if dst == "" {
		dst = filepath.Join(h.root, "exports", fileName)
	} else if absDst, aerr := filepath.Abs(dst); aerr == nil {
		dst = absDst
	}
	if err := writeFileAtomic(dst, data, 0o644); err != nil {
		return "", err
	}
	return dst, nil
}

// ImportXLSX replaces the workbook's worksheets with those parsed from an OOXML `.xlsx` archive,
// recalculates all formulas, and persists `workbook.xlsx` + `sheet/sheet.json`.
func (h *Host) ImportXLSX(raw []byte) error {
	parsed, err := ReadXLSXBytes(raw)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	parsed.ID = h.wb.ID
	if strings.TrimSpace(parsed.Title) == "" || parsed.Title == "未命名工作簿" {
		parsed.Title = h.wb.Title
	}
	parsed.CreatedAt = h.wb.CreatedAt
	parsed.Revision = h.wb.Revision + 1
	parsed.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	parsed.Charts = []ChartSpec{}
	parsed.Recalculate()

	h.wb = parsed
	h.workbookGen++
	h.reinitSheetIDsUnlocked()
	h.websets = emptyWebsetsState()
	if err := h.persistUnlocked(); err != nil {
		return err
	}
	_ = h.persistWebsetsUnlocked()
	h.resetJournalFromWorkbookUnlocked("import")
	h.notifyMutatedUnlocked("import")
	return nil
}

// ImportCSV parses CSV bytes into `sheetName` (replacing that sheet or adding a new worksheet tab),
// recalculates all formulas, and persists `workbook.xlsx` + `sheet/sheet.json`.
func (h *Host) ImportCSV(sheetName string, raw []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	targetName := strings.TrimSpace(sheetName)
	if strings.HasSuffix(strings.ToLower(targetName), ".csv") {
		targetName = strings.TrimSuffix(targetName, filepath.Ext(targetName))
	}
	if utf8.RuneCountInString(targetName) > 31 {
		r := []rune(targetName)
		targetName = string(r[:31])
	}
	if targetName == "" {
		if len(h.wb.Sheets) > 0 {
			targetName = h.wb.Sheets[0].Name
		} else {
			targetName = "Sheet1"
		}
	}

	parsedSheet, err := ParseCSVToSheet(targetName, raw)
	if err != nil {
		return err
	}

	var replacedSheetName string
	if idx := h.wb.SheetIndex(targetName); idx >= 0 {
		replacedSheetName = h.wb.Sheets[idx].Name
		h.wb.Sheets[idx] = parsedSheet
	} else if len(h.wb.Sheets) == 1 && h.wb.Sheets[0].Name == "Sheet1" && len(h.wb.Sheets[0].Cells) == 0 {
		replacedSheetName = h.wb.Sheets[0].Name
		h.wb.Sheets[0] = parsedSheet
	} else {
		h.wb.Sheets = append(h.wb.Sheets, parsedSheet)
	}

	h.workbookGen++
	if replacedSheetName != "" {
		h.invalidateWebsetsForSheetUnlocked(replacedSheetName)
		delete(h.sheetIDs, strings.ToLower(strings.TrimSpace(replacedSheetName)))
	}
	h.allocateSheetIDUnlocked(parsedSheet.Name)

	h.wb.Recalculate()
	h.wb.Revision++
	h.wb.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := h.persistUnlocked(); err != nil {
		return err
	}
	_ = h.persistWebsetsUnlocked()
	h.resetJournalFromWorkbookUnlocked("import")
	h.notifyMutatedUnlocked("import")
	return nil
}

// ---------- Page HTTP / SSE Compatibility (`SnapshotFrames`, `PageRead`, `PageSend`, `PageWidget`, `ServeAPI`) ----------

// SnapshotFrames returns initial SSE/WS frames when a browser client connects to `_api/events`.
func (h *Host) SnapshotFrames(v Viewer) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	if v.Name != "" && v.ID != "" {
		h.peopleNames[v.ID] = v.Name
	}
	snap := h.stateSnapshotUnlocked()
	snap["viewer"] = map[string]any{
		"personId": v.ID,
		"name":     v.Name,
		"canEdit":  v.CanEdit,
		"isOwner":  v.IsOwner,
	}
	return []map[string]any{snap}
}

// PageRead handles `POST _api/sheet/read`.
func (h *Host) PageRead(req map[string]any, v Viewer) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	if v.Name != "" && v.ID != "" {
		h.peopleNames[v.ID] = v.Name
	}
	kind, _ := req["kind"].(string)
	switch kind {
	case "", "state", "snapshot":
		snap := h.stateSnapshotUnlocked()
		snap["viewer"] = map[string]any{
			"personId": v.ID,
			"name":     v.Name,
			"canEdit":  v.CanEdit,
			"isOwner":  v.IsOwner,
		}
		return snap

	case "sheets":
		return map[string]any{
			"kind":     "sheets",
			"revision": h.wb.Revision,
			"title":    h.wb.Title,
			"locale":   "zh-CN",
			"sheets":   h.sheetsSummaryUnlocked(),
			"charts":   nonNilCharts(h.wb.Charts),
		}

	case "export":
		format := asString(req["format"])
		sheetName := asString(req["sheet"])
		fn, ct, data, err := h.exportBytesUnlocked(format, sheetName)
		if err != nil {
			return map[string]any{"kind": "refused", "refusal": err.Error()}
		}
		return map[string]any{
			"kind":        "export",
			"fileName":    fn,
			"contentType": ct,
			"base64":      base64.StdEncoding.EncodeToString(data),
		}

	case "people":
		colors := []string{"#335CBD", "#D95926", "#146C38", "#8173E3", "#D55181", "#199E70"}
		var people []map[string]any
		i := 0
		keys := make([]string, 0, len(h.peopleNames))
		for k := range h.peopleNames {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, id := range keys {
			people = append(people, map[string]any{
				"personId": id,
				"name":     h.peopleNames[id],
				"color":    colors[i%len(colors)],
			})
			i++
		}
		return map[string]any{"kind": "people", "people": people}

	case "load", "loadAtRevision":
		return map[string]any{
			"kind":     "loadPage",
			"from":     0,
			"revision": h.wb.Revision,
			"v":        2,
			"ops":      []any{},
			"next":     nil,
		}

	case "versions", "namedVersions", "versionsWithChanges":
		row := map[string]any{
			"revision":      h.wb.Revision,
			"firstRevision": 1,
			"firstSeq":      1,
			"at":            h.wb.UpdatedAt,
			"authors":       []any{map[string]any{"personId": "owner", "isAgent": false}},
			"content":       map[string]any{"acts": []any{}},
		}
		if n := h.versionName[h.wb.Revision]; n != "" {
			row["name"] = n
		}
		if kind == "namedVersions" && row["name"] == nil {
			return map[string]any{"kind": kind, "rows": []any{}}
		}
		return map[string]any{"kind": kind, "rows": []any{row}}

	default:
		// Support readCells / readRange via PageRead too
		h.mu.Unlock()
		ans, err := h.AgentRead(req, nil)
		h.mu.Lock()
		if err != nil {
			return map[string]any{"kind": "refused", "refusal": err.Error()}
		}
		return ans
	}
}

// PageSend handles `POST _api/sheet/send`.
func (h *Host) PageSend(req map[string]any, v Viewer) map[string]any {
	if !v.CanEdit {
		return map[string]any{"kind": "refused", "refusal": "notWriter"}
	}
	kind, _ := req["kind"].(string)
	switch kind {
	case "setVersionName":
		h.mu.Lock()
		defer h.mu.Unlock()
		rev, ok := asInt(req["revision"])
		if !ok || rev < 1 || rev > h.wb.Revision {
			return map[string]any{"kind": "refused", "refusal": "unknownRevision"}
		}
		trimmed := strings.TrimSpace(asString(req["name"]))
		if trimmed == "" {
			delete(h.versionName, rev)
		} else {
			h.versionName[rev] = trimmed
		}
		out := map[string]string{}
		for k, val := range h.versionName {
			out[strconv.Itoa(k)] = val
		}
		if raw, err := json.MarshalIndent(out, "", "  "); err == nil {
			_ = writeFileAtomic(filepath.Join(h.root, "sheet", "version-names.json"), append(raw, '\n'), 0o644)
		}
		var retName any
		if trimmed != "" {
			retName = trimmed
		}
		return map[string]any{"kind": "versionNamed", "revision": rev, "name": retName}

	case "import":
		b64 := strings.TrimSpace(asString(req["base64"]))
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) == 0 {
			return map[string]any{"kind": "refused", "refusal": "invalidImportData"}
		}
		format := strings.ToLower(strings.TrimSpace(asString(req["format"])))
		name := strings.TrimSpace(asString(req["name"]))
		if format == "csv" || strings.HasSuffix(strings.ToLower(name), ".csv") {
			sheetTarget := firstNonEmpty(asString(req["sheet"]), name)
			if ierr := h.ImportCSV(sheetTarget, raw); ierr != nil {
				return map[string]any{"kind": "refused", "refusal": ierr.Error()}
			}
		} else {
			if ierr := h.ImportXLSX(raw); ierr != nil {
				return map[string]any{"kind": "refused", "refusal": ierr.Error()}
			}
		}
		return map[string]any{
			"kind":     "saved",
			"revision": h.Revision(),
			"state":    h.StateSnapshot(),
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	opID := strings.TrimSpace(asString(req["opId"]))
	actor := v.ID
	if actor == "" {
		actor = "owner"
	}
	res, err := h.applyUpdateUnlocked(req, opID, actor, false)
	if err != nil {
		refusal := err.Error()
		if strings.HasPrefix(refusal, "baseIsNotTheRevision") {
			refusal = "baseIsNotTheRevision"
		}
		return map[string]any{
			"kind":     "refused",
			"refusal":  refusal,
			"message":  err.Error(),
			"revision": h.wb.Revision,
		}
	}
	res["state"] = h.stateSnapshotUnlocked()
	return res
}

// PageWidget handles legacy `POST _api/sheet/widget` calls cleanly.
func (h *Host) PageWidget(req map[string]any, v Viewer) map[string]any {
	verb, _ := req["verb"].(string)
	if verb == "create" || verb == "delete" {
		if !v.CanEdit {
			return map[string]any{"kind": "refused", "refusal": "notWriter"}
		}
	}
	return map[string]any{"kind": "refused", "refusal": "nativeSvgChartsActive"}
}

// ServeAPI optionally serves all `_api/sheet/*` HTTP endpoints directly (`state`, `read`, `send`, `update`, `export`, `import`, `widget`).
func (h *Host) ServeAPI(route string, w http.ResponseWriter, r *http.Request, v Viewer) (handled bool, summary string, err error) {
	writeJSON := func(status int, body any) {
		raw, _ := json.Marshal(body)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_, _ = w.Write(raw)
	}

	switch route {
	case "_api/sheet/state":
		snap := h.StateSnapshot()
		snap["viewer"] = v
		writeJSON(http.StatusOK, snap)
		return true, "", nil

	case "_api/sheet/read":
		var req map[string]any
		if r.Body != nil {
			raw, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
			_ = json.Unmarshal(raw, &req)
		}
		if req == nil {
			req = map[string]any{}
		}
		writeJSON(http.StatusOK, h.PageRead(req, v))
		return true, "", nil

	case "_api/sheet/send", "_api/sheet/update":
		if r.Method != http.MethodPost {
			writeJSON(http.StatusMethodNotAllowed, map[string]any{"code": "invalid", "message": "POST only."})
			return true, "", nil
		}
		if !v.CanEdit {
			writeJSON(http.StatusForbidden, map[string]any{"code": "not_writer", "message": "当前为只读/仅批注模式，无法修改电子表格。"})
			return true, "", nil
		}
		raw, rerr := io.ReadAll(io.LimitReader(r.Body, 32<<20))
		if rerr != nil {
			writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": "Failed reading body."})
			return true, "", nil
		}
		var req map[string]any
		if json.Unmarshal(raw, &req) != nil {
			writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": "Invalid JSON body."})
			return true, "", nil
		}
		ans := h.PageSend(req, v)
		writeJSON(http.StatusOK, ans)
		return true, "更新了电子表格数据", nil

	case "_api/sheet/export":
		q := r.URL.Query()
		format := q.Get("format")
		sheetName := q.Get("sheet")
		var fn, ct string
		var data []byte
		var eerr error
		if srcParam := strings.TrimSpace(q.Get("sources")); srcParam != "" {
			inc := srcParam == "1" || strings.EqualFold(srcParam, "true")
			fn, ct, data, eerr = h.ExportBytesWithSources(format, sheetName, inc)
		} else {
			fn, ct, data, eerr = h.ExportBytes(format, sheetName)
		}
		if eerr != nil {
			writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": eerr.Error()})
			return true, "", nil
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, asciiFallbackName(fn)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return true, "", nil

	case "_api/sheet/import":
		if r.Method != http.MethodPost {
			writeJSON(http.StatusMethodNotAllowed, map[string]any{"code": "invalid", "message": "POST only."})
			return true, "", nil
		}
		if !v.CanEdit {
			writeJSON(http.StatusForbidden, map[string]any{"code": "not_writer", "message": "Only editors can import spreadsheet files."})
			return true, "", nil
		}
		raw, rerr := io.ReadAll(io.LimitReader(r.Body, 50<<20))
		if rerr != nil || len(raw) == 0 {
			writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": "Empty import payload."})
			return true, "", nil
		}
		q := r.URL.Query()
		name := strings.TrimSpace(q.Get("name"))
		format := strings.ToLower(strings.TrimSpace(q.Get("format")))
		sheetTarget := strings.TrimSpace(q.Get("sheet"))
		if format == "csv" || strings.HasSuffix(strings.ToLower(name), ".csv") {
			if sheetTarget == "" {
				sheetTarget = name
			}
			if ierr := h.ImportCSV(sheetTarget, raw); ierr != nil {
				writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": ierr.Error()})
				return true, "", nil
			}
		} else {
			if ierr := h.ImportXLSX(raw); ierr != nil {
				writeJSON(http.StatusBadRequest, map[string]any{"code": "invalid", "message": ierr.Error()})
				return true, "", nil
			}
		}
		writeJSON(http.StatusOK, map[string]any{
			"ok":       true,
			"revision": h.Revision(),
			"state":    h.StateSnapshot(),
		})
		return true, "导入了表格文件 " + name, nil

	case "_api/sheet/widget":
		var req map[string]any
		if r.Body != nil {
			raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			_ = json.Unmarshal(raw, &req)
		}
		writeJSON(http.StatusOK, h.PageWidget(req, v))
		return true, "", nil
	}

	if handled, summary, err := h.serveAIColumnAPI(route, w, r, v); handled {
		return true, summary, err
	}

	return false, "", nil
}

func asciiFallbackName(fn string) string {
	var sb strings.Builder
	for _, r := range fn {
		if r >= 0x20 && r <= 0x7e && r != '"' && r != '\\' {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('_')
		}
	}
	s := sb.String()
	if strings.Trim(s, "_.") == "" {
		if strings.HasSuffix(strings.ToLower(fn), ".csv") {
			return "sheet.csv"
		}
		return "workbook.xlsx"
	}
	return s
}

// ---------- Generic Type Conversion Helpers ----------

func asMap(v any) (map[string]any, bool) {
	if v == nil {
		return nil, false
	}
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Map && rv.Type().Key().Kind() == reflect.String {
		out := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			out[iter.Key().String()] = iter.Value().Interface()
		}
		return out, true
	}
	return nil, false
}

func asAnySlice(v any) ([]any, bool) {
	if v == nil {
		return nil, false
	}
	if s, ok := v.([]any); ok {
		return s, true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		out := make([]any, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			out[i] = rv.Index(i).Interface()
		}
		return out, true
	}
	return nil, false
}

func as2DAnySlice(v any) ([][]any, bool) {
	if v == nil {
		return nil, false
	}
	if s2, ok := v.([][]any); ok {
		return s2, true
	}
	outer, ok := asAnySlice(v)
	if !ok {
		return nil, false
	}
	out := make([][]any, len(outer))
	for i, row := range outer {
		if inner, iok := asAnySlice(row); iok {
			out[i] = inner
		} else {
			out[i] = []any{row}
		}
	}
	return out, true
}

func asStringSlice(v any) ([]string, bool) {
	if v == nil {
		return nil, false
	}
	if ss, ok := v.([]string); ok {
		return ss, true
	}
	list, ok := asAnySlice(v)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s := strings.TrimSpace(asString(item)); s != "" {
			out = append(out, s)
		}
	}
	return out, true
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case int32:
		return int(n), true
	case float64:
		return int(n), true
	case float32:
		return int(n), true
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	case string:
		i, err := strconv.Atoi(strings.TrimSpace(n))
		return i, err == nil
	default:
		return 0, false
	}
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case float32:
		f := float64(n)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func floatOrDefault(v any, def float64) float64 {
	if f, ok := asFloat(v); ok {
		return f
	}
	return def
}

func firstNonEmpty(vals ...string) string {
	for _, s := range vals {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func firstNonNil(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func lookupFirstMapKey(m map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v, true
		}
	}
	return nil, false
}

// ---------------------------------------------------------------------------
// Compact phone shell (< 768px, `?al_compact=1`, or __AGENTLITE_SET_COMPACT).
//
// The editor page is an embedded file, so the shell is spliced in here: its CSS
// goes right before <body> (after the injected theme CSS, so it wins on order)
// and its script goes inside the editor's own closure. That lets the shell call
// the editor's state, render and save functions directly, with no second copy.
// ---------------------------------------------------------------------------

var composedEditorHTML = composeCompactShell(embeddedEditorHTML)

// composeCompactShell returns page unchanged when it no longer has the expected
// shape, so a changed page loses the compact shell but keeps the desktop editor.
func composeCompactShell(page string) string {
	bodyAt := strings.Index(page, "<body>")
	scriptEnd := strings.LastIndex(page, "</script>")
	if bodyAt < 0 || scriptEnd < bodyAt {
		return page
	}
	closureEnd := strings.LastIndex(page[:scriptEnd], "})();")
	if closureEnd < bodyAt {
		return page
	}
	return page[:bodyAt] +
		"<style id=\"__al_compact_css__\">" + compactShellCSS + "</style>\n" +
		page[bodyAt:closureEnd] + compactShellJS + "\n" + page[closureEnd:]
}

// Raw strings below must stay free of backticks.
const compactShellCSS = `
.alc-ui{display:none}
html.al-compact .alc-ui{display:flex}
html.al-compact .alc-ui[hidden]{display:none}
html.al-compact .app{display:flex;flex-direction:column;height:100vh;height:100dvh}
.alc-ui,.alc-ui *{box-sizing:border-box}
.alc-bar{align-items:center;gap:6px;flex:none;min-height:46px;padding:6px 10px;background:var(--m3-surface);color:var(--m3-ink);z-index:30}
.alc-btn{display:inline-flex;align-items:center;justify-content:center;gap:4px;flex:none;height:32px;min-width:32px;padding:0 12px;border:0;border-radius:16px;background:var(--m3-container);color:var(--m3-ink);font:inherit;font-size:12.5px;font-weight:500;line-height:1;white-space:nowrap;cursor:pointer;touch-action:manipulation}
.alc-btn:hover:not(:disabled){background:var(--m3-high)}
.alc-btn:active:not(:disabled){transform:scale(.97)}
.alc-btn:focus-visible,.alc-in:focus-visible{outline:2px solid var(--m3-primary);outline-offset:1px}
.alc-btn:disabled{opacity:.4;cursor:not-allowed}
.alc-btn.pri,.alc-btn.pri:hover:not(:disabled){background:var(--m3-primary);color:var(--m3-on-primary)}
.alc-btn.ton,.alc-btn.ton:hover:not(:disabled),.alc-btn[aria-pressed="true"],.alc-btn[aria-pressed="true"]:hover{background:var(--m3-sec-container);color:var(--m3-on-sec-container);font-weight:600}
.alc-btn.bad{color:var(--reject)}
.alc-btn.bad.arm{background:var(--reject-bg);font-weight:600}
.alc-btn.ico{padding:0;width:32px}
.alc-grow{flex:1 1 auto;min-width:0}
.alc-trunc{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.alc-scrim{position:fixed;inset:0;z-index:940;flex-direction:column;justify-content:flex-end;background:rgba(16,18,24,.36)}
.alc-scrim.clear{background:none;pointer-events:none}
.alc-scrim.clear .alc-sheet{pointer-events:auto}
.alc-sheet{display:flex;flex-direction:column;width:100%;max-width:640px;max-height:78%;margin:0 auto;border-radius:22px 22px 0 0;background:var(--m3-low);color:var(--m3-ink);box-shadow:var(--m3-elev-3);animation:alcUp .22s var(--al-out,cubic-bezier(.16,1,.3,1)) both}
.alc-sheet.tall{height:78%}
.alc-head{display:flex;align-items:center;gap:8px;flex:none;padding:12px 12px 8px 18px}
.alc-head strong{flex:1 1 auto;min-width:0;font-size:14.5px;font-weight:600;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.alc-body{flex:1 1 auto;min-height:0;overflow-y:auto;overscroll-behavior:contain;display:flex;flex-direction:column;gap:14px;padding:4px 16px calc(18px + env(safe-area-inset-bottom,0px))}
.alc-body>*{flex:none}
.alc-foot{display:flex;align-items:center;gap:6px;flex:none;padding:8px 12px calc(10px + env(safe-area-inset-bottom,0px));background:var(--m3-low)}
.alc-sec{display:flex;flex-direction:column;gap:8px}
.alc-lab{font-size:11.5px;font-weight:600;color:var(--m3-ink-2)}
.alc-row{display:flex;align-items:center;flex-wrap:wrap;gap:6px}
.alc-in{width:100%;min-width:0;border:1px solid var(--m3-outline);border-radius:12px;background:var(--m3-lowest);color:var(--m3-ink);font:inherit;font-size:14px;line-height:1.45;padding:8px 12px;outline:none;user-select:text;-webkit-user-select:text}
.alc-in:focus{border-color:var(--m3-primary)}
.alc-in:read-only{color:var(--m3-ink-2)}
textarea.alc-in{display:block;resize:none;overflow:hidden}
.alc-hint{font-size:12px;line-height:1.5;color:var(--m3-ink-2)}
.alc-color{display:inline-flex;align-items:center;gap:7px;height:32px;padding:0 12px;border-radius:16px;background:var(--m3-container);font-size:12.5px;font-weight:500}
.alc-color input{width:20px;height:20px;padding:0;border:0;border-radius:50%;background:transparent}
@media (pointer:coarse){html.al-compact .alc-in{font-size:16px}}
@keyframes alcUp{from{transform:translateY(24px);opacity:0}to{transform:none;opacity:1}}
@media (prefers-reduced-motion:reduce){.alc-sheet{animation:none}}
html.al-compact aside.right-rail.lo-rail{position:fixed;top:auto;left:0;right:0;bottom:0;width:100%;height:56%;z-index:930;border-left:0;border-radius:22px 22px 0 0;box-shadow:var(--m3-elev-3)}
html.al-compact .lo-rail-resizer{display:none}
html.al-compact .toast,html.al-compact .toast.show{pointer-events:none!important}
html.al-compact header.topbar,html.al-compact #fmt-toolbar,html.al-compact .bottombar{display:none}
html.al-compact .workspace{flex:1 1 0;min-height:0}
html.al-compact .main-panel{margin:0;border-radius:0;border-top:1px solid var(--m3-line)}
html.al-compact .formulabar{flex:none;padding:0 10px 8px;gap:6px}
html.al-compact .addr-box{width:74px;padding:0 6px}
html.al-compact .fx-input-wrap{padding:0 10px}
html.al-compact #grid-canvas{touch-action:none}
html.al-compact .modal-card{max-height:86vh;overflow-y:auto;padding:18px}
html.al-compact .toast{top:92px;bottom:auto}
.alc-pick{flex:1 1 auto;min-width:0;height:32px;padding:0 28px 0 12px;border:0;border-radius:16px;font:inherit;font-size:13px;font-weight:600;color:var(--m3-ink);background-color:var(--m3-container);background-image:linear-gradient(45deg,transparent 50%,currentColor 50%),linear-gradient(135deg,currentColor 50%,transparent 50%);background-size:5px 5px,5px 5px;background-position:right 16px center,right 11px center;background-repeat:no-repeat;-webkit-appearance:none;appearance:none;text-overflow:ellipsis}
.alc-form{height:68%;max-height:68%}
.alc-form .alc-body{gap:12px}
.alc-rec{display:flex;flex-direction:column;gap:4px}
.alc-rec>span{display:flex;align-items:baseline;justify-content:space-between;gap:8px;font-size:12px;font-weight:500;color:var(--m3-ink-2)}
.alc-rec small{flex:none;font-size:11px;font-variant-numeric:tabular-nums;color:var(--m3-ink-2)}
.alc-rec.bad .alc-in{border-color:var(--reject)}
.alc-form .alc-foot .alc-btn{flex:1 1 0}
.alc-sw{width:28px;height:28px;padding:0;border-radius:50%;border:1px solid var(--m3-outline);cursor:pointer}
`

const compactShellJS = `
/* AgentLite compact phone shell. Lives inside the editor closure, so it drives the
   editor's own state, render and save functions instead of keeping a second copy. */
const alc = (() => {
  const root = document.documentElement;
  const listeners = [];
  const hasWidth = () => window.innerWidth > 0;
  let forced = /[?&]al_compact=1(?:&|$)/.test(location.search);
  let seenNarrow = hasWidth() && window.innerWidth < 768;
  let manual = null;
  let on = null;
  function apply() {
    const next = manual !== null ? manual : (forced || window.innerWidth < 768);
    if (next === on) return on;
    on = next;
    root.classList.toggle('al-compact', on);
    if (on) document.body.dataset.compact = '1';
    else delete document.body.dataset.compact;
    listeners.forEach((fn) => fn(on));
    return on;
  }
  window.addEventListener('resize', () => {
    if (hasWidth()) {
      if (window.innerWidth < 768) seenNarrow = true;
      else if (seenNarrow) forced = false;
    }
    apply();
  });
  window.__AGENTLITE_SET_COMPACT = function (value) {
    manual = value === null || value === undefined ? null : !!value;
    return apply();
  };
  function h(tag, props, ...kids) {
    const node = document.createElement(tag);
    for (const [key, value] of Object.entries(props || {})) {
      if (value === undefined || value === null || value === false) continue;
      if (key.startsWith('on')) node.addEventListener(key.slice(2), value);
      else if (key === 'class') node.className = value;
      else if (key in node && key !== 'list') node[key] = value;
      else node.setAttribute(key, value === true ? '' : value);
    }
    if (tag === 'button') node.type = 'button';
    node.append(...kids.flat().filter((kid) => kid !== null && kid !== undefined && kid !== false));
    return node;
  }
  const btn = (label, onclick, cls, props) => h('button', { class: 'alc-btn ' + (cls || ''), onclick, ...(props || {}) }, label);
  const section = (label, ...kids) => h('div', { class: 'alc-sec' }, h('div', { class: 'alc-lab' }, label), ...kids);
  let openSheet = null;
  function sheet(title, opts) {
    const heading = h('strong', {}, title);
    const actions = h('div', { class: 'alc-row' });
    const body = h('div', { class: 'alc-body' });
    const foot = h('div', { class: 'alc-foot', hidden: true });
    foot.style.display = 'none';
    const card = h('section', { class: 'alc-sheet ' + ((opts && opts.cls) || ''), role: 'dialog', 'aria-modal': opts && opts.modeless ? null : 'true', 'aria-label': title, tabIndex: -1 },
      h('div', { class: 'alc-head' }, heading, actions, btn('完成', () => api.close())), body, foot);
    const scrim = h('div', { class: 'alc-ui alc-scrim' + (opts && opts.modeless ? ' clear' : ''), hidden: true }, card);
    let returnTo = null;
    const api = {
      modeless: !!(opts && opts.modeless),
      heading, actions, body, foot, card,
      get isOpen() { return !scrim.hidden; },
      open() {
        if (openSheet && openSheet !== api) openSheet.close();
        if (!api.isOpen) returnTo = document.activeElement;
        openSheet = api;
        scrim.hidden = false;
        card.focus({ preventScroll: true });
        if (opts && opts.onOpen) opts.onOpen();
      },
      close() {
        if (!api.isOpen) return;
        if (scrim.contains(document.activeElement)) document.activeElement.blur();
        scrim.hidden = true;
        if (openSheet === api) openSheet = null;
        if (opts && opts.onClose) opts.onClose();
        if (returnTo && returnTo.isConnected) returnTo.focus({ preventScroll: true });
        returnTo = null;
      },
      showFoot(...kids) { foot.hidden = false; foot.style.display = ''; foot.replaceChildren(...kids); }
    };
    scrim.addEventListener('pointerdown', (e) => { if (e.target === scrim) { e.preventDefault(); api.close(); } });
    document.body.append(scrim);
    return api;
  }
  /* Keys typed in the shell must not reach canvas-level shortcuts such as Delete or arrows. */
  window.addEventListener('keydown', (e) => {
    if (!on || !openSheet || e.isComposing) return;
    if (e.key === 'Escape') { e.preventDefault(); e.stopImmediatePropagation(); openSheet.close(); return; }
    if (e.key === 'Tab' && !openSheet.modeless) {
      const items = [...openSheet.card.querySelectorAll('button,input,textarea,select')].filter((n) => !n.disabled && n.offsetParent);
      if (!items.length) return;
      const edge = e.shiftKey ? items[0] : items[items.length - 1];
      if (document.activeElement === edge || document.activeElement === openSheet.card && e.shiftKey) {
        e.preventDefault();
        (e.shiftKey ? items[items.length - 1] : items[0]).focus();
      }
    }
  }, true);
  /* One accidental tap must not remove content: the first tap arms, the second runs. */
  function confirmBtn(label, armed, run, cls) {
    let timer = 0;
    const node = btn(label, () => {
      if (timer) { clearTimeout(timer); reset(); run(); return; }
      node.classList.add('arm'); node.textContent = armed;
      timer = setTimeout(reset, 2600);
    }, 'bad ' + (cls || ''));
    function reset() { timer = 0; node.classList.remove('arm'); node.textContent = label; }
    return node;
  }
  function grow(area) {
    area.style.height = 'auto';
    area.style.height = Math.min(200, area.scrollHeight + 2) + 'px';
    area.style.overflowY = area.scrollHeight > 200 ? 'auto' : 'hidden';
  }
  const tap = (id) => { const n = document.getElementById(id); if (n) n.click(); };
  const hubBack = () => {
    const link = document.getElementById('__lo_hub_back_btn__');
    return link ? btn('返回工作台', () => link.click()) : null;
  };
  /* The rail may be open from a desktop visit; a phone card starts on the content instead.
     Only the class changes, so the saved desktop preference stays as it was. */
  function parkRail(rail, setOpen, isOpen, onPark) {
    let wasOpen = false;
    const sync = (compact) => {
      if (compact) { wasOpen = isOpen(); if (onPark) onPark(); else rail.classList.add('collapsed'); }
      else if (wasOpen) { wasOpen = false; setOpen(true); }
    };
    listeners.push(sync);
    if (on) sync(true);
  }
  listeners.push((compact) => { if (!compact && openSheet) openSheet.close(); });
  return { h, btn, section, sheet, confirmBtn, grow, tap, hubBack, parkRail, apply, onChange: (fn) => listeners.push(fn), get on() { return !!on; } };
})();
(() => {
  const { h, btn, section } = alc;
  /* ---- first column stays put on a phone; view only, never written to the workbook ---- */
  const wrapped = new WeakSet();
  const baseActive = activeSheet;
  activeSheet = function () {
    const sh = baseActive();
    if (!wrapped.has(sh)) {
      wrapped.add(sh);
      let real = sh.frozenCols;
      Object.defineProperty(sh, 'frozenCols', {
        enumerable: true, configurable: true,
        set(v) { real = v; },
        get() {
          if (!alc.on) return real;
          const room = Math.max(120, $('grid-stage').clientWidth - HEADER_W) * 0.62;
          let n = Math.max(1, Math.min(12, Number(real) || 0));
          while (n > 0 && colLeft(n) > room) n--;
          return n;
        }
      });
    }
    return sh;
  };
  /* ---- bars ---- */
  const picker = h('select', { class: 'alc-pick', 'aria-label': '切换工作表' });
  picker.addEventListener('change', () => {
    const tab = document.querySelector('#tabs-container .sheet-tab[data-sheet-idx="' + picker.value + '"]');
    if (tab) tab.click();
  });
  const addRow = btn('+ 行', () => openForm(lastRow() + 1), 'ton');
  const formBtn = btn('行表单', () => openForm(state.sel.ar), 'pri');
  document.querySelector('.app').prepend(h('div', { class: 'alc-ui alc-bar' },
    picker, addRow, formBtn, btn('更多', () => openMore())));
  function syncTabs() {
    picker.replaceChildren(...state.sheets.map((sh, i) => h('option', { value: String(i) }, sh.name)));
    picker.value = String(state.activeSheetIdx);
    addRow.disabled = !canEdit();
  }
  /* ---- record form ---- */
  const form = alc.sheet('行记录表单', { cls: 'alc-form' });
  const undoBtn = btn('撤销', () => void performUndo());
  const prevBtn = btn('‹ 上一行', () => step(-1));
  const nextBtn = btn('下一行 ›', () => step(1));
  form.showFoot(undoBtn, prevBtn, nextBtn);
  let fields = [];
  let formKey = '';
  let queue = Promise.resolve();
  const shown = (r, c) => { const cell = activeSheet().cells?.[cellRef(r, c)]; return cell ? String(formatDisplayCell(cell) ?? '') : ''; };
  function usage() {
    let last = -1;
    const cols = new Set();
    for (const [ref, cell] of Object.entries(activeSheet().cells || {})) {
      if (!cell || (!cell.f && (cell.v === null || cell.v === undefined || cell.v === ''))) continue;
      const at = parseCellAddr(ref);
      if (!at) continue;
      if (at.r > last) last = at.r;
      cols.add(at.c);
    }
    return { last, cols: [...cols].sort((a, b) => a - b) };
  }
  const lastRow = () => usage().last;
  function layout(r) {
    const used = usage();
    const titled = used.cols.filter((c) => shown(0, c).trim() !== '');
    const cols = titled.length ? used.cols.filter((c) => titled.includes(c) || rawCellInputString(r, c) !== '') : used.cols;
    return { last: used.last, hasHeader: titled.length > 0, cols: cols.length ? cols : [0, 1, 2] };
  }
  function commit(f) {
    const raw = f.input.value;
    if (raw === f.base) { f.dirty = false; return; }
    f.base = raw;
    f.dirty = true;
    const edit = { kind: 'writeCells', sheet: f.sheet, topLeft: cellRef(f.r, f.c), rows: [[coerceEditInputValue(raw)]] };
    /* One write at a time, so each carries the revision the previous one produced. */
    queue = queue.then(async () => {
      const ok = await applyEditsWithUndo([edit]);
      if (f.base !== raw) return;
      f.dirty = !ok;
      f.wrap.classList.toggle('bad', !ok);
      if (!ok) f.base = null;
      else refreshForm();
    }).catch((err) => { f.wrap.classList.add('bad'); f.base = null; showToast('保存失败：' + err.message); });
  }
  function select(r, c) {
    state.sel = { r1: r, c1: c, r2: r, c2: c, ar: r, ac: c };
    syncUIFromSelection();
    scheduleRender();
  }
  function buildForm(r, plan) {
    const sheet = activeSheet().name;
    fields = plan.cols.map((c, i) => {
      const name = (plan.hasHeader && shown(0, c).trim()) || colToName(c) + ' 列';
      const f = { sheet, r, c, base: '', dirty: false, wrap: null, input: null, note: h('small', {}) };
      f.input = h('textarea', { class: 'alc-in', rows: 1, spellcheck: false, readOnly: !canEdit(), 'aria-label': name });
      f.input.addEventListener('focus', () => { if (state.sel.ac !== c) select(r, c); });
      f.input.addEventListener('input', () => { f.dirty = true; alc.grow(f.input); });
      f.input.addEventListener('change', () => commit(f));
      f.input.addEventListener('keydown', (e) => {
        if (e.key !== 'Enter' || e.shiftKey || e.isComposing) return;
        e.preventDefault();
        const next = fields[i + 1];
        if (next) next.input.focus(); else f.input.blur();
      });
      f.wrap = h('label', { class: 'alc-rec' }, h('span', {}, name, f.note), f.input);
      return f;
    });
    form.body.replaceChildren(...fields.map((f) => f.wrap));
    form.body.scrollTop = 0;
  }
  function refreshForm() {
    if (!form.isOpen) return;
    const r = state.sel.ar;
    const plan = layout(r);
    const key = [activeSheet().name, r, canEdit(), plan.hasHeader, plan.cols.join(',')].join('|');
    if (key !== formKey) {
      /* A clear can drop a column from the plan; leave the form alone while someone is typing in this row. */
      const typing = form.body.contains(document.activeElement) && fields[0] && fields[0].r === r && fields[0].sheet === activeSheet().name;
      if (!typing) { formKey = key; buildForm(r, plan); }
    }
    fields.forEach((f) => {
      const cell = activeSheet().cells?.[cellRef(f.r, f.c)];
      f.note.textContent = (cell && cell.f ? '公式 = ' + shown(f.r, f.c) + ' · ' : '') + cellRef(f.r, f.c);
      if (f.dirty || f.input === document.activeElement) return;
      const raw = rawCellInputString(f.r, f.c);
      f.base = raw;
      f.wrap.classList.remove('bad');
      if (f.input.value !== raw || !f.input.style.height) { f.input.value = raw; alc.grow(f.input); }
    });
    const lead = fields[0] ? shown(r, fields[0].c) : '';
    form.heading.textContent = '第 ' + (r + 1) + ' 行' + (lead ? ' · ' + lead : r > plan.last ? ' · 新记录' : '');
    undoBtn.disabled = !canEdit() || state.undoStack.length === 0;
    prevBtn.disabled = r <= (plan.hasHeader ? 1 : 0);
    nextBtn.disabled = r >= TOTAL_ROWS - 1 || r > plan.last;
  }
  function showRow(r) {
    formKey = '';
    select(r, state.sel.ac);
    clampScroll(state.scrollX, rowTop(r) - frozenHeightPx());
    scheduleRender();
    refreshForm();
  }
  async function openForm(row) {
    if (state.editing) await commitEditing(0, 0);
    const plan = layout(Math.max(0, row));
    const fresh = row > plan.last;
    form.open();
    if (fresh) state.sel.ac = plan.cols[0];
    showRow(Math.min(TOTAL_ROWS - 1, Math.max(plan.hasHeader ? 1 : 0, row)));
    if (fresh && canEdit() && fields[0]) fields[0].input.focus();
  }
  function step(delta) {
    if (document.activeElement) document.activeElement.blur();
    showRow(state.sel.ar + delta);
  }
  /* ---- everything the desktop toolbars offer, one tap away ---- */
  const more = alc.sheet('格式与更多');
  function openMore() {
    const edit = canEdit();
    const go = (fn) => () => { more.close(); fn(); };
    const viaCell = (sel) => () => { document.querySelector(sel).click(); };
    const swatches = (id) => h('div', { class: 'alc-row' }, ...[...$(id).children].map((s) =>
      h('button', { class: 'alc-sw', style: 'background:' + s.style.background, title: s.title || '', 'aria-label': s.title || s.style.background, onclick: () => s.click() })));
    const title = h('input', { class: 'alc-in', value: $('wb-title-input').value, readOnly: !edit, 'aria-label': '工作簿标题' });
    title.addEventListener('change', () => { $('wb-title-input').value = title.value; $('wb-title-input').dispatchEvent(new Event('change', { bubbles: true })); });
    const tabAct = (name) => () => document.querySelector('#tabs-container [data-tab-' + name + '="' + state.activeSheetIdx + '"]').click();
    more.body.replaceChildren(
      ...(edit ? [
        section('选区 ' + $('addr-input').value + ' 的格式', h('div', { class: 'alc-row' },
          ...[...document.querySelectorAll('#fmt-toolbar [data-numfmt]')].map((b) => btn(b.textContent, () => b.click())),
          btn('+.00', viaCell('#dec-inc-btn'), '', { 'aria-label': '增加小数位' }), btn('-.0', viaCell('#dec-dec-btn'), '', { 'aria-label': '减少小数位' })),
          h('div', { class: 'alc-row' }, btn('粗体', viaCell('#bold-btn')), btn('斜体', viaCell('#italic-btn')),
            ...[...document.querySelectorAll('#fmt-toolbar [data-align]')].map((b) => btn(b.textContent, () => b.click())), btn('自适应列宽', viaCell('#autofit-btn')))),
        section('字色', swatches('text-swatches')), section('底色', swatches('fill-swatches')),
        section('编辑', h('div', { class: 'alc-row' }, btn('撤销', () => void performUndo(), '', { disabled: !state.undoStack.length }), btn('重做', () => void performRedo(), '', { disabled: !state.redoStack.length }), btn('插入图表', go(viaCell('#insert-chart-btn'))))),
        section('工作表', h('div', { class: 'alc-row' }, btn('新建工作表', go(viaCell('#add-sheet-btn'))), btn('重命名', go(tabAct('rename'))),
          state.sheets.length > 1 ? btn('删除当前表', go(tabAct('del')), 'bad') : null))
      ] : []),
      section('工作簿', title, h('div', { class: 'alc-row' },
        btn('评论', go(viaCell('#pin-comment-btn'))), btn('共享', go(viaCell('#share-btn'))), edit ? btn('导入', go(viaCell('#import-btn'))) : null,
        btn('导出 Excel', go(viaCell('#export-menu [data-export="xlsx"]'))), btn('导出 CSV', go(viaCell('#export-menu [data-export="csv"]'))), alc.hubBack())));
    more.open();
  }
  /* ---- finger scrolling: the grid is a canvas, so the browser has nothing to scroll ---- */
  let pan = null;
  $('grid-canvas').addEventListener('pointerdown', (e) => {
    pan = alc.on && e.pointerType === 'touch' ? { id: e.pointerId, x: e.clientX, y: e.clientY, sx: state.scrollX, sy: state.scrollY } : null;
  });
  $('grid-canvas').addEventListener('pointermove', (e) => {
    if (!pan || e.pointerId !== pan.id) return;
    clampScroll(pan.sx - (e.clientX - pan.x), pan.sy - (e.clientY - pan.y));
    scheduleRender();
  });
  ['pointerup', 'pointercancel'].forEach((name) => $('grid-canvas').addEventListener(name, () => { pan = null; }));
  /* ---- hooks ---- */
  const baseTabs = renderSheetTabs;
  renderSheetTabs = function () { baseTabs(); syncTabs(); };
  const baseSync = syncUIFromSelection;
  syncUIFromSelection = function () { baseSync(); refreshForm(); };
  const baseUndo = updateUndoButtons;
  updateUndoButtons = function () { baseUndo(); refreshForm(); };
  alc.parkRail($('right-rail'), setRightRailOpen, () => state.rightRailOpen, () => {
    state.rightRailOpen = false;
    $('right-rail').classList.add('collapsed');
  });
  alc.onChange((compact) => {
    /* Grid shortcuts listen on the stage, so hand focus back when the phone bars go away. */
    if (!compact && !state.editing) $('grid-stage').focus();
    syncTabs();
    clampScroll(state.scrollX, state.scrollY);
    scheduleRender();
  });
  alc.apply();
})();
`
