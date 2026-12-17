package formats

import (
	"strconv"
	"strings"
)

func ParseXLSX(data []byte) (WorkbookData, error) {
	a, err := open(data)
	if err != nil {
		return WorkbookData{}, err
	}
	const book = "xl/workbook.xml"
	w, err := a.part(book)
	if err != nil {
		return WorkbookData{}, err
	}
	rels, err := a.rels(book)
	if err != nil {
		return WorkbookData{}, err
	}
	var shared []string
	if a.files["xl/sharedStrings.xml"] != nil {
		s, err := a.part("xl/sharedStrings.xml")
		if err != nil {
			return WorkbookData{}, err
		}
		s.walk("si", func(n *node) { shared = append(shared, n.content()) })
	}
	sheets := w.child("sheets")
	if sheets == nil {
		return WorkbookData{}, ErrFormat
	}
	flag := w.child("workbookPr").attr("date1904")
	result := WorkbookData{Date1904: flag == "1" || flag == "true", ActiveSheet: -1}
	result.Styles, err = a.styles()
	if err != nil {
		return WorkbookData{}, err
	}
	active := number(w.child("bookViews").child("workbookView").attr("activeTab"))
	budget := maxCells
	for index, sheet := range sheets.children {
		if sheet.name != "sheet" {
			continue
		}
		target := rels[sheet.attr("id")]
		t := TableData{Name: sheet.attr("name"), Hidden: sheet.attr("state") == "hidden" || sheet.attr("state") == "veryHidden"}
		if strings.HasPrefix(target, "xl/chartsheets/") {
			result.Issues = append(result.Issues, PreviewIssue{target, "chartsheet", t.Name, 1})
			continue
		}
		if !strings.HasPrefix(target, "xl/worksheets/") {
			return WorkbookData{}, ErrFormat
		}
		ws, err := a.part(target)
		if err != nil {
			return WorkbookData{}, err
		}
		part := officePart{archive: a, name: target}
		if err = t.load(ws, shared, &budget, &result, &part); err != nil {
			return WorkbookData{}, err
		}
		result.Issues = append(result.Issues, part.issues...)
		if !t.Hidden && (index == active || result.ActiveSheet < 0) {
			result.ActiveSheet = len(result.Sheets)
		}
		result.Sheets = append(result.Sheets, t)
	}
	result.ActiveSheet = max(0, result.ActiveSheet)
	return result, nil
}

func cellRef(ref string) (int, int, error) {
	col, i := 0, 0
	for i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z' {
		col = col*26 + int(ref[i]-'A') + 1
		if col > maxColumns {
			return 0, 0, ErrLimit
		}
		i++
	}
	row, err := strconv.Atoi(ref[i:])
	if err != nil || row < 1 || col == 0 {
		return 0, 0, ErrFormat
	}
	if row > maxRows {
		return 0, 0, ErrLimit
	}
	return col, row, nil
}

func (t *TableData) measure() {
	width := len(t.ColWidths)
	for _, row := range t.Rows {
		width = max(width, len(row))
	}
	for _, m := range t.Merges {
		width = max(width, m.EndCol)
	}
	t.ColWidths = append(t.ColWidths, make([]float32, width-len(t.ColWidths))...)
	for i := range t.ColWidths {
		t.ColWidths[i] = 64
	}
	for _, row := range t.Rows[:min(128, len(t.Rows))] {
		for col, v := range row {
			w := float32(22)
			for _, ch := range v {
				w += 7
				if ch > 127 {
					w += 6
				}
				if w >= 240 {
					break
				}
			}
			t.ColWidths[col] = max(t.ColWidths[col], min(240, w))
		}
	}
}

func readCell(c *node, shared []string, book *WorkbookData, part *officePart) (Cell, error) {
	v, f := c.child("v"), c.child("f")
	cell := Cell{Kind: KindEmpty, StyleID: number(c.attr("s"))}
	if v != nil {
		cell.Raw = v.text
	}
	if f != nil {
		cell.Formula = f.text
		if cell.Formula == "" {
			cell.Formula = "[shared formula]"
			part.issue("shared formula", c.attr("r"))
		}
		cell.HasCached = v != nil && v.text != ""
		if !cell.HasCached {
			cell.Kind = KindFormulaMissing
			cell.Display = "=" + cell.Formula
			return cell, nil
		}
	}
	var style CellStyle
	if cell.StyleID >= 0 && cell.StyleID < len(book.Styles) {
		style = book.Styles[cell.StyleID]
	} else if cell.StyleID != 0 {
		part.issue("cell style", c.attr("r"))
	}
	cell.Display = cell.Raw
	switch c.attr("t") {
	case "s":
		idx, err := strconv.Atoi(cell.Raw)
		if err != nil || idx < 0 || idx >= len(shared) {
			return Cell{}, ErrFormat
		}
		cell.Raw, cell.Display, cell.Kind = shared[idx], shared[idx], KindString
	case "inlineStr":
		cell.Raw = c.child("is").content()
		cell.Display, cell.Kind = cell.Raw, KindString
	case "str":
		cell.Kind = KindString
	case "b":
		cell.Kind = KindBool
		if cell.Raw == "1" {
			cell.Display = "TRUE"
		} else if cell.Raw == "0" {
			cell.Display = "FALSE"
		}
	case "d":
		cell.Kind = KindDate
	case "e":
		cell.Kind = KindError
	default:
		if cell.Raw != "" {
			var ok bool
			cell.Display, cell.Kind, ok = formatted(cell.Raw, style, book.Date1904)
			if !ok {
				part.issue("number format", c.attr("r"))
			}
		}
	}
	if f != nil && cell.Kind != KindError {
		cell.Kind = KindFormula
	}
	return cell, nil
}
func (t *TableData) load(ws *node, shared []string, budget *int, book *WorkbookData, part *officePart) error {
	data := ws.child("sheetData")
	if data == nil {
		return ErrFormat
	}
	previous := 0
	seen := map[int]bool{}
	for _, r := range data.children {
		if r.name != "row" {
			continue
		}
		row := previous + 1
		if r.attr("r") != "" {
			row = number(r.attr("r"))
		} else if first := r.child("c"); first != nil && first.attr("r") != "" {
			_, v, err := cellRef(first.attr("r"))
			if err != nil {
				return err
			}
			row = v
		}
		if row <= 0 || seen[row] {
			return ErrFormat
		}
		seen[row] = true
		previous = row
		if row > maxRows || row-len(t.Rows) > *budget {
			return ErrLimit
		}
		if row > len(t.Rows) {
			*budget -= row - len(t.Rows)
		}
		for len(t.Rows) < row {
			t.Rows = append(t.Rows, nil)
			t.Cells = append(t.Cells, nil)
		}
		var values []string
		var cells []Cell
		col := 0
		for _, c := range r.children {
			if c.name != "c" {
				continue
			}
			col++
			if ref := c.attr("r"); ref != "" {
				x, y, err := cellRef(ref)
				if err != nil {
					return err
				}
				if y != row {
					return ErrFormat
				}
				col = x
			}
			if col > maxColumns || col-len(cells) > *budget {
				return ErrLimit
			}
			if col > len(cells) {
				*budget -= col - len(cells)
			}
			for len(cells) < col {
				cells = append(cells, Cell{})
				values = append(values, "")
			}
			if cells[col-1].Kind != "" {
				return ErrFormat
			}
			cell, err := readCell(c, shared, book, part)
			if err != nil {
				return err
			}
			cells[col-1], values[col-1] = cell, cell.Display
		}
		for i := range cells {
			if cells[i].Kind == "" {
				cells[i].Kind = KindEmpty
			}
		}
		t.Rows[row-1], t.Cells[row-1] = values, cells
	}
	ws.child("mergeCells").walk("mergeCell", func(n *node) {
		start, end, _ := strings.Cut(n.attr("ref"), ":")
		x, y, e := cellRef(start)
		x2, y2, e2 := cellRef(end)
		if e != nil || e2 != nil || x > x2 || y > y2 {
			part.issue("merged range", n.attr("ref"))
			return
		}
		t.Merges = append(t.Merges, MergeRange{y, x, y2, x2})
	})
	if ws.child("drawing") != nil {
		part.issue("worksheet drawing", t.Name)
	}
	t.measure()
	// Cap work even for maliciously overlapping column intervals.
	remaining := maxColumns * 4
	if cols := ws.child("cols"); cols != nil {
		for _, col := range cols.children {
			lo, hi := max(1, number(col.attr("min"))), min(len(t.ColWidths), number(col.attr("max")))
			w, err := strconv.ParseFloat(col.attr("width"), 32)
			if err != nil || !(w > 0) || hi < lo {
				continue
			}
			remaining -= hi - lo + 1
			if remaining < 0 {
				return ErrLimit
			}
			for i := lo - 1; i < hi; i++ {
				t.ColWidths[i] = min(240, max(t.ColWidths[i], max(64, float32(w*7.5+10))))
			}
		}
	}
	return nil
}
