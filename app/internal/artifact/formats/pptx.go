package formats

import (
	"strconv"
	"strings"
)

// Affine map from the current group child coordinate system to slide fractions.
type slideSpace struct{ x, y, sx, sy float64 }

func emu(n *node, key string) float64 { return float64(number(n.attr(key))) }
func (s slideSpace) bounds(xf *node) Shape {
	off, ext := xf.child("off"), xf.child("ext")
	return Shape{X: s.x + s.sx*emu(off, "x"), Y: s.y + s.sy*emu(off, "y"), W: s.sx * emu(ext, "cx"), H: s.sy * emu(ext, "cy")}
}
func (s slideSpace) group(xf *node) slideSpace {
	b := s.bounds(xf)
	off, ext := xf.child("chOff"), xf.child("chExt")
	w, h := emu(ext, "cx"), emu(ext, "cy")
	if w <= 0 || h <= 0 || b.W <= 0 || b.H <= 0 {
		return s
	}
	sx, sy := b.W/w, b.H/h
	return slideSpace{b.X - sx*emu(off, "x"), b.Y - sy*emu(off, "y"), sx, sy}
}
func solid(n *node) string { return rgb(n.child("solidFill").child("srgbClr").val()) }
func slideRun(r Run, n *node) Run {
	if b := n.attr("b"); b != "" {
		r.Bold = !isFalse(b)
	}
	if i := n.attr("i"); i != "" {
		r.Italic = !isFalse(i)
	}
	if u := n.attr("u"); u != "" {
		r.Underline = !isFalse(u)
	}
	if v := number(n.attr("sz")); v > 0 {
		r.Size = float64(min(v, 40000)) / 100
	}
	if color := solid(n); color != "" {
		r.Color = color
	}
	return r
}
func slideBlocks(body *node, ph string) []Block {
	var out []Block
	if body == nil {
		return nil
	}
	for _, n := range body.children {
		if n.name != "p" {
			continue
		}
		pr := n.child("pPr")
		p := &Paragraph{Text: n.content(), Align: alignment(pr.attr("algn")), ListLevel: min(8, max(0, number(pr.attr("lvl"))))}
		p.Ordered = pr.child("buAutoNum") != nil
		p.List = pr.child("buNone") == nil && (pr.child("buChar") != nil || p.Ordered || pr.attr("lvl") != "" || ph == "body")
		base := slideRun(Run{}, pr.child("defRPr"))
		for _, c := range n.children {
			switch c.name {
			case "r", "fld", "br", "t":
				r := slideRun(base, c.child("rPr"))
				r.Text = c.content()
				p.Runs = append(p.Runs, r)
			}
		}
		out = append(out, Block{Paragraph: p})
	}
	return out
}
func slideTable(tbl *node) *Table {
	t := &Table{}
	for _, tr := range tbl.children {
		if tr.name != "tr" {
			continue
		}
		row := TableRow{Header: len(t.Rows) == 0 && tbl.child("tblPr").attr("firstRow") == "1"}
		for _, tc := range tr.children {
			if tc.name != "tc" || tc.attr("hMerge") == "1" || tc.attr("vMerge") == "1" || tc.attr("hMerge") == "true" || tc.attr("vMerge") == "true" {
				continue
			}
			pr := tc.child("tcPr")
			cell := &TableCell{ColSpan: min(1000, max(1, number(tc.attr("gridSpan")))), RowSpan: min(1000, max(1, number(tc.attr("rowSpan")))), FillHex: solid(pr), Vertical: pr.attr("anchor"), Blocks: slideBlocks(tc.child("txBody"), "")}
			row.Cells = append(row.Cells, cell)
		}
		t.Rows = append(t.Rows, row)
	}
	return t
}

func placeholder(n *node) string { return n.child("nvSpPr").child("nvPr").child("ph").attr("type") }
func speakerNotes(root *node) string {
	var lines []string
	root.walk("sp", func(n *node) {
		switch placeholder(n) {
		case "sldImg", "sldNum", "dt", "hdr", "ftr":
			return
		}
		for _, b := range slideBlocks(n.child("txBody"), "") {
			lines = append(lines, b.Paragraph.Text)
		}
	})
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func (p *officePart) slide(root *node, width, height int, where string) Slide {
	bg := root.first("bg")
	out := Slide{Width: width, Height: height, Background: solid(bg.child("bgPr"))}
	if bg != nil && out.Background == "" {
		p.issue("background", where)
	}
	var titles []string
	var shapes func(*node, slideSpace)
	shapes = func(parent *node, space slideSpace) {
		for _, n := range parent.children {
			switch n.name {
			case "cSld", "spTree", "Choice", "Fallback":
				shapes(n, space)
				continue
			case "AlternateContent":
				shapes(choice(n), space)
				continue
			case "grpSp":
				shapes(n, space.group(n.child("grpSpPr").child("xfrm")))
				continue
			case "sp", "pic", "graphicFrame", "cxnSp":
			default:
				continue
			}
			pr := n.child("spPr")
			xf := pr.child("xfrm")
			if xf == nil {
				xf = n.child("xfrm")
			}
			shape := space.bounds(xf)
			shape.FillHex = solid(pr)
			if xf.attr("rot") != "" && xf.attr("rot") != "0" {
				p.issue("rotation", where)
			}
			switch n.name {
			case "sp":
				ph := placeholder(n)
				shape.Title = ph == "title" || ph == "ctrTitle"
				shape.Blocks = slideBlocks(n.child("txBody"), ph)
				for _, b := range shape.Blocks {
					para := b.Paragraph
					if strings.TrimSpace(para.Text) == "" {
						continue
					}
					if shape.Title {
						titles = append(titles, para.Text)
					} else {
						out.Body = append(out.Body, para.Text)
						if para.List {
							out.List = append(out.List, para.Text)
						}
					}
				}
				if len(shape.Blocks) == 0 && shape.FillHex == "" {
					p.issue("shape", where)
					continue
				}
			case "graphicFrame", "pic", "cxnSp":
				if tbl := n.first("tbl"); tbl != nil {
					table := slideTable(tbl)
					shape.Blocks = []Block{{Table: table}}
					for _, row := range table.Rows {
						for _, cell := range row.Cells {
							for _, b := range cell.Blocks {
								out.Body = append(out.Body, b.Paragraph.Text)
							}
						}
					}
				} else {
					run := p.drawing(n, where)
					shape.Image = run.Image
					if run.Image == nil {
						shape.Blocks = []Block{{Paragraph: &Paragraph{Text: run.Text}}}
						out.Body = append(out.Body, run.Text)
					}
				}
			}
			out.Shapes = append(out.Shapes, shape)
		}
	}
	shapes(root, slideSpace{sx: 1 / float64(width), sy: 1 / float64(height)})
	out.Title = strings.Join(titles, "\n")
	out.Issues = p.issues
	return out
}

func ParsePPTX(data []byte) (PresentationData, error) {
	a, err := open(data)
	if err != nil {
		return PresentationData{}, err
	}
	const main = "ppt/presentation.xml"
	root, err := a.part(main)
	if err != nil {
		return PresentationData{}, err
	}
	rels, err := a.rels(main)
	if err != nil {
		return PresentationData{}, err
	}
	ids := root.child("sldIdLst")
	if ids == nil {
		return PresentationData{}, ErrFormat
	}
	size := root.child("sldSz")
	deck := PresentationData{Width: number(size.attr("cx")), Height: number(size.attr("cy"))}
	if deck.Width <= 0 || deck.Height <= 0 {
		deck.Width, deck.Height = 12192000, 6858000
	}
	for _, id := range ids.children {
		if id.name != "sldId" {
			continue
		}
		target := rels[id.attr("id")]
		if !strings.HasPrefix(target, "ppt/slides/") {
			return PresentationData{}, ErrFormat
		}
		slideRoot, err := a.part(target)
		if err != nil {
			return PresentationData{}, err
		}
		refs, err := a.relationships(target)
		if err != nil {
			return PresentationData{}, err
		}
		part := officePart{archive: a, relations: refs, name: target}
		slide := part.slide(slideRoot, deck.Width, deck.Height, "Slide "+strconv.Itoa(len(deck.Slides)+1))
		var note string
		for _, file := range refs.parts {
			if strings.HasPrefix(file, "ppt/notesSlides/") {
				if note != "" {
					return PresentationData{}, ErrFormat
				}
				note = file
			}
		}
		if note != "" {
			notes, err := a.part(note)
			if err != nil {
				return PresentationData{}, err
			}
			slide.Notes = speakerNotes(notes)
		}
		deck.Slides = append(deck.Slides, slide)
		deck.Issues = append(deck.Issues, slide.Issues...)
	}
	return deck, nil
}
