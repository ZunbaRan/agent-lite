package shell

import (
	"bytes"
	"encoding/base64"
	"image/png"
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
