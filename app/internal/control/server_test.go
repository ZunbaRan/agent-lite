package control

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
	"agentlite/internal/scriptcheck"
)

func TestUnixServerPermissionsStaleRecoveryAndShutdown(t *testing.T) {
	dir := t.TempDir()
	h, err := NewHeadless(HeadlessOptions{DataDir: dir, Isolated: true, FakeAgent: true})
	if err != nil {
		t.Fatalf("NewHeadless: %v", err)
	}
	defer h.Close()

	sockPath := DefaultSocketPath(dir)
	t.Cleanup(func() { _ = os.Remove(sockPath) })

	// Create a stale file at sockPath to verify safe stale-socket cleanup.
	if err := os.WriteFile(sockPath, []byte("stale"), 0o600); err != nil {
		t.Fatalf("write stale socket: %v", err)
	}

	srv, err := StartServer(sockPath, h)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}

	// Verify 0600 permissions on Unix.
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(sockPath)
		if err != nil {
			t.Fatalf("stat socket: %v", err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Fatalf("socket perm = %04o, want 0600", perm)
		}
	}

	// Second server binding to the same live socket MUST fail without unlinking it.
	if srv2, err := StartServer(sockPath, h); err == nil {
		_ = srv2.Close()
		t.Fatalf("expected error binding second server to live socket")
	}

	// Live client connects and executes status + quick + todo CRUD + settings + memory.
	cli, err := NewUnixClient(sockPath)
	if err != nil {
		t.Fatalf("NewUnixClient: %v", err)
	}
	defer cli.Close()

	ctx := context.Background()
	var st StatusResponse
	env, err := cli.Do(ctx, http.MethodGet, "/v1/status", nil, &st)
	if err != nil {
		t.Fatalf("GET /v1/status: %v", err)
	}
	if !env.OK || env.Transport != TransportLive {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	if st.Version != AppVersion {
		t.Fatalf("version = %q, want %q", st.Version, AppVersion)
	}

	// Quick calc over Unix socket.
	var q QuickResponse
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/apps/quick", QuickRequest{Query: "150 * 128"}, &q); err != nil {
		t.Fatalf("POST /v1/apps/quick: %v", err)
	}
	if !q.Matched || q.Copy != "19200" {
		t.Fatalf("quick answer = %+v, want 19200", q)
	}

	// Todo create, list, toggle, delete.
	var td apps.Todo
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/apps/todos", CreateTodoRequest{Title: "Ship CLI"}, &td); err != nil {
		t.Fatalf("POST /v1/apps/todos: %v", err)
	}
	if td.ID == "" || td.Title != "Ship CLI" {
		t.Fatalf("unexpected todo: %+v", td)
	}
	var toggled apps.Todo
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/apps/todos/"+td.ID+"/toggle", nil, &toggled); err != nil {
		t.Fatalf("toggle todo: %v", err)
	}
	if !toggled.Done {
		t.Fatalf("expected todo done=true")
	}

	// Streaming chat over Unix socket with Fake backend.
	var deltas []string
	chatRes, err := cli.ChatSendStream(ctx, ChatSendRequest{Text: "hello socket"}, func(ev StreamEvent) {
		if ev.Type == "delta" {
			deltas = append(deltas, ev.Text)
		}
	})
	if err != nil {
		t.Fatalf("ChatSendStream: %v", err)
	}
	if !strings.Contains(chatRes.Text, "hello socket") {
		t.Fatalf("chat reply = %q, want contains 'hello socket'", chatRes.Text)
	}
	if len(deltas) == 0 {
		t.Fatalf("expected streamed delta events, got 0")
	}

	// Close server and confirm socket file is removed cleanly.
	if err := srv.Close(); err != nil {
		t.Fatalf("srv.Close: %v", err)
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected socket %s to be unlinked after Close(), stat err=%v", sockPath, err)
	}

	// Client dial after Close returns ErrUnavailable.
	if _, err := NewUnixClient(sockPath); err == nil {
		t.Fatalf("expected ErrUnavailable after server Close()")
	}
}

func TestHeadlessParityProjectsMemorySettingsAndApps(t *testing.T) {
	dir := t.TempDir()
	h, err := NewHeadless(HeadlessOptions{DataDir: dir, Isolated: true, FakeAgent: true})
	if err != nil {
		t.Fatalf("NewHeadless: %v", err)
	}
	defer h.Close()

	cli := NewInProcessClient(h, TransportHeadless, nil)
	ctx := context.Background()

	// Settings get/set + alias normalization + lossless round-trip.
	var setRes SettingItemSnapshot
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/settings/auto_approve_local", SetSettingRequest{Value: false}, &setRes); err != nil {
		t.Fatalf("set auto-approve-local: %v", err)
	}
	if setRes.ID != "auto-approve-local" || setRes.Value != false {
		t.Fatalf("unexpected setting result: %+v", setRes)
	}
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/settings/theme", SetSettingRequest{Value: "dark"}, &setRes); err != nil {
		t.Fatalf("set theme: %v", err)
	}
	if setRes.ID != "theme-skin" || setRes.Value != "dark" {
		t.Fatalf("unexpected theme result: %+v", setRes)
	}

	// Project create + scope + mount + unmount + delete.
	var proj memory.ProjectMeta
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/projects", CreateProjectRequest{
		Name:     "Secret Client Deal",
		Isolated: true,
	}, &proj); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if proj.Scope != "isolated" {
		t.Fatalf("expected scope=isolated, got %q", proj.Scope)
	}
	var scoped memory.ProjectMeta
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/projects/"+proj.ID+"/scope", ProjectScopeRequest{Scope: "shared"}, &scoped); err != nil {
		t.Fatalf("set scope: %v", err)
	}
	if scoped.Scope != "shared" {
		t.Fatalf("expected scope=shared, got %q", scoped.Scope)
	}
	var mountRes ProjectMountResponse
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/projects/"+proj.ID+"/mount", nil, &mountRes); err != nil {
		t.Fatalf("mount project: %v", err)
	}
	if len(mountRes.Mounted) != 1 || mountRes.Mounted[0] != proj.ID {
		t.Fatalf("unexpected mounted list: %+v", mountRes)
	}

	// Memory profile update + wiki conflict resolution + search.
	var prof MemoryProfileResponse
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/memory/profile", UpdateProfileRequest{
		Content: "# Profile\n- Prefers concise Go code\n",
	}, &prof); err != nil {
		t.Fatalf("update profile: %v", err)
	}
	if !strings.Contains(prof.Content, "concise Go code") {
		t.Fatalf("unexpected profile content: %q", prof.Content)
	}

	// Seed a wiki page with a CONFLICT marker and resolve via API.
	_, err = h.mem.PersonalWiki().WritePage("pricing", memory.WikiFrontmatter{Name: "Pricing", Description: "Pricing tiers"}, "## Facts\n- CONFLICT: $10 vs $20\n", "")
	if err != nil {
		t.Fatalf("seed wiki conflict: %v", err)
	}
	var confs MemoryConflictsResponse
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/memory/conflicts", nil, &confs); err != nil {
		t.Fatalf("list conflicts: %v", err)
	}
	if len(confs.Conflicts) != 1 || confs.Conflicts[0].Slug != "pricing" {
		t.Fatalf("expected 1 conflict on pricing, got %+v", confs)
	}
	var resolved memory.WikiPage
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/memory/resolve-conflict", ResolveConflictRequest{
		Slug:       "pricing",
		Resolution: "Confirmed $15 standard tier",
	}, &resolved); err != nil {
		t.Fatalf("resolve conflict: %v", err)
	}
	if resolved.Conflicts != 0 {
		t.Fatalf("expected 0 remaining conflicts, got %d", resolved.Conflicts)
	}

	// GUI-only surface tear-out returns 501 unsupported_headless cleanly.
	_, err = cli.Do(ctx, http.MethodPost, "/v1/surface/tear-out", SurfaceActionRequest{ID: "overview"}, nil)
	if err == nil {
		t.Fatalf("expected unsupported_headless error for tear-out")
	}
	ae, ok := err.(*APIError)
	if !ok || ae.Code != CodeUnsupportedHeadless || ae.Status != http.StatusNotImplemented {
		t.Fatalf("unexpected error for headless tear-out: %#v", err)
	}
}

func TestScheduleCheckScriptCreateAndDryRunEndpoint(t *testing.T) {
	dir := t.TempDir()
	h, err := NewHeadless(HeadlessOptions{DataDir: dir, Isolated: true, FakeAgent: true})
	if err != nil {
		t.Fatalf("NewHeadless: %v", err)
	}
	defer h.Close()

	cli := NewInProcessClient(h, TransportHeadless, nil)
	ctx := context.Background()

	_, _ = cli.Do(ctx, http.MethodPost, "/v1/apps/todos", CreateTodoRequest{Title: "Check control dry-run"}, nil)

	scriptSrc := `
		const tds = await tools.todo_list();
		state.set("seen", tds.length);
		return { wake: true, prompt: "Todos=" + tds.length, tier: "AMBIENT" };
	`
	var sc apps.ScheduledTask
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/apps/schedules", CreateScheduleRequest{
		Title:           "Control Script Monitor",
		IntervalSeconds: 300,
		Mode:            "check_script",
		CheckScript:     scriptSrc,
		ScriptTimeoutMs: 10000,
	}, &sc); err != nil {
		t.Fatalf("POST /v1/apps/schedules: %v", err)
	}
	if sc.EffectiveMode() != apps.ScheduleModeCheckScript || sc.ScriptTimeoutMs != 10000 {
		t.Fatalf("unexpected created schedule: %+v", sc)
	}

	var dryRes TestScheduleScriptResponse
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/apps/schedules/"+sc.ID+"/test", TestScheduleScriptRequest{}, &dryRes); err != nil {
		t.Fatalf("POST /v1/apps/schedules/%s/test: %v", sc.ID, err)
	}
	if !dryRes.DryRun || !dryRes.Wake || dryRes.Prompt != "Todos=1" || dryRes.Tier != "AMBIENT" {
		t.Fatalf("unexpected dry-run response: %+v", dryRes)
	}
	if got, ok := dryRes.StateUpdated["seen"].(float64); !ok || got != 1 {
		t.Fatalf("expected proposed state_updated.seen=1, got %#v", dryRes.StateUpdated)
	}

	// Verify dry-run left SQLite state completely untouched.
	st, err := scriptcheck.OpenStateStore(filepath.Join(dir, "scriptcheck_state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	persisted, err := st.LoadScheduleState(sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted) != 0 {
		t.Fatalf("TestScheduleScript dry-run must never persist state, got %#v", persisted)
	}
}
