package shell

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// Creating or adding something opens a dialog card (or the view's side
// inspector): the page under it never moves down.

// modalY is where label shows, to tell whether the page moved.
func modalY(t *testing.T, ct *ui.Tester, label string) float32 {
	t.Helper()
	r, ok := ct.Find(label)
	if !ok {
		t.Fatalf("%q does not show; texts: %q", label, ct.Texts())
	}
	return r.Y
}

// modalOpen clicks trigger and reports where anchor shows after the dialog
// opened: the trigger keeps its label, and is under the scrim.
func modalOpen(t *testing.T, ct *ui.Tester, trigger, anchor, title string) {
	t.Helper()
	before := modalY(t, ct, anchor)
	if err := ct.Click(trigger); err != nil {
		t.Fatalf("click %q: %v", trigger, err)
	}
	settle(ct)
	if !ct.HasText(title) {
		t.Fatalf("%q did not open %q; texts: %q", trigger, title, ct.Texts())
	}
	if after := modalY(t, ct, anchor); after != before {
		t.Fatalf("%q pushed the page down: %q moved from y=%v to y=%v", trigger, anchor, before, after)
	}
	if _, ok := ct.Find(trigger); !ok {
		t.Fatalf("%q changed its label while its dialog is open; texts: %q", trigger, ct.Texts())
	}
	if err := ct.Click(trigger); err == nil {
		t.Fatalf("%q still takes a click: no scrim covers the page", trigger)
	}
}

// modalClickScrim clicks the scrim where trigger shows under it.
func modalClickScrim(t *testing.T, ct *ui.Tester, trigger string) {
	t.Helper()
	r, ok := ct.Find(trigger)
	if !ok {
		t.Fatalf("%q does not show", trigger)
	}
	ct.ClickAt(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	settle(ct)
}

func modalClick(t *testing.T, ct *ui.Tester, label string) {
	t.Helper()
	if err := ct.Click(label); err != nil {
		t.Fatalf("click %q: %v; texts: %q", label, err, ct.Texts())
	}
	settle(ct)
}

func modalEsc(ct *ui.Tester) {
	ct.Key(0, ui.KeyEscape)
	settle(ct)
}

func TestModalCockpitNewThread(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	p := mustProject(t, e.s, "proj-modal", "弹窗项目", "general")
	e.s.console.activeProjectID = p.ID
	e.s.console.projectDetailTab = "cockpit"
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	st := cpUI(e.s)
	const trigger, anchor, title = "+ 新线程", "暂无活跃子线程", "派发新项目子线程"

	// Esc
	modalOpen(t, ct, trigger, anchor, title)
	if !e.s.anyCreationModalOpen() || e.s.gemComposerOpen() {
		t.Fatal("an open dialog must count as open and keep stray typing out of the composer")
	}
	modalEsc(ct)
	if st.newThreadOpen || ct.HasText(title) {
		t.Fatal("Escape did not close the dialog")
	}
	// 取消
	modalOpen(t, ct, trigger, anchor, title)
	modalClick(t, ct, "取消")
	if st.newThreadOpen || ct.HasText(title) {
		t.Fatal("取消 did not close the dialog")
	}
	// The scrim
	modalOpen(t, ct, trigger, anchor, title)
	modalClickScrim(t, ct, trigger)
	if st.newThreadOpen || ct.HasText(title) {
		t.Fatal("a click on the scrim did not close the dialog")
	}
	// ×
	modalOpen(t, ct, trigger, anchor, title)
	modalClick(t, ct, "关闭弹窗")
	if st.newThreadOpen {
		t.Fatal("× did not close the dialog")
	}
	// A click inside the card does not close it; picking where it runs does
	// not either.
	modalOpen(t, ct, trigger, anchor, title)
	modalClick(t, ct, "💻 此 Mac")
	if !st.newThreadOpen || st.newThreadTarget != ProjTargetLocal {
		t.Fatalf("picking the target: open=%v target=%q", st.newThreadOpen, st.newThreadTarget)
	}
	// 立即派发 without a task keeps it open; with one it starts the thread.
	modalClick(t, ct, "立即派发")
	if !st.newThreadOpen || len(e.s.GetClaudeProjectConfig(p.ID).Threads) != 0 {
		t.Fatal("an empty task was sent")
	}
	e.s.setStr("cp:newth:title", &st.newThreadTitle, "整理发布说明")
	e.s.setStr("cp:newth:prompt", &st.newThreadPrompt, "把本周改动整理成发布说明")
	modalClick(t, ct, "立即派发")
	if st.newThreadOpen || ct.HasText(title) {
		t.Fatal("立即派发 left the dialog open")
	}
	if th := e.s.GetClaudeProjectConfig(p.ID).Threads; len(th) != 1 {
		t.Fatalf("立即派发 started %d threads", len(th))
	}
}

func TestModalCockpitNewSchedule(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	p := mustProject(t, e.s, "proj-modal", "弹窗项目", "general")
	e.s.console.activeProjectID = p.ID
	e.s.console.projectDetailTab = "cockpit"
	e.s.consoleSwitchView(cViewProjectDetail)
	st := cpUI(e.s)
	st.rightTab = "scheduled"
	e.s.invalidate()
	settle(ct)
	const trigger, title = "+ 新建定时任务", "新建项目定时任务"
	anchor := "项目定时任务（0）"

	modalOpen(t, ct, trigger, anchor, title)
	modalEsc(ct)
	if st.schedNewOpen {
		t.Fatal("Escape did not close the dialog")
	}
	modalOpen(t, ct, trigger, anchor, title)
	modalClick(t, ct, "取消")
	if st.schedNewOpen {
		t.Fatal("取消 did not close the dialog")
	}
	modalOpen(t, ct, trigger, anchor, title)
	e.s.setStr("cp:sched:title", &st.schedTitle, "每日巡检")
	e.s.setStr("cp:sched:prompt", &st.schedPrompt, "检查竞品动态")
	modalClick(t, ct, "保存定时任务")
	if st.schedNewOpen {
		t.Fatal("保存定时任务 left the dialog open")
	}
	if n := len(e.s.projectSchedulesFor(p.ID)); n != 1 {
		t.Fatalf("保存定时任务 made %d schedules", n)
	}
}

func TestModalSettingsDialogs(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.mcpStore = sysmgr.NewMCPStore(t.TempDir())
	e.s.consoleSwitchView(cViewSettings)
	ia, ve := iaExt(e.s), viewsExt(e.s)

	for _, c := range []struct {
		tab, trigger, title string
		open                func() bool
	}{
		{setTabConnectors, "+ 自定义连接器", "打包自定义连接器", func() bool { return ia.customConnOpen }},
		{setTabMCP, "+ 添加服务器", "添加 MCP 服务器", func() bool { return ia.mcpAddOpen }},
		{setTabRules, "+ 添加个人规则", "新增个人规则（追加至 USER.md）", func() bool { return ve.addRuleOpen }},
		{setTabHooks, "+ 新增 Hook", "新增生命周期 Hook", func() bool { return hooksViewExt(e.s).addOpen }},
	} {
		ve.settingsTab = c.tab
		e.s.invalidate()
		settle(ct)
		modalOpen(t, ct, c.trigger, c.trigger, c.title)
		if !c.open() {
			t.Fatalf("%s: %q did not open its dialog", c.tab, c.trigger)
		}
		modalEsc(ct)
		if c.open() || ct.HasText(c.title) {
			t.Fatalf("%s: Escape did not close %q", c.tab, c.title)
		}
		// Open again: 取消 closes it too, and the page takes clicks again.
		modalOpen(t, ct, c.trigger, c.trigger, c.title)
		modalClick(t, ct, "取消")
		if c.open() || ct.HasText(c.title) {
			t.Fatalf("%s: 取消 did not close %q", c.tab, c.title)
		}
		if e.s.anyCreationModalOpen() {
			t.Fatalf("%s: a dialog still counts as open after it closed", c.tab)
		}
	}
}

func TestModalHooksStandalone(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.consoleSwitchView(cViewHooks)
	settle(ct)
	st := hooksViewExt(e.s)
	modalOpen(t, ct, "+ 新增 Hook", "已配置 Hooks（0）", "新增生命周期 Hook")
	e.s.setStr("hooks:in:name", &st.name, "命令审计")
	e.s.setStr("hooks:in:cmd", &st.command, "cat >/dev/null")
	modalClick(t, ct, "保存 Hook")
	if st.addOpen {
		t.Fatalf("保存 Hook left the dialog open: %q", st.lastErr)
	}
	if cfg, err := e.s.loadHooksConfig(); err != nil || len(cfg.Hooks) != 1 {
		t.Fatalf("保存 Hook saved %d hooks, %v", len(cfg.Hooks), err)
	}
}

func TestModalFeedAddSource(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.consoleSwitchView(cViewFeed)
	settle(ct)
	fu := feedUI(e.s)
	const trigger, title = "+ 添加监控源", "添加关注动态"

	modalOpen(t, ct, trigger, trigger, title)
	modalEsc(ct)
	if fu.addOpen {
		t.Fatal("Escape did not close the dialog")
	}
	modalOpen(t, ct, trigger, trigger, title)
	modalClick(t, ct, "取消")
	if fu.addOpen {
		t.Fatal("取消 did not close the dialog")
	}
	modalOpen(t, ct, trigger, trigger, title)
	e.s.setStr("feed:new:name", &fu.newName, "行业监管动态")
	e.s.setStr("feed:new:target", &fu.newTarget, "关注 https://example.com/news 的监管公告")
	modalClick(t, ct, "保存并开启定时监控")
	if fu.addOpen {
		t.Fatal("保存 left the dialog open")
	}
	if src := e.data.Feeds.ListSources(); len(src) != 1 || src[0].Name != "行业监管动态" {
		t.Fatalf("sources after save: %+v", src)
	}
}

func TestModalAutomationsNewTask(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.consoleSwitchView(cViewAutomations)
	settle(ct)
	st := autoViewExt(e.s)
	const trigger, title = "+ 新建任务", "新建任务"

	modalOpen(t, ct, trigger, trigger, title)
	modalEsc(ct)
	if st.addOpen {
		t.Fatal("Escape did not close the dialog")
	}
	before := len(e.data.Schedules.List(true))
	modalOpen(t, ct, trigger, trigger, title)
	e.s.setStr("auto:in:name", &st.name, "每日站会纪要")
	e.s.setStr("auto:in:prompt", &st.prompt, "汇总昨天的进展")
	modalClick(t, ct, "创建任务")
	if st.addOpen {
		t.Fatalf("创建任务 left the dialog open: %q", st.lastErr)
	}
	if n := len(e.data.Schedules.List(true)); n != before+1 {
		t.Fatalf("创建任务 made %d tasks", n-before)
	}
}

func TestModalProjectsNewProject(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	mustProject(t, e.s, "proj-first", "已有项目", "general")
	e.s.consoleSwitchView(cViewProjects)
	settle(ct)
	const trigger, anchor, title = "新建项目", "已有项目", "新建项目空间"

	modalOpen(t, ct, trigger, anchor, title)
	modalEsc(ct)
	if e.s.console.newProjOpen {
		t.Fatal("Escape did not close the dialog")
	}
	modalOpen(t, ct, trigger, anchor, title)
	modalClick(t, ct, "取消")
	if e.s.console.newProjOpen {
		t.Fatal("取消 did not close the dialog")
	}
	modalOpen(t, ct, trigger, anchor, title)
	e.s.setStr("console:newproj:name", &e.s.console.newProjName, "弹窗新项目")
	modalClick(t, ct, "创建")
	if e.s.console.newProjOpen || e.s.console.view != cViewProjectDetail {
		t.Fatalf("创建: open=%v view=%q", e.s.console.newProjOpen, e.s.console.view)
	}
	found := false
	for _, p := range e.s.mem.ListProjects(false) {
		found = found || p.Title == "弹窗新项目"
	}
	if !found {
		t.Fatal("创建 made no project")
	}
}

func TestModalCalendarNewEventOpensBeside(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.consoleSwitchView(cViewCalendar)
	settle(ct)
	ve, cu := viewsExt(e.s), calWorkspaceUI(e.s)
	const trigger = "+ 新建日程"
	stage := func() ui.Rect {
		t.Helper()
		r, ok := ct.Find("周一")
		if !ok {
			t.Fatalf("the calendar stage does not show; texts: %q", ct.Texts())
		}
		return r
	}
	before := stage()
	modalClick(t, ct, trigger)
	if !ve.calAddOpen || cu.inspectorMode != "new" || !ct.HasText("新建日程安排") {
		t.Fatalf("the new-event form did not open: open=%v mode=%q", ve.calAddOpen, cu.inspectorMode)
	}
	if after := stage(); after.Y != before.Y {
		t.Fatalf("the new-event form pushed the calendar down: y %v → %v", before.Y, after.Y)
	}
	// It opens beside the stage (左右开), to the right of it.
	form, ok := ct.Find("新建日程安排")
	if !ok || form.X <= before.X {
		t.Fatalf("the form is not beside the stage: form %+v, stage %+v", form, before)
	}
	if _, ok := ct.Find(trigger); !ok {
		t.Fatalf("%q changed its label", trigger)
	}
	modalEsc(ct)
	if ve.calAddOpen || cu.inspectorMode != "" || ct.HasText("新建日程安排") {
		t.Fatal("Escape did not close the new-event form")
	}
	modalClick(t, ct, trigger)
	modalClick(t, ct, "取消")
	if ve.calAddOpen || cu.inspectorMode != "" {
		t.Fatal("取消 did not close the new-event form")
	}
	n := len(e.data.Calendar.List())
	modalClick(t, ct, trigger)
	e.s.setStr("console:cal:title", &ve.calTitle, "产品评审会")
	modalClick(t, ct, "保存日程")
	if got := e.data.Calendar.List(); len(got) != n+1 || !strings.Contains(got[len(got)-1].Title, "产品评审会") {
		t.Fatalf("保存日程: %d events", len(got)-n)
	}
	if ve.calAddOpen || cu.inspectorMode == "new" {
		t.Fatal("保存日程 left the form open")
	}
}

// A view mounted alone has no host around it: its dialog shows in a layer
// over the window, and works the same.
func TestModalDialogOutsideAHost(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	open := true
	saved := false
	closeIt := func() { open = false; e.s.invalidate() }
	tt := ui.NewTester(func() {
		ui.Column().Children(func() {
			// As a floating card's body: a reactive scope with no host in it.
			lookDynamic(func() {
				_ = e.s.revSig().Get()
				ui.Text("页面内容")
				if open {
					e.s.consoleModalDialog("t-alone", "独立弹窗", "副标题", 420, closeIt, func() {
						modalFooter(func() {
							e.s.consoleQuietBtn("t-cancel", "取消", closeIt)
							e.s.consolePrimaryBtn("t-save", "保存", func() { saved = true; closeIt() })
						})
					})
				}
			})
		})
	}, 800, 600)
	settle(tt)
	if !tt.HasText("独立弹窗") || !tt.HasText("副标题") || !e.s.anyCreationModalOpen() {
		t.Fatalf("the dialog does not show outside a host: %q", tt.Texts())
	}
	modalClick(t, tt, "保存")
	if !saved || open || tt.HasText("独立弹窗") {
		t.Fatalf("保存: saved=%v open=%v", saved, open)
	}
	if e.s.anyCreationModalOpen() {
		t.Fatal("a closed dialog still counts as open")
	}
	open = true
	e.s.invalidate()
	settle(tt)
	modalEsc(tt)
	if open {
		t.Fatal("Escape did not close a dialog outside a host")
	}
}

// A floating card rebuilds inside its own reactive scope: its creation
// dialogs show over the card's window, and the card under them stays put.
func TestModalFloatingCardCreatesInADialog(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	f := e.s.openFragment("builtin:workspace", nil, "user")
	if f == nil {
		t.Fatal("builtin:workspace did not open")
	}
	wt := ui.NewTester(func() {
		ui.Themed(e.s.themeSig()).Children(func() { f.workspaceCardView() })
	}, 380, 660)
	settle(wt)

	// + 项目
	const anchor = "活跃事项 · EVENTS"
	before := modalY(t, wt, anchor)
	modalClick(t, wt, "新建项目目录")
	if f.fields["add_project_space"] != "1" || !wt.HasText("取消") {
		t.Fatalf("+ 项目 did not open its dialog; texts: %q", wt.Texts())
	}
	if after := modalY(t, wt, anchor); after != before {
		t.Fatalf("+ 项目 pushed the card's content down: y %v → %v", before, after)
	}
	if !wt.HasText("+ 项目") {
		t.Fatal("+ 项目 changed its label while its dialog is open")
	}
	modalEsc(wt)
	if f.fields["add_project_space"] == "1" {
		t.Fatal("Escape did not close the dialog")
	}
	modalClick(t, wt, "新建项目目录")
	modalClick(t, wt, "取消")
	if f.fields["add_project_space"] == "1" {
		t.Fatal("取消 did not close the dialog")
	}
	modalClick(t, wt, "新建项目目录")
	e.s.setStr(f.inst+":ws-prjspace-name", nil, "卡片新项目")
	modalClick(t, wt, "创建")
	if f.fields["add_project_space"] == "1" {
		t.Fatal("创建 left the dialog open")
	}
	found := false
	for _, p := range e.s.mem.ListProjects(false) {
		found = found || p.Title == "卡片新项目"
	}
	if !found {
		t.Fatal("创建 made no project")
	}

	// + 事项
	modalClick(t, wt, "新建事项")
	if f.fields["add_proj"] != "1" {
		t.Fatal("+ 事项 did not open its dialog")
	}
	modalEsc(wt)
	if f.fields["add_proj"] == "1" || e.s.anyCreationModalOpen() {
		t.Fatal("Escape did not close the + 事项 dialog")
	}
}
