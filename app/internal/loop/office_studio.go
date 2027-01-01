package loop

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"agentlite/internal/artifact/formats"
	"agentlite/internal/modules/oabridge/sheetscore"
)

const (
	maxOfficeScanFileBytes = 8 << 20  // 8 MB cap for background Office (.docx/.xlsx) scans
	maxOfficeProjectedRunes = 200_000 // cap projected text per Office document
)

var (
	ErrOfficePatchUnsupported = errors.New("loop: office patch unsupported on target structure")
	ErrOfficePatchStale       = errors.New("loop: office target content changed since candidate was staged")
)

type officeProjection struct {
	Content string
	Lines   []string
	Rows    []ScannedRow
	Units   []ProjectedUnit
}

// ProjectedUnit maps a projected 1-based line in ScannedFile.Lines back to a
// structured Office cell or paragraph coordinate so Option A can generate a
// deterministic StructuredEdit.
type ProjectedUnit struct {
	LineNum int    `json:"line_num"`
	Kind    string `json:"kind"`              // "docx_para" | "docx_cell" | "xlsx_cell" | "xlsx_row"
	Sheet   string `json:"sheet,omitempty"`   // for xlsx
	Cell    string `json:"cell,omitempty"`    // e.g. "B4"
	RowIdx  int    `json:"row_idx,omitempty"` // 1-based row
	Text    string `json:"text"`
}

var (
	officeProjCacheMu sync.Mutex
	officeProjCache   = map[string]officeProjection{}
)

// isIgnoredStudioArtifactFile returns true for Studio JSON manifests, edit journals,
// Track-Changes files, comment sidecars, and generated export folders so Loops
// only scans the real user-editable Studio pages (`project/pages/*.md`) and
// workbooks (`workbook.xlsx`) without corrupting manifests or self-conflicting with exports.
func isIgnoredStudioArtifactFile(rel string) bool {
	norm := strings.ToLower(filepath.ToSlash(rel))
	switch {
	case strings.HasSuffix(norm, "project/doc.json"),
		strings.HasSuffix(norm, "project/suggestions.json"),
		strings.HasSuffix(norm, "project/deck.json"),
		strings.HasSuffix(norm, "project/verify.json"),
		strings.HasSuffix(norm, "sheet/sheet.json"),
		strings.HasSuffix(norm, "sheet/edits.jsonl"),
		strings.HasSuffix(norm, "comments.json"):
		return true
	case strings.Contains(norm, "/exports/") || strings.HasPrefix(norm, "exports/"):
		return true
	default:
		return false
	}
}

// classifyStudioMember checks whether realPath belongs to a Studio Docs (`project/doc.json`)
// or Studio Sheets (`sheet/sheet.json`) workspace, returning (studioKind, studioRoot, studioTab).
func classifyStudioMember(canonProjRoot, realPath, rel string) (kind, studioRoot, studioTab string) {
	normRel := filepath.ToSlash(rel)
	// Case 1: Studio Docs tab markdown `<studioRoot>/project/pages/<tab>.md`
	if idx := strings.Index(normRel, "project/pages/"); idx >= 0 && strings.HasSuffix(strings.ToLower(normRel), ".md") {
		pagesDir := filepath.Dir(realPath)              // .../project/pages
		projectDir := filepath.Dir(pagesDir)            // .../project
		candRoot := filepath.Dir(projectDir)            // .../<studioRoot>
		if isWithinRoot(canonProjRoot, candRoot) {
			if st, err := os.Stat(filepath.Join(candRoot, "project", "doc.json")); err == nil && !st.IsDir() {
				tab := strings.TrimSuffix(filepath.Base(realPath), filepath.Ext(realPath))
				return "docs", candRoot, tab
			}
		}
	}
	// Case 2: Studio Sheets workbook `<studioRoot>/workbook.xlsx`
	if strings.EqualFold(filepath.Base(realPath), "workbook.xlsx") {
		candRoot := filepath.Dir(realPath)
		if isWithinRoot(canonProjRoot, candRoot) {
			if st, err := os.Stat(filepath.Join(candRoot, "sheet", "sheet.json")); err == nil && !st.IsDir() {
				return "sheets", candRoot, ""
			}
		}
	}
	// Case 3: Studio Slides HTML slide `<studioRoot>/project/slides/<slide>.html`
	if idx := strings.Index(normRel, "project/slides/"); idx >= 0 && strings.HasSuffix(strings.ToLower(normRel), ".html") {
		slidesDir := filepath.Dir(realPath)
		projectDir := filepath.Dir(slidesDir)
		candRoot := filepath.Dir(projectDir)
		if isWithinRoot(canonProjRoot, candRoot) {
			if st, err := os.Stat(filepath.Join(candRoot, "project", "deck.json")); err == nil && !st.IsDir() {
				slideID := strings.TrimSuffix(filepath.Base(realPath), filepath.Ext(realPath))
				return "slides", candRoot, slideID
			}
		}
	}
	return "", "", ""
}

func projectOfficeBytes(proj ProjectRef, rel, ext, contentHash string, raw []byte) (officeProjection, bool) {
	cacheKey := ext + "::" + contentHash
	officeProjCacheMu.Lock()
	cached, ok := officeProjCache[cacheKey]
	officeProjCacheMu.Unlock()
	if ok {
		return rebindProjectedRows(cached, proj, rel, contentHash), true
	}

	var built officeProjection
	var valid bool
	switch ext {
	case ".docx":
		built, valid = projectDOCX(raw)
	case ".xlsx":
		built, valid = projectXLSX(raw)
	case ".pptx":
		built, valid = projectPPTX(raw)
	case ".pdf":
		built, valid = projectPDF(raw)
	default:
		return officeProjection{}, false
	}
	if !valid {
		return officeProjection{}, false
	}

	officeProjCacheMu.Lock()
	if len(officeProjCache) > 256 {
		officeProjCache = map[string]officeProjection{}
	}
	officeProjCache[cacheKey] = built
	officeProjCacheMu.Unlock()

	return rebindProjectedRows(built, proj, rel, contentHash), true
}

func rebindProjectedRows(in officeProjection, proj ProjectRef, rel, contentHash string) officeProjection {
	out := in
	if len(in.Rows) > 0 {
		out.Rows = make([]ScannedRow, len(in.Rows))
		for i, r := range in.Rows {
			r.ProjectID = proj.ID
			r.ProjectTitle = proj.Title
			r.RelPath = rel
			r.ContentHash = contentHash
			cpFields := make(map[string]string, len(r.Fields))
			for k, v := range r.Fields {
				cpFields[k] = v
			}
			r.Fields = cpFields
			out.Rows[i] = r
		}
	}
	return out
}

func projectDOCX(raw []byte) (officeProjection, bool) {
	doc, err := formats.ParseDOCX(raw)
	if err != nil {
		return officeProjection{}, false
	}
	var lines []string
	var units []ProjectedUnit
	var rows []ScannedRow
	totalRunes := 0
	paraSeq := 0
	tblSeq := 0

	appendLine := func(text string, u ProjectedUnit) bool {
		clean := strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
		for _, sub := range strings.Split(clean, "\n") {
			sub = strings.TrimSpace(sub)
			if sub == "" {
				continue
			}
			nRunes := len([]rune(sub))
			if totalRunes+nRunes > maxOfficeProjectedRunes {
				return false
			}
			totalRunes += nRunes
			lines = append(lines, sub)
			uCopy := u
			uCopy.LineNum = len(lines)
			uCopy.Text = sub
			units = append(units, uCopy)
		}
		return true
	}

	var walkBlocks func(blocks []formats.Block) bool
	walkBlocks = func(blocks []formats.Block) bool {
		for _, b := range blocks {
			if b.Paragraph != nil {
				paraSeq++
				prefix := ""
				if b.Paragraph.Level >= 1 && b.Paragraph.Level <= 4 {
					prefix = strings.Repeat("#", b.Paragraph.Level) + " "
				} else if b.Paragraph.List {
					prefix = "- "
				}
				txt := strings.TrimSpace(b.Paragraph.Text)
				if txt != "" {
					if !appendLine(prefix+txt, ProjectedUnit{
						Kind:   "docx_para",
						RowIdx: paraSeq,
					}) {
						return false
					}
				}
			}
			if b.Table != nil {
				tblSeq++
				var matrix [][]string
				for _, tr := range b.Table.Rows {
					var rowVals []string
					for _, tc := range tr.Cells {
						var cellParts []string
						if tc != nil {
							for _, cb := range tc.Blocks {
								if cb.Paragraph != nil && strings.TrimSpace(cb.Paragraph.Text) != "" {
									cellParts = append(cellParts, strings.TrimSpace(cb.Paragraph.Text))
								}
							}
						}
						rowVals = append(rowVals, strings.Join(cellParts, " "))
					}
					if len(rowVals) > 0 {
						matrix = append(matrix, rowVals)
					}
				}
				for rIdx, rowVals := range matrix {
					lineStr := "| " + strings.Join(rowVals, " | ") + " |"
					if !appendLine(lineStr, ProjectedUnit{
						Kind:   "docx_cell",
						RowIdx: rIdx + 1,
						Sheet:  fmt.Sprintf("Table%d", tblSeq),
					}) {
						return false
					}
					if rIdx == 0 && len(matrix) >= 2 {
						sep := make([]string, len(rowVals))
						for i := range sep {
							sep[i] = "---"
						}
						_ = appendLine("| "+strings.Join(sep, " | ")+" |", ProjectedUnit{Kind: "docx_cell", RowIdx: 0})
					}
				}
				if len(matrix) >= 2 {
					headers := matrix[0]
					for rIdx := 1; rIdx < len(matrix); rIdx++ {
						rec := matrix[rIdx]
						fields := map[string]string{}
						nonEmpty := false
						for cIdx, h := range headers {
							val := ""
							if cIdx < len(rec) {
								val = strings.TrimSpace(rec[cIdx])
							}
							if val != "" {
								nonEmpty = true
							}
							hClean := strings.TrimSpace(h)
							if hClean != "" {
								fields[hClean] = val
								fields[canonicalCol(hClean)] = val
							}
						}
						if nonEmpty {
							excerpt := "| " + strings.Join(rec, " | ") + " |"
							lineNum := 1
							for li, ln := range lines {
								if ln == excerpt {
									lineNum = li + 1
									break
								}
							}
							rows = append(rows, ScannedRow{
								RowKey:     fmt.Sprintf("table%d-row-%d", tblSeq, rIdx),
								LineNum:    lineNum,
								RawExcerpt: excerpt,
								Fields:     fields,
							})
						}
					}
				}
			}
		}
		return true
	}

	_ = walkBlocks(doc.Blocks)
	if len(lines) == 0 && strings.TrimSpace(doc.Text) != "" {
		for _, ln := range strings.Split(doc.Text, "\n") {
			if strings.TrimSpace(ln) != "" {
				lines = append(lines, strings.TrimSpace(ln))
			}
		}
	}
	content := strings.Join(lines, "\n")
	return officeProjection{
		Content: content,
		Lines:   lines,
		Rows:    rows,
		Units:   units,
	}, true
}

func projectXLSX(raw []byte) (officeProjection, bool) {
	wb, err := formats.ParseXLSX(raw)
	if err != nil {
		return officeProjection{}, false
	}
	var lines []string
	var units []ProjectedUnit
	var rows []ScannedRow
	totalRunes := 0

	for _, sh := range wb.Sheets {
		if sh.Hidden {
			continue
		}
		sheetName := strings.TrimSpace(sh.Name)
		if sheetName == "" {
			sheetName = "Sheet1"
		}
		// Find first non-empty header row if tabular, AND project key-value rows!
		headerRowIdx := -1
		var headers []string
		for rIdx, row := range sh.Rows {
			nonEmptyCols := 0
			for _, v := range row {
				if strings.TrimSpace(v) != "" {
					nonEmptyCols++
				}
			}
			if nonEmptyCols >= 2 && headerRowIdx < 0 {
				headerRowIdx = rIdx
				headers = make([]string, len(row))
				for cIdx, v := range row {
					headers[cIdx] = strings.TrimSpace(v)
				}
			}
			if nonEmptyCols == 0 {
				continue
			}

			// Format clean line representation with cell coordinates.
			var parts []string
			firstValCol := -1
			secondValCol := -1
			for cIdx, v := range row {
				val := strings.TrimSpace(v)
				if val == "" {
					continue
				}
				if firstValCol < 0 {
					firstValCol = cIdx
				} else if secondValCol < 0 {
					secondValCol = cIdx
				}
				colName := sheetscore.ColIndexToName(cIdx)
				if headerRowIdx >= 0 && rIdx > headerRowIdx && cIdx < len(headers) && headers[cIdx] != "" {
					parts = append(parts, fmt.Sprintf("%s(%s%d): %s", headers[cIdx], colName, rIdx+1, val))
				} else {
					parts = append(parts, fmt.Sprintf("%s%d=%s", colName, rIdx+1, val))
				}
			}
			if len(parts) == 0 {
				continue
			}

			var lineText string
			targetCellRef := ""
			// 2-column key/value metric or parameter row (e.g. "企业级框架违约金日费率 | 0.05 %")
			// emits natural `Key: Value` so extractNamedFigures detects cross-doc conflicts with .md/.docx!
			if len(parts) == 2 && firstValCol >= 0 && secondValCol >= 0 && rIdx != headerRowIdx {
				kText := strings.TrimSpace(row[firstValCol])
				vText := strings.TrimSpace(row[secondValCol])
				targetCellRef = fmt.Sprintf("%s%d", sheetscore.ColIndexToName(secondValCol), rIdx+1)
				lineText = fmt.Sprintf("[%s!%s] %s: %s", sheetName, targetCellRef, kText, vText)
			} else {
				if secondValCol >= 0 {
					targetCellRef = fmt.Sprintf("%s%d", sheetscore.ColIndexToName(secondValCol), rIdx+1)
				} else if firstValCol >= 0 {
					targetCellRef = fmt.Sprintf("%s%d", sheetscore.ColIndexToName(firstValCol), rIdx+1)
				}
				lineText = fmt.Sprintf("[%s!R%d] %s", sheetName, rIdx+1, strings.Join(parts, " | "))
			}

			nRunes := len([]rune(lineText))
			if totalRunes+nRunes > maxOfficeProjectedRunes {
				break
			}
			totalRunes += nRunes
			lines = append(lines, lineText)
			lineNo := len(lines)
			units = append(units, ProjectedUnit{
				LineNum: lineNo,
				Kind:    "xlsx_cell",
				Sheet:   sheetName,
				Cell:    targetCellRef,
				RowIdx:  rIdx + 1,
				Text:    lineText,
			})

			if headerRowIdx >= 0 && rIdx > headerRowIdx {
				fields := map[string]string{}
				for cIdx, v := range row {
					val := strings.TrimSpace(v)
					if cIdx < len(headers) && headers[cIdx] != "" {
						fields[headers[cIdx]] = val
						fields[canonicalCol(headers[cIdx])] = val
					}
				}
				rows = append(rows, ScannedRow{
					RowKey:     fmt.Sprintf("%s!R%d", sheetName, rIdx+1),
					LineNum:    lineNo,
					RawExcerpt: lineText,
					Fields:     fields,
				})
			}
		}
	}

	return officeProjection{
		Content: strings.Join(lines, "\n"),
		Lines:   lines,
		Rows:    rows,
		Units:   units,
	}, true
}

// PatchXLSXBytes applies typed literal-cell updates to an OOXML .xlsx archive,
// refusing to overwrite formula cells while automatically recalculating dependent
// workbook formulas via sheetscore.Recalculate().
func PatchXLSXBytes(raw []byte, edits []StructuredEdit) ([]byte, error) {
	if len(raw) == 0 || len(edits) == 0 {
		return nil, ErrOfficePatchUnsupported
	}
	wb, err := sheetscore.ReadXLSXBytes(raw)
	if err != nil || wb == nil || len(wb.Sheets) == 0 {
		return nil, fmt.Errorf("%w: %v", ErrOfficePatchUnsupported, err)
	}

	for _, ed := range edits {
		applied := false
		if ed.Sheet != "" && ed.Cell != "" {
			sh := wb.SheetByName(ed.Sheet)
			r, c, ok := sheetscore.ParseCellRef(ed.Cell)
			if sh == nil || !ok {
				return nil, ErrOfficePatchUnsupported
			}
			cur := sh.Cells[sheetscore.CellCoord{Row: r, Col: c}]
			if cur != nil && strings.TrimSpace(cur.Formula) != "" {
				return nil, fmt.Errorf("%w: refusing to overwrite formula cell %s!%s", ErrOfficePatchUnsupported, ed.Sheet, ed.Cell)
			}
			curStr := ""
			if cur != nil {
				curStr = strings.TrimSpace(cur.EffectiveValue().RawString())
			}
			if ed.ExpectOriginal != "" && !xlsxValueMatches(cur, curStr, ed.ExpectOriginal) {
				return nil, ErrOfficePatchStale
			}
			applyValueToXLSXCell(sh, r, c, cur, ed.ExpectOriginal, ed.Replacement)
			applied = true
		} else if ed.ExpectOriginal != "" {
			// Locate unique non-formula cell matching ExpectOriginal.
			var hitSheet *sheetscore.Sheet
			var hitRow, hitCol int
			var hitCell *sheetscore.Cell
			matches := 0
			for _, sh := range wb.Sheets {
				for coord, cell := range sh.Cells {
					if cell == nil || strings.TrimSpace(cell.Formula) != "" {
						continue
					}
					curStr := strings.TrimSpace(cell.EffectiveValue().RawString())
					if xlsxValueMatches(cell, curStr, ed.ExpectOriginal) {
						hitSheet = sh
						hitRow, hitCol = coord.Row, coord.Col
						hitCell = cell
						matches++
					}
				}
			}
			if matches == 0 {
				return nil, ErrOfficePatchStale
			}
			if matches > 1 {
				return nil, fmt.Errorf("%w: ambiguous target value %q (%d cells)", ErrOfficePatchUnsupported, ed.ExpectOriginal, matches)
			}
			applyValueToXLSXCell(hitSheet, hitRow, hitCol, hitCell, ed.ExpectOriginal, ed.Replacement)
			applied = true
		}
		if !applied {
			return nil, ErrOfficePatchUnsupported
		}
	}

	wb.Recalculate()
	out, err := sheetscore.WriteXLSXBytes(wb)
	if err != nil {
		return nil, err
	}
	out, err = preserveOriginalXLSXCoreProps(raw, out)
	if err != nil {
		return nil, err
	}
	if _, verr := formats.ParseXLSX(out); verr != nil {
		return nil, fmt.Errorf("xlsx postcondition verification failed: %w", verr)
	}
	return out, nil
}

// preserveOriginalXLSXCoreProps copies docProps/core.xml verbatim from raw (when present)
// or replaces dynamic timestamps with a deterministic epoch so PatchXLSXBytes never
// overwrites original workbook authorship/timestamps and produces byte-identical archives
// across candidate preview and promotion.
func preserveOriginalXLSXCoreProps(origZip, generatedZip []byte) ([]byte, error) {
	var origCore []byte
	if origZR, err := zip.NewReader(bytes.NewReader(origZip), int64(len(origZip))); err == nil {
		for _, f := range origZR.File {
			if strings.EqualFold(f.Name, "docProps/core.xml") {
				if rc, oerr := f.Open(); oerr == nil {
					b, rerr := io.ReadAll(io.LimitReader(rc, 256<<10))
					_ = rc.Close()
					if rerr == nil && len(b) > 0 {
						origCore = b
					}
				}
				break
			}
		}
	}
	if len(origCore) == 0 {
		origCore = []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" ` +
			`xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" ` +
			`xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
			`<dc:title></dc:title><dc:creator></dc:creator>` +
			`<dcterms:created xsi:type="dcterms:W3CDTF">2000-01-01T00:00:00Z</dcterms:created>` +
			`<dcterms:modified xsi:type="dcterms:W3CDTF">2000-01-01T00:00:00Z</dcterms:modified>` +
			`</cp:coreProperties>`)
	}

	genZR, err := zip.NewReader(bytes.NewReader(generatedZip), int64(len(generatedZip)))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range genZR.File {
		w, cerr := zw.Create(f.Name)
		if cerr != nil {
			return nil, cerr
		}
		if strings.EqualFold(f.Name, "docProps/core.xml") {
			if _, werr := w.Write(origCore); werr != nil {
				return nil, werr
			}
			continue
		}
		rc, oerr := f.Open()
		if oerr != nil {
			return nil, oerr
		}
		_, cerr = io.Copy(w, rc)
		_ = rc.Close()
		if cerr != nil {
			return nil, cerr
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func xlsxValueMatches(cell *sheetscore.Cell, rawStr, expect string) bool {
	exp := strings.TrimSpace(expect)
	if exp == "" {
		return true
	}
	if rawStr == exp || strings.Contains(rawStr, exp) {
		return true
	}
	if cell != nil && cell.Style.NumFmt != "" {
		formatted := strings.TrimSpace(sheetscore.FormatCellValue(cell.EffectiveValue(), cell.Style.NumFmt))
		if formatted == exp || strings.Contains(formatted, exp) {
			return true
		}
	}
	// Numeric comparison ignoring trailing units ("0.05 %" vs 0.0005 or 0.05)
	numClean := strings.TrimSpace(strings.TrimSuffix(strings.ReplaceAll(exp, ",", ""), "%"))
	if fExp, err := strconv.ParseFloat(numClean, 64); err == nil && cell != nil && cell.EffectiveValue().Kind == sheetscore.ValNumber {
		v := cell.EffectiveValue().Num
		if v == fExp || (strings.Contains(exp, "%") && (v*100 == fExp || fmt.Sprintf("%.4f", v*100) == fmt.Sprintf("%.4f", fExp))) {
			return true
		}
	}
	return false
}

func applyValueToXLSXCell(sh *sheetscore.Sheet, r, c int, prev *sheetscore.Cell, expectOrig, repl string) {
	var style sheetscore.CellStyle
	if prev != nil {
		style = prev.Style
	}
	replTrim := strings.TrimSpace(repl)
	// If the cell was a pure number (or percent formatted number) and replacement is numeric, store as number!
	numCand := strings.TrimSpace(strings.ReplaceAll(replTrim, ",", ""))
	isPctStr := strings.HasSuffix(numCand, "%")
	if isPctStr {
		numCand = strings.TrimSpace(strings.TrimSuffix(numCand, "%"))
	}
	if f, err := strconv.ParseFloat(numCand, 64); err == nil {
		if isPctStr && prev != nil && prev.EffectiveValue().Kind == sheetscore.ValNumber && strings.Contains(prev.Style.NumFmt, "%") {
			val := sheetscore.NumVal(f / 100.0)
			sh.Cells[sheetscore.CellCoord{Row: r, Col: c}] = &sheetscore.Cell{Raw: val, Cached: val, Style: style}
			return
		}
		if !isPctStr {
			val := sheetscore.NumVal(f)
			sh.Cells[sheetscore.CellCoord{Row: r, Col: c}] = &sheetscore.Cell{Raw: val, Cached: val, Style: style}
			return
		}
	}
	nextStr := replTrim
	if prev != nil && prev.EffectiveValue().Kind == sheetscore.ValString && expectOrig != "" {
		curS := prev.EffectiveValue().Str
		if strings.Contains(curS, expectOrig) && curS != expectOrig {
			nextStr = strings.Replace(curS, expectOrig, replTrim, 1)
		}
	}
	val := sheetscore.StrVal(nextStr)
	sh.Cells[sheetscore.CellCoord{Row: r, Col: c}] = &sheetscore.Cell{Raw: val, Cached: val, Style: style}
}

// PatchDOCXBytes performs surgical OOXML patching on word/document.xml while copying
// every untouched ZIP member byte-for-byte (preserving styles, media, headers/footers,
// and relationships) and verifying the output with formats.ParseDOCX.
func PatchDOCXBytes(raw []byte, edits []StructuredEdit) ([]byte, error) {
	if len(raw) == 0 || len(edits) == 0 {
		return nil, ErrOfficePatchUnsupported
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid docx zip: %v", ErrOfficePatchUnsupported, err)
	}

	var docXML []byte
	for _, f := range zr.File {
		low := strings.ToLower(f.Name)
		if strings.Contains(low, "vbaproject.bin") || strings.Contains(low, "encryptedpackage") {
			return nil, fmt.Errorf("%w: macro or encrypted docx refused", ErrOfficePatchUnsupported)
		}
		if f.Name == "word/document.xml" {
			rc, oerr := f.Open()
			if oerr != nil {
				return nil, oerr
			}
			docXML, oerr = io.ReadAll(io.LimitReader(rc, maxOfficeScanFileBytes+1))
			_ = rc.Close()
			if oerr != nil || int64(len(docXML)) > maxOfficeScanFileBytes {
				return nil, ErrOfficePatchUnsupported
			}
		}
	}
	if len(docXML) == 0 {
		return nil, fmt.Errorf("%w: missing word/document.xml", ErrOfficePatchUnsupported)
	}

	patchedXML := string(docXML)
	for _, ed := range edits {
		switch ed.Op {
		case "append_paragraph":
			patchedXML, err = appendDOCXParagraphsXML(patchedXML, ed.Replacement)
			if err != nil {
				return nil, err
			}
		default:
			patchedXML, err = replaceDOCXSpanXML(patchedXML, ed.ExpectOriginal, ed.Replacement)
			if err != nil {
				return nil, err
			}
		}
	}

	var outBuf bytes.Buffer
	zw := zip.NewWriter(&outBuf)
	for _, f := range zr.File {
		hdr := f.FileHeader
		if f.Name == "word/document.xml" {
			hdr.Method = zip.Deflate
			w, werr := zw.CreateHeader(&hdr)
			if werr != nil {
				return nil, werr
			}
			if _, werr := w.Write([]byte(patchedXML)); werr != nil {
				return nil, werr
			}
			continue
		}
		// Copy untouched zip entry raw or verbatim bytes!
		w, werr := zw.CreateRaw(&hdr)
		if werr == nil {
			rawComp, rerr := f.OpenRaw()
			if rerr == nil {
				if _, cerr := io.Copy(w, rawComp); cerr != nil {
					return nil, cerr
				}
				continue
			}
		}
		rc, oerr := f.Open()
		if oerr != nil {
			return nil, oerr
		}
		cw, cerr := zw.CreateHeader(&f.FileHeader)
		if cerr != nil {
			_ = rc.Close()
			return nil, cerr
		}
		_, cerr = io.Copy(cw, rc)
		_ = rc.Close()
		if cerr != nil {
			return nil, cerr
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	outBytes := outBuf.Bytes()
	if _, verr := formats.ParseDOCX(outBytes); verr != nil {
		return nil, fmt.Errorf("docx postcondition verification failed: %w", verr)
	}
	return outBytes, nil
}

type docxTextToken struct {
	startTagStart int
	textStart     int
	textEnd       int
	endTagEnd     int
	decoded       string
}

func replaceDOCXSpanXML(xmlStr, expectOrig, replacement string) (string, error) {
	orig := strings.TrimSpace(expectOrig)
	if orig == "" {
		return "", ErrOfficePatchUnsupported
	}

	// Locate <w:p ...> ... </w:p> paragraphs and match concatenated <w:t> text.
	pRanges := findDOCXParagraphRanges(xmlStr)
	var hitStart, hitEnd int
	var hitTokens []docxTextToken
	var hitConcat string
	hitCount := 0

	for _, pr := range pRanges {
		pXML := xmlStr[pr[0]:pr[1]]
		// Refuse paragraphs containing tracked changes (<w:ins, <w:del) or complex fields (<w:fldChar)
		if strings.Contains(pXML, "<w:ins") || strings.Contains(pXML, "<w:del") || strings.Contains(pXML, "<w:fldChar") {
			continue
		}
		toks := extractDOCXTextTokens(pXML)
		if len(toks) == 0 {
			continue
		}
		var sb strings.Builder
		for _, tk := range toks {
			sb.WriteString(tk.decoded)
		}
		concat := sb.String()
		if strings.Contains(concat, orig) {
			hitCount += strings.Count(concat, orig)
			hitStart, hitEnd = pr[0], pr[1]
			hitTokens = toks
			hitConcat = concat
		}
	}
	if hitCount == 0 {
		return "", ErrOfficePatchStale
	}
	if hitCount > 1 {
		return "", fmt.Errorf("%w: target text %q appears %d times in docx", ErrOfficePatchUnsupported, orig, hitCount)
	}

	byteIdx := strings.Index(hitConcat, orig)
	matchStartRune := len([]rune(hitConcat[:byteIdx]))
	matchEndRune := matchStartRune + len([]rune(orig))

	// Splice across runs inside the matched paragraph while preserving the first affected run's <w:rPr>!
	pXML := xmlStr[hitStart:hitEnd]
	type tokenPatch struct {
		tok     docxTextToken
		newText string
	}
	var patches []tokenPatch
	curRune := 0
	inserted := false
	for _, tk := range hitTokens {
		r := []rune(tk.decoded)
		tStart := curRune
		tEnd := curRune + len(r)
		curRune = tEnd
		if tEnd <= matchStartRune || tStart >= matchEndRune {
			continue
		}
		var next strings.Builder
		if tStart < matchStartRune {
			next.WriteString(string(r[:matchStartRune-tStart]))
		}
		if !inserted {
			next.WriteString(replacement)
			inserted = true
		}
		if tEnd > matchEndRune {
			next.WriteString(string(r[matchEndRune-tStart:]))
		}
		patches = append(patches, tokenPatch{tok: tk, newText: next.String()})
	}

	// Apply patches in reverse offset order inside pXML.
	for i := len(patches) - 1; i >= 0; i-- {
		pt := patches[i]
		escaped := escapeXMLText(pt.newText)
		replacementElem := `<w:t xml:space="preserve">` + escaped + `</w:t>`
		pXML = pXML[:pt.tok.startTagStart] + replacementElem + pXML[pt.tok.endTagEnd:]
	}
	return xmlStr[:hitStart] + pXML + xmlStr[hitEnd:], nil
}

func appendDOCXParagraphsXML(xmlStr, markdownBlock string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(markdownBlock), "\r\n", "\n"), "\n")
	var pBuilder strings.Builder
	for _, ln := range lines {
		clean := strings.TrimSpace(ln)
		if clean == "" {
			continue
		}
		bold := false
		if strings.HasPrefix(clean, "#") {
			clean = strings.TrimSpace(strings.TrimLeft(clean, "#"))
			bold = true
		}
		pBuilder.WriteString(`<w:p><w:r>`)
		if bold {
			pBuilder.WriteString(`<w:rPr><w:b/></w:rPr>`)
		}
		pBuilder.WriteString(`<w:t xml:space="preserve">`)
		pBuilder.WriteString(escapeXMLText(clean))
		pBuilder.WriteString(`</w:t></w:r></w:p>`)
	}
	insertFrag := pBuilder.String()
	if insertFrag == "" {
		return xmlStr, nil
	}
	// Insert right before the body-level <w:sectPr or </w:body>.
	bodyEnd := strings.LastIndex(xmlStr, "</w:body>")
	if bodyEnd < 0 {
		return "", ErrOfficePatchUnsupported
	}
	insertPos := bodyEnd
	if sectIdx := strings.LastIndex(xmlStr[:bodyEnd], "<w:sectPr"); sectIdx >= 0 {
		insertPos = sectIdx
	}
	return xmlStr[:insertPos] + insertFrag + xmlStr[insertPos:], nil
}

func findDOCXParagraphRanges(xmlStr string) [][2]int {
	var out [][2]int
	pos := 0
	for pos < len(xmlStr) {
		idx := strings.Index(xmlStr[pos:], "<w:p")
		if idx < 0 {
			break
		}
		start := pos + idx
		after := start + 4
		if after >= len(xmlStr) || (xmlStr[after] != '>' && xmlStr[after] != ' ' && xmlStr[after] != '\t' && xmlStr[after] != '\r' && xmlStr[after] != '\n' && xmlStr[after] != '/') {
			pos = after
			continue
		}
		if closeSelf := strings.IndexByte(xmlStr[start:], '>'); closeSelf > 0 && xmlStr[start+closeSelf-1] == '/' {
			pos = start + closeSelf + 1
			continue
		}
		endIdx := strings.Index(xmlStr[after:], "</w:p>")
		if endIdx < 0 {
			break
		}
		end := after + endIdx + len("</w:p>")
		out = append(out, [2]int{start, end})
		pos = end
	}
	return out
}

func extractDOCXTextTokens(pXML string) []docxTextToken {
	var out []docxTextToken
	pos := 0
	for pos < len(pXML) {
		idx := strings.Index(pXML[pos:], "<w:t")
		if idx < 0 {
			break
		}
		tagStart := pos + idx
		after := tagStart + 4
		if after >= len(pXML) || (pXML[after] != '>' && pXML[after] != ' ') {
			pos = after
			continue
		}
		gt := strings.IndexByte(pXML[tagStart:], '>')
		if gt < 0 {
			break
		}
		if pXML[tagStart+gt-1] == '/' {
			pos = tagStart + gt + 1
			continue
		}
		textStart := tagStart + gt + 1
		closeIdx := strings.Index(pXML[textStart:], "</w:t>")
		if closeIdx < 0 {
			break
		}
		textEnd := textStart + closeIdx
		endTagEnd := textEnd + len("</w:t>")
		rawInner := pXML[textStart:textEnd]
		var decoded string
		dec := xml.NewDecoder(strings.NewReader("<t>" + rawInner + "</t>"))
		var elem struct {
			Text string `xml:",chardata"`
		}
		if err := dec.Decode(&elem); err == nil {
			decoded = elem.Text
		} else {
			decoded = rawInner
		}
		out = append(out, docxTextToken{
			startTagStart: tagStart,
			textStart:     textStart,
			textEnd:       textEnd,
			endTagEnd:     endTagEnd,
			decoded:       decoded,
		})
		pos = endTagEnd
	}
	return out
}

func escapeXMLText(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}
