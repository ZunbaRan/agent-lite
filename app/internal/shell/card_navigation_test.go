package shell

import (
	"testing"
	"time"

	"agentlite/internal/apps"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func clickPage(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("click %s: %v, %q", label, err, tt.Texts())
	}
	settle(tt)
}

func TestCardNavigationHistoryAndTabs(t *testing.T) {
	s := newEnv(t).s
	todo := s.openFragment("todo:list", nil, "user")
	todo.draft = "buy apples"
	cal := todo.visit("calendar:view")
	cal.fields = map[string]string{"cal_sel": "2027-01-08", "cal_ym": "2027-01"}
	tt := ui.NewTester(cal.view, 620, 570)
	settle(tt)
	clickPage(t, tt, "甘特图")
	g := s.frags.byID("calendar:gantt")
	if g == nil || g.parked() || !cal.parked() || g.pane() != cal.pane() || s.paneCount() != 2 || s.recallCount() != 3 {
		t.Fatal("tab created another window")
	}
	if path := g.cardPath(); len(path) != 2 || path[0].title != "日程" || path[1].title != "甘特图" {
		t.Fatal(path)
	}
	clickPage(t, tt, "返回 日程")
	if cal.parked() || !tt.HasText("2027年 1月") {
		t.Fatal(tt.Texts())
	}
	clickPage(t, tt, "返回 "+todo.title())
	if todo.z <= cal.z || todo.draft != "buy apples" {
		t.Fatal("lost source")
	}
	todo.travel(true)
	if cal.parked() {
		t.Fatal("forward lost calendar")
	}
	tt.Key(ui.Alt, ui.KeyRight)
	settle(tt)
	if g.parked() {
		t.Fatal("forward lost Gantt")
	}
	g.travel(false)
	s.closeFragment(todo, "test")
	s.openFragment(todo.id, nil, "user")
	if stale, _ := cal.nextVisit(false); stale != nil {
		t.Fatal("stale instance was restored")
	}
	next := cal.visit("reminder:list")
	if dst, _ := next.nextVisit(true); dst != nil {
		t.Fatal("forward history survived branch")
	}
	s.settings.update(func(st *Settings) { st.DisabledApps = []string{"calendar"} })
	if dst, _ := next.nextVisit(false); dst != nil || next.visit(cal.id) != nil || s.pageAllowed("surface:calendar") {
		t.Fatal("revoked destination exposed")
	}
}

func TestCardNavigationActionsAndMerge(t *testing.T) {
	s := newEnv(t).s
	cal := s.openFragment("calendar:view", nil, "user")
	cal.fields = map[string]string{"cal_sel": "2027-01-08", "cal_ym": "2027-01"}
	g := cal.visit("calendar:gantt")
	g.fields = map[string]string{"gantt_zoom": "30"}
	g.draft = "unchanged"
	tt := ui.NewTester(g.view, 620, 490)
	settle(tt)
	clickPage(t, tt, "卡片操作")
	if tt.HasText("恢复已收起的页面") || !tt.HasText("收起整个应用") {
		t.Fatal(tt.Texts())
	}
	clickPage(t, tt, "独立打开")
	if !g.pane().detached || cal.parked() || s.paneCount() != 2 {
		t.Fatal("did not detach")
	}
	single := ui.NewTester(g.view, 620, 490)
	settle(single)
	clickPage(t, single, "卡片操作")
	clickPage(t, single, "在卡片列表中置顶")
	s.focusCard(cal)
	if s.recallItems("")[0].key != "recall:"+g.inst {
		t.Fatal("pin failed")
	}
	s.stowPage(g)
	a := ui.NewTester(cal.view, 396, 570)
	settle(a)
	clickPage(t, a, "卡片操作")
	if a.HasText("收起整个应用") || !a.HasText("恢复已收起的页面") {
		t.Fatal(a.Texts())
	}
	clickPage(t, a, "恢复已收起的页面")
	if !s.showing(g) {
		t.Fatal("group restore failed")
	}
	s.stowApp(g, true)
	if !cal.stowed || !g.stowed {
		t.Fatal("stow group missed detached page")
	}
	rows := s.recallItems("甘特图")
	if len(rows) != 1 {
		t.Fatal("not unique")
	}
	rows[0].run()
	if g.stowed || !cal.stowed || !g.pane().detached || s.openFragment(g.id, nil, "agent") != g {
		t.Fatal("search lost detached state")
	}
	s.focusCard(cal)
	cal.placed = &rect{X: 100, Y: 100, Width: 396, Height: 570}
	if s.dropOnSibling(g, mygo.Point{X: 130, Y: 310}) || !s.dropOnSibling(g, mygo.Point{X: 130, Y: 112}) {
		t.Fatal("wrong merge hitbox")
	}
	if s.paneCount() != 1 || !cal.parked() || g.parked() || g.ganttDays() != 30 || g.draft != "unchanged" || cal.fields["cal_sel"] != "2027-01-08" || s.recallCount() != 2 {
		t.Fatal("lost state or duplicate")
	}
	s.requestPageClose(g)
	if g.page.menu != "confirm" {
		t.Fatal("discarded draft")
	}
	tt = ui.NewTester(g.view, 620, 490)
	settle(tt)
	clickPage(t, tt, "保留草稿并收起")
	if !g.stowed || !s.showing(cal) || g.draft != "unchanged" {
		t.Fatal("stowing page lost sibling")
	}
	s.focusCard(g)
	g.draft = ""
	s.requestPageClose(g)
	if !s.showing(cal) || s.frags.byID(g.id) != nil || s.paneCount() != 1 {
		t.Fatal("closing tab closed app")
	}
}

func TestCardNavigationSettings(t *testing.T) {
	s := newEnv(t).s
	root := s.openFragment("builtin:settings", nil, "user")
	cat := root.visit("surface:settings:privacy")
	item := cat.visit("surface:setting:clip-record")
	path := item.cardPath()
	if len(path) != 3 || path[1].id != cat.id || path[1].title != s.settingsTabLabel("privacy") || s.recallCount() != 1 || s.paneCount() != 1 {
		t.Fatalf("settings path %v, count %d", path, s.recallCount())
	}
	item.setLiveSize(490, 355)
	tt := ui.NewTester(item.view, 490, 355)
	settle(tt)
	clickPage(t, tt, "切换页面")
	clickPage(t, tt, "本地操作免审批模式")
	if item.pane().current.id != "surface:setting:auto-approve-local" {
		t.Fatal("sibling switch")
	}
	item.pane().current.travel(false)
	settle(tt)
	clickPage(t, tt, "设置")
	if root.parked() {
		t.Fatal("root link")
	}
	root.travel(false)
	if item.parked() {
		t.Fatal("back must follow actual visit, not hierarchy")
	}
	s.detachPage(item, nil)
	if s.paneCount() != 2 || s.recallCount() != 2 {
		t.Fatal("independent setting")
	}
	s.mergePage(item)
	if s.paneCount() != 1 || s.recallCount() != 1 {
		t.Fatal("duplicate setting after merge")
	}
}

func TestCardNavigationInlineEvent(t *testing.T) {
	e := newEnv(t)
	now := e.data.Now()
	ev, err := e.data.Calendar.Add(apps.NewCalendarEvent{Title: "Review", StartAt: now, EndAt: now.Add(time.Hour), Category: "meeting"})
	if err != nil {
		t.Fatal(err)
	}
	cal := e.s.openFragment("calendar:view", nil, "user")
	e.s.openSidecar(cal, "calendar_event", ev.ID)
	tt := ui.NewTester(cal.view, 396, 570)
	settle(tt)
	if !tt.HasText("日程详情") || e.s.paneCount() != 1 || e.s.side.win != nil {
		t.Fatal(tt.Texts())
	}
	clickPage(t, tt, "返回 日程")
	if cal.page.event != "" || e.s.side.master != nil {
		t.Fatal("detail still open")
	}
	clickPage(t, tt, "前进 日程详情")
	if cal.page.event != ev.ID {
		t.Fatal("wrong event")
	}
}

func TestCardNavigationDirectLaunch(t *testing.T) {
	s := newEnv(t).s
	g := s.openFragment("calendar:gantt", nil, "agent")
	if back, _ := g.nextVisit(false); back != nil {
		t.Fatal("invented history")
	}
	s.detachPage(g, nil)
	cal := s.frags.byID("calendar:view")
	if cal == nil || !s.showing(cal) || !s.showing(g) || !g.pane().detached {
		t.Fatal("cannot split on first visit")
	}
	s.mergePage(g)
	if !cal.parked() || g.pane().detached {
		t.Fatal("merge failed")
	}
	legacy := s.openFragment("builtin:setting", map[string]string{"key": "theme"}, "agent")
	if s.openFragment("surface:setting:theme-skin", nil, "user") != legacy {
		t.Fatal("alias created a duplicate")
	}
	another := s.openFragment("builtin:setting", map[string]string{"key": "language"}, "agent")
	if another == legacy || legacy.params["key"] != "theme" || !legacy.parked() {
		t.Fatal("lost previous key")
	}
	another.travel(false)
	if legacy.parked() {
		t.Fatal("lost quick setting history")
	}
}

func TestCardNavigationProtectDraftAtLimit(t *testing.T) {
	s := newEnv(t).s
	todo := s.openFragment("todo:list", nil, "user")
	todo.draft = "unfinished"
	for i := 0; i < MaxFragments; i++ {
		s.openFragment("example:"+string(rune('a'+i)), nil, "agent")
	}
	if len(s.frags.open) != MaxFragments || s.frags.byID(todo.id) != todo {
		t.Fatal("lost draft at limit")
	}
}

func TestCardNavigationShortcutsAndStow(t *testing.T) {
	s := newEnv(t).s
	s.panelOpen = true
	cal := s.openFragment("calendar:view", nil, "user")
	g := cal.visit("calendar:gantt")
	s.stowCardWindows(false)
	if !s.panelShowing() || !g.stowed || !cal.stowed || s.frags.allStowed {
		t.Fatal("stowed chat or lost a tab")
	}
	s.restoreAll()
	s.closeFragment(g, "user")
	s.closeFragment(cal, "user")
	if s.recallCount() != 0 || len(s.frags.closed) != 2 {
		t.Fatal("recent destinations counted as live")
	}
	s.openExploreTab(exploreCards)
	tt := ui.NewTester(s.exploreView, exploreW, exploreH)
	settle(tt)
	if !tt.HasText("最近关闭") || !tt.HasText("常用应用") {
		t.Fatal(tt.Texts())
	}
	clickPage(t, tt, "甘特图日程")
	if s.frags.byID(g.id) == nil || s.frags.byID(g.id) == g {
		t.Fatal("reopen should start with a new instance")
	}
	s.closeFragment(s.frags.byID(g.id), "user")
	rows := s.collectExploreResults("甘特图", 0)
	if len(rows) == 0 || rows[0].key != "open:calendar:gantt" {
		t.Fatal("missing direct Gantt route")
	}
	s.settings.update(func(st *Settings) { st.DisabledApps = []string{"calendar"} })
	rows[0].run()
	if s.frags.byID(g.id) != nil {
		t.Fatal("reopened disabled page")
	}
}

func TestCardNavigationTrace(t *testing.T) {
	s := newEnv(t).s
	root := s.openFragment("builtin:trace", nil, "user")
	tools := root.visit("builtin:tools")
	s.openDetail(traceRef{tool: "demo"})
	detail := s.frags.byID("builtin:detail")
	if !tools.parked() || s.paneCount() != 1 || len(detail.cardPath()) != 2 {
		t.Fatal("lost trace parent")
	}
	detail.travel(false)
	if tools.parked() || s.recallCount() != 1 {
		t.Fatal("wrong trace source")
	}
}

func TestCardNavigationDragGesture(t *testing.T) {
	s := newEnv(t).s
	cal := s.openFragment("calendar:view", nil, "user")
	g := cal.visit("calendar:gantt")
	tt := ui.NewTester(g.view, 620, 490)
	settle(tt)
	tt.Drag(ui.Point{X: 470, Y: 60}, ui.Point{X: 490, Y: 240})
	if !g.pane().detached || !s.showing(cal) || s.paneCount() != 2 {
		t.Fatal("drag did not tear out the tab")
	}
}

func TestCardNavigationCloseHierarchyAndKeepDraft(t *testing.T) {
	s := newEnv(t).s
	root := s.openFragment("builtin:settings", nil, "user")
	cat := root.visit("surface:settings:privacy")
	item := cat.visit("surface:setting:clip-record")
	s.requestPageClose(item)
	if s.paneCount() != 0 || len(s.frags.closed) != 1 || s.frags.closed[0] != item.id {
		t.Fatal("close reopened a history page")
	}
	todo := s.openFragment("todo:list", nil, "user")
	todo.draft = "still writing"
	s.openFragment("note:list", nil, "user")
	s.closeAllCards()
	if !todo.stowed || s.frags.byID(todo.id) != todo || len(s.frags.open) != 1 {
		t.Fatal("discarded unsaved input")
	}
}
