package shell

import (
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/theme"
)

// Compile-time check for the cross-boundary liveModeController interface
// consumed by control_bridge.go (UNIFIED_LITE_CHAT_BOARD_CLI_ARCH.md §4).
var _ interface {
	ActiveMode() string
	SwitchMode(mode, source string) error
	DraftText(sessID string) string
	SetDraftText(sessID, text string)
} = (*Shell)(nil)

type unifiedTrackingBackend struct {
	*agent.Fake
	mu         sync.Mutex
	models     [][2]string
	usage      agent.SessionUsage
	compactCnt int
}

func (b *unifiedTrackingBackend) SetModel(model, thinking string) error {
	b.mu.Lock()
	b.models = append(b.models, [2]string{model, thinking})
	b.mu.Unlock()
	return nil
}

func (b *unifiedTrackingBackend) SessionStats() agent.SessionUsage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.usage
}

func (b *unifiedTrackingBackend) Compact(instructions string) error {
	b.mu.Lock()
	b.compactCnt++
	b.mu.Unlock()
	return nil
}

func (b *unifiedTrackingBackend) CurrentSessionFile() string { return "" }
func (b *unifiedTrackingBackend) SwitchSession(string) ([]agent.SessionMessage, error) {
	return nil, nil
}
func (b *unifiedTrackingBackend) NewSessionFile(string) (string, error) { return "", nil }
func (b *unifiedTrackingBackend) SetSessionName(string)                 {}
func (b *unifiedTrackingBackend) SessionMessages() []agent.SessionMessage {
	return nil
}

func (b *unifiedTrackingBackend) lastModel() (string, string, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.models) == 0 {
		return "", "", 0
	}
	last := b.models[len(b.models)-1]
	return last[0], last[1], len(b.models)
}

func (b *unifiedTrackingBackend) compacts() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.compactCnt
}

func TestUnifiedModeTransitionsAndZoom(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)

	// NormalizeUIMode accepts canonical and legacy aliases and rejects invalid modes.
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"lite", ModeLite, true},
		{" LITE ", ModeLite, true},
		{"chat", ModeChat, true},
		{"panel", ModeChat, true},
		{"board", ModeBoard, true},
		{"console", ModeBoard, true},
		{"unknown", "", false},
	}
	for _, tc := range cases {
		got, ok := NormalizeUIMode(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("NormalizeUIMode(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}

	if err := e.s.SwitchMode("bogus", "test"); err == nil {
		t.Fatalf("expected error for invalid mode")
	}

	// Start hidden, switch Lite -> Chat -> Board -> Chat -> Lite -> hidden.
	if got := e.s.ActiveMode(); got != "hidden" {
		t.Fatalf("initial ActiveMode = %q, want hidden", got)
	}
	if err := e.s.SwitchMode("lite", "test"); err != nil {
		t.Fatalf("SwitchMode(lite): %v", err)
	}
	if got := e.s.ActiveMode(); got != ModeLite {
		t.Fatalf("ActiveMode = %q, want %q", got, ModeLite)
	}

	// ZoomUpMode (⌘E): Lite -> Chat -> Board -> Chat
	if next := e.s.ZoomUpMode("test"); next != ModeChat || e.s.ActiveMode() != ModeChat {
		t.Fatalf("ZoomUpMode from Lite = %q (active=%q), want chat", next, e.s.ActiveMode())
	}
	if next := e.s.ZoomUpMode("test"); next != ModeBoard || e.s.ActiveMode() != ModeBoard {
		t.Fatalf("ZoomUpMode from Chat = %q (active=%q), want board", next, e.s.ActiveMode())
	}
	if next := e.s.ZoomUpMode("test"); next != ModeChat || e.s.ActiveMode() != ModeChat {
		t.Fatalf("ZoomUpMode from Board = %q (active=%q), want chat", next, e.s.ActiveMode())
	}

	// Switch using legacy alias "console" -> Board, then ZoomDownMode: Board -> Chat -> Lite -> hidden
	if err := e.s.SwitchMode("console", "test"); err != nil {
		t.Fatalf("SwitchMode(console): %v", err)
	}
	if e.s.ActiveMode() != ModeBoard {
		t.Fatalf("ActiveMode after console alias = %q, want board", e.s.ActiveMode())
	}
	if next := e.s.ZoomDownMode("test"); next != ModeChat || e.s.ActiveMode() != ModeChat {
		t.Fatalf("ZoomDownMode from Board = %q (active=%q), want chat", next, e.s.ActiveMode())
	}
	if next := e.s.ZoomDownMode("test"); next != ModeLite || e.s.ActiveMode() != ModeLite {
		t.Fatalf("ZoomDownMode from Chat = %q (active=%q), want lite", next, e.s.ActiveMode())
	}
	if next := e.s.ZoomDownMode("test"); next != "hidden" || e.s.ActiveMode() != "hidden" {
		t.Fatalf("ZoomDownMode from Lite = %q (active=%q), want hidden", next, e.s.ActiveMode())
	}

	// SwitchMode("hide", "cli") hides any visible surface cleanly.
	if err := e.s.SwitchMode(ModeBoard, "test"); err != nil {
		t.Fatalf("SwitchMode(board): %v", err)
	}
	if err := e.s.SwitchMode("hide", "cli"); err != nil {
		t.Fatalf("SwitchMode(hide): %v", err)
	}
	if e.s.ActiveMode() != "hidden" {
		t.Fatalf("ActiveMode after hide = %q, want hidden", e.s.ActiveMode())
	}
}

func TestUnifiedDraftContinuityAcrossModesAndSessions(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)

	// Start in Lite, type a draft + attach clipboard + reply quote.
	if err := e.s.SwitchMode(ModeLite, "test"); err != nil {
		t.Fatalf("SwitchMode(lite): %v", err)
	}
	e.s.SetDraftText(mainSessionID, "半截消息：帮我整理本周路线图")
	e.s.SetDraftAttached(mainSessionID, "附件剪贴板片段")
	e.s.SetDraftReplyQuote(mainSessionID, "Agent Lite", "上一条回复摘要", 7)

	// ZoomUp: Lite -> Chat (Panel) preserves text, attachment, and reply quote.
	e.s.ZoomUpMode("lite")
	if e.s.ActiveMode() != ModeChat {
		t.Fatalf("expected ModeChat, got %q", e.s.ActiveMode())
	}
	if e.s.chat.input != "半截消息：帮我整理本周路线图" || e.s.console.inputDraft != "半截消息：帮我整理本周路线图" {
		t.Fatalf("draft not synced to Chat: chat=%q console=%q", e.s.chat.input, e.s.console.inputDraft)
	}
	if e.s.chat.attached != "附件剪贴板片段" {
		t.Fatalf("attached lost on Lite->Chat: %q", e.s.chat.attached)
	}
	if e.s.console.replyQuoteText != "上一条回复摘要" || e.s.console.replyQuoteMsgID != 7 {
		t.Fatalf("reply quote lost on Lite->Chat: %q #%d", e.s.console.replyQuoteText, e.s.console.replyQuoteMsgID)
	}

	// Render PanelView and verify reply quote + attachment show cleanly with 0 errors.
	pt := ui.NewTester(e.s.PanelView, panelW, 640)
	settle(pt)
	pTexts := strings.Join(pt.Texts(), " | ")
	if !strings.Contains(pTexts, "上一条回复摘要") || !strings.Contains(pTexts, "附件剪贴板片段") {
		t.Fatalf("PanelView missing carried quote/attachment; texts=%s", pTexts)
	}

	// ZoomUp: Chat -> Board (Console) preserves exact draft + attachment + quote.
	e.s.ZoomUpMode("panel")
	if e.s.ActiveMode() != ModeBoard {
		t.Fatalf("expected ModeBoard, got %q", e.s.ActiveMode())
	}
	ct := ui.NewTester(e.s.ConsoleView, 1180, 760)
	settle(ct)
	if got := e.s.DraftText(mainSessionID); got != "半截消息：帮我整理本周路线图" {
		t.Fatalf("DraftText after Chat->Board = %q", got)
	}
	cTexts := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(cTexts, "上一条回复摘要") || !strings.Contains(cTexts, "附件剪贴板片段") {
		t.Fatalf("ConsoleView missing carried quote/attachment; texts=%s", cTexts)
	}

	// Per-session draft isolation: switch to a side chat, write a separate draft, switch back.
	e.s.startSideChat("设计评审旁聊", "")
	sideID := e.s.sess.activeID
	settle(ct)
	if e.s.console.inputDraft != "" || e.s.chat.input != "" {
		t.Fatalf("new side chat should start with empty draft; got chat=%q console=%q", e.s.chat.input, e.s.console.inputDraft)
	}
	e.s.SetDraftText(sideID, "旁聊独立草稿")
	settle(ct)

	// Switch back to Main Chat: Main Chat's draft is restored intact.
	e.s.switchSession(mainSessionID)
	settle(ct)
	if got := e.s.console.inputDraft; got != "半截消息：帮我整理本周路线图" {
		t.Fatalf("Main draft not restored after side chat switch; got %q", got)
	}
	if got := e.s.DraftText(sideID); got != "旁聊独立草稿" {
		t.Fatalf("Side draft lost after switching back to Main; got %q", got)
	}

	// ClearDraft clears across all surfaces simultaneously.
	e.s.ClearDraft(mainSessionID)
	if e.s.chat.input != "" || e.s.console.inputDraft != "" || e.s.DraftText(mainSessionID) != "" {
		t.Fatalf("ClearDraft did not clear all surfaces: chat=%q console=%q bus=%q", e.s.chat.input, e.s.console.inputDraft, e.s.DraftText(mainSessionID))
	}
}

func TestUnifiedEnsureLiteSafeSessionAndBadge(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)

	// Open a coding Workbench session in Board with an in-progress code draft.
	_ = e.s.SwitchMode(ModeBoard, "test")
	wb := e.s.StartWorkbenchSession("核心引擎重构")
	e.s.SetDraftText(wb.ID, "refactor pigo stream loop")

	// Switching to Lite MUST trigger EnsureLiteSafeSession -> routes to Main Chat
	// while preserving the Workbench's own draft untouched!
	if err := e.s.SwitchMode(ModeLite, "test"); err != nil {
		t.Fatalf("SwitchMode(lite): %v", err)
	}
	if e.s.sess.activeID != mainSessionID {
		t.Fatalf("expected Lite to safely switch away from workbench %q to %q, got %q", wb.ID, mainSessionID, e.s.sess.activeID)
	}
	if got := e.s.DraftText(wb.ID); got != "refactor pigo stream loop" {
		t.Fatalf("workbench draft should remain preserved, got %q", got)
	}
	if got := e.s.ActiveSessionBadgeLabel(); got != "" {
		t.Fatalf("Main Chat should have empty ActiveSessionBadgeLabel, got %q", got)
	}

	// Side Chat in Lite is allowed and displays a subtle session badge pill with 1-click return.
	e.s.startSideChat("周报梳理", "")
	sideID := e.s.sess.activeID
	if switched, _ := e.s.EnsureLiteSafeSession(); switched {
		t.Fatalf("EnsureLiteSafeSession should allow regular side chats")
	}
	badge := e.s.ActiveSessionBadgeLabel()
	if !strings.Contains(badge, "周报梳理") {
		t.Fatalf("expected side chat badge label to mention title, got %q", badge)
	}
	lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 540)
	settle(lt)
	lTexts := strings.Join(lt.Texts(), " | ")
	if !strings.Contains(lTexts, "周报梳理") || !strings.Contains(lTexts, "切回主聊") {
		t.Fatalf("LiteView missing active session badge pill for side chat %q; texts=%s", sideID, lTexts)
	}
	if err := lt.Click("切回主聊"); err != nil {
		t.Fatalf("click 切回主聊 failed: %v", err)
	}
	settle(lt)
	if e.s.sess.activeID != mainSessionID {
		t.Fatalf("clicking 切回主聊 should switch back to main, got %q", e.s.sess.activeID)
	}

	// Direct liteSubmit while a workbench is forced active still guards and routes to Main Chat!
	e.s.switchSession(wb.ID)
	e.s.chat.input = "顺便帮我记个买牛奶待办"
	e.s.liteSubmit(true)
	if e.s.sess.activeID != mainSessionID {
		t.Fatalf("liteSubmit must guard workbench and dispatch into main, got active=%q", e.s.sess.activeID)
	}
}

func TestUnifiedThemeModelAndContextPillConsistency(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)

	mainB := &unifiedTrackingBackend{
		Fake: agent.NewFake(),
		usage: agent.SessionUsage{
			Input:         10_000,
			CacheRead:     38_000,
			Output:        1_200,
			Total:         49_200,
			ContextTokens: 48_000,
			ContextWindow: 1_000_000,
			LastInput:     400,
			LastCacheRead: 19_600,
		},
	}
	sideB := &unifiedTrackingBackend{Fake: agent.NewFake()}
	e.s.backend = mainB
	e.s.sessRT.mu.Lock()
	e.s.sessRT.backends = map[string]agent.Backend{
		mainSessionID: mainB,
		"side-1":      sideB,
	}
	e.s.sessRT.mu.Unlock()

	// 1. Unified ApplyThemeSkin updates runtime tokens, Settings, and themeSig.
	if err := e.s.ApplyThemeSkin("invalid-skin"); err == nil {
		t.Fatalf("expected error on invalid theme skin")
	}
	if err := e.s.ApplyThemeSkin(theme.SkinDark); err != nil {
		t.Fatalf("ApplyThemeSkin(dark): %v", err)
	}
	if theme.Skin() != theme.SkinDark || e.s.settings.get().Theme != theme.SkinDark {
		t.Fatalf("ApplyThemeSkin did not sync runtime & settings: runtime=%q settings=%q", theme.Skin(), e.s.settings.get().Theme)
	}
	if err := e.s.ApplyThemeSkin(theme.SkinPaper); err != nil {
		t.Fatalf("ApplyThemeSkin(paper): %v", err)
	}

	// 2. Unified ApplyModelThinking updates Settings, active session record, s.backend, and sessRT.backends.
	if err := e.s.ApplyModelThinking("nonexistent-model", "high"); err == nil {
		t.Fatalf("expected error on unsupported model")
	}
	if err := e.s.ApplyModelThinking("deepseek-v4-pro", "high"); err != nil {
		t.Fatalf("ApplyModelThinking(pro, high): %v", err)
	}
	if st := e.s.settings.get(); st.Model != "deepseek-v4-pro" || st.Thinking != "high" {
		t.Fatalf("Settings model/thinking = (%q, %q), want (deepseek-v4-pro, high)", st.Model, st.Thinking)
	}
	if rec := e.s.activeSession(); rec == nil || rec.Model != "deepseek-v4-pro" || rec.Thinking != "high" {
		t.Fatalf("activeSession model/thinking not updated: %+v", rec)
	}
	if m, th, cnt := mainB.lastModel(); cnt == 0 || m != "deepseek-v4-pro" || th != "high" {
		t.Fatalf("main backend did not receive SetModel(pro, high): got (%q, %q, %d)", m, th, cnt)
	}
	if m, th, cnt := sideB.lastModel(); cnt == 0 || m != "deepseek-v4-pro" || th != "high" {
		t.Fatalf("side backend did not receive SetModel(pro, high): got (%q, %q, %d)", m, th, cnt)
	}

	// 3. ApplyAutoApproveLocal mutates Settings cleanly.
	e.s.ApplyAutoApproveLocal(false)
	if e.s.settings.get().EffectiveAutoApproveLocal() {
		t.Fatalf("expected AutoApproveLocal=false")
	}
	e.s.ApplyAutoApproveLocal(true)
	if !e.s.settings.get().EffectiveAutoApproveLocal() {
		t.Fatalf("expected AutoApproveLocal=true")
	}

	// 4. Unified RenderUnifiedContextPill renders consistently in BOTH L2 Chat (Panel) and L3 Board (Console)
	// against the 1M model's 800k compaction budget (48k/800k = 6%).
	pt := ui.NewTester(e.s.PanelView, panelW, 640)
	settle(pt)
	if !pt.HasText("上下文 6% · 48.0k/800k") {
		t.Fatalf("PanelView expected unified context pill '上下文 6%% · 48.0k/800k'; texts=%q", pt.Texts())
	}

	_ = e.s.SwitchMode(ModeBoard, "test")
	e.s.consoleSwitchView(cViewChat)
	ct := ui.NewTester(e.s.ConsoleView, 1180, 760)
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "上下文 6% · 48.0k/800k") {
		t.Fatalf("ConsoleView expected unified context pill '上下文 6%% · 48.0k/800k'; texts=%q", ct.Texts())
	}

	// Clicking the context pill opens the Context & Steward Inspector Popover,
	// and clicking "立即压缩" triggers compaction on the active backend.
	if err := ct.Click("上下文 6% · 48.0k/800k"); err != nil {
		t.Fatalf("click compact context pill: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "上下文与分段管家") {
		t.Fatalf("expected Context & Steward popover to open; texts=%q", ct.Texts())
	}
	if err := ct.Click("立即压缩"); err != nil {
		t.Fatalf("click 立即压缩 inside Context & Steward popover: %v", err)
	}
	settle(ct)
	// compactActiveSession runs compaction asynchronously; verify compaction flag/backend was triggered.
	if !e.s.isSessionCompacting(mainSessionID) && mainB.compacts() == 0 {
		t.Fatalf("expected clicking 立即压缩 in context popover to trigger compactActiveSession")
	}
}
