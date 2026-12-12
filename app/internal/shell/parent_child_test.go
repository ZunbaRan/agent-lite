package shell

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// mockRichBackend implements Backend, SessionController, SessionTreeController,
// SteeringController, and HookController for deterministic parent-child,
// fork/rewind, queue/steer, and hook tests.
type mockRichBackend struct {
	mu sync.Mutex

	id     string
	dir    string
	status agent.Status
	ev     chan agent.Event
	closed bool

	prompts      []string
	promptImgs   [][]agent.ImageAttachment
	steers       []string
	steerImgs    [][]agent.ImageAttachment
	followUps    []string
	followUpImgs [][]agent.ImageAttachment

	abortCount    int
	setModelCalls [][2]string
	switchedPaths []string
	forkCalls     [][2]string // {targetEntryID, name}
	rewindCalls   []string
	sessionFile   string
	leafEntryID   string
	sessionMsgs   []agent.SessionMessage
	lastTurnHooks []agent.HookExecution
}

func newMockRichBackend(id, dir string) *mockRichBackend {
	return &mockRichBackend{
		id:     id,
		dir:    dir,
		status: agent.Ready,
		ev:     make(chan agent.Event, 32),
	}
}

func (b *mockRichBackend) Prompt(text string) error {
	b.mu.Lock()
	b.prompts = append(b.prompts, text)
	b.mu.Unlock()
	return nil
}

func (b *mockRichBackend) Abort() error {
	b.mu.Lock()
	b.abortCount++
	b.mu.Unlock()
	return nil
}

func (b *mockRichBackend) NewSession() error { return nil }

func (b *mockRichBackend) SetModel(model, thinking string) error {
	b.mu.Lock()
	b.setModelCalls = append(b.setModelCalls, [2]string{model, thinking})
	b.mu.Unlock()
	return nil
}

func (b *mockRichBackend) Events() <-chan agent.Event { return b.ev }

func (b *mockRichBackend) Status() agent.Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

func (b *mockRichBackend) Restart() error { return nil }

func (b *mockRichBackend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		b.closed = true
		close(b.ev)
	}
	return nil
}

// SessionController
func (b *mockRichBackend) CurrentSessionFile() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sessionFile
}

func (b *mockRichBackend) SwitchSession(sessionPath string) ([]agent.SessionMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.switchedPaths = append(b.switchedPaths, sessionPath)
	b.sessionFile = sessionPath
	return append([]agent.SessionMessage(nil), b.sessionMsgs...), nil
}

func (b *mockRichBackend) NewSessionFile(name string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := filepath.Join(b.dir, fmt.Sprintf("%s-%d.jsonl", b.id, len(b.switchedPaths)+1))
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte("{}\n"), 0o600)
	b.sessionFile = p
	return p, nil
}

func (b *mockRichBackend) SetSessionName(name string) {}

func (b *mockRichBackend) SessionMessages() []agent.SessionMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]agent.SessionMessage(nil), b.sessionMsgs...)
}

func (b *mockRichBackend) Compact(customInstructions string) error { return nil }

// SessionTreeController
func (b *mockRichBackend) ForkSessionAt(targetEntryID, name string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forkCalls = append(b.forkCalls, [2]string{targetEntryID, name})
	p := filepath.Join(b.dir, fmt.Sprintf("fork-%s-%d.jsonl", b.id, len(b.forkCalls)))
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte(fmt.Sprintf("{\"fork_of\":%q,\"entry\":%q}\n", b.id, targetEntryID)), 0o600)
	return p, nil
}

func (b *mockRichBackend) RewindSessionTo(beforeEntryID string) ([]agent.SessionMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rewindCalls = append(b.rewindCalls, beforeEntryID)
	var kept []agent.SessionMessage
	for _, m := range b.sessionMsgs {
		if m.EntryID == beforeEntryID {
			break
		}
		kept = append(kept, m)
	}
	b.sessionMsgs = kept
	return kept, nil
}

func (b *mockRichBackend) CurrentLeafEntryID() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.leafEntryID
}

// SteeringController
func (b *mockRichBackend) Steer(text string, images []agent.ImageAttachment) error {
	b.mu.Lock()
	b.steers = append(b.steers, text)
	b.steerImgs = append(b.steerImgs, append([]agent.ImageAttachment(nil), images...))
	b.mu.Unlock()
	return nil
}

func (b *mockRichBackend) FollowUp(text string, images []agent.ImageAttachment) error {
	b.mu.Lock()
	b.followUps = append(b.followUps, text)
	b.followUpImgs = append(b.followUpImgs, append([]agent.ImageAttachment(nil), images...))
	b.mu.Unlock()
	return nil
}

func (b *mockRichBackend) PromptWithImages(text string, images []agent.ImageAttachment) error {
	b.mu.Lock()
	b.prompts = append(b.prompts, text)
	b.promptImgs = append(b.promptImgs, append([]agent.ImageAttachment(nil), images...))
	b.mu.Unlock()
	return nil
}

// HookController
func (b *mockRichBackend) LastTurnHooks() []agent.HookExecution {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]agent.HookExecution(nil), b.lastTurnHooks...)
}

func (b *mockRichBackend) HookConfigPath() string {
	return filepath.Join(b.dir, "hooks.json")
}

func setupRichShell(t *testing.T) (*env, *mockRichBackend, map[string]*mockRichBackend, *sync.Mutex) {
	t.Helper()
	theme.SetSkin(theme.SkinPaper)
	t.Cleanup(func() { theme.SetSkin(theme.SkinPaper) })

	e := newEnv(t)
	tmp := t.TempDir()
	e.s.mem = memory.Open(filepath.Join(tmp, "ws"))
	e.s.agentDir = filepath.Join(tmp, "agent")
	mainB := newMockRichBackend("main", filepath.Join(tmp, "sessions"))
	e.s.backend = mainB

	var mu sync.Mutex
	spawned := map[string]*mockRichBackend{}
	e.s.backendFactory = func(sessID, sDir, sBGDir string) (agent.Backend, error) {
		mu.Lock()
		defer mu.Unlock()
		b := newMockRichBackend(sessID, filepath.Join(tmp, "sessions"))
		spawned[sessID] = b
		return b, nil
	}
	t.Cleanup(func() {
		e.s.closeAllSessionRuntimes()
		_ = mainB.Close()
	})
	return e, mainB, spawned, &mu
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", msg)
}

func TestSideTaskParentChildLifecycle(t *testing.T) {
	e, mainB, spawned, mu := setupRichShell(t)
	e.s.ShowConsole("test")
	e.s.addMsg(&message{role: roleUser, text: "父会话原消息", done: true, entryID: "e-p1"})
	e.s.addMsg(&message{role: roleAgent, text: "父会话原回复", done: true, entryID: "e-p2"})

	// 1. Create Side Task from Main Chat -> calls ForkSessionAt on parent & SwitchSession on child
	child, err := e.s.StartSideTask(mainSessionID, "排查 KV-Cache")
	if err != nil {
		t.Fatalf("StartSideTask: %v", err)
	}
	if child.ParentID != mainSessionID || child.RelationKind != "side_task" {
		t.Fatalf("unexpected child relation: %+v", child)
	}
	if !e.s.console.sideTaskPaneOpen || e.s.console.activeSideTaskID != child.ID {
		t.Fatalf("expected side task pane open on %s, got open=%v active=%q", child.ID, e.s.console.sideTaskPaneOpen, e.s.console.activeSideTaskID)
	}

	mainB.mu.Lock()
	if len(mainB.forkCalls) != 1 || mainB.forkCalls[0][0] != "" || mainB.forkCalls[0][1] != "排查 KV-Cache" {
		mainB.mu.Unlock()
		t.Fatalf("expected parent ForkSessionAt(\"\", \"排查 KV-Cache\"), got %+v", mainB.forkCalls)
	}
	mainB.mu.Unlock()

	mu.Lock()
	childB := spawned[child.ID]
	mu.Unlock()
	if childB == nil {
		t.Fatalf("expected dedicated backend spawned for side task %s", child.ID)
	}
	childB.mu.Lock()
	if len(childB.switchedPaths) != 1 || childB.switchedPaths[0] != child.SessionFile {
		childB.mu.Unlock()
		t.Fatalf("expected child backend SwitchSession(%q), got %+v", child.SessionFile, childB.switchedPaths)
	}
	childB.mu.Unlock()

	// 2. Enforce 1-level depth limit: spawning Side Task from a Side Task must fail
	if _, err := e.s.StartSideTask(child.ID, "禁止嵌套"); !errors.Is(err, ErrSideTaskDepthLimit) {
		t.Fatalf("expected ErrSideTaskDepthLimit, got %v", err)
	}

	// 3. Side Tasks MUST be filtered out of left sidebar lists
	for _, r := range e.s.sideSessions() {
		if r.ID == child.ID {
			t.Fatalf("sideSessions() must filter out side_task %s", child.ID)
		}
	}
	for _, r := range e.s.regularSideSessions() {
		if r.ID == child.ID {
			t.Fatalf("regularSideSessions() must filter out side_task %s", child.ID)
		}
	}
	for _, r := range e.s.workbenchSessions() {
		if r.ID == child.ID {
			t.Fatalf("workbenchSessions() must filter out side_task %s", child.ID)
		}
	}

	// 4. SendSideTaskPrompt updates child cache & backend without clobbering parent s.chat.msgs
	parentLenBefore := len(e.s.chat.msgs)
	e.s.SendSideTaskPrompt(child.ID, "分析一下前缀缓存")
	waitUntil(t, 2*time.Second, func() bool {
		childB.mu.Lock()
		defer childB.mu.Unlock()
		return len(childB.prompts) == 1
	}, "side task first prompt")

	childB.mu.Lock()
	firstWire := childB.prompts[0]
	childB.mu.Unlock()
	if !strings.Contains(firstWire, "[side_task_scope:") {
		t.Fatalf("expected [side_task_scope] tail note on first side task turn, got %q", firstWire)
	}
	if len(e.s.chat.msgs) != parentLenBefore {
		t.Fatalf("parent s.chat.msgs was clobbered: got %d want %d", len(e.s.chat.msgs), parentLenBefore)
	}

	// Simulate child reply arriving in background cache (with EntryID & Hooks)
	childB.mu.Lock()
	childB.lastTurnHooks = []agent.HookExecution{{Event: "PostToolUse", Name: "check-cache", DurationMs: 12}}
	childB.mu.Unlock()
	e.s.applySessionEvent(child.ID, agent.Event{Kind: agent.TextDelta, Text: "KV-Cache 命中率为 96%。"})
	e.s.applySessionEvent(child.ID, agent.Event{Kind: agent.TurnDone, EntryID: "e-st-1"})

	if len(e.s.chat.msgs) != parentLenBefore {
		t.Fatalf("child TurnDone clobbered parent messages")
	}
	st := e.s.sess.cache[child.ID]
	if st == nil || len(st.msgs) < 2 {
		t.Fatalf("expected child cache to hold user + agent messages, got %+v", st)
	}
	lastChildMsg := st.msgs[len(st.msgs)-1]
	if lastChildMsg.entryID != "e-st-1" || len(lastChildMsg.hooks) != 1 {
		t.Fatalf("expected child entryID=e-st-1 and 1 hook, got entryID=%q hooks=%+v", lastChildMsg.entryID, lastChildMsg.hooks)
	}

	// Render Side Task Split Pane headlessly
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"侧边子会话", "排查 KV-Cache", "KV-Cache 命中率为 96%", "引用回主输入框", "升级为独立会话", "清理"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Side Task Split Pane missing %q in: %s", want, joined)
		}
	}

	// 5. Quote back to parent -> attaches numbered pill & prepends on next parent send
	e.s.QuoteSideTaskToParent(child.ID, "KV-Cache 命中率为 96%。")
	if e.s.console.sideTaskPaneOpen {
		t.Fatalf("expected side task pane tucked after QuoteSideTaskToParent")
	}
	if len(e.s.chat.sideTaskAnnotations) != 1 {
		t.Fatalf("expected 1 sideTaskAnnotation, got %+v", e.s.chat.sideTaskAnnotations)
	}
	e.s.send("请继续主任务", "console")
	waitUntil(t, 2*time.Second, func() bool {
		mainB.mu.Lock()
		defer mainB.mu.Unlock()
		return len(mainB.prompts) == 1
	}, "parent prompt with side task reference")
	mainB.mu.Lock()
	parentWire := mainB.prompts[0]
	mainB.mu.Unlock()
	if !strings.Contains(parentWire, "[Side Task Reference #1: 排查 KV-Cache]\nKV-Cache 命中率为 96%。") {
		t.Fatalf("expected Side Task Reference header in parent prompt, got %q", parentWire)
	}
	if len(e.s.chat.sideTaskAnnotations) != 0 {
		t.Fatalf("expected sideTaskAnnotations cleared after send")
	}
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	// 6. Promote a second Side Task to independent Workbench session
	child2, err := e.s.StartSideTask(mainSessionID, "升级测试支线")
	if err != nil {
		t.Fatalf("StartSideTask child2: %v", err)
	}
	e.s.PromoteSideTaskToSession(child2.ID)
	promoted := e.s.sessionByID(child2.ID)
	if promoted == nil || promoted.Kind != "workbench" || promoted.ParentID != "" || promoted.RelationKind != "" {
		t.Fatalf("expected promoted workbench session, got %+v", promoted)
	}
	if e.s.sess.activeID != child2.ID {
		t.Fatalf("expected active session switched to promoted %s, got %s", child2.ID, e.s.sess.activeID)
	}
	foundInWB := false
	for _, wb := range e.s.workbenchSessions() {
		if wb.ID == child2.ID {
			foundInWB = true
			break
		}
	}
	if !foundInWB {
		t.Fatalf("expected promoted session to appear in workbenchSessions()")
	}

	// 7. CleanupSideTask closes dedicated runtime and removes record & cache
	e.s.CleanupSideTask(child.ID)
	if e.s.sessionByID(child.ID) != nil {
		t.Fatalf("expected cleaned-up side task removed from records")
	}
	if _, exists := e.s.sess.cache[child.ID]; exists {
		t.Fatalf("expected cleaned-up side task removed from cache")
	}
	waitUntil(t, 2*time.Second, func() bool {
		childB.mu.Lock()
		defer childB.mu.Unlock()
		return childB.closed
	}, "child backend Close()")
}

func TestTrueBackendForkAndRewind(t *testing.T) {
	e, _, spawned, mu := setupRichShell(t)
	e.s.ShowConsole("test")
	wb := e.s.StartWorkbenchSession("架构评审")
	if rec := e.s.sessionByID(wb.ID); rec != nil {
		rec.Model = "deepseek-v4-pro"
		rec.Thinking = "high"
		rec.PermissionMode = "ask"
	}

	mu.Lock()
	parentB := spawned[wb.ID]
	mu.Unlock()
	if parentB == nil {
		t.Fatalf("expected dedicated workbench backend")
	}
	parentB.mu.Lock()
	parentB.sessionMsgs = []agent.SessionMessage{
		{EntryID: "e-u1", Role: "user", Text: "第一轮问题"},
		{EntryID: "e-a1", Role: "assistant", Text: "第一轮答复"},
		{EntryID: "e-u2", Role: "user", Text: "第二轮问题"},
		{EntryID: "e-a2", Role: "assistant", Text: "第二轮答复"},
	}
	parentB.mu.Unlock()

	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "第一轮问题", done: true, entryID: "e-u1"},
		{id: 2, role: roleAgent, text: "第一轮答复", done: true, entryID: "e-a1"},
		{id: 3, role: roleUser, text: "第二轮问题", done: true, entryID: "e-u2"},
		{id: 4, role: roleAgent, text: "第二轮答复", done: true, entryID: "e-a2"},
	}
	e.s.chat.next = 4

	// 1. True Backend Fork at message #2 (entryID "e-a1")
	e.s.wbForkAtMessage(2)
	forkRec := e.s.activeSession()
	if forkRec == nil || forkRec.ID == wb.ID {
		t.Fatalf("expected active session switched to new fork, got %+v", forkRec)
	}
	if forkRec.ParentID != wb.ID || forkRec.RelationKind != "fork" || forkRec.ForkedFromEntryID != "e-a1" || forkRec.ForkedFromTitle != "架构评审" {
		t.Fatalf("unexpected fork metadata: %+v", forkRec)
	}
	if forkRec.Model != "deepseek-v4-pro" || forkRec.Thinking != "high" || forkRec.PermissionMode != "ask" {
		t.Fatalf("expected fork to inherit model/thinking/permission, got %+v", forkRec)
	}
	if forkRec.SessionFile == "" {
		t.Fatalf("expected fork SessionFile populated from ForkSessionAt")
	}

	parentB.mu.Lock()
	if len(parentB.forkCalls) != 1 || parentB.forkCalls[0][0] != "e-a1" {
		parentB.mu.Unlock()
		t.Fatalf("expected parent ForkSessionAt(\"e-a1\", ...), got %+v", parentB.forkCalls)
	}
	parentB.mu.Unlock()

	mu.Lock()
	forkB := spawned[forkRec.ID]
	mu.Unlock()
	if forkB == nil {
		t.Fatalf("expected dedicated backend initialized for fork %s", forkRec.ID)
	}
	forkB.mu.Lock()
	if len(forkB.switchedPaths) != 1 || forkB.switchedPaths[0] != forkRec.SessionFile {
		forkB.mu.Unlock()
		t.Fatalf("expected fork backend SwitchSession(%q), got %+v", forkRec.SessionFile, forkB.switchedPaths)
	}
	forkB.mu.Unlock()

	// Verify Fork provenance divider renders in Workbench UI
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	if joined := strings.Join(ct.Texts(), " | "); !strings.Contains(joined, "↳ 分叉自「架构评审」") {
		t.Fatalf("expected fork provenance divider in Workbench stream, got: %s", joined)
	}

	// 2. True Backend Rewind on parent workbench before Turn #2 ("e-u2")
	e.s.switchSession(wb.ID)
	ext := wbExt(e.s)
	ext.rewindModalOpen = true
	ext.rewindMsgID = 3
	ext.rewindTurnNum = 2
	ext.rewindPrompt = "第二轮问题"
	e.s.wbConfirmRewind()

	parentB.mu.Lock()
	if len(parentB.rewindCalls) != 1 || parentB.rewindCalls[0] != "e-u2" {
		parentB.mu.Unlock()
		t.Fatalf("expected parent RewindSessionTo(\"e-u2\"), got %+v", parentB.rewindCalls)
	}
	parentB.mu.Unlock()
	if len(e.s.chat.msgs) != 2 {
		t.Fatalf("expected 2 messages left after rewind, got %d", len(e.s.chat.msgs))
	}
	if e.s.console.inputDraft != "第二轮问题" {
		t.Fatalf("expected restored prompt in inputDraft, got %q", e.s.console.inputDraft)
	}
}

func TestStartWorkbenchSessionDoesNotAbortConcurrentTurn(t *testing.T) {
	e, mainB, _, _ := setupRichShell(t)
	e.s.chat.running = true
	e.s.chat.tool = "running_long_task"

	wb := e.s.StartWorkbenchSession("Concurrent WB")
	if wb.ID == "" || e.s.sess.activeID != wb.ID {
		t.Fatalf("expected switched to new workbench session")
	}

	mainB.mu.Lock()
	aborts := mainB.abortCount
	mainB.mu.Unlock()
	if aborts != 0 {
		t.Fatalf("StartWorkbenchSession MUST NOT abort active main turn when backendFactory != nil (abortCount=%d)", aborts)
	}
	st := e.s.sess.cache[mainSessionID]
	if st == nil || !st.running {
		t.Fatalf("expected main session stashed state to stay running=true, got %+v", st)
	}
}

func TestQueueSteerImageAttachmentsAndHooksBadge(t *testing.T) {
	e, _, spawned, mu := setupRichShell(t)
	e.s.ShowConsole("test")
	wb := e.s.StartWorkbenchSession("Steer & Hooks WB")

	mu.Lock()
	wbB := spawned[wb.ID]
	mu.Unlock()
	if wbB == nil {
		t.Fatalf("expected dedicated workbench backend")
	}

	// 1. Start active running turn
	e.s.send("主指令", "console-workbench")
	waitUntil(t, 2*time.Second, func() bool {
		wbB.mu.Lock()
		defer wbB.mu.Unlock()
		return len(wbB.prompts) == 1
	}, "initial prompt")

	if !e.s.chat.running {
		t.Fatalf("expected chat.running=true after send")
	}

	// 2. While running, normal send routes to SteeringController.FollowUp & increments queuedCount
	e.s.send("排队补充任务", "console-workbench")
	waitUntil(t, 2*time.Second, func() bool {
		wbB.mu.Lock()
		defer wbB.mu.Unlock()
		return len(wbB.followUps) == 1
	}, "follow-up queued")
	if e.s.chat.queuedCount != 1 {
		t.Fatalf("expected queuedCount=1, got %d", e.s.chat.queuedCount)
	}

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	if joined := strings.Join(ct.Texts(), " | "); !strings.Contains(joined, "已排队等待本轮结束") {
		t.Fatalf("expected queued status badge in UI, got: %s", joined)
	}

	// 3. While running, sendSteer routes to SteeringController.Steer
	e.s.sendSteer("立刻转向检查测试文件", "console-workbench")
	waitUntil(t, 2*time.Second, func() bool {
		wbB.mu.Lock()
		defer wbB.mu.Unlock()
		return len(wbB.steers) == 1
	}, "steer dispatched")

	// 4. Complete turn with EntryID + Hooks -> verify Hooks badge renders in Workbench
	wbB.mu.Lock()
	wbB.lastTurnHooks = []agent.HookExecution{
		{Event: "PreToolUse", Name: "policy-guard", DurationMs: 8},
		{Event: "PostToolUse", Name: "go-fmt-check", DurationMs: 35},
	}
	wbB.mu.Unlock()
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "已完成分析。"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone, EntryID: "e-wb-done"})
	settle(ct)

	if e.s.chat.queuedCount != 0 {
		t.Fatalf("expected queuedCount decremented to 0 after TurnDone, got %d", e.s.chat.queuedCount)
	}
	if joined := strings.Join(ct.Texts(), " | "); !strings.Contains(joined, "⚓ Hooks (2)") {
		t.Fatalf("expected ⚓ Hooks (2) pill on assistant message, got: %s", joined)
	}

	// 5. Image attachment routes through SteeringController.PromptWithImages
	e.s.chat.pendingImages = []agent.ImageAttachment{{
		Data:     "iVBORw0KGgo=",
		MimeType: "image/png",
		Label:    "AppShot · Safari",
	}}
	e.s.send("帮我看看这个界面问题", "console-workbench")
	waitUntil(t, 2*time.Second, func() bool {
		wbB.mu.Lock()
		defer wbB.mu.Unlock()
		return len(wbB.promptImgs) == 1
	}, "PromptWithImages called")
	if len(e.s.chat.pendingImages) != 0 {
		t.Fatalf("expected pendingImages cleared after send")
	}
	wbB.mu.Lock()
	if len(wbB.promptImgs[0]) != 1 || wbB.promptImgs[0][0].Label != "AppShot · Safari" {
		wbB.mu.Unlock()
		t.Fatalf("unexpected image payload: %+v", wbB.promptImgs)
	}
	wbB.mu.Unlock()
}

func TestWorkbenchControlsWorktreeAndSandboxPolicy(t *testing.T) {
	e, _, spawned, mu := setupRichShell(t)

	// 1. Verify DeepSeek-only catalog (NO BYOK / NO fake providers)
	if len(wbModelCatalog) != 2 || wbModelCatalog[0] != "deepseek-v4-flash" || wbModelCatalog[1] != "deepseek-v4-pro" {
		t.Fatalf("expected DeepSeek-only wbModelCatalog, got %+v", wbModelCatalog)
	}

	// Initialize a real git repo in workspace root for Worktree testing
	repoRoot := e.s.mem.Root()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoRoot}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@agentlite.local")
	runGit("config", "user.name", "Agent Lite Test")
	if err := os.WriteFile(filepath.Join(repoRoot, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")

	wb := e.s.StartWorkbenchSession("Worktree WB")
	mu.Lock()
	wbB := spawned[wb.ID]
	mu.Unlock()

	// 2. Model selection calls SetModel on session backend immediately
	e.s.ShowConsole("test")
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	if err := ct.Click("deepseek-v4-flash low"); err != nil {
		t.Fatalf("open model popover: %v", err)
	}
	settle(ct)
	if err := ct.Click("deepseek-v4-pro"); err != nil {
		t.Fatalf("select deepseek-v4-pro: %v", err)
	}
	settle(ct)
	wbB.mu.Lock()
	if len(wbB.setModelCalls) == 0 || wbB.setModelCalls[len(wbB.setModelCalls)-1][0] != "deepseek-v4-pro" {
		wbB.mu.Unlock()
		t.Fatalf("expected SetModel(deepseek-v4-pro, ...) called on session backend, got %+v", wbB.setModelCalls)
	}
	wbB.mu.Unlock()

	// 3. Git Worktree toggle create + safe RemoveWithBackup
	e.s.wbToggleWorktree()
	rec := e.s.sessionByID(wb.ID)
	if rec == nil || rec.WorktreePath == "" || !strings.HasPrefix(rec.WorktreeBranch, "agentlite/") {
		t.Fatalf("expected worktree created on SessionRecord, got %+v", rec)
	}
	wtPath := rec.WorktreePath
	if _, err := os.Stat(wtPath); err != nil {
		t.Fatalf("expected worktree path to exist: %v", err)
	}
	// Make a dirty edit in the worktree so RemoveWithBackup exports a patch
	if err := os.WriteFile(filepath.Join(wtPath, "README.md"), []byte("hello modified\n"), 0o644); err != nil {
		t.Fatalf("modify worktree file: %v", err)
	}
	e.s.wbRemoveWorktreeWithBackup()
	rec = e.s.sessionByID(wb.ID)
	if rec.WorktreePath != "" || rec.WorktreeBranch != "" {
		t.Fatalf("expected worktree fields cleared after removal, got %+v", rec)
	}
	backups, _ := os.ReadDir(filepath.Join(e.s.agentDir, "worktrees", ".backups"))
	if len(backups) == 0 {
		t.Fatalf("expected automatic backup patch created in worktrees/.backups")
	}

	// 4. Sandbox policy enforcement
	e.s.HideConsole() // headless mode for deterministic policy assertions
	// Catastrophic command always denied even in full mode
	rec.PermissionMode = "full"
	if block, _ := e.s.CheckSessionToolPolicy(wb.ID, "bash", map[string]any{"command": "rm -rf /"}); !block {
		t.Fatalf("expected catastrophic rm -rf / blocked even in full mode")
	}
	// Auto-safe allows workspace-scoped read & write
	rec.PermissionMode = "auto-safe"
	if block, reason := e.s.CheckSessionToolPolicy(wb.ID, "write", map[string]any{"path": filepath.Join(repoRoot, "note.txt")}); block {
		t.Fatalf("expected workspace write allowed in auto-safe mode, blocked: %s", reason)
	}
	// Ask mode flags writes
	rec.PermissionMode = "ask"
	if block, _ := e.s.CheckSessionToolPolicy(wb.ID, "write", map[string]any{"path": filepath.Join(repoRoot, "note.txt")}); !block {
		t.Fatalf("expected write flagged/blocked in headless ask mode")
	}
}
