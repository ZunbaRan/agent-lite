package formats

import (
	"html"
	"strconv"
	"strings"
)

type wordReader struct {
	officePart
	doc                   DocumentData
	styles                map[string]*node
	defaults, defaultRun  *node
	defaultStyle          string
	nums, abstract        map[string]map[int]*node
	numIDs                map[string]string
	tables                int
	text, outline, legacy strings.Builder
}

func (w *wordReader) setup() error {
	w.styles = map[string]*node{}
	if w.files["word/styles.xml"] != nil {
		root, err := w.part("word/styles.xml")
		if err != nil {
			return err
		}
		w.defaults = root.child("docDefaults").child("pPrDefault").child("pPr")
		w.defaultRun = root.child("docDefaults").child("rPrDefault").child("rPr")
		for _, s := range root.children {
			if s.name == "style" {
				id := s.attr("styleId")
				w.styles[id] = s
				if s.attr("type") == "paragraph" && s.attr("default") == "1" {
					w.defaultStyle = id
				}
			}
		}
	}
	if w.files["word/numbering.xml"] == nil {
		return nil
	}
	root, err := w.part("word/numbering.xml")
	if err != nil {
		return err
	}
	w.nums = map[string]map[int]*node{}
	w.abstract = map[string]map[int]*node{}
	w.numIDs = map[string]string{}
	for _, n := range root.children {
		levels := map[int]*node{}
		switch n.name {
		case "abstractNum":
			w.abstract[n.attr("abstractNumId")] = levels
		case "num":
			id := n.attr("numId")
			w.nums[id] = levels
			w.numIDs[id] = n.child("abstractNumId").val()
		default:
			continue
		}
		for _, l := range n.children {
			if l.name == "lvl" || l.name == "lvlOverride" {
				levels[number(l.attr("ilvl"))] = l
			}
		}
	}
	return nil
}

func (w *wordReader) inherit(id string, apply func(string, *node)) {
	var chain [32]string
	count := 0
	for id != "" && count < len(chain) {
		chain[count] = id
		count++
		id = w.styles[id].child("basedOn").val()
	}
	for i := count - 1; i >= 0; i-- {
		s := w.styles[chain[i]]
		apply(chain[i], s)
		if name := s.child("name").val(); name != "" {
			apply(name, nil)
		}
	}
}

var highlights = map[string]string{"yellow": "FFFF00", "green": "00FF00", "cyan": "00FFFF", "magenta": "FF00FF", "blue": "0000FF", "red": "FF0000", "darkBlue": "000080", "darkCyan": "008080", "darkGreen": "008000", "darkMagenta": "800080", "darkRed": "800000", "darkYellow": "808000", "darkGray": "808080", "lightGray": "C0C0C0", "black": "000000", "white": "FFFFFF"}

func wordRun(r *Run, n *node) {
	if n == nil {
		return
	}
	for _, v := range n.children {
		switch v.name {
		case "b":
			r.Bold = v.enabled()
		case "i":
			r.Italic = v.enabled()
		case "u":
			r.Underline = v.enabled()
		case "strike", "dstrike":
			r.Strike = v.enabled()
		case "vertAlign":
			r.Vertical = v.val()
		case "color":
			r.Color = rgb(v.val())
		case "shd":
			r.FillHex = rgb(v.attr("fill"))
		case "rFonts":
			font := strings.ToLower(v.attr("ascii") + " " + v.attr("hAnsi") + " " + v.attr("eastAsia"))
			for _, s := range []string{"consolas", "menlo", "courier", "jetbrains", "sf mono", "monaco"} {
				if strings.Contains(font, s) {
					r.Code = true
					break
				}
			}
		}
	}
	if v := n.child("highlight"); v != nil {
		r.FillHex = highlights[v.val()]
	}
}

func (w *wordReader) paragraph(n *node, tid, row, col int) *Paragraph {
	p := Paragraph{Table: tid, Row: row, Column: col}
	var base Run
	wordRun(&base, w.defaultRun)
	apply := func(props *node) {
		if props == nil {
			return
		}
		if v := props.child("outlineLvl"); v != nil {
			p.Level = number(v.val()) + 1
		}
		if v := props.child("jc"); v != nil {
			p.Align = alignment(v.val())
		}
		if v := props.child("shd"); v != nil {
			p.FillHex = rgb(v.attr("fill"))
		}
		if v := props.child("pBdr").child("left"); v != nil {
			p.Quote = v.enabled() && v.val() != "nil"
		}
		if num := props.child("numPr"); num != nil {
			if id := num.child("numId"); id != nil {
				p.ListID = id.val()
			}
			p.List = p.ListID != "0"
			if l := num.child("ilvl"); l != nil {
				p.ListLevel = min(8, max(0, number(l.val())))
			}
		}
	}
	props := n.child("pPr")
	id := props.child("pStyle").val()
	if id == "" {
		id = w.defaultStyle
	}
	apply(w.defaults)
	w.inherit(id, func(name string, s *node) {
		style := strings.ToLower(strings.ReplaceAll(name, " ", ""))
		switch {
		case style == "title" || style == "标题":
			p.Level = 1
		case strings.HasPrefix(style, "heading") || strings.HasPrefix(style, "标题"):
			if l := number(strings.TrimPrefix(strings.TrimPrefix(style, "heading"), "标题")); l > 0 {
				p.Level = l
			}
		case strings.Contains(style, "quote") || style == "引用":
			p.Quote = true
		case strings.Contains(style, "code"):
			p.Code = true
		case strings.HasPrefix(style, "listnumber"):
			p.List = true
			p.Ordered = true
		case strings.HasPrefix(style, "listbullet"):
			p.List = true
		}
		apply(s.child("pPr"))
		wordRun(&base, s.child("rPr"))
	})
	apply(props)
	if p.Level < 1 || p.Level > 9 {
		p.Level = 0
	}
	if p.List {
		lvl := w.abstract[w.numIDs[p.ListID]][p.ListLevel]
		over := w.nums[p.ListID][p.ListLevel]
		if l := over.child("lvl"); l != nil {
			lvl = l
		}
		p.ListFormat = lvl.child("numFmt").val()
		if p.ListFormat != "" {
			p.Ordered = p.ListFormat != "bullet" && p.ListFormat != "none"
		}
		p.Start = number(lvl.child("start").val())
		if v := over.child("startOverride"); v != nil {
			p.Start = number(v.val())
		}
	}
	where := "Paragraph " + strconv.Itoa(len(w.doc.Paragraphs)+1)
	var text strings.Builder
	add := func(r Run) {
		if r.Image != nil {
			text.WriteString("[" + r.Image.Alt + "]")
		} else {
			text.WriteString(r.Text)
		}
		p.Runs = append(p.Runs, r)
	}
	var inline func(*node, Run)
	inline = func(parent *node, r Run) {
		for _, c := range parent.children {
			switch c.name {
			case "r":
				run := r
				pr := c.child("rPr")
				w.inherit(pr.child("rStyle").val(), func(name string, s *node) {
					if strings.Contains(strings.ToLower(name), "code") {
						run.Code = true
					}
					wordRun(&run, s.child("rPr"))
				})
				wordRun(&run, pr)
				inline(c, run)
			case "hyperlink":
				link := r
				link.Link = w.links[c.attr("id")]
				if anchor := c.attr("anchor"); link.Link == "" && anchor != "" {
					link.Link = "#" + anchor
				}
				if link.Link == "" {
					w.issue("link destination", where)
				}
				inline(c, link)
			case "ins", "sdt", "sdtContent", "fldSimple", "smartTag", "moveTo":
				inline(c, r)
			case "AlternateContent":
				inline(choice(c), r)
			case "t", "br", "cr", "tab":
				run := r
				run.Text = c.content()
				add(run)
			case "drawing", "pict", "object":
				add(w.drawing(c, where))
			case "footnoteReference", "endnoteReference", "sym":
				w.issue(c.name, where)
				add(Run{Text: "[" + c.name + "]"})
			}
		}
	}
	inline(n, base)
	p.Text = text.String()
	w.doc.Paragraphs = append(w.doc.Paragraphs, p)
	tag := "p"
	if p.Level > 0 {
		tag = "h" + strconv.Itoa(min(6, p.Level))
		w.outline.WriteString(strings.Repeat("  ", p.Level-1) + p.Text + "\n")
	}
	if p.List {
		w.text.WriteString(strings.Repeat("  ", p.ListLevel))
		if p.Ordered {
			w.text.WriteString("1. ")
		} else {
			w.text.WriteString("• ")
		}
	}
	w.text.WriteString(p.Text + "\n")
	// Compatibility text-only fragment. The static viewer consumes Blocks.
	w.legacy.WriteString("<" + tag + ">" + strings.ReplaceAll(html.EscapeString(p.Text), "\n", "<br>") + "</" + tag + ">")
	return &p
}

func choice(n *node) *node {
	if c := n.child("Choice"); c != nil {
		return c
	}
	return n.child("Fallback")
}

func (w *wordReader) table(n *node) *Table {
	w.tables++
	id := w.tables
	t := &Table{}
	prev := map[int]*TableCell{}
	w.legacy.WriteString("<table>")
	for _, tr := range n.children {
		if tr.name != "tr" {
			continue
		}
		w.legacy.WriteString("<tr>")
		props := tr.child("trPr")
		row := TableRow{Header: props.child("tblHeader").enabled()}
		col := 1 + min(maxColumns, max(0, number(props.child("gridBefore").val())))
		current := map[int]*TableCell{}
		for _, tc := range tr.children {
			if tc.name != "tc" {
				continue
			}
			pr := tc.child("tcPr")
			cell := &TableCell{ColSpan: max(1, min(1000, number(pr.child("gridSpan").val()))), RowSpan: 1, FillHex: rgb(pr.child("shd").attr("fill")), Align: alignment(pr.child("jc").val()), Vertical: pr.child("vAlign").val()}
			w.legacy.WriteString("<td>")
			cell.Blocks = w.blocks(tc, id, len(t.Rows)+1, col)
			w.legacy.WriteString("</td>")
			merge := pr.child("vMerge")
			if above := prev[col]; merge != nil && merge.val() != "restart" && above != nil && above.ColSpan == cell.ColSpan {
				above.RowSpan++
				for _, b := range cell.Blocks {
					if b.Paragraph == nil || b.Paragraph.Text != "" {
						above.Blocks = append(above.Blocks, b)
					}
				}
				current[col] = above
			} else {
				row.Cells = append(row.Cells, cell)
				if merge != nil {
					current[col] = cell
				}
			}
			col += cell.ColSpan
		}
		t.Rows = append(t.Rows, row)
		prev = current
		w.legacy.WriteString("</tr>")
	}
	w.legacy.WriteString("</table>")
	return t
}

func (w *wordReader) blocks(parent *node, tid, row, col int) []Block {
	var out []Block
	for _, n := range parent.children {
		switch n.name {
		case "p":
			out = append(out, Block{Paragraph: w.paragraph(n, tid, row, col)})
		case "tbl":
			out = append(out, Block{Table: w.table(n)})
		case "sdt", "sdtContent", "ins", "customXml", "moveTo":
			out = append(out, w.blocks(n, tid, row, col)...)
		case "AlternateContent":
			out = append(out, w.blocks(choice(n), tid, row, col)...)
		case "sectPr":
			for _, c := range n.children {
				if c.name == "headerReference" || c.name == "footerReference" {
					w.issue(c.name, "Section")
				}
			}
		case "altChunk", "object":
			w.issue(n.name, "Body")
			out = append(out, Block{Paragraph: &Paragraph{Text: "[" + n.name + " omitted]"}})
		}
	}
	return out
}

func ParseDOCX(data []byte) (DocumentData, error) {
	a, err := open(data)
	if err != nil {
		return DocumentData{}, err
	}
	const part = "word/document.xml"
	root, err := a.part(part)
	if err != nil {
		return DocumentData{}, err
	}
	body := root.child("body")
	if body == nil {
		return DocumentData{}, ErrFormat
	}
	rel, err := a.relationships(part)
	if err != nil {
		return DocumentData{}, err
	}
	w := wordReader{officePart: officePart{archive: a, name: part, relations: rel}}
	if err = w.setup(); err != nil {
		return DocumentData{}, err
	}
	w.doc.Blocks = w.blocks(body, 0, 0, 0)
	w.doc.HTML = w.legacy.String()
	w.doc.Text = strings.TrimSuffix(w.text.String(), "\n")
	w.doc.Outline = strings.TrimSuffix(w.outline.String(), "\n")
	w.doc.Issues = w.issues
	return w.doc, nil
}
