package shell

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/macos"
	"agentlite/internal/memory"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

func TestConsoleOverviewPortalsAndModelPopover(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.mcpStore = sysmgr.NewMCPStore(t.TempDir())
	_ = e.s.mcpStore.Upsert(sysmgr.MCPServer{Name: "figma-dev", Command: "npx", Args: []string{"-y", "figma-mcp"}, Exposure: "direct"})
	_ = e.s.mcpStore.Upsert(sysmgr.MCPServer{Name: "postgres-ro", URL: "https://mcp.example/pg", Exposure: "deferred"})

	// 2 macOS permissions unauthorized (ScreenRecording + FullDiskAccess)
	e.s.testPerms = macos.PermissionStatus{
		ScreenRecording: false,
		Accessibility:   true,
		FullDiskAccess:  false,
		Notifications:   true,
	}
	_, _, _ = e.data.Todos.Add(apps.NewTodo{Title: "核对客户交付清单"})
	_, _ = e.data.Inbox.Add(apps.NewInboxItem{
		ExternalID: "ia-ibx-1",
		Kind:       apps.InboxApproval,
		Title:      "对外客户确认邮件待发",
		Body:       "已按团队规范校验",
	})

	// Switch to Overview
	e.s.consoleSwitchView(cViewOverview)
	settle(ct)

	// Overview has been removed from top nav: switching to cViewOverview routes cleanly to Chat,
	// where the inline Model/Thinking Popover and Settings Portal + smart Back button live.
	ovTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(ovTxt, "概览") {
		t.Fatalf("top nav must no longer render 概览; got: %s", ovTxt)
	}
	if !strings.Contains(ovTxt, "deepseek-v4-flash · 思考：低") {
		t.Fatalf("Chat header missing model capsule; got: %s", ovTxt)
	}

	// Open inline Model/Thinking Popover and switch to Pro + High
	if err := ct.Click("deepseek-v4-flash · 思考：低"); err != nil {
		t.Fatalf("open model popover: %v", err)
	}
	settle(ct)
	if err := ct.Click("deepseek-v4-pro"); err != nil {
		t.Fatalf("pick deepseek-v4-pro: %v", err)
	}
	settle(ct)
	if got := e.s.settings.get().Model; got != "deepseek-v4-pro" {
		t.Fatalf("expected default model deepseek-v4-pro, got %q", got)
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "deepseek-v4-pro · 思考：高") {
		t.Fatalf("expected unambiguous colon thinking label after switching to pro; got: %s", strings.Join(ct.Texts(), " | "))
	}

	// Dismiss the open model popover
	if err := ct.Click("关闭"); err != nil {
		t.Fatalf("close model popover: %v", err)
	}
	settle(ct)

	// A portal that still names the briefing's old page (快捷键) lands on 定时简报,
	// opens the 更多 fold it sits in, and offers the smart Back button to Chat.
	e.s.NavigateToConsoleSetting("shortcuts", "evening-review", cViewChat)
	settle(ct)
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != "briefings" {
		t.Fatalf("expected portal to jump to settings/briefings, got view=%q tab=%q", e.s.console.view, viewsExt(e.s).settingsTab)
	}
	if !e.s.settings.get().SettingsMoreOpen {
		t.Fatal("landing on a folded page should open 更多")
	}
	setTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"已定位", "定时简报", "晚间回顾（18:00 后）"} {
		if !strings.Contains(setTxt, want) {
			t.Fatalf("Settings briefings portal missing %q; got: %s", want, setTxt)
		}
	}
	if _, ok := ct.AccessNamed("← 返回"); !ok {
		t.Fatal("expected icon-only '← 返回' button accessible in top bar")
	}
	if strings.Contains(setTxt, "⌥ Space") {
		t.Fatalf("定时简报 must not carry the shortcuts; got: %s", setTxt)
	}

	// Return to Chat via Back button
	if err := ct.Click("← 返回"); err != nil {
		t.Fatalf("click smart back button: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewChat {
		t.Fatalf("expected Back button to return to Chat, got %q", e.s.console.view)
	}
}

func TestConsoleSettingsWeightedSearchPositiveClipboardAndMCP(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.mcpStore = sysmgr.NewMCPStore(t.TempDir())
	_ = e.s.mcpStore.Upsert(sysmgr.MCPServer{Name: "figma-dev", Command: "npx", Args: []string{"-y", "figma-mcp"}, Exposure: "direct"})
	_ = e.s.mcpStore.Upsert(sysmgr.MCPServer{Name: "postgres-ro", URL: "https://mcp.example/pg", Exposure: "deferred"})

	// 1. Weighted search: "MCP" ranks MCP items before connectors
	mcpHits := e.s.searchConsoleSettings("mcp")
	if len(mcpHits) < 2 {
		t.Fatalf("expected MCP search hits, got %+v", mcpHits)
	}
	if !strings.HasPrefix(mcpHits[0].ID, "mcp-") {
		t.Fatalf("expected MCP server/section to rank #1 for query 'mcp', got %q (%s)", mcpHits[0].ID, mcpHits[0].Title)
	}

	// 2. Colloquial synonym "晚报" matches Evening Review
	briefHits := e.s.searchConsoleSettings("晚报")
	if len(briefHits) == 0 || briefHits[0].ID != "evening-review" {
		t.Fatalf("expected '晚报' to match evening-review first, got %+v", briefHits)
	}

	// 3. Global Cmd+K Explore renders a first-class "设置与能力" section for "晚报" & clears stale query on reopen
	e.s.openExplore()
	et := ui.NewTester(e.s.exploreView, exploreW, exploreH)
	e.s.setExploreQuery("晚报")
	settle(et)
	expViewTxt := strings.Join(et.Texts(), " | ")
	for _, want := range []string{"设置 (1)", "晚间回顾（18:00 后）", "定位 →"} {
		if !strings.Contains(expViewTxt, want) {
			t.Fatalf("Cmd+K Explore view missing first-class settings section %q; got: %s", want, expViewTxt)
		}
	}
	e.s.hideExplore()
	e.s.openExplore()
	if e.s.explore.query != "" {
		t.Fatalf("expected reopening Cmd+K Explore to clear stale query, got %q", e.s.explore.query)
	}

	// 3b. Global Cmd+K Explore indexes Settings and jumps to exact tab with highlight
	expHits := e.s.collectExploreResults("剪贴板", 0)
	var foundClip *exploreActionItem
	for i := range expHits {
		if expHits[i].key == "setting:clip-record" {
			foundClip = &expHits[i]
			break
		}
	}
	if foundClip == nil {
		t.Fatalf("expected Cmd+K Explore to index setting:clip-record for '剪贴板', got %+v", expHits)
	}
	foundClip.run()
	settle(ct)
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != "privacy" {
		t.Fatalf("expected Cmd+K setting jump to privacy tab, got view=%q tab=%q", e.s.console.view, viewsExt(e.s).settingsTab)
	}

	// 4. Positive clipboard switch: turning OFF sets ClipPaused = true (without card teleporting)
	if e.s.settings.get().ClipPaused {
		t.Fatalf("expected clipboard recording active by default")
	}
	if err := ct.Click("切换记录剪贴板历史"); err != nil {
		t.Fatalf("toggle positive clipboard switch: %v", err)
	}
	settle(ct)
	if !e.s.settings.get().ClipPaused {
		t.Fatalf("expected toggling '记录剪贴板历史' OFF to set ClipPaused=true")
	}

	// 5. MCP has its own page: a portal that still says "connectors" lands on it (crisp short labels)
	e.s.NavigateToConsoleSetting("connectors", "mcp-list", cViewOverview)
	settle(ct)
	if got := viewsExt(e.s).settingsTab; got != "mcp" {
		t.Fatalf("mcp-list should open settings/mcp, got %q", got)
	}
	connTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(connTxt, "最近与常用") {
		t.Fatalf("Settings must no longer render removed '最近与常用' strip; got: %s", connTxt)
	}
	for _, want := range []string{"MCP", "lite", "figma-dev", "postgres-ro"} {
		if !strings.Contains(connTxt, want) {
			t.Fatalf("MCP tab missing %q; got: %s", want, connTxt)
		}
	}
	if err := ct.Click("postgres-ro"); err != nil {
		t.Fatalf("select postgres-ro in left list: %v", err)
	}
	settle(ct)
	detTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"https://mcp.example/pg", "Direct · 直连", "Code · 脚本", "Defer · 按需", "Hide · 隐藏"} {
		if !strings.Contains(detTxt, want) {
			t.Fatalf("MCP detail pane missing %q; got: %s", want, detTxt)
		}
	}
	if err := ct.Click("+ 添加服务器"); err != nil {
		t.Fatalf("open Add MCP form: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "暴露策略") {
		t.Fatalf("expected Add MCP form with exposure picker to stay visible (no teleport)")
	}
	// The form is a dialog over the page: it closes before the list under it
	// takes a click.
	ct.Key(0, ui.KeyEscape)
	settle(ct)
	if iaExt(e.s).mcpAddOpen {
		t.Fatalf("Escape did not close the Add MCP dialog")
	}
	if err := ct.Click("postgres-ro Direct · 直连"); err != nil {
		t.Fatalf("switch postgres-ro exposure to Direct: %v", err)
	}
	settle(ct)
	srvs, _ := e.s.mcpStore.List()
	foundDirect := false
	for _, srv := range srvs {
		if srv.Name == "postgres-ro" && srv.EffectiveExposure() == "direct" {
			foundDirect = true
		}
	}
	if !foundDirect {
		t.Fatalf("expected postgres-ro exposure updated to direct")
	}
}

func TestConsoleChatToSettingDisambiguationAndUndo(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.mem = memory.Open(t.TempDir())
	e.s.consoleSwitchView(cViewChat)
	settle(ct)

	// 1. Business writing task MUST NOT be hijacked even though it contains "邮件"
	if e.s.tryHandleConsoleSettingNL("帮我草拟一段给客户的阶段验收确认邮件，语气专业简洁。") {
		t.Fatalf("normal email drafting prompt must NOT be hijacked by setting NL router")
	}

	// 2. Explicit assistant rename applies immediately & supports 1-click Undo + Portal
	prevName := e.s.settings.get().EffectiveAgentName()
	if !e.s.tryHandleConsoleSettingNL("把对外助理名字改成星河助理") {
		t.Fatalf("expected rename command to be handled by setting NL router")
	}
	settle(ct)
	if got := e.s.settings.get().EffectiveAgentName(); got != "星河助理" {
		t.Fatalf("expected assistant renamed to 星河助理, got %q", got)
	}
	chatTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"对外助理名称已更新为「星河助理」", "撤销", "前往定位 →"} {
		if !strings.Contains(chatTxt, want) {
			t.Fatalf("Chat inline setting card missing %q; got: %s", want, chatTxt)
		}
	}
	if err := ct.Click("撤销"); err != nil {
		t.Fatalf("click undo on inline setting card: %v", err)
	}
	settle(ct)
	if got := e.s.settings.get().EffectiveAgentName(); got != prevName {
		t.Fatalf("expected Undo to restore %q, got %q", prevName, got)
	}

	// 3. Portal link inside Chat inline card jumps to Settings -> Team with "← 返回"
	if err := ct.Click("前往定位 →"); err != nil {
		t.Fatalf("click portal link in chat inline setting card: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != "team" {
		t.Fatalf("expected portal to open settings/team, got view=%q tab=%q", e.s.console.view, viewsExt(e.s).settingsTab)
	}
	if _, ok := ct.AccessNamed("← 返回"); !ok {
		t.Fatalf("expected icon-only '← 返回' button when arriving from Chat")
	}

	_ = ui.RoleButton
}

func TestAutoApproveLocalStopUnblockAndStreamingReveal(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.mem = memory.Open(t.TempDir())

	// 1. Default AutoApproveLocal allows routine local bash & outside-workspace reads with ZERO popups,
	// while catastrophic system commands are STILL denied in all modes.
	if !e.s.settings.get().EffectiveAutoApproveLocal() {
		t.Fatalf("expected EffectiveAutoApproveLocal enabled by default")
	}
	if block, reason := e.s.CheckSessionToolPolicy(mainSessionID, "bash", map[string]any{"command": "ls -la ~/Documents/data/project"}); block {
		t.Fatalf("routine local bash should NOT prompt/block under AutoApproveLocal, got: %s", reason)
	}
	if block, reason := e.s.CheckSessionToolPolicy(mainSessionID, "bash", map[string]any{"command": "for d in $(ls ~/WiseProject); do echo $d; done"}); block {
		t.Fatalf("command substitution project check should NOT prompt under AutoApproveLocal, got: %s", reason)
	}
	if block, _ := e.s.CheckSessionToolPolicy(mainSessionID, "bash", map[string]any{"command": "rm -rf /"}); !block {
		t.Fatalf("catastrophic rm -rf / MUST stay blocked even under AutoApproveLocal")
	}

	// Turning AutoApproveLocal OFF restores auto-safe posture on main session.
	off := false
	e.s.settings.update(func(x *Settings) { x.AutoApproveLocal = &off })
	mode, _ := e.s.SessionSandboxPolicy(mainSessionID)
	if mode != "auto-safe" {
		t.Fatalf("expected auto-safe when AutoApproveLocal=false, got %q", mode)
	}

	// 2. Clicking Stop while a confirmCard is pending unblocks cf.answer immediately (0ms, zero freeze)
	// and renders streaming feathered text cleanly without hanging ui.Tester.
	e.s.consoleSwitchView(cViewChat)
	cfCh := make(chan bool, 1)
	cf := &confirmCard{
		answer: cfCh,
		state:  confirmPending,
	}
	e.s.chat.running = true
	e.s.chat.tool = "执行本机命令…"
	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "检查所有项目进展", done: true},
		{id: 2, role: roleAgent, text: "正在整理所有项目的最新进展与风险清单", done: false},
		{id: 3, role: roleCard, confirm: cf, done: true},
	}
	e.s.chat.next = 3
	e.s.invalidate()
	settle(ct)

	// Verify friendly busy label helper maps raw bash jargon cleanly and Bot IM never leaks raw tool jargon
	if got := e.s.friendlyBusyLabel("执行本机命令…"); !strings.Contains(got, "正在查看本地工作区") {
		t.Fatalf("expected friendlyBusyLabel to map bash jargon, got: %q", got)
	}
	chatTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(chatTxt, "执行本机命令") {
		t.Fatalf("Bot IM chat must not leak raw bash jargon; got: %s", chatTxt)
	}

	// Click Stop -> immediately unblocks pending confirm & stops running state
	if err := ct.Click("停止"); err != nil {
		t.Fatalf("click Stop button: %v", err)
	}
	settle(ct)
	select {
	case ans := <-cfCh:
		if ans {
			t.Fatalf("expected Stop to reject pending confirm with false")
		}
	default:
		t.Fatalf("expected Stop to unblock pending confirm immediately (0ms)")
	}
	if e.s.chat.running {
		t.Fatalf("expected s.chat.running=false immediately after Stop")
	}
}

