package shell

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/theme"
)

// testTeamID has the shape of a server project ID ("t-" and ten characters).
const testTeamID = "t-demoabcdef"

func mustProject(t *testing.T, s *Shell, id, title, kind string) memory.ProjectMeta {
	t.Helper()
	p, err := s.mem.CreateProjectSpace(id, title, kind, "")
	if err != nil {
		t.Fatalf("CreateProjectSpace(%s): %v", id, err)
	}
	return p
}

func TestProjectBuckets(t *testing.T) {
	e, _ := newConsoleViewsTestEnv(t)
	ve := viewsExt(e.s)
	for _, c := range []struct {
		meta memory.ProjectMeta
		want string
	}{
		{memory.ProjectMeta{ID: testTeamID, Kind: "general"}, "team"},
		{memory.ProjectMeta{ID: "a", Scope: "isolated"}, "isolated"},
		{memory.ProjectMeta{ID: "b", Scope: "personal"}, "my"},
		{memory.ProjectMeta{ID: "c", Scope: "shared"}, "my"}, // shared before it was ever published
		{memory.ProjectMeta{ID: "d", Kind: "product-dev"}, "my"},
	} {
		if got := ve.projectBucket(c.meta); got != c.want {
			t.Errorf("projectBucket(%+v) = %q, want %q", c.meta, got, c.want)
		}
	}
}

func TestProjectThreadTargetIsNeverReplaced(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	mine := mustProject(t, e.s, "mine", "Mine", "product-dev")
	vault := mustProject(t, e.s, "vault", "Vault", "product-dev")
	if err := e.s.mem.SetProjectScope(vault.ID, "isolated"); err != nil {
		t.Fatal(err)
	}
	team := mustProject(t, e.s, testTeamID, "Team", "product-dev")

	for _, c := range []struct{ id, target, want string }{
		{mine.ID, ProjTargetCloud, "no server is connected"},
		{vault.ID, ProjTargetCloud, "isolated"},
		{team.ID, ProjTargetCloud, "not connected"},
		{team.ID, ProjTargetAuto, "not connected"},
		{team.ID, "", "not connected"},
	} {
		_, err := e.s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{ProjectID: c.id, Prompt: "work", Target: c.target})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("spawn in %s with target %q: %v; want %q", c.id, c.target, err, c.want)
		}
		if n := len(e.s.GetClaudeProjectConfig(c.id).Threads); n != 0 {
			t.Errorf("a refused spawn left %d threads in %s", n, c.id)
		}
	}
	th, err := e.s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{ProjectID: mine.ID, Prompt: "work"})
	if err != nil || th.Target != ProjTargetLocal {
		t.Fatalf("auto without a server: %+v, %v", th, err)
	}
	// Team projects allow explicit target="local" on this member's own Mac even while offline.
	thTeamLocal, err := e.s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
		ProjectID: team.ID,
		Prompt:    "collect local files for team project",
		Target:    ProjTargetLocal,
	})
	if err != nil || thTeamLocal.Target != ProjTargetLocal {
		t.Fatalf("team project explicit local spawn: %+v, %v", thTeamLocal, err)
	}
}

func TestTeamProjectSupportsHybridCloudAndLocalThreads(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	p := mustProject(t, e.s, testTeamID, "共享发布", "general")

	// ---- The list has a team bucket once there is a team project ----
	e.s.consoleSwitchView(cViewProjects)
	settle(ct)
	if txt := strings.Join(ct.Texts(), " | "); !strings.Contains(txt, "团队项目 (1)") {
		t.Fatalf("no team bucket: %s", txt)
	}

	// ---- Device-local folders and .env secrets work per member without leaking to cloud sessions ----
	tmpLocal := t.TempDir()
	cfg, err := e.s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
		c.ActiveLocalFolder = tmpLocal
		c.DefaultTarget = ProjTargetAuto
		c.Environment.LocalComputerEnabled = true
		c.Environment.TrustedFolders = []string{tmpLocal}
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ActiveLocalFolder != tmpLocal || !cfg.Environment.LocalComputerEnabled || len(cfg.Environment.TrustedFolders) != 1 {
		t.Fatalf("device-local settings were wiped in a team project: %+v", cfg)
	}
	if err := e.s.SetProjectEnvVarsFromDotEnv(p.ID, "LOCAL_ONLY_TOKEN=secret123"); err != nil {
		t.Fatalf("a team project rejected device-local secrets: %v", err)
	}

	// ---- Coordinator runs locally on this member's client so it can orchestrate BOTH cloud and local sub-threads ----
	coord := e.s.EnsureProjectCoordinatorSession(p.ID)
	if coord == nil || isSyncedRec(coord) || e.s.isCloudSession(coord) {
		t.Fatalf("the desktop Lead of a team project should run locally for hybrid orchestration: %+v", coord)
	}
	if e.s.SessionExtraEnv(coord.ID)["LOCAL_ONLY_TOKEN"] != "secret123" {
		t.Fatalf("local Coordinator did not receive device-local env var")
	}

	// A cloud-homed session in the same Team Project must NEVER receive this Mac's secrets or trusted folders!
	cloudRec := SessionRecord{
		ID:           "pthread-cloud-1",
		Kind:         "workbench",
		RelationKind: RelProjectThread,
		Project:      p.ID,
		Home:         control.HomeServer,
		SyncMode:     control.SyncModeServer,
	}
	e.s.sess.records = append(e.s.sess.records, cloudRec)
	if !e.s.isCloudSession(e.s.sessionByID("pthread-cloud-1")) {
		t.Fatal("expected HomeServer thread to be classified as cloud session")
	}
	if got := e.s.SessionExtraEnv("pthread-cloud-1"); len(got) != 0 {
		t.Fatalf("cloud thread leaked this Mac's local secrets: %v", got)
	}
	if roots := e.s.ProjectTrustedRootsForSession("pthread-cloud-1"); len(roots) != 0 {
		t.Fatalf("cloud thread leaked this Mac's trusted folders: %v", roots)
	}

	e.s.console.activeProjectID = p.ID
	e.s.console.projectDetailTab = "cockpit"
	e.s.consoleSwitchView(cViewProjectDetail)
	cpUI(e.s).newThreadOpen = true // after the switch: changing views closes open dialogs
	e.s.invalidate()
	settle(ct)
	check := func(where string, want, not []string) {
		t.Helper()
		txt := strings.Join(ct.Texts(), " | ")
		for _, w := range want {
			if !strings.Contains(txt, w) {
				t.Errorf("%s: missing %q; got: %s", where, w, txt)
			}
		}
		for _, w := range not {
			if strings.Contains(txt, w) {
				t.Errorf("%s: %q must not show; got: %s", where, w, txt)
			}
		}
	}
	check("cockpit",
		[]string{"☁️ 团队项目 · 云端与本机协同", "Cloud", "我的主控 · My Lead", "任务认领板 · Work Claims", "☁️ 云端环境", "💻 此 Mac"},
		[]string{"☁️ 服务端环境（团队项目固定）"})

	cpUI(e.s).newThreadOpen = false
	cpUI(e.s).settingsTab = "environment"
	e.s.openClaudeProjectSettings(p)
	settle(ct)
	check("environment settings",
		[]string{"团队项目支持云端沙箱与本机线程混合派发", "你的电脑 · Your computer", "免询问受信本地目录", "环境变量与密钥"},
		[]string{"团队项目 100% 运行于服务端环境"})
}

func TestMigrateClaudeProjectOnPublish(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	s := e.s
	old := mustProject(t, s, "launch", "Launch", "product-dev")
	_, err := s.UpdateClaudeProjectConfig(old.ID, func(c *ClaudeProjectConfig) {
		c.InitialGoal = "Ship it"
		c.CoordinatorModel, c.ThreadModel, c.ThreadThinking = "deepseek-v4-flash", "deepseek-v4-pro", "high"
		c.AutoMemory = false
		c.ActiveLocalFolder = "/Users/someone/code"
		c.DefaultTarget = ProjTargetLocal
		c.Environment.Name = "prod"
		c.Environment.NetworkAccess = "limited"
		c.Environment.AllowedDomains = []string{"example.com"}
		c.Environment.SetupScript = "make setup"
		c.Environment.TrustedFolders = []string{"/Users/someone/Downloads"}
		c.Environment.Repos = []ClaudeProjectRepo{
			{URL: "https://example.com/r.git", Branch: "main", LocalPath: "/Users/someone/code"},
			{LocalPath: "/Users/someone/other"},
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectEnvVarsFromDotEnv(old.ID, "TOKEN=personal"); err != nil {
		t.Fatal(err)
	}
	coord := s.EnsureProjectCoordinatorSession(old.ID)
	coord.MsgCount = 3
	oldCoordID := coord.ID
	if s.SessionExtraEnv(oldCoordID)["TOKEN"] != "personal" {
		t.Fatal("the project's own Main Chat has no secrets")
	}

	// What a publish does: the directory moves, then the UI follows. Twice,
	// because both the publish button and the syncer's hook call it.
	projects := filepath.Join(s.mem.Root(), "projects")
	if err := os.Rename(filepath.Join(projects, old.ID), filepath.Join(projects, testTeamID)); err != nil {
		t.Fatal(err)
	}
	s.teamRekeyUI(old.ID, testTeamID)
	s.teamRekeyUI(old.ID, testTeamID)

	c := s.GetClaudeProjectConfig(testTeamID)
	if c.InitialGoal != "Ship it" || c.CoordinatorModel != "deepseek-v4-flash" || c.ThreadModel != "deepseek-v4-pro" || c.ThreadThinking != "high" || c.AutoMemory {
		t.Errorf("settings were not carried over: %+v", c)
	}
	env := c.Environment
	if env.Name != "prod" || env.NetworkAccess != "limited" || strings.Join(env.AllowedDomains, ",") != "example.com" || env.SetupScript != "make setup" {
		t.Errorf("environment was not carried over: %+v", env)
	}
	if len(env.Repos) != 2 || env.Repos[0].URL != "https://example.com/r.git" || env.Repos[0].LocalPath != "/Users/someone/code" {
		t.Errorf("repositories: %+v", env.Repos)
	}
	if c.ActiveLocalFolder != "/Users/someone/code" || !env.LocalComputerEnabled {
		t.Errorf("device-local bindings on publishing Mac should remain usable: %+v", c)
	}
	if _, err := os.Stat(filepath.Join(projects, old.ID)); !os.IsNotExist(err) {
		t.Errorf("the old project directory came back: %v", err)
	}

	// The former Main Chat follows to the new ID; secrets stay keyed under oldID unless explicitly saved for newID.
	if got := s.projectIDForSession(oldCoordID); got != testTeamID {
		t.Errorf("projectIDForSession = %q", got)
	}
	if got := s.GetProjectEnvVars(testTeamID); len(got) != 0 {
		t.Errorf("secrets were unexpectedly copied across project IDs: %v", got)
	}
	if th := c.Threads[oldCoordID]; th.Status != ProjThreadResolved {
		t.Errorf("former Main Chat: %+v", th)
	}
	if lead := s.EnsureProjectCoordinatorSession(testTeamID); lead == nil || lead.ID == oldCoordID || isSyncedRec(lead) {
		t.Errorf("new hybrid Lead: %+v", lead)
	}
}

func TestParallelLocalThreadsGetTheirOwnWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	e, _, _, _ := setupRichShell(t)
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		base := []string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}
		if out, err := exec.Command("git", append(base, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "a.txt")
	git("commit", "-q", "-m", "first")

	p := mustProject(t, e.s, "repo-work", "Repo work", "product-dev")
	if _, err := e.s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) { c.ActiveLocalFolder = repo }); err != nil {
		t.Fatal(err)
	}
	spawn := func(title string) mcpserver.ProjectThreadItem {
		t.Helper()
		it, err := e.s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{ProjectID: p.ID, Title: title, Prompt: title, Target: ProjTargetLocal})
		if err != nil {
			t.Fatalf("spawn %s: %v", title, err)
		}
		return it
	}
	one, two, three := spawn("one"), spawn("two"), spawn("three")
	if one.WorkDir != repo {
		t.Errorf("the first thread works in %q, want the checkout itself", one.WorkDir)
	}
	if two.WorkDir == repo || three.WorkDir == repo || two.WorkDir == three.WorkDir {
		t.Errorf("parallel threads share a checkout: %q, %q", two.WorkDir, three.WorkDir)
	}
	for _, it := range []mcpserver.ProjectThreadItem{two, three} {
		rec := e.s.sessionByID(it.SessionID)
		if rec == nil || rec.WorktreePath != it.WorkDir || rec.WorktreeBranch == "" || e.s.ActiveWorkDir(rec) != it.WorkDir {
			t.Errorf("record of %s: %+v", it.Title, rec)
		}
		if _, err := os.Stat(filepath.Join(it.WorkDir, "a.txt")); err != nil {
			t.Errorf("worktree of %s: %v", it.Title, err)
		}
	}

	// Once nobody works in the checkout, it is used again.
	if _, err := e.s.SetProjectThreadStatus(context.Background(), mcpserver.ProjectThreadStatusRequest{ProjectID: p.ID, SessionID: one.SessionID, Status: ProjThreadResolved}); err != nil {
		t.Fatal(err)
	}
	if four := spawn("four"); four.WorkDir != repo {
		t.Errorf("a free checkout was not used: %q", four.WorkDir)
	}
}

func TestMountedChatGetsNoProjectSecrets(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	s := e.s
	p := mustProject(t, s, "secretive", "Secretive", "product-dev")
	trusted := t.TempDir()
	if _, err := s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) { c.Environment.TrustedFolders = []string{trusted} }); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectEnvVarsFromDotEnv(p.ID, "TOKEN=x"); err != nil {
		t.Fatal(err)
	}
	s.startSideChat("Casual", "")
	id := s.activeSessID()
	for _, sess := range []string{id, mainSessionID} {
		if err := s.MountProject(sess, p.ID); err != nil {
			t.Fatalf("MountProject(%s): %v", sess, err)
		}
		if env := s.SessionExtraEnv(sess); env != nil {
			t.Errorf("%s got secrets: %v", sess, env)
		}
		if roots := s.ProjectTrustedRootsForSession(sess); len(roots) != 0 {
			t.Errorf("%s got trusted folders: %v", sess, roots)
		}
		if s.IsProjectTrustedPath(sess, filepath.Join(trusted, "f")) {
			t.Errorf("%s may use a trusted folder", sess)
		}
	}
	coord := s.EnsureProjectCoordinatorSession(p.ID)
	if s.SessionExtraEnv(coord.ID)["TOKEN"] != "x" || len(s.ProjectTrustedRootsForSession(coord.ID)) != 1 {
		t.Error("the project's Main Chat lost its secrets or folders")
	}
}

func TestLocalWorkClaims(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	p := mustProject(t, e.s, "board", "Board", "product-dev")
	ctx := context.Background()
	res, err := e.s.ClaimProjectWork(ctx, mcpserver.ProjectWorkRequest{ProjectID: p.ID, ItemID: "WI-1", Title: "Parser", ThreadID: "th-1", Touches: []string{"parser/"}})
	if err != nil || res.Conflict {
		t.Fatalf("claim: %+v, %v", res, err)
	}
	res, err = e.s.ClaimProjectWork(ctx, mcpserver.ProjectWorkRequest{ProjectID: p.ID, ItemID: "WI-1", ThreadID: "th-2"})
	if err != nil || !res.Conflict || res.HolderThreadID != "th-1" || !strings.HasPrefix(res.Holder, "@") {
		t.Fatalf("second claim: %+v, %v", res, err)
	}
	if got := workClaimsContext(e.s.knownWorkItems(p.ID), time.Now()); !strings.Contains(got, "WI-1") || !strings.Contains(got, "th-1") {
		t.Fatalf("claims in the prompt: %q", got)
	}
	if _, err := e.s.ReleaseProjectWork(ctx, mcpserver.ProjectWorkRequest{ProjectID: p.ID, ItemID: "WI-1", ThreadID: "th-1", NextStatus: project.WorkDone}); err != nil {
		t.Fatal(err)
	}
	list, err := e.s.ListProjectWork(ctx, "", p.ID)
	if err != nil || len(list.Items) != 1 || list.Items[0].Status != project.WorkDone {
		t.Fatalf("board: %+v, %v", list, err)
	}
	if _, err := os.Stat(filepath.Join(e.s.mem.Root(), "projects", p.ID, "_meta", "work_items.json")); err != nil {
		t.Fatal(err)
	}
}

func TestAutoMemoryAppendIsAtomicAndBudgetKeepsNewest(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	p := mustProject(t, e.s, "notes", "Notes", "product-dev")
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := e.s.AppendProjectAutoMemory(p.ID, fmt.Sprintf("note-%02d.", i)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	body := e.s.ReadProjectAutoMemory(p.ID)
	for i := range 40 {
		if want := fmt.Sprintf("note-%02d.", i); strings.Count(body, want) != 1 {
			t.Errorf("%s is in MEMORY.md %d times", want, strings.Count(body, want))
		}
	}

	line := func(day int) string {
		return fmt.Sprintf("- [2026-11-%02d 09:00] entry-%02d %s", day, day, strings.Repeat("x", 120))
	}
	var oldestFirst, newestFirst []string
	for d := 1; d <= 28; d++ {
		oldestFirst = append(oldestFirst, line(d))
		newestFirst = append([]string{line(d)}, newestFirst...)
	}
	head := "# Project Auto-Memory (MEMORY.md)\n\n- [PIN] never post without approval\n"
	for name, lines := range map[string][]string{"local": oldestFirst, "server": newestFirst} {
		got := budgetAutoMemory(head+strings.Join(lines, "\n"), autoMemoryBudget)
		if n := len([]rune(got)); n > autoMemoryBudget {
			t.Errorf("%s: %d runes", name, n)
		}
		for _, want := range []string{"# Project Auto-Memory", "[PIN] never post", "entry-28", "entry-27"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %q was dropped:\n%s", name, want, got)
			}
		}
		if strings.Contains(got, "entry-01") {
			t.Errorf("%s: the oldest entry was kept", name)
		}
	}
}

func TestQuestionMarkIsNotAWait(t *testing.T) {
	for _, reply := range []string{"Done. Anything else?", "已完成，还需要别的吗？"} {
		if waiting, reason := detectWaitOnUserReason(reply, false, ""); waiting {
			t.Errorf("%q waits: %s", reply, reason)
		}
	}
	if waiting, _ := detectWaitOnUserReason("Draft ready. [WAIT_ON_USER: publish it]", false, ""); !waiting {
		t.Error("an explicit wait was missed")
	}
}

func TestStripPersonalRunnerOnFork(t *testing.T) {
	synced := SessionRecord{Home: control.HomeServer, SyncMode: control.SyncModeDevice, BoundDevice: "d-other"}
	StripPersonalRunnerOnFork(&synced)
	if synced.BoundDevice != "" || synced.SyncMode != control.SyncModeServer || synced.Home != control.HomeServer {
		t.Errorf("synced fork: %+v", synced)
	}
	local := SessionRecord{SyncMode: control.SyncModeDevice, BoundDevice: "d-other"}
	StripPersonalRunnerOnFork(&local)
	if local.BoundDevice != "" || local.SyncMode != "" {
		t.Errorf("local fork: %+v", local)
	}
	StripPersonalRunnerOnFork(nil)
}
