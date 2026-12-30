package thread

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentlite/internal/agent"
)

type recoverableMockBackend struct {
	*agent.Fake
	mu           sync.Mutex
	events       chan agent.Event
	interrupted  agent.InterruptedTurn
	finishClean  bool
	continueRuns *atomic.Int32
}

func (b *recoverableMockBackend) Events() <-chan agent.Event { return b.events }
func (b *recoverableMockBackend) Status() agent.Status       { return agent.Ready }
func (b *recoverableMockBackend) Close() error               { close(b.events); return nil }

func (b *recoverableMockBackend) ConsumeInterruptedTurn() (agent.InterruptedTurn, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	info := b.interrupted
	b.interrupted = agent.InterruptedTurn{}
	if !info.Interrupted() {
		return agent.InterruptedTurn{}, false
	}
	return info, true
}

func (b *recoverableMockBackend) ContinueInterruptedTurn() error {
	b.continueRuns.Add(1)
	b.events <- agent.Event{Kind: agent.TextDelta, Text: "resumed"}
	if b.finishClean {
		b.events <- agent.Event{Kind: agent.TurnDone}
	}
	return nil
}

func TestServerThreadAutoRecoveryAnd3StrikeCircuitBreaker(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, uid TEXT, kind TEXT, title TEXT, anchor_project TEXT,
		sync_mode TEXT, bound_device TEXT, prompt_layout TEXT, prefix_rev TEXT, last_seq INTEGER, created_at INTEGER, updated_at INTEGER)`); err != nil {
		t.Fatal(err)
	}

	var continueRuns atomic.Int32
	var finishClean atomic.Bool

	newReg := func() *Registry {
		return NewRegistry(Options{
			DB:       db,
			UserDir:  func(uid string) string { return filepath.Join(dir, uid) },
			Coalesce: time.Millisecond,
			Open: func(_ context.Context, th Thread) (agent.Backend, func(), error) {
				mb := &recoverableMockBackend{
					Fake:         agent.NewFake(),
					events:       make(chan agent.Event, 16),
					interrupted:  agent.InterruptedTurn{RepairedToolCalls: []string{"bash"}},
					finishClean:  finishClean.Load(),
					continueRuns: &continueRuns,
				}
				return mb, func() {}, nil
			},
		})
	}

	serverID := "T-01ARZ3NDEKTSV4RRFFQ69G5FAV"
	deviceID := "T-01ARZ3NDEKTSV4RRFFQ69G5FBW"

	reg0 := newReg()
	// Create a server-mode thread and a device-mode thread, both with unfinished events.ndjson.
	if _, err := reg0.Create(Thread{
		ID: serverID, UID: "u-1", Kind: "workbench", Title: "Server WB", SyncMode: "server",
	}, Content{
		Session: []byte(`{"type":"session","version":3,"id":"s1","timestamp":"2026-12-30T00:00:00Z","cwd":"/tmp"}` + "\n"),
		Events:  []agent.Event{{Kind: agent.UserInput, Text: "deploy"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reg0.Create(Thread{
		ID: deviceID, UID: "u-1", Kind: "workbench", Title: "Device WB", SyncMode: "device",
	}, Content{
		Session: []byte(`{"type":"session","version":3,"id":"s2","timestamp":"2026-12-30T00:00:00Z","cwd":"/tmp"}` + "\n"),
		Events:  []agent.Event{{Kind: agent.UserInput, Text: "local"}},
	}); err != nil {
		t.Fatal(err)
	}
	reg0.Close()

	// Simulate 3 consecutive server restarts where the resumed turn keeps getting cut short before TurnDone!
	for strike := 1; strike <= 3; strike++ {
		r := newReg()
		n := r.RecoverInterrupted(ctx)
		if n != 1 {
			t.Fatalf("strike %d: expected 1 recovered server thread (device thread ignored), got %d", strike, n)
		}
		if int(continueRuns.Load()) != strike {
			t.Fatalf("strike %d: expected continueRuns=%d, got %d", strike, strike, continueRuns.Load())
		}
		info, err := r.Get("u-1", serverID)
		if err != nil {
			t.Fatal(err)
		}
		if info.Restarts != strike || info.RunFailure != "" {
			t.Fatalf("strike %d: expected Restarts=%d RunFailure='', got Restarts=%d RunFailure=%q", strike, strike, info.Restarts, info.RunFailure)
		}
		r.Close()
	}

	// 4th restart must trip the 3-strike circuit breaker without invoking ContinueInterruptedTurn!
	r4 := newReg()
	n4 := r4.RecoverInterrupted(ctx)
	if n4 != 0 {
		t.Fatalf("expected 4th crash recovery to circuit-break (0 recovered), got %d", n4)
	}
	if continueRuns.Load() != 3 {
		t.Fatalf("expected continueRuns to stay at 3 after circuit break, got %d", continueRuns.Load())
	}
	info4, err := r4.Get("u-1", serverID)
	if err != nil {
		t.Fatal(err)
	}
	if info4.RunFailure != "restart_limit" {
		t.Fatalf("expected RunFailure='restart_limit', got %q", info4.RunFailure)
	}
	r4.Close()

	// Now test that when a recovery completes cleanly with TurnDone, Restarts resets to 0!
	cleanID := "T-01ARZ3NDEKTSV4RRFFQ69G5FCX"
	finishClean.Store(true)
	r5 := newReg()
	defer r5.Close()
	if _, err := r5.Create(Thread{
		ID: cleanID, UID: "u-1", Kind: "workbench", Title: "Clean WB", SyncMode: "server",
	}, Content{
		Session: []byte(`{"type":"session","version":3,"id":"s3","timestamp":"2026-12-30T00:00:00Z","cwd":"/tmp"}` + "\n"),
		Events:  []agent.Event{{Kind: agent.UserInput, Text: "test"}},
	}); err != nil {
		t.Fatal(err)
	}
	// Pre-seed Restarts=2 on disk to prove clean TurnDone resets it to 0.
	metaPath := filepath.Join(r5.Dir(Thread{ID: cleanID, UID: "u-1"}), metaFile)
	_ = os.WriteFile(metaPath, []byte(`{"session_file":"imported.jsonl","restarts":2}`+"\n"), 0o600)

	if n5 := r5.RecoverInterrupted(ctx); n5 != 1 {
		t.Fatalf("expected clean recovery count 1, got %d", n5)
	}
	a5, _ := r5.Actor("u-1", cleanID)
	waitFor(t, "clean TurnDone reset", func() bool {
		inf := a5.Info()
		return !inf.Running && inf.Restarts == 0 && inf.RunFailure == ""
	})
}
