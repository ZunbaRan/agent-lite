// Package formats provides bounded, read-only structural Office previews.
// It never follows external relationships or evaluates formulas or macros.
package formats

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"time"
)

var (
	ErrLimit  = errors.New("formats: preview resource limit exceeded")
	ErrFormat = errors.New("formats: invalid document")
)

const (
	maxBytes   = 64 << 20
	maxPart    = 16 << 20
	maxFiles   = 2048
	maxCells   = 1_000_000
	maxRows    = 100_000
	maxColumns = 16384
)

type PreviewIssue struct {
	Part, Feature, Location string
	Count                   int
}

// Rows mirrors Cells.Display at the original, possibly sparse coordinates.
type TableData struct {
	Name      string
	Hidden    bool
	Rows      [][]string
	Cells     [][]Cell
	Merges    []MergeRange
	ColWidths []float32
}
type WorkbookData struct {
	Sheets      []TableData
	Styles      []CellStyle
	ActiveSheet int
	Date1904    bool
	Issues      []PreviewIssue
}
type Run struct {
	Text, Link, Color, FillHex, Vertical  string
	Bold, Italic, Underline, Strike, Code bool
	Size                                  float64 // points
	Image                                 *Raster
}
type Block struct {
	Paragraph *Paragraph
	Table     *Table
}
type Table struct{ Rows []TableRow }
type TableRow struct {
	Header bool
	Cells  []*TableCell
}
type TableCell struct {
	ColSpan, RowSpan         int
	FillHex, Align, Vertical string
	Blocks                   []Block
}
type Paragraph struct {
	Runs                               []Run
	Align, FillHex, ListID, ListFormat string
	Quote, Code, Ordered               bool
	Start                              int
	Text                               string
	Level                              int // heading level, zero for ordinary paragraphs
	List                               bool
	ListLevel                          int
	Table, Row, Column                 int // one-based when inside a table
}
type DocumentData struct {
	Blocks              []Block
	Issues              []PreviewIssue
	Paragraphs          []Paragraph
	HTML, Text, Outline string
}
type Slide struct {
	Width, Height int
	Background    string
	Shapes        []Shape
	Issues        []PreviewIssue
	Title         string
	Body, List    []string
	Notes         string
}
type Shape struct {
	X, Y, W, H float64 // fractions of the slide
	Title      bool
	FillHex    string
	Image      *Raster
	Blocks     []Block
}
type PresentationData struct {
	Slides        []Slide
	Width, Height int
	Issues        []PreviewIssue
}

// Sample complete logical records, ignoring quoted separators. Prefer a
// consistent nonzero field count to punctuation inside free text.
func delimiter(data []byte) (byte, []byte) {
	if line, rest, ok := bytes.Cut(data, []byte("\n")); ok {
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) == 5 && strings.EqualFold(string(line[:4]), "sep=") && strings.ContainsRune(",;\t|", rune(line[4])) {
			return line[4], rest
		}
	}
	var counts [12][256]int
	n, quoted := 0, false
	for _, ch := range data[:min(len(data), 65536)] {
		if ch == '"' {
			quoted = !quoted
		}
		if quoted {
			continue
		}
		if ch == '\n' {
			n++
			if n == len(counts) {
				break
			}
			continue
		}
		counts[n][ch]++
	}
	best, score := byte(','), 0
	for _, sep := range []byte(",;\t|") {
		freq := map[int]int{}
		for _, row := range counts {
			if k := row[sep]; k > 0 {
				freq[k]++
				if v := freq[k]*100 + min(k, 99); v > score {
					score, best = v, sep
				}
			}
		}
	}
	return best, data
}

func ParseCSV(data []byte) (TableData, error) {
	if len(data) > maxPart {
		return TableData{}, ErrLimit
	}
	// encoding/csv allocates field offsets for the entire record before
	// returning it. Reject exceptionally wide rows before that allocation.
	sep, data := delimiter(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	quoted, columns := false, 1
	for _, ch := range data {
		switch ch {
		case '"':
			// Escaped quotes come in pairs and leave the state unchanged.
			quoted = !quoted
		case sep:
			if !quoted {
				columns++
				if columns > maxColumns {
					return TableData{}, ErrLimit
				}
			}
		case '\n':
			if !quoted {
				columns = 1
			}
		}
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma = rune(sep)
	r.FieldsPerRecord = -1
	var t TableData
	cells := 0
	for {
		row, err := r.Read()
		if err == io.EOF {
			t.measure()
			return t, nil
		}
		if err != nil {
			return TableData{}, err
		}
		cells += len(row)
		if cells > maxCells || len(t.Rows) >= maxRows || len(row) > maxColumns {
			return TableData{}, ErrLimit
		}
		t.Rows = append(t.Rows, row)
		typed := make([]Cell, len(row))
		for i, v := range row {
			kind := KindString
			if v == "" {
				kind = KindEmpty
			} else if _, err := strconv.ParseFloat(v, 64); err == nil {
				kind = KindNumber
			}
			typed[i] = Cell{Raw: v, Display: v, Kind: kind}
		}
		t.Cells = append(t.Cells, typed)
	}
}

type archive struct {
	files                     map[string]*zip.File
	remaining, nodes          int
	deadline                  time.Time
	media                     map[string]*Raster
	mediaIn, mediaOut, pixels int
}

func open(data []byte) (*archive, error) {
	if len(data) > maxBytes {
		return nil, ErrLimit
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	if len(z.File) > maxFiles {
		return nil, ErrLimit
	}
	a := &archive{files: map[string]*zip.File{}, remaining: maxBytes, nodes: 500000, deadline: time.Now().Add(10 * time.Second)}
	var total uint64
	for _, f := range z.File {
		size := f.UncompressedSize64
		if size > maxPart || total+size > maxBytes || size > 1<<20 && f.CompressedSize64 < size/250 {
			return nil, ErrLimit
		}
		total += size
		if f.FileInfo().IsDir() {
			continue
		}
		if !fs.ValidPath(f.Name) || strings.Contains(f.Name, "\\") || a.files[f.Name] != nil {
			return nil, ErrFormat
		}
		a.files[f.Name] = f
	}
	return a, nil
}

// Retain document order and namespace-independent local names. XML depth,
// attributes and node counts are bounded independently of compressed size.
type node struct {
	name, text string
	attrs      []xml.Attr
	children   []*node
}

func (n *node) attr(key string) string {
	if n != nil {
		for _, a := range n.attrs {
			if a.Name.Local == key && (key != "id" || a.Name.Space != "") {
				return a.Value
			}
		}
		for _, a := range n.attrs {
			if a.Name.Local == key {
				return a.Value
			}
		}
	}
	return ""
}
func (n *node) child(name string) *node {
	if n != nil {
		for _, c := range n.children {
			if c.name == name {
				return c
			}
		}
	}
	return nil
}
func (n *node) walk(name string, visit func(*node)) {
	if n == nil {
		return
	}
	for _, c := range n.children {
		if c.name == name {
			visit(c)
		} else {
			c.walk(name, visit)
		}
	}
}
func (n *node) content() string {
	var b strings.Builder
	var add func(*node)
	add = func(n *node) {
		switch n.name {
		case "t":
			b.WriteString(n.text)
		case "br", "cr":
			b.WriteByte('\n')
		case "tab":
			b.WriteByte('\t')
		case "r", "p", "si", "is", "hyperlink", "ins", "sdt", "sdtContent", "fld", "fldSimple", "txBody":
			for _, c := range n.children {
				add(c)
			}
		}
	}
	if n != nil {
		add(n)
	}
	return b.String()
}

func (a *archive) part(name string) (*node, error) {
	f := a.files[name]
	if f == nil {
		return nil, ErrFormat
	}
	if int(f.UncompressedSize64) > a.remaining || time.Now().After(a.deadline) {
		return nil, ErrLimit
	}
	a.remaining -= int(f.UncompressedSize64)
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	dec := xml.NewDecoder(io.LimitReader(rc, maxPart+1))
	root := new(node)
	stack := []*node{root}
	var value strings.Builder
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		cur := stack[len(stack)-1]
		switch t := tok.(type) {
		case xml.Directive:
			return nil, ErrFormat
		case xml.StartElement:
			a.nodes--
			if len(stack) > 96 || len(t.Attr) > 128 || a.nodes < 0 || a.nodes%1024 == 0 && time.Now().After(a.deadline) {
				return nil, ErrLimit
			}
			c := &node{name: t.Name.Local, attrs: t.Attr}
			cur.children = append(cur.children, c)
			stack = append(stack, c)
			value.Reset()
		case xml.CharData:
			if cur.name == "t" || cur.name == "v" || cur.name == "f" {
				value.Write(t)
			}
		case xml.EndElement:
			cur.text = value.String()
			value.Reset()
			stack = stack[:len(stack)-1]
		}
	}
	if len(root.children) != 1 || len(stack) != 1 {
		return nil, ErrFormat
	}
	return root.children[0], nil
}

func number(v string) int {
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0
	}
	return n
}
func (n *node) val() string   { return n.attr("val") }
func (n *node) enabled() bool { return n != nil && !isFalse(n.val()) }
func isFalse(v string) bool   { return v == "false" || v == "0" || v == "off" || v == "none" }
func (n *node) first(name string) *node {
	if n != nil {
		for _, c := range n.children {
			if c.name == name {
				return c
			}
			if v := c.first(name); v != nil {
				return v
			}
		}
	}
	return nil
}
func rgb(s string) string {
	if len(s) == 6 {
		if _, err := strconv.ParseUint(s, 16, 24); err == nil {
			return strings.ToUpper(s)
		}
	}
	return ""
}
func alignment(s string) string {
	switch s {
	case "l", "left", "start":
		return "left"
	case "r", "right", "end":
		return "right"
	case "center", "ctr":
		return "center"
	case "both", "justify", "just":
		return "justify"
	}
	return ""
}
