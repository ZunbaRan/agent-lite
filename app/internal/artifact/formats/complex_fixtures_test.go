package formats_test

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"agentlite/internal/artifact"
	"agentlite/internal/artifact/formats"
	"agentlite/internal/artifact/preview"
)

func pack(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for path, source := range files {
		part, err := z.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write([]byte(source)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func picture(t *testing.T) string {
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.String() + "untrusted trailer"
}
func require(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
}

func TestComplexWord(t *testing.T) {
	files := map[string]string{
		"word/styles.xml":              `<styles><style styleId="Base"><name val="Heading 2"/><rPr><b/><i/></rPr></style><style styleId="Custom"><basedOn val="Base"/></style></styles>`,
		"word/numbering.xml":           `<numbering><abstractNum abstractNumId="9"><lvl ilvl="0"><numFmt val="decimal"/></lvl><lvl ilvl="1"><numFmt val="bullet"/></lvl></abstractNum><num numId="4"><abstractNumId val="9"/></num></numbering>`,
		"word/_rels/document.xml.rels": `<Relationships><Relationship Id="pic" Type="x/image" Target="media/img.png"/><Relationship Id="link" Type="x/hyperlink" TargetMode="External" Target="https://example.org/?a=1&amp;b=2"/><Relationship Id="bad" Target="../word/media/img.png"/><Relationship Id="ext" Type="x/image" TargetMode="External" Target="https://example.org/img.png"/></Relationships>`,
		"word/media/img.png":           picture(t),
		"word/document.xml": `<w:document xmlns:w="word"><w:body>
 <w:p><w:pPr><w:pStyle w:val="Custom"/><w:jc w:val="center"/><w:tabs><w:tab/></w:tabs></w:pPr><w:r><w:t>Title</w:t></w:r></w:p>
 <w:p><w:pPr><w:numPr><w:numId w:val="4"/></w:numPr></w:pPr><w:r><w:rPr><w:u/><w:strike/><w:color w:val="1234ab"/><w:highlight w:val="yellow"/><w:rFonts w:ascii="JetBrains Mono"/></w:rPr><w:t>&lt;script&gt;</w:t></w:r></w:p>
 <w:p><w:pPr><w:numPr><w:ilvl w:val="1"/><w:numId w:val="4"/></w:numPr></w:pPr><w:hyperlink r:id="link"><w:r><w:t>details</w:t></w:r></w:hyperlink></w:p>
 <w:p><w:pPr><w:pBdr><w:left w:val="single"/></w:pBdr></w:pPr><w:r><w:rPr><w:vertAlign w:val="superscript"/></w:rPr><w:t>2</w:t></w:r><w:r><w:rPr><w:vertAlign w:val="subscript"/></w:rPr><w:t>1</w:t></w:r></w:p>
 <w:tbl><w:tr><w:trPr><w:tblHeader/></w:trPr><w:tc><w:p><w:r><w:t>Header</w:t></w:r></w:p></w:tc></w:tr>
 <w:tr><w:tc><w:tcPr><w:gridSpan w:val="2"/><w:vMerge w:val="restart"/><w:shd w:fill="EEDDCC"/></w:tcPr><w:p/><w:p/></w:tc><w:tc><w:p><w:r><w:t>C2</w:t></w:r></w:p></w:tc></w:tr>
 <w:tr><w:tc><w:tcPr><w:gridSpan w:val="2"/><w:vMerge/></w:tcPr><w:p/></w:tc></w:tr></w:tbl>
 <w:p><w:r><w:drawing><wp:docPr descr="Alt &amp; more"/><a:blip r:embed="pic"/><a:t>metadata</a:t></w:drawing><w:drawing><a:blip r:embed="bad"/></w:drawing><w:drawing><a:blip r:embed="ext"/></w:drawing><w:drawing><c:chart/></w:drawing></w:r></w:p>
 </w:body></w:document>`,
	}
	doc, err := formats.ParseDOCX(pack(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if doc.Paragraphs[0].Text != "Title" || doc.Paragraphs[0].Level != 2 || doc.Paragraphs[7].Column != 3 || len(doc.Issues) != 2 || doc.Issues[0].Count != 2 {
		t.Fatal(doc.Paragraphs, doc.Issues)
	}
	doc.HTML = "<script>unsafe()</script>"
	doc.Blocks[0].Paragraph.Runs[0].Color = `fff";onload="bad`
	lightBody, err := preview.RenderDOCXHTML(doc, "title", false)
	if err != nil {
		t.Fatal(err)
	}
	require(t, lightBody, "<strong><em>Title", "<u><s><code>&lt;script&gt;", "<sup>2</sup>", "<sub>1</sub>", "#1234AB", "#FFFF00", "<blockquote>", "<ol>", "<ul>", "</ul></li></ol>", "<thead>", "<th>", `colspan="2" rowspan="2"`, "#EEDDCC", "https://example.org/?a=1&amp;b=2", "Alt &amp; more", "data:image/png;base64,", "[chart omitted]", "--paper:#FFFFFF")
	body, err := preview.RenderDOCXHTML(doc, "title", true)
	if err != nil {
		t.Fatal(err)
	}
	require(t, body, "<strong><em>Title", "<u><s><code>&lt;script&gt;", "<sup>2</sup>", "<sub>1</sub>", "<blockquote>", "<ol>", "<ul>", "</ul></li></ol>", "<thead>", "<th>", `colspan="2" rowspan="2"`, "https://example.org/?a=1&amp;b=2", "Alt &amp; more", "data:image/png;base64,", "[chart omitted]", "--paper:#15161B", "color:#F2F3F7;")
	for _, bad := range []string{"metadata", "<script>", " href=", "onload=", base64.StdEncoding.EncodeToString([]byte(files["word/media/img.png"]))} {
		if strings.Contains(body, bad) {
			t.Fatalf("unsafe content %q", bad)
		}
	}
	if strings.Count(body, "data:image/png;") != 1 {
		t.Fatal("traversal or external image accepted")
	}
}

func TestComplexDeck(t *testing.T) {
	files := map[string]string{"ppt/media/photo.png": picture(t), "ppt/notesSlides/n.xml": `<notes><sp><txBody><p><r><t>Presenter only</t></r></p></txBody></sp></notes>`}
	var ids, rels strings.Builder
	for i := 1; i <= 6; i++ {
		fmt.Fprintf(&ids, `<sldId id="%d"/>`, i)
		fmt.Fprintf(&rels, `<Relationship Id="%d" Target="slides/%d.xml"/>`, i, i)
		files[fmt.Sprintf("ppt/slides/%d.xml", i)] = `<sld><cSld><bg><bgPr><solidFill><srgbClr val="123456"/></solidFill></bgPr></bg><spTree>
 <grpSp><grpSpPr><xfrm><off x="400" y="90"/><ext cx="800" cy="450"/><chOff x="10" y="10"/><chExt cx="80" cy="45"/></xfrm></grpSpPr>
 <sp><spPr><xfrm><off x="30" y="10"/><ext cx="40" cy="10"/></xfrm></spPr><txBody><p><pPr lvl="2"><buChar char="•"/></pPr><r><rPr b="1" i="1" sz="1600"><solidFill><srgbClr val="FAFABC"/></solidFill></rPr><t>Point</t></r></p></txBody></sp></grpSp>
 <pic><blipFill><blip r:embed="img"/></blipFill><spPr><xfrm><off x="0" y="0"/><ext cx="300" cy="200"/></xfrm></spPr></pic>
 <graphicFrame><xfrm><off x="0" y="400"/><ext cx="500" cy="250"/></xfrm><graphic><graphicData><tbl><tr><tc gridSpan="2" rowSpan="2"><txBody><p><r><t>Data</t></r></p></txBody></tc><tc hMerge="1"/></tr><tr><tc vMerge="1"/></tr></tbl></graphicData></graphic></graphicFrame>
 </spTree></cSld></sld>`
		files[fmt.Sprintf("ppt/slides/_rels/%d.xml.rels", i)] = `<Relationships><Relationship Id="img" Target="../media/photo.png"/><Relationship Id="notes" Target="../notesSlides/n.xml"/></Relationships>`
	}
	files["ppt/presentation.xml"] = `<presentation><sldSz cx="1600" cy="900"/><sldIdLst>` + ids.String() + "</sldIdLst></presentation>"
	files["ppt/_rels/presentation.xml.rels"] = "<Relationships>" + rels.String() + "</Relationships>"
	deck, err := formats.ParsePPTX(pack(t, files))
	if err != nil || len(deck.Slides) != 6 {
		t.Fatal(err)
	}
	for _, slide := range deck.Slides {
		if slide.Notes != "Presenter only" || len(slide.Shapes) != 3 || slide.Shapes[0].X != .375 || slide.Shapes[0].W != .25 || slide.Shapes[0].Blocks[0].Paragraph.ListLevel != 2 || len(slide.Issues) != 0 {
			t.Fatal(slide)
		}
		body, err := preview.RenderSlideHTML(slide, false)
		if err != nil {
			t.Fatal(err)
		}
		require(t, body, "aspect-ratio:1600/900", "left:37.50000%", "#123456", "#FAFABC", "<strong><em>Point", "data:image/png;base64,", `colspan="2" rowspan="2"`, "Data")
		if strings.Contains(body, "Presenter only") {
			t.Fatal("speaker notes leaked onto stage")
		}
	}
}

func TestComplexWorkbook(t *testing.T) {
	files := map[string]string{
		"xl/workbook.xml":            `<workbook><workbookPr date1904="0"/><sheets><sheet name="Private" state="veryHidden" id="a"/><sheet name="Chart" id="c"/><sheet name="Sales" id="b"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="a" Target="worksheets/hidden.xml"/><Relationship Id="b" Target="worksheets/report.xml"/><Relationship Id="c" Target="chartsheets/chart.xml"/></Relationships>`,
		"xl/styles.xml":              `<styleSheet><numFmts><numFmt numFmtId="166" formatCode="&quot;¥&quot;#,##0.00"/><numFmt numFmtId="167" formatCode="000000"/></numFmts><fonts><font/><font><b/></font></fonts><fills><fill/><fill><patternFill><fgColor rgb="FFABCDEF"/></patternFill></fill></fills><cellXfs><xf/><xf numFmtId="10" fontId="1" fillId="1"><alignment horizontal="right"/></xf><xf numFmtId="7"/><xf numFmtId="43"/><xf numFmtId="14"/><xf numFmtId="166"/><xf numFmtId="167"/></cellXfs></styleSheet>`,
		"xl/worksheets/hidden.xml":   `<worksheet><sheetData/></worksheet>`,
		"xl/worksheets/report.xml": `<worksheet><cols><col min="2" max="2" width="58"/></cols><sheetData>
 <row r="2"><c r="B2"><f>SUM(A1:A3)</f></c><c r="A2" s="1"><f>1/8</f><v>0.125</v></c></row>
 <row r="1"><c r="A1" s="1"><v>0.125</v></c><c s="2"><v>1234567.8</v></c><c s="3"><v>-8500</v></c><c s="4"><v>59</v></c><c s="4"><v>60</v></c><c s="4"><v>61</v></c><c s="5"><v>1234</v></c><c s="6"><v>42</v></c></row></sheetData><mergeCells><mergeCell ref="B2:C3"/></mergeCells></worksheet>`,
	}
	book, err := formats.ParseXLSX(pack(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Issues) != 1 || book.ActiveSheet != 1 || book.Styles[1].FillHex != "ABCDEF" || !book.Styles[1].Bold || book.Styles[1].Align != "right" {
		t.Fatal(book)
	}
	sheet := book.Sheets[1]
	if got := strings.Join(sheet.Rows[0], "|"); got != "12.50%|$1,234,567.80|(8,500.00)|1900-02-28|1900-02-29|1900-03-01|¥1,234.00|000042" {
		t.Fatal(got)
	}
	if sheet.ColWidths[1] != 240 || sheet.Merges[0].EndRow != 3 || !sheet.Cells[1][0].HasCached || sheet.Cells[1][0].Kind != formats.KindFormula || sheet.Cells[1][1].Kind != formats.KindFormulaMissing || sheet.Rows[1][1] != "=SUM(A1:A3)" {
		t.Fatal(sheet)
	}
	files["xl/workbook.xml"] = strings.Replace(files["xl/workbook.xml"], `date1904="0"`, `date1904="1"`, 1)
	book, err = formats.ParseXLSX(pack(t, files))
	if err != nil || book.Sheets[1].Rows[0][3] != "1904-02-29" {
		t.Fatal(book, err)
	}
}

func TestCSVSeparatorsAndAnchors(t *testing.T) {
	for _, sep := range []string{";", "\t", "|", ","} {
		data := "A" + sep + "B\n1" + sep + "\"2,3\""
		if sep == ";" {
			data = "sep=;\r\n" + data
		}
		sheet, err := formats.ParseCSV([]byte(data))
		if err != nil || sheet.Cells[1][1].Display != "2,3" || sheet.Rows[1][1] != "2,3" {
			t.Fatal(sheet, err)
		}
	}
	svc, err := artifact.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	for _, tc := range []struct{ body, want string }{{"A;42\nB;5", artifact.Attached}, {"C;9\nA;42\nB;3", artifact.Outdated}, {"A;42\nA;42", artifact.Outdated}} {
		a, err := svc.Create(artifact.CreateInput{Title: "values.csv", Kind: "csv", Content: []byte("Name;Amount\nA;42\nB;3")})
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.AddComment(artifact.CommentInput{ArtifactID: a.ID, Body: "check", Anchor: artifact.Anchor{Type: "spreadsheet", Quote: "42", Data: map[string]any{"sheet": "Sheet1", "cellRange": "B2"}}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.Update(artifact.UpdateInput{ArtifactID: a.ID, ExpectedRevisionID: a.HeadRevisionID, Content: []byte("Name;Amount\n" + tc.body)})
		if err != nil {
			t.Fatal(err)
		}
		list, err := svc.ListComments(a.ID, "", "", true)
		if err != nil || list[0].Thread.Anchor.State != tc.want || list[0].Thread.Anchor.Data["start"] != nil {
			t.Fatal(list, err)
		}
	}
	long := strings.Repeat("测", 500)
	c := artifact.Comment{ID: "1", Body: "check", Thread: artifact.Thread{Anchor: artifact.Anchor{Type: "spreadsheet", Data: map[string]any{"sheet": long, "cellRange": "B2"}}, Place: artifact.Place{Sheet: long}}}
	prompt := artifact.FormatReviewPrompt(artifact.Review{CommentIDs: []string{"1"}}, []artifact.Comment{c}, artifact.Artifact{})
	var parsed struct {
		Location string `xml:"comment>location"`
	}
	if err := xml.Unmarshal([]byte(prompt), &parsed); err != nil || !json.Valid([]byte(parsed.Location)) || strings.Contains(parsed.Location, long) {
		t.Fatal(prompt, err)
	}
}
