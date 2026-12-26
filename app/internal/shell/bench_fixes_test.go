package shell

import (
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

func TestBenchFixes_BF_REL_06_ToggleMyGoInspectorNeverPanics(t *testing.T) {
	// 1. Nil Shell receiver must never panic.
	var nilShell *Shell
	nilShell.ToggleMyGoInspector()

	// 2. Headless Shell with nil console.win and nil panel must not panic and should toast.
	e := newEnv(t)
	e.s.console.win = nil
	e.s.panel = nil
	e.s.ToggleMyGoInspector()
	if strings.TrimSpace(e.s.console.toastMsg) == "" {
		t.Fatalf("expected helpful toast message when no window is available")
	}

	// 3. Window with Page() == nil (mirrors native MyGo ui.View Surface windows
	// where Window.Page() returns nil) must NEVER dereference nil Page and must
	// degrade safely with an inspector shortcut toast.
	e.s.console.toastMsg = ""
	e.s.console.win = &mygo.Window{}
	if e.s.console.win.Page() != nil {
		t.Fatalf("expected zero-value mygo.Window to have nil Page()")
	}
	e.s.ToggleMyGoInspector()
	if !strings.Contains(e.s.console.toastMsg, "F12") {
		t.Fatalf("expected native-surface fallback toast mentioning F12, got %q", e.s.console.toastMsg)
	}

	// 4. Panel-only window with Page() == nil must also degrade safely without panic.
	e.s.console.toastMsg = ""
	e.s.console.win = nil
	e.s.panel = &mygo.Window{}
	e.s.ToggleMyGoInspector()
	if !strings.Contains(e.s.console.toastMsg, "F12") {
		t.Fatalf("expected panel fallback toast mentioning F12, got %q", e.s.console.toastMsg)
	}
	e.s.panel = nil
}

func TestBenchFixes_BM_IA_05_SettingsSearchInlineMCPExposureAndReset(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.mcpStore = sysmgr.NewMCPStore(t.TempDir())
	if err := e.s.mcpStore.Upsert(sysmgr.MCPServer{
		Name:     "figma-dev",
		Command:  "npx",
		Args:     []string{"-y", "figma-mcp"},
		Exposure: "direct",
	}); err != nil {
		t.Fatalf("upsert mcp server: %v", err)
	}

	// Step 1: Enter Settings.
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)

	// Step 2: Filter Settings by "MCP".
	ia := iaExt(e.s)
	ia.settingsQuery = "MCP"
	e.s.setStr("console:set:query", &ia.settingsQuery, "MCP")
	e.s.invalidate()
	settle(ct)

	// The sidebar's results replace the nav list while there is a query.
	if _, ok := ct.Find("权限与隐私"); ok {
		t.Fatalf("nav rows must give way to search results; got: %s", strings.Join(ct.Texts(), " | "))
	}
	// Step 3: the hit opens the MCP 服务器 page with the server ringed …
	if err := ct.Click("MCP · figma-dev"); err != nil {
		t.Fatalf("click the MCP server search hit: %v", err)
	}
	settle(ct)
	if got := viewsExt(e.s).settingsTab; got != "mcp" || !e.s.isSettingHighlighted("mcp-figma-dev") {
		t.Fatalf("search hit should open settings/mcp on figma-dev, got tab=%q highlight=%q", got, iaExt(e.s).highlightSettingID)
	}
	if _, ok := ct.Find("权限与隐私"); !ok {
		t.Fatal("opening a hit should clear the query and bring the nav list back")
	}
	// … where its exposure strip is one click away.
	if err := ct.Click("figma-dev Defer · 按需"); err != nil {
		t.Fatalf("click Defer on the server's exposure strip: %v", err)
	}
	settle(ct)

	srvs, err := e.s.mcpStore.List()
	if err != nil {
		t.Fatalf("mcpStore.List: %v", err)
	}
	gotExp := ""
	for _, srv := range srvs {
		if srv.Name == "figma-dev" {
			gotExp = srv.EffectiveExposure()
		}
	}
	if gotExp != "deferred" {
		t.Fatalf("expected figma-dev exposure updated to deferred in 3 steps, got %q", gotExp)
	}

	// Leave Settings and verify stale search query is cleared automatically.
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	if iaExt(e.s).settingsQuery != "" {
		t.Fatalf("expected leaving Settings to clear stale settingsQuery, got %q", iaExt(e.s).settingsQuery)
	}
	if sigVal := e.s.strSig("console:set:query", &iaExt(e.s).settingsQuery).Peek(); sigVal != "" {
		t.Fatalf("expected console:set:query signal cleared after leaving Settings, got %q", sigVal)
	}

	// Re-enter Settings and confirm no leftover search results filter the page.
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)
	reenterTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(reenterTxt, "匹配到") {
		t.Fatalf("re-entering Settings should not retain previous search filter; got: %s", reenterTxt)
	}
}

func TestBenchFixes_BM_IA_05_ExploreCalendarFloatingCard(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.consoleSwitchView(cViewCalendar)
	settle(ct)

	// Path A (<= 3 steps): Cmd+K Explore -> search "日程" -> click "浮卡打开".
	e.s.openExplore()
	et := ui.NewTester(e.s.exploreView, exploreW, exploreH)
	e.s.setExploreQuery("日程")
	settle(et)

	expTxt := strings.Join(et.Texts(), " | ")
	if !strings.Contains(expTxt, "日程与甘特图") || !strings.Contains(expTxt, "浮卡打开") {
		t.Fatalf("expected Explore search for '日程' to render '浮卡打开' secondary button; got: %s", expTxt)
	}

	// Verify collectExploreResults wires floatRun for app items.
	hits := e.s.collectExploreResults("日程", 1)
	var calHit *exploreActionItem
	for i := range hits {
		if hits[i].appID == "calendar" {
			calHit = &hits[i]
			break
		}
	}
	if calHit == nil || calHit.floatRun == nil {
		t.Fatalf("expected calendar explore item to have non-nil floatRun, got %+v", hits)
	}

	// Click "浮卡打开" button -> pops out floating surface:calendar card & closes Explore.
	if err := et.Click("浮卡打开"); err != nil {
		t.Fatalf("click '浮卡打开' in Explore search results: %v", err)
	}
	settle(et)
	if e.s.exploreOpen() {
		t.Fatalf("expected Explore to close after opening floating card")
	}
	if f := e.s.frags.byID(SurfaceFragmentID("calendar")); f == nil {
		t.Fatalf("expected floating calendar surface card (%q) to be open, open frags=%d", SurfaceFragmentID("calendar"), len(e.s.frags.open))
	}

	// Docking back to Board closes the floating card cleanly.
	if err := e.s.DockSurfaceToBoard("calendar"); err != nil {
		t.Fatalf("DockSurfaceToBoard(calendar): %v", err)
	}
	if f := e.s.frags.byID(SurfaceFragmentID("calendar")); f != nil {
		t.Fatalf("expected floating calendar card closed after DockSurfaceToBoard")
	}

	// Path B (2 steps): Cmd+K Explore empty grid -> click "日程与甘特图 浮卡打开" icon button.
	e.s.openExplore()
	settle(et)
	if err := et.Click("日程与甘特图 浮卡打开"); err != nil {
		t.Fatalf("click empty-grid floating button for calendar: %v", err)
	}
	settle(et)
	if f := e.s.frags.byID(SurfaceFragmentID("calendar")); f == nil {
		t.Fatalf("expected floating calendar card to open from Explore empty app grid")
	}
}
