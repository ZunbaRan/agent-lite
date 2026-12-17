package scriptcheck

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
	"agentlite/internal/store"
)

func TestSyncAndAsyncAwaitReturnProtocols(t *testing.T) {
	store, err := OpenStateStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	exec := NewExecutor(store)
	tools := HostTools{
		TodoList: func(context.Context) (any, error) {
			return []map[string]any{
				{"id": "td-1", "title": "Review PR #42", "done": false},
			}, nil
		},
	}

	// 1. Null / undefined / { wake: false } -> Wake == false, state commits immediately.
	for _, script := range []string{
		`state.set("boot", 1); return null;`,
		`const items = tools.todo_list(); if (items.length === 1) return undefined;`,
		`const items = await tools.todo_list(); // trailing line comment`,
	} {
		res, err := exec.Run(context.Background(), RunRequest{
			ScheduleID: "sc-sync-async",
			Script:     script,
			Tools:      tools,
		})
		if err != nil {
			t.Fatalf("Run(%q) unexpected error: %v", script, err)
		}
		if res.Wake {
			t.Fatalf("expected Wake=false for %q, got %+v", script, res)
		}
	}

	persisted, err := store.LoadScheduleState("sc-sync-async")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := persisted["boot"].(float64); !ok || got != 1 {
		t.Fatalf("expected boot=1 immediately committed on wake:false, got %#v", persisted)
	}

	// 2. Synchronous + await style returning { wake: true, prompt, tier, completeWatch }
	lastCheck := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	res, err := exec.Run(context.Background(), RunRequest{
		ScheduleID: "sc-sync-async",
		Task: TaskMeta{
			ID:          "sc-sync-async",
			Title:       "PR Watch",
			Kind:        "interval",
			LastCheckAt: lastCheck,
			CheckCount:  4,
			WakeCount:   1,
		},
		Tools: tools,
		Script: `
			const syncTodos = tools.todo_list();
			const asyncTodos = await tools.todo_list();
			const meta = task.info();
			if (syncTodos[0].title !== asyncTodos[0].title) {
				throw new Error("sync vs await mismatch");
			}
			state.set("last_seen", asyncTodos[0].id);
			return {
				wake: true,
				prompt: "[" + meta.title + " #" + meta.checkCount + "] Open todo: " + asyncTodos[0].title,
				tier: "PUSH",
				completeWatch: true
			};
		`,
	})
	if err != nil {
		t.Fatalf("wake run failed: %v", err)
	}
	if !res.Wake || res.Tier != "PUSH" || !res.CompleteWatch || res.ToolCalls != 2 {
		t.Fatalf("unexpected wake result: %+v", res)
	}
	if !strings.Contains(res.Prompt, "[PR Watch #4] Open todo: Review PR #42") {
		t.Fatalf("unexpected prompt: %q", res.Prompt)
	}

	// CRITICAL TRANSACTION INVARIANT: Before CommitState() is called, SQLite MUST NOT have "last_seen"!
	beforeCommit, err := store.LoadScheduleState("sc-sync-async")
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := beforeCommit["last_seen"]; exists {
		t.Fatalf("wake:true state leaked to SQLite before host CommitState() was called: %#v", beforeCommit)
	}

	// Simulate wakeup delivery succeeding -> CommitState() persists cursor.
	if err := res.CommitState(); err != nil {
		t.Fatalf("CommitState: %v", err)
	}
	afterCommit, err := store.LoadScheduleState("sc-sync-async")
	if err != nil {
		t.Fatal(err)
	}
	if afterCommit["last_seen"] != "td-1" {
		t.Fatalf("expected last_seen='td-1' after CommitState(), got %#v", afterCommit)
	}
}

func TestWakeDeliveryFailureCursorRollbackAndDryRun(t *testing.T) {
	store, err := OpenStateStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	exec := NewExecutor(store)
	version := "v1.0.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(version))
	}))
	defer srv.Close()

	script := `
		const body = await tools.web_fetch("` + srv.URL + `");
		const prev = state.get("release");
		if (prev === body) {
			return { wake: false };
		}
		state.set("release", body);
		return { wake: true, prompt: "New release detected: " + body };
	`

	// 1. DryRun: computes StateDiff and WakeResult without persisting cursor.
	dryRes, err := exec.Run(context.Background(), RunRequest{
		ScheduleID: "sc-release",
		Script:     script,
		DryRun:     true,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if !dryRes.Wake || dryRes.StateDiff.Updated["release"] != "v1.0.0" {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	_ = dryRes.CommitState() // must be a no-op in DryRun
	if st, _ := store.LoadScheduleState("sc-release"); len(st) != 0 {
		t.Fatalf("dry-run must never persist state, got %#v", st)
	}

	// 2. Real run #1 where host wakeup delivery FAILS (CommitState is NOT called).
	run1, err := exec.Run(context.Background(), RunRequest{
		ScheduleID: "sc-release",
		Script:     script,
	})
	if err != nil || !run1.Wake {
		t.Fatalf("run1 expected wake=true, got res=%+v err=%v", run1, err)
	}
	// Do NOT call run1.CommitState() -> simulates host wakeup failure!

	// 3. Real run #2 on the exact same v1.0.0 must STILL detect the new release (zero missed alert!).
	run2, err := exec.Run(context.Background(), RunRequest{
		ScheduleID: "sc-release",
		Script:     script,
	})
	if err != nil || !run2.Wake {
		t.Fatalf("expected run2 to re-trigger after un-committed cursor rollback, got res=%+v err=%v", run2, err)
	}
	if err := run2.CommitState(); err != nil {
		t.Fatal(err)
	}

	// 4. Real run #3 on v1.0.0 now sees committed cursor -> Wake=false (0 LLM tokens).
	run3, err := exec.Run(context.Background(), RunRequest{
		ScheduleID: "sc-release",
		Script:     script,
	})
	if err != nil || run3.Wake {
		t.Fatalf("expected run3 Wake=false once cursor committed, got res=%+v err=%v", run3, err)
	}
}

func TestSandboxLockdownTimeoutToolCapPromptCapAndPaths(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "public.md"), []byte("hello sandbox"), 0o644)
	_ = os.WriteFile(filepath.Join(ws, ".env"), []byte("API_SECRET=topsecret"), 0o600)
	_ = os.WriteFile(filepath.Join(ws, "setting.json"), []byte(`{"deepseek_api_key":"sk-123"}`), 0o600)

	exec := NewExecutor(nil)
	tools := HostTools{WorkspaceRoot: ws}

	// 1. Dynamic code execution & forbidden globals are completely blocked.
	forbiddenScripts := []string{
		`return eval("({ wake: true, prompt: 'escaped' })");`,
		`const fn = new Function("return 1"); return { wake: true, prompt: String(fn()) };`,
		`const fn = (() => {}).constructor("return 1"); return { wake: true, prompt: String(fn()) };`,
		`const fn = (async () => {}).constructor("return 1"); await fn();`,
		`tools.bash("whoami");`,
		`tools.write("pwn.txt", "x");`,
		`tools.show_card({ title: "x" });`,
		`fetch("https://example.com");`,
		`process.exit(1);`,
	}
	for _, src := range forbiddenScripts {
		if res, err := exec.Run(context.Background(), RunRequest{Script: src, Tools: tools}); err == nil {
			t.Errorf("expected forbidden script %q to fail, got %+v", src, res)
		}
	}

	// 2. Infinite loop interrupted promptly via vm.Interrupt.
	t0 := time.Now()
	_, err := exec.Run(context.Background(), RunRequest{
		Script:  `while (true) {}`,
		Timeout: 80 * time.Millisecond,
	})
	if err == nil || !errors.Is(err, ErrTimeout) {
		t.Fatalf("expected ErrTimeout on infinite loop, got %v", err)
	}
	if elapsed := time.Since(t0); elapsed > 2*time.Second {
		t.Fatalf("vm.Interrupt took too long (%s) to stop infinite loop", elapsed)
	}

	// 3. MaxToolCalls = 8 enforced even if script wraps calls in try/catch!
	_, err = exec.Run(context.Background(), RunRequest{
		Tools: tools,
		Script: `
			for (let i = 0; i < 12; i++) {
				try { tools.todo_list(); } catch (e) {}
			}
			return { wake: false };
		`,
	})
	if err == nil || !errors.Is(err, ErrToolLimit) {
		t.Fatalf("expected uncatchable ErrToolLimit after 8 tool calls, got %v", err)
	}

	// 4. Sensitive & escaped file reads/globs blocked; valid workspace read succeeds.
	okRes, err := exec.Run(context.Background(), RunRequest{
		Tools:  tools,
		Script: `const txt = tools.read("public.md"); return { wake: true, prompt: txt };`,
	})
	if err != nil || okRes.Prompt != "hello sandbox" {
		t.Fatalf("expected workspace read to succeed, got res=%+v err=%v", okRes, err)
	}
	for _, badPath := range []string{"../etc/passwd", "~/.ssh/id_rsa", ".env", "setting.json"} {
		_, err := exec.Run(context.Background(), RunRequest{
			Tools:  tools,
			Script: `tools.read(` + `"` + badPath + `"` + `); return { wake: false };`,
		})
		if err == nil {
			t.Errorf("expected tools.read(%q) to be blocked by sandbox", badPath)
		}
	}

	// 5. Prompt > 8 KB is safely truncated on a valid UTF-8 rune boundary to <= 8192 bytes.
	bigRes, err := exec.Run(context.Background(), RunRequest{
		Script: `return { wake: true, prompt: "巡检摘要：".repeat(2000) };`,
	})
	if err != nil {
		t.Fatalf("big prompt run failed: %v", err)
	}
	if len(bigRes.Prompt) > MaxPromptBytes || !bigRes.PromptTruncated || !utf8.ValidString(bigRes.Prompt) {
		t.Fatalf("expected valid UTF-8 prompt <= %d B with PromptTruncated=true, got len=%d truncated=%v", MaxPromptBytes, len(bigRes.Prompt), bigRes.PromptTruncated)
	}
}

func TestBuildHostToolsAllWhitelistedReadOnlyAPIs(t *testing.T) {
	base := t.TempDir()
	st, _ := store.Open(filepath.Join(base, "data"))
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	data, err := apps.Open(st, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	mem := memory.Open(filepath.Join(base, "workspace"))
	_, _ = mem.Write("user", "", "# User\n- Focus: zero-token monitors")
	_, _, _ = data.Todos.Add(apps.NewTodo{Title: "Ship Issue #1"})
	_, _, _ = data.Reminders.Set("Standup", now.Add(time.Hour))
	_, _ = data.Calendar.Add(apps.NewCalendarEvent{
		Title:   "Design Review",
		StartAt: now.Add(2 * time.Hour),
		EndAt:   now.Add(3 * time.Hour),
	})
	_ = os.WriteFile(filepath.Join(mem.Root(), "watch.txt"), []byte("price=99"), 0o644)

	ht := BuildHostTools(HostToolsConfig{
		Data:          data,
		Memory:        mem,
		WorkspaceRoot: mem.Root(),
		WebSearch: func(_ context.Context, query string) (any, error) {
			return []map[string]any{{"title": "Hit for " + query}}, nil
		},
	})

	exec := NewExecutor(nil)
	res, err := exec.Run(context.Background(), RunRequest{
		Tools: ht,
		Script: `
			const tds = tools.todo_list();
			const rems = tools.reminder_list();
			const cals = tools.calendar_list();
			const userMem = tools.memory_read("user");
			const files = tools.glob("*.txt");
			const hits = await tools.web_search("goja");
			return {
				wake: true,
				prompt: [tds[0].title, rems[0].text, cals[0].title, files[0], hits[0].title, userMem.includes("zero-token")].join(" | ")
			};
		`,
	})
	if err != nil {
		t.Fatalf("all tools run failed: %v", err)
	}
	want := "Ship Issue #1 | Standup | Design Review | watch.txt | Hit for goja | true"
	if res.Prompt != want || res.ToolCalls != 6 {
		t.Fatalf("unexpected result: prompt=%q toolCalls=%d", res.Prompt, res.ToolCalls)
	}
}
