package shell

import (
	"log"
	"math"
	"path/filepath"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/bgmgr"
)

// Daily unattended spend cap.
//
// Turns that start without the user (scheduled prompt runs, check-script
// wakeups, background watchdog wakeups) are charged to a per-local-day ledger
// (bgmgr.SpendLedger, persisted in <workspace>/unattended_spend.json). Before
// such a turn is launched, unattendedSpendGate refuses it once today's total
// has reached Settings.UnattendedDailySpendCapUSD.
//
// A run's cost is the growth of its backend's agent.SessionUsage.Cost between
// beginUnattendedRun (at launch, or when a cron-* turn goes Busy) and
// settleUnattendedRun (at TurnDone). Ephemeral cron-* backends start at zero,
// so their whole session cost is the run's cost. Runs already in flight are
// not refused retroactively, so concurrent runs can overshoot the cap by at
// most their own cost.

// unattendedSpendFile is the ledger's file name under the workspace root.
const unattendedSpendFile = "unattended_spend.json"

// EffectiveUnattendedDailySpendCapUSD returns the daily budget for unattended
// turns and whether a cap applies: 0 (unset) means
// bgmgr.DefaultUnattendedDailySpendCapUSD, a negative value turns the cap off.
func (s Settings) EffectiveUnattendedDailySpendCapUSD() (capUSD float64, enabled bool) {
	v := s.UnattendedDailySpendCapUSD
	switch {
	case math.IsNaN(v) || v == 0:
		return bgmgr.DefaultUnattendedDailySpendCapUSD, true
	case v < 0:
		return 0, false
	default:
		return v, true
	}
}

type unattendedSpendState struct {
	mu        sync.Mutex
	ledger    *bgmgr.SpendLedger
	baselines map[string]float64 // session ID → backend session cost when its unattended run started
}

var (
	spendExtMu  sync.Mutex
	spendExtMap = map[*Shell]*unattendedSpendState{}
)

func spendExt(s *Shell) *unattendedSpendState {
	spendExtMu.Lock()
	defer spendExtMu.Unlock()
	st, ok := spendExtMap[s]
	if !ok {
		st = &unattendedSpendState{baselines: map[string]float64{}}
		spendExtMap[s] = st
	}
	return st
}

// unattendedSpendPath is where the ledger lives: the workspace root, else the
// app data folder, else nowhere (memory only).
func (s *Shell) unattendedSpendPath() string {
	switch {
	case s.mem != nil:
		return filepath.Join(s.mem.Root(), unattendedSpendFile)
	case s.dir != nil:
		return filepath.Join(s.dir.Path(), unattendedSpendFile)
	default:
		return ""
	}
}

// spendClock is the local clock the ledger keys days by.
func (s *Shell) spendClock() time.Time {
	if s.data != nil {
		return s.data.Now()
	}
	return time.Now()
}

// unattendedSpendLedger opens the ledger on first use. Safe from any goroutine.
func (s *Shell) unattendedSpendLedger() *bgmgr.SpendLedger {
	st := spendExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.ledger == nil {
		st.ledger = bgmgr.OpenSpendLedger(s.unattendedSpendPath(), s.spendClock)
		if err := st.ledger.LoadError(); err != nil {
			log.Printf("shell: %v", err)
		}
	}
	return st.ledger
}

// unattendedSpendGate returns a *bgmgr.SpendCapError ("daily unattended spend
// cap reached: $X.XX of $Y.YY") when no further unattended turn may start
// today, and nil otherwise. Safe from any goroutine.
func (s *Shell) unattendedSpendGate() error {
	var set Settings
	if s.settings != nil {
		set = s.settings.get()
	}
	capUSD, enabled := set.EffectiveUnattendedDailySpendCapUSD()
	if !enabled {
		return nil
	}
	return s.unattendedSpendLedger().Check(capUSD)
}

// backendSessionCost reads the backend's cumulative session cost in USD.
func backendSessionCost(b agent.Backend) (float64, bool) {
	sp, ok := b.(agent.StatsProvider)
	if !ok || sp == nil {
		return 0, false
	}
	c := sp.SessionStats().Cost
	if math.IsNaN(c) || math.IsInf(c, 0) || c < 0 {
		return 0, false
	}
	return c, true
}

// beginUnattendedRun marks sessionID's next TurnDone as the end of an
// unattended run and takes the cost baseline from b (nil, or a backend
// without stats, counts from zero). A run already begun keeps its baseline.
// Call it on the UI thread.
func (s *Shell) beginUnattendedRun(sessionID string, b agent.Backend) {
	sessionID = normalizeSessID(sessionID)
	st := spendExt(s)
	st.mu.Lock()
	_, running := st.baselines[sessionID]
	st.mu.Unlock()
	if running {
		return
	}
	base, _ := backendSessionCost(b)
	st.mu.Lock()
	if _, raced := st.baselines[sessionID]; !raced {
		st.baselines[sessionID] = base
	}
	st.mu.Unlock()
}

// abandonUnattendedRun forgets a run whose launch failed. Safe from any
// goroutine.
func (s *Shell) abandonUnattendedRun(sessionID string) {
	sessionID = normalizeSessID(sessionID)
	st := spendExt(s)
	st.mu.Lock()
	delete(st.baselines, sessionID)
	st.mu.Unlock()
}

// settleUnattendedRun charges the run begun on sessionID, if any, to today's
// ledger. Call it on the UI thread at TurnDone, before the session's backend
// is cleaned up.
func (s *Shell) settleUnattendedRun(sessionID string) {
	sessionID = normalizeSessID(sessionID)
	st := spendExt(s)
	st.mu.Lock()
	base, ok := st.baselines[sessionID]
	delete(st.baselines, sessionID)
	st.mu.Unlock()
	if !ok {
		return
	}
	cost := 0.0
	if after, ok := backendSessionCost(s.existingSessionBackend(sessionID)); ok {
		cost = after - base
		if cost < 0 {
			// The backend's totals were reset during the run (a new session
			// file); all it reports now was spent by this run.
			cost = after
		}
	}
	if err := s.unattendedSpendLedger().Record(cost); err != nil {
		log.Printf("shell: record unattended spend for %s: %v", sessionID, err)
	}
}
