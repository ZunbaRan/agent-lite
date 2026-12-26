package apps

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// CalendarEvent is a first-class schedule entry that can stand alone or link
// bidirectionally to Todos, Reminders, and a Project.
type CalendarEvent struct {
	ID                string    `json:"id"`
	Title             string    `json:"title"`
	StartAt           time.Time `json:"start_at"`
	EndAt             time.Time `json:"end_at"`
	AllDay            bool      `json:"all_day,omitempty"`
	Completed         bool      `json:"completed,omitempty"`
	Category          string    `json:"category,omitempty"` // "meeting" | "milestone" | "focus" | "deadline" | "personal"
	ProjectID         string    `json:"project_id,omitempty"`
	Location          string    `json:"location,omitempty"`
	Notes             string    `json:"notes,omitempty"`
	Seed              string    `json:"seed,omitempty"` // V6 HCT seed name
	LinkedTodoIDs     []string  `json:"linked_todo_ids,omitempty"`
	LinkedReminderIDs []string  `json:"linked_reminder_ids,omitempty"`
	RemindBeforeMins  []int     `json:"remind_before_mins,omitempty"`
	AutoReminderIDs   []string  `json:"auto_reminder_ids,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// NewCalendarEvent is the input to CalendarEvents.Add.
type NewCalendarEvent struct {
	Title             string
	StartAt           time.Time
	EndAt             time.Time
	AllDay            bool
	Completed         bool
	Category          string
	ProjectID         string
	Location          string
	Notes             string
	Seed              string
	LinkedTodoIDs     []string
	LinkedReminderIDs []string
	RemindBeforeMins  []int
}

// CalendarConflict describes a visual time overlap between two active timed CalendarEvents.
type CalendarConflict struct {
	EventA      CalendarEvent
	EventB      CalendarEvent
	OverlapMins int
}

// GanttItem is a unified horizontal timeline row combining Calendar events,
// Todos (with start/due spans), and Reminders (milestone pins) for the Gantt view.
type GanttItem struct {
	ID                string    `json:"id"`
	Kind              string    `json:"kind"` // "event" | "todo" | "reminder"
	Title             string    `json:"title"`
	StartAt           time.Time `json:"start_at"`
	EndAt             time.Time `json:"end_at"`
	IsPoint           bool      `json:"is_point,omitempty"` // milestone / reminder diamond
	Done              bool      `json:"done,omitempty"`
	Progress          int       `json:"progress,omitempty"` // 0..100
	ProjectID         string    `json:"project_id,omitempty"`
	Category          string    `json:"category,omitempty"`
	Seed              string    `json:"seed,omitempty"`
	LinkedTodoIDs     []string  `json:"linked_todo_ids,omitempty"`
	LinkedReminderIDs []string  `json:"linked_reminder_ids,omitempty"`
	LinkedEventID     string    `json:"linked_event_id,omitempty"`
}

// CalendarEvents persists and queries first-class schedule events.
type CalendarEvents struct {
	d     *Data
	dir   *store.Dir
	mu    sync.Mutex
	items []CalendarEvent
}

func openCalendar(d *Data, dir *store.Dir) (*CalendarEvents, error) {
	c := &CalendarEvents{d: d, dir: dir}
	if dir == nil {
		return c, nil
	}
	return c, dir.Load("calendar.json", &c.items)
}

func (c *CalendarEvents) saveLocked() error {
	if c.dir == nil {
		return nil
	}
	return c.dir.Save("calendar.json", c.items)
}

// Add creates a calendar event (auto-defaulting EndAt to StartAt+1h if unset).
func (c *CalendarEvents) Add(in NewCalendarEvent) (CalendarEvent, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return CalendarEvent{}, errors.New("calendar event title is required")
	}
	if in.StartAt.IsZero() {
		return CalendarEvent{}, errors.New("start_at is required")
	}
	end := in.EndAt
	if end.IsZero() || end.Before(in.StartAt) {
		if in.AllDay {
			end = in.StartAt.Add(24 * time.Hour)
		} else {
			end = in.StartAt.Add(time.Hour)
		}
	}
	cat := strings.TrimSpace(strings.ToLower(in.Category))
	if cat == "" {
		cat = "meeting"
	}
	seed := strings.TrimSpace(strings.ToLower(in.Seed))
	if seed == "" {
		switch cat {
		case "deadline":
			seed = "rose"
		case "milestone":
			seed = "ochre"
		case "focus":
			seed = "moss"
		case "personal":
			seed = "teal"
		default:
			seed = "iris"
		}
	}
	now := c.d.Now()
	offsets := NormalizeRemindOffsets(in.RemindBeforeMins)
	ev := CalendarEvent{
		ID:                NewID("ev"),
		Title:             title,
		StartAt:           in.StartAt,
		EndAt:             end,
		AllDay:            in.AllDay,
		Completed:         in.Completed,
		Category:          cat,
		ProjectID:         strings.TrimSpace(in.ProjectID),
		Location:          strings.TrimSpace(in.Location),
		Notes:             strings.TrimSpace(in.Notes),
		Seed:              seed,
		LinkedTodoIDs:     dedupStrings(in.LinkedTodoIDs),
		LinkedReminderIDs: dedupStrings(in.LinkedReminderIDs),
		RemindBeforeMins:  offsets,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if len(offsets) > 0 && !ev.Completed {
		autoIDs := c.createAdvanceReminders(ev)
		ev.AutoReminderIDs = autoIDs
		ev.LinkedReminderIDs = dedupStrings(append(ev.LinkedReminderIDs, autoIDs...))
	}
	c.mu.Lock()
	c.items = append(c.items, ev)
	err := c.saveLocked()
	c.mu.Unlock()
	if err != nil {
		return CalendarEvent{}, err
	}
	c.d.changed("calendar")
	return ev, nil
}

// Update modifies fields on an existing calendar event and re-syncs auto-managed reminders.
func (c *CalendarEvents) Update(id string, mutate func(*CalendarEvent)) (CalendarEvent, error) {
	c.mu.Lock()
	foundIdx := -1
	var prev CalendarEvent
	for i := range c.items {
		if c.items[i].ID == id {
			prev = c.items[i]
			mutate(&c.items[i])
			if c.items[i].EndAt.Before(c.items[i].StartAt) {
				c.items[i].EndAt = c.items[i].StartAt.Add(time.Hour)
			}
			c.items[i].RemindBeforeMins = NormalizeRemindOffsets(c.items[i].RemindBeforeMins)
			c.items[i].UpdatedAt = c.d.Now()
			foundIdx = i
			break
		}
	}
	if foundIdx < 0 {
		c.mu.Unlock()
		return CalendarEvent{}, fmt.Errorf("calendar event %q not found", id)
	}
	cur := c.items[foundIdx]
	c.mu.Unlock()

	if !prev.StartAt.Equal(cur.StartAt) || prev.Title != cur.Title || prev.Completed != cur.Completed || !slices.Equal(prev.RemindBeforeMins, cur.RemindBeforeMins) {
		c.cancelUnfiredAutoReminders(prev.AutoReminderIDs)
		removedSet := map[string]bool{}
		for _, rid := range prev.AutoReminderIDs {
			removedSet[rid] = true
		}
		var keptManual []string
		for _, rid := range cur.LinkedReminderIDs {
			if !removedSet[rid] {
				keptManual = append(keptManual, rid)
			}
		}
		var newAuto []string
		if len(cur.RemindBeforeMins) > 0 && !cur.Completed {
			newAuto = c.createAdvanceReminders(cur)
		}
		c.mu.Lock()
		for i := range c.items {
			if c.items[i].ID == id {
				c.items[i].AutoReminderIDs = newAuto
				c.items[i].LinkedReminderIDs = dedupStrings(append(keptManual, newAuto...))
				cur = c.items[i]
				break
			}
		}
		err := c.saveLocked()
		c.mu.Unlock()
		if err != nil {
			return CalendarEvent{}, err
		}
		c.d.changed("calendar")
		return cur, nil
	}

	c.mu.Lock()
	err := c.saveLocked()
	c.mu.Unlock()
	if err != nil {
		return CalendarEvent{}, err
	}
	c.d.changed("calendar")
	return cur, nil
}

// SetCompleted toggles a calendar event's completed status (cancelling unfired auto-reminders when completed).
func (c *CalendarEvents) SetCompleted(id string, completed bool) (CalendarEvent, error) {
	return c.Update(id, func(ev *CalendarEvent) {
		ev.Completed = completed
	})
}

// Delete removes one or more calendar events by ID.
func (c *CalendarEvents) Delete(ids []string) ([]CalendarEvent, error) {
	c.mu.Lock()
	var kept, removed []CalendarEvent
	for _, x := range c.items {
		if contains(ids, x.ID) {
			removed = append(removed, x)
		} else {
			kept = append(kept, x)
		}
	}
	c.items = kept
	err := c.saveLocked()
	c.mu.Unlock()
	for _, ev := range removed {
		c.cancelUnfiredAutoReminders(ev.AutoReminderIDs)
	}
	if len(removed) > 0 {
		c.d.changed("calendar")
	}
	return removed, err
}

// NormalizeRemindOffsets deduplicates and sorts reminder offsets descending (e.g. [1440, 60, 0]).
func NormalizeRemindOffsets(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	seen := map[int]bool{}
	var out []int
	for _, m := range in {
		if m < 0 || m > 60*24*30 || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b int) int { return b - a })
	return out
}

// FormatRemindOffsets formats reminder offsets into a crisp summary string ("提前 1 天 · 提前 30 分钟 · 准点提醒").
func FormatRemindOffsets(offsets []int, zh bool) string {
	norm := NormalizeRemindOffsets(offsets)
	if len(norm) == 0 {
		if zh {
			return "未设置提醒"
		}
		return "No reminders"
	}
	var parts []string
	for _, m := range norm {
		switch {
		case m == 0:
			if zh {
				parts = append(parts, "准点提醒")
			} else {
				parts = append(parts, "On time")
			}
		case m%1440 == 0:
			d := m / 1440
			if zh {
				parts = append(parts, fmt.Sprintf("提前 %d 天", d))
			} else {
				parts = append(parts, fmt.Sprintf("%dd before", d))
			}
		case m%60 == 0:
			h := m / 60
			if zh {
				parts = append(parts, fmt.Sprintf("提前 %d 小时", h))
			} else {
				parts = append(parts, fmt.Sprintf("%dh before", h))
			}
		default:
			if zh {
				parts = append(parts, fmt.Sprintf("提前 %d 分钟", m))
			} else {
				parts = append(parts, fmt.Sprintf("%dm before", m))
			}
		}
	}
	return strings.Join(parts, " · ")
}

func formatAdvanceReminderText(offsetMin int, title string) string {
	switch {
	case offsetMin <= 0:
		return "日程开始：" + title
	case offsetMin%1440 == 0:
		return fmt.Sprintf("日程提前 %d 天提醒：%s", offsetMin/1440, title)
	case offsetMin%60 == 0:
		return fmt.Sprintf("日程提前 %d 小时提醒：%s", offsetMin/60, title)
	default:
		return fmt.Sprintf("日程提前 %d 分钟提醒：%s", offsetMin, title)
	}
}

func (c *CalendarEvents) createAdvanceReminders(ev CalendarEvent) []string {
	if c.d == nil || c.d.Reminders == nil {
		return nil
	}
	now := c.d.Now()
	var ids []string
	for _, mins := range ev.RemindBeforeMins {
		at := ev.StartAt.Add(-time.Duration(mins) * time.Minute)
		if at.Before(now) {
			continue
		}
		rem, _, err := c.d.Reminders.SetLinked(formatAdvanceReminderText(mins, ev.Title), at, ev.ProjectID, "", ev.ID)
		if err == nil && rem.ID != "" {
			ids = append(ids, rem.ID)
		}
	}
	return ids
}

func (c *CalendarEvents) cancelUnfiredAutoReminders(ids []string) {
	if len(ids) == 0 || c.d == nil || c.d.Reminders == nil {
		return
	}
	var toCancel []string
	for _, id := range ids {
		if rm, ok := c.d.Reminders.Get(id); ok && !rm.Fired {
			toCancel = append(toCancel, id)
		}
	}
	if len(toCancel) > 0 {
		_, _, _ = c.d.Reminders.Cancel(toCancel)
	}
}

// DetectCalendarConflicts returns all overlapping pairs of non-completed, non-all-day timed events.
func DetectCalendarConflicts(events []CalendarEvent) []CalendarConflict {
	var timed []CalendarEvent
	for _, ev := range events {
		if ev.AllDay || ev.Completed || !ev.EndAt.After(ev.StartAt) {
			continue
		}
		timed = append(timed, ev)
	}
	slices.SortFunc(timed, func(a, b CalendarEvent) int {
		if cmp := a.StartAt.Compare(b.StartAt); cmp != 0 {
			return cmp
		}
		return a.EndAt.Compare(b.EndAt)
	})
	var out []CalendarConflict
	for i := 0; i < len(timed); i++ {
		a := timed[i]
		for j := i + 1; j < len(timed); j++ {
			b := timed[j]
			if !b.StartAt.Before(a.EndAt) {
				break
			}
			ovStart := b.StartAt
			if a.StartAt.After(ovStart) {
				ovStart = a.StartAt
			}
			ovEnd := a.EndAt
			if b.EndAt.Before(ovEnd) {
				ovEnd = b.EndAt
			}
			if ovEnd.After(ovStart) {
				mins := int(ovEnd.Sub(ovStart).Minutes() + 0.5)
				if mins < 1 {
					mins = 1
				}
				out = append(out, CalendarConflict{
					EventA:      a,
					EventB:      b,
					OverlapMins: mins,
				})
			}
		}
	}
	return out
}

// Get returns a single calendar event by ID.
func (c *CalendarEvents) Get(id string) (CalendarEvent, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, x := range c.items {
		if x.ID == id {
			return x, true
		}
	}
	return CalendarEvent{}, false
}

// List returns all calendar events sorted by StartAt ascending.
func (c *CalendarEvents) List() []CalendarEvent {
	c.mu.Lock()
	out := slices.Clone(c.items)
	c.mu.Unlock()
	slices.SortFunc(out, func(a, b CalendarEvent) int {
		if cmp := a.StartAt.Compare(b.StartAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// InRange returns all calendar events overlapping [start, end).
func (c *CalendarEvents) InRange(start, end time.Time) []CalendarEvent {
	all := c.List()
	var out []CalendarEvent
	for _, ev := range all {
		if ev.EndAt.After(ev.StartAt) {
			// Half-open [StartAt, EndAt) so an event ending exactly at 00:00
			// midnight does not bleed into the next day, and an event starting
			// exactly at `end` is excluded.
			if !ev.EndAt.After(start) || !ev.StartAt.Before(end) {
				continue
			}
		} else {
			if ev.EndAt.Before(start) || ev.StartAt.After(end) {
				continue
			}
		}
		out = append(out, ev)
	}
	return out
}

// Upcoming returns events starting from start-of-today through now+days.
func (c *CalendarEvents) Upcoming(days int) []CalendarEvent {
	if days <= 0 {
		days = 14
	}
	now := c.d.Now()
	start := startOfDay(now)
	end := start.AddDate(0, 0, days)
	return c.InRange(start, end)
}

// LinkTodo links a todoID bidirectionally with eventID.
func (c *CalendarEvents) LinkTodo(eventID, todoID string) error {
	if _, err := c.Update(eventID, func(ev *CalendarEvent) {
		ev.LinkedTodoIDs = dedupStrings(append(ev.LinkedTodoIDs, todoID))
	}); err != nil {
		return err
	}
	if c.d != nil && c.d.Todos != nil {
		_ = c.d.Todos.LinkCalendar(todoID, eventID)
	}
	return nil
}

// LinkReminder links a reminderID bidirectionally with eventID.
func (c *CalendarEvents) LinkReminder(eventID, reminderID string) error {
	if _, err := c.Update(eventID, func(ev *CalendarEvent) {
		ev.LinkedReminderIDs = dedupStrings(append(ev.LinkedReminderIDs, reminderID))
	}); err != nil {
		return err
	}
	if c.d != nil && c.d.Reminders != nil {
		_ = c.d.Reminders.Link(reminderID, "", eventID)
	}
	return nil
}

// Summary returns concise state text for the agent context.
func (c *CalendarEvents) Summary() string {
	now := c.d.Now()
	todayStart := startOfDay(now)
	todayEnd := todayStart.Add(24*time.Hour - time.Nanosecond)
	today := c.InRange(todayStart, todayEnd)
	up := c.Upcoming(7)
	if len(up) == 0 {
		return "no upcoming events"
	}
	return fmt.Sprintf("%d today, %d in next 7d", len(today), len(up))
}

// GanttTimeline projects Calendar events + time-bound Todos + Reminders into a
// unified Gantt chart slice overlapping [windowStart, windowEnd], optionally
// filtered by projectID (empty = all).
func (d *Data) GanttTimeline(windowStart, windowEnd time.Time, projectID string) []GanttItem {
	if d == nil {
		return nil
	}
	pid := strings.TrimSpace(projectID)
	var items []GanttItem

	if d.Calendar != nil {
		for _, ev := range d.Calendar.InRange(windowStart, windowEnd) {
			if pid != "" && ev.ProjectID != pid {
				continue
			}
			items = append(items, GanttItem{
				ID:                ev.ID,
				Kind:              "event",
				Title:             ev.Title,
				StartAt:           ev.StartAt,
				EndAt:             ev.EndAt,
				ProjectID:         ev.ProjectID,
				Category:          ev.Category,
				Seed:              ev.Seed,
				LinkedTodoIDs:     ev.LinkedTodoIDs,
				LinkedReminderIDs: ev.LinkedReminderIDs,
			})
		}
	}

	if d.Todos != nil {
		for _, td := range d.Todos.List(FilterAll) {
			if pid != "" && td.ProjectID != pid {
				continue
			}
			if td.StartAt == nil && td.Due == nil {
				continue
			}
			var st, en time.Time
			isPoint := false
			switch {
			case td.StartAt != nil && td.Due != nil:
				st, en = *td.StartAt, *td.Due
				if en.Before(st) {
					en = st.Add(24 * time.Hour)
				}
			case td.StartAt != nil:
				st = *td.StartAt
				en = st.Add(24 * time.Hour)
			default:
				// Only Due set: show a 1-day bar ending on Due (or start from Created if recent).
				en = *td.Due
				st = startOfDay(en)
				if !td.DueTime {
					en = st.Add(24 * time.Hour)
				} else if en.Sub(st) < time.Hour {
					st = en.Add(-time.Hour)
				}
			}
			if en.Before(windowStart) || st.After(windowEnd) {
				continue
			}
			prog := td.Progress
			if td.Done {
				prog = 100
			}
			seed := "moss"
			if td.Overdue(d.Now()) {
				seed = "rose"
			} else if td.Priority == "high" {
				seed = "terracotta"
			}
			var remIDs []string
			if td.ReminderID != "" {
				remIDs = []string{td.ReminderID}
			}
			items = append(items, GanttItem{
				ID:                td.ID,
				Kind:              "todo",
				Title:             td.Title,
				StartAt:           st,
				EndAt:             en,
				IsPoint:           isPoint,
				Done:              td.Done,
				Progress:          prog,
				ProjectID:         td.ProjectID,
				Category:          "todo",
				Seed:              seed,
				LinkedEventID:     td.CalendarEventID,
				LinkedReminderIDs: remIDs,
			})
		}
	}

	if d.Reminders != nil {
		for _, rm := range d.Reminders.All() {
			if pid != "" && rm.ProjectID != pid {
				continue
			}
			if rm.At.Before(windowStart) || rm.At.After(windowEnd) {
				continue
			}
			var todoIDs []string
			if rm.LinkedTodoID != "" {
				todoIDs = []string{rm.LinkedTodoID}
			}
			items = append(items, GanttItem{
				ID:            rm.ID,
				Kind:          "reminder",
				Title:         rm.Text,
				StartAt:       rm.At,
				EndAt:         rm.At.Add(30 * time.Minute),
				IsPoint:       true,
				Done:          rm.Fired,
				ProjectID:     rm.ProjectID,
				Category:      "reminder",
				Seed:          "ochre",
				LinkedTodoIDs: todoIDs,
				LinkedEventID: rm.LinkedEventID,
			})
		}
	}

	slices.SortStableFunc(items, func(a, b GanttItem) int {
		if a.ProjectID != b.ProjectID {
			if a.ProjectID == "" {
				return 1
			}
			if b.ProjectID == "" {
				return -1
			}
			if cmp := strings.Compare(a.ProjectID, b.ProjectID); cmp != 0 {
				return cmp
			}
		}
		if cmp := a.StartAt.Compare(b.StartAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
	return items
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
