package loop

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"agentlite/internal/artifact/formats"
)

// ==================== PPTX PROJECTION & SURGICAL OOXML PATCHING ====================

func projectPPTX(raw []byte) (officeProjection, bool) {
	deck, err := formats.ParsePPTX(raw)
	if err != nil || len(deck.Slides) == 0 {
		return officeProjection{}, false
	}

	var lines []string
	var units []ProjectedUnit
	var rows []ScannedRow
	totalRunes := 0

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

	for sIdx, sl := range deck.Slides {
		slideName := fmt.Sprintf("Slide%d", sIdx+1)
		prefix := "[" + slideName + "] "
		if t := strings.TrimSpace(sl.Title); t != "" {
			for _, tln := range strings.Split(t, "\n") {
				tln = strings.TrimSpace(tln)
				if tln != "" {
					if !appendLine(prefix+"# "+tln, ProjectedUnit{
						Kind:   "pptx_text",
						Sheet:  slideName,
						RowIdx: sIdx + 1,
					}) {
						break
					}
				}
			}
		}

		// Extract structured table rows from slide graphicFrames while collecting cell strings to avoid duplicate lines.
		tableCellSet := map[string]bool{}
		tblSeq := 0
		for _, sh := range sl.Shapes {
			for _, blk := range sh.Blocks {
				if blk.Table == nil {
					continue
				}
				tblSeq++
				var matrix [][]string
				for _, tr := range blk.Table.Rows {
					var rowVals []string
					for _, tc := range tr.Cells {
						var parts []string
						if tc != nil {
							for _, cb := range tc.Blocks {
								if cb.Paragraph != nil {
									txt := strings.TrimSpace(cb.Paragraph.Text)
									if txt != "" {
										parts = append(parts, txt)
										tableCellSet[txt] = true
									}
								}
							}
						}
						rowVals = append(rowVals, strings.Join(parts, " "))
					}
					if len(rowVals) > 0 {
						matrix = append(matrix, rowVals)
					}
				}
				for rIdx, rowVals := range matrix {
					if !appendLine(prefix+"| "+strings.Join(rowVals, " | ")+" |", ProjectedUnit{
						Kind:   "pptx_cell",
						Sheet:  slideName,
						RowIdx: rIdx + 1,
					}) {
						break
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
							ch := canonicalCol(h)
							if ch != "" {
								fields[ch] = val
							}
						}
						if nonEmpty {
							rows = append(rows, ScannedRow{
								RowKey:     fmt.Sprintf("%s:T%d:R%d", slideName, tblSeq, rIdx+1),
								LineNum:    len(lines),
								RawExcerpt: strings.Join(rec, " | "),
								Fields:     fields,
							})
						}
					}
				}
			}
		}

		for _, bodyTxt := range sl.Body {
			clean := strings.TrimSpace(bodyTxt)
			if clean == "" || tableCellSet[clean] {
				continue
			}
			if !appendLine(prefix+clean, ProjectedUnit{
				Kind:   "pptx_text",
				Sheet:  slideName,
				RowIdx: sIdx + 1,
			}) {
				break
			}
		}

		if notes := strings.TrimSpace(sl.Notes); notes != "" {
			notePrefix := "[" + slideName + " Notes] "
			for _, nln := range strings.Split(notes, "\n") {
				nln = strings.TrimSpace(nln)
				if nln != "" {
					if !appendLine(notePrefix+nln, ProjectedUnit{
						Kind:   "pptx_notes",
						Sheet:  slideName,
						RowIdx: sIdx + 1,
					}) {
						break
					}
				}
			}
		}
	}

	if len(lines) == 0 {
		return officeProjection{}, false
	}
	return officeProjection{
		Content: strings.Join(lines, "\n"),
		Lines:   lines,
		Rows:    rows,
		Units:   units,
	}, true
}

// PatchPPTXBytes performs surgical OOXML text replacement across DrawingML <a:p>/<a:t>
// runs inside ppt/slides/slide*.xml while preserving all slide layouts, themes, media,
// and run formatting (<a:rPr>), verifying the output with formats.ParsePPTX.
func PatchPPTXBytes(raw []byte, edits []StructuredEdit) ([]byte, error) {
	if len(raw) == 0 || len(edits) == 0 {
		return nil, ErrOfficePatchUnsupported
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid pptx zip: %v", ErrOfficePatchUnsupported, err)
	}

	slideXMLs := map[string]string{}
	var slideNames []string
	for _, f := range zr.File {
		low := strings.ToLower(f.Name)
		if strings.Contains(low, "vbaproject.bin") || strings.Contains(low, "encryptedpackage") {
			return nil, fmt.Errorf("%w: macro or encrypted pptx refused", ErrOfficePatchUnsupported)
		}
		if strings.HasPrefix(f.Name, "ppt/slides/slide") && strings.HasSuffix(f.Name, ".xml") {
			rc, oerr := f.Open()
			if oerr != nil {
				return nil, oerr
			}
			b, rerr := io.ReadAll(io.LimitReader(rc, maxOfficeScanFileBytes+1))
			_ = rc.Close()
			if rerr != nil || int64(len(b)) > maxOfficeScanFileBytes {
				return nil, ErrOfficePatchUnsupported
			}
			slideXMLs[f.Name] = string(b)
			slideNames = append(slideNames, f.Name)
		}
	}
	if len(slideNames) == 0 {
		return nil, fmt.Errorf("%w: missing ppt/slides/slide*.xml", ErrOfficePatchUnsupported)
	}
	sort.Strings(slideNames)

	modifiedSlides := map[string]bool{}
	for _, ed := range edits {
		orig := strings.TrimSpace(ed.ExpectOriginal)
		if idx := strings.Index(orig, "] "); idx > 0 && strings.HasPrefix(orig, "[Slide") {
			orig = strings.TrimSpace(orig[idx+2:])
		}
		orig = strings.TrimSpace(strings.TrimPrefix(orig, "# "))
		if orig == "" {
			return nil, ErrOfficePatchUnsupported
		}

		var candidates []string
		if strings.HasPrefix(ed.Sheet, "Slide") {
			if n, nerr := strconv.Atoi(strings.TrimPrefix(ed.Sheet, "Slide")); nerr == nil && n >= 1 {
				preferred := fmt.Sprintf("ppt/slides/slide%d.xml", n)
				if _, ok := slideXMLs[preferred]; ok {
					candidates = []string{preferred}
				}
			}
		}
		if len(candidates) == 0 {
			candidates = slideNames
		}

		hitSlide := ""
		patchedSlide := ""
		totalHits := 0
		for _, sName := range candidates {
			nextXML, hits, serr := replaceDrawingMLSpanXML(slideXMLs[sName], orig, ed.Replacement)
			if serr != nil {
				return nil, serr
			}
			if hits > 0 {
				totalHits += hits
				hitSlide = sName
				patchedSlide = nextXML
			}
		}
		// Fallback to all slides if preferred slide had 0 hits (e.g. reordered slide list vs XML numbering).
		if totalHits == 0 && len(candidates) < len(slideNames) {
			for _, sName := range slideNames {
				nextXML, hits, serr := replaceDrawingMLSpanXML(slideXMLs[sName], orig, ed.Replacement)
				if serr != nil {
					return nil, serr
				}
				if hits > 0 {
					totalHits += hits
					hitSlide = sName
					patchedSlide = nextXML
				}
			}
		}
		if totalHits == 0 {
			return nil, ErrOfficePatchStale
		}
		if totalHits > 1 {
			return nil, fmt.Errorf("%w: target text %q appears %d times in pptx", ErrOfficePatchUnsupported, orig, totalHits)
		}
		slideXMLs[hitSlide] = patchedSlide
		modifiedSlides[hitSlide] = true
	}

	var outBuf bytes.Buffer
	zw := zip.NewWriter(&outBuf)
	for _, f := range zr.File {
		hdr := f.FileHeader
		if modifiedSlides[f.Name] {
			hdr.Method = zip.Deflate
			w, werr := zw.CreateHeader(&hdr)
			if werr != nil {
				return nil, werr
			}
			if _, werr := w.Write([]byte(slideXMLs[f.Name])); werr != nil {
				return nil, werr
			}
			continue
		}
		w, werr := zw.CreateRaw(&hdr)
		if werr == nil {
			if rawComp, rerr := f.OpenRaw(); rerr == nil {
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
	if _, verr := formats.ParsePPTX(outBytes); verr != nil {
		return nil, fmt.Errorf("pptx postcondition verification failed: %w", verr)
	}
	return outBytes, nil
}

func replaceDrawingMLSpanXML(xmlStr, orig, replacement string) (string, int, error) {
	pRanges := findXMLTagRanges(xmlStr, "<a:p", "</a:p>")
	var hitStart, hitEnd int
	var hitTokens []docxTextToken
	var hitConcat string
	hitCount := 0

	for _, pr := range pRanges {
		pXML := xmlStr[pr[0]:pr[1]]
		toks := extractXMLTextTokens(pXML, "<a:t", "</a:t>")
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
	if hitCount != 1 {
		return xmlStr, hitCount, nil
	}

	byteIdx := strings.Index(hitConcat, orig)
	matchStartRune := len([]rune(hitConcat[:byteIdx]))
	matchEndRune := matchStartRune + len([]rune(orig))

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

	for i := len(patches) - 1; i >= 0; i-- {
		pt := patches[i]
		escaped := escapeXMLText(pt.newText)
		replacementElem := `<a:t>` + escaped + `</a:t>`
		pXML = pXML[:pt.tok.startTagStart] + replacementElem + pXML[pt.tok.endTagEnd:]
	}
	return xmlStr[:hitStart] + pXML + xmlStr[hitEnd:], 1, nil
}

func findXMLTagRanges(xmlStr, openPrefix, closeTag string) [][2]int {
	var out [][2]int
	pos := 0
	pLen := len(openPrefix)
	for pos < len(xmlStr) {
		idx := strings.Index(xmlStr[pos:], openPrefix)
		if idx < 0 {
			break
		}
		start := pos + idx
		after := start + pLen
		if after >= len(xmlStr) || (xmlStr[after] != '>' && xmlStr[after] != ' ' && xmlStr[after] != '\t' && xmlStr[after] != '\r' && xmlStr[after] != '\n' && xmlStr[after] != '/') {
			pos = after
			continue
		}
		if closeSelf := strings.IndexByte(xmlStr[start:], '>'); closeSelf > 0 && xmlStr[start+closeSelf-1] == '/' {
			pos = start + closeSelf + 1
			continue
		}
		endIdx := strings.Index(xmlStr[after:], closeTag)
		if endIdx < 0 {
			break
		}
		end := after + endIdx + len(closeTag)
		out = append(out, [2]int{start, end})
		pos = end
	}
	return out
}

func extractXMLTextTokens(pXML, openPrefix, closeTag string) []docxTextToken {
	var out []docxTextToken
	pos := 0
	pLen := len(openPrefix)
	for pos < len(pXML) {
		idx := strings.Index(pXML[pos:], openPrefix)
		if idx < 0 {
			break
		}
		tagStart := pos + idx
		after := tagStart + pLen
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
		closeIdx := strings.Index(pXML[textStart:], closeTag)
		if closeIdx < 0 {
			break
		}
		textEnd := textStart + closeIdx
		endTagEnd := textEnd + len(closeTag)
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

// ==================== STUDIO SLIDES HTML PROJECTION ====================

var (
	htmlStripBlockRE = regexp.MustCompile(`(?is)<(script|style|svg|noscript)[^>]*>.*?</(script|style|svg|noscript)>|<!--.*?-->`)
	htmlBreakTagRE   = regexp.MustCompile(`(?i)</?(p|div|li|tr|h[1-6]|section|article|header|footer|br)\b[^>]*>`)
	htmlCellEndRE    = regexp.MustCompile(`(?i)</t[dh]>`)
	htmlAnyTagRE     = regexp.MustCompile(`<[^>]+>`)
)

func projectStudioSlideHTML(raw []byte) (string, []string, bool) {
	if !utf8.Valid(raw) || bytes.Contains(raw, []byte{0}) {
		return "", nil, false
	}
	cleaned := htmlStripBlockRE.ReplaceAllString(string(raw), " ")
	cleaned = htmlCellEndRE.ReplaceAllString(cleaned, " | ")
	cleaned = htmlBreakTagRE.ReplaceAllString(cleaned, "\n")
	cleaned = htmlAnyTagRE.ReplaceAllString(cleaned, " ")
	cleaned = html.UnescapeString(cleaned)

	var lines []string
	totalRunes := 0
	for _, ln := range strings.Split(cleaned, "\n") {
		fields := strings.Fields(ln)
		if len(fields) == 0 {
			continue
		}
		norm := strings.TrimSpace(strings.Trim(strings.Join(fields, " "), "| "))
		if norm == "" {
			continue
		}
		nr := len([]rune(norm))
		if totalRunes+nr > maxOfficeProjectedRunes {
			break
		}
		totalRunes += nr
		lines = append(lines, norm)
	}
	if len(lines) == 0 {
		return "", nil, false
	}
	return strings.Join(lines, "\n"), lines, true
}

// ==================== BOUNDED PURE-GO PDF TEXT PROJECTION ====================

const maxPDFDecompressedStreamBytes = 4 << 20 // 4 MB cap per PDF content stream

func projectPDF(raw []byte) (officeProjection, bool) {
	if len(raw) < 16 {
		return officeProjection{}, false
	}
	head := raw
	if len(head) > 1024 {
		head = head[:1024]
	}
	if !bytes.Contains(head, []byte("%PDF-")) {
		return officeProjection{}, false
	}
	// Encrypted PDFs cannot be reliably text-extracted without user keys; keep flagged unreadable.
	if bytes.Contains(raw, []byte("/Encrypt")) {
		return officeProjection{}, false
	}

	var lines []string
	var units []ProjectedUnit
	totalRunes := 0
	meaningfulRunes := 0
	streamIdx := 0

	appendPDFLine := func(pageSeq int, text string) bool {
		clean := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
		if clean == "" {
			return true
		}
		lineMeaningful := 0
		for _, r := range clean {
			if unicode.IsLetter(r) || unicode.IsDigit(r) || (r >= 0x4E00 && r <= 0x9FFF) {
				lineMeaningful++
			}
		}
		if lineMeaningful == 0 {
			return true
		}
		nr := len([]rune(clean))
		if totalRunes+nr > maxOfficeProjectedRunes {
			return false
		}
		totalRunes += nr
		meaningfulRunes += lineMeaningful
		prefixed := fmt.Sprintf("[Page%d] %s", max(1, pageSeq), clean)
		lines = append(lines, prefixed)
		units = append(units, ProjectedUnit{
			LineNum: len(lines),
			Kind:    "pdf_text",
			Sheet:   fmt.Sprintf("Page%d", max(1, pageSeq)),
			RowIdx:  max(1, pageSeq),
			Text:    prefixed,
		})
		return true
	}

	pos := 0
	pageEst := 0
	for pos < len(raw) {
		idx := bytes.Index(raw[pos:], []byte("stream"))
		if idx < 0 {
			break
		}
		sPos := pos + idx
		// Guard against matching "endstream"
		if sPos >= 3 && bytes.Equal(raw[sPos-3:sPos], []byte("end")) {
			pos = sPos + 6
			continue
		}
		dataStart := sPos + len("stream")
		if dataStart < len(raw) && raw[dataStart] == '\r' {
			dataStart++
		}
		if dataStart >= len(raw) || raw[dataStart] != '\n' {
			pos = dataStart
			continue
		}
		dataStart++

		endRel := bytes.Index(raw[dataStart:], []byte("endstream"))
		if endRel < 0 {
			break
		}
		dataEnd := dataStart + endRel
		pos = dataEnd + len("endstream")

		// Inspect object dictionary header right before "stream"
		dictStart := max(0, sPos-512)
		dict := raw[dictStart:sPos]
		if bytes.Contains(dict, []byte("/Subtype /Image")) || bytes.Contains(dict, []byte("/Subtype/Image")) ||
			bytes.Contains(dict, []byte("/DCTDecode")) || bytes.Contains(dict, []byte("/JPXDecode")) ||
			bytes.Contains(dict, []byte("/Type /XRef")) || bytes.Contains(dict, []byte("/Type/XRef")) ||
			bytes.Contains(dict, []byte("/Subtype /XML")) {
			continue
		}

		streamBytes := bytes.TrimRight(raw[dataStart:dataEnd], "\r\n")
		var decoded []byte
		if bytes.Contains(dict, []byte("/FlateDecode")) {
			if bytes.Contains(dict, []byte("/ASCII85Decode")) || bytes.Contains(dict, []byte("/LZWDecode")) {
				continue
			}
			zr, zerr := zlib.NewReader(bytes.NewReader(streamBytes))
			if zerr != nil {
				continue
			}
			var derr error
			decoded, derr = io.ReadAll(io.LimitReader(zr, maxPDFDecompressedStreamBytes+1))
			_ = zr.Close()
			if derr != nil || len(decoded) > maxPDFDecompressedStreamBytes {
				continue
			}
		} else if !bytes.Contains(dict, []byte("/Filter")) {
			if len(streamBytes) > maxPDFDecompressedStreamBytes {
				continue
			}
			decoded = streamBytes
		} else {
			continue
		}

		if !bytes.Contains(decoded, []byte("BT")) {
			continue
		}
		streamIdx++
		pageEst++
		extracted := extractPDFContentStreamLines(decoded)
		for _, ln := range extracted {
			if !appendPDFLine(pageEst, ln) {
				break
			}
		}
		if totalRunes >= maxOfficeProjectedRunes {
			break
		}
	}

	if meaningfulRunes < 4 || len(lines) == 0 {
		return officeProjection{}, false
	}
	return officeProjection{
		Content: strings.Join(lines, "\n"),
		Lines:   lines,
		Units:   units,
	}, true
}

func extractPDFContentStreamLines(stream []byte) []string {
	var out []string
	pos := 0
	for pos < len(stream) {
		btIdx := bytes.Index(stream[pos:], []byte("BT"))
		if btIdx < 0 {
			break
		}
		btPos := pos + btIdx
		if btPos > 0 && isPDFTokenChar(stream[btPos-1]) {
			pos = btPos + 2
			continue
		}
		bodyStart := btPos + 2
		if bodyStart < len(stream) && isPDFTokenChar(stream[bodyStart]) {
			pos = bodyStart
			continue
		}
		etRel := findPDFOperatorET(stream[bodyStart:])
		var block []byte
		if etRel < 0 {
			block = stream[bodyStart:]
			pos = len(stream)
		} else {
			block = stream[bodyStart : bodyStart+etRel]
			pos = bodyStart + etRel + 2
		}
		out = append(out, parsePDFTextBlock(block)...)
	}
	return out
}

func findPDFOperatorET(b []byte) int {
	p := 0
	for p < len(b) {
		switch b[p] {
		case '(':
			_, next := readPDFLiteralString(b, p)
			p = next
		case '<':
			if p+1 < len(b) && b[p+1] == '<' {
				p += 2
				continue
			}
			_, next := readPDFHexString(b, p)
			p = next
		case '%':
			nl := bytes.IndexByte(b[p:], '\n')
			if nl < 0 {
				return -1
			}
			p += nl + 1
		default:
			if b[p] == 'E' && p+1 < len(b) && b[p+1] == 'T' &&
				(p == 0 || !isPDFTokenChar(b[p-1])) &&
				(p+2 == len(b) || !isPDFTokenChar(b[p+2])) {
				return p
			}
			p++
		}
	}
	return -1
}

func isPDFTokenChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '*' || c == '\'' || c == '"'
}

func parsePDFTextBlock(block []byte) []string {
	var lines []string
	var cur strings.Builder
	flushLine := func() {
		s := strings.TrimSpace(cur.String())
		cur.Reset()
		if s != "" {
			lines = append(lines, s)
		}
	}

	var pendingStrings []string
	var pendingNums []float64
	hasLastTmY := false
	lastTmY := 0.0

	p := 0
	for p < len(block) {
		c := block[p]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == 0 || c == '\f':
			p++
		case c == '%':
			nl := bytes.IndexByte(block[p:], '\n')
			if nl < 0 {
				p = len(block)
			} else {
				p += nl + 1
			}
		case c == '(':
			rawBytes, next := readPDFLiteralString(block, p)
			pendingStrings = append(pendingStrings, decodePDFStringBytes(rawBytes))
			p = next
		case c == '<':
			if p+1 < len(block) && block[p+1] == '<' {
				p += 2
				continue
			}
			rawBytes, next := readPDFHexString(block, p)
			pendingStrings = append(pendingStrings, decodePDFStringBytes(rawBytes))
			p = next
		case c == '[':
			arrText, next := readPDFTJArray(block, p)
			pendingStrings = append(pendingStrings, arrText)
			p = next
		case c == '/':
			// Skip PDF Name operand (e.g. /F1)
			p++
			for p < len(block) && isPDFTokenChar(block[p]) {
				p++
			}
			pendingNums = nil
		default:
			start := p
			for p < len(block) && !isPDFDelimiterOrSpace(block[p]) {
				p++
			}
			if p == start {
				p++
				continue
			}
			tok := string(block[start:p])
			if num, err := strconv.ParseFloat(tok, 64); err == nil {
				pendingNums = append(pendingNums, num)
				continue
			}
			switch tok {
			case "Tj", "TJ":
				for _, s := range pendingStrings {
					cur.WriteString(s)
				}
			case "'", "\"":
				flushLine()
				for _, s := range pendingStrings {
					cur.WriteString(s)
				}
			case "T*":
				flushLine()
			case "Td", "TD":
				if len(pendingNums) >= 2 && math.Abs(pendingNums[len(pendingNums)-1]) > 0.5 {
					flushLine()
				} else if cur.Len() > 0 && len(pendingNums) >= 2 && pendingNums[len(pendingNums)-2] > 1.0 {
					cur.WriteByte(' ')
				}
			case "Tm":
				if len(pendingNums) >= 6 {
					ty := pendingNums[len(pendingNums)-1]
					if hasLastTmY && math.Abs(ty-lastTmY) > 1.5 {
						flushLine()
					}
					lastTmY = ty
					hasLastTmY = true
				}
			}
			pendingStrings = nil
			pendingNums = nil
		}
	}
	flushLine()
	return lines
}

func isPDFDelimiterOrSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', 0, '\f', '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	default:
		return false
	}
}

func readPDFLiteralString(b []byte, start int) ([]byte, int) {
	var out []byte
	depth := 0
	i := start
	for i < len(b) {
		ch := b[i]
		if ch == '(' {
			if depth > 0 {
				out = append(out, '(')
			}
			depth++
			i++
			continue
		}
		if ch == ')' {
			depth--
			i++
			if depth <= 0 {
				return out, i
			}
			out = append(out, ')')
			continue
		}
		if ch == '\\' && i+1 < len(b) {
			i++
			esc := b[i]
			switch esc {
			case 'n':
				out = append(out, '\n')
				i++
			case 'r':
				out = append(out, '\r')
				i++
			case 't':
				out = append(out, '\t')
				i++
			case 'b':
				out = append(out, '\b')
				i++
			case 'f':
				out = append(out, '\f')
				i++
			case '(', ')', '\\':
				out = append(out, esc)
				i++
			case '\r':
				i++
				if i < len(b) && b[i] == '\n' {
					i++
				}
			case '\n':
				i++
			default:
				if esc >= '0' && esc <= '7' {
					val := int(esc - '0')
					i++
					for k := 0; k < 2 && i < len(b) && b[i] >= '0' && b[i] <= '7'; k++ {
						val = val*8 + int(b[i]-'0')
						i++
					}
					out = append(out, byte(val))
				} else {
					out = append(out, esc)
					i++
				}
			}
			continue
		}
		out = append(out, ch)
		i++
	}
	return out, i
}

func readPDFHexString(b []byte, start int) ([]byte, int) {
	i := start + 1
	var hexChars []byte
	for i < len(b) && b[i] != '>' {
		c := b[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			hexChars = append(hexChars, c)
		}
		i++
	}
	if i < len(b) && b[i] == '>' {
		i++
	}
	if len(hexChars)%2 == 1 {
		hexChars = append(hexChars, '0')
	}
	dst := make([]byte, len(hexChars)/2)
	_, _ = hex.Decode(dst, hexChars)
	return dst, i
}

func readPDFTJArray(b []byte, start int) (string, int) {
	i := start + 1
	var sb strings.Builder
	for i < len(b) && b[i] != ']' {
		ch := b[i]
		switch {
		case ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n':
			i++
		case ch == '(':
			raw, next := readPDFLiteralString(b, i)
			sb.WriteString(decodePDFStringBytes(raw))
			i = next
		case ch == '<':
			raw, next := readPDFHexString(b, i)
			sb.WriteString(decodePDFStringBytes(raw))
			i = next
		default:
			ns := i
			for i < len(b) && !isPDFDelimiterOrSpace(b[i]) {
				i++
			}
			if i > ns {
				if kern, err := strconv.ParseFloat(string(b[ns:i]), 64); err == nil && kern < -180 {
					sb.WriteByte(' ')
				}
			} else {
				i++
			}
		}
	}
	if i < len(b) && b[i] == ']' {
		i++
	}
	return sb.String(), i
}

func decodePDFStringBytes(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	// UTF-16BE with BOM (0xFE, 0xFF) — standard PDF Unicode text encoding for Chinese/CJK strings
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		body := raw[2:]
		u16 := make([]uint16, 0, len(body)/2)
		for i := 0; i+1 < len(body); i += 2 {
			u16 = append(u16, uint16(body[i])<<8|uint16(body[i+1]))
		}
		return cleanPDFRunes(string(utf16.Decode(u16)))
	}
	if utf8.Valid(raw) {
		return cleanPDFRunes(string(raw))
	}
	// WinAnsi / Latin-1 fallback
	runes := make([]rune, 0, len(raw))
	for _, b := range raw {
		if b >= 0x20 || b == '\n' || b == '\t' {
			runes = append(runes, rune(b))
		}
	}
	return cleanPDFRunes(string(runes))
}

func cleanPDFRunes(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0xFFFD {
			return -1
		}
		return r
	}, s)
}
