package imbridge

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

// draftOps is how a platform shows a message that grows.
type draftOps struct {
	create func(ctx context.Context, text string, final bool) (id string, err error)
	edit   func(ctx context.Context, id, text string, final bool) error
	remove func(ctx context.Context, id string) error
	// split cuts a reply into messages.
	split func(text string) []string
	every time.Duration // least time between edits
}

const draftMark = " ▍"

// Draft is a reply shown while it is written. Update only records the latest
// text; one goroutine sends it, at most once per interval, so a slow network
// never holds up the turn.
type Draft struct {
	ops    draftOps
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	text    string
	running bool
	stopped bool
	idle    chan struct{} // closed when the goroutine is gone

	// Owned by the goroutine, then by Finish.
	ids   []string // one message per part
	shown []string
	dead  bool
}

func newDraft(ops draftOps) *Draft {
	ctx, cancel := context.WithCancel(context.Background())
	idle := make(chan struct{})
	close(idle)
	return &Draft{ops: ops, ctx: ctx, cancel: cancel, idle: idle}
}

// Update replaces the draft's text.
func (d *Draft) Update(text string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped || text == d.text {
		return
	}
	d.text = text
	if !d.running {
		d.running = true
		d.idle = make(chan struct{})
		go d.loop(d.idle)
	}
}

func (d *Draft) loop(idle chan struct{}) {
	defer close(idle)
	last := ""
	for {
		d.mu.Lock()
		text := d.text
		if d.stopped || text == last || d.dead {
			d.running = false
			d.mu.Unlock()
			return
		}
		d.mu.Unlock()
		last = text
		wait := d.ops.every
		if err := d.show(d.ctx, text, false); err != nil {
			var ae *apiError
			switch {
			case errors.As(err, &ae) && ae.RetryAfter > 0:
				wait = max(wait, min(ae.RetryAfter, time.Minute))
			case len(d.ids) == 0:
				// The first message may or may not be there. Trying again
				// could show two, so the draft gives up; the reply comes whole.
				d.dead = true
			}
		}
		sleepContext(d.ctx, wait)
	}
}

// show brings the messages in line with text: finished parts once, the last
// one growing.
func (d *Draft) show(ctx context.Context, text string, final bool) error {
	parts := d.ops.split(text)
	for i, p := range parts {
		if !final && i == len(parts)-1 {
			p += draftMark
		}
		if i < len(d.ids) {
			if d.shown[i] == p && !final {
				continue
			}
			if err := d.ops.edit(ctx, d.ids[i], p, final || i < len(parts)-1); err != nil {
				return err
			}
			d.shown[i] = p
			continue
		}
		id, err := d.ops.create(ctx, p, false)
		if err != nil {
			return err
		}
		d.ids, d.shown = append(d.ids, id), append(d.shown, p)
	}
	return nil
}

func (d *Draft) stop() {
	d.mu.Lock()
	d.stopped = true
	idle := d.idle
	d.mu.Unlock()
	// An edit in flight would arrive after the final text: let it end first.
	select {
	case <-idle:
	case <-time.After(10 * time.Second):
		d.cancel()
		<-idle
	}
	d.cancel()
}

// Finish replaces the draft with the final text.
func (d *Draft) Finish(ctx context.Context, text string) SendResult {
	d.stop()
	parts := d.ops.split(strings.TrimSpace(text))
	last := ""
	for i, p := range parts {
		var err error
		if i < len(d.ids) {
			last = d.ids[i]
			err = d.finalEdit(ctx, d.ids[i], p)
			if err != nil && outcomeOf(err) == SendOutcomeFailed && !isRateLimited(err) && i == len(d.ids)-1 {
				// The edit was refused for certain (the draft was deleted, or
				// cannot take this text): a new message takes its place.
				old := last
				if last, err = d.createFinal(ctx, p); err == nil && d.ops.remove != nil {
					_ = d.ops.remove(ctx, old)
				}
			}
		} else {
			last, err = d.createFinal(ctx, p)
		}
		if err != nil {
			r := resultOf(last, err)
			r.MessageID = last
			if i > 0 || len(d.ids) > 0 {
				r.Outcome = SendOutcomeUnknown // some of it is showing
			}
			return r
		}
	}
	// A draft longer than the reply leaves messages behind.
	for i := len(parts); i < len(d.ids); i++ {
		if d.ops.remove != nil {
			_ = d.ops.remove(ctx, d.ids[i])
		}
	}
	return sentResult(last)
}

// finalEdit repeats an edit that failed: unlike a send, it cannot duplicate.
func (d *Draft) finalEdit(ctx context.Context, id, text string) (err error) {
	for i := 1; ; i++ {
		err = d.ops.edit(ctx, id, text, true)
		if err == nil || i >= sendAttempts || (outcomeOf(err) == SendOutcomeFailed && !isRateLimited(err) && !isDialError(err)) {
			return err
		}
		if !sleepContext(ctx, retryWait(err, i)) {
			return err
		}
	}
}

func (d *Draft) createFinal(ctx context.Context, text string) (string, error) {
	for i := 1; ; i++ {
		id, err := d.ops.create(ctx, text, true)
		if i >= sendAttempts || !resultOf(id, err).Retryable() || err == nil {
			return id, err
		}
		if !sleepContext(ctx, retryWait(err, i)) {
			return id, err
		}
	}
}

func retryWait(err error, attempt int) time.Duration {
	var ae *apiError
	if errors.As(err, &ae) && ae.RetryAfter > 0 {
		return min(ae.RetryAfter, time.Minute)
	}
	return expBackoff(attempt, time.Second, 8*time.Second)
}

func isRateLimited(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests
}

// Discard removes what the draft showed.
func (d *Draft) Discard(ctx context.Context) {
	d.stop()
	for _, id := range d.ids {
		if d.ops.remove != nil {
			_ = d.ops.remove(ctx, id)
		}
	}
}
