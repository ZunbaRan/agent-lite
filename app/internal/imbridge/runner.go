package imbridge

import (
	"context"
	"sync"
)

// runner is a channel's background loop and what is known about it. Each
// start has a generation, so a loop that ends late cannot mark its successor
// stopped.
type runner struct {
	mu        sync.Mutex
	gen       int
	running   bool
	connected bool
	lastErr   string
	cancel    context.CancelFunc
	done      chan struct{}
}

// start runs loop until it returns, ctx ends or stop. It does nothing while
// one runs.
func (r *runner) start(ctx context.Context, loop func(ctx context.Context)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	r.gen++
	gen := r.gen
	r.running, r.connected, r.lastErr = true, false, ""
	r.cancel, r.done = cancel, done
	go func() {
		defer func() {
			cancel()
			r.mu.Lock()
			if r.gen == gen {
				r.running, r.connected = false, false
			}
			r.mu.Unlock()
			close(done)
		}()
		loop(ctx)
	}()
}

// stop ends the loop and waits for it.
func (r *runner) stop() {
	r.mu.Lock()
	cancel, done := r.cancel, r.done
	r.cancel, r.done = nil, nil
	r.running, r.connected = false, false
	r.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// set notes the connection's state; err (nil: none) is shown with it.
func (r *runner) set(connected bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.connected, r.lastErr = connected, ""
	if err != nil {
		r.lastErr = err.Error()
	}
}

func (r *runner) status(platform, account string) ChannelStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return ChannelStatus{Platform: platform, Account: account, Running: r.running,
		Connected: r.running && r.connected, LastError: r.lastErr}
}
