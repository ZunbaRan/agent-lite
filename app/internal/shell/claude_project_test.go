package shell

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

func TestClaudeProjectStoreSecretsAndTrustedFolders(t *testing.T) {
	e, _ := newConsoleViewsTestEnv(t)
	p, err := e.s.mem.CreateProjectSpace("ais-insta", "AIS Instagram", "general", "Automated carousel pipeline")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}

	trustedDir := filepath.Join(t.TempDir(), "Downloads")
	if err := os.MkdirAll(trustedDir, 0o700); err != nil {
		t.Fatalf("mkdir trustedDir: %v", err)
	}

	_, err = e.s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
		c.CoordinatorModel = "deepseek-v4-flash"
		c.ThreadModel = "deepseek-v4-pro"
		c.ThreadThinking = "high"
		c.NotifyPolicy = ProjNotifyNeedsYou
		c.Environment.Repos = []ClaudeProjectRepo{{URL: "https://github.com/nateherk/ais-instagram", Branch: "main"}}
		c.Environment.TrustedFolders = []string{trustedDir}
	})
	if err != nil {
		t.Fatalf("UpdateClaudeProjectConfig: %v", err)
	}

	// Secret env vars must be stored outside <workspace>/projects/<id>/
	dotEnv := "# Production secrets\nINSTAGRAM_TOKEN=\"ig_secret_123\"\nAPI_ENDPOINT=https://api.example.com\n"
	if err := e.s.SetProjectEnvVarsFromDotEnv(p.ID, dotEnv); err != nil {
		t.Fatalf("SetProjectEnvVarsFromDotEnv: %v", err)
	}
	envMap := e.s.GetProjectEnvVars(p.ID)
	if envMap["INSTAGRAM_TOKEN"] != "ig_secret_123" || envMap["API_ENDPOINT"] != "https://api.example.com" {
		t.Fatalf("unexpected parsed env vars: %+v", envMap)
	}
	// Ensure project folder itself does NOT contain secret token
	projFiles, _ := filepath.Glob(filepath.Join(e.s.mem.Root(), "projects", p.ID, "*", "*"))
	for _, pf := range projFiles {
		raw, _ := os.ReadFile(pf)
		if strings.Contains(string(raw), "ig_secret_123") {
			t.Fatalf("secret leaked into project directory file %s", pf)
		}
	}

	// Auto-Memory MEMORY.md read/append
	if err := e.s.AppendProjectAutoMemory(p.ID, "Never publish carousels without explicit approve."); err != nil {
		t.Fatalf("AppendProjectAutoMemory: %v", err)
	}
	if memTxt := e.s.ReadProjectAutoMemory(p.ID); !strings.Contains(memTxt, "Never publish carousels") {
		t.Fatalf("expected MEMORY.md lesson, got %q", memTxt)
	}

	// Trusted local folder must be included in SessionSandboxPolicy for the project's Coordinator
	coord := e.s.EnsureProjectCoordinatorSession(p.ID)
	if coord == nil {
		t.Fatalf("expected Coordinator session created")
	}
	_, roots := e.s.SessionSandboxPolicy(coord.ID)
	if !slices.Contains(roots, filepath.Clean(trustedDir)) {
		t.Fatalf("expected trusted folder %q in SessionSandboxPolicy roots, got %v", trustedDir, roots)
	}
	if !e.s.IsProjectTrustedPath(coord.ID, filepath.Join(trustedDir, "sub", "clip.mp4")) {
		t.Fatalf("expected nested file inside trustedDir to be trusted")
	}
}

func TestClaudeProjectOrchestratorLifecycleOfflineQueueAndSlash(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	p, err := e.s.mem.CreateProjectSpace("yt-launch", "YouTube Launch", "general", "Video ideation & thumbnails")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}

	coord := e.s.EnsureProjectCoordinatorSession(p.ID)
	if coord == nil {
		t.Fatalf("EnsureProjectCoordinatorSession returned nil")
	}
	// Coordinator & project sub-threads must NOT clutter standalone Workbench / Side lists!
	for _, wb := range e.s.workbenchSessions() {
		if wb.ID == coord.ID {
			t.Fatalf("Coordinator session leaked into standalone workbenchSessions")
		}
	}

	// 1. Spawn a sub-thread and verify it starts in Working, then transitions to Waiting on you when asking for approval!
	th1, err := e.s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
		CallerSessionID: coord.ID,
		ProjectID:       p.ID,
		Title:           "Make carousel from Polymarket post",
		Prompt:          "Draft 8 carousel slides from the Polymarket post.",
		Target:          ProjTargetLocal,
	})
	if err != nil {
		t.Fatalf("SpawnProjectThread: %v", err)
	}
	if th1.Target != ProjTargetLocal || th1.Status != ProjThreadWorking {
		t.Fatalf("expected local working thread, got %+v", th1)
	}

	// Dispatch creates each mock session file asynchronously. Wait before
	// simulating completion or letting TempDir remove its parent directory.
	awaitStart := func(id string) {
		t.Helper()
		waitUntil(t, 5*time.Second, func() bool {
			_, ready := e.s.sessionBackendBound(id)
			return ready
		}, "started project thread "+id)
	}
	awaitStart(th1.SessionID)

	// Simulate sub-thread finishing with an approval request -> must transition to Waiting on you!
	e.s.applySessionEvent(th1.SessionID, agent.Event{
		Kind: agent.TextDelta,
		Text: "8 slides drafted and saved. Reply \"approve\" to post the AI homework apps carousel.",
	})
	e.s.applySessionEvent(th1.SessionID, agent.Event{Kind: agent.TurnDone})

	list, err := e.s.ListProjectThreads(context.Background(), coord.ID, p.ID, false)
	if err != nil {
		t.Fatalf("ListProjectThreads: %v", err)
	}
	if len(list.Waiting) != 1 || list.Waiting[0].SessionID != th1.SessionID {
		t.Fatalf("expected th1 in Waiting on you bucket, got %+v", list)
	}

	// 2. Pause "Your computer" -> spawning a Local thread must queue safely instead of failing,
	//    and re-enabling "Your computer" must auto-resume it!
	_, _ = e.s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
		c.Environment.LocalComputerEnabled = false
	})
	thLocal, err := e.s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
		CallerSessionID: coord.ID,
		ProjectID:       p.ID,
		Title:           "Organize my Downloads folder",
		Prompt:          "Sort local ~/Downloads files by extension.",
		Target:          ProjTargetLocal,
	})
	if err != nil {
		t.Fatalf("SpawnProjectThread local queued: %v", err)
	}
	if thLocal.QueuedForDevice == "" || thLocal.Status != ProjThreadWaiting {
		t.Fatalf("expected local thread queued waiting for device wake, got %+v", thLocal)
	}

	_, _ = e.s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
		c.Environment.LocalComputerEnabled = true
	})
	resumed := e.s.ResumeQueuedLocalProjectThreads(p.ID)
	if resumed != 1 {
		t.Fatalf("expected 1 queued local thread resumed, got %d", resumed)
	}
	awaitStart(thLocal.SessionID)

	// 3. /btw slash command inside Project Main Chat spawns a separate sub-thread cleanly
	handled, fb := e.s.TryHandleProjectCoordinatorCommand(p.ID, "/btw Brainstorm YouTube video thumbnails")
	if !handled || !strings.Contains(fb, "Brainstorm YouTube") {
		t.Fatalf("expected /btw handled, got handled=%v fb=%q", handled, fb)
	}
	var btwID string
	for id, th := range e.s.GetClaudeProjectConfig(p.ID).Threads {
		if strings.Contains(th.Title, "Brainstorm YouTube") {
			btwID = id
			break
		}
	}
	if btwID == "" {
		t.Fatal("/btw did not register a separate project thread")
	}
	awaitStart(btwID)

	// 4. Resolve th1 -> moves out of active list into Resolved
	_, err = e.s.SetProjectThreadStatus(context.Background(), mcpserver.ProjectThreadStatusRequest{
		ProjectID: p.ID,
		SessionID: th1.SessionID,
		Status:    ProjThreadResolved,
	})
	if err != nil {
		t.Fatalf("SetProjectThreadStatus resolved: %v", err)
	}
	listAfter, _ := e.s.ListProjectThreads(context.Background(), coord.ID, p.ID, true)
	if len(listAfter.Resolved) != 1 || listAfter.Resolved[0].SessionID != th1.SessionID {
		t.Fatalf("expected th1 in Resolved bucket, got %+v", listAfter)
	}
}

func TestClaudeProjectCockpitUIAndIMChannelBridge(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	p, err := e.s.mem.CreateProjectSpace("linkedin-ops", "LinkedIn 增长专栏", "general", "每周深度行业帖编排")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}

	// Spawn one waiting sub-thread so Needs You & Threads board both render it
	th, err := e.s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
		ProjectID: p.ID,
		Title:     "Write post from a16z tweet",
		Prompt:    "Draft LinkedIn post with opt-in angle.",
		Target:    ProjTargetLocal,
	})
	if err != nil {
		t.Fatalf("SpawnProjectThread: %v", err)
	}
	_, _ = e.s.SetProjectThreadStatus(context.Background(), mcpserver.ProjectThreadStatusRequest{
		ProjectID:  p.ID,
		SessionID:  th.SessionID,
		Status:     ProjThreadWaiting,
		WaitReason: "初稿已完成，回复 approve 发布",
	})

	// Clicking project card on Projects view opens Claude Project Dual-Pane Cockpit!
	e.s.consoleSwitchView(cViewProjects)
	settle(ct)
	if err := ct.Click("LinkedIn 增长专栏"); err != nil {
		t.Fatalf("click project card: %v", err)
	}
	settle(ct)

	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"项目助手",
		"🔒 本机私密",
		"等你决定 (1)",
		"等你决定 · 1",
		"Write post from a16z tweet",
		"拆解执行计划",
	} {
		if !strings.Contains(txt, want) {
			t.Fatalf("Claude Project Cockpit missing %q; got: %s", want, txt)
		}
	}

	// Drill down into the task right inside the Right Pane
	if err := ct.Click("去处理 →"); err != nil {
		t.Fatalf("click Needs You review: %v", err)
	}
	settle(ct)
	drillTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(drillTxt, "← 任务") || !strings.Contains(drillTxt, "批准继续") {
		t.Fatalf("expected in-place sub-thread drill-down, got: %s", drillTxt)
	}

	// Open Project Settings modal via ⋯ menu & switch to Environment tab
	if err := ct.Click("更多操作"); err != nil {
		t.Fatalf("open more menu: %v", err)
	}
	settle(ct)
	if err := ct.Click("项目设置"); err != nil {
		t.Fatalf("open project settings: %v", err)
	}
	settle(ct)
	if err := ct.Click("运行环境"); err != nil {
		t.Fatalf("switch to Environment settings tab: %v", err)
	}
	settle(ct)
	envTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"关联代码仓库", "环境变量与密钥", "免询问受信本地目录"} {
		if !strings.Contains(envTxt, want) {
			t.Fatalf("Environment settings missing %q; got: %s", want, envTxt)
		}
	}

	// Verify Mobile IM Channel Bridge (/use -> /threads -> /resolve #1 -> /unbind)
	var replies []string
	replyFn := func(r string) { replies = append(replies, r) }

	if !e.s.RouteChannelMessageToClaudeProject("telegram", "998877", "nate", "/use LinkedIn", replyFn) {
		t.Fatalf("expected /use handled")
	}
	if len(replies) == 0 || !strings.Contains(replies[len(replies)-1], "LinkedIn 增长专栏") {
		t.Fatalf("unexpected /use reply: %v", replies)
	}
	if !e.s.RouteChannelMessageToClaudeProject("telegram", "998877", "nate", "/threads", replyFn) {
		t.Fatalf("expected /threads handled")
	}
	if !strings.Contains(replies[len(replies)-1], "#1") || !strings.Contains(replies[len(replies)-1], "Write post from a16z tweet") {
		t.Fatalf("unexpected /threads reply: %s", replies[len(replies)-1])
	}
	if !e.s.RouteChannelMessageToClaudeProject("telegram", "998877", "nate", "/resolve #1", replyFn) {
		t.Fatalf("expected /resolve #1 handled")
	}
	if !strings.Contains(replies[len(replies)-1], "已结项") {
		t.Fatalf("unexpected /resolve reply: %s", replies[len(replies)-1])
	}
	if !e.s.RouteChannelMessageToClaudeProject("telegram", "998877", "nate", "/unbind", replyFn) {
		t.Fatalf("expected /unbind handled")
	}
}
