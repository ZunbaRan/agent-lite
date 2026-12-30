package shell

import (
	"encoding/json"
	"math"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/theme"
)

// The agent activity orb: a Material 3 Expressive wavy progress ring around
// an icon of what a session does right now (thinking, a shell command, a
// Python script, the reply…). Every surface that shows a working session
// draws this one element.
//
// What a session does is tracked per session and announced on its own
// signal, never on revSig: a streaming turn rebuilds no window. The signals
// move only as a run starts or stops, or its kind of work or step count
// changes, so the second and later deltas of a stream cost nothing.

// ---------- kinds ----------

// activityKind is the kind of work a session does.
type activityKind uint8

const (
	actNone activityKind = iota
	actThinking
	actTerminal
	actPython
	actCode
	actRead
	actEdit
	actSearch
	actWeb
	actArtifact
	actLab
	actSubagent
	actCalendar
	actTodo
	actTimer
	actWait
	actWriting
	actTool // a tool with no icon of its own
)

// isTool reports whether k is a tool at work, not the model or the user.
func (k activityKind) isTool() bool {
	switch k {
	case actNone, actThinking, actWait, actWriting:
		return false
	}
	return true
}

// iconPython is Python's two snakes, each the other turned by 180°.
var iconPython = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 16 16">` +
	`<path fill="currentColor" d="M7.9 1C4.9 1 4.6 2.3 4.6 3.1V4.6H8.1V5.1H3.1C1.7 5.1 1 6.3 1 8C1 9.7 1.7 10.9 3.1 10.9H3.9V9.6C3.9 8.4 4.9 7.55 6.1 7.55H9.6C10.6 7.55 11.4 6.75 11.4 5.75V3.1C11.4 1.9 10.3 1 7.9 1ZM6.3 2.2A0.7 0.7 0 0 1 6.3 3.6A0.7 0.7 0 0 1 6.3 2.2Z"/>` +
	`<path fill="currentColor" d="M8.1 15C11.1 15 11.4 13.7 11.4 12.9V11.4H7.9V10.9H12.9C14.3 10.9 15 9.7 15 8C15 6.3 14.3 5.1 12.9 5.1H12.1V6.4C12.1 7.6 11.1 8.45 9.9 8.45H6.4C5.4 8.45 4.6 9.25 4.6 10.25V12.9C4.6 14.1 5.7 15 8.1 15ZM9.7 13.8A0.7 0.7 0 0 1 9.7 12.4A0.7 0.7 0 0 1 9.7 13.8Z"/></svg>`))

func activityIcon(k activityKind) *ui.SVG {
	switch k {
	case actTerminal:
		return lucide.Terminal()
	case actPython:
		return iconPython
	case actCode:
		return lucide.Code()
	case actRead:
		return lucide.FileText()
	case actEdit:
		return lucide.Pencil()
	case actSearch:
		return lucide.Search()
	case actWeb:
		return lucide.Globe()
	case actArtifact:
		return lucide.Layers()
	case actLab:
		return lucide.SlidersHorizontal()
	case actSubagent:
		return lucide.GitBranch()
	case actCalendar:
		return lucide.Calendar()
	case actTodo:
		return lucide.CircleCheck()
	case actTimer:
		return lucide.Timer()
	case actWait:
		return lucide.Bell()
	case actWriting:
		return lucide.Sparkles()
	case actTool:
		return lucide.Wrench()
	}
	return lucide.Brain()
}

// ---------- classification ----------

// classifyActivity maps a tool call to its kind of work. rawArgs is the
// call's JSON: a shell command that runs Python or a compiler is shown as
// that and not as a terminal.
func classifyActivity(toolName, rawArgs string) activityKind {
	t := normalizedToolName(toolName)
	starts := func(prefixes ...string) bool {
		return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(t, p) })
	}
	switch {
	case t == "":
		return actThinking
	case strings.Contains(t, "python"):
		return actPython
	case t == "quick_calc" || t == "code_interpreter":
		return actCode
	case isShellActivityTool(t):
		return classifyShellCommand(activityCommand(rawArgs))
	case starts("artifact", "app_builder", "studio", "slides", "sheets", "canvas", "design") ||
		t == "send_media" || t == "send_file" || t == "send_widget" || t == "show_card":
		return actArtifact
	case starts("readex", "uilab"):
		return actLab
	case starts("subagent", "invoke_subagent", "delegate", "ask_bot", "swarm", "a2a"):
		return actSubagent
	case starts("calendar", "schedule", "meeting"):
		return actCalendar
	case starts("todo", "task"):
		return actTodo
	case starts("timer", "reminder"):
		return actTimer
	case starts("fetch", "webfetch", "ego_browser") || strings.Contains(t, "web_") ||
		strings.HasSuffix(t, "_web") || strings.Contains(t, "browser"):
		return actWeb
	case starts("write", "edit", "multi_edit", "multiedit", "patch", "str_replace", "create_file") || t == "apply_patch":
		return actEdit
	case t == "read" || t == "view" || t == "cat" || t == "ls" || t == "glob" ||
		starts("read_", "view_", "list_"):
		return actRead
	case t == "grep" || t == "find" || t == "rag" || starts("grep_", "find_", "rag_", "memory") ||
		strings.Contains(t, "search") || strings.Contains(t, "lookup") || strings.Contains(t, "query"):
		return actSearch
	case strings.HasSuffix(t, "_list") || strings.HasSuffix(t, "_get") || strings.HasSuffix(t, "_history") ||
		strings.HasSuffix(t, "_read"):
		return actRead
	case starts("note", "snippet"):
		return actEdit
	}
	return actTool
}

func isShellActivityTool(t string) bool {
	switch t {
	case "bash", "sh", "zsh", "shell", "exec", "run_command", "run_cmd", "terminal", "pty":
		return true
	}
	return strings.HasPrefix(t, "bg_task") || strings.HasPrefix(t, "pty_") || strings.HasPrefix(t, "terminal_")
}

// activityCommand is the command line in a shell tool's arguments. Arguments
// that are not JSON are taken as the command itself.
func activityCommand(rawArgs string) string {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" {
		return ""
	}
	var args map[string]any
	if json.Unmarshal([]byte(rawArgs), &args) != nil {
		return rawArgs
	}
	for _, key := range []string{"command", "cmd", "script", "path"} {
		switch v := args[key].(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return v
			}
		case []any: // an argv
			var words []string
			for _, w := range v {
				if word, ok := w.(string); ok {
					words = append(words, word)
				}
			}
			if len(words) > 0 {
				return strings.Join(words, " ")
			}
		}
	}
	return ""
}

// classifyShellCommand looks at the program each part of a command line runs,
// so `cd app && go test` is code and `git diff train.py` is still a terminal.
func classifyShellCommand(cmd string) activityKind {
	cmd = strings.NewReplacer(`"`, " ", `'`, " ").Replace(cmd)
	parts := strings.FieldsFunc(cmd, func(r rune) bool { return strings.ContainsRune(";|&\n()`", r) })
	for _, part := range parts {
		words := strings.Fields(part)
		for len(words) > 0 && isShellWrapperWord(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		prog := strings.ToLower(path.Base(words[0]))
		switch {
		case strings.HasPrefix(prog, "python"), strings.HasSuffix(prog, ".py"), prog == "pytest",
			(prog == "uv" || prog == "poetry") && len(words) > 1 && words[1] == "run":
			return actPython
		}
		switch prog {
		case "go", "node", "bun", "bunx", "npm", "npx", "pnpm", "yarn", "deno", "cargo", "rustc", "tsc":
			return actCode
		}
	}
	return actTerminal
}

// isShellWrapperWord reports whether w only leads to the real program: a
// wrapper, a flag, a variable or a wrapper's duration.
func isShellWrapperWord(w string) bool {
	switch path.Base(w) {
	case "sudo", "env", "time", "nohup", "command", "exec", "timeout", "bash", "sh", "zsh":
		return true
	}
	if strings.HasPrefix(w, "-") || (w[0] >= '0' && w[0] <= '9') {
		return true
	}
	name, _, ok := strings.Cut(w, "=")
	return ok && name != "" && !strings.Contains(name, "/")
}

// classifyActivityLabel guesses the kind from a session's status line. It is
// for a run whose events the tracker never saw.
func classifyActivityLabel(label string) activityKind {
	l := strings.ToLower(strings.TrimSpace(label))
	if l == "" {
		return actThinking
	}
	if !strings.ContainsAny(l, " …") { // a bare tool name
		if k := classifyActivity(l, ""); k != actTool {
			return k
		}
	}
	for _, m := range []struct {
		kind  activityKind
		words []string
	}{
		{actThinking, []string{"思考", "重试", "thinking", "retrying"}},
		{actPython, []string{"python"}},
		{actSubagent, []string{"子代理", "subagent"}},
		{actTodo, []string{"待办", "todo"}},
		{actTimer, []string{"提醒", "计时", "timer", "reminder"}},
		{actCalendar, []string{"日程", "calendar"}},
		{actTerminal, []string{"命令", "后台", "shell", "command", "background"}},
		{actWeb, []string{"联网", "web"}},
		{actCode, []string{"计算", "calculat"}},
		{actRead, []string{"读取", "reading"}},
		{actEdit, []string{"修改", "写入", "保存笔记", "editing", "writing", "updating notes"}},
		{actSearch, []string{"检索", "查找", "查询", "记忆", "search", "querying", "memory"}},
		{actArtifact, []string{"卡片", "小应用", "card", "building app"}},
	} {
		if slices.ContainsFunc(m.words, func(w string) bool { return strings.Contains(l, w) }) {
			return m.kind
		}
	}
	return actTool
}

// ---------- the tracker ----------

type activityToolRun struct {
	id, name string
	kind     activityKind
}

// sessionActivity is what one session does. Main thread only.
type sessionActivity struct {
	sig *ui.Signal[uint64]

	running bool
	evented bool // its kind comes from agent events, not from the status line
	waiting bool // a confirm card waits for the user

	work           activityKind // the work itself, also while it waits
	kind, prevKind activityKind // on show, and what it morphs from
	tools          []activityToolRun
	rawTool        string
	stepCount      int

	morphStart time.Time
	turnStart  time.Time
	phaseStart time.Time

	// progressFloor is the ring's progress as this phase began: it never
	// falls below it within a turn.
	progressFloor float64

	// doneAt and doneFrom drive the brief post-TurnDone loop-closing sweep
	// (progress -> 1.0 closed ring) on live desktop windows.
	doneAt   time.Time
	doneFrom float64
}

func (a *sessionActivity) begin(now time.Time) {
	*a = sessionActivity{
		sig: a.sig, running: true, work: actThinking, kind: actThinking,
		turnStart: now, phaseStart: now, progressFloor: activityProgressMin,
	}
}

// advance ends the phase at now, keeping the progress it reached.
func (a *sessionActivity) advance(now time.Time) {
	a.progressFloor = a.progress(now)
	a.phaseStart = now
}

// show puts the current work on show, or the wait for the user.
func (a *sessionActivity) show(now time.Time) {
	want := a.work
	if a.waiting {
		want = actWait
	}
	if want == a.kind {
		return
	}
	a.advance(now)
	a.prevKind, a.kind, a.morphStart = a.kind, want, now
}

func (a *sessionActivity) startTool(id, name, args string, now time.Time) {
	a.advance(now)
	a.stepCount++
	a.work, a.rawTool = classifyActivity(name, args), name
	a.tools = append(a.tools, activityToolRun{id: id, name: name, kind: a.work})
	a.show(now)
}

// endTool goes back to a tool that still runs beside it, or to thinking.
func (a *sessionActivity) endTool(id, name string, now time.Time) {
	i := -1
	if id != "" {
		i = slices.IndexFunc(a.tools, func(t activityToolRun) bool { return t.id == id })
	}
	if i < 0 {
		i = slices.IndexFunc(a.tools, func(t activityToolRun) bool { return t.name == name && (id == "" || t.id == "") })
	}
	if i < 0 {
		return
	}
	a.tools = slices.Delete(a.tools, i, i+1)
	if n := len(a.tools); n > 0 {
		a.work, a.rawTool = a.tools[n-1].kind, a.tools[n-1].name
	} else {
		a.work, a.rawTool = actThinking, ""
	}
	a.show(now)
}

// stream moves on to the model's own output: its thoughts or its reply.
func (a *sessionActivity) stream(kind activityKind, now time.Time) {
	a.tools, a.rawTool, a.work = nil, "", kind
	a.show(now)
}

const (
	activityProgressMin = 0.14
	activityProgressMax = 0.915
	activityFinishSweep = 240 * time.Millisecond
	activityFinishHold  = 80 * time.Millisecond
	activityFinishDur   = activityFinishSweep + activityFinishHold
)

func (a *sessionActivity) finish(now time.Time) {
	if a.running {
		a.doneFrom = a.progress(now)
		a.doneAt = now
	}
	a.running, a.waiting, a.tools = false, false, nil
}

func (a *sessionActivity) finishing(now time.Time) bool {
	return !a.running && !a.doneAt.IsZero() && now.Sub(a.doneAt) < activityFinishDur
}

func (a *sessionActivity) displayProgress(now time.Time) float64 {
	if a.running {
		return a.progress(now)
	}
	if !a.doneAt.IsZero() {
		el := now.Sub(a.doneAt)
		if el <= 0 {
			return max(a.doneFrom, activityProgressMin)
		}
		if el >= activityFinishSweep {
			return 1.0
		}
		u := float64(el) / float64(activityFinishSweep)
		inv := 1 - u
		eased := 1 - inv*inv*inv
		from := max(a.doneFrom, activityProgressMin)
		return min(1.0, from+(1.0-from)*eased)
	}
	return 0
}

// progress is the ring's pseudo-progress at now. Nobody knows how long a turn
// takes, so it nears each phase's milestone without reaching the end, holding
// steady at the final stage until TurnDone closes the loop.
func (a *sessionActivity) progress(now time.Time) float64 {
	floor := max(a.progressFloor, activityProgressMin)
	since := func(t time.Time) float64 {
		if t.IsZero() {
			return 0
		}
		return max(now.Sub(t).Seconds(), 0)
	}
	phase := since(a.phaseStart)
	var target float64
	switch {
	case a.kind == actWriting:
		from := max(floor, 0.82)
		target = from + max(0.912-from, 0)*(1-math.Exp(-phase/1.8))
	case a.stepCount == 0:
		target = activityProgressMin + 0.18*(1-math.Exp(-since(a.turnStart)/2.2))
		return min(max(floor, target), activityProgressMax)
	default:
		milestone := activityMilestone(a.stepCount)
		creep := 0.35 * (activityMilestone(a.stepCount+1) - milestone)
		target = milestone + creep*(1-math.Exp(-phase/6))
	}
	if target <= floor {
		return min(floor, activityProgressMax)
	}
	// Ease up from where the last phase stopped instead of jumping.
	return min(floor+(target-floor)*(1-math.Exp(-phase/0.4)), activityProgressMax)
}

func activityMilestone(steps int) float64 {
	return min(1-0.62*math.Pow(0.74, float64(steps)), 0.84)
}

// activityBGKey tracks background tasks that run with no session at work.
const activityBGKey = "#background"

type activityTracker struct {
	any      *ui.Signal[uint64]
	sessions map[string]*sessionActivity
}

var (
	activityMu       sync.Mutex
	activityTrackers = map[*Shell]*activityTracker{}
)

func activityExt(s *Shell) *activityTracker {
	activityMu.Lock()
	defer activityMu.Unlock()
	tr := activityTrackers[s]
	if tr == nil {
		tr = &activityTracker{any: ui.NewSignal(uint64(0)), sessions: map[string]*sessionActivity{}}
		activityTrackers[s] = tr
	}
	return tr
}

func (s *Shell) activityFor(sessID string) *sessionActivity {
	tr := activityExt(s)
	sessID = normalizeSessID(sessID)
	a := tr.sessions[sessID]
	if a == nil {
		a = &sessionActivity{sig: ui.NewSignal(uint64(0))}
		tr.sessions[sessID] = a
	}
	return a
}

// activitySig moves as sessID starts or stops, or changes its kind of work or
// its step count.
func (s *Shell) activitySig(sessID string) *ui.Signal[uint64] { return s.activityFor(sessID).sig }

// anyActivitySig moves with every session's activitySig, and as the user
// switches sessions.
func (s *Shell) anyActivitySig() *ui.Signal[uint64] { return activityExt(s).any }

func (s *Shell) bumpAnyActivity() {
	sig := s.anyActivitySig()
	sig.Set(sig.Peek() + 1)
}

// activityChange applies fn to sessID's activity and announces it if what
// shows has changed. It writes signals: never call it while building a view.
func (s *Shell) activityChange(sessID string, fn func(a *sessionActivity, now time.Time)) {
	a := s.activityFor(sessID)
	running, kind, steps := a.running, a.kind, a.stepCount
	fn(a, time.Now())
	if a.running == running && a.kind == kind && a.stepCount == steps {
		return
	}
	a.sig.Set(a.sig.Peek() + 1)
	s.bumpAnyActivity()
}

// activityBegin starts a new turn of sessID, whatever the last one left.
func (s *Shell) activityBegin(sessID string) {
	s.activityChange(sessID, (*sessionActivity).begin)
}

// activitySyncRun follows sessID's running flag after it was set or cleared.
func (s *Shell) activitySyncRun(sessID string) {
	running := s.isSessionRunningLocked(sessID)
	startedFinish := false
	s.activityChange(sessID, func(a *sessionActivity, now time.Time) {
		switch {
		case running && !a.running:
			a.begin(now)
		case !running:
			if a.running && s.panel != nil && !s.reduceMotion() {
				a.finish(now)
				startedFinish = true
			} else {
				a.running, a.waiting, a.tools = false, false, nil
				a.doneAt = time.Time{}
			}
		}
	})
	if startedFinish {
		time.AfterFunc(activityFinishDur+20*time.Millisecond, func() {
			if s.quitting {
				return
			}
			s.onMainNoInv(func() {
				a := s.activityFor(sessID)
				if !a.running {
					a.sig.Set(a.sig.Peek() + 1)
					s.bumpAnyActivity()
				}
			})
		})
	}
}

// activityForget drops a deleted session.
func (s *Shell) activityForget(sessID string) {
	delete(activityExt(s).sessions, normalizeSessID(sessID))
	s.bumpAnyActivity()
}

// activityOnEvent follows an agent event of sessID. Call it once the event has
// set the session's running flag.
func (s *Shell) activityOnEvent(sessID string, e agent.Event) {
	switch e.Kind {
	case agent.ThinkDelta, agent.TextDelta, agent.ToolStart, agent.ToolEnd:
	default:
		s.activitySyncRun(sessID)
		return
	}
	if normalizedToolName(e.Tool) == "show_chips" {
		return // silent, as in the chat: it trails the reply
	}
	s.activityChange(sessID, func(a *sessionActivity, now time.Time) {
		if !a.running {
			if e.Kind == agent.ToolEnd {
				return // a tool that outlived its turn
			}
			a.begin(now)
		}
		a.evented = true
		switch e.Kind {
		case agent.ThinkDelta:
			a.stream(actThinking, now)
		case agent.TextDelta:
			a.stream(actWriting, now)
		case agent.ToolStart:
			a.startTool(e.ToolID, e.Tool, e.Args, now)
		case agent.ToolEnd:
			a.endTool(e.ToolID, e.Tool, now)
		}
	})
}

// activitySyncConfirm follows the confirm cards after one was shown, answered
// or has expired.
func (s *Shell) activitySyncConfirm() {
	var ids []string
	for id, a := range activityExt(s).sessions {
		if a.running {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		waiting := s.sessionAwaitsConfirm(id)
		s.activityChange(id, func(a *sessionActivity, now time.Time) {
			a.waiting = waiting
			a.show(now)
		})
	}
}

func (s *Shell) sessionAwaitsConfirm(sessID string) bool {
	if sessID == s.activeSessID() {
		return s.pendingConfirm()
	}
	return slices.ContainsFunc(s.sessionMsgsLocked(sessID), func(m *message) bool {
		return m != nil && m.confirm != nil && m.confirm.state == confirmPending
	})
}

// syncedActivity is sessID's activity brought in line with the chat itself: a
// few paths set running or tool without an event. It is safe while building a
// view because it writes no signal.
func (s *Shell) syncedActivity(sessID string) *sessionActivity {
	a, now := s.activityFor(sessID), time.Now()
	running, label := false, ""
	switch {
	case sessID == activityBGKey:
		running, label = s.runningBGCount() > 0, "bg_task"
	case sessID == s.activeSessID():
		running, label = s.chat.running, s.chat.tool
	default:
		if st := s.sess.cache[sessID]; st != nil {
			running, label = st.running, st.tool
		}
	}
	if !running {
		if a.running && s.panel != nil && !s.reduceMotion() {
			a.finish(now)
		} else {
			a.running, a.waiting, a.tools = false, false, nil
		}
		return a
	}
	if !a.running {
		a.begin(now)
	}
	if !a.evented {
		if work := classifyActivityLabel(label); work != a.work {
			if work.isTool() {
				a.advance(now)
				a.stepCount++
			}
			a.work = work
		}
	}
	a.waiting = s.sessionAwaitsConfirm(sessID)
	a.show(now)
	return a
}

// anySessionActivelyRunning is the open session if it is working, and
// otherwise the first background session that is.
func (s *Shell) anySessionActivelyRunning() (sessID string, ok bool) {
	active := s.activeSessID()
	if s.isSessionActivelyRunning(active) {
		return active, true
	}
	runs := func(id string) bool {
		st := s.sess.cache[id]
		return id != active && st != nil && st.running && !s.gemSessionGone(id)
	}
	for i := range s.sess.records {
		if id := s.sess.records[i].ID; runs(id) {
			return id, true
		}
	}
	// A run without a record (a scheduled one): the first by ID, so that the
	// choice does not wander with the map's order.
	first := ""
	for id := range s.sess.cache {
		if runs(id) && (first == "" || id < first) {
			first = id
		}
	}
	return first, first != ""
}

// anySessionOrbFinishing reports a session playing its brief post-TurnDone
// loop-closing ring sweep on a live desktop window.
func (s *Shell) anySessionOrbFinishing(now time.Time) (sessID string, ok bool) {
	if s.panel == nil || s.reduceMotion() {
		return "", false
	}
	active := s.activeSessID()
	if s.activityFor(active).finishing(now) {
		return active, true
	}
	for i := range s.sess.records {
		id := s.sess.records[i].ID
		if id != active && !s.gemSessionGone(id) && s.activityFor(id).finishing(now) {
			return id, true
		}
	}
	first := ""
	for id := range s.sess.cache {
		if id != active && !s.gemSessionGone(id) && s.activityFor(id).finishing(now) && (first == "" || id < first) {
			first = id
		}
	}
	return first, first != ""
}

// activityTarget is the session an orb shows: sessID, or with "" whatever is
// working (or finishing its loop-close sweep).
func (s *Shell) activityTarget(sessID string) string {
	if sessID != "" {
		return sessID
	}
	if id, ok := s.anySessionActivelyRunning(); ok {
		return id
	}
	if id, ok := s.anySessionOrbFinishing(time.Now()); ok {
		return id
	}
	if s.runningBGCount() > 0 {
		return activityBGKey
	}
	return s.activeSessID()
}

// sessionActivityTooltip says what sessID is doing.
func (s *Shell) sessionActivityTooltip(sessID string) string {
	a := s.syncedActivity(s.activityTarget(sessID))
	if !a.running {
		return s.tr("空闲", "Idle")
	}
	switch a.kind {
	case actTerminal:
		return s.tr("运行中 · 终端命令", "Running · Terminal")
	case actPython:
		return s.tr("运行中 · 正在执行 Python 脚本", "Running · Python script")
	case actCode:
		return s.tr("运行中 · 正在运行代码", "Running · Code")
	case actRead:
		return s.tr("运行中 · 读取文件", "Running · Reading files")
	case actEdit:
		return s.tr("运行中 · 编辑文件", "Running · Editing files")
	case actSearch:
		return s.tr("运行中 · 检索信息", "Running · Searching")
	case actWeb:
		return s.tr("运行中 · 浏览网页", "Running · Browsing the web")
	case actArtifact:
		return s.tr("运行中 · 制作内容", "Running · Building an artifact")
	case actLab:
		return s.tr("运行中 · 交互实验", "Running · Interactive lab")
	case actSubagent:
		return s.tr("运行中 · 协同子代理", "Running · Subagent")
	case actCalendar:
		return s.tr("运行中 · 处理日程", "Running · Calendar")
	case actTodo:
		return s.tr("运行中 · 处理待办", "Running · Todos")
	case actTimer:
		return s.tr("运行中 · 设置计时与提醒", "Running · Timers & reminders")
	case actWait:
		return s.tr("等待你确认", "Waiting for your approval")
	case actWriting:
		return s.tr("运行中 · 撰写回复", "Running · Writing the reply")
	case actTool:
		return s.tr("运行中 · 使用工具", "Running · Using a tool")
	}
	return s.tr("运行中 · 深度思考", "Running · Thinking")
}

// ---------- the ring ----------

const (
	activityHeroSize = 36 // from here on an orb has its own dark disc and tile
	activityMorphIn  = 240 * time.Millisecond
	activityMorphOut = 200 * time.Millisecond
	activityFrame    = 33 * time.Millisecond
)

// activityRing is a ring's geometry at one size.
type activityRing struct {
	radius, stroke, amp float32
	waves               int
	gap                 float64 // radians between the wave and the track
	iconPx              float32
}

func activityRingFor(size float32) activityRing {
	var g activityRing
	inset := float32(0.3)
	switch {
	case size >= activityHeroSize:
		inset = 1.2
		g = activityRing{stroke: 3.2, amp: 1.95, waves: 12, gap: 0.22, iconPx: size * 0.33}
	case size >= 24:
		g = activityRing{stroke: 2.0, amp: 0.95, waves: 10, gap: 0.25, iconPx: max(9.5, size*0.48)}
	default:
		g = activityRing{stroke: 1.65, amp: 0.68, waves: 8, gap: 0.28, iconPx: max(9.5, size*0.48)}
	}
	g.radius = size/2 - g.amp - g.stroke/2 - inset
	return g
}

// activityPoint is a point of an arc, from the ring's centre.
type activityPoint struct{ X, Y float32 }

// activityArcs is the ring at time t (in seconds): an M3E download-style wavy
// progress arc whose start stays anchored at top-right of 12 o'clock and sweeps
// clockwise toward closing the loop at 12 o'clock, plus the smooth remaining
// circular track. Only the wave crests travel along the arc; endpoints stay
// pinned cleanly on the base circle radius, and the track disappears once closed.
func activityArcs(g activityRing, prog, t float64) (wave, track []activityPoint) {
	prog = min(max(prog, 0), 1)
	closeT := 0.0
	if prog > 0.94 {
		closeT = activitySmoothstep((prog - 0.94) / 0.06)
	}
	gap := g.gap * (1 - closeT)
	start := -math.Pi/2 + gap*0.5
	sweep := min(2*math.Pi, max(0.38, 2*math.Pi*prog-gap))
	if prog >= 0.999 {
		sweep = 2 * math.Pi
		gap = 0
		start = -math.Pi / 2
	}
	phase := 2 * math.Pi * 1.25 * t
	at := func(rad, theta float64) activityPoint {
		return activityPoint{X: float32(rad * math.Cos(theta)), Y: float32(rad * math.Sin(theta))}
	}
	ramp := min(0.26, sweep*0.30)
	n := 64 + int(32*min(sweep/(2*math.Pi), 1))
	for i := 0; i <= n; i++ {
		u := float64(i) / float64(n)
		arcPos := sweep * u
		theta := start + arcPos
		taper := 1.0
		if ramp > 1e-6 {
			taper = activitySmoothstep(arcPos/ramp) * activitySmoothstep((sweep-arcPos)/ramp)
		}
		env := closeT + (1-closeT)*taper
		wave = append(wave, at(float64(g.radius)+float64(g.amp)*env*math.Sin(float64(g.waves)*arcPos-phase), theta))
	}
	from, to := start+sweep+gap, start+2*math.Pi-gap
	if to-from > 0.08 {
		m := 8 + int(56*(to-from)/(2*math.Pi))
		for i := 0; i <= m; i++ {
			track = append(track, at(float64(g.radius), from+(to-from)*float64(i)/float64(m)))
		}
	}
	return wave, track
}

func activitySmoothstep(x float64) float64 {
	x = min(max(x, 0), 1)
	return x * x * (3 - 2*x)
}

func strokeActivityArc(p *ui.Painter, cx, cy float32, pts []activityPoint, width float32, col style.Color) {
	if len(pts) < 2 {
		return
	}
	var arc ui.Path
	arc.Cap(ui.RoundCap)
	arc.Join(ui.RoundJoin)
	arc.MoveTo(cx+pts[0].X, cy+pts[0].Y)
	for _, pt := range pts[1:] {
		arc.LineTo(cx+pt.X, cy+pt.Y)
	}
	p.StrokePath(&arc, width, col)
}

func paintActivityRing(p *ui.Painter, r ui.Rect, size float32, seed theme.SeedPalette, prog float64) {
	g := activityRingFor(size)
	box := ui.Rect{X: r.X + (r.W-size)/2, Y: r.Y + (r.H-size)/2, W: size, H: size}
	hero := size >= activityHeroSize
	ringCol := seed.Primary
	if theme.IsDark() {
		ringCol = seed.Primary.Mix(theme.PureWhite, 0.24)
	} else if hero {
		// The hero's disc is dark in the light skins too: their deep primary
		// would sink into it.
		ringCol = seed.Primary.Mix(theme.PureWhite, 0.45)
	}
	if hero {
		disc := theme.PureInk
		if theme.IsDark() {
			disc = theme.SurfaceContainer
		}
		p.Fill(box, disc, size/2)
		p.Border(box, theme.Outline, 1, size/2)
	} else {
		p.Fill(box, seed.Container.Alpha(0.35), size/2)
	}
	t := float64(p.Now().UnixMilli()%3_600_000) / 1000.0
	wave, track := activityArcs(g, prog, t)
	cx, cy := box.X+size/2, box.Y+size/2
	strokeActivityArc(p, cx, cy, track, g.stroke, ringCol.Alpha(0.26))
	strokeActivityArc(p, cx, cy, wave, g.stroke, ringCol)
}

// renderAgentActivityOrb draws the live ring and icon of sessID, or with ""
// of whatever session is working. Callers may add a Label or a Tooltip.
func (s *Shell) renderAgentActivityOrb(key any, sessID string, size float32) ui.Element {
	seed := theme.SeedSlate // the console's one accent
	if size >= activityHeroSize {
		seed = theme.SeedIris
	}
	cur := s.activityTarget(sessID)
	sig := s.anyActivitySig()
	if sessID != "" {
		sig = s.activitySig(sessID)
	}
	el := s.activityRingElement(key, size, seed, func() float64 {
		return s.activityFor(cur).displayProgress(time.Now())
	})
	el.Children(func() {
		ui.Dynamic(func() {
			_ = sig.Get()
			cur = s.activityTarget(sessID)
			if s.panel != nil && s.reduceMotion() && el.Valid() {
				el.Repaint()
			}
			s.activityMorphIcon(s.syncedActivity(cur), size, activityIconColor(size, seed))
		})
	})
	return el
}

// renderTimerOrb is the orb of a countdown: its ring is real progress.
func (s *Shell) renderTimerOrb(key any, size float32, fraction func() float64) ui.Element {
	el := s.activityRingElement(key, size, theme.SeedTerracotta, func() float64 {
		return min(max(fraction(), 0), 1)
	})
	el.Children(func() {
		activityIconBox("timer", activityIcon(actTimer), size, activityIconColor(size, theme.SeedTerracotta))
	})
	return el
}

func (s *Shell) activityRingElement(key any, size float32, seed string, progress func() float64) ui.Element {
	el := ui.Box().Key(key).Style(
		style.Width(size), style.Height(size), style.NoShrink(true), style.Position(style.Relative),
	)
	if size >= activityHeroSize {
		el.Style(style.Radius(size/2), style.Shadow(theme.Elev2))
	}
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		paintActivityRing(p, r, size, theme.Seed(seed), progress())
		// Headless or reduced motion: no frames. The hero Always-On-Top ball stays
		// alive while the user works in another app; smaller in-window orbs rest
		// until an Agent Lite window has focus.
		if s.panel != nil && !p.ReduceMotion() && (size >= activityHeroSize || theme.MotionActive()) {
			p.RepaintAfter(activityFrame)
		}
	})
	theme.RepaintOnMotionChange(el)
	return el
}

func activityIconColor(size float32, seed string) style.Color {
	if size >= activityHeroSize {
		return theme.PureWhite
	}
	return theme.Seed(seed).OnContainer
}

func activityIconBox(key string, icon *ui.SVG, size float32, col style.Color) ui.Element {
	px := activityRingFor(size).iconPx
	return ui.Box().Key(key).Style(
		style.Position(style.Absolute), style.Left((size-px)/2), style.Top((size-px)/2),
		style.Width(px), style.Height(px), style.Origin(0.5, 0.5),
	).PassThrough(true).Children(func() {
		ui.Icon(icon).Style(style.FontSize(px), style.TextColor(col))
	})
}

// activityMorphIcon draws a's icon. Just after its kind changed, the old icon
// turns away as the new one turns in. A view that builds again halfway goes on
// from where the morph is.
func (s *Shell) activityMorphIcon(a *sessionActivity, size float32, col style.Color) {
	in := activityIconBox("in", activityIcon(a.kind), size, col)
	if s.panel == nil || s.reduceMotion() || a.prevKind == actNone || a.prevKind == a.kind {
		return
	}
	ran := time.Since(a.morphStart)
	if frames := activityMorphFrames(activityMorphIn, ran); frames != nil {
		k := ui.Keyframes(frames)
		in.Style(
			ui.LivePose(func() style.Transform {
				v := k.Get()
				return style.Transform{Scale: 0.52 + 0.48*v, Rotate: -14 * (1 - v)}
			}),
			ui.LiveOpacity(func() float32 { return k.Get() }),
		)
	}
	if frames := activityMorphFrames(activityMorphOut, ran); frames != nil {
		k := ui.Keyframes(frames)
		activityIconBox("out", activityIcon(a.prevKind), size, col).Style(
			ui.LivePose(func() style.Transform {
				v := k.Get()
				return style.Transform{Scale: 1 - 0.48*v, Rotate: 14 * v}
			}),
			ui.LiveOpacity(func() float32 { return 1 - k.Get() }),
		)
	}
}

// activityMorphFrames runs 0 → 1 over dur, joined ran into it. It is nil once
// the morph is over.
func activityMorphFrames(dur, ran time.Duration) []ui.Keyframe {
	ran = max(ran, 0)
	if ran >= dur {
		return nil
	}
	return []ui.Keyframe{
		{Value: curveOut(float32(ran) / float32(dur))},
		{At: dur - ran, Value: 1, Ease: curveOut},
	}
}
