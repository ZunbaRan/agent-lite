package docscore

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ExportDOCX builds a standards-compliant, Microsoft Word / WPS openable OOXML .docx archive
// in 100% pure Go (zero CGO, zero external binaries).
// If tabID == "" and multiple tabs exist, all tabs are included separated by page breaks and section headings.
func (h *Host) ExportDOCX(tabID string) (fileName string, docxBytes []byte, err error) {
	state, err := h.ReadState()
	if err != nil {
		return "", nil, err
	}
	if len(state.Tabs) == 0 {
		return "", nil, errors.New("document has no tabs")
	}

	tabID = strings.TrimSpace(tabID)
	var exportTabs []TabState
	baseName := sanitizeExportBaseName(state.Title)

	if tabID != "" {
		idx := slices.IndexFunc(state.Tabs, func(t TabState) bool { return t.ID == tabID })
		if idx < 0 {
			return "", nil, fmt.Errorf("tab %q not found", tabID)
		}
		exportTabs = []TabState{state.Tabs[idx]}
		if len(state.Tabs) > 1 && strings.TrimSpace(state.Tabs[idx].Title) != "" {
			baseName += "-" + sanitizeExportBaseName(state.Tabs[idx].Title)
		}
	} else {
		exportTabs = state.Tabs
	}

	var allBlocks []mdBlock
	for i, tab := range exportTabs {
		if i > 0 {
			allBlocks = append(allBlocks, mdBlock{kind: blockPageBreak})
		}
		tabBlocks := parseMarkdownBlocks(tab.Markdown)
		if len(exportTabs) > 1 && strings.TrimSpace(tab.Title) != "" {
			hasTopHeading := len(tabBlocks) > 0 &&
				tabBlocks[0].kind == blockHeading &&
				tabBlocks[0].level == 1 &&
				strings.EqualFold(strings.TrimSpace(plainTextOfInlines(tabBlocks[0].inlines)), strings.TrimSpace(tab.Title))
			if !hasTopHeading {
				allBlocks = append(allBlocks, mdBlock{
					kind:    blockHeading,
					level:   1,
					inlines: []mdInline{{text: tab.Title}},
				})
			}
		}
		allBlocks = append(allBlocks, tabBlocks...)
	}

	rawZip, err := buildDOCXArchive(state.Title, allBlocks)
	if err != nil {
		return "", nil, err
	}
	return baseName + ".docx", rawZip, nil
}

// ImportDOCX parses an OOXML .docx byte slice into clean Markdown and saves it as a tab.
func (h *Host) ImportDOCX(fileName string, raw []byte) (tabID string, state DocState, err error) {
	if len(raw) == 0 {
		return "", DocState{}, errors.New("empty .docx file")
	}
	md, err := parseDOCXToMarkdown(raw)
	if err != nil {
		return "", DocState{}, err
	}

	baseTitle := strings.TrimSpace(strings.TrimSuffix(filepath.Base(fileName), filepath.Ext(fileName)))
	if baseTitle == "" || baseTitle == "." {
		baseTitle = "导入文档"
	}

	curState, err := h.ReadState()
	if err != nil {
		return "", DocState{}, err
	}
	existing := make([]TabEntry, 0, len(curState.Tabs))
	for _, t := range curState.Tabs {
		existing = append(existing, TabEntry{ID: t.ID, Title: t.Title, File: t.File})
	}
	newTabID := uniqueTabSlug(existing, baseTitle)
	nextState, err := h.WriteTab(newTabID, baseTitle, md, "import")
	if err != nil {
		return "", DocState{}, err
	}
	return newTabID, nextState, nil
}

// ---------- Markdown Block & Inline AST ----------

type mdBlockKind int

const (
	blockParagraph mdBlockKind = iota
	blockHeading
	blockCode
	blockQuote
	blockListItem
	blockHR
	blockTable
	blockPageBreak
)

type mdInline struct {
	text   string
	bold   bool
	italic bool
	code   bool
	strike bool
	link   string
}

type mdBlock struct {
	kind     mdBlockKind
	level    int          // Heading 1..4, or list nesting level 0..3
	ordered  bool         // List item ordered vs bullet
	checked  *bool        // Optional checklist state
	codeLang string       // Fenced code language
	codeText string       // Fenced code raw content
	inlines  []mdInline   // Inline runs for paragraph/heading/quote/list
	rows     [][][]mdInline // Table rows -> cells -> inline runs (row 0 is header)
}

var (
	mdFenceRe       = regexp.MustCompile(`^(\x60{3,}|~{3,})(.*)$`)
	mdHeadingFullRe = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*#*\s*$`)
	mdHRRe          = regexp.MustCompile(`^(?:-\s*-\s*-[-\s]*|\*\s*\*\s*\*[\*\s]*|_\s*_\s*_[_\s]*)$`)
	mdTableSepRe    = regexp.MustCompile(`^\s*\|?\s*:?-{2,}:?\s*(?:\|\s*:?-{2,}:?\s*)+\|?\s*$`)
	mdTableSingleRe = regexp.MustCompile(`^\s*\|\s*:?-{2,}:?\s*\|\s*$`)
	mdULRe          = regexp.MustCompile(`^(\s*)[-*+]\s+(.*)$`)
	mdOLRe          = regexp.MustCompile(`^(\s*)(\d+)[.)]\s+(.*)$`)
	mdTaskPrefixRe  = regexp.MustCompile(`^\[([ xX])\]\s+(.*)$`)
	mdCalloutTagRe  = regexp.MustCompile(`^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*(.*)$`)
)

func parseMarkdownBlocks(markdown string) []mdBlock {
	lines := strings.Split(normalizeNewlines(markdown), "\n")
	var blocks []mdBlock
	var paraLines []string

	flushPara := func() {
		if len(paraLines) == 0 {
			return
		}
		joined := strings.TrimSpace(strings.Join(paraLines, " "))
		paraLines = paraLines[:0]
		if joined != "" {
			blocks = append(blocks, mdBlock{
				kind:    blockParagraph,
				inlines: parseInlineMarkdown(joined),
			})
		}
	}

	for i := 0; i < len(lines); i++ {
		rawLine := lines[i]
		trimmed := strings.TrimSpace(rawLine)

		// 1. Blank line
		if trimmed == "" {
			flushPara()
			continue
		}

		// 2. Fenced code block
		if fm := mdFenceRe.FindStringSubmatch(trimmed); fm != nil {
			flushPara()
			fence := fm[1][:3]
			lang := strings.TrimSpace(fm[2])
			var codeLines []string
			for i+1 < len(lines) {
				i++
				if strings.HasPrefix(strings.TrimSpace(lines[i]), fence) {
					break
				}
				codeLines = append(codeLines, lines[i])
			}
			blocks = append(blocks, mdBlock{
				kind:     blockCode,
				codeLang: lang,
				codeText: strings.Join(codeLines, "\n"),
			})
			continue
		}

		// 3. ATX Heading
		if hm := mdHeadingFullRe.FindStringSubmatch(strings.TrimLeft(rawLine, " \t")); hm != nil {
			flushPara()
			lvl := len(hm[1])
			if lvl > 4 {
				lvl = 4
			}
			blocks = append(blocks, mdBlock{
				kind:    blockHeading,
				level:   lvl,
				inlines: parseInlineMarkdown(strings.TrimSpace(hm[2])),
			})
			continue
		}

		// 4. Pipe Table (header line + separator line)
		if strings.Contains(trimmed, "|") && i+1 < len(lines) && isTableSeparatorLine(lines[i+1]) {
			flushPara()
			headerCells := splitMarkdownTableRow(rawLine)
			colCount := len(headerCells)
			if colCount > 0 {
				var tableRows [][][]mdInline
				hdrRow := make([][]mdInline, colCount)
				for c := 0; c < colCount; c++ {
					hdrRow[c] = parseInlineMarkdown(headerCells[c])
				}
				tableRows = append(tableRows, hdrRow)
				i++ // consume separator row
				for i+1 < len(lines) {
					nextTrim := strings.TrimSpace(lines[i+1])
					if nextTrim == "" || !strings.Contains(nextTrim, "|") {
						break
					}
					if mdFenceRe.MatchString(nextTrim) || mdHeadingFullRe.MatchString(nextTrim) {
						break
					}
					i++
					cells := splitMarkdownTableRow(lines[i])
					row := make([][]mdInline, colCount)
					for c := 0; c < colCount; c++ {
						if c < len(cells) {
							row[c] = parseInlineMarkdown(cells[c])
						} else {
							row[c] = []mdInline{}
						}
					}
					tableRows = append(tableRows, row)
				}
				blocks = append(blocks, mdBlock{
					kind: blockTable,
					rows: tableRows,
				})
				continue
			}
		}

		// 5. Horizontal Rule
		if mdHRRe.MatchString(trimmed) {
			flushPara()
			blocks = append(blocks, mdBlock{kind: blockHR})
			continue
		}

		// 6. Blockquote / Callout
		if strings.HasPrefix(trimmed, ">") {
			flushPara()
			var quoteLines []string
			for {
				qt := strings.TrimSpace(lines[i])
				qt = strings.TrimPrefix(qt, ">")
				qt = strings.TrimPrefix(qt, " ")
				if cm := mdCalloutTagRe.FindStringSubmatch(qt); cm != nil {
					label := calloutChineseLabel(cm[1])
					rest := strings.TrimSpace(cm[2])
					if rest != "" {
						quoteLines = append(quoteLines, "**【"+label+"】** "+rest)
					} else {
						quoteLines = append(quoteLines, "**【"+label+"】**")
					}
				} else if qt != "" {
					quoteLines = append(quoteLines, qt)
				}
				if i+1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i+1]), ">") {
					i++
				} else {
					break
				}
			}
			joined := strings.TrimSpace(strings.Join(quoteLines, " "))
			blocks = append(blocks, mdBlock{
				kind:    blockQuote,
				inlines: parseInlineMarkdown(joined),
			})
			continue
		}

		// 7. Unordered / Task List Item
		if um := mdULRe.FindStringSubmatch(rawLine); um != nil {
			flushPara()
			lvl := min(3, countIndentSpaces(um[1])/2)
			body := strings.TrimSpace(um[2])
			var checkedPtr *bool
			if tm := mdTaskPrefixRe.FindStringSubmatch(body); tm != nil {
				v := strings.EqualFold(tm[1], "x")
				checkedPtr = &v
				body = strings.TrimSpace(tm[2])
			}
			blocks = append(blocks, mdBlock{
				kind:    blockListItem,
				level:   lvl,
				ordered: false,
				checked: checkedPtr,
				inlines: parseInlineMarkdown(body),
			})
			continue
		}

		// 8. Ordered List Item
		if om := mdOLRe.FindStringSubmatch(rawLine); om != nil {
			flushPara()
			lvl := min(3, countIndentSpaces(om[1])/2)
			blocks = append(blocks, mdBlock{
				kind:    blockListItem,
				level:   lvl,
				ordered: true,
				inlines: parseInlineMarkdown(strings.TrimSpace(om[3])),
			})
			continue
		}

		// 9. Standard paragraph continuation
		paraLines = append(paraLines, trimmed)
	}
	flushPara()
	return blocks
}

func calloutChineseLabel(kind string) string {
	switch strings.ToUpper(kind) {
	case "TIP":
		return "提示"
	case "WARNING", "CAUTION":
		return "注意"
	case "IMPORTANT":
		return "重要"
	default:
		return "说明"
	}
}

func countIndentSpaces(s string) int {
	n := 0
	for _, r := range s {
		if r == '\t' {
			n += 2
		} else if r == ' ' {
			n++
		}
	}
	return n
}

func isTableSeparatorLine(line string) bool {
	return mdTableSepRe.MatchString(line) || mdTableSingleRe.MatchString(line)
}

func splitMarkdownTableRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")

	var cells []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && s[i+1] == '|' {
			cur.WriteByte('|')
			i++
			continue
		}
		if s[i] == '|' {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(s[i])
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

func parseInlineMarkdown(s string) []mdInline {
	var out []mdInline
	var plain strings.Builder

	flushPlain := func() {
		if plain.Len() > 0 {
			out = append(out, mdInline{text: plain.String()})
			plain.Reset()
		}
	}

	i := 0
	n := len(s)
	for i < n {
		// Escaped character
		if s[i] == '\\' && i+1 < n && strings.ContainsRune(`\*_~`+"`[]()", rune(s[i+1])) {
			plain.WriteByte(s[i+1])
			i += 2
			continue
		}

		// Inline code `...`
		if s[i] == '`' {
			end := strings.IndexByte(s[i+1:], '`')
			if end >= 0 {
				flushPlain()
				out = append(out, mdInline{text: s[i+1 : i+1+end], code: true})
				i += end + 2
				continue
			}
		}

		// Link [label](url)
		if s[i] == '[' {
			closeBracket := strings.IndexByte(s[i+1:], ']')
			if closeBracket >= 0 && i+1+closeBracket+1 < n && s[i+1+closeBracket+1] == '(' {
				urlStart := i + 1 + closeBracket + 2
				closeParen := strings.IndexByte(s[urlStart:], ')')
				if closeParen >= 0 {
					label := s[i+1 : i+1+closeBracket]
					targetURL := strings.TrimSpace(s[urlStart : urlStart+closeParen])
					if label != "" && targetURL != "" {
						flushPlain()
						sub := parseInlineMarkdown(label)
						for k := range sub {
							sub[k].link = targetURL
						}
						out = append(out, sub...)
						i = urlStart + closeParen + 1
						continue
					}
				}
			}
		}

		// Bold + Italic ***...***
		if strings.HasPrefix(s[i:], "***") {
			if end := strings.Index(s[i+3:], "***"); end > 0 {
				flushPlain()
				sub := parseInlineMarkdown(s[i+3 : i+3+end])
				for k := range sub {
					sub[k].bold = true
					sub[k].italic = true
				}
				out = append(out, sub...)
				i += 3 + end + 3
				continue
			}
		}

		// Bold **...** or __...__
		if strings.HasPrefix(s[i:], "**") || strings.HasPrefix(s[i:], "__") {
			delim := s[i : i+2]
			if end := strings.Index(s[i+2:], delim); end > 0 {
				flushPlain()
				sub := parseInlineMarkdown(s[i+2 : i+2+end])
				for k := range sub {
					sub[k].bold = true
				}
				out = append(out, sub...)
				i += 2 + end + 2
				continue
			}
		}

		// Strikethrough ~~...~~
		if strings.HasPrefix(s[i:], "~~") {
			if end := strings.Index(s[i+2:], "~~"); end > 0 {
				flushPlain()
				sub := parseInlineMarkdown(s[i+2 : i+2+end])
				for k := range sub {
					sub[k].strike = true
				}
				out = append(out, sub...)
				i += 2 + end + 2
				continue
			}
		}

		// Italic *...*
		if s[i] == '*' {
			if end := findSingleDelimEnd(s[i+1:], '*'); end > 0 {
				flushPlain()
				sub := parseInlineMarkdown(s[i+1 : i+1+end])
				for k := range sub {
					sub[k].italic = true
				}
				out = append(out, sub...)
				i += 1 + end + 1
				continue
			}
		}

		// Italic _..._ (avoid matching snake_case identifiers)
		if s[i] == '_' && (i == 0 || !isASCIIWordByte(s[i-1])) {
			if end := findSingleDelimEnd(s[i+1:], '_'); end > 0 {
				afterIdx := i + 1 + end + 1
				if afterIdx >= n || !isASCIIWordByte(s[afterIdx]) {
					flushPlain()
					sub := parseInlineMarkdown(s[i+1 : i+1+end])
					for k := range sub {
						sub[k].italic = true
					}
					out = append(out, sub...)
					i = afterIdx
					continue
				}
			}
		}

		plain.WriteByte(s[i])
		i++
	}
	flushPlain()
	return coalesceInlines(out)
}

func findSingleDelimEnd(s string, delim byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == delim {
			if i+1 < len(s) && s[i+1] == delim {
				i++
				continue
			}
			return i
		}
	}
	return -1
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func coalesceInlines(in []mdInline) []mdInline {
	var out []mdInline
	for _, item := range in {
		if item.text == "" {
			continue
		}
		if len(out) > 0 {
			last := &out[len(out)-1]
			if last.bold == item.bold &&
				last.italic == item.italic &&
				last.code == item.code &&
				last.strike == item.strike &&
				last.link == item.link {
				last.text += item.text
				continue
			}
		}
		out = append(out, item)
	}
	return out
}

func plainTextOfInlines(in []mdInline) string {
	var b strings.Builder
	for _, r := range in {
		b.WriteString(r.text)
	}
	return b.String()
}

// ---------- Standalone HTML Renderer (for ExportHTML) ----------

func renderSimpleMarkdownHTML(md string) string {
	blocks := parseMarkdownBlocks(md)
	var b strings.Builder

	renderRuns := func(runs []mdInline) {
		for _, r := range runs {
			t := html.EscapeString(r.text)
			if r.code {
				t = "<code>" + t + "</code>"
			} else {
				if r.bold {
					t = "<strong>" + t + "</strong>"
				}
				if r.italic {
					t = "<em>" + t + "</em>"
				}
				if r.strike {
					t = "<del>" + t + "</del>"
				}
			}
			if r.link != "" {
				t = `<a href="` + html.EscapeString(r.link) + `">` + t + `</a>`
			}
			b.WriteString(t)
		}
	}

	for i := 0; i < len(blocks); i++ {
		blk := blocks[i]
		switch blk.kind {
		case blockHeading:
			lvl := max(1, min(4, blk.level))
			fmt.Fprintf(&b, "<h%d>", lvl)
			renderRuns(blk.inlines)
			fmt.Fprintf(&b, "</h%d>\n", lvl)
		case blockParagraph:
			b.WriteString("<p>")
			renderRuns(blk.inlines)
			b.WriteString("</p>\n")
		case blockQuote:
			b.WriteString("<blockquote><p>")
			renderRuns(blk.inlines)
			b.WriteString("</p></blockquote>\n")
		case blockCode:
			b.WriteString("<pre><code>")
			b.WriteString(html.EscapeString(blk.codeText))
			b.WriteString("</code></pre>\n")
		case blockHR, blockPageBreak:
			b.WriteString("<hr />\n")
		case blockListItem:
			tag := "ul"
			if blk.ordered {
				tag = "ol"
			}
			b.WriteString("<" + tag + ">\n")
			for {
				cur := blocks[i]
				b.WriteString("<li>")
				if cur.checked != nil {
					if *cur.checked {
						b.WriteString("☑ ")
					} else {
						b.WriteString("☐ ")
					}
				}
				renderRuns(cur.inlines)
				b.WriteString("</li>\n")
				if i+1 < len(blocks) && blocks[i+1].kind == blockListItem && blocks[i+1].ordered == blk.ordered {
					i++
				} else {
					break
				}
			}
			b.WriteString("</" + tag + ">\n")
		case blockTable:
			if len(blk.rows) == 0 {
				continue
			}
			b.WriteString("<table><thead><tr>")
			for _, cell := range blk.rows[0] {
				b.WriteString("<th>")
				renderRuns(cell)
				b.WriteString("</th>")
			}
			b.WriteString("</tr></thead><tbody>")
			for r := 1; r < len(blk.rows); r++ {
				b.WriteString("<tr>")
				for _, cell := range blk.rows[r] {
					b.WriteString("<td>")
					renderRuns(cell)
					b.WriteString("</td>")
				}
				b.WriteString("</tr>")
			}
			b.WriteString("</tbody></table>\n")
		}
	}
	return b.String()
}

// ---------- Pure-Go OOXML .docx Writer ----------

type docxHyperlinkRel struct {
	id  string
	url string
}

func buildDOCXArchive(title string, blocks []mdBlock) ([]byte, error) {
	var linkRels []docxHyperlinkRel
	linkMap := map[string]string{}
	allocLinkRel := func(target string) string {
		if id, ok := linkMap[target]; ok {
			return id
		}
		id := fmt.Sprintf("rIdLink%d", len(linkRels)+1)
		linkMap[target] = id
		linkRels = append(linkRels, docxHyperlinkRel{id: id, url: target})
		return id
	}

	documentXML := buildWordDocumentXML(blocks, allocLinkRel)
	docRelsXML := buildWordDocumentRelsXML(linkRels)
	nowISO := time.Now().UTC().Format(time.RFC3339)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)

	files := []struct {
		name string
		body string
	}{
		{"[Content_Types].xml", ooxmlContentTypesXML},
		{"_rels/.rels", ooxmlRootRelsXML},
		{"docProps/core.xml", buildCorePropsXML(title, nowISO)},
		{"word/_rels/document.xml.rels", docRelsXML},
		{"word/styles.xml", ooxmlStylesXML},
		{"word/numbering.xml", ooxmlNumberingXML},
		{"word/footer1.xml", ooxmlFooterXML},
		{"word/document.xml", documentXML},
	}

	for _, f := range files {
		hdr := &zip.FileHeader{
			Name:   f.name,
			Method: zip.Deflate,
		}
		hdr.Modified = time.Now().UTC()
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if _, err := io.WriteString(w, f.body); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return zipBuf.Bytes(), nil
}

const ooxmlContentTypesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
  <Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/>
  <Override PartName="/word/numbering.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.numbering+xml"/>
  <Override PartName="/word/footer1.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.footer+xml"/>
  <Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>
</Types>`

const ooxmlRootRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>
</Relationships>`

func buildCorePropsXML(title, nowISO string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <dc:title>` + xmlEscape(title) + `</dc:title>
  <dc:creator>Agent Lite Studio Docs</dc:creator>
  <cp:lastModifiedBy>Agent Lite Studio Docs</cp:lastModifiedBy>
  <dcterms:created xsi:type="dcterms:W3CDTF">` + xmlEscape(nowISO) + `</dcterms:created>
  <dcterms:modified xsi:type="dcterms:W3CDTF">` + xmlEscape(nowISO) + `</dcterms:modified>
</cp:coreProperties>`
}

func buildWordDocumentRelsXML(links []docxHyperlinkRel) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + "\n")
	b.WriteString(`  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>` + "\n")
	b.WriteString(`  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/numbering" Target="numbering.xml"/>` + "\n")
	b.WriteString(`  <Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/footer" Target="footer1.xml"/>` + "\n")
	for _, l := range links {
		b.WriteString(`  <Relationship Id="` + xmlEscape(l.id) + `" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="` + xmlEscape(l.url) + `" TargetMode="External"/>` + "\n")
	}
	b.WriteString(`</Relationships>`)
	return b.String()
}

const ooxmlStylesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:docDefaults>
    <w:rPrDefault>
      <w:rPr>
        <w:rFonts w:ascii="PingFang SC" w:hAnsi="PingFang SC" w:eastAsia="PingFang SC" w:cs="Microsoft YaHei"/>
        <w:color w:val="1A1C21"/>
        <w:sz w:val="22"/>
        <w:szCs w:val="22"/>
        <w:lang w:val="en-US" w:eastAsia="zh-CN"/>
      </w:rPr>
    </w:rPrDefault>
    <w:pPrDefault>
      <w:pPr>
        <w:spacing w:after="140" w:line="320" w:lineRule="auto"/>
      </w:pPr>
    </w:pPrDefault>
  </w:docDefaults>

  <w:style w:type="paragraph" w:default="1" w:styleId="Normal">
    <w:name w:val="Normal"/>
    <w:qFormat/>
  </w:style>

  <w:style w:type="paragraph" w:styleId="Heading1">
    <w:name w:val="heading 1"/>
    <w:basedOn w:val="Normal"/>
    <w:next w:val="Normal"/>
    <w:qFormat/>
    <w:pPr>
      <w:keepNext/>
      <w:keepLines/>
      <w:spacing w:before="320" w:after="160" w:line="340" w:lineRule="auto"/>
      <w:outlineLvl w:val="0"/>
    </w:pPr>
    <w:rPr>
      <w:rFonts w:ascii="PingFang SC" w:hAnsi="PingFang SC" w:eastAsia="PingFang SC" w:cs="Microsoft YaHei"/>
      <w:b/>
      <w:bCs/>
      <w:color w:val="111318"/>
      <w:sz w:val="40"/>
      <w:szCs w:val="40"/>
    </w:rPr>
  </w:style>

  <w:style w:type="paragraph" w:styleId="Heading2">
    <w:name w:val="heading 2"/>
    <w:basedOn w:val="Normal"/>
    <w:next w:val="Normal"/>
    <w:qFormat/>
    <w:pPr>
      <w:keepNext/>
      <w:keepLines/>
      <w:spacing w:before="260" w:after="120" w:line="320" w:lineRule="auto"/>
      <w:outlineLvl w:val="1"/>
    </w:pPr>
    <w:rPr>
      <w:rFonts w:ascii="PingFang SC" w:hAnsi="PingFang SC" w:eastAsia="PingFang SC" w:cs="Microsoft YaHei"/>
      <w:b/>
      <w:bCs/>
      <w:color w:val="1A1C21"/>
      <w:sz w:val="32"/>
      <w:szCs w:val="32"/>
    </w:rPr>
  </w:style>

  <w:style w:type="paragraph" w:styleId="Heading3">
    <w:name w:val="heading 3"/>
    <w:basedOn w:val="Normal"/>
    <w:next w:val="Normal"/>
    <w:qFormat/>
    <w:pPr>
      <w:keepNext/>
      <w:keepLines/>
      <w:spacing w:before="200" w:after="100" w:line="300" w:lineRule="auto"/>
      <w:outlineLvl w:val="2"/>
    </w:pPr>
    <w:rPr>
      <w:rFonts w:ascii="PingFang SC" w:hAnsi="PingFang SC" w:eastAsia="PingFang SC" w:cs="Microsoft YaHei"/>
      <w:b/>
      <w:bCs/>
      <w:color w:val="1A1C21"/>
      <w:sz w:val="28"/>
      <w:szCs w:val="28"/>
    </w:rPr>
  </w:style>

  <w:style w:type="paragraph" w:styleId="Heading4">
    <w:name w:val="heading 4"/>
    <w:basedOn w:val="Normal"/>
    <w:next w:val="Normal"/>
    <w:qFormat/>
    <w:pPr>
      <w:keepNext/>
      <w:keepLines/>
      <w:spacing w:before="160" w:after="80" w:line="280" w:lineRule="auto"/>
      <w:outlineLvl w:val="3"/>
    </w:pPr>
    <w:rPr>
      <w:rFonts w:ascii="PingFang SC" w:hAnsi="PingFang SC" w:eastAsia="PingFang SC" w:cs="Microsoft YaHei"/>
      <w:b/>
      <w:bCs/>
      <w:color w:val="2C3038"/>
      <w:sz w:val="24"/>
      <w:szCs w:val="24"/>
    </w:rPr>
  </w:style>

  <w:style w:type="paragraph" w:styleId="Quote">
    <w:name w:val="Quote"/>
    <w:basedOn w:val="Normal"/>
    <w:qFormat/>
    <w:pPr>
      <w:pBdr>
        <w:left w:val="single" w:sz="18" w:space="10" w:color="335CBD"/>
      </w:pBdr>
      <w:shd w:val="clear" w:color="auto" w:fill="F5F7FC"/>
      <w:spacing w:before="120" w:after="140" w:line="300" w:lineRule="auto"/>
      <w:ind w:left="320" w:right="160"/>
    </w:pPr>
    <w:rPr>
      <w:color w:val="44474F"/>
    </w:rPr>
  </w:style>

  <w:style w:type="paragraph" w:styleId="CodeBlock">
    <w:name w:val="Code Block"/>
    <w:basedOn w:val="Normal"/>
    <w:pPr>
      <w:pBdr>
        <w:top w:val="single" w:sz="4" w:space="6" w:color="E2E4EA"/>
        <w:left w:val="single" w:sz="4" w:space="8" w:color="E2E4EA"/>
        <w:bottom w:val="single" w:sz="4" w:space="6" w:color="E2E4EA"/>
        <w:right w:val="single" w:sz="4" w:space="8" w:color="E2E4EA"/>
      </w:pBdr>
      <w:shd w:val="clear" w:color="auto" w:fill="F3F4F9"/>
      <w:spacing w:before="120" w:after="140" w:line="260" w:lineRule="auto"/>
      <w:ind w:left="160" w:right="160"/>
    </w:pPr>
    <w:rPr>
      <w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:eastAsia="PingFang SC" w:cs="Consolas"/>
      <w:sz w:val="19"/>
      <w:szCs w:val="19"/>
    </w:rPr>
  </w:style>

  <w:style w:type="paragraph" w:styleId="TableHeader">
    <w:name w:val="Table Header"/>
    <w:basedOn w:val="Normal"/>
    <w:pPr>
      <w:spacing w:before="40" w:after="40" w:line="260" w:lineRule="auto"/>
    </w:pPr>
    <w:rPr>
      <w:b/>
      <w:bCs/>
    </w:rPr>
  </w:style>

  <w:style w:type="paragraph" w:styleId="TableCell">
    <w:name w:val="Table Cell"/>
    <w:basedOn w:val="Normal"/>
    <w:pPr>
      <w:spacing w:before="40" w:after="40" w:line="260" w:lineRule="auto"/>
    </w:pPr>
  </w:style>
</w:styles>`

const ooxmlNumberingXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:numbering xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:abstractNum w:abstractNumId="0">
    <w:multiLevelType w:val="hybridMultilevel"/>
    <w:lvl w:ilvl="0"><w:start w:val="1"/><w:numFmt w:val="bullet"/><w:lvlText w:val="•"/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="480" w:hanging="240"/></w:pPr></w:lvl>
    <w:lvl w:ilvl="1"><w:start w:val="1"/><w:numFmt w:val="bullet"/><w:lvlText w:val="◦"/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="960" w:hanging="240"/></w:pPr></w:lvl>
    <w:lvl w:ilvl="2"><w:start w:val="1"/><w:numFmt w:val="bullet"/><w:lvlText w:val="▪"/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="1440" w:hanging="240"/></w:pPr></w:lvl>
    <w:lvl w:ilvl="3"><w:start w:val="1"/><w:numFmt w:val="bullet"/><w:lvlText w:val="•"/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="1920" w:hanging="240"/></w:pPr></w:lvl>
  </w:abstractNum>
  <w:abstractNum w:abstractNumId="1">
    <w:multiLevelType w:val="hybridMultilevel"/>
    <w:lvl w:ilvl="0"><w:start w:val="1"/><w:numFmt w:val="decimal"/><w:lvlText w:val="%1."/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="480" w:hanging="280"/></w:pPr></w:lvl>
    <w:lvl w:ilvl="1"><w:start w:val="1"/><w:numFmt w:val="decimal"/><w:lvlText w:val="%2."/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="960" w:hanging="280"/></w:pPr></w:lvl>
    <w:lvl w:ilvl="2"><w:start w:val="1"/><w:numFmt w:val="decimal"/><w:lvlText w:val="%3."/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="1440" w:hanging="280"/></w:pPr></w:lvl>
    <w:lvl w:ilvl="3"><w:start w:val="1"/><w:numFmt w:val="decimal"/><w:lvlText w:val="%4."/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="1920" w:hanging="280"/></w:pPr></w:lvl>
  </w:abstractNum>
  <w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num>
  <w:num w:numId="2"><w:abstractNumId w:val="1"/></w:num>
</w:numbering>`

const ooxmlFooterXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:ftr xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:p>
    <w:pPr><w:jc w:val="center"/></w:pPr>
    <w:r><w:rPr><w:color w:val="6B6E77"/><w:sz w:val="18"/></w:rPr><w:t xml:space="preserve">第 </w:t></w:r>
    <w:fldSimple w:instr="PAGE"><w:r><w:rPr><w:color w:val="6B6E77"/><w:sz w:val="18"/></w:rPr><w:t>1</w:t></w:r></w:fldSimple>
    <w:r><w:rPr><w:color w:val="6B6E77"/><w:sz w:val="18"/></w:rPr><w:t xml:space="preserve"> 页</w:t></w:r>
  </w:p>
</w:ftr>`

func buildWordDocumentXML(blocks []mdBlock, allocLink func(url string) string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` + "\n")
	b.WriteString(`  <w:body>` + "\n")

	if len(blocks) == 0 {
		b.WriteString(`    <w:p/>` + "\n")
	}

	writeInlineRuns := func(runs []mdInline) {
		for _, run := range runs {
			openLink := ""
			closeLink := ""
			if run.link != "" {
				relID := allocLink(run.link)
				openLink = `<w:hyperlink r:id="` + xmlEscape(relID) + `">`
				closeLink = `</w:hyperlink>`
			}
			b.WriteString(openLink)
			b.WriteString(`<w:r>`)
			if run.bold || run.italic || run.code || run.strike || run.link != "" {
				b.WriteString(`<w:rPr>`)
				if run.code {
					b.WriteString(`<w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:cs="Consolas"/>`)
					b.WriteString(`<w:shd w:val="clear" w:color="auto" w:fill="EDEFF5"/>`)
					b.WriteString(`<w:sz w:val="20"/><w:szCs w:val="20"/>`)
				}
				if run.bold {
					b.WriteString(`<w:b/><w:bCs/>`)
				}
				if run.italic {
					b.WriteString(`<w:i/><w:iCs/>`)
				}
				if run.strike {
					b.WriteString(`<w:strike/>`)
				}
				if run.link != "" {
					b.WriteString(`<w:color w:val="335CBD"/><w:u w:val="single"/>`)
				}
				b.WriteString(`</w:rPr>`)
			}
			writeRunTextWithBreaks(&b, run.text)
			b.WriteString(`</w:r>`)
			b.WriteString(closeLink)
		}
	}

	for _, blk := range blocks {
		switch blk.kind {
		case blockPageBreak:
			b.WriteString(`    <w:p><w:r><w:br w:type="page"/></w:r></w:p>` + "\n")

		case blockHeading:
			lvl := max(1, min(4, blk.level))
			b.WriteString(fmt.Sprintf(`    <w:p><w:pPr><w:pStyle w:val="Heading%d"/></w:pPr>`, lvl))
			writeInlineRuns(blk.inlines)
			b.WriteString(`</w:p>` + "\n")

		case blockParagraph:
			b.WriteString(`    <w:p>`)
			writeInlineRuns(blk.inlines)
			b.WriteString(`</w:p>` + "\n")

		case blockQuote:
			b.WriteString(`    <w:p><w:pPr><w:pStyle w:val="Quote"/></w:pPr>`)
			writeInlineRuns(blk.inlines)
			b.WriteString(`</w:p>` + "\n")

		case blockCode:
			b.WriteString(`    <w:p><w:pPr><w:pStyle w:val="CodeBlock"/></w:pPr><w:r><w:rPr><w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:cs="Consolas"/><w:sz w:val="19"/><w:szCs w:val="19"/></w:rPr>`)
			writeRunTextWithBreaks(&b, blk.codeText)
			b.WriteString(`</w:r></w:p>` + "\n")

		case blockHR:
			b.WriteString(`    <w:p><w:pPr><w:pBdr><w:bottom w:val="single" w:sz="6" w:space="1" w:color="CDD1DC"/></w:pBdr><w:spacing w:before="160" w:after="160"/></w:pPr></w:p>` + "\n")

		case blockListItem:
			numID := 1
			if blk.ordered {
				numID = 2
			}
			lvl := max(0, min(3, blk.level))
			b.WriteString(fmt.Sprintf(`    <w:p><w:pPr><w:numPr><w:ilvl w:val="%d"/><w:numId w:val="%d"/></w:numPr><w:spacing w:after="80" w:line="300" w:lineRule="auto"/></w:pPr>`, lvl, numID))
			if blk.checked != nil {
				box := "☐ "
				if *blk.checked {
					box = "☑ "
				}
				b.WriteString(`<w:r><w:t xml:space="preserve">` + xmlEscape(box) + `</w:t></w:r>`)
			}
			writeInlineRuns(blk.inlines)
			b.WriteString(`</w:p>` + "\n")

		case blockTable:
			if len(blk.rows) == 0 || len(blk.rows[0]) == 0 {
				continue
			}
			cols := len(blk.rows[0])
			colWidth := 9026 / cols
			b.WriteString(`    <w:tbl>` + "\n")
			b.WriteString(`      <w:tblPr>` + "\n")
			b.WriteString(`        <w:tblW w:w="5000" w:type="pct"/>` + "\n")
			b.WriteString(`        <w:tblBorders>` + "\n")
			b.WriteString(`          <w:top w:val="single" w:sz="4" w:space="0" w:color="D0D5DD"/>` + "\n")
			b.WriteString(`          <w:left w:val="single" w:sz="4" w:space="0" w:color="D0D5DD"/>` + "\n")
			b.WriteString(`          <w:bottom w:val="single" w:sz="4" w:space="0" w:color="D0D5DD"/>` + "\n")
			b.WriteString(`          <w:right w:val="single" w:sz="4" w:space="0" w:color="D0D5DD"/>` + "\n")
			b.WriteString(`          <w:insideH w:val="single" w:sz="4" w:space="0" w:color="D0D5DD"/>` + "\n")
			b.WriteString(`          <w:insideV w:val="single" w:sz="4" w:space="0" w:color="D0D5DD"/>` + "\n")
			b.WriteString(`        </w:tblBorders>` + "\n")
			b.WriteString(`        <w:tblCellMar><w:top w:w="100" w:type="dxa"/><w:left w:w="140" w:type="dxa"/><w:bottom w:w="100" w:type="dxa"/><w:right w:w="140" w:type="dxa"/></w:tblCellMar>` + "\n")
			b.WriteString(`      </w:tblPr>` + "\n")
			b.WriteString(`      <w:tblGrid>`)
			for c := 0; c < cols; c++ {
				b.WriteString(fmt.Sprintf(`<w:gridCol w:w="%d"/>`, colWidth))
			}
			b.WriteString(`</w:tblGrid>` + "\n")

			for rIdx, row := range blk.rows {
				b.WriteString(`      <w:tr>` + "\n")
				if rIdx == 0 {
					b.WriteString(`        <w:trPr><w:tblHeader/></w:trPr>` + "\n")
				}
				for c := 0; c < cols; c++ {
					b.WriteString(`        <w:tc><w:tcPr>`)
					b.WriteString(fmt.Sprintf(`<w:tcW w:w="%d" w:type="dxa"/>`, colWidth))
					if rIdx == 0 {
						b.WriteString(`<w:shd w:val="clear" w:color="auto" w:fill="EEF1F8"/>`)
					}
					b.WriteString(`</w:tcPr>`)
					pStyle := "TableCell"
					if rIdx == 0 {
						pStyle = "TableHeader"
					}
					b.WriteString(`<w:p><w:pPr><w:pStyle w:val="` + pStyle + `"/></w:pPr>`)
					if c < len(row) {
						writeInlineRuns(row[c])
					}
					b.WriteString(`</w:p></w:tc>` + "\n")
				}
				b.WriteString(`      </w:tr>` + "\n")
			}
			b.WriteString(`    </w:tbl>` + "\n")
		}
	}

	b.WriteString(`    <w:sectPr>` + "\n")
	b.WriteString(`      <w:footerReference w:type="default" r:id="rId3"/>` + "\n")
	b.WriteString(`      <w:pgSz w:w="11906" w:h="16838"/>` + "\n")
	b.WriteString(`      <w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="720" w:footer="720" w:gutter="0"/>` + "\n")
	b.WriteString(`    </w:sectPr>` + "\n")
	b.WriteString(`  </w:body>` + "\n")
	b.WriteString(`</w:document>`)
	return b.String()
}

func writeRunTextWithBreaks(b *strings.Builder, text string) {
	parts := strings.Split(text, "\n")
	for i, p := range parts {
		if i > 0 {
			b.WriteString(`<w:br/>`)
		}
		if p != "" {
			b.WriteString(`<w:t xml:space="preserve">`)
			b.WriteString(xmlEscape(p))
			b.WriteString(`</w:t>`)
		}
	}
}

func xmlEscape(s string) string {
	var clean strings.Builder
	clean.Grow(len(s))
	for _, r := range s {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			continue
		}
		switch r {
		case '&':
			clean.WriteString("&amp;")
		case '<':
			clean.WriteString("&lt;")
		case '>':
			clean.WriteString("&gt;")
		case '"':
			clean.WriteString("&quot;")
		case '\'':
			clean.WriteString("&apos;")
		default:
			clean.WriteRune(r)
		}
	}
	return clean.String()
}

// ---------- Pure-Go OOXML .docx Reader ----------

func parseDOCXToMarkdown(raw []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", fmt.Errorf("invalid .docx zip archive: %w", err)
	}

	readZipEntry := func(target string) ([]byte, bool) {
		for _, f := range zr.File {
			clean := strings.TrimPrefix(filepath.ToSlash(f.Name), "/")
			if strings.EqualFold(clean, target) {
				rc, oerr := f.Open()
				if oerr != nil {
					return nil, false
				}
				data, rerr := io.ReadAll(io.LimitReader(rc, maxImportBytes))
				_ = rc.Close()
				if rerr != nil {
					return nil, false
				}
				return data, true
			}
		}
		return nil, false
	}

	docXML, ok := readZipEntry("word/document.xml")
	if !ok {
		return "", errors.New("missing word/document.xml inside .docx archive")
	}

	relLinks := map[string]string{}
	if relRaw, hasRels := readZipEntry("word/_rels/document.xml.rels"); hasRels {
		relLinks = parseDOCXHyperlinkRels(relRaw)
	}

	orderedNums := map[string]bool{"2": true}
	if numRaw, hasNum := readZipEntry("word/numbering.xml"); hasNum {
		for k, v := range parseDOCXNumberingMap(numRaw) {
			orderedNums[k] = v
		}
	}

	styleHeadingMap := map[string]int{}
	if styleRaw, hasStyles := readZipEntry("word/styles.xml"); hasStyles {
		styleHeadingMap = parseDOCXStyleHeadings(styleRaw)
	}

	dec := xml.NewDecoder(bytes.NewReader(docXML))
	var outBlocks []string
	orderedCounters := map[int]int{}

	for {
		tok, terr := dec.Token()
		if errors.Is(terr, io.EOF) {
			break
		}
		if terr != nil {
			return "", fmt.Errorf("corrupt word/document.xml: %w", terr)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "p":
			pNode, perr := readOOXMLParagraph(dec, se, relLinks)
			if perr != nil {
				return "", perr
			}
			mdLine, isList := renderImportedParagraph(pNode, orderedNums, styleHeadingMap, orderedCounters)
			if !isList {
				clear(orderedCounters)
			}
			if mdLine != "" {
				outBlocks = append(outBlocks, mdLine)
			}
		case "tbl":
			clear(orderedCounters)
			tblMD, tblErr := readOOXMLTable(dec, se, relLinks)
			if tblErr != nil {
				return "", tblErr
			}
			if tblMD != "" {
				outBlocks = append(outBlocks, tblMD)
			}
		}
	}

	result := strings.TrimSpace(strings.Join(outBlocks, "\n\n"))
	result = collapseConsecutiveListSpacing(result)
	if result != "" && !strings.HasSuffix(result, "\n") {
		result += "\n"
	}
	return result, nil
}

type ooxmlParagraph struct {
	style      string
	outlineLvl int // -1 if unset
	numID      string
	ilvl       int
	hasHRBorder bool
	runs       []mdInline
}

func readOOXMLParagraph(dec *xml.Decoder, start xml.StartElement, relLinks map[string]string) (ooxmlParagraph, error) {
	p := ooxmlParagraph{outlineLvl: -1}
	depth := 1
	var curLink string
	inDel := 0

	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return p, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch t.Name.Local {
			case "del":
				inDel++
			case "pStyle":
				p.style = xmlAttrVal(t, "val")
			case "outlineLvl":
				if v, convErr := strconv.Atoi(xmlAttrVal(t, "val")); convErr == nil && v >= 0 && v <= 8 {
					p.outlineLvl = v + 1
				}
			case "numId":
				p.numID = xmlAttrVal(t, "val")
			case "ilvl":
				if v, convErr := strconv.Atoi(xmlAttrVal(t, "val")); convErr == nil && v >= 0 {
					p.ilvl = v
				}
			case "bottom":
				if val := xmlAttrVal(t, "val"); val != "" && val != "none" && val != "nil" {
					p.hasHRBorder = true
				}
			case "hyperlink":
				rid := xmlAttrVal(t, "id")
				curLink = relLinks[rid]
			case "r":
				run, rerr := readOOXMLRun(dec)
				depth-- // readOOXMLRun consumed </w:r>
				if rerr != nil {
					return p, rerr
				}
				if inDel == 0 && run.text != "" {
					if curLink != "" {
						run.link = curLink
					}
					p.runs = append(p.runs, run)
				}
			}
		case xml.EndElement:
			if t.Name.Local == "del" && inDel > 0 {
				inDel--
			}
			if t.Name.Local == "hyperlink" {
				curLink = ""
			}
			depth--
		}
	}
	p.runs = coalesceInlines(p.runs)
	return p, nil
}

func readOOXMLRun(dec *xml.Decoder) (mdInline, error) {
	var run mdInline
	var textBuf strings.Builder
	depth := 1
	inTextTag := false

	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return run, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch t.Name.Local {
			case "b":
				if isXMLToggleOn(xmlAttrVal(t, "val")) {
					run.bold = true
				}
			case "i":
				if isXMLToggleOn(xmlAttrVal(t, "val")) {
					run.italic = true
				}
			case "strike", "dstrike":
				if isXMLToggleOn(xmlAttrVal(t, "val")) {
					run.strike = true
				}
			case "rFonts":
				font := strings.ToLower(firstNonEmpty(xmlAttrVal(t, "ascii"), xmlAttrVal(t, "hAnsi")))
				if strings.Contains(font, "consolas") || strings.Contains(font, "menlo") || strings.Contains(font, "courier") || strings.Contains(font, "mono") {
					run.code = true
				}
			case "t":
				inTextTag = true
			case "tab":
				textBuf.WriteByte('\t')
			case "br", "cr":
				textBuf.WriteByte('\n')
			}
		case xml.CharData:
			if inTextTag {
				textBuf.Write(t)
			}
		case xml.EndElement:
			if t.Name.Local == "t" {
				inTextTag = false
			}
			depth--
		}
	}
	run.text = textBuf.String()
	return run, nil
}

func renderImportedParagraph(
	p ooxmlParagraph,
	orderedNums map[string]bool,
	styleHeadings map[string]int,
	orderedCounters map[int]int,
) (string, bool) {
	styleLower := strings.ToLower(strings.TrimSpace(p.style))

	// Code block style
	if styleLower == "codeblock" || strings.Contains(styleLower, "code") {
		rawCode := plainTextOfInlines(p.runs)
		if strings.TrimSpace(rawCode) == "" {
			return "", false
		}
		return "```\n" + strings.TrimRight(rawCode, "\n") + "\n```", false
	}

	// Heading detection
	headingLvl := headingLevelFromStyle(p.style, styleHeadings)
	if headingLvl == 0 && p.outlineLvl >= 1 && p.outlineLvl <= 4 {
		headingLvl = p.outlineLvl
	}
	if headingLvl > 0 {
		// Strip redundant bold on heading runs when all runs are bold
		runs := p.runs
		allBold := len(runs) > 0
		for _, r := range runs {
			if strings.TrimSpace(r.text) != "" && !r.bold {
				allBold = false
				break
			}
		}
		if allBold {
			cleaned := make([]mdInline, len(runs))
			copy(cleaned, runs)
			for i := range cleaned {
				cleaned[i].bold = false
			}
			runs = cleaned
		}
		txt := strings.TrimSpace(strings.ReplaceAll(serializeInlinesToMarkdown(runs), "\n", " "))
		if txt == "" {
			return "", false
		}
		return strings.Repeat("#", min(4, headingLvl)) + " " + txt, false
	}

	// Quote block
	if styleLower == "quote" || styleLower == "intensequote" || styleLower == "blocktext" || strings.Contains(styleLower, "quote") {
		txt := strings.TrimSpace(serializeInlinesToMarkdown(p.runs))
		if txt == "" {
			return "", false
		}
		lines := strings.Split(txt, "\n")
		for i := range lines {
			lines[i] = "> " + strings.TrimSpace(lines[i])
		}
		return strings.Join(lines, "\n"), false
	}

	// List item
	if p.numID != "" && p.numID != "0" {
		txt := strings.TrimSpace(strings.ReplaceAll(serializeInlinesToMarkdown(p.runs), "\n", " "))
		if txt == "" {
			return "", true
		}
		indent := strings.Repeat("  ", min(3, p.ilvl))
		if orderedNums[p.numID] {
			orderedCounters[p.ilvl]++
			return fmt.Sprintf("%s%d. %s", indent, orderedCounters[p.ilvl], txt), true
		}
		if after, ok := strings.CutPrefix(txt, "☑ "); ok {
			return indent + "- [x] " + strings.TrimSpace(after), true
		}
		if after, ok := strings.CutPrefix(txt, "☐ "); ok {
			return indent + "- [ ] " + strings.TrimSpace(after), true
		}
		return indent + "- " + txt, true
	}

	txt := strings.TrimSpace(serializeInlinesToMarkdown(p.runs))
	if txt == "" {
		if p.hasHRBorder {
			return "---", false
		}
		return "", false
	}
	return txt, false
}

func readOOXMLTable(dec *xml.Decoder, _ xml.StartElement, relLinks map[string]string) (string, error) {
	var rows [][]string
	depth := 1

	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "tr" {
				rowCells, rerr := readOOXMLTableRow(dec, relLinks)
				depth-- // consumed </w:tr>
				if rerr != nil {
					return "", rerr
				}
				rows = append(rows, rowCells)
			}
		case xml.EndElement:
			depth--
		}
	}

	if len(rows) == 0 {
		return "", nil
	}
	maxCols := 0
	for _, r := range rows {
		if len(r) > maxCols {
			maxCols = len(r)
		}
	}
	if maxCols == 0 {
		return "", nil
	}

	var b strings.Builder
	writeRow := func(cells []string) {
		b.WriteString("|")
		for c := 0; c < maxCols; c++ {
			val := ""
			if c < len(cells) {
				val = strings.ReplaceAll(strings.TrimSpace(cells[c]), "|", `\|`)
				val = strings.ReplaceAll(val, "\n", " ")
			}
			b.WriteString(" " + val + " |")
		}
	}

	writeRow(rows[0])
	b.WriteByte('\n')
	b.WriteString("|")
	for c := 0; c < maxCols; c++ {
		b.WriteString(" --- |")
	}
	for r := 1; r < len(rows); r++ {
		b.WriteByte('\n')
		writeRow(rows[r])
	}
	return b.String(), nil
}

func readOOXMLTableRow(dec *xml.Decoder, relLinks map[string]string) ([]string, error) {
	var cells []string
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "tc" {
				cellText, cerr := readOOXMLTableCell(dec, relLinks)
				depth-- // consumed </w:tc>
				if cerr != nil {
					return nil, cerr
				}
				cells = append(cells, cellText)
			}
		case xml.EndElement:
			depth--
		}
	}
	return cells, nil
}

func readOOXMLTableCell(dec *xml.Decoder, relLinks map[string]string) (string, error) {
	var paras []string
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "p" {
				p, perr := readOOXMLParagraphClean(dec, relLinks)
				depth-- // consumed </w:p>
				if perr != nil {
					return "", perr
				}
				txt := strings.TrimSpace(serializeInlinesToMarkdown(p.runs))
				if txt != "" {
					paras = append(paras, txt)
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	return strings.Join(paras, " "), nil
}

func readOOXMLParagraphClean(dec *xml.Decoder, relLinks map[string]string) (ooxmlParagraph, error) {
	p := ooxmlParagraph{outlineLvl: -1}
	depth := 1
	var curLink string
	inDel := 0

	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return p, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch t.Name.Local {
			case "del":
				inDel++
			case "pStyle":
				p.style = xmlAttrVal(t, "val")
			case "hyperlink":
				curLink = relLinks[xmlAttrVal(t, "id")]
			case "r":
				run, rerr := readOOXMLRun(dec)
				depth--
				if rerr != nil {
					return p, rerr
				}
				if inDel == 0 && run.text != "" {
					if curLink != "" {
						run.link = curLink
					}
					p.runs = append(p.runs, run)
				}
			}
		case xml.EndElement:
			if t.Name.Local == "del" && inDel > 0 {
				inDel--
			}
			if t.Name.Local == "hyperlink" {
				curLink = ""
			}
			depth--
		}
	}
	p.runs = coalesceInlines(p.runs)
	return p, nil
}

func serializeInlinesToMarkdown(runs []mdInline) string {
	var b strings.Builder
	for _, r := range runs {
		if r.text == "" {
			continue
		}
		lead, core, trail := splitOuterHorizontalSpace(r.text)
		if core == "" {
			b.WriteString(r.text)
			continue
		}
		formatted := core
		if r.code {
			formatted = "`" + formatted + "`"
		} else {
			if r.bold && r.italic {
				formatted = "***" + formatted + "***"
			} else if r.bold {
				formatted = "**" + formatted + "**"
			} else if r.italic {
				formatted = "*" + formatted + "*"
			}
			if r.strike {
				formatted = "~~" + formatted + "~~"
			}
		}
		if r.link != "" {
			formatted = "[" + formatted + "](" + r.link + ")"
		}
		b.WriteString(lead)
		b.WriteString(formatted)
		b.WriteString(trail)
	}
	return b.String()
}

func splitOuterHorizontalSpace(s string) (lead, core, trail string) {
	start := 0
	for start < len(s) && (s[start] == ' ' || s[start] == '\t') {
		start++
	}
	if start == len(s) {
		return s, "", ""
	}
	end := len(s)
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	return s[:start], s[start:end], s[end:]
}

func collapseConsecutiveListSpacing(md string) string {
	blocks := strings.Split(md, "\n\n")
	if len(blocks) <= 1 {
		return md
	}
	var b strings.Builder
	for i, blk := range blocks {
		if i > 0 {
			if isSingleListLine(blocks[i-1]) && isSingleListLine(blk) {
				b.WriteByte('\n')
			} else {
				b.WriteString("\n\n")
			}
		}
		b.WriteString(blk)
	}
	return b.String()
}

func isSingleListLine(s string) bool {
	if strings.Contains(s, "\n") {
		return false
	}
	return mdULRe.MatchString(s) || mdOLRe.MatchString(s)
}

func headingLevelFromStyle(styleID string, styleMap map[string]int) int {
	if lvl, ok := styleMap[styleID]; ok && lvl >= 1 && lvl <= 4 {
		return lvl
	}
	s := strings.ToLower(strings.TrimSpace(styleID))
	switch s {
	case "heading1", "heading 1", "1", "标题1", "标题 1", "title":
		return 1
	case "heading2", "heading 2", "2", "标题2", "标题 2", "subtitle":
		return 2
	case "heading3", "heading 3", "3", "标题3", "标题 3":
		return 3
	case "heading4", "heading 4", "4", "标题4", "标题 4":
		return 4
	}
	for lvl := 1; lvl <= 4; lvl++ {
		if strings.HasPrefix(s, fmt.Sprintf("heading%d", lvl)) || strings.HasPrefix(s, fmt.Sprintf("heading %d", lvl)) {
			return lvl
		}
	}
	return 0
}

func parseDOCXHyperlinkRels(raw []byte) map[string]string {
	out := map[string]string{}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "Relationship" {
			continue
		}
		id := xmlAttrVal(se, "Id")
		typ := xmlAttrVal(se, "Type")
		target := xmlAttrVal(se, "Target")
		if id != "" && target != "" && strings.HasSuffix(strings.ToLower(typ), "/hyperlink") {
			out[id] = target
		}
	}
	return out
}

func parseDOCXNumberingMap(raw []byte) map[string]bool {
	abstractOrdered := map[string]bool{}
	numToAbstract := map[string]string{}

	dec := xml.NewDecoder(bytes.NewReader(raw))
	var curAbstractID, curNumID string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "abstractNum":
				curAbstractID = xmlAttrVal(t, "abstractNumId")
			case "numFmt":
				if curAbstractID != "" {
					val := strings.ToLower(xmlAttrVal(t, "val"))
					if val != "" && val != "bullet" && val != "none" {
						if _, exists := abstractOrdered[curAbstractID]; !exists {
							abstractOrdered[curAbstractID] = true
						}
					} else if val == "bullet" {
						if _, exists := abstractOrdered[curAbstractID]; !exists {
							abstractOrdered[curAbstractID] = false
						}
					}
				}
			case "num":
				curNumID = xmlAttrVal(t, "numId")
			case "abstractNumId":
				if curNumID != "" {
					numToAbstract[curNumID] = xmlAttrVal(t, "val")
				}
			}
		case xml.EndElement:
			if t.Name.Local == "abstractNum" {
				curAbstractID = ""
			} else if t.Name.Local == "num" {
				curNumID = ""
			}
		}
	}

	out := map[string]bool{}
	for numID, absID := range numToAbstract {
		out[numID] = abstractOrdered[absID]
	}
	return out
}

func parseDOCXStyleHeadings(raw []byte) map[string]int {
	out := map[string]int{}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var curStyleID string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "style":
				curStyleID = xmlAttrVal(t, "styleId")
			case "name":
				if curStyleID != "" {
					if lvl := headingLevelFromStyle(xmlAttrVal(t, "val"), nil); lvl > 0 {
						out[curStyleID] = lvl
					}
				}
			case "outlineLvl":
				if curStyleID != "" {
					if v, cerr := strconv.Atoi(xmlAttrVal(t, "val")); cerr == nil && v >= 0 && v <= 3 {
						if _, exists := out[curStyleID]; !exists {
							out[curStyleID] = v + 1
						}
					}
				}
			}
		case xml.EndElement:
			if t.Name.Local == "style" {
				curStyleID = ""
			}
		}
	}
	return out
}

func xmlAttrVal(se xml.StartElement, localName string) string {
	for _, a := range se.Attr {
		if strings.EqualFold(a.Name.Local, localName) {
			return a.Value
		}
	}
	return ""
}

func isXMLToggleOn(val string) bool {
	v := strings.ToLower(strings.TrimSpace(val))
	return v == "" || (v != "0" && v != "false" && v != "off" && v != "none")
}
