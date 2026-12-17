package formats

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"reflect"
	"strings"
	"testing"
)

func archiveBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, content := range files {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// CSV supports quoted separators, multiline fields, BOM and jagged records.
func TestCSV(t *testing.T) {
	got, err := ParseCSV([]byte("\ufeff甲,乙\r\n\"a,b\",\"c\nd\"\r\n🙂"))
	if err != nil || !reflect.DeepEqual(got.Rows, [][]string{{"甲", "乙"}, {"a,b", "c\nd"}, {"🙂"}}) {
		t.Fatal(got, err)
	}
	if _, err = ParseCSV([]byte("\"unterminated")); err == nil {
		t.Fatal("accepted malformed CSV")
	}
	wide := strings.Repeat(",", maxColumns)
	if _, err = ParseCSV([]byte(wide)); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	if _, err = ParseCSV([]byte("\"" + wide + "\"")); err != nil {
		t.Fatal(err)
	}
}

// Relationship order, sparse positions, rich strings and cached formulas are retained.
func TestXLSX(t *testing.T) {
	files := map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="rels"><sheets><sheet name="Hidden" state="veryHidden" r:id="z"/><sheet name="Visible" r:id="a"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/><Relationship Id="z" Target="/xl/worksheets/sheet9.xml"/></Relationships>`,
		"xl/sharedStrings.xml":       `<sst><si><r><t>甲</t></r><r><t>🙂</t></r></si></sst>`,
		"xl/worksheets/sheet9.xml":   `<worksheet><sheetData><row><c r="C5" t="s"><v>0</v></c><c r="D5" t="inlineStr"><is><t>hi &amp; bye</t></is></c><c r="AA5"><f>1+2</f><v>3</v></c></row></sheetData></worksheet>`,
		"xl/worksheets/sheet1.xml":   `<worksheet><sheetData><row r="1"><c t="b"><v>1</v></c></row></sheetData></worksheet>`,
	}
	w, err := ParseXLSX(archiveBytes(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Sheets) != 2 || !w.Sheets[0].Hidden || w.Sheets[1].Name != "Visible" || w.Sheets[1].Rows[0][0] != "TRUE" {
		t.Fatal(w)
	}
	rows := w.Sheets[0].Rows
	if len(rows) != 5 || len(rows[0]) != 0 || len(rows[4]) != 27 || rows[4][1] != "" || rows[4][2] != "甲🙂" || rows[4][3] != "hi & bye" || rows[4][26] != "3" {
		t.Fatal(rows)
	}
	files["xl/worksheets/sheet9.xml"] = `<worksheet><sheetData><row><c r="XFD9999999"/></row></sheetData></worksheet>`
	if _, err = ParseXLSX(archiveBytes(t, files)); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
}

// DOCX text cannot inject markup. Tables, headings and lists retain their paragraph anchors.
func TestDOCX(t *testing.T) {
	data := archiveBytes(t, map[string]string{"word/document.xml": `<w:document xmlns:w="word"><w:body>
 <w:p><w:pPr><w:pStyle w:val="Heading2"/></w:pPr><w:r><w:t>标题</w:t></w:r></w:p>
 <w:p><w:pPr><w:numPr><w:ilvl w:val="1"/></w:numPr></w:pPr><w:r><w:t>&lt;script&gt;</w:t><w:br/><w:t>&amp; test</w:t></w:r></w:p>
 <w:tbl><w:tr><w:tc><w:p><w:r><w:t>格</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
 </w:body></w:document>`})
	d, err := ParseDOCX(data)
	if err != nil || len(d.Paragraphs) != 3 || d.Paragraphs[0].Level != 2 || !d.Paragraphs[1].List || d.Paragraphs[2].Column != 1 || !strings.Contains(d.Text, "<script>\n& test") ||
		strings.Contains(d.HTML, "<script>") || !strings.Contains(d.HTML, "<td><p>格") || !strings.Contains(d.Outline, "标题") {
		t.Fatal(d, err)
	}
}

// Slide IDs and note relationships, not filenames or numeric ids, define presentation order.
func TestPPTX(t *testing.T) {
	shape := func(ph, v string) string {
		return `<p:sp><p:nvSpPr><p:nvPr><p:ph type="` + ph + `"/></p:nvPr></p:nvSpPr><p:txBody><a:p><a:r><a:t>` + v + `</a:t></a:r></a:p></p:txBody></p:sp>`
	}
	data := archiveBytes(t, map[string]string{
		"ppt/presentation.xml":             `<p:presentation xmlns:r="rel"><p:sldIdLst><p:sldId id="256" r:id="b"/><p:sldId id="257" r:id="a"/></p:sldIdLst></p:presentation>`,
		"ppt/_rels/presentation.xml.rels":  `<Relationships><Relationship Id="a" Target="slides/slide1.xml"/><Relationship Id="b" Target="slides/slide9.xml"/></Relationships>`,
		"ppt/slides/slide9.xml":            "<p:sld>" + shape("body", "item") + shape("title", "First") + "</p:sld>",
		"ppt/slides/slide1.xml":            "<p:sld>" + shape("ctrTitle", "Second") + "</p:sld>",
		"ppt/slides/_rels/slide9.xml.rels": `<Relationships><Relationship Id="n" Target="../notesSlides/notesSlide2.xml"/></Relationships>`,
		"ppt/notesSlides/notesSlide2.xml":  "<p:notes>" + shape("sldNum", "1") + shape("body", "speaker") + "</p:notes>",
	})
	p, err := ParsePPTX(data)
	if err != nil || len(p.Slides) != 2 || p.Slides[0].Title != "First" || p.Slides[0].List[0] != "item" || p.Slides[0].Notes != "speaker" || p.Slides[1].Title != "Second" {
		t.Fatal(p, err)
	}
}

// Resource limits are enforced even for unused zip parts and deeply nested XML.
func TestArchiveLimits(t *testing.T) {
	files := map[string]string{}
	for i := 0; i <= maxFiles; i++ {
		files[fmt.Sprint(i)] = ""
	}
	for _, m := range []map[string]string{files, {"unused": strings.Repeat("X", 2<<20)}, {"word/document.xml": strings.Repeat("<node>", 200)}} {
		if _, err := ParseDOCX(archiveBytes(t, m)); !errors.Is(err, ErrLimit) {
			t.Fatal(err)
		}
	}
	if _, err := ParseDOCX(archiveBytes(t, map[string]string{"../escape": "x"})); err == nil {
		t.Fatal("zip traversal")
	}
}

// A collection of individually acceptable entries can exceed the total budget.
func TestAggregateZipLimit(t *testing.T) {
	files := map[string]string{}
	for i := range 5 {
		files[fmt.Sprint(i)] = "small"
	}
	data := archiveBytes(t, files)
	// Set only the central-directory size declarations. A preview must reject
	// them before opening any of the parts or allocating their declared sizes.
	for rest := data; ; {
		i := bytes.Index(rest, []byte("PK\x01\x02"))
		if i < 0 {
			break
		}
		binary.LittleEndian.PutUint32(rest[i+20:], 1<<20)
		binary.LittleEndian.PutUint32(rest[i+24:], 15<<20)
		rest = rest[i+46:]
	}
	if _, err := ParseDOCX(data); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
}

// A repeated reference consumes output budget even when its pixels are cached.
func TestRasterBudgetsAndReencoding(t *testing.T) {
	var pngData, jpegData, gifData bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 4, 3))
	if err := png.Encode(&pngData, img); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&jpegData, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := gif.Encode(&gifData, img, nil); err != nil {
		t.Fatal(err)
	}
	huge := bytes.Clone(gifData.Bytes())
	binary.LittleEndian.PutUint16(huge[6:8], 4001)
	binary.LittleEndian.PutUint16(huge[8:10], 3000)
	a, err := open(archiveBytes(t, map[string]string{
		"word/media/p.png":     pngData.String(),
		"word/media/j.jpg":     jpegData.String(),
		"word/media/g.gif":     gifData.String(),
		"word/media/over.gif":  string(huge),
		"word/media/large.png": pngData.String(),
		"word/media/fake.jpg":  "<svg onload='run()'/>",
	}))
	if err != nil {
		t.Fatal(err)
	}
	a.files["word/media/large.png"].UncompressedSize64 = maxImageBytes + 1
	for _, name := range []string{"large.png", "over.gif", "fake.jpg"} {
		if a.raster("word/media/"+name) != nil {
			t.Fatal(name)
		}
	}
	if a.pixels != 0 {
		t.Fatal("oversized image reached decoder")
	}
	for file, typ := range map[string]string{"p.png": "png", "j.jpg": "jpeg", "g.gif": "png"} {
		r := a.raster("word/media/" + file)
		if r == nil || !strings.HasPrefix(r.DataURI(), "data:image/"+typ+";base64,") {
			t.Fatal(file, r)
		}
	}
	part := officePart{archive: a, relations: relations{images: map[string]string{"r": "word/media/p.png"}}}
	drawing := &node{children: []*node{{name: "blip", attrs: []xml.Attr{{Name: xml.Name{Local: "embed"}, Value: "r"}}}}}
	a.mediaOut = maxMediaBytes - a.media["word/media/p.png"].size
	if part.drawing(drawing, "1").Image == nil || part.drawing(drawing, "2").Image != nil || len(part.issues) != 1 {
		t.Fatal("aggregate output budget", part.issues)
	}
}

func TestRunContentBoundaries(t *testing.T) {
	a, err := open(archiveBytes(t, map[string]string{"p": `<p><pPr><tabs><tab/></tabs></pPr><r><t>Title</t><tab/><drawing><t>metadata</t></drawing></r><del><r><t>gone</t></r></del><hyperlink><r><t>Link</t></r></hyperlink></p>`}))
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.part("p")
	if err != nil || p.content() != "Title\tLink" {
		t.Fatal(p.content(), err)
	}
}
