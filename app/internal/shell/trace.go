package shell

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"agentlite/internal/agent"
)

// The trace (prototype scenarios 7–8): every turn's hooks, thinking, tool
// calls and reply, as they happen. It stays on this Mac: the Trace card
// shows it, a step opens its Detail, and a tool that changed data opens
// Before → After.

type traceKind string

const (
	evHook   traceKind = "hook"
	evThink  traceKind = "think"
	evTool   traceKind = "tool"
	evText   traceKind = "text"
	evSettle traceKind = "settle"
)

type traceStatus string

const (
	stRun  traceStatus = "run"
	stOK   traceStatus = "ok"
	stWait traceStatus = "wait"
	stErr  traceStatus = "err"
)

type traceEvent struct {
	id     int
	kind   traceKind
	name   string // tool name without the server prefix, hook name, …
	status traceStatus
	start  time.Time
	dur    time.Duration
	text   string // thinking, or the reply's text
	deltas deltaBuffer
	args   string // pretty JSON
	result string
	toolID string
	app    string     // the card a tool works on ("todo", …)
	diff   *traceDiff // what the tool changed, if it changed data
}

// traceDiff is a snapshot of one app's items right before and right after
// a tool.
type traceDiff struct {
	scope         string // "Todos"
	before, after []diffRow
}

type diffRow struct{ id, text string }

type traceTurn struct {
	id     int
	n      int // 1-based, for "Turn 3"
	prompt string
	start  time.Time
	total  time.Duration
	done   bool
	events []*traceEvent
}

type traceState struct {
	turns  []*traceTurn
	next   int
	nextEv int
	shown  int // the turn the Trace card shows; 0 for the newest
	// The step the Detail card shows: a turn's event, or a tool or hook
	// by name (from Tools & hooks).
	detail traceRef
	diff   traceRef
	// diffs waiting for their tool's end event, by tool name.
	pending map[string]*traceDiff
	counts  map[string]int // calls per tool and hook, for Tools & hooks
}

type traceRef struct {
	turn, ev int
	tool     string
	hook     string
}

// hooks are the checks Agent Lite runs around the agent.
var hooks = []struct{ name, desc string }{
	{"before_prompt", "Adds queued window events to the user message"},
	{"before_tool · confirm_gate", "Blocks destructive tools until the user confirms in a card"},
	{"before_tool · yield", "Waits while your pointer is on the card the agent wants to change, so nothing is written under your hand"},
	{"after_tool · publish", "Publishes a bus event so open windows refresh"},
}

func (s *Shell) curTurn() *traceTurn {
	if n := len(s.trace.turns); n > 0 && !s.trace.turns[n-1].done {
		return s.trace.turns[n-1]
	}
	return nil
}

func (s *Shell) turnByID(id int) *traceTurn {
	for _, t := range s.trace.turns {
		if t.id == id {
			return t
		}
	}
	return nil
}

// traceBegin starts a turn: the prompt, and the before_prompt hook that
// added the queued app events to it.
func (s *Shell) traceBegin(prompt, ctx string) *traceTurn {
	if t := s.curTurn(); t != nil {
		s.traceSettle(t, false) // a follow-up while running: the old turn ends here
	}
	s.trace.next++
	t := &traceTurn{id: s.trace.next, n: len(s.trace.turns) + 1, prompt: prompt, start: time.Now()}
	s.trace.turns = append(s.trace.turns, t)
	if len(s.trace.turns) > 50 {
		s.trace.turns = s.trace.turns[len(s.trace.turns)-50:]
	}
	ev := s.traceAdd(t, evHook, "before_prompt", stOK)
	ev.dur = time.Millisecond
	n := strings.Count(ctx, "\n- ")
	ev.args = fmt.Sprintf("{\n  \"queued_events\": %d\n}", max(0, n-1))
	if ctx != "" {
		ev.result = strings.TrimSpace(ctx)
	} else {
		ev.result = "no queued events"
	}
	s.count("before_prompt")
	return t
}

func (s *Shell) traceAdd(t *traceTurn, kind traceKind, name string, st traceStatus) *traceEvent {
	s.trace.nextEv++
	ev := &traceEvent{id: s.trace.nextEv, kind: kind, name: name, status: st, start: time.Now()}
	t.events = append(t.events, ev)
	return ev
}

func (s *Shell) count(name string) {
	if s.trace.counts == nil {
		s.trace.counts = map[string]int{}
	}
	s.trace.counts[name]++
}

// last returns the turn's last event if it is of kind and running.
func (t *traceTurn) last(kind traceKind) *traceEvent {
	if n := len(t.events); n > 0 {
		if e := t.events[n-1]; e.kind == kind && e.status == stRun {
			return e
		}
	}
	return nil
}

// closeStreams ends the running thinking or reply step.
func (t *traceTurn) closeStreams() {
	for _, e := range t.events {
		if (e.kind == evThink || e.kind == evText) && e.status == stRun {
			e.status, e.dur = stOK, time.Since(e.start)
			e.deltas = deltaBuffer{}
		}
	}
}

// traceEvent records an agent event in the current turn.
func (s *Shell) traceAgent(e agent.Event) {
	t := s.curTurn()
	if t == nil {
		return
	}
	switch e.Kind {
	case agent.ThinkDelta:
		ev := t.last(evThink)
		if ev == nil {
			t.closeStreams()
			ev = s.traceAdd(t, evThink, "reasoning", stRun)
		}
		ev.deltas.append(&ev.text, e.Text)
	case agent.TextDelta:
		ev := t.last(evText)
		if ev == nil {
			t.closeStreams()
			ev = s.traceAdd(t, evText, "assistant message", stRun)
		}
		ev.deltas.append(&ev.text, e.Text)
	case agent.ToolStart:
		t.closeStreams()
		ev := s.traceAdd(t, evTool, e.Tool, stRun)
		ev.toolID, ev.args, ev.app = e.ToolID, prettyJSON(e.Args), toolApp(e.Tool)
		s.count(e.Tool)
	case agent.ToolEnd:
		for i := len(t.events) - 1; i >= 0; i-- {
			ev := t.events[i]
			if ev.kind == evTool && ev.status == stRun && (ev.toolID == e.ToolID || (e.ToolID == "" && ev.name == e.Tool)) {
				ev.status, ev.dur, ev.result = stOK, time.Since(ev.start), e.Result
				if e.IsError {
					ev.status = stErr
				}
				if d := s.trace.pending[e.Tool]; d != nil {
					ev.diff = d
					delete(s.trace.pending, e.Tool)
				}
				break
			}
		}
	case agent.TurnDone:
		s.traceSettle(t, e.Aborted)
	}
}

// traceSettle ends a turn.
func (s *Shell) traceSettle(t *traceTurn, aborted bool) {
	t.closeStreams()
	for _, e := range t.events {
		if e.status == stRun || e.status == stWait {
			e.status, e.dur = stErr, time.Since(e.start)
		}
	}
	st := stOK
	if aborted {
		st = stErr
	}
	ev := s.traceAdd(t, evSettle, "agent_settled", st)
	t.total = time.Since(t.start)
	ev.dur = t.total
	t.done = true
}

// traceHook records a host hook in the current turn and returns it, so
// a hook that waits can finish later.
func (s *Shell) traceHook(name string, st traceStatus, args string) *traceEvent {
	t := s.curTurn()
	if t == nil {
		return nil
	}
	t.closeStreams()
	ev := s.traceAdd(t, evHook, name, st)
	ev.args = args
	s.count(name)
	return ev
}

func (e *traceEvent) finish(st traceStatus, result string) {
	if e == nil {
		return
	}
	e.status, e.dur, e.result = st, time.Since(e.start), result
}

// traceLabel is the link under a turn's reply: "6 steps · 2.4 s".
func (t *traceTurn) label() string {
	if !t.done {
		return fmt.Sprintf("%d steps · running", len(t.events))
	}
	return fmt.Sprintf("%d steps · %s", len(t.events), fmtDur(t.total))
}

// fmtDur writes a step's time as the prototype does: "693 ms", "2.4 s".
func fmtDur(d time.Duration) string {
	switch {
	case d < time.Millisecond:
		return "1 ms"
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1f s", d.Seconds())
	}
	return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
}

func prettyJSON(s string) string {
	if s == "" || s == "null" {
		return ""
	}
	var b bytes.Buffer
	if json.Indent(&b, []byte(s), "", "  ") == nil {
		return b.String()
	}
	return s
}

// openTrace opens the Trace card on a turn (0: the newest).
func (s *Shell) openTrace(turn int) {
	s.trace.shown = turn
	s.openFragment("builtin:trace", nil, "user")
}

func (s *Shell) openDetail(r traceRef) {
	s.trace.detail = r
	s.openFragment("builtin:detail", nil, "user")
}

func (s *Shell) openDiff(r traceRef) {
	s.trace.diff = r
	s.openFragment("builtin:diff", nil, "user")
}

func (s *Shell) findEv(r traceRef) *traceEvent {
	t := s.turnByID(r.turn)
	if t == nil {
		return nil
	}
	for _, e := range t.events {
		if e.id == r.ev {
			return e
		}
	}
	return nil
}

// shownTurn is the turn the Trace card shows.
func (s *Shell) shownTurn() *traceTurn {
	if t := s.turnByID(s.trace.shown); t != nil {
		return t
	}
	if n := len(s.trace.turns); n > 0 {
		return s.trace.turns[n-1]
	}
	return nil
}
