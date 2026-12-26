package botcoord

import (
	"errors"
	"fmt"
	"testing"
)

func countRows(t *testing.T, c *Coordinator, query string, args ...any) int {
	t.Helper()
	var n int
	if err := c.DB().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func assertNothingDispatched(t *testing.T, c *Coordinator) {
	t.Helper()
	if n := countRows(t, c, `SELECT COUNT(*) FROM calls`); n != 0 {
		t.Fatalf("rejected fan-out left %d calls", n)
	}
	if n := countRows(t, c, `SELECT COUNT(*) FROM works`); n != 0 {
		t.Fatalf("rejected fan-out left %d works", n)
	}
	if _, ok, err := c.PopNextReady(); err != nil || ok {
		t.Fatalf("rejected fan-out queued work: ok=%v err=%v", ok, err)
	}
}

func fanOutTargets(n int) []DispatchRequest {
	reqs := make([]DispatchRequest, 0, n)
	for i := 0; i < n; i++ {
		reqs = append(reqs, DispatchRequest{
			CallerBotID: "main",
			CalleeBotID: fmt.Sprintf("bot-%02d", i),
			Goal:        fmt.Sprintf("Review shard %d", i),
			SpawnTask:   true,
		})
	}
	return reqs
}

func TestDispatchFanOut_CapsTargetsBeforeDispatching(t *testing.T) {
	c := openTestCoord(t, nil)

	out, err := c.DispatchFanOut(fanOutTargets(MaxFanOutTargets + 1))
	if !errors.Is(err, ErrFanOutTooWide) {
		t.Fatalf("want ErrFanOutTooWide, got out=%d err=%v", len(out), err)
	}
	if out != nil {
		t.Fatalf("rejected fan-out returned results: %+v", out)
	}
	assertNothingDispatched(t, c)

	out, err = c.DispatchFanOut(fanOutTargets(MaxFanOutTargets))
	if err != nil || len(out) != MaxFanOutTargets {
		t.Fatalf("fan-out at the cap: len=%d err=%v", len(out), err)
	}
	for _, d := range out {
		if d.ParentWorkID != out[0].ParentWorkID {
			t.Fatalf("children split across parents: %s vs %s", d.ParentWorkID, out[0].ParentWorkID)
		}
	}
	if n := countRows(t, c, `SELECT COUNT(*) FROM waits WHERE work_id = ? AND status = 'open' AND required = 1`, out[0].ParentWorkID); n != MaxFanOutTargets {
		t.Fatalf("want %d open required waits on the parent, got %d", MaxFanOutTargets, n)
	}
}

func TestDispatchFanOut_InvalidTargetDispatchesNothing(t *testing.T) {
	cases := map[string][]DispatchRequest{
		"missing goal on last target": {
			{CallerBotID: "main", CalleeBotID: "bot-a", Goal: "A", SpawnTask: true},
			{CallerBotID: "main", CalleeBotID: "bot-b", Goal: "B", SpawnTask: true},
			{CallerBotID: "main", CalleeBotID: "bot-c", Goal: "   ", SpawnTask: true},
		},
		"missing callee": {
			{CallerBotID: "main", CalleeBotID: "bot-a", Goal: "A", SpawnTask: true},
			{CallerBotID: "main", CalleeBotID: "", Goal: "B", SpawnTask: true},
		},
		"duplicate callee": {
			{CallerBotID: "main", CalleeBotID: "bot-a", Goal: "A", SpawnTask: true},
			{CallerBotID: "main", CalleeBotID: " bot-a ", Goal: "A again", SpawnTask: true},
		},
		"mixed callers": {
			{CallerBotID: "", CalleeBotID: "bot-a", Goal: "A", SpawnTask: true},
			{CallerBotID: "bot-x", CalleeBotID: "bot-b", Goal: "B", SpawnTask: true},
		},
		"conflicting parents": {
			{ParentWorkID: "wk-1", CallerBotID: "main", CalleeBotID: "bot-a", Goal: "A", SpawnTask: true},
			{ParentWorkID: "wk-2", CallerBotID: "main", CalleeBotID: "bot-b", Goal: "B", SpawnTask: true},
		},
	}
	for name, reqs := range cases {
		t.Run(name, func(t *testing.T) {
			c := openTestCoord(t, nil)
			out, err := c.DispatchFanOut(reqs)
			if !errors.Is(err, ErrInvalidFanOut) {
				t.Fatalf("want ErrInvalidFanOut, got out=%d err=%v", len(out), err)
			}
			assertNothingDispatched(t, c)
		})
	}
}

func TestDispatchFanOut_RollsBackEarlierChildrenOnCycle(t *testing.T) {
	c := openTestCoord(t, nil)

	ab, err := c.DispatchCall(DispatchRequest{
		CallerBotID:  "bot-a",
		CalleeBotID:  "bot-b",
		Goal:         "Step 1 on B",
		SpawnTask:    true,
		BlockingWait: true,
	})
	if err != nil {
		t.Fatalf("A -> B failed: %v", err)
	}
	callsBefore := countRows(t, c, `SELECT COUNT(*) FROM calls`)
	worksBefore := countRows(t, c, `SELECT COUNT(*) FROM works`)

	// bot-d is fine on its own; bot-a closes the A -> B -> A cycle.
	out, err := c.DispatchFanOut([]DispatchRequest{
		{ParentWorkID: ab.ChildWorkID, CallerBotID: "bot-b", CalleeBotID: "bot-d", Goal: "Side check on D", SpawnTask: true},
		{ParentWorkID: ab.ChildWorkID, CallerBotID: "bot-b", CalleeBotID: "bot-a", Goal: "Callback to A", SpawnTask: true},
	})
	var cycErr *CycleError
	if !errors.As(err, &cycErr) {
		t.Fatalf("want CycleError from second target, got out=%d err=%v", len(out), err)
	}
	if out != nil {
		t.Fatalf("failed fan-out returned results: %+v", out)
	}
	if n := countRows(t, c, `SELECT COUNT(*) FROM calls WHERE callee_bot_id = 'bot-d'`); n != 0 {
		t.Fatalf("first child was dispatched despite the fan-out failing: %d calls to bot-d", n)
	}
	if n := countRows(t, c, `SELECT COUNT(*) FROM calls`); n != callsBefore {
		t.Fatalf("calls changed: %d -> %d", callsBefore, n)
	}
	if n := countRows(t, c, `SELECT COUNT(*) FROM works`); n != worksBefore {
		t.Fatalf("works changed: %d -> %d", worksBefore, n)
	}
	wb, err := c.GetWork(ab.ChildWorkID)
	if err != nil {
		t.Fatalf("GetWork(B): %v", err)
	}
	if wb.Status == "waiting" {
		t.Fatalf("B's work was left waiting on a rolled-back fan-out")
	}
}
