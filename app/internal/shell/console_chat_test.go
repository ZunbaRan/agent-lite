package shell

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/a2a"
	"agentlite/internal/apps"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

func seedConsoleChatEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.s.mem = memory.Open(t.TempDir())
	if _, err := e.s.mem.CreateProjectSpace("proj-alpha", "Alpha 核心重构", "product-dev", "团队协作核心底座"); err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	if _, err := e.s.mem.AddProjectSource("proj-alpha", "spec.md", []byte("# Alpha Spec\n关键接口与计费规范")); err != nil {
		t.Fatalf("AddProjectSource: %v", err)
	}
	if err := e.s.mem.RecordContextReceipt(memory.ContextReceipt{
		SessionID:         mainSessionID,
		SessionKind:       "main",
		PromptPreview:     "核对 Alpha 接口规范与计费字段",
		ActiveRules:       []string{"安全边界规则"},
		MountedProjects:   []string{"proj-alpha"},
		AutoRecallSources: []string{"projects/proj-alpha/sources/spec.md"},
	}); err != nil {
		t.Fatalf("RecordContextReceipt: %v", err)
	}
	if _, err := e.data.Calendar.Add(apps.NewCalendarEvent{
		Title:    "架构评审周会",
		StartAt:  e.data.Now().Add(2 * time.Hour),
		EndAt:    e.data.Now().Add(3 * time.Hour),
		Category: "meeting",
	}); err != nil {
		t.Fatalf("Calendar.Add: %v", err)
	}
	if _, err := e.data.Calendar.Add(apps.NewCalendarEvent{
		Title:    "版本发布窗口",
		StartAt:  e.data.Now().Add(48 * time.Hour),
		EndAt:    e.data.Now().Add(49 * time.Hour),
		Category: "milestone",
	}); err != nil {
		t.Fatalf("Calendar.Add: %v", err)
	}
	if _, err := e.data.Inbox.Add(apps.NewInboxItem{
		ExternalID: "a2a-req-1",
		Kind:       apps.InboxA2A,
		Title:      "请求查看 Alpha 接口规范文档",
		Body:       "产品团队同事希望核对 Q2 计费字段定义",
		FromName:   "同事小李的 Agent",
		Source:     "LAN A2A · 同事小李",
		ThreadID:   "th-a2a-1",
	}); err != nil {
		t.Fatalf("Inbox.Add: %v", err)
	}
	_, _ = e.data.Artifacts.SaveFile(e.s.mem.Root(), "proj-alpha", "review-report.md", []byte("# Review Report\nOK"))
	e.data.Artifacts.RecordCard(card.Card{
		Title: "计费迁移检查单",
		Blocks: []card.Block{
			{Type: "kpi_grid", KPIs: []card.KPI{{Label: "通过率", Value: "100%"}}},
		},
	}, mainSessionID, "proj-alpha")
	e.s.a2aNode = a2a.NewNode("ag-local", "我的 Agent", "0.9")
	return e
}

func TestConsoleTopbarFeedXrayHubAndDrawerToggle(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")

	// Main chat hides redundant "主聊天" header title in topbar.
	if got := e.s.consoleHeaderTitle(); got != "" {
		t.Fatalf("expected empty topbar title on main chat, got %q", got)
	}

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	// Right drawer toggle lives in IM Chat header (aligned with Workbench); standalone 侧边子会话 & hint copy are removed.
	if err := ct.Click("侧边子会话"); err == nil {
		t.Fatalf("standalone 侧边子会话 topbar button should be removed")
	}
	if strings.Contains(strings.Join(ct.Texts(), " | "), "支持直接交代任务") {
		t.Fatalf("redundant chat header hint copy should be removed")
	}
	if err := ct.Click("打开 / 收起右侧面板"); err != nil {
		t.Fatalf("expected right drawer toggle in IM Chat header: %v", err)
	}
	settle(ct)
	if !e.s.console.rightDrawerOpen {
		t.Fatalf("expected rightDrawerOpen=true after toggle click")
	}

	// Open Hub popover -> shows Calendar upcoming count badge (2).
	if err := ct.Click("更多模块"); err != nil {
		t.Fatalf("click hub menu: %v", err)
	}
	settle(ct)
	hubTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"点子", "任务", "日程", "成果库", "2"} {
		if !strings.Contains(hubTxt, want) {
			t.Fatalf("hub popover missing %q in %s", want, hubTxt)
		}
	}
	if _, ok := ct.Find("扩展"); ok { // retired: its pages live in Settings
		t.Fatalf("hub popover still lists 扩展: %s", hubTxt)
	}

	// Open standalone 「动态」 (Feed) view -> backed by scheduled monitoring tasks, strictly decoupled from 待办 (Inbox).
	_, _ = e.data.Feeds.AddSource(apps.NewFeedSource{
		Name:           "Alpha 行业监控",
		Target:         "example.com · Alpha",
		SchedulePreset: "workday_morning",
	})
	_, _ = e.data.Feeds.AddPost(apps.NewFeedPost{
		SourceName: "Alpha 行业监控",
		Title:      "Alpha 监管规范最新公告",
		Overview:   "已由周期定时任务抓取并整理核心摘要。",
		URL:        "https://example.com/alpha-update",
	})
	if err := ct.Click("动态"); err != nil {
		t.Fatalf("click Feed button: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewFeed {
		t.Fatalf("expected standalone cViewFeed view, got %q", e.s.console.view)
	}
	feedTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"依托周期定时任务持续巡检", "Alpha 监管规范最新公告", "+ 添加监控源"} {
		if !strings.Contains(feedTxt, want) {
			t.Fatalf("standalone feed view missing %q in %s", want, feedTxt)
		}
	}
	if strings.Contains(feedTxt, "添加待办") || strings.Contains(feedTxt, "请求查看 Alpha 接口规范文档") || strings.Contains(feedTxt, "项目与团队空间进展") || strings.Contains(feedTxt, "Alpha 核心重构") {
		t.Fatalf("standalone feed view must ONLY render graphic/article feed stream without Todos/Inbox/Projects: %s", feedTxt)
	}
	// Open project detail from Projects view.
	if err := ct.Click("项目"); err != nil {
		t.Fatalf("click Projects button: %v", err)
	}
	settle(ct)
	if err := ct.Click("Alpha 核心重构"); err != nil {
		t.Fatalf("click project in Projects view: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewProjectDetail || e.s.console.activeProjectID != "proj-alpha" {
		t.Fatalf("expected jump to project detail, view=%q proj=%q", e.s.console.view, e.s.console.activeProjectID)
	}
	if got := e.s.consoleHeaderTitle(); got != "Alpha 核心重构" {
		t.Fatalf("expected project title in topbar header, got %q", got)
	}
	// Right drawer toggle must be hidden outside IM Chat.
	if err := ct.Click("展开 / 收起右侧边栏（引用 · 成果 · 待办 · 动态）"); err == nil {
		t.Fatalf("right drawer toggle should be hidden in project detail view")
	}

	// Switch back to chat: X-Ray toggle must NOT clutter the main topbar.
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	if err := ct.Click("扩展边界透视"); err == nil {
		t.Fatalf("X-Ray toggle should be removed from Console main topbar")
	}
	// X-Ray toggle is hidden by default for regular users and appears only when DeveloperMode is enabled.
	ct.Resize(consoleDefaultW, 1400)
	defer ct.Resize(consoleDefaultW, consoleDefaultH)
	e.s.settings.update(func(x *Settings) { x.DeveloperMode = true })
	e.s.NavigateToConsoleSetting("domains", "domain-modules", cViewChat)
	settle(ct)
	if err := ct.Click("扩展边界透视"); err != nil {
		t.Fatalf("click X-Ray toggle in Developer Settings: %v", err)
	}
	settle(ct)
	if !e.s.isConsoleXray() {
		t.Fatalf("expected isConsoleXray()=true")
	}
	xrayTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"架构透视",
		"project.businessPanel",
		"files.businessFolders",
		"workbench.artifactViewer",
		"chat.actionCard",
		"domain.registry",
	} {
		if !strings.Contains(xrayTxt, want) {
			t.Fatalf("X-Ray banner missing %q in %s", want, xrayTxt)
		}
	}
	e.s.consoleSwitchView(cViewChat)
	settle(ct)

	// Right drawer toggle must also be hidden in Workbench mode.
	_ = e.s.StartWorkbenchSession("架构深审")
	settle(ct)
	if got := e.s.consoleHeaderTitle(); got != "架构深审" {
		t.Fatalf("expected workbench title in topbar, got %q", got)
	}
	if err := ct.Click("展开 / 收起右侧边栏（引用 · 成果 · 待办 · 动态）"); err == nil {
		t.Fatalf("right drawer toggle should be hidden in Workbench view")
	}
}

func TestConsoleSubrailSearchUnreadModalAndDeleteSideChat(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")

	// Add a side chat with Unread + mounted project, and an unread workbench session.
	e.s.startSideChat("需求对齐旁聊", "proj-alpha")
	sideID := e.s.sess.activeID
	for i := range e.s.sess.records {
		if e.s.sess.records[i].ID == sideID {
			e.s.sess.records[i].Unread = true
		}
	}
	wb := e.s.StartWorkbenchSession("性能压测工作台")
	for i := range e.s.sess.records {
		if e.s.sess.records[i].ID == wb.ID {
			e.s.sess.records[i].Unread = true
		}
	}
	e.s.switchSession(mainSessionID)
	e.s.consoleSwitchView(cViewChat)

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	// Unread badges & sessions should be visible in unified flat subrail (no pinned 工作台 header).
	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"主聊天", "性能压测工作台", "需求对齐旁聊"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("subrail missing %q in %s", want, txt)
		}
	}

	// Verify chronological ordering: making the side chat newer places it ABOVE the workbench session.
	for i := range e.s.sess.records {
		if e.s.sess.records[i].ID == sideID {
			e.s.sess.records[i].UpdatedAt = time.Now().Add(2 * time.Minute)
		}
	}
	e.s.invalidate()
	settle(ct)
	orderedTxt := strings.Join(ct.Texts(), " | ")
	if strings.Index(orderedTxt, "需求对齐旁聊") > strings.Index(orderedTxt, "性能压测工作台") {
		t.Fatalf("expected newer side chat above older workbench in unified flat sidebar, got: %s", orderedTxt)
	}

	// Empty search result message + clear button.
	e.s.setStr("console:search", &e.s.console.searchInput, "不存在的会话XYZ")
	e.s.invalidate()
	settle(ct)
	emptyTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(emptyTxt, "未找到匹配") {
		t.Fatalf("expected empty search state, got %s", emptyTxt)
	}
	if err := ct.Click("清除搜索"); err != nil {
		t.Fatalf("click search clear button: %v", err)
	}
	settle(ct)
	if e.s.console.searchInput != "" {
		t.Fatalf("expected searchInput cleared, got %q", e.s.console.searchInput)
	}

	// The "+" of the 工作台 header opens the New Workbench modal instead of creating an untitled session immediately.
	beforeWBs := len(e.s.workbenchSessions())
	if err := ct.Click("新建工作台会话"); err != nil {
		t.Fatalf("click New Workbench: %v", err)
	}
	settle(ct)
	if !e.s.console.newWBOpen {
		t.Fatalf("expected newWBOpen=true")
	}
	if len(e.s.workbenchSessions()) != beforeWBs {
		t.Fatalf("opening modal must not immediately create a workbench session")
	}
	modalTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(modalTxt, "本地工作目录（可选，留空使用当前会话目录）") {
		t.Fatalf("expected optional local workspace dir field in New Workbench modal, got %s", modalTxt)
	}
	if !strings.Contains(modalTxt, "选择目录") {
		t.Fatalf("expected folder picker button in New Workbench modal, got %s", modalTxt)
	}
	if strings.Contains(modalTxt, "任务目标") {
		t.Fatalf("expected Purpose/任务目标 field to be removed from New Workbench modal, got %s", modalTxt)
	}

	// Browse local folder via picker + fill name and create.
	pickedDir := t.TempDir()
	e.s.pickFolder = func(title, defaultPath string) (string, error) {
		return pickedDir, nil
	}
	if err := ct.Click("选择本地工作目录"); err != nil {
		t.Fatalf("click browse local dir: %v", err)
	}
	settle(ct)
	if e.s.console.newWBWorkDir != pickedDir {
		t.Fatalf("expected newWBWorkDir=%q after browse, got %q", pickedDir, e.s.console.newWBWorkDir)
	}
	e.s.setStr("console:newwb-name", &e.s.console.newWBName, "计费接口审计")
	e.s.invalidate()
	settle(ct)
	if err := ct.Click("创建并进入"); err != nil {
		t.Fatalf("click create workbench: %v", err)
	}
	settle(ct)
	if e.s.console.newWBOpen {
		t.Fatalf("expected newWBOpen=false after submit")
	}
	if len(e.s.workbenchSessions()) != beforeWBs+1 {
		t.Fatalf("expected workbench count %d, got %d", beforeWBs+1, len(e.s.workbenchSessions()))
	}
	if active := e.s.activeSession(); active == nil || active.Title != "计费接口审计" {
		t.Fatalf("expected active workbench titled 计费接口审计, got %+v", active)
	} else if got := e.s.ActiveWorkDir(active); got != pickedDir {
		t.Fatalf("expected active workbench ActiveWorkDir=%q, got %q", pickedDir, got)
	}

	// Switch back to main chat and delete the side chat via inline two-step confirmation.
	e.s.switchSession(mainSessionID)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	if err := ct.Click("删除会话 需求对齐旁聊"); err != nil {
		t.Fatalf("click inline side chat delete: %v", err)
	}
	settle(ct)
	// First click only arms confirmation; side chat must still exist.
	found := false
	for _, srec := range e.s.regularSideSessions() {
		if srec.ID == sideID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected side chat %q to remain after first delete click", sideID)
	}
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm inline side chat delete: %v", err)
	}
	settle(ct)
	for _, srec := range e.s.regularSideSessions() {
		if srec.ID == sideID {
			t.Fatalf("expected side chat %q to be deleted", sideID)
		}
	}

	// Unified topbar collapse button hides subrail.
	if err := ct.Click(e.s.tr("展开 / 收起会话栏 (⌘B)", "Toggle Sidebar (⌘B)")); err != nil {
		t.Fatalf("click subrail collapse button: %v", err)
	}
	settle(ct)
	if e.s.console.subrailOpen {
		t.Fatalf("expected subrailOpen=false after collapse click")
	}
}

func TestConsoleChatActionsComposerReviewModalA2AAndRightDrawer(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")

	// Mount proj-alpha on main session so Saved/Linked Project strip renders.
	for i := range e.s.sess.records {
		if e.s.sess.records[i].ID == mainSessionID {
			e.s.sess.records[i].MountedProjects = []string{"proj-alpha"}
		}
	}

	cfCh := make(chan bool, 1)
	cf := &confirmCard{
		req: mcpserver.ConfirmRequest{
			Title:  "向外部系统推送计费更新通知",
			Verb:   "发送 Webhook 通知",
			Detail: "将向 #release-ops 频道推送 Alpha v2.0 计费字段变更摘要。",
			Items:  []string{"channel: #release-ops", "payload: billing_schema_v2"},
		},
		answer: cfCh,
		state:  confirmPending,
	}
	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "帮我检查 Alpha 的接口文档和待发送通知", done: true, turn: 1},
		{id: 2, role: roleAgent, text: "已核验 Alpha 接口规范，发现一处计费字段需要同步通知团队。", done: true, turn: 1},
		{id: 3, role: roleCard, confirm: cf, done: true, turn: 1},
	}
	e.s.chat.next = 3
	e.s.invalidate()

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	// Linked project strip, time divider, action bar, confirm card, and stowed A2A header pill render
	// (old A2A cards no longer clog the bottom of the chat stream).
	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"✓ 已关联项目",
		"Alpha 核心重构",
		"今天",
		"引用回复",
		"复制",
		"引用依据",
		"审阅并确认",
		"暂不",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("IM Chat view missing %q in %s", want, joined)
		}
	}
	if strings.Contains(joined, "跨人协作 · A2A") || strings.Contains(joined, "项协作待审批") {
		t.Fatalf("pending A2A items belong in Right Drawer 待办 tab, not chat stream or chat header")
	}

	// 1. Copy action copies message text & renders toast overlay.
	if err := ct.Click("复制"); err != nil {
		t.Fatalf("click copy action: %v", err)
	}
	settle(ct)
	if !strings.Contains(e.s.testClipboard, "已核验 Alpha 接口规范") {
		t.Fatalf("expected copied message in clipboard, got %q", e.s.testClipboard)
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "已复制到剪贴板") {
		t.Fatalf("expected copy toast overlay to render")
	}

	// 2. Reply quote action renders compact bold-blue inline "❝ <fixed-length>..." token inside composer,
	// clicking/removing clears the entire quote atomically, and sending prepends full quote context.
	if err := ct.Click("引用回复"); err != nil {
		t.Fatalf("click reply action: %v", err)
	}
	settle(ct)
	if e.s.console.replyQuoteText == "" {
		t.Fatalf("expected replyQuoteText to be set")
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "❝ ") {
		t.Fatalf("expected inline '❝ ...' quote token inside composer; got: %s", strings.Join(ct.Texts(), " | "))
	}
	if got := formatInlineQuoteSnippet("TML 组件：图表、对比、时间线、模拟器，以及带 JS 的小组件。"); !strings.HasPrefix(got, "❝ ") || !strings.HasSuffix(got, "...") {
		t.Fatalf("expected fixed-length truncated inline quote with '...', got %q", got)
	}
	e.s.consoleSendIM("请把差异整理成表格")
	settle(ct)
	if e.s.console.replyQuoteText != "" {
		t.Fatalf("expected replyQuoteText cleared after send")
	}
	var sentUser *message
	for _, m := range e.s.chat.msgs {
		if m.role == roleUser && strings.Contains(m.text, "请把差异整理成表格") {
			sentUser = m
		}
	}
	if sentUser == nil || !strings.HasPrefix(sentUser.text, "> 回复") {
		t.Fatalf("expected sent user message with quote header, got %+v", sentUser)
	}
	qHdr, body := splitConsoleUserQuote(sentUser.text)
	if qHdr == "" || body != "请把差异整理成表格" {
		t.Fatalf("splitConsoleUserQuote failed: q=%q body=%q", qHdr, body)
	}
	// Reset running state from fake backend so composer stays interactive.
	e.s.chat.running = false
	e.s.invalidate()
	settle(ct)

	// 3. Composer '+' attach/mention popover inserts @proj-alpha into draft.
	if err := ct.Click("引用项目或工作区文件"); err != nil {
		t.Fatalf("click attach button: %v", err)
	}
	settle(ct)
	if !e.s.console.attachMenuOpen {
		t.Fatalf("expected attachMenuOpen=true")
	}
	if err := ct.Click("@Alpha 核心重构"); err != nil {
		t.Fatalf("click @project mention chip: %v", err)
	}
	settle(ct)
	if !strings.Contains(e.s.console.inputDraft, "@proj-alpha") {
		t.Fatalf("expected @proj-alpha in inputDraft, got %q", e.s.console.inputDraft)
	}

	// 4. 2-step Review Modal on confirmCard (never leaks internal Slot name outside X-Ray mode).
	if err := ct.Click("审阅并确认"); err != nil {
		t.Fatalf("click Review & Approve: %v", err)
	}
	settle(ct)
	if e.s.console.reviewConfirmID != 3 {
		t.Fatalf("expected reviewConfirmID=3, got %d", e.s.console.reviewConfirmID)
	}
	revTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(revTxt, "Slot: chat.actionCard") {
		t.Fatalf("Review Modal must not expose internal Slot label when X-Ray is off, got %s", revTxt)
	}
	for _, want := range []string{"动作审阅与二次确认", "发送 Webhook 通知", "channel: #release-ops", "确认并执行"} {
		if !strings.Contains(revTxt, want) {
			t.Fatalf("Review Modal missing %q in %s", want, revTxt)
		}
	}
	if err := ct.Click("确认并执行"); err != nil {
		t.Fatalf("click Confirm & Execute: %v", err)
	}
	settle(ct)
	select {
	case ans := <-cfCh:
		if !ans {
			t.Fatalf("expected confirm answer=true")
		}
	default:
		t.Fatalf("expected answer delivered on confirm channel")
	}
	if cf.state != confirmYes || e.s.console.reviewConfirmID != 0 {
		t.Fatalf("expected confirmYes and closed review modal, state=%v id=%d", cf.state, e.s.console.reviewConfirmID)
	}

	// 5. Clicking "引用依据" opens Right Drawer to cites tab; verify all 4 drawer tabs (引用 / 成果 / 待办 / 动态).
	citesN := len(e.s.consoleCollectCitations())
	if citesN < 2 {
		t.Fatalf("expected at least 2 citations (receipt + source), got %d", citesN)
	}
	citesLbl := fmt.Sprintf("引用依据 (%d)", citesN)
	if err := ct.Click(citesLbl); err != nil {
		t.Fatalf("click %q: %v", citesLbl, err)
	}
	settle(ct)
	if !e.s.console.rightDrawerOpen || e.s.console.rightDrawerTab != "cites" {
		t.Fatalf("expected right drawer open on cites tab, open=%v tab=%q", e.s.console.rightDrawerOpen, e.s.console.rightDrawerTab)
	}
	citesTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"1", "核对 Alpha 接口规范与计费字段", "2", "spec.md"} {
		if !strings.Contains(citesTxt, want) {
			t.Fatalf("Right Drawer cites tab missing %q in %s", want, citesTxt)
		}
	}

	// Switch Right Drawer to 成果 (files) tab.
	if err := ct.Click("成果"); err != nil {
		t.Fatalf("click 成果 tab: %v", err)
	}
	settle(ct)
	filesTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"review-report.md", "计费迁移检查单", "前往成果库"} {
		if !strings.Contains(filesTxt, want) {
			t.Fatalf("Right Drawer files tab missing %q in %s", want, filesTxt)
		}
	}

	// Switch Right Drawer to 待办 (todos) tab: strictly scoped to active session!
	// Global A2A item without SessionID must NOT leak here; session-scoped todo MUST appear.
	if err := ct.Click("待办"); err != nil {
		t.Fatalf("click 待办 tab: %v", err)
	}
	settle(ct)
	todosTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(todosTxt, "请求查看 Alpha 接口规范文档") {
		t.Fatalf("Right Drawer todos tab must not leak unrelated global inbox items: %s", todosTxt)
	}
	if !strings.Contains(todosTxt, "当前会话暂无待办") {
		t.Fatalf("Right Drawer todos tab should show session-scoped empty state: %s", todosTxt)
	}
	if _, _, err := e.data.Todos.Add(apps.NewTodo{Title: "本会话创建的跟进任务", SessionID: mainSessionID}); err != nil {
		t.Fatalf("add session todo: %v", err)
	}
	e.s.invalidate()
	settle(ct)
	todosTxt = strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"当前会话待办", "本会话创建的跟进任务"} {
		if !strings.Contains(todosTxt, want) {
			t.Fatalf("Right Drawer todos tab missing %q in %s", want, todosTxt)
		}
	}

	// Switch Right Drawer to 动态 (team) tab.
	e.s.console.rightDrawerTab = "team"
	e.s.invalidate()
	settle(ct)
	teamTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"LAN A2A 未启动", "收件箱动态", "请求查看 Alpha 接口规范文档"} {
		if !strings.Contains(teamTxt, want) {
			t.Fatalf("Right Drawer team tab missing %q in %s", want, teamTxt)
		}
	}

	// Verify 前往全部待办 inside Right Drawer 待办 tab navigates to Inbox.
	e.s.console.rightDrawerTab = "todos"
	e.s.invalidate()
	settle(ct)
	if err := ct.Click("前往全部待办"); err != nil {
		t.Fatalf("click 前往全部待办 in Right Drawer: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewInbox {
		t.Fatalf("expected 前往待办 to open Inbox, got %q", e.s.console.view)
	}
	e.s.consoleSwitchView(cViewChat)
	settle(ct)

	// Click Linked Project chip in IM Chat -> jumps to cViewProjectDetail.
	if err := ct.Click("Alpha 核心重构"); err != nil {
		t.Fatalf("click linked project chip: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewProjectDetail || e.s.console.activeProjectID != "proj-alpha" {
		t.Fatalf("expected jump to proj-alpha detail, view=%q proj=%q", e.s.console.view, e.s.console.activeProjectID)
	}
}

func TestConsoleConfirmSkipA2AReadOnlyAndXraySlotTag(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")
	e.s.console.xrayMode = true

	cfCh := make(chan bool, 1)
	cf := &confirmCard{
		req: mcpserver.ConfirmRequest{
			Title:  "清理历史缓存目录",
			Detail: "仅清理 7 天前缓存文件",
		},
		answer: cfCh,
		state:  confirmPending,
	}
	e.s.chat.msgs = []*message{
		{id: 1, role: roleCard, confirm: cf, done: true},
	}
	e.s.chat.next = 1
	e.s.invalidate()

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "Slot: chat.actionCard") {
		t.Fatalf("expected X-Ray slot tag on chat.actionCard, got %s", joined)
	}

	// Click "暂不" -> answers false.
	if err := ct.Click("暂不"); err != nil {
		t.Fatalf("click skip confirm: %v", err)
	}
	settle(ct)
	select {
	case ans := <-cfCh:
		if ans {
			t.Fatalf("expected confirm answer=false on 暂不")
		}
	default:
		t.Fatalf("expected answer delivered on channel")
	}
	if cf.state != confirmNo {
		t.Fatalf("expected confirmNo, got %v", cf.state)
	}

	// Verify 前往全部待办 inside Right Drawer 待办 tab navigates to Inbox.
	e.s.console.rightDrawerOpen = true
	e.s.console.rightDrawerTab = "todos"
	e.s.invalidate()
	settle(ct)
	if err := ct.Click("前往全部待办"); err != nil {
		t.Fatalf("click 前往全部待办 in Right Drawer: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewInbox {
		t.Fatalf("expected 前往全部待办 to navigate to Inbox, got %q", e.s.console.view)
	}
}

func TestConsoleCitationsSessionScopedAndTypedLabels(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.mem = memory.Open(t.TempDir())
	e.s.sess.activeID = mainSessionID

	// 1. Rules-only receipt in main session must NOT show up as a citation.
	_ = e.s.mem.RecordContextReceipt(memory.ContextReceipt{
		SessionID:     mainSessionID,
		SessionKind:   "main",
		PromptPreview: "你在什么目录下啊",
		ActiveRules:   []string{"L1 安全规则", "USER.md"},
	})
	// 2. Receipt in another session must NOT leak into main session.
	_ = e.s.mem.RecordContextReceipt(memory.ContextReceipt{
		SessionID:         "wb-other-session",
		SessionKind:       "workbench",
		PromptPreview:     "工作台专属问题",
		AutoRecallSources: []string{"personal:[[workbench-notes]] — 仅属于工作台"},
	})
	if got := e.s.consoleCollectCitations(); len(got) != 0 {
		t.Fatalf("expected 0 citations for rules-only + other-session receipts, got %+v", got)
	}

	// 3. Real references in main session get distinct kinds (Wiki / 历史记忆 / 项目文件), never 记忆回执.
	_ = e.s.mem.RecordContextReceipt(memory.ContextReceipt{
		SessionID:         mainSessionID,
		SessionKind:       "main",
		PromptPreview:     "查看个人设计偏好",
		AutoRecallSources: []string{"personal:[[design-pref]] — Material Design 3 Expressive"},
	})
	_ = e.s.mem.RecordContextReceipt(memory.ContextReceipt{
		SessionID:         mainSessionID,
		SessionKind:       "main",
		PromptPreview:     "回顾昨天聊的缓存方案",
		AutoRecallSources: []string{"(main/user 12-14 10:00) KV-Cache 命中的关键"},
	})
	_ = e.s.mem.RecordContextReceipt(memory.ContextReceipt{
		SessionID:         mainSessionID,
		SessionKind:       "main",
		PromptPreview:     "核对接口文档",
		AutoRecallSources: []string{"projects/proj-alpha/sources/spec.md"},
		ActiveRules:       []string{"安全边界规则"},
	})

	cites := e.s.consoleCollectCitations()
	if len(cites) != 3 {
		t.Fatalf("expected 3 typed citations in main session, got %d: %+v", len(cites), cites)
	}
	wantKinds := map[string]string{
		"核对接口文档":     "project_file",
		"回顾昨天聊的缓存方案": "memory",
		"查看个人设计偏好":   "wiki",
	}
	for _, c := range cites {
		if want, ok := wantKinds[c.Title]; !ok || c.Kind != want {
			t.Fatalf("unexpected citation %+v (want kind %q)", c, want)
		}
	}

	// Render right drawer cites tab and verify concrete Chinese labels & absence of "记忆回执".
	e.s.console.view = cViewChat
	e.s.console.rightDrawerOpen = true
	e.s.console.rightDrawerTab = "cites"
	e.s.invalidate()
	settle(ct)
	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"项目文件", "历史记忆", "Wiki", "安全边界规则"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected %q in right drawer cites, got %s", want, txt)
		}
	}
	if strings.Contains(txt, "记忆回执") {
		t.Fatalf("should no longer render confusing label 记忆回执, got %s", txt)
	}
}
