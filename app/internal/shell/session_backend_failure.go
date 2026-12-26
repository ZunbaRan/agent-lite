package shell

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"agentlite/internal/agent"
)

// sessionBackendRetryBackoff is how long backendForSession waits after a
// failed runtime spawn before trying the factory again for that session.
// backendForSession is also reached from render paths, so without a pause a
// broken runtime would be re-spawned every frame.
const sessionBackendRetryBackoff = 10 * time.Second

// errNilSessionBackend is reported when a BackendFactory returns no backend
// and no error.
var errNilSessionBackend = errors.New("runtime factory returned no backend")

// SessionBackendError reports that a session has no agent runtime of its
// own. Its work is never moved to another session's runtime instead.
type SessionBackendError struct {
	SessionID string
	Cause     error
}

func (e *SessionBackendError) Error() string {
	if e.Cause == nil {
		return fmt.Sprintf("会话 %s 的独立运行时不可用 (agent runtime for session %s is unavailable)", e.SessionID, e.SessionID)
	}
	return fmt.Sprintf("会话 %s 的独立运行时启动失败 (agent runtime for session %s failed to start): %v", e.SessionID, e.SessionID, e.Cause)
}

func (e *SessionBackendError) Unwrap() error { return e.Cause }

type backendSpawnFailure struct {
	at       time.Time
	err      error
	notified bool
}

type backendSpawnFailures struct {
	mu        sync.Mutex
	bySession map[string]*backendSpawnFailure
}

var backendSpawnFailuresByShell sync.Map // *Shell -> *backendSpawnFailures

func (s *Shell) backendSpawnFailures() *backendSpawnFailures {
	if v, ok := backendSpawnFailuresByShell.Load(s); ok {
		return v.(*backendSpawnFailures)
	}
	v, _ := backendSpawnFailuresByShell.LoadOrStore(s, &backendSpawnFailures{bySession: map[string]*backendSpawnFailure{}})
	return v.(*backendSpawnFailures)
}

// recentBackendSpawnFailure returns the last spawn error for sessionID while
// it is inside the retry backoff, else nil.
func (s *Shell) recentBackendSpawnFailure(sessionID string) error {
	f := s.backendSpawnFailures()
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec := f.bySession[sessionID]; rec != nil && time.Since(rec.at) < sessionBackendRetryBackoff {
		return rec.err
	}
	return nil
}

// lastBackendSpawnFailure returns the last spawn error for sessionID (inside
// the backoff or not), or nil once a spawn has succeeded.
func (s *Shell) lastBackendSpawnFailure(sessionID string) error {
	f := s.backendSpawnFailures()
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec := f.bySession[sessionID]; rec != nil {
		return rec.err
	}
	return nil
}

// noteBackendSpawnFailure records a failed spawn and, once per failure
// episode (until a spawn succeeds), shows the error in that session.
func (s *Shell) noteBackendSpawnFailure(sessionID string, err error) {
	f := s.backendSpawnFailures()
	f.mu.Lock()
	rec := f.bySession[sessionID]
	if rec == nil {
		rec = &backendSpawnFailure{}
		f.bySession[sessionID] = rec
	}
	rec.at = time.Now()
	rec.err = err
	notify := !rec.notified
	rec.notified = true
	f.mu.Unlock()
	if notify {
		s.surfaceSessionBackendError(sessionID, &SessionBackendError{SessionID: sessionID, Cause: err})
	}
}

// clearBackendSpawnFailure ends a failure episode after a successful spawn.
func (s *Shell) clearBackendSpawnFailure(sessionID string) {
	f := s.backendSpawnFailures()
	f.mu.Lock()
	delete(f.bySession, sessionID)
	f.mu.Unlock()
}

// surfaceSessionBackendError shows err as an error notice in sessionID's
// transcript (the live chat when it is active, else its cached state) and as
// a toast, on the main thread.
func (s *Shell) surfaceSessionBackendError(sessionID string, err error) {
	if s == nil || err == nil {
		return
	}
	s.onMain(func() {
		text := s.tr("无法启动该会话的运行时，未改用主会话执行：", "This session's agent runtime couldn't start; nothing was run in the main chat instead: ") + err.Error()
		if s.activeSessID() == normalizeSessID(sessionID) {
			s.notice(text, true)
		} else if st := s.sess.cache[sessionID]; st != nil {
			st.msgs = append(st.msgs, &message{
				id:        s.nextMsgID(),
				role:      roleNotice,
				text:      text,
				isErr:     true,
				done:      true,
				createdAt: time.Now(),
			})
		}
		if s.IsConsoleVisible() {
			s.consoleToast(text)
		} else {
			s.toast(text)
		}
	})
}

// sessionBackendUnavailable returns the error for a session whose
// backendForSession returned nil.
func (s *Shell) sessionBackendUnavailable(sessionID string) error {
	return &SessionBackendError{SessionID: normalizeSessID(sessionID), Cause: s.lastBackendSpawnFailure(sessionID)}
}

// promptSessionBackend sends text to b, or fails with a SessionBackendError
// when the session has no runtime (b == nil).
func (s *Shell) promptSessionBackend(b agent.Backend, sessionID, text string) error {
	if b == nil {
		return s.sessionBackendUnavailable(sessionID)
	}
	return b.Prompt(text)
}
