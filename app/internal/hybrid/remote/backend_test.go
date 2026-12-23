package remote

import (
	"context"
	"sync"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/hybrid/wire"
)

// logAPI serves a thread's log, which the test extends.
type logAPI struct {
	mu     sync.Mutex
	events []wire.EventEnvelope
}

func (l *logAPI) add(evs ...agent.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, ev := range evs {
		l.events = append(l.events, wire.EventEnvelope{Seq: uint64(len(l.events)) + 1, Event: ev})
	}
}

func (l *logAPI) Events(_ context.Context, _ string, since uint64, limit int) ([]wire.EventEnvelope, uint64, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	last := uint64(len(l.events))
	if since >= last {
		return nil, last, false, nil
	}
	out := append([]wire.EventEnvelope(nil), l.events[since:]...)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, last, false, nil
}

func (l *logAPI) Input(context.Context, string, wire.ThreadInput) (wire.InputAck, error) {
	return wire.InputAck{}, nil
}
func (l *logAPI) Abort(context.Context, string) error { return nil }
func (l *logAPI) Permanent(error) bool                { return false }

// until reads events up to the first text delta "end".
func until(t *testing.T, b *Backend) (errs, aborted int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-b.Events():
			switch {
			case ev.Kind == agent.Error:
				errs++
			case ev.Kind == agent.TurnDone && ev.Aborted:
				aborted++
			case ev.Kind == agent.TextDelta && ev.Text == "end":
				return errs, aborted
			}
		case <-deadline:
			t.Fatal("the events did not arrive")
		}
	}
}

func TestOfflineMattersOnlyInsideATurn(t *testing.T) {
	offline := agent.Event{Kind: agent.StatusChg, Status: agent.Offline}
	user := agent.Event{Kind: agent.UserInput, Text: "hi"}
	text := agent.Event{Kind: agent.TextDelta, Text: "ok"}
	end := agent.Event{Kind: agent.TextDelta, Text: "end"}
	done := agent.Event{Kind: agent.TurnDone}
	for name, c := range map[string]struct {
		log  []agent.Event
		want int
	}{
		"idle unload in an older log": {[]agent.Event{user, text, done, offline, user, end}, 0},
		"the agent died in a turn":    {[]agent.Event{user, text, offline, user, end}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			api := &logAPI{}
			api.add(c.log...)
			b := New(Options{ThreadID: "T-1", API: api, SinceKnown: true, PollBusy: time.Millisecond, PollIdle: time.Millisecond})
			defer b.Close()
			if errs, aborted := until(t, b); errs != c.want || aborted != c.want {
				t.Fatalf("%d errors and %d aborted turns, want %d", errs, aborted, c.want)
			}
		})
	}
}
