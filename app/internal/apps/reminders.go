package apps

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// Reminder fires a notification at a time. It can stand alone or link to a
// Todo, a CalendarEvent, and a Project.
type Reminder struct {
	ID            string     `json:"id"`
	Text          string     `json:"text"`
	At            time.Time  `json:"at"`
	Fired         bool       `json:"fired"`
	FiredAt       *time.Time `json:"fired_at,omitempty"`
	Seen          bool       `json:"seen"` // the user opened the panel after it fired
	ProjectID     string     `json:"project_id,omitempty"`
	LinkedTodoID  string     `json:"linked_todo_id,omitempty"`
	LinkedEventID string     `json:"linked_event_id,omitempty"`
}

// Reminders is the reminder list.
type Reminders struct {
	d     *Data
	dir   *store.Dir
	mu    sync.Mutex
	items []Reminder
}

func openReminders(d *Data, dir *store.Dir) (*Reminders, error) {
	r := &Reminders{d: d, dir: dir}
	return r, dir.Load("reminders.json", &r.items)
}

func (r *Reminders) saveLocked() error { return r.dir.Save("reminders.json", r.items) }

// Set adds a reminder and returns it with an undo.
func (r *Reminders) Set(text string, at time.Time) (Reminder, func(), error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Reminder{}, nil, fmt.Errorf("text must not be empty")
	}
	now := r.d.Now()
	if at.Before(now.Add(-time.Minute)) {
		return Reminder{}, nil, fmt.Errorf("time %s is in the past (now is %s)", at.Format(time.RFC3339), now.Format(time.RFC3339))
	}
	rem := Reminder{ID: NewID("r"), Text: text, At: at}
	r.mu.Lock()
	r.items = append(r.items, rem)
	err := r.saveLocked()
	r.mu.Unlock()
	if err != nil {
		return Reminder{}, nil, err
	}
	r.d.changed("reminder")
	return rem, func() { r.Cancel([]string{rem.ID}) }, nil
}

// Upcoming returns reminders not yet fired, soonest first.
func (r *Reminders) Upcoming() []Reminder {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Reminder
	for _, x := range r.items {
		if !x.Fired {
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b Reminder) int { return a.At.Compare(b.At) })
	return out
}

// Today returns today's reminders, fired or not, by time.
func (r *Reminders) Today() []Reminder {
	now := r.d.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Reminder
	for _, x := range r.items {
		if sameDay(x.At, now) {
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b Reminder) int { return a.At.Compare(b.At) })
	return out
}

// Unseen returns fired reminders the user has not seen yet.
func (r *Reminders) Unseen() []Reminder {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Reminder
	for _, x := range r.items {
		if x.Fired && !x.Seen {
			out = append(out, x)
		}
	}
	return out
}

// MarkSeen marks every fired reminder as seen.
func (r *Reminders) MarkSeen() {
	r.mu.Lock()
	changed := false
	for i := range r.items {
		if r.items[i].Fired && !r.items[i].Seen {
			r.items[i].Seen = true
			changed = true
		}
	}
	if changed {
		_ = r.saveLocked()
	}
	r.mu.Unlock()
	if changed {
		r.d.changed("reminder")
	}
}

// Due marks reminders whose time has come as fired and returns them.
func (r *Reminders) Due() []Reminder {
	now := r.d.Now()
	r.mu.Lock()
	var out []Reminder
	for i := range r.items {
		x := &r.items[i]
		if !x.Fired && !x.At.After(now) {
			x.Fired = true
			at := now
			x.FiredAt = &at
			out = append(out, *x)
		}
	}
	if len(out) > 0 {
		_ = r.saveLocked()
	}
	r.mu.Unlock()
	if len(out) > 0 {
		r.d.changed("reminder")
	}
	return out
}

// Next returns the time of the next reminder, if any.
func (r *Reminders) Next() (time.Time, bool) {
	up := r.Upcoming()
	if len(up) == 0 {
		return time.Time{}, false
	}
	return up[0].At, true
}

// Snooze moves a reminder later and makes it pending again.
func (r *Reminders) Snooze(id string, d time.Duration) (Reminder, bool) {
	now := r.d.Now()
	r.mu.Lock()
	var out Reminder
	ok := false
	for i := range r.items {
		x := &r.items[i]
		if x.ID == id {
			x.At, x.Fired, x.FiredAt, x.Seen = now.Add(d), false, nil, false
			out, ok = *x, true
		}
	}
	_ = r.saveLocked()
	r.mu.Unlock()
	if ok {
		r.d.changed("reminder")
	}
	return out, ok
}

// Cancel removes reminders and returns them with an undo.
func (r *Reminders) Cancel(ids []string) ([]Reminder, func(), error) {
	r.mu.Lock()
	var kept, removed []Reminder
	for _, x := range r.items {
		if contains(ids, x.ID) {
			removed = append(removed, x)
		} else {
			kept = append(kept, x)
		}
	}
	r.items = kept
	err := r.saveLocked()
	r.mu.Unlock()
	if len(removed) > 0 {
		r.d.changed("reminder")
	}
	return removed, func() {
		r.mu.Lock()
		r.items = append(r.items, removed...)
		_ = r.saveLocked()
		r.mu.Unlock()
		r.d.changed("reminder")
	}, err
}

// Get returns one reminder.
func (r *Reminders) Get(id string) (Reminder, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.items {
		if x.ID == id {
			return x, true
		}
	}
	return Reminder{}, false
}

// Summary is short state text for the agent.
func (r *Reminders) Summary() string {
	up := r.Upcoming()
	if len(up) == 0 {
		return "no upcoming reminders"
	}
	return fmt.Sprintf("%d upcoming, next %s", len(up), DayLabel(up[0].At, true, r.d.Now()))
}

// All returns every reminder sorted by time ascending.
func (r *Reminders) All() []Reminder {
	r.mu.Lock()
	out := slices.Clone(r.items)
	r.mu.Unlock()
	slices.SortFunc(out, func(a, b Reminder) int { return a.At.Compare(b.At) })
	return out
}

// SetLinked creates a reminder optionally linked to a Project, Todo, and/or CalendarEvent.
func (r *Reminders) SetLinked(text string, at time.Time, projectID, todoID, eventID string) (Reminder, func(), error) {
	rem, undo, err := r.Set(text, at)
	if err != nil {
		return Reminder{}, nil, err
	}
	if projectID != "" || todoID != "" || eventID != "" {
		_ = r.LinkWithProject(rem.ID, projectID, todoID, eventID)
		if updated, ok := r.Get(rem.ID); ok {
			rem = updated
		}
	}
	return rem, undo, nil
}

// Link updates linked Todo/CalendarEvent IDs on a reminder.
func (r *Reminders) Link(remID, todoID, eventID string) error {
	return r.LinkWithProject(remID, "", todoID, eventID)
}

// LinkWithProject updates Project, Todo, and CalendarEvent links on a reminder.
func (r *Reminders) LinkWithProject(remID, projectID, todoID, eventID string) error {
	r.mu.Lock()
	found := false
	for i := range r.items {
		if r.items[i].ID == remID {
			if projectID != "" {
				r.items[i].ProjectID = strings.TrimSpace(projectID)
			}
			if todoID != "" {
				r.items[i].LinkedTodoID = strings.TrimSpace(todoID)
			}
			if eventID != "" {
				r.items[i].LinkedEventID = strings.TrimSpace(eventID)
			}
			found = true
			break
		}
	}
	if !found {
		r.mu.Unlock()
		return fmt.Errorf("reminder %q not found", remID)
	}
	err := r.saveLocked()
	r.mu.Unlock()
	if err == nil {
		r.d.changed("reminder")
		if todoID != "" && r.d != nil && r.d.Todos != nil {
			_ = r.d.Todos.LinkReminder(todoID, remID)
		}
	}
	return err
}
