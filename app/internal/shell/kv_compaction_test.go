package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/bus"
	"agentlite/internal/memory"
)

// compactMockBackend implements Backend + SessionController + StatsProvider +
// SteeringController + CompactionStateProvider for deterministic Wave 2 tests.
type compactMockBackend struct {
	mu               sync.Mutex
	events           chan agent.Event
	status           agent.Status
	prompts          []string
	promptImages     [][]agent.ImageAttachment
	setModelCalls    [][2]string
	compactCalls     []string
	compactErr       error
	compacting       atomic.Bool
	stats            agent.SessionUsage
	postCompactStats *agent.SessionUsage
	sessionFile      string
	msgs             []agent.SessionMessage
	blockCompactCh   chan struct{}
}

func newCompactMockBackend() *compactMockBackend {
	return &compactMockBackend{
		events: make(chan agent.Event, 64),
		status: agent.Ready,
	}
}

func (m *compactMockBackend) Prompt(text string) error {
	return m.PromptWithImages(text, nil)
}

func (m *compactMockBackend) PromptWithImages(text string, images []agent.ImageAttachment) error {
	if m.compacting.Load() {
		return context.DeadlineExceeded // overridden below if busy
	}
	m.mu.Lock()
	m.prompts = append(m.prompts, text)
	cp := append([]agent.ImageAttachment(nil), images...)
	m.promptImages = append(m.promptImages, cp)
	m.mu.Unlock()
	m.events <- agent.Event{Kind: agent.StatusChg, Status: agent.Busy}
	m.events <- agent.Event{Kind: agent.TextDelta, Text: "ok"}
	m.events <- agent.Event{Kind: agent.TurnDone}
	m.events <- agent.Event{Kind: agent.StatusChg, Status: agent.Ready}
	return nil
}

func (m *compactMockBackend) Steer(text string, images []agent.ImageAttachment) error {
	return m.PromptWithImages(text, images)
}

func (m *compactMockBackend) FollowUp(text string, images []agent.ImageAttachment) error {
	return m.PromptWithImages(text, images)
}

func (m *compactMockBackend) Abort() error      { return nil }
func (m *compactMockBackend) NewSession() error { return nil }
func (m *compactMockBackend) SetModel(model, thinking string) error {
	m.mu.Lock()
	m.setModelCalls = append(m.setModelCalls, [2]string{model, thinking})
	m.mu.Unlock()
	return nil
}
func (m *compactMockBackend) Events() <-chan agent.Event { return m.events }
func (m *compactMockBackend) Status() agent.Status       { return m.status }
func (m *compactMockBackend) Restart() error             { return nil }
func (m *compactMockBackend) Close() error               { return nil }

func (m *compactMockBackend) IsCompacting() bool { return m.compacting.Load() }

func (m *compactMockBackend) SessionStats() agent.SessionUsage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stats
}

func (m *compactMockBackend) CurrentSessionFile() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessionFile
}

func (m *compactMockBackend) SwitchSession(path string) ([]agent.SessionMessage, error) {
	m.mu.Lock()
	m.sessionFile = path
	msgs := append([]agent.SessionMessage(nil), m.msgs...)
	m.mu.Unlock()
	return msgs, nil
}

func (m *compactMockBackend) NewSessionFile(name string) (string, error) {
	m.mu.Lock()
	f := m.sessionFile
	m.mu.Unlock()
	return f, nil
}

func (m *compactMockBackend) SetSessionName(name string) {}
func (m *compactMockBackend) SessionMessages() []agent.SessionMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]agent.SessionMessage(nil), m.msgs...)
}

func (m *compactMockBackend) Compact(customInstructions string) error {
	m.compacting.Store(true)
	m.mu.Lock()
	m.compactCalls = append(m.compactCalls, customInstructions)
	err := m.compactErr
	blockCh := m.blockCompactCh
	post := m.postCompactStats
	m.mu.Unlock()
	if blockCh != nil {
		<-blockCh
	}
	if err == nil && post != nil {
		m.mu.Lock()
		m.stats = *post
		m.mu.Unlock()
	}
	m.compacting.Store(false)
	return err
}

func (m *compactMockBackend) getPrompts() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.prompts...)
}

func (m *compactMockBackend) getImages() [][]agent.ImageAttachment {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]agent.ImageAttachment, len(m.promptImages))
	for i := range m.promptImages {
		out[i] = append([]agent.ImageAttachment(nil), m.promptImages[i]...)
	}
	return out
}

func (m *compactMockBackend) getSetModelCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.setModelCalls)
}

func (m *compactMockBackend) getCompactCalls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.compactCalls...)
}

// TestCompaction_PerSessionIsolationAndImagePreservation verifies P0 #7 & P1 #6:
//   - Compacting Main Chat never blocks a concurrent Workbench/Side Chat.
//   - Post-compaction [active_events_l0] never leaks from Main Chat into Workbench.
//   - Images attached to a prompt queued during compaction are preserved on flush.
func TestCompaction_PerSessionIsolationAndImagePreservation(t *testing.T) {
	e := newEnv(t)
	mainBk := newCompactMockBackend()
	wbBk := newCompactMockBackend()
	e.s.backend = mainBk
	e.s.backendFactory = func(sessionID, sessionDir, bgArtifactDir string) (agent.Backend, error) {
		return wbBk, nil
	}

	// Start a Workbench session and switch back to Main Chat.
	e.s.startSideChat("并发工作台", "")
	wbID := e.s.sess.activeID
	e.s.switchSession(mainSessionID)

	// Mark Main Chat compacting and send a prompt WITH an attached AppShot image.
	mainBk.compacting.Store(true)
	e.s.setSessionCompacting(mainSessionID, true)
	img := agent.ImageAttachment{
		Data:        "iVBORw0KGgoAAAANSUhEUgAAAAEAAAAB",
		MimeType:    "image/png",
		Label:       "AppShot",
		AppName:     "Chrome",
		WindowTitle: "Dashboard",
	}
	e.s.chat.pendingImages = []agent.ImageAttachment{img}
	e.s.send("帮我分析这张截图", "user")

	if len(mainBk.getPrompts()) != 0 {
		t.Fatalf("expected Main Chat prompt buffered while compacting")
	}
	if e.s.sessionCompactionQueueLen(mainSessionID) != 1 {
		t.Fatalf("expected 1 queued prompt on main, got %d", e.s.sessionCompactionQueueLen(mainSessionID))
	}

	// Switch to Workbench while Main Chat is STILL compacting:
	// Workbench must NOT be blocked!
	e.s.switchSession(wbID)
	if e.s.isSessionCompacting(wbID) {
		t.Fatalf("Main Chat compaction leaked compacting flag into Workbench %s", wbID)
	}
	e.s.send("工作台并发任务", "user")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if len(wbBk.getPrompts()) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(wbBk.getPrompts()) != 1 || !strings.Contains(wbBk.getPrompts()[0], "工作台并发任务") {
		t.Fatalf("expected Workbench prompt sent while Main Chat was compacting, got %v", wbBk.getPrompts())
	}

	// Finish Main Chat compaction while user is still on Workbench:
	//   1) postCompaction must NOT leak into Workbench.
	//   2) Main Chat's queued prompt must flush WITH its preserved image!
	mainBk.compacting.Store(false)
	e.s.MarkPostCompactionFor(mainSessionID)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if len(mainBk.getPrompts()) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e.s.isSessionPostCompaction(wbID) {
		t.Fatalf("Main Chat postCompaction leaked into Workbench %s", wbID)
	}
	if e.s.sess.activeID != wbID {
		t.Fatalf("background Main Chat queue flush hijacked active session: got %s, want %s", e.s.sess.activeID, wbID)
	}
	if len(mainBk.getPrompts()) != 1 || !strings.Contains(mainBk.getPrompts()[0], "帮我分析这张截图") {
		t.Fatalf("expected Main Chat queued prompt flushed, got %v", mainBk.getPrompts())
	}
	imgs := mainBk.getImages()
	if len(imgs) != 1 || len(imgs[0]) != 1 || imgs[0][0].AppName != "Chrome" {
		t.Fatalf("expected queued AppShot image preserved on flush, got %+v", imgs)
	}
}

// TestCompaction_RetryWatcherNeverSpamsWhileStillCompacting verifies P0 #7:
// while backend.IsCompacting() is true, scheduleCompactionQueueRetry MUST NOT
// clear compacting, drain bus.Take(), or write duplicate rows to state.db.
func TestCompaction_RetryWatcherNeverSpamsWhileStillCompacting(t *testing.T) {
	e := newEnv(t)
	bk := newCompactMockBackend()
	bk.compacting.Store(true)
	e.s.backend = bk

	sdb, err := memory.OpenSessionDB(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()
	e.s.sessDB = sdb

	e.s.bus.Publish(bus.Event{Name: "test:event", Text: "must stay queued until compaction ends"})
	e.s.setSessionCompacting(mainSessionID, true)
	e.s.send("压缩期间的消息", "user")

	// Wait >1.6s so at least one watcher tick runs while IsCompacting() == true.
	time.Sleep(1700 * time.Millisecond)
	e.s.runQueued()

	if !e.s.isSessionCompacting(mainSessionID) {
		t.Fatalf("watcher prematurely cleared compacting while backend.IsCompacting() == true")
	}
	if len(e.s.bus.Queued()) == 0 {
		t.Fatalf("watcher drained s.bus while compaction was still active")
	}
	if rec := e.s.mainSession(); rec.MsgCount != 0 {
		t.Fatalf("MsgCount inflated while compacting: got %d, want 0", rec.MsgCount)
	}
	if hits, _ := sdb.SearchSessions("压缩期间的消息", memory.SessionSearchOpts{Limit: 10}); len(hits) != 0 {
		t.Fatalf("state.db polluted with %d rows while still compacting", len(hits))
	}

	// Finish compaction via CompactionEnd event -> prompt dispatches ONCE cleanly.
	bk.compacting.Store(false)
	e.s.applyEvent(agent.Event{
		Kind:         agent.CompactionEnd,
		TokensBefore: 133_600,
		TokensAfter:  30_900,
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if len(bk.getPrompts()) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(bk.getPrompts()) != 1 {
		t.Fatalf("expected queued prompt dispatched once after CompactionEnd, got %d", len(bk.getPrompts()))
	}
	if rec := e.s.mainSession(); rec.MsgCount != 1 {
		t.Fatalf("expected MsgCount == 1 after single clean dispatch, got %d", rec.MsgCount)
	}
}

// TestCompaction_EventsAndManualCompactAndWorkbench96kAutoCompact verifies:
//   - CompactionStart / CompactionEnd emit calm localized toast feedback.
//   - compactActiveSession runs manual compaction async & refreshes stats.
//   - Workbench / Side Chat sessions auto-compact at the 96k sweet-spot.
func TestCompaction_EventsAndManualCompactAndWorkbench96kAutoCompact(t *testing.T) {
	e := newEnv(t)
	wbBk := newCompactMockBackend()
	wbBk.stats = agent.SessionUsage{ContextTokens: 98_000, ContextWindow: 1_000_000}
	wbBk.postCompactStats = &agent.SessionUsage{ContextTokens: 28_000, ContextWindow: 1_000_000}
	e.s.backendFactory = func(sessionID, sessionDir, bgArtifactDir string) (agent.Backend, error) {
		return wbBk, nil
	}

	e.s.startSideChat("长上下文工作台", "")
	wbID := e.s.sess.activeID

	// 1a. On a 1M-window model, 98k tokens MUST NOT prematurely auto-compact (budget is 800k)!
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	e.s.runQueued()
	if len(wbBk.getCompactCalls()) != 0 {
		t.Fatalf("98k tokens on a 1M-window model must NOT prematurely compact, calls=%v", wbBk.getCompactCalls())
	}

	// 1b. Reaching the 1M-window 800k budget triggers proactive auto-compaction on TurnDone.
	wbBk.stats = agent.SessionUsage{ContextTokens: 805_000, ContextWindow: 1_000_000}
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if len(wbBk.getCompactCalls()) == 1 && !e.s.isSessionCompacting(wbID) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(wbBk.getCompactCalls()) != 1 {
		t.Fatalf("expected Workbench >=800k TurnDone on 1M model to trigger auto-compact, calls=%v", wbBk.getCompactCalls())
	}
	if !e.s.isSessionPostCompaction(wbID) {
		t.Fatalf("expected postCompaction flag set for Workbench %s", wbID)
	}

	// 2. Manual compactActiveSession("/compact keep decisions").
	wbBk.stats = agent.SessionUsage{ContextTokens: 64_000, ContextWindow: 1_000_000}
	wbBk.postCompactStats = &agent.SessionUsage{ContextTokens: 21_000, ContextWindow: 1_000_000}
	e.s.compactActiveSession("keep key architecture decisions")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if len(wbBk.getCompactCalls()) == 2 && !e.s.isSessionCompacting(wbID) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	calls := wbBk.getCompactCalls()
	if len(calls) != 2 || calls[1] != "keep key architecture decisions" {
		t.Fatalf("expected manual compact instructions forwarded, got %v", calls)
	}
	hasToast := func(sub string) bool {
		if strings.Contains(e.s.console.toastMsg, sub) {
			return true
		}
		for _, pt := range e.s.toasts {
			if strings.Contains(pt.msg, sub) {
				return true
			}
		}
		return false
	}
	if !hasToast("上下文已压缩") {
		t.Fatalf("expected calm compacted toast, got toasts=%+v console=%q", e.s.toasts, e.s.console.toastMsg)
	}

	// 3. CompactionStart / CompactionEnd events update state and show calm toast.
	e.s.toasts = nil
	e.s.applyEvent(agent.Event{Kind: agent.CompactionStart, Text: "manual"})
	if !e.s.isSessionCompacting(wbID) {
		t.Fatalf("expected CompactionStart to mark session compacting")
	}
	if !hasToast("正在压缩上下文") {
		t.Fatalf("expected CompactionStart toast, got toasts=%+v", e.s.toasts)
	}
	e.s.toasts = nil
	e.s.applyEvent(agent.Event{Kind: agent.CompactionEnd, TokensBefore: 133_600, TokensAfter: 30_900})
	if e.s.isSessionCompacting(wbID) {
		t.Fatalf("expected CompactionEnd to clear compacting")
	}
	if !hasToast("133.6k") || !hasToast("30.9k") {
		t.Fatalf("expected CompactionEnd token drop toast, got toasts=%+v", e.s.toasts)
	}
}

// TestSession_ColdRestoreAndSwitchSkipRedundantContextInjection verifies P1 #10:
// cold RestoreMainSession and cold switchSession initialize worktreeSig/mountedSig
// and sessionLang so unchanged restarts/switches do NOT re-inject [session_context]
// or [session_lang].
func TestSession_ColdRestoreAndSwitchSkipRedundantContextInjection(t *testing.T) {
	e := newEnv(t)
	mem := memory.Open(t.TempDir())
	_ = mem.EnsureInitialized()
	e.s.mem = mem

	// Cold switch to a persisted session with MsgCount > 0 and empty cache.
	e.s.sess.records = append(e.s.sess.records, SessionRecord{
		ID:              "side-restored",
		Kind:            "side",
		Title:           "已存在对话",
		MountedProjects: []string{"proj-x"},
		WorkDir:         "/tmp/demo",
		MsgCount:        6,
	})
	e.s.switchSession("side-restored")

	if got := e.s.chatScopePrefix(); got != "" {
		t.Fatalf("expected empty chatScopePrefix() on unchanged cold switch, got:\n%s", got)
	}
	if got := e.s.lockSessionLangPrefix(); got != "" {
		t.Fatalf("expected empty lockSessionLangPrefix() on cold switch to existing session, got %q", got)
	}

	// Mutating MountedProjects MUST trigger a fresh [session_context] delta.
	for i := range e.s.sess.records {
		if e.s.sess.records[i].ID == "side-restored" {
			e.s.sess.records[i].MountedProjects = []string{"proj-x", "proj-y"}
		}
	}
	if got := e.s.chatScopePrefix(); !strings.Contains(got, "[session_context]") {
		t.Fatalf("expected [session_context] after mount change, got %q", got)
	}
}

// TestSession_SwitchSkipsNoOpSetModelAndClearsReplyQuote verifies P0 #4 JSONL
// dedup + P2 replyQuote cleanup on session switch.
func TestSession_SwitchSkipsNoOpSetModelAndClearsReplyQuote(t *testing.T) {
	e := newEnv(t)
	sharedBk := newCompactMockBackend()
	e.s.backend = sharedBk

	e.s.startSideChat("对话A", "")
	idA := e.s.sess.activeID
	e.s.console.replyQuoteText = "quoted message from A"
	e.s.console.replyQuoteFrom = "Assistant"
	e.s.console.replyQuoteMsgID = 42

	e.s.switchSession(mainSessionID)
	if e.s.console.replyQuoteText != "" || e.s.console.replyQuoteFrom != "" || e.s.console.replyQuoteMsgID != 0 {
		t.Fatalf("expected replyQuote cleared on switchSession, got text=%q from=%q id=%d",
			e.s.console.replyQuoteText, e.s.console.replyQuoteFrom, e.s.console.replyQuoteMsgID)
	}

	// Switch back and forth multiple times with identical effective model/thinking.
	before := sharedBk.getSetModelCount()
	for i := 0; i < 4; i++ {
		e.s.switchSession(idA)
		e.s.switchSession(mainSessionID)
	}
	time.Sleep(80 * time.Millisecond)
	e.s.runQueued()
	after := sharedBk.getSetModelCount()
	if after > before+1 {
		t.Fatalf("expected unchanged switchSession to skip duplicate SetModel calls (before=%d after=%d)", before, after)
	}
}

// TestSession_StartSideChatNoUnsolicitedGreetingInConsole verifies P1 #12:
// opening a brand-new Console side chat does NOT fire an unsolicited LLM turn.
func TestSession_StartSideChatNoUnsolicitedGreetingInConsole(t *testing.T) {
	e := newEnv(t)
	e.s.console.open = true
	e.s.enforcePermGate = true // even with perm gate enabled, Console must stay quiet!
	e.s.startSideChat("新建普通对话", "")
	time.Sleep(50 * time.Millisecond)
	e.s.runQueued()

	if e.s.chat.running {
		t.Fatalf("new Console side chat must not start running unsolicited greeting turn")
	}
	if len(e.fake.Prompts) != 0 {
		t.Fatalf("expected 0 unsolicited prompts on new Console side chat, got %v", e.fake.Prompts)
	}
}

type stubProjectDistiller struct {
	plan memory.DistillPlan
	done chan struct{}
}

func (d *stubProjectDistiller) DistillMemory(_ context.Context, _ memory.DistillInput) (memory.DistillPlan, error) {
	if d.done != nil {
		defer close(d.done)
	}
	return d.plan, nil
}

// TestSession_DeleteSideChatCleansDirSQLiteAndDistillsToProject verifies P2:
// deleting a side chat removes <workspace>/sessions/<id>/, deletes its SQLite
// state.db rows, and distills bound Project takeaways into projects/<slug>/
// instead of legacy events/.
func TestSession_DeleteSideChatCleansDirSQLiteAndDistillsToProject(t *testing.T) {
	e := newEnv(t)
	wsRoot := t.TempDir()
	mem := memory.Open(wsRoot)
	if err := mem.EnsureInitialized(); err != nil {
		t.Fatalf("EnsureInitialized: %v", err)
	}
	if _, err := mem.CreateProjectSpace("proj-alpha", "Alpha Project", "work", "Core project"); err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	sdb, err := memory.OpenSessionDB(filepath.Join(wsRoot, "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()

	distillDone := make(chan struct{})
	e.s.mem = mem
	e.s.sessDB = sdb
	e.s.distiller = &stubProjectDistiller{
		done: distillDone,
		plan: memory.DistillPlan{
			Action:    "update_event",
			EventSlug: "proj-alpha",
			Note:      "Alpha milestone confirmed for Friday launch.",
		},
	}

	e.s.startSideChat("Alpha 讨论", "proj-alpha")
	sideID := e.s.sess.activeID
	sessDir, err := mem.SessionDir(sideID)
	if err != nil {
		t.Fatalf("SessionDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sessDir, "draft.txt"), []byte("temp"), 0o600); err != nil {
		t.Fatalf("write draft: %v", err)
	}

	// Seed 4 messages in UI + state.db.
	for i := 0; i < 4; i++ {
		e.s.addMsg(&message{role: roleUser, text: "Alpha launch checkpoint discussion", done: true})
		e.s.recordSessionActivity(true, "Alpha launch checkpoint discussion")
	}
	if hits, _ := sdb.SearchSessions("checkpoint", memory.SessionSearchOpts{SessionID: sideID, Limit: 10}); len(hits) == 0 {
		t.Fatalf("expected seeded rows in state.db before delete")
	}

	e.s.deleteSideChat(sideID)

	// Wait for async project distillation to finish.
	select {
	case <-distillDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for bound project distillation")
	}
	// Give AppendProjectNote a tiny moment right after DistillMemory returns.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(filepath.Join(mem.ProjectDir("proj-alpha"), "notes.md")); err == nil && strings.Contains(string(raw), "Friday launch") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 1. Orphan session dir must be removed.
	if _, err := os.Stat(sessDir); !os.IsNotExist(err) {
		t.Fatalf("expected session dir %s removed, stat err=%v", sessDir, err)
	}
	// 2. SQLite rows for sideID must be deleted.
	if hits, _ := sdb.SearchSessions("checkpoint", memory.SessionSearchOpts{SessionID: sideID, Limit: 10}); len(hits) != 0 {
		t.Fatalf("expected 0 orphan state.db rows for %s, got %d", sideID, len(hits))
	}
	// 3. Distilled into projects/proj-alpha/notes.md (NOT legacy events/proj-alpha/).
	projNotes, err := os.ReadFile(filepath.Join(mem.ProjectDir("proj-alpha"), "notes.md"))
	if err != nil || !strings.Contains(string(projNotes), "Friday launch") {
		t.Fatalf("expected takeaway written to projects/proj-alpha/notes.md, err=%v content=%q", err, string(projNotes))
	}
	if _, err := os.Stat(filepath.Join(wsRoot, "events", "proj-alpha")); !os.IsNotExist(err) {
		t.Fatalf("must NOT create legacy events/proj-alpha/ for a Project-bound side chat")
	}
}
