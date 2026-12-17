package shell

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"pi-go/pkg/ai"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/store"
	"agentlite/internal/theme"
)

func drainBackendTurnOnMain(t *testing.T, sh *Shell, ch <-chan agent.Event, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev := <-ch:
			sh.applyEvent(ev)
			sh.runQueued()
			if ev.Kind == agent.TurnDone {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for TurnDone")
		}
	}
}

func TestCheckScript_ZeroTokenNoopWakeAndPrefixMutationsZero(t *testing.T) {
	base := t.TempDir()
	dataDir, err := store.Open(filepath.Join(base, "data"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	data, err := apps.Open(dataDir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	mem := memory.Open(filepath.Join(base, "workspace"))
	reg := capability.New()

	var llmCalls atomic.Int32
	streamFn := func(_ context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		llmCalls.Add(1)
		es := ai.NewEventStream(8)
		go func() {
			reply := "[AMBIENT] 已记录最新版本发布"
			msg := ai.Message{
				Role:            ai.RoleAssistant,
				Content:         []ai.ContentBlock{ai.TextBlock(reply)},
				ContentIsBlocks: true,
				API:             model.API,
				Provider:        model.Provider,
				Model:           model.ID,
				StopReason:      ai.StopComplete,
				Usage:           &ai.Usage{Input: 800, CacheRead: 9200, Output: 18},
				Timestamp:       ai.NowMillis(),
			}
			es.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: reply, Partial: &msg})
			es.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
			es.End(&msg)
		}()
		return es
	}

	mcpSrv := mcpserver.New(data, reg, nil)
	mcpSrv.SetMemoryStore(mem)

	backend := pigo.New(pigo.Config{
		AgentDir:     filepath.Join(base, "agent"),
		Cwd:          mem.Root(),
		SessionDir:   filepath.Join(base, "sessions"),
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Zero-token check_script prefix stability test.",
		LiteServer:   mcpSrv.CoreMCP(),
		StudioServer: mcpSrv.StudioMCP(),
		StreamFn:     streamFn,
	})
	if err := backend.Start(); err != nil {
		t.Fatalf("backend.Start: %v", err)
	}
	defer backend.Close()

	sh, err := New(Options{
		Data:     data,
		Registry: reg,
		Bus:      bus.New(),
		Backend:  backend,
		Dir:      dataDir,
		Memory:   mem,
		HasKey:   true,
		PiOK:     true,
	})
	if err != nil {
		t.Fatalf("shell.New: %v", err)
	}
	defer sh.closeAllSessionRuntimes()
	mcpSrv.SetScriptCheckStateStore(sh.ScriptCheckStateStore())

	// 1. Warm up main session on Turn 1 to freeze the KV-Cache system+tool prefix.
	if err := backend.Prompt("hello"); err != nil {
		t.Fatalf("Turn 1 Prompt: %v", err)
	}
	drainBackendTurnOnMain(t, sh, backend.Events(), 5*time.Second)
	if llmCalls.Load() != 1 {
		t.Fatalf("expected 1 LLM call after warmup, got %d", llmCalls.Load())
	}
	if muts := backend.PrefixMutations(); muts != 0 {
		t.Fatalf("expected PrefixMutations()==0 after Turn 1, got %d", muts)
	}

	// Upstream HTTP feed starts at "v1.0.0" (pre-seeded in state by first noop run).
	var feedVersion atomic.Value
	feedVersion.Store("v1.0.0")
	feedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(feedVersion.Load().(string)))
	}))
	defer feedSrv.Close()

	sc, err := data.Schedules.Add(apps.NewSchedule{
		Title:    "Release Watcher",
		Kind:     apps.ScheduleInterval,
		Interval: time.Minute,
		Mode:     apps.ScheduleModeCheckScript,
		CheckScript: `
			const cur = await tools.web_fetch("` + feedSrv.URL + `");
			const prev = state.get("ver");
			if (!prev) {
				state.set("ver", cur);
				return { wake: false };
			}
			if (cur === prev) {
				return null;
			}
			state.set("ver", cur);
			return { wake: true, prompt: "New version detected: " + cur, tier: "AMBIENT" };
		`,
	})
	if err != nil {
		t.Fatal(err)
	}

	msgsBeforeNoop := len(sh.chat.msgs)

	// 2. Run 3 consecutive noop checks -> MUST consume 0 LLM tokens, 0 chat bubbles, PrefixMutations()==0!
	for i := 0; i < 3; i++ {
		res, err := sh.RunScheduleCheckSync(context.Background(), sc)
		if err != nil {
			t.Fatalf("noop check #%d failed: %v", i+1, err)
		}
		if res.Wake {
			t.Fatalf("expected Wake=false on noop check #%d", i+1)
		}
		sh.runQueued()
	}
	if llmCalls.Load() != 1 {
		t.Fatalf("expected 0 extra LLM calls across 3 noop checks (total 1), got %d", llmCalls.Load())
	}
	if len(sh.chat.msgs) != msgsBeforeNoop {
		t.Fatalf("noop check must emit 0 chat bubbles; msgs went from %d to %d", msgsBeforeNoop, len(sh.chat.msgs))
	}
	if muts := backend.PrefixMutations(); muts != 0 {
		t.Fatalf("expected PrefixMutations()==0 after noop checks, got %d", muts)
	}
	gotSc, _ := data.Schedules.Get(sc.ID)
	if gotSc.CheckCount != 3 || gotSc.WakeCount != 0 || gotSc.LastCheckStatus != apps.CheckStatusNoop {
		t.Fatalf("unexpected telemetry after 3 noop checks: %+v", gotSc)
	}

	// 3. Upstream feed bumps to "v1.1.0" -> check script wakes model via tail prompt, commits cursor, keeps PrefixMutations()==0!
	feedVersion.Store("v1.1.0")
	wakeRes, err := sh.RunScheduleCheckSync(context.Background(), sc)
	if err != nil {
		t.Fatalf("wake check failed: %v", err)
	}
	if !wakeRes.Wake || wakeRes.Tier != "AMBIENT" {
		t.Fatalf("expected Wake=true tier=AMBIENT, got %+v", wakeRes)
	}
	drainBackendTurnOnMain(t, sh, backend.Events(), 5*time.Second)
	if llmCalls.Load() != 2 {
		t.Fatalf("expected exactly 1 LLM wakeup call (total 2), got %d", llmCalls.Load())
	}
	if muts := backend.PrefixMutations(); muts != 0 {
		t.Fatalf("expected PrefixMutations()==0 after tail wakeup turn, got %d", muts)
	}
	gotSc, _ = data.Schedules.Get(sc.ID)
	if gotSc.CheckCount != 4 || gotSc.WakeCount != 1 || gotSc.LastCheckStatus != apps.CheckStatusWoke {
		t.Fatalf("unexpected telemetry after wake: %+v", gotSc)
	}

	// 4. Subsequent check on "v1.1.0" sees committed cursor -> 0 LLM calls again!
	resAfter, err := sh.RunScheduleCheckSync(context.Background(), sc)
	if err != nil || resAfter.Wake {
		t.Fatalf("expected noop after cursor commit, got res=%+v err=%v", resAfter, err)
	}
	if llmCalls.Load() != 2 || backend.PrefixMutations() != 0 {
		t.Fatalf("expected 0 extra LLM calls and PrefixMutations()==0, got calls=%d muts=%d", llmCalls.Load(), backend.PrefixMutations())
	}
}

func TestCheckScript_WakeDeliveryFailureRollbackAndCompleteWatch(t *testing.T) {
	e, _ := newConsoleViewsTestEnv(t)
	defer e.s.closeAllSessionRuntimes()

	_, _, _ = e.data.Todos.Add(apps.NewTodo{Title: "Target condition"})
	sc, err := e.data.Schedules.Add(apps.NewSchedule{
		Title:    "One-Shot Condition Watch",
		Kind:     apps.ScheduleInterval,
		Category: "watch",
		Interval: time.Minute,
		Mode:     apps.ScheduleModeCheckScript,
		CheckScript: `
			const tds = tools.todo_list();
			const seen = state.get("done_cursor");
			if (seen === tds[0].id) return { wake: false };
			state.set("done_cursor", tds[0].id);
			return {
				wake: true,
				prompt: "Condition met: " + tds[0].title,
				tier: "PUSH",
				completeWatch: true
			};
		`,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Force wakeup delivery failure -> cursor MUST roll back and watch MUST stay active!
	e.fake.PromptErr = func(string) error {
		return errors.New("simulated transient session busy/offline error")
	}
	if _, err := e.s.RunScheduleCheckSync(context.Background(), sc); err == nil {
		t.Fatalf("expected delivery error when Fake.PromptErr fails")
	}
	persisted, _ := e.s.ScriptCheckStateStore().LoadScheduleState(sc.ID)
	if len(persisted) != 0 {
		t.Fatalf("state cursor must roll back on wakeup delivery failure, got %#v", persisted)
	}
	gotSc, _ := e.data.Schedules.Get(sc.ID)
	if gotSc.WakeCount != 0 || gotSc.Completed || gotSc.Paused {
		t.Fatalf("schedule must remain un-woken, incomplete, and unpaused on delivery failure: %+v", gotSc)
	}

	// 2. Restore backend -> next run re-hits, commits cursor, wakes backend, and auto-completes watch!
	e.fake.PromptErr = nil
	promptsBefore := len(e.fake.PromptsCopy())
	res, err := e.s.RunScheduleCheckSync(context.Background(), sc)
	if err != nil || !res.Wake || !res.CompleteWatch {
		t.Fatalf("expected retry wake+completeWatch to succeed, got res=%+v err=%v", res, err)
	}
	if len(e.fake.PromptsCopy()) != promptsBefore+1 {
		t.Fatalf("expected 1 wakeup prompt delivered to backend")
	}
	persisted, _ = e.s.ScriptCheckStateStore().LoadScheduleState(sc.ID)
	if persisted["done_cursor"] == nil {
		t.Fatalf("expected done_cursor committed after successful wakeup delivery, got %#v", persisted)
	}
	gotSc, _ = e.data.Schedules.Get(sc.ID)
	if gotSc.WakeCount != 1 || !gotSc.Completed || gotSc.NextRunAt != nil {
		t.Fatalf("expected WakeCount=1 and Completed=true after completeWatch:true, got %+v", gotSc)
	}
}

func TestCheckScript_ThreeConsecutiveErrorsCircuitBreakerSingleAlert(t *testing.T) {
	e, ct := newConsoleViewsTestEnv(t)
	defer e.s.closeAllSessionRuntimes()

	sc, err := e.data.Schedules.Add(apps.NewSchedule{
		Title:           "Broken Scraper",
		Kind:            apps.ScheduleInterval,
		Interval:        time.Minute,
		Mode:            apps.ScheduleModeCheckScript,
		ScriptTimeoutMs: 60,
		CheckScript:     `throw new Error("upstream JSON parse failed");`,
	})
	if err != nil {
		t.Fatal(err)
	}

	inboxBefore := len(e.data.Inbox.List("", apps.InboxPending))
	ambientBefore := len(e.s.activeAmbientNotes())
	msgsBefore := len(e.s.chat.msgs)
	promptsBefore := len(e.fake.PromptsCopy())

	// Strikes 1 and 2: errors recorded, NOT paused yet, 0 alerts.
	for strike := 1; strike <= 2; strike++ {
		if _, err := e.s.RunScheduleCheckSync(context.Background(), sc); err == nil {
			t.Fatalf("expected error on strike %d", strike)
		}
		got, _ := e.data.Schedules.Get(sc.ID)
		if got.Paused || got.ConsecutiveErrors != strike {
			t.Fatalf("strike %d unexpected state: %+v", strike, got)
		}
		if len(e.data.Inbox.List("", apps.InboxPending)) != inboxBefore {
			t.Fatalf("strike %d must not emit premature circuit-breaker inbox alert", strike)
		}
	}

	// Strike 3: trips circuit breaker -> auto-paused + strictly 1 Inbox alert + 1 Ambient note!
	if _, err := e.s.RunScheduleCheckSync(context.Background(), sc); err == nil {
		t.Fatalf("expected error on strike 3")
	}
	settle(ct)
	got, _ := e.data.Schedules.Get(sc.ID)
	if !got.Paused || got.ConsecutiveErrors != 3 {
		t.Fatalf("expected auto-paused at strike 3, got %+v", got)
	}
	if gotInbox := len(e.data.Inbox.List("", apps.InboxPending)) - inboxBefore; gotInbox != 1 {
		t.Fatalf("expected strictly 1 L2 Inbox alert on circuit breaker, got %d", gotInbox)
	}
	if gotAmb := len(e.s.activeAmbientNotes()) - ambientBefore; gotAmb != 1 {
		t.Fatalf("expected strictly 1 Ambient note on circuit breaker, got %d", gotAmb)
	}

	// Even if invoked again while already paused, must NOT emit duplicate alerts!
	_, _ = e.s.RunScheduleCheckSync(context.Background(), sc)
	settle(ct)
	if gotInbox := len(e.data.Inbox.List("", apps.InboxPending)) - inboxBefore; gotInbox != 1 {
		t.Fatalf("expected alert count to remain 1, got %d", gotInbox)
	}
	if len(e.s.chat.msgs) != msgsBefore || len(e.fake.PromptsCopy()) != promptsBefore {
		t.Fatalf("circuit breaker must consume 0 LLM tokens and emit 0 chat bubbles")
	}
}

func TestCheckScript_AutomationsViewUIAndNoBlurCompliance(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	// 1. Static compliance check: zero Blur() in automations_view.go and schedule_scriptcheck.go.
	for _, fn := range []string{"automations_view.go", "schedule_scriptcheck.go"} {
		raw, err := os.ReadFile(fn)
		if err != nil {
			t.Fatalf("read %s: %v", fn, err)
		}
		if strings.Contains(string(raw), "Blur(") {
			t.Fatalf("%s must not use Blur()", fn)
		}
	}

	e := newEnv(t)
	e.s.mem = memory.Open(t.TempDir())
	defer e.s.closeAllSessionRuntimes()

	ct := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
		e.s.consoleAutomationsView()
	}), consoleDefaultW, consoleDefaultH)
	settle(ct)

	// 2. Open "+ 新建任务" -> switch segmented control from Prompt to "Check script".
	if err := ct.Click("+ 新建任务"); err != nil {
		t.Fatalf("click + 新建任务: %v", err)
	}
	settle(ct)
	if err := ct.Click("Check script"); err != nil {
		t.Fatalf("click Check script segment: %v", err)
	}
	settle(ct)
	if err := ct.Click("每小时"); err != nil {
		t.Fatalf("click 每小时: %v", err)
	}
	settle(ct)

	st := autoViewExt(e.s)
	e.s.setStr("auto:in:name", &st.name, "待办零成本巡检")
	e.s.setStr("auto:in:expr", &st.expr, "15m")
	e.s.setStr("auto:in:script", &st.checkScript, `
const todos = await tools.todo_list();
const count = todos.length;
if (count === (state.get("n") || 0)) return { wake: false };
state.set("n", count);
return { wake: true, prompt: "Todos count=" + count, tier: "AMBIENT" };
`)
	settle(ct)

	// 3. Click "Test check" dry-run -> shows dry-run summary, sends 0 prompts, writes 0 state.
	if err := ct.Click("Test check"); err != nil {
		t.Fatalf("click Test check: %v", err)
	}
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "wake=false") {
		t.Fatalf("expected Test check dry-run wake=false preview, got: %s", joined)
	}

	// 4. Create the check_script task -> verify row badge, telemetry, preview toggle, and "Run check now".
	if err := ct.Click("创建任务"); err != nil {
		t.Fatalf("click 创建任务: %v", err)
	}
	settle(ct)

	jobs := e.data.Schedules.List(true)
	if len(jobs) != 1 || jobs[0].EffectiveMode() != apps.ScheduleModeCheckScript {
		t.Fatalf("expected 1 check_script job, got %+v", jobs)
	}
	jobID := jobs[0].ID

	joined = strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"待办零成本巡检", "Check script", "Checked 0 · Woke 0", "展开脚本", "Run check now"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("task row missing %q; got: %s", want, joined)
		}
	}

	// 5. Expand script preview and verify code is visible.
	if err := ct.Click("展开脚本"); err != nil {
		t.Fatalf("click 展开脚本: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), "\n"), "tools.todo_list()") {
		t.Fatalf("expected expanded script source in UI")
	}
	if err := ct.Click("收起脚本"); err != nil {
		t.Fatalf("click 收起脚本: %v", err)
	}
	settle(ct)

	// 6. Click "Run check now" with 0 todos -> Checked 1 · Woke 0 (0 LLM calls).
	prompts0 := len(e.fake.PromptsCopy())
	if err := ct.Click("Run check now"); err != nil {
		t.Fatalf("click Run check now (noop): %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "Checked 1 · Woke 0") {
		t.Fatalf("expected Checked 1 · Woke 0 after noop run; got: %s", strings.Join(ct.Texts(), " | "))
	}
	if len(e.fake.PromptsCopy()) != prompts0 {
		t.Fatalf("noop Run check now must send 0 prompts to backend")
	}

	// 7. Add a todo -> click "Run check now" -> Checked 2 · Woke 1 and 1 wakeup prompt delivered!
	_, _, _ = e.data.Todos.Add(apps.NewTodo{Title: "Trigger UI wake"})
	if err := ct.Click("Run check now"); err != nil {
		t.Fatalf("click Run check now (wake): %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "Checked 2 · Woke 1") {
		t.Fatalf("expected Checked 2 · Woke 1 after wake run; got: %s", strings.Join(ct.Texts(), " | "))
	}
	if len(e.fake.PromptsCopy()) != prompts0+1 {
		t.Fatalf("expected 1 wakeup prompt after matching Run check now")
	}

	// 8. Edit flow via "编辑" -> "保存修改".
	if err := ct.Click("编辑"); err != nil {
		t.Fatalf("click 编辑: %v", err)
	}
	settle(ct)
	e.s.setStr("auto:in:name", &st.name, "待办零成本巡检 v2")
	if err := ct.Click("保存修改"); err != nil {
		t.Fatalf("click 保存修改: %v", err)
	}
	settle(ct)
	updated, _ := e.data.Schedules.Get(jobID)
	if updated.Title != "待办零成本巡检 v2" {
		t.Fatalf("expected updated title, got %q", updated.Title)
	}
}
