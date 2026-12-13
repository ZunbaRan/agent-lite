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
	curveVelvet = ui.CubicBezier(0.22, 1, 0.36, 1)    // --velvet: critically-damped 120Hz settle, zero tail hitch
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

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// hinge swings a card open from its top-right corner with a crisp, critically-damped
// 120Hz settle (synchronized 380ms channels, clean identity snap to avoid tail-frame
// 3D rasterization jank).
func hinge(e ui.Element, _ uint64) {
	ry := ui.Keyframes([]ui.Keyframe{
		{Value: -36},
		{At: 240 * time.Millisecond, Value: 1.2, Ease: curveVelvet},
		{At: 380 * time.Millisecond, Value: 0, Ease: ui.EaseOut},
	})
	tx := ui.Keyframes([]ui.Keyframe{
		{Value: 20},
		{At: 380 * time.Millisecond, Value: 0, Ease: curveVelvet},
	})
	sc := ui.Keyframes([]ui.Keyframe{
		{Value: 0.94},
		{At: 240 * time.Millisecond, Value: 1.005, Ease: curveVelvet},
		{At: 380 * time.Millisecond, Value: 1, Ease: ui.EaseOut},
	})
	op := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 150 * time.Millisecond, Value: 1, Ease: curveVelvet}})
	e.Style(
		style.Origin(1, 0),
		ui.LivePose(func() style.Transform {
			vRy, vTx, vSc := ry.Get(), tx.Get(), sc.Get()
			if abs32(vRy) < 0.04 && abs32(vTx) < 0.05 && abs32(vSc-1) < 0.0005 {
				return style.Transform{}
			}
			return style.Transform{Perspective: 1400, RotateY: vRy, X: vTx, Scale: vSc}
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
//
// All modes synchronize channel durations and snap cleanly to identity Transform{}
// once within sub-pixel epsilon so the final frames never stutter on 120Hz displays.
func applyCardEntrance(e ui.Element, motion string, run uint64) {
	switch motion {
	case MotionFold:
		rx := ui.Keyframes([]ui.Keyframe{
			{Value: -34},
			{At: 230 * time.Millisecond, Value: 1.2, Ease: curveVelvet},
			{At: 360 * time.Millisecond, Value: 0, Ease: ui.EaseOut},
		})
		ty := ui.Keyframes([]ui.Keyframe{{Value: -12}, {At: 360 * time.Millisecond, Value: 0, Ease: curveVelvet}})
		sc := ui.Keyframes([]ui.Keyframe{{Value: 0.94}, {At: 360 * time.Millisecond, Value: 1, Ease: curveVelvet}})
		op := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 150 * time.Millisecond, Value: 1, Ease: curveVelvet}})
		e.Style(
			style.Origin(0.5, 0),
			ui.LivePose(func() style.Transform {
				vRx, vTy, vSc := rx.Get(), ty.Get(), sc.Get()
				if abs32(vRx) < 0.04 && abs32(vTy) < 0.05 && abs32(vSc-1) < 0.0005 {
					return style.Transform{}
				}
				return style.Transform{Perspective: 1100, RotateX: vRx, Y: vTy, Scale: vSc}
			}),
			ui.LiveOpacity(op),
		)
	case MotionFade:
		ty := ui.Keyframes([]ui.Keyframe{{Value: 12}, {At: 280 * time.Millisecond, Value: 0, Ease: curveVelvet}})
		sc := ui.Keyframes([]ui.Keyframe{{Value: 0.97}, {At: 280 * time.Millisecond, Value: 1, Ease: curveVelvet}})
		op := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 210 * time.Millisecond, Value: 1, Ease: curveVelvet}})
		e.Style(
			style.Origin(0.5, 0.5),
			ui.LivePose(func() style.Transform {
				vTy, vSc := ty.Get(), sc.Get()
				if abs32(vTy) < 0.05 && abs32(vSc-1) < 0.0005 {
					return style.Transform{}
				}
				return style.Transform{Y: vTy, Scale: vSc}
			}),
			ui.LiveOpacity(op),
		)
	case MotionPop:
		sc := ui.Keyframes([]ui.Keyframe{
			{Value: 0.86},
			{At: 210 * time.Millisecond, Value: 1.016, Ease: curveVelvet},
			{At: 300 * time.Millisecond, Value: 0.997, Ease: ui.EaseInOut},
			{At: 360 * time.Millisecond, Value: 1, Ease: ui.EaseOut},
		})
		ty := ui.Keyframes([]ui.Keyframe{
			{Value: 18},
			{At: 210 * time.Millisecond, Value: -1.5, Ease: curveVelvet},
			{At: 360 * time.Millisecond, Value: 0, Ease: ui.EaseOut},
		})
		op := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 140 * time.Millisecond, Value: 1, Ease: curveVelvet}})
		e.Style(
			style.Origin(0.5, 0.85),
			ui.LivePose(func() style.Transform {
				vTy, vSc := ty.Get(), sc.Get()
				if abs32(vTy) < 0.05 && abs32(vSc-1) < 0.0005 {
					return style.Transform{}
				}
				return style.Transform{Y: vTy, Scale: vSc}
			}),
			ui.LiveOpacity(op),
		)
	case MotionGlide:
		tx := ui.Keyframes([]ui.Keyframe{{Value: 38}, {At: 320 * time.Millisecond, Value: 0, Ease: curveVelvet}})
		sc := ui.Keyframes([]ui.Keyframe{{Value: 0.96}, {At: 320 * time.Millisecond, Value: 1, Ease: curveVelvet}})
		op := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 170 * time.Millisecond, Value: 1, Ease: curveVelvet}})
		e.Style(
			style.Origin(1, 0.5),
			ui.LivePose(func() style.Transform {
				vTx, vSc := tx.Get(), sc.Get()
				if abs32(vTx) < 0.05 && abs32(vSc-1) < 0.0005 {
					return style.Transform{}
				}
				return style.Transform{X: vTx, Scale: vSc}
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
