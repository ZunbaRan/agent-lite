package shell

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// ---------- A3: the Settings shell ----------

// The nav is two everyday groups and a 更多 fold. Every row opens its page.
func TestSettingsNavGroupsAndEveryRowOpensItsPage(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	ct.Resize(consoleDefaultW, 1400)
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)

	top := []struct{ label, tab string }{
		{"通用", "appearance"}, {"模型", "models"}, {"快捷键", "shortcuts"}, {"权限与隐私", "privacy"},
		{"Bots", "bots"}, {"消息渠道", "channels"}, {"连接器", "connectors"}, {"MCP", "mcp"}, {"Skill", "skills"}, {"规则", "rules"},
	}
	more := []struct{ label, tab string }{
		{"定时简报", "briefings"}, {"Hooks", "hooks"}, {"记忆", "memory"},
		{"插件", "plugins"}, {"子代理", "agents"}, {"应用", "apps"}, {"模组", "modules"},
		{"团队与设备", "team"}, {"开发者", "developer"},
	}

	// Rows sit in the 212px sidebar, 30px tall, in order; the page is right of it.
	var rects []ui.Rect
	for _, it := range top {
		r, ok := ct.Find(it.label)
		if !ok {
			t.Fatalf("nav row %q missing", it.label)
		}
		if r.H != sgNavRowH || r.X < 0 || r.X+r.W > sgNavW {
			t.Fatalf("nav row %q is not a %vpx row inside the %vpx sidebar: %+v", it.label, sgNavRowH, sgNavW, r)
		}
		if n := len(rects); n > 0 && r.Y <= rects[n-1].Y {
			t.Fatalf("nav row %q is out of order", it.label)
		}
		rects = append(rects, r)
	}
	rowStep := rects[1].Y - rects[0].Y
	if groupStep := rects[4].Y - rects[3].Y; groupStep-rowStep != sgNavGroupGap {
		t.Fatalf("the two groups should be %vpx apart beyond a row step (%v), got %v", sgNavGroupGap, rowStep, groupStep)
	}
	search, ok := ct.Find("搜索设置")
	if !ok || search.Y > rects[0].Y || search.X+search.W > sgNavW {
		t.Fatalf("the search field belongs at the top of the sidebar: ok=%v %+v", ok, search)
	}

	// 更多 is closed at first and remembers being opened.
	for _, it := range more {
		if _, ok := ct.Find(it.label); ok {
			t.Fatalf("%q should be folded under 更多", it.label)
		}
	}
	if err := ct.Click("更多"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if !e.s.settings.get().SettingsMoreOpen {
		t.Fatal("opening 更多 was not saved")
	}
	for _, caption := range []string{"自动化", "扩展", "系统"} {
		if !strings.Contains(strings.Join(ct.Texts(), " | "), caption) {
			t.Fatalf("更多 is missing its %q caption", caption)
		}
	}

	for _, it := range append(top, more...) {
		if err := ct.Click(it.label); err != nil {
			t.Fatalf("click nav row %q: %v", it.label, err)
		}
		settle(ct)
		if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != it.tab {
			t.Fatalf("nav row %q opened %s/%s, want settings/%s", it.label, e.s.console.view, viewsExt(e.s).settingsTab, it.tab)
		}
		if _, ok := ct.Find("更多"); !ok {
			t.Fatalf("the nav is gone on %q", it.label)
		}
	}

	if err := ct.Click("更多"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if e.s.settings.get().SettingsMoreOpen {
		t.Fatal("closing 更多 was not saved")
	}
}

// A page under the closed fold opens the fold when something navigates to it.
func TestSettingsMoreFoldOpensForAFoldedPage(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)
	if _, ok := ct.Find("记忆"); ok {
		t.Fatal("记忆 should start folded")
	}
	e.s.NavigateToConsoleSetting("memory", "", cViewChat)
	settle(ct)
	if _, ok := ct.Find("记忆"); !ok || !e.s.settings.get().SettingsMoreOpen {
		t.Fatalf("navigating to 记忆 should open 更多: %s", strings.Join(ct.Texts(), " | "))
	}
	// A page above the fold leaves a closed fold closed.
	e.s.setSettingsMoreOpen(false)
	e.s.NavigateToConsoleSetting("privacy", "", cViewChat)
	settle(ct)
	if _, ok := ct.Find("记忆"); ok {
		t.Fatal("权限与隐私 is not folded; it must not open 更多")
	}
}

// What moved between pages is on its new page and gone from its old one.
func TestSettingsMovedItemsLiveOnTheirNewPages(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	chDreamsExt(e.s).launchdPlistDir = t.TempDir()
	ct.Resize(consoleDefaultW, 2400)
	page := func(tab string) string {
		t.Helper()
		e.s.NavigateToConsoleSetting(tab, "", cViewChat)
		settle(ct)
		if _, ok := ct.Find("← 返回"); !ok {
			t.Fatalf("expected top-bar ← 返回 button on %q", tab)
		}
		all := strings.Join(ct.Texts(), " | ")
		i := strings.Index(all, "设置 | / |") // the page sticky header after the sidebar nav
		if i < 0 {
			t.Fatalf("no Settings header on %q: %s", tab, all)
		}
		return all[i:]
	}
	for _, c := range []struct {
		tab  string
		has  []string
		lack []string
	}{
		{"appearance", []string{"后台运行", "macOS 后台常驻守护", "安装常驻守护", "外观主题"}, []string{"晨间简报", "⌥ Space"}},
		{"shortcuts", []string{"⌥ Space"}, []string{"晨间简报", "晚间回顾"}},
		{"briefings", []string{"晨间简报", "晚间回顾", "动态（图文信息流）"}, []string{"⌥ Space"}},
		{"channels", []string{"Telegram", "邮件"}, []string{"macOS 后台常驻守护", "长期记忆去重与整理", "局域网 A2A 配对密钥"}},
		{"memory", []string{"长期记忆去重与整理"}, []string{"Telegram"}},
		{"team", []string{"局域网 A2A 配对密钥", "对外名称"}, []string{"长期记忆去重与整理"}},
		{"developer", []string{"domain.registry", "project.businessPanel", "项目模板"}, []string{"外观主题", "重新扫描 modules/"}},
		{"modules", []string{"重新扫描 modules/"}, []string{"domain.registry"}},
	} {
		got := page(c.tab)
		for _, w := range c.has {
			if !strings.Contains(got, w) {
				t.Errorf("%s: missing %q in %s", c.tab, w, got)
			}
		}
		for _, w := range c.lack {
			if strings.Contains(got, w) {
				t.Errorf("%s: still shows %q in %s", c.tab, w, got)
			}
		}
	}
}

// ---------- A3: the retired Extensions view ----------

func TestRetiredExtensionsEntriesOpenSettingsPages(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	for old, want := range map[string]string{
		"plugins": "plugins", "skills": "skills", "connectors": "connectors", "im": "channels",
		"agent": "agents", "hooks": "hooks", "apps": "apps", "modules": "modules",
	} {
		e.s.consoleSwitchView(cViewChat)
		e.s.openExtensionsTab(old)
		settle(ct)
		if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != want {
			t.Fatalf("openExtensionsTab(%q) opened %s/%s, want settings/%s", old, e.s.console.view, viewsExt(e.s).settingsTab, want)
		}
		// The view id itself, as old callers pass it, lands on the same page.
		e.s.consoleSwitchView(cViewChat)
		e.s.consoleSwitchView(cViewExtensions)
		settle(ct)
		if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != want {
			t.Fatalf("consoleSwitchView(extensions) after %q opened %s/%s", old, e.s.console.view, viewsExt(e.s).settingsTab)
		}
	}
	// Old tab names in portals and saved links still resolve.
	for old, want := range map[string]string{"domains": "developer", "im": "channels", "agent": "agents", "dreams": "memory", "nonsense": "models"} {
		if got := canonSettingsTab(old); got != want {
			t.Errorf("canonSettingsTab(%q) = %q, want %q", old, got, want)
		}
	}
}

// ---------- A3: search ----------

func TestSettingsSearchReachesChannelsConnectorsAndPages(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	ct.Resize(consoleDefaultW, 2400)

	hit := func(q, id, tab string) {
		t.Helper()
		for _, h := range e.s.searchConsoleSettings(q) {
			if h.ID == id {
				if h.Tab != tab {
					t.Fatalf("search %q: %s is filed under %q, want %q", q, id, h.Tab, tab)
				}
				return
			}
		}
		t.Fatalf("search %q does not find %s", q, id)
	}
	for _, p := range []string{"telegram", "feishu", "wechat", "dingtalk", "discord", "email"} {
		hit(p, "channel-"+p, "channels")
	}
	hit("钉钉", "channel-dingtalk", "channels")
	hit("github", "connector-github", "connectors")
	hit("notion", "connector-notion", "connectors")
	hit("飞书", "connector-feishu", "connectors")
	hit("飞书", "channel-feishu", "channels")
	hit("晚报", "evening-review", "briefings")
	hit("开机自启", "channels-launchd", "appearance")
	hit("hooks", "page-hooks", "hooks")
	hit("配对密钥", "a2a-pairing", "team")

	// The extra destinations only navigate: they are not settings with a value.
	for _, snap := range e.s.ListSettingsSnapshot() {
		for _, pre := range []string{"channel-", "connector-", "page-"} {
			if strings.HasPrefix(snap.ID, pre) {
				t.Fatalf("navigation-only entry %q leaked into the settings snapshot", snap.ID)
			}
		}
	}
	if _, ok := e.s.GetSettingSnapshot("clip-record"); !ok {
		t.Fatal("a real setting lost its snapshot")
	}

	// Typed in the sidebar, a channel hit opens that platform's tab.
	e.s.consoleSwitchView(cViewSettings)
	ia := iaExt(e.s)
	e.s.setStr("console:set:query", &ia.settingsQuery, "discord")
	e.s.invalidate()
	settle(ct)
	if err := ct.Click("Discord 消息渠道"); err != nil {
		t.Fatalf("click the Discord hit: %v; %s", err, strings.Join(ct.Texts(), " | "))
	}
	settle(ct)
	if viewsExt(e.s).settingsTab != "channels" || extUI(e.s).imPage != "discord" {
		t.Fatalf("the Discord hit opened %s / %s", viewsExt(e.s).settingsTab, extUI(e.s).imPage)
	}
	if txt := strings.Join(ct.Texts(), " | "); !strings.Contains(txt, "已定位") || !strings.Contains(txt, "启用 Discord") {
		t.Fatalf("the Discord page should be open and marked: %s", txt)
	}

	// A connector hit opens the page with that row open.
	e.s.NavigateToConsoleSetting("", "connector-github", cViewChat)
	settle(ct)
	if viewsExt(e.s).settingsTab != "connectors" || iaExt(e.s).connExpandedID != "github" {
		t.Fatalf("connector-github opened %s with row %q", viewsExt(e.s).settingsTab, iaExt(e.s).connExpandedID)
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "启用 GitHub") {
		t.Fatalf("the GitHub row should show its form: %s", strings.Join(ct.Texts(), " | "))
	}
}

// ---------- A2: MCP ----------

func TestSettingsMCPPageListsTogglesSearchesAndAdds(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	ct.Resize(consoleDefaultW, 1600)
	e.s.mcpStore = sysmgr.NewMCPStore(t.TempDir())
	_ = e.s.mcpStore.Upsert(sysmgr.MCPServer{Name: "figma-dev", Command: "npx", Args: []string{"-y", "figma-mcp"}, Exposure: "direct"})
	_ = e.s.mcpStore.Upsert(sysmgr.MCPServer{Name: "postgres-ro", URL: "https://mcp.example/pg", Exposure: "deferred"})
	server := func(name string) sysmgr.MCPServer {
		t.Helper()
		list, _ := e.s.mcpStore.List()
		for _, srv := range list {
			if srv.Name == name {
				return srv
			}
		}
		t.Fatalf("no MCP server %q", name)
		return sysmgr.MCPServer{}
	}

	// The servers are on their own page, not among the connectors.
	e.s.NavigateToConsoleSetting("connectors", "", cViewChat)
	settle(ct)
	if txt := strings.Join(ct.Texts(), " | "); strings.Contains(txt, "figma-dev") || strings.Contains(txt, "Direct · 直连") {
		t.Fatalf("连接器 still lists MCP servers: %s", txt)
	}
	if err := ct.Click("MCP"); err != nil {
		t.Fatal(err)
	}
	settle(ct)

	// Built-in `lite` is selected by default in Left-List / Right-Detail, showing read-only info without edit/disable switch.
	mcpTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(mcpTxt, "开关控制启停；暴露策略分 4 档") {
		t.Fatalf("redundant MCP help paragraph must be removed: %s", mcpTxt)
	}
	for _, want := range []string{"lite", "内置 · 不可修改", "in-process · memory pipe", "内置工具目录"} {
		if !strings.Contains(mcpTxt, want) {
			t.Fatalf("built-in lite detail missing %q: %s", want, mcpTxt)
		}
	}
	if _, ok := ct.Find("启用 lite"); ok {
		t.Fatal("built-in lite must not be editable or disableable")
	}

	// Left-List / Right-Detail geometry: server rows sit in the 244px left list card.
	rowLite, okL := ct.Find("lite")
	rowFigma, okF := ct.Find("figma-dev")
	if !okL || !okF || rowFigma.W > sgSplitListW {
		t.Fatalf("MCP left list should be <= %vpx wide: lite=%+v figma=%+v", sgSplitListW, rowLite, rowFigma)
	}

	// Select figma-dev on the left, toggle its switch on the right.
	if err := ct.Click("figma-dev"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	a, ok1 := ct.Find("启用 figma-dev")
	if !ok1 || a.X <= rowFigma.X+rowFigma.W {
		t.Fatalf("detail switch belongs right of the left list: row=%+v switch=%+v", rowFigma, a)
	}
	if a.W != sgSwitchW || a.H != sgSwitchH {
		t.Fatalf("the enable switch is %vx%v, want %vx%v", a.W, a.H, sgSwitchW, sgSwitchH)
	}
	if err := ct.Click("启用 figma-dev"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if server("figma-dev").IsEnabled() || !server("postgres-ro").IsEnabled() {
		t.Fatal("the switch should turn off figma-dev alone")
	}

	// Select postgres-ro and change exposure.
	if err := ct.Click("postgres-ro"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if err := ct.Click("postgres-ro Hide · 隐藏"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if got := server("postgres-ro").EffectiveExposure(); got != "hidden" {
		t.Fatalf("exposure strip set %q", got)
	}

	// Search narrows the left list and auto-selects matching server.
	ia := iaExt(e.s)
	e.s.setStr("console:mcp:q", &ia.mcpQuery, "figma")
	e.s.invalidate()
	settle(ct)
	if _, ok := ct.Find("postgres-ro"); ok {
		t.Fatal("search kept a server that does not match")
	}
	if _, ok := ct.Find("启用 figma-dev"); !ok {
		t.Fatal("search should auto-select matching server in detail pane")
	}
	e.s.setStr("console:mcp:q", &ia.mcpQuery, "")

	// Adding a server selects it immediately in Right-Detail.
	if err := ct.Click("+ 添加服务器"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	e.s.setStr("console:mcp:name", &ia.mcpAddName, "linear")
	e.s.setStr("console:mcp:target", &ia.mcpAddTarget, "https://mcp.linear.app/sse")
	if err := ct.Click("保存"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if got := server("linear"); got.URL != "https://mcp.linear.app/sse" {
		t.Fatalf("added server: %+v", got)
	}
	if _, ok := ct.Find("启用 linear"); !ok {
		t.Fatalf("the new server should be selected in Right-Detail: %s", strings.Join(ct.Texts(), " | "))
	}
}

func TestSettingsAlwaysVisibleBackButtonAndLeftRightSplits(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	ct.Resize(consoleDefaultW, 1600)

	// 1. Entering Settings from Projects via gear button (consoleSwitchView) shows ← 返回 and jumps back to Projects.
	e.s.consoleSwitchView(cViewProjects)
	settle(ct)
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)
	if _, ok := ct.Find("← 返回"); !ok {
		t.Fatal("expected ← 返回 button when entering Settings via gear / ⌘,")
	}
	if err := ct.Click("← 返回"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if e.s.console.view != cViewProjects {
		t.Fatalf("expected ← 返回 to jump back to Projects, got %q", e.s.console.view)
	}

	// 2. Skill page: Left-List / Right-Detail + built-in read-only preview + create/edit personal Skill.
	e.s.skStore = sysmgr.NewSkillStore(t.TempDir())
	e.s.consoleSwitchView(cViewSettings)
	e.s.openSettingsTab(setTabSkills)
	settle(ct)
	skTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(skTxt, "内置 · 只读") || !strings.Contains(skTxt, "SKILL.md") {
		t.Fatalf("expected built-in Skill read-only preview on Right-Detail: %s", skTxt)
	}
	if err := ct.Click("+ 新建 Skill"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	ia := iaExt(e.s)
	e.s.setStr("console:sk:newid", &ia.skillAddID, "weekly-sync")
	e.s.setStr("console:sk:newbody", &ia.skillAddDraft, "---\nname: Weekly Sync\ndescription: Summarize weekly deliverables\n---\n\n# Steps\n- Gather PRs\n")
	if err := ct.Click("保存 Skill"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if _, ok := ct.Find("保存修改"); !ok {
		t.Fatalf("expected newly created personal Skill to open editable Right-Detail: %s", strings.Join(ct.Texts(), " | "))
	}

	// 3. Project Templates (设置 -> 开发者 -> 项目模板): Left-List / Right-Detail preview & edit.
	e.s.openSettingsTab(setTabDeveloper)
	settle(ct)
	devTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"产品研发", "预设资料目录", "产品架构与规范", "初始项目指令预览（AGENTS.md）", "编辑模板"} {
		if !strings.Contains(devTxt, want) {
			t.Fatalf("Project Templates inspector missing %q: %s", want, devTxt)
		}
	}
	if err := ct.Click("编辑模板"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	e.s.setStr("console:ptpl:sum", &ia.projTplSummaryDraft, "自定义研发迭代与架构契约核验模板")
	if err := ct.Click("保存模板"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "自定义研发迭代与架构契约核验模板") {
		t.Fatalf("expected saved Project Template summary reflected in preview")
	}
}

// ---------- A3: 模型 ----------

func TestSettingsModelsProviderSplit(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	ct.Resize(consoleDefaultW, 1600)
	e.s.NavigateToConsoleSetting("models", "", cViewChat)
	settle(ct)

	row, ok := ct.Find("DeepSeek API")
	if !ok || row.W > sgProvListW || row.H != sgNavRowH || row.X < sgNavW {
		t.Fatalf("the provider list should be a %vpx column of %vpx rows: ok=%v %+v", sgProvListW, sgNavRowH, ok, row)
	}
	add, ok := ct.Find("+ 自定义 API")
	if !ok || add.X < row.X+row.W {
		t.Fatalf("the detail card belongs right of the list: list row %+v, button %+v", row, add)
	}
	if err := ct.Click("DeepSeek API"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if got := providerUI(e.s).page; got != "deepseek" {
		t.Fatalf("clicking the row opened %q", got)
	}
	// The list stays where it was; the provider's page is beside it.
	after, ok := ct.Find("DeepSeek API")
	if !ok || after.X != row.X || after.Y != row.Y {
		t.Fatalf("the list moved when a provider opened: %+v -> %+v", row, after)
	}
}

// ---------- A3: the kit ----------

func TestSettingsKitGeometry(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	on, clicks := true, 0
	const winW = 1200
	ct := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		withSettingsKit(func() {
			sgPage("p", func() {
				sGroup("g", "外观", func() {
					sRow("r1", "开关行", "", func() { sgSwitch("sw", "测试开关", on, func() { on = !on }) })
					sRow("r2", "按钮行", "", func() { mgBtn("b", "标准按钮", mgPrimary, false, func() { clicks++ }) })
					sRow("r3", "小按钮行", "带一行说明的行会更高", func() { mgBtn("bs", "小按钮", mgOutline, true, func() { clicks++ }) })
				})
				sgTabStrip("tabs", []sgTab{{ID: "a", Label: "甲"}, {ID: "b", Label: "乙", Dot: true, DotA: "乙 已连接"}}, "a", false, func(string) { clicks++ })
			})
		})
	}, winW, 500)
	settle(ct)
	must := func(label string) ui.Rect {
		t.Helper()
		r, ok := ct.Find(label)
		if !ok {
			t.Fatalf("no %q", label)
		}
		return r
	}
	sw, btn, small, tab := must("测试开关"), must("标准按钮"), must("小按钮"), must("甲")
	if sw.W != sgSwitchW || sw.H != sgSwitchH {
		t.Errorf("switch is %vx%v, want 32x19", sw.W, sw.H)
	}
	if btn.H != mgBtnH || small.H != mgBtnSmH {
		t.Errorf("buttons are %v and %v tall, want 27 and 26", btn.H, small.H)
	}
	if want := float32(sgTabsH - 2*sgTabsPad); tab.H != want {
		t.Errorf("a tab is %v tall inside the %v strip, want %v", tab.H, float32(sgTabsH), want)
	}
	// The page is 880 wide and centered; controls end at the card's 1px
	// border and 14px padding.
	if right, want := sw.X+sw.W, float32(winW+sgPageMaxW)/2-sgRule-sgCardPadX; right != want {
		t.Errorf("the control's right edge is at %v, want %v (an 880px centered page)", right, want)
	}
	// A one-line row is 48 tall, with a 1px rule before the next; a row
	// with a description grows past that.
	if step := (btn.Y + btn.H/2) - (sw.Y + sw.H/2); step != sgRowH+sgRule {
		t.Errorf("row step is %v, want %v", step, float32(sgRowH+sgRule))
	}
	if step := (small.Y + small.H/2) - (btn.Y + btn.H/2); step <= sgRowH+sgRule {
		t.Errorf("a two-line row should be taller than the minimum: step %v", step)
	}
	_ = must("乙 已连接")
	for _, l := range []string{"测试开关", "标准按钮", "小按钮", "乙"} {
		if err := ct.Click(l); err != nil {
			t.Fatal(err)
		}
		settle(ct)
	}
	if on || clicks != 3 {
		t.Fatalf("clicks did not reach the controls: on=%v clicks=%d", on, clicks)
	}
}

// Settings pages and the rest of Console share unified Quiet-M3E control geometry.
func TestSettingsPagesUseTheKitControls(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	ct.Resize(consoleDefaultW, 2000)

	e.s.NavigateToConsoleSetting("privacy", "", cViewChat)
	settle(ct)
	sw, ok := ct.Find("切换记录剪贴板历史")
	if !ok || sw.W != sgSwitchW || sw.H != sgSwitchH {
		t.Fatalf("the privacy switch should be the 36x20 Quiet-M3E switch: ok=%v %+v", ok, sw)
	}
	if sw.X < sgNavW || sw.X+sw.W > sgNavW+(float32(consoleDefaultW)-sgNavW+sgPageMaxW)/2 {
		t.Fatalf("the switch is outside the centered 880px page: %+v", sw)
	}

	e.s.NavigateToConsoleSetting("team", "", cViewChat)
	settle(ct)
	for _, l := range []string{"保存身份", "随机生成", "保存密钥"} {
		b, ok := ct.Find(l)
		if !ok || b.H < mgBtnSmH || b.H > mgBtnH {
			t.Fatalf("button %q should use Quiet-M3E button height (%v..%v): ok=%v %+v", l, mgBtnSmH, mgBtnH, ok, b)
		}
	}

	// Outside Settings the console helpers share the exact same Quiet-M3E primary button height.
	var out ui.Rect
	ot := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		e.s.consolePrimaryBtn("x", "外部按钮", func() {})
	}, 400, 200)
	settle(ot)
	if out, ok = ot.Find("外部按钮"); !ok || out.H != mgBtnH {
		t.Fatalf("outside Settings the primary button should match Quiet-M3E height %v: ok=%v %+v", mgBtnH, ok, out)
	}
}

// ---------- A1: the sidebar ----------

func TestSidebarRunningStateWithoutWorkingCard(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	wb := e.s.StartWorkbenchSession("Running Bench")
	idle := e.s.StartWorkbenchSession("Idle Bench")
	e.s.switchSession(mainSessionID)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	st := e.s.sess.cache[wb.ID]
	if st == nil {
		t.Fatal("the background workbench session has no cached state")
	}
	st.running = true
	e.s.invalidate()
	settle(ct)

	noCard := func() {
		t.Helper()
		for _, txt := range ct.Texts() {
			if strings.HasPrefix(txt, "运行中") {
				t.Fatalf("the pinned working card is back: %q", txt)
			}
		}
	}
	noCard()
	// The running row carries the live dot, on its own row; the idle one has none.
	dot, ok := ct.Find("正在运行")
	row, ok2 := ct.Find("Running Bench")
	other, ok3 := ct.Find("Idle Bench")
	if !ok || !ok2 || !ok3 {
		t.Fatalf("rows or live dot missing: dot=%v running=%v idle=%v", ok, ok2, ok3)
	}
	if dot.Y < row.Y || dot.Y+dot.H > row.Y+row.H {
		t.Fatalf("the live dot is not on the running row: dot=%+v row=%+v", dot, row)
	}
	if dot.Y >= other.Y && dot.Y+dot.H <= other.Y+other.H {
		t.Fatalf("the live dot is on the idle row: dot=%+v idle=%+v", dot, other)
	}
	if _, ok := ct.Find("1 个运行中"); ok {
		t.Fatal("an open group needs no running count: its rows show it")
	}

	// Collapsed, the header says how many are running inside.
	if err := ct.Click("工作台"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if _, ok := ct.Find("Running Bench"); ok {
		t.Fatal("工作台 did not collapse")
	}
	badge, ok := ct.Find("1 个运行中")
	head, _ := ct.Find("工作台")
	if !ok || badge.Y < head.Y || badge.Y+badge.H > head.Y+head.H {
		t.Fatalf("a collapsed group with a running session should show ● 1 on its header: ok=%v badge=%+v head=%+v", ok, badge, head)
	}
	noCard()

	// Two running: the count follows. None running: no badge.
	e.s.sess.cache[idle.ID].running = true
	e.s.invalidate()
	settle(ct)
	if _, ok := ct.Find("2 个运行中"); !ok {
		t.Fatal("the header should count both running sessions")
	}
	st.running, e.s.sess.cache[idle.ID].running = false, false
	e.s.invalidate()
	settle(ct)
	for _, l := range []string{"1 个运行中", "2 个运行中", "正在运行"} {
		if _, ok := ct.Find(l); ok {
			t.Fatalf("nothing is running, but the sidebar shows %q", l)
		}
	}
}

func TestSidebarShowsNoShortcutBadgesButCmdDigitsStillJump(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	a := e.s.StartWorkbenchSession("Bench A")
	b := e.s.StartWorkbenchSession("Bench B")
	e.s.switchSession(mainSessionID)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)

	badge := regexp.MustCompile(`^(⌘ ?)?[1-9]$`)
	check := func(when string) {
		t.Helper()
		for _, txt := range ct.Texts() {
			if badge.MatchString(strings.TrimSpace(txt)) {
				t.Fatalf("%s: the sidebar draws a shortcut badge %q", when, txt)
			}
		}
	}
	check("at rest")

	targets := craftExt(e.s).quickTargets
	if len(targets) < 3 || targets[0] != mainSessionID {
		t.Fatalf("the quick-jump slots should still be assigned in sidebar order, got %v", targets)
	}
	slot := func(id string) ui.Key {
		t.Helper()
		keys := []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9}
		for i, tid := range targets {
			if tid == id {
				return keys[i]
			}
		}
		t.Fatalf("session %s has no slot in %v", id, targets)
		return 0
	}
	for _, id := range []string{a.ID, b.ID, mainSessionID} {
		ct.Key(ui.Cmd, slot(id))
		settle(ct)
		if got := e.s.activeSessID(); got != id {
			t.Fatalf("⌘digit for %s switched to %s", id, got)
		}
		check("after a ⌘digit jump") // the old badges latched on after a ⌘ press
	}

	// The model popover lists models without ⌘N either.
	e.s.switchSession(a.ID)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	check("in a workbench session")
}

func TestSettingsVisualSnapshots(t *testing.T) {
	dir := os.Getenv("AL_SNAP")
	if dir == "" {
		t.Skip("set AL_SNAP to render Settings PNG snapshots")
	}
	defer theme.SetSkin(theme.SkinPaper)
	theme.RegisterFonts()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	renderSnap := func(name, skin, tab string, moreOpen bool) {
		t.Helper()
		theme.SetSkin(skin)
		e, ct := newConsoleViewsTestEnv(t)
		e.s.themeSig().Set(theme.Pieces())
		ct.Resize(1280, 960)
		e.s.consoleSwitchView(cViewSettings)
		e.s.setSettingsMoreOpen(moreOpen)
		e.s.openSettingsTab(tab)
		settle(ct)
		ct.Frame()
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, ct.Image()); err != nil {
			t.Fatal(err)
		}
	}

	renderSnap("settings-general-paper", theme.SkinPaper, setTabGeneral, true)
	renderSnap("settings-models-paper", theme.SkinPaper, setTabModels, false)
	renderSnap("settings-general-dark", theme.SkinDark, setTabGeneral, true)
}

func TestSettingsButtonClicksPreserveScrollPosition(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	ct.Resize(1280, 520)
	e.s.consoleSwitchView(cViewSettings)
	e.s.openSettingsTab(setTabModels)
	settle(ct)

	stModels := e.s.consoleScrollState("set-page:" + setTabModels)
	if stModels.MaxY() < 120 {
		t.Fatalf("expected scrollable Models page in 520px viewport, MaxY=%v", stModels.MaxY())
	}
	wantY := stModels.MaxY()
	stModels.ScrollTo(0, wantY)
	settle(ct)
	if got := stModels.Y(); got != wantY {
		t.Fatalf("initial scroll Y = %v, want %v", got, wantY)
	}
	beforeOR, ok := ct.Find("OpenRouter")
	if !ok {
		t.Fatal("expected OpenRouter row to be visible after scrolling to bottom")
	}

	for _, target := range []string{"OpenRouter", "Anthropic API", "网络代理", "← 返回服务商"} {
		if err := ct.Click(target); err != nil {
			t.Fatalf("click %q: %v", target, err)
		}
		settle(ct)
		if got := stModels.Y(); got != wantY {
			t.Fatalf("clicking %q reset scroll Y to %v, want %v", target, got, wantY)
		}
		afterOR, ok := ct.Find("OpenRouter")
		if !ok || afterOR.Y != beforeOR.Y {
			t.Fatalf("clicking %q shifted OpenRouter row Y from %v to %v (ok=%v)", target, beforeOR.Y, afterOR.Y, ok)
		}
	}

	// Switching to another Settings tab uses its own independent scroll state
	// and also preserves scroll when clicking buttons at the bottom of that page.
	e.s.openSettingsTab(setTabGeneral)
	settle(ct)
	stGen := e.s.consoleScrollState("set-page:" + setTabGeneral)
	if stGen.Y() != 0 {
		t.Fatalf("fresh General tab started at Y=%v, want 0", stGen.Y())
	}
	if stGen.MaxY() > 80 {
		genY := stGen.MaxY()
		stGen.ScrollTo(0, genY)
		settle(ct)
		if err := ct.Click("刷新状态"); err != nil {
			t.Fatalf("click 刷新状态 on scrolled General page: %v", err)
		}
		settle(ct)
		if got := stGen.Y(); got != genY {
			t.Fatalf("clicking button on General tab reset scroll Y to %v, want %v", got, genY)
		}
	}
}

func TestAppsNavigationBackStackTearOutAndClipDownsample(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	ct.Resize(consoleDefaultW, 1800)

	// 1. Chat -> Settings / Apps -> click "打开 后台任务" -> topbar ← 返回 returns to Settings / Apps -> ← 返回 returns to Chat.
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	e.s.consoleSwitchView(cViewSettings)
	e.s.openSettingsTab(setTabApps)
	settle(ct)

	if err := ct.Click("打开 后台任务"); err != nil {
		t.Fatalf("click 打开 后台任务 from Settings/Apps: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewTasks {
		t.Fatalf("expected cViewTasks, got %q", e.s.console.view)
	}
	if _, ok := ct.Find("← 返回"); !ok {
		t.Fatalf("expected top-bar ← 返回 button on 后台任务 after jumping from Settings/Apps")
	}
	// 后台任务 page also carries its header tear-out button ("弹出卡片 tasks").
	if err := ct.Click("弹出卡片 tasks"); err != nil {
		t.Fatalf("tear out tasks card from 后台任务 header: %v", err)
	}
	settle(ct)
	if !e.s.IsSurfaceTornOut("tasks") {
		t.Fatalf("expected tasks surface torn out into floating card")
	}
	if err := ct.Click("← 返回"); err != nil {
		t.Fatalf("click ← 返回 on 后台任务: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != setTabApps {
		t.Fatalf("expected ← 返回 from 后台任务 to return to settings/apps, got %s/%s", e.s.console.view, viewsExt(e.s).settingsTab)
	}
	if err := ct.Click("← 返回"); err != nil {
		t.Fatalf("click ← 返回 on settings/apps: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewChat {
		t.Fatalf("expected second ← 返回 to return to Chat, got %q", e.s.console.view)
	}

	// 2. Settings / Apps -> Tear out small card directly ("弹出小卡片 待办") AND open docked ("打开 剪贴板") -> tear out from docked header -> back to Settings / Apps.
	e.s.consoleSwitchView(cViewSettings)
	e.s.openSettingsTab(setTabApps)
	settle(ct)

	if err := ct.Click("弹出小卡片 待办"); err != nil {
		t.Fatalf("click 弹出小卡片 待办 directly in Settings/Apps: %v", err)
	}
	settle(ct)
	if !e.s.IsSurfaceTornOut("app:todo:list") {
		t.Fatalf("expected todo:list torn out into small floating card from Settings/Apps")
	}

	if err := ct.Click("打开 剪贴板"); err != nil {
		t.Fatalf("click 打开 剪贴板 from Settings/Apps: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewBuiltinApp || e.s.console.activeBuiltinAppID != "clip:history" {
		t.Fatalf("expected cViewBuiltinApp/clip:history, got %s/%s", e.s.console.view, e.s.console.activeBuiltinAppID)
	}
	clipTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(clipTxt, "← 返回成果库") {
		t.Fatalf("剪贴板 opened from Settings/Apps must NOT show hardcoded ← 返回成果库: %s", clipTxt)
	}
	if !strings.Contains(clipTxt, "← 返回设置") || !strings.Contains(clipTxt, "↗ 弹出小卡片") {
		t.Fatalf("剪贴板 header missing ← 返回设置 or ↗ 弹出小卡片: %s", clipTxt)
	}
	if err := ct.Click("↗ 弹出小卡片"); err != nil {
		t.Fatalf("click ↗ 弹出小卡片 on 剪贴板: %v", err)
	}
	settle(ct)
	if !e.s.IsSurfaceTornOut("app:clip:history") {
		t.Fatalf("expected clip:history torn out into floating card")
	}
	if err := ct.Click("← 返回"); err != nil {
		t.Fatalf("click ← 返回 from 剪贴板: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != setTabApps {
		t.Fatalf("expected ← 返回 from 剪贴板 to return to settings/apps, got %s/%s", e.s.console.view, viewsExt(e.s).settingsTab)
	}

	// 3. Large Retina PNG downsampler produces compact <= 128x96 bitmap.
	bigImg := image.NewRGBA(image.Rect(0, 0, 2048, 1268))
	bigImg.Set(10, 10, color.RGBA{R: 40, G: 120, B: 220, A: 255})
	pngPath := filepath.Join(t.TempDir(), "retina.png")
	f, err := os.Create(pngPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, bigImg); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	thumb := decodeDownsampledClipBitmap(pngPath, 128, 96)
	if thumb == nil {
		t.Fatal("expected non-nil downsampled clip bitmap")
	}
	bm, ok := thumb.(*ui.Bitmap)
	if !ok {
		t.Fatalf("expected *ui.Bitmap, got %T", thumb)
	}
	if w, h := bm.Size(); w > 128 || h > 96 || w <= 0 || h <= 0 {
		t.Fatalf("expected downsampled size within 128x96, got %dx%d", w, h)
	}
}
