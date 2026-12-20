package sheetscore

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// MarkerRelPath is the JSON manifest marker identifying a Studio Sheets project.
	MarkerRelPath = "sheet/sheet.json"
	// WorkbookRelPath is the canonical Excel-compatible OOXML workbook at the artifact root.
	WorkbookRelPath = "workbook.xlsx"
	// LegacyEditsRelPath is the append-only edit journal for migration and recovery.
	LegacyEditsRelPath = "sheet/edits.jsonl"

	DefaultColWidthPx = 104
	DefaultRowHeight  = 24
)

// ValueKind represents the runtime/evaluated type of a spreadsheet cell.
type ValueKind uint8

const (
	ValEmpty ValueKind = iota
	ValNumber
	ValString
	ValBool
	ValError
)

// Value holds an evaluated spreadsheet scalar value.
type Value struct {
	Kind ValueKind
	Num  float64
	Str  string
	Bool bool
}

func EmptyVal() Value          { return Value{Kind: ValEmpty} }
func NumVal(n float64) Value   { return Value{Kind: ValNumber, Num: cleanFloat(n)} }
func StrVal(s string) Value    { return Value{Kind: ValString, Str: s} }
func BoolVal(b bool) Value     { return Value{Kind: ValBool, Bool: b} }
func ErrVal(code string) Value { return Value{Kind: ValError, Str: code} }

func cleanFloat(n float64) float64 {
	if n == 0 {
		return 0 // eliminate -0.0
	}
	return n
}

func (v Value) IsError() bool { return v.Kind == ValError }
func (v Value) IsEmpty() bool { return v.Kind == ValEmpty }

// ToJSONAny converts Value to a JSON-serializable primitive.
func (v Value) ToJSONAny() any {
	switch v.Kind {
	case ValEmpty:
		return nil
	case ValNumber:
		if math.IsNaN(v.Num) || math.IsInf(v.Num, 0) {
			return "#NUM!"
		}
		return v.Num
	case ValBool:
		return v.Bool
	case ValString, ValError:
		return v.Str
	default:
		return nil
	}
}

// RawString returns an unformatted string representation of Value.
func (v Value) RawString() string {
	switch v.Kind {
	case ValEmpty:
		return ""
	case ValNumber:
		if math.IsNaN(v.Num) || math.IsInf(v.Num, 0) {
			return "#NUM!"
		}
		return strconv.FormatFloat(v.Num, 'f', -1, 64)
	case ValBool:
		if v.Bool {
			return "TRUE"
		}
		return "FALSE"
	case ValString, ValError:
		return v.Str
	default:
		return ""
	}
}

// TypeCode returns a compact type tag ("n", "s", "b", "e", "").
func (v Value) TypeCode() string {
	switch v.Kind {
	case ValNumber:
		return "n"
	case ValString:
		return "s"
	case ValBool:
		return "b"
	case ValError:
		return "e"
	default:
		return ""
	}
}

// CellStyle stores visual and number formatting attributes for a cell.
type CellStyle struct {
	Bold      bool    `json:"bold,omitempty"`
	Italic    bool    `json:"italic,omitempty"`
	Underline bool    `json:"underline,omitempty"`
	FontSize  float64 `json:"fontSize,omitempty"`
	FontColor string  `json:"color,omitempty"`  // "#RRGGBB"
	FillColor string  `json:"bg,omitempty"`     // "#RRGGBB"
	Align     string  `json:"align,omitempty"`  // "left" | "center" | "right"
	NumFmt    string  `json:"numFmt,omitempty"` // e.g. "#,##0.00", "0.0%", "¥#,##0.00"
}

func (s CellStyle) IsZero() bool {
	return !s.Bold && !s.Italic && !s.Underline && s.FontSize == 0 &&
		s.FontColor == "" && s.FillColor == "" && s.Align == "" && s.NumFmt == ""
}

// CellCoord identifies a 0-based (Row, Col) cell within a worksheet.
type CellCoord struct {
	Row int
	Col int
}

// Cell holds raw input/formula, evaluated cached value, and styling.
type Cell struct {
	Raw     Value     // non-formula literal value
	Formula string    // starts with "=" when cell has a formula
	Cached  Value     // evaluated result (for formulas or literals)
	Style   CellStyle // formatting attributes
}

func (c *Cell) IsBlank() bool {
	if c == nil {
		return true
	}
	return c.Formula == "" && c.Raw.Kind == ValEmpty && c.Style.IsZero()
}

func (c *Cell) EffectiveValue() Value {
	if c == nil {
		return EmptyVal()
	}
	if c.Formula != "" {
		return c.Cached
	}
	return c.Raw
}

// ChartSpec describes a native SVG chart bound to a cell range.
type ChartSpec struct {
	ID    string  `json:"id"`
	Sheet string  `json:"sheet"`           // worksheet on which the chart is placed
	Type  string  `json:"type"`            // "bar" | "line" | "pie"
	Title string  `json:"title,omitempty"` // chart title
	Range string  `json:"range"`           // e.g. "Sheet1!A1:D5" or "A1:D5"
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
}

// Sheet represents one worksheet tab inside a Workbook.
type Sheet struct {
	Name       string              `json:"name"`
	Cells      map[CellCoord]*Cell `json:"-"`
	ColWidths  map[int]float64     `json:"colWidths,omitempty"` // 0-based col -> width in px
	RowHeights map[int]float64     `json:"rowHeights,omitempty"`
	FrozenRows int                 `json:"frozenRows,omitempty"`
	FrozenCols int                 `json:"frozenCols,omitempty"`
}

func NewSheet(name string) *Sheet {
	if strings.TrimSpace(name) == "" {
		name = "Sheet1"
	}
	return &Sheet{
		Name:       name,
		Cells:      make(map[CellCoord]*Cell),
		ColWidths:  make(map[int]float64),
		RowHeights: make(map[int]float64),
	}
}

func (sh *Sheet) Clone() *Sheet {
	cp := &Sheet{
		Name:       sh.Name,
		Cells:      make(map[CellCoord]*Cell, len(sh.Cells)),
		ColWidths:  make(map[int]float64, len(sh.ColWidths)),
		RowHeights: make(map[int]float64, len(sh.RowHeights)),
		FrozenRows: sh.FrozenRows,
		FrozenCols: sh.FrozenCols,
	}
	for k, c := range sh.Cells {
		if c != nil {
			cellCopy := *c
			cp.Cells[k] = &cellCopy
		}
	}
	for k, v := range sh.ColWidths {
		cp.ColWidths[k] = v
	}
	for k, v := range sh.RowHeights {
		cp.RowHeights[k] = v
	}
	return cp
}

// Bounds returns (maxRow, maxCol, hasAnyContent) using 0-based inclusive indices.
func (sh *Sheet) Bounds() (int, int, bool) {
	maxR, maxC := -1, -1
	for coord, c := range sh.Cells {
		if c == nil || (c.Formula == "" && c.Raw.Kind == ValEmpty && c.Style.IsZero()) {
			continue
		}
		if coord.Row > maxR {
			maxR = coord.Row
		}
		if coord.Col > maxC {
			maxC = coord.Col
		}
	}
	if maxR < 0 || maxC < 0 {
		return 0, 0, false
	}
	return maxR, maxC, true
}

// ValueBounds returns (maxRow, maxCol, hasValues) considering only non-empty values/formulas.
func (sh *Sheet) ValueBounds() (int, int, bool) {
	maxR, maxC := -1, -1
	for coord, c := range sh.Cells {
		if c == nil || (c.Formula == "" && c.Raw.Kind == ValEmpty) {
			continue
		}
		if coord.Row > maxR {
			maxR = coord.Row
		}
		if coord.Col > maxC {
			maxC = coord.Col
		}
	}
	if maxR < 0 || maxC < 0 {
		return 0, 0, false
	}
	return maxR, maxC, true
}

// Workbook holds multiple worksheets, charts, and workbook-level metadata.
type Workbook struct {
	ID        string      `json:"id"`
	Title     string      `json:"title"`
	Revision  int         `json:"revision"`
	CreatedAt string      `json:"createdAt"`
	UpdatedAt string      `json:"updatedAt"`
	Sheets    []*Sheet    `json:"-"`
	Charts    []ChartSpec `json:"charts"`
}

func NewWorkbook(title string) *Workbook {
	now := time.Now().UTC().Format(time.RFC3339)
	if strings.TrimSpace(title) == "" {
		title = "未命名工作簿"
	}
	return &Workbook{
		ID:        newUUIDv4(),
		Title:     strings.TrimSpace(title),
		Revision:  1,
		CreatedAt: now,
		UpdatedAt: now,
		Sheets:    []*Sheet{NewSheet("Sheet1")},
		Charts:    []ChartSpec{},
	}
}

func (wb *Workbook) Clone() *Workbook {
	cp := &Workbook{
		ID:        wb.ID,
		Title:     wb.Title,
		Revision:  wb.Revision,
		CreatedAt: wb.CreatedAt,
		UpdatedAt: wb.UpdatedAt,
		Sheets:    make([]*Sheet, len(wb.Sheets)),
		Charts:    make([]ChartSpec, len(wb.Charts)),
	}
	for i, sh := range wb.Sheets {
		cp.Sheets[i] = sh.Clone()
	}
	copy(cp.Charts, wb.Charts)
	return cp
}

func (wb *Workbook) SheetByName(name string) *Sheet {
	if len(wb.Sheets) == 0 {
		return nil
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return wb.Sheets[0]
	}
	for _, sh := range wb.Sheets {
		if sh.Name == trimmed {
			return sh
		}
	}
	for _, sh := range wb.Sheets {
		if strings.EqualFold(sh.Name, trimmed) {
			return sh
		}
	}
	return nil
}

func (wb *Workbook) SheetIndex(name string) int {
	trimmed := strings.TrimSpace(name)
	for i, sh := range wb.Sheets {
		if sh.Name == trimmed {
			return i
		}
	}
	for i, sh := range wb.Sheets {
		if strings.EqualFold(sh.Name, trimmed) {
			return i
		}
	}
	return -1
}

func (wb *Workbook) EnsureSheet(name string) *Sheet {
	if sh := wb.SheetByName(name); sh != nil {
		return sh
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		if len(wb.Sheets) > 0 {
			return wb.Sheets[0]
		}
		trimmed = "Sheet1"
	}
	sh := NewSheet(trimmed)
	wb.Sheets = append(wb.Sheets, sh)
	return sh
}

// SheetManifest is the on-disk schema of `sheet/sheet.json`.
type SheetManifest struct {
	ID        string      `json:"id"`
	Title     string      `json:"title"`
	V         int         `json:"v"`
	Revision  int         `json:"revision"`
	CreatedAt string      `json:"createdAt,omitempty"`
	UpdatedAt string      `json:"updatedAt,omitempty"`
	Charts    []ChartSpec `json:"charts"`
}

// ---------- UUID & Atomic File Helpers (100% stdlib) ----------

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func isValidUUID(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func randomShortID(prefix string) string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".sheets-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, dst)
}

// ---------- A1 Cell & Range Coordinate Helpers ----------

// ColIndexToName converts a 0-based column index to Excel letters (0 -> "A", 25 -> "Z", 26 -> "AA").
func ColIndexToName(col int) string {
	if col < 0 {
		return "A"
	}
	var buf [8]byte
	pos := len(buf)
	n := col + 1
	for n > 0 {
		rem := (n - 1) % 26
		pos--
		buf[pos] = byte('A' + rem)
		n = (n - 1) / 26
	}
	return string(buf[pos:])
}

// ColNameToIndex converts Excel column letters ("A", "Z", "AA") to a 0-based index.
func ColNameToIndex(name string) (int, bool) {
	name = strings.TrimSpace(strings.TrimPrefix(name, "$"))
	if name == "" {
		return 0, false
	}
	col := 0
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if ch >= 'a' && ch <= 'z' {
			ch = ch - 'a' + 'A'
		}
		if ch < 'A' || ch > 'Z' {
			return 0, false
		}
		col = col*26 + int(ch-'A'+1)
		if col > 16384 {
			return 0, false
		}
	}
	return col - 1, true
}

// FormatCellRef formats 0-based (row, col) into A1 notation (e.g. "B4").
func FormatCellRef(row, col int) string {
	return ColIndexToName(col) + strconv.Itoa(row+1)
}

// FormatRangeRef formats 0-based (r1, c1)-(r2, c2) into A1:B2 notation.
func FormatRangeRef(r1, c1, r2, c2 int) string {
	if r1 == r2 && c1 == c2 {
		return FormatCellRef(r1, c1)
	}
	return FormatCellRef(r1, c1) + ":" + FormatCellRef(r2, c2)
}

// ParseCellRef parses an A1 or $A$1 cell reference into 0-based (row, col).
func ParseCellRef(ref string) (row, col int, ok bool) {
	s := strings.TrimSpace(ref)
	if s == "" {
		return 0, 0, false
	}
	i := 0
	if i < len(s) && s[i] == '$' {
		i++
	}
	colStart := i
	for i < len(s) && ((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z')) {
		i++
	}
	if i == colStart {
		return 0, 0, false
	}
	colStr := s[colStart:i]
	if i < len(s) && s[i] == '$' {
		i++
	}
	if i >= len(s) {
		return 0, 0, false
	}
	rowStr := s[i:]
	for j := 0; j < len(rowStr); j++ {
		if rowStr[j] < '0' || rowStr[j] > '9' {
			return 0, 0, false
		}
	}
	rNum, err := strconv.Atoi(rowStr)
	if err != nil || rNum < 1 || rNum > 1048576 {
		return 0, 0, false
	}
	cIdx, cok := ColNameToIndex(colStr)
	if !cok {
		return 0, 0, false
	}
	return rNum - 1, cIdx, true
}

// SplitSheetQualifier splits "Sheet1!A1:B5" or "'Q1 Data'!B2" into ("Q1 Data", "B2").
// If there is no sheet qualifier, sheetName is "".
func SplitSheetQualifier(ref string) (sheetName, localRef string) {
	s := strings.TrimSpace(ref)
	if s == "" {
		return "", ""
	}
	if strings.HasPrefix(s, "'") {
		// Quoted sheet name: 'Q1 Data'!A1 or 'Bob''s Sheet'!A1
		var sb strings.Builder
		i := 1
		for i < len(s) {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					sb.WriteByte('\'')
					i += 2
					continue
				}
				i++
				break
			}
			sb.WriteByte(s[i])
			i++
		}
		if i < len(s) && s[i] == '!' {
			return sb.String(), strings.TrimSpace(s[i+1:])
		}
		return "", s
	}
	if bang := strings.IndexByte(s, '!'); bang > 0 {
		return strings.TrimSpace(s[:bang]), strings.TrimSpace(s[bang+1:])
	}
	return "", s
}

// ParseRangeRef parses "A1:D20", "$A$1:$D$20", "B4", "A:D", or "1:5" into 0-based inclusive (r1, c1, r2, c2).
// For full-column ("A:D") or full-row ("1:5") references, maxRowHint/maxColHint bound the upper index.
func ParseRangeRef(rng string, maxRowHint, maxColHint int) (r1, c1, r2, c2 int, ok bool) {
	_, local := SplitSheetQualifier(rng)
	local = strings.TrimSpace(local)
	if local == "" {
		return 0, 0, 0, 0, false
	}
	if maxRowHint < 0 {
		maxRowHint = 0
	}
	if maxColHint < 0 {
		maxColHint = 0
	}
	parts := strings.Split(local, ":")
	if len(parts) == 1 {
		r, c, pok := ParseCellRef(parts[0])
		if !pok {
			return 0, 0, 0, 0, false
		}
		return r, c, r, c, true
	}
	if len(parts) != 2 {
		return 0, 0, 0, 0, false
	}
	left := strings.TrimSpace(parts[0])
	right := strings.TrimSpace(parts[1])

	rA, cA, okA := ParseCellRef(left)
	rB, cB, okB := ParseCellRef(right)
	if okA && okB {
		if rA > rB {
			rA, rB = rB, rA
		}
		if cA > cB {
			cA, cB = cB, cA
		}
		return rA, cA, rB, cB, true
	}

	// Column-only range e.g. "A:D" or "$B:$B"
	if colA, cokA := ColNameToIndex(left); cokA {
		if colB, cokB := ColNameToIndex(right); cokB {
			if colA > colB {
				colA, colB = colB, colA
			}
			return 0, colA, maxRowHint, colB, true
		}
	}

	// Row-only range e.g. "1:4" or "$2:$10"
	rowLeft := strings.TrimPrefix(left, "$")
	rowRight := strings.TrimPrefix(right, "$")
	if rl, err1 := strconv.Atoi(rowLeft); err1 == nil && rl >= 1 {
		if rr, err2 := strconv.Atoi(rowRight); err2 == nil && rr >= 1 {
			if rl > rr {
				rl, rr = rr, rl
			}
			return rl - 1, 0, rr - 1, maxColHint, true
		}
	}

	return 0, 0, 0, 0, false
}

// NormalizeHexColor normalizes CSS hex colors ("#abc", "edf2ee", "#FF1A1C21") into "#rrggbb".
func NormalizeHexColor(raw string) string {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "#"))
	if s == "" || strings.EqualFold(s, "none") || strings.EqualFold(s, "transparent") {
		return ""
	}
	if len(s) == 3 {
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	} else if len(s) == 8 {
		// OOXML ARGB ("FFRRGGBB") -> "RRGGBB"
		s = s[2:]
	}
	if len(s) != 6 {
		return ""
	}
	for i := 0; i < 6; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return ""
		}
	}
	return "#" + strings.ToLower(s)
}

func hexToARGB(hexColor string) string {
	norm := NormalizeHexColor(hexColor)
	if norm == "" {
		return ""
	}
	return "FF" + strings.ToUpper(norm[1:])
}

func pxToExcelColWidth(px float64) float64 {
	if px <= 0 {
		px = DefaultColWidthPx
	}
	w := (px - 5.0) / 7.0
	if w < 2 {
		w = 2
	}
	return math.Round(w*100) / 100
}

func excelColWidthToPx(w float64) float64 {
	if w <= 0 {
		return DefaultColWidthPx
	}
	px := math.Round(w*7.0 + 5.0)
	if px < 36 {
		px = 36
	}
	if px > 1200 {
		px = 1200
	}
	return px
}

// ---------- Pure-Go OOXML `.xlsx` Writer ----------

type xlsxStyleManager struct {
	numFmts   []xlsxCustomNumFmt
	numFmtByS map[string]int
	fonts     []xlsxFontKey
	fontIdx   map[xlsxFontKey]int
	fills     []string // index 0 = none, index 1 = gray125, index 2+ = ARGB
	fillIdx   map[string]int
	xfs       []xlsxXfKey
	xfIdx     map[xlsxXfKey]int
}

type xlsxCustomNumFmt struct {
	ID   int
	Code string
}

type xlsxFontKey struct {
	Bold      bool
	Italic    bool
	Underline bool
	Size      float64
	ColorARGB string
}

type xlsxXfKey struct {
	NumFmtID int
	FontID   int
	FillID   int
	Align    string
}

func newXLSXStyleManager() *xlsxStyleManager {
	m := &xlsxStyleManager{
		numFmtByS: map[string]int{},
		fontIdx:   map[xlsxFontKey]int{},
		fills:     []string{"none", "gray125"},
		fillIdx:   map[string]int{},
		xfIdx:     map[xlsxXfKey]int{},
	}
	defFont := xlsxFontKey{Size: 11}
	m.fonts = append(m.fonts, defFont)
	m.fontIdx[defFont] = 0

	defXf := xlsxXfKey{NumFmtID: 0, FontID: 0, FillID: 0, Align: ""}
	m.xfs = append(m.xfs, defXf)
	m.xfIdx[defXf] = 0
	return m
}

func (m *xlsxStyleManager) numFmtIDFor(code string) int {
	code = strings.TrimSpace(code)
	if code == "" || strings.EqualFold(code, "general") {
		return 0
	}
	// Map common standard formats to built-in OOXML numFmtIds where exact, else custom >= 164.
	switch code {
	case "0":
		return 1
	case "0.00":
		return 2
	case "#,##0":
		return 3
	case "#,##0.00":
		return 4
	case "0%":
		return 9
	case "0.00%":
		return 10
	case "yyyy-mm-dd":
		return 14
	}
	if id, ok := m.numFmtByS[code]; ok {
		return id
	}
	id := 164 + len(m.numFmts)
	m.numFmts = append(m.numFmts, xlsxCustomNumFmt{ID: id, Code: code})
	m.numFmtByS[code] = id
	return id
}

func (m *xlsxStyleManager) register(st CellStyle) int {
	if st.IsZero() {
		return 0
	}
	sz := st.FontSize
	if sz <= 0 {
		sz = 11
	}
	fk := xlsxFontKey{
		Bold:      st.Bold,
		Italic:    st.Italic,
		Underline: st.Underline,
		Size:      sz,
		ColorARGB: hexToARGB(st.FontColor),
	}
	fID, ok := m.fontIdx[fk]
	if !ok {
		fID = len(m.fonts)
		m.fonts = append(m.fonts, fk)
		m.fontIdx[fk] = fID
	}

	fillID := 0
	if bgARGB := hexToARGB(st.FillColor); bgARGB != "" {
		if existing, fok := m.fillIdx[bgARGB]; fok {
			fillID = existing
		} else {
			fillID = len(m.fills)
			m.fills = append(m.fills, bgARGB)
			m.fillIdx[bgARGB] = fillID
		}
	}

	align := strings.ToLower(strings.TrimSpace(st.Align))
	if align != "left" && align != "center" && align != "right" {
		align = ""
	}

	xk := xlsxXfKey{
		NumFmtID: m.numFmtIDFor(st.NumFmt),
		FontID:   fID,
		FillID:   fillID,
		Align:    align,
	}
	if xID, xok := m.xfIdx[xk]; xok {
		return xID
	}
	xID := len(m.xfs)
	m.xfs = append(m.xfs, xk)
	m.xfIdx[xk] = xID
	return xID
}

func (m *xlsxStyleManager) buildXML() []byte {
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	buf.WriteString(`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)

	if len(m.numFmts) > 0 {
		fmt.Fprintf(&buf, `<numFmts count="%d">`, len(m.numFmts))
		for _, nf := range m.numFmts {
			fmt.Fprintf(&buf, `<numFmt numFmtId="%d" formatCode="%s"/>`, nf.ID, xmlAttrEscape(nf.Code))
		}
		buf.WriteString(`</numFmts>`)
	}

	fmt.Fprintf(&buf, `<fonts count="%d">`, len(m.fonts))
	for _, f := range m.fonts {
		buf.WriteString(`<font>`)
		if f.Bold {
			buf.WriteString(`<b/>`)
		}
		if f.Italic {
			buf.WriteString(`<i/>`)
		}
		if f.Underline {
			buf.WriteString(`<u/>`)
		}
		fmt.Fprintf(&buf, `<sz val="%s"/>`, strconv.FormatFloat(f.Size, 'f', -1, 64))
		if f.ColorARGB != "" {
			fmt.Fprintf(&buf, `<color rgb="%s"/>`, f.ColorARGB)
		} else {
			buf.WriteString(`<color theme="1"/>`)
		}
		buf.WriteString(`<name val="PingFang SC"/><family val="2"/>`)
		buf.WriteString(`</font>`)
	}
	buf.WriteString(`</fonts>`)

	fmt.Fprintf(&buf, `<fills count="%d">`, len(m.fills))
	for i, fl := range m.fills {
		if i == 0 {
			buf.WriteString(`<fill><patternFill patternType="none"/></fill>`)
		} else if i == 1 {
			buf.WriteString(`<fill><patternFill patternType="gray125"/></fill>`)
		} else {
			fmt.Fprintf(&buf, `<fill><patternFill patternType="solid"><fgColor rgb="%s"/><bgColor indexed="64"/></patternFill></fill>`, fl)
		}
	}
	buf.WriteString(`</fills>`)

	buf.WriteString(`<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>`)
	buf.WriteString(`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>`)

	fmt.Fprintf(&buf, `<cellXfs count="%d">`, len(m.xfs))
	for _, xf := range m.xfs {
		fmt.Fprintf(&buf, `<xf numFmtId="%d" fontId="%d" fillId="%d" borderId="0" xfId="0"`, xf.NumFmtID, xf.FontID, xf.FillID)
		if xf.NumFmtID > 0 {
			buf.WriteString(` applyNumberFormat="1"`)
		}
		if xf.FontID > 0 {
			buf.WriteString(` applyFont="1"`)
		}
		if xf.FillID > 0 {
			buf.WriteString(` applyFill="1"`)
		}
		if xf.Align != "" {
			fmt.Fprintf(&buf, ` applyAlignment="1"><alignment horizontal="%s"/></xf>`, xf.Align)
		} else {
			buf.WriteString(`/>`)
		}
	}
	buf.WriteString(`</cellXfs>`)
	buf.WriteString(`<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>`)
	buf.WriteString(`</styleSheet>`)
	return buf.Bytes()
}

func xmlTextEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(sanitizeXMLChars(s)))
	return b.String()
}

func xmlAttrEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	)
	return r.Replace(sanitizeXMLChars(s))
}

func sanitizeXMLChars(s string) string {
	return strings.Map(func(r rune) rune {
		if r == 0x9 || r == 0xA || r == 0xD ||
			(r >= 0x20 && r <= 0xD7FF) ||
			(r >= 0xE000 && r <= 0xFFFD) ||
			(r >= 0x10000 && r <= 0x10FFFF) {
			return r
		}
		return -1
	}, s)
}

// WriteXLSXBytes serializes a Workbook (with formulas, cached values, styles, col widths, and freeze panes) into a standard OOXML `.xlsx` ZIP archive.
func WriteXLSXBytes(wb *Workbook) ([]byte, error) {
	if wb == nil {
		return nil, errors.New("nil workbook")
	}
	sheets := wb.Sheets
	if len(sheets) == 0 {
		sheets = []*Sheet{NewSheet("Sheet1")}
	}

	styles := newXLSXStyleManager()
	var sstStrings []string
	sstIndex := map[string]int{}
	sstTotalCount := 0
	internString := func(s string) int {
		sstTotalCount++
		if idx, ok := sstIndex[s]; ok {
			return idx
		}
		idx := len(sstStrings)
		sstStrings = append(sstStrings, s)
		sstIndex[s] = idx
		return idx
	}

	sheetXMLs := make([][]byte, len(sheets))
	for sIdx, sh := range sheets {
		sheetXMLs[sIdx] = buildWorksheetXML(sh, styles, internString)
	}

	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	addPart := func(name string, content []byte) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write(content)
		return err
	}

	// 1. [Content_Types].xml
	var ct bytes.Buffer
	ct.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	ct.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`)
	ct.WriteString(`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`)
	ct.WriteString(`<Default Extension="xml" ContentType="application/xml"/>`)
	ct.WriteString(`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`)
	ct.WriteString(`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	ct.WriteString(`<Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>`)
	ct.WriteString(`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>`)
	ct.WriteString(`<Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>`)
	for i := range sheets {
		fmt.Fprintf(&ct, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, i+1)
	}
	ct.WriteString(`</Types>`)
	if err := addPart("[Content_Types].xml", ct.Bytes()); err != nil {
		return nil, err
	}

	// 2. _rels/.rels
	rootRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
		`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>` +
		`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/extended-properties" Target="docProps/app.xml"/>` +
		`</Relationships>`
	if err := addPart("_rels/.rels", []byte(rootRels)); err != nil {
		return nil, err
	}

	// 3. docProps/core.xml & docProps/app.xml
	nowISO := time.Now().UTC().Format(time.RFC3339)
	createdISO := wb.CreatedAt
	if createdISO == "" {
		createdISO = nowISO
	}
	coreXML := fmt.Sprintf(
		`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`+
			`<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" `+
			`xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" `+
			`xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">`+
			`<dc:title>%s</dc:title>`+
			`<dc:creator>Agent Lite Studio Sheets</dc:creator>`+
			`<dcterms:created xsi:type="dcterms:W3CDTF">%s</dcterms:created>`+
			`<dcterms:modified xsi:type="dcterms:W3CDTF">%s</dcterms:modified>`+
			`</cp:coreProperties>`,
		xmlTextEscape(wb.Title), xmlTextEscape(createdISO), xmlTextEscape(nowISO),
	)
	if err := addPart("docProps/core.xml", []byte(coreXML)); err != nil {
		return nil, err
	}

	var appBuf bytes.Buffer
	appBuf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	appBuf.WriteString(`<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties" xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes">`)
	appBuf.WriteString(`<Application>Agent Lite Studio Sheets</Application>`)
	fmt.Fprintf(&appBuf, `<TitlesOfParts><vt:vector size="%d" baseType="lpstr">`, len(sheets))
	for _, sh := range sheets {
		fmt.Fprintf(&appBuf, `<vt:lpstr>%s</vt:lpstr>`, xmlTextEscape(sh.Name))
	}
	appBuf.WriteString(`</vt:vector></TitlesOfParts></Properties>`)
	if err := addPart("docProps/app.xml", appBuf.Bytes()); err != nil {
		return nil, err
	}

	// 4. xl/workbook.xml & xl/_rels/workbook.xml.rels
	var wbBuf bytes.Buffer
	wbBuf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	wbBuf.WriteString(`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">`)
	wbBuf.WriteString(`<workbookViews><workbookView xWindow="0" yWindow="0" windowWidth="24000" windowHeight="14400"/></workbookViews>`)
	wbBuf.WriteString(`<sheets>`)
	for i, sh := range sheets {
		name := sh.Name
		if strings.TrimSpace(name) == "" {
			name = fmt.Sprintf("Sheet%d", i+1)
		}
		fmt.Fprintf(&wbBuf, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, xmlAttrEscape(name), i+1, i+1)
	}
	wbBuf.WriteString(`</sheets>`)
	wbBuf.WriteString(`<calcPr calcId="191029" fullCalcOnLoad="1"/>`)
	wbBuf.WriteString(`</workbook>`)
	if err := addPart("xl/workbook.xml", wbBuf.Bytes()); err != nil {
		return nil, err
	}

	var wbRels bytes.Buffer
	wbRels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	wbRels.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	for i := range sheets {
		fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, i+1, i+1)
	}
	stylesRelID := len(sheets) + 1
	sstRelID := len(sheets) + 2
	fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`, stylesRelID)
	fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>`, sstRelID)
	wbRels.WriteString(`</Relationships>`)
	if err := addPart("xl/_rels/workbook.xml.rels", wbRels.Bytes()); err != nil {
		return nil, err
	}

	// 5. xl/styles.xml
	if err := addPart("xl/styles.xml", styles.buildXML()); err != nil {
		return nil, err
	}

	// 6. xl/sharedStrings.xml
	var sstBuf bytes.Buffer
	sstBuf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	fmt.Fprintf(&sstBuf, `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="%d" uniqueCount="%d">`, sstTotalCount, len(sstStrings))
	for _, s := range sstStrings {
		sstBuf.WriteString(`<si><t xml:space="preserve">`)
		sstBuf.WriteString(xmlTextEscape(s))
		sstBuf.WriteString(`</t></si>`)
	}
	sstBuf.WriteString(`</sst>`)
	if err := addPart("xl/sharedStrings.xml", sstBuf.Bytes()); err != nil {
		return nil, err
	}

	// 7. xl/worksheets/sheetN.xml
	for i, xmlBytes := range sheetXMLs {
		partName := fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1)
		if err := addPart(partName, xmlBytes); err != nil {
			return nil, err
		}
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func buildWorksheetXML(sh *Sheet, styles *xlsxStyleManager, internString func(string) int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	buf.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">`)

	maxR, maxC, hasAny := sh.Bounds()
	dimRef := "A1"
	if hasAny {
		dimRef = FormatRangeRef(0, 0, maxR, maxC)
	}
	fmt.Fprintf(&buf, `<dimension ref="%s"/>`, dimRef)

	// sheetViews (with optional frozen panes)
	buf.WriteString(`<sheetViews><sheetView workbookViewId="0">`)
	if sh.FrozenRows > 0 || sh.FrozenCols > 0 {
		topLeft := FormatCellRef(sh.FrozenRows, sh.FrozenCols)
		activePane := "bottomLeft"
		if sh.FrozenRows > 0 && sh.FrozenCols > 0 {
			activePane = "bottomRight"
		} else if sh.FrozenCols > 0 {
			activePane = "topRight"
		}
		fmt.Fprintf(&buf, `<pane`)
		if sh.FrozenCols > 0 {
			fmt.Fprintf(&buf, ` xSplit="%d"`, sh.FrozenCols)
		}
		if sh.FrozenRows > 0 {
			fmt.Fprintf(&buf, ` ySplit="%d"`, sh.FrozenRows)
		}
		fmt.Fprintf(&buf, ` topLeftCell="%s" activePane="%s" state="frozen"/>`, topLeft, activePane)
	}
	buf.WriteString(`</sheetView></sheetViews>`)
	buf.WriteString(`<sheetFormatPr defaultRowHeight="18" defaultColWidth="13.5"/>`)

	// Column widths (<cols>)
	if len(sh.ColWidths) > 0 {
		cols := make([]int, 0, len(sh.ColWidths))
		for c, w := range sh.ColWidths {
			if c >= 0 && w > 0 {
				cols = append(cols, c)
			}
		}
		sort.Ints(cols)
		if len(cols) > 0 {
			buf.WriteString(`<cols>`)
			for _, c := range cols {
				wChars := pxToExcelColWidth(sh.ColWidths[c])
				fmt.Fprintf(&buf, `<col min="%d" max="%d" width="%s" customWidth="1"/>`,
					c+1, c+1, strconv.FormatFloat(wChars, 'f', -1, 64))
			}
			buf.WriteString(`</cols>`)
		}
	}

	// Group cells by row
	rowsMap := map[int][]int{}
	for coord, cell := range sh.Cells {
		if cell == nil || cell.IsBlank() {
			continue
		}
		rowsMap[coord.Row] = append(rowsMap[coord.Row], coord.Col)
	}
	for r := range sh.RowHeights {
		if sh.RowHeights[r] > 0 {
			if _, exists := rowsMap[r]; !exists {
				rowsMap[r] = nil
			}
		}
	}

	rowNums := make([]int, 0, len(rowsMap))
	for r := range rowsMap {
		rowNums = append(rowNums, r)
	}
	sort.Ints(rowNums)

	buf.WriteString(`<sheetData>`)
	for _, r := range rowNums {
		cols := rowsMap[r]
		sort.Ints(cols)
		if rh, ok := sh.RowHeights[r]; ok && rh > 0 {
			pt := math.Round((rh*0.75)*100) / 100
			fmt.Fprintf(&buf, `<row r="%d" ht="%s" customHeight="1">`, r+1, strconv.FormatFloat(pt, 'f', -1, 64))
		} else {
			fmt.Fprintf(&buf, `<row r="%d">`, r+1)
		}

		for _, c := range cols {
			cell := sh.Cells[CellCoord{Row: r, Col: c}]
			if cell == nil || cell.IsBlank() {
				continue
			}
			ref := FormatCellRef(r, c)
			styleIdx := styles.register(cell.Style)
			hasFormula := strings.TrimSpace(cell.Formula) != ""
			val := cell.EffectiveValue()

			var tAttr string
			var vText string
			hasV := false

			switch val.Kind {
			case ValNumber:
				if math.IsNaN(val.Num) || math.IsInf(val.Num, 0) {
					tAttr = "e"
					vText = "#NUM!"
				} else {
					vText = strconv.FormatFloat(cleanFloat(val.Num), 'f', -1, 64)
				}
				hasV = true
			case ValBool:
				tAttr = "b"
				if val.Bool {
					vText = "1"
				} else {
					vText = "0"
				}
				hasV = true
			case ValError:
				tAttr = "e"
				vText = val.Str
				if vText == "" {
					vText = "#VALUE!"
				}
				hasV = true
			case ValString:
				if hasFormula {
					tAttr = "str"
					vText = xmlTextEscape(val.Str)
					hasV = true
				} else {
					tAttr = "s"
					idx := internString(val.Str)
					vText = strconv.Itoa(idx)
					hasV = true
				}
			case ValEmpty:
				hasV = false
			}

			fmt.Fprintf(&buf, `<c r="%s"`, ref)
			if styleIdx > 0 {
				fmt.Fprintf(&buf, ` s="%d"`, styleIdx)
			}
			if tAttr != "" {
				fmt.Fprintf(&buf, ` t="%s"`, tAttr)
			}
			if !hasFormula && !hasV {
				buf.WriteString(`/>`)
				continue
			}
			buf.WriteString(`>`)
			if hasFormula {
				fBody := strings.TrimPrefix(strings.TrimSpace(cell.Formula), "=")
				buf.WriteString(`<f>`)
				buf.WriteString(xmlTextEscape(fBody))
				buf.WriteString(`</f>`)
			}
			if hasV {
				buf.WriteString(`<v>`)
				buf.WriteString(vText)
				buf.WriteString(`</v>`)
			}
			buf.WriteString(`</c>`)
		}
		buf.WriteString(`</row>`)
	}
	buf.WriteString(`</sheetData>`)
	buf.WriteString(`</worksheet>`)
	return buf.Bytes()
}

// WriteXLSXFile atomically writes a Workbook as `.xlsx` to disk.
func WriteXLSXFile(dstPath string, wb *Workbook) error {
	raw, err := WriteXLSXBytes(wb)
	if err != nil {
		return err
	}
	return writeFileAtomic(dstPath, raw, 0o644)
}

// ---------- Pure-Go OOXML `.xlsx` Reader ----------

type xmlWorkbook struct {
	Sheets []xmlWorkbookSheet `xml:"sheets>sheet"`
}

type xmlWorkbookSheet struct {
	Name    string `xml:"name,attr"`
	SheetID string `xml:"sheetId,attr"`
	RID     string // extracted manually to handle both r:id and local id attributes
}

type xmlRelationships struct {
	Rels []xmlRelationship `xml:"Relationship"`
}

type xmlRelationship struct {
	ID     string `xml:"Id,attr"`
	Type   string `xml:"Type,attr"`
	Target string `xml:"Target,attr"`
}

type xmlSharedStrings struct {
	Items []xmlSI `xml:"si"`
}

type xmlSI struct {
	T    string   `xml:"t"`
	Runs []xmlRun `xml:"r"`
}

type xmlRun struct {
	T string `xml:"t"`
}

type xmlStyleSheet struct {
	NumFmts []struct {
		ID   int    `xml:"numFmtId,attr"`
		Code string `xml:"formatCode,attr"`
	} `xml:"numFmts>numFmt"`
	Fonts []xmlFont `xml:"fonts>font"`
	Fills []struct {
		Pattern struct {
			Type    string `xml:"patternType,attr"`
			FgColor struct {
				RGB string `xml:"rgb,attr"`
			} `xml:"fgColor"`
		} `xml:"patternFill"`
	} `xml:"fills>fill"`
	CellXfs []struct {
		NumFmtID  int `xml:"numFmtId,attr"`
		FontID    int `xml:"fontId,attr"`
		FillID    int `xml:"fillId,attr"`
		Alignment struct {
			Horizontal string `xml:"horizontal,attr"`
		} `xml:"alignment"`
	} `xml:"cellXfs>xf"`
}

type xmlFont struct {
	Bold      []struct{}
	Italic    []struct{}
	Underline []struct{}
	Size      float64
	ColorRGB  string
}

func (f *xmlFont) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	for {
		tok, err := d.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch el := tok.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "b":
				val := attrVal(el.Attr, "val")
				if val != "0" && !strings.EqualFold(val, "false") {
					f.Bold = append(f.Bold, struct{}{})
				}
			case "i":
				val := attrVal(el.Attr, "val")
				if val != "0" && !strings.EqualFold(val, "false") {
					f.Italic = append(f.Italic, struct{}{})
				}
			case "u":
				val := attrVal(el.Attr, "val")
				if val != "none" && val != "0" && !strings.EqualFold(val, "false") {
					f.Underline = append(f.Underline, struct{}{})
				}
			case "sz":
				if sz, err := strconv.ParseFloat(attrVal(el.Attr, "val"), 64); err == nil {
					f.Size = sz
				}
			case "color":
				if rgb := attrVal(el.Attr, "rgb"); rgb != "" {
					f.ColorRGB = rgb
				}
			}
			if err := d.Skip(); err != nil {
				return err
			}
		case xml.EndElement:
			if el.Name.Local == start.Name.Local {
				return nil
			}
		}
	}
}

func attrVal(attrs []xml.Attr, localName string) string {
	for _, a := range attrs {
		if a.Name.Local == localName {
			return a.Value
		}
	}
	return ""
}

// ReadXLSXBytes parses an OOXML `.xlsx` ZIP archive into a Workbook.
func ReadXLSXBytes(raw []byte) (*Workbook, error) {
	if len(raw) < 4 {
		return nil, errors.New("xlsx archive is empty or truncated")
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("open xlsx zip: %w", err)
	}

	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(f.Name, "\\", "/")), "/")
		files[clean] = f
	}

	readPart := func(name string) ([]byte, bool, error) {
		f, ok := files[name]
		if !ok {
			// Case-insensitive fallback
			for k, cand := range files {
				if strings.EqualFold(k, name) {
					f = cand
					ok = true
					break
				}
			}
		}
		if !ok {
			return nil, false, nil
		}
		rc, err := f.Open()
		if err != nil {
			return nil, true, err
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, 64<<20))
		return b, true, err
	}

	wbBytes, ok, err := readPart("xl/workbook.xml")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("xlsx missing xl/workbook.xml")
	}

	sheetDefs, err := parseWorkbookSheetDefs(wbBytes)
	if err != nil {
		return nil, fmt.Errorf("parse xl/workbook.xml: %w", err)
	}

	// Parse xl/_rels/workbook.xml.rels
	relTargets := map[string]string{}
	if relBytes, rok, rerr := readPart("xl/_rels/workbook.xml.rels"); rerr == nil && rok {
		var rels xmlRelationships
		if xml.Unmarshal(relBytes, &rels) == nil {
			for _, r := range rels.Rels {
				target := strings.TrimSpace(strings.ReplaceAll(r.Target, "\\", "/"))
				if strings.HasPrefix(target, "/") {
					target = strings.TrimPrefix(path.Clean(target), "/")
				} else {
					target = path.Clean(path.Join("xl", target))
				}
				relTargets[r.ID] = target
			}
		}
	}

	// Parse xl/sharedStrings.xml
	var sharedStrings []string
	if sstBytes, sok, serr := readPart("xl/sharedStrings.xml"); serr == nil && sok {
		var sst xmlSharedStrings
		if xml.Unmarshal(sstBytes, &sst) == nil {
			sharedStrings = make([]string, len(sst.Items))
			for i, si := range sst.Items {
				if len(si.Runs) > 0 {
					var sb strings.Builder
					for _, run := range si.Runs {
						sb.WriteString(run.T)
					}
					sharedStrings[i] = sb.String()
				} else {
					sharedStrings[i] = si.T
				}
			}
		}
	}

	// Parse xl/styles.xml
	var parsedStyles []CellStyle
	if styleBytes, sok, serr := readPart("xl/styles.xml"); serr == nil && sok {
		parsedStyles = parseXLSXStyles(styleBytes)
	}

	// Optional title from docProps/core.xml
	title := ""
	if coreBytes, cok, cerr := readPart("docProps/core.xml"); cerr == nil && cok {
		title = extractCoreTitle(coreBytes)
	}

	wb := NewWorkbook(title)
	wb.Sheets = nil

	for i, def := range sheetDefs {
		partPath := relTargets[def.RID]
		if partPath == "" {
			partPath = fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1)
		}
		shBytes, sok, serr := readPart(partPath)
		if serr != nil {
			return nil, serr
		}
		name := strings.TrimSpace(def.Name)
		if name == "" {
			name = fmt.Sprintf("Sheet%d", i+1)
		}
		sh := NewSheet(name)
		if sok {
			if err := parseWorksheetXML(shBytes, sh, sharedStrings, parsedStyles); err != nil {
				return nil, fmt.Errorf("parse %s: %w", partPath, err)
			}
		}
		wb.Sheets = append(wb.Sheets, sh)
	}

	if len(wb.Sheets) == 0 {
		wb.Sheets = []*Sheet{NewSheet("Sheet1")}
	}
	return wb, nil
}

func ReadXLSXFile(filePath string) (*Workbook, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	return ReadXLSXBytes(raw)
}

func parseWorkbookSheetDefs(wbBytes []byte) ([]xmlWorkbookSheet, error) {
	dec := xml.NewDecoder(bytes.NewReader(wbBytes))
	var defs []xmlWorkbookSheet
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "sheet" {
			continue
		}
		var s xmlWorkbookSheet
		for _, a := range se.Attr {
			switch a.Name.Local {
			case "name":
				s.Name = a.Value
			case "sheetId":
				s.SheetID = a.Value
			case "id":
				s.RID = a.Value
			}
		}
		defs = append(defs, s)
	}
	return defs, nil
}

func extractCoreTitle(coreBytes []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(coreBytes))
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "title" {
			var txt string
			if dec.DecodeElement(&txt, &se) == nil {
				return strings.TrimSpace(txt)
			}
		}
	}
}

func builtinNumFmtPattern(id int) string {
	switch id {
	case 0:
		return ""
	case 1:
		return "0"
	case 2:
		return "0.00"
	case 3:
		return "#,##0"
	case 4:
		return "#,##0.00"
	case 5, 6:
		return "$#,##0"
	case 7, 8, 44:
		return "$#,##0.00"
	case 9:
		return "0%"
	case 10:
		return "0.00%"
	case 14, 15, 16, 17, 22:
		return "yyyy-mm-dd"
	default:
		return ""
	}
}

func parseXLSXStyles(styleBytes []byte) []CellStyle {
	var ss xmlStyleSheet
	if xml.Unmarshal(styleBytes, &ss) != nil {
		return nil
	}
	customFmt := map[int]string{}
	for _, nf := range ss.NumFmts {
		customFmt[nf.ID] = nf.Code
	}
	out := make([]CellStyle, len(ss.CellXfs))
	for i, xf := range ss.CellXfs {
		var st CellStyle
		if code, ok := customFmt[xf.NumFmtID]; ok {
			st.NumFmt = code
		} else {
			st.NumFmt = builtinNumFmtPattern(xf.NumFmtID)
		}
		if xf.FontID >= 0 && xf.FontID < len(ss.Fonts) {
			f := ss.Fonts[xf.FontID]
			st.Bold = len(f.Bold) > 0
			st.Italic = len(f.Italic) > 0
			st.Underline = len(f.Underline) > 0
			if f.Size > 0 && f.Size != 11 {
				st.FontSize = f.Size
			}
			if f.ColorRGB != "" {
				st.FontColor = NormalizeHexColor(f.ColorRGB)
			}
		}
		if xf.FillID >= 2 && xf.FillID < len(ss.Fills) {
			fl := ss.Fills[xf.FillID]
			if strings.EqualFold(fl.Pattern.Type, "solid") && fl.Pattern.FgColor.RGB != "" {
				st.FillColor = NormalizeHexColor(fl.Pattern.FgColor.RGB)
			}
		}
		align := strings.ToLower(strings.TrimSpace(xf.Alignment.Horizontal))
		if align == "left" || align == "center" || align == "right" {
			st.Align = align
		}
		out[i] = st
	}
	return out
}

type xmlCellElement struct {
	R  string `xml:"r,attr"`
	T  string `xml:"t,attr"`
	S  int    `xml:"s,attr"`
	F  string `xml:"f"`
	V  string `xml:"v"`
	IS xmlSI  `xml:"is"`
}

func parseWorksheetXML(shBytes []byte, sh *Sheet, sst []string, styles []CellStyle) error {
	dec := xml.NewDecoder(bytes.NewReader(shBytes))
	nextRow := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "pane":
			state := attrVal(se.Attr, "state")
			if strings.HasPrefix(strings.ToLower(state), "frozen") {
				if xs, err := strconv.Atoi(attrVal(se.Attr, "xSplit")); err == nil && xs > 0 {
					sh.FrozenCols = xs
				}
				if ys, err := strconv.Atoi(attrVal(se.Attr, "ySplit")); err == nil && ys > 0 {
					sh.FrozenRows = ys
				}
			}
		case "col":
			minCol, _ := strconv.Atoi(attrVal(se.Attr, "min"))
			maxCol, _ := strconv.Atoi(attrVal(se.Attr, "max"))
			w, werr := strconv.ParseFloat(attrVal(se.Attr, "width"), 64)
			if werr == nil && w > 0 && minCol >= 1 && maxCol >= minCol && maxCol-minCol < 512 {
				px := excelColWidthToPx(w)
				for c := minCol - 1; c <= maxCol-1; c++ {
					sh.ColWidths[c] = px
				}
			}
		case "row":
			if rNum, rerr := strconv.Atoi(attrVal(se.Attr, "r")); rerr == nil && rNum >= 1 {
				nextRow = rNum - 1
			}
			if ht, herr := strconv.ParseFloat(attrVal(se.Attr, "ht"), 64); herr == nil && ht > 0 {
				if attrVal(se.Attr, "customHeight") == "1" {
					sh.RowHeights[nextRow] = math.Round(ht / 0.75)
				}
			}
			nextCol := 0
			// Read cells inside this row
			for {
				rtok, rerr := dec.Token()
				if rerr != nil {
					if errors.Is(rerr, io.EOF) {
						return nil
					}
					return rerr
				}
				switch rel := rtok.(type) {
				case xml.StartElement:
					if rel.Name.Local == "c" {
						var xc xmlCellElement
						if err := dec.DecodeElement(&xc, &rel); err != nil {
							return err
						}
						rIdx, cIdx := nextRow, nextCol
						if xc.R != "" {
							if pr, pc, pok := ParseCellRef(xc.R); pok {
								rIdx, cIdx = pr, pc
							}
						}
						nextCol = cIdx + 1
						cell := decodeXMLCell(xc, sst, styles)
						if !cell.IsBlank() {
							sh.Cells[CellCoord{Row: rIdx, Col: cIdx}] = cell
						}
					} else {
						_ = dec.Skip()
					}
				case xml.EndElement:
					if rel.Name.Local == "row" {
						nextRow++
						goto nextOuter
					}
				}
			}
		nextOuter:
		}
	}
	return nil
}

func decodeXMLCell(xc xmlCellElement, sst []string, styles []CellStyle) *Cell {
	cell := &Cell{}
	if xc.S > 0 && xc.S < len(styles) {
		cell.Style = styles[xc.S]
	}

	var val Value
	switch xc.T {
	case "s":
		if idx, err := strconv.Atoi(strings.TrimSpace(xc.V)); err == nil && idx >= 0 && idx < len(sst) {
			val = StrVal(sst[idx])
		} else {
			val = StrVal(xc.V)
		}
	case "inlineStr":
		if len(xc.IS.Runs) > 0 {
			var sb strings.Builder
			for _, run := range xc.IS.Runs {
				sb.WriteString(run.T)
			}
			val = StrVal(sb.String())
		} else {
			val = StrVal(xc.IS.T)
		}
	case "str":
		val = StrVal(xc.V)
	case "b":
		vTrim := strings.TrimSpace(xc.V)
		val = BoolVal(vTrim == "1" || strings.EqualFold(vTrim, "true"))
	case "e":
		vTrim := strings.TrimSpace(xc.V)
		if vTrim == "" {
			vTrim = "#VALUE!"
		}
		val = ErrVal(vTrim)
	default: // "" or "n"
		vTrim := strings.TrimSpace(xc.V)
		if vTrim == "" {
			val = EmptyVal()
		} else if n, err := strconv.ParseFloat(vTrim, 64); err == nil {
			val = NumVal(n)
		} else {
			val = StrVal(xc.V)
		}
	}

	fTrim := strings.TrimSpace(xc.F)
	if fTrim != "" {
		if !strings.HasPrefix(fTrim, "=") {
			fTrim = "=" + fTrim
		}
		cell.Formula = fTrim
		cell.Cached = val
	} else {
		cell.Raw = val
		cell.Cached = val
	}
	return cell
}

// ---------- CSV Reader & Writer ----------

// ExportSheetCSV serializes a worksheet's evaluated values into standard RFC 4180 CSV.
func ExportSheetCSV(sh *Sheet) ([]byte, error) {
	if sh == nil {
		return nil, errors.New("nil sheet")
	}
	maxR, maxC, hasValues := sh.ValueBounds()
	if !hasValues {
		return []byte{}, nil
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	row := make([]string, maxC+1)
	for r := 0; r <= maxR; r++ {
		for c := 0; c <= maxC; c++ {
			cell := sh.Cells[CellCoord{Row: r, Col: c}]
			if cell == nil {
				row[c] = ""
				continue
			}
			val := cell.EffectiveValue()
			if val.Kind == ValNumber && isDateFormatPattern(cell.Style.NumFmt) {
				row[c] = FormatCellValue(val, cell.Style.NumFmt)
			} else {
				row[c] = val.RawString()
			}
		}
		if err := w.Write(row); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ParseCSVToSheet parses raw CSV bytes into a Sheet, auto-typing numbers, booleans, and formulas.
func ParseCSVToSheet(sheetName string, raw []byte) (*Sheet, error) {
	// Strip optional UTF-8 BOM
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	r := csv.NewReader(bytes.NewReader(raw))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse csv: %w", err)
	}
	sh := NewSheet(sheetName)
	for rIdx, rec := range records {
		for cIdx, field := range rec {
			if field == "" {
				continue
			}
			cell := ParseInputToCell(field, CellStyle{})
			if !cell.IsBlank() {
				sh.Cells[CellCoord{Row: rIdx, Col: cIdx}] = cell
			}
		}
	}
	return sh, nil
}

// ParseInputToCell converts a user/CSV/JSON cell input into a *Cell.
func ParseInputToCell(v any, keepStyle CellStyle) *Cell {
	cell := &Cell{Style: keepStyle}
	if v == nil {
		return cell
	}
	switch tv := v.(type) {
	case float64:
		if math.IsNaN(tv) || math.IsInf(tv, 0) {
			cell.Raw = ErrVal("#NUM!")
		} else {
			cell.Raw = NumVal(tv)
		}
		cell.Cached = cell.Raw
	case float32:
		cell.Raw = NumVal(float64(tv))
		cell.Cached = cell.Raw
	case int:
		cell.Raw = NumVal(float64(tv))
		cell.Cached = cell.Raw
	case int64:
		cell.Raw = NumVal(float64(tv))
		cell.Cached = cell.Raw
	case int32:
		cell.Raw = NumVal(float64(tv))
		cell.Cached = cell.Raw
	case bool:
		cell.Raw = BoolVal(tv)
		cell.Cached = cell.Raw
	case string:
		if tv == "" {
			return cell
		}
		if strings.HasPrefix(tv, "'") {
			// Leading apostrophe forces literal text (e.g. "'=SUM(A1:A2)" or "'00123")
			cell.Raw = StrVal(tv[1:])
			cell.Cached = cell.Raw
			return cell
		}
		trimmed := strings.TrimSpace(tv)
		if strings.HasPrefix(trimmed, "=") && len(trimmed) > 1 {
			cell.Formula = trimmed
			return cell
		}
		if strings.EqualFold(trimmed, "TRUE") {
			cell.Raw = BoolVal(true)
			cell.Cached = cell.Raw
			return cell
		}
		if strings.EqualFold(trimmed, "FALSE") {
			cell.Raw = BoolVal(false)
			cell.Cached = cell.Raw
			return cell
		}
		// Preserve leading-zero identifier strings like "0012" as text, parse normal numbers as float64
		if isPlainNumericLiteral(trimmed) {
			if n, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
				cell.Raw = NumVal(n)
				cell.Cached = cell.Raw
				return cell
			}
		}
		cell.Raw = StrVal(tv)
		cell.Cached = cell.Raw
	default:
		s := fmt.Sprint(tv)
		cell.Raw = StrVal(s)
		cell.Cached = cell.Raw
	}
	return cell
}

func isPlainNumericLiteral(s string) bool {
	if s == "" {
		return false
	}
	t := s
	if t[0] == '+' || t[0] == '-' {
		t = t[1:]
	}
	if t == "" {
		return false
	}
	// Do not auto-coerce leading-zero multi-digit codes like "0123" into numbers (allow "0", "0.5", "0e1")
	if len(t) > 1 && t[0] == '0' && t[1] >= '0' && t[1] <= '9' {
		return false
	}
	hasDigit := false
	for i := 0; i < len(t); i++ {
		c := t[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
		} else if c != '.' && c != 'e' && c != 'E' && c != '+' && c != '-' {
			return false
		}
	}
	return hasDigit
}
