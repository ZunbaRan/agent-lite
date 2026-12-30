package shell

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/theme"
)

func inlineClick(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("click %q: %v, visible %q", label, err, tt.Texts())
	}
	tt.Frame()
}

func inlineSelect(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	r, ok := tt.Find(text)
	if !ok {
		t.Fatalf("no selectable %q in %q", text, tt.Texts())
	}
	p := ui.Point{X: r.X + 1, Y: r.Y + r.H/2}
	tt.Press(p, 0)
	p.X += 70
	tt.MoveTo(p)
	if tt.HasText("添加批注") {
		t.Fatal("selection opened during drag")
	}
	tt.Release(p)
	tt.Frame()
	for _, action := range []string{"添加批注", "引用", "侧边提问"} {
		if !tt.HasText(action) {
			t.Fatalf("no %q on release at %+v in %+v: %q", action, p, r, tt.Texts())
		}
	}
}

func TestInlineCommentTranscript(t *testing.T) {
	for _, mode := range []string{"Chat", "Workbench"} {
		t.Run(mode, func(t *testing.T) {
			s := newEnv(t).s
			s.ShowConsole("test")
			if mode == "Workbench" {
				s.StartWorkbenchSession("Comments")
			}
			s.console.subrailOpen = false
			s.chat.msgs = nil
			user, reply := "User selection example", "回复内容 selected example"
			s.addMsg(&message{role: roleUser, text: user, entryID: "u", done: true})
			s.addMsg(&message{role: roleAgent, text: reply, entryID: "a", done: true})
			tt := ui.NewTester(s.ConsoleView, 1100, 780)
			settle(tt)
			inlineSelect(t, tt, user)
			if a := s.commentStore().active.Peek(); a == nil || a.SourceEntryID != "u" {
				t.Fatal("lost user message identity")
			}
			tt.Key(0, ui.KeyEscape)
			if s.commentStore().active.Peek() != nil {
				t.Fatal("Escape did not dismiss")
			}
			inlineSelect(t, tt, reply)
			a := s.commentStore().active.Peek()
			if a == nil || !strings.HasPrefix(a.SelectedText, "回复") || a.SourceEntryID != "a" {
				t.Fatalf("wrong selected runes: %+v", a)
			}
			viewerSnapshot(t, tt, "selection-"+mode)
			inlineClick(t, tt, "添加批注")
			viewerSnapshot(t, tt, "input-"+mode)
			tt.Type("test comment")
			tt.Key(0, ui.KeyEnter)
			settle(tt)
			if cs := s.composerComments(); len(cs) != 1 || cs[0].SelectedText != a.SelectedText || cs[0].Comment != "test comment" || !tt.HasText("1 条注释") {
				t.Fatalf("wrong comment: %+v, visible %q", cs, tt.Texts())
			}
			inlineClick(t, tt, "1 条注释")
			for _, str := range []string{"所选文本：", "用户评论：", "test comment", "AI 回复"} {
				if !tt.HasText(str) {
					t.Fatalf("no %q in %q", str, tt.Texts())
				}
			}
			viewerSnapshot(t, tt, "comments-"+mode)
			inlineClick(t, tt, "编辑注释")
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Type("edited")
			tt.Key(0, ui.KeyEnter)
			tt.Frame()
			if got := s.composerComments()[0].Comment; got != "edited" || !tt.HasText("edited") {
				t.Fatalf("edit failed: %q, %q", got, tt.Texts())
			}
			inlineClick(t, tt, "删除注释")
			if s.hasComposerComments() || tt.HasExactText("1 条注释") {
				t.Fatal("removed comment still staged")
			}
		})
	}
}

func TestInlineCommentActions(t *testing.T) {
	s := newEnv(t).s
	s.ShowConsole("test")
	tt := ui.NewTester(s.ConsoleView, 1100, 740)
	s.setConsoleDraft("before")
	a := SelectionAnchor{SourceTitle: "AI 回复", SelectedText: "part one\npart two", AllowSideQuestion: true, SourceEntryID: "abc", Rect: ui.Rect{X: 1080, Y: 710, W: 70, H: 60}}
	s.openSelectionComment(a)
	tt.Frame()
	inlineClick(t, tt, "引用")
	if got := s.DraftText(s.DraftSessionID()); got != "before" {
		t.Fatalf("draft preserved: %q", got)
	}
	if rq := s.ensureDraftEntry(s.DraftSessionID()).ReplyQuoteText; rq != "part one\npart two" {
		t.Fatalf("reply quote: %q", rq)
	}
	s.openSelectionComment(a)
	tt.Frame()
	inlineClick(t, tt, "侧边提问")
	child := s.sessionByID(s.console.activeSideTaskID)
	if child == nil || child.ForkedFromEntryID != "abc" || !strings.Contains(s.console.sideTaskDraft, "part two") {
		t.Fatal("side question lost excerpt or fork")
	}
}

func TestInlineCommentRegion(t *testing.T) {
	s := viewerEnv(t).s
	s.ShowConsole("test")
	d := viewerOpen(t, s, "overview.md", []byte("overview"))
	tt := ui.NewTester(s.ConsoleView, 1000, 680)
	cancelled := 0
	var committed ComposerComment
	a := SelectionAnchor{SourceKind: "pdf", SourceTitle: d.meta.Title, Location: "Page 2", ArtifactID: d.meta.ID, RevisionID: d.live.rev.ID,
		Anchor: artifact.Anchor{Type: "region", Data: map[string]any{"page": 2}}, OnCommitted: func(c ComposerComment) { committed = c }, OnCancelled: func() { cancelled++ }}
	for _, r := range []ui.Rect{{X: -40, Y: -40}, {X: 1030, Y: 730}} {
		a.Rect = r
		s.openInlineCommentInput(a)
		tt.Frame()
		b, ok := tt.Find("批注内容")
		if !ok || b.X < 0 || b.Y < 0 || b.X+b.W > 1000 || b.Y+b.H > 680 {
			t.Fatalf("offscreen input: %+v", b)
		}
		tt.ClickAt(ui.Point{X: 490, Y: 300})
		if s.commentStore().active.Peek() != nil {
			t.Fatal("outside press did not dismiss")
		}
	}
	s.openInlineCommentInput(a)
	tt.Frame()
	tt.Type("check this region")
	inlineClick(t, tt, "确认批注")
	if cancelled != 2 || committed.Comment != "check this region" || committed.ID == "" || s.commentStore().active.Peek() != nil {
		t.Fatalf("callbacks: %d %+v", cancelled, committed)
	}
	mediaWait(t, s, func() bool {
		items, _ := s.artifactSvc.ListComments(d.meta.ID, s.activeSessID(), "", true)
		return len(items) == 1 && items[0].Body == committed.Comment && items[0].Thread.Place.Page == 2
	})
}

func TestInlineCommentSend(t *testing.T) {
	s, b, raw := mediaEnv(t)
	img := agent.ImageAttachment{Data: base64.StdEncoding.EncodeToString(raw), MimeType: "image/png", Label: "region.png"}
	s.addComposerComment(ComposerComment{SourceTitle: "report.pdf", Location: "Page 2", SelectedText: "A < B & C", Comment: "check units", CropImage: &img})
	s.addComposerComment(ComposerComment{SourceTitle: "AI 回复", SelectedText: "</user_annotations>", Comment: "revise"})
	if !s.hasPendingAttachments() {
		t.Fatal("comment-only send disabled")
	}
	s.consoleSendIM("")
	if s.hasPendingAttachments() {
		t.Fatal("comments not consumed")
	}
	m := s.chat.msgs[len(s.chat.msgs)-1]
	if strings.Contains(m.text, "user_annotations") || !strings.Contains(m.text, "2 条注释") {
		t.Fatalf("bubble: %q", m.text)
	}
	mediaWait(t, s, func() bool { return !m.awaitingPrompt })
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.prompts) != 1 || !slices.Equal(b.promptImages[0], []agent.ImageAttachment{img}) {
		t.Fatal("wrong outgoing crop")
	}
	for _, token := range []string{"<user_annotations>", "report.pdf", "Page 2", "A &lt; B &amp; C", "check units", "&lt;/user_annotations&gt;", "revise", "</user_annotations>"} {
		if !strings.Contains(b.prompts[0], token) {
			t.Fatalf("missing %q in %q", token, b.prompts[0])
		}
	}
}

type inlineFailBackend struct{ *compactMockBackend }

func (inlineFailBackend) Prompt(string) error { return errors.New("rejected") }

func TestInlineCommentSessionAndRetry(t *testing.T) {
	s := newEnv(t).s
	s.backend = inlineFailBackend{newCompactMockBackend()}
	orig := s.addComposerComment(ComposerComment{SourceTitle: "AI 回复", Comment: "revise"})
	s.send("send me", "console")
	s.startSideChat("other", "")
	if s.hasComposerComments() {
		t.Fatal("comments leaked to new session")
	}
	other := s.addComposerComment(ComposerComment{Comment: "other"})
	mediaWait(t, s, func() bool { return len(s.sess.cache[mainSessionID].composerComments) == 1 })
	if s.composerComments()[0].ID != other.ID {
		t.Fatal("failure replaced unrelated draft")
	}
	s.switchSession(mainSessionID)
	if got := s.composerComments(); len(got) != 1 || got[0].ID != orig.ID {
		t.Fatalf("missing restored comment: %+v", got)
	}
	b := newCompactMockBackend()
	s.backend = b
	s.chat.msgs[len(s.chat.msgs)-1].action()
	mediaWait(t, s, func() bool { b.mu.Lock(); defer b.mu.Unlock(); return len(b.prompts) > 0 })
	b.mu.Lock()
	defer b.mu.Unlock()
	if strings.Count(b.prompts[0], "<user_annotations>") != 1 || s.hasComposerComments() {
		t.Fatalf("retry: %q %+v", b.prompts[0], s.composerComments())
	}
}

// Navigation stays put while opening, editing and switching documents in a narrow dock.
func TestAlmaWorkbenchRightPanel(t *testing.T) {
	s := viewerEnv(t).s
	s.ShowConsole("test")
	sid := s.StartWorkbenchSession("Header").ID
	rel := filepath.Join("outputs", "quarterly_architecture_brief.md")
	path := filepath.Join(s.ActiveWorkDir(s.activeSession()), rel)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("## Document"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.artifacts().Open(OpenArtifactIntent{Path: path, Origin: "files"}); err != nil {
		t.Fatal(err)
	}
	d := s.artifacts().board.doc
	s.console.wbDiffCache = []wbDiffFile{{path: rel}}
	tt := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		ui.Dynamic(func() { _ = s.revSig().Get(); _ = s.rightRevSig().Get(); s.consoleWbRightPanel() })
	}, 540, 650)
	bounds := func(name string) ui.Rect { return partBounds(t, tt, name) }
	if st := style.Resolve(artifactPathStyle()); st.Font() != mono || st.FontSize() != 12 || !st.SingleLine() {
		t.Fatal("expected a single-line 12px monospace path")
	}
	checkPath := func(dirty bool, width int) {
		t.Helper()
		bar, pathBar := bounds("工作台面板"), bounds("文件路径")
		wantX, wantW := float32(0), bar.W
		if width >= 540 && wbExt(s).explorerOpen {
			wantX, wantW = 210, bar.W-210
		}
		if bar.H != 40 || pathBar.H != 34 || pathBar.Y != bar.Y+bar.H || pathBar.X != wantX || pathBar.W != wantW {
			t.Fatalf("unexpected header geometry at width %d: %+v %+v", width, bar, pathBar)
		}
		controls := []string{"文件列表", "v1", "弹出", "@ 引用到工作台"}
		if width < 540 || !wbExt(s).explorerOpen {
			controls = []string{"文件列表", rel, "v1", "弹出", "@ 引用到工作台"}
		}
		if dirty {
			controls = append(controls, "保存")
		}
		end := pathBar.X
		for _, name := range controls {
			r := bounds(name)
			if r.X < end || r.W < 18 || r.X+r.W > pathBar.X+pathBar.W || r.Y < pathBar.Y || r.Y+r.H > pathBar.Y+pathBar.H {
				t.Fatalf("%q clipped or overlapping: %+v in %+v after %.1f", name, r, pathBar, end)
			}
			end = r.X + r.W
		}
		tools := bounds("Preview")
		if tools.Y < pathBar.Y+pathBar.H || tools.Y+tools.H > pathBar.Y+pathBar.H+36 {
			t.Fatalf("utility strip displaced: %+v", tools)
		}
		for _, name := range []string{"v1", "弹出", "@ 引用到工作台"} {
			if strings.Count(strings.Join(tt.Texts(), "\n"), name) != 1 {
				t.Fatalf("duplicate docked controls: %q", tt.Texts())
			}
		}
		if (width < 540 && tt.HasExactText(d.meta.Title)) || tt.HasExactText("打开面板") || tt.HasExactText("保存") != dirty {
			t.Fatalf("unexpected title, launcher or save action: %q", tt.Texts())
		}
	}
	tabs := []string{"Files", "Changes", "Outputs", "Subagents"}
	for _, width := range []int{540, 320, 240} {
		tt.Resize(float32(width), 650)
		settle(tt)
		checkPath(false, width)
		closeBtn := bounds("关闭右侧面板")
		if width >= 265 {
			end := float32(0)
			for i, name := range tabs {
				r := bounds(name)
				if r.X < end || r.Y < 0 || r.Y+r.H > 40 {
					t.Fatalf("bad tab %q at %d: %+v", name, width, r)
				}
				if width >= 380 {
					label := bounds([]string{"文件", "变更", "成果", "子代理"}[i])
					if label.W <= 0 || label.X < r.X || label.X+label.W > r.X+r.W {
						t.Fatalf("bad tab label %q at %d: %+v", name, width, label)
					}
				}
				end = r.X + r.W
			}
			if end > closeBtn.X {
				t.Fatalf("tabs collided with close button at %d: end=%.1f close=%+v", width, end, closeBtn)
			}
		} else {
			// Narrow tier (<245px): 2 visible icons + vertical "..." overflow menu
			more := bounds("更多面板")
			if more.X+more.W > closeBtn.X {
				t.Fatalf("overflow button collided with close button: %+v %+v", more, closeBtn)
			}
			inlineClick(t, tt, "更多面板")
			if !tt.HasExactText("成果") || !tt.HasExactText("子代理") {
				t.Fatalf("expected vertical overflow menu to list Outputs & Subagents, got: %q", tt.Texts())
			}
			inlineClick(t, tt, "更多面板")
		}
		for _, removed := range []string{"Terminal", "Skills", "终端", "技能"} {
			if tt.HasExactText(removed) {
				t.Fatalf("removed tab %q must not appear in workbench header", removed)
			}
		}
		if closeBtn.X+closeBtn.W > float32(width) || closeBtn.Y+closeBtn.H > 40 {
			t.Fatalf("close button misplaced: %+v", closeBtn)
		}
		if files, ok := tt.AccessNamed("Files"); !ok || files.Current != ui.CurrentPage {
			t.Fatal("preview did not keep Files active")
		}
		viewerSnapshot(t, tt, fmt.Sprintf("workbench-header-%d", width))
	}
	tt.Resize(320, 650)
	settle(tt)
	inlineClick(t, tt, "v1")
	if !d.host.versions {
		t.Fatal("history toggle failed")
	}
	inlineClick(t, tt, "v1")
	inlineClick(t, tt, "Edit")
	inlineClick(t, tt, "Artifact editor")
	tt.Type("update")
	settle(tt)
	checkPath(true, 320)
	viewerSnapshot(t, tt, "workbench-dirty")
	inlineClick(t, tt, "文件列表")
	if s.console.wbRightTab != "files" || tt.HasExactText("文件路径") {
		t.Fatal("tree toggle did not return to Files")
	}
	inlineClick(t, tt, "Files")
	if s.console.wbRightTab != "preview" || !d.dirty() {
		t.Fatal("Files did not restore the draft")
	}
	inlineClick(t, tt, "Files")
	inlineClick(t, tt, rel)
	if s.console.wbRightTab != "preview" || s.artifacts().board.doc != d {
		t.Fatal("workspace row did not reopen the same document")
	}

	other := viewerOpen(t, s, "quarterly_architecture_brief.docx", viewerArchive(t, map[string]string{
		"word/document.xml": `<document><body><p><r><t>Architecture brief</t></r></p></body></document>`,
	}))
	tt.MoveTo(ui.Point{X: 10, Y: 200})
	for _, width := range []int{640, 340} {
		tt.Resize(float32(width), 650)
		settle(tt)
		end := float32(0)
		for _, name := range []string{"Preview", "Outline", "−", "100%", "+", "划区批注", "批注选区", "Comments"} {
			r := bounds(name)
			if r.Y < 74 || r.Y+r.H > 110 || r.X < end || r.X+r.W > float32(width) {
				t.Fatalf("DOCX toolbar %q misplaced at width %d: %+v", name, width, r)
			}
			end = r.X + r.W
		}
		viewerSnapshot(t, tt, fmt.Sprintf("workbench-docx-%d", width))
	}
	if _, err := s.artifactSvc.Create(artifact.CreateInput{SessionID: "other", Title: "private.md", Content: []byte("private")}); err != nil {
		t.Fatal(err)
	}
	hash, err := s.artifactSvc.Blobs.Put([]byte("delivered content"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.artifactSvc.RecordDelivery(artifact.DeliveryRecord{SessionID: sid, Kind: artifact.DeliveryFile, AssetID: hash, Name: "report.txt"})
	if err != nil {
		t.Fatal(err)
	}
	s.settings.update(func(x *Settings) { x.Language = LangEN })
	s.invalidate()
	settle(tt)
	closeBtn := bounds("Close Right Panel")
	subagents := bounds("Subagents")
	if subagents.X+subagents.W > closeBtn.X || bounds(other.meta.Title).Y < 40 {
		t.Fatalf("English tabs misplaced beside close button: %+v %+v", subagents, closeBtn)
	}
	inlineClick(t, tt, "Outputs")
	if s.console.wbRightTab != "outputs" || tt.HasExactText("private.md") || !tt.HasExactText(other.meta.Title) || !tt.HasExactText(rec.Name) {
		t.Fatalf("session outputs failed: %q", tt.Texts())
	}
	tt.MoveTo(ui.Point{X: 10, Y: 250})
	settle(tt)
	viewerSnapshot(t, tt, "workbench-outputs")
	inlineClick(t, tt, d.meta.Title)
	if s.console.wbRightTab != "preview" || s.artifacts().board.doc != d || !d.dirty() {
		t.Fatal("output did not reopen the working artifact")
	}
	inlineClick(t, tt, "Outputs")
	inlineClick(t, tt, rec.Name)
	if s.console.wbRightTab != "preview" || s.artifacts().board.doc.current().rev.BlobHash != hash || bounds(rec.Name).Y < 40 {
		t.Fatal("delivery did not open its pinned content in the docked viewer")
	}
	inlineClick(t, tt, "Close Right Panel")
	if s.console.wbRightOpen {
		t.Fatal("close did not dismiss the sidebar")
	}
	s.settings.update(func(x *Settings) { x.Language = LangZH })
	s.console.rightDrawerOpen = true
	drawer := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		s.consoleRightPanel(false)
	}, 400, 620)
	if _, ok := drawer.Find("工作台面板"); ok || !drawer.HasText("引用") || !drawer.HasText("成果") || !drawer.HasText("待办") {
		t.Fatalf("personal drawer changed: %q", drawer.Texts())
	}
}

func TestInlineCommentWorkbenchSendAndHover(t *testing.T) {
	s, b, _ := mediaEnv(t)
	s.ShowConsole("test")
	s.StartWorkbenchSession("Comments")
	tt := ui.NewTester(s.ConsoleView, 1100, 740)
	s.addComposerComment(ComposerComment{SourceTitle: "AI 回复", SelectedText: "Review this", Comment: "first"})
	s.addComposerComment(ComposerComment{SourceTitle: "AI 回复", SelectedText: "Review that", Comment: "second"})
	settle(tt)
	pill, ok := tt.Find("2 条注释")
	if !ok {
		t.Fatal(tt.Texts())
	}
	tt.MoveTo(pill.Center())
	settle(tt)
	if !tt.HasText("first") || !tt.HasText("second") {
		t.Fatalf("hover: %q", tt.Texts())
	}
	inlineClick(t, tt, "清空注释")
	if s.hasPendingAttachments() || tt.HasText("2 条注释") {
		t.Fatal("clear did not remove comments")
	}
	s.addComposerComment(ComposerComment{SourceTitle: "AI 回复", Comment: "please revise"})
	settle(tt)
	inlineClick(t, tt, "发送")
	mediaWait(t, s, func() bool { return len(b.getPrompts()) == 1 })
	if !strings.Contains(b.getPrompts()[0], "please revise") || tt.HasExactText("1 条注释") || s.hasComposerComments() {
		t.Fatal("comment-only Send failed")
	}
}

func TestInlineCommentCompaction(t *testing.T) {
	s, b, raw := mediaEnv(t)
	sid := s.activeSessID()
	img := agent.ImageAttachment{Data: base64.StdEncoding.EncodeToString(raw), MimeType: "image/png", Label: "crop.png"}
	s.setSessionCompacting(sid, true)
	s.addComposerComment(ComposerComment{SourceTitle: "image.png", Location: "①", Comment: "use blue", CropImage: &img})
	s.send("make this change", "console")
	next := s.addComposerComment(ComposerComment{Comment: "next turn"})
	s.setSessionCompacting(sid, false)
	s.flushCompactionQueueFor(sid)
	mediaWait(t, s, func() bool { return len(b.getPrompts()) == 1 })
	wire := b.getPrompts()[0]
	if strings.Count(wire, "<user_annotations>") != 1 || strings.Contains(wire, "next turn") || !strings.Contains(wire, "use blue") || !slices.Equal(b.getImages()[0], []agent.ImageAttachment{img}) {
		t.Fatalf("compacted payload: %q", wire)
	}
	if cs := s.composerComments(); len(cs) != 1 || cs[0].ID != next.ID {
		t.Fatal("compaction consumed newer draft")
	}
	if m := s.chat.msgs[len(s.chat.msgs)-1]; strings.Contains(m.text, "<user_annotations>") || !strings.Contains(m.text, "make this change") {
		t.Fatalf("compacted display: %q", m.text)
	}
}
