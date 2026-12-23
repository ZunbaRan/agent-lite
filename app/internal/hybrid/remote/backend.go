// Package remote is the device side of a synced thread: an agent.Backend whose
// agent runs on the team server. Events arrive over the device's WebSocket
// link; whatever the link misses is fetched over REST, so the caller sees
// every event once and in order.
package remote

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/hybrid/link"
	"agentlite/internal/hybrid/wire"
)

const (
	ackTimeout  = 10 * time.Second // then the message is sent again over REST
	restTimeout = 90 * time.Second // starting a thread's agent can take a while
	pollBusy    = time.Second      // without a link, while a turn runs
	pollIdle    = 15 * time.Second
	sendTries   = 4
	historyWait = 20 * time.Second // how long a message waits for the transcript
	pageSize    = 500
)

var (
	errClosed     = errors.New("the session is closed")
	errNoHistory  = errors.New("the team server cannot be reached; this session is not loaded yet")
	errNoImages   = errors.New("a synced session cannot take images yet")
	errNewSession = errors.New("a synced thread cannot be reset; create a new session instead")
)

// API is the REST side of a thread, /v2/threads/{id}.
type API interface {
	Events(ctx context.Context, threadID string, since uint64, limit int) (events []wire.EventEnvelope, lastSeq uint64, running bool, err error)
	Input(ctx context.Context, threadID string, in wire.ThreadInput) (wire.InputAck, error)
	Abort(ctx context.Context, threadID string) error
	// Permanent reports whether repeating a failed request is pointless.
	Permanent(err error) bool
}

// Options configures a Backend.
type Options struct {
	// ThreadID is the thread, or "" when Create makes it with the first message.
	ThreadID string
	Create   func(ctx context.Context) (threadID string, err error)
	API      API
	// Link returns the device's link, or nil while there is none.
	Link func() *link.Link
	// Since is the last event the caller already has. It counts only with
	// SinceKnown; otherwise the backend follows from the thread's end.
	Since      uint64
	SinceKnown bool
	// OnHistory, when set, gets the thread's transcript once, before the first
	// event and before a message is sent: together they are the whole thread.
	// It is not called with SinceKnown or for a new thread, and must not block.
	OnHistory func(msgs []agent.SessionMessage)

	// PollBusy and PollIdle override how often a thread is read without a
	// link (tests).
	PollBusy time.Duration
	PollIdle time.Duration
}

// Backend implements agent.Backend for one synced thread.
type Backend struct {
	opts   Options
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	events chan agent.Event
	wake   chan struct{}
	outbox chan outMessage

	mu       sync.Mutex
	threadID string
	last     uint64
	known    bool // last is valid
	busy     bool
	model    string
	thinking string
	sent     map[string]bool // keys of our own messages not seen in the log yet
	inbox    []wire.EventEnvelope
	resub    bool

	loaded     chan struct{} // closed when the thread's end is known
	loadedOnce sync.Once
	closeOnce  sync.Once
}

type outMessage struct{ key, text, mode, model, thinking string }

var (
	_ agent.Backend            = (*Backend)(nil)
	_ agent.SteeringController = (*Backend)(nil)
)

// New returns a running backend. Close stops it; the thread goes on.
func New(opts Options) *Backend {
	if opts.Link == nil {
		opts.Link = func() *link.Link { return nil }
	}
	if opts.PollBusy <= 0 {
		opts.PollBusy = pollBusy
	}
	if opts.PollIdle <= 0 {
		opts.PollIdle = pollIdle
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &Backend{
		opts: opts, ctx: ctx, cancel: cancel,
		events: make(chan agent.Event, 256), wake: make(chan struct{}, 1), outbox: make(chan outMessage, 64),
		threadID: opts.ThreadID, last: opts.Since, known: opts.SinceKnown || opts.ThreadID == "",
		sent: map[string]bool{}, loaded: make(chan struct{}),
	}
	if b.known {
		b.setLoaded()
	}
	b.wg.Add(2)
	go b.follow()
	go b.deliverOutbox()
	return b
}

// ThreadID returns the thread, "" before the first message created it.
func (b *Backend) ThreadID() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.threadID
}

func (b *Backend) setLoaded() { b.loadedOnce.Do(func() { close(b.loaded) }) }

func (b *Backend) poke() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

func (b *Backend) emit(ev agent.Event) {
	select {
	case b.events <- ev:
	case <-b.ctx.Done():
	}
}

// ---------- Following the thread ----------

func (b *Backend) follow() {
	defer b.wg.Done()
	var cur *link.Link
	unsub := func() {}
	defer func() {
		if id := b.ThreadID(); cur != nil && id != "" {
			_ = cur.Send(wire.Frame{Type: wire.TypeUnsub, Thread: id})
		}
		unsub()
	}()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-b.wake:
		case <-timer.C:
		}
		id := b.ThreadID()
		if id == "" {
			continue // the first message wakes us
		}
		if l := b.opts.Link(); l != cur { // the device joined another server, or reconnected its workspace
			unsub()
			cur, unsub = l, func() {}
			if l != nil {
				unsub = l.Subscribe(b.subscriber())
				b.mu.Lock()
				b.resub = true
				b.mu.Unlock()
			}
		}
		up := cur != nil && cur.Connected()
		b.mu.Lock()
		known, resub := b.known, b.resub
		b.mu.Unlock()
		if !known {
			if !b.findEnd(id) {
				b.rearm(timer, b.opts.PollBusy)
				continue
			}
		}
		switch {
		case up && resub:
			b.mu.Lock()
			b.resub, b.inbox = false, nil
			since := b.last
			b.mu.Unlock()
			f := wire.New(wire.TypeSub, wire.Sub{Since: since})
			f.Thread = id
			if cur.Send(f) != nil {
				b.mu.Lock()
				b.resub = true
				b.mu.Unlock()
			}
		case !up:
			b.catchUp(id, math.MaxUint64)
		}
		b.drainInbox(id)
		if up {
			// Events are pushed. The slow timer only notices a replaced link.
			b.rearm(timer, b.opts.PollIdle)
			continue
		}
		if b.Status() == agent.Busy {
			b.rearm(timer, b.opts.PollBusy)
		} else {
			b.rearm(timer, b.opts.PollIdle)
		}
	}
}

func (b *Backend) rearm(t *time.Timer, d time.Duration) {
	t.Stop()
	select {
	case <-t.C:
	default:
	}
	t.Reset(d)
}

// subscriber hands link traffic to the follower. It runs on the link's read
// loop and never blocks.
func (b *Backend) subscriber() link.Subscriber {
	again := func() {
		b.mu.Lock()
		b.resub = true
		b.mu.Unlock()
		b.poke()
	}
	return link.Subscriber{
		OnWelcome:    func(wire.Welcome) { again() },
		OnDisconnect: again,
		OnEvent: func(threadID string, ev wire.EventEnvelope) {
			b.mu.Lock()
			mine := threadID != "" && threadID == b.threadID
			if mine {
				b.inbox = append(b.inbox, ev)
			}
			b.mu.Unlock()
			if mine {
				b.poke()
			}
		},
	}
}

// findEnd learns where the thread ends, for a caller that did not say.
func (b *Backend) findEnd(id string) bool {
	ctx, cancel := context.WithTimeout(b.ctx, restTimeout)
	defer cancel()
	failed := func(err error) bool {
		if b.opts.API.Permanent(err) {
			b.setLoaded() // nothing to wait for: a message gets the server's answer
		}
		return false
	}
	var msgs []agent.SessionMessage
	var read uint64
	if b.opts.OnHistory != nil {
		var err error
		if msgs, read, err = LoadHistory(ctx, b.opts.API, id); err != nil {
			return failed(err)
		}
	}
	_, last, running, err := b.opts.API.Events(ctx, id, math.MaxInt64, 1)
	if err != nil {
		return failed(err)
	}
	if b.opts.OnHistory != nil {
		last = read // what came after the transcript is read as events
		b.opts.OnHistory(msgs)
	}
	b.mu.Lock()
	if !b.known {
		b.last, b.known = last, true
	}
	b.mu.Unlock()
	b.setLoaded()
	if running {
		b.setBusy(true)
	}
	return true
}

func (b *Backend) drainInbox(id string) {
	for {
		b.mu.Lock()
		if len(b.inbox) == 0 {
			b.mu.Unlock()
			return
		}
		env := b.inbox[0]
		b.inbox = b.inbox[1:]
		last := b.last
		b.mu.Unlock()
		if env.Seq > last+1 {
			// The server sends only its newest event to a reader far behind.
			if !b.catchUp(id, env.Seq) {
				b.mu.Lock()
				b.resub, b.inbox = true, nil
				b.mu.Unlock()
				time.AfterFunc(b.opts.PollBusy, b.poke)
				return
			}
			continue
		}
		b.apply(env)
	}
}

// catchUp reads events over REST until the thread's end, or until upTo.
func (b *Backend) catchUp(id string, upTo uint64) bool {
	for {
		b.mu.Lock()
		since := b.last
		b.mu.Unlock()
		if since >= upTo {
			return true
		}
		ctx, cancel := context.WithTimeout(b.ctx, restTimeout)
		events, last, _, err := b.opts.API.Events(ctx, id, since, pageSize)
		cancel()
		if err != nil {
			return false
		}
		for _, env := range events {
			b.apply(env)
		}
		if len(events) == 0 || events[len(events)-1].Seq >= last {
			return true
		}
	}
}

// apply passes one event on, unless it was seen before.
func (b *Backend) apply(env wire.EventEnvelope) {
	ev := env.Event
	b.mu.Lock()
	if env.Seq <= b.last {
		b.mu.Unlock()
		return
	}
	b.last = env.Seq
	own := ev.Kind == agent.UserInput && b.sent[ev.EntryID]
	if own {
		delete(b.sent, ev.EntryID)
	}
	b.mu.Unlock()

	switch ev.Kind {
	case agent.UserInput:
		if !own {
			b.emit(ev) // typed on another device
		}
		b.setBusy(true)
	case agent.TurnDone:
		b.finishTurn(ev)
	case agent.StatusChg:
		// Only a turn can be cut short. The server unloads an idle agent and
		// starts it again with the next message; older logs recorded that.
		b.mu.Lock()
		busy := b.busy
		b.mu.Unlock()
		if ev.Status == agent.Offline && busy {
			b.emit(agent.Event{Kind: agent.Error, Text: "The agent on the team server stopped. Send another message to start it again."})
			b.finishTurn(agent.Event{Kind: agent.TurnDone, Aborted: true})
		}
	case agent.TextDelta, agent.ThinkDelta, agent.ToolStart:
		b.setBusy(true) // a queued message started its turn
		b.emit(ev)
	default:
		b.emit(ev)
	}
}

func (b *Backend) finishTurn(ev agent.Event) {
	b.mu.Lock()
	b.busy = false
	b.mu.Unlock()
	b.emit(ev)
	b.emit(agent.Event{Kind: agent.StatusChg, Status: agent.Ready})
}

func (b *Backend) setBusy(v bool) {
	b.mu.Lock()
	changed := b.busy != v
	b.busy = v
	b.mu.Unlock()
	if changed && v {
		b.emit(agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
	}
}

// ---------- Sending ----------

// deliverOutbox sends the user's messages one after the other. Each has a
// key, so a message is sent again without fear of running it twice.
func (b *Backend) deliverOutbox() {
	defer b.wg.Done()
	for {
		select {
		case <-b.ctx.Done():
			return
		case m := <-b.outbox:
			b.emit(agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
			if err := b.send(m); err != nil && b.ctx.Err() == nil {
				b.mu.Lock()
				delete(b.sent, m.key)
				b.mu.Unlock()
				b.emit(agent.Event{Kind: agent.Error, Text: err.Error()})
				b.finishTurn(agent.Event{Kind: agent.TurnDone, Aborted: true})
			}
		}
	}
}

func (b *Backend) send(m outMessage) error {
	id := b.ThreadID()
	if id == "" {
		if b.opts.Create == nil {
			return errors.New("the session has no thread on the team server")
		}
		ctx, cancel := context.WithTimeout(b.ctx, restTimeout)
		created, err := b.opts.Create(ctx)
		cancel()
		if err != nil {
			return err
		}
		id = created
		b.mu.Lock()
		b.threadID, b.last, b.known, b.resub = id, 0, true, true
		b.mu.Unlock()
	}
	b.poke() // follow before the first event of the answer
	// The thread's end must be known first, or the answer could be taken for
	// something that was there before.
	loading := time.NewTimer(historyWait)
	defer loading.Stop()
	select {
	case <-b.loaded:
	case <-loading.C:
		return errNoHistory
	case <-b.ctx.Done():
		return errClosed
	}

	in := wire.ThreadInput{Key: m.key, Text: m.text, Mode: m.mode, Model: m.model, Thinking: m.thinking}
	var err error
	wait := 300 * time.Millisecond
	for try := 0; try < sendTries; try++ {
		if try > 0 {
			select {
			case <-b.ctx.Done():
				return errClosed
			case <-time.After(wait):
			}
			wait *= 3
		}
		var ack wire.InputAck
		var viaLink bool
		if try == 0 {
			ack, viaLink = b.sendOverLink(id, in)
		}
		if !viaLink {
			ctx, cancel := context.WithTimeout(b.ctx, restTimeout)
			ack, err = b.opts.API.Input(ctx, id, in)
			cancel()
			if err != nil {
				if b.opts.API.Permanent(err) {
					return err
				}
				continue
			}
		}
		if ack.Error != "" {
			return errors.New(ack.Error)
		}
		b.mu.Lock()
		if !b.known {
			b.last, b.known = ack.Seq, true
		}
		b.mu.Unlock()
		b.poke()
		return nil
	}
	return err
}

// sendOverLink reports ok when the server answered.
func (b *Backend) sendOverLink(id string, in wire.ThreadInput) (ack wire.InputAck, ok bool) {
	l := b.opts.Link()
	if l == nil || !l.Connected() {
		return ack, false
	}
	ch := make(chan wire.InputAck, 1)
	cancel := l.Subscribe(link.Subscriber{OnInputAck: func(frameID, _ string, a wire.InputAck) {
		if frameID == in.Key {
			select {
			case ch <- a:
			default:
			}
		}
	}})
	defer cancel()
	f := wire.New(wire.TypeInput, in)
	f.ID, f.Thread = in.Key, id
	if l.Send(f) != nil {
		return ack, false
	}
	timer := time.NewTimer(ackTimeout)
	defer timer.Stop()
	select {
	case ack = <-ch:
		return ack, true
	case <-timer.C:
	case <-b.ctx.Done():
	}
	return ack, false
}

func (b *Backend) enqueue(text, mode string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("the message is empty")
	}
	var rnd [12]byte
	_, _ = rand.Read(rnd[:])
	key := hex.EncodeToString(rnd[:])
	b.mu.Lock()
	m := outMessage{key: key, text: text, mode: mode, model: b.model, thinking: b.thinking}
	b.sent[key] = true
	wasBusy := b.busy
	b.busy = true
	b.mu.Unlock()
	if b.ctx.Err() != nil {
		return errClosed
	}
	select {
	case b.outbox <- m:
		return nil
	default:
		b.mu.Lock()
		delete(b.sent, key)
		b.busy = wasBusy
		b.mu.Unlock()
		return errors.New("too many messages are waiting for the team server")
	}
}

// ---------- agent.Backend ----------

// Prompt sends a message. It returns before the server has it; a message that
// cannot be delivered ends its turn with an Error event.
func (b *Backend) Prompt(text string) error { return b.enqueue(text, wire.ModeQueue) }

// Steer adds a message to the running turn.
func (b *Backend) Steer(text string, images []agent.ImageAttachment) error {
	if len(images) > 0 {
		return errNoImages
	}
	return b.enqueue(text, wire.ModeSteer)
}

// FollowUp sends a message that runs after the current turn.
func (b *Backend) FollowUp(text string, images []agent.ImageAttachment) error {
	return b.PromptWithImages(text, images)
}

// PromptWithImages is Prompt; images are refused.
func (b *Backend) PromptWithImages(text string, images []agent.ImageAttachment) error {
	if len(images) > 0 {
		return errNoImages
	}
	return b.Prompt(text)
}

// Abort asks the server to stop the running turn.
func (b *Backend) Abort() error {
	id := b.ThreadID()
	if id == "" || b.ctx.Err() != nil {
		return nil
	}
	if l := b.opts.Link(); l != nil && l.Send(wire.Frame{Type: wire.TypeAbort, Thread: id}) == nil {
		return nil
	}
	go func() {
		ctx, cancel := context.WithTimeout(b.ctx, restTimeout)
		defer cancel()
		_ = b.opts.API.Abort(ctx, id)
	}()
	return nil
}

// NewSession is refused: a thread is one conversation.
func (b *Backend) NewSession() error { return errNewSession }

// SetModel applies from the next message on.
func (b *Backend) SetModel(model, thinking string) error {
	b.mu.Lock()
	b.model, b.thinking = model, thinking
	b.mu.Unlock()
	return nil
}

// Events streams what the thread does.
func (b *Backend) Events() <-chan agent.Event { return b.events }

// Status is Busy while a turn runs. A lost connection does not make the
// backend offline: the turn goes on at the server.
func (b *Backend) Status() agent.Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.busy {
		return agent.Busy
	}
	return agent.Ready
}

// Restart reads the thread again at once.
func (b *Backend) Restart() error {
	b.poke()
	return nil
}

// Close stops following the thread. A running turn goes on at the server.
func (b *Backend) Close() error {
	b.cancel()
	b.wg.Wait()
	b.closeOnce.Do(func() { close(b.events) }) // only the two goroutines send
	return nil
}
