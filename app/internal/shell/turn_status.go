package shell

import (
	"strings"
	"sync"

	"agentlite/internal/agent"
)

// Per-turn error tracking (PM-188).
//
// A backend reports a failed run as an agent.Error event followed by the
// usual TurnDone, which carries no error of its own. Without remembering the
// Error, the TurnDone handlers recorded such turns as "ok" in schedule
// history and told supervising parents the child had "成功完成".
//
// The tracker keeps, per session, whether the current turn has emitted an
// Error. A turn starts clean when the backend goes Busy; an Error marks it;
// a Retrying event clears the mark, because the backend is retrying the
// failed request and reports a final failure with another Error. The TurnDone
// handlers take (and clear) the state with takeTurnError.

// turnErrorState is what one session's current turn has reported so far.
type turnErrorState struct {
	errored bool
	lastErr string
}

type turnStatusTracker struct {
	mu     sync.Mutex
	bySess map[string]turnErrorState
	// scheduled maps a non-ephemeral session that a scheduled prompt was
	// dispatched into to the schedule ID whose History its next TurnDone
	// settles. Ephemeral cron-* sessions are settled by their own branch.
	scheduled map[string]string
}

var (
	turnStatusMu  sync.Mutex
	turnStatusMap = map[*Shell]*turnStatusTracker{}
)

func turnStatusExt(s *Shell) *turnStatusTracker {
	turnStatusMu.Lock()
	defer turnStatusMu.Unlock()
	t, ok := turnStatusMap[s]
	if !ok {
		t = &turnStatusTracker{bySess: map[string]turnErrorState{}, scheduled: map[string]string{}}
		turnStatusMap[s] = t
	}
	return t
}

// turnErrorFallback is the error text used when a backend reports an Error
// event without a message.
const turnErrorFallback = "the agent reported an error without details"

// noteTurnEvent updates the per-turn error state of sessionID from e. It is
// idempotent for a given event, so both applySessionEvent and applyEvent may
// call it for the same event. Call it on the UI thread, before the event's
// TurnDone handling.
func (s *Shell) noteTurnEvent(sessionID string, e agent.Event) {
	if s == nil {
		return
	}
	sessionID = normalizeSessID(sessionID)
	switch e.Kind {
	case agent.StatusChg:
		if e.Status != agent.Busy {
			return
		}
		t := turnStatusExt(s)
		t.mu.Lock()
		delete(t.bySess, sessionID)
		t.mu.Unlock()
		// Scheduled runs started by paths that do not take a cost baseline
		// themselves (check-script wakeups) get one when their turn starts.
		if strings.HasPrefix(sessionID, "cron-") {
			s.beginUnattendedRun(sessionID, s.existingSessionBackend(sessionID))
		}
	case agent.Error:
		msg := strings.TrimSpace(e.Text)
		if msg == "" {
			msg = turnErrorFallback
		}
		t := turnStatusExt(s)
		t.mu.Lock()
		t.bySess[sessionID] = turnErrorState{errored: true, lastErr: msg}
		t.mu.Unlock()
	case agent.Retrying:
		t := turnStatusExt(s)
		t.mu.Lock()
		delete(t.bySess, sessionID)
		t.mu.Unlock()
	}
}

// takeTurnError returns the error the finishing turn of sessionID reported
// (errored is false when it reported none) and resets the state for the next
// turn. Call it once per TurnDone.
func (s *Shell) takeTurnError(sessionID string) (errText string, errored bool) {
	if s == nil {
		return "", false
	}
	sessionID = normalizeSessID(sessionID)
	t := turnStatusExt(s)
	t.mu.Lock()
	st, ok := t.bySess[sessionID]
	delete(t.bySess, sessionID)
	t.mu.Unlock()
	if !ok || !st.errored {
		return "", false
	}
	return st.lastErr, true
}

// expectScheduledOutcome makes the next TurnDone of sessionID record the
// outcome of scheduled task schedID. Safe from any goroutine.
func (s *Shell) expectScheduledOutcome(sessionID, schedID string) {
	if s == nil || strings.TrimSpace(schedID) == "" {
		return
	}
	sessionID = normalizeSessID(sessionID)
	t := turnStatusExt(s)
	t.mu.Lock()
	t.scheduled[sessionID] = schedID
	t.mu.Unlock()
}

// forgetScheduledOutcome drops the expectation set for schedID on sessionID
// (its dispatch failed and was recorded already). Safe from any goroutine.
func (s *Shell) forgetScheduledOutcome(sessionID, schedID string) {
	if s == nil {
		return
	}
	sessionID = normalizeSessID(sessionID)
	t := turnStatusExt(s)
	t.mu.Lock()
	if t.scheduled[sessionID] == schedID {
		delete(t.scheduled, sessionID)
	}
	t.mu.Unlock()
}

// scheduledTurnStatus maps a finished turn to the schedule History status
// and texts: an errored turn is "error" even if it was also aborted (a
// crashed agent reports both), a clean abort is "aborted", the rest "ok".
func scheduledTurnStatus(aborted bool, errText string, errored bool, reply string) (status, summary, errMsg string) {
	switch {
	case errored:
		return "error", "", errText
	case aborted:
		return "aborted", "scheduled run aborted", ""
	default:
		summary = oneLine(strings.TrimSpace(reply), 180)
		if summary == "" {
			summary = "completed"
		}
		return "ok", summary, ""
	}
}

// finishScheduledTurn records the History entry of a scheduled prompt that
// was dispatched into sessionID, if one is pending. Call it on the UI thread
// at TurnDone with the state taken by takeTurnError.
func (s *Shell) finishScheduledTurn(sessionID string, aborted bool, errText string, errored bool, reply string) {
	if s == nil {
		return
	}
	sessionID = normalizeSessID(sessionID)
	t := turnStatusExt(s)
	t.mu.Lock()
	schedID, ok := t.scheduled[sessionID]
	delete(t.scheduled, sessionID)
	t.mu.Unlock()
	if !ok || s.data == nil || s.data.Schedules == nil {
		return
	}
	status, summary, errMsg := scheduledTurnStatus(aborted, errText, errored, reply)
	s.data.Schedules.RecordRunSummary(schedID, status, summary, errMsg)
}

// existingSessionBackend returns the backend already serving sessionID
// without spawning one (backendForSession would start a fresh runtime for a
// session whose backend was just cleaned up). It returns nil when the session
// has no live dedicated backend. Call it on the UI thread.
func (s *Shell) existingSessionBackend(sessionID string) agent.Backend {
	sessionID = normalizeSessID(sessionID)
	if sessionID == mainSessionID {
		return s.backend
	}
	if isSyncedRec(s.sessionByID(sessionID)) {
		// Synced threads run on the team server; their spend is not ours.
		return nil
	}
	if s.backendFactory == nil {
		return s.backend
	}
	s.sessRT.mu.Lock()
	b := s.sessRT.backends[sessionID]
	s.sessRT.mu.Unlock()
	return b
}
