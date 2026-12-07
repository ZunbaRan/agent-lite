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

// The prototype's curves.
var (
	curveSpring = ui.CubicBezier(0.2, 1.5, 0.35, 1)   // --spring: a visible overshoot
	curveGlide  = ui.CubicBezier(0.22, 1.25, 0.36, 1) // --glide: windows sliding
	curveSnap   = ui.CubicBezier(0.3, 1.25, 0.4, 1)   // --snap
	curveOut    = ui.CubicBezier(0.16, 1, 0.3, 1)     // --out: a soft landing
	curveIn     = ui.CubicBezier(0.55, 0, 0.85, 0.25) // --in: snappy accelerating tuck-in exit
)

func curve(e ui.Easing, ms int) ui.Animation {
	return ui.Animation{Duration: time.Duration(ms) * time.Millisecond, Ease: e}
}

// Durations of the prototype's keyframes.
var (
	springy = curve(curveSpring, 650) // dealIn, popCard and most entrances
	glide   = curve(curveGlide, 700)  // windows moving
	snap    = curve(curveSnap, 450)   // hover lifts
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

// hinge swings a card open from its top corner in 3D, as the prototype's
// hinge keyframes (perspective 1400, rotateY -80° → 0, translateX 30 → 0).
func hinge(e ui.Element, _ uint64) {
	ry := ui.Keyframes([]ui.Keyframe{{Value: -80}, {At: 800 * time.Millisecond, Value: 0, Ease: curveSpring}})
	op := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 280 * time.Millisecond, Value: 1}})
	tx := ui.Keyframes([]ui.Keyframe{{Value: 30}, {At: 800 * time.Millisecond, Value: 0, Ease: curveSpring}})
	e.Style(
		style.Origin(1, 0),
		ui.LivePose(func() style.Transform {
			return style.Transform{Perspective: 1400, RotateY: ry.Get(), X: tx.Get()}
		}),
		ui.LiveOpacity(op),
	)
}

// applyCardEntrance plays the user's chosen GPU-composited entrance animation
// whenever a desktop card opens (or replays on preview when switched in Settings):
//   - "hinge": 3D side flip from top-right edge (classic)
//   - "fold":  3D paper unfold from top edge (向上反折展开)
//   - "fade":  calm Apple-style fade + gentle float (轻盈渐入)
//   - "pop":   tactile spring pop-up (弹性跃出)
//   - "glide": smooth horizontal slide from chat panel edge (侧滑展开)
func applyCardEntrance(e ui.Element, motion string, run uint64) {
	switch motion {
	case MotionFold:
		rx := ui.Keyframes([]ui.Keyframe{{Value: -68}, {At: 640 * time.Millisecond, Value: 0, Ease: curveSpring}})
		ty := ui.Keyframes([]ui.Keyframe{{Value: -18}, {At: 520 * time.Millisecond, Value: 0, Ease: curveOut}})
		sc := ui.Keyframes([]ui.Keyframe{{Value: 0.92}, {At: 560 * time.Millisecond, Value: 1, Ease: curveSpring}})
		op := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 220 * time.Millisecond, Value: 1, Ease: curveOut}})
		e.Style(
			style.Origin(0.5, 0),
			ui.LivePose(func() style.Transform {
				return style.Transform{Perspective: 1100, RotateX: rx.Get(), Y: ty.Get(), Scale: sc.Get()}
			}),
			ui.LiveOpacity(op),
		)
	case MotionFade:
		ty := ui.Keyframes([]ui.Keyframe{{Value: 16}, {At: 340 * time.Millisecond, Value: 0, Ease: curveOut}})
		sc := ui.Keyframes([]ui.Keyframe{{Value: 0.96}, {At: 340 * time.Millisecond, Value: 1, Ease: curveOut}})
		op := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 280 * time.Millisecond, Value: 1, Ease: curveOut}})
		e.Style(
			style.Origin(0.5, 0.5),
			ui.LivePose(func() style.Transform {
				return style.Transform{Y: ty.Get(), Scale: sc.Get()}
			}),
			ui.LiveOpacity(op),
		)
	case MotionPop:
		sc := ui.Keyframes([]ui.Keyframe{{Value: 0.74}, {At: 540 * time.Millisecond, Value: 1, Ease: curveSpring}})
		ty := ui.Keyframes([]ui.Keyframe{{Value: 28}, {At: 540 * time.Millisecond, Value: 0, Ease: curveSpring}})
		op := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 190 * time.Millisecond, Value: 1, Ease: curveOut}})
		e.Style(
			style.Origin(0.5, 0.85),
			ui.LivePose(func() style.Transform {
				return style.Transform{Y: ty.Get(), Scale: sc.Get()}
			}),
			ui.LiveOpacity(op),
		)
	case MotionGlide:
		tx := ui.Keyframes([]ui.Keyframe{{Value: 58}, {At: 420 * time.Millisecond, Value: 0, Ease: curveGlide}})
		sc := ui.Keyframes([]ui.Keyframe{{Value: 0.95}, {At: 420 * time.Millisecond, Value: 1, Ease: curveOut}})
		op := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 240 * time.Millisecond, Value: 1, Ease: curveOut}})
		e.Style(
			style.Origin(1, 0.5),
			ui.LivePose(func() style.Transform {
				return style.Transform{X: tx.Get(), Scale: sc.Get()}
			}),
			ui.LiveOpacity(op),
		)
	default:
		hinge(e, run)
	}
}

// setCardMotion updates the card entrance animation style and replays the
// entrance on all currently visible desktop cards so the user gets instant
// live tactile preview right on screen.
func (s *Shell) setCardMotion(motion string) {
	if !slices.Contains(CardMotions, motion) {
		motion = MotionHinge
	}
	s.settings.update(func(x *Settings) { x.CardMotion = motion })
	for _, f := range s.frags.open {
		if !f.stowed && !f.autoStow {
			f.run++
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
