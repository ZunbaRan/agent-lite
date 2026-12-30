package shell

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
)

type qaMockStatsBackend struct {
	*agent.Fake
	mu            sync.Mutex
	usage         agent.SessionUsage
	setModelCalls [][2]string
	restarts      int
	compactCalls  []string
	aborts        int
}

func newQAMockStatsBackend() *qaMockStatsBackend {
	return &qaMockStatsBackend{Fake: agent.NewFake()}
}

func (b *qaMockStatsBackend) SessionStats() agent.SessionUsage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.usage
}

func (b *qaMockStatsBackend) SetModel(model, thinking string) error {
	b.mu.Lock()
	b.setModelCalls = append(b.setModelCalls, [2]string{model, thinking})
	b.mu.Unlock()
	return b.Fake.SetModel(model, thinking)
}

func (b *qaMockStatsBackend) Restart() error {
	b.mu.Lock()
	b.restarts++
	b.mu.Unlock()
	return b.Fake.Restart()
}

func (b *qaMockStatsBackend) Abort() error {
	b.mu.Lock()
	b.aborts++
	b.mu.Unlock()
	return b.Fake.Abort()
}

func (b *qaMockStatsBackend) CurrentSessionFile() string { return "" }
func (b *qaMockStatsBackend) SwitchSession(string) ([]agent.SessionMessage, error) {
	return nil, nil
}
func (b *qaMockStatsBackend) NewSessionFile(string) (string, error) { return "", nil }
func (b *qaMockStatsBackend) SetSessionName(string)                 {}
func (b *qaMockStatsBackend) SessionMessages() []agent.SessionMessage {
	return nil
}
func (b *qaMockStatsBackend) Compact(instructions string) error {
	b.mu.Lock()
	b.compactCalls = append(b.compactCalls, instructions)
	b.mu.Unlock()
	return nil
}

func (b *qaMockStatsBackend) ForkSessionAt(string, string) (string, error) { return "", nil }
func (b *qaMockStatsBackend) RewindSessionTo(string) ([]agent.SessionMessage, error) {
	return nil, nil
}
func (b *qaMockStatsBackend) CurrentLeafEntryID() string { return "" }

var (
	_ agent.StatsProvider         = (*qaMockStatsBackend)(nil)
	_ agent.SessionController     = (*qaMockStatsBackend)(nil)
	_ agent.SessionTreeController = (*qaMockStatsBackend)(nil)
)

func TestWbPopoverBottomAccountsForTerminalDrawer(t *testing.T) {
	if got := wbPopoverBottom(false, false); got != 106 {
		t.Fatalf("wbPopoverBottom(false,false) = %v, want 106", got)
	}
	if got := wbPopoverBottom(true, false); got != 140 {
		t.Fatalf("wbPopoverBottom(true,false) = %v, want 140", got)
	}
	if got := wbPopoverBottom(false, true); got != 326 {
		t.Fatalf("wbPopoverBottom(false,true) = %v, want 326", got)
	}
	if got := wbPopoverBottom(true, true); got != 360 {
		t.Fatalf("wbPopoverBottom(true,true) = %v, want 360", got)
	}

	e := newEnv(t)
	e.s.ShowConsole("test")
	e.s.StartWorkbenchSession("Popover Term")
	e.s.console.wbTermOpen = true
	wbExt(e.s).slashPopOpen = true

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	for _, cmd := range []string{"/compact", "/help", "/clear", "/model", "/diff", "/files"} {
		if !strings.Contains(joined, cmd) {
			t.Fatalf("expected slash popover to render %q, got: %s", cmd, joined)
		}
	}
	for _, removed := range []string{"/terminal", "/worktree"} {
		if strings.Contains(joined, removed) {
			t.Fatalf("removed slash command %q must not appear, got: %s", removed, joined)
		}
	}
}

func TestWbSlashCommandsAndAutoPopovers(t *testing.T) {
	e := newEnv(t)
	mb := newQAMockStatsBackend()
	e.s.backend = mb
	e.s.ShowConsole("test")
	wb1 := e.s.StartWorkbenchSession("Slash Test")
	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "hello"},
		{id: 2, role: roleAgent, text: "world"},
	}

	// 1. Typing "/" auto-opens slash popover; deleting "/" closes it
	e.s.wbSyncPopoversForDraft("/com")
	if !wbExt(e.s).slashPopOpen || !wbExt(e.s).slashAutoOpened {
		t.Fatalf("expected typing '/com' to auto-open slash popover")
	}
	e.s.wbSyncPopoversForDraft("hello")
	if wbExt(e.s).slashPopOpen {
		t.Fatalf("expected clearing '/' prefix to close auto-opened slash popover")
	}

	// 2. Typing "@" auto-opens context picker and extracts live query
	e.s.wbSyncPopoversForDraft("check @read")
	if !wbExt(e.s).ctxPickerOpen || !wbExt(e.s).ctxAutoOpened || wbExt(e.s).ctxQuery != "read" {
		t.Fatalf("expected trailing '@read' to auto-open ctxPicker with query='read', got open=%v auto=%v q=%q",
			wbExt(e.s).ctxPickerOpen, wbExt(e.s).ctxAutoOpened, wbExt(e.s).ctxQuery)
	}
	e.s.wbSyncPopoversForDraft("check done")
	if wbExt(e.s).ctxPickerOpen || wbExt(e.s).ctxQuery != "" {
		t.Fatalf("expected clearing '@read' to close auto-opened ctxPicker")
	}

	// 3. /help handles locally and shows notice
	if !e.s.wbTryHandleSlashCommand("/help") {
		t.Fatalf("expected /help to be handled locally")
	}
	if !strings.Contains(wbExt(e.s).noticeText, "/compact") {
		t.Fatalf("expected /help notice to mention /compact, got %q", wbExt(e.s).noticeText)
	}

	// 4. /model opens model popover, and /model pro switches & clamps thinking
	if !e.s.wbTryHandleSlashCommand("/model") {
		t.Fatalf("expected /model to be handled locally")
	}
	if !wbExt(e.s).modelPopOpen {
		t.Fatalf("expected /model to open model popover")
	}
	if !e.s.wbTryHandleSlashCommand("/model pro") {
		t.Fatalf("expected /model pro to be handled locally")
	}
	if rec := e.s.activeSession(); rec == nil || rec.Model != "deepseek-v4-pro" || rec.Thinking != "high" {
		t.Fatalf("expected /model pro to switch to deepseek-v4-pro with clamped thinking='high', got %+v", rec)
	}

	// 5. /compact triggers compactActiveSession with instructions
	if !e.s.wbTryHandleSlashCommand("/compact preserve api contracts") {
		t.Fatalf("expected /compact to be handled locally")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mb.mu.Lock()
		n := len(mb.compactCalls)
		mb.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mb.mu.Lock()
	compacts := append([]string(nil), mb.compactCalls...)
	mb.mu.Unlock()
	if len(compacts) != 1 || compacts[0] != "preserve api contracts" {
		t.Fatalf("expected /compact to invoke backend Compact('preserve api contracts'), got %+v", compacts)
	}

	// 6. /clear starts a fresh workbench session
	if !e.s.wbTryHandleSlashCommand("/clear") {
		t.Fatalf("expected /clear to be handled locally")
	}
	if e.s.sess.activeID == wb1.ID {
		t.Fatalf("expected /clear on non-empty workbench to start a fresh workbench session")
	}
	if len(e.s.chat.msgs) != 0 {
		t.Fatalf("expected fresh workbench session to have 0 messages, got %d", len(e.s.chat.msgs))
	}
}

func TestWbShortcutModelClampsThinkingForPro(t *testing.T) {
	e := newEnv(t)
	mb := newQAMockStatsBackend()
	e.s.backend = mb
	e.s.ShowConsole("test")
	e.s.StartWorkbenchSession("Clamp Shortcut")

	rec := e.s.activeSession()
	rec.Model = "deepseek-v4-flash"
	rec.Thinking = "low"

	// Index 1 in wbModelCatalog is deepseek-v4-pro (which does NOT support "low")
	proIdx := slices.Index(wbModelCatalog, "deepseek-v4-pro")
	if proIdx < 0 {
		t.Fatalf("deepseek-v4-pro not found in wbModelCatalog: %+v", wbModelCatalog)
	}
	e.s.wbShortcutSelectModel(proIdx)

	if rec.Model != "deepseek-v4-pro" {
		t.Fatalf("expected model deepseek-v4-pro, got %q", rec.Model)
	}
	if rec.Thinking == "low" || rec.Thinking != "high" {
		t.Fatalf("expected thinking clamped from 'low' to 'high' for deepseek-v4-pro, got %q", rec.Thinking)
	}
	mb.mu.Lock()
	calls := append([][2]string(nil), mb.setModelCalls...)
	mb.mu.Unlock()
	if len(calls) == 0 || calls[len(calls)-1] != [2]string{"deepseek-v4-pro", "high"} {
		t.Fatalf("expected backend SetModel('deepseek-v4-pro', 'high'), got %+v", calls)
	}
}

func TestWbDiffRefreshClearsStaleSelectedFile(t *testing.T) {
	e := newEnv(t)
	e.s.ShowConsole("test")
	e.s.StartWorkbenchSession("Diff Stale")
	ext := wbExt(e.s)
	ext.diffSelectedFile = "removed_file.go"

	e.s.refreshWorkbenchDiff()
	if ext.diffSelectedFile != "" {
		t.Fatalf("expected refreshWorkbenchDiff to clear stale diffSelectedFile, got %q", ext.diffSelectedFile)
	}

	// Render guard: if wbDiffCache is populated without ext.diffSelectedFile, render resets it instead of showing blank
	e.s.console.wbRightOpen = true
	e.s.console.wbRightTab = "diff"
	e.s.console.wbDiffCache = []wbDiffFile{
		{path: "live_file.go", add: 2, del: 1, open: true, lines: []wbDiffLine{{ln: 1, kind: "add", text: "+hello"}}},
	}
	ext.diffSelectedFile = "ghost_file.go"
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	if ext.diffSelectedFile != "" {
		t.Fatalf("expected diff render guard to clear missing diffSelectedFile, got %q", ext.diffSelectedFile)
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "live_file.go") {
		t.Fatalf("expected live_file.go diff to render after clearing stale selection")
	}
}

func TestWbConfirmRewindSafety(t *testing.T) {
	e := newEnv(t)
	mb := newQAMockStatsBackend()
	e.s.backend = mb
	e.s.ShowConsole("test")
	e.s.StartWorkbenchSession("Rewind Guard")

	e.s.chat.running = true
	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "first prompt"},
		{id: 2, role: roleAgent, text: "first reply"},
	}
	ext := wbExt(e.s)
	ext.rewindModalOpen = true
	ext.rewindMsgID = 1
	ext.rewindTurnNum = 1
	ext.rewindPrompt = "first prompt"

	e.s.wbConfirmRewind()

	// 1. Active turn must have been aborted via stopActiveTurn
	if e.s.chat.running {
		t.Fatalf("expected wbConfirmRewind to abort running turn first")
	}
	// 2. Missing targetEntryID must NOT desync UI by truncating s.chat.msgs
	if len(e.s.chat.msgs) != 2 {
		t.Fatalf("expected missing targetEntryID to preserve UI messages (no desync), got len=%d", len(e.s.chat.msgs))
	}
	if ext.rewindModalOpen {
		t.Fatalf("expected rewind modal closed after warning")
	}
	if ext.noticeText == "" {
		t.Fatalf("expected honest warning notice when targetEntryID is missing")
	}
}

func TestTerminalCloseClearsWantFocusAndSingleTraceClearButton(t *testing.T) {
	e := newEnv(t)
	e.s.ShowConsole("test")
	e.s.StartWorkbenchSession("Term Focus")
	e.s.console.wbTermOpen = true
	ptyExt(e.s).activeTab = ptyTabTrace
	ptyExt(e.s).setWantFocus(true)

	ct := ui.NewTester(func() {
		ui.Dynamic(func() {
			_ = e.s.revSig().Get()
			e.s.consolePTYTerminalDrawer(220, e.s.consoleWbTraceLogsView)
		})
	}, consoleDefaultW, 260)
	settle(ct)

	// Trace Logs tab must have only ONE clear button ("清空日志" / "Clear Logs") — no duplicate "清空" + "清空日志"
	clearCount := 0
	for _, txt := range ct.Texts() {
		if txt == "清空" || txt == "清空日志" || txt == "Clear" || txt == "Clear Logs" {
			clearCount++
		}
	}
	if clearCount != 1 {
		t.Fatalf("expected exactly 1 clear button in Trace Logs tab header, got %d (texts=%v)", clearCount, ct.Texts())
	}

	// Clicking pty-close must close drawer AND clear ptyExt(s).wantsFocus()
	ct.Click(e.s.tr("收起终端", "Close Terminal"))
	settle(ct)
	if e.s.console.wbTermOpen {
		t.Fatalf("expected pty-close to close terminal drawer")
	}
	if ptyExt(e.s).wantsFocus() {
		t.Fatalf("expected pty-close to clear ptyExt(s).wantsFocus()")
	}
}

func TestToggleSkillEnabledCallsReloadAgent(t *testing.T) {
	e := newEnv(t)
	mb := newQAMockStatsBackend()
	e.s.backend = mb

	e.s.toggleSkillEnabled("demo-skill")
	if !slices.Contains(e.s.settings.get().DisabledSkills, "demo-skill") {
		t.Fatalf("expected demo-skill added to DisabledSkills")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mb.mu.Lock()
		n := mb.restarts
		mb.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mb.mu.Lock()
	restarts := mb.restarts
	mb.mu.Unlock()
	if restarts == 0 {
		t.Fatalf("expected toggleSkillEnabled to trigger reloadAgentAsync (backend Restart)")
	}
}

func TestSplashCardTodayAndCalendarDates(t *testing.T) {
	e := newEnv(t)
	// Sunday, Dec 13, 2026 — neither January nor Monday!
	*e.now = time.Date(2026, 12, 13, 14, 30, 0, 0, time.UTC)
	todaySpec, ok := e.s.splashSpecFor("splash:today")
	if !ok {
		t.Fatalf("expected splash:today spec")
	}
	if todaySpec.HeroCaption != "DEC" {
		t.Fatalf("today splash HeroCaption = %q, want %q (not hardcoded JAN!)", todaySpec.HeroCaption, "DEC")
	}
	calSpec, ok := e.s.splashSpecFor("splash:calendar")
	if !ok {
		t.Fatalf("expected splash:calendar spec")
	}
	if calSpec.HeroCaption != "SUN" {
		t.Fatalf("calendar splash HeroCaption = %q, want %q (not hardcoded MON!)", calSpec.HeroCaption, "SUN")
	}
}

func TestTodayCookieOpensTodosCard(t *testing.T) {
	e := newEnv(t)
	today := e.s.openFragment("today:brief", nil, "test")
	if today == nil {
		t.Fatalf("failed to open today:brief")
	}
	ft := ui.NewTester(today.view, 420, 560)
	settle(ft)

	ft.Click(e.s.tr("查看待办清单", "Open Todos"))
	settle(ft)
	if e.s.frags.byID("todo:list") == nil {
		t.Fatalf("expected clicking today-cookie to open todo:list card")
	}
}

func TestSidecarTearOffHiddenForUnsupportedKinds(t *testing.T) {
	e := newEnv(t)
	master := e.s.openFragment("snippet:list", nil, "test")
	if master == nil {
		t.Fatalf("failed to open snippet:list")
	}

	for _, tc := range []struct {
		kind   string
		itemID string
		want   bool
	}{
		{"skill", "s1", false},
		{"a2a_peer", "p1", false},
		{"snippet_edit", "new", false},
	} {
		e.s.side.master = master
		e.s.side.kind = tc.kind
		e.s.side.itemID = tc.itemID
		if got := e.s.canTearOffSidecar(); got != tc.want {
			t.Fatalf("canTearOffSidecar(%s, %s) = %v, want %v", tc.kind, tc.itemID, got, tc.want)
		}
		st := ui.NewTester(e.s.sidecarView, 360, 420)
		settle(st)
		if strings.Contains(strings.Join(st.Texts(), " | "), "Tear off") {
			t.Fatalf("sidecarView(%s, %s) must NOT render dead 'Tear off' button", tc.kind, tc.itemID)
		}
	}

	// Real saved note IS tear-off capable
	n, _, err := e.s.data.Notes.Add("hello note body", nil)
	if err != nil {
		t.Fatalf("Notes.Add: %v", err)
	}
	e.s.side.master = master
	e.s.side.kind = "note"
	e.s.side.itemID = n.ID
	if !e.s.canTearOffSidecar() {
		t.Fatalf("expected saved note sidecar to support Tear off")
	}
}

func TestManageFocusClosesOverlayAndEmptyGroupHidesActions(t *testing.T) {
	e := newEnv(t)
	e.s.openFragment("todo:list", nil, "test")
	e.s.openManage()

	mt := ui.NewTester(e.s.manageView, 980, 680)
	settle(mt)

	// Only the 1 non-empty group should render Focus / Close all (empty groups must hide them)
	focusCount := 0
	closeAllCount := 0
	for _, txt := range mt.Texts() {
		if txt == "Focus" {
			focusCount++
		}
		if txt == "Close all" {
			closeAllCount++
		}
	}
	if focusCount != 1 || closeAllCount != 1 {
		t.Fatalf("expected exactly 1 Focus and 1 Close all across non-empty groups only, got focus=%d closeAll=%d", focusCount, closeAllCount)
	}

	mt.Click("Focus")
	settle(mt)
	if e.s.mg.open {
		t.Fatalf("expected clicking Focus in Manage to close Manage overlay")
	}
}

func TestUnifiedContextMeterAndPerSessionUsage(t *testing.T) {
	e := newEnv(t)
	mainB := newQAMockStatsBackend()
	mainB.usage = agent.SessionUsage{
		Input: 1000, CacheRead: 49000, Output: 500,
		ContextTokens: 50000, ContextWindow: 1_000_000,
		LastInput: 500, LastCacheRead: 49500,
	}
	sideB := newQAMockStatsBackend()
	sideB.usage = agent.SessionUsage{
		Input: 200, CacheRead: 1800, Output: 100,
		ContextTokens: 2000, ContextWindow: 128_000,
		LastInput: 200, LastCacheRead: 1800,
	}
	e.s.backend = mainB
	e.s.backendFactory = func(sessionID, _, _ string) (agent.Backend, error) {
		return newQAMockStatsBackend(), nil
	}
	e.s.sessRT.backends = map[string]agent.Backend{
		mainSessionID: mainB,
	}

	wb := e.s.StartWorkbenchSession("Isolated Stats")
	e.s.sessRT.backends[wb.ID] = sideB
	rec := e.s.activeSession()
	rec.Model = "deepseek-v4-pro"

	// Per-session sessionUsage() and modelShort() must query active session, NOT hardcoded main!
	if u := e.s.sessionUsage(); u.ContextTokens != 2000 || u.ContextWindow != 128_000 {
		t.Fatalf("expected sessionUsage() to read active workbench backend (2000/128k), got %+v", u)
	}
	if got := e.s.modelShort(); got != "V4 Pro" {
		t.Fatalf("expected modelShort() to read active session rec.Model='deepseek-v4-pro' -> 'V4 Pro', got %q", got)
	}

	// Unified meter shows Context Occupancy % against 800k budget for 1M models + Model Window + KV Cache Hit % in tooltip
	lbl, tip, ctxPct, _ := e.s.formatContextMeter(50000, 99, true, mainB.usage, true)
	if ctxPct != 6 || !strings.Contains(lbl, "6%") || !strings.Contains(lbl, "/800k") {
		t.Fatalf("unexpected unified context meter label=%q pct=%d", lbl, ctxPct)
	}
	if !strings.Contains(tip, "1M") || !strings.Contains(tip, "99%") || !strings.Contains(tip, "800k") {
		t.Fatalf("expected tooltip to include Model Window (1M), KV cache hit (99%%), and 800k budget, got %q", tip)
	}

	// Mid-turn Stop preservation: workbenchContextUsage remembers last known non-zero value
	e.s.chat.msgs = []*message{{id: 1, role: roleUser, text: "short prompt"}}
	sideB.mu.Lock()
	sideB.usage.ContextTokens = 12500
	sideB.mu.Unlock()
	if got, _, _, _ := e.s.workbenchContextUsage(); got != 12500 {
		t.Fatalf("expected live 12500 context tokens, got %d", got)
	}
	// Simulate mid-turn Stop plunging live SessionStats().ContextTokens to 0
	sideB.mu.Lock()
	sideB.usage.ContextTokens = 0
	sideB.mu.Unlock()
	if got, _, _, _ := e.s.workbenchContextUsage(); got != 12500 {
		t.Fatalf("expected workbenchContextUsage to preserve last known 12500 on Stop, got %d", got)
	}
	// Brand new session with messages and zero prior stats gets realistic base system+tools estimate (~10k)
	wb2 := e.s.StartWorkbenchSession("Cold Estimate")
	e.s.sessRT.backends[wb2.ID] = newQAMockStatsBackend()
	e.s.chat.msgs = []*message{{id: 1, role: roleUser, text: "hello world"}}
	if got, _, _, _ := e.s.workbenchContextUsage(); got < 10_000 {
		t.Fatalf("expected fallback estimate >= 10000 (base system+tools), got %d", got)
	}
}

func TestLiteAttentionPillSingleReminderDoneAndScreenClamping(t *testing.T) {
	e := newEnv(t)

	// 1. Lite attention pill opens cViewAttention ("需要我")
	e.s.openAttentionItemFromLite(attentionItem{Kind: "a2a_inbox", Title: "Pending approval"})
	if e.s.console.view != cViewAttention {
		t.Fatalf("expected Lite attention pill to open cViewAttention, got %q", e.s.console.view)
	}

	// 2. Single Reminder Done dismisses ONLY that reminder (not MarkSeen wiping all due reminders!)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	*e.now = now
	r1, _, err := e.s.data.Reminders.Set("First due", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("Set r1: %v", err)
	}
	r2, _, err := e.s.data.Reminders.Set("Second due", now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("Set r2: %v", err)
	}
	*e.now = now.Add(5 * time.Minute)
	_ = e.s.data.Reminders.Due()

	rf := e.s.openFragment("reminder:list", nil, "test")
	rt := ui.NewTester(rf.view, 420, 520)
	settle(rt)
	// Click first "Done" / "完成" button
	rt.Click(e.s.tr("完成", "Done"))
	settle(rt)

	unseen := e.s.data.Reminders.Unseen()
	if len(unseen) != 1 || unseen[0].ID != r2.ID {
		t.Fatalf("expected Done on %s to leave %s intact, got unseen=%+v", r1.ID, r2.ID, unseen)
	}

	// 3. Screen clamping for Petals and Lite Capsule
	wa := rect{X: 0, Y: 25, Width: 1440, Height: 875}
	pb := clampPetalsBounds(rect{X: 2, Y: 30, Width: 48, Height: 48}, wa, petalsW, 240)
	if pb.X < wa.X || pb.Y < wa.Y || pb.X+pb.Width > wa.X+wa.Width || pb.Y+pb.Height > wa.Y+wa.Height {
		t.Fatalf("petals bounds not clamped inside workArea: %+v vs %+v", pb, wa)
	}
	lb := clampLiteBounds(10, 80, liteW+2*litePad, 300, wa)
	if lb.X+litePad < wa.X || lb.X+lb.Width-litePad > wa.X+wa.Width {
		t.Fatalf("lite capsule X not clamped inside workArea: %+v vs %+v", lb, wa)
	}
}

func TestClipGlyphRecopyImagePreviewResetAndScriptModal(t *testing.T) {
	e := newEnv(t)

	// 1. cardframe.go glyph for "clip:history"
	cf := &fragment{id: "clip:history"}
	if got := cf.glyph(); got != "⌘" {
		t.Fatalf("clip:history glyph = %q, want ⌘", got)
	}

	// 2. recopyClip preserves ClipImage payload
	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 1, 2, 3, 4}
	imgClip, _, err := e.s.data.Clips.Add(apps.Captured{PNG: pngBytes, W: 120, H: 80})
	if err != nil {
		t.Fatalf("Clips.Add image: %v", err)
	}
	if _, _, err := e.s.data.Clips.Add(apps.Captured{Text: "newer text"}); err != nil {
		t.Fatalf("Clips.Add text: %v", err)
	}
	e.s.recopyClip(imgClip)
	list := e.s.data.Clips.Search("", "", 0)
	if len(list) == 0 || list[0].Kind != apps.ClipImage || list[0].ID != imgClip.ID {
		t.Fatalf("expected recopyClip to move ClipImage %s to top without losing image payload, got %+v", imgClip.ID, list)
	}

	// 3. Switching workbench session clears wbPreviewFile
	e.s.ShowConsole("test")
	wbA := e.s.StartWorkbenchSession("WB A")
	e.s.console.wbPreviewFile = "/tmp/old_preview.go"
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	wbB := e.s.StartWorkbenchSession("WB B")
	_ = wbA
	_ = wbB
	settle(ct)
	if e.s.console.wbPreviewFile != "" {
		t.Fatalf("expected wbPreviewFile cleared on session switch, got %q", e.s.console.wbPreviewFile)
	}

	// 4. Script modal has Run button and shows validation toast on empty save
	ext := wbExt(e.s)
	ext.scriptModalOpen = true
	ext.scriptDraft = ""
	e.s.invalidate()
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, e.s.tr("立即运行", "Run Now")) {
		t.Fatalf("expected Script modal to render Run button, got: %s", joined)
	}
	ct.Click(e.s.tr("保存脚本", "Save Script"))
	settle(ct)
	if ext.noticeText == "" || !ext.scriptModalOpen {
		t.Fatalf("expected empty save to show validation notice and keep modal open, notice=%q open=%v", ext.noticeText, ext.scriptModalOpen)
	}
}
