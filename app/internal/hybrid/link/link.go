// Package link is the device side of the team server WebSocket: it keeps one
// connection to /v2/ws open while a server is configured, and hands the
// server's notifications to the caller. Nothing here runs until Start is
// called, so a device with no server pays nothing.
package link

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentlite/internal/hybrid/wire"
	"agentlite/internal/lanhub"
	"agentlite/internal/passport"
)

// PingInterval is how often the device pings the server.
const PingInterval = 25 * time.Second

// ErrOffline is returned by Send while the link is down.
var ErrOffline = errors.New("link: not connected to the team server")

const (
	minBackoff = time.Second
	maxBackoff = 60 * time.Second
)

// Options configures a Link.
type Options struct {
	URL            string      // primary server base URL, "http://host:19880" or "https://host:19880"
	URLs           []string    // optional additional/Tailscale base URLs for automatic failover
	TLSFingerprint string      // optional "sha256:<hex>" certificate pin for self-signed wss:// endpoints
	TLSConfig      *tls.Config // optional explicit TLS config (overrides TLSFingerprint when set)
	Token          string      // bearer token
	DeviceID   string
	AppVersion string

	// VerifyURL optionally checks an endpoint (e.g. unauthenticated /v2/info
	// ServerID match) before sending the bearer token over WebSocket.
	VerifyURL func(ctx context.Context, baseURL string) bool
	// OnActiveURL runs whenever a candidate URL establishes a welcomed session.
	OnActiveURL func(baseURL string)

	// Optional hello fields; see wire.Hello.
	DeviceName string
	Platform   string
	Roles      []string
	ToolHash   string
	L1Hash     string

	// OnConnect runs after each welcome: the moment to catch up over REST,
	// because frames sent while the link was down are gone. It may block on
	// the network, so it runs beside the read loop; runs never overlap.
	OnConnect func(w wire.Welcome)
	// OnWelcome runs on the read loop, before OnConnect and before any later
	// frame is handled. It must not block.
	OnWelcome func(w wire.Welcome)
	// OnDisconnect runs when an established connection is lost.
	OnDisconnect func(err error)
	// OnChanged runs for each "changed" frame, in order, beside the read loop.
	OnChanged func(c wire.Changed)
	// OnPresence runs for each "presence" frame.
	OnPresence func(p wire.Presence)

	// OnEvent runs for each "ev" frame, on the read loop. It must not block.
	OnEvent func(threadID string, ev wire.EventEnvelope)
	// OnInputAck runs for each "input_ack" frame, on the read loop.
	OnInputAck func(frameID, threadID string, ack wire.InputAck)
	// OnCall runs for each "call" frame, on the read loop: run the tool on
	// another goroutine.
	OnCall func(c wire.ToolCall)
	// OnCancel runs for each "cancel" frame, on the read loop.
	OnCancel func(c wire.CancelCall)

	// PingEvery overrides PingInterval (tests).
	PingEvery time.Duration
	// Backoff overrides the first reconnect delay (tests).
	Backoff time.Duration
}

// Link is one device's WebSocket connection to a team server.
type Link struct {
	opts Options

	mu        sync.Mutex
	cancel    context.CancelFunc
	done      chan struct{}
	conn      *lanhub.WSConn
	connected bool
	activeURL string

	subMu   sync.Mutex
	subs    map[int]Subscriber
	nextSub int
}

// Subscriber receives the traffic of synced threads next to the Options
// callbacks. Every field is optional and runs on the read loop: a callback
// must not block and must not call Stop.
type Subscriber struct {
	OnWelcome    func(w wire.Welcome)
	OnDisconnect func()
	OnEvent      func(threadID string, ev wire.EventEnvelope)
	OnInputAck   func(frameID, threadID string, ack wire.InputAck)
}

// Subscribe adds a subscriber and returns the function that removes it.
func (l *Link) Subscribe(s Subscriber) (cancel func()) {
	l.subMu.Lock()
	defer l.subMu.Unlock()
	if l.subs == nil {
		l.subs = map[int]Subscriber{}
	}
	id := l.nextSub
	l.nextSub++
	l.subs[id] = s
	return func() {
		l.subMu.Lock()
		delete(l.subs, id)
		l.subMu.Unlock()
	}
}

func (l *Link) eachSub(fn func(s Subscriber)) {
	l.subMu.Lock()
	all := make([]Subscriber, 0, len(l.subs))
	for _, s := range l.subs {
		all = append(all, s)
	}
	l.subMu.Unlock()
	for _, s := range all {
		fn(s)
	}
}

// Send queues a frame for the server. It returns ErrOffline while the link is
// down; a frame that was queued can still be lost with the connection.
func (l *Link) Send(f wire.Frame) error {
	l.mu.Lock()
	conn, up := l.conn, l.connected
	l.mu.Unlock()
	if !up || conn == nil {
		return ErrOffline
	}
	if f.V == 0 {
		f.V = wire.Version
	}
	if err := conn.SendReliable(f); err != nil {
		return ErrOffline
	}
	return nil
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

// ActiveURL returns the server base URL currently connected (or last welcomed).
func (l *Link) ActiveURL() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.activeURL != "" {
		return l.activeURL
	}
	return l.opts.URL
}

func (l *Link) candidateURLs() []string {
	l.mu.Lock()
	last := l.activeURL
	l.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		u := strings.TrimRight(strings.TrimSpace(raw), "/")
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		out = append(out, u)
	}
	add(last)
	add(l.opts.URL)
	for _, u := range l.opts.URLs {
		add(u)
	}
	return out
}

func (l *Link) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	first := minBackoff
	if l.opts.Backoff > 0 {
		first = l.opts.Backoff
	}
	backoff := first
	for ctx.Err() == nil {
		candidates := l.candidateURLs()
		if len(candidates) == 0 {
			candidates = []string{l.opts.URL}
		}
		roundWelcomed := false
		for _, base := range candidates {
			if ctx.Err() != nil {
				return
			}
			welcomed, err := l.sessionAt(ctx, base, len(candidates) > 1)
			if ctx.Err() != nil {
				return
			}
			if welcomed {
				roundWelcomed = true
				backoff = first
				l.eachSub(func(s Subscriber) {
					if s.OnDisconnect != nil {
						s.OnDisconnect()
					}
				})
				if l.opts.OnDisconnect != nil {
					l.opts.OnDisconnect(err)
				}
				break
			}
		}
		if roundWelcomed {
			continue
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

// sessionAt runs one connection to baseURL from dial to loss.
func (l *Link) sessionAt(ctx context.Context, baseURL string, multi bool) (welcomed bool, err error) {
	dialTimeout := 10 * time.Second
	if multi {
		dialTimeout = 2500 * time.Millisecond
	}
	if l.opts.VerifyURL != nil {
		vCtx, vCancel := context.WithTimeout(ctx, dialTimeout)
		ok := l.opts.VerifyURL(vCtx, baseURL)
		vCancel()
		if !ok {
			return false, errors.New("endpoint identity check failed: " + baseURL)
		}
	}
	tlsCfg := l.opts.TLSConfig
	if tlsCfg == nil && strings.TrimSpace(l.opts.TLSFingerprint) != "" {
		tlsCfg = passport.PinnedTLSConfig(l.opts.TLSFingerprint)
	}
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	conn, err := lanhub.DialWSWithHeadersTLS(dialCtx, WSURL(baseURL), map[string]string{"Authorization": "Bearer " + l.opts.Token}, tlsCfg)
	cancel()
	if err != nil {
		return false, err
	}
	var lastReadNano atomic.Int64
	lastReadNano.Store(time.Now().UnixNano())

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
	if err := conn.SendReliable(wire.New(wire.TypeHello, wire.Hello{
		DeviceID: l.opts.DeviceID, AppVersion: l.opts.AppVersion, DeviceName: l.opts.DeviceName,
		Platform: l.opts.Platform, Roles: l.opts.Roles, ToolHash: l.opts.ToolHash, L1Hash: l.opts.L1Hash,
	})); err != nil {
		return false, err
	}

	every := l.opts.PingEvery
	if every <= 0 {
		every = PingInterval
	}
	deadAfter := 2*every + 5*time.Second
	watchdogEvery := 5 * time.Second
	if every < watchdogEvery {
		watchdogEvery = every
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		pingTick := time.NewTicker(every)
		watchTick := time.NewTicker(watchdogEvery)
		defer pingTick.Stop()
		defer watchTick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				_ = conn.Close()
				return
			case <-watchTick.C:
				last := time.Unix(0, lastReadNano.Load())
				if time.Since(last) > deadAfter {
					_ = conn.Close()
					return
				}
			case <-pingTick.C:
				if conn.SendReliable(wire.New(wire.TypePing, nil)) != nil {
					_ = conn.Close()
					return
				}
			}
		}
	}()

	// Catch-up work talks to the REST API for as long as it takes. It runs in
	// order on its own goroutine, so that tool calls and events are never kept
	// waiting for it. The session returns only once it has ended.
	work := newWorkQueue()
	defer work.close()

	for {
		raw, rerr := conn.ReadMessage()
		if rerr != nil {
			return welcomed, rerr
		}
		lastReadNano.Store(time.Now().UnixNano())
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
			l.activeURL = baseURL
			l.mu.Unlock()
			if l.opts.OnActiveURL != nil {
				l.opts.OnActiveURL(baseURL)
			}
			if l.opts.OnWelcome != nil {
				l.opts.OnWelcome(w)
			}
			l.eachSub(func(s Subscriber) {
				if s.OnWelcome != nil {
					s.OnWelcome(w)
				}
			})
			if l.opts.OnConnect != nil {
				work.add(func() { l.opts.OnConnect(w) })
			}
		case wire.TypeChanged:
			var c wire.Changed
			if json.Unmarshal(f.Body, &c) == nil && l.opts.OnChanged != nil {
				work.add(func() { l.opts.OnChanged(c) })
			}
		case wire.TypePresence:
			var p wire.Presence
			if json.Unmarshal(f.Body, &p) == nil && l.opts.OnPresence != nil {
				l.opts.OnPresence(p)
			}
		case wire.TypeEvent:
			var ev wire.EventEnvelope
			if json.Unmarshal(f.Body, &ev) != nil {
				continue
			}
			if l.opts.OnEvent != nil {
				l.opts.OnEvent(f.Thread, ev)
			}
			l.eachSub(func(s Subscriber) {
				if s.OnEvent != nil {
					s.OnEvent(f.Thread, ev)
				}
			})
		case wire.TypeInputAck:
			var ack wire.InputAck
			if json.Unmarshal(f.Body, &ack) != nil {
				continue
			}
			if l.opts.OnInputAck != nil {
				l.opts.OnInputAck(f.ID, f.Thread, ack)
			}
			l.eachSub(func(s Subscriber) {
				if s.OnInputAck != nil {
					s.OnInputAck(f.ID, f.Thread, ack)
				}
			})
		case wire.TypeCall:
			var c wire.ToolCall
			if json.Unmarshal(f.Body, &c) == nil && l.opts.OnCall != nil {
				l.opts.OnCall(c)
			}
		case wire.TypeCancel:
			var c wire.CancelCall
			if json.Unmarshal(f.Body, &c) == nil && l.opts.OnCancel != nil {
				l.opts.OnCancel(c)
			}
		}
	}
}

// workQueue runs functions one at a time, in the order they were added.
type workQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	items  []func()
	closed bool
	done   chan struct{}
}

func newWorkQueue() *workQueue {
	q := &workQueue{done: make(chan struct{})}
	q.cond = sync.NewCond(&q.mu)
	go q.run()
	return q
}

func (q *workQueue) add(fn func()) {
	q.mu.Lock()
	if !q.closed {
		q.items = append(q.items, fn)
		q.cond.Signal()
	}
	q.mu.Unlock()
}

func (q *workQueue) run() {
	defer close(q.done)
	for {
		q.mu.Lock()
		for len(q.items) == 0 && !q.closed {
			q.cond.Wait()
		}
		if q.closed {
			q.mu.Unlock()
			return
		}
		fn := q.items[0]
		q.items = q.items[1:]
		q.mu.Unlock()
		fn()
	}
}

// close drops what has not started and waits for the running function.
func (q *workQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.items = nil
	q.cond.Broadcast()
	q.mu.Unlock()
	<-q.done
}
