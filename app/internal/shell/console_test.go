package shell

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

func TestConsoleViewsWorkbenchAndModeSwitch(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.mem = memory.Open(t.TempDir())
	_, err := e.s.mem.CreateProjectSpace("proj-nova", "Nova v2.0 控制台", "product-dev", "原生 Go + pi-go 团队协作控制台")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	_, _, _ = e.data.Todos.Add(apps.NewTodo{Title: "完成原生 Console 端到端测试"})
	_, _ = e.data.Inbox.Add(apps.NewInboxItem{
		ExternalID: "ibx-console-1",
		Kind:       apps.InboxApproval,
		Title:      "PR #412 计费字段变更确认",
		Body:       "需同步确认 Q2 落地页文案",
	})

	// 1. Open Console in Mode 2 (Main Chat)
	e.s.ShowConsole("test")
	if !e.s.IsConsoleVisible() {
		t.Fatalf("expected Console to be visible")
	}
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"对话", "项目", "主聊天", "工作台"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Console chat view missing %q in texts: %s", want, joined)
		}
	}
	if strings.Contains(joined, "概览") {
		t.Fatalf("Console top nav must not show removed 概览 tab; texts: %s", joined)
	}

	// 2. Switch to Mode 3 (T3-style Workbench) + test borderless worklog & right surface launcher/Diff
	rec := e.s.StartWorkbenchSession("Nova 接口与架构评审")
	if rec.Kind != "workbench" || !e.s.isWorkbenchSessionActive() {
		t.Fatalf("expected active workbench session, got %+v", rec)
	}
	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "帮我检查当前工作区变更"},
		{id: 2, role: roleStep, steps: []stepItem{{tool: "git_diff", phase: "tool", doneL: "git diff --stat", done: true}}},
		{id: 3, role: roleAgent, text: "已完成核验，无破坏性权限变更。", done: true},
	}
	e.s.console.wbRightOpen = true
	e.s.console.wbRightTab = "launcher"
	e.s.console.wbTermOpen = true
	defer e.s.closeAllSessionRuntimes()
	e.s.invalidate()
	settle(ct)

	wbTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"Nova 接口与架构评审", "执行用时", "git diff --stat", "打开面板", "文件", "变更", "成果"} {
		if !strings.Contains(wbTxt, want) {
			t.Fatalf("Workbench view missing %q in texts: %s", want, wbTxt)
		}
	}
	for _, unwanted := range []string{"技能", "Worktree 隔离", "待确认"} {
		if strings.Contains(wbTxt, unwanted) {
			t.Fatalf("Workbench view must not render removed UI %q in texts: %s", unwanted, wbTxt)
		}
	}

	// 3. Switch to Projects -> Project Detail (Business Extension Slot)
	e.s.consoleSwitchView(cViewProjects)
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "Nova v2.0 控制台") {
		t.Fatalf("Projects view missing seeded project")
	}
	e.s.console.activeProjectID = "proj-nova"
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	pdTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(pdTxt, "Nova v2.0 控制台") || strings.Contains(pdTxt, "开发者扩展业务槽") {
		t.Fatalf("Project detail should render clean project view without slot jargon, got: %s", pdTxt)
	}

	// 4. Switch to File Space (distinct from Artifacts) + Business Folder guide
	e.s.console.fileSpaceFolder = "bm-brand"
	e.s.consoleSwitchView(cViewFiles)
	settle(ct)
	fsTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"文件", "品牌 Logo 与 VI", "给人看的上传指引", "给 Agent 看的调用约束"} {
		if !strings.Contains(fsTxt, want) {
			t.Fatalf("File Space view missing %q in texts: %s", want, fsTxt)
		}
	}

	// 5. Switch to Inbox & Todos, Hub views (Resources, Settings) & Dark Skin
	e.s.consoleSwitchView(cViewInbox)
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "PR #412 计费字段变更确认") {
		t.Fatalf("Inbox view missing seeded inbox item")
	}

	e.s.consoleSwitchView(cViewResources)
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "成果库") {
		t.Fatalf("Resources view missing Artifacts header")
	}

	theme.SetSkin(theme.SkinDark)
	e.s.themeSig().Set(theme.Pieces())
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)
	setTexts := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(setTexts, "模型") || !strings.Contains(setTexts, "Bots") || !strings.Contains(setTexts, "连接器") {
		t.Fatalf("Settings view missing canonical sections; got: %s", setTexts)
	}

	// 6. Collapse back to Mode 1 (Lite)
	e.s.HideConsole()
	if e.s.IsConsoleVisible() {
		t.Fatalf("expected Console to be hidden after HideConsole")
	}
}
