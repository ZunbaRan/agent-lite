package apps

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// Todo is one task. It can stand alone or link to a CalendarEvent, Reminder, and Project.
type Todo struct {
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	StartAt         *time.Time `json:"start_at,omitempty"`
	Due             *time.Time `json:"due,omitempty"`
	DueTime         bool       `json:"due_time,omitempty"` // Due has a time of day, not just a date
	Done            bool       `json:"done"`
	DoneAt          *time.Time `json:"done_at,omitempty"`
	Progress        int        `json:"progress,omitempty"` // 0..100 (for Gantt timeline bar)
	Priority        string     `json:"priority,omitempty"` // "high" | "normal" | "low"
	ProjectID       string     `json:"project_id,omitempty"`
	SessionID       string     `json:"session_id,omitempty"`
	CalendarEventID string     `json:"calendar_event_id,omitempty"`
	ReminderID      string     `json:"reminder_id,omitempty"`
	Created         time.Time  `json:"created"`
}

// Overdue reports whether the todo is open and past due at now.
func (t Todo) Overdue(now time.Time) bool {
	if t.Done || t.Due == nil {
		return false
	}
	if t.DueTime {
		return t.Due.Before(now)
	}
	return startOfDay(t.Due.In(now.Location())).Before(startOfDay(now))
}

// DueToday reports whether the todo is open and due today (not overdue).
func (t Todo) DueToday(now time.Time) bool {
	return !t.Done && t.Due != nil && !t.Overdue(now) && sameDay(*t.Due, now)
}

// DueLabel is a short due text: "today 16:00", "tomorrow", "Fri", "Nov 20".
func (t Todo) DueLabel(now time.Time) string {
	if t.Due == nil {
		return ""
	}
	return DayLabel(*t.Due, t.DueTime, now)
}

// Todos is the todo list.
type Todos struct {
	d     *Data
	dir   *store.Dir
	mu    sync.Mutex
	items []Todo
}

func openTodos(d *Data, dir *store.Dir) (*Todos, error) {
	t := &Todos{d: d, dir: dir}
	return t, dir.Load("todos.json", &t.items)
}

func (t *Todos) saveLocked() error { return t.dir.Save("todos.json", t.items) }

// Filter names a view of the list.
type Filter string

const (
	FilterOpen    Filter = "open"
	FilterToday   Filter = "today" // overdue, due today, then undated open ones
	FilterOverdue Filter = "overdue"
	FilterDone    Filter = "done"
	FilterAll     Filter = "all"
)

// ValidFilters lists the filters the tools accept.
var ValidFilters = []Filter{FilterOpen, FilterToday, FilterOverdue, FilterDone, FilterAll}

// List returns the todos in filter, in display order.
func (t *Todos) List(f Filter) []Todo {
	now := t.d.Now()
	t.mu.Lock()
	all := slices.Clone(t.items)
	t.mu.Unlock()
	var out []Todo
	for _, x := range all {
		switch f {
		case FilterOpen, FilterToday:
			if x.Done {
				continue
			}
			if f == FilterToday && x.Due != nil && !x.Overdue(now) && !x.DueToday(now) {
				continue // due later
			}
		case FilterOverdue:
			if !x.Overdue(now) {
				continue
			}
		case FilterDone:
			if !x.Done {
				continue
			}
		}
		out = append(out, x)
	}
	rank := func(x Todo) int {
		switch {
		case x.Done:
			return 4
		case x.Overdue(now):
			return 0
		case x.DueToday(now):
			return 1
		case x.Due == nil:
			return 2
		}
		return 3
	}
	slices.SortStableFunc(out, func(a, b Todo) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		if a.Due != nil && b.Due != nil && !a.Due.Equal(*b.Due) {
			return a.Due.Compare(*b.Due)
		}
		if f == FilterDone && a.DoneAt != nil && b.DoneAt != nil {
			return b.DoneAt.Compare(*a.DoneAt)
		}
		return a.Created.Compare(b.Created)
	})
	return out
}

// Get returns one todo.
func (t *Todos) Get(id string) (Todo, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, x := range t.items {
		if x.ID == id {
			return x, true
		}
	}
	return Todo{}, false
}

// NewTodo is input for Add.
type NewTodo struct {
	Title     string
	Due       *time.Time
	DueTime   bool
	SessionID string
}

// Add adds todos and returns them, plus an undo that removes them.
func (t *Todos) Add(items ...NewTodo) ([]Todo, func(), error) {
	now := t.d.Now()
	var added []Todo
	for i, n := range items {
		title := strings.TrimSpace(n.Title)
		if title == "" {
			return nil, nil, fmt.Errorf("item %d has an empty title", i+1)
		}
		added = append(added, Todo{ID: NewID("t"), Title: title, Due: n.Due, DueTime: n.DueTime,
			SessionID: strings.TrimSpace(n.SessionID),
			Created:   now.Add(time.Duration(i) * time.Millisecond)})
	}
	t.mu.Lock()
	t.items = append(t.items, added...)
	err := t.saveLocked()
	t.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	t.d.changed("todo")
	ids := make([]string, len(added))
	for i, a := range added {
		ids[i] = a.ID
	}
	return added, func() { t.remove(ids) }, nil
}

// SetDone ticks or unticks todos. It returns the todos changed and an undo.
func (t *Todos) SetDone(ids []string, done bool) ([]Todo, func(), error) {
	now := t.d.Now()
	t.mu.Lock()
	var changed []Todo
	prev := map[string]Todo{}
	for i := range t.items {
		x := &t.items[i]
		if contains(ids, x.ID) && x.Done != done {
			prev[x.ID] = *x
			x.Done = done
			if done {
				at := now
				x.DoneAt = &at
			} else {
				x.DoneAt = nil
			}
			changed = append(changed, *x)
		}
	}
	err := t.saveLocked()
	t.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	if len(changed) > 0 {
		t.d.changed("todo")
	}
	return changed, func() { t.restore(prev) }, nil
}

// Update is a change to todos; nil fields stay as they are.
type Update struct {
	Title    *string
	Due      *time.Time
	DueTime  bool
	ClearDue bool
}

// Update changes todos and returns them with an undo.
func (t *Todos) Update(ids []string, u Update) ([]Todo, func(), error) {
	if u.Title != nil && strings.TrimSpace(*u.Title) == "" {
		return nil, nil, fmt.Errorf("title must not be empty")
	}
	t.mu.Lock()
	var changed []Todo
	prev := map[string]Todo{}
	for i := range t.items {
		x := &t.items[i]
		if !contains(ids, x.ID) {
			continue
		}
		prev[x.ID] = *x
		if u.Title != nil {
			x.Title = strings.TrimSpace(*u.Title)
		}
		if u.ClearDue {
			x.Due, x.DueTime = nil, false
		} else if u.Due != nil {
			d := *u.Due
			x.Due, x.DueTime = &d, u.DueTime
		}
		changed = append(changed, *x)
	}
	err := t.saveLocked()
	t.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	if len(changed) > 0 {
		t.d.changed("todo")
	}
	return changed, func() { t.restore(prev) }, nil
}

// Delete removes todos and returns them with an undo that puts them back.
func (t *Todos) Delete(ids []string) ([]Todo, func(), error) {
	removed := t.remove(ids)
	return removed, func() {
		t.mu.Lock()
		t.items = append(t.items, removed...)
		_ = t.saveLocked()
		t.mu.Unlock()
		t.d.changed("todo")
	}, nil
}

func (t *Todos) remove(ids []string) []Todo {
	t.mu.Lock()
	var kept, removed []Todo
	for _, x := range t.items {
		if contains(ids, x.ID) {
			removed = append(removed, x)
		} else {
			kept = append(kept, x)
		}
	}
	t.items = kept
	_ = t.saveLocked()
	t.mu.Unlock()
	if len(removed) > 0 {
		t.d.changed("todo")
	}
	return removed
}

func (t *Todos) restore(prev map[string]Todo) {
	t.mu.Lock()
	for i := range t.items {
		if p, ok := prev[t.items[i].ID]; ok {
			t.items[i] = p
		}
	}
	_ = t.saveLocked()
	t.mu.Unlock()
	t.d.changed("todo")
}

// Summary is short state text for the agent: "3 open, 1 overdue".
func (t *Todos) Summary() string {
	now := t.d.Now()
	open, overdue, today := 0, 0, 0
	for _, x := range t.List(FilterOpen) {
		open++
		if x.Overdue(now) {
			overdue++
		} else if x.DueToday(now) {
			today++
		}
	}
	s := fmt.Sprintf("%d open", open)
	if overdue > 0 {
		s += fmt.Sprintf(", %d overdue", overdue)
	}
	if today > 0 {
		s += fmt.Sprintf(", %d due today", today)
	}
	return s
}

// LinkCalendar associates a Todo with a CalendarEvent ID.
func (t *Todos) LinkCalendar(todoID, eventID string) error {
	t.mu.Lock()
	found := false
	for i := range t.items {
		if t.items[i].ID == todoID {
			t.items[i].CalendarEventID = strings.TrimSpace(eventID)
			found = true
			break
		}
	}
	if !found {
		t.mu.Unlock()
		return fmt.Errorf("todo %q not found", todoID)
	}
	err := t.saveLocked()
	t.mu.Unlock()
	if err == nil {
		t.d.changed("todo")
	}
	return err
}

// LinkReminder associates a Todo with a Reminder ID.
func (t *Todos) LinkReminder(todoID, remID string) error {
	t.mu.Lock()
	found := false
	for i := range t.items {
		if t.items[i].ID == todoID {
			t.items[i].ReminderID = strings.TrimSpace(remID)
			found = true
			break
		}
	}
	if !found {
		t.mu.Unlock()
		return fmt.Errorf("todo %q not found", todoID)
	}
	err := t.saveLocked()
	t.mu.Unlock()
	if err == nil {
		t.d.changed("todo")
	}
	return err
}

// SetScheduleMeta updates optional Gantt start/due dates, project, priority, and progress on a Todo.
func (t *Todos) SetScheduleMeta(todoID string, startAt, dueAt *time.Time, projectID, priority string, progress *int) (Todo, error) {
	t.mu.Lock()
	var out *Todo
	for i := range t.items {
		if t.items[i].ID == todoID {
			if startAt != nil {
				cp := *startAt
				t.items[i].StartAt = &cp
			}
			if dueAt != nil {
				cp := *dueAt
				t.items[i].Due = &cp
			}
			if projectID != "" {
				t.items[i].ProjectID = strings.TrimSpace(projectID)
			}
			if priority != "" {
				t.items[i].Priority = strings.TrimSpace(strings.ToLower(priority))
			}
			if progress != nil {
				p := *progress
				if p < 0 {
					p = 0
				}
				if p > 100 {
					p = 100
				}
				t.items[i].Progress = p
			}
			cp := t.items[i]
			out = &cp
			break
		}
	}
	if out == nil {
		t.mu.Unlock()
		return Todo{}, fmt.Errorf("todo %q not found", todoID)
	}
	err := t.saveLocked()
	t.mu.Unlock()
	if err == nil {
		t.d.changed("todo")
	}
	return *out, err
}
