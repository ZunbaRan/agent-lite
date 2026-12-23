package thread

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"agentlite/internal/agent"
	"agentlite/internal/hybrid/wire"
)

// closingBackend goes offline when it is closed, as the real one does.
type closingBackend struct {
	*agent.Fake
	mu     sync.Mutex
	events chan agent.Event
	status agent.Status
	hold   bool // a prompt starts a turn that never ends
}

func newClosingBackend(hold bool) *closingBackend {
	return &closingBackend{Fake: agent.NewFake(), events: make(chan agent.Event, 16), status: agent.Ready, hold: hold}
}

func (b *closingBackend) Events() <-chan agent.Event { return b.events }

func (b *closingBackend) Status() agent.Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

func (b *closingBackend) Prompt(string) error {
	b.events <- agent.Event{Kind: agent.TextDelta, Text: "ok"}
	if !b.hold {
		b.events <- agent.Event{Kind: agent.TurnDone}
	}
	return nil
}

func (b *closingBackend) offline() {
	b.mu.Lock()
	b.status = agent.Offline
	b.mu.Unlock()
	b.events <- agent.Event{Kind: agent.StatusChg, Status: agent.Offline}
}

func (b *closingBackend) Close() error {
	b.offline()
	close(b.events)
	return nil
}

const testThread = "T-01ARZ3NDEKTSV4RRFFQ69G5FAV"

func testActor(t *testing.T, open func() agent.Backend) (*Registry, *Actor) {
	t.Helper()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, uid TEXT, kind TEXT, title TEXT, anchor_project TEXT,
		sync_mode TEXT, bound_device TEXT, prompt_layout TEXT, prefix_rev TEXT, last_seq INTEGER, created_at INTEGER, updated_at INTEGER)`); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(Options{
		DB: db, UserDir: func(uid string) string { return filepath.Join(dir, uid) },
		Open:     func(context.Context, Thread) (agent.Backend, func(), error) { return open(), func() {}, nil },
		Idle:     time.Nanosecond,
		Coalesce: time.Millisecond,
	})
	t.Cleanup(func() {
		reg.Close()
		_ = db.Close()
	})
	if _, err := reg.Create(Thread{ID: testThread, UID: "u-1", Kind: "side", Title: "T", SyncMode: "server"}, Content{}); err != nil {
		t.Fatal(err)
	}
	a, err := reg.Actor("u-1", testThread)
	if err != nil {
		t.Fatal(err)
	}
	return reg, a
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func kinds(t *testing.T, a *Actor) (out []agent.EventKind) {
	t.Helper()
	events, _, err := a.Events(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		out = append(out, e.Event.Kind)
	}
	return out
}

func count(list []agent.EventKind, k agent.EventKind) (n int) {
	for _, x := range list {
		if x == k {
			n++
		}
	}
	return n
}

func TestIdleUnloadIsNotAnEvent(t *testing.T) {
	opened := 0
	reg, a := testActor(t, func() agent.Backend { opened++; return newClosingBackend(false) })
	for turn := 1; turn <= 2; turn++ {
		if _, err := a.Submit(context.Background(), wire.ThreadInput{Text: "hi"}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the turn to end", func() bool { return !a.Info().Running && count(kinds(t, a), agent.TurnDone) == turn })
		waitFor(t, "the unload", func() bool { return reg.UnloadIdle() == 1 })
	}
	if opened != 2 {
		t.Fatalf("the agent was started %d times, want 2", opened)
	}
	if got := kinds(t, a); count(got, agent.StatusChg) != 0 || count(got, agent.TurnDone) != 2 {
		t.Fatalf("log: %v", got)
	}
}

func TestStoppingARunningTurnEndsIt(t *testing.T) {
	reg, a := testActor(t, func() agent.Backend { return newClosingBackend(true) })
	if _, err := a.Submit(context.Background(), wire.ThreadInput{Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if reg.UnloadIdle() != 0 {
		t.Fatal("a running turn was unloaded")
	}
	a.inputMu.Lock()
	a.closeLocked()
	a.inputMu.Unlock()
	events, _, err := a.Events(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1].Event
	if last.Kind != agent.TurnDone || !last.Aborted || count(kinds(t, a), agent.StatusChg) != 0 {
		t.Fatalf("log: %v", kinds(t, a))
	}
}

func TestAgentThatDiesInATurnIsLogged(t *testing.T) {
	var b *closingBackend
	_, a := testActor(t, func() agent.Backend { b = newClosingBackend(true); return b })
	if _, err := a.Submit(context.Background(), wire.ThreadInput{Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	b.offline()
	waitFor(t, "the turn to end", func() bool { return !a.Info().Running && count(kinds(t, a), agent.StatusChg) == 1 })
}
