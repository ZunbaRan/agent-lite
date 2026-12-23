// Package link is the device side of the team server WebSocket: it keeps one
// connection to /v2/ws open while a server is configured, and hands the
// server's notifications to the caller. Nothing here runs until Start is
// called, so a device with no server pays nothing.
package link

import (
	"context"
	"encoding/json"
	"math/rand"
	"strings"
	"sync"
	"time"

	"agentlite/internal/hybrid/wire"
	"agentlite/internal/lanhub"
)

// PingInterval is how often the device pings the server.
const PingInterval = 25 * time.Second

const (
	minBackoff = time.Second
	maxBackoff = 60 * time.Second
)

// Options configures a Link.
type Options struct {
	URL        string // server base URL, "http://host:19880"
	Token      string // bearer token
	DeviceID   string
	AppVersion string

	// OnConnect runs after each welcome: the moment to catch up over REST,
	// because frames sent while the link was down are gone.
	OnConnect func(w wire.Welcome)
	// OnDisconnect runs when an established connection is lost.
	OnDisconnect func(err error)
	// OnChanged runs for each "changed" frame.
	OnChanged func(c wire.Changed)
	// OnPresence runs for each "presence" frame.
	OnPresence func(p wire.Presence)

	// PingEvery overrides PingInterval (tests).
	PingEvery time.Duration
}

// Link is one device's WebSocket connection to a team server.
type Link struct {
	opts Options

	mu        sync.Mutex
	cancel    context.CancelFunc
	done      chan struct{}
	conn      *lanhub.WSConn
	connected bool
}

// New returns a link that is not started.
func New(opts Options) *Link { return &Link{opts: opts} }

// WSURL returns the WebSocket URL of a server base URL.
func WSURL(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	switch {
	case strings.HasPrefix(base, "https://"):
		base = "wss://" + strings.TrimPrefix(base, "https://")
	case strings.HasPrefix(base, "http://"):
		base = "ws://" + strings.TrimPrefix(base, "http://")
	}
	return base + "/v2/ws"
}

// Start begins connecting in the background. It returns at once; a second
// Start on a running link does nothing.
func (l *Link) Start() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	l.done = make(chan struct{})
	go l.run(ctx, l.done)
}

// Stop closes the connection and waits for the background loop to end.
func (l *Link) Stop() {
	l.mu.Lock()
	cancel, done, conn := l.cancel, l.done, l.conn
	l.cancel, l.done = nil, nil
	l.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	if conn != nil {
		_ = conn.Close()
	}
	<-done
}

// Connected reports whether the link has been welcomed and is still up.
func (l *Link) Connected() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.connected
}

func (l *Link) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	backoff := minBackoff
	for ctx.Err() == nil {
		welcomed, err := l.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if welcomed {
			backoff = minBackoff
			if l.opts.OnDisconnect != nil {
				l.opts.OnDisconnect(err)
			}
		}
		// Full jitter, so that the devices of a team do not reconnect in step.
		wait := backoff/2 + time.Duration(rand.Int63n(int64(backoff/2)+1))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if backoff *= 2; backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

// session runs one connection from dial to loss.
func (l *Link) session(ctx context.Context) (welcomed bool, err error) {
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	conn, err := lanhub.DialWS(dialCtx, WSURL(l.opts.URL), map[string]string{"Authorization": "Bearer " + l.opts.Token})
	cancel()
	if err != nil {
		return false, err
	}
	l.mu.Lock()
	l.conn = conn
	l.mu.Unlock()
	defer func() {
		_ = conn.Close()
		l.mu.Lock()
		l.conn, l.connected = nil, false
		l.mu.Unlock()
	}()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err := conn.SendReliable(wire.New(wire.TypeHello, wire.Hello{DeviceID: l.opts.DeviceID, AppVersion: l.opts.AppVersion})); err != nil {
		return false, err
	}

	every := l.opts.PingEvery
	if every <= 0 {
		every = PingInterval
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				_ = conn.Close()
				return
			case <-tick.C:
				if conn.SendReliable(wire.New(wire.TypePing, nil)) != nil {
					return
				}
			}
		}
	}()

	for {
		raw, rerr := conn.ReadMessage()
		if rerr != nil {
			return welcomed, rerr
		}
		f, derr := wire.Decode(raw)
		if derr != nil {
			continue
		}
		switch f.Type {
		case wire.TypeWelcome:
			var w wire.Welcome
			_ = json.Unmarshal(f.Body, &w)
			welcomed = true
			l.mu.Lock()
			l.connected = true
			l.mu.Unlock()
			if l.opts.OnConnect != nil {
				l.opts.OnConnect(w)
			}
		case wire.TypeChanged:
			var c wire.Changed
			if json.Unmarshal(f.Body, &c) == nil && l.opts.OnChanged != nil {
				l.opts.OnChanged(c)
			}
		case wire.TypePresence:
			var p wire.Presence
			if json.Unmarshal(f.Body, &p) == nil && l.opts.OnPresence != nil {
				l.opts.OnPresence(p)
			}
		}
	}
}
