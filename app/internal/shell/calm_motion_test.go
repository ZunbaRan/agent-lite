package shell

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/theme"
)

// ---------- 1. Calm curves: nothing bounces but the one signature entrance ----------

func TestCalmCurvesNeverOvershoot(t *testing.T) {
	calm := map[string]ui.Easing{
		"curveCalm": curveCalm, "curveSnap": curveSnap, "curveGlide": curveGlide,
		"curveSpring": curveSpring, "curveVelvet": curveVelvet, "curveMenuPop": curveMenuPop,
	}
	for name, e := range calm {
		if easingOvershoots(e) {
			t.Errorf("%s leaves [0,1] on its way: a calm curve must land without bouncing", name)
		}
		// An ease-out: more than half the way in the first third of the time.
		if v := e(1.0 / 3); v < 0.5 {
			t.Errorf("%s(1/3) = %.3f: a calm curve is a strong ease-out, never an ease-in", name, v)
		}
	}
	if !easingOvershoots(curveSignature) {
		t.Errorf("curveSignature must keep the one signature overshoot")
	}
	for name, a := range map[string]ui.Animation{"springy": springy, "glide": glide, "snap": snap, "foldCalm": foldCalm, "thumbCalm": thumbCalm} {
		if a.Spring.Bounce != 0 {
			t.Errorf("%s has Bounce %.2f, want 0", name, a.Spring.Bounce)
		}
		if a.Ease != nil && easingOvershoots(a.Ease) {
			t.Errorf("%s eases with an overshoot", name)
		}
	}
	if snapColorDur != 120*time.Millisecond || snapPoseDur != 160*time.Millisecond {
		t.Errorf("snap = %v colour / %v pose, want 120ms / 160ms", snapColorDur, snapPoseDur)
	}
	if snap.Duration != snapPoseDur {
		t.Errorf("snap.Duration = %v, want the pose's %v", snap.Duration, snapPoseDur)
	}
	if menuEnterDur != 180*time.Millisecond || menuExitDur != 120*time.Millisecond {
		t.Errorf("menus = %v in / %v out, want 180ms / 120ms", menuEnterDur, menuExitDur)
	}
	if foldCalm.Spring.Duration != 340*time.Millisecond || thumbCalm.Spring.Duration != 360*time.Millisecond {
		t.Errorf("folds %v / thumbs %v, want 340ms / 360ms", foldCalm.Spring.Duration, thumbCalm.Spring.Duration)
	}
}

// A retired worklog rebound stays at rest whatever calls it.
func TestWorklogReboundIsRetired(t *testing.T) {
	e := newEnv(t)
	sig := e.s.wbEnsureWorklogReboundSig(7)
	e.s.wbTriggerWorklogRebound(7)
	if sig.Peek() != 0 {
		t.Fatalf("worklog rebound moved to %v: the fold must land without a bounce after it", sig.Peek())
	}
}

// ---------- 2. The unfocused freeze ----------

func TestPausedClockCountsOnlyTheTimeItRan(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var c theme.PausedClock
	if got := c.Advance(t0, true); got != 0 || !c.Running() {
		t.Fatalf("a clock just resumed ran %v (running=%v), want 0 and running", got, c.Running())
	}
	if got := c.Advance(t0.Add(3*time.Second), false); got != 3*time.Second || c.Running() {
		t.Fatalf("paused after 3s: ran %v (running=%v)", got, c.Running())
	}
	// A minute in the background adds nothing: the animation holds its frame.
	if got := c.Ran(t0.Add(63 * time.Second)); got != 3*time.Second {
		t.Fatalf("a paused clock moved to %v, want it frozen at 3s", got)
	}
	// On focus it goes on from that frame, not from where it would have been.
	c.Advance(t0.Add(63*time.Second), true)
	if got := c.Ran(t0.Add(65 * time.Second)); got != 5*time.Second {
		t.Fatalf("resumed clock ran %v, want 5s (3s before the pause + 2s after)", got)
	}
}

func TestUnfocusedShellFreezesDecorations(t *testing.T) {
	e := newEnv(t)
	t.Cleanup(func() { theme.SetMotionActive(true) })
	focused, blurred := true, false

	calmFocus(e.s).forced = &focused
	e.s.syncCalmFocus()
	if !e.s.decorRunning() || !theme.MotionActive() {
		t.Fatalf("a focused shell must run its decorations")
	}

	calmFocus(e.s).forced = &blurred
	if e.s.decorRunning() {
		t.Fatalf("an unfocused shell must not ask for decoration frames")
	}
	theme.SetMotionActive(false)
	now := time.Now()
	held := theme.MotionRan(now)
	if later := theme.MotionRan(now.Add(10 * time.Second)); later != held {
		t.Fatalf("the decorations' clock ran %v while unfocused, want it held", later-held)
	}

	calmFocus(e.s).forced = &focused
	e.s.syncCalmFocus()
	if !theme.MotionActive() {
		t.Fatalf("focus must resume the decorations")
	}
	now = time.Now()
	if theme.MotionRan(now.Add(2*time.Second)) <= theme.MotionRan(now) {
		t.Fatalf("a resumed clock must advance again")
	}
}

func TestSharedLoopGridAndBreathe(t *testing.T) {
	tick := time.Second / theme.LoopFPS
	if theme.LoopFPS != 30 || theme.ShimmerPeriod != 2*time.Second || theme.BreathePeriod != 2*time.Second {
		t.Fatalf("loops run at %dfps, shimmer %v, breathe %v; want 30fps and 2s periods", theme.LoopFPS, theme.ShimmerPeriod, theme.BreathePeriod)
	}
	for _, off := range []time.Duration{0, 1, 7 * time.Millisecond, tick - 1, tick, 999 * time.Millisecond} {
		now := time.Unix(1_800_000_000, 0).Add(off)
		next := theme.LoopNext(now)
		if next <= 0 || next > tick {
			t.Fatalf("LoopNext(+%v) = %v, want within one %v tick", off, next, tick)
		}
		if rem := now.Add(next).UnixNano() % int64(tick); rem != 0 {
			t.Fatalf("LoopNext(+%v) lands %dns off the shared grid", off, rem)
		}
	}
	// Two labels asking at the same instant sweep together.
	now := time.Unix(1_800_000_000, 123_000_000)
	if theme.ShimmerAt(now) != theme.ShimmerAt(now) || theme.ShimmerAt(now.Add(theme.ShimmerPeriod)) != theme.ShimmerAt(now) {
		t.Fatalf("the shimmer's phase must depend on the wall clock alone and repeat every period")
	}
	// The halo spreads out and back; it is the shadow that moves, so the
	// spread is 0 at both ends and whole in the middle.
	k0, a0 := theme.BreatheAt(0)
	kMid, aMid := theme.BreatheAt(0.5)
	k1, _ := theme.BreatheAt(1)
	if k0 > 0.001 || k1 > 0.001 || kMid < 0.999 {
		t.Fatalf("breathe spread = %.3f → %.3f → %.3f, want 0 → 1 → 0", k0, kMid, k1)
	}
	if !(a0 > aMid) {
		t.Fatalf("breathe alpha %.2f at rest must fade to %.2f at full spread", a0, aMid)
	}
	if shimmerRestAlpha != 0.45 {
		t.Fatalf("an unfocused status label rests at %.2f alpha, want 0.45", shimmerRestAlpha)
	}
}

func TestAttentionPingStopsAfterFourPulsesPerSession(t *testing.T) {
	if _, ok := pingAt(3900 * time.Millisecond); !ok {
		t.Fatalf("the fourth pulse must still draw")
	}
	if _, ok := pingAt(4 * time.Second); ok {
		t.Fatalf("a ping must rest after %d pulses", attentionPingPulses)
	}
	e := newEnv(t)
	a := e.s.pingStart("sess-a", 10*time.Second)
	// The sidebar builds again and a sibling appears: the same session
	// keeps its start, so its pulses are not replayed.
	e.s.resetQuickSidebarTargets()
	b := e.s.pingStart("sess-b", 12*time.Second)
	if again := e.s.pingStart("sess-a", 13*time.Second); again != a {
		t.Fatalf("session a's ping restarted at %v, want it kept at %v", again, a)
	}
	if a == b {
		t.Fatalf("two sessions share one ping start")
	}
	// Gone from the sidebar for a whole pass, it is forgotten: a later
	// unread pings afresh.
	e.s.resetQuickSidebarTargets()
	e.s.resetQuickSidebarTargets()
	if fresh := e.s.pingStart("sess-a", 60*time.Second); fresh != 60*time.Second {
		t.Fatalf("a ping drawn again after leaving started at %v, want a fresh 60s", fresh)
	}
}

// ---------- 3. Monochrome hover, compact shadows, flat light ----------

func TestHoverFillIsMonochromeAndLightModeIsFlat(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	spread := func(c style.Color) int {
		return int(max(c.R, c.G, c.B)) - int(min(c.R, c.G, c.B))
	}
	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		theme.SetSkin(skin)
		for name, c := range map[string]style.Color{"HoverFill": theme.HoverFill(), "RowHover": theme.RowHover()} {
			if spread(c) > 24 || theme.Chromatic(c) {
				t.Errorf("%s on skin %q is chromatic (channel spread %d > 24)", name, skin, spread(c))
			}
		}
	}
	// A tinted hover handed to the guard comes back neutral.
	theme.SetSkin(theme.SkinPaper)
	if !theme.Chromatic(theme.Tomato) {
		t.Fatalf("the guard must see tomato as chromatic")
	}
	if got := theme.NeutralHover(theme.Tomato); theme.Chromatic(got) {
		t.Errorf("NeutralHover kept a chromatic fill")
	}
	if theme.FlatLight() {
		t.Fatalf("Quiet-M3E Paper skin retains soft ambient elevation shadows")
	}
	if theme.Elev2.Blur <= 0 || theme.Elev3.Blur <= 0 {
		t.Errorf("Paper skin Elev2/Elev3 must retain soft blur, got %+v / %+v", theme.Elev2, theme.Elev3)
	}
	if len(theme.PopShadow) != 2 || len(theme.TipShadow) != 2 {
		t.Fatalf("Paper keeps two compact layers per popover shadow, got pop %d tip %d", len(theme.PopShadow), len(theme.TipShadow))
	}
	theme.SetSkin(theme.SkinDark)
	if theme.FlatLight() {
		t.Fatalf("dark is not flat")
	}
	if len(theme.PopShadow) != 2 || len(theme.TipShadow) != 2 {
		t.Fatalf("dark keeps two compact layers a shadow, got pop %d tip %d", len(theme.PopShadow), len(theme.TipShadow))
	}
	if p, tip := theme.PopShadow[0], theme.TipShadow[0]; p.Blur != 12 || p.Y != 4 || p.Spread != -3 || tip.Blur != 6 || tip.Y != 2 || tip.Spread != -1 {
		t.Fatalf("compact shadows = pop %+v, tip %+v; want 0,4,12,-3 and 0,2,6,-1", p, tip)
	}
}

// ---------- 4. Quiet activity ----------

func TestWorklogHeaderIsOneQuietLine(t *testing.T) {
	think := stepItem{kind: "think", done: true}
	read := stepItem{tool: "read", done: true}
	cmd := stepItem{kind: "cmd", tool: "bash", done: true}
	steps := []stepItem{think, read, cmd}

	if got := worklogHeaderLabel(false, false, false, steps, "3m 05s"); got != "2 tools used · Worked for 3m 05s" {
		t.Fatalf("folded header = %q", got)
	}
	if got := worklogHeaderLabel(false, false, false, []stepItem{think, cmd}, "12s"); got != "1 tool used · Worked for 12s" {
		t.Fatalf("one tool = %q", got)
	}
	if got := worklogHeaderLabel(false, false, false, []stepItem{think}, "2s"); got != "Worked for 2s" {
		t.Fatalf("thinking alone used no tool: %q", got)
	}
	if got := worklogHeaderLabel(false, false, true, steps, "3m 05s"); got != "Worked for 3m 05s" {
		t.Fatalf("open header repeats the count its steps already show: %q", got)
	}
	// Live: the phase of the step still running.
	live := func(st stepItem) string {
		st.done = false
		return worklogHeaderLabel(false, true, true, []stepItem{st}, "4s")
	}
	for want, st := range map[string]stepItem{
		"Thinking 4s · 1 step":  {kind: "think"},
		"Exploring 4s · 1 step": {tool: "read"},
		"Making 4s · 1 step":    {tool: "edit"},
		"Running 4s · 1 step":   {kind: "cmd", tool: "bash"},
	} {
		if got := live(st); got != want {
			t.Errorf("live header = %q, want %q", got, want)
		}
	}
	if got := worklogHeaderLabel(true, true, true, steps, "4s"); got != "执行中 4s · 3 步" {
		t.Fatalf("between steps = %q", got)
	}
}

func TestTracePhaseHeadersAndErrorOnlyHue(t *testing.T) {
	for tool, want := range map[string]string{"read": "exploring", "web_search": "exploring", "todo_list": "exploring", "edit": "making", "note_add": "making", "bash": "running", "subagent": "running"} {
		if got := tracePhase(&traceEvent{kind: evTool, name: tool}); got != want {
			t.Errorf("tracePhase(%s) = %q, want %q", tool, got, want)
		}
	}
	if got := tracePhase(&traceEvent{kind: evThink}); got != "thinking" {
		t.Errorf("thinking phase = %q", got)
	}
	ok := traceDotColor(&traceEvent{kind: evTool, name: "todo_add", app: "todo", status: stOK})
	run := traceDotColor(&traceEvent{kind: evThink, status: stRun})
	bad := traceDotColor(&traceEvent{kind: evTool, name: "bash", status: stErr})
	if ok != run {
		t.Fatalf("steps of different kinds must share one ink, got %v and %v", ok, run)
	}
	if theme.Chromatic(ok) {
		t.Fatalf("a step that went well carries a hue: %v", ok)
	}
	if bad == ok || !theme.Chromatic(bad) {
		t.Fatalf("only an error takes a hue; error dot = %v, ok dot = %v", bad, ok)
	}
}

func TestSplitErrorHeadlineAndDetails(t *testing.T) {
	// One short line: nothing to disclose.
	if h, d := uxSplitError("exit status 1"); h != "exit status 1" || d != "" {
		t.Fatalf("short error = (%q, %q)", h, d)
	}
	raw := "go build: cannot find package\n\tmain.go:12:2: undefined: foo\n\tmain.go:14:9: undefined: bar"
	h, d := uxSplitError(raw)
	if h != "go build: cannot find package" || d != raw {
		t.Fatalf("multi-line error = (%q, %q)", h, d)
	}
	long := strings.Repeat("词", 300)
	h, d = uxSplitError(long)
	if n := len([]rune(h)); n > uxErrorHeadlineCap || !strings.HasSuffix(h, "…") || d != long {
		t.Fatalf("long error headline has %d runes (cap %d), detail kept=%v", n, uxErrorHeadlineCap, d == long)
	}
	h, d = uxSplitError(`anthropic: 400 {"error":{"type":"invalid_request_error","message":"max_tokens must be at least 1"}}`)
	if h != "max_tokens must be at least 1" || d == "" {
		t.Fatalf("provider JSON error = (%q, %q)", h, d)
	}
	if h, _ = uxSplitError("POST /v1/messages: status 429 Too Many Requests\nretry-after: 12"); !strings.Contains(h, "Rate limit") {
		t.Fatalf("known transport error headline = %q", h)
	}
	if h, d = uxSplitError("   "); h != "" || d != "" {
		t.Fatalf("blank error = (%q, %q)", h, d)
	}
	for _, in := range []string{raw, long, "a\r\nb"} {
		if h, _ := uxSplitError(in); strings.ContainsAny(h, "\r\n") {
			t.Fatalf("headline of %q spans lines: %q", in[:8], h)
		}
	}
}

// ---------- 5. Reader-owned scroll and the gems ----------

func TestReaderOwnedScrollRules(t *testing.T) {
	if readerWheelReleases(-0.4) || readerWheelReleases(0) || readerWheelReleases(6) {
		t.Fatalf("only an upward wheel delta past 0.5 releases the follow")
	}
	if !readerWheelReleases(-0.6) {
		t.Fatalf("the first upward wheel delta must release the follow")
	}
	if !readerAtEnd(999.6, 1000) || readerAtEnd(999, 1000) || readerAtEnd(976, 1000) {
		t.Fatalf("the follow re-engages only within 0.5px of the end")
	}

	msgs := []*message{{id: 1, role: roleUser, text: "q"}, {id: 2, role: roleAgent, text: "a"}}
	var u unseenTracker
	u.sync(true, msgs)
	if u.count(msgs) != 0 {
		t.Fatalf("nothing is unseen while following")
	}
	u.sync(false, msgs) // the reader scrolls up after message 2
	msgs = append(msgs,
		&message{id: 3, role: roleAgent, text: "more"},
		&message{id: 4, role: roleUser, text: "mine"},
		&message{id: 5, role: roleAgent, text: "  "},
		&message{id: 6, role: roleAgent, text: "and more"},
	)
	u.sync(false, msgs) // still away: the mark stays where the reader left
	if got := u.count(msgs); got != 2 {
		t.Fatalf("unseen = %d, want the 2 agent messages with text that arrived below", got)
	}
	if got := scrollPillLabel(false, true, u.count(msgs)); got != "Jump to 2 new" {
		t.Fatalf("pill label = %q: the count wins over the live label", got)
	}
	u.sync(true, msgs)
	if u.count(msgs) != 0 {
		t.Fatalf("back at the end, nothing is unseen")
	}
}

func TestConsoleScrollPillCountsWhatArrivedBelow(t *testing.T) {
	e := newEnv(t)
	e.s.addMsg(&message{role: roleUser, text: "hi", done: true})
	e.s.addMsg(&message{role: roleAgent, text: "hello", done: true})
	g := uxGems(e.s)
	g.imUnseen.sync(false, e.s.chat.msgs)
	e.s.addMsg(&message{role: roleAgent, text: "one more thing", done: true})
	if got := g.imUnseen.count(e.s.chat.msgs); got != 1 {
		t.Fatalf("IM unseen = %d, want 1", got)
	}
}

func TestStopSendGuardAndEscStop(t *testing.T) {
	e := newEnv(t)
	g := uxGems(e.s)
	g.guardHeadless = true
	now := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	gemNow = func() time.Time { return now }
	t.Cleanup(func() { gemNow = time.Now })

	// A turn that ended by itself: 350ms.
	e.s.gemNoteTurnEnded()
	if !e.s.gemSendGuarded() {
		t.Fatalf("a click right as Stop became Send must be ignored")
	}
	now = now.Add(349 * time.Millisecond)
	if !e.s.gemSendGuarded() {
		t.Fatalf("349ms after a natural end the guard still holds")
	}
	now = now.Add(2 * time.Millisecond)
	if e.s.gemSendGuarded() {
		t.Fatalf("351ms after a natural end Send must take clicks")
	}

	// A turn the reader stopped: 500ms, so a double-click on Stop sends nothing.
	now = now.Add(time.Minute)
	e.s.gemNoteManualStop()
	e.s.gemNoteTurnEnded()
	now = now.Add(450 * time.Millisecond)
	if !e.s.gemSendGuarded() {
		t.Fatalf("450ms after a manual Stop the guard must still hold")
	}
	now = now.Add(60 * time.Millisecond)
	if e.s.gemSendGuarded() {
		t.Fatalf("510ms after a manual Stop Send must take clicks")
	}

	// Esc with nothing to close stops the running turn, and only then.
	if e.s.gemEscStop() {
		t.Fatalf("Esc stopped a turn that was not running")
	}
	e.s.chat.running = true
	if !e.s.gemEscStop() || e.s.chat.running {
		t.Fatalf("Esc must stop the running turn (running=%v)", e.s.chat.running)
	}
	if !e.s.gemSendGuarded() {
		t.Fatalf("an Esc stop arms the manual guard")
	}
}

func TestDuplicatePasteGuard(t *testing.T) {
	e := newEnv(t)
	uxGems(e.s).guardHeadless = true
	now := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	gemNow = func() time.Time { return now }
	t.Cleanup(func() { gemNow = time.Now })

	img := []byte("png-bytes")
	if e.s.gemPasteAgain("main", img) {
		t.Fatalf("the first paste is not a repeat")
	}
	now = now.Add(120 * time.Millisecond)
	if !e.s.gemPasteAgain("main", img) {
		t.Fatalf("the same bytes into the same composer 120ms later are the same paste")
	}
	if e.s.gemPasteAgain("main", []byte("other")) {
		t.Fatalf("different bytes are a different paste")
	}
	now = now.Add(100 * time.Millisecond)
	if e.s.gemPasteAgain("wb-1", []byte("other")) {
		t.Fatalf("another composer takes its own paste")
	}
	now = now.Add(401 * time.Millisecond)
	if e.s.gemPasteAgain("wb-1", []byte("other")) {
		t.Fatalf("a deliberate second ⌘V after 400ms attaches again")
	}
}

func TestTypeAnywhereGoesToTheComposer(t *testing.T) {
	e := newEnv(t)
	ct := sidebarTester(t, e)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)

	if got := keyTyped(ui.KeyEvent{Key: ui.KeyH, Mods: ui.Shift}); got != "H" {
		t.Fatalf("Shift+H types %q", got)
	}
	if got := keyTyped(ui.KeyEvent{Key: ui.KeyK, Mods: ui.Cmd}); got != "" {
		t.Fatalf("⌘K is a shortcut, not typing: %q", got)
	}
	if !e.s.gemStrayKey(ui.KeyEvent{Key: ui.KeyH}) || !e.s.gemStrayKey(ui.KeyEvent{Key: ui.KeyI}) {
		t.Fatalf("typing with the focus outside a field must be taken")
	}
	if e.s.console.inputDraft != "hi" {
		t.Fatalf("draft = %q, want the typed keys redirected to the composer", e.s.console.inputDraft)
	}
	if !e.s.console.imCompFocused {
		t.Fatalf("the composer must take the focus")
	}
	settle(ct)
	if uxGems(e.s).caretEnd {
		t.Fatalf("the rebuilt composer must have taken the caret at its end")
	}
	// With a dialog open the keys are not stolen.
	e.s.console.renamingSessID = "x"
	if e.s.gemStrayKey(ui.KeyEvent{Key: ui.KeyZ}) {
		t.Fatalf("typing must not be redirected while something modal is open")
	}
	e.s.console.renamingSessID = ""

	// ⌘V anywhere pastes text into the composer.
	orig := clipboardReadText
	origFiles, origImg := clipboardReadFiles, clipboardReadImage
	t.Cleanup(func() { clipboardReadText, clipboardReadFiles, clipboardReadImage = orig, origFiles, origImg })
	clipboardReadFiles = func() ([]string, error) { return nil, nil }
	clipboardReadImage = func() []byte { return nil }
	clipboardReadText = func() string { return " there" }
	if !e.s.gemStrayKey(ui.KeyEvent{Key: ui.KeyV, Mods: ui.Cmd}) {
		t.Fatalf("⌘V with the focus outside a field must paste into the composer")
	}
	if e.s.console.inputDraft != "hi there" {
		t.Fatalf("draft after paste = %q", e.s.console.inputDraft)
	}
}

func TestChineseIMECompositionNotInterceptedByStrayKey(t *testing.T) {
	e := newEnv(t)
	ct := sidebarTester(t, e)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)

	imLabel := "直接说想推进的事，Enter 发送，Shift+Enter 换行…"
	if err := ct.Focus(imLabel); err != nil {
		t.Fatalf("Focus composer: %v", err)
	}
	settle(ct)
	if active, noIME := ct.TextInputActive(); !active || noIME {
		t.Fatalf("expected active IME text input on composer, got active=%v noIME=%v", active, noIME)
	}

	// On macOS, pressing Pinyin keys ('n', 'i') fires KeyPressed BEFORE
	// interpretKeyEvents: calls setMarkedText:/insertText:. root.OnKey MUST NOT
	// swallow KeyN/KeyI as raw ASCII when a text field already has focus.
	ct.KeyPress(0, ui.KeyN)
	ct.KeyRelease(0, ui.KeyN)
	if e.s.console.inputDraft != "" {
		t.Fatalf("KeyPress while composer focused leaked raw ASCII %q instead of leaving key to OS IME", e.s.console.inputDraft)
	}
	ct.Compose("ni", 2)
	ct.KeyPress(0, ui.KeyH)
	ct.KeyRelease(0, ui.KeyH)
	ct.Compose("nihao", 5)
	ct.Type("你好")
	settle(ct)
	if e.s.console.inputDraft != "你好" {
		t.Fatalf("composer draft = %q, want %q", e.s.console.inputDraft, "你好")
	}

	// Focusing sidebar search must also keep keys and IME in the search field
	// instead of redirecting them into the chat composer.
	if err := ct.Focus("搜索会话或工作台"); err != nil {
		t.Fatalf("Focus sidebar search: %v", err)
	}
	settle(ct)
	ct.KeyPress(0, ui.KeyC)
	ct.KeyRelease(0, ui.KeyC)
	ct.Compose("ceshi", 5)
	ct.Type("测试")
	settle(ct)
	if e.s.console.searchInput != "测试" {
		t.Fatalf("searchInput = %q, want %q", e.s.console.searchInput, "测试")
	}
	if e.s.console.inputDraft != "你好" {
		t.Fatalf("composer draft was corrupted while typing in search: %q", e.s.console.inputDraft)
	}
}

func TestElapsedClockKeepsItsWidth(t *testing.T) {
	for d, want := range map[time.Duration]string{
		5 * time.Second:                 "5s",
		65 * time.Second:                "1m 05s",
		185 * time.Second:               "3m 05s",
		190 * time.Second:               "3m 10s",
		time.Hour + 2*time.Minute + 3e9: "1h 02m",
	} {
		if got := fmtElapsed(d); got != want {
			t.Errorf("fmtElapsed(%v) = %q, want %q", d, got, want)
		}
	}
	if a, b := fmtWbDuration(185*time.Second), fmtWbDuration(190*time.Second); len(a) != len(b) || a != "3m 05s" {
		t.Fatalf("the worklog clock jitters: %q then %q", a, b)
	}
}

func TestToastSwipeAndStack(t *testing.T) {
	if swipeDismisses(-44, time.Second) {
		t.Fatalf("a slow 44px swipe must spring back")
	}
	if !swipeDismisses(-45, time.Second) {
		t.Fatalf("45px up dismisses")
	}
	if !swipeDismisses(-12, 100*time.Millisecond) {
		t.Fatalf("a flick faster than 0.11px/ms dismisses however short")
	}
	if swipeDismisses(30, 50*time.Millisecond) {
		t.Fatalf("a downward drag never dismisses")
	}
	if up, down := swipeAmount(-60), swipeAmount(60); up != -60 || down >= 60 || down <= 0 {
		t.Fatalf("up follows the pointer (%v), down is damped (%v)", up, down)
	}

	e := newEnv(t)
	g := uxGems(e.s)
	e.s.consoleToast("one")
	e.s.consoleToast("one")
	if len(g.toasts) != 1 {
		t.Fatalf("the same notice twice is one toast, got %d", len(g.toasts))
	}
	gone := 0
	undo := e.s.pushCalmToast("deleted", "Undo", func() {}, func() { gone++ }, time.Second)
	for _, m := range []string{"two", "three", "four", "five"} {
		e.s.consoleToast(m)
	}
	if !slices.Contains(g.toasts, undo) {
		t.Fatalf("plain notices pushed out a toast still offering Undo")
	}
	plain := 0
	for _, x := range g.toasts {
		if x.action == "" {
			plain++
		}
	}
	if plain != toastMax {
		t.Fatalf("%d plain notices stacked, want at most %d", plain, toastMax)
	}
	e.s.dismissCalmToast(undo, false)
	e.s.dismissCalmToast(undo, false)
	if gone != 1 || slices.Contains(g.toasts, undo) {
		t.Fatalf("a dismissed toast runs its onGone once and leaves (ran %d)", gone)
	}
}

func TestDeleteLeavesAtOnceAndUndoBringsItBack(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	gemNow = func() time.Time { return now }
	t.Cleanup(func() { gemNow = time.Now })

	a := e.s.StartWorkbenchSession("Alpha")
	b := e.s.StartWorkbenchSession("Beta")
	c := e.s.StartWorkbenchSession("Gamma")
	if a.ID == "" || b.ID == "" || c.ID == "" {
		t.Fatalf("could not create workbench sessions")
	}
	listed := func(id string) bool {
		return slices.ContainsFunc(e.s.workbenchSessions(), func(r SessionRecord) bool { return r.ID == id })
	}
	var committed []string
	commit := func(id string) { committed = append(committed, id) }

	e.s.softDeleteSession(a.ID, "Alpha", commit)
	if listed(a.ID) {
		t.Fatalf("a deleted session must leave the sidebar at once")
	}
	if e.s.sessionByID(a.ID) == nil || len(committed) != 0 {
		t.Fatalf("nothing is torn down while Undo is on offer")
	}
	g := uxGems(e.s)
	if len(g.toasts) != 1 || g.toasts[0].action == "" || !strings.Contains(g.toasts[0].msg, "Alpha") {
		t.Fatalf("expected one Undo toast naming the session, got %+v", g.toasts)
	}

	// A second delete inside 600ms joins the same toast and the same Undo.
	now = now.Add(400 * time.Millisecond)
	e.s.softDeleteSession(b.ID, "Beta", commit)
	if len(g.toasts) != 1 || !strings.Contains(g.toasts[0].msg, "2") {
		t.Fatalf("a burst shares one toast counting its sessions, got %d toasts %q", len(g.toasts), g.toasts[0].msg)
	}
	// A later one gets its own.
	now = now.Add(2 * time.Second)
	e.s.softDeleteSession(c.ID, "Gamma", commit)
	if len(g.toasts) != 2 {
		t.Fatalf("a delete after the burst gets its own toast, got %d", len(g.toasts))
	}

	// Undo the burst: both come back, nothing was committed.
	burst := g.toasts[0]
	e.s.dismissCalmToast(burst, true)
	burst.onAction()
	if !listed(a.ID) || !listed(b.ID) || listed(c.ID) {
		t.Fatalf("Undo must bring back its burst only: a=%v b=%v c=%v", listed(a.ID), listed(b.ID), listed(c.ID))
	}
	// The other toast leaves by itself: its delete is committed, once.
	e.s.dismissCalmToast(g.toasts[0], false)
	if !slices.Equal(committed, []string{c.ID}) {
		t.Fatalf("committed %v, want only %s", committed, c.ID)
	}
}

func TestQuotaGlanceRemovedFromSidebar(t *testing.T) {
	st := Settings{}
	st.AntigravityACP.Accounts = []AntigravityACPAccount{
		{ID: "global", IsGlobal: true, State: "connected", Quota: []ProviderQuotaBucket{{Label: "Gemini Models · 5h", RemainingPct: 62}}},
	}
	e := newEnv(t)
	e.s.settings.update(func(x *Settings) {
		x.AntigravityACP = st.AntigravityACP
	})
	ct := sidebarTester(t, e)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	for _, unwanted := range []string{"Antigravity 5h", "Antigravity 7d", "62%"} {
		if ct.HasText(unwanted) {
			t.Fatalf("sidebar foot must not display quota glance %q (aligned with reference): %q", unwanted, ct.Texts())
		}
	}
}

func TestWorklogPinHoldsTheHeader(t *testing.T) {
	if worklogPinCorrection(200.6, 200) != 0 {
		t.Fatalf("a header within a pixel of its place asks for no scroll")
	}
	if got := worklogPinCorrection(260, 200); got != 60 {
		t.Fatalf("a header pushed 60px down needs 60px of scroll, got %v", got)
	}
	if worklogPinDur != 600*time.Millisecond {
		t.Fatalf("the pin lasts %v, want 600ms", worklogPinDur)
	}
	var p worklogPin
	p.cancel()
	if _, apply, keep := p.step(time.Now(), 100, 500); apply || keep {
		t.Fatalf("a cancelled pin must leave the scroll to the reader")
	}
}

func TestStreamRevealTiming(t *testing.T) {
	r := nativeStreamReveal()
	if r.CatchUp != 180*time.Millisecond || r.Fade != 320*time.Millisecond {
		t.Fatalf("stream reveal = catch-up %v, fade %v; want 180ms / 320ms", r.CatchUp, r.Fade)
	}
	if blockAppearDur != 500*time.Millisecond || sfQuietEvery != 500*time.Millisecond {
		t.Fatalf("block appear %v, off-screen coalescing %v; want 500ms each", blockAppearDur, sfQuietEvery)
	}
	// Headless every delta applies at once: there is no hidden window to skip.
	e := newEnv(t)
	if !e.s.streamOnScreen() {
		t.Fatalf("without windows a stream is never off screen")
	}
}

// ---------- 6. Replies: offers only, no boilerplate, 0..3 ----------

func TestReplyOffersReadsOffersOnly(t *testing.T) {
	cases := []struct {
		reply string
		want  []string
	}{
		{"改好了。需要的话我可以把测试也补上。", []string{"把测试也补上"}},
		{"已经定位到问题。要不要我直接提交这个修复？", []string{"提交这个修复"}},
		{"Done. Want me to push it and open a PR?", []string{"Push it and open a PR"}},
		{"All green. If you'd like, I can also add a changelog entry.", []string{"Also add a changelog entry"}},
		// Sentences that merely hold the words offer nothing.
		{"这一步不需要我们手动处理。", nil},
		{"我可以确认这个结论是对的。", nil},
		{"This means I can see the file now.", nil},
		{"要不要紧取决于你的数据量。", nil},
		{"", nil},
	}
	for _, tc := range cases {
		if got := ReplyOffers(tc.reply); !slices.Equal(got, tc.want) {
			t.Errorf("ReplyOffers(%q) = %q, want %q", tc.reply, got, tc.want)
		}
	}
	// At most three, without repeats.
	many := "我可以补测试。我可以写文档。我可以补测试。我可以加日志。我可以做迁移。"
	if got := ReplyOffers(many); len(got) != RepliesLimit || got[0] != "补测试" || slices.Contains(got[1:], "补测试") {
		t.Fatalf("ReplyOffers keeps at most %d distinct offers, got %q", RepliesLimit, got)
	}
	// An offer inside a code block is not an offer, and one that reads as
	// code is not a reply.
	if got := OfferReplies("```\n// want me to delete it?\n```\nNothing else to do."); len(got) != 0 {
		t.Fatalf("code offered %q", got)
	}
	if got := OfferReplies("Should I cd ../build and retry?"); len(got) != 0 {
		t.Fatalf("a reply that reads as a command was offered: %q", got)
	}
	for _, code := range []string{"cd ../src", "foo(bar)", "/usr/bin/env", "npm install", "use `x`"} {
		if !looksLikeCode(code) {
			t.Errorf("looksLikeCode(%q) = false", code)
		}
	}
	for _, plain := range []string{"把测试也补上", "Push it and open a PR", "（可选）补文档"} {
		if looksLikeCode(plain) {
			t.Errorf("looksLikeCode(%q) = true", plain)
		}
	}
}

// madeFake is a suggester that says whether the model answered.
type madeFake struct {
	fakeSuggester
	made bool
	err  error
}

func (f *madeFake) SuggestNextMade(ctx context.Context, sctx agent.SuggestContext) (agent.NextSuggestions, bool, error) {
	res, _ := f.fakeSuggester.SuggestNext(ctx, sctx)
	if f.err != nil {
		return agent.NextSuggestions{}, false, f.err
	}
	return res, f.made, nil
}

// finishTurn runs one turn whose reply is text and waits for the Layer 1
// call to come back (or, for a failing suggester, to have been made).
func finishTurn(t *testing.T, e *env, f *madeFake, ask, reply string) {
	t.Helper()
	e.s.suggester = f
	e.fake.Reply = func(string) []agent.Event {
		return []agent.Event{{Kind: agent.TextDelta, Text: reply}}
	}
	e.s.send(ask, "typed")
	e.pump(t)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		f.mu.Lock()
		called := f.nextCalls > 0
		f.mu.Unlock()
		if e.s.sug.nextMade || (called && (f.err != nil || !f.made)) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	e.s.runQueued()
	// Past the hold window that waits for the model.
	e.s.ps.turnDoneAt = time.Time{}
}

func sugLabels(items []consoleSugItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.label)
	}
	return out
}

var cannedReplies = []string{
	"把刚才讨论的结论沉淀到笔记", "开启 25 分钟专注计时", "展开讲讲具体细节",
	"提炼刚才对话的结论与下一步", "把关键行动项拆成待办", "按你建议的方案继续推进",
	"Summarize takeaways and next steps", "Elaborate on the key details", "Start a 25-min timer",
}

func assertNoBoilerplate(t *testing.T, labels []string) {
	t.Helper()
	for _, l := range labels {
		for _, c := range cannedReplies {
			if strings.Contains(l, c) {
				t.Fatalf("canned template %q among the replies %q", c, labels)
			}
		}
	}
}

func TestMadeWithNoRepliesShowsNone(t *testing.T) {
	e := newEnv(t)
	// The reply even holds the old templates' trigger words and an offer:
	// the model answered that nothing follows, so nothing shows.
	finishTurn(t, e, &madeFake{made: true}, "这个项目的待办计划怎么安排", "计划已经排好了。需要的话我可以把它导出成表格。")
	if !e.s.sug.nextMade {
		t.Fatalf("the model's empty answer must be recorded as made")
	}
	if got := e.s.consoleComposerSuggestions(); len(got) != 0 {
		t.Fatalf("Made with 0 items must show ZERO pills, got %q", sugLabels(got))
	}
	if _, ok := e.s.primaryConsoleSuggestion(); ok {
		t.Fatalf("no pills, no Tab suggestion")
	}
	// Reopening the chat keeps the answer without asking the model again.
	f := e.s.suggester.(*madeFake)
	f.mu.Lock()
	calls := f.nextCalls
	f.mu.Unlock()
	e.s.syncSessionSuggestions()
	time.Sleep(20 * time.Millisecond)
	e.s.runQueued()
	f.mu.Lock()
	again := f.nextCalls
	f.mu.Unlock()
	if again != calls || !e.s.sug.nextMade {
		t.Fatalf("a made answer must be reused (calls %d → %d, made=%v)", calls, again, e.s.sug.nextMade)
	}
}

func TestMadeRepliesAreShownAsWrittenAtMostThree(t *testing.T) {
	e := newEnv(t)
	f := &madeFake{made: true}
	f.nextResult = agent.NextSuggestions{Items: []agent.NextStep{
		{Prompt: "好，提交吧", Lead: "好，", Tail: "提交吧", Recommended: true},
		{Prompt: "先跑一遍测试"}, {Prompt: "改成用环境变量配置"}, {Prompt: "第四条不该出现"},
	}}
	finishTurn(t, e, f, "帮我修一下登录的 bug", "修好了，要我提交吗？")
	got := e.s.consoleComposerSuggestions()
	if want := []string{"好，提交吧", "先跑一遍测试", "改成用环境变量配置"}; !slices.Equal(sugLabels(got), want) {
		t.Fatalf("pills = %q, want the model's first three %q", sugLabels(got), want)
	}
	if !got[0].recommended || got[0].lead != "好，" || got[0].tail != "提交吧" {
		t.Fatalf("lead/tail/recommended must survive: %+v", got[0])
	}
	assertNoBoilerplate(t, sugLabels(got))
}

func TestNotMadeFallsBackToOffersOnly(t *testing.T) {
	e := newEnv(t)
	finishTurn(t, e, &madeFake{err: errors.New("no model")}, "这个项目的待办计划怎么安排", "计划已经排好了。需要的话我可以把它导出成表格。")
	if e.s.sug.nextMade {
		t.Fatalf("a failed call is not made")
	}
	got := sugLabels(e.s.consoleComposerSuggestions())
	if !slices.Equal(got, []string{"把它导出成表格"}) {
		t.Fatalf("without a model the pills are the reply's own offers, got %q", got)
	}
	assertNoBoilerplate(t, got)

	// A reply that offers nothing gets no pills at all, whatever it talks about.
	e2 := newEnv(t)
	finishTurn(t, e2, &madeFake{err: errors.New("no model")}, "修复这个报错 bug", "已修复这个 bug，项目的测试全部通过，方案也总结进了报告。")
	if got := e2.s.consoleComposerSuggestions(); len(got) != 0 {
		t.Fatalf("a reply with no offer must get no pills, got %q", sugLabels(got))
	}
}

// ---------- 7. Pills: click sends, right-click edits, Tab ⇥ fills ----------

func pillEnv(t *testing.T) (*env, *ui.Tester) {
	t.Helper()
	e := newEnv(t)
	f := &madeFake{made: true}
	f.nextResult = agent.NextSuggestions{Items: []agent.NextStep{
		{Prompt: "先跑一遍测试"},
		{Prompt: "好，提交吧", Recommended: true},
	}}
	finishTurn(t, e, f, "帮我修一下登录的 bug", "修好了，要我提交吗？")
	ct := sidebarTester(t, e)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	if !ct.HasText("先跑一遍测试") || !ct.HasText("好，提交吧") {
		t.Fatalf("reply pills not shown: %q", ct.Texts())
	}
	return e, ct
}

func TestPillRightClickOffersSendAndEdit(t *testing.T) {
	e, ct := pillEnv(t)
	userMsgs := func() int {
		n := 0
		for _, m := range e.s.chat.msgs {
			if m.role == roleUser {
				n++
			}
		}
		return n
	}
	before := userMsgs()

	if err := ct.RightClick("先跑一遍测试"); err != nil {
		t.Fatalf("right-click pill: %v", err)
	}
	if menu := ct.Menu(); !slices.Equal(menu, []string{"发送", "编辑"}) {
		t.Fatalf("pill context menu = %q, want 发送 / 编辑", menu)
	}
	if err := ct.ChooseMenuItem("编辑"); err != nil {
		t.Fatalf("choose 编辑: %v", err)
	}
	settle(ct)
	if e.s.console.inputDraft != "先跑一遍测试" {
		t.Fatalf("编辑 must put the reply in the composer, draft = %q", e.s.console.inputDraft)
	}
	if userMsgs() != before {
		t.Fatalf("编辑 must not send")
	}
	if !e.s.console.imCompFocused {
		t.Fatalf("编辑 must focus the composer")
	}
	if e.s.console.imTA == nil {
		t.Fatalf("composer not mounted")
	}
	n := runeLen("先跑一遍测试")
	if a, b := e.s.console.imTA.TextSelection(); a != n || b != n {
		t.Fatalf("caret at %d..%d, want the end (%d)", a, b, n)
	}
	// With a draft the pills step aside.
	if ct.HasText("好，提交吧") {
		t.Fatalf("pills must hide while there is a draft")
	}
}

func TestPillClickSendsAtOnceAndTooltipSaysSo(t *testing.T) {
	e, ct := pillEnv(t)
	if got := e.s.sugPillHint(); got != "点击直接发送 · 右键先编辑" {
		t.Fatalf("pill hint = %q", got)
	}
	e.s.settings.update(func(x *Settings) { x.Language = LangEN })
	if got := e.s.sugPillHint(); got != "Click to send. Right-click to edit first." {
		t.Fatalf("English pill hint = %q", got)
	}

	var sent []string
	e.fake.Reply = func(p string) []agent.Event {
		sent = append(sent, p)
		return []agent.Event{{Kind: agent.TextDelta, Text: "ok"}}
	}
	if err := ct.Click("好，提交吧"); err != nil {
		t.Fatalf("click pill: %v", err)
	}
	e.pump(t)
	if len(sent) != 1 || !strings.Contains(sent[0], "好，提交吧") {
		t.Fatalf("a left click must send the reply at once, sent %q", sent)
	}
	if e.s.console.inputDraft != "" {
		t.Fatalf("a sent pill leaves no draft: %q", e.s.console.inputDraft)
	}
}

func TestEmptyComposerOffersPrimaryReplyAndTabFillsIt(t *testing.T) {
	e, ct := pillEnv(t)
	// The recommended pill is the primary one, not the first.
	primary, ok := e.s.primaryConsoleSuggestion()
	if !ok || primary != "好，提交吧" {
		t.Fatalf("primary suggestion = %q (%v), want the recommended reply", primary, ok)
	}
	rest := "直接说想推进的事，Enter 发送，Shift+Enter 换行…"
	if got := e.s.composerPlaceholder(rest); got != "好，提交吧   Tab ⇥" {
		t.Fatalf("placeholder = %q", got)
	}

	// The field keeps its name while its placeholder offers a reply.
	if err := ct.Focus(rest); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	ct.Key(0, ui.KeyTab)
	settle(ct)
	if e.s.console.inputDraft != "好，提交吧" {
		t.Fatalf("Tab on the empty composer must fill the primary reply, draft = %q", e.s.console.inputDraft)
	}
	n := runeLen("好，提交吧")
	if a, b := e.s.console.imTA.TextSelection(); a != n || b != n {
		t.Fatalf("caret at %d..%d after Tab, want the end (%d)", a, b, n)
	}

	// Without a recommended reply the first pill is the primary one.
	e2 := newEnv(t)
	f := &madeFake{made: true}
	f.nextResult = agent.NextSuggestions{Items: []agent.NextStep{{Prompt: "先跑一遍测试"}, {Prompt: "看看 diff"}}}
	finishTurn(t, e2, f, "修 bug", "修好了。")
	if p, ok := e2.s.primaryConsoleSuggestion(); !ok || p != "先跑一遍测试" {
		t.Fatalf("primary without a recommendation = %q (%v), want the first", p, ok)
	}
	// No pills, no hint: the placeholder is the usual one.
	e3 := newEnv(t)
	finishTurn(t, e3, &madeFake{made: true}, "修 bug", "修好了。")
	if got := e3.s.composerPlaceholder(rest); got != rest {
		t.Fatalf("placeholder with no pills = %q", got)
	}
}
