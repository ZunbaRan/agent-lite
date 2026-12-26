package shell

import (
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bgmgr"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/store"
)

func addPromptSchedule(t *testing.T, data *apps.Data, title string) apps.ScheduledTask {
	t.Helper()
	sc, err := data.Schedules.Add(apps.NewSchedule{
		Title:    title,
		Kind:     apps.ScheduleCron,
		Action:   apps.ActionPrompt,
		CronExpr: "0 9 * * *",
		Prompt:   "summarize overnight changes",
	})
	if err != nil {
		t.Fatalf("Schedules.Add: %v", err)
	}
	return sc
}

func runCronTurn(s *Shell, sessionID string, evs ...agent.Event) {
	s.applySessionEvent(sessionID, agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
	for _, e := range evs {
		s.applySessionEvent(sessionID, e)
	}
	s.applySessionEvent(sessionID, agent.Event{Kind: agent.TurnDone})
	s.applySessionEvent(sessionID, agent.Event{Kind: agent.StatusChg, Status: agent.Ready})
}

func TestCronTurnWithBackendErrorIsNeverRecordedOK(t *testing.T) {
	e := newEnv(t)
	sc := addPromptSchedule(t, e.data, "Overnight digest")
	sid := "cron-" + sc.ID

	runCronTurn(e.s, sid,
		agent.Event{Kind: agent.TextDelta, Text: "Partial digest so far"},
		agent.Event{Kind: agent.Error, Text: "provider returned 429: rate limited"},
	)
	got, _ := e.data.Schedules.Get(sc.ID)
	if got.LastStatus != "error" {
		t.Fatalf("errored cron turn recorded as %q, want error", got.LastStatus)
	}
	if !strings.Contains(got.LastError, "rate limited") {
		t.Fatalf("LastError = %q, want the backend error", got.LastError)
	}
	if len(got.History) == 0 || got.History[0].Status != "error" {
		t.Fatalf("history head = %+v, want an error record", got.History)
	}
	if e.data.Inbox != nil {
		for _, it := range e.data.Inbox.List("all", "all") {
			if strings.Contains(it.Body, "Partial digest") {
				t.Fatalf("partial output of a failed run was delivered as a result: %+v", it)
			}
		}
	}

	// The next clean turn of the same schedule starts from a clean state.
	runCronTurn(e.s, sid, agent.Event{Kind: agent.TextDelta, Text: "All quiet overnight."})
	got, _ = e.data.Schedules.Get(sc.ID)
	if got.LastStatus != "ok" || got.LastError != "" {
		t.Fatalf("clean turn after an error: status=%q err=%q, want ok", got.LastStatus, got.LastError)
	}

	// An error the backend recovered from by retrying does not fail the run.
	runCronTurn(e.s, sid,
		agent.Event{Kind: agent.Error, Text: "overloaded"},
		agent.Event{Kind: agent.Retrying, Text: "overloaded"},
		agent.Event{Kind: agent.TextDelta, Text: "Recovered digest."},
	)
	got, _ = e.data.Schedules.Get(sc.ID)
	if got.LastStatus != "ok" {
		t.Fatalf("turn that recovered via retry recorded as %q, want ok", got.LastStatus)
	}

	// A crash reports Error + aborted TurnDone: that is an error, not an abort.
	e.s.applySessionEvent(sid, agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
	e.s.applySessionEvent(sid, agent.Event{Kind: agent.Error, Text: "The agent stopped unexpectedly."})
	e.s.applySessionEvent(sid, agent.Event{Kind: agent.TurnDone, Aborted: true})
	got, _ = e.data.Schedules.Get(sc.ID)
	if got.LastStatus != "error" || !strings.Contains(got.LastError, "stopped unexpectedly") {
		t.Fatalf("crashed turn: status=%q err=%q, want error", got.LastStatus, got.LastError)
	}
}

func TestTurnErrorStateIsPerSessionAndConsumedOnce(t *testing.T) {
	e := newEnv(t)
	e.s.noteTurnEvent("side-a", agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
	e.s.noteTurnEvent("side-a", agent.Event{Kind: agent.Error, Text: "boom"})
	e.s.noteTurnEvent("side-a", agent.Event{Kind: agent.Error, Text: "boom"}) // applyEvent sees it again
	e.s.noteTurnEvent("side-b", agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
	e.s.noteTurnEvent("", agent.Event{Kind: agent.Error}) // main, no text

	if msg, errored := e.s.takeTurnError("side-b"); errored {
		t.Fatalf("side-b never errored, got %q", msg)
	}
	if msg, errored := e.s.takeTurnError("side-a"); !errored || msg != "boom" {
		t.Fatalf("side-a = (%q, %v), want (boom, true)", msg, errored)
	}
	if _, errored := e.s.takeTurnError("side-a"); errored {
		t.Fatalf("turn error must be consumed by its TurnDone")
	}
	if msg, errored := e.s.takeTurnError(mainSessionID); !errored || msg == "" {
		t.Fatalf("main error without text = (%q, %v), want a fallback message", msg, errored)
	}

	// A stale error whose TurnDone never came is cleared by the next turn.
	e.s.noteTurnEvent("side-a", agent.Event{Kind: agent.Error, Text: "stale"})
	e.s.noteTurnEvent("side-a", agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
	if msg, errored := e.s.takeTurnError("side-a"); errored {
		t.Fatalf("new turn must not inherit stale error %q", msg)
	}
}

func TestDelegatedTurnStatusNeverReportsSuccessOnError(t *testing.T) {
	cases := []struct {
		aborted bool
		errText string
		want    string
	}{
		{false, "", "成功完成"},
		{true, "", "已中止"},
		{false, "quota exhausted", "执行出错: quota exhausted"},
		{true, "agent crashed", "执行出错: agent crashed"},
	}
	for _, c := range cases {
		if got := delegatedTurnStatus(c.aborted, c.errText); got != c.want {
			t.Errorf("delegatedTurnStatus(%v, %q) = %q, want %q", c.aborted, c.errText, got, c.want)
		}
	}
}

func TestSuperviseCallbackReportsChildTurnError(t *testing.T) {
	e := newEnv(t)
	if e.s.sessionByID(mainSessionID) == nil {
		t.Fatal("expected a main session record")
	}
	child := SessionRecord{ID: "deleg-err-child", Kind: "side", Title: "Child", RelationKind: "delegated", ParentID: mainSessionID}
	e.s.sess.records = append(e.s.sess.records, child)
	e.s.armSuperviseCallback(child.ID, "supervise")

	e.s.applySessionEvent(child.ID, agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
	e.s.applySessionEvent(child.ID, agent.Event{Kind: agent.TextDelta, Text: "half of the audit"})
	e.s.applySessionEvent(child.ID, agent.Event{Kind: agent.Error, Text: "provider quota exhausted"})
	e.s.applySessionEvent(child.ID, agent.Event{Kind: agent.TurnDone})

	deadline := time.Now().Add(3 * time.Second)
	var cb string
	for cb == "" && time.Now().Before(deadline) {
		for _, p := range e.fake.PromptsCopy() {
			if strings.Contains(p, "[监督回调]") && strings.Contains(p, child.ID) {
				cb = p
			}
		}
		if cb == "" {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if cb == "" {
		t.Fatalf("expected a [监督回调] for the parent, prompts=%q", e.fake.PromptsCopy())
	}
	if strings.Contains(cb, "成功完成") {
		t.Fatalf("errored child turn reported as success:\n%s", cb)
	}
	if !strings.Contains(cb, "执行出错: provider quota exhausted") {
		t.Fatalf("callback must carry the child's error:\n%s", cb)
	}
}

// costFake is a fake backend that reports a cumulative session cost.
type costFake struct {
	*agent.Fake
	mu   sync.Mutex
	cost float64
}

func (c *costFake) SessionStats() agent.SessionUsage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return agent.SessionUsage{Cost: c.cost}
}

func (c *costFake) addCost(v float64) {
	c.mu.Lock()
	c.cost += v
	c.mu.Unlock()
}

func pumpBackend(t *testing.T, s *Shell, b agent.Backend) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-b.Events():
			s.applyEvent(ev)
			if ev.Kind == agent.TurnDone {
				return
			}
		case <-deadline:
			t.Fatal("turn never finished")
		}
	}
}

func TestUnattendedSpendCapChargesScheduledRunsAndBlocksLaunches(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.Local)
	data, err := apps.Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	cf := &costFake{Fake: agent.NewFake(), cost: 1.0} // $1 already spent by the user
	cf.Reply = func(string) []agent.Event {
		cf.addCost(2.5)
		return []agent.Event{{Kind: agent.TextDelta, Text: "Digest: nothing new."}}
	}
	s, err := New(Options{Data: data, Registry: capability.New(), Bus: bus.New(), Backend: cf, Dir: dir, HasKey: true, PiOK: true})
	if err != nil {
		t.Fatal(err)
	}
	s.settings.update(func(x *Settings) { x.UnattendedDailySpendCapUSD = 3 })
	sc := addPromptSchedule(t, data, "Digest")

	approx := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

	// Run 1: charged only what the run itself spent, not the user's earlier $1.
	s.scheduleFired(sc)
	pumpBackend(t, s, cf)
	if st := s.unattendedSpendLedger().Status(); !approx(st.SpentUSD, 2.5) || st.Runs != 1 {
		t.Fatalf("after run 1 ledger = %+v, want $2.50 / 1 run", st)
	}
	// The outcome is recorded at TurnDone, not as "ok" at dispatch time.
	if got, _ := data.Schedules.Get(sc.ID); got.LastStatus != "ok" || got.LastError != "" || len(got.History) != 1 {
		t.Fatalf("run 1 schedule status=%q err=%q history=%d, want one ok record", got.LastStatus, got.LastError, len(got.History))
	}

	// Run 2: $2.50 of $3.00 still allows a launch.
	s.scheduleFired(sc)
	pumpBackend(t, s, cf)
	if st := s.unattendedSpendLedger().Status(); !approx(st.SpentUSD, 5.0) || st.Runs != 2 {
		t.Fatalf("after run 2 ledger = %+v, want $5.00 / 2 runs", st)
	}

	// Run 3: over the cap, refused before anything reaches the backend.
	s.scheduleFired(sc)
	if n := len(cf.PromptsCopy()); n != 2 {
		t.Fatalf("backend got %d prompts, want 2 (third launch must be refused)", n)
	}
	got, _ := data.Schedules.Get(sc.ID)
	want := "daily unattended spend cap reached: $5.00 of $3.00"
	if got.LastStatus != "skipped" || got.LastSummary != want || got.LastError != want {
		t.Fatalf("refused run: status=%q summary=%q err=%q, want skipped / %q", got.LastStatus, got.LastSummary, got.LastError, want)
	}

	// The spend survives a restart: a fresh ledger on the same file agrees.
	reopened := bgmgr.OpenSpendLedger(s.unattendedSpendPath(), func() time.Time { return now })
	if err := reopened.LoadError(); err != nil {
		t.Fatalf("persisted ledger: %v", err)
	}
	if st := reopened.Status(); !approx(st.SpentUSD, 5.0) || st.Runs != 2 {
		t.Fatalf("persisted ledger = %+v, want $5.00 / 2 runs", st)
	}
	if filepath.Base(s.unattendedSpendPath()) != unattendedSpendFile {
		t.Fatalf("ledger path = %q", s.unattendedSpendPath())
	}

	// A negative cap turns the cap off.
	s.settings.update(func(x *Settings) { x.UnattendedDailySpendCapUSD = -1 })
	if err := s.unattendedSpendGate(); err != nil {
		t.Fatalf("disabled cap must not block: %v", err)
	}
}

func TestEffectiveUnattendedDailySpendCap(t *testing.T) {
	if v, on := (Settings{}).EffectiveUnattendedDailySpendCapUSD(); !on || v != bgmgr.DefaultUnattendedDailySpendCapUSD {
		t.Fatalf("unset cap = (%v, %v), want default $%.2f", v, on, bgmgr.DefaultUnattendedDailySpendCapUSD)
	}
	if v, on := (Settings{UnattendedDailySpendCapUSD: 12.5}).EffectiveUnattendedDailySpendCapUSD(); !on || v != 12.5 {
		t.Fatalf("configured cap = (%v, %v), want 12.5", v, on)
	}
	if _, on := (Settings{UnattendedDailySpendCapUSD: -1}).EffectiveUnattendedDailySpendCapUSD(); on {
		t.Fatalf("negative cap must disable the cap")
	}
}
