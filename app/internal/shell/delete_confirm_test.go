package shell

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
	"agentlite/internal/theme"
	"agentlite/internal/worktree"
)

func saveTestSnapshot(t *testing.T, name string, tt *ui.Tester) {
	t.Helper()
	dir := os.Getenv("DELETE_CONFIRM_SNAP")
	if dir == "" {
		return
	}
	theme.RegisterFonts()
	_ = os.MkdirAll(dir, 0o755)
	tt.Frame()
	settle(tt)
	img := tt.Image()
	bg := image.NewRGBA(img.Bounds())
	draw.Draw(bg, bg.Bounds(), &image.Uniform{color.RGBA{0xF7, 0xF5, 0xF0, 0xFF}}, image.Point{}, draw.Src)
	draw.Draw(bg, bg.Bounds(), img, image.Point{}, draw.Over)
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatalf("create snapshot %s: %v", name, err)
	}
	defer f.Close()
	if err := png.Encode(f, bg); err != nil {
		t.Fatalf("encode snapshot %s: %v", name, err)
	}
}

func TestDeleteConfirmAll10HandlersAndDisarmPaths(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e, _ := newConsoleViewsTestEnv(t)
	if e.s.BotService() != nil {
		defer e.s.BotService().Close()
	}
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 920)
	settle(ct)

	// Seed Workbench, Side Chat, Child Session, Specialist Bot, and Multi-Bot Group.
	wb1 := e.s.StartWorkbenchSession("核心支付重构工作台")
	wb2 := e.s.StartWorkbenchSession("移动端适配工作台")
	childID := "child-test-1"
	e.s.sess.records = append(e.s.sess.records, SessionRecord{
		ID:           childID,
		Kind:         "side",
		Title:        "子任务排查",
		ParentID:     wb2.ID,
		RelationKind: "delegated",
		CreatedAt:    e.data.Now(),
		UpdatedAt:    e.data.Now(),
	})
	e.s.startSideChat("周报对齐旁聊", "")
	sideID := e.s.sess.activeID
	botProf, _, err := e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
		Name:   "财务审计Bot",
		Handle: "audit_bot",
		Role:   "Financial review",
	})
	if err != nil {
		t.Fatalf("CreateSpecialistBotSession: %v", err)
	}
	botProf2, _, err := e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
		Name:   "设置页待删Bot",
		Handle: "settings_del_bot",
		Role:   "Settings delete test",
	})
	if err != nil {
		t.Fatalf("CreateSpecialistBotSession #2: %v", err)
	}
	grpProf, _, err := e.s.CreateBotGroupSession(botroom.CreateGroupRequest{
		Name:      "风控协同群",
		Mode:      botroom.ModeAdmin,
		MemberIDs: []string{"main", botProf.ID},
	})
	if err != nil {
		t.Fatalf("CreateBotGroupSession: %v", err)
	}

	e.s.switchSession(mainSessionID)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)

	// 1. Workbench sidebar row (c-wbs-del-*): arm -> Keep disarms -> arm again -> arm another disarms first -> Escape disarms -> view switch disarms -> session switch disarms -> confirm deletes.
	if err := ct.Click("删除工作台 核心支付重构工作台"); err != nil {
		t.Fatalf("arm wb1 delete: %v", err)
	}
	settle(ct)
	if e.s.sessionByID(wb1.ID) == nil {
		t.Fatalf("wb1 must not be deleted on first click")
	}
	if e.s.console.deleteConfirmKey != "wb:"+wb1.ID {
		t.Fatalf("expected deleteConfirmKey=wb:%s, got %q", wb1.ID, e.s.console.deleteConfirmKey)
	}
	// Keep disarms without deleting.
	if err := ct.Click("保留"); err != nil {
		t.Fatalf("click Keep on wb1: %v", err)
	}
	settle(ct)
	if e.s.console.deleteConfirmKey != "" || e.s.sessionByID(wb1.ID) == nil {
		t.Fatalf("Keep should disarm without deleting wb1")
	}

	// Arming wb1 then arming sideRec disarms wb1 (only one armed at a time).
	if err := ct.Click("删除工作台 核心支付重构工作台"); err != nil {
		t.Fatalf("re-arm wb1: %v", err)
	}
	settle(ct)
	if err := ct.Click("删除会话 周报对齐旁聊"); err != nil {
		t.Fatalf("arm sideRec while wb1 armed: %v", err)
	}
	settle(ct)
	if e.s.console.deleteConfirmKey != "side:"+sideID {
		t.Fatalf("expected arming sideRec to replace wb1 confirm key, got %q", e.s.console.deleteConfirmKey)
	}

	// Pressing Escape disarms without deleting.
	ct.Key(0, ui.KeyEscape)
	settle(ct)
	if e.s.console.deleteConfirmKey != "" || e.s.sessionByID(sideID) == nil {
		t.Fatalf("Escape should disarm without deleting sideRec")
	}

	// Switching views disarms without deleting.
	if err := ct.Click("删除工作台 核心支付重构工作台"); err != nil {
		t.Fatalf("arm wb1 before view switch: %v", err)
	}
	settle(ct)
	e.s.consoleSwitchView(cViewIdeas)
	settle(ct)
	if e.s.console.deleteConfirmKey != "" || e.s.sessionByID(wb1.ID) == nil {
		t.Fatalf("consoleSwitchView should disarm without deleting wb1")
	}
	e.s.consoleSwitchView(cViewChat)
	settle(ct)

	// Switching sessions disarms without deleting.
	if err := ct.Click("删除工作台 核心支付重构工作台"); err != nil {
		t.Fatalf("arm wb1 before session switch: %v", err)
	}
	settle(ct)
	e.s.switchSession(wb2.ID)
	settle(ct)
	if e.s.console.deleteConfirmKey != "" || e.s.sessionByID(wb1.ID) == nil {
		t.Fatalf("switchSession should disarm without deleting wb1")
	}
	e.s.switchSession(mainSessionID)
	settle(ct)

	// Confirm deletes wb1 and shows success toast.
	if err := ct.Click("删除工作台 核心支付重构工作台"); err != nil {
		t.Fatalf("arm wb1 for confirm: %v", err)
	}
	settle(ct)
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm wb1 delete: %v", err)
	}
	settle(ct)
	if e.s.sessionByID(wb1.ID) != nil {
		t.Fatalf("expected wb1 deleted after confirm")
	}
	if e.s.console.deleteConfirmKey != "" {
		t.Fatalf("expected deleteConfirmKey cleared after confirm, got %q", e.s.console.deleteConfirmKey)
	}
	if !strings.Contains(e.s.console.toastMsg, "已删除工作台") && !strings.Contains(e.s.console.toastMsg, "Workbench deleted") {
		t.Fatalf("expected workbench deleted toast, got %q", e.s.console.toastMsg)
	}

	// 2. Side chat sidebar row (c-side-del-*).
	if err := ct.Click("删除会话 周报对齐旁聊"); err != nil {
		t.Fatalf("arm side chat delete: %v", err)
	}
	settle(ct)
	if e.s.sessionByID(sideID) == nil {
		t.Fatalf("side chat must not be deleted on first click")
	}
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm side chat delete: %v", err)
	}
	settle(ct)
	if e.s.sessionByID(sideID) != nil {
		t.Fatalf("expected side chat deleted after confirm")
	}

	// 3. Child session sidebar row (c-child-del-*).
	if err := ct.Click("删除子会话 子任务排查"); err != nil {
		t.Fatalf("arm child session delete: %v", err)
	}
	settle(ct)
	if e.s.sessionByID(childID) == nil {
		t.Fatalf("child session must not be deleted on first click")
	}
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm child session delete: %v", err)
	}
	settle(ct)
	if e.s.sessionByID(childID) != nil {
		t.Fatalf("expected child session deleted after confirm")
	}

	// 4. Specialist Bot sidebar row (c-bot-del-*).
	if err := ct.Click("删除 Bot 财务审计Bot"); err != nil {
		t.Fatalf("arm bot sidebar delete: %v", err)
	}
	settle(ct)
	if _, ok := e.s.BotService().Roster.Get(botProf.ID, true); !ok {
		t.Fatalf("bot must not be deleted on first click")
	}
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm bot sidebar delete: %v", err)
	}
	settle(ct)
	if _, ok := e.s.BotService().Roster.Get(botProf.ID, true); ok {
		t.Fatalf("expected bot deleted after confirm")
	}

	// 5. Multi-Bot Group sidebar row (c-grp-del-*).
	if err := ct.Click("解散群聊 风控协同群"); err != nil {
		t.Fatalf("arm group sidebar delete: %v", err)
	}
	settle(ct)
	if _, ok := e.s.BotService().Rooms.GetGroup(grpProf.ID); !ok {
		t.Fatalf("group must not be dissolved on first click")
	}
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm group sidebar delete: %v", err)
	}
	settle(ct)
	if _, ok := e.s.BotService().Rooms.GetGroup(grpProf.ID); ok {
		t.Fatalf("expected group dissolved after confirm")
	}

	// 6. Bot Settings delete button (cset-bot-del).
	ve := viewsExt(e.s)
	bu := botUIExt(e.s)
	ve.settingsTab = "bots"
	bu.settingsBotID = botProf2.ID
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)
	if err := ct.Click("删除 Bot"); err != nil {
		t.Fatalf("arm Bot Settings delete: %v", err)
	}
	settle(ct)
	if _, ok := e.s.BotService().Roster.Get(botProf2.ID, true); !ok {
		t.Fatalf("bot2 must not be deleted on first click in Bot Settings")
	}
	saveTestSnapshot(t, "delete_confirm_bot_settings", ct)
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm Bot Settings delete: %v", err)
	}
	settle(ct)
	if _, ok := e.s.BotService().Roster.Get(botProf2.ID, true); ok {
		t.Fatalf("expected bot2 deleted after confirm in Bot Settings")
	}

	// 7. Dismissed Idea delete button (idea-del-*).
	idea, ok := e.data.Ideas.AddCandidate(apps.IdeaCandidate{
		Title:           "过期点子清理",
		Rationale:       "测试删除确认",
		SuggestedPrompt: "清理过期点子",
	})
	if !ok {
		t.Fatalf("AddCandidate returned false")
	}
	if _, err := e.data.Ideas.SetStatus(idea.ID, apps.IdeaDismissed); err != nil {
		t.Fatalf("dismiss idea: %v", err)
	}
	ve.ideasTab = "dismissed"
	e.s.consoleSwitchView(cViewIdeas)
	settle(ct)
	if err := ct.Click("删除"); err != nil {
		t.Fatalf("arm dismissed idea delete: %v", err)
	}
	settle(ct)
	if len(e.data.Ideas.List(apps.IdeaDismissed)) != 1 {
		t.Fatalf("dismissed idea must not be deleted on first click")
	}
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm dismissed idea delete: %v", err)
	}
	settle(ct)
	if len(e.data.Ideas.List(apps.IdeaDismissed)) != 0 {
		t.Fatalf("expected dismissed idea deleted after confirm")
	}

	// 8. Schedule delete button (sc-del-*).
	sc, err := e.data.Schedules.Add(apps.NewSchedule{
		Title:    "每日巡检任务",
		Prompt:   "check status",
		Kind:     apps.ScheduleInterval,
		Interval: time.Hour,
	})
	if err != nil {
		t.Fatalf("add schedule: %v", err)
	}
	e.s.consoleSwitchView(cViewAutomations)
	settle(ct)
	if err := ct.Click("删除"); err != nil {
		t.Fatalf("arm schedule delete: %v", err)
	}
	settle(ct)
	hasSchedule := func(id string) bool {
		for _, item := range e.data.Schedules.List(false) {
			if item.ID == id {
				return true
			}
		}
		return false
	}
	if !hasSchedule(sc.ID) {
		t.Fatalf("schedule must not be deleted on first click")
	}
	saveTestSnapshot(t, "delete_confirm_automations", ct)
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm schedule delete: %v", err)
	}
	settle(ct)
	if hasSchedule(sc.ID) {
		t.Fatalf("expected schedule deleted after confirm")
	}

	// 8b. Schedule delete button in Tasks view (sc-del-* in console_views.go).
	scTasks, err := e.data.Schedules.Add(apps.NewSchedule{
		Title:    "任务页定时巡检",
		Prompt:   "check tasks view",
		Kind:     apps.ScheduleInterval,
		Interval: time.Hour,
	})
	if err != nil {
		t.Fatalf("add tasks schedule: %v", err)
	}
	e.s.consoleSwitchView(cViewTasks)
	settle(ct)
	if err := ct.Click("删除"); err != nil {
		t.Fatalf("arm tasks schedule delete: %v", err)
	}
	settle(ct)
	if !hasSchedule(scTasks.ID) {
		t.Fatalf("tasks schedule must not be deleted on first click")
	}
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm tasks schedule delete: %v", err)
	}
	settle(ct)
	if hasSchedule(scTasks.ID) {
		t.Fatalf("expected tasks schedule deleted after confirm")
	}

	// 9. Calendar event delete button (cev-del-*).
	evStart := e.data.Now().Add(2 * time.Hour)
	_, err = e.data.Calendar.Add(apps.NewCalendarEvent{
		Title:   "季度复盘会议",
		StartAt: evStart,
		EndAt:   evStart.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("add calendar event: %v", err)
	}
	ve.calViewMode = "day"
	e.s.consoleSwitchView(cViewCalendar)
	settle(ct)
	if err := ct.Click("删除"); err != nil {
		t.Fatalf("arm calendar event delete: %v", err)
	}
	settle(ct)
	if len(e.data.Calendar.List()) != 1 {
		t.Fatalf("calendar event must not be deleted on first click")
	}
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm calendar event delete: %v", err)
	}
	settle(ct)
	if len(e.data.Calendar.List()) != 0 {
		t.Fatalf("expected calendar event deleted after confirm")
	}

	// 10. Background task schedule delete button (del-* in bgtasks.go).
	bgSc, err := e.data.Schedules.Add(apps.NewSchedule{
		Title:    "后台定时巡检",
		Prompt:   "check bg",
		Kind:     apps.ScheduleInterval,
		Interval: 30 * time.Minute,
	})
	if err != nil {
		t.Fatalf("add bg schedule: %v", err)
	}
	_ = sc
	e.s.openFragment("builtin:tasks", nil, "user")
	bgFrag := e.s.frags.byID("builtin:tasks")
	if bgFrag == nil {
		t.Fatalf("builtin:tasks fragment missing")
	}
	bgt := ui.NewTester(bgFrag.view, 400, 560)
	settle(bgt)
	if err := bgt.Click("删除"); err != nil {
		t.Fatalf("arm bgtasks schedule delete: %v", err)
	}
	settle(bgt)
	if !hasSchedule(bgSc.ID) {
		t.Fatalf("bgtasks schedule %s must not be deleted on first click", bgSc.ID)
	}
	if err := bgt.Click("保留"); err != nil {
		t.Fatalf("click Keep on bgtasks schedule: %v", err)
	}
	settle(bgt)
	if !hasSchedule(bgSc.ID) || e.s.console.deleteConfirmKey != "" {
		t.Fatalf("Keep on bgtasks schedule should disarm without deleting")
	}
	if err := bgt.Click("删除"); err != nil {
		t.Fatalf("re-arm bgtasks schedule delete: %v", err)
	}
	settle(bgt)
	if err := bgt.Click("确认删除"); err != nil {
		t.Fatalf("confirm bgtasks schedule delete: %v", err)
	}
	settle(bgt)
	if hasSchedule(bgSc.ID) {
		t.Fatalf("expected bgtasks schedule deleted after confirm")
	}
}

func TestDeleteConfirmWorktreeWarningAndBackupPatch(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e, _ := newConsoleViewsTestEnv(t)
	if e.s.BotService() != nil {
		defer e.s.BotService().Close()
	}
	e.s.agentDir = t.TempDir()

	// Create a real git repo and a managed worktree with uncommitted changes.
	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit(repoDir, "init")
	if err := os.WriteFile(filepath.Join(repoDir, "hello.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repoDir, "add", "hello.txt")
	runGit(repoDir, "commit", "-m", "initial")

	mgr := worktree.NewManager(filepath.Join(e.s.agentDir, "worktrees"), worktree.DefaultMaxWorktrees)
	info, err := mgr.Create(repoDir, "wb-backup-test", "HEAD", false)
	if err != nil {
		t.Fatalf("worktree.Create: %v", err)
	}
	// Make an uncommitted tracked change so RemoveWithBackup writes a backup patch.
	if err := os.WriteFile(filepath.Join(info.Path, "hello.txt"), []byte("v1\nuncommitted change\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wb := e.s.StartWorkbenchSession("带Worktree的工作台")
	rec := e.s.sessionByID(wb.ID)
	rec.WorkDir = repoDir
	rec.WorktreePath = info.Path
	rec.WorktreeBranch = info.Branch

	e.s.switchSession(mainSessionID)
	e.s.consoleSwitchView(cViewChat)
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 780)
	settle(ct)

	if err := ct.Click("删除工作台 带Worktree的工作台"); err != nil {
		t.Fatalf("arm worktree wb delete: %v", err)
	}
	settle(ct)
	texts := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(texts, "worktree") || !strings.Contains(texts, info.Branch) {
		t.Fatalf("expected worktree warning with branch %q in armed confirmation bar, got: %s", info.Branch, texts)
	}
	saveTestSnapshot(t, "delete_confirm_workbench_worktree", ct)

	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm worktree wb delete: %v", err)
	}
	settle(ct)
	if e.s.sessionByID(wb.ID) != nil {
		t.Fatalf("expected worktree workbench deleted")
	}
	if _, statErr := os.Stat(info.Path); !os.IsNotExist(statErr) {
		t.Fatalf("expected worktree dir %q removed", info.Path)
	}
	if !strings.Contains(e.s.console.toastMsg, ".patch") {
		t.Fatalf("expected backup patch path in workbench deletion toast, got: %q", e.s.console.toastMsg)
	}
	// Verify the backup patch file actually exists.
	backupsDir := filepath.Join(e.s.agentDir, "worktrees", ".backups")
	entries, err := os.ReadDir(backupsDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected backup patch written in %s, err=%v entries=%d", backupsDir, err, len(entries))
	}
	patchPath := filepath.Join(backupsDir, entries[0].Name())
	if !strings.Contains(e.s.console.toastMsg, patchPath) {
		t.Fatalf("expected toast %q to contain backup patch path %q", e.s.console.toastMsg, patchPath)
	}
}

func TestDeleteConfirmErrorReporting(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e, _ := newConsoleViewsTestEnv(t)
	if e.s.BotService() != nil {
		defer e.s.BotService().Close()
	}
	e.s.agentDir = t.TempDir()
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 860)
	settle(ct)

	// 1. Worktree removal error: point WorktreePath outside managed base dir so RemoveWithBackup fails.
	outsideDir := t.TempDir()
	wb := e.s.StartWorkbenchSession("异常Worktree工作台")
	rec := e.s.sessionByID(wb.ID)
	rec.WorkDir = outsideDir
	rec.WorktreePath = outsideDir
	e.s.switchSession(mainSessionID)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)

	if err := ct.Click("删除工作台 异常Worktree工作台"); err != nil {
		t.Fatalf("arm bad worktree wb: %v", err)
	}
	settle(ct)
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm bad worktree wb: %v", err)
	}
	settle(ct)
	if e.s.sessionByID(wb.ID) == nil {
		t.Fatalf("workbench must remain in list when worktree removal fails")
	}
	if !strings.Contains(e.s.console.toastMsg, "失败") && !strings.Contains(e.s.console.toastMsg, "Failed") {
		t.Fatalf("expected error toast on worktree removal failure, got %q", e.s.console.toastMsg)
	}
	if strings.Contains(e.s.console.toastMsg, "已删除工作台") || strings.Contains(e.s.console.toastMsg, "Workbench deleted") {
		t.Fatalf("must not display success toast on worktree removal failure, got %q", e.s.console.toastMsg)
	}

	// 2. DissolveGroup error: DeleteBotGroupSession must propagate ErrGroupNotFound and UI must show error toast.
	if err := e.s.DeleteBotGroupSession("nonexistent-group-id"); err == nil {
		t.Fatalf("expected DeleteBotGroupSession to propagate DissolveGroup error for missing group")
	}
	grpProf, _, err := e.s.CreateBotGroupSession(botroom.CreateGroupRequest{
		Name:      "异常解散群",
		Mode:      botroom.ModeAdmin,
		MemberIDs: []string{"main"},
	})
	if err != nil {
		t.Fatalf("CreateBotGroupSession: %v", err)
	}
	_ = grpProf
	settle(ct)
	if err := ct.Click("解散群聊 异常解散群"); err != nil {
		t.Fatalf("arm group delete: %v", err)
	}
	settle(ct)
	// Simulate backend unavailability so DeleteBotGroupSession returns an error on Confirm.
	origBotSvc := e.s.botSvc
	e.s.botSvc = nil
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm group delete error path: %v", err)
	}
	e.s.botSvc = origBotSvc
	settle(ct)
	if !strings.Contains(e.s.console.toastMsg, "失败") && !strings.Contains(e.s.console.toastMsg, "Failed") {
		t.Fatalf("expected error toast when DeleteBotGroupSession fails, got %q", e.s.console.toastMsg)
	}
	if strings.Contains(e.s.console.toastMsg, "已解散") || strings.Contains(e.s.console.toastMsg, "dissolved") {
		t.Fatalf("must not display success toast when DeleteBotGroupSession fails, got %q", e.s.console.toastMsg)
	}

	// 3. DeleteSpecialistBotSession error in Bot Settings.
	botProf, _, err := e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
		Name:   "异常删除Bot",
		Handle: "err_del_bot",
		Role:   "Error test",
	})
	if err != nil {
		t.Fatalf("CreateSpecialistBotSession: %v", err)
	}
	ve := viewsExt(e.s)
	bu := botUIExt(e.s)
	ve.settingsTab = "bots"
	bu.settingsBotID = botProf.ID
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)
	if err := ct.Click("删除 Bot"); err != nil {
		t.Fatalf("arm Bot Settings delete: %v", err)
	}
	settle(ct)
	// Delete from roster underneath so DeleteSpecialistBotSession returns an error.
	if err := e.s.BotService().Roster.Delete(botProf.ID); err != nil {
		t.Fatalf("pre-delete bot from roster: %v", err)
	}
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm Bot Settings delete error path: %v", err)
	}
	settle(ct)
	if !strings.Contains(ve.notice, "失败") && !strings.Contains(ve.notice, "Failed") {
		t.Fatalf("expected error notice when DeleteSpecialistBotSession fails, got %q", ve.notice)
	}
	if strings.Contains(ve.notice, "已删除专职") || strings.Contains(ve.notice, "Deleted Bot") {
		t.Fatalf("must not display success notice when DeleteSpecialistBotSession fails, got %q", ve.notice)
	}

	// 4. Ideas.Delete error.
	idea, ok := e.data.Ideas.AddCandidate(apps.IdeaCandidate{Title: "异常删除点子", SuggestedPrompt: "test"})
	if !ok {
		t.Fatalf("AddCandidate failed")
	}
	_, _ = e.data.Ideas.SetStatus(idea.ID, apps.IdeaDismissed)
	ve.ideasTab = "dismissed"
	e.s.consoleSwitchView(cViewIdeas)
	settle(ct)
	if err := ct.Click("删除"); err != nil {
		t.Fatalf("arm idea delete: %v", err)
	}
	settle(ct)
	_ = e.data.Ideas.Delete(idea.ID)
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm idea delete error path: %v", err)
	}
	settle(ct)
	if !strings.Contains(ve.notice, "失败") && !strings.Contains(ve.notice, "Failed") {
		t.Fatalf("expected error notice when Ideas.Delete fails, got %q", ve.notice)
	}
	if strings.Contains(ve.notice, "已彻底删除") || strings.Contains(ve.notice, "Permanently deleted") {
		t.Fatalf("must not display success notice when Ideas.Delete fails, got %q", ve.notice)
	}

	// 5. Schedules.Delete error.
	_, err = e.data.Schedules.Add(apps.NewSchedule{
		Title:    "异常删除定时任务",
		Prompt:   "noop",
		Kind:     apps.ScheduleInterval,
		Interval: time.Hour,
	})
	if err != nil {
		t.Fatalf("add schedule: %v", err)
	}
	e.s.consoleSwitchView(cViewAutomations)
	settle(ct)
	if err := ct.Click("删除"); err != nil {
		t.Fatalf("arm schedule delete: %v", err)
	}
	settle(ct)
	origScheds := e.data.Schedules
	e.data.Schedules = nil
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm schedule delete error path: %v", err)
	}
	e.data.Schedules = origScheds
	settle(ct)
	if !strings.Contains(ve.notice, "失败") && !strings.Contains(ve.notice, "Failed") {
		t.Fatalf("expected error notice when Schedules.Delete fails, got %q", ve.notice)
	}
	if strings.Contains(ve.notice, "已删除定时任务") || strings.Contains(ve.notice, "Deleted schedule") {
		t.Fatalf("must not display success notice when Schedules.Delete fails, got %q", ve.notice)
	}

	// 6. Calendar.Delete error (nil Calendar store triggers error notice without false success).
	evStart := e.data.Now().Add(time.Hour)
	_, err = e.data.Calendar.Add(apps.NewCalendarEvent{
		Title:   "异常删除日程",
		StartAt: evStart,
		EndAt:   evStart.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("add calendar event: %v", err)
	}
	ve.calViewMode = "day"
	e.s.consoleSwitchView(cViewCalendar)
	settle(ct)
	if err := ct.Click("删除"); err != nil {
		t.Fatalf("arm calendar delete: %v", err)
	}
	settle(ct)
	origCal := e.data.Calendar
	e.data.Calendar = nil
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("confirm calendar delete error path: %v", err)
	}
	e.data.Calendar = origCal
	settle(ct)
	if !strings.Contains(ve.notice, "失败") && !strings.Contains(ve.notice, "Failed") {
		t.Fatalf("expected error notice when Calendar.Delete fails, got %q", ve.notice)
	}
	if strings.Contains(ve.notice, "已删除日程") || strings.Contains(ve.notice, "Deleted event") {
		t.Fatalf("must not display success notice when Calendar.Delete fails, got %q", ve.notice)
	}
}
