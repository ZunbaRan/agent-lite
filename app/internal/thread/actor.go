package thread

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/hybrid/wire"
)

// ErrEmptyInput is returned for a message with no text.
var ErrEmptyInput = errors.New("thread: the message is empty")

// Actor runs one thread. Its backend is opened by the first message and
// closed when the thread has been idle for a while; the event log and the
// session files carry everything over.
type Actor struct {
	reg *Registry
	log *Log

	// inputMu orders the messages of this thread and guards opening and
	// closing the backend. It may be held for as long as a backend takes to
	// start, which holds up this thread only.
	inputMu sync.Mutex
	b       agent.Backend
	release func()
	stop    chan struct{}
	pumped  chan struct{}

	saveMu sync.Mutex // orders writes of the thread's index entry

	mu         sync.Mutex // guards the fields below; never held while calling out
	t          Thread
	live       agent.Backend // b, for Abort, which must not wait for inputMu
	running    bool
	turnHadErr bool
	cutMidTurn bool
	lastUsed   time.Time
	lastKey    string // key of the last message in the log
	deleted    bool
}

// Info returns the thread as it is now.
func (a *Actor) Info() Thread {
	last := a.log.LastSeq()
	a.mu.Lock()
	defer a.mu.Unlock()
	t := a.t
	t.LastSeq, t.Running = last, a.running
	return t
}

// Submit hands one message to the agent. While a turn is running the message
// joins it (steer) or waits for it to end. A repeated idempotency key returns
// the first answer and runs nothing.
func (a *Actor) Submit(ctx context.Context, in wire.ThreadInput) (ack wire.InputAck, err error) {
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return wire.InputAck{}, ErrEmptyInput
	}
	a.inputMu.Lock()
	defer a.inputMu.Unlock()
	info := a.Info()

	if in.Key != "" {
		prev, dup, kerr := a.reg.claimKey(info, in.Key)
		if kerr != nil {
			return wire.InputAck{}, kerr
		}
		if dup {
			return prev, nil
		}
		defer func() { a.reg.settleKey(info, in.Key, ack, err) }()
	}
	b, err := a.openLocked(ctx)
	if err != nil {
		return wire.InputAck{}, err
	}
	if in.Model != "" || in.Thinking != "" {
		if err := a.setModelLocked(b, in.Model, in.Thinking); err != nil {
			return wire.InputAck{}, err
		}
	}

	a.mu.Lock()
	wasRunning := a.running
	a.running = true
	if !wasRunning {
		a.turnHadErr = false
	}
	a.cutMidTurn = false
	a.t.RunFailure = ""
	a.lastUsed = a.reg.now()
	repeat := in.Key != "" && a.lastKey == in.Key
	a.lastKey = in.Key
	a.mu.Unlock()

	ack = wire.InputAck{Seq: a.log.LastSeq(), Queued: wasRunning}
	if !repeat { // else a retry of a message that failed after it was logged
		if err := a.log.Append(agent.Event{Kind: agent.UserInput, Text: text, EntryID: in.Key}); err != nil {
			a.setRunning(wasRunning)
			return wire.InputAck{}, err
		}
	}
	prompt := text
	seedPath := filepath.Join(a.reg.Dir(info), SeedFile)
	seed, seedErr := os.ReadFile(seedPath)
	if seedErr == nil {
		prompt = strings.TrimSpace(string(seed)) + "\n\n" + text
	}
	if sc, ok := b.(agent.SteeringController); ok && wasRunning && in.Mode == wire.ModeSteer {
		err = sc.Steer(prompt, nil)
		ack.Queued = false
	} else {
		err = b.Prompt(prompt)
	}
	if err != nil {
		a.setRunning(wasRunning)
		_ = a.log.Append(agent.Event{Kind: agent.Error, Text: err.Error()})
		if !wasRunning {
			_ = a.log.Append(agent.Event{Kind: agent.TurnDone, Aborted: true})
		}
		return wire.InputAck{}, err
	}
	if seedErr == nil {
		_ = os.Remove(seedPath)
	}
	a.save()
	return ack, nil
}

func (a *Actor) setRunning(v bool) {
	a.mu.Lock()
	a.running = v
	a.mu.Unlock()
}

// Abort stops the running turn. It does not wait for a message being handed in.
func (a *Actor) Abort() error {
	a.mu.Lock()
	b := a.live
	a.mu.Unlock()
	if b == nil {
		return nil
	}
	return b.Abort()
}

// SetModel changes the model of the thread, now and for later turns.
func (a *Actor) SetModel(model, thinking string) error {
	a.inputMu.Lock()
	defer a.inputMu.Unlock()
	return a.setModelLocked(a.b, model, thinking)
}

func (a *Actor) setModelLocked(b agent.Backend, model, thinking string) error {
	a.mu.Lock()
	if model == "" {
		model = a.t.Model
	}
	if thinking == "" {
		thinking = a.t.Thinking
	}
	same := model == a.t.Model && thinking == a.t.Thinking
	a.mu.Unlock()
	if same {
		return nil
	}
	if b != nil {
		if err := b.SetModel(model, thinking); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.t.Model, a.t.Thinking = model, thinking
	a.mu.Unlock()
	a.save()
	return nil
}

// Events returns the events after since; see Log.Replay.
func (a *Actor) Events(since uint64, limit int) ([]wire.EventEnvelope, uint64, error) {
	return a.log.Replay(since, limit)
}

// Subscribe follows the thread; see Log.Subscribe.
func (a *Actor) Subscribe(since uint64, burst int, fn func(wire.EventEnvelope)) (unsubscribe func(), err error) {
	return a.log.Subscribe(since, burst, fn)
}

// RecoverIfInterrupted checks whether this server-mode thread has an unfinished
// turn on disk (repaired dangling tool calls or an unanswered user prompt) and
// resumes it automatically up to MaxAutoRestarts consecutive times.
func (a *Actor) RecoverIfInterrupted(ctx context.Context) (bool, error) {
	a.inputMu.Lock()
	defer a.inputMu.Unlock()

	a.mu.Lock()
	if a.deleted || a.running || a.t.SyncMode != "server" || a.t.RunFailure == "restart_limit" {
		a.mu.Unlock()
		return false, nil
	}
	hasSession := a.t.SessionFile != ""
	wasCut := a.cutMidTurn
	a.cutMidTurn = false
	a.mu.Unlock()

	if !wasCut && !hasSession {
		return false, nil
	}

	b, err := a.openLocked(ctx)
	if err != nil {
		return false, err
	}
	ic, ok := b.(agent.InterruptedTurnController)
	if !ok {
		return false, nil
	}
	info, interrupted := ic.ConsumeInterruptedTurn()
	if !interrupted || !info.Interrupted() {
		return false, nil
	}

	a.mu.Lock()
	restarts := a.t.Restarts
	if restarts >= MaxAutoRestarts {
		a.t.RunFailure = "restart_limit"
		a.mu.Unlock()
		_ = a.log.Append(agent.Event{
			Kind: agent.Error,
			Text: "Thread interrupted 3 times consecutively; automatic recovery paused.",
		})
		_ = a.log.Append(agent.Event{Kind: agent.TurnDone, Aborted: true})
		a.save()
		return false, nil
	}
	// Persist the incremented restart counter BEFORE resuming so another hard
	// crash mid-turn is guaranteed to advance the 3-strike circuit breaker.
	a.t.Restarts = restarts + 1
	a.t.RunFailure = ""
	a.running = true
	a.turnHadErr = false
	a.lastUsed = a.reg.now()
	a.mu.Unlock()
	a.save()

	if err := ic.ContinueInterruptedTurn(); err != nil {
		a.setRunning(false)
		_ = a.log.Append(agent.Event{Kind: agent.Error, Text: err.Error()})
		_ = a.log.Append(agent.Event{Kind: agent.TurnDone, Aborted: true})
		a.save()
		return false, err
	}
	return true, nil
}

// openLocked returns the backend, opening it when the thread was idle.
func (a *Actor) openLocked(ctx context.Context) (agent.Backend, error) {
	a.mu.Lock()
	deleted := a.deleted
	a.mu.Unlock()
	if deleted {
		return nil, ErrNotFound
	}
	if a.b != nil {
		if a.b.Status() != agent.Offline {
			return a.b, nil
		}
		a.closeLocked() // it stopped by itself: start over from the transcript
	}
	t := a.Info()
	b, release, err := a.reg.opts.Open(ctx, t)
	if err != nil {
		return nil, err
	}
	if sc, ok := b.(agent.SessionController); ok && t.SessionFile != "" {
		file := filepath.Join(a.reg.Dir(t), filepath.FromSlash(t.SessionFile))
		if _, err := os.Stat(file); err == nil {
			if _, err := sc.SwitchSession(file); err != nil {
				_ = b.Close()
				release()
				return nil, err
			}
		}
	}
	a.b, a.release = b, release
	a.stop, a.pumped = make(chan struct{}), make(chan struct{})
	go a.pump(b, a.stop, a.pumped)
	a.mu.Lock()
	a.live = b
	a.mu.Unlock()
	return b, nil
}

func (a *Actor) pump(b agent.Backend, stop, pumped chan struct{}) {
	defer close(pumped)
	for {
		select {
		case <-stop:
			return
		case ev, ok := <-b.Events():
			if !ok {
				return
			}
			a.handle(ev)
		}
	}
}

func (a *Actor) handle(ev agent.Event) {
	if ev.Kind == agent.StatusChg && ev.Status != agent.Offline {
		// Busy and ready follow from the other events and are not logged. A
		// turn can also start by itself, when a background task reports.
		if ev.Status == agent.Busy {
			a.setRunning(true)
		}
		return
	}
	if ev.Kind == agent.Error {
		a.mu.Lock()
		a.turnHadErr = true
		a.mu.Unlock()
	}
	stopped := ev.Kind == agent.StatusChg && ev.Status == agent.Offline
	if stopped {
		a.mu.Lock()
		idle := !a.running
		a.mu.Unlock()
		if idle {
			return // nothing was lost: the next message starts it again
		}
	}
	ended := ev.Kind == agent.TurnDone || stopped
	if ended {
		// Everything a reader may ask next must already see the turn as over.
		if fn := a.reg.opts.OnTurnEnd; fn != nil {
			fn(a.Info())
		}
		a.mu.Lock()
		cleanTurn := ev.Kind == agent.TurnDone && !ev.Aborted && !a.turnHadErr
		if cleanTurn {
			a.t.Restarts = 0
			a.t.RunFailure = ""
		}
		a.turnHadErr = false
		a.running = false
		a.lastUsed = a.reg.now()
		a.mu.Unlock()
	}
	if err := a.log.Append(ev); err != nil {
		a.reg.logf("thread %s: %v", a.Info().ID, err)
	}
	if ended {
		a.save()
	}
}

// save writes the thread's current state to the index.
func (a *Actor) save() {
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	a.mu.Lock()
	b := a.live
	a.mu.Unlock()
	file := ""
	if sc, ok := b.(agent.SessionController); ok {
		file = sc.CurrentSessionFile()
	}
	a.mu.Lock()
	if file != "" {
		if rel, err := filepath.Rel(a.reg.Dir(a.t), file); err == nil && filepath.IsLocal(rel) {
			a.t.SessionFile = filepath.ToSlash(rel)
		}
	}
	a.t.UpdatedAt = a.reg.now()
	deleted := a.deleted
	a.mu.Unlock()
	if deleted {
		return
	}
	if err := a.reg.store(a.Info()); err != nil {
		a.reg.logf("thread: save: %v", err)
	}
}

// busy reports whether closing the backend would lose work.
func (a *Actor) busy() bool {
	a.mu.Lock()
	b, running := a.live, a.running
	a.mu.Unlock()
	if running || b == nil {
		return running
	}
	if b.Status() == agent.Busy {
		return true
	}
	if bc, ok := b.(agent.BackgroundController); ok {
		for _, t := range bc.BGTasks() {
			if t.Status == "queued" || t.Status == "running" {
				return true
			}
		}
	}
	return false
}

// unloadIdle closes the backend of a thread idle for at least idle.
func (a *Actor) unloadIdle(idle time.Duration) bool {
	if !a.inputMu.TryLock() {
		return false // a message is being handed in
	}
	defer a.inputMu.Unlock()
	a.mu.Lock()
	recent := a.reg.now().Sub(a.lastUsed) < idle
	a.mu.Unlock()
	if a.b == nil || recent || a.busy() {
		return false
	}
	a.closeLocked()
	return true
}

// closeLocked closes the backend. That it goes offline now is our doing and
// no event of the thread, so the pump stops before the backend does.
func (a *Actor) closeLocked() {
	if a.b == nil {
		return
	}
	close(a.stop)
	<-a.pumped
	_ = a.b.Close()
	a.drain(a.b)
	a.mu.Lock()
	cut := a.running
	a.live = nil
	a.running = false
	a.mu.Unlock()
	if cut {
		_ = a.log.Append(agent.Event{Kind: agent.TurnDone, Aborted: true})
	}
	a.release()
	a.b, a.release = nil, nil
	a.log.Release()
}

// drain logs what a closed backend had still queued, except its status.
func (a *Actor) drain(b agent.Backend) {
	for {
		select {
		case ev, ok := <-b.Events():
			if !ok {
				return
			}
			if ev.Kind != agent.StatusChg {
				a.handle(ev)
			}
		default:
			return
		}
	}
}

// shutdown aborts the turn and closes the thread for good.
func (a *Actor) shutdown(deleted bool) {
	_ = a.Abort()
	a.inputMu.Lock()
	defer a.inputMu.Unlock()
	if deleted {
		a.mu.Lock()
		a.deleted = true
		a.mu.Unlock()
	}
	a.closeLocked()
	a.log.Close()
}
