package exec

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentlite/internal/hybrid/wire"
)

const (
	// FailForwardTimeout is how long a call whose device vanished waits for
	// the device to come back and say how the call ended.
	FailForwardTimeout = 90 * time.Second
	// DefaultCallTimeout bounds a call whose device stays connected.
	DefaultCallTimeout = 30 * time.Minute

	maxAbandoned     = 256 // calls given up on, kept to recognise a late outcome
	maxReportsThread = 16
	reportMaxRunes   = 600
)

// Target says which device a thread's calls go to. It is read for each call,
// because a thread can be bound to another device between two turns.
type Target struct {
	UID        string
	ThreadID   string
	SyncMode   string // "server" | "device"
	DeviceID   string
	DeviceName string

	// ServerName and Handle say where the agent runs and for whom. They only
	// appear in the [devices] block.
	ServerName string
	Handle     string
}

func (t Target) device() string {
	if t.DeviceName != "" {
		return t.DeviceName
	}
	if t.DeviceID != "" {
		return t.DeviceID
	}
	return "none"
}

// RouterOptions configures a Router.
type RouterOptions struct {
	// Send queues a frame for a device. An error means it is not connected.
	Send func(uid, deviceID string, f wire.Frame) error
	// Online reports whether a device is connected.
	Online func(uid, deviceID string) bool
	// FailForward and CallTimeout override the defaults above.
	FailForward time.Duration
	CallTimeout time.Duration
	Now         func() time.Time
}

// Router sends the device calls of every synced thread of a server to the
// devices they belong to, and guarantees that each call ends: with the
// result, or with a device_offline error a model can act on.
type Router struct {
	opts  RouterOptions
	epoch string // random, one per process
	seq   atomic.Uint64

	mu        sync.Mutex
	pending   map[string]*pendingCall
	conns     map[string]uint64 // device key → number of hellos seen
	tripped   map[string]bool   // threads whose current turn lost its device
	abandoned map[string]abandonedCall
	order     []string // abandoned call IDs, oldest first
	reports   map[string][]string
}

type pendingCall struct {
	id     string
	target Target
	tool   string
	conn   uint64 // value of Router.conns when the call was sent
	done   chan wire.ToolResult
	lost   chan bool // true: the device vanished; false: it still runs the call
}

type abandonedCall struct {
	target Target
	tool   string
}

// NewRouter returns a router. It starts nothing.
func NewRouter(opts RouterOptions) *Router {
	if opts.FailForward <= 0 {
		opts.FailForward = FailForwardTimeout
	}
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = DefaultCallTimeout
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	return &Router{
		opts:      opts,
		epoch:     hex.EncodeToString(rnd[:]),
		pending:   map[string]*pendingCall{},
		conns:     map[string]uint64{},
		tripped:   map[string]bool{},
		abandoned: map[string]abandonedCall{},
		reports:   map[string][]string{},
	}
}

func deviceKey(uid, deviceID string) string { return uid + "\x00" + deviceID }

// OfflineResult is the result of a call that did not reach its device, or
// whose outcome is not known.
func OfflineResult(device, callState string) string {
	raw, _ := json.Marshal(struct {
		Error     string `json:"error"`
		Device    string `json:"device"`
		CallState string `json:"call_state"`
	}{"device_offline", device, callState})
	return string(raw)
}

// EndTurn forgets that the thread's turn lost its device: the next turn tries
// the device again.
func (r *Router) EndTurn(threadID string) {
	r.mu.Lock()
	delete(r.tripped, threadID)
	r.mu.Unlock()
}

// Forget drops everything kept about a deleted thread.
func (r *Router) Forget(threadID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.tripped, threadID)
	delete(r.reports, threadID)
	for id, a := range r.abandoned {
		if a.target.ThreadID == threadID {
			delete(r.abandoned, id)
		}
	}
}

// Call runs one tool on the target's device and returns its result.
func (r *Router) Call(ctx context.Context, t Target, callID, tool string, args map[string]any) (content string, isError bool) {
	if t.SyncMode != "device" || t.DeviceID == "" {
		return OfflineResult(t.device(), wire.CallNotStarted), true
	}
	// A model's tool call ID may repeat, and a device answers a call it has
	// already run from its journal: the ID on the wire is never used twice.
	id := fmt.Sprintf("%s/%s/%s-%d", t.ThreadID, callID, r.epoch, r.seq.Add(1))
	p := &pendingCall{id: id, target: t, tool: tool, done: make(chan wire.ToolResult, 1), lost: make(chan bool, 4)}
	online := r.opts.Online(t.UID, t.DeviceID)
	r.mu.Lock()
	if r.tripped[t.ThreadID] || !online {
		r.tripped[t.ThreadID] = true
		r.mu.Unlock()
		return OfflineResult(t.device(), wire.CallNotStarted), true
	}
	if _, dup := r.pending[id]; dup {
		r.mu.Unlock()
		return `{"error":"duplicate_call_id"}`, true
	}
	p.conn = r.conns[deviceKey(t.UID, t.DeviceID)]
	r.pending[id] = p
	r.mu.Unlock()

	frame := wire.New(wire.TypeCall, wire.ToolCall{
		CallID: id, ThreadID: t.ThreadID, Tool: tool, Args: args, TimeoutMs: int(r.opts.CallTimeout / time.Millisecond),
	})
	frame.ID, frame.Thread = id, t.ThreadID
	if err := r.opts.Send(t.UID, t.DeviceID, frame); err != nil {
		r.mu.Lock()
		delete(r.pending, id)
		r.tripped[t.ThreadID] = true
		r.mu.Unlock()
		return OfflineResult(t.device(), wire.CallNotStarted), true
	}

	limit := time.NewTimer(r.opts.CallTimeout)
	defer limit.Stop()
	var giveUp <-chan time.Time
	var timer *time.Timer
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
		}
		timer, giveUp = nil, nil
	}
	defer stopTimer()
	for {
		select {
		case res := <-p.done:
			return res.Content, res.IsError
		case lost := <-p.lost:
			if !lost {
				stopTimer()
			} else if timer == nil {
				timer = time.NewTimer(r.opts.FailForward)
				giveUp = timer.C
			}
		case <-ctx.Done():
			if res, ok := r.drop(p, false); ok {
				return res.Content, res.IsError
			}
			r.cancel(p)
			return "The call was cancelled.", true
		case <-giveUp:
			if res, ok := r.drop(p, true); ok {
				return res.Content, res.IsError
			}
			return OfflineResult(t.device(), wire.CallUnknown), true
		case <-limit.C:
			if res, ok := r.drop(p, true); ok {
				return res.Content, res.IsError
			}
			r.cancel(p)
			return OfflineResult(t.device(), wire.CallUnknown), true
		}
	}
}

// drop stops waiting for p, unless its result arrived at the last moment. An
// abandoned call trips the turn, and its outcome is reported when it is
// learned later.
func (r *Router) drop(p *pendingCall, abandon bool) (wire.ToolResult, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case res := <-p.done:
		return res, true
	default:
	}
	delete(r.pending, p.id)
	if abandon {
		r.tripped[p.target.ThreadID] = true
		r.abandoned[p.id] = abandonedCall{target: p.target, tool: p.tool}
		r.order = append(r.order, p.id)
		for len(r.order) > maxAbandoned {
			delete(r.abandoned, r.order[0])
			r.order = r.order[1:]
		}
	}
	return wire.ToolResult{}, false
}

func (r *Router) cancel(p *pendingCall) {
	f := wire.New(wire.TypeCancel, wire.CancelCall{CallID: p.id})
	f.ID, f.Thread = p.id, p.target.ThreadID
	_ = r.opts.Send(p.target.UID, p.target.DeviceID, f)
}

func (p *pendingCall) signal(lost bool) {
	select {
	case p.lost <- lost:
	default:
	}
}

// DeviceConnected notes a new connection of a device.
func (r *Router) DeviceConnected(uid, deviceID string) {
	r.mu.Lock()
	r.conns[deviceKey(uid, deviceID)]++
	r.mu.Unlock()
}

// DeviceDisconnected starts the fail-forward clock of the device's calls.
func (r *Router) DeviceDisconnected(uid, deviceID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.pending {
		if p.target.UID == uid && p.target.DeviceID == deviceID {
			p.signal(true)
		}
	}
}

// Result handles a result frame. A result is accepted only from the device
// the call was sent to.
func (r *Router) Result(uid, deviceID string, res wire.ToolResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settleLocked(uid, deviceID, res)
}

// Journal handles the journal a device sends after each welcome.
func (r *Router) Journal(uid, deviceID string, j wire.Journal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range j.Entries {
		r.settleLocked(uid, deviceID, wire.ToolResult{CallID: e.CallID, Content: e.Content, IsError: e.IsError, CallState: wire.CallDone})
	}
	running := make(map[string]bool, len(j.Running))
	for _, id := range j.Running {
		running[id] = true
	}
	current := r.conns[deviceKey(uid, deviceID)]
	for _, p := range r.pending {
		if p.target.UID != uid || p.target.DeviceID != deviceID {
			continue
		}
		if running[p.id] {
			p.signal(false)
		} else if p.conn < current {
			// Sent on an earlier connection and unknown to the device.
			p.signal(true)
		}
	}
}

func (r *Router) settleLocked(uid, deviceID string, res wire.ToolResult) {
	if p := r.pending[res.CallID]; p != nil {
		if p.target.UID != uid || p.target.DeviceID != deviceID {
			return
		}
		delete(r.pending, res.CallID)
		p.done <- res // buffered; only the first result gets here
		return
	}
	a, ok := r.abandoned[res.CallID]
	if !ok || a.target.UID != uid || a.target.DeviceID != deviceID {
		return
	}
	delete(r.abandoned, res.CallID)
	outcome := "finished"
	switch {
	case res.CallState == wire.CallNotStarted:
		outcome = "did not start"
	case res.IsError:
		outcome = "failed"
	}
	text := strings.Join(strings.Fields(res.Content), " ")
	if rs := []rune(text); len(rs) > reportMaxRunes {
		text = string(rs[:reportMaxRunes]) + "…"
	}
	// The outcome is quoted: tool output must not be able to close the block.
	line := fmt.Sprintf("- %s on %s %s after the connection was lost; result: %q", a.tool, a.target.device(), outcome, text)
	list := append(r.reports[a.target.ThreadID], strings.ReplaceAll(line, "[/device_report]", "[ /device_report]"))
	if len(list) > maxReportsThread {
		list = list[len(list)-maxReportsThread:]
	}
	r.reports[a.target.ThreadID] = list
}

// TakeReport returns the [device_report] block of outcomes that arrived after
// their turn had given up on them, once, or "".
func (r *Router) TakeReport(threadID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.reports[threadID]
	if len(list) == 0 {
		return ""
	}
	delete(r.reports, threadID)
	return "[device_report]\nCalls reported earlier with call_state \"unknown\" have since been settled:\n" +
		strings.Join(list, "\n") + "\n[/device_report]"
}

// DevicesBlock renders the [devices] block of a thread. It names no time, so
// it changes only when the binding or the device's presence does.
func (r *Router) DevicesBlock(t Target, workDir string) string {
	server := ""
	if name := oneLine(t.ServerName); name != "" {
		server = "team server: " + name
		if h := strings.TrimPrefix(oneLine(t.Handle), "@"); h != "" {
			server += " | you run here for @" + h
		}
		server += " | Team Projects of this server: project_space(action=list)\n"
	}
	if t.SyncMode != "device" || t.DeviceID == "" {
		return "[devices]\n" + server + "This session runs on the team server only. No device is bound: desktop tools answer device_offline.\n[/devices]"
	}
	state := "offline (read, bash, edit, write and desktop tools answer device_offline)"
	if r.opts.Online(t.UID, t.DeviceID) {
		state = "online"
	}
	line := "bound device: " + oneLine(t.device()) + " | " + state
	if wd := oneLine(workDir); wd != "" {
		line += "\nworkdir on that device: " + wd
	}
	return "[devices]\n" + server + line + "\n[/devices]"
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
