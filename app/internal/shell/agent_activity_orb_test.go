package shell

import (
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/mcpserver"
)

func TestClassifyActivity(t *testing.T) {
	for _, c := range []struct {
		tool, args string
		want       activityKind
	}{
		{"bash", `{"command":"python3 train.py"}`, actPython},
		{"bash", `{"command":"cd app && uv run main.py"}`, actPython},
		{"bash", `{"command":"PYTHONPATH=. pytest -q"}`, actPython},
		{"bash", `{"command":"bash -lc 'python -m http.server'"}`, actPython},
		{"exec", `{"cmd":["./tools/build.py","--fast"]}`, actPython},
		{"mcp__lab__python_exec", `{}`, actPython},
		{"bash", `{"command":"git status"}`, actTerminal},
		{"bash", `{"command":"git diff train.py"}`, actTerminal},
		{"bash", ``, actTerminal},
		{"bg_task_dispatch", `{}`, actTerminal},
		{"bash", `{"command":"go test ./..."}`, actCode},
		{"run_command", `{"command":"cd web && npm run build"}`, actCode},
		{"quick_calc", `{}`, actCode},
		{"read_file", `{"path":"train.py"}`, actRead},
		{"list_dir", ``, actRead},
		{"edit_file", `{"path":"a.go"}`, actEdit},
		{"apply_patch", ``, actEdit},
		{"grep", ``, actSearch},
		{"memory_search", ``, actSearch},
		{"web_search", ``, actWeb},
		{"search_web", ``, actWeb},
		{"ego_browser", ``, actWeb},
		{"mcp__agentlite__artifact_manage", ``, actArtifact},
		{"readex_open", ``, actLab},
		{"invoke_subagent", ``, actSubagent},
		{"calendar_add", ``, actCalendar},
		{"todo_search", ``, actTodo},
		{"timer_start", ``, actTimer},
		{"", ``, actThinking},
		{"something_else", ``, actTool},
	} {
		if got := classifyActivity(c.tool, c.args); got != c.want {
			t.Errorf("classifyActivity(%q, %q) = %d, want %d", c.tool, c.args, got, c.want)
		}
	}
	for label, want := range map[string]activityKind{
		"":              actThinking,
		"bash":          actTerminal,
		"执行本机命令…":       actTerminal,
		"Reading file…": actRead,
		"联网检索…":         actWeb,
		"委派专家子代理…":      actSubagent,
	} {
		if got := classifyActivityLabel(label); got != want {
			t.Errorf("classifyActivityLabel(%q) = %d, want %d", label, got, want)
		}
	}
	for k := actThinking; k <= actTool; k++ {
		if activityIcon(k) == nil {
			t.Errorf("kind %d has no icon", k)
		}
	}
}

func TestActivityFollowsAgentEvents(t *testing.T) {
	e := newEnv(t)
	s := e.s
	id := s.activeSessID()
	step := func(ev agent.Event, want activityKind, steps int) {
		t.Helper()
		s.applyEvent(ev)
		if a := s.activityFor(id); !a.running || a.kind != want || a.stepCount != steps {
			t.Fatalf("after %s %q: running=%v kind=%d steps=%d, want kind=%d steps=%d", ev.Kind, ev.Tool, a.running, a.kind, a.stepCount, want, steps)
		}
	}
	step(agent.Event{Kind: agent.ThinkDelta, Text: "hm"}, actThinking, 0)
	step(agent.Event{Kind: agent.ToolStart, Tool: "bash", ToolID: "1", Args: `{"command":"python3 a.py"}`}, actPython, 1)
	// A second tool beside it: as it ends, the first is on show again.
	step(agent.Event{Kind: agent.ToolStart, Tool: "read", ToolID: "2", Args: `{"path":"a"}`}, actRead, 2)
	step(agent.Event{Kind: agent.ToolEnd, Tool: "read", ToolID: "2"}, actPython, 2)
	step(agent.Event{Kind: agent.ToolEnd, Tool: "bash", ToolID: "1"}, actThinking, 2)
	step(agent.Event{Kind: agent.TextDelta, Text: "Done"}, actWriting, 2)
	step(agent.Event{Kind: agent.ToolStart, Tool: "show_chips", ToolID: "3"}, actWriting, 2)

	// The later deltas of a stream move no signal.
	sig, all := s.activitySig(id).Peek(), s.anyActivitySig().Peek()
	for range 5 {
		s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: " more"})
	}
	if s.activitySig(id).Peek() != sig || s.anyActivitySig().Peek() != all {
		t.Fatal("a later TextDelta moved an activity signal")
	}

	s.applyEvent(agent.Event{Kind: agent.TurnDone})
	if s.activityFor(id).running || s.activitySig(id).Peek() == sig {
		t.Fatal("TurnDone did not stop the activity")
	}
	if got, ok := s.anySessionActivelyRunning(); ok || got != "" {
		t.Fatalf("nothing runs, but anySessionActivelyRunning = %q, %v", got, ok)
	}
}

func TestActivityOfBackgroundSession(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.applySessionEvent("side-bg", agent.Event{Kind: agent.ToolStart, Tool: "web_search", ToolID: "1"})
	if id, ok := s.anySessionActivelyRunning(); !ok || id != "side-bg" {
		t.Fatalf("anySessionActivelyRunning = %q, %v, want the background session", id, ok)
	}
	if k := s.activityFor("side-bg").kind; k != actWeb {
		t.Fatalf("background kind = %d, want actWeb", k)
	}
	// The open session goes first.
	s.chat.running = true
	if id, ok := s.anySessionActivelyRunning(); !ok || id != s.activeSessID() {
		t.Fatalf("anySessionActivelyRunning = %q, %v, want the open session", id, ok)
	}
	s.chat.running = false
	s.applySessionEvent("side-bg", agent.Event{Kind: agent.TurnDone})
	if _, ok := s.anySessionActivelyRunning(); ok || s.activityFor("side-bg").running {
		t.Fatal("the background session still counts as running")
	}
}

// A run that was started by setting the flags alone still shows its work.
func TestActivityWithoutEvents(t *testing.T) {
	e := newEnv(t)
	s := e.s
	id := s.activeSessID()
	s.chat.running = true
	if a := s.syncedActivity(id); !a.running || a.kind != actThinking {
		t.Fatalf("a bare run: running=%v kind=%d, want thinking", a.running, a.kind)
	}
	s.chat.tool = s.tr("执行本机命令…", "Running shell command…")
	if a := s.syncedActivity(id); a.kind != actTerminal || a.stepCount != 1 {
		t.Fatalf("with a status line: kind=%d steps=%d, want terminal, 1", a.kind, a.stepCount)
	}
	cc := &confirmCard{req: mcpserver.ConfirmRequest{Title: "Run it"}, answer: make(chan bool, 1)}
	s.chat.msgs = append(s.chat.msgs, &message{id: s.nextMsgID(), role: roleCard, confirm: cc, done: true})
	if a := s.syncedActivity(id); a.kind != actWait || a.prevKind != actTerminal {
		t.Fatalf("awaiting the user: kind=%d prev=%d, want wait from terminal", a.kind, a.prevKind)
	}
	s.answerConfirm(cc, true)
	if k := s.activityFor(id).kind; k != actTerminal {
		t.Fatalf("after the answer: kind=%d, want terminal again", k)
	}
}

func TestActivityProgressNeverFallsWithinATurn(t *testing.T) {
	now := time.Now()
	a := &sessionActivity{}
	a.begin(now)
	last := a.progress(now)
	if last != activityProgressMin {
		t.Fatalf("a turn starts at %v, want %v", last, activityProgressMin)
	}
	run := func(phase string, d time.Duration) {
		t.Helper()
		for end := now.Add(d); now.Before(end); {
			// Right after a change the ring stands where it stood.
			if p := a.progress(now); p < last-1e-9 || p > activityProgressMax {
				t.Fatalf("%s: progress went %v -> %v", phase, last, p)
			} else {
				last = p
			}
			now = now.Add(50 * time.Millisecond)
		}
	}
	run("thinking", 4*time.Second)
	think := last
	a.startTool("1", "bash", `{"command":"ls"}`, now)
	run("tool 1", 3*time.Second)
	tool1 := last
	a.endTool("1", "bash", now)
	run("thinking again", time.Second)
	a.startTool("2", "read", "", now)
	run("tool 2", 3*time.Second)
	tool2 := last
	a.stream(actWriting, now)
	run("writing", 6*time.Second)
	writing := last
	a.startTool("3", "bash", "", now)
	run("tool after the reply", time.Second)
	if !(think < tool1 && tool1 < tool2 && tool2 < writing && writing > 0.9) {
		t.Fatalf("milestones do not rise: thinking %v, tool 1 %v, tool 2 %v, writing %v", think, tool1, tool2, writing)
	}
	a.begin(now)
	if p := a.progress(now); p != activityProgressMin {
		t.Fatalf("a new turn starts at %v, want %v", p, activityProgressMin)
	}
}

func TestActivityRingUndulatesAtConstantProgress(t *testing.T) {
	for _, size := range []float32{15, 18, 24, 56} {
		g := activityRingFor(size)
		if g.radius <= 0 || g.radius+g.amp+g.stroke/2 > size/2 {
			t.Fatalf("size %v: the ring leaves its box: %+v", size, g)
		}
		radii := func(pts []activityPoint) (out []float64) {
			for _, p := range pts {
				out = append(out, math.Hypot(float64(p.X), float64(p.Y)))
			}
			return out
		}
		wave1, track := activityArcs(g, 0.5, 1.0)
		wave2, _ := activityArcs(g, 0.5, 2.35)
		r1, r2 := radii(wave1), radii(wave2)
		if len(r1) != len(r2) || len(r1) < 64 {
			t.Fatalf("size %v: %d and %d samples", size, len(r1), len(r2))
		}
		// Start anchor must stay fixed at top-right of 12 o'clock (X > 0, Y < 0) on g.radius,
		// and end cap at constante progress must also stay pinned on g.radius.
		if math.Abs(float64(wave1[0].X-wave2[0].X)) > 1e-4 || math.Abs(float64(wave1[0].Y-wave2[0].Y)) > 1e-4 {
			t.Fatalf("size %v: wave start rotated instead of staying anchored: %+v -> %+v", size, wave1[0], wave2[0])
		}
		if !(wave1[0].X > 0 && wave1[0].Y < 0) {
			t.Fatalf("size %v: wave start %+v is not at top-right of 12 o'clock", size, wave1[0])
		}
		endIdx := len(wave1) - 1
		if math.Abs(float64(wave1[endIdx].X-wave2[endIdx].X)) > 1e-4 || math.Abs(float64(wave1[endIdx].Y-wave2[endIdx].Y)) > 1e-4 {
			t.Fatalf("size %v: wave head wobbled at constant progress: %+v -> %+v", size, wave1[endIdx], wave2[endIdx])
		}
		var moved, spread float64
		for i := range r1 {
			moved = max(moved, math.Abs(r1[i]-r2[i]))
			spread = max(spread, math.Abs(r1[i]-float64(g.radius)))
		}
		// Radii, not points: a mere turn of the ring would not count.
		if moved < float64(g.amp)*0.3 || spread < float64(g.amp)*0.5 {
			t.Fatalf("size %v: the wave does not travel: moved %v, spread %v", size, moved, spread)
		}
		if len(track) == 0 {
			t.Fatalf("size %v: half-way there is no track", size)
		}
		for _, r := range radii(track) {
			if math.Abs(r-float64(g.radius)) > 0.01 {
				t.Fatalf("size %v: the track is wavy: radius %v, want %v", size, r, g.radius)
			}
		}
		fullWave, full := activityArcs(g, 1, 1.3)
		if full != nil {
			t.Fatalf("size %v: a full ring still has a track", size)
		}
		lastFull := len(fullWave) - 1
		if math.Hypot(float64(fullWave[0].X-fullWave[lastFull].X), float64(fullWave[0].Y-fullWave[lastFull].Y)) > 1e-3 {
			t.Fatalf("size %v: full ring did not close seamlessly at 12 o'clock: start=%+v end=%+v", size, fullWave[0], fullWave[lastFull])
		}
	}
}

func TestActivityOrbZeroRebuildsAcrossSurfaces(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	s := e.s
	s.console.subrailOpen = true
	s.invalidate()
	ball := ui.NewTester(s.ballView, ballWin, ballWin)
	lite := ui.NewTester(s.LiteView, liteW+2*litePad, 640)
	solo := ui.NewTester(func() {
		s.renderAgentActivityOrb("solo-orb", s.activeSessID(), 24)
	}, 40, 40)
	quiet := func(when string, includeConsole bool) {
		t.Helper()
		views := []struct {
			name string
			tt   *ui.Tester
		}{{"orb", solo}, {"ball", ball}, {"lite", lite}}
		if includeConsole {
			views = append(views, struct {
				name string
				tt   *ui.Tester
			}{"console", ct})
		}
		for _, v := range views {
			settle(v.tt)
			if v.tt.FrameRequested() {
				t.Fatalf("%s: the headless %s view still asks for frames", when, v.name)
			}
		}
	}
	quiet("idle", true)

	s.traceBegin("inspect", "")
	s.addMsg(&message{role: roleUser, text: "inspect", done: true})
	s.chat.running = true
	s.turnStart = time.Now()
	s.beginStreamTurn()
	s.applyEvent(agent.Event{Kind: agent.ThinkDelta, Text: "look around"})
	s.invalidate()
	quiet("thinking", true)
	if _, ok := ct.Find("正在运行"); !ok {
		t.Fatal("the running session's row has no live orb")
	}

	// Only the console settles between the counts: Lite's own timers may ask
	// for a rebuild of theirs.
	rev, sig := s.revSig().Peek(), s.activitySig(s.activeSessID()).Peek()
	s.applyEvent(agent.Event{Kind: agent.ThinkDelta, Text: " some more"})
	if got := s.activitySig(s.activeSessID()).Peek(); got != sig {
		t.Fatal("a later ThinkDelta moved the activity signal")
	}
	s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "bash", ToolID: "t1", Args: `{"command":"python3 train.py"}`})
	settle(ct)
	if k := s.activityFor(s.activeSessID()).kind; k != actPython {
		t.Fatalf("kind during the tool = %d, want python", k)
	}
	s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "bash", ToolID: "t1", Result: "ok"})
	settle(ct)
	if got := s.revSig().Peek(); got != rev {
		t.Fatalf("thinking and tools rebuilt the windows: rev %d -> %d", rev, got)
	}
	quiet("after the tool", false)

	// The reply's first token mounts its message (one rebuild, as before the
	// orb). The tracker adds none, and the rest of the stream has none.
	rev = s.revSig().Peek()
	s.activityOnEvent(s.activeSessID(), agent.Event{Kind: agent.TextDelta, Text: "Hi"})
	if got := s.revSig().Peek(); got != rev {
		t.Fatalf("the tracker rebuilt the windows: rev %d -> %d", rev, got)
	}
	s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "Hi"})
	quiet("writing", true)
	rev = s.revSig().Peek()
	s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: " there"})
	settle(ct)
	if got := s.revSig().Peek(); got != rev {
		t.Fatalf("a later TextDelta rebuilt the windows: rev %d -> %d", rev, got)
	}

	s.applyEvent(agent.Event{Kind: agent.TurnDone})
	quiet("done", true)
	if _, ok := ct.Find("正在运行"); ok {
		t.Fatal("the live orb outlived the turn")
	}
}

func TestBallShowsAgentOrTimerOrb(t *testing.T) {
	e := newEnv(t)
	bt := ui.NewTester(e.s.ballView, ballWin, ballWin)
	check := func(when string) {
		t.Helper()
		settle(bt)
		if bt.FrameRequested() {
			t.Fatalf("%s: the headless ball still asks for frames", when)
		}
		if u := bt.Untracked(); len(u) > 0 {
			t.Fatalf("%s: untracked signal reads: %v", when, u)
		}
		if ow := bt.OwnedWrites(); len(ow) > 0 {
			t.Fatalf("%s: signal writes while building: %v", when, ow)
		}
	}
	check("idle")
	if _, err := e.data.Timers.Start(5*time.Minute, "Focus", apps.KindFocus); err != nil {
		t.Fatal(err)
	}
	e.s.invalidate()
	check("timer")
	e.s.chat.running = true
	e.s.invalidate()
	check("agent")
	if !e.s.activityFor(e.s.activeSessID()).running {
		t.Fatal("a running chat should go before the timer")
	}
}

func TestHeroActivityOrbHasNoInnerSquareTileAndClosesLoopOnFinish(t *testing.T) {
	now := time.Now()
	a := &sessionActivity{}
	a.begin(now)
	a.stream(actWriting, now.Add(2*time.Second))
	held := a.progress(now.Add(6 * time.Second))
	if held < 0.88 || held > activityProgressMax {
		t.Fatalf("expected final writing stage to hold near ~0.91 before completion, got %v", held)
	}
	a.finish(now.Add(6 * time.Second))
	if !a.finishing(now.Add(6*time.Second + 100*time.Millisecond)) {
		t.Fatal("expected orb to be in loop-closing finish window right after finish()")
	}
	mid := a.displayProgress(now.Add(6*time.Second + 120*time.Millisecond))
	closed := a.displayProgress(now.Add(6*time.Second + activityFinishSweep))
	if !(mid > held && closed == 1.0) {
		t.Fatalf("expected smooth loop-closing sweep %v -> %v -> 1.0 (got closed=%v)", held, mid, closed)
	}
	if a.finishing(now.Add(6*time.Second + activityFinishDur + 10*time.Millisecond)) {
		t.Fatal("expected finishing window to end after activityFinishDur")
	}

	// Render hero 56px orb and verify pixels inside the old 0.54 rounded-square
	// corner (18,18) match the outer disc ring interior (11,28) with NO inner tile box.
	e := newEnv(t)
	e.s.chat.running = true
	tt := ui.NewTester(func() {
		e.s.renderAgentActivityOrb("hero-test", e.s.activeSessID(), 56)
	}, 56, 56)
	settle(tt)
	img := tt.Image()
	innerCorner := img.RGBAAt(18, 18) // previously inside the 30x30 inner square tile, outside 18.5px icon
	outerDisc := img.RGBAAt(12, 28)   // between outer wave ring (r~21.6) and former inner tile (x in 13..43)
	if innerCorner != outerDisc {
		t.Fatalf("expected uniform disc background without inner square icon tile, got inner(18,18)=%+v vs outer(12,28)=%+v", innerCorner, outerDisc)
	}
}
