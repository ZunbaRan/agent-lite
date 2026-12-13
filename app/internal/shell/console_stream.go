package shell

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"agentlite/internal/theme"
)

// ==================== ALMA 120FPS NATIVE STREAMING & MOTION ENGINE ====================
//
// Delivers Alma-grade 120Hz liquid smoothness using MyGo's native GPU animation
// and streaming Markdown primitives (zero 22ms goroutine ticker, zero ui.Row
// wrap-jump hacks, zero full-window invalidations during text streaming, and
// zero idle frames/timers when settled):
//   1. Native markdown.Stream(textSig, doneSig, opts) with per-message reactive
//      signals: incremental block parser + single-paragraph RichText shaper +
//      16-level per-word/CJK-ideograph ease-out GPU alpha fade (CatchUp 180ms,
//      Fade 260ms on live desktop windows; AtOnce / Fade -1 in headless tests).
//   2. Velocity-preserving critically-damped spring auto-scroll with automatic
//      yield when the user scrolls upward and re-arm near bottom.
//   3. Staggered Thinking -> Answer handoff: Thinking cue rises in 120ms after
//      the user bubble with GPU breathing shimmer, then collapses height/opacity
//      smoothly (220ms ease-out) as the first reply token arrives.
//   4. 120Hz GPU orbiting ConicGradient perimeter sheen around the composer
//      while active (unmounts cleanly when idle -> 0 idle frames).
//   5. Instant non-blocking stopActiveTurn() that unblocks pending confirm gates
//      in 0ms and aborts the backend asynchronously.

type msgStreamSigs struct {
	text *ui.Signal[string]
	done *ui.Signal[bool]
}

type streamAnimState struct {
	msgSigs map[int]*msgStreamSigs

	busySig       *ui.Signal[int]  // 1s elapsed-timer & tool-label signal (zero 22ms ticker)
	wbStepsSig    *ui.Signal[int]  // reactive signal for Workbench live thinking/tool steps (zero full rebuilds)
	runningSig    *ui.Signal[bool] // reactive running state for orbiting composer ring & border dimming
	busyStop      chan struct{}
	busyOn        bool
	turnStart     time.Time
	turnGlowStart time.Time // monotonic anchor for 2.5s/rev composer glow ring (survives mid-turn rebuilds)
	turnSeq       uint64

	// One-shot outgoing user bubble specular shimmer tracking (live windows only).
	shimmerPending map[int]bool
	shimmerStarted map[int]time.Time

	// One-shot post-TurnDone elastic jelly settle tracking (live windows only).
	jellyPending map[int]bool
	jellyStarted map[int]time.Time

	// Shared *markdown.Options cached per theme + live/headless mode.
	streamMdOpts   *markdown.Options
	streamMdKey    string
	wbStreamMdOpts *markdown.Options
	wbStreamMdKey  string

	// Persisted ScrollState so ScrollView NEVER resets to y=0 on rebuild.
	imScrollState   *ui.ScrollState
	imScrollSessID  string
	lastInnerH      float32
	lastMsgCount    int
	lastScrollMaxY  float32
	savedScrollY    float32
	lastObservedY   float32
	restoringScroll bool
	stickToBottom   bool
	forceScroll     bool
}

var (
	streamAnimMu sync.Mutex
	streamAnims  = map[*Shell]*streamAnimState{}
)

func streamExt(s *Shell) *streamAnimState {
	streamAnimMu.Lock()
	st, ok := streamAnims[s]
	streamAnimMu.Unlock()
	if ok {
		return st
	}
	streamAnimMu.Lock()
	defer streamAnimMu.Unlock()
	if st, ok = streamAnims[s]; ok {
		return st
	}
	st = &streamAnimState{
		msgSigs:        map[int]*msgStreamSigs{},
		busySig:        ui.NewSignal(0),
		wbStepsSig:     ui.NewSignal(0),
		runningSig:     ui.NewSignal(false),
		shimmerPending: map[int]bool{},
		shimmerStarted: map[int]time.Time{},
		jellyPending:   map[int]bool{},
		jellyStarted:   map[int]time.Time{},
		imScrollState:  ui.NewScrollState(),
		stickToBottom:  true,
	}
	streamAnims[s] = st
	return st
}

// ensureMsgSigs returns the persistent per-message reactive text/done signals
// for m, creating them if needed and pruning stale entries on long sessions.
func (st *streamAnimState) ensureMsgSigs(m *message) *msgStreamSigs {
	if sigs, ok := st.msgSigs[m.id]; ok && sigs != nil {
		return sigs
	}
	if len(st.msgSigs) > 256 {
		cutoff := m.id - 128
		for id, sig := range st.msgSigs {
			if id < cutoff && (sig == nil || sig.done.Peek()) {
				delete(st.msgSigs, id)
			}
		}
	}
	sigs := &msgStreamSigs{
		text: ui.NewSignal(m.text),
		done: ui.NewSignal(m.done),
	}
	st.msgSigs[m.id] = sigs
	return sigs
}

// imStreamMarkdownOpts returns a shared *markdown.Options configured for Alma's
// liquid per-word/CJK-ideograph fade on live desktop windows, and synchronous
// AtOnce reveal (0 timers / 0 idle frames) in headless ui.Tester runs.
func (s *Shell) imStreamMarkdownOpts() *markdown.Options {
	st := streamExt(s)
	live := s.panel != nil
	key := fmt.Sprintf("%s:%v", theme.Skin(), live)
	if st.streamMdOpts != nil && st.streamMdKey == key {
		return st.streamMdOpts
	}
	opts := s.imMarkdownOpts()
	if live {
		opts.Reveal = &markdown.Reveal{
			Unit:    markdown.ByWord,
			CatchUp: 120 * time.Millisecond,
			Fade:    220 * time.Millisecond,
		}
	} else {
		opts.Reveal = &markdown.Reveal{
			Unit: markdown.AtOnce,
			Fade: -1,
		}
	}
	st.streamMdOpts = opts
	st.streamMdKey = key
	return opts
}

// wbStreamMarkdownOpts returns a shared *markdown.Options for Workbench mode
// (SurfaceLow code blocks) configured with the exact same Alma 120Hz Reveal on
// live windows and synchronous AtOnce reveal in headless ui.Tester runs.
func (s *Shell) wbStreamMarkdownOpts() *markdown.Options {
	st := streamExt(s)
	live := s.panel != nil
	key := fmt.Sprintf("%s:%v", theme.Skin(), live)
	if st.wbStreamMdOpts != nil && st.wbStreamMdKey == key {
		return st.wbStreamMdOpts
	}
	opts := s.wbMarkdownOpts()
	if live {
		opts.Reveal = &markdown.Reveal{
			Unit:    markdown.ByWord,
			CatchUp: 120 * time.Millisecond,
			Fade:    220 * time.Millisecond,
		}
	} else {
		opts.Reveal = &markdown.Reveal{
			Unit: markdown.AtOnce,
			Fade: -1,
		}
	}
	st.wbStreamMdOpts = opts
	st.wbStreamMdKey = key
	return opts
}

// streamBusySig returns the fine-grained 1s elapsed-timer / tool-label signal
// shared by IM Chat and Workbench (0 full-window invalidations while ticking).
func (s *Shell) streamBusySig() *ui.Signal[int] {
	return streamExt(s).busySig
}

// wbStepsSig returns the fine-grained reactive signal for Workbench live
// thinking and tool step updates (0 full-window invalidations while running).
func (s *Shell) wbStepsSig() *ui.Signal[int] {
	return streamExt(s).wbStepsSig
}

// notifyWbStepsChange notifies Workbench's live step timeline reactively
// without triggering a full-window s.invalidate().
func (s *Shell) notifyWbStepsChange() {
	st := streamExt(s)
	st.wbStepsSig.Set(st.wbStepsSig.Peek() + 1)
	if s.chat.running {
		s.ensureBusyTicker()
	}
}

// notifyStreamRunStateChange syncs reactive running state (composer orbiting
// glow ring, border dimming, busy strip, and 1s elapsed ticker) with 0
// full-window s.invalidate() rebuilds.
func (s *Shell) notifyStreamRunStateChange() {
	st := streamExt(s)
	if s.chat.running {
		if st.turnGlowStart.IsZero() {
			st.turnGlowStart = time.Now()
		}
	} else {
		st.turnGlowStart = time.Time{}
	}
	if st.runningSig.Peek() != s.chat.running {
		st.runningSig.Set(s.chat.running)
	}
	st.busySig.Set(st.busySig.Peek() + 1)
	if s.chat.running {
		s.ensureBusyTicker()
	} else {
		s.stopBusyTicker()
	}
}

// isFreshStreamTurn reports whether the active turn's glow/stop choreography
// just started (<= 200ms ago). Mid-turn rebuilds (ToolStart / Token #1) check
// this to avoid replaying Enter(Opacity(0)) fades on persistent chrome.
func (s *Shell) isFreshStreamTurn() bool {
	st := streamExt(s)
	return st.turnGlowStart.IsZero() || time.Since(st.turnGlowStart) <= 200*time.Millisecond
}

// streamGlowAngleDeg returns the monotonic clockwise angle [0, 360) for the
// 2.5s/rev orbiting composer comet anchored to st.turnGlowStart.
func (st *streamAnimState) streamGlowAngleDeg(now time.Time) float32 {
	if st.turnGlowStart.IsZero() {
		return 0
	}
	elapsed := now.Sub(st.turnGlowStart).Seconds()
	if elapsed <= 0 {
		return 0
	}
	return float32(math.Mod(elapsed/2.5, 1.0) * 360.0)
}

// streamTurnStart returns when the active turn started (zero if idle).
func (s *Shell) streamTurnStart() time.Time {
	return streamExt(s).turnStart
}

// markStreamUserMsg schedules Alma's one-shot 20-degree diagonal glossy shimmer
// sweep for the newly sent user message bubble (live windows only) and re-arms
// sticky bottom auto-scroll.
func (s *Shell) markStreamUserMsg(msgID int) {
	st := streamExt(s)
	st.stickToBottom = true
	st.forceScroll = true
	if msgID <= 0 {
		return
	}
	if len(st.shimmerPending) > 64 {
		cutoff := msgID - 32
		for id := range st.shimmerPending {
			if id < cutoff {
				delete(st.shimmerPending, id)
				delete(st.shimmerStarted, id)
			}
		}
	}
	st.shimmerPending[msgID] = true
	delete(st.shimmerStarted, msgID)
}

// markLatestUserMsgShimmer marks the most recently added user message in
// s.chat.msgs for the one-shot outgoing shimmer sweep (idempotent).
func (s *Shell) markLatestUserMsgShimmer() {
	for i := len(s.chat.msgs) - 1; i >= 0; i-- {
		if s.chat.msgs[i].role == roleUser {
			s.markStreamUserMsg(s.chat.msgs[i].id)
			return
		}
	}
}

// sanitizeKeyframes enforces MyGo ui.Keyframes' strict invariants:
//   - at least 2 frames
//   - first frame at At == 0
//   - strictly increasing At times (frames[i].At > frames[i-1].At)
//
// If the sanitized slice has fewer than 2 strictly increasing points, it
// returns (nil, finalValue, false) so callers fall back to a constant signal
// instead of panicking inside ui.checkKeyframes.
func sanitizeKeyframes(frames []ui.Keyframe) ([]ui.Keyframe, float32, bool) {
	if len(frames) == 0 {
		return nil, 0, false
	}
	finalVal := frames[len(frames)-1].Value
	out := make([]ui.Keyframe, 0, len(frames))
	for _, f := range frames {
		if f.At < 0 {
			f.At = 0
		}
		if len(out) == 0 {
			f.At = 0
			out = append(out, f)
			continue
		}
		prev := out[len(out)-1]
		if f.At <= prev.At {
			// Replace zero-time anchor if a later frame also lands at t=0,
			// otherwise skip duplicate/non-increasing timestamps cleanly.
			if prev.At == 0 && f.At == 0 {
				out[len(out)-1] = f
			}
			continue
		}
		out = append(out, f)
	}
	if len(out) < 2 {
		return nil, finalVal, false
	}
	return out, finalVal, true
}

// safeKeyframes wraps ui.Keyframes so non-increasing or collapsed keyframe
// timelines NEVER panic on mid-flight UI rebuilds.
func safeKeyframes(frames []ui.Keyframe, opts ...ui.KeyframeOptions) ui.Reader[float32] {
	clean, finalVal, ok := sanitizeKeyframes(frames)
	if !ok {
		return ui.NewSignal(finalVal)
	}
	return ui.Keyframes(clean, opts...)
}

// sliceTimeline slices a canonical strictly-increasing keyframe timeline at
// elapsed >= 0, returning a fresh strictly-increasing timeline starting at
// At=0 with the interpolated value at elapsed, followed by all remaining
// milestones shifted by -elapsed. Returns nil if elapsed >= final milestone.
func sliceTimeline(base []ui.Keyframe, elapsed time.Duration) []ui.Keyframe {
	if len(base) < 2 {
		return nil
	}
	total := base[len(base)-1].At
	if elapsed <= 0 {
		out := make([]ui.Keyframe, len(base))
		copy(out, base)
		out[0].At = 0
		return out
	}
	if elapsed >= total {
		return nil
	}
	// Find segment containing elapsed and interpolate starting value.
	startVal := base[0].Value
	for i := 1; i < len(base); i++ {
		prev, cur := base[i-1], base[i]
		if elapsed <= cur.At {
			span := cur.At - prev.At
			if span <= 0 {
				startVal = cur.Value
			} else {
				t := float32(elapsed-prev.At) / float32(span)
				startVal = prev.Value + (cur.Value-prev.Value)*t
			}
			break
		}
	}
	out := make([]ui.Keyframe, 0, len(base))
	out = append(out, ui.Keyframe{At: 0, Value: startVal})
	for _, f := range base {
		if f.At > elapsed {
			f.At -= elapsed
			out = append(out, f)
		}
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

const (
	shimmerDelay = 70 * time.Millisecond
	shimmerSweep = 520 * time.Millisecond
	shimmerTotal = shimmerDelay + shimmerSweep // 590ms
)

// buildUserBubbleShimmerFrames returns strictly-increasing (xFrames, opFrames)
// for the user bubble specular sweep at any elapsed offset in [0, shimmerTotal).
// Returns (nil, nil, false) once the sweep has finished.
func buildUserBubbleShimmerFrames(elapsed time.Duration) (xFrames, opFrames []ui.Keyframe, active bool) {
	if elapsed >= shimmerTotal {
		return nil, nil, false
	}
	sweepEase := ui.CubicBezier(0.25, 0.1, 0.25, 1)
	baseX := []ui.Keyframe{
		{At: 0, Value: -120},
		{At: shimmerDelay, Value: -120},
		{At: shimmerTotal, Value: 280, Ease: sweepEase},
	}
	baseOp := []ui.Keyframe{
		{At: 0, Value: 0},
		{At: 60 * time.Millisecond, Value: 0},
		{At: 120 * time.Millisecond, Value: 1, Ease: ui.EaseOut},
		{At: 510 * time.Millisecond, Value: 1},
		{At: shimmerTotal, Value: 0, Ease: ui.EaseIn},
	}
	xFrames = sliceTimeline(baseX, elapsed)
	opFrames = sliceTimeline(baseOp, elapsed)
	if len(xFrames) < 2 || len(opFrames) < 2 {
		return nil, nil, false
	}
	return xFrames, opFrames, true
}

// consoleRenderUserBubbleShimmer renders Alma's one-shot 20° forward-leaning
// diagonal specular light sweep (t=70..590ms) clipped inside a newly sent user
// bubble. Never loops, never replays on history/rebuilds, never panics on
// mid-flight rebuilds at any elapsed timestamp, and emits 0 frames in headless
// ui.Tester runs (s.panel == nil).
func (s *Shell) consoleRenderUserBubbleShimmer(msgID int, tl, tr, br, bl float32) {
	if s.panel == nil || msgID <= 0 {
		return
	}
	st := streamExt(s)
	if !st.shimmerPending[msgID] {
		return
	}
	now := time.Now()
	started, hasStarted := st.shimmerStarted[msgID]
	var elapsed time.Duration
	if !hasStarted {
		st.shimmerStarted[msgID] = now
	} else {
		elapsed = now.Sub(started)
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed >= shimmerTotal {
			delete(st.shimmerPending, msgID)
			delete(st.shimmerStarted, msgID)
			return
		}
	}

	xFrames, opFrames, active := buildUserBubbleShimmerFrames(elapsed)
	if !active {
		delete(st.shimmerPending, msgID)
		delete(st.shimmerStarted, msgID)
		return
	}

	accent := s.consoleAccent()
	var stops []ui.GradientStop
	if theme.Skin() == theme.SkinDark {
		stops = []ui.GradientStop{
			{At: 0.00, Color: style.Transparent},
			{At: 0.32, Color: theme.PureWhite.Alpha(0.06)},
			{At: 0.50, Color: theme.PureWhite.Alpha(0.22)},
			{At: 0.68, Color: theme.PureWhite.Alpha(0.06)},
			{At: 1.00, Color: style.Transparent},
		}
	} else {
		// Subtle cool-indigo edge + bright 0.84 white specular core reads crisply on
		// both IM pastel container bubbles and neutral #F0F2F5 Workbench user pills.
		stops = []ui.GradientStop{
			{At: 0.00, Color: style.Transparent},
			{At: 0.24, Color: accent.Primary.Alpha(0.14)},
			{At: 0.40, Color: theme.PureWhite.Alpha(0.45)},
			{At: 0.50, Color: theme.PureWhite.Alpha(0.84)},
			{At: 0.60, Color: theme.PureWhite.Alpha(0.45)},
			{At: 0.76, Color: accent.Primary.Alpha(0.14)},
			{At: 1.00, Color: style.Transparent},
		}
	}

	xPct := safeKeyframes(xFrames)
	op := safeKeyframes(opFrames, ui.KeyframeOptions{NonMotion: true})
	ui.Box().Key(fmt.Sprintf("c-usr-shimmer-%d", msgID)).Style(
		style.Position(style.Absolute),
		style.Top(0), style.Right(0), style.Bottom(0), style.Left(0),
		style.Radius(tl, tr, br, bl), style.Overflow(style.Clip),
	).PassThrough(true).Children(func() {
		ui.Box().Style(
			style.Position(style.Absolute),
			style.Top(-20), style.Bottom(-20), style.Left(0),
			style.Width(style.Percent(42)),
			ui.GradientFill(ui.LinearGradient{Angle: 90, Stops: stops}),
			ui.LivePose(func() style.Transform {
				return style.Transform{XPercent: xPct.Get(), SkewX: -20}
			}),
			ui.LiveOpacity(func() float32 { return op.Get() }),
		).PassThrough(true)
	})
}

// ==================== POST-TURNDONE 120HZ ELASTIC JELLY BOUNCE ====================

const jellyTotal = 540 * time.Millisecond

// markStreamTurnJelly schedules a one-shot 120Hz GPU-composited elastic jelly
// squash-and-stretch settle bounce on the newly finished assistant message.
func (s *Shell) markStreamTurnJelly(msgID int) {
	if msgID <= 0 {
		return
	}
	st := streamExt(s)
	if len(st.jellyPending) > 64 {
		cutoff := msgID - 32
		for id := range st.jellyPending {
			if id < cutoff {
				delete(st.jellyPending, id)
				delete(st.jellyStarted, id)
			}
		}
	}
	st.jellyPending[msgID] = true
	delete(st.jellyStarted, msgID)
}

// buildTurnJellyFrames builds strictly-increasing squash-and-stretch elastic
// jelly keyframes (ScaleX, ScaleY, Y) at elapsed in [0, jellyTotal).
func buildTurnJellyFrames(elapsed time.Duration) (sxFrames, syFrames, yFrames []ui.Keyframe, active bool) {
	if elapsed >= jellyTotal {
		return nil, nil, nil, false
	}
	// Volume-preserving damped elastic oscillation:
	//   t=0ms   : rest (1.000, 1.000, 0)
	//   t=90ms  : soft jelly dip & widen (1.018, 0.974, +3.0px)
	//   t=215ms : playful rebound stretch (0.988, 1.020, -2.4px)
	//   t=340ms : cushion secondary bounce (1.007, 0.992, +1.0px)
	//   t=445ms : micro-settle overshoot (0.997, 1.004, -0.4px)
	//   t=540ms : exact crisp rest (1.000, 1.000, 0)
	baseSX := []ui.Keyframe{
		{At: 0, Value: 1.000},
		{At: 90 * time.Millisecond, Value: 1.018, Ease: ui.EaseOut},
		{At: 215 * time.Millisecond, Value: 0.988, Ease: ui.EaseInOut},
		{At: 340 * time.Millisecond, Value: 1.007, Ease: ui.EaseInOut},
		{At: 445 * time.Millisecond, Value: 0.997, Ease: ui.EaseInOut},
		{At: jellyTotal, Value: 1.000, Ease: ui.EaseOut},
	}
	baseSY := []ui.Keyframe{
		{At: 0, Value: 1.000},
		{At: 90 * time.Millisecond, Value: 0.974, Ease: ui.EaseOut},
		{At: 215 * time.Millisecond, Value: 1.020, Ease: ui.EaseInOut},
		{At: 340 * time.Millisecond, Value: 0.992, Ease: ui.EaseInOut},
		{At: 445 * time.Millisecond, Value: 1.004, Ease: ui.EaseInOut},
		{At: jellyTotal, Value: 1.000, Ease: ui.EaseOut},
	}
	baseY := []ui.Keyframe{
		{At: 0, Value: 0},
		{At: 90 * time.Millisecond, Value: 3.0, Ease: ui.EaseOut},
		{At: 215 * time.Millisecond, Value: -2.4, Ease: ui.EaseInOut},
		{At: 340 * time.Millisecond, Value: 1.0, Ease: ui.EaseInOut},
		{At: 445 * time.Millisecond, Value: -0.4, Ease: ui.EaseInOut},
		{At: jellyTotal, Value: 0, Ease: ui.EaseOut},
	}
	sxFrames = sliceTimeline(baseSX, elapsed)
	syFrames = sliceTimeline(baseSY, elapsed)
	yFrames = sliceTimeline(baseY, elapsed)
	if len(sxFrames) < 2 || len(syFrames) < 2 || len(yFrames) < 2 {
		return nil, nil, nil, false
	}
	return sxFrames, syFrames, yFrames, true
}

// applyTurnJellyPose attaches the one-shot 120Hz GPU elastic jelly settle
// bounce to el when msgID has just finished its turn on a live window.
// Emits 0 frames in headless ui.Tester runs (s.panel == nil) and never replays.
func (s *Shell) applyTurnJellyPose(el ui.Element, msgID int, originX, originY float32) {
	if s.panel == nil || msgID <= 0 {
		return
	}
	st := streamExt(s)
	if !st.jellyPending[msgID] {
		return
	}
	now := time.Now()
	started, hasStarted := st.jellyStarted[msgID]
	var elapsed time.Duration
	if !hasStarted {
		st.jellyStarted[msgID] = now
	} else {
		elapsed = now.Sub(started)
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed >= jellyTotal {
			delete(st.jellyPending, msgID)
			delete(st.jellyStarted, msgID)
			return
		}
	}
	sxFrames, syFrames, yFrames, active := buildTurnJellyFrames(elapsed)
	if !active {
		delete(st.jellyPending, msgID)
		delete(st.jellyStarted, msgID)
		return
	}
	sx := safeKeyframes(sxFrames)
	sy := safeKeyframes(syFrames)
	ty := safeKeyframes(yFrames)
	el.Style(
		style.Origin(originX, originY),
		ui.LivePose(func() style.Transform {
			return style.Transform{
				ScaleX: sx.Get(),
				ScaleY: sy.Get(),
				Y:      ty.Get(),
			}
		}),
	)
}

// markStreamUserSend re-arms sticky auto-scroll and forces a smooth glide to
// bottom whenever the user launches a new message.
func (s *Shell) markStreamUserSend() {
	st := streamExt(s)
	st.stickToBottom = true
	st.forceScroll = true
}

// beginStreamTurn initializes turn motion state when a new prompt or autonomous
// turn starts, starting the lightweight 1s elapsed-time ticker on live windows.
func (s *Shell) beginStreamTurn() {
	st := streamExt(s)
	st.turnSeq++
	if s.turnStart.IsZero() {
		st.turnStart = time.Now()
	} else {
		st.turnStart = s.turnStart
	}
	st.turnGlowStart = time.Now()
	st.stickToBottom = true
	st.forceScroll = true
	if !st.runningSig.Peek() {
		st.runningSig.Set(true)
	}
	st.busySig.Set(st.busySig.Peek() + 1)
	s.ensureBusyTicker()
}

// notifyStreamTextDelta updates ONLY the target message's reactive Signal[string]
// on the main thread so mounted markdown.Stream instances advance natively at
// display refresh rate without triggering any full-window s.invalidate().
func (s *Shell) notifyStreamTextDelta(m *message) {
	if m == nil {
		return
	}
	st := streamExt(s)
	sigs := st.ensureMsgSigs(m)
	wasEmpty := sigs.text.Peek() == ""
	if sigs.text.Peek() != m.text {
		sigs.text.Set(m.text)
	}
	if sigs.done.Peek() != m.done {
		sigs.done.Set(m.done)
	}
	// On the very first text token, collapse the staggered Thinking cue cleanly.
	if wasEmpty && strings.TrimSpace(m.text) != "" {
		st.busySig.Set(st.busySig.Peek() + 1)
	}
	if s.chat.running {
		s.ensureBusyTicker()
	}
}

// syncStreamMsgState synchronizes a message's reactive signals whenever its
// text or done flag transitions (e.g. ToolStart closing a pre-tool bubble).
func (s *Shell) syncStreamMsgState(m *message) {
	if m == nil {
		return
	}
	st := streamExt(s)
	sigs, ok := st.msgSigs[m.id]
	if !ok || sigs == nil {
		return
	}
	if sigs.text.Peek() != m.text {
		sigs.text.Set(m.text)
	}
	if sigs.done.Peek() != m.done {
		sigs.done.Set(m.done)
	}
}

// notifyStreamBusyChange refreshes the busy/tool strip reactively without a
// full-window rebuild when tool activity changes mid-turn.
func (s *Shell) notifyStreamBusyChange() {
	st := streamExt(s)
	st.busySig.Set(st.busySig.Peek() + 1)
	if s.chat.running {
		s.ensureBusyTicker()
	}
}

// notifyStreamTurnDone flushes all active message signals to their final state,
// cancels the 1s busy ticker immediately, and guarantees zero idle animations.
func (s *Shell) notifyStreamTurnDone() {
	st := streamExt(s)
	for _, m := range s.chat.msgs {
		if m.role == roleAgent {
			s.syncStreamMsgState(m)
		}
	}
	st.turnStart = time.Time{}
	st.turnGlowStart = time.Time{}
	if st.runningSig.Peek() {
		st.runningSig.Set(false)
	}
	s.stopBusyTicker()
	st.busySig.Set(st.busySig.Peek() + 1)
}

// ensureBusyTicker runs a lightweight 1-second timer ONLY while s.chat.running
// on a live desktop window (s.panel != nil) to advance the calm elapsed counter
// ("正在思考… 2s"). Headless tests never spawn any background goroutine.
func (s *Shell) ensureBusyTicker() {
	if s.panel == nil || !s.chat.running {
		return
	}
	st := streamExt(s)
	if st.busyOn {
		return
	}
	stopCh := make(chan struct{})
	st.busyStop = stopCh
	st.busyOn = true
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				if s.quitting {
					return
				}
				keepGoing := make(chan bool, 1)
				s.onMainNoInv(func() {
					cur := streamExt(s)
					if !s.chat.running || cur.busyStop != stopCh {
						if cur.busyStop == stopCh {
							cur.busyOn = false
							cur.busyStop = nil
						}
						keepGoing <- false
						return
					}
					cur.busySig.Set(cur.busySig.Peek() + 1)
					keepGoing <- true
				})
				if !<-keepGoing {
					return
				}
			}
		}
	}()
}

func (s *Shell) stopBusyTicker() {
	st := streamExt(s)
	if st.busyStop != nil {
		close(st.busyStop)
		st.busyStop = nil
	}
	st.busyOn = false
}

// consoleMessageVisible reports whether m should appear in the Console IM chat
// stream. Unlike Mode 1's floating panel (which hides unfinished bubbles behind
// the Lite capsule until TurnDone), Console streams live !m.done agent bubbles
// in real time via markdown.Stream.
func (s *Shell) consoleMessageVisible(m *message) bool {
	if m == nil || m.role == roleStep {
		return false
	}
	if m.role == roleAgent {
		if m.provisional || strings.TrimSpace(m.text) == "" {
			return false
		}
		return true
	}
	return true
}

func (s *Shell) hasVisibleConsoleChatMsgs() bool {
	for _, m := range s.chat.msgs {
		if s.consoleMessageVisible(m) {
			return true
		}
	}
	return false
}

// hasActiveStreamingText reports whether the current turn already has a live
// (unfinished) agent message actively streaming non-empty text.
func (s *Shell) hasActiveStreamingText() bool {
	for i := len(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m.role == roleUser {
			break
		}
		if m.role == roleAgent && !m.done && strings.TrimSpace(m.text) != "" {
			return true
		}
	}
	return false
}

// shouldShowBusyRow reports whether the staggered Thinking/Tool activity strip
// should currently be visible. Once the agent starts streaming answer text with
// no active tool call, the strip smoothly collapses out of the way.
func (s *Shell) shouldShowBusyRow() bool {
	if !s.chat.running {
		return false
	}
	if strings.TrimSpace(s.chat.tool) != "" {
		return true
	}
	return !s.hasActiveStreamingText()
}

// consoleRenderAgentBubbleBody renders completed agent messages with static
// markdown.View and actively streaming messages with MyGo's native
// markdown.Stream bound directly to per-message reactive signals (no ui.Dynamic
// teardown, no ui.Row wrap-jumps, no blinking cursor blob).
// Returns (sigs, revealed) for streaming bubbles so callers can hold hover
// actions until both done && revealed; returns (nil, nil) for completed bubbles.
func (s *Shell) consoleRenderAgentBubbleBody(m *message) (*msgStreamSigs, ui.Reader[bool]) {
	return s.consoleRenderAgentBubbleBodyWithOpts(m, s.imStreamMarkdownOpts())
}

// consoleRenderAgentBubbleBodyWithOpts is the shared 120Hz streaming Markdown
// renderer used by both IM Chat (imStreamMarkdownOpts) and Workbench
// (wbStreamMarkdownOpts).
func (s *Shell) consoleRenderAgentBubbleBodyWithOpts(m *message, opts *markdown.Options) (*msgStreamSigs, ui.Reader[bool]) {
	if opts == nil {
		opts = s.imStreamMarkdownOpts()
	}
	if m.done {
		markdown.View(m.text, opts)
		return nil, nil
	}
	st := streamExt(s)
	sigs := st.ensureMsgSigs(m)
	if sigs.text.Peek() != m.text || sigs.done.Peek() != m.done {
		// Pure replacement if a caller mutated m directly without notifyStreamTextDelta.
		sigs = &msgStreamSigs{
			text: ui.NewSignal(m.text),
			done: ui.NewSignal(m.done),
		}
		st.msgSigs[m.id] = sigs
	}
	md := markdown.Stream(sigs.text, sigs.done, opts)
	return sigs, md.Revealed()
}

// friendlyBusyLabel turns technical tool phrases into calm, human-friendly status text.
func (s *Shell) friendlyBusyLabel(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return s.tr("正在思考…", "Thinking…")
	}
	low := strings.ToLower(t)
	switch {
	case strings.Contains(low, "本机命令") || strings.Contains(low, "bash") || strings.Contains(low, "shell"):
		return s.tr("正在查看本地工作区…", "Inspecting local workspace…")
	case strings.Contains(low, "read") || strings.Contains(low, "读取"):
		return s.tr("正在查阅资料…", "Reading context…")
	case strings.Contains(low, "search") || strings.Contains(low, "检索"):
		return s.tr("正在检索相关信息…", "Searching context…")
	default:
		return t
	}
}

// consoleChatBusyRow renders Alma's staggered Thinking/Activity cue with
// subtle GPU breathing shimmer and smooth height+opacity collapse on handoff
// to the streaming answer. Subscribes ONLY to st.busySig (0 full rebuilds).
func (s *Shell) consoleChatBusyRow() {
	st := streamExt(s)
	ui.Show(func() bool {
		_ = st.busySig.Get()
		return s.shouldShowBusyRow()
	}, func() {
		rowEl := ui.Row().Key(fmt.Sprintf("c-chat-busy-%d", st.turnSeq)).Style(
			style.Gap(8), style.Align(style.Center), style.Padding(4, 2), style.Overflow(style.Clip),
			style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 6})),
			style.Exit(style.Opacity(0), style.Height(0)),
			ui.Animate(&ui.Transition{
				Pose:         true,
				Opacity:      true,
				Height:       true,
				Animation:    delayed(curve(curveOut, 220), 120*time.Millisecond),
				ExitDuration: 220 * time.Millisecond,
				ExitEase:     curveOut,
				ExitDelay:    -1,
			}),
		)
		rowEl.Children(func() {
			theme.Mark(4.5, s.panel != nil, ui.Current().Now())
			lblEl := ui.Text(func() string {
				_ = st.busySig.Get()
				if !s.chat.running {
					return ""
				}
				elapsed := 0
				if !st.turnStart.IsZero() {
					elapsed = int(time.Since(st.turnStart).Seconds())
				}
				lbl := s.friendlyBusyLabel(s.chat.tool)
				if elapsed >= 1 {
					lbl = fmt.Sprintf("%s  %ds", lbl, elapsed)
				}
				return lbl
			}).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink3))
			if s.panel != nil {
				shimmer := ui.Loop(1600*time.Millisecond, ui.Bounce(ui.EaseInOut))
				lblEl.Style(ui.LiveOpacity(func() float32 {
					return 0.55 + 0.45*shimmer.Get()
				}))
			}
		})
	})
}

// consoleComposerSheen renders Alma's 2-layer GPU-composited orbiting jewel
// comet ring (outer soft blurred halo + crisp specular-tipped core stroke)
// around the composer perimeter while a turn is running. Reusable by both
// IM Chat (radius 28) and Workbench (radius 20). Unmounts completely when idle
// (0 idle frames, 0 goroutines, static border in headless tests).
func (s *Shell) consoleComposerSheen(radius float32) {
	if radius <= 0 {
		radius = 28
	}
	st := streamExt(s)
	ui.Show(func() bool {
		_ = st.runningSig.Get()
		_ = st.busySig.Get()
		return s.chat.running
	}, func() {
		accent := s.consoleAccent()
		isDark := theme.Skin() == theme.SkinDark

		if s.panel == nil {
			// Headless tests: static subtle border highlight (zero ui.Loop frames).
			ui.Box().Key("c-comp-sheen-ring").Style(
				style.Position(style.Absolute),
				style.Top(-0.5), style.Right(-0.5), style.Bottom(-0.5), style.Left(-0.5),
				style.Radius(radius+0.5), style.BorderWidth(1.6),
				style.BorderColor(accent.Primary.Alpha(0.35)),
			).PassThrough(true)
			return
		}

		var haloStops, coreStops []ui.GradientStop
		coreW := float32(2.0)
		if isDark {
			coreW = 1.6
			haloStops = []ui.GradientStop{
				{At: 0.00, Color: style.Transparent},
				{At: 0.68, Color: style.Transparent},
				{At: 0.80, Color: accent.Primary.Alpha(0.20)},
				{At: 0.90, Color: theme.PureWhite.Alpha(0.42)},
				{At: 0.96, Color: accent.Primary.Alpha(0.16)},
				{At: 1.00, Color: style.Transparent},
			}
			coreStops = []ui.GradientStop{
				{At: 0.00, Color: style.Transparent},
				{At: 0.66, Color: style.Transparent},
				{At: 0.78, Color: accent.Primary.Alpha(0.25)},
				{At: 0.88, Color: theme.PureWhite.Alpha(0.70)},
				{At: 0.92, Color: theme.PureWhite.Alpha(0.96)},
				{At: 0.97, Color: accent.Primary.Alpha(0.20)},
				{At: 1.00, Color: style.Transparent},
			}
		} else {
			haloStops = []ui.GradientStop{
				{At: 0.00, Color: style.Transparent},
				{At: 0.68, Color: style.Transparent},
				{At: 0.80, Color: accent.Primary.Alpha(0.22)},
				{At: 0.90, Color: accent.Primary.Alpha(0.58)},
				{At: 0.96, Color: accent.Primary.Alpha(0.18)},
				{At: 1.00, Color: style.Transparent},
			}
			coreStops = []ui.GradientStop{
				{At: 0.00, Color: style.Transparent},
				{At: 0.66, Color: style.Transparent},
				{At: 0.78, Color: accent.Primary.Alpha(0.28)},
				{At: 0.88, Color: accent.Primary.Alpha(0.95)},
				{At: 0.92, Color: theme.PureWhite.Alpha(0.92)},
				{At: 0.97, Color: accent.Primary.Alpha(0.25)},
				{At: 1.00, Color: style.Transparent},
			}
		}

		// Anchor phase to monotonic st.turnGlowStart so mid-turn ToolStart/Token #1
		// rebuilds NEVER teleport the comet backward! ui.Loop acts purely as the
		// 120Hz GPU frame heartbeat.
		if st.turnGlowStart.IsZero() {
			st.turnGlowStart = time.Now()
		}
		isFresh := time.Since(st.turnGlowStart) <= 200*time.Millisecond
		clock := ui.Loop(2500*time.Millisecond, ui.Linear)
		fadeAttr := style.Opacity(1)
		if isFresh {
			fadeAttr = style.Of(
				style.Enter(style.Opacity(0)),
				style.Opacity(1),
				ui.Animate(&ui.Transition{Opacity: true, Animation: curve(curveOut, 220)}),
			)
		}

		// Layer A: Soft 5px diffused outer halo that lights up corners like fiber optics.
		ui.Box().Key("c-comp-sheen-halo").Style(
			style.Position(style.Absolute),
			style.Top(-2), style.Right(-2), style.Bottom(-2), style.Left(-2),
			style.Radius(radius+2), style.BorderWidth(3.5), style.BorderColor(style.Transparent),
			style.Blur(5),
			fadeAttr,
			style.Dynamic(func() style.Attr {
				_ = clock.Get()
				return ui.BorderGradient(ui.ConicGradient{
					Angle: st.streamGlowAngleDeg(time.Now()),
					Oklab: true,
					Stops: haloStops,
				})
			}),
		).PassThrough(true)

		// Layer B: Crisp jewel comet perimeter stroke with specular white tip sparkle.
		ui.Box().Key("c-comp-sheen-ring").Style(
			style.Position(style.Absolute),
			style.Top(-0.5), style.Right(-0.5), style.Bottom(-0.5), style.Left(-0.5),
			style.Radius(radius+0.5), style.BorderWidth(coreW), style.BorderColor(style.Transparent),
			fadeAttr,
			style.Dynamic(func() style.Attr {
				_ = clock.Get()
				return ui.BorderGradient(ui.ConicGradient{
					Angle: st.streamGlowAngleDeg(time.Now()),
					Oklab: true,
					Stops: coreStops,
				})
			}),
		).PassThrough(true)
	})
}

// stopActiveTurn unblocks any pending confirmation gates immediately (0ms),
// stops active streaming cleanly, clears running state, and aborts the backend
// asynchronously so clicking the Stop button NEVER freezes the UI.
func (s *Shell) stopActiveTurn() {
	for _, m := range s.chat.msgs {
		if m.confirm != nil && m.confirm.state == confirmPending {
			s.answerConfirm(m.confirm, false)
		}
		if m.role == roleAgent && !m.done {
			m.done = true
		}
	}
	s.console.reviewConfirmID = 0
	s.chat.running = false
	s.chat.tool = ""
	s.notifyStreamTurnDone()
	if b := s.backendForSession(s.sess.activeID); b != nil {
		go func(be interface{ Abort() error }) {
			_ = be.Abort()
		}(b)
	}
	s.consoleToast(s.tr("已停止当前执行", "Stopped current turn"))
	s.invalidate()
}
