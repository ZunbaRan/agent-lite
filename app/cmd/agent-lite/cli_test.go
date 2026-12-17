package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"agentlite/internal/apps"
	"agentlite/internal/control"
	"agentlite/internal/memory"
)

func runCLI(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return stdout.String(), stderr.String(), code
}

func TestCLIHeadlessE2E(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("AGENT_LITE_FAKE", "1")
	t.Setenv("AGENT_LITE_DATA", dataDir)

	// 1. Status with --json & --headless
	out, errOut, code := runCLI(t, "status", "--headless", "--json")
	if code != 0 {
		t.Fatalf("status failed (%d): %s %s", code, out, errOut)
	}
	var st control.StatusResponse
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("decode status json: %v\n%s", err, out)
	}
	if st.Mode != "headless" || st.DataDir != dataDir {
		t.Fatalf("unexpected status: %+v", st)
	}

	// 2. Todos CRUD
	out, _, code = runCLI(t, "--headless", "--json", "todo", "add", "--priority", "high", "Buy coffee beans")
	if code != 0 {
		t.Fatalf("todo add failed: %s", out)
	}
	var td apps.Todo
	if err := json.Unmarshal([]byte(out), &td); err != nil || td.ID == "" {
		t.Fatalf("decode todo: %v (%s)", err, out)
	}
	out, _, code = runCLI(t, "todo", "list", "--headless", "--json")
	if code != 0 || !strings.Contains(out, "Buy coffee beans") {
		t.Fatalf("todo list failed: %d %s", code, out)
	}
	out, _, code = runCLI(t, "todo", "toggle", td.ID, "--headless", "--json")
	if code != 0 || !strings.Contains(out, `"done": true`) {
		t.Fatalf("todo toggle failed: %d %s", code, out)
	}

	// 3. Notes CRUD
	out, _, code = runCLI(t, "--headless", "--json", "note", "add", "--title", "Standup", "All tests green")
	if code != 0 || !strings.Contains(out, "Standup") {
		t.Fatalf("note add failed: %d %s", code, out)
	}

	// 4. Projects + Isolation scope + mount
	out, _, code = runCLI(t, "--headless", "--json", "project", "create", "--isolated", "Alpha Deal")
	if code != 0 {
		t.Fatalf("project create failed: %d %s", code, out)
	}
	var proj memory.ProjectMeta
	if err := json.Unmarshal([]byte(out), &proj); err != nil {
		t.Fatalf("decode project: %v", err)
	}
	if proj.Scope != "isolated" {
		t.Fatalf("expected isolated scope, got %q", proj.Scope)
	}
	out, _, code = runCLI(t, "--headless", "--json", "project", "scope", proj.ID, "personal")
	if code != 0 || !strings.Contains(out, `"scope": "personal"`) {
		t.Fatalf("project scope failed: %d %s", code, out)
	}

	// 5. Settings get/set
	out, _, code = runCLI(t, "--headless", "--json", "setting", "set", "language", "en")
	if code != 0 || !strings.Contains(out, `"value": "en"`) {
		t.Fatalf("setting set failed: %d %s", code, out)
	}
	out, _, code = runCLI(t, "--headless", "--json", "setting", "get", "lang")
	if code != 0 || !strings.Contains(out, `"value": "en"`) {
		t.Fatalf("setting get alias failed: %d %s", code, out)
	}

	// 6. Quick eval
	out, _, code = runCLI(t, "--headless", "--json", "quick", "24 * 60")
	if code != 0 || !strings.Contains(out, `"copy": "1440"`) {
		t.Fatalf("quick failed: %d %s", code, out)
	}

	// 7. Memory profile + search
	out, _, code = runCLI(t, "--headless", "--json", "memory", "profile", "set", "# Profile\n- Likes espresso")
	if code != 0 {
		t.Fatalf("memory profile set failed: %d %s", code, out)
	}
	out, _, code = runCLI(t, "--headless", "--json", "memory", "search", "espresso")
	if code != 0 || !strings.Contains(out, "espresso") {
		t.Fatalf("memory search failed: %d %s", code, out)
	}

	// 8. Reminders, timers, schedules, inbox, clips, ideas, artifacts, skills, card arrange
	out, errOut, code = runCLI(t, "--headless", "--json", "reminder", "add", "--at", "30m", "Take a break")
	if code != 0 || !strings.Contains(out, "Take a break") {
		t.Fatalf("reminder add failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "timer", "start", "--label", "Focus", "15m")
	if code != 0 || !strings.Contains(out, "Focus") {
		t.Fatalf("timer start failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "schedule", "add", "--cron", "0 9 * * *", "--name", "Morning Check", "Summarize today")
	if code != 0 || !strings.Contains(out, "Morning Check") {
		t.Fatalf("schedule add failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "inbox", "add", "--kind", "triage", "Review Q4 memo")
	if code != 0 || !strings.Contains(out, "Review Q4 memo") {
		t.Fatalf("inbox add failed (%d): %s %s", code, out, errOut)
	}
	var ibx apps.InboxItem
	if err := json.Unmarshal([]byte(out), &ibx); err != nil || ibx.ID == "" {
		t.Fatalf("decode inbox item: %v", err)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "inbox", "resolve", "--resolution", "Reviewed", ibx.ID)
	if code != 0 || !strings.Contains(out, `"status": "done"`) {
		t.Fatalf("inbox resolve failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "clip", "add", "https://example.com/spec")
	if code != 0 || !strings.Contains(out, "example.com/spec") {
		t.Fatalf("clip add failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "surface", "list")
	if code != 0 || !strings.Contains(out, "setting:auto-approve-local") {
		t.Fatalf("surface list failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "session", "new", "--kind", "side", "Research")
	if code != 0 || !strings.Contains(out, "Research") {
		t.Fatalf("session new failed (%d): %s %s", code, out, errOut)
	}
	var newSess control.SessionSummary
	if err := json.Unmarshal([]byte(out), &newSess); err != nil || newSess.ID == "" {
		t.Fatalf("decode session: %v", err)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "session", "stats", newSess.ID)
	if code != 0 || !strings.Contains(out, newSess.ID) {
		t.Fatalf("session stats failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "compact", "--session", newSess.ID)
	if code != 0 || !strings.Contains(out, `"started": true`) {
		t.Fatalf("compact failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "memory", "rules")
	if code != 0 || !strings.Contains(out, "global-mandatory") {
		t.Fatalf("memory rules failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "card", "arrange", "stack")
	if code != 0 || !strings.Contains(out, `"arrange": "stack"`) {
		t.Fatalf("card arrange failed (%d): %s %s", code, out, errOut)
	}

	// 9. Chat send under AGENT_LITE_FAKE=1 (sync + streaming)
	out, _, code = runCLI(t, "--headless", "--json", "chat", "send", "hello headless cli")
	if code != 0 || !strings.Contains(out, "hello headless cli") {
		t.Fatalf("chat send failed: %d %s", code, out)
	}
	out, _, code = runCLI(t, "--headless", "chat", "send", "--stream", "stream test")
	if code != 0 || !strings.Contains(out, "stream test") {
		t.Fatalf("chat send --stream failed: %d %s", code, out)
	}

	// 10. --live fails cleanly when no desktop server is listening
	_, _, code = runCLI(t, "--live", "--data", dataDir, "--json", "status")
	if code == 0 {
		t.Fatalf("expected --live to fail when no socket is running")
	}
}

func TestCLILiveUnixSocketTransport(t *testing.T) {
	dataDir := t.TempDir()
	sockPath := control.DefaultSocketPath(dataDir)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	h, err := control.NewHeadless(control.HeadlessOptions{DataDir: dataDir, Isolated: true, FakeAgent: true})
	if err != nil {
		t.Fatalf("NewHeadless: %v", err)
	}
	defer h.Close()

	srv, err := control.StartServer(sockPath, h)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()

	out, errOut, code := runCLI(t, "--live", "--socket", sockPath, "--json", "status")
	if code != 0 {
		t.Fatalf("live status failed (%d): %s %s", code, out, errOut)
	}
	var st control.StatusResponse
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.Version != control.AppVersion {
		t.Fatalf("version = %q, want %q", st.Version, control.AppVersion)
	}
}

func TestCLITrailingFlagsAndActiveSurfaces(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("AGENT_LITE_FAKE", "1")
	t.Setenv("AGENT_LITE_DATA", dataDir)

	// Flags AFTER positional arguments must be parsed cleanly.
	out, errOut, code := runCLI(t, "--headless", "project", "create", "CLI 隔离项目", "--scope", "isolated", "--json")
	if code != 0 {
		t.Fatalf("project create trailing flags failed (%d): %s %s", code, out, errOut)
	}
	var proj memory.ProjectMeta
	if err := json.Unmarshal([]byte(out), &proj); err != nil {
		t.Fatalf("decode project: %v\n%s", err, out)
	}
	if proj.Title != "CLI 隔离项目" || proj.Scope != "isolated" {
		t.Fatalf("got title=%q scope=%q, want title=%q scope=%q", proj.Title, proj.Scope, "CLI 隔离项目", "isolated")
	}

	out, errOut, code = runCLI(t, "--headless", "todo", "add", "Review contract", "--priority", "high", "--json")
	if code != 0 {
		t.Fatalf("todo add trailing flags failed (%d): %s %s", code, out, errOut)
	}
	var td apps.Todo
	if err := json.Unmarshal([]byte(out), &td); err != nil {
		t.Fatalf("decode todo: %v\n%s", err, out)
	}
	if td.Title != "Review contract" || td.Priority != "high" {
		t.Fatalf("got todo title=%q priority=%q", td.Title, td.Priority)
	}

	out, errOut, code = runCLI(t, "--headless", "surface", "list", "--active", "--json")
	if code != 0 || !strings.Contains(out, `"torn_out"`) {
		t.Fatalf("surface list --active failed (%d): %s %s", code, out, errOut)
	}

	out, errOut, code = runCLI(t, "--headless", "logs", "--path", "--json")
	if code != 0 || !strings.Contains(out, "agent-lite.log") || !strings.Contains(out, "crash.log") {
		t.Fatalf("logs --path failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "logs", "--tail", "10", "--json")
	if code != 0 || !strings.Contains(out, `"path"`) {
		t.Fatalf("logs --tail failed (%d): %s %s", code, out, errOut)
	}
}

func TestCLIScheduleCheckScriptAddTestAndList(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("AGENT_LITE_FAKE", "1")
	t.Setenv("AGENT_LITE_DATA", dataDir)

	_, _, _ = runCLI(t, "--headless", "todo", "add", "Monitor CLI release")

	script := `const tds = tools.todo_list(); state.set("n", tds.length); return { wake: true, prompt: "Found " + tds.length, tier: "PUSH" };`
	out, errOut, code := runCLI(t, "--headless", "--json", "schedule", "add",
		"--name", "CLI Check Script",
		"--interval", "5m",
		"--mode", "check_script",
		"--script", script,
		"--timeout-ms", "12000",
	)
	if code != 0 {
		t.Fatalf("schedule add check_script failed (%d): %s %s", code, out, errOut)
	}
	var created apps.ScheduledTask
	if err := json.Unmarshal([]byte(out), &created); err != nil {
		t.Fatalf("decode created schedule: %v\n%s", err, out)
	}
	if created.EffectiveMode() != apps.ScheduleModeCheckScript || created.ScriptTimeoutMs != 12000 {
		t.Fatalf("unexpected CLI check_script schedule: %+v", created)
	}

	out, errOut, code = runCLI(t, "--headless", "--json", "schedule", "test", "--id", created.ID)
	if code != 0 {
		t.Fatalf("schedule test failed (%d): %s %s", code, out, errOut)
	}
	var testRes control.TestScheduleScriptResponse
	if err := json.Unmarshal([]byte(out), &testRes); err != nil {
		t.Fatalf("decode test response: %v\n%s", err, out)
	}
	if !testRes.DryRun || !testRes.Wake || testRes.Tier != "PUSH" || testRes.Prompt != "Found 1" {
		t.Fatalf("unexpected CLI schedule test response: %+v", testRes)
	}

	listOut, errOut, code := runCLI(t, "--headless", "schedule", "list")
	if code != 0 || !strings.Contains(listOut, "[check_script checked=0 woke=0]") {
		t.Fatalf("schedule list missing check_script telemetry (%d): %s %s", code, listOut, errOut)
	}
}

func TestCLIMultiBotIdentityGroupsAndCoordParity(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("AGENT_LITE_FAKE", "1")
	t.Setenv("AGENT_LITE_DATA", dataDir)

	// 1. identity get (defaults to machine name) -> set custom -> set --clear (reverts to machine name)
	out, errOut, code := runCLI(t, "--headless", "identity", "get", "--json")
	if code != 0 {
		t.Fatalf("identity get failed (%d): %s %s", code, out, errOut)
	}
	var idResp control.IdentityResponse
	if err := json.Unmarshal([]byte(out), &idResp); err != nil || !idResp.UsingMachine || idResp.EffectiveName == "" {
		t.Fatalf("unexpected initial identity: %+v err=%v", idResp, err)
	}
	out, errOut, code = runCLI(t, "--headless", "identity", "set", "领航总管", "--json")
	if code != 0 || !strings.Contains(out, `"effective_name": "领航总管"`) {
		t.Fatalf("identity set failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "identity", "set", "--clear", "--json")
	if code != 0 || !strings.Contains(out, `"using_machine": true`) {
		t.Fatalf("identity set --clear failed (%d): %s %s", code, out, errOut)
	}

	// 2. bot create / list / update / stop / delete
	out, errOut, code = runCLI(t, "--headless", "bot", "create", "安全审计员", "--handle", "sec_bot", "--role", "Seatbelt & security review", "--mcp", "github=always", "--skill", "audit=catalog", "--json")
	if code != 0 {
		t.Fatalf("bot create failed (%d): %s %s", code, out, errOut)
	}
	var created struct {
		ID     string `json:"id"`
		Handle string `json:"handle"`
	}
	_ = json.Unmarshal([]byte(out), &created)
	if created.ID == "" || created.Handle != "sec_bot" {
		t.Fatalf("unexpected created bot: %s", out)
	}

	out, errOut, code = runCLI(t, "--headless", "bot", "update", "@sec_bot", "--role", "Updated SecOps role", "--json")
	if code != 0 || !strings.Contains(out, "Updated SecOps role") {
		t.Fatalf("bot update failed (%d): %s %s", code, out, errOut)
	}

	out, errOut, code = runCLI(t, "--headless", "bot", "list", "--json")
	if code != 0 || !strings.Contains(out, "sec_bot") {
		t.Fatalf("bot list failed (%d): %s %s", code, out, errOut)
	}

	// 3. group create / invite / post (visible zero-echo vs user invite) / remove / list
	out, errOut, code = runCLI(t, "--headless", "group", "create", "发布评审群", "--mode", "admin", "--members", "main", "--json")
	if code != 0 {
		t.Fatalf("group create failed (%d): %s %s", code, out, errOut)
	}
	var grp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(out), &grp)

	out, errOut, code = runCLI(t, "--headless", "group", "invite", grp.ID, "@sec_bot", "--json")
	if code != 0 || !strings.Contains(out, created.ID) {
		t.Fatalf("group invite failed (%d): %s %s", code, out, errOut)
	}

	out, errOut, code = runCLI(t, "--headless", "group", "post", grp.ID, "请 @sec_bot 同步结论", "--from", "main", "--intent", "visible", "--json")
	if code != 0 || strings.Contains(out, `"wake_targets": [`) {
		t.Fatalf("group post visible must have 0 wakeups (%d): %s %s", code, out, errOut)
	}

	out, errOut, code = runCLI(t, "--headless", "group", "remove", grp.ID, "@sec_bot", "--json")
	if code != 0 {
		t.Fatalf("group remove failed (%d): %s %s", code, out, errOut)
	}

	// 4. coord status / waits & bot stop / delete
	out, errOut, code = runCLI(t, "--headless", "coord", "status", "--json")
	if code != 0 || !strings.Contains(out, `"active_works"`) {
		t.Fatalf("coord status failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "coord", "waits", "--json")
	if code != 0 || !strings.Contains(out, `"count"`) {
		t.Fatalf("coord waits failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "bot", "stop", created.ID, "--json")
	if code != 0 || !strings.Contains(out, `"stopped": true`) {
		t.Fatalf("bot stop failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "bot", "delete", created.ID, "--json")
	if code != 0 || !strings.Contains(out, `"deleted": true`) {
		t.Fatalf("bot delete failed (%d): %s %s", code, out, errOut)
	}
}
