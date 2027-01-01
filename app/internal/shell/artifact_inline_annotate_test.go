package shell

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"
	"testing"

	"agentlite/internal/agent"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/ui"
)

func inlineViewer(s *Shell, h *artifactHost) *ui.Tester {
	v := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		ui.Dynamic(func() { _ = s.revSig().Get(); _ = s.rightRevSig().Get(); s.renderArtifactViewer(h) })
		s.renderSelectionCommentOverlay()
	}, 820, 640)
	settle(v)
	return v
}

func enterArtifactComment(t *testing.T, s *Shell, v *ui.Tester, body string) ComposerComment {
	t.Helper()
	before := len(s.composerComments())
	settle(v)
	if !v.Focused(s.tr("批注内容", "Comment")) {
		t.Fatalf("no focused comment field: %q", v.Texts())
	}
	v.Type(body)
	v.Key(0, ui.KeyEnter)
	settle(v)
	items := s.composerComments()
	if len(items) != before+1 || items[before].Comment != body || s.commentStore().active.Peek() != nil {
		t.Fatalf("Enter did not commit exactly once: %d → %d", before, len(items))
	}
	return items[before]
}

func TestArtifactInlineMarkdown(t *testing.T) {
	s := viewerEnv(t).s
	const quote = "Hello 中文 world"
	d := viewerOpen(t, s, "notes.md", []byte("**"+quote+"**"))
	v := inlineViewer(s, d.host)
	r, ok := v.Find(quote)
	if !ok {
		t.Fatal(v.Texts())
	}
	v.Drag(ui.Point{X: r.X + 1, Y: r.Center().Y}, ui.Point{X: r.X + r.W - 1, Y: r.Center().Y})
	a := s.commentStore().active.Peek()
	if a == nil || a.SourceKind != "markdown" || a.SelectedText != quote || a.Anchor.Quote != quote || a.RevisionID != d.live.rev.ID || a.Rect != r || a.ImmediateInput {
		t.Fatalf("selection %+v, paragraph %+v", a, r)
	}
	viewerClick(t, v, s.tr("添加批注", "Add Comment"))
	if c := enterArtifactComment(t, s, v, "check this"); c.SelectedText != quote {
		t.Fatal(c)
	}
	viewerSnapshot(t, v, "inline-markdown")
}

func TestArtifactInlineImage(t *testing.T) {
	s, _, raw := mediaEnv(t)
	hash, err := s.artifactSvc.Blobs.Put(raw)
	if err != nil {
		t.Fatal(err)
	}
	s.ShowConsole("test")
	v := ui.NewTester(s.ConsoleView, 1180, 780)
	s.openLightbox([]agent.MessagePart{{Kind: "image", Name: "source.png", MIME: "image/png", AssetID: hash}}, 0)
	l := s.lightbox.Peek()
	mediaWait(t, s, func() bool { return l.bitmap.Peek() != nil })
	settle(v)
	viewerClick(t, v, s.tr("标注与编辑", "Annotate & Edit"))
	r := l.canvas.Bounds()
	from, to := ui.Point{X: r.X + r.W*.35, Y: r.Y + r.H*.35}, ui.Point{X: r.X + r.W*.65, Y: r.Y + r.H*.65}
	for i, tool := range []string{"rect", "brush", "ellipse", "arrow"} {
		if i > 0 {
			viewerClick(t, v, []string{"", s.tr("画笔", "Brush"), s.tr("椭圆", "Ellipse"), s.tr("箭头", "Arrow")}[i])
		}
		v.Drag(from, to)
		a := s.commentStore().active.Peek()
		if a == nil || !a.ImmediateInput || a.Rect.X != to.X || a.Rect.Y != to.Y || len(l.draft().marks) != i+1 || l.draft().marks[i].Kind != tool || l.draft().marks[i].Number != i+1 {
			t.Fatalf("missing %s on drop", tool)
		}
		c := enterArtifactComment(t, s, v, "lighten")
		if c.CropImage == nil || c.CropImage.MimeType != "image/png" || l.draft().marks[i].Comment != c.Comment {
			t.Fatal("missing annotated attachment or note")
		}
		data, err := base64.StdEncoding.DecodeString(c.CropImage.Data)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil || img.Bounds().Dx() != 240 || bytes.Equal(data, raw) {
			t.Fatalf("bad annotated image: %v", err)
		}
		// Compare pixels, as the unmarked original can have different PNG compression.
		mark := l.draft().marks[i]
		x, y := int(mark.Points[0].X*240), int(mark.Points[0].Y*160)
		if img.At(x-7, y) == img.At(0, 0) {
			t.Fatal("PNG does not contain the numbered pin")
		}
	}
	v.Drag(from, to)
	v.Key(0, ui.KeyEscape)
	settle(v)
	if len(l.draft().marks) != 4 || len(s.composerComments()) != 4 || s.lightbox.Peek() != l {
		t.Fatal("Escape must cancel only the last stroke")
	}
	var images []agent.ImageAttachment
	prompt := s.consumeComposerComments(&images)
	if len(images) != 4 || !strings.Contains(prompt, "lighten") || !strings.Contains(prompt, `image="4"`) {
		t.Fatal("annotated images missing from next prompt")
	}
}

func TestArtifactInlineWebDrawing(t *testing.T) {
	files := map[string][]byte{
		"pdf":  viewerPDF(),
		"docx": viewerArchive(t, map[string]string{"word/document.xml": "<document><body><p><r><t>Body</t></r></p></body></document>"}),
		"pptx": viewerArchive(t, map[string]string{
			"ppt/presentation.xml":            `<presentation><sldIdLst><sldId id="b"/></sldIdLst></presentation>`,
			"ppt/_rels/presentation.xml.rels": `<Relationships><Relationship Id="b" Target="slides/slide1.xml"/></Relationships>`,
			"ppt/slides/slide1.xml":           `<sld><sp><txBody><p><r><t>Deck</t></r></p></txBody></sp></sld>`,
		}),
	}
	for kind, raw := range files {
		t.Run(kind, func(t *testing.T) {
			s := viewerEnv(t).s
			d := viewerOpen(t, s, "sample."+kind, raw)
			h := d.host
			v := inlineViewer(s, h)
			viewerClick(t, v, s.tr("划区批注", "Mark area"))
			m := h.annotationState()
			b := m.overlay.Bounds()
			if b.W < 100 || b.H < 100 {
				t.Fatalf("no overlay: %+v", b)
			}
			start, end := b.Center(), ui.Point{X: b.Center().X + 40, Y: b.Center().Y + 50}
			rev := s.revSig().Peek()
			v.Drag(start, ui.Point{X: start.X + 5, Y: start.Y + 2})
			if len(m.pageMarks) != 0 || s.commentStore().active.Peek() != nil {
				t.Fatal("tiny gesture became a mark")
			}
			v.Drag(start, end)
			a := s.commentStore().active.Peek()
			if a == nil || !a.ImmediateInput || a.SourceKind != kind || !strings.Contains(a.Location, "#1") || len(m.pageMarks) != 1 || m.pageMarks[0].Number != 1 || a.Rect.X != end.X || a.Rect.Y != end.Y || rev != s.revSig().Peek() {
				t.Fatalf("bad drop %+v", a)
			}
			v.Key(0, ui.KeyEscape)
			settle(v)
			if len(m.pageMarks) != 0 || s.hasComposerComments() {
				t.Fatal("cancel retained draft")
			}
			viewerClick(t, v, s.tr("划线", "Pen"))
			v.Drag(start, end)
			c := enterArtifactComment(t, s, v, "revise")
			if len(m.pageMarks) != 1 || m.pageMarks[0].Comment != c.Comment || m.pageMarks[0].Kind != "brush" || m.pageMarks[0].Number != 1 || h.mode != "preview" {
				t.Fatal("lost pen mark")
			}
			if kind == "pdf" {
				h.page.Set("2")
				settle(v)
				v.Drag(start, end)
				if sel := s.commentStore().active.Peek(); sel == nil || sel.Anchor.Data["page"] != 2 || len(m.pageMarks) != 2 || m.pageMarks[1].Number != 2 {
					t.Fatal("second page lost its own pin")
				}
				v.Key(0, ui.KeyEscape)
				settle(v)
				viewerClick(t, v, s.tr("清空", "Clear"))
				if len(m.pageMarks) != 1 || m.pageMarks[0].page != 1 {
					t.Fatal("clear removed another page's mark")
				}
				h.page.Set("1")
				settle(v)
			}
			viewerClick(t, v, s.tr("清空", "Clear"))
			if len(m.pageMarks) != 0 || len(s.composerComments()) != 1 {
				t.Fatal("clear should only affect this canvas")
			}
			viewerSnapshot(t, v, "inline-"+kind)
			if kind != "pdf" {
				viewerClick(t, v, "Outline")
				target := "Para #1"
				if kind == "pptx" {
					target = "Slide 1"
				}
				viewerClick(t, v, target)
				a := s.commentStore().active.Peek()
				if a == nil || !a.ImmediateInput || a.SourceKind != kind || h.mode != "outline" {
					t.Fatalf("outline selection: %+v", a)
				}
				enterArtifactComment(t, s, v, "outline note")
			}
		})
	}
}

func TestArtifactInlineCellAndEditor(t *testing.T) {
	s := viewerEnv(t).s
	d := viewerOpen(t, s, "table.csv", []byte("Name,Value\nItem,42"))
	v := inlineViewer(s, d.host)
	viewerClick(t, v, "Sheet1!B2")
	viewerClick(t, v, s.tr("批注", "Comment"))
	a := s.commentStore().active.Peek()
	if a == nil || !a.ImmediateInput || a.Location != "Sheet1!B2" || a.SelectedText != "42" || d.host.mode != "preview" {
		t.Fatalf("cell %+v", a)
	}
	enterArtifactComment(t, s, v, "verify")
	viewerClick(t, v, "Edit")
	d.host.editor.Select(5, 15)
	viewerClick(t, v, "Add Comment")
	a = s.commentStore().active.Peek()
	if a == nil || !a.ImmediateInput || a.Location != "Lines 1-2" || a.SelectedText != "Value\nItem" || d.host.mode != "edit" {
		t.Fatalf("editor %+v", a)
	}
	enterArtifactComment(t, s, v, "rewrite")
	viewerSnapshot(t, v, "inline-editor")
}

func TestArtifactInlineWorkbenchAndFloatingCard(t *testing.T) {
	s := viewerEnv(t).s
	s.StartWorkbenchSession("Review")
	d := viewerOpen(t, s, "workbench.go", []byte("one\ntwo\n"))
	v := inlineViewer(s, d.host)
	if v.HasText(d.meta.Title) || v.HasText("v1") {
		t.Fatal("docked viewer duplicated the Workbench header")
	}
	if r, ok := v.Find("Code"); !ok || r.Y+r.H > 36 {
		t.Fatalf("mode strip %+v", r)
	}
	viewerClick(t, v, "Comments")
	if !v.HasText("关闭评审") || d.host.mode != "code" {
		t.Fatal("drawer replaced editor")
	}
	viewerClick(t, v, "Comments")
	if v.HasText("关闭评审") {
		t.Fatal("drawer did not close", v.Texts())
	}
	s.artifacts().mount(d, HostFloatingCard)
	card := ui.NewTester(func() { ui.Current().SetTheme(theme.Pieces()); s.renderArtifactViewer(d.host) }, 540, 440)
	settle(card)
	if !card.HasText(d.meta.Title) || !card.HasText("v1") {
		t.Fatal("floating card lost its header")
	}
	d.host.editor.Select(4, 7)
	card.Key(ui.Cmd|ui.Alt, ui.KeyM)
	c := enterArtifactComment(t, s, card, "clarify")
	if c.SelectedText != "two" || c.Location != "Lines 2-2" {
		t.Fatal(c)
	}
}

func TestArtifactInlineWorksheetFormula(t *testing.T) {
	s := viewerEnv(t).s
	d := viewerOpen(t, s, "formula.xlsx", viewerArchive(t, map[string]string{
		"xl/workbook.xml":            `<workbook><sheets><sheet name="Budget" id="a"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="a" Target="worksheets/1.xml"/></Relationships>`,
		"xl/worksheets/1.xml":        `<worksheet><sheetData><row r="4"><c r="B4"><f>SUM(B2:B3)</f><v>42</v></c></row></sheetData></worksheet>`,
	}))
	v := inlineViewer(s, d.host)
	viewerClick(t, v, "Budget!B4")
	viewerClick(t, v, s.tr("批注", "Comment"))
	c := enterArtifactComment(t, s, v, "check range")
	if c.SourceKind != "sheet" || c.Location != "Budget!B4" || c.SelectedText != "42\n=SUM(B2:B3)" || d.host.mode != "preview" || d.pending.RevisionID != "" {
		t.Fatal(c)
	}
}

func TestArtifactInlineCellFloatingActions(t *testing.T) {
	s := viewerEnv(t).s
	d := viewerOpen(t, s, "sales.csv", []byte("Product,Revenue\nAgent Lite Pro Desktop,$124800\n"))
	v := inlineViewer(s, d.host)

	// Clicking a cell immediately shows the floating Add Comment / Quote bar.
	viewerClick(t, v, "Sheet1!A2")
	a := s.commentStore().active.Peek()
	if a == nil || a.ImmediateInput || a.SourceKind != "sheet" || a.Location != "Sheet1!A2" || a.SelectedText != "Agent Lite Pro Desktop" {
		t.Fatalf("expected floating cell actions, got %+v", a)
	}
	if !v.HasText(s.tr("添加批注", "Add Comment")) || !v.HasText(s.tr("引用", "Quote")) {
		t.Fatalf("missing floating action bar buttons: %q", v.Texts())
	}

	// Clicking Add Comment on the floating bar opens the inline comment input.
	viewerClick(t, v, s.tr("添加批注", "Add Comment"))
	c := enterArtifactComment(t, s, v, "confirm Q2 target")
	if c.SourceKind != "sheet" || c.Location != "Sheet1!A2" || c.SelectedText != "Agent Lite Pro Desktop" {
		t.Fatalf("unexpected cell comment: %+v", c)
	}

	// Clicking another cell and choosing Quote attaches coordinate + cell value to the inline quote token.
	viewerClick(t, v, "Sheet1!B2")
	viewerClick(t, v, s.tr("引用", "Quote"))
	quote := s.ensureDraftEntry(s.DraftSessionID()).ReplyQuoteText
	if !strings.Contains(quote, "Sheet1!B2") || !strings.Contains(quote, "$124800") {
		t.Fatalf("expected quoted cell coordinate and value in inline draft quote, got %q", quote)
	}
}

func TestWebViewAnnotationZoomScrollLockAndCropImage(t *testing.T) {
	// 1. Verify mathematical zoom/scroll coordinate invariance (< 0.01 px drift across 75%, 100%, 150% and scroll).
	bounds := ui.Rect{X: 10, Y: 40, W: 800, H: 600}
	vp100 := webViewportState{ScrollX: 0, ScrollY: 0, Zoom: 1.0}
	mark := newWebPageMark(1, "rect", 200, 160, bounds, vp100)
	mark.extend(360, 280, bounds, vp100)
	mark.Number = 1

	for _, tc := range []struct {
		name            string
		vp              webViewportState
		wantX0, wantY0  float64
		wantX1, wantY1  float64
		expectProjected bool
	}{
		{"zoom-100", webViewportState{Zoom: 1.0}, 200, 160, 360, 280, true},
		{"zoom-150", webViewportState{Zoom: 1.5}, 300, 240, 540, 420, true},
		{"zoom-75", webViewportState{Zoom: 0.75}, 150, 120, 270, 210, true},
		{"zoom-150-scrolled", webViewportState{ScrollX: 40, ScrollY: 100, Zoom: 1.5}, 240, 90, 480, 270, true},
		{"scrolled-offscreen", webViewportState{ScrollY: 900, Zoom: 1.0}, 0, 0, 0, 0, false},
	} {
		proj, ok := mark.projectToViewport(bounds.W, bounds.H, tc.vp)
		if ok != tc.expectProjected {
			t.Fatalf("%s: expected projected=%v, got %v", tc.name, tc.expectProjected, ok)
		}
		if !ok {
			continue
		}
		gotX0, gotY0 := proj.Points[0].X*float64(bounds.W), proj.Points[0].Y*float64(bounds.H)
		gotX1, gotY1 := proj.Points[1].X*float64(bounds.W), proj.Points[1].Y*float64(bounds.H)
		if math.Abs(gotX0-tc.wantX0) > 0.01 || math.Abs(gotY0-tc.wantY0) > 0.01 ||
			math.Abs(gotX1-tc.wantX1) > 0.01 || math.Abs(gotY1-tc.wantY1) > 0.01 {
			t.Fatalf("%s: drift detected: got (%.2f,%.2f)-(%.2f,%.2f), want (%.2f,%.2f)-(%.2f,%.2f)",
				tc.name, gotX0, gotY0, gotX1, gotY1, tc.wantX0, tc.wantY0, tc.wantX1, tc.wantY1)
		}
	}

	// 2. End-to-end test: pinWebMark attaches annotated CropImage PNG and keeps mark passively rendered when markMode toggles off.
	s := viewerEnv(t).s
	d := viewerOpen(t, s, "diagram.mmd", []byte("flowchart TD\nA[Start] --> B[End]\n"))
	h := d.host
	v := inlineViewer(s, h)

	// Provide a synthetic 800x600 viewport PNG capture on h.web.testCapture.
	_ = h.annotationState()
	h.web.testCapture = func() ([]byte, error) {
		img := image.NewRGBA(image.Rect(0, 0, 800, 600))
		for y := 0; y < 600; y++ {
			for x := 0; x < 800; x++ {
				img.SetRGBA(x, y, color.RGBA{R: 28, G: 30, B: 36, A: 255})
			}
		}
		var buf bytes.Buffer
		_ = png.Encode(&buf, img)
		return buf.Bytes(), nil
	}

	viewerClick(t, v, s.tr("划区批注", "Mark area"))
	m := h.annotationState()
	b := m.overlay.Bounds()
	// Note: v.Drag uses window coordinates; let's drag a 90x70 box near the center.
	start := ui.Point{X: b.X + 180, Y: b.Y + 140}
	end := ui.Point{X: b.X + 270, Y: b.Y + 210}
	v.Drag(start, end)

	c := enterArtifactComment(t, s, v, "highlight node B")
	mediaWait(t, s, func() bool {
		items := s.composerComments()
		return len(items) == 1 && items[0].CropImage != nil
	})
	items := s.composerComments()
	if len(items) != 1 || items[0].CropImage == nil || items[0].CropImage.MimeType != "image/png" {
		t.Fatalf("expected annotated CropImage PNG on WebView area comment, got %+v (c=%+v)", items, c)
	}
	cropRaw, err := base64.StdEncoding.DecodeString(items[0].CropImage.Data)
	if err != nil {
		t.Fatal(err)
	}
	cropImg, err := png.Decode(bytes.NewReader(cropRaw))
	if err != nil {
		t.Fatal(err)
	}
	if cropImg.Bounds().Dx() >= 800 && cropImg.Bounds().Dy() >= 600 {
		t.Fatalf("expected context-padded crop smaller than full 800x600 viewport, got %dx%d", cropImg.Bounds().Dx(), cropImg.Bounds().Dy())
	}

	// Toggle markMode OFF: committed mark remains in m.pageMarks and passiveHost stays valid!
	viewerClick(t, v, s.tr("划区批注", "Mark area"))
	if m.markMode.Peek() || len(m.pageMarks) != 1 || !m.passiveHost.Valid() {
		t.Fatalf("expected passive mark retained outside markMode: mode=%v marks=%d valid=%v", m.markMode.Peek(), len(m.pageMarks), m.passiveHost.Valid())
	}

	var attached []agent.ImageAttachment
	prompt := s.consumeComposerComments(&attached)
	if len(attached) != 1 || !strings.Contains(prompt, "highlight node B") {
		t.Fatalf("expected WebView annotated crop image in consumed composer prompt, got %d images, prompt=%q", len(attached), prompt)
	}
}
