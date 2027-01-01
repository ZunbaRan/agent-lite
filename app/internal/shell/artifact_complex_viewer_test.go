package shell

import (
	"fmt"
	"strings"
	"testing"

	"agentlite/internal/artifact"
	"agentlite/internal/artifact/preview"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/ui"
)

func viewerPDF() []byte {
	var b strings.Builder
	b.WriteString("%PDF-1.7\n")
	var offsets []int
	for i, obj := range []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Count 2 /Kids [3 0 R 4 0 R] >>",
		"<< /Type /Page /Parent 2 0 R /Resources <<>> /MediaBox [0 0 200 300] >>",
		"<< /Type /Page /Parent 2 0 R /Resources <<>> /MediaBox [0 0 200 300] >>",
	} {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	offset := b.Len()
	b.WriteString("xref\n0 5\n0000000000 65535 f \n")
	for _, start := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", start)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 5 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", offset)
	return []byte(b.String())
}

func TestArtifactComplexViewer(t *testing.T) {
	defer theme.SetSkin(theme.Skin())
	slide := `<sld><cSld><spTree><sp><txBody><p><pPr lvl="1"/><r><t>Slide body</t></r></p></txBody></sp></spTree></cSld></sld>`
	deck := viewerArchive(t, map[string]string{
		"ppt/presentation.xml":            `<presentation><sldSz cx="1024" cy="768"/><sldIdLst><sldId id="a"/><sldId id="b"/></sldIdLst></presentation>`,
		"ppt/_rels/presentation.xml.rels": `<Relationships><Relationship Id="a" Target="slides/1.xml"/><Relationship Id="b" Target="slides/2.xml"/></Relationships>`,
		"ppt/slides/1.xml":                slide, "ppt/slides/2.xml": slide,
		"ppt/slides/_rels/2.xml.rels": `<Relationships><Relationship Id="n" Target="../notesSlides/n.xml"/></Relationships>`,
		"ppt/notesSlides/n.xml":       `<notes><sp><txBody><p><r><t>Presenter</t></r></p></txBody></sp></notes>`,
	})
	files := map[string][]byte{
		"docx": viewerArchive(t, map[string]string{"word/document.xml": `<document><body><p><pPr><pStyle val="Heading1"/></pPr><r><t>Overview</t></r></p><tbl><tr><tc><p><r><t>Table content</t></r></p></tc></tr></tbl><p><r><drawing><chart/></drawing></r></p></body></document>`}),
		"xlsx": viewerArchive(t, map[string]string{
			"xl/workbook.xml":            `<workbook><sheets><sheet name="Hidden" state="veryHidden" id="h"/><sheet name="Budget" id="b"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="h" Target="worksheets/h.xml"/><Relationship Id="b" Target="worksheets/b.xml"/></Relationships>`,
			"xl/worksheets/h.xml":        `<worksheet><sheetData/></worksheet>`,
			"xl/worksheets/b.xml":        `<worksheet><sheetData><row r="4"><c r="B4"><f>SUM(B2:B3)</f><v>42</v></c></row></sheetData><mergeCells><mergeCell ref="B4:C4"/></mergeCells></worksheet>`,
		}),
		"csv": []byte("A;B\nrow;original-value"), "pptx": deck, "pdf": viewerPDF(), "md": []byte("# Overview\n\n**Markdown**\n"),
	}
	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		for _, width := range []int{320, 360, 640} {
			for _, ext := range []string{"docx", "pptx", "xlsx", "csv", "pdf", "md"} {
				name := fmt.Sprintf("%s-%d-%s", skin, width, ext)
				t.Run(name, func(t *testing.T) {
					s := viewerEnv(t).s
					if skin == theme.SkinDark {
						s.settings.update(func(x *Settings) { x.Language = LangEN })
					}
					theme.SetSkin(skin)
					d := viewerOpen(t, s, "Quarterly technical review · 项目与财务分析."+ext, files[ext])
					v := ui.NewTester(func() {
						ui.Current().SetTheme(theme.Pieces())
						ui.Dynamic(func() { _ = s.revSig().Get(); _ = s.rightRevSig().Get(); s.consoleWbPreviewSurface() })
					}, float32(width), 640)
					settle(v)
					viewerSnapshot(t, v, name)
					for _, target := range []string{"Preview", "Comments", "v1", s.tr("弹出", "Pop out")} {
						r, ok := v.Find(target)
						if !ok || r.X < 0 || r.X+r.W > float32(width)+1 || r.Y+r.H > 80 {
							t.Fatalf("clipped %s: %+v %v", target, r, v.Texts())
						}
					}
					switch ext {
					case "docx":
						viewerClick(t, v, "Outline")
						if !v.HasText("T1 · A1") || !v.HasText("chart") {
							t.Fatal(v.Texts())
						}
						viewerClick(t, v, "Overview")
						viewerClick(t, v, "Para #2")
						if d.pending.Anchor.Data["column"] != 1 {
							t.Fatal(d.pending)
						}
					case "xlsx", "csv":
						coord := "Budget!B4"
						want := "42"
						if ext == "csv" {
							coord, want = "Sheet1!B2", "original-value"
						}
						viewerClick(t, v, coord)
						if d.host.mode != "preview" || d.pending.RevisionID != "" {
							t.Fatal("selection started comment")
						}
						if ext == "xlsx" && !v.HasText("=SUM(B2:B3)") {
							t.Fatal(v.Texts())
						}
						viewerClick(t, v, s.tr("复制", "Copy"))
						if s.testClipboard != want {
							t.Fatal(s.testClipboard)
						}
						viewerSnapshot(t, v, name+"-selected")
						if ext == "csv" {
							viewerClick(t, v, "Edit")
							d.live.buffer.Set("X|Y\n1|edited")
							viewerClick(t, v, "Preview")
							if !v.HasText("edited") || v.HasText("original-value") {
								t.Fatal(v.Texts())
							}
						} else {
							viewerClick(t, v, s.tr("批注", "Comment"))
							if artifactAnchorLabel(d.pending.Anchor) != coord || d.pending.Place.Sheet != "Budget" {
								t.Fatal(d.pending)
							}
						}
					case "pptx":
						v.Key(0, ui.KeyRight)
						settle(v)
						if d.host.slide != 1 || !v.HasText("Slide body") {
							t.Fatal(v.Texts())
						}
						viewerClick(t, v, "Outline")
						viewerClick(t, v, s.tr("演讲者备注", "Speaker notes"))
						if !v.HasText("Presenter") {
							t.Fatal(v.Texts())
						}
						v.Key(0, ui.KeyLeft)
						settle(v)
						if d.host.slide != 0 {
							t.Fatal("left")
						}
					case "pdf":
						viewerClick(t, v, "+")
						viewerClick(t, v, "110%")
						if d.host.zoom != 1 {
							t.Fatal("reset")
						}
						viewerClick(t, v, "−")
						d.host.page.Set("2")
						settle(v)
						viewerClick(t, v, fmt.Sprintf(s.tr("第 %d 页批注", "Comment Page %d"), 2))
						if d.pending.Place.Page != 2 || artifactAnchorLabel(d.pending.Anchor) != "Page 2" {
							t.Fatal(d.pending)
						}
						s.artifacts().mount(d, HostFloatingCard)
						s.artifacts().mount(d, HostBoard)
						if d.host.zoom != .9 {
							t.Fatal("lost zoom")
						}
					case "md":
						if !v.HasText("Markdown") {
							t.Fatal(v.Texts())
						}
						viewerClick(t, v, "Outline")
						if !v.HasText("Overview") {
							t.Fatal(v.Texts())
						}
					}
					viewerSnapshot(t, v, name+"-after")
				})
			}
		}
	}
}

func TestArtifactComplexSafety(t *testing.T) {
	if checkArtifactPDF([]byte("%PDF-1.7\n%%EOF")) == nil || checkArtifactPDF([]byte("garbage")) == nil {
		t.Fatal("accepted malformed PDF")
	}
	if err := checkArtifactPDF([]byte("%PDF-1.5\ntrailer << /Encrypt 5 0 R >>\n%%EOF")); err == nil || !strings.Contains(err.Error(), "Encrypted") {
		t.Fatal(err)
	}
	s := viewerEnv(t).s
	data := make([]byte, preview.MaxResourceBytes+1)
	for _, kind := range []string{"html", "svg"} {
		d := &artifactDocState{kind: kind, live: &artifactSnapshot{raw: data}, meta: artifact.Artifact{Title: "unsafe." + kind}}
		h := &artifactHost{doc: d}
		v := ui.NewTester(func() { ui.Current().SetTheme(theme.Pieces()); s.artifactPreview(h) }, 320, 300)
		settle(v)
		if v.HasText(s.tr("用系统默认应用打开", "Open with default app")) || !v.HasText(s.tr("查看源码", "View source")) || !v.HasText(s.tr("在 "+s.fileManagerName()+" 中显示", "Reveal file")) {
			t.Fatal(v.Texts())
		}
	}
}
