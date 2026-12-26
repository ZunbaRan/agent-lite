package bgmgr

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// DefaultUnattendedDailySpendCapUSD is the daily budget for turns nobody is
// watching (scheduled runs, check-script wakeups, watchdog wakeups) when the
// user has not configured one.
const DefaultUnattendedDailySpendCapUSD = 5.00

// spendDayLayout keys the ledger by local calendar day.
const spendDayLayout = "2006-01-02"

// SpendStatus is the ledger's view of the current local day.
type SpendStatus struct {
	Day      string  // local calendar day, 2006-01-02
	SpentUSD float64 // unattended spend recorded today
	Runs     int     // unattended runs recorded today
	// Locked is set when the persisted ledger could not be read. Unattended
	// runs stay blocked until the next local day instead of silently
	// restarting the count from zero.
	Locked     bool
	LockReason string
}

// SpendCapError reports that an unattended launch was refused.
type SpendCapError struct {
	Day        string
	SpentUSD   float64
	CapUSD     float64
	Locked     bool
	LockReason string
}

func (e *SpendCapError) Error() string {
	msg := fmt.Sprintf("daily unattended spend cap reached: $%.2f of $%.2f", e.SpentUSD, e.CapUSD)
	if e.Locked {
		msg += " (spend ledger unreadable: " + e.LockReason + "; unattended runs paused until the next local day)"
	}
	return msg
}

// spendDisk is the on-disk JSON form of the ledger.
type spendDisk struct {
	Day        string  `json:"day"`
	SpentUSD   float64 `json:"spent_usd"`
	Runs       int     `json:"runs"`
	Locked     bool    `json:"locked,omitempty"`
	LockReason string  `json:"lock_reason,omitempty"`
}

// SpendLedger tracks unattended spend per local calendar day, persisted as a
// small JSON file written atomically (temp file + rename). A ledger with an
// empty path keeps its state in memory only.
//
// Fail-safe: an unreadable or corrupt ledger file never resets the count to
// zero. The bad file is moved aside (<path>.corrupt-<unix>), and the day is
// locked so every Check refuses unattended launches until the next local day.
type SpendLedger struct {
	path string
	now  func() time.Time

	mu      sync.Mutex
	state   spendDisk
	loadErr error
}

// OpenSpendLedger loads the ledger at path. now supplies the local clock (nil
// means time.Now). Problems reading the file are kept in LoadError and lock
// the current day rather than being dropped.
func OpenSpendLedger(path string, now func() time.Time) *SpendLedger {
	if now == nil {
		now = time.Now
	}
	l := &SpendLedger{path: path, now: now}
	today := l.today()
	l.state = spendDisk{Day: today}
	if path == "" {
		return l
	}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return l
	case err != nil:
		l.lockLocked(today, fmt.Sprintf("read %s: %v", filepath.Base(path), err))
		l.loadErr = fmt.Errorf("spend ledger: read %s: %w", path, err)
		return l
	}
	var disk spendDisk
	if err := json.Unmarshal(b, &disk); err != nil {
		l.quarantineLocked(today, fmt.Errorf("decode: %w", err))
		return l
	}
	if err := validateSpendDisk(disk); err != nil {
		l.quarantineLocked(today, err)
		return l
	}
	if disk.Day == today {
		l.state = disk
	}
	return l
}

func validateSpendDisk(d spendDisk) error {
	if _, err := time.Parse(spendDayLayout, d.Day); err != nil {
		return fmt.Errorf("invalid day %q", d.Day)
	}
	if math.IsNaN(d.SpentUSD) || math.IsInf(d.SpentUSD, 0) || d.SpentUSD < 0 {
		return fmt.Errorf("invalid spent_usd %v", d.SpentUSD)
	}
	if d.Runs < 0 {
		return fmt.Errorf("invalid runs %d", d.Runs)
	}
	return nil
}

// quarantineLocked moves a corrupt ledger aside and persists a locked ledger
// for today so a restart cannot reset the count either. Call with l.mu held
// (or before l is shared).
func (l *SpendLedger) quarantineLocked(today string, cause error) {
	backup := fmt.Sprintf("%s.corrupt-%d", l.path, time.Now().UnixNano())
	reason := fmt.Sprintf("corrupt ledger (%v)", cause)
	if err := os.Rename(l.path, backup); err != nil {
		l.lockLocked(today, reason)
		l.loadErr = fmt.Errorf("spend ledger: %s is corrupt (%v) and could not be moved aside: %w", l.path, cause, err)
		return
	}
	reason += "; moved to " + filepath.Base(backup)
	l.lockLocked(today, reason)
	if err := l.saveLocked(); err != nil {
		l.loadErr = fmt.Errorf("spend ledger: %s was corrupt (%v), moved to %s; writing locked ledger failed: %w", l.path, cause, backup, err)
		return
	}
	l.loadErr = fmt.Errorf("spend ledger: %s was corrupt (%v); moved to %s and unattended runs are paused for today", l.path, cause, backup)
}

func (l *SpendLedger) lockLocked(today, reason string) {
	l.state = spendDisk{Day: today, Locked: true, LockReason: reason}
}

// LoadError reports what went wrong reading the persisted ledger, if anything.
func (l *SpendLedger) LoadError() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loadErr
}

func (l *SpendLedger) today() string {
	return l.now().Format(spendDayLayout)
}

// rollLocked starts a fresh day when the local calendar day changed.
func (l *SpendLedger) rollLocked() {
	if today := l.today(); l.state.Day != today {
		l.state = spendDisk{Day: today}
	}
}

// Status returns today's spend.
func (l *SpendLedger) Status() SpendStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rollLocked()
	return SpendStatus{
		Day:        l.state.Day,
		SpentUSD:   l.state.SpentUSD,
		Runs:       l.state.Runs,
		Locked:     l.state.Locked,
		LockReason: l.state.LockReason,
	}
}

// Check reports whether one more unattended run may start under capUSD. It
// returns a *SpendCapError when today's spend has reached the cap or the day
// is locked. A capUSD <= 0, NaN or Inf means no cap applies.
func (l *SpendLedger) Check(capUSD float64) error {
	if capUSD <= 0 || math.IsNaN(capUSD) || math.IsInf(capUSD, 0) {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rollLocked()
	if l.state.Locked || l.state.SpentUSD >= capUSD {
		return &SpendCapError{
			Day:        l.state.Day,
			SpentUSD:   l.state.SpentUSD,
			CapUSD:     capUSD,
			Locked:     l.state.Locked,
			LockReason: l.state.LockReason,
		}
	}
	return nil
}

// Record adds one finished unattended run costing costUSD to today's total
// and persists the ledger. The in-memory total is updated even when writing
// fails, so the cap keeps holding for this process.
func (l *SpendLedger) Record(costUSD float64) error {
	if math.IsNaN(costUSD) || math.IsInf(costUSD, 0) || costUSD < 0 {
		return fmt.Errorf("spend ledger: invalid cost %v", costUSD)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rollLocked()
	l.state.SpentUSD += costUSD
	l.state.Runs++
	return l.saveLocked()
}

func (l *SpendLedger) saveLocked() error {
	if l.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(l.state, "", "  ")
	if err != nil {
		return fmt.Errorf("spend ledger: encode: %w", err)
	}
	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("spend ledger: %w", err)
	}
	f, err := os.CreateTemp(dir, filepath.Base(l.path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("spend ledger: %w", err)
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("spend ledger: write %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("spend ledger: sync %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("spend ledger: close %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, l.path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("spend ledger: rename into %s: %w", l.path, err)
	}
	return nil
}
