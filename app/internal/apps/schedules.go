package apps

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// ScheduleKind selects one-shot vs recurring execution.
type ScheduleKind string

const (
	ScheduleOnce     ScheduleKind = "once"
	ScheduleInterval ScheduleKind = "interval"
	ScheduleCron     ScheduleKind = "cron"
)

// ScheduleAction selects what happens when a scheduled task fires.
type ScheduleAction string

const (
	ActionNotify    ScheduleAction = "notify"     // lightweight desktop notification + card (0 LLM cost)
	ActionPrompt    ScheduleAction = "prompt"     // run an agent prompt (also drives Prompt-based web monitoring & watches)
	ActionWikiDream ScheduleAction = "wiki_dream" // run Knowledge-Wiki Analyzer->Organizer dreaming pass
	ActionIdeasScan ScheduleAction = "ideas_scan" // built-in hourly read-all / write-ideas-only background analyzer
)

// ScheduleRunRecord records one execution outcome for Prompt-driven monitors & automations.
type ScheduleRunRecord struct {
	At      time.Time `json:"at"`
	Status  string    `json:"status"`
	Summary string    `json:"summary,omitempty"`
}

// ScheduledTask is one persisted one-shot or recurring task in schedules.json.
type ScheduledTask struct {
	ID              string              `json:"id"`
	Title           string              `json:"title"`
	Kind            ScheduleKind        `json:"kind"`                        // "once" | "interval" | "cron"
	Action          ScheduleAction      `json:"action"`                      // "notify" | "prompt" | "wiki_dream" | "ideas_scan"
	Category        string              `json:"category,omitempty"`          // "watch" | "monitor" | "recurring" | "system"
	Condition       string              `json:"condition,omitempty"`         // for one-shot condition watch (PRO-01): auto-complete when met
	DeliveryMode    string              `json:"delivery_mode,omitempty"`     // "inbox" | "notify" | "both"
	RunAt           *time.Time          `json:"run_at,omitempty"`            // for "once"
	IntervalSeconds int                 `json:"interval_seconds,omitempty"`  // for "interval"
	CronExpr        string              `json:"cron_expr,omitempty"`         // 5-field cron: min hour dom month dow
	Prompt          string              `json:"prompt,omitempty"`            // message or web-monitoring prompt
	TargetSession   string              `json:"target_session,omitempty"`    // default "main"
	MountedProjects []string            `json:"mounted_projects,omitempty"`  // projects in scope when firing
	Enabled         bool                `json:"enabled"`
	Paused          bool                `json:"paused,omitempty"`
	Completed       bool                `json:"completed,omitempty"`
	MaxRuns         int                 `json:"max_runs,omitempty"` // 0 = unlimited for recurring
	RunCount        int                 `json:"run_count"`
	NextRunAt       *time.Time          `json:"next_run_at,omitempty"`
	LastRunAt       *time.Time          `json:"last_run_at,omitempty"`
	LastStatus      string              `json:"last_status,omitempty"`
	LastSummary     string              `json:"last_summary,omitempty"`
	LastError       string              `json:"last_error,omitempty"`
	History         []ScheduleRunRecord `json:"history,omitempty"`
	CreatedAt       time.Time           `json:"created_at"`
}

// NewSchedule is the input to Schedules.Add.
type NewSchedule struct {
	Title           string
	Kind            ScheduleKind
	Action          ScheduleAction
	Category        string
	Condition       string
	DeliveryMode    string
	RunAt           *time.Time
	Interval        time.Duration
	CronExpr        string
	Prompt          string
	TargetSession   string
	MountedProjects []string
	MaxRuns         int
}

type schedulesDisk struct {
	Items []ScheduledTask `json:"items"`
}

// Schedules persists and evaluates one-shot & recurring scheduled tasks.
type Schedules struct {
	data  *Data
	dir   *store.Dir
	mu    sync.RWMutex
	items []ScheduledTask
}

func openSchedules(d *Data, dir *store.Dir) (*Schedules, error) {
	s := &Schedules{data: d, dir: dir}
	var disk schedulesDisk
	if dir != nil {
		if err := loadJSONWithBackup(dir, "schedules.json", &disk); err == nil {
			s.items = disk.Items
		}
	}
	return s, nil
}

func (s *Schedules) saveLocked() error {
	if s.dir == nil {
		return nil
	}
	return s.dir.Save("schedules.json", schedulesDisk{Items: s.items})
}

// Add creates and persists a new one-shot or recurring scheduled task.
func (s *Schedules) Add(in NewSchedule) (ScheduledTask, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return ScheduledTask{}, errors.New("schedule title is required")
	}
	if in.Action == "" {
		if strings.TrimSpace(in.Prompt) != "" {
			in.Action = ActionPrompt
		} else {
			in.Action = ActionNotify
		}
	}
	now := s.data.Now()
	cat := strings.TrimSpace(strings.ToLower(in.Category))
	if cat == "" {
		switch {
		case in.Action == ActionIdeasScan || in.Action == ActionWikiDream:
			cat = "system"
		case strings.TrimSpace(in.Condition) != "":
			cat = "watch"
		case in.Kind == ScheduleOnce:
			cat = "watch"
		default:
			cat = "recurring"
		}
	}
	delivery := strings.TrimSpace(strings.ToLower(in.DeliveryMode))
	if delivery == "" {
		delivery = "inbox"
	}
	task := ScheduledTask{
		ID:              NewID("sc"),
		Title:           title,
		Kind:            in.Kind,
		Action:          in.Action,
		Category:        cat,
		Condition:       strings.TrimSpace(in.Condition),
		DeliveryMode:    delivery,
		Prompt:          strings.TrimSpace(in.Prompt),
		TargetSession:   strings.TrimSpace(in.TargetSession),
		MountedProjects: slices.Clone(in.MountedProjects),
		Enabled:         true,
		MaxRuns:         in.MaxRuns,
		CreatedAt:       now,
	}
	if task.TargetSession == "" {
		task.TargetSession = "main"
	}

	switch in.Kind {
	case ScheduleOnce:
		if in.RunAt == nil || in.RunAt.IsZero() {
			return ScheduledTask{}, errors.New("one-shot schedule requires run_at")
		}
		at := *in.RunAt
		task.RunAt = &at
		task.NextRunAt = &at
		task.MaxRuns = 1
	case ScheduleInterval:
		if in.Interval < 10*time.Second {
			return ScheduledTask{}, errors.New("interval must be at least 10 seconds")
		}
		task.IntervalSeconds = int(in.Interval.Seconds())
		next := now.Add(in.Interval)
		task.NextRunAt = &next
	case ScheduleCron:
		expr := strings.TrimSpace(in.CronExpr)
		next, err := NextCronTime(expr, now)
		if err != nil {
			return ScheduledTask{}, fmt.Errorf("invalid cron expression %q: %w", expr, err)
		}
		task.CronExpr = expr
		task.NextRunAt = &next
	default:
		return ScheduledTask{}, fmt.Errorf("unsupported schedule kind %q (use once, interval, or cron)", in.Kind)
	}

	s.mu.Lock()
	s.items = append(s.items, task)
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return ScheduledTask{}, err
	}
	s.data.changed("schedule")
	return task, nil
}

// List returns all scheduled tasks ordered by active first, then next run time.
func (s *Schedules) List(includeCompleted bool) []ScheduledTask {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []ScheduledTask
	for _, it := range s.items {
		if !includeCompleted && it.Completed {
			continue
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Completed != out[j].Completed {
			return !out[i].Completed
		}
		if out[i].Paused != out[j].Paused {
			return !out[i].Paused
		}
		if out[i].NextRunAt != nil && out[j].NextRunAt != nil {
			return out[i].NextRunAt.Before(*out[j].NextRunAt)
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// Get fetches one scheduled task by ID.
func (s *Schedules) Get(id string) (ScheduledTask, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, it := range s.items {
		if it.ID == id {
			return it, true
		}
	}
	return ScheduledTask{}, false
}

// SetPaused pauses or resumes a scheduled task.
func (s *Schedules) SetPaused(id string, paused bool) (ScheduledTask, error) {
	s.mu.Lock()
	var found *ScheduledTask
	for i := range s.items {
		if s.items[i].ID == id {
			s.items[i].Paused = paused
			if !paused && !s.items[i].Completed {
				s.recomputeNextLocked(&s.items[i], s.data.Now())
			}
			cp := s.items[i]
			found = &cp
			break
		}
	}
	if found == nil {
		s.mu.Unlock()
		return ScheduledTask{}, fmt.Errorf("schedule %q not found", id)
	}
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return ScheduledTask{}, err
	}
	s.data.changed("schedule")
	return *found, nil
}

// Delete removes a scheduled task by ID.
func (s *Schedules) Delete(id string) error {
	s.mu.Lock()
	idx := slices.IndexFunc(s.items, func(it ScheduledTask) bool { return it.ID == id })
	if idx < 0 {
		s.mu.Unlock()
		return fmt.Errorf("schedule %q not found", id)
	}
	s.items = slices.Delete(s.items, idx, idx+1)
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.data.changed("schedule")
	return nil
}

// Due returns all active, unpaused schedules whose NextRunAt <= now, advancing
// their RunCount and NextRunAt atomically so each trigger fires once.
func (s *Schedules) Due() []ScheduledTask {
	now := s.data.Now()
	s.mu.Lock()
	var fired []ScheduledTask
	changed := false
	for i := range s.items {
		it := &s.items[i]
		if !it.Enabled || it.Paused || it.Completed || it.NextRunAt == nil {
			continue
		}
		if !it.NextRunAt.After(now) {
			t := now
			it.LastRunAt = &t
			it.RunCount++
			it.LastStatus = "fired"
			it.LastError = ""
			s.advanceAfterFireLocked(it, now)
			fired = append(fired, *it)
			changed = true
		}
	}
	if changed {
		_ = s.saveLocked()
	}
	s.mu.Unlock()
	if changed {
		s.data.changed("schedule")
	}
	return fired
}

// TriggerNow fires a schedule immediately without altering its recurring cadence
// (respecting Enabled, Paused, Completed, and MaxRuns limits).
func (s *Schedules) TriggerNow(id string) (ScheduledTask, error) {
	now := s.data.Now()
	s.mu.Lock()
	var fired *ScheduledTask
	var stateErr error
	for i := range s.items {
		if s.items[i].ID == id {
			it := &s.items[i]
			if it.Completed {
				stateErr = fmt.Errorf("schedule %q is already completed", id)
				break
			}
			if it.Paused {
				stateErr = fmt.Errorf("schedule %q is paused", id)
				break
			}
			if !it.Enabled {
				stateErr = fmt.Errorf("schedule %q is disabled", id)
				break
			}
			if it.MaxRuns > 0 && it.RunCount >= it.MaxRuns {
				it.Completed = true
				it.NextRunAt = nil
				_ = s.saveLocked()
				stateErr = fmt.Errorf("schedule %q has reached max_runs (%d)", id, it.MaxRuns)
				break
			}
			t := now
			it.LastRunAt = &t
			it.RunCount++
			it.LastStatus = "manual_run"
			if it.Kind == ScheduleOnce || (it.MaxRuns > 0 && it.RunCount >= it.MaxRuns) {
				it.Completed = true
				it.NextRunAt = nil
			}
			cp := *it
			fired = &cp
			break
		}
	}
	if stateErr != nil {
		s.mu.Unlock()
		return ScheduledTask{}, stateErr
	}
	if fired == nil {
		s.mu.Unlock()
		return ScheduledTask{}, fmt.Errorf("schedule %q not found", id)
	}
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return ScheduledTask{}, err
	}
	s.data.changed("schedule")
	return *fired, nil
}

// RecordOutcome stores the result of executing a scheduled task.
func (s *Schedules) RecordOutcome(id, status, errMsg string) {
	s.RecordRunSummary(id, status, "", errMsg)
}

// RecordRunSummary records execution status + human-readable summary into History.
func (s *Schedules) RecordRunSummary(id, status, summary, errMsg string) {
	now := s.data.Now()
	s.mu.Lock()
	changed := false
	for i := range s.items {
		if s.items[i].ID == id {
			s.items[i].LastStatus = status
			s.items[i].LastError = errMsg
			if strings.TrimSpace(summary) != "" {
				s.items[i].LastSummary = strings.TrimSpace(summary)
			}
			rec := ScheduleRunRecord{At: now, Status: status, Summary: strings.TrimSpace(summary)}
			if rec.Summary == "" && errMsg != "" {
				rec.Summary = errMsg
			}
			s.items[i].History = append([]ScheduleRunRecord{rec}, s.items[i].History...)
			if len(s.items[i].History) > 20 {
				s.items[i].History = s.items[i].History[:20]
			}
			changed = true
			break
		}
	}
	if changed {
		_ = s.saveLocked()
	}
	s.mu.Unlock()
	if changed {
		s.data.changed("schedule")
	}
}

// CompleteWatch marks a condition-watch automation as completed once its target
// condition is met (PRD PRO-01).
func (s *Schedules) CompleteWatch(id, summary string) (ScheduledTask, error) {
	now := s.data.Now()
	s.mu.Lock()
	var found *ScheduledTask
	for i := range s.items {
		if s.items[i].ID == id {
			s.items[i].Completed = true
			s.items[i].NextRunAt = nil
			s.items[i].LastStatus = "completed"
			s.items[i].LastSummary = strings.TrimSpace(summary)
			s.items[i].History = append([]ScheduleRunRecord{{At: now, Status: "completed", Summary: strings.TrimSpace(summary)}}, s.items[i].History...)
			if len(s.items[i].History) > 20 {
				s.items[i].History = s.items[i].History[:20]
			}
			cp := s.items[i]
			found = &cp
			break
		}
	}
	if found == nil {
		s.mu.Unlock()
		return ScheduledTask{}, fmt.Errorf("schedule %q not found", id)
	}
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return ScheduledTask{}, err
	}
	s.data.changed("schedule")
	return *found, nil
}

// EnsureBuiltinIdeasSchedule ensures the built-in hourly Ideas background
// analysis task exists (never duplicates; preserves user pause state).
func (s *Schedules) EnsureBuiltinIdeasSchedule() (ScheduledTask, error) {
	s.mu.RLock()
	for _, it := range s.items {
		if it.Action == ActionIdeasScan {
			cp := it
			s.mu.RUnlock()
			return cp, nil
		}
	}
	s.mu.RUnlock()
	return s.Add(NewSchedule{
		Title:        "Ideas 主动洞察扫描",
		Kind:         ScheduleInterval,
		Action:       ActionIdeasScan,
		Category:     "system",
		DeliveryMode: "inbox",
		Interval:     time.Hour,
		Prompt:       "Hourly read-all / write-ideas-only background scan (zero-noise: emit nothing if no genuine high-signal idea exists).",
	})
}

// NextUpcoming returns the soonest active NextRunAt across all schedules.
func (s *Schedules) NextUpcoming() *time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var soonest *time.Time
	for _, it := range s.items {
		if !it.Enabled || it.Paused || it.Completed || it.NextRunAt == nil {
			continue
		}
		if soonest == nil || it.NextRunAt.Before(*soonest) {
			cp := *it.NextRunAt
			soonest = &cp
		}
	}
	return soonest
}

func (s *Schedules) advanceAfterFireLocked(it *ScheduledTask, now time.Time) {
	if it.Kind == ScheduleOnce || (it.MaxRuns > 0 && it.RunCount >= it.MaxRuns) {
		it.Completed = true
		it.NextRunAt = nil
		return
	}
	s.recomputeNextLocked(it, now)
}

func (s *Schedules) recomputeNextLocked(it *ScheduledTask, after time.Time) {
	switch it.Kind {
	case ScheduleOnce:
		if it.RunAt != nil && !it.Completed {
			at := *it.RunAt
			it.NextRunAt = &at
		}
	case ScheduleInterval:
		d := time.Duration(it.IntervalSeconds) * time.Second
		if d < 10*time.Second {
			d = time.Minute
		}
		next := after.Add(d)
		it.NextRunAt = &next
	case ScheduleCron:
		if next, err := NextCronTime(it.CronExpr, after); err == nil {
			it.NextRunAt = &next
		} else {
			it.LastError = err.Error()
			it.Paused = true
		}
	}
}

// NextCronTime computes the next wall-clock timestamp strictly after `after`
// matching a standard 5-field cron expression: `minute hour dom month dow`.
// Supports `*`, `*/n`, `a-b`, `a-b/n`, and comma lists `a,b,c` (dow 0 or 7 = Sun).
func NextCronTime(expr string, after time.Time) (time.Time, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return time.Time{}, fmt.Errorf("expected 5 fields (min hour dom month dow), got %d", len(fields))
	}
	mins, err := parseCronField(fields[0], 0, 59, false)
	if err != nil {
		return time.Time{}, fmt.Errorf("minute: %w", err)
	}
	hours, err := parseCronField(fields[1], 0, 23, false)
	if err != nil {
		return time.Time{}, fmt.Errorf("hour: %w", err)
	}
	doms, err := parseCronField(fields[2], 1, 31, false)
	if err != nil {
		return time.Time{}, fmt.Errorf("day-of-month: %w", err)
	}
	months, err := parseCronField(fields[3], 1, 12, false)
	if err != nil {
		return time.Time{}, fmt.Errorf("month: %w", err)
	}
	dows, err := parseCronField(fields[4], 0, 6, true)
	if err != nil {
		return time.Time{}, fmt.Errorf("day-of-week: %w", err)
	}

	// Start searching at the next whole minute strictly after `after`, using
	// wall-clock time.Date arithmetic so non-UTC offsets (e.g. UTC+05:30) align
	// cleanly on local hour/minute boundaries.
	cur := time.Date(after.Year(), after.Month(), after.Day(), after.Hour(), after.Minute(), 0, 0, after.Location()).Add(time.Minute)
	// Use a 5-year horizon so leap-year dates like Feb 29 always resolve.
	limit := cur.AddDate(5, 0, 0)
	for cur.Before(limit) {
		if !months[int(cur.Month())] {
			cur = time.Date(cur.Year(), cur.Month()+1, 1, 0, 0, 0, 0, cur.Location())
			continue
		}
		if !doms[cur.Day()] || !dows[int(cur.Weekday())] {
			cur = time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, cur.Location())
			continue
		}
		if !hours[cur.Hour()] {
			cur = time.Date(cur.Year(), cur.Month(), cur.Day(), cur.Hour()+1, 0, 0, 0, cur.Location())
			continue
		}
		if !mins[cur.Minute()] {
			cur = cur.Add(time.Minute)
			continue
		}
		return cur, nil
	}
	return time.Time{}, errors.New("no matching cron occurrence within 5 years")
}

func parseCronField(spec string, minV, maxV int, wrapSeven bool) (map[int]bool, error) {
	out := map[int]bool{}
	maxBound := maxV
	if wrapSeven {
		maxBound = 7
	}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, errors.New("empty item")
		}
		step := 1
		rangePart := part
		hasSlash := strings.Contains(part, "/")
		if hasSlash {
			lhs, rhs, _ := strings.Cut(part, "/")
			st, err := strconv.Atoi(rhs)
			if err != nil || st <= 0 {
				return nil, fmt.Errorf("invalid step %q", rhs)
			}
			step = st
			rangePart = lhs
		}
		lo, hi := minV, maxV
		switch {
		case rangePart == "*" || rangePart == "":
			// full range
		case strings.Contains(rangePart, "-"):
			a, b, _ := strings.Cut(rangePart, "-")
			v1, err1 := strconv.Atoi(a)
			v2, err2 := strconv.Atoi(b)
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("invalid range %q", rangePart)
			}
			lo, hi = v1, v2
		default:
			v, err := strconv.Atoi(rangePart)
			if err != nil {
				return nil, fmt.Errorf("invalid value %q", rangePart)
			}
			if wrapSeven && v == 7 {
				v = 0
			}
			lo, hi = v, v
			if hasSlash {
				hi = maxV
			}
		}
		if lo < minV || hi > maxBound || lo > hi {
			return nil, fmt.Errorf("range %d-%d out of bounds [%d,%d]", lo, hi, minV, maxBound)
		}
		for v := lo; v <= hi; v += step {
			if wrapSeven && v == 7 {
				out[0] = true
			} else {
				out[v] = true
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("matches no values")
	}
	return out, nil
}
