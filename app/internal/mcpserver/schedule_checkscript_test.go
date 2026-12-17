package mcpserver

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/imbridge"
	"agentlite/internal/memory"
	"agentlite/internal/scriptcheck"
	"agentlite/internal/store"
)

func connectMCPServer(t *testing.T, srv *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "checkscript-test"}, nil)
	cs, err := c.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestScheduleManage_CheckScriptConfirmGateDryRunAndRemoteIMBlock(t *testing.T) {
	base := t.TempDir()
	stDir, _ := store.Open(filepath.Join(base, "data"))
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	d, err := apps.Open(stDir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	mem := memory.Open(filepath.Join(base, "workspace"))
	stateDB, err := scriptcheck.OpenStateStore(filepath.Join(base, "data", "scriptcheck_state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer stateDB.Close()

	ui := &fakeUI{}
	s := New(d, capability.New(), ui)
	s.SetMemoryStore(mem)
	s.SetScriptCheckStateStore(stateDB)

	studioCS := connectMCPServer(t, s.StudioMCP())
	workerCS := connectMCPServer(t, s.WorkerMCP())

	scriptCode := `
		const items = tools.todo_list();
		state.set("last_count", items.length);
		return { wake: items.length > 0, prompt: "Open todos: " + items.length, tier: "AMBIENT" };
	`

	// 1. User rejects desktop Confirm -> schedule is NOT created.
	ui.answer = func(ConfirmRequest) bool { return false }
	txt, isErr := call(t, studioCS, "schedule_manage", map[string]any{
		"action":           "create",
		"title":            "Todo Watch",
		"kind":             "interval",
		"interval_seconds": 300,
		"mode":             "check_script",
		"check_script":     scriptCode,
	})
	if isErr || txt != "rejected by user" {
		t.Fatalf("expected clean rejection, got isErr=%v txt=%q", isErr, txt)
	}
	if len(d.Schedules.List(true)) != 0 {
		t.Fatalf("schedule must not be persisted when Confirm is rejected")
	}
	if len(ui.asked) != 1 {
		t.Fatalf("expected 1 Confirm card, got %d", len(ui.asked))
	}
	joinedConfirm := strings.Join(ui.asked[0].Items, "\n")
	if !strings.Contains(joinedConfirm, "tools.todo_list()") || !strings.Contains(joinedConfirm, "last_count") {
		t.Fatalf("Confirm card must show whitelisted tools and script source; got:\n%s", joinedConfirm)
	}

	// 2. User approves desktop Confirm -> check_script schedule is created.
	ui.answer = func(ConfirmRequest) bool { return true }
	txt, isErr = call(t, studioCS, "schedule_manage", map[string]any{
		"action":            "create",
		"title":             "Todo Watch",
		"kind":              "interval",
		"interval_seconds":  300,
		"mode":              "check_script",
		"check_script":      scriptCode,
		"script_timeout_ms": 12000,
	})
	if isErr || !strings.Contains(txt, "mode=check_script") {
		t.Fatalf("create check_script failed: isErr=%v txt=%q", isErr, txt)
	}
	list := d.Schedules.List(true)
	if len(list) != 1 || list[0].EffectiveMode() != apps.ScheduleModeCheckScript || list[0].ScriptTimeoutMs != 12000 {
		t.Fatalf("unexpected created schedule: %+v", list)
	}
	schedID := list[0].ID

	// 3. Edit/update check_script ALSO triggers Confirm card.
	beforeAsks := len(ui.asked)
	updatedScript := `state.set("last_count", 99); return { wake: true, prompt: "Updated check" };`
	txt, isErr = call(t, studioCS, "schedule_manage", map[string]any{
		"action":       "update",
		"id":           schedID,
		"check_script": updatedScript,
	})
	if isErr || len(ui.asked) != beforeAsks+1 {
		t.Fatalf("expected update to trigger Confirm card: isErr=%v txt=%q asks=%d", isErr, txt, len(ui.asked))
	}

	// 4. test_script dry-run triggers Confirm, returns proposed StateDiff + Wake preview, and NEVER writes SQLite!
	_, _, _ = d.Todos.Add(apps.NewTodo{Title: "Verify dry-run"})
	txt, isErr = call(t, studioCS, "schedule_manage", map[string]any{
		"action":       "test_script",
		"id":           schedID,
		"check_script": scriptCode,
	})
	if isErr || !strings.Contains(txt, "wake=true") || !strings.Contains(txt, "last_count") {
		t.Fatalf("test_script dry-run unexpected: isErr=%v txt=%q", isErr, txt)
	}
	if persisted, _ := stateDB.LoadScheduleState(schedID); len(persisted) != 0 {
		t.Fatalf("test_script dry-run must never persist state, got %#v", persisted)
	}

	// 5. Background WorkerMCP cannot create, update, or test_script.
	for _, act := range []string{"create", "update", "test_script"} {
		wTxt, wErr := call(t, workerCS, "schedule_manage", map[string]any{
			"action":           act,
			"id":               schedID,
			"title":            "Worker Escape",
			"kind":             "interval",
			"interval_seconds": 60,
			"mode":             "check_script",
			"check_script":     `return { wake: false };`,
		})
		if !wErr {
			t.Fatalf("WorkerMCP schedule_manage(%s) must be blocked, got %q", act, wTxt)
		}
	}

	// 6. Headless / non-desktop server (UI == nil) cannot bypass confirmation.
	headlessSrv := New(d, capability.New(), nil)
	headlessCS := connectMCPServer(t, headlessSrv.StudioMCP())
	for _, act := range []string{"create", "update", "test_script"} {
		hTxt, hErr := call(t, headlessCS, "schedule_manage", map[string]any{
			"action":           act,
			"id":               schedID,
			"title":            "Unattended Bypass",
			"kind":             "interval",
			"interval_seconds": 60,
			"mode":             "check_script",
			"check_script":     `return { wake: false };`,
		})
		if !hErr || !strings.Contains(hTxt, "confirmation") {
			t.Fatalf("headless (UI==nil) schedule_manage(%s) must fail closed, got isErr=%v txt=%q", act, hErr, hTxt)
		}
	}

	// 7. Remote IM bridge contexts (Feishu & Telegram) are strictly blocked even when UI is wired and auto-approves!
	for _, origin := range []string{"feishu", "telegram"} {
		s.SetInvocationResolver(func(context.Context) Invocation {
			return Invocation{SessionID: "main", Principal: origin, RemoteOrigin: origin}
		})
		for _, act := range []string{"create", "update", "test_script"} {
			rTxt, rErr := call(t, studioCS, "schedule_manage", map[string]any{
				"action":           act,
				"id":               schedID,
				"title":            "Remote IM Bypass",
				"kind":             "interval",
				"interval_seconds": 60,
				"mode":             "check_script",
				"check_script":     `return { wake: false };`,
			})
			if !rErr || !strings.Contains(strings.ToLower(rTxt), "remote") {
				t.Fatalf("remote %s schedule_manage(%s) must be blocked, got isErr=%v txt=%q", origin, act, rErr, rTxt)
			}
		}
	}

	// Direct guard call with imbridge.WithRemoteOrigin(ctx, "feishu"|"telegram") also blocks.
	s.SetInvocationResolver(nil)
	for _, imCtx := range []context.Context{
		(imbridge.InboundMessage{Text: "hi"}).Context(context.Background()),
		(imbridge.TelegramInboundMessage{Text: "hi"}).Context(context.Background()),
	} {
		approved, guardErr := s.guardAndConfirmCheckScript(imCtx, "Approve?", "Approve", "Remote", `return null;`, 15000, false)
		if approved || !strings.Contains(strings.ToLower(guardErr), "remote") {
			t.Fatalf("expected imbridge remote context to block check_script, got approved=%v err=%q", approved, guardErr)
		}
	}
}
