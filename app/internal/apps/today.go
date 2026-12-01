package apps

import (
	"time"
)

// Brief is what the Today card shows, built locally.
type Brief struct {
	Overdue     []Todo
	DueToday    []Todo
	CarriedOver []Todo // open todos created before today, without a due date
	Reminders   []Reminder
	Timers      []Timer
}

// Empty reports whether there is nothing to show.
func (b Brief) Empty() bool {
	return len(b.Overdue)+len(b.DueToday)+len(b.CarriedOver)+len(b.Reminders)+len(b.Timers) == 0
}

// First is the todo to focus on first: the oldest overdue, else the first
// due today, else the oldest carried over.
func (b Brief) First() (Todo, bool) {
	for _, l := range [][]Todo{b.Overdue, b.DueToday, b.CarriedOver} {
		if len(l) > 0 {
			return l[0], true
		}
	}
	return Todo{}, false
}

// Brief builds the Today card.
func (d *Data) Brief() Brief {
	now := d.Now()
	today := startOfDay(now)
	var b Brief
	for _, t := range d.Todos.List(FilterOpen) {
		switch {
		case t.Overdue(now):
			b.Overdue = append(b.Overdue, t)
		case t.DueToday(now):
			b.DueToday = append(b.DueToday, t)
		case t.Due == nil && t.Created.Before(today):
			b.CarriedOver = append(b.CarriedOver, t)
		}
	}
	for _, r := range d.Reminders.Today() {
		if !r.Fired {
			b.Reminders = append(b.Reminders, r)
		}
	}
	b.Timers = d.Timers.Running()
	return b
}

// Review is what the evening "Review today" card shows.
type Review struct {
	Done      []Todo // finished today
	StillOpen []Todo // overdue or due today and not done
	Focus     []Timer
}

// Review builds the evening review.
func (d *Data) Review() Review {
	now := d.Now()
	var r Review
	for _, t := range d.Todos.List(FilterDone) {
		if t.DoneAt != nil && sameDay(*t.DoneAt, now) {
			r.Done = append(r.Done, t)
		}
	}
	for _, t := range d.Todos.List(FilterOpen) {
		if t.Overdue(now) || t.DueToday(now) {
			r.StillOpen = append(r.StillOpen, t)
		}
	}
	r.Focus = d.Timers.FinishedToday()
	return r
}

// MoveToTomorrow sets todos due tomorrow, keeping a time of day if they
// had one. It returns the undo.
func (d *Data) MoveToTomorrow(ids []string) (func(), error) {
	tomorrow := startOfDay(d.Now()).AddDate(0, 0, 1)
	var undos []func()
	for _, id := range ids {
		t, ok := d.Todos.Get(id)
		if !ok {
			continue
		}
		due := tomorrow
		if t.DueTime && t.Due != nil {
			due = time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), t.Due.Hour(), t.Due.Minute(), 0, 0, tomorrow.Location())
		}
		_, undo, err := d.Todos.Update([]string{id}, Update{Due: &due, DueTime: t.DueTime})
		if err != nil {
			return nil, err
		}
		undos = append(undos, undo)
	}
	return func() {
		for i := len(undos) - 1; i >= 0; i-- {
			undos[i]()
		}
	}, nil
}
