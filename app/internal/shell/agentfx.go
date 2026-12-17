package shell

import (
	"context"
	"fmt"
	"strings"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/mcpserver"
)

// The agent works on the cards (PROTOTYPE_V4 §2): the card it works on gets
// a moving ring and a badge, its own pointer travels to the row it
// changes, new rows glow lime and rows it flags glow tomato. If your
// pointer is on that card, it waits ("yield") until you leave: nothing is
// written under your hand. Every tool reports which card it touches, so
// the model never sends coordinates.

// cardWork is what the agent is doing on one app's card (or a specific card instance).
type cardWork struct {
	verb   string    // "adding", "reading", "dragging", "resizing", …
	target string    // "" (row/body), "header" (drag handle), "resize" (bottom-right corner)
	row    string    // the row the pointer goes to; "" for the list's top
	wait   bool      // yielding to the user
	click  uint64    // bumps on each write, for the ripple
	until  time.Time // the pointer lingers until then, after the tool
	live   bool      // a tool is running now
}

type rowEffect struct {
	kind   string // "ag": the agent wrote it; "flag": it flagged it
	until  time.Time
	typing time.Time // the caret shows until then
}

// toolInfo maps a tool to the card it touches, what it does there, and
// whether it writes.
func toolInfo(name string) (app, verb string, write bool) {
	name = normalizedToolName(name)
	app = toolApp(name)
	switch name {
	case "artifact_manage":
		return app, "editing", true
	case "artifact_comment":
		return app, "commenting", true
	case "send_media", "send_file":
		return app, "delivering", true
	}
	_, op, _ := strings.Cut(name, "_")
	switch op {
	case "list", "search":
		return app, "reading", false
	case "add":
		if app == "note" {
			return app, "writing", true
		}
		return app, "adding", true
	case "complete":
		return app, "ticking", true
	case "update":
		return app, "editing", true
	case "delete":
		return app, "deleting", true
	case "set":
		return app, "setting", true
	case "cancel":
		if app == "timer" {
			return app, "stopping", true
		}
		return app, "cancelling", true
	case "start":
		return app, "starting", true
	}
	return app, "working", false
}

// toolApp is the app whose card a tool works on, or "".
func toolApp(name string) string {
	name = normalizedToolName(name)
	switch name {
	case "note_bot":
		return ""
	case "artifact_manage", "artifact_comment", "send_media", "send_file":
		return "artifact"
	}
	app, _, ok := strings.Cut(name, "_")
	if !ok {
		return ""
	}
	switch app {
	case "todo", "note", "reminder", "timer", "snippet":
		return app
	}
	return ""
}

// workCard is the card the agent works on for app: the open, showing one,
// the app's own list first.
func (s *Shell) workCard(app string) *fragment {
	var best *fragment
	for _, f := range s.frags.open {
		if f.appName() != app || !s.showing(f) {
			continue
		}
		if best == nil || strings.HasSuffix(f.id, ":list") {
			best = f
		}
	}
	return best
}

// stowedCard is app's card on the shelf, if any.
func (s *Shell) stowedCard(app string) *fragment {
	for _, f := range s.frags.open {
		if f.appName() == app && (f.stowed || f.autoStow) {
			return f
		}
	}
	return nil
}

// userOnCard reports whether the user is on app's card: the pointer is on
// it, or they typed in it in the last two seconds.
func (s *Shell) userOnCard(app string) bool {
	f := s.workCard(app)
	if f == nil {
		return false
	}
	return f.hovered || time.Since(f.typedAt) < 2*time.Second
}

// mainWait runs fn on the main thread and waits for it. Without windows
// (tests) it runs fn here.
func (s *Shell) mainWait(fn func()) {
	if s.panel == nil {
		s.testMu.Lock()
		defer s.testMu.Unlock()
		fn()
		return
	}
	done := make(chan struct{})
	s.panel.Update(func() {
		defer close(done)
		fn()
		s.invalidate()
	})
	<-done
}

// beforeTool runs before each tool (mcpserver.UI.BeforeTool).
func (s *Shell) beforeTool(ctx context.Context, name string, _ []byte) func(string, bool) {
	app, verb, write := toolInfo(name)
	// Immutable deliveries have no mutable desktop rows. Snapshot only
	// counts, on the same FIFO as HandleDelivery, without a window rebuild.
	if app == "artifact" {
		inv, _ := mcpserver.InvocationFromContext(ctx)
		var diff *traceDiff
		s.onMainNoInv(func() {
			if inv.SessionID == s.activeSessID() {
				before, scope := s.snapshot(app)
				diff = &traceDiff{scope: scope, before: before}
			}
		})
		return func(_ string, failed bool) {
			if failed {
				return
			}
			s.onMainNoInv(func() {
				if diff == nil || inv.SessionID != s.activeSessID() {
					return
				}
				diff.after, _ = s.snapshot(app)
				if diff.before[0].text != diff.after[0].text {
					if s.trace.pending == nil {
						s.trace.pending = map[string]*traceDiff{}
					}
					s.trace.pending[name] = diff
				}
			})
		}
	}
	var before []diffRow
	var scope string
	visible := false
	s.mainWait(func() {
		if app == "" {
			return
		}
		before, scope = s.snapshot(app)
		if s.workCard(app) != nil {
			visible = true
			w := s.work[app]
			if w == nil {
				w = &cardWork{}
				s.work[app] = w
			}
			w.verb, w.live, w.wait = verb, true, false
		}
	})
	if visible && write && s.panel != nil {
		s.yield(ctx, app)
		time.Sleep(450 * time.Millisecond) // the pointer travels to the card first
	}
	return func(_ string, isErr bool) {
		s.mainWait(func() {
			if app == "" {
				return
			}
			after, _ := s.snapshot(app)
			d := &traceDiff{scope: scope, before: before, after: after}
			added, changed := d.changes()
			if len(added)+len(changed) > 0 || len(after) != len(before) {
				if s.trace.pending == nil {
					s.trace.pending = map[string]*traceDiff{}
				}
				s.trace.pending[name] = d
				s.count("after_tool · publish")
			}
			s.afterWork(app, name, added, changed, isErr)
		})
	}
}

// yield waits while the user is on the card, up to 45 seconds, and puts
// the wait in the trace.
func (s *Shell) yield(ctx context.Context, app string) {
	start := time.Now()
	var hook *traceEvent
	for {
		on := false
		s.mainWait(func() {
			on = s.userOnCard(app)
			if on && hook == nil {
				hook = s.traceHook("before_tool · yield", stWait, fmt.Sprintf("{\n  \"card\": %q\n}", app+":list"))
				if w := s.work[app]; w != nil {
					w.wait = true
				}
			}
		})
		if !on || ctx.Err() != nil || time.Since(start) > 45*time.Second {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if hook != nil {
		s.mainWait(func() {
			hook.finish(stOK, "the user left the card after "+fmtDur(time.Since(start)))
			if w := s.work[app]; w != nil {
				w.wait = false
			}
		})
	}
}

// afterWork shows what a tool did on its card: the rows it wrote glow, the
// overdue rows it read are flagged, and a stowed card counts the change.
func (s *Shell) afterWork(app, tool string, added, changed []string, isErr bool) {
	now := time.Now()
	if s.rowFx == nil {
		s.rowFx = map[string]*rowEffect{}
	}
	w := s.work[app]
	if w != nil {
		w.live = false
		w.until = now.Add(1200 * time.Millisecond)
		w.row = ""
	}
	if isErr {
		return
	}
	for i, id := range append(append([]string{}, added...), changed...) {
		fx := &rowEffect{kind: "ag", until: now.Add(2600 * time.Millisecond)}
		if i == 0 && len(added) > 0 {
			fx.typing = now.Add(1200 * time.Millisecond)
		}
		s.rowFx[id] = fx
		if i == 0 && w != nil {
			w.row = id
		}
	}
	if len(added)+len(changed) > 0 && w != nil {
		w.click++
	}
	if tool == "todo_list" {
		for i, t := range s.data.Todos.List(apps.FilterOverdue) {
			s.rowFx[t.ID] = &rowEffect{kind: "flag", until: now.Add(3500 * time.Millisecond)}
			if i == 0 && w != nil {
				w.row = t.ID
			}
		}
	}
	if f := s.stowedCard(app); f != nil && len(added)+len(changed) > 0 && s.workCard(app) == nil {
		f.fresh = true
		f.newN += len(added) + len(changed)
	}
}

// workDone lets the pointers fade when a turn ends.
func (s *Shell) workDone() {
	soon := time.Now().Add(600 * time.Millisecond)
	for _, w := range s.work {
		w.live, w.wait = false, false
		if w.until.After(soon) {
			w.until = soon
		}
	}
}

// working is what the agent does on f now, if anything.
// Checks instance-scoped UI actions (dragging/resizing/focusing any card) first,
// then app-scoped data tool work.
func (s *Shell) working(f *fragment) *cardWork {
	if w := s.work[f.inst]; w != nil {
		if w.live || w.wait || !time.Now().After(w.until) {
			return w
		}
	}
	w := s.work[f.appName()]
	if w == nil || s.workCard(f.appName()) != f {
		return nil
	}
	if !w.live && !w.wait && time.Now().After(w.until) {
		return nil
	}
	return w
}

// fx is a row's effect now, if any.
func (s *Shell) fx(id string) *rowEffect {
	e := s.rowFx[id]
	if e == nil || time.Now().After(e.until) {
		return nil
	}
	return e
}

// snapshot lists one app's items, as rows of text, for Before → After.
func (s *Shell) snapshot(app string) ([]diffRow, string) {
	if app == "artifact" {
		n := 0
		for _, m := range s.chat.msgs {
			if m != nil && m.role == roleAgent {
				n += len(m.parts)
			}
		}
		return []diffRow{{"deliveries", fmt.Sprintf("%d attachments", n)}}, "Artifacts"
	}
	var rows []diffRow
	now := s.data.Now()
	switch app {
	case "todo":
		for _, t := range s.data.Todos.List(apps.FilterAll) {
			txt := t.Title
			if t.Done {
				txt += " ✓"
			} else if l := t.DueLabel(now); l != "" {
				txt += " · " + l
			}
			rows = append(rows, diffRow{t.ID, txt})
		}
		return rows, "Todos"
	case "note":
		for _, n := range s.data.Notes.Recent("", 0) {
			rows = append(rows, diffRow{n.ID, n.Title()})
		}
		return rows, "Notes"
	case "reminder":
		for _, r := range s.data.Reminders.Upcoming() {
			rows = append(rows, diffRow{r.ID, r.Text + " · " + apps.DayLabel(r.At, true, now)})
		}
		return rows, "Reminders"
	case "timer":
		for _, t := range s.data.Timers.Running() {
			rows = append(rows, diffRow{t.ID, t.Title() + " · " + apps.FormatClock(t.Length)})
		}
		return rows, "Timers"
	case "snippet":
		for _, sn := range s.data.Snippets.List("") {
			rows = append(rows, diffRow{sn.ID, sn.Title})
		}
		return rows, "Snippets"
	}
	return nil, ""
}

// changes lists the rows the tool added and the rows it changed.
func (d *traceDiff) changes() (added, changed []string) {
	b := map[string]string{}
	for _, r := range d.before {
		b[r.id] = r.text
	}
	for _, r := range d.after {
		old, ok := b[r.id]
		switch {
		case !ok:
			added = append(added, r.id)
		case old != r.text:
			changed = append(changed, r.id)
		}
	}
	return
}
