package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"agentlite/internal/artifact"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

type OpenArtifactIntent struct {
	DeliveryID, AssetID                           string
	SessionID, ArtifactID, RevisionID, Path, Mode string
	Host                                          SurfaceHost
	AnchorID, Origin                              string
}

// Only immutable inputs cross to the worker. Docs, hosts and review drafts
// belong to the main thread, including during window migration.
type ArtifactController struct {
	s       *Shell
	docs    map[artifactDocKey]*artifactDocState
	board   *artifactHost
	reviews map[string]*artifactReviewDraft
}

type artifactDocKey struct{ session, id string }

func (c *ArtifactController) document(id string) *artifactDocState {
	return c.docs[artifactDocKey{c.s.activeSessID(), id}]
}

// Release large decoded documents after leaving their last host. Drafts
// (including unsent replies) and active writes always outlive their window.
func (c *ArtifactController) prune() {
	for k, d := range c.docs {
		if d.busy || c.board != nil && c.board.doc == d || c.s.frags.byID(SurfaceFragmentID("artifact:"+k.id)) != nil {
			continue
		}
		if d.dirty() || d.draft.Peek() != "" || d.pending.RevisionID != "" {
			continue
		}
		pending := false
		if b := c.reviews[k.session]; b != nil {
			for _, item := range b.items {
				if item.ArtifactID == k.id {
					pending = true
					break
				}
			}
		}
		for _, r := range d.replies {
			if r.Peek() != "" {
				pending = true
				break
			}
		}
		if !pending {
			if d.host != nil {
				d.host.closeWeb()
			}
			delete(c.docs, k)
		}
	}
}

type artifactSnapshot struct {
	rev    artifact.Revision
	raw    []byte
	buffer *editor.Buffer
	office artifactOffice
}

type artifactDocState struct {
	session, kind, relative, root string
	meta                          artifact.Artifact
	versions                      []artifact.Revision
	live, history                 *artifactSnapshot
	comments                      []artifact.Comment
	draft                         *ui.Signal[string]
	pending                       artifact.CommentInput
	replies                       map[string]*ui.Signal[string]
	host                          *artifactHost
	conflict                      *artifactSnapshot
	busy                          bool
	message                       string
}

type artifactHost struct {
	doc                            *artifactDocState
	where                          SurfaceHost
	win                            *mygo.Window
	mode, anchorID                 string
	versions                       bool
	editor                         *editor.State
	diff                           *editor.DiffState
	old, next                      *artifactSnapshot
	sheet, slide, column, jumpLine int
	scroll                         *ui.ScrollState
	web                            *artifactWebView
	zoom                           float64
	page                           *ui.Signal[string]
	notes                          bool
	officeSource                   *artifactSnapshot
	selection                      *ui.Signal[sheetSelection]
	csvVersion                     uint64
	csvPreview                     *artifactOffice
	csvLoading                     bool
}

func (s *Shell) artifacts() *ArtifactController {
	if s.artifactUI == nil {
		s.artifactUI = &ArtifactController{s: s, docs: make(map[artifactDocKey]*artifactDocState), reviews: make(map[string]*artifactReviewDraft)}
	}
	return s.artifactUI
}

func (d *artifactDocState) current() *artifactSnapshot {
	if d.history != nil {
		return d.history
	}
	return d.live
}
func (d *artifactDocState) dirty() bool { return d.live.buffer != nil && d.live.buffer.Modified() }

func artifactKind(a artifact.Artifact) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(a.Title)), ".")
	for _, v := range []string{strings.ToLower(a.Kind), ext, strings.Split(a.MIME, ";")[0]} {
		switch v {
		case "csv", "text/csv":
			return "csv"
		case "xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
			return "xlsx"
		case "docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
			return "docx"
		case "pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation":
			return "pptx"
		case "md", "markdown", "text/markdown":
			return "markdown"
		case "htm", "html", "text/html":
			return "html"
		case "svg", "image/svg+xml":
			return "svg"
		case "mmd", "mermaid", "text/vnd.mermaid", "text/x-mermaid":
			return "mermaid"
		case "pdf", "application/pdf":
			return "pdf"
		case "app", "application/vnd.agentlite.app+json", "application/vnd.agentlite.app-bundle+json":
			return "app"
		}
	}
	if a.Kind == "image" || strings.HasPrefix(a.MIME, "image/") {
		return "image"
	}
	return "code"
}

func snapshotOf(a artifact.Artifact, r artifact.Revision, raw []byte) *artifactSnapshot {
	x := &artifactSnapshot{rev: r, raw: raw}
	k := artifactKind(a)
	switch k {
	case "pdf", "image", "docx", "xlsx", "pptx":
	default:
		if utf8.Valid(raw) && bytes.IndexByte(raw, 0) < 0 {
			x.buffer = editor.NewBuffer(string(raw))
			lang := editor.LanguageNamed(a.Language)
			if lang == nil {
				lang = editor.LanguageFor(a.Title)
			}
			if lang == nil {
				lang = editor.LanguageNamed(k)
			}
			x.buffer.SetLanguage(lang)
		}
	}
	x.office = parseArtifactOffice(k, raw)
	return x
}

func (s *Shell) artifactRoots() []string {
	roots := []string{s.wbEffectiveWorkDir(s.activeSession())}
	if s.mem != nil && s.explicitBoundWorkDir(s.activeSession()) == "" {
		roots = append(roots, s.mem.Root())
	}
	return roots
}

func artifactRelative(roots []string, path string) (string, string) {
	for _, root := range roots {
		if root == "" {
			continue
		}
		rel, err := filepath.Rel(root, path)
		if err == nil && filepath.IsLocal(rel) {
			return root, rel
		}
	}
	return "", ""
}

// File opens are local user actions. Never accept an arbitrary absolute path
// from a card or MCP. Use the same confined read as workspace imports.
func loadArtifact(svc *artifact.Service, in OpenArtifactIntent, roots []string) (*artifactDocState, error) {
	var a artifact.Artifact
	var err error
	var raw []byte
	if in.DeliveryID != "" || in.AssetID != "" {
		if svc == nil || in.Path != "" || in.ArtifactID != "" || in.RevisionID != "" {
			return nil, artifact.ErrNotFound
		}
		ref, err := svc.DeliveryRef(in.SessionID, in.DeliveryID, in.AssetID)
		if err != nil {
			return nil, err
		}
		in.ArtifactID, in.RevisionID = ref.ArtifactID, ref.RevisionID
	}
	if in.ArtifactID != "" {
		if svc == nil {
			return nil, artifact.ErrNotFound
		}
		a, err = svc.Get(in.ArtifactID)
	} else {
		root, _ := artifactRelative(roots, in.Path)
		reader := svc
		if reader == nil {
			reader = artifact.NewService(nil, artifact.NewBlobStore(""))
		}
		raw, err = reader.ReadWorkspaceFile(root, in.Path)
		if err != nil {
			return nil, err
		}
		path := filepath.Clean(in.Path)
		a = artifact.Artifact{Title: filepath.Base(path), WorkingPath: path, SessionID: in.SessionID, MIME: artifact.DetectMIME(path, raw)}
		a.Kind = artifactKind(a)
		if svc != nil {
			list, e := svc.List(artifact.ListFilter{})
			if e != nil {
				return nil, e
			}
			for _, v := range list {
				if (v.SessionID == in.SessionID || v.SessionID == "") && v.WorkingPath == path {
					a = v
					break
				}
			}
			if a.ID == "" {
				a, err = svc.Create(artifact.CreateInput{SessionID: in.SessionID, WorkingPath: path, Title: a.Title, Kind: a.Kind, MIME: a.MIME, Content: raw, Author: "user"})
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if a.SessionID != "" && a.SessionID != in.SessionID {
		return nil, artifact.ErrNotFound
	}
	d := &artifactDocState{session: in.SessionID, meta: a, kind: artifactKind(a)}
	d.root, d.relative = artifactRelative(roots, a.WorkingPath)
	if svc == nil {
		d.live = snapshotOf(a, artifact.Revision{}, raw)
		return d, nil
	}
	d.versions, err = svc.Versions(a.ID)
	if err != nil {
		return nil, err
	}
	for _, r := range d.versions {
		if r.ID != a.HeadRevisionID && r.ID != in.RevisionID {
			continue
		}
		data, e := svc.Blobs.Read(r.BlobHash)
		if e != nil {
			return nil, e
		}
		x := snapshotOf(a, r, data)
		if r.ID == a.HeadRevisionID {
			d.live = x
		} else {
			d.history = x
		}
	}
	if d.live == nil || in.RevisionID != "" && d.current().rev.ID != in.RevisionID {
		return nil, artifact.ErrNotFound
	}
	if raw != nil && !bytes.Equal(raw, d.live.raw) {
		// Only explicit file opens ingest a newer workspace version. An open
		// by ID/revision always shows the requested immutable service snapshot.
		updated, e := svc.ImportWorkingRevision(a.ID, a.HeadRevisionID, raw)
		if e != nil {
			return nil, e
		}
		in.ArtifactID = updated.ID
		return loadArtifact(svc, in, roots)
	}
	d.comments, err = svc.ListComments(a.ID, "", "", true)
	return d, err
}

// Serialize file imports with saves so rapid double clicks cannot create
// two working copies. A tester has no event loop, so it loads synchronously.
func (c *ArtifactController) Open(in OpenArtifactIntent) error {
	return c.open(in, nil, nil)
}

func (c *ArtifactController) open(in OpenArtifactIntent, diff *wbDiffLine, ready func(*artifactHost)) error {
	s := c.s
	if in.SessionID == "" {
		in.SessionID = s.activeSessID()
	}
	if in.SessionID != s.activeSessID() {
		return artifact.ErrNotFound
	}
	svc, roots := s.artifactSvc, s.artifactRoots()
	if in.Origin == "library" && in.Path != "" && s.mem != nil {
		roots = append(roots, s.mem.Root())
	}
	if in.Origin == "diff" {
		if git := s.wbActiveGitDir(); git != "" {
			roots = []string{git}
		}
	}
	load := func() (*artifactDocState, error) {
		fresh, err := loadArtifact(svc, in, roots)
		if diff != nil && diff.kind == "del" && errors.Is(err, os.ErrNotExist) {
			// A deleted file has no working copy. Pin its removed excerpt
			// without recreating a file in the user's workspace.
			a, e := svc.Create(artifact.CreateInput{SessionID: in.SessionID, Kind: "code", Title: filepath.Base(in.Path) + " (deleted)", Content: []byte(diff.text), Author: "user"})
			if e != nil {
				return nil, e
			}
			return loadArtifact(svc, OpenArtifactIntent{SessionID: in.SessionID, ArtifactID: a.ID}, roots)
		}
		return fresh, err
	}
	finish := func(d *artifactDocState, err error) error {
		if s.artifactUI != c || in.SessionID != s.activeSessID() {
			return artifact.ErrNotFound
		}
		if err != nil {
			s.consoleToast(err.Error())
			return err
		}
		if in.Origin == "reload" {
			if prev := c.document(d.meta.ID); prev != nil && prev.session == in.SessionID {
				prev.live, prev.conflict = d.live, nil
			}
		}
		s.clearStudioPreferForSession(in.SessionID)
		if d.kind == "app" && d.meta.ID != "" && s.isArtifactBuilderEnabled() {
			if srv := s.ArtifactBuilderServer(); srv != nil {
				if res, oerr := srv.Open(context.Background(), d.meta.ID, d.current().rev.ID); oerr == nil {
					s.OnBuilderAppOpened(in.SessionID, res)
				}
			}
		} else {
			s.SetBuilderPreference(in.SessionID, false)
		}
		c.present(d, in)
		if ready != nil && c.board != nil {
			ready(c.board)
		}
		return nil
	}
	if s.panel == nil || s.thumbs == nil {
		return finish(load())
	}
	if !s.thumbs.persist(func() {
		d, err := load()
		s.onMainNoInv(func() { _ = finish(d, err) })
	}) {
		return errors.New("artifact queue unavailable")
	}
	return nil
}

func (c *ArtifactController) adopt(fresh *artifactDocState) *artifactDocState {
	id := fresh.meta.ID
	d := c.document(id)
	if d == nil || id == "" {
		d = fresh
		d.draft = ui.NewSignal("")
		d.replies = make(map[string]*ui.Signal[string])
		if id != "" {
			c.docs[artifactDocKey{fresh.session, id}] = d
		}
	} else {
		d.comments, d.versions = fresh.comments, fresh.versions
		if !d.busy && !d.dirty() {
			d.live, d.meta, d.conflict = fresh.live, fresh.meta, fresh.conflict
			d.message = ""
		} else if fresh.meta.HeadRevisionID != d.live.rev.ID {
			d.conflict = fresh.live
		}
		d.history = fresh.history
	}
	return d
}

func (c *ArtifactController) present(fresh *artifactDocState, in OpenArtifactIntent) {
	s := c.s
	d := c.adopt(fresh)
	// Reopening a delivery must show the bytes that were sent, even if
	// the working buffer for that same revision has unsaved local edits.
	if (in.DeliveryID != "" || in.AssetID != "") && d.dirty() && fresh.history == nil {
		d.history = fresh.live
	}
	if d.kind == "image" && d.meta.ID != "" && in.Host == "" && in.Origin == "chat" {
		s.showArtifactImage(d, in.Mode)
		c.prune()
		return
	}
	if in.Host == "" {
		in.Host = HostBoard
	}
	wasDocked := false
	if in.Host == HostFloatingCard {
		tearOrigin := "user"
		if in.Origin == "reload" {
			tearOrigin = "reload"
		}
		_, _ = s.TearOutSurfaceWithOrigin("artifact:"+d.meta.ID, tearOrigin)
	} else {
		if f := s.frags.byID(SurfaceFragmentID("artifact:" + d.meta.ID)); f != nil {
			s.closeFragment(f, "dock")
		}
		wasDocked = s.IsConsoleVisible() && s.console.view == cViewChat && s.consoleRightVisible(s.isWorkbenchSessionActive())
		if !wasDocked {
			s.ShowConsole("artifact")
			s.consoleSwitchView(cViewChat)
		}
		c.mount(d, HostBoard)
	}
	h := d.host
	if h == nil {
		return
	}
	if h.old != nil && h.next != d.live && h.next != d.history {
		h.old, h.next, h.diff = nil, nil, nil
	}
	c.prune()
	h.mode = strings.ToLower(in.Mode)
	h.anchorID = in.AnchorID
	if h.anchorID != "" {
		h.mode = "comments"
	}
	if d.conflict != nil {
		d.showConflict()
	}
	if wasDocked {
		s.invalidateRight()
	} else {
		s.invalidate()
	}
}

func (c *ArtifactController) mount(d *artifactDocState, where SurfaceHost) {
	s := c.s
	h := &artifactHost{doc: d, where: where, zoom: 1, sheet: d.current().office.activeSheet}
	if prev := d.host; prev != nil {
		h.mode, h.sheet, h.slide, h.column, h.anchorID = prev.mode, prev.sheet, prev.slide, prev.column, prev.anchorID
		h.old, h.next = prev.old, prev.next
		h.zoom, h.page, h.notes = prev.zoom, prev.page, prev.notes
		h.officeSource, h.selection = prev.officeSource, prev.selection
		prev.closeWeb()
	}
	d.host = h
	if where == HostBoard {
		if c.board != nil {
			c.board.closeWeb()
		}
		c.board = h
		h.win = s.console.win
		s.console.wbRightOpen, s.console.wbRightTab, s.console.wbPreviewFile = true, "preview", d.meta.WorkingPath
		s.console.sideTaskPaneOpen, s.console.rightDrawerOpen = false, false
	} else if c.board != nil && c.board.doc == d {
		c.board = nil
		s.console.wbPreviewFile = ""
		if s.console.wbRightTab == "preview" {
			s.console.wbRightOpen = false
		}
	}
}

func (d *artifactDocState) showConflict() {
	d.message = "版本冲突 · 文件或版本已更新，未覆盖。请比较最新内容与本地编辑。"
	h := d.host
	if d.conflict != nil && d.conflict.buffer != nil && d.live.buffer != nil {
		h.compare(d.conflict, d.live)
	}
}

func (h *artifactHost) compare(old, next *artifactSnapshot) {
	h.old, h.next, h.diff, h.mode, h.versions = old, next, nil, "diff", false
}

// Save and restore always compare against the head the user actually saw.
// History is read-only and never replaces the live buffer during inspection.
func (c *ArtifactController) commit(d *artifactDocState, restore string) error {
	s, svc := c.s, c.s.artifactSvc
	if d.busy || svc == nil || d.session != s.activeSessID() || restore != "" && d.dirty() || restore == "" && (d.history != nil || !d.dirty()) {
		return artifact.ErrInvalid
	}
	a := d.meta
	expected := d.live.rev.ID
	var buf bytes.Buffer
	if restore == "" {
		if _, err := d.live.buffer.WriteTo(&buf); err != nil {
			return err
		}
	}
	d.busy = true
	roots := s.artifactRoots()
	if d.root != "" {
		roots = append(roots, d.root)
	}
	job := func() (*artifactDocState, error) {
		var err error
		var saved artifact.Artifact
		if restore != "" {
			saved, err = svc.Restore(a.ID, restore, expected)
		} else {
			saved, err = svc.Update(artifact.UpdateInput{ArtifactID: a.ID, ExpectedRevisionID: expected, Content: buf.Bytes(), Author: "user"})
		}
		if err != nil && !errors.Is(err, artifact.ErrRevisionConflict) {
			return nil, err
		}
		next, e := loadArtifact(svc, OpenArtifactIntent{SessionID: a.SessionID, ArtifactID: a.ID}, roots)
		if e != nil {
			return nil, e
		}
		if err == nil && saved.HeadRevisionID != next.live.rev.ID {
			return next, artifact.ErrRevisionConflict
		}
		if err != nil && next.live.rev.ID == expected && a.WorkingPath != "" {
			root, _ := artifactRelative(roots, a.WorkingPath)
			if data, e := svc.ReadWorkspaceFile(root, a.WorkingPath); e == nil {
				next.live = snapshotOf(a, artifact.Revision{}, data)
			}
		}
		return next, err
	}
	finish := func(next *artifactDocState, err error) error {
		d.busy = false
		if next != nil {
			d.versions, d.comments = next.versions, next.comments
		}
		if next != nil && errors.Is(err, artifact.ErrRevisionConflict) {
			d.conflict = next.live
			d.showConflict()
		} else if err != nil {
			d.message = err.Error()
		} else {
			if restore == "" && bytes.Equal(next.live.raw, buf.Bytes()) {
				d.live.buffer.MarkSaved()
				next.live.buffer = d.live.buffer
			}
			d.meta, d.live, d.history, d.conflict, d.message = next.meta, next.live, nil, nil, ""
			d.host.versions = false
			d.host.old, d.host.next, d.host.diff = nil, nil, nil
			if d.host.mode == "diff" {
				d.host.mode = ""
			}
		}
		s.invalidateArtifactHost(d.host)
		return err
	}
	if s.panel == nil {
		return finish(job())
	}
	s.invalidateArtifactHost(d.host)
	if !s.thumbs.persist(func() {
		next, err := job()
		s.onMainNoInv(func() {
			if c == s.artifactUI {
				_ = finish(next, err)
			}
		})
	}) {
		return finish(nil, fmt.Errorf("artifact queue unavailable"))
	}
	return nil
}
