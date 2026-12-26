// Package apps holds the personal apps' data and rules: todos, notes,
// reminders and timers, clipboard history, snippets, and the Today view.
// Everything here is plain Go, safe for concurrent use, and testable
// without a window. The UI and the MCP tools both call into it.
package apps

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"agentlite/internal/store"
)

// Clock is the time source, replaceable in tests.
type Clock func() time.Time

// Data is every app's state, sharing one store and one change signal.
type Data struct {
	Todos     *Todos
	Notes     *Notes
	Reminders *Reminders
	Timers    *Timers
	Clips     *Clips
	Snippets  *Snippets
	Schedules *Schedules
	Calendar  *CalendarEvents
	Ideas     *Ideas
	Artifacts *Artifacts
	Inbox     *Inbox
	Feeds     *Feeds
	Meetings  *Meetings

	now      Clock
	mu       sync.Mutex
	onChange []func(app string)
}

// Open loads every app from dir.
func Open(dir *store.Dir, now Clock) (*Data, error) {
	if now == nil {
		now = time.Now
	}
	d := &Data{now: now}
	var err error
	if d.Todos, err = openTodos(d, dir); err != nil {
		return nil, err
	}
	if d.Notes, err = openNotes(d, dir); err != nil {
		return nil, err
	}
	if d.Reminders, err = openReminders(d, dir); err != nil {
		return nil, err
	}
	if d.Timers, err = openTimers(d, dir); err != nil {
		return nil, err
	}
	if d.Clips, err = openClips(d, dir); err != nil {
		return nil, err
	}
	if d.Snippets, err = openSnippets(d, dir); err != nil {
		return nil, err
	}
	if d.Schedules, err = openSchedules(d, dir); err != nil {
		return nil, err
	}
	if d.Calendar, err = openCalendar(d, dir); err != nil {
		return nil, err
	}
	if d.Ideas, err = openIdeas(d, dir); err != nil {
		return nil, err
	}
	if d.Artifacts, err = openArtifacts(d, dir); err != nil {
		return nil, err
	}
	if d.Inbox, err = openInbox(d, dir); err != nil {
		return nil, err
	}
	if d.Feeds, err = openFeeds(d, dir); err != nil {
		return nil, err
	}
	if d.Meetings, err = openMeetings(d, dir); err != nil {
		return nil, err
	}
	return d, nil
}

// Now is the data's clock.
func (d *Data) Now() time.Time { return d.now() }

// OnChange registers fn to hear which app changed ("todo", "note", …).
// fn runs on the goroutine that made the change.
func (d *Data) OnChange(fn func(app string)) {
	d.mu.Lock()
	d.onChange = append(d.onChange, fn)
	d.mu.Unlock()
}

func (d *Data) changed(app string) {
	d.mu.Lock()
	fns := append([]func(string){}, d.onChange...)
	d.mu.Unlock()
	for _, fn := range fns {
		fn(app)
	}
}

// NewID returns a short random ID with a prefix, as "t-3fa9c2".
func NewID(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

func contains(ids []string, id string) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}
