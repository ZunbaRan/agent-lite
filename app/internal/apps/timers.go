package apps

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// TimerKind tells a plain timer from a focus session.
type TimerKind string

const (
	KindTimer TimerKind = "timer"
	KindFocus TimerKind = "focus"
	KindBreak TimerKind = "break"
)

// Timer counts down. A paused timer keeps its time left in Left; a
// running one has its end time in End. Both survive a restart.
type Timer struct {
	ID       string        `json:"id"`
	Label    string        `json:"label"`
	Kind     TimerKind     `json:"kind"`
	Length   time.Duration `json:"length"`
	End      time.Time     `json:"end"`
	Paused   bool          `json:"paused"`
	Left     time.Duration `json:"left"`
	Done     bool          `json:"done"`
	Started  time.Time     `json:"started"`
	Finished *time.Time    `json:"finished,omitempty"`
}

// Remaining is the time left at now.
func (t Timer) Remaining(now time.Time) time.Duration {
	if t.Done {
		return 0
	}
	if t.Paused {
		return t.Left
	}
	return max(0, t.End.Sub(now))
}

// Progress is how far along the timer is, 0..1.
func (t Timer) Progress(now time.Time) float64 {
	if t.Length <= 0 {
		return 1
	}
	return 1 - float64(t.Remaining(now))/float64(t.Length)
}

// Title is the label, or a default for the kind.
func (t Timer) Title() string {
	if t.Label != "" {
		return t.Label
	}
	switch t.Kind {
	case KindFocus:
		return "Focus"
	case KindBreak:
		return "Break"
	}
	return "Timer"
}

// Timers holds running and recently finished timers.
type Timers struct {
	d     *Data
	dir   *store.Dir
	mu    sync.Mutex
	items []Timer
}

func openTimers(d *Data, dir *store.Dir) (*Timers, error) {
	t := &Timers{d: d, dir: dir}
	return t, dir.Load("timers.json", &t.items)
}

func (t *Timers) saveLocked() error { return t.dir.Save("timers.json", t.items) }

// DefaultFocus is the length of a focus session when none is given.
const DefaultFocus = 25 * time.Minute

// Start starts a timer.
func (t *Timers) Start(length time.Duration, label string, kind TimerKind) (Timer, error) {
	if kind == "" {
		kind = KindTimer
	}
	if length <= 0 && kind == KindFocus {
		length = DefaultFocus
	}
	if length < time.Second || length > 24*time.Hour {
		return Timer{}, fmt.Errorf("length must be between 1 second and 24 hours, got %s", length)
	}
	now := t.d.Now()
	tm := Timer{ID: NewID("tm"), Label: strings.TrimSpace(label), Kind: kind, Length: length, End: now.Add(length), Started: now}
	t.mu.Lock()
	t.items = append(t.items, tm)
	err := t.saveLocked()
	t.mu.Unlock()
	if err != nil {
		return Timer{}, err
	}
	t.d.changed("timer")
	return tm, nil
}

// Running returns timers not done, ending first first.
func (t *Timers) Running() []Timer {
	now := t.d.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Timer
	for _, x := range t.items {
		if !x.Done {
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b Timer) int { return cmp.Compare(a.Remaining(now), b.Remaining(now)) })
	return out
}

// Get returns one timer.
func (t *Timers) Get(id string) (Timer, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, x := range t.items {
		if x.ID == id {
			return x, true
		}
	}
	return Timer{}, false
}

func (t *Timers) edit(id string, fn func(x *Timer, now time.Time)) (Timer, bool) {
	now := t.d.Now()
	t.mu.Lock()
	var out Timer
	ok := false
	for i := range t.items {
		if t.items[i].ID == id && !t.items[i].Done {
			fn(&t.items[i], now)
			out, ok = t.items[i], true
		}
	}
	if ok {
		_ = t.saveLocked()
	}
	t.mu.Unlock()
	if ok {
		t.d.changed("timer")
	}
	return out, ok
}

// Pause pauses or resumes a timer.
func (t *Timers) Pause(id string, paused bool) (Timer, bool) {
	return t.edit(id, func(x *Timer, now time.Time) {
		if paused && !x.Paused {
			x.Left, x.Paused = max(0, x.End.Sub(now)), true
		} else if !paused && x.Paused {
			x.End, x.Paused = now.Add(x.Left), false
		}
	})
}

// Extend adds positive duration to a timer.
func (t *Timers) Extend(id string, d time.Duration) (Timer, bool) {
	if d <= 0 {
		return Timer{}, false
	}
	return t.edit(id, func(x *Timer, now time.Time) {
		x.Length += d
		if x.Paused {
			x.Left += d
		} else {
			x.End = x.End.Add(d)
		}
	})
}

// Cancel stops timers without finishing them and returns them with an undo.
func (t *Timers) Cancel(ids []string) ([]Timer, func()) {
	t.mu.Lock()
	var kept, removed []Timer
	for _, x := range t.items {
		if contains(ids, x.ID) && !x.Done {
			removed = append(removed, x)
		} else {
			kept = append(kept, x)
		}
	}
	t.items = kept
	_ = t.saveLocked()
	t.mu.Unlock()
	if len(removed) > 0 {
		t.d.changed("timer")
	}
	return removed, func() {
		t.mu.Lock()
		t.items = append(t.items, removed...)
		_ = t.saveLocked()
		t.mu.Unlock()
		t.d.changed("timer")
	}
}

// Due finishes timers that have run out and returns them. Finished timers
// older than a day are dropped.
func (t *Timers) Due() []Timer {
	now := t.d.Now()
	t.mu.Lock()
	var out []Timer
	var kept []Timer
	pruned := false
	for _, x := range t.items {
		if !x.Done && !x.Paused && !x.End.After(now) {
			x.Done = true
			at := now
			x.Finished = &at
			out = append(out, x)
		}
		if x.Done && x.Finished != nil && now.Sub(*x.Finished) > 24*time.Hour {
			pruned = true
			continue
		}
		kept = append(kept, x)
	}
	t.items = kept
	if len(out) > 0 || pruned {
		_ = t.saveLocked()
	}
	t.mu.Unlock()
	if len(out) > 0 || pruned {
		t.d.changed("timer")
	}
	return out
}

// Next returns when the next running timer ends.
func (t *Timers) Next() (time.Time, bool) {
	var best time.Time
	found := false
	for _, x := range t.Running() {
		if x.Paused {
			continue
		}
		if !found || x.End.Before(best) {
			best, found = x.End, true
		}
	}
	return best, found
}

// FinishedToday returns focus sessions finished today.
func (t *Timers) FinishedToday() []Timer {
	now := t.d.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Timer
	for _, x := range t.items {
		if x.Done && x.Finished != nil && sameDay(*x.Finished, now) && x.Kind == KindFocus {
			out = append(out, x)
		}
	}
	return out
}

// Summary is short state text for the agent.
func (t *Timers) Summary() string {
	r := t.Running()
	if len(r) == 0 {
		return "no timers running"
	}
	return fmt.Sprintf("%d running, next ends in %s", len(r), FormatClock(r[0].Remaining(t.d.Now())))
}

// FormatClock writes a duration as 4:05 or 1:02:03.
func FormatClock(d time.Duration) string {
	s := int((d + time.Second - 1) / time.Second)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}
