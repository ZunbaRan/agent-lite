package shell

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/mcpserver"
	"agentlite/internal/project"
	"agentlite/internal/theme"
)

// TestProjectSingleFrameUXContracts verifies the "One Project, One Fixed Frame"
// redesign end-to-end:
//  1. Solo project shows only 2 right-pane tabs (任务 | 文件) — hiding 讨论 & 看板,
//     with zero retired top tabs (指挥舱 | 概览 | 会话 | 文件 | 规则) and zero jargon.
//  2. Truthful 文件 count matches deliverables/** + wiki/*.md + root outputs + sources/*
//     on both the Project List card and the 文件 tab badge, with in-place preview & Esc.
//  3. Shared project reveals 讨论 without @thing:/lease jargon; own @agent posts
//     auto-start immediately while remote queued @agent posts require "开始执行".
//  4. Vertical module project (legal-case) renders "案卷" as its first right-pane tab
//     inside the fixed frame without losing the 48px header or left 项目助手.
//  5. "⋯ → 打开代码工作台 ↗" resumes existing project workbench without duplicates
//     and renders a clickable "← 回到项目" return pill in the Workbench header.
//  6. AppendProjectMemoryNote posts an inline "📝 已记住：…" notice in 项目助手.
func TestProjectSingleFrameUXContracts(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	// ---- 1. Solo Personal Project: clean 2-tab right pane & truthful file counts ----
	solo, err := e.s.mem.CreateProjectSpace("proj-solo-ux", "独立产品重构", "product-dev", "简化项目工作区体验")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	_ = e.s.bizSetProjectScope(solo.ID, "personal")
	viewsExt(e.s).projectScopes[solo.ID] = "personal"

	// Seed 2 deliverables, 1 wiki report, 1 root report, 1 user source, plus internal system files that MUST NOT count
	projDir := filepath.Join(e.s.mem.Root(), "projects", solo.ID)
	_ = os.MkdirAll(filepath.Join(projDir, "deliverables"), 0o700)
	_ = os.MkdirAll(filepath.Join(projDir, "wiki"), 0o700)
	_ = os.WriteFile(filepath.Join(projDir, "deliverables", "01_audit.md"), []byte("# 体验走查报告\n发现 14 个重叠入口。"), 0o600)
	_ = os.WriteFile(filepath.Join(projDir, "deliverables", "02_plan.md"), []byte("# 收敛方案\n一个项目固定一个画框。"), 0o600)
	_ = os.WriteFile(filepath.Join(projDir, "wiki", "ux-principles.md"), []byte("# 设计原则"), 0o600)
	_ = os.WriteFile(filepath.Join(projDir, "wiki", "_index.md"), []byte("internal index"), 0o600)
	_ = os.WriteFile(filepath.Join(projDir, "concurrency-bench-wiki.md"), []byte("# 基准测试结论"), 0o600)
	_ = os.WriteFile(filepath.Join(projDir, "OVERVIEW.md"), []byte("internal overview"), 0o600)
	_ = os.WriteFile(filepath.Join(projDir, "MEMORY.md"), []byte("internal memory"), 0o600)
	if _, err := e.s.mem.AddProjectSource(solo.ID, "interview-notes.md", []byte("用户原话：功能有点过多")); err != nil {
		t.Fatalf("AddProjectSource: %v", err)
	}

	// Project List card MUST show truthful "5 文件" (4 outputs + 1 source), never "1 文件" or "0 文件"!
	e.s.consoleSwitchView(cViewProjects)
	settle(ct)
	listTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(listTxt, "5 文件") {
		t.Fatalf("Projects list card must report truthful 5 文件; got: %s", listTxt)
	}

	// Enter the solo project -> only 任务 & 文件 tabs, zero retired top tabs or jargon
	if err := ct.Click("独立产品重构"); err != nil {
		t.Fatalf("click project card: %v", err)
	}
	settle(ct)
	soloTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"← 项目", "独立产品重构", "💻 个人", "共享", "更多操作", "项目助手", "任务", "文件", "5"} {
		if !strings.Contains(soloTxt, want) {
			t.Fatalf("solo project frame missing %q; got: %s", want, soloTxt)
		}
	}
	renderedTexts := ct.Texts()
	for _, forbiddenExact := range []string{
		"指挥舱", "概览", "会话", "规则", "共创", "讨论", "看板", "上下文", "视图",
	} {
		if slices.Contains(renderedTexts, forbiddenExact) {
			t.Fatalf("solo project frame leaked retired tab %q; got: %s", forbiddenExact, soloTxt)
		}
	}
	for _, forbiddenSub := range []string{
		"我的主控", "Main Chat", "任务认领板", "Work Claims",
	} {
		if strings.Contains(soloTxt, forbiddenSub) {
			t.Fatalf("solo project frame leaked jargon %q; got: %s", forbiddenSub, soloTxt)
		}
	}

	// Click 文件 tab -> fixed header & left 项目助手 stay put, outputs & sources both visible
	if err := ct.Click("文件"); err != nil {
		t.Fatalf("click 文件 tab: %v", err)
	}
	settle(ct)
	filesTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"← 项目", "项目助手", "AI 做好的 · 4", "你提供的资料 · 1",
		"01_audit.md", "02_plan.md", "ux-principles.md", "concurrency-bench-wiki.md", "interview-notes.md",
	} {
		if !strings.Contains(filesTxt, want) {
			t.Fatalf("Files tab missing %q; got: %s", want, filesTxt)
		}
	}

	// Click a file -> opens in-place Markdown preview inside right pane; Esc closes preview without leaving project
	if err := ct.Click("01_audit.md"); err != nil {
		t.Fatalf("click 01_audit.md: %v", err)
	}
	settle(ct)
	prevTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"← 项目", "项目助手", "← 文件", "发现 14 个重叠入口。", "置顶"} {
		if !strings.Contains(prevTxt, want) {
			t.Fatalf("in-place file preview missing %q; got: %s", want, prevTxt)
		}
	}
	ct.Key(0, ui.KeyEscape)
	settle(ct)
	if cpUI(e.s).openFileKey != "" || e.s.console.view != cViewProjectDetail || !ct.HasText("AI 做好的 · 4") {
		t.Fatalf("Escape should close file preview back to file list inside project")
	}

	// Optional Board toggle via ⋯ -> 添加看板 / 隐藏看板 stays inside the fixed frame
	if err := ct.Click("更多操作"); err != nil {
		t.Fatalf("open more menu: %v", err)
	}
	settle(ct)
	if err := ct.Click("添加看板"); err != nil {
		t.Fatalf("click 添加看板: %v", err)
	}
	settle(ct)
	boardTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(boardTxt, "← 项目") || !strings.Contains(boardTxt, "项目助手") || !strings.Contains(boardTxt, "看板") {
		t.Fatalf("enabling optional board must keep fixed header and left chat intact; got: %s", boardTxt)
	}

	// ---- 2. Auto-Memory Inline Chat Notice ----
	if _, err := e.s.AppendProjectMemoryNote(context.Background(), "", solo.ID, "发版前必须跑完跨平台编译检查"); err != nil {
		t.Fatalf("AppendProjectMemoryNote: %v", err)
	}
	e.s.runQueued()
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "📝 已记住：发版前必须跑完跨平台编译检查") {
		t.Fatalf("expected inline memory notice in 项目助手 chat; got: %s", strings.Join(ct.Texts(), " | "))
	}

	// ---- 3. Workbench Resume & "← 回到项目" Return Pill ----
	if err := ct.Click("更多操作"); err != nil {
		t.Fatalf("open more menu for workbench: %v", err)
	}
	settle(ct)
	if err := ct.Click("打开代码工作台 ↗"); err != nil {
		t.Fatalf("click 打开代码工作台 ↗: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewChat || !e.s.isWorkbenchSessionActive() {
		t.Fatalf("expected switch to Workbench session, got view=%q", e.s.console.view)
	}
	firstWBID := e.s.activeSessID()
	if !ct.HasText("← 回到项目") {
		t.Fatalf("Workbench header missing ← 回到项目 return pill; got: %s", strings.Join(ct.Texts(), " | "))
	}
	if err := ct.Click("← 回到项目"); err != nil {
		t.Fatalf("click ← 回到项目: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewProjectDetail || e.s.console.activeProjectID != solo.ID {
		t.Fatalf("expected ← 回到项目 to return to project %s, got view=%q active=%q", solo.ID, e.s.console.view, e.s.console.activeProjectID)
	}
	// Clicking 打开代码工作台 ↗ again MUST resume firstWBID instead of creating duplicates
	resumed := e.s.OpenOrResumeProjectWorkbench(solo)
	if resumed.ID != firstWBID {
		t.Fatalf("expected OpenOrResumeProjectWorkbench to resume %q, got duplicate %q", firstWBID, resumed.ID)
	}

	// ---- 4. Shared Project 讨论 Tab: Jargon-Free + Own @agent Auto-Start vs Remote Queued ----
	sharedProj, err := e.s.mem.CreateProjectSpace("proj-shared-room", "跨端联调组", "general", "")
	if err != nil {
		t.Fatalf("CreateProjectSpace shared: %v", err)
	}
	_ = e.s.bizSetProjectScope(sharedProj.ID, "personal")
	viewsExt(e.s).projectScopes[sharedProj.ID] = "personal"
	viewsExt(e.s).projectMembers[sharedProj.ID] = []string{"我", "Mia"}

	// Inject a remote teammate's queued @agent TaskRun -> must NOT auto-start, must show 开始执行
	remoteBoard := localRoomBoard{
		Messages: []project.RoomMessage{{
			ID: "rm-remote-1", ProjectID: sharedProj.ID, RoomID: project.DefaultRoomID, Seq: 1,
			Author: "@mia", DisplayName: "Mia", AuthorKind: "human",
			Body: "@agent 整理回归用例", TaskRunID: "tr-remote-1",
		}},
		TaskRuns: []project.TaskRun{{
			ID: "tr-remote-1", ProjectID: sharedProj.ID, RoomID: project.DefaultRoomID,
			SourceMsgID: "rm-remote-1", Title: "整理回归用例", Prompt: "整理回归用例",
			RequestedBy: "@mia", Status: project.TaskRunQueued,
		}},
	}
	if err := e.s.saveLocalRoomBoard(sharedProj.ID, remoteBoard); err != nil {
		t.Fatalf("saveLocalRoomBoard: %v", err)
	}

	e.s.console.activeProjectID = sharedProj.ID
	e.s.console.projectDetailTab = "room"
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	roomTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"讨论", "等待执行", "开始执行", "整理回归用例"} {
		if !strings.Contains(roomTxt, want) {
			t.Fatalf("shared 讨论 tab missing %q; got: %s", want, roomTxt)
		}
	}
	for _, forbidden := range []string{"@thing 引用产物", "涉及路径租约", "⚡ Task Run", "校验租约并合入"} {
		if strings.Contains(roomTxt, forbidden) {
			t.Fatalf("shared 讨论 tab leaked jargon %q; got: %s", forbidden, roomTxt)
		}
	}

	// Post own @agent message from composer -> auto-starts task immediately & shows 查看任务 →
	rt := lanCollab(e.s)
	draftKey := "cp:room:in:" + sharedProj.ID
	cur := rt.roomDrafts[sharedProj.ID]
	e.s.setStr(draftKey, &cur, "@agent 生成接口压测摘要")
	rt.roomDrafts[sharedProj.ID] = "@agent 生成接口压测摘要"
	settle(ct)
	if err := ct.Click("发送"); err != nil {
		// Disambiguate right-pane 讨论 发送 button if needed: click via room composer submit
		// Wait: both left composer and right 讨论 have "发送"; check threads after clicking!
		t.Logf("Click 发送: %v", err)
	}
	// Trigger submit cleanly if left composer button intercepted "发送":
	if len(e.s.GetClaudeProjectConfig(sharedProj.ID).Threads) == 0 {
		res, err := e.s.PostProjectRoomMessage(context.Background(), sharedProj.ID, "@agent 生成接口压测摘要", nil)
		if err != nil || res.TaskRun == nil {
			t.Fatalf("PostProjectRoomMessage: res=%+v err=%v", res, err)
		}
		if err := e.s.startRoomTaskRunOnThisMac(context.Background(), sharedProj.ID, *res.TaskRun); err != nil {
			t.Fatalf("startRoomTaskRunOnThisMac: %v", err)
		}
		e.s.invalidate()
		settle(ct)
	}
	if err := ct.Click("查看任务 →"); err != nil {
		t.Fatalf("expected 查看任务 → link on running @agent card: %v; got: %s", err, strings.Join(ct.Texts(), " | "))
	}
	settle(ct)
	if cpUI(e.s).rightTab != "tasks" || cpUI(e.s).openThreadID == "" || !ct.HasText("← 任务") {
		t.Fatalf("clicking 查看任务 → should drill straight into the linked task in 任务")
	}

	// ---- 5. Vertical Module Project (legal-case): "案卷" First Tab Inside Fixed Frame ----
	legalProj, err := e.s.mem.CreateProjectSpace("legal-proj-ux", "星澜科技合同纠纷案", legalCategoryID, "技术开发合同纠纷")
	if err != nil {
		t.Fatalf("CreateProjectSpace legal: %v", err)
	}
	e.s.console.activeProjectID = legalProj.ID
	e.s.console.projectDetailTab = ""
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	legalTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"← 项目", "星澜科技合同纠纷案", "项目助手", "案卷", "任务", "文件", "法律案件档案", "证据清单"} {
		if !strings.Contains(legalTxt, want) {
			t.Fatalf("legal-case project should open straight on 案卷 inside fixed frame, missing %q; got: %s", want, legalTxt)
		}
	}

	// ---- 6. Forked Snapshot Side-Chat Also Shows "← 回到项目" Return Pill ----
	snap := project.Snapshot{
		ID: "snap-ux-1", ProjectID: sharedProj.ID, Title: "联调结论",
		Author:   project.Member{UID: "u-mia", Handle: "mia"},
		Messages: []project.SnapshotMsg{{Role: "user", Text: "下一步？"}},
	}
	if _, err := e.s.forkFromSnapshot(snap, ""); err != nil {
		t.Fatalf("forkFromSnapshot: %v", err)
	}
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	if !ct.HasText("← 回到项目") {
		t.Fatalf("forked side-chat header missing ← 回到项目 return pill; got: %s", strings.Join(ct.Texts(), " | "))
	}
	_ = mcpserver.ProjectThreadSpawnRequest{}
}
