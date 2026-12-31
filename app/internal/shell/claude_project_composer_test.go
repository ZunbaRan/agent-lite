package shell

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/mcpserver"
	"agentlite/internal/sandbox"
)

type cockpitEnv struct {
	*env
	ct        *ui.Tester
	slug      string
	coordID   string
	spawned   map[string]*mockRichBackend
	mu        *sync.Mutex
	img, file string
}

// newCockpitEnv opens the cockpit of a new project, with an image and a text
// file at hand and an empty clipboard.
func newCockpitEnv(t *testing.T) *cockpitEnv {
	t.Helper()
	e, _, spawned, mu := setupRichShell(t)
	files, img, txt := clipboardReadFiles, clipboardReadImage, clipboardReadText
	t.Cleanup(func() { clipboardReadFiles, clipboardReadImage, clipboardReadText = files, img, txt })
	clipboardReadFiles = func() ([]string, error) { return nil, nil }
	clipboardReadImage = func() []byte { return nil }
	clipboardReadText = func() string { return "" }

	p, err := e.s.mem.CreateProjectSpace("cockpit", "Cockpit", "general", "goal")
	if err != nil {
		t.Fatal(err)
	}
	c := &cockpitEnv{env: e, slug: p.ID, spawned: spawned, mu: mu}
	c.coordID = e.s.EnsureProjectCoordinatorSession(p.ID).ID
	dir := t.TempDir()
	c.img, c.file = filepath.Join(dir, "shot.png"), filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(c.img, testPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.file, []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.s.ShowConsole("test")
	e.s.console.activeProjectID = p.ID
	e.s.consoleSwitchView(cViewProjectDetail)
	e.s.console.activeProjectID, e.s.console.projectDetailTab = p.ID, "cockpit"
	c.ct = ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(c.ct)
	return c
}

func (c *cockpitEnv) threads(t *testing.T) []mcpserver.ProjectThreadItem {
	t.Helper()
	l, err := c.s.ListProjectThreads(context.Background(), c.coordID, c.slug, true)
	if err != nil {
		t.Fatal(err)
	}
	var out []mcpserver.ProjectThreadItem
	for _, b := range [][]mcpserver.ProjectThreadItem{l.Waiting, l.Working, l.Idle, l.Resolved} {
		out = append(out, b...)
	}
	return out
}

// received waits for the prompt containing text to reach sessID's backend and
// returns it with the number of its images.
func (c *cockpitEnv) received(t *testing.T, sessID, text string) (wire string, images int) {
	t.Helper()
	waitUntil(t, 5*time.Second, func() bool {
		c.s.runQueued()
		c.mu.Lock()
		b := c.spawned[sessID]
		c.mu.Unlock()
		if b == nil {
			return false
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, p := range append(append([]string(nil), b.prompts...), b.followUps...) {
			if strings.Contains(p, text) {
				wire = p
			}
		}
		for _, imgs := range append(append(b.promptImgs[:0:0], b.promptImgs...), b.followUpImgs...) {
			images = max(images, len(imgs))
		}
		return wire != ""
	}, "prompt "+text)
	return wire, images
}

func testPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 64, 48))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCockpitBtwMode(t *testing.T) {
	c := newCockpitEnv(t)
	st := cpUI(c.s)
	click := func(label string) {
		t.Helper()
		if err := c.ct.Click(label); err != nil {
			t.Fatalf("click %q: %v", label, err)
		}
		settle(c.ct)
	}

	click("/btw")
	if !st.coordBtwMode[c.slug] || !st.coordFocusSig.Peek() {
		t.Fatalf("the chip must turn the mode on (%v) and focus the composer (%v)", st.coordBtwMode[c.slug], st.coordFocusSig.Peek())
	}
	if !c.ct.HasText("↗ 拆子线程 · /btw ×") || !c.ct.HasText("派发子线程") {
		t.Fatalf("the mode doesn't show: %v", c.ct.Texts())
	}

	// Escape leaves, and so does Backspace, but only in an empty composer.
	c.ct.Key(0, ui.KeyEscape)
	settle(c.ct)
	if st.coordBtwMode[c.slug] {
		t.Fatal("Escape kept the mode on")
	}
	click("/btw")
	c.ct.Type("x")
	c.ct.Key(0, ui.KeyBackspace)
	settle(c.ct)
	if !st.coordBtwMode[c.slug] {
		t.Fatal("Backspace left the mode while it had text to delete")
	}
	c.ct.Key(0, ui.KeyBackspace)
	settle(c.ct)
	if st.coordBtwMode[c.slug] {
		t.Fatal("Backspace in the empty composer kept the mode on")
	}

	// Enter spins the text off, once, whatever the Coordinator is doing.
	click("/btw")
	c.ct.Type("整理竞品清单")
	c.ct.Key(0, ui.KeyEnter)
	settle(c.ct)
	ths := c.threads(t)
	if len(ths) != 1 {
		t.Fatalf("want one thread, got %+v", ths)
	}
	if st.coordBtwMode[c.slug] || st.coordDrafts[c.slug] != "" {
		t.Fatalf("mode or draft left behind: %v %q", st.coordBtwMode[c.slug], st.coordDrafts[c.slug])
	}
	c.received(t, ths[0].SessionID, "整理竞品清单")

	// The typed command still works, and alone it turns the mode on.
	c.ct.Type("/btw 第二件事")
	c.ct.Key(0, ui.KeyEnter)
	settle(c.ct)
	if n := len(c.threads(t)); n != 2 {
		t.Fatalf("typed /btw: %d threads", n)
	}
	c.ct.Type("/btw")
	c.ct.Key(0, ui.KeyEnter)
	settle(c.ct)
	if !st.coordBtwMode[c.slug] || !st.coordFocusSig.Peek() || len(c.threads(t)) != 2 {
		t.Fatal("/btw alone must turn the mode on and spawn nothing")
	}
}

func TestCockpitBtwErrorKeepsTheDraft(t *testing.T) {
	c := newCockpitEnv(t)
	// Queued while this Mac is off, images are saved as files; this one can't be.
	if _, err := c.s.UpdateClaudeProjectConfig(c.slug, func(cfg *ClaudeProjectConfig) {
		cfg.Environment.LocalComputerEnabled = false
	}); err != nil {
		t.Fatal(err)
	}
	c.s.AttachPathsForSession(c.coordID, []string{c.img, c.file})
	pending, _ := c.s.pendingAttachments(c.coordID)
	pending[0].Data = "not base64!"
	settle(c.ct)
	if err := c.ct.Click("/btw"); err != nil {
		t.Fatal(err)
	}
	settle(c.ct)
	c.ct.Type("看看这个文件")
	c.ct.Key(0, ui.KeyEnter)
	settle(c.ct)
	st := cpUI(c.s)
	imgs, files := c.s.pendingAttachments(c.coordID)
	if len(c.threads(t)) != 0 || !st.coordBtwMode[c.slug] || st.coordDrafts[c.slug] != "看看这个文件" || len(imgs) != 1 || len(files) != 1 {
		t.Fatalf("after an error: threads=%d mode=%v draft=%q images=%d files=%v", len(c.threads(t)), st.coordBtwMode[c.slug], st.coordDrafts[c.slug], len(imgs), files)
	}
}

func TestCockpitComposerDeliversAttachments(t *testing.T) {
	c := newCockpitEnv(t)
	th, err := c.s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
		ProjectID: c.slug, Title: "Side", Prompt: "start", Target: ProjTargetLocal,
	})
	if err != nil {
		t.Fatal(err)
	}
	clipboardReadFiles = func() ([]string, error) { return []string{c.img, c.file}, nil }
	if !c.s.TryPasteComposerAttachmentForSession(c.coordID, "") {
		t.Fatal("pasted files were not taken")
	}
	clipboardReadFiles = func() ([]string, error) { return nil, nil }

	// They wait in that composer alone.
	if imgs, files := c.s.pendingAttachments(c.coordID); len(imgs) != 1 || len(files) != 1 {
		t.Fatalf("pending: %d images, %v", len(imgs), files)
	}
	for _, id := range []string{th.SessionID, c.s.DraftSessionID()} {
		if imgs, files := c.s.pendingAttachments(id); len(imgs)+len(files) != 0 {
			t.Fatalf("attachments leaked into %s", id)
		}
	}
	c.s.invalidate()
	settle(c.ct)
	if !c.ct.HasText("notes.txt") {
		t.Fatalf("no strip: %v", c.ct.Texts())
	}

	// A message that isn't the composer's leaves them alone.
	if err := c.s.SendToProjectCoordinator(c.slug, "来自按钮", false); err != nil {
		t.Fatal(err)
	}
	if imgs, _ := c.s.pendingAttachments(c.coordID); len(imgs) != 1 {
		t.Fatal("another message drained the composer's attachments")
	}
	c.received(t, c.coordID, "来自按钮")
	settle(c.ct)

	if err := c.ct.Click("/btw"); err != nil { // focuses the composer
		t.Fatal(err)
	}
	settle(c.ct)
	c.ct.Key(0, ui.KeyEscape)
	settle(c.ct)
	c.ct.Type("看附件")
	c.ct.Key(0, ui.KeyEnter)
	settle(c.ct)
	wire, images := c.received(t, c.coordID, "看附件")
	if images != 1 || !strings.Contains(wire, c.file) {
		t.Fatalf("delivered %d images, wire:\n%s", images, wire)
	}
	if imgs, files := c.s.pendingAttachments(c.coordID); len(imgs)+len(files) != 0 {
		t.Fatal("sent attachments are still pending")
	}
	var shown *message
	for _, m := range c.s.sess.cache[c.coordID].msgs {
		if m.role == roleUser && m.text == "看附件" {
			shown = m
		}
	}
	if shown == nil || len(shown.parts) != 2 {
		t.Fatalf("the bubble doesn't show the attachments: %+v", shown)
	}

	// The thread's composer, too.
	c.s.AttachPathsForSession(th.SessionID, []string{c.img})
	imgs, files := c.s.pendingAttachments(th.SessionID)
	if !c.s.sendMediaToThreadFromUI(c.slug, th.SessionID, "看图", promptMedia{imgs, files}) {
		t.Fatal("reply refused")
	}
	if _, images := c.received(t, th.SessionID, "看图"); images != 1 {
		t.Fatalf("the thread got %d images", images)
	}
}

func TestCloudSessionRefusesAttachments(t *testing.T) {
	c := newCockpitEnv(t)
	c.s.sess.records = append(c.s.sess.records, SessionRecord{ID: "srv", Kind: "workbench", Home: control.HomeServer})
	raw := testPNG(t)
	clipboardReadImage = func() []byte { return raw }
	if !c.s.TryPasteComposerAttachmentForSession("srv", "") {
		t.Fatal("the paste must be used up by the refusal")
	}
	c.s.AttachPathsForSession("srv", []string{c.img, c.file})
	if imgs, files := c.s.pendingAttachments("srv"); len(imgs)+len(files) != 0 {
		t.Fatal("a cloud session took attachments")
	}
	if c.s.TryPasteComposerAttachmentForSession("srv", "just text") {
		t.Fatal("plain text must paste as usual")
	}
}

func TestOfflineThreadKeepsAttachments(t *testing.T) {
	c := newCockpitEnv(t)
	if _, err := c.s.UpdateClaudeProjectConfig(c.slug, func(cfg *ClaudeProjectConfig) {
		cfg.Environment.LocalComputerEnabled = false
	}); err != nil {
		t.Fatal(err)
	}
	c.s.AttachPathsForSession(c.coordID, []string{c.img})
	imgs, _ := c.s.pendingAttachments(c.coordID)
	imgs[0].FilePath = "" // as if pasted
	th, err := c.s.spawnProjectThread(mcpserver.ProjectThreadSpawnRequest{
		ProjectID: c.slug, Title: "Later", Prompt: "稍后看图", Target: ProjTargetLocal,
	}, promptMedia{imgs: imgs, files: []string{c.file}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.s.UpdateClaudeProjectConfig(c.slug, func(cfg *ClaudeProjectConfig) {
		cfg.Environment.LocalComputerEnabled = true
	}); err != nil {
		t.Fatal(err)
	}
	c.s.ResumeQueuedLocalProjectThreads(c.slug)
	wire, _ := c.received(t, th.SessionID, "稍后看图")
	if !strings.Contains(wire, c.file) || !strings.Contains(wire, "image-1") {
		t.Fatalf("the queue lost the attachments:\n%s", wire)
	}
}

func TestCockpitCoordinatorControls(t *testing.T) {
	c := newCockpitEnv(t)
	click := func(label string) {
		t.Helper()
		if err := c.ct.Click(label); err != nil {
			t.Fatalf("click %q: %v\n%v", label, err, c.ct.Texts())
		}
		settle(c.ct)
	}
	click("执行权限：安全自动")
	click("Full Access · 本机操作不再询问，仅拦截灾难性命令")
	if mode, _ := c.s.EffectiveSessionPermission(c.coordID); mode != sandbox.ModeFull {
		t.Fatalf("Coordinator: %s", mode)
	}

	rec := c.s.sessionByID(c.coordID)
	model, think := c.s.EffectiveSessionModelThinking(c.coordID)
	other := "deepseek-v4-pro"
	if model == other {
		other = "deepseek-v4-flash"
	}
	click(model + " · " + think)
	click(other)
	if got, _ := c.s.EffectiveSessionModelThinking(c.coordID); got != other {
		t.Fatalf("model: got %s want %s (%+v)", got, other, rec)
	}

	// A tool call of the Coordinator waits for an answer in Main Chat.
	cf := &confirmCard{req: mcpserver.ConfirmRequest{Title: "运行命令 make deploy", Verb: "执行"}, answer: make(chan bool, 1)}
	st := c.s.sess.cache[c.coordID]
	if st == nil {
		st = &cachedChatState{}
		c.s.sess.cache[c.coordID] = st
	}
	st.msgs = append(st.msgs, &message{id: c.s.nextMsgID(), role: roleCard, confirm: cf})
	c.s.invalidate()
	settle(c.ct)
	if !strings.Contains(strings.Join(c.ct.Texts(), "|"), "make deploy") {
		t.Fatalf("no approval card in Main Chat: %v", c.ct.Texts())
	}
	click("审阅并确认")
	click("确认并执行")
	select {
	case ok := <-cf.answer:
		if !ok {
			t.Fatal("approved, but the call was refused")
		}
	default:
		t.Fatalf("the approval didn't reach the call: %v", c.ct.Texts())
	}
}

// The cockpit is rebuilt whenever any session makes progress; typing goes on.
func TestCockpitComposerKeepsFocusOverRebuilds(t *testing.T) {
	c := newCockpitEnv(t)
	st := cpUI(c.s)
	th, err := c.s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
		ProjectID: c.slug, Title: "Side", Prompt: "start", Target: ProjTargetLocal,
	})
	if err != nil {
		t.Fatal(err)
	}
	st.rightTab, st.openThreadID = "threads", th.SessionID
	c.s.invalidate()
	settle(c.ct)
	for _, x := range []struct {
		field string
		draft func() string
	}{
		{"在此子线程回复（例如 approve / 修改建议）…", func() string { return st.subDrafts[th.SessionID] }},
		{"向项目主控提问或交代任务（支持一次发多条链接拆多线程、/btw 顺手派单、/fork 分叉）…", func() string { return st.coordDrafts[c.slug] }},
	} {
		if err := c.ct.Click(x.field); err != nil {
			t.Fatal(err)
		}
		c.ct.Type("ac")
		c.ct.Key(0, ui.KeyLeft)
		c.s.invalidate()
		settle(c.ct)
		c.ct.Type("b")
		if got := x.draft(); got != "abc" {
			t.Fatalf("typed a rebuild apart: %q", got)
		}
	}
}
