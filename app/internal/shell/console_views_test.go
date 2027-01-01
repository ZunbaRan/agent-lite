package shell

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/card"
	"agentlite/internal/memory"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

func newConsoleViewsTestEnv(t *testing.T) (*env, *ui.Tester) {
	t.Helper()
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	e.s.mem = memory.Open(t.TempDir())
	agentDir := t.TempDir()
	e.s.skStore = sysmgr.NewSkillStore(agentDir)
	e.s.connStore = sysmgr.NewConnectorStore(agentDir, nil, e.s.skStore)
	e.s.ShowConsole("test")
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	return e, ct
}

func TestConsoleProjectsScopeFilterAndCreate(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	_, err := e.s.mem.CreateProjectSpace("proj-dev", "Nova 研发主线", "product-dev", "原生 Go 桌面控制台")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	_, err = e.s.mem.CreateProjectSpace("proj-iso", "合规保密专项", "general", "严格隔离上下文")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}

	e.s.consoleSwitchView(cViewProjects)
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"全部 (2)", "我的项目 (1)", "仅本机隔离 (1)", "Nova 研发主线", "合规保密专项", "研", "密"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Projects view missing %q; got: %s", want, joined)
		}
	}

	// There is no team tab without a server and without team projects
	if strings.Contains(joined, "团队项目 (") {
		t.Fatalf("offline Projects view shows a team tab: %s", joined)
	}

	// Filter to 仅本机隔离 (1)
	if err := ct.Click("仅本机隔离 (1)"); err != nil {
		t.Fatalf("click isolated filter: %v", err)
	}
	settle(ct)
	joined = strings.Join(ct.Texts(), " | ")
	if strings.Contains(joined, "Nova 研发主线") || !strings.Contains(joined, "合规保密专项") {
		t.Fatalf("isolated filter failed: %s", joined)
	}

	// Switch back to 全部 and open New Project form
	if err := ct.Click("全部 (2)"); err != nil {
		t.Fatalf("click all filter: %v", err)
	}
	settle(ct)
	if err := ct.Click("新建项目"); err != nil {
		t.Fatalf("click new project: %v", err)
	}
	settle(ct)
	formTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(formTxt, "无需选择本地路径") {
		t.Fatalf("expected no-local-path-picker note in new project form; got: %s", formTxt)
	}
	if !strings.Contains(formTxt, "连接服务器后可创建云端团队项目") {
		t.Fatalf("offline form does not explain cloud projects; got: %s", formTxt)
	}
	for _, fakeTpl := range []string{"项目模板：", "客户交付", "增长与内容"} {
		if strings.Contains(formTxt, fakeTpl) {
			t.Fatalf("new project form must not expose fake built-in template %q; got: %s", fakeTpl, formTxt)
		}
	}
	if got := viewsExt(e.s).newProjScope; got != "my" {
		t.Fatalf("default scope of a new project = %q", got)
	}

	// Create a 我的项目 (the default) general project -> opens in clean single-frame workspace (任务 | 文件)
	e.s.setStr("console:newproj:name", &e.s.console.newProjName, "华东银行交付项目")
	e.s.setStr("console:newproj:desc", &e.s.console.newProjDesc, "私有化部署与验收")
	if err := ct.Click("创建"); err != nil {
		t.Fatalf("click create project: %v", err)
	}
	settle(ct)

	if e.s.console.view != cViewProjectDetail {
		t.Fatalf("expected redirect to project detail, got %q", e.s.console.view)
	}
	if made, err := e.s.mem.GetProject(e.s.console.activeProjectID); err != nil || made.Scope != "personal" {
		t.Fatalf("stored scope: %+v, %v", made, err)
	}
	detTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"华东银行交付项目", "💻 个人", "项目助手", "任务", "文件"} {
		if !strings.Contains(detTxt, want) {
			t.Fatalf("created project detail missing %q; got: %s", want, detTxt)
		}
	}
	if strings.Contains(detTxt, "业务槽切换") || strings.Contains(detTxt, "project.businessPanel") || strings.Contains(detTxt, "指挥舱") {
		t.Fatalf("normal Project Detail must not expose slot switcher, internal slot IDs, or retired top tabs; got: %s", detTxt)
	}
}

func TestConsoleProjectDetailTabsDomainSwitchAndBusinessSlots(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	p, err := e.s.mem.CreateProjectSpace("proj-alpha", "Alpha 平台", "product-dev", "核心研发项目")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	_ = e.s.mem.AppendProjectNote(p.ID, "林", "console", "已完成接口契约 V1 评审")
	_ = e.s.MountProject(mainSessionID, p.ID)

	added, _, err := e.data.Todos.Add(apps.NewTodo{Title: "实现看板流转状态"})
	if err != nil {
		t.Fatalf("Todos.Add: %v", err)
	}
	zero := 0
	_, _ = e.data.Todos.SetScheduleMeta(added[0].ID, nil, nil, p.ID, "", &zero)

	e.s.console.activeProjectID = p.ID
	e.s.console.projectDetailTab = "business"
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)

	// 1. product-dev Kanban + persisted PR review table (clean empty default, add real PR)
	e.s.bizAddPR(p.ID, "核心接口评审", "feat/core-api", "我")
	settle(ct)
	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"待开发", "开发中 · 联调", "已验收", "实现看板流转状态", "PR 与 Agent 自动预审台账", "工作台深审"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("product-dev slot missing %q; got: %s", want, txt)
		}
	}
	// Advance todo: 待开发 -> 开发中 · 联调 -> 已验收
	if err := ct.Click("进入联调 →"); err != nil {
		t.Fatalf("advance kanban stage 1: %v", err)
	}
	settle(ct)
	td, _ := e.data.Todos.Get(added[0].ID)
	if td.Progress != 50 || td.Done {
		t.Fatalf("expected progress 50 after stage 1 advance, got progress=%d done=%v", td.Progress, td.Done)
	}
	if err := ct.Click("验收通过 ✓"); err != nil {
		t.Fatalf("advance kanban stage 2: %v", err)
	}
	settle(ct)
	td, _ = e.data.Todos.Get(added[0].ID)
	if !td.Done {
		t.Fatalf("expected todo Done=true after acceptance")
	}

	// 2. Project type is fixed at creation (no in-place 业务槽切换). Verify each project type renders cleanly on its own project.
	if strings.Contains(strings.Join(ct.Texts(), " | "), "业务槽切换") {
		t.Fatalf("Project Detail must not show post-creation 业务槽切换")
	}
	pCD, _ := e.s.mem.CreateProjectSpace("proj-cd", "客户交付示例", "client-delivery", "")
	ms1 := e.s.bizAddMilestone(pCD.ID, "1. 需求调研", "我", "05-10")
	e.s.bizCycleMilestoneStatus(pCD.ID, ms1.ID) // todo -> in_progress
	e.s.bizAddDeliverable(pCD.ID, "验收范围说明书", "SOW")
	e.s.console.activeProjectID = pCD.ID
	e.s.invalidate()
	settle(ct)
	cdTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"1. 需求调研", "交付物与客户签收台账", "起草催签"} {
		if !strings.Contains(cdTxt, want) {
			t.Fatalf("client-delivery panel missing %q; got: %s", want, cdTxt)
		}
	}
	if err := ct.Click("进行中"); err != nil {
		t.Fatalf("cycle milestone status: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "1 / 1") {
		t.Fatalf("expected 1 / 1 after cycling milestone; got: %s", strings.Join(ct.Texts(), " | "))
	}

	pGC, _ := e.s.mem.CreateProjectSpace("proj-gc", "增长项目示例", "growth-campaign", "")
	e.s.console.activeProjectID = pGC.ID
	e.s.invalidate()
	settle(ct)
	gcTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"曝光触达", "多渠道内容排期矩阵", "品牌素材 →"} {
		if !strings.Contains(gcTxt, want) {
			t.Fatalf("growth-campaign panel missing %q; got: %s", want, gcTxt)
		}
	}

	pGen, _ := e.s.mem.CreateProjectSpace("proj-gen", "普通通用项目", "general", "普通项目简介")
	e.s.console.activeProjectID = pGen.ID
	e.s.invalidate()
	settle(ct)
	gnTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(gnTxt, "项目待办") {
		t.Fatalf("general project missing 项目待办; got: %s", gnTxt)
	}
	if strings.Contains(gnTxt, "严格隔离 · 通用底座") || strings.Contains(gnTxt, "开发者扩展业务槽") {
		t.Fatalf("general project must not show slot jargon or strict isolation banner; got: %s", gnTxt)
	}

	// Switch back to Alpha 平台 to verify 文件 & 项目设置 → 给 AI 的要求 within the single fixed frame
	e.s.console.activeProjectID = p.ID
	e.s.invalidate()
	settle(ct)

	// 3. Files tab: add source + in-place preview inside right pane
	if err := ct.Click("文件"); err != nil {
		t.Fatalf("click files tab: %v", err)
	}
	settle(ct)
	if err := ct.Click("+ 添加资料"); err != nil {
		t.Fatalf("click add source: %v", err)
	}
	settle(ct)
	ve := viewsExt(e.s)
	e.s.setStr("console:proj:srcname", &ve.projSrcName, "contract-v1.md")
	e.s.setStr("console:proj:srcbody", &ve.projSrcBody, "# API Contract\nendpoint: /v1/console")
	if err := ct.Click("保存资料"); err != nil {
		t.Fatalf("click save source: %v", err)
	}
	settle(ct)
	filesTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(filesTxt, "contract-v1.md") || !strings.Contains(filesTxt, "endpoint: /v1/console") || !strings.Contains(filesTxt, "← 文件") {
		t.Fatalf("expected saved source and in-place right-pane preview; got: %s", filesTxt)
	}

	// 4. Project Settings -> 给 AI 的要求 (single source of truth for RULES.md / AGENTS.md)
	if err := ct.Click("更多操作"); err != nil {
		t.Fatalf("click more menu: %v", err)
	}
	settle(ct)
	if err := ct.Click("项目设置"); err != nil {
		t.Fatalf("click project settings: %v", err)
	}
	settle(ct)
	st := cpUI(e.s)
	e.s.setStr("cp:set:instr", &st.setInstrDraft, "- 所有接口变更必须附带回归测试")
	if err := ct.Click("保存要求"); err != nil {
		t.Fatalf("click save instructions: %v", err)
	}
	settle(ct)
	savedRules := e.s.mem.ReadProjectRules(p.ID)
	if !strings.Contains(savedRules, "所有接口变更必须附带回归测试") {
		t.Fatalf("expected persisted project rules, got: %q", savedRules)
	}
}

func TestConsoleFileSpaceTeamPersonalAndDomainSync(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	// Seed one team file in bm-brand and one personal file
	brandDir := filepath.Join(e.s.mem.Root(), "file_space", "bm-brand")
	persDir := filepath.Join(e.s.mem.Root(), "personal_files")
	_ = os.MkdirAll(brandDir, 0o700)
	_ = os.MkdirAll(persDir, 0o700)
	_ = os.WriteFile(filepath.Join(brandDir, "logo-guide.md"), []byte("Slate #435B8C"), 0o600)
	_ = os.WriteFile(filepath.Join(persDir, "private-notes.md"), []byte("Personal draft"), 0o600)

	e.s.consoleSwitchView(cViewFiles)
	settle(ct)

	// Team space shows all 6 guided folders + team file, and excludes personal file
	fsTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"产品架构与规范", "发布检查单与契约",
		"标准交付与验收模板", "客户方案与签字底稿",
		"品牌 Logo 与 VI", "营销素材与案例",
		"logo-guide.md", "+ 挂载外部云盘",
	} {
		if !strings.Contains(fsTxt, want) {
			t.Fatalf("Team File Space missing %q; got: %s", want, fsTxt)
		}
	}
	if strings.Contains(fsTxt, "private-notes.md") {
		t.Fatalf("Team File Space must NOT leak personal files")
	}

	// Filter into 品牌 Logo 与 VI folder, then cite in chat
	if err := ct.Click("品牌 Logo 与 VI"); err != nil {
		t.Fatalf("select bm-brand folder: %v", err)
	}
	settle(ct)
	if err := ct.Click("在对话中引用"); err != nil {
		t.Fatalf("click cite in chat: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewChat || !strings.Contains(e.s.console.inputDraft, "logo-guide.md") {
		t.Fatalf("expected Chat view with cited file in draft, got view=%q draft=%q", e.s.console.view, e.s.console.inputDraft)
	}

	// Switch to Personal space: single-column private drive showing ONLY personal files
	e.s.consoleSwitchView(cViewFiles)
	settle(ct)
	if err := ct.Click("个人空间"); err != nil {
		t.Fatalf("switch to personal space: %v", err)
	}
	settle(ct)
	pTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(pTxt, "严格私有") || !strings.Contains(pTxt, "private-notes.md") {
		t.Fatalf("Personal space missing private banner or file; got: %s", pTxt)
	}
	if strings.Contains(pTxt, "logo-guide.md") || strings.Contains(pTxt, "品牌 Logo 与 VI") {
		t.Fatalf("Personal space must NOT render team folders or team files")
	}

	// Upload a real personal file via inline form
	if err := ct.Click("+ 上传资料"); err != nil {
		t.Fatalf("open upload form: %v", err)
	}
	settle(ct)
	ve := viewsExt(e.s)
	e.s.setStr("console:fs:upname", &ve.fsUploadName, "my-secret.md")
	e.s.setStr("console:fs:upnote", &ve.fsUploadNote, "Private checklist content")
	if err := ct.Click("确认上传"); err != nil {
		t.Fatalf("submit upload: %v", err)
	}
	settle(ct)
	if _, err := os.Stat(filepath.Join(persDir, "my-secret.md")); err != nil {
		t.Fatalf("expected uploaded personal file on disk: %v", err)
	}

	// Return to Team space and click + 挂载外部云盘 -> jumps to Settings -> Connectors
	if err := ct.Click("团队空间"); err != nil {
		t.Fatalf("switch back to team: %v", err)
	}
	settle(ct)
	if err := ct.Click("+ 挂载外部云盘"); err != nil {
		t.Fatalf("click mount cloud: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewSettings || ve.settingsTab != "connectors" {
		t.Fatalf("expected Settings -> connectors, got view=%q tab=%q", e.s.console.view, ve.settingsTab)
	}

	// Disable growth-campaign domain via Developer Project Templates -> File Space hides bm-brand & bm-marketing
	e.s.NavigateToConsoleSetting("domains", "domain-modules", cViewFiles)
	settle(ct)
	if err := ct.Click("增长与内容"); err != nil {
		t.Fatalf("select growth-campaign template: %v", err)
	}
	settle(ct)
	if err := ct.Click("启用 增长与内容"); err != nil {
		t.Fatalf("toggle growth-campaign off: %v", err)
	}
	settle(ct)
	e.s.consoleSwitchView(cViewFiles)
	settle(ct)
	afterDisable := strings.Join(ct.Texts(), " | ")
	if strings.Contains(afterDisable, "品牌 Logo 与 VI") || strings.Contains(afterDisable, "logo-guide.md") {
		t.Fatalf("disabled domain folders should be hidden from File Space; got: %s", afterDisable)
	}
}

func TestConsoleInboxFiltersActionsReplyAndEnterTodo(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	p, _ := e.s.mem.CreateProjectSpace("proj-ibx", "交付项目 X", "client-delivery", "")
	itApp, _ := e.data.Inbox.Add(apps.NewInboxItem{
		ExternalID: "ext-app-1",
		Kind:       apps.InboxApproval,
		Title:      "审批对外发送报价单",
		Body:       "请确认报价金额 18.5 万无误",
		Source:     "Agent Confirm",
	})
	itA2A, _ := e.data.Inbox.Add(apps.NewInboxItem{
		ExternalID: "ext-a2a-1",
		ThreadID:   "th-1",
		Kind:       apps.InboxA2A,
		Title:      "老王请求核对接口字段",
		Body:       "billing_tier 字段是否本周上线？",
		Source:     "LAN A2A · 老王的助理",
		FromName:   "老王的助理",
	})

	e.s.consoleSwitchView(cViewInbox)
	settle(ct)

	// Filter to 跨人协作 (1)
	if err := ct.Click("跨人协作 (1)"); err != nil {
		t.Fatalf("click a2a filter: %v", err)
	}
	settle(ct)
	txt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(txt, "审批对外发送报价单") || !strings.Contains(txt, "老王请求核对接口字段") {
		t.Fatalf("a2a filter mismatch: %s", txt)
	}

	// Open details (MarkRead) & AssignProject
	if err := ct.Click("详情"); err != nil {
		t.Fatalf("click details: %v", err)
	}
	settle(ct)
	gotA2A, _ := e.data.Inbox.Get(itA2A.ID)
	if gotA2A.Unread {
		t.Fatalf("expected MarkRead when expanding inbox details")
	}
	if err := ct.Click("交付项目 X"); err != nil {
		t.Fatalf("assign project: %v", err)
	}
	settle(ct)
	gotA2A, _ = e.data.Inbox.Get(itA2A.ID)
	if gotA2A.ProjectID != p.ID {
		t.Fatalf("expected assigned ProjectID=%q, got %q", p.ID, gotA2A.ProjectID)
	}

	// Inline Reply (RecordReply)
	if err := ct.Click("回复"); err != nil {
		t.Fatalf("open reply: %v", err)
	}
	settle(ct)
	ve := viewsExt(e.s)
	e.s.setStr("console:ibx:reply", &ve.inboxReplyDraft, "确认本周五随 v2.0 上线")
	if err := ct.Click("发送回复"); err != nil {
		t.Fatalf("send reply: %v", err)
	}
	settle(ct)
	gotA2A, _ = e.data.Inbox.Get(itA2A.ID)
	if gotA2A.ReplyBody != "确认本周五随 v2.0 上线" {
		t.Fatalf("expected ReplyBody recorded, got %q", gotA2A.ReplyBody)
	}

	// Switch to 待确认动作 -> Snooze & Resolve
	if err := ct.Click("待确认动作 (1)"); err != nil {
		t.Fatalf("click approval filter: %v", err)
	}
	settle(ct)
	if err := ct.Click("稍后"); err != nil {
		t.Fatalf("click snooze: %v", err)
	}
	settle(ct)
	gotApp, _ := e.data.Inbox.Get(itApp.ID)
	if gotApp.Status != apps.InboxSnoozed {
		t.Fatalf("expected snoozed status, got %q", gotApp.Status)
	}
	if err := ct.Click("恢复"); err != nil {
		t.Fatalf("click restore: %v", err)
	}
	settle(ct)
	if err := ct.Click("确认处理"); err != nil {
		t.Fatalf("click resolve: %v", err)
	}
	settle(ct)
	gotApp, _ = e.data.Inbox.Get(itApp.ID)
	if gotApp.Status != apps.InboxDone {
		t.Fatalf("expected done status, got %q", gotApp.Status)
	}

	// Quick-Add Todo with ui.KeyEnter
	if err := ct.Click("快速添加待办"); err != nil {
		t.Fatalf("focus quick-add todo input: %v", err)
	}
	ct.Type("回车创建的待办任务")
	ct.Key(0, ui.KeyEnter)
	settle(ct)
	todos := e.data.Todos.List(apps.FilterAll)
	found := false
	for _, td := range todos {
		if td.Title == "回车创建的待办任务" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected todo added via KeyEnter; todos=%+v", todos)
	}
}

func TestConsoleHubViewsIdeasTasksCalendarSkillsResources(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	ve := viewsExt(e.s)

	// 1. Ideas: convert to todo & dismiss
	idea1, _ := e.data.Ideas.AddCandidate(apps.IdeaCandidate{
		Title:           "补充 Q2 复盘数据",
		Rationale:       "距离周五复盘还有 2 天",
		SuggestedPrompt: "整理 Q2 复盘数据",
	})
	idea2, _ := e.data.Ideas.AddCandidate(apps.IdeaCandidate{
		Title:           "归档过期草稿",
		Rationale:       "保持目录清爽",
		SuggestedPrompt: "归档过期草稿",
	})
	e.s.consoleSwitchView(cViewIdeas)
	settle(ct)
	if err := ct.Click("一键转待办"); err != nil {
		t.Fatalf("convert idea to todo: %v", err)
	}
	settle(ct)
	allIdeas := e.data.Ideas.List("")
	converted := false
	for _, id := range allIdeas {
		if id.Status == apps.IdeaConverted {
			converted = true
		}
	}
	if !converted {
		t.Fatalf("expected one idea converted; got %+v (id1=%s, id2=%s)", allIdeas, idea1.ID, idea2.ID)
	}
	if err := ct.Click("忽略"); err != nil {
		t.Fatalf("dismiss remaining idea: %v", err)
	}
	settle(ct)

	// 2. Tasks: quick-create, Pause/Resume, Run Now
	e.s.consoleSwitchView(cViewTasks)
	settle(ct)
	if err := ct.Click("+ 新建任务"); err != nil {
		t.Fatalf("open new task form: %v", err)
	}
	settle(ct)
	e.s.setStr("console:task:title", &ve.taskTitle, "每日晨报汇总")
	if err := ct.Click("创建任务"); err != nil {
		t.Fatalf("save task: %v", err)
	}
	settle(ct)
	scheds := e.data.Schedules.List(true)
	if len(scheds) != 1 || scheds[0].Title != "每日晨报汇总" {
		t.Fatalf("expected 1 schedule created, got %+v", scheds)
	}
	if err := ct.Click("暂停"); err != nil {
		t.Fatalf("pause task: %v", err)
	}
	settle(ct)
	if sc, _ := e.data.Schedules.Get(scheds[0].ID); !sc.Paused {
		t.Fatalf("expected schedule paused")
	}
	if err := ct.Click("恢复"); err != nil {
		t.Fatalf("resume task: %v", err)
	}
	settle(ct)
	if sc, _ := e.data.Schedules.Get(scheds[0].ID); sc.Paused {
		t.Fatalf("expected schedule resumed")
	}
	if err := ct.Click("立即运行"); err != nil {
		t.Fatalf("run task now: %v", err)
	}
	settle(ct)
	if sc, _ := e.data.Schedules.Get(scheds[0].ID); sc.RunCount != 1 {
		t.Fatalf("expected RunCount=1 after TriggerNow, got %d", sc.RunCount)
	}

	// 3. Calendar: quick-add, Day-grouped toggle, Delete
	e.s.consoleSwitchView(cViewCalendar)
	settle(ct)
	if err := ct.Click("+ 新建日程"); err != nil {
		t.Fatalf("open new calendar event: %v", err)
	}
	settle(ct)
	e.s.setStr("console:cal:title", &ve.calTitle, "架构评审会")
	if err := ct.Click("保存日程"); err != nil {
		t.Fatalf("save calendar event: %v", err)
	}
	settle(ct)
	if err := ct.Click("按日分组"); err != nil {
		t.Fatalf("switch calendar to day view: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "架构评审会") {
		t.Fatalf("calendar missing created event")
	}
	if err := ct.Click("删除"); err != nil {
		t.Fatalf("arm calendar event delete: %v", err)
	}
	settle(ct)
	if len(e.data.Calendar.List()) != 1 {
		t.Fatalf("expected calendar event to remain before confirmation")
	}
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm calendar event delete: %v", err)
	}
	settle(ct)
	if len(e.data.Calendar.List()) != 0 {
		t.Fatalf("expected calendar event deleted")
	}

	// 4. Skills: Left-List / Right-Detail + search + domain attribution
	e.s.consoleSwitchView(cViewSkills)
	settle(ct)
	skTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(skTxt, "Agent Lite Design") || !strings.Contains(skTxt, "内置 · 只读") {
		t.Fatalf("skills split missing builtin skills; got: %s", skTxt)
	}
	e.s.setStr("console:sk:q", &ve.skillQuery, "app-builder")
	e.s.invalidate()
	settle(ct)
	filteredSk := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(filteredSk, "L2 Self-Built App") || strings.Contains(filteredSk, "Context-Aware Greeting") {
		t.Fatalf("skill search failed; got: %s", filteredSk)
	}

	// 5. Resources (Artifacts): Unified 5 tabs (全部/应用/卡片/文档/表格), Diff excluded, Preview, Save to Files
	_, _ = e.data.Artifacts.RecordCard(card.Card{
		Title:  "Q2 预算对比卡片",
		Tone:   "slate",
		Blocks: []card.Block{{Type: "markdown", Text: "预算节省 12%"}},
	}, mainSessionID, "")
	artDir := filepath.Join(e.s.mem.Root(), "artifacts", "files")
	_ = os.MkdirAll(artDir, 0o700)
	_ = os.WriteFile(filepath.Join(artDir, "q2-summary.md"), []byte("# Q2 Summary\nfunc ok() {}"), 0o600)
	_ = os.WriteFile(filepath.Join(artDir, "transient.diff"), []byte("diff --git a/a b/a"), 0o600)

	e.s.consoleSwitchView(cViewResources)
	settle(ct)
	resTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"全部 (10)", "应用 (8)", "卡片 (1)", "文档 (1)", "表格 (0)", "交互产物卡片（1）", "展开", "q2-summary.md"} {
		if !strings.Contains(resTxt, want) {
			t.Fatalf("Resources view missing %q; got: %s", want, resTxt)
		}
	}
	// Interactive cards are collapsed by default in "全部", and have no tear-out buttons inside Board.
	if strings.Contains(resTxt, "Q2 预算对比卡片") {
		t.Fatalf("expected interactive cards collapsed by default in 全部; got: %s", resTxt)
	}
	if strings.Contains(resTxt, "拆出卡片") {
		t.Fatalf("Board Artifacts must not render 拆出卡片 buttons; got: %s", resTxt)
	}
	if strings.Contains(resTxt, "transient.diff") || strings.Contains(resTxt, "代码与 Diff") {
		t.Fatalf("Artifacts view must exclude .diff files and 代码与 Diff tab; got: %s", resTxt)
	}
	// Clicking "卡片 (1)" filter tab auto-expands interactive cards and shows 定位 + 预览
	if err := ct.Click("卡片 (1)"); err != nil {
		t.Fatalf("filter resources to cards: %v", err)
	}
	settle(ct)
	cardTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(cardTxt, "Q2 预算对比卡片") || !strings.Contains(cardTxt, "定位") {
		t.Fatalf("cards filter failed: %s", cardTxt)
	}
	// Filter to 文档
	if err := ct.Click("文档 (1)"); err != nil {
		t.Fatalf("filter resources to doc: %v", err)
	}
	settle(ct)
	docTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(docTxt, "Q2 预算对比卡片") || !strings.Contains(docTxt, "q2-summary.md") {
		t.Fatalf("doc filter failed: %s", docTxt)
	}
	// Popup Card Preview for file artifact
	beforeFrags := len(e.s.frags.open)
	if err := ct.Click("预览"); err != nil {
		t.Fatalf("preview artifact: %v", err)
	}
	settle(ct)
	if len(e.s.frags.open) <= beforeFrags {
		t.Fatalf("expected artifact file preview to pop out a floating card")
	}
	// Promote to Files
	if err := ct.Click("沉淀至文件"); err != nil {
		t.Fatalf("promote artifact: %v", err)
	}
	settle(ct)
	promotedPath := filepath.Join(e.s.mem.Root(), "file_space", "base-common", "q2-summary.md")
	if _, err := os.Stat(promotedPath); err != nil {
		t.Fatalf("expected promoted file in Team File Space %s: %v", promotedPath, err)
	}
	// Jump via "✓ 已沉淀 · 查看" and confirm Files displays it with 来自成果库 badge
	if err := ct.Click("✓ 已沉淀 · 查看"); err != nil {
		t.Fatalf("jump to promoted file: %v", err)
	}
	settle(ct)
	fsAfterProm := strings.Join(ct.Texts(), " | ")
	if e.s.console.view != cViewFiles || !strings.Contains(fsAfterProm, "q2-summary.md") || !strings.Contains(fsAfterProm, "来自成果库") {
		t.Fatalf("expected promoted artifact in Files; view=%q text=%s", e.s.console.view, fsAfterProm)
	}
}

func TestConsoleSettingsFourTabs(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	ve := viewsExt(e.s)

	_, _ = e.s.mem.SetOptionalRule("legal-tone", "法务口径规范", "所有合同条款须附出处。", true)

	e.s.consoleSwitchView(cViewSettings)
	settle(ct)

	// Default Settings navigation: the two everyday groups, with the rest
	// (团队与设备, 开发者 …) folded under 更多 until it is opened.
	navTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"通用", "模型", "快捷键", "权限与隐私", "Bots", "消息渠道", "连接器", "MCP", "Skill", "规则", "更多"} {
		if _, ok := ct.Find(want); !ok {
			t.Fatalf("Settings nav missing %q; got: %s", want, navTxt)
		}
	}
	for _, folded := range []string{"团队与设备", "开发者", "定时简报"} {
		if _, ok := ct.Find(folded); ok {
			t.Fatalf("%q should stay folded under 更多; got: %s", folded, navTxt)
		}
	}
	if strings.Contains(navTxt, "工作模块") {
		t.Fatalf("confusing 工作模块 tab must be removed from primary Settings nav; got: %s", navTxt)
	}
	e.s.NavigateToConsoleSetting("domains", "domain-modules", cViewChat)
	settle(ct)
	domTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"domain.registry", "project.businessPanel"} {
		if !strings.Contains(domTxt, want) {
			t.Fatalf("Developer slots tab missing %q; got: %s", want, domTxt)
		}
	}

	// Tab 2: 团队 (Team Server cards + A2A identity & status)
	ct.Resize(consoleDefaultW, 1600)
	defer ct.Resize(consoleDefaultW, consoleDefaultH)
	if err := ct.Click("团队与设备"); err != nil { // the jump to 开发者 opened 更多
		t.Fatalf("switch to team tab: %v", err)
	}
	settle(ct)
	teamTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"局域网 A2A 协同节点", "扫描发现同伴", "对外名称"} {
		if !strings.Contains(teamTxt, want) {
			t.Fatalf("Settings team tab missing %q; got: %s", want, teamTxt)
		}
	}
	e.s.setStr("console:set:agentname", &ve.agentNameDraft, "小陆的开发助理")
	if err := ct.Click("保存身份"); err != nil {
		t.Fatalf("save agent identity: %v", err)
	}
	settle(ct)
	if got := e.s.settings.get().EffectiveAgentName(); got != "小陆的开发助理" {
		t.Fatalf("expected updated agent name, got %q", got)
	}

	// Tab 3: 规则 (Personal rules USER.md only — no L1/L2 tiers)
	if err := ct.Click("规则"); err != nil {
		t.Fatalf("switch to rules tab: %v", err)
	}
	settle(ct)
	rulesTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(rulesTxt, "个人规则（USER.md）") {
		t.Fatalf("Settings rules tab missing 个人规则（USER.md）; got: %s", rulesTxt)
	}
	for _, unwanted := range []string{"L1 ·", "L2 ·", "L3 ·", "全局强制规则", "团队可选规则"} {
		if strings.Contains(rulesTxt, unwanted) {
			t.Fatalf("Settings rules tab must not render tier %q; got: %s", unwanted, rulesTxt)
		}
	}
	// Add personal rule
	if err := ct.Click("+ 添加个人规则"); err != nil {
		t.Fatalf("open add personal rule: %v", err)
	}
	settle(ct)
	e.s.setStr("console:rule:body", &ve.addRuleBody, "汇报结论优先用三点清单")
	if err := ct.Click("保存规则"); err != nil {
		t.Fatalf("save personal rule: %v", err)
	}
	settle(ct)
	if !strings.Contains(e.s.mem.ListRules().Personal.Content, "汇报结论优先用三点清单") {
		t.Fatalf("expected personal rule persisted in USER.md")
	}

	// Tab 4: 连接器 (Connect -> PermReadWrite -> Pause -> Resume -> Disconnect)
	if err := ct.Click("连接器"); err != nil {
		t.Fatalf("switch to connectors tab: %v", err)
	}
	settle(ct)
	connTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(connTxt, "飞书文档与日历") || !strings.Contains(connTxt, "GitHub") {
		t.Fatalf("Settings connectors tab missing curated connectors; got: %s", connTxt)
	}
	if err := ct.Click("连接"); err != nil {
		t.Fatalf("connect first connector: %v", err)
	}
	settle(ct)
	// The first row of the first category (办公协作) is "feishu"; it connects read-only and opens in place.
	c, ok := e.s.connStore.Get("feishu")
	if !ok || c.Status != sysmgr.ConnConnected || c.Permission != sysmgr.PermReadOnly {
		t.Fatalf("expected feishu connected read_only, got %+v", c)
	}
	if err := ct.Click("升为读写"); err != nil {
		t.Fatalf("escalate connector permission: %v", err)
	}
	settle(ct)
	c, _ = e.s.connStore.Get("feishu")
	if c.Permission != sysmgr.PermReadWrite {
		t.Fatalf("expected read_write, got %q", c.Permission)
	}
	if err := ct.Click("暂停"); err != nil {
		t.Fatalf("pause connector: %v", err)
	}
	settle(ct)
	c, _ = e.s.connStore.Get("feishu")
	if c.Status != sysmgr.ConnPaused {
		t.Fatalf("expected paused, got %q", c.Status)
	}
	if err := ct.Click("恢复连接"); err != nil {
		t.Fatalf("resume connector: %v", err)
	}
	settle(ct)
	c, _ = e.s.connStore.Get("feishu")
	if c.Status != sysmgr.ConnConnected {
		t.Fatalf("expected resumed connected, got %q", c.Status)
	}
	if err := ct.Click("断开"); err != nil {
		t.Fatalf("disconnect connector: %v", err)
	}
	settle(ct)
	c, _ = e.s.connStore.Get("feishu")
	if c.Status != sysmgr.ConnDisconnected || c.Permission != sysmgr.PermReadOnly {
		t.Fatalf("expected disconnected read_only, got %+v", c)
	}
	_ = time.Second
}
