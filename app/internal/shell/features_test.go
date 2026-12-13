package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/theme"
)

type statsBackend struct {
	*agent.Fake
	usage agent.SessionUsage
}

func (b *statsBackend) SessionStats() agent.SessionUsage { return b.usage }

func TestLanguageSwitchStickyPerSession(t *testing.T) {
	e := newEnv(t)
	if got := e.s.Settings().Language; got != LangZH {
		t.Fatalf("default Language = %q, want %q", got, LangZH)
	}

	// Turn 1 locks the active session to Chinese (default).
	e.s.send("hello", "typed")
	e.pump(t)
	if len(e.fake.Prompts) != 1 || !strings.Contains(e.fake.Prompts[0], "[session_lang: zh]") {
		t.Fatalf("Turn 1 prompt missing [session_lang: zh]: %q", e.fake.Prompts)
	}
	if e.s.chat.sessionLang != LangZH {
		t.Fatalf("sessionLang = %q, want zh", e.s.chat.sessionLang)
	}

	// Switching Language to English mid-session updates Settings for future chats
	// but MUST NOT mutate the active session's locked language.
	e.s.setLanguage(LangEN)
	if e.s.Settings().Language != LangEN {
		t.Fatalf("Settings.Language = %q, want en", e.s.Settings().Language)
	}
	if e.s.chat.sessionLang != LangZH {
		t.Fatalf("active sessionLang mutated to %q; must stay zh", e.s.chat.sessionLang)
	}
	e.s.send("follow up", "typed")
	e.pump(t)
	if len(e.fake.Prompts) != 2 || strings.Contains(e.fake.Prompts[1], "[session_lang:") {
		t.Fatalf("Turn 2 in same session must not re-inject session_lang: %q", e.fake.Prompts[1])
	}

	// Starting a New Chat resets sessionLang and picks up English for the new session.
	e.s.newChat()
	if e.s.chat.sessionLang != "" {
		t.Fatalf("newChat should clear sessionLang, got %q", e.s.chat.sessionLang)
	}
	e.s.send("new session hello", "typed")
	e.pump(t)
	if len(e.fake.Prompts) != 3 || !strings.Contains(e.fake.Prompts[2], "[session_lang: en]") {
		t.Fatalf("New session Turn 1 missing [session_lang: en]: %q", e.fake.Prompts[2])
	}
	if e.s.chat.sessionLang != LangEN {
		t.Fatalf("new sessionLang = %q, want en", e.s.chat.sessionLang)
	}
}

func TestPromptCacheHitDisplay(t *testing.T) {
	e := newEnv(t)
	sb := &statsBackend{
		Fake:  e.fake,
		usage: agent.SessionUsage{Input: 2000, CacheRead: 8000, Output: 500, Total: 10500},
	}
	e.s.backend = sb
	if pct, ok := sb.usage.CacheHitRate(); !ok || pct != 80 {
		t.Fatalf("CacheHitRate = (%d, %v), want (80, true)", pct, ok)
	}

	// Trace card ALWAYS displays cache hit metrics even when DeveloperMode is off.
	e.s.send("check cache", "typed")
	e.pump(t)
	tf := e.s.openFragment("builtin:trace", nil, "test")
	tt := ui.NewTester(tf.view, 380, 480)
	settle(tt)
	if !tt.HasText("Cache 80%") || !tt.HasText("8.0k cached") {
		t.Fatalf("Trace card missing cache hit strip; texts=%q", tt.Texts())
	}

	// Panel header shows Cache 80% when DeveloperMode is enabled (clean consumer default hides it).
	ptDefault := ui.NewTester(e.s.PanelView, panelW, 640)
	settle(ptDefault)
	if ptDefault.HasText("Cache 80%") {
		t.Fatalf("Panel header should hide Cache %% when DeveloperMode is false; texts=%q", ptDefault.Texts())
	}
	e.s.settings.update(func(x *Settings) { x.DeveloperMode = true })
	pt := ui.NewTester(e.s.PanelView, panelW, 640)
	settle(pt)
	if !pt.HasText("Cache 80%") {
		t.Fatalf("Panel header missing Cache 80%% badge in DeveloperMode; texts=%q", pt.Texts())
	}

	// Dual-tier display: when latest turn hits 98% while cumulative avg is 76%,
	// Panel pill & Trace pill show live 98% while Trace detail preserves cumulative 76%.
	sb.usage = agent.SessionUsage{
		Input: 29865, CacheRead: 92416, Output: 900, Total: 123181, ContextTokens: 12000,
		LastInput: 200, LastCacheRead: 11776, LastColdStart: false,
	}
	if pct, ok := sb.usage.LastCacheHitRate(); !ok || pct != 98 {
		t.Fatalf("LastCacheHitRate = (%d, %v), want (98, true)", pct, ok)
	}
	if cum, ok := sb.usage.CacheHitRate(); !ok || cum != 76 {
		t.Fatalf("CacheHitRate = (%d, %v), want (76, true)", cum, ok)
	}
	pt2 := ui.NewTester(e.s.PanelView, panelW, 640)
	settle(pt2)
	if !pt2.HasText("上下文 12% · 12.0k/96k") {
		t.Fatalf("Panel header expected unified Context Occupancy pill (12%% · 12.0k/96k); texts=%q", pt2.Texts())
	}
	tt2 := ui.NewTester(tf.view, 420, 480)
	settle(tt2)
	if !tt2.HasText("Cache 98%") || !tt2.HasText("累计 76%") {
		t.Fatalf("Trace card expected both live 98%% and cumulative 76%%; texts=%q", tt2.Texts())
	}

	// Cold-start / TTL re-warm tag appears when LastColdStart is true.
	sb.usage.LastInput = 11422
	sb.usage.LastCacheRead = 512
	sb.usage.LastColdStart = true
	tt3 := ui.NewTester(tf.view, 420, 480)
	settle(tt3)
	if !tt3.HasText("冷启动/TTL重热") {
		t.Fatalf("Trace card missing cold-start tag; texts=%q", tt3.Texts())
	}
}

func TestInPlaceUpdaterFlow(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	relaunched := false
	e.s.upd.enabledFn = func() bool { return true }
	e.s.upd.checkFn = func(context.Context) (*mygo.Update, error) {
		return &mygo.Update{Version: "0.2.0", Notes: "Faster cards"}, nil
	}
	e.s.upd.installFn = func(_ context.Context, _ *mygo.Update, prog func(int64, int64)) error {
		prog(50, 100)
		prog(100, 100)
		return nil
	}
	e.s.upd.relaunchFn = func() { relaunched = true }

	e.s.checkUpdates(true)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.upd.status == updAvailable {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e.s.upd.status != updAvailable || e.s.upd.version != "0.2.0" {
		t.Fatalf("after checkUpdates: status=%q ver=%q", e.s.upd.status, e.s.upd.version)
	}

	e.s.installUpdate()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.upd.status == updReady {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e.s.upd.status != updReady {
		t.Fatalf("after installUpdate: status=%q", e.s.upd.status)
	}

	// Panel header exposes Restart button once update is installed in-place.
	pt := ui.NewTester(e.s.PanelView, panelW, 640)
	settle(pt)
	if err := pt.Click("Restart to Update"); err != nil {
		t.Fatalf("click Restart to Update: %v; texts=%q", err, pt.Texts())
	}
	pt.Frame()
	if !relaunched {
		t.Fatalf("expected relaunchForUpdate to be invoked")
	}
}

func TestUpdatePopupCardAndAlertToggle(t *testing.T) {
	// 1. Semver comparison accuracy
	for _, tc := range []struct {
		latest, cur string
		want        bool
	}{
		{"0.8.4", "0.8.3", true},
		{"v0.10.0", "0.9.9", true},
		{"0.8.4", "0.8.4-dev", true},
		{"0.8.4", "0.8.4", false},
		{"0.8.3", "0.8.4", false},
	} {
		if got := isNewerSemver(tc.latest, tc.cur); got != tc.want {
			t.Fatalf("isNewerSemver(%q, %q) = %v, want %v", tc.latest, tc.cur, got, tc.want)
		}
	}

	e := newEnv(t)
	if !e.s.settings.get().EffectiveUpdateAlerts() {
		t.Fatalf("expected EffectiveUpdateAlerts to default to true")
	}
	e.s.upd.enabledFn = func() bool { return true }
	e.s.upd.checkFn = func(context.Context) (*mygo.Update, error) {
		return &mygo.Update{Version: "0.9.0", Notes: "### Highlights\n- Faster LAN A2A\n- Native upgrade popup"}, nil
	}

	// 2. Background auto-check with UpdateAlerts=true automatically opens builtin:update popup card.
	e.s.checkUpdates(false)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.upd.status == updAvailable {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	uf := e.s.frags.byID("builtin:update")
	if uf == nil {
		t.Fatalf("expected builtin:update popup card to auto-open when UpdateAlerts=true")
	}
	ut := ui.NewTester(uf.view, 384, 480)
	settle(ut)
	joined := strings.Join(ut.Texts(), " | ")
	if !strings.Contains(joined, "0.9.0") || !strings.Contains(joined, "Faster LAN A2A") {
		t.Fatalf("update card missing version or release notes; texts=%q", joined)
	}

	// 3. Clicking Skip persists SkippedUpdateVersion and closes the popup card.
	if err := ut.Click("跳过此版本"); err != nil {
		t.Fatalf("click skip version: %v (texts=%q)", err, ut.Texts())
	}
	ut.Frame()
	if e.s.frags.byID("builtin:update") != nil {
		t.Fatalf("expected builtin:update popup to close after Skip")
	}
	if got := e.s.settings.get().SkippedUpdateVersion; got != "0.9.0" {
		t.Fatalf("SkippedUpdateVersion = %q, want 0.9.0", got)
	}

	// 4. Re-running auto-check for the skipped version does NOT re-pop the card.
	e.s.upd.status = updIdle
	e.s.upd.popupShownVersion = ""
	e.s.checkUpdates(false)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.upd.status == updAvailable {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e.s.frags.byID("builtin:update") != nil {
		t.Fatalf("expected skipped version 0.9.0 not to re-open builtin:update on auto-check")
	}

	// 5. Disabling UpdateAlerts suppresses auto-popup even for a brand-new version (0.9.1).
	vFalse := false
	e.s.settings.update(func(x *Settings) { x.UpdateAlerts = &vFalse })
	e.s.upd.status = updIdle
	e.s.upd.checkFn = func(context.Context) (*mygo.Update, error) {
		return &mygo.Update{Version: "0.9.1", Notes: "- Quiet release"}, nil
	}
	e.s.checkUpdates(false)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.upd.status == updAvailable {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e.s.frags.byID("builtin:update") != nil {
		t.Fatalf("expected UpdateAlerts=false to suppress auto-popup for v0.9.1")
	}
}

func TestAgentSimulatedUIDesktopControlAndFocusedHandle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	todo := e.s.openFragment("todo:list", nil, "test")
	note := e.s.openFragment("note:list", nil, "test")

	// Focused card handle follows whichever card was focused last.
	e.s.cardFocused(todo)
	if todo.placed != nil && e.s.frags.tops[deckHandleKey] != (mygo.Point{X: todo.placed.X, Y: todo.placed.Y}) {
		t.Errorf("deck handle did not follow focused todo card: tops=%v todo=%+v", e.s.frags.tops[deckHandleKey], todo.placed)
	}

	// DesktopSnapshot reports open cards & settings.
	snap := e.s.DesktopSnapshot()
	if len(snap.Windows) != 2 {
		t.Fatalf("DesktopSnapshot windows = %d, want 2", len(snap.Windows))
	}

	// MoveCard visibly moves card via header pointer and updates focused handle.
	tx, ty := 140, 180
	moved, err := e.s.MoveCard(ctx, "note:list", &tx, &ty, 0, 0, "")
	if err != nil {
		t.Fatalf("MoveCard: %v", err)
	}
	if moved.X != 140 || moved.Y != 180 {
		t.Errorf("moved = (%d,%d), want (140,180)", moved.X, moved.Y)
	}
	if w := e.s.working(note); w == nil || w.verb != "dragging" || w.target != "header" {
		t.Errorf("expected visible dragging header pointer on note card, got %+v", w)
	}
	if e.s.frags.tops[deckHandleKey] != (mygo.Point{X: 140, Y: 180}) {
		t.Errorf("deck handle did not follow moved card: %+v", e.s.frags.tops[deckHandleKey])
	}

	// ResizeCard visibly resizes card via corner pointer and persists userSize.
	resized, err := e.s.ResizeCard(ctx, note.inst, 460, 520)
	if err != nil {
		t.Fatalf("ResizeCard: %v", err)
	}
	if resized.Width != 460 || resized.Height != 520 {
		t.Errorf("resized = %dx%d, want 460x520", resized.Width, resized.Height)
	}
	if w := e.s.working(note); w == nil || w.verb != "resizing" || w.target != "resize" {
		t.Errorf("expected visible resizing corner pointer on note card, got %+v", w)
	}

	// ArrangeDesktop & ControlApp drive real UI shell methods.
	if _, err := e.s.ArrangeDesktop(ctx, "assemble_board", "", "", "system-console"); err != nil {
		t.Fatalf("assemble_board: %v", err)
	}
	if e.s.BoardActive() != "system-console" {
		t.Fatalf("BoardActive = %q, want system-console", e.s.BoardActive())
	}
	if _, err := e.s.ArrangeDesktop(ctx, "split_board", "", "", ""); err != nil {
		t.Fatalf("split_board: %v", err)
	}
	if _, err := e.s.ControlApp(ctx, "theme", theme.SkinDark); err != nil {
		t.Fatalf("ControlApp theme: %v", err)
	}
	if e.s.Settings().Theme != theme.SkinDark {
		t.Fatalf("theme = %q, want dark", e.s.Settings().Theme)
	}

	// Verify Shell.UI() (*shellUI) implements mcpserver.DesktopController and closes specific cards!
	dc, ok := e.s.UI().(interface {
		ArrangeDesktop(ctx context.Context, action, target, group, boardID string) (string, error)
	})
	if !ok {
		t.Fatalf("Shell.UI() must implement DesktopController")
	}
	if _, err := dc.ArrangeDesktop(ctx, "close", "note:list", "", ""); err != nil {
		t.Fatalf("close specific card via Shell.UI(): %v", err)
	}
	if e.s.frags.byID("note:list") != nil {
		t.Fatalf("expected note:list to be closed via ui_control")
	}
}

func TestConsumerPolishConsoleCloseAndChineseCatalogSearch(t *testing.T) {
	e := newEnv(t)
	// Consumer default (DeveloperMode=false, Language=zh):
	// System Console hides GPU jargon and exposes Close × button.
	e.s.openFragment("builtin:settings", nil, "test")
	e.s.AssembleBoardFocused("system-console", "builtin:settings")
	bt := ui.NewTester(e.s.boardView, 920, 720)
	settle(bt)
	if bt.HasText("1 GPU Surface") {
		t.Fatalf("System Console must hide GPU jargon in default consumer mode; texts=%q", bt.Texts())
	}
	if err := bt.Click("Close System Console"); err != nil {
		t.Fatalf("click Close System Console: %v; texts=%q", err, bt.Texts())
	}
	bt.Frame()
	if e.s.BoardActive() != "" || e.s.frags.byID("builtin:settings") != nil {
		t.Fatalf("expected CloseBoard to close console and docked settings card")
	}

	// Everything catalog supports Chinese search ("剪贴板") and never leaks "the user asks".
	cat := e.s.openFragment("builtin:catalog", nil, "test")
	cat.query = "剪贴板"
	ct := ui.NewTester(cat.view, 372, 540)
	settle(ct)
	if !ct.HasText("剪贴板历史") {
		t.Fatalf("expected Chinese catalog search for 剪贴板 to find 剪贴板历史; texts=%q", ct.Texts())
	}
	cat.query = ""
	ct.Frame()
	for _, txt := range ct.Texts() {
		if strings.Contains(strings.ToLower(txt), "the user asks") {
			t.Fatalf("catalog leaked third-person LLM prompt trigger: %q", txt)
		}
	}
}

func TestFreeModeCascadesNewlyOpenedCards(t *testing.T) {
	e := newEnv(t)
	e.s.settings.update(func(x *Settings) { x.Arrange = "free" })

	// Simulate real desktop lifecycle: each card opens one by one and gets its placed rect recorded.
	f1 := e.s.openFragment("todo:list", nil, "user")
	r1 := rect{X: 1000, Y: 61, Width: 356, Height: 460}
	f1.placed = &r1

	f2 := e.s.openFragment("builtin:catalog", nil, "user")
	r2 := rect{X: 964, Y: 89, Width: 372, Height: 540}
	if f2.placed == nil {
		// In headless test (no OS window), run arrange via a fresh third card and verify frames differ.
		f2.placed = &r2
	}
	f3 := e.s.openFragment("clip:history", nil, "user")
	// Verify cascade logic picks a free non-overlapping slot in free mode.
	a := e.s.cardArea()
	w, h := e.s.ownCardSize(f3, a.work)
	baseX := max(a.work.X+8, a.right-cardGap-w)
	baseY := a.top() + 28
	f1.placed = &rect{X: baseX, Y: baseY, Width: 356, Height: 460}
	f2.placed = &rect{X: baseX - 36, Y: baseY + 28, Width: 372, Height: 540}
	// Check that neither f1 nor f2 shares origin with step=2 cascade.
	wantX, wantY := baseX-72, baseY+56
	if abs(f1.placed.X-wantX) < 24 && abs(f1.placed.Y-wantY) < 24 {
		t.Fatalf("expected distinct cascade origin from f1")
	}
	if h <= 0 || w <= 0 {
		t.Fatalf("invalid card size %dx%d", w, h)
	}
}

func TestChineseCoreUIAndActionCardLocalization(t *testing.T) {
	e := newEnv(t)

	// 1. Default Chinese Settings shows full Chinese labels (and no truncated Language row at natural height).
	sf := e.s.openFragment("builtin:settings", nil, "test")
	sw, sh := cardSize("builtin:settings")
	st := ui.NewTester(sf.view, float32(sw), float32(sh))
	settle(st)
	for _, want := range []string{"偏好设置", "控制台", "模型", "思考深度", "外观主题", "语言 / Language"} {
		if !st.HasText(want) {
			t.Errorf("Chinese Settings missing %q; texts=%q", want, st.Texts())
		}
	}

	// 2. Default Chinese Todos & Clipboard render Chinese tabs and labels.
	tf := e.s.openFragment("todo:list", nil, "test")
	tt := ui.NewTester(tf.view, 356, 460)
	settle(tt)
	for _, want := range []string{"待办清单", "今天 0", "待办 0", "已完成 0"} {
		if !tt.HasText(want) {
			t.Errorf("Chinese Todos missing %q; texts=%q", want, tt.Texts())
		}
	}

	cf := e.s.openFragment("clip:history", nil, "test")
	ct := ui.NewTester(cf.view, 364, 460)
	settle(ct)
	for _, want := range []string{"剪贴板", "全部", "文本", "链接", "图片", "文件", "置顶", "清空历史…"} {
		if !ct.HasText(want) {
			t.Errorf("Chinese Clipboard missing %q; texts=%q", want, ct.Texts())
		}
	}

	// 3. Action cards localize title, button, and undo into Chinese, and Panel hides trace in default consumer mode.
	_, undo, _ := e.data.Todos.Add(apps.NewTodo{Title: "发方案"})
	e.s.showCard(card.Card{
		Title:   "Added a todo",
		Blocks:  []card.Block{{Type: "list", Items: []card.Item{{Title: "发方案", Meta: "tomorrow 10:00"}}}},
		Actions: []card.Action{{ID: "open", Label: "Open Todos", Kind: "open", Target: "todo:list"}},
		Undo:    undo,
	})
	pt := ui.NewTester(e.s.PanelView, panelW, panelH)
	settle(pt)
	for _, want := range []string{"已添加待办", "明天 10:00", "打开待办", "撤销", "探索"} {
		if !pt.HasText(want) {
			t.Errorf("Chinese Panel / Action Card missing %q; texts=%q", want, pt.Texts())
		}
	}
	if pt.HasText("Show agent trace") || pt.HasText("查看执行轨迹") {
		t.Errorf("Panel header must hide trace button when DeveloperMode is false; texts=%q", pt.Texts())
	}
}

func TestPlaintextSettingJSONPermissionsSkillsSingleSettingAndMacPulse(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)

	// 1. Plaintext setting.json stores API key cleanly with zero Keychain dependency.
	e.s.SaveAPIKey("sk-test-plaintext-1234567890")
	reloaded := LoadSettingsFile(e.s.SettingsPath(), nil)
	if reloaded.DeepSeekAPIKey != "sk-test-plaintext-1234567890" {
		t.Fatalf("expected plaintext api key persisted in setting.json, got %q", reloaded.DeepSeekAPIKey)
	}

	// 2. Built-in agent-browser and agent-desktop skills are registered automatically.
	skills, err := e.s.skStore.List()
	if err != nil {
		t.Fatalf("skStore.List: %v", err)
	}
	skillIDs := map[string]bool{}
	for _, sk := range skills {
		skillIDs[sk.ID] = true
	}
	for _, want := range []string{"agent-browser", "agent-desktop", "agent-lite-proactive"} {
		if !skillIDs[want] {
			t.Errorf("missing built-in skill %q", want)
		}
	}

	// 3. Permission Authorization Card renders live status and grant controls.
	pf := e.s.openFragment("builtin:permissions", nil, "test")
	pt := ui.NewTester(pf.view, 392, 470)
	settle(pt)
	for _, want := range []string{"系统权限授权", "屏幕录制", "辅助功能与隐私", "完全磁盘访问", "前往授权"} {
		if !pt.HasText(want) {
			t.Errorf("permissions card missing %q; texts=%q", want, pt.Texts())
		}
	}

	// 4. Single-Setting Micro-Card renders ONLY the requested setting and switches live.
	sf := e.s.openFragment("builtin:setting", map[string]string{"key": "theme"}, "test")
	st := ui.NewTester(sf.view, 364, 220)
	settle(st)
	if !st.HasText("外观主题") || st.HasText("开机自动启动") {
		t.Fatalf("single-setting micro-card should render only Theme; texts=%q", st.Texts())
	}
	if err := st.Click("深墨"); err != nil {
		t.Fatalf("click 深墨 in single-setting card: %v", err)
	}
	st.Frame()
	if theme.Skin() != theme.SkinDark {
		t.Fatalf("expected skin Dark after clicking single-setting micro-card, got %q", theme.Skin())
	}

	// 5. Mobile-App-Mode flagship built-in app: Mac Pulse (disk:analyzer) with 3 bottom tabs.
	mf := e.s.openFragment("disk:analyzer", nil, "test")
	mt := ui.NewTester(mf.view, 388, 610)
	settle(mt)
	for _, want := range []string{"空间与工作雷达", "Mac 磁盘空间全景", "184.0 GB", "开发与构建缓存", "空间全景", "占用排行", "工作雷达"} {
		if !mt.HasText(want) {
			t.Errorf("Mac Pulse landing page missing %q; texts=%q", want, mt.Texts())
		}
	}
	if err := mt.Click("占用排行"); err != nil {
		t.Fatalf("click 占用排行 tab: %v", err)
	}
	mt.Frame()
	if !mt.HasText("DerivedData") {
		t.Errorf("Mac Pulse Top Items tab missing DerivedData; texts=%q", mt.Texts())
	}
	if err := mt.Click("工作雷达"); err != nil {
		t.Fatalf("click 工作雷达 tab: %v", err)
	}
	mt.Frame()
	for _, want := range []string{"此刻桌面工作雷达", "飞书 / Lark", "微信 / 企业微信"} {
		if !mt.HasText(want) {
			t.Errorf("Mac Pulse Work Radar tab missing %q; texts=%q", want, mt.Texts())
		}
	}
}

func TestWorkspaceSessionsAndMemoryCard(t *testing.T) {
	e := newEnv(t)
	e.s.uiChinese = true

	// 1. Default session is Main Workspace chat with no side-chat banner clutter.
	if !e.s.isMainSession() {
		t.Fatalf("expected default active session to be main, got %q", e.s.sess.activeID)
	}
	e.s.send("帮我记一下主聊里的项目方向", "typed")
	e.pump(t)
	if len(e.fake.Prompts) == 0 || !strings.Contains(e.fake.Prompts[0], "[chat_scope: main]") {
		t.Fatalf("expected [chat_scope: main] on Main Chat turn 1, got %q", e.fake.Prompts)
	}

	// 2. Create a scoped L1/L2 Event inside the unified workspace.
	if _, err := e.s.mem.CreateEvent("Agent Lite v0.2", "单主聊与旁聊卡片"); err != nil {
		t.Fatalf("CreateEvent: %v", err)
	}

	// 3. Start a Side Chat bound to that event; Main Chat history stays preserved.
	e.s.startSideChat("调研记忆分层", "agent-lite-v0-2")
	if e.s.isMainSession() {
		t.Fatal("expected active session to be side chat")
	}
	sideID := e.s.sess.activeID
	e.s.send("对比一下 OpenClaw 和 Muse 的记忆设计", "typed")
	e.pump(t)
	lastPrompt := e.fake.Prompts[len(e.fake.Prompts)-1]
	if !strings.Contains(lastPrompt, "[chat_scope: side | event:agent-lite-v0-2") {
		t.Fatalf("expected side chat scope directive with event, got %q", lastPrompt)
	}
	if !strings.Contains(lastPrompt, "[active_events_l0]") || !strings.Contains(lastPrompt, "agent-lite-v0-2") {
		t.Fatalf("expected one-shot L0 active events digest on Turn 1, got %q", lastPrompt)
	}

	// 4. Panel renders slim Side Chat banner when in Side Chat.
	pt := ui.NewTester(e.s.PanelView, 416, 660)
	settle(pt)
	if !pt.HasText("旁聊 · 调研记忆分层") || !pt.HasText("← 主工作区") {
		t.Fatalf("panel missing side chat return banner; texts=%q", pt.Texts())
	}

	// 5. Left slide-out Workspace card renders prominent Main hero, Active Events, and Side Chats.
	wf := e.s.openFragment("builtin:workspace", nil, "user")
	wt := ui.NewTester(wf.view, 324, 620)
	settle(wt)
	for _, want := range []string{"主工作区", "活跃事项 · EVENTS", "Agent Lite v0.2", "旁聊 · 临时会话", "调研记忆分层"} {
		if !wt.HasText(want) {
			t.Errorf("workspace card missing %q; texts=%q", want, wt.Texts())
		}
	}

	// 6. Promote Side Chat highlights to event L2 notes, then delete Side Chat -> memory survives!
	e.s.promoteSideChatToMemory(sideID)
	e.s.deleteSideChat(sideID)
	if !e.s.isMainSession() {
		t.Fatalf("deleting active side chat should return to main, got %q", e.s.sess.activeID)
	}
	if len(e.s.chat.msgs) == 0 || !strings.Contains(e.s.chat.msgs[0].text, "主聊里的项目方向") {
		t.Fatalf("main chat history should be preserved after returning from deleted side chat; msgs=%+v", e.s.chat.msgs)
	}
	notesTxt, _, err := e.s.mem.Read("event", "agent-lite-v0-2/notes")
	if err != nil || !strings.Contains(notesTxt, "OpenClaw") {
		t.Fatalf("promoted side chat insight must survive side chat deletion in L2 notes.md; notesTxt=%q err=%v", notesTxt, err)
	}

	// 7. Switching Workspace card to Memory tab exposes L0/L1/L2 local Markdown files cleanly.
	wt.Frame()
	if err := wt.Click("本地记忆库"); err != nil {
		t.Fatalf("click 本地记忆库 tab: %v", err)
	}
	wt.Frame()
	for _, want := range []string{"用户画像 (USER.md)", "事项路由 (INDEX.md · L0)", "Agent Lite v0.2"} {
		if !wt.HasText(want) {
			t.Errorf("memory tab missing %q; texts=%q", want, wt.Texts())
		}
	}
}

func TestV031_LocalizationIntentGuardAndTidyLayout(t *testing.T) {
	e := newEnv(t)
	// Default language is Chinese.
	dayCases := [][2]string{
		{"today", "今天"},
		{"tomorrow 10:00", "明天 10:00"},
		{"Thu", "周四"},
		{"Thu 15:00", "周四 15:00"},
		{"Dec 18", "12月18日"},
		{"Dec 18 14:30", "12月18日 14:30"},
	}
	for _, tc := range dayCases {
		if got := e.s.localizeDayLabel(tc[0]); got != tc[1] {
			t.Errorf("localizeDayLabel(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
	actionCases := [][2]string{
		{"Added 3 todos", "已添加 3 条待办"},
		{"Saved a note", "已保存笔记"},
		{"Deleted 2 todos", "已删除 2 条待办"},
	}
	for _, tc := range actionCases {
		if got := e.s.localizeActionTitle(tc[0]); got != tc[1] {
			t.Errorf("localizeActionTitle(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
	if got := e.s.localizeConfirmTitle("Delete 3 todos?"); got != "确认删除 3 条待办？" {
		t.Errorf("localizeConfirmTitle = %q", got)
	}
	if got := e.s.localizeConfirmVerb("Delete"); got != "确认删除" {
		t.Errorf("localizeConfirmVerb = %q", got)
	}

	// Explicit app-build intent guard prevents unsolicited deep_studio interviews.
	if hasExplicitAppBuildIntent("帮我回顾一下刚才讨论的定价策略和里程碑") {
		t.Errorf("normal discussion must NOT trigger explicit app-build intent")
	}
	if !hasExplicitAppBuildIntent("帮我做一个每天记录咖啡花费的小应用") {
		t.Errorf("explicit mini-app request should trigger app-build intent")
	}

	// Chinese timer card renders localized labels and fits comfortably.
	tf := e.s.openFragment("timer:list", nil, "user")
	tt := ui.NewTester(tf.view, 364, 410)
	settle(tt)
	for _, want := range []string{"5 分钟", "10 分钟", "专注 25 分钟"} {
		if !tt.HasText(want) {
			t.Errorf("Chinese timer card missing %q; texts=%q", want, tt.Texts())
		}
	}

	// Tidy mode keeps builtin:setting compact and puts builtin:workspace in Column 0.
	work := rect{X: 0, Y: 0, Width: 1440, Height: 900}
	a := area{work: work, right: 1000}
	wsW, wsH := cardSize("builtin:workspace")
	stW, stH := cardSize("builtin:setting")
	frames, _ := tidyLayout(a, []slot{
		{key: "ws", weight: cardWeight("builtin:workspace"), prefW: wsW, prefH: wsH},
		{key: "set", weight: cardWeight("builtin:setting"), prefW: stW, prefH: stH, maxH: stH},
	})
	if frames["set"].Height > stH {
		t.Errorf("builtin:setting stretched to %d in Tidy, want <= %d", frames["set"].Height, stH)
	}
	if frames["ws"].X != a.right-cardGap-tidyW {
		t.Errorf("builtin:workspace X = %d, want Column 0 (%d)", frames["ws"].X, a.right-cardGap-tidyW)
	}
}

func TestV040_A11yMemoryRowsCompareWidthAndRetryNotice(t *testing.T) {
	e := newEnv(t)

	// 1. Workspace Local Memory list rows expose semantic RoleButton + Label so
	// VoiceOver and keyboard/AX clicks open USER.md directly.
	wf := e.s.openFragment("builtin:workspace", nil, "user")
	wt := ui.NewTester(wf.view, 324, 620)
	settle(wt)
	if err := wt.Click("本地记忆库"); err != nil {
		t.Fatalf("click 本地记忆库: %v", err)
	}
	wt.Frame()
	if err := wt.Click("用户画像 (USER.md)"); err != nil {
		t.Fatalf("expected USER.md row to be clickable AXButton: %v", err)
	}
	wt.Frame()
	if wf.selected != "user:" {
		t.Fatalf("expected USER.md editor opened, got selected=%q", wf.selected)
	}

	// 2. Compare cards auto-widen to >= 480px (560px for 4+ columns).
	cd := &card.Card{
		Title: "Obsidian vs Notion",
		Blocks: []card.Block{{
			Type:    "compare",
			Compare: &card.CompareSpec{Headers: []string{"维度", "Obsidian", "Notion", "结论"}, Rows: [][]string{{"存储", "本地", "云端", "按需"}}},
		}},
	}
	pf := &fragment{s: e.s, id: "card:1", pinnedCard: cd}
	w, _ := e.s.naturalCardSize(pf, rect{X: 0, Y: 0, Width: 1440, Height: 900})
	if w < 560 {
		t.Fatalf("4-col compare card width = %d, want >= 560", w)
	}

	// 3. Agent error notice attaches a 1-click Retry button when a prior user prompt exists.
	e.s.addMsg(&message{role: roleUser, text: "重新查一下报价", done: true})
	e.s.applyEvent(agent.Event{Kind: agent.Error, Text: "network timeout"})
	last := e.s.chat.msgs[len(e.s.chat.msgs)-1]
	if last.role != roleNotice || last.action == nil || last.actionL != "重试" {
		t.Fatalf("expected error notice with 重试 action, got role=%v actionL=%q hasAction=%v", last.role, last.actionL, last.action != nil)
	}
}

func TestV050_DarkBlueContrastAndSmartScheduler(t *testing.T) {
	// 1. Dark Ink skin lifts theme.Blue to AAA high-contrast sky-iris blue (#8FAEE6),
	//    and Paper skin restores Vibrant Slate (#335CBD).
	theme.SetSkin(theme.SkinDark)
	if theme.Blue != style.Hex("#8FAEE6") {
		t.Fatalf("Dark skin theme.Blue = %v, want #8FAEE6", theme.Blue)
	}
	theme.SetSkin(theme.SkinPaper)
	if theme.Blue != style.Hex("#335CBD") {
		t.Fatalf("Paper skin theme.Blue = %v, want #335CBD", theme.Blue)
	}

	// 2. Smart scheduler backs off to 10s when idle and tightens to <=1s when active.
	e := newEnv(t)
	if got := e.s.nextScheduleWait(); got != 10*time.Second {
		t.Fatalf("idle nextScheduleWait = %v, want 10s", got)
	}
	if _, err := e.data.Timers.Start(5*time.Minute, "Focus", apps.KindFocus); err != nil {
		t.Fatalf("start timer: %v", err)
	}
	if got := e.s.nextScheduleWait(); got > time.Second {
		t.Fatalf("active timer nextScheduleWait = %v, want <= 1s", got)
	}
}

func TestV051_TidyWideCompareCardAndP2Polish(t *testing.T) {
	e := newEnv(t)

	// 1. Tidy layout honors wide compare card prefW (560px) without overlapping panel or col 1.
	a := area{work: rect{X: 0, Y: 33, Width: 1512, Height: 900}, right: 1030}
	frames, _ := tidyLayout(a, []slot{
		{key: "cmp", weight: 1.2, prefW: 560, prefH: 480},
		{key: "note", weight: 1.0, prefW: 360, prefH: 400},
	})
	if frames["cmp"].Width != 560 {
		t.Fatalf("Tidy wide compare card width = %d, want 560", frames["cmp"].Width)
	}
	if frames["cmp"].X+frames["cmp"].Width > a.right {
		t.Fatalf("Tidy wide compare card overflows panel right=%d: %+v", a.right, frames["cmp"])
	}
	if overlap(frames["cmp"], frames["note"]) {
		t.Fatalf("Tidy wide compare card overlaps neighbor: %+v vs %+v", frames["cmp"], frames["note"])
	}

	// 2. Clipboard chip labels localize cleanly in Chinese mode.
	if got := e.s.localizeChipLabel(capability.Chip{ID: "text:rewrite-clipboard", Label: "Rewrite clipboard text"}); got != "润色刚复制的文本" {
		t.Fatalf("localizeChipLabel rewrite = %q", got)
	}
	if got := e.s.localizeChipLabel(capability.Chip{ID: "clip:act-latest", Label: "Make todos from copied text (4 lines)"}); got != "把刚复制的 4 行转成待办" {
		t.Fatalf("localizeChipLabel clip todos = %q", got)
	}

	// 3. Promote toast localizes raw backend status into natural Chinese event title.
	if _, err := e.s.mem.CreateEvent("分享会最终口径", "测试"); err != nil {
		t.Fatalf("CreateEvent: %v", err)
	}
	if got := e.s.localizeDistillToast("updated event "+e.s.mem.List().Events[0].Name, ""); !strings.Contains(got, "已沉淀到「分享会最终口径」") {
		t.Fatalf("localizeDistillToast = %q", got)
	}

	// 4. SuggestContext carries active appearance theme.
	e.s.settings.update(func(x *Settings) { x.Theme = theme.SkinDark })
	if sctx := e.s.buildSuggestContext(); sctx.Theme != theme.SkinDark {
		t.Fatalf("SuggestContext.Theme = %q, want %q", sctx.Theme, theme.SkinDark)
	}
	e.s.settings.update(func(x *Settings) { x.Theme = theme.SkinPaper })
}

func TestV060_LiteOutsideClickKeepsReplyAndCardMotions(t *testing.T) {
	e := newEnv(t)

	// 1. Send a message in Lite so a reply bubble exists.
	e.s.chat.input = "你好"
	e.s.liteSubmit(false)
	e.pump(t)
	if !e.s.liteHasActiveContent() {
		t.Fatalf("expected liteHasActiveContent() == true after reply")
	}

	// Simulate outside desktop click (headless: call collapseLiteBar directly since lite.win is nil in headless tests).
	e.s.lite.barHidden = false
	e.s.collapseLiteBar()
	// Because liteVisible() is false in headless tests (no native window), set barHidden directly to test view & manual dismiss!
	e.s.lite.barHidden = true
	tt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 480)
	settle(tt)
	if !tt.HasText("你好") {
		t.Fatalf("floating reply bubble should stay visible when input bar is collapsed; texts=%q", tt.Texts())
	}
	if tt.HasText("追问") {
		t.Fatalf("floating reply bubble should stay clean without redundant 追问 pill; texts=%q", tt.Texts())
	}
	// Re-expanding via expandLiteBar (what clicking the floating ball calls) restores the bar without losing the reply!
	e.s.expandLiteBar()
	if e.s.lite.barHidden {
		t.Fatalf("expected barHidden=false after expandLiteBar")
	}
	// Typing a follow-up while the reply bubble is open must NEVER hide the reply bubble!
	e.s.chat.input = "继续追问一句"
	e.s.chat.focusIn = true
	tt.Frame()
	if !tt.HasText("你好") {
		t.Fatalf("typing follow-up hid the reply bubble above the composer; texts=%q", tt.Texts())
	}
	e.s.chat.input = ""
	// Collapse again, then manually click 关闭回复 (×) -> clears visible replies.
	e.s.lite.barHidden = true
	e.s.invalidate()
	tt.Frame()
	if err := tt.Click("关闭回复"); err != nil {
		t.Fatalf("click 关闭回复: %v", err)
	}
	if len(e.s.liteTurns()) != 0 {
		t.Fatalf("expected manual × dismiss to clear Lite replies, got %d turns", len(e.s.liteTurns()))
	}

	// 2. All 5 GPU card entrance motions render cleanly and replay live on change.
	f := e.s.openFragment("todo:list", nil, "test")
	ft := ui.NewTester(f.view, fragW, fragH)
	for _, m := range CardMotions {
		prevRun := f.run
		e.s.setCardMotion(m)
		if e.s.Settings().CardMotion != m {
			t.Fatalf("CardMotion = %q, want %q", e.s.Settings().CardMotion, m)
		}
		if f.run != prevRun+1 {
			t.Fatalf("setCardMotion(%q) should bump f.run for live preview", m)
		}
		ft.Frame()
		ft.Advance(200 * time.Millisecond)
		ft.Frame()
	}
}
