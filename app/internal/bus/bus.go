// Package bus carries app events (app:entity:action) and keeps the
// context queue: what the user did since their last message, sent as one
// compact block before the next prompt (plan §7.6).
package bus

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// Event is something that happened in the app.
type Event struct {
	Name string // as "todo:item:completed"
	Text string // as `user completed todo "Send invoice"`, for the context queue
}

// Bus delivers events to listeners and queues their texts.
type Bus struct {
	mu        sync.Mutex
	listeners []func(Event)
	queue     []string
}

// New returns an empty bus.
func New() *Bus { return &Bus{} }

// On registers a listener.
func (b *Bus) On(fn func(Event)) {
	b.mu.Lock()
	b.listeners = append(b.listeners, fn)
	b.mu.Unlock()
}

// MaxQueue caps the context queue; the oldest entries go first.
const MaxQueue = 12

// Publish delivers e and queues its text, merging an identical last entry.
func (b *Bus) Publish(e Event) {
	b.mu.Lock()
	if e.Text != "" {
		if n := len(b.queue); n == 0 || b.queue[n-1] != e.Text {
			b.queue = append(b.queue, e.Text)
		}
		if len(b.queue) > MaxQueue {
			b.queue = b.queue[len(b.queue)-MaxQueue:]
		}
	}
	ls := append([]func(Event){}, b.listeners...)
	b.mu.Unlock()
	for _, fn := range ls {
		fn(e)
	}
}

// FormatNow returns a timestamp-only [context] block without draining the
// global personal-app event queue. Used by isolated sessions (Workbench, Side
// Chat, Delegated Child, SideTask) so personal desktop events never bleed across
// contexts or get stolen from Main Chat.
func FormatNow(now time.Time) string {
	var s strings.Builder
	s.WriteString("[context]\n")
	fmt.Fprintf(&s, "- now: %s\n", now.Format("Mon 2006-01-02 15:04 -07:00"))
	s.WriteString("[/context]\n")
	return s.String()
}

// Take returns the context block for the next prompt and empties the queue.
// now is always included, so the agent knows the date and time.
func (b *Bus) Take(now time.Time) string {
	b.mu.Lock()
	q := b.queue
	b.queue = nil
	b.mu.Unlock()
	var s strings.Builder
	s.WriteString("[context]\n")
	fmt.Fprintf(&s, "- now: %s\n", now.Format("Mon 2006-01-02 15:04 -07:00"))
	for _, x := range q {
		s.WriteString("- " + x + "\n")
	}
	s.WriteString("[/context]\n")
	return s.String()
}

// Pending reports how many entries wait in the queue.
func (b *Bus) Pending() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.queue)
}

// Queued returns the queued texts without taking them.
func (b *Bus) Queued() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.queue...)
}
