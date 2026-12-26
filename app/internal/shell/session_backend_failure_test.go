package shell

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/agent"
)

func TestBackendForSessionFailsClosedWithoutMainFallback(t *testing.T) {
	e, mainB, _, _ := setupRichShell(t)
	t.Cleanup(func() { backendSpawnFailuresByShell.Delete(e.s) })

	spawnErr := errors.New("pi runtime exploded")
	var mu sync.Mutex
	calls := 0
	fail := true
	tmp := t.TempDir()
	e.s.backendFactory = func(sessID, _, _ string) (agent.Backend, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if fail {
			return nil, spawnErr
		}
		return newMockRichBackend(sessID, filepath.Join(tmp, "sessions")), nil
	}

	const sid = "wb-broken"
	if b := e.s.backendForSession(sid); b != nil {
		if b == agent.Backend(mainB) {
			t.Fatal("side session fell back to the Main Chat backend")
		}
		t.Fatalf("expected nil backend on spawn failure, got %v", b)
	}

	// Within the backoff the factory is not hammered again.
	if b := e.s.backendForSession(sid); b != nil {
		t.Fatalf("expected nil during backoff, got %v", b)
	}
	mu.Lock()
	if calls != 1 {
		t.Fatalf("factory called %d times during backoff, want 1", calls)
	}
	mu.Unlock()

	// Prompting the missing runtime fails with the spawn cause.
	err := e.s.promptSessionBackend(e.s.backendForSession(sid), sid, "hello")
	var sbe *SessionBackendError
	if !errors.As(err, &sbe) || !errors.Is(err, spawnErr) || sbe.SessionID != sid {
		t.Fatalf("promptSessionBackend error = %v, want SessionBackendError wrapping the spawn error", err)
	}
	mainB.mu.Lock()
	mainPrompts := append([]string(nil), mainB.prompts...)
	mainB.mu.Unlock()
	if len(mainPrompts) != 0 {
		t.Fatalf("main backend received the side session's prompt: %v", mainPrompts)
	}

	// The failure is not cached forever: once the backoff ends a retry spawns.
	mu.Lock()
	fail = false
	mu.Unlock()
	f := e.s.backendSpawnFailures()
	f.mu.Lock()
	f.bySession[sid].at = time.Now().Add(-sessionBackendRetryBackoff - time.Second)
	f.mu.Unlock()
	b := e.s.backendForSession(sid)
	if b == nil || b == agent.Backend(mainB) {
		t.Fatalf("retry after backoff should spawn a dedicated backend, got %v", b)
	}
	if e.s.lastBackendSpawnFailure(sid) != nil {
		t.Fatal("successful spawn must clear the failure")
	}
}

func TestSessionBackendErrorText(t *testing.T) {
	err := &SessionBackendError{SessionID: "wb-1", Cause: errors.New("boom")}
	if !strings.Contains(err.Error(), "wb-1") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error text %q lacks session or cause", err.Error())
	}
	if (&SessionBackendError{SessionID: "wb-1"}).Error() == "" {
		t.Fatal("empty error text without cause")
	}
}
