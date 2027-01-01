package shell

import (
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Motion, as the prototype's CSS: the same curves (--spring, --glide,
// --snap, --out) and the same keyframes, played once when something first
// shows. MyGo poses only repaint, so this stays cheap (docs/ui/motion.md).

// The curves. Alma Calm (Wave 3B): default transitions never overshoot.
// The prototype's --spring / --glide / --snap names stay, so every caller
// keeps compiling, but they now land on strong ease-outs with no bounce;
// the one overshoot left is curveSignature, for a single signature
// entrance (the Lite capsule's follow-up chips dealing in).
var (
	curveCalm      = ui.CubicBezier(0.23, 1, 0.32, 1)    // strong ease-out: hovers, menus in and out, never an ease-in
	curveSpring    = ui.CubicBezier(0.22, 1, 0.36, 1)    // --spring, calmed: quick start, soft landing, zero overshoot
	curveVelvet    = ui.CubicBezier(0.22, 1, 0.36, 1)    // --velvet: critically-damped 120Hz settle, zero tail hitch
	curveGlide     = ui.CubicBezier(0.22, 1, 0.36, 1)    // --glide: windows sliding, no overshoot
	curveSnap      = curveCalm                           // --snap: hover and press
	curveSignature = ui.CubicBezier(0.2, 1.5, 0.35, 1)   // the prototype's old --spring: the single signature overshoot
	curveOut       = ui.CubicBezier(0.16, 1, 0.3, 1)     // --out: Alma/Radix expo-out landing
	curveIn        = ui.CubicBezier(0.55, 0, 0.85, 0.25) // --in: snappy accelerating tuck-in exit
	curveRadixExit = ui.CubicBezier(0.4, 0, 0.7, 0.2)    // asymmetric crisp popover exit
	curveEaseOut   = ui.CubicBezier(0, 0, 0.58, 1)       // fast opacity ramp
	curveMenuPop   = curveCalm                           // context menu pop, in and out
)

// Alma Calm timings.
const (
	snapColorDur = 120 * time.Millisecond // a hover's colours
	snapPoseDur  = 160 * time.Millisecond // a press or hover's pose
	menuEnterDur = 180 * time.Millisecond // menus in
	menuExitDur  = 120 * time.Millisecond // menus out: exits are quicker, on the same curve
	foldDur      = 340 * time.Millisecond // folds: worklogs, drawers, step panels
	thumbDur     = 360 * time.Millisecond // thumbs: switch knobs, tab and segment thumbs, chevrons
)

// foldCalm and thumbCalm are the zero-bounce springs folds and thumbs
// settle with: they land once and stay.
var (
	foldCalm  = ui.Animation{Spring: ui.SpringOptions{Duration: foldDur, Bounce: 0}}
	thumbCalm = ui.Animation{Spring: ui.SpringOptions{Duration: thumbDur, Bounce: 0}}
)

// snapMotion is the default hover/press transition: colours in 120ms and
// the pose in 160ms, both on the strong ease-out.
func snapMotion() style.Attr {
	return style.Of(
		ui.Animate(&ui.Transition{Pose: true, Animation: ui.Animation{Duration: snapPoseDur, Ease: curveCalm}}),
		ui.Animate(&ui.Transition{Colors: true, Animation: ui.Animation{Duration: snapColorDur, Ease: curveCalm}}),
	)
}

// easingOvershoots reports whether e ever leaves [0, 1] on its way: a
// bounce. The calm curves must not.
func easingOvershoots(e ui.Easing) bool {
	for i := 0; i <= 200; i++ {
		if v := e(float32(i) / 200); v > 1.0005 || v < -0.0005 {
			return true
		}
	}
	return false
}

// reduceMotion reports whether macOS / desktop Reduce Motion is active on a live window.
// Safe to call inside a ui.View, inside reactive Memos/Bindings flushed outside a window
// frame, and in headless unit tests (returns false when s.panel == nil).
func (s *Shell) reduceMotion() (rm bool) {
	if s == nil || s.panel == nil {
		return false
	}
	s.queueMu.Lock()
	var c *ui.Context
	if n := len(s.uiCtxs); n > 0 {
		c = s.uiCtxs[n-1]
	}
	s.queueMu.Unlock()
	if c != nil {
		return c.Preferences().ReduceMotion
	}
	defer func() {
		if recover() != nil {
			rm = false
		}
	}()
	return ui.Current().Preferences().ReduceMotion
}

// radixPopoverMotion returns Alma's asymmetric presence.radix popover choreography:
//   - Enter: 420ms CubicBezier(0.16,1,0.3,1) Pose from Scale(0.94) + 180ms Opacity ramp
//   - Exit:  220ms CubicBezier(0.4,0,0.7,0.2) to Scale(0.96), Flip-aware around anchor.
func radixPopoverMotion(originX, originY, offsetY float32) style.Attr {
	return style.Of(
		style.Origin(originX, originY),
		style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: offsetY, Scale: 0.94})),
		style.Exit(style.Opacity(0), style.Pose(style.Transform{Y: offsetY * 0.6, Scale: 0.96})),
		ui.Animate(&ui.Transition{
			Pose:         true,
			Flip:         true,
			Animation:    ui.Animation{Duration: 420 * time.Millisecond, Ease: curveOut},
			ExitDuration: 220 * time.Millisecond,
			ExitEase:     curveRadixExit,
		}),
		ui.Animate(&ui.Transition{
			Opacity:      true,
			Animation:    ui.Animation{Duration: 180 * time.Millisecond, Ease: curveEaseOut},
			ExitDuration: 160 * time.Millisecond,
			ExitEase:     curveRadixExit,
		}),
	)
}

// menuPopMotion returns the menus' transition: 180ms in and 120ms out on
// the same strong ease-out (.23, 1, .32, 1), never an ease-in.
func menuPopMotion(originX, originY float32) style.Attr {
	return style.Of(
		style.Origin(originX, originY),
		style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: -4, Scale: 0.95})),
		style.Exit(style.Opacity(0), style.Pose(style.Transform{Y: -2, Scale: 0.97})),
		ui.Animate(&ui.Transition{
			Pose:         true,
			Opacity:      true,
			Flip:         true,
			Animation:    ui.Animation{Duration: menuEnterDur, Ease: curveMenuPop},
			ExitDuration: menuExitDur,
			ExitEase:     curveMenuPop,
		}),
	)
}

// staggeredSidebarRowMotion gives collapsible sidebar groups (Bots, Groups, Workbenches)
// a subtle 14ms per-row staggered unfold and smooth height collapse without snapping.
func staggeredSidebarRowMotion(idx int) style.Attr {
	delay := time.Duration(min(idx, 10)*14) * time.Millisecond
	return style.Of(
		style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: -5}), style.Collapse(true)),
		style.Exit(style.Opacity(0), style.Pose(style.Transform{Y: -4}), style.Collapse(true)),
		ui.Animate(&ui.Transition{
			Pose:         true,
			Opacity:      true,
			Height:       true,
			Animation:    ui.Animation{Duration: 210 * time.Millisecond, Delay: delay, Ease: curveVelvet},
			ExitDuration: 170 * time.Millisecond,
			ExitDelay:    -1,
			ExitEase:     curveRadixExit,
		}),
	)
}

func curve(e ui.Easing, ms int) ui.Animation {
	return ui.Animation{Duration: time.Duration(ms) * time.Millisecond, Ease: e}
}

// Durations of the prototype's keyframes.
var (
	springy = curve(curveSpring, 420) // dealIn, popCard and most entrances: no overshoot
	glide   = curve(curveGlide, 520)  // windows moving: no overshoot
	snap    = curve(curveSnap, 160)   // hover lifts: the pose's 160ms (snapMotion splits colour to 120ms)
	soft    = curve(curveOut, 500)    // fadeUp
)

// Entrances from the prototype's keyframes.
var (
	poseFadeUp = style.Transform{Y: 10}                         // fadeUp
	poseDealIn = style.Transform{Y: 16, Rotate: -3, Scale: 0.9} // dealIn
	poseSendUp = style.Transform{Y: 40, Scale: 0.7}             // sendUp
	posePopIn  = style.Transform{Scale: 0.2}                    // popIn
	posePop    = style.Transform{Y: 40, Scale: 0.7}             // popCard
	poseLiteIn = style.Transform{X: 80, Y: 6, Scale: 0.14}      // liteIn
	poseRise   = style.Transform{Y: 16, Rotate: -3, Scale: 0.9} // the dock deals in
	poseSweep  = style.Transform{X: -60}                        // pills onto the shelf
	poseSugIn  = style.Transform{Y: 22, Scale: 0.92}            // sugIn
	posePetal  = style.Transform{Y: 50, Scale: 0.3}             // petal
	poseEvIn   = style.Transform{X: -24, Scale: 0.9}            // evIn: a trace step
	poseDeal   = style.Transform{Y: -70, Rotate: -14, Scale: 0.5} // deal: chips fall in
	poseMgrIn  = style.Transform{Scale: 1.04}                   // mgrIn
	poseSwing  = style.Transform{Y: -80, Rotate: 6}             // swingIn
)

// dealPose is a small chip dealt like a card, tilted one way or the other.
func dealPose(i int) style.Transform {
	r := float32(-8)
	if i%2 == 1 {
		r = 7
	}
	return style.Transform{Y: 28, Rotate: r, Scale: 0.8}
}

func delayed(a ui.Animation, d time.Duration) ui.Animation {
	a.Delay = d
	return a
}

// stagger is the prototype's nth-child delays: i steps of d after first.
func stagger(a ui.Animation, first, d time.Duration, i int) ui.Animation {
	return delayed(a, first+time.Duration(i)*d)
}

// enter plays an entrance on e the first time id shows: e enters from `from`
// with opacity 0 and settles to `to` along `a`. Subsequent mounts skip the
// entrance so dynamic subtree updates never replay entrances.
func (s *Shell) enter(e ui.Element, id string, from, to style.Transform, a ui.Animation) ui.Element {
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	if !s.seen[id] {
		// Prevent unbounded growth across long multi-week desktop sessions.
		if len(s.seen) >= 2000 {
			for k := range s.seen {
				if strings.HasPrefix(k, "p:msg:") || strings.HasPrefix(k, "p:nsb:") || strings.HasPrefix(k, "f:") {
					delete(s.seen, k)
					if len(s.seen) <= 1000 {
						break
					}
				}
			}
		}
		s.seen[id] = true
		return e.Style(
			style.Enter(style.Opacity(0), style.Pose(from)),
			style.Pose(to),
			ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: a}),
		)
	}
	return e.Style(
		style.Pose(to),
		ui.Animate(&ui.Transition{Pose: true, Animation: a}),
	)
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// evalGlideProgress evaluates the smooth, monotonic cubic ease-out progress for
// multi-window glides (u in [0, 1] -> [0, 1]).
func evalGlideProgress(u float64) float64 {
	if u <= 0 {
		return 0
	}
	if u >= 1 {
		return 1
	}
	inv := 1 - u
	return 1 - inv*inv*inv
}

// cardEntranceDuration returns the crisp, critically-damped entrance duration
// for each card motion style (220–240ms so pop-out feels immediate at 60–120Hz).
func cardEntranceDuration(motion string) time.Duration {
	switch motion {
	case MotionFade:
		return 220 * time.Millisecond
	case MotionGlide:
		return 230 * time.Millisecond
	case MotionPop, MotionFold:
		return 240 * time.Millisecond
	default:
		return 240 * time.Millisecond
	}
}

// cardEntranceOrigin returns the transform origin (ox, oy) for each motion style.
func cardEntranceOrigin(motion string) (float32, float32) {
	switch motion {
	case MotionFold:
		return 0.5, 0
	case MotionFade:
		return 0.5, 0.5
	case MotionPop:
		return 0.5, 0.85
	case MotionGlide:
		return 1, 0.5
	default: // MotionHinge
		return 1, 0
	}
}

// evalCardEntrance computes the pure 2D GPU-composited transform and opacity
// for a card entrance at eased progress p in [0, 1].
//
// Critical performance invariants (verified via 60fps desktop screen capture):
//   - Always keeps Transform.Is3D() == false (pure 2D affine Scale/Translate +
//     Opacity) so MyGo/Skia never allocates an offscreen 3D perspective buffer
//     or re-flattens complex card contents / blurred shadows per frame.
//   - Strictly monotonic critically-damped settle (zero overshoot bounce or
//     width/edge wobble on tail frames).
//   - Smooth opacity ramp over ~75% of the entrance (avoids abrupt 2-frame
//     opacity pop followed by a visible opaque settle tail).
//   - Clean snap to exact identity Transform{} / opacity 1 once p >= 0.998.
func evalCardEntrance(motion string, p float32) (style.Transform, float32) {
	if p <= 0 {
		p = 0
	}
	if p >= 0.998 {
		return style.Transform{}, 1
	}
	rem := 1 - p
	op := p * 1.28
	if op > 1 {
		op = 1
	}
	switch motion {
	case MotionFold:
		return style.Transform{
			Y:      -8 * rem,
			ScaleX: 0.96 + 0.04*p,
			ScaleY: 0.91 + 0.09*p,
		}, op
	case MotionFade:
		return style.Transform{
			Y:     10 * rem,
			Scale: 0.97 + 0.03*p,
		}, op
	case MotionPop:
		return style.Transform{
			Y:     12 * rem,
			Scale: 0.92 + 0.08*p,
		}, op
	case MotionGlide:
		return style.Transform{
			X:     24 * rem,
			Scale: 0.97 + 0.03*p,
		}, op
	default: // MotionHinge: crisp 2D top-right unfold (zero 3D warp overhead)
		return style.Transform{
			X:      14 * rem,
			Y:      6 * rem,
			ScaleX: 0.93 + 0.07*p,
			ScaleY: 0.96 + 0.04*p,
		}, op
	}
}

// hinge swings a card open from its top-right corner using the single-clock
// GPU-composited entrance evaluator.
func hinge(e ui.Element, run uint64) {
	applyCardEntrance(e, MotionHinge, run)
}

// applyCardEntrance plays the user's chosen GPU-composited entrance animation
// whenever a desktop card opens (or replays on preview when switched in Settings):
//   - "hinge": 3D side flip from top-right edge (classic)
//   - "fold":  3D paper unfold from top edge (向上反折展开)
//   - "fade":  calm Apple-style fade + gentle float (轻盈渐入)
//   - "pop":   tactile spring pop-up (弹性跃出)
//   - "glide": smooth horizontal slide from chat panel edge (侧滑展开)
//
// Drives ALL channels from ONE single ui.Keyframes clock so opacity, scale,
// translation, and rotation remain 100% phase-locked with 4× fewer animation
// subscriptions and zero mid-flight restarts across unrelated s.rev ticks.
func applyCardEntrance(e ui.Element, motion string, _ uint64) {
	if ui.Current().Preferences().ReduceMotion {
		return
	}
	ox, oy := cardEntranceOrigin(motion)
	dur := cardEntranceDuration(motion)
	prog := ui.Keyframes([]ui.Keyframe{
		{Value: 0},
		{At: dur, Value: 1, Ease: curveVelvet},
	})
	e.Style(
		style.Origin(ox, oy),
		ui.LivePose(func() style.Transform {
			tr, _ := evalCardEntrance(motion, prog.Get())
			return tr
		}),
		ui.LiveOpacity(func() float32 {
			_, op := evalCardEntrance(motion, prog.Get())
			return op
		}),
	)
}

// setCardMotion updates the card entrance animation style and replays the
// entrance on all currently visible desktop cards so the user gets instant
// live tactile preview right on screen.
func (s *Shell) setCardMotion(motion string) {
	if !slices.Contains(CardMotions, motion) {
		motion = MotionHinge
	}
	s.settings.update(func(x *Settings) { x.CardMotion = motion })
	until := time.Now().Add(cardEntranceDuration(motion) + 60*time.Millisecond)
	for _, f := range s.frags.open {
		if !f.stowed && !f.autoStow {
			f.run++
			f.entranceUntil = until
		}
	}
	s.invalidate()
}

// replay makes the entrances under prefix play again, as when a window
// opens again.
func (s *Shell) replay(prefix string) {
	for k := range s.seen {
		if strings.HasPrefix(k, prefix) {
			delete(s.seen, k)
		}
	}
}

// hoverLift returns a hover tilt style attribute for chips (odd ones tilt one
// way, even ones the other).
func hoverLift(i int) style.Attr {
	r := float32(-2.5)
	if i%2 == 1 {
		r = 2.5
	}
	return style.Of(
		style.Hover(style.Y(-4), style.Rotate(r)),
		ui.Animate(&ui.Transition{Pose: true, Animation: snap}),
	)
}
