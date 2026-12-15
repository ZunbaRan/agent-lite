package shell

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/egoist/mygo/ui/syntax"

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
	msgSigs   map[int]*msgStreamSigs
	wbReveals map[int]*wbStaggerReveal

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
		wbReveals:      map[int]*wbStaggerReveal{},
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
			Unit:    markdown.ByCharacter,
			CatchUp: 80 * time.Millisecond,
			Fade:    wbRevealFadeDuration,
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
	if botIMExt(s).stickerDone[msgID] || st.shimmerPending[msgID] {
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
	shimmerDelay = 90 * time.Millisecond
	shimmerSweep = 780 * time.Millisecond
	shimmerTotal = shimmerDelay + shimmerSweep // 870ms
)

// buildUserBubbleShimmerFrames returns strictly-increasing (xFrames, opFrames)
// for the user bubble specular sweep at any elapsed offset in [0, shimmerTotal).
// Returns (nil, nil, false) once the sweep has finished.
func buildUserBubbleShimmerFrames(elapsed time.Duration) (xFrames, opFrames []ui.Keyframe, active bool) {
	if elapsed >= shimmerTotal {
		return nil, nil, false
	}
	sweepEase := ui.CubicBezier(0.22, 0.08, 0.25, 1)
	baseX := []ui.Keyframe{
		{At: 0, Value: -120},
		{At: shimmerDelay, Value: -120},
		{At: shimmerTotal, Value: 280, Ease: sweepEase},
	}
	baseOp := []ui.Keyframe{
		{At: 0, Value: 0},
		{At: 80 * time.Millisecond, Value: 0},
		{At: 180 * time.Millisecond, Value: 1, Ease: ui.EaseOut},
		{At: 730 * time.Millisecond, Value: 1},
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

	var stops []ui.GradientStop
	if theme.Skin() == theme.SkinDark {
		stops = []ui.GradientStop{
			{At: 0.00, Color: theme.PureWhite.Alpha(0)},
			{At: 0.32, Color: theme.PureWhite.Alpha(0.06)},
			{At: 0.50, Color: theme.PureWhite.Alpha(0.22)},
			{At: 0.68, Color: theme.PureWhite.Alpha(0.06)},
			{At: 1.00, Color: theme.PureWhite.Alpha(0)},
		}
	} else {
		// Single clean specular sweep fading PureWhite -> PureWhite(0) so there
		// are no secondary tinted or dark-premultiplied edge halos.
		stops = []ui.GradientStop{
			{At: 0.00, Color: theme.PureWhite.Alpha(0)},
			{At: 0.30, Color: theme.PureWhite.Alpha(0.26)},
			{At: 0.50, Color: theme.PureWhite.Alpha(0.76)},
			{At: 0.70, Color: theme.PureWhite.Alpha(0.26)},
			{At: 1.00, Color: theme.PureWhite.Alpha(0)},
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
	if botIMExt(s).stickerDone[msgID] || st.jellyPending[msgID] {
		return
	}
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
// stream. Both live streaming replies AND substantive mid-loop agent messages
// emitted before/between tool calls (m.provisional) remain visible as normal
// conversation bubbles.
func (s *Shell) consoleMessageVisible(m *message) bool {
	if m == nil || m.role == roleStep {
		return false
	}
	if m.role == roleAgent {
		return strings.TrimSpace(m.text) != ""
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

// ==================== WORKBENCH STAGGERED FADE-IN REVEAL ENGINE ====================
//
// Delivers delicate, continuous left-to-right streaming text reveal for the
// Board Workbench (pure opacity 0 -> 1, ~180ms cubic ease-out, 5-15ms staggered
// per-character birth timestamps, zero translate/bounce/scale, zero blinking
// cursor, zero full-window revSig rebuilds, and seamless zero-jump handoff to
// static markdown.View once the final character reaches alpha == 1).

const (
	wbRevealFadeDuration = 180 * time.Millisecond // single-character cubic ease-out fade duration (150-200ms)
	wbRevealStaggerBase  = 10 * time.Millisecond  // default per-character stagger spacing (5-15ms)
	wbRevealStaggerMin   = 5 * time.Millisecond   // minimum stagger spacing between adjacent chars / micro-batches
	wbRevealMaxBacklog   = 120 * time.Millisecond // cap forward birth schedule so fast bursts never lag behind
	wbRevealAlphaLevels  = 64                     // 64 opacity quantization levels for silky 120Hz span coalescing
)

// wbEaseOutCubic evaluates cubic ease-out 1 - (1 - t)^3 clamped to [0, 1].
// Strictly monotonic, zero overshoot, zero bounce.
func wbEaseOutCubic(t float32) float32 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	u := 1 - t
	return 1 - u*u*u
}

// wbRevealMark records that source bytes starting at byteOff begin fading in
// from alpha=0 -> 1 at timestamp bornAt.
type wbRevealMark struct {
	byteOff int
	bornAt  time.Time
}

// wbStaggerReveal assigns overlapping staggered birth timestamps to newly
// streamed UTF-8 runes so the tail of an active Workbench response forms a
// continuous left-to-right opacity gradient without any layout jitter.
type wbStaggerReveal struct {
	enabled    bool
	trackedLen int
	lastSrc    string
	lastBornAt time.Time
	marks      []wbRevealMark
}

func newWbStaggerReveal(enabled bool) *wbStaggerReveal {
	return &wbStaggerReveal{enabled: enabled}
}

// Ingest processes newly arrived text at timestamp now, assigning staggered
// birth times (5-15ms apart per character or small micro-batch) to appended
// runes so adjacent characters overlap smoothly across the 180ms fade window.
func (r *wbStaggerReveal) Ingest(src string, now time.Time) {
	if r == nil {
		return
	}
	if !r.enabled {
		r.trackedLen = len(src)
		r.lastSrc = src
		r.marks = r.marks[:0]
		return
	}
	// Non-prefix edit or reset: settle existing text immediately so edits never flicker.
	if len(src) < r.trackedLen || (r.trackedLen > 0 && !strings.HasPrefix(src, r.lastSrc[:r.trackedLen])) {
		r.trackedLen = len(src)
		r.lastSrc = src
		r.marks = r.marks[:0]
		r.lastBornAt = now
		return
	}
	if len(src) == r.trackedLen {
		return
	}

	// Collect UTF-8 rune offsets in the appended slice; newlines do not consume stagger delay.
	type runePos struct {
		off     int
		newline bool
	}
	newRunes := make([]runePos, 0, len(src)-r.trackedLen)
	visCount := 0
	for off := r.trackedLen; off < len(src); {
		ru, sz := utf8.DecodeRuneInString(src[off:])
		if sz <= 0 {
			break
		}
		isNL := ru == '\n' || ru == '\r'
		newRunes = append(newRunes, runePos{off: off, newline: isNL})
		if !isNL {
			visCount++
		}
		off += sz
	}

	r.trackedLen = len(src)
	r.lastSrc = src

	if visCount == 0 {
		return
	}

	// Compute remaining forward schedule budget so rapid LLM bursts never pile up lag.
	var lag time.Duration
	if !r.lastBornAt.IsZero() && r.lastBornAt.After(now) {
		lag = r.lastBornAt.Sub(now)
	}
	avail := wbRevealMaxBacklog - lag
	if avail < 30*time.Millisecond {
		avail = 30 * time.Millisecond
	}

	batchSize := 1
	step := wbRevealStaggerBase
	if visCount > 1 {
		if time.Duration(visCount)*wbRevealStaggerBase <= avail {
			step = wbRevealStaggerBase
		} else if time.Duration(visCount)*wbRevealStaggerMin <= avail {
			step = avail / time.Duration(visCount)
		} else {
			maxSteps := max(1, int(avail/wbRevealStaggerMin))
			batchSize = (visCount + maxSteps - 1) / maxSteps
			groups := (visCount + batchSize - 1) / batchSize
			if groups > 1 {
				step = avail / time.Duration(groups)
			}
			if step < wbRevealStaggerMin {
				step = wbRevealStaggerMin
			} else if step > wbRevealStaggerBase {
				step = wbRevealStaggerBase
			}
		}
	}

	// First rune of a fresh chunk begins immediately at now; rapid back-to-back
	// chunks chain seamlessly onto the previous tail without stepping backward.
	startTime := now
	if !r.lastBornAt.IsZero() && now.Sub(r.lastBornAt) < step {
		startTime = r.lastBornAt.Add(step)
		maxStart := now.Add(wbRevealMaxBacklog - step)
		if startTime.After(maxStart) {
			startTime = maxStart
		}
	}

	visIdx := 0
	for _, rp := range newRunes {
		groupIdx := visIdx / batchSize
		born := startTime.Add(time.Duration(groupIdx) * step)
		if len(r.marks) == 0 || !r.marks[len(r.marks)-1].bornAt.Equal(born) {
			r.marks = append(r.marks, wbRevealMark{byteOff: rp.off, bornAt: born})
		}
		if !rp.newline {
			visIdx++
			if born.After(r.lastBornAt) {
				r.lastBornAt = born
			}
		}
	}
}

// Prune drops marks whose 180ms ease-out fade has completely reached alpha == 1,
// keeping memory O(active fading tail) even on very long multi-thousand-word replies.
func (r *wbStaggerReveal) Prune(now time.Time) {
	if r == nil || len(r.marks) == 0 {
		return
	}
	k := 0
	for k < len(r.marks) && now.Sub(r.marks[k].bornAt) >= wbRevealFadeDuration {
		k++
	}
	if k > 0 {
		r.marks = append(r.marks[:0], r.marks[k:]...)
	}
}

// IsFading reports whether any tracked character still has alpha < 1 at now.
func (r *wbStaggerReveal) IsFading(now time.Time) bool {
	if r == nil || !r.enabled || len(r.marks) == 0 {
		return false
	}
	last := r.marks[len(r.marks)-1]
	return now.Sub(last.bornAt) < wbRevealFadeDuration
}

// FirstFadingOffset returns the lowest source byte offset that still has alpha < 1
// at now, or math.MaxInt when all characters have completely faded in.
func (r *wbStaggerReveal) FirstFadingOffset(now time.Time) int {
	if r == nil || !r.enabled || len(r.marks) == 0 {
		return math.MaxInt
	}
	for _, m := range r.marks {
		if now.Sub(m.bornAt) < wbRevealFadeDuration {
			return m.byteOff
		}
	}
	return math.MaxInt
}

// BlockHasFading reports whether a Markdown block spanning [blockStart, blockEnd)
// overlaps the currently fading tail at timestamp now.
func (r *wbStaggerReveal) BlockHasFading(blockStart, blockEnd int, now time.Time) bool {
	if r == nil || !r.enabled || len(r.marks) == 0 {
		return false
	}
	return blockEnd > r.FirstFadingOffset(now)
}

// AlphaAt returns the quantized cubic ease-out opacity [0, 1] for the character
// at source byte offset byteOff at timestamp now.
func (r *wbStaggerReveal) AlphaAt(byteOff int, now time.Time) float32 {
	if r == nil || !r.enabled || len(r.marks) == 0 {
		return 1
	}
	if byteOff < r.marks[0].byteOff {
		return 1
	}
	lo, hi := 0, len(r.marks)
	for lo < hi {
		mid := (lo + hi) / 2
		if r.marks[mid].byteOff <= byteOff {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	age := now.Sub(r.marks[lo-1].bornAt)
	if age <= 0 {
		return 0
	}
	if age >= wbRevealFadeDuration {
		return 1
	}
	raw := wbEaseOutCubic(float32(age) / float32(wbRevealFadeDuration))
	q := float32(math.Round(float64(raw)*wbRevealAlphaLevels)) / wbRevealAlphaLevels
	if q < 0 {
		return 0
	}
	if q > 1 {
		return 1
	}
	return q
}

// ensureWbReveal returns the persistent per-message staggered reveal tracker,
// pruning stale settled entries on long sessions.
func (st *streamAnimState) ensureWbReveal(msgID int, enabled bool) *wbStaggerReveal {
	if st.wbReveals == nil {
		st.wbReveals = map[int]*wbStaggerReveal{}
	}
	if rev, ok := st.wbReveals[msgID]; ok && rev != nil {
		rev.enabled = enabled
		return rev
	}
	if len(st.wbReveals) > 64 {
		cutoff := msgID - 32
		for id := range st.wbReveals {
			if id < cutoff {
				delete(st.wbReveals, id)
			}
		}
	}
	rev := newWbStaggerReveal(enabled)
	st.wbReveals[msgID] = rev
	return rev
}

// hasActiveWbReveal reports whether msgID still has tail characters actively
// fading in at now (used so TurnDone finishes its remaining ~180ms tail fade
// cleanly instead of snapping to alpha == 1).
func (st *streamAnimState) hasActiveWbReveal(msgID int, now time.Time) bool {
	if st == nil || st.wbReveals == nil {
		return false
	}
	rev, ok := st.wbReveals[msgID]
	if !ok || rev == nil {
		return false
	}
	rev.Prune(now)
	if !rev.IsFading(now) {
		delete(st.wbReveals, msgID)
		return false
	}
	return true
}

// wbResolveMarkdownTheme resolves custom *markdown.Theme fields over MyGo's
// markdown.DefaultTheme(c.Theme()) using the exact same fallback rules as
// markdown.View so streaming blocks and settled static Markdown match 1:1.
func wbResolveMarkdownTheme(custom *markdown.Theme, winTheme *ui.Theme) markdown.Theme {
	def := markdown.DefaultTheme(winTheme)
	if custom == nil {
		out := *def
		if out.InlineCodeSize == 0 {
			out.InlineCodeSize = out.CodeSize
		}
		return out
	}
	out := *custom
	fillF := func(v *float32, d float32) {
		if *v == 0 {
			*v = d
		}
	}
	fillC := func(v *style.Color, d style.Color) {
		if !v.IsSet() {
			*v = d
		}
	}
	fillS := func(v *string, d string) {
		if *v == "" {
			*v = d
		}
	}
	fillF(&out.FontSize, def.FontSize)
	fillS(&out.Font, def.Font)
	fillS(&out.CodeFont, def.CodeFont)
	fillF(&out.LineHeight, def.LineHeight)
	fillF(&out.CodeLineHeight, def.CodeLineHeight)
	fillC(&out.Text, def.Text)
	fillC(&out.Muted, def.Muted)
	fillC(&out.Link, def.Link)
	fillC(&out.Strong, out.Text)
	if out.StrongWeight == 0 {
		out.StrongWeight = def.StrongWeight
	}
	fillC(&out.Code, out.Text)
	fillC(&out.CodeBackground, def.CodeBackground)
	fillF(&out.CodeSize, def.CodeSize)
	fillF(&out.InlineCodeSize, out.CodeSize)
	fillF(&out.BlockSpacing, def.BlockSpacing)
	fillF(&out.ItemSpacing, def.ItemSpacing)
	for i := range out.Headings {
		h, d := &out.Headings[i], def.Headings[i]
		fillF(&h.Size, d.Size)
		if h.Weight == 0 {
			h.Weight = d.Weight
		}
		if i == 5 {
			fillC(&h.Color, out.Muted)
		} else {
			fillC(&h.Color, out.Text)
		}
		fillF(&h.Top, d.Top)
		fillF(&h.Bottom, d.Bottom)
	}
	fillF(&out.ListIndent, def.ListIndent)
	fillC(&out.QuoteBar, def.QuoteBar)
	fillC(&out.QuoteText, out.Muted)
	fillF(&out.QuoteBarWidth, def.QuoteBarWidth)
	fillC(&out.Rule, def.Rule)
	fillC(&out.CodeBlockBackground, def.CodeBlockBackground)
	fillC(&out.CodeBlockBorder, def.CodeBlockBorder)
	fillF(&out.CodeBlockRadius, def.CodeBlockRadius)
	fillF(&out.CodeBlockPadding, def.CodeBlockPadding)
	if out.CodeColors == nil {
		out.CodeColors = def.CodeColors
	}
	fillC(&out.Mark, def.Mark)
	return out
}

type wbInlineRunStyle struct {
	color   style.Color
	bg      style.Color
	weight  style.Weight
	size    float32
	font    string
	italic  bool
	strike  bool
	code    bool
	inLink  bool
}

type wbInlineRun struct {
	text  string
	start int
	end   int
	exact bool
	st    wbInlineRunStyle
}

// wbExtractInlineRuns flattens parser.Document inlines of block i into an
// immutable slice of styled text runs carrying exact source byte offsets.
func wbExtractInlineRuns(inlines []parser.Inline, th *markdown.Theme, base wbInlineRunStyle, baseSize float32) ([]wbInlineRun, bool) {
	runs := make([]wbInlineRun, 0, len(inlines))
	hasImage := false
	var walk func(from, to int, cur wbInlineRunStyle)
	walk = func(from, to int, cur wbInlineRunStyle) {
		for k := from; k < to; {
			in := inlines[k]
			switch in.Kind {
			case parser.Text:
				if in.Text != "" {
					exact := in.End-in.Start == len(in.Text)
					runs = append(runs, wbInlineRun{
						text: in.Text, start: in.Start, end: in.End, exact: exact, st: cur,
					})
				}
			case parser.SoftBreak:
				runs = append(runs, wbInlineRun{text: " ", start: in.Start, end: in.End, exact: false, st: cur})
			case parser.LineBreak:
				runs = append(runs, wbInlineRun{text: "\n", start: in.Start, end: in.End, exact: false, st: cur})
			case parser.Code:
				cs := cur
				cs.code = true
				cs.font = th.CodeFont
				sz := cur.size
				if sz == 0 {
					sz = baseSize
				}
				cs.size = sz * th.InlineCodeSize
				cs.bg = th.CodeBackground
				if !cs.inLink {
					cs.color = th.Code
				}
				start := in.Start
				if in.End-in.Start >= len(in.Text)+2 {
					start = in.Start + 1
				}
				runs = append(runs, wbInlineRun{
					text: in.Text, start: start, end: in.End, exact: start+len(in.Text) <= in.End, st: cs,
				})
			case parser.Emphasis:
				ns := cur
				ns.italic = true
				walk(k+1, in.Next, ns)
			case parser.Strong:
				ns := cur
				ns.weight = th.StrongWeight
				if !ns.inLink && th.Strong.IsSet() {
					ns.color = th.Strong
				}
				walk(k+1, in.Next, ns)
			case parser.Strikethrough:
				ns := cur
				ns.strike = true
				walk(k+1, in.Next, ns)
			case parser.Link:
				ns := cur
				ns.inLink = true
				ns.color = th.Link
				if th.LinkWeight > ns.weight {
					ns.weight = th.LinkWeight
				}
				walk(k+1, in.Next, ns)
			case parser.Image:
				hasImage = true
				walk(k+1, in.Next, cur)
			case parser.HTML, parser.Math, parser.Mention, parser.Reference, parser.FootnoteRef:
				if in.Text != "" {
					runs = append(runs, wbInlineRun{
						text: in.Text, start: in.Start, end: in.End, exact: in.End-in.Start == len(in.Text), st: cur,
					})
				}
			}
			k = in.Next
		}
	}
	walk(0, len(inlines), base)
	return runs, hasImage
}

func wbMakeRunSpan(text string, st wbInlineRunStyle, fallbackColor style.Color, alpha float32) ui.Span {
	col := st.color
	if !col.IsSet() {
		col = fallbackColor
	}
	bg := st.bg
	if alpha < 1 {
		col = col.Alpha(alpha)
		if bg.IsSet() {
			bg = bg.Alpha(alpha)
		}
	}
	var attrs []style.Attr
	if st.weight != 0 {
		attrs = append(attrs, style.FontWeight(st.weight))
	}
	if st.italic {
		attrs = append(attrs, style.Italic(true))
	}
	if st.strike {
		attrs = append(attrs, style.Strikethrough(true))
	}
	if st.size != 0 {
		attrs = append(attrs, style.FontSize(st.size))
	}
	if st.font != "" {
		attrs = append(attrs, style.Font(st.font))
	}
	if bg.IsSet() {
		attrs = append(attrs, style.Background(bg))
	}
	if col.IsSet() {
		attrs = append(attrs, style.TextColor(col))
	}
	return ui.Span{Text: text, Style: style.Of(attrs...)}
}

// wbBuildStaggeredSpans turns a block's inline runs into []ui.Span with smooth
// per-character staggered opacity at timestamp now. Settled runs coalesce into
// a single span with alpha=1; fading tail runes split only where quantized alpha
// changes so layout/kerning stays identical to static Markdown.
func wbBuildStaggeredSpans(runs []wbInlineRun, reveal *wbStaggerReveal, fallbackColor style.Color, now time.Time) []ui.Span {
	if len(runs) == 0 {
		return nil
	}
	firstFading := math.MaxInt
	if reveal != nil {
		firstFading = reveal.FirstFadingOffset(now)
	}
	spans := make([]ui.Span, 0, len(runs)+12)
	for _, run := range runs {
		if run.text == "" {
			continue
		}
		if reveal == nil || !reveal.enabled || run.end <= firstFading {
			spans = append(spans, wbMakeRunSpan(run.text, run.st, fallbackColor, 1))
			continue
		}
		if !run.exact {
			a := reveal.AlphaAt(run.start, now)
			spans = append(spans, wbMakeRunSpan(run.text, run.st, fallbackColor, a))
			continue
		}
		// Walk UTF-8 runes, coalescing contiguous runes that share the same quantized alpha.
		text := run.text
		src := run.start
		segStart := 0
		curAlpha := reveal.AlphaAt(src, now)
		for pos := 0; pos < len(text); {
			_, sz := utf8.DecodeRuneInString(text[pos:])
			if sz <= 0 {
				break
			}
			a := reveal.AlphaAt(src+pos, now)
			if a != curAlpha {
				if pos > segStart {
					spans = append(spans, wbMakeRunSpan(text[segStart:pos], run.st, fallbackColor, curAlpha))
				}
				segStart = pos
				curAlpha = a
			}
			pos += sz
		}
		if segStart < len(text) {
			spans = append(spans, wbMakeRunSpan(text[segStart:], run.st, fallbackColor, curAlpha))
		}
	}
	return spans
}

type wbCodeLineSnap struct {
	text     string
	srcStart int
	toks     []syntax.Token
}

// wbBuildCodeBlockSpans builds syntax-highlighted []ui.Span for a streaming
// code block with per-character staggered opacity at timestamp now.
func wbBuildCodeBlockSpans(lines []wbCodeLineSnap, cc *markdown.CodeColors, reveal *wbStaggerReveal, now time.Time) []ui.Span {
	if len(lines) == 0 {
		return []ui.Span{{Text: " "}}
	}
	firstFading := math.MaxInt
	if reveal != nil {
		firstFading = reveal.FirstFadingOffset(now)
	}
	baseColor := style.Palette.Text
	if cc != nil && cc.Text.IsSet() {
		baseColor = cc.Text
	}
	spans := make([]ui.Span, 0, len(lines)*3+12)
	emitSeg := func(seg string, srcOff int, col style.Color, bold, italic bool) {
		if seg == "" {
			return
		}
		st := wbInlineRunStyle{color: col, italic: italic}
		if bold {
			st.weight = style.Semibold
		}
		if reveal == nil || !reveal.enabled || srcOff+len(seg) <= firstFading {
			spans = append(spans, wbMakeRunSpan(seg, st, baseColor, 1))
			return
		}
		segStart := 0
		curAlpha := reveal.AlphaAt(srcOff, now)
		for pos := 0; pos < len(seg); {
			_, sz := utf8.DecodeRuneInString(seg[pos:])
			if sz <= 0 {
				break
			}
			a := reveal.AlphaAt(srcOff+pos, now)
			if a != curAlpha {
				if pos > segStart {
					spans = append(spans, wbMakeRunSpan(seg[segStart:pos], st, baseColor, curAlpha))
				}
				segStart = pos
				curAlpha = a
			}
			pos += sz
		}
		if segStart < len(seg) {
			spans = append(spans, wbMakeRunSpan(seg[segStart:], st, baseColor, curAlpha))
		}
	}
	for idx, ln := range lines {
		if idx > 0 {
			spans = append(spans, ui.Span{Text: "\n"})
		}
		pos := 0
		for _, tok := range ln.toks {
			end := min(tok.End, len(ln.text))
			if end > pos {
				col := baseColor
				var bold, italic bool
				if cc != nil {
					if tc := cc.Tokens[tok.Kind].Color; tc.IsSet() {
						col = tc
					}
					bold = cc.Tokens[tok.Kind].Bold
					italic = cc.Tokens[tok.Kind].Italic
				}
				emitSeg(ln.text[pos:end], ln.srcStart+pos, col, bold, italic)
			}
			if end > pos {
				pos = end
			}
		}
		if pos < len(ln.text) {
			emitSeg(ln.text[pos:], ln.srcStart+pos, baseColor, false, false)
		}
	}
	if len(spans) == 0 {
		return []ui.Span{{Text: " "}}
	}
	return spans
}

// wbRenderAgentBody renders a Workbench assistant message using per-character
// 180ms cubic ease-out staggered fade-in while streaming (on live windows) and
// hands off seamlessly to static markdown.View once all characters reach alpha=1.
// In headless ui.Tester runs (s.panel == nil) it renders immediately with 0
// timers, 0 OnFrame loops, and 0 revSig rebuilds.
func (s *Shell) wbRenderAgentBody(m *message) (*msgStreamSigs, ui.Reader[bool]) {
	return s.wbRenderAgentBodyWithFade(m, s.panel != nil)
}

func (s *Shell) wbRenderAgentBodyWithFade(m *message, enableFade bool) (*msgStreamSigs, ui.Reader[bool]) {
	c := ui.Current()
	now := c.Now()
	staticOpts := s.wbMarkdownOpts()
	st := streamExt(s)

	if m.done && (!enableFade || !st.hasActiveWbReveal(m.id, now)) {
		markdown.View(m.text, staticOpts)
		return nil, nil
	}

	sigs := st.ensureMsgSigs(m)
	if sigs.text.Peek() != m.text || sigs.done.Peek() != m.done {
		sigs = &msgStreamSigs{
			text: ui.NewSignal(m.text),
			done: ui.NewSignal(m.done),
		}
		st.msgSigs[m.id] = sigs
	}

	reveal := st.ensureWbReveal(m.id, enableFade)
	reveal.Ingest(sigs.text.Peek(), now)

	// Headless / no-fade path: pure reactive markdown.Stream (AtOnce, Fade=-1),
	// zero ui.OnFrame loops and zero idle timers.
	if !enableFade {
		streamOpts := *staticOpts
		streamOpts.Reveal = &markdown.Reveal{Unit: markdown.AtOnce, Fade: -1}
		md := markdown.Stream(sigs.text, sigs.done, &streamOpts)
		return sigs, md.Revealed()
	}

	resolvedTh := wbResolveMarkdownTheme(staticOpts.Theme, c.Theme())
	frameSig := ui.NewSignal(0)
	settledSig := ui.NewSignal(sigs.done.Peek() && !reveal.IsFading(now))
	revealedSig := ui.NewSignal(!reveal.IsFading(now))

	var frameLoop *ui.FrameLoop
	frameLoop = ui.OnFrame(func(f ui.Frame) bool {
		reveal.Prune(f.Now)
		fading := reveal.IsFading(f.Now)
		frameSig.Set(frameSig.Peek() + 1)
		if !fading {
			revealedSig.Set(true)
			if sigs.done.Peek() {
				delete(st.wbReveals, m.id)
				settledSig.Set(true)
			}
			return false
		}
		revealedSig.Set(false)
		return true
	})
	if !reveal.IsFading(now) {
		frameLoop.Stop()
	}

	// React to incremental text/done updates with ZERO full-window revSig rebuilds.
	ui.Watch(func() struct {
		txt  string
		done bool
	} {
		return struct {
			txt  string
			done bool
		}{sigs.text.Get(), sigs.done.Get()}
	}, func(cur, _ struct {
		txt  string
		done bool
	}) {
		tNow := c.Now()
		reveal.Ingest(cur.txt, tNow)
		reveal.Prune(tNow)
		fading := reveal.IsFading(tNow)
		revealedSig.Set(!fading)
		if fading {
			if settledSig.Peek() {
				settledSig.Set(false)
			}
			frameLoop.Start()
		} else if cur.done {
			delete(st.wbReveals, m.id)
			settledSig.Set(true)
		}
	})

	streamOpts := *staticOpts
	streamOpts.Reveal = &markdown.Reveal{Unit: markdown.AtOnce, Fade: -1}
	streamOpts.Block = func(d *parser.Document, i int) bool {
		b := d.Block(i)
		tNow := c.Now()
		reveal.Ingest(d.Source(), tNow)
		if !reveal.BlockHasFading(b.Start, b.End, tNow) {
			return false
		}
		switch b.Kind {
		case parser.Paragraph:
			baseColor := resolvedTh.Text
			for p := b.Parent; p > 0; p = d.Block(p).Parent {
				pb := d.Block(p)
				if pb.Kind == parser.Quote && pb.Alert == parser.NoAlert {
					baseColor = resolvedTh.QuoteText
					break
				}
			}
			runs, hasImage := wbExtractInlineRuns(d.Inlines(i), &resolvedTh, wbInlineRunStyle{color: baseColor}, resolvedTh.FontSize)
			if hasImage || len(runs) == 0 {
				return false
			}
			bStart, bEnd := b.Start, b.End
			ui.Spans(func() []ui.Span {
				fnNow := c.Now()
				if reveal.BlockHasFading(bStart, bEnd, fnNow) {
					_ = frameSig.Get()
				}
				return wbBuildStaggeredSpans(runs, reveal, baseColor, fnNow)
			})
			return true

		case parser.Heading:
			lvl := max(1, min(6, b.Level))
			h := resolvedTh.Headings[lvl-1]
			hSize := h.Size * resolvedTh.FontSize
			base := wbInlineRunStyle{color: h.Color, weight: h.Weight, size: hSize}
			runs, hasImage := wbExtractInlineRuns(d.Inlines(i), &resolvedTh, base, hSize)
			if hasImage || len(runs) == 0 {
				return false
			}
			bStart, bEnd := b.Start, b.End
			hStyle := style.Of(style.FontSize(hSize), style.FontWeight(h.Weight), style.TextColor(h.Color))
			renderHeading := func() {
				ui.Spans(func() []ui.Span {
					fnNow := c.Now()
					if reveal.BlockHasFading(bStart, bEnd, fnNow) {
						_ = frameSig.Get()
					}
					return wbBuildStaggeredSpans(runs, reveal, h.Color, fnNow)
				}).Style(hStyle).Role(ui.RoleHeading).Level(lvl)
			}
			if !h.Rule {
				renderHeading()
				return true
			}
			ui.Column().Style(style.Gap(0.3 * resolvedTh.FontSize)).Children(func() {
				renderHeading()
				ui.Box().Style(style.Height(1), style.Background(resolvedTh.Rule))
			})
			return true

		case parser.CodeBlock:
			lang := b.Language()
			nLines := d.LineCount(i)
			lines := make([]wbCodeLineSnap, 0, nLines)
			var tok syntax.Tokenizer
			if lang != "" {
				if l := syntax.LanguageNamed(lang); l != nil {
					tok = l.Tokenizer
				}
			}
			var state uint64
			for l := range nLines {
				lineStr, srcStart := d.Line(i, l)
				var toks []syntax.Token
				if tok != nil {
					toks, state = tok.Tokenize(lineStr, state, nil)
				}
				lines = append(lines, wbCodeLineSnap{text: lineStr, srcStart: srcStart, toks: toks})
			}
			bStart, bEnd := b.Start, b.End
			em := func(v float32) float32 { return v * resolvedTh.FontSize }
			pad := em(resolvedTh.CodeBlockPadding)
			wrapCode := streamOpts.WrapCode
			ui.Column().Style(
				style.Background(resolvedTh.CodeBlockBackground),
				style.BorderWidth(1),
				style.BorderColor(resolvedTh.CodeBlockBorder),
				style.Radius(resolvedTh.CodeBlockRadius),
				style.Overflow(style.Clip),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Padding(em(0.35), em(0.4), 0, pad)).Children(func() {
					ui.Text(lang).Style(style.FontSize(em(0.8)), style.TextColor(resolvedTh.Muted)).Unselectable()
					ui.Spacer()
				})
				outerStyle := style.Of(
					style.Font(resolvedTh.CodeFont),
					style.FontSize(em(resolvedTh.CodeSize)),
					style.LineHeight(resolvedTh.CodeLineHeight),
					style.TabSize(4),
				)
				if !wrapCode {
					outerStyle = style.Of(outerStyle, style.Overflow(style.ScrollX))
				}
				ui.Column().Style(outerStyle).Children(func() {
					innerStyle := style.Padding(em(0.25), pad, pad, pad)
					if !wrapCode {
						innerStyle = style.Of(innerStyle, style.NoShrink(true), style.Align(style.Start))
					}
					ui.Column().Style(innerStyle).Children(func() {
						ui.Spans(func() []ui.Span {
							fnNow := c.Now()
							if reveal.BlockHasFading(bStart, bEnd, fnNow) {
								_ = frameSig.Get()
							}
							return wbBuildCodeBlockSpans(lines, resolvedTh.CodeColors, reveal, fnNow)
						}).Style(style.NoWrap(!wrapCode))
					})
				})
			})
			return true
		}
		return false
	}

	ui.Show(func() bool { return !settledSig.Get() }, func() {
		markdown.Stream(sigs.text, sigs.done, &streamOpts)
	})
	ui.Show(func() bool { return settledSig.Get() }, func() {
		markdown.View(sigs.text, staticOpts)
	})
	return sigs, revealedSig
}

// ==================== WORKBENCH CONTINUOUS rAF SMOOTH AUTO-SCROLL ====================
//
// Frame-rate independent exponential-damping interpolation (1 - exp(-lambda * dt))
// driven by MyGo's native ui.OnFrame (requestAnimationFrame equivalent).
// Eliminates per-line scroll jumps, instant bottom snaps, and repeated discrete
// scroll animation restarts; yields immediately on any user upward scroll.

const (
	wbScrollDecayLambda        = 12.0 // s^-1 (~83ms time constant: smooth, zero overshoot, velocity adapts to output speed)
	wbScrollSnapEpsilon        = 0.5  // DIPs convergence threshold to snap and stop rAF loop (0 idle frames)
	wbScrollMaxStepDT          = 0.05 // 50ms dt cap prevents leaps after hidden/stalled frames
	wbScrollUserUpDelta        = 3.0  // upward offset delta (DIPs) indicating user upward scroll/drag
	wbScrollUserUpDist         = 28.0 // distance from bottom (DIPs) beyond which upward scroll pauses auto-follow
	wbScrollReEngageBottomDist = 20.0 // distance from bottom (DIPs) within which scrolling back down re-arms auto-follow
)

type wbSmoothScroller struct {
	following    bool
	targetY      float32
	currentY     float32
	lastWrittenY float32
	hasWritten   bool
	active       bool
}

func newWbSmoothScroller() *wbSmoothScroller {
	return &wbSmoothScroller{following: true}
}

func (sc *wbSmoothScroller) Reset(following bool, y float32) {
	if sc == nil {
		return
	}
	sc.following = following
	sc.targetY = y
	sc.currentY = y
	sc.lastWrittenY = y
	sc.hasWritten = false
	sc.active = false
}

func (sc *wbSmoothScroller) Pause() {
	if sc == nil {
		return
	}
	sc.following = false
	sc.active = false
	sc.hasWritten = false
}

func (sc *wbSmoothScroller) ReEngage(curY, targetY float32) {
	if sc == nil {
		return
	}
	if targetY < 0 {
		targetY = 0
	}
	sc.following = true
	sc.currentY = curY
	sc.targetY = targetY
	sc.hasWritten = false
	sc.active = math.Abs(float64(targetY-curY)) > wbScrollSnapEpsilon
}

// OnUserWheel reacts immediately to touchpad/wheel input over the scroll area.
// Any upward scroll (dy < -0.5) immediately pauses auto-follow.
func (sc *wbSmoothScroller) OnUserWheel(dy float32) bool {
	if sc == nil {
		return false
	}
	if dy < -0.5 {
		sc.Pause()
		return true
	}
	return false
}

// ObservePosition tracks observed ScrollState Y/MaxY (covering scrollbar drags,
// keyboard PageUp/ArrowUp, and programmatic upward jumps) and yields auto-follow
// immediately whenever the user scrolls upward away from the bottom.
func (sc *wbSmoothScroller) ObservePosition(y, maxY, prevObservedY float32) (paused bool) {
	if sc == nil {
		return false
	}
	if maxY <= 0 {
		sc.following = true
		sc.active = false
		sc.currentY = 0
		sc.targetY = 0
		sc.hasWritten = false
		return false
	}
	dist := maxY - y
	movedUpFromObs := y < prevObservedY-wbScrollUserUpDelta
	if sc.following && movedUpFromObs && dist > wbScrollUserUpDist {
		sc.Pause()
		sc.currentY = y
		return true
	}
	if !sc.following && dist <= wbScrollReEngageBottomDist {
		sc.following = true
	}
	sc.currentY = y
	return false
}

// SetTarget updates the bottom scroll target as content grows and reports
// whether the continuous rAF interpolation loop should run.
func (sc *wbSmoothScroller) SetTarget(targetY float32) bool {
	if sc == nil {
		return false
	}
	if targetY < 0 {
		targetY = 0
	}
	sc.targetY = targetY
	if !sc.following {
		sc.active = false
		return false
	}
	if math.Abs(float64(sc.targetY-sc.currentY)) <= wbScrollSnapEpsilon {
		sc.active = false
		return false
	}
	sc.active = true
	return true
}

// Step advances one rAF frame toward targetY using frame-rate independent
// exponential damping: next = cur + (target - cur) * (1 - exp(-lambda * dt)).
// Strictly monotonic with zero overshoot and automatic convergence stop.
func (sc *wbSmoothScroller) Step(observedY, maxY float32, dt time.Duration) (nextY float32, apply bool, keepGoing bool) {
	if sc == nil || !sc.following || !sc.active {
		return observedY, false, false
	}
	if maxY > 0 && sc.hasWritten && observedY < sc.lastWrittenY-wbScrollUserUpDelta && (maxY-observedY) > wbScrollUserUpDist {
		sc.Pause()
		sc.currentY = observedY
		return observedY, false, false
	}

	cur := observedY
	if sc.hasWritten && math.Abs(float64(observedY-sc.lastWrittenY)) <= 1.0 {
		cur = sc.currentY
	}
	target := sc.targetY
	if maxY > 0 && maxY > target {
		target = maxY
	}
	gap := target - cur
	if math.Abs(float64(gap)) <= wbScrollSnapEpsilon {
		sc.currentY = target
		sc.lastWrittenY = target
		sc.hasWritten = true
		sc.active = false
		return target, true, false
	}

	dtSec := dt.Seconds()
	if dtSec <= 0 {
		dtSec = 1.0 / 120.0
	}
	if dtSec > wbScrollMaxStepDT {
		dtSec = wbScrollMaxStepDT
	}
	alpha := float32(1.0 - math.Exp(-wbScrollDecayLambda*dtSec))
	next := cur + gap*alpha
	if gap > 0 && next > target {
		next = target
	} else if gap < 0 && next < target {
		next = target
	}

	sc.currentY = next
	sc.lastWrittenY = next
	sc.hasWritten = true
	if math.Abs(float64(target-next)) <= wbScrollSnapEpsilon {
		sc.currentY = target
		sc.lastWrittenY = target
		sc.active = false
		return target, true, false
	}
	return next, true, true
}
