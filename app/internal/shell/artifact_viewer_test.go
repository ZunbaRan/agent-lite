package shell

import (
	"archive/zip"
	"bytes"
	"errors"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/artifact"
	"agentlite/internal/artifact/preview"
	"agentlite/internal/card"
	"agentlite/internal/memory"
	"agentlite/internal/modules/gateway"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

func viewerEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.s.mem = memory.Open(t.TempDir())
	svc, err := artifact.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e.s.SetArtifactService(svc)
	t.Cleanup(func() { e.s.CloseArtifactJobs(); svc.Close() })
	return e
}

func viewerOpen(t *testing.T, s *Shell, name string, data []byte) *artifactDocState {
	t.Helper()
	a, err := s.artifactSvc.Create(artifact.CreateInput{Title: name, SessionID: s.activeSessID(), Content: data})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.artifacts().Open(OpenArtifactIntent{ArtifactID: a.ID}); err != nil {
		t.Fatal(err)
	}
	return s.artifacts().board.doc
}
func viewerTester(s *Shell) *ui.Tester {
	return ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		ui.Dynamic(func() { _ = s.revSig().Get(); _ = s.rightRevSig().Get(); s.consoleWbPreviewSurface() })
	}, 360, 680)
}
func viewerClick(t *testing.T, v *ui.Tester, label string) {
	t.Helper()
	if err := v.Click(label); err != nil {
		t.Fatal(err)
	}
	settle(v)
}
func viewerSnapshot(t *testing.T, v *ui.Tester, name string) {
	t.Helper()
	if dir := os.Getenv("AL_SNAP"); dir != "" {
		f, err := os.Create(filepath.Join(dir, "artifact-"+name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err = png.Encode(f, v.Image()); err != nil {
			t.Fatal(err)
		}
	}
	if len(v.Untracked()) != 0 || len(v.StaticEffects()) != 0 {
		t.Fatalf("untracked=%v static=%v", v.Untracked(), v.StaticEffects())
	}
}

// A click from Files, library, MCP or show_card must reuse the unsaved
// buffer. Popping two windows and docking the first must keep its draft.
func TestArtifactViewerEntryAndMigration(t *testing.T) {
	s := viewerEnv(t).s
	fpath := filepath.Join(s.mem.Root(), "guide.md")
	a, err := s.artifactSvc.Create(artifact.CreateInput{Title: "guide.md", Kind: "markdown", WorkingPath: fpath, SessionID: s.activeSessID(), Content: []byte("# Heading\n")})
	if err != nil {
		t.Fatal(err)
	}
	files := ui.NewTester(func() { ui.Current().SetTheme(theme.Pieces()); s.consoleWbFilesSurface() }, 400, 580)
	viewerClick(t, files, "guide.md")
	c := s.artifacts()
	d := c.document(a.ID)
	if d == nil || d != c.board.doc {
		t.Fatal("files imported duplicate")
	}
	d.live.buffer.Set("unsaved")
	d.draft.Set("keep me")
	s.OpenArtifact(s.activeSessID(), a.ID, "", "code")
	s.runQueued()
	if c.board.doc != d || c.board.mode != "code" {
		t.Fatal("MCP open")
	}
	s.consoleCardAction(&card.Card{}, card.Action{Type: "open_artifact", ArtifactRef: &card.ArtifactRef{ID: a.ID, OpenMode: "edit"}})
	s.runQueued()
	if c.board.doc != d || c.board.mode != "edit" {
		t.Fatal("card action")
	}
	lib := &fragment{s: s, id: "builtin:artifacts", filter: 3}
	v := ui.NewTester(func() { ui.Current().SetTheme(theme.Pieces()); lib.artifactsCardView() }, 540, 700)
	viewerClick(t, v, a.Title)
	if c.board.doc != d || c.board.mode == "edit" {
		t.Fatal("library did not open")
	}
	prev := c.board
	id := "artifact:" + a.ID
	f, err := s.TearOutSurface(id)
	if err != nil {
		t.Fatal(err)
	}
	if spec, ok := s.LookupSurface(f.id); !ok || spec.Kind != SurfaceKindArtifact || c.board != nil || d.host == prev {
		t.Fatal("invalid tear out")
	}
	float := ui.NewTester(f.view, 680, 620)
	settle(float)
	if !strings.Contains(strings.Join(float.Texts(), " "), a.Title) {
		t.Fatal(float.Texts())
	}
	other := viewerOpen(t, s, "other.txt", []byte("other"))
	if _, err = s.TearOutSurface("artifact:" + other.meta.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.DockFragmentToBoard(f); err != nil {
		t.Fatal(err)
	}
	if c.board.doc != d || d.live.buffer.String() != "unsaved" || !d.dirty() || d.draft.Peek() != "keep me" || !s.IsSurfaceTornOut("artifact:"+other.meta.ID) {
		t.Fatal("lost draft, buffer or sibling")
	}
	if err = c.Open(OpenArtifactIntent{SessionID: "another", ArtifactID: a.ID}); err == nil {
		t.Fatal("cross session")
	}
}

// Exercise real keyboard input, stale CAS rejection, history and recovery.
func TestArtifactViewerEditCAS(t *testing.T) {
	s := viewerEnv(t).s
	d := viewerOpen(t, s, "main.go", []byte("package main\r\n"))
	original := d.live.rev.ID
	v := viewerTester(s)
	viewerClick(t, v, "Edit")
	viewerClick(t, v, "Artifact editor")
	v.Type("abc")
	settle(v)
	if !d.dirty() || !strings.Contains(d.live.buffer.String(), "abc") {
		t.Fatal("editor disconnected")
	}
	viewerSnapshot(t, v, "editor")
	viewerClick(t, v, s.tr("保存", "Save"))
	if d.dirty() || d.live.rev.Number != 2 || !bytes.Contains(d.live.raw, []byte("\r\n")) {
		t.Fatalf("not saved %q", d.live.raw)
	}
	d.host.editor.Insert("local")
	remote, err := s.artifactSvc.Update(artifact.UpdateInput{ArtifactID: d.meta.ID, ExpectedRevisionID: d.live.rev.ID, Content: []byte("remote")})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.artifacts().commit(d, ""); !errors.Is(err, artifact.ErrRevisionConflict) {
		t.Fatal(err)
	}
	settle(v)
	viewerSnapshot(t, v, "diff")
	raw, _ := s.artifactSvc.ReadContent(d.meta.ID)
	if !d.dirty() || d.host.diff == nil || d.conflict.rev.ID != remote.HeadRevisionID || string(raw) != "remote" {
		t.Fatal("lost concurrent edits")
	}
	viewerClick(t, v, s.tr("放弃本地草稿并加载新版", "Discard local draft and load latest"))
	if d.live.rev.ID != remote.HeadRevisionID {
		t.Fatal("reload did not refresh base")
	}
	if err = s.artifacts().Open(OpenArtifactIntent{ArtifactID: d.meta.ID, RevisionID: original}); err != nil {
		t.Fatal(err)
	}
	settle(v)
	viewerClick(t, v, s.tr("恢复此版本", "Restore version"))
	if d.live.rev.Number != 4 || string(d.live.raw) != "package main\r\n" || d.history != nil {
		t.Fatal("restore must append a new revision")
	}
}

func viewerArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for path, str := range files {
		f, err := z.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(f, str); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Native Office previews keep physical sheet, paragraph and slide coordinates.
func TestArtifactViewerOffice(t *testing.T) {
	xlsx := viewerArchive(t, map[string]string{
		"xl/workbook.xml":            `<workbook><sheets><sheet name="Sales" id="a"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   `<worksheet><sheetData><row><c r="B3"><v>27</v></c></row></sheetData></worksheet>`,
	})
	docx := viewerArchive(t, map[string]string{"word/document.xml": `<document><body><p><pPr><pStyle val="Heading1"/></pPr><r><t>Memo</t></r></p><p><r><t>Body</t></r></p><tbl><tr><tc><p><r><t>City</t></r></p></tc><tc><p><r><t>Taipei</t></r></p></tc></tr></tbl></body></document>`})
	pptx := viewerArchive(t, map[string]string{
		"ppt/presentation.xml":            `<presentation><sldIdLst><sldId id="b"/></sldIdLst></presentation>`,
		"ppt/_rels/presentation.xml.rels": `<Relationships><Relationship Id="b" Target="slides/slide9.xml"/></Relationships>`,
		"ppt/slides/slide9.xml":           `<sld><sp><txBody><p><r><t>Deck</t></r></p></txBody></sp></sld>`,
	})
	for _, tc := range []struct {
		name, button, label, kind string
		data                      []byte
	}{
		{"csv", "Sheet1!B2", "Sheet1!B2", "spreadsheet", []byte("Name,Units\nSample,42")},
		{"xlsx", "Sales!B3", "Sales!B3", "spreadsheet", xlsx},
		{"docx", "Para #4", "Para #4", "docx", docx},
		{"pptx", "Add Comment", "Slide 1", "pptx", pptx},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := viewerEnv(t).s
			d := viewerOpen(t, s, "Report."+tc.name, tc.data)
			v := viewerTester(s)
			settle(v)
			viewerSnapshot(t, v, tc.name)
			viewerClick(t, v, tc.button)
			if d.pending.Anchor.Type != tc.kind || artifactAnchorLabel(d.pending.Anchor) != tc.label {
				t.Fatal(d.pending)
			}
			d.draft.Set("check")
			viewerClick(t, v, "Add to Review")
			if len(s.artifacts().basket().items) != 1 {
				t.Fatal("missing draft")
			}
		})
	}
}

// Review groups are idempotent, send together and leave unrelated composer data intact.
func TestArtifactViewerBatchReview(t *testing.T) {
	e := viewerEnv(t)
	s := e.s
	c := s.artifacts()
	d := viewerOpen(t, s, "a.go", []byte("line\r\n甲🙂乙\r\n"))
	v := viewerTester(s)
	settle(v)
	d.host.editor.Select(len("line\n甲"), len("line\n甲🙂"))
	viewerClick(t, v, "Quote in Chat")
	if txt := s.DraftText(d.session); !strings.Contains(txt, "🙂") || !strings.Contains(txt, "L2") {
		t.Fatal(txt)
	}
	viewerClick(t, v, "Add Comment")
	a := d.pending.Anchor
	if a.Quote != "🙂" || a.Data["start"] != len("line\r\n甲") || a.Prefix == "" || a.Suffix == "" {
		t.Fatal(a)
	}
	d.draft.Set("one <two>")
	viewerClick(t, v, "Add to Review")
	other := viewerOpen(t, s, "b.go", []byte("two"))
	s.beginArtifactComment(other.host, other.live, artifactLineAnchor(other.live, 0, 0))
	other.draft.Set("second")
	s.saveArtifactComment(other, true)
	b := c.basket()
	b.summary.Set("please review")
	settle(v)
	viewerSnapshot(t, v, "review")
	viewerClick(t, v, "Submit Review")
	if err := c.submitReview(b); err != nil {
		t.Fatal(err)
	}
	e.pump(t)
	prompts := e.fake.PromptsCopy()
	if len(prompts) != 1 || strings.Count(prompts[0], "<artifact_review ") != 2 || !strings.Contains(prompts[0], "one &lt;two&gt;") || !strings.Contains(prompts[0], "please review") || !strings.Contains(s.DraftText(d.session), "🙂") {
		t.Fatal(prompts)
	}
	if err := c.Open(OpenArtifactIntent{ArtifactID: d.meta.ID, Mode: "comments"}); err != nil {
		t.Fatal(err)
	}
	settle(v)
	if len(d.comments) != 1 || d.comments[0].ReviewID == "" {
		t.Fatal("duplicate or missing review")
	}
	viewerClick(t, v, "Resolve")
	if d.comments[0].Thread.Status != artifact.ThreadResolved {
		t.Fatal("resolve")
	}
	viewerClick(t, v, "Reopen")
	if d.comments[0].Thread.Status != artifact.ThreadOpen {
		t.Fatal("reopen")
	}
	d.replies[d.comments[0].ThreadID].Set("reply")
	viewerClick(t, v, "Reply")
	if len(d.comments) != 2 || d.comments[1].ReplyTo != d.comments[0].ID {
		t.Fatal("reply")
	}
	for i, text := range []string{"prefix\nline\n甲🙂乙\n", "unrelated"} {
		d.live.buffer.Set(text)
		if err := c.commit(d, ""); err != nil {
			t.Fatal(err)
		}
		settle(v)
		if (i == 1) != v.HasText("Outdated") {
			t.Fatal(v.Texts())
		}
	}
}

type capturedPreview struct{ mime, doc string }

func (p *capturedPreview) Grant(mime string, data []byte, _ time.Duration) (string, error) {
	p.mime, p.doc = mime, string(data)
	return "http://127.0.0.1:12345/r/preview", nil
}
func (p *capturedPreview) GrantHTMLDocument(doc string, ttl time.Duration) (string, error) {
	return p.Grant("text/html", []byte(doc), ttl)
}

// Headless views must not start a browser. Even with the module gateway
// running, preview grants and page sessions are separate capabilities.
func TestArtifactViewerIsolation(t *testing.T) {
	s := viewerEnv(t).s
	d := viewerOpen(t, s, "test.html", []byte("<script>alert(1)</script>"))
	v := viewerTester(s)
	settle(v)
	if d.host.web != nil || d.host.editor == nil {
		t.Fatal("no safe fallback")
	}
	tokens := s.moduleRuntime().tokens
	token, err := tokens.Issue(gateway.SessionGrant{ModuleID: "example", CallerKind: "webview"})
	if err != nil {
		t.Fatal(err)
	}
	defer tokens.RevokeToken(token)
	var capture capturedPreview
	var grants artifactGranter = &capture
	var gatewayURL string
	p, err := preview.Start()
	if err == nil {
		defer p.Close()
		grants = p
		gw, err := s.ensureModuleGateway()
		if err != nil {
			t.Fatal(err)
		}
		defer s.CloseModules()
		gatewayURL = gw.BaseURL()
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	} else {
		t.Log("TCP bind denied, checking the grant payload and page options in memory")
	}
	for _, k := range []string{"html", "svg", "pdf"} {
		u, err := artifactGrant(grants, k, d.meta.Title, d.live)
		if err != nil {
			t.Fatal(err)
		}
		if p != nil && (strings.HasPrefix(u, gatewayURL) || !strings.HasPrefix(u, p.Origin()+"/r/")) {
			t.Fatal("origin")
		}
		if _, ok := tokens.Lookup(filepath.Base(u)); ok {
			t.Fatal("gateway accepted grant")
		}
		opts := artifactWebOptions(u)
		if !opts.Page.Untrusted || !opts.Page.Session.IsEphemeral() || opts.Page.Session == artifactWebOptions(u).Page.Session {
			t.Fatal("session shared")
		}
		body, mime := []byte(capture.doc), capture.mime
		if p != nil {
			resp, err := http.Get(u)
			if err != nil {
				t.Fatal(err)
			}
			body, err = io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != 200 {
				t.Fatal("grant response", err)
			}
			mime = resp.Header.Get("Content-Type")
		}
		if strings.Contains(u, token) || bytes.Contains(body, []byte(token)) || k == "html" && !bytes.Contains(body, []byte(`sandbox="allow-scripts"`)) || k == "svg" && !bytes.Contains(body, []byte("data:image/svg+xml;base64,")) || k == "pdf" && mime != "application/pdf" {
			t.Fatal(k)
		}
	}
}

// Selecting a range uses the new-side coordinates, including after a
// deletion. A later file edit must not be overwritten by a stale save.
func TestArtifactViewerWorkingFileDiff(t *testing.T) {
	s := viewerEnv(t).s
	root := t.TempDir()
	s.activeSession().WorkDir = root
	path := filepath.Join(root, "a.go")
	if err := os.WriteFile(path, []byte("first\nsecond\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s.console.wbDiffCache = parseUnifiedDiff("diff --git a/a.go b/a.go\n@@ -1,2 +1,2 @@\n first\n-old\n+second\n")
	v := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		ui.Dynamic(func() { _ = s.revSig().Get(); _ = s.rightRevSig().Get(); s.consoleWbDiffSurface() })
	}, 420, 540)
	viewerClick(t, v, "Select a.go L1")
	// The + on the same line number as a deletion is a different target.
	viewerClick(t, v, "Comment a.go L2")
	d := s.artifacts().board.doc
	if d.pending.Anchor.Quote != "first\nsecond" || artifactAnchorLabel(d.pending.Anchor) != "L1-L2" {
		t.Fatal(d.pending)
	}
	d.draft.Set("edit both")
	s.saveArtifactComment(d, true)
	d.live.buffer.Set("draft text")
	if err := os.WriteFile(path, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.artifacts().commit(d, ""); !errors.Is(err, artifact.ErrRevisionConflict) {
		t.Fatal(err)
	}
	if d.conflict.buffer.String() != "outside" || d.live.buffer.String() != "draft text" {
		t.Fatal("wrong conflict content")
	}
	if _, err := s.artifactSvc.ImportWorkingRevision(d.meta.ID, d.live.rev.ID, []byte("stale")); !errors.Is(err, artifact.ErrRevisionConflict) {
		t.Fatal("stale import", err)
	}
	viewerClick(t, viewerTester(s), s.tr("放弃本地草稿并加载新版", "Discard local draft and load latest"))
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "outside" || d.live.rev.Number != 2 || d.live.buffer.String() != "outside" || d.dirty() {
		t.Fatal("changed working file or stale reload", err, d.live.rev)
	}
	if err = s.artifacts().Open(OpenArtifactIntent{Path: filepath.Join(t.TempDir(), "escape")}); err == nil {
		t.Fatal("escaped root")
	}
}

// Outline links use the Markdown parser, so fenced examples are skipped
// and headings past the former truncation boundary remain navigable.
func TestArtifactViewerMarkdownOutline(t *testing.T) {
	s := viewerEnv(t).s
	d := viewerOpen(t, s, "guide.md", []byte("# First\n\n~~~\n# Example\n~~~\n\n"+strings.Repeat("details\n", 520)+"\n## Last\n"))
	v := viewerTester(s)
	viewerClick(t, v, "Outline")
	if v.HasText("Example") {
		t.Fatal("code became heading")
	}
	viewerClick(t, v, "Last")
	if d.host.editor.CursorPos().Line != 527 {
		t.Fatal("wrong outline target", d.host.editor.CursorPos())
	}
	viewerClick(t, v, "Copy")
	if s.testClipboard != "## Last" {
		t.Fatal("copy", s.testClipboard)
	}
}

// A range in DiffView belongs to the selected revision, even when its
// lines no longer exist on the other side of the comparison.
func TestArtifactViewerRevisionGutter(t *testing.T) {
	s := viewerEnv(t).s
	d := viewerOpen(t, s, "change.go", []byte("one\ntwo\nthree\n"))
	before := d.live
	d.live.buffer.Set("new\n")
	if err := s.artifacts().commit(d, ""); err != nil {
		t.Fatal(err)
	}
	v := viewerTester(s)
	viewerClick(t, v, "v2")
	viewerClick(t, v, "Diff")
	if d.host.diff == nil {
		t.Fatal("no version comparison")
	}
	d.host.diff.SetSelectedLines(editor.DiffLineRange{Side: editor.DiffOld, Start: 1, End: 2}, true)
	viewerClick(t, v, "Add Comment")
	if d.pending.RevisionID != before.rev.ID || d.pending.Anchor.Quote != "two\nthree" {
		t.Fatal(d.pending)
	}
	d.draft.Set("keep these lines")
	viewerClick(t, v, "Add to Review")
	viewerClick(t, v, "Diff")
	if len(d.host.diff.Annotations) != 1 || d.host.diff.Annotations[0].Side != editor.DiffOld || d.host.diff.Annotations[0].Line != 2 {
		t.Fatal("not annotated")
	}
	d.host.diff.OnGutterButton(editor.DiffLineRange{Side: editor.DiffNew, Start: 0, End: 0})
	settle(v)
	if d.pending.RevisionID != d.live.rev.ID || d.pending.Anchor.Quote != "new" {
		t.Fatal(d.pending)
	}
}

func TestCompactArtifactFilenameForWidth(t *testing.T) {
	// At ~240pt right panel, available filename width is ~92px (~11-12 mono cols).
	got := compactArtifactFilenameForWidth("quarterly_architecture_brief.docx", 92)
	if !strings.HasSuffix(got, ".docx") {
		t.Fatalf("narrow filename lost extension: %q", got)
	}
	if monoStringCols(got) > 12 {
		t.Fatalf("narrow filename %q exceeds column budget (%d > 12)", got, monoStringCols(got))
	}
	// Date-prefixed path keeps both date tail and extension.
	dateGot := compactArtifactFilenameForWidth("daily/2026-12-13.md", 92)
	if !strings.HasSuffix(dateGot, "13.md") {
		t.Fatalf("narrow date filename lost tail: %q", dateGot)
	}
	// Wide bar keeps full path untouched.
	full := compactArtifactFilenameForWidth("quarterly_architecture_brief.docx", 320)
	if full != "quarterly_architecture_brief.docx" {
		t.Fatalf("wide filename unexpectedly truncated: %q", full)
	}
}
