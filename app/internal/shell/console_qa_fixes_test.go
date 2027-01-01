package shell

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/card"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

type qaTrackingBackend struct {
	*agent.Fake
	mu         sync.Mutex
	setModels  [][2]string
	aborted    int
	forkErr    error
	usageStats agent.SessionUsage
}

func (b *qaTrackingBackend) SetModel(model, thinking string) error {
	b.mu.Lock()
	b.setModels = append(b.setModels, [2]string{model, thinking})
	b.mu.Unlock()
	return b.Fake.SetModel(model, thinking)
}

func (b *qaTrackingBackend) Abort() error {
	b.mu.Lock()
	b.aborted++
	b.mu.Unlock()
	return b.Fake.Abort()
}

func (b *qaTrackingBackend) ForkSessionAt(entryID, title string) (string, error) {
	if b.forkErr != nil {
		return "", b.forkErr
	}
	return "", nil
}

func (b *qaTrackingBackend) RewindSessionTo(entryID string) ([]agent.SessionMessage, error) {
	return nil, nil
}

func (b *qaTrackingBackend) CurrentLeafEntryID() string { return "" }

func (b *qaTrackingBackend) SessionStats() agent.SessionUsage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.usageStats
}

func TestConsoleOverviewApproveUsesInboxDone(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	it, err := e.data.Inbox.Add(apps.NewInboxItem{
		ExternalID: "qa-ov-approve-1",
		Kind:       apps.InboxApproval,
		Title:      "发送季度项目周报",
		Body:       "已通过安全检查",
	})
	if err != nil {
		t.Fatalf("Inbox.Add: %v", err)
	}

	e.s.consoleSwitchView(cViewAttention)
	settle(ct)

	if err := ct.Click("批准"); err != nil {
		t.Fatalf("click 批准 on Attention: %v", err)
	}
	settle(ct)

	got, ok := e.data.Inbox.Get(it.ID)
	if !ok {
		t.Fatalf("inbox item missing after approve")
	}
	if got.Status != apps.InboxDone {
		t.Fatalf("expected InboxDone after clicking 批准, got %q", got.Status)
	}
}

func TestConsoleSettingNLDisambiguationAndAllBranches(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)

	// 1. Prompts containing "pro" inside words or non-assistant "名字/改名" must NEVER be hijacked.
	nonHijack := []string{
		"帮我检查一下 project 进度",
		"check this problem for me",
		"change the prompt wording",
		"check progress on billing",
		"open my profile page",
		"please approve this PR",
		"帮我改一下这个变量的名字",
		"给这个配置文件改名成 config.yaml",
	}
	prevModel := e.s.settings.get().Model
	for _, prompt := range nonHijack {
		if e.s.tryHandleConsoleSettingNL(prompt) {
			t.Fatalf("NL router hijacked ordinary prompt %q", prompt)
		}
	}
	if e.s.settings.get().Model != prevModel {
		t.Fatalf("model mutated unexpectedly by non-setting prompts: %q -> %q", prevModel, e.s.settings.get().Model)
	}

	// 2. Explicit model + thinking "改中" maps to medium (not high!) and clamps cleanly.
	e.s.applyDefaultModelThinking("deepseek-v4-flash", "high")
	if !e.s.tryHandleConsoleSettingNL("把思考深度改中") {
		t.Fatalf("expected thinking medium command to be handled")
	}
	// On deepseek-v4-flash, medium clamps to "low" (never "high"!).
	if got := e.s.settings.get().Thinking; got == "high" {
		t.Fatalf("expected '改中' not to map to high on flash, got %q", got)
	}

	// Explicit model switch to Pro still works.
	if !e.s.tryHandleConsoleSettingNL("把模型换成 deepseek-v4-pro") {
		t.Fatalf("expected explicit model switch to be handled")
	}
	if got := e.s.settings.get().Model; got != "deepseek-v4-pro" {
		t.Fatalf("expected deepseek-v4-pro, got %q", got)
	}

	// 3. Morning Brief toggles TodayBrief (NOT TodayReview) + Undo restores it.
	e.s.chat.msgs = nil
	e.s.invalidate()
	settle(ct)
	e.s.settings.update(func(x *Settings) {
		x.TodayBrief = true
		x.TodayReview = true
	})
	if !e.s.tryHandleConsoleSettingNL("关闭晨间简报") {
		t.Fatalf("expected morning brief NL command to be handled")
	}
	if e.s.settings.get().TodayBrief {
		t.Fatalf("expected TodayBrief=false after 关闭晨间简报")
	}
	if !e.s.settings.get().TodayReview {
		t.Fatalf("关闭晨间简报 must NOT touch TodayReview")
	}
	settle(ct)
	if err := ct.Click("撤销"); err != nil {
		t.Fatalf("click undo for morning brief: %v", err)
	}
	settle(ct)
	if !e.s.settings.get().TodayBrief {
		t.Fatalf("expected Undo to restore TodayBrief=true")
	}

	// 4. Clipboard NL must not misread "on" inside "don't" or "on mac" as resume.
	e.s.settings.update(func(x *Settings) { x.ClipPaused = false })
	if !e.s.tryHandleConsoleSettingNL("don't record clipboard on mac") {
		t.Fatalf("expected clipboard pause command to be handled")
	}
	if !e.s.settings.get().ClipPaused {
		t.Fatalf("expected ClipPaused=true for \"don't record clipboard on mac\"")
	}

	// 5. Auto-approve local NL branch with Undo.
	on := true
	e.s.settings.update(func(x *Settings) { x.AutoApproveLocal = &on })
	if !e.s.tryHandleConsoleSettingNL("关闭本地操作免审批") {
		t.Fatalf("expected auto-approve-local NL command to be handled")
	}
	if e.s.settings.get().EffectiveAutoApproveLocal() {
		t.Fatalf("expected AutoApproveLocal=false after NL command")
	}
	settle(ct)
	// Trigger Undo on the latest inline card (auto-approve-local)
	lastMsg := e.s.chat.msgs[len(e.s.chat.msgs)-1]
	if lastMsg.settingCard == nil || lastMsg.settingCard.TargetID != "auto-approve-local" || lastMsg.settingCard.UndoFn == nil {
		t.Fatalf("expected inline auto-approve-local card with UndoFn, got %+v", lastMsg.settingCard)
	}
	lastMsg.settingCard.UndoFn()
	if !e.s.settings.get().EffectiveAutoApproveLocal() {
		t.Fatalf("expected UndoFn to restore AutoApproveLocal=true")
	}
}

func TestConsoleRendersSetupCardsInline(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.consoleSwitchView(cViewChat)

	e.s.addMsg(&message{role: roleCard, setup: "permissions", done: true})
	e.s.addMsg(&message{role: roleCard, setup: "key", done: true})
	e.s.addMsg(&message{role: roleCard, setup: "pi", done: true})
	e.s.invalidate()
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"暂不开启，直接问候 →", "Connect DeepSeek", "Install the agent runtime"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Console chat missing setup card text %q; got: %s", want, joined)
		}
	}
}

func TestConsoleMaximizeRestoreNeverLocks(t *testing.T) {
	wa := rect{X: 0, Y: 25, Width: 1512, Height: 949}
	normal := rect{X: 146, Y: 109, Width: consoleDefaultW, Height: consoleDefaultH}

	// Normal -> Maximize
	tgt, nextNorm, nextMax := consoleNextMaximizeBounds(normal, rect{}, wa, false)
	if !nextMax || tgt != wa || nextNorm != normal {
		t.Fatalf("maximize failed: tgt=%+v nextNorm=%+v nextMax=%v", tgt, nextNorm, nextMax)
	}

	// Maximize -> Restore back to saved normal bounds
	tgt, nextNorm, nextMax = consoleNextMaximizeBounds(wa, nextNorm, wa, true)
	if nextMax || tgt != normal || nextNorm != normal {
		t.Fatalf("restore failed: tgt=%+v nextNorm=%+v nextMax=%v", tgt, nextNorm, nextMax)
	}

	// Restart while persisted at WorkArea size (maximized=false, normalBounds=zero):
	// clicking c-max MUST restore to centered default bounds instead of locking maximized!
	tgt, nextNorm, nextMax = consoleNextMaximizeBounds(wa, rect{}, wa, false)
	if nextMax {
		t.Fatalf("expected restore when window already fills WorkArea")
	}
	if tgt.Width != consoleDefaultW || tgt.Height != consoleDefaultH {
		t.Fatalf("expected centered default %dx%d, got %+v", consoleDefaultW, consoleDefaultH, tgt)
	}
	if isBoundsMaximized(nextNorm, wa) {
		t.Fatalf("nextNormal must not be maximized: %+v", nextNorm)
	}
}

func TestConsoleCitationsAndFeedCloseSideTaskPane(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.consoleSwitchView(cViewChat)
	if e.s.mem != nil {
		_ = e.s.mem.RecordContextReceipt(memory.ContextReceipt{
			Timestamp:         e.s.data.Now(),
			SessionID:         mainSessionID,
			PromptPreview:     "查一下项目规范",
			AutoRecallSources: []string{"project-spec.md"},
		})
	}
	e.s.addMsg(&message{role: roleUser, text: "查一下项目规范", done: true})
	e.s.addMsg(&message{role: roleAgent, text: "已查阅本地项目规范。", done: true})
	e.s.console.sideTaskPaneOpen = true
	e.s.invalidate()
	settle(ct)

	if err := ct.Click("引用依据 (1)"); err != nil {
		t.Fatalf("click citation button: %v", err)
	}
	settle(ct)
	if e.s.console.sideTaskPaneOpen {
		t.Fatalf("expected clicking 引用依据 to close sideTaskPaneOpen")
	}
	if !e.s.console.rightDrawerOpen || e.s.console.rightDrawerTab != "cites" {
		t.Fatalf("expected right drawer open on cites tab")
	}
}

func TestConsoleProjectDeleteArchiveAndScopeSync(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	p1, err := e.s.mem.CreateProjectSpace("proj-del-1", "待删除专项", "product-dev", "测试删除")
	if err != nil {
		t.Fatalf("CreateProjectSpace p1: %v", err)
	}
	p2, err := e.s.mem.CreateProjectSpace("proj-arc-2", "待归档专项", "client-delivery", "测试归档")
	if err != nil {
		t.Fatalf("CreateProjectSpace p2: %v", err)
	}

	// bizSetProjectScope must sync "isolated" straight into memory.ProjectMeta.Scope
	if err := e.s.bizSetProjectScope(p1.ID, "isolated"); err != nil {
		t.Fatalf("bizSetProjectScope: %v", err)
	}
	if !e.s.mem.IsProjectIsolated(p1.ID) {
		t.Fatalf("expected memory.Store.IsProjectIsolated(%q) == true after bizSetProjectScope", p1.ID)
	}

	_ = e.s.MountProject(mainSessionID, p1.ID)
	e.s.console.activeProjectID = p1.ID
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)

	// Open Project Settings -> two-step permanently delete p1
	if err := ct.Click("更多操作"); err != nil {
		t.Fatalf("click 更多操作: %v", err)
	}
	settle(ct)
	if err := ct.Click("项目设置"); err != nil {
		t.Fatalf("click 项目设置: %v", err)
	}
	settle(ct)
	if err := ct.Click("永久删除项目"); err != nil {
		t.Fatalf("click 永久删除项目: %v", err)
	}
	settle(ct)
	if err := ct.Click("确认永久删除"); err != nil {
		t.Fatalf("click 确认永久删除: %v", err)
	}
	settle(ct)

	if e.s.console.view != cViewProjects {
		t.Fatalf("expected redirect to cViewProjects after delete, got %q", e.s.console.view)
	}
	if _, err := e.s.mem.GetProject(p1.ID); err == nil {
		t.Fatalf("expected project %q purged from memory store", p1.ID)
	}

	// Open p2 and archive it from ⋯ menu
	e.s.console.activeProjectID = p2.ID
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	if err := ct.Click("更多操作"); err != nil {
		t.Fatalf("click 更多操作 on p2: %v", err)
	}
	settle(ct)
	if err := ct.Click("归档项目"); err != nil {
		t.Fatalf("click 归档项目: %v", err)
	}
	settle(ct)
	activeList := e.s.mem.ListProjects(false)
	for _, ap := range activeList {
		if ap.ID == p2.ID {
			t.Fatalf("expected %q removed from active projects after archive", p2.ID)
		}
	}
}

func TestConsoleSettingsSideEffectsPortalsAndOnceParser(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	// 1. applyDefaultModelThinking updates ALL active backends in sessRT.backends (including side chats).
	mainB := &qaTrackingBackend{Fake: agent.NewFake()}
	sideB := &qaTrackingBackend{Fake: agent.NewFake()}
	e.s.backend = mainB
	e.s.sessRT.mu.Lock()
	e.s.sessRT.backends = map[string]agent.Backend{
		mainSessionID: mainB,
		"side-1":      sideB,
	}
	e.s.sessRT.mu.Unlock()

	e.s.applyDefaultModelThinking("deepseek-v4-pro", "high")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mainB.mu.Lock()
		mc := len(mainB.setModels)
		mainB.mu.Unlock()
		sideB.mu.Lock()
		sc := len(sideB.setModels)
		sideB.mu.Unlock()
		if mc > 0 && sc > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	sideB.mu.Lock()
	sideCalls := len(sideB.setModels)
	var lastSide [2]string
	if sideCalls > 0 {
		lastSide = sideB.setModels[sideCalls-1]
	}
	sideB.mu.Unlock()
	if sideCalls == 0 || lastSide[0] != "deepseek-v4-pro" || lastSide[1] != "high" {
		t.Fatalf("expected side chat backend updated to deepseek-v4-pro/high, got calls=%d last=%v", sideCalls, lastSide)
	}

	// 2. SmartSuggest disable clears ghost suggestion; Language switch updates uiChinese.
	e.s.sug.draftGhost = "stale ghost"
	e.s.NavigateToConsoleSetting("models", "smart-suggest", cViewOverview)
	settle(ct)
	if err := ct.Click("智能建议与 Tab 补全"); err != nil {
		t.Fatalf("toggle smart suggest: %v", err)
	}
	settle(ct)
	if e.s.sug.draftGhost != "" {
		t.Fatalf("expected disabling SmartSuggest to clear draftGhost, got %q", e.s.sug.draftGhost)
	}

	e.s.NavigateToConsoleSetting("appearance", "theme-skin", cViewOverview)
	settle(ct)
	if err := ct.Click("English"); err != nil {
		t.Fatalf("switch language to English: %v", err)
	}
	settle(ct)
	if e.s.uiChinese {
		t.Fatalf("expected setLanguage(LangEN) to update uiChinese=false")
	}
	e.s.setLanguage(LangZH)

	// 3. All 6 portal highlight IDs match and display "已定位".
	portals := []struct{ tab, id string }{
		{"appearance", "theme-skin"},
		{"appearance", "make-room"},
		{"appearance", "floating-ball"},
		{"domains", "domain-modules"},
		{"rules", "rules-optional"},
		{"channels", "channels-launchd"},
	}
	for _, pt := range portals {
		e.s.NavigateToConsoleSetting(pt.tab, pt.id, cViewOverview)
		settle(ct)
		if !strings.Contains(strings.Join(ct.Texts(), " | "), "已定位") {
			t.Fatalf("portal %s/%s failed to highlight target card", pt.tab, pt.id)
		}
	}

	// 4. "+ 挂载外部云盘" clears stale highlight & breadcrumb.
	e.s.consoleSwitchView(cViewFiles)
	settle(ct)
	if err := ct.Click("+ 挂载外部云盘"); err != nil {
		t.Fatalf("click + 挂载外部云盘: %v", err)
	}
	settle(ct)
	if ia := iaExt(e.s); ia.highlightSettingID != "" || ia.lastBreadcrumbItem != "" {
		t.Fatalf("expected stale highlight/breadcrumb cleared, got id=%q crumb=%q", ia.highlightSettingID, ia.lastBreadcrumbItem)
	}

	// 5. parseOnceTaskSpec parses duration, explicit date, natural language, and falls back to +1h.
	base := time.Date(2026, 12, 13, 10, 0, 0, 0, time.Local)
	if got := parseOnceTaskSpec("+15m", base); !got.Equal(base.Add(15 * time.Minute)) {
		t.Fatalf("+15m got %v", got)
	}
	if got := parseOnceTaskSpec("2026-12-20 14:30", base); got.Year() != 2026 || got.Month() != 12 || got.Day() != 20 || got.Hour() != 14 || got.Minute() != 30 {
		t.Fatalf("explicit datetime got %v", got)
	}
	if got := parseOnceTaskSpec("10分钟后", base); !got.Equal(base.Add(10 * time.Minute)) {
		t.Fatalf("10分钟后 got %v", got)
	}
	if got := parseOnceTaskSpec("", base); !got.Equal(base.Add(time.Hour)) {
		t.Fatalf("empty fallback got %v", got)
	}

	// 6. Skills view shows accurate enabled count and decrements on toggle.
	e.s.consoleSwitchView(cViewSkills)
	settle(ct)
	allSk, _ := e.s.skStore.List()
	if len(allSk) == 0 {
		t.Fatalf("expected builtin skills")
	}
	skTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(skTxt, "已启用") {
		t.Fatalf("expected enabled skills counter, got %s", skTxt)
	}
	if err := ct.Click("启用 " + allSk[0].Name); err != nil {
		t.Fatalf("toggle first skill: %v", err)
	}
	settle(ct)
	wantAfter := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(wantAfter, "已启用 ") || len(e.s.settings.get().DisabledSkills) != 1 {
		t.Fatalf("expected 1 disabled skill after toggle, disabled=%v text=%s", e.s.settings.get().DisabledSkills, wantAfter)
	}

	// 7. HITL Console notification jump handles builtin:permissions & builtin:update.
	e.s.jumpFromNotification(hitlNotice{TargetCard: "builtin:permissions"})
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != "privacy" || iaExt(e.s).highlightSettingID != "perm-screen" {
		t.Fatalf("builtin:permissions jump mismatch: view=%q tab=%q hl=%q", e.s.console.view, viewsExt(e.s).settingsTab, iaExt(e.s).highlightSettingID)
	}
	e.s.jumpFromNotification(hitlNotice{TargetCard: "builtin:update"})
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != "appearance" || iaExt(e.s).highlightSettingID != "update-alerts" {
		t.Fatalf("builtin:update jump mismatch: view=%q tab=%q hl=%q", e.s.console.view, viewsExt(e.s).settingsTab, iaExt(e.s).highlightSettingID)
	}
}

func TestExploreConsoleRoutingAndCategoryTabs(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)

	p, _ := e.s.mem.CreateProjectSpace("proj-exp", "探索测试项目", "product-dev", "路由验证")
	_, _ = e.data.Inbox.Add(apps.NewInboxItem{ExternalID: "exp-i1", Kind: apps.InboxApproval, Title: "探索收件箱条目", Body: "测试路由"})

	// 1. While Console is visible, Explore routes Apps / Projects / Inbox inside Console.
	e.s.openExplore()
	e.s.openExploreApp("calendar")
	if e.s.console.view != cViewCalendar || len(e.s.frags.open) != 0 {
		t.Fatalf("expected calendar app to open inside Console (no floating cards), view=%q frags=%d", e.s.console.view, len(e.s.frags.open))
	}

	projHits := e.s.collectExploreResults("探索测试项目", 4)
	if len(projHits) == 0 {
		t.Fatalf("expected project hit in Explore")
	}
	projHits[0].run()
	if e.s.console.view != cViewProjectDetail || e.s.console.activeProjectID != p.ID || len(e.s.frags.open) != 0 {
		t.Fatalf("expected project hit to open inside Console Project Detail, view=%q proj=%q frags=%d", e.s.console.view, e.s.console.activeProjectID, len(e.s.frags.open))
	}

	ibxHits := e.s.collectExploreResults("探索收件箱条目", 6)
	if len(ibxHits) == 0 {
		t.Fatalf("expected inbox hit in Explore")
	}
	ibxHits[0].run()
	if e.s.console.view != cViewInbox || len(e.s.frags.open) != 0 {
		t.Fatalf("expected inbox hit to open inside Console Inbox, view=%q frags=%d", e.s.console.view, len(e.s.frags.open))
	}

	// 2. Empty query + category tab renders ONLY that category (NOT the 4 App Launcher grids!).
	e.s.openExplore()
	et := ui.NewTester(e.s.exploreView, exploreW, exploreH)
	e.s.explore.tab = 7 // Settings tab
	e.s.invalidate()
	settle(et)
	txt := strings.Join(et.Texts(), " | ")
	if !strings.Contains(txt, "全部设置") {
		t.Fatalf("expected Settings browse view on empty query + Settings tab, got: %s", txt)
	}
	if strings.Contains(txt, "日常效率") {
		t.Fatalf("empty query + Settings tab must NOT render App Launcher grid; got: %s", txt)
	}

	e.s.explore.tab = 6 // Inbox tab
	e.s.invalidate()
	settle(et)
	txt = strings.Join(et.Texts(), " | ")
	if !strings.Contains(txt, "探索收件箱条目") || strings.Contains(txt, "日常效率") {
		t.Fatalf("empty query + Inbox tab should show only Inbox items; got: %s", txt)
	}
}

func TestSideTaskStopButtonForkErrorAndQuickWins(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	// 1. ForkSessionAt error is surfaced cleanly (not swallowed) + Stop button while running.
	parentB := &qaTrackingBackend{
		Fake:    agent.NewFake(),
		forkErr: errors.New("jsonl locked"),
		usageStats: agent.SessionUsage{
			ContextTokens: 48_000,
			ContextWindow: 1_000_000,
			Input:         20_000,
			CacheRead:     80_000,
			Total:         100_000,
		},
	}
	e.s.backend = parentB
	e.s.sessRT.mu.Lock()
	e.s.sessRT.backends = map[string]agent.Backend{mainSessionID: parentB}
	e.s.sessRT.mu.Unlock()

	// Console IM Chat header shows compact Context pill ("上下文 6% · 48.0k/800k" for 1M window -> 800k budget)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	imTexts := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(imTexts, "上下文 6%") || !strings.Contains(imTexts, "48.0k/800k") {
		t.Fatalf("expected Context 6%% (48.0k/800k) pill in IM chat header; got: %s", imTexts)
	}

	rec, err := e.s.StartSideTask(mainSessionID, "旁查测试")
	if err != nil {
		t.Fatalf("StartSideTask: %v", err)
	}
	if !strings.Contains(e.s.console.toastMsg, "jsonl locked") {
		t.Fatalf("expected ForkSessionAt error surfaced in toast, got %q", e.s.console.toastMsg)
	}
	st := e.s.sess.cache[rec.ID]
	if st == nil || len(st.msgs) == 0 || !st.msgs[0].isErr {
		t.Fatalf("expected error notice in side task stream when ForkSessionAt fails")
	}

	// Running side task shows Stop button and clicking stops it.
	st.running = true
	e.s.invalidate()
	settle(ct)
	if err := ct.Click("停止侧边任务"); err != nil {
		t.Fatalf("expected Stop button while side task is running: %v", err)
	}
	settle(ct)
	if st.running {
		t.Fatalf("expected clicking Stop to stop side task")
	}

	// 2. File Space "在对话中引用" switches to mainSessionID BEFORE reading draft (zero cross-session leak).
	wb := e.s.StartWorkbenchSession("临时工作台")
	e.s.setConsoleDraftFor(wb.ID, "WORKBENCH_SECRET_DRAFT")
	e.s.setConsoleDraftFor(mainSessionID, "MAIN_DRAFT")

	baseDir := filepath.Join(e.s.mem.Root(), "file_space", "base-common")
	_ = os.MkdirAll(baseDir, 0o700)
	_ = os.WriteFile(filepath.Join(baseDir, "spec.md"), []byte("# Spec"), 0o600)

	e.s.consoleSwitchView(cViewFiles)
	settle(ct)
	if err := ct.Click("在对话中引用"); err != nil {
		t.Fatalf("click 在对话中引用: %v", err)
	}
	settle(ct)
	if strings.Contains(e.s.console.inputDraft, "WORKBENCH_SECRET_DRAFT") {
		t.Fatalf("workbench draft leaked into main chat on cite: %q", e.s.console.inputDraft)
	}
	if !strings.Contains(e.s.console.inputDraft, "MAIN_DRAFT") || !strings.Contains(e.s.console.inputDraft, "spec.md") {
		t.Fatalf("expected main draft + cited file, got %q", e.s.console.inputDraft)
	}

	// 3. Calendar "personal" localized as "个人" in ZH; empty Project Detail collab timeline localized in ZH.
	now := e.data.Now()
	_, _ = e.data.Calendar.Add(apps.NewCalendarEvent{
		Title:    "私人牙医预约",
		StartAt:  now.Add(time.Hour),
		EndAt:    now.Add(2 * time.Hour),
		Category: "personal",
	})
	e.s.consoleSwitchView(cViewCalendar)
	settle(ct)
	calTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(calTxt, "个人") || strings.Contains(calTxt, "| personal |") {
		t.Fatalf("expected localized 个人 badge for personal calendar event, got: %s", calTxt)
	}

	pEmpty, _ := e.s.mem.CreateProjectSpace("t-emptynotes", "共享讨论测试项目", "general", "")
	e.s.console.activeProjectID = pEmpty.ID
	e.s.console.projectDetailTab = "collab"
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	collabTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(collabTxt, "所有项目成员都能看到这里的讨论") || strings.Contains(collabTxt, "has no timeline notes yet") {
		t.Fatalf("expected localized ZH empty shared discussion pane, got: %s", collabTxt)
	}

	// 4. Empty np-create shows notice toast instead of silent no-op.
	e.s.consoleSwitchView(cViewProjects)
	e.s.console.newProjOpen = true
	e.s.setStr("console:newproj:name", &e.s.console.newProjName, "")
	e.s.invalidate()
	settle(ct)
	if err := ct.Click("创建"); err != nil {
		t.Fatalf("click 创建 with empty title: %v", err)
	}
	settle(ct)
	if !strings.Contains(viewsExt(e.s).notice, "请输入项目名称") {
		t.Fatalf("expected validation notice on empty project title, got %q", viewsExt(e.s).notice)
	}

	// 5. Interactive artifact cards are collapsed by default; expanding shows 预览 (popup card) + 定位 (jump to source session).
	_, _ = e.data.Artifacts.RecordCard(card.Card{
		Title:  "顶部预览卡片",
		Tone:   "slate",
		Blocks: []card.Block{{Type: "markdown", Text: "PREVIEW_BODY_MARKER"}},
	}, mainSessionID, "")
	e.s.consoleSwitchView(cViewResources)
	settle(ct)
	if ct.HasText("顶部预览卡片") {
		t.Fatalf("expected interactive artifact cards section to be collapsed by default")
	}
	if err := ct.Click("交互产物卡片（1）"); err != nil {
		t.Fatalf("expand interactive cards section: %v", err)
	}
	settle(ct)
	if !ct.HasText("顶部预览卡片") {
		t.Fatalf("expected card visible after expanding interactive cards section")
	}
	beforeOpen := len(e.s.frags.open)
	if err := ct.Click("预览"); err != nil {
		t.Fatalf("click artifact 预览: %v", err)
	}
	settle(ct)
	if len(e.s.frags.open) <= beforeOpen {
		t.Fatalf("expected clicking 预览 to pop out a floating card, open count=%d", len(e.s.frags.open))
	}
	if err := ct.Click("定位"); err != nil {
		t.Fatalf("click artifact 定位: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewChat || e.s.sess.activeID != mainSessionID {
		t.Fatalf("expected 定位 to jump to producing session (%s), got view=%q sess=%q", mainSessionID, e.s.console.view, e.s.sess.activeID)
	}

	// 6. Popover mutual exclusion.
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	if err := ct.Click("更多模块"); err != nil {
		t.Fatalf("open hub popover: %v", err)
	}
	settle(ct)
	if !e.s.console.hubMenuOpen {
		t.Fatalf("expected hubMenuOpen=true")
	}
	if err := ct.Click("新建聊天或 Bot"); err != nil {
		t.Fatalf("open add popover: %v", err)
	}
	settle(ct)
	if e.s.console.hubMenuOpen || !e.s.console.addMenuOpen {
		t.Fatalf("expected hubMenuOpen closed when addMenuOpen opened: hub=%v add=%v", e.s.console.hubMenuOpen, e.s.console.addMenuOpen)
	}
}
