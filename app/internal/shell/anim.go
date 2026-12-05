package shell

import (
	"strings"
	"time"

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
	poseFadeUp = ui.Pose{Y: 10, Fade: 1}                           // fadeUp
	poseDealIn = ui.Pose{Y: 16, Rotate: -3, Scale: 0.9, Fade: 1}   // dealIn
	poseSendUp = ui.Pose{Y: 40, Scale: 0.7, Fade: 1}               // sendUp
	posePopIn  = ui.Pose{Scale: 0.2, Fade: 1}                      // popIn
	posePop    = ui.Pose{Y: 40, Scale: 0.7, Fade: 1}               // popCard
	poseLiteIn = ui.Pose{X: 80, Y: 6, Scale: 0.14, Fade: 1}        // liteIn
	poseRise   = ui.Pose{Y: 16, Rotate: -3, Scale: 0.9, Fade: 1}   // the dock deals in
	poseSweep  = ui.Pose{X: -60, Fade: 1}                          // pills onto the shelf
	poseSugIn  = ui.Pose{Y: 22, Scale: 0.92, Fade: 1}              // sugIn
	posePetal  = ui.Pose{Y: 50, Scale: 0.3, Fade: 1}               // petal
	poseEvIn   = ui.Pose{X: -24, Scale: 0.9, Fade: 1}              // evIn: a trace step
	poseDeal   = ui.Pose{Y: -70, Rotate: -14, Scale: 0.5, Fade: 1} // deal: chips fall in
	poseMgrIn  = ui.Pose{Scale: 1.04, Fade: 1}                     // mgrIn
	poseSwing  = ui.Pose{Y: -80, Rotate: 6, Fade: 1}               // swingIn
)

// dealPose is a small chip dealt like a card, tilted one way or the other.
func dealPose(i int) ui.Pose {
	r := float32(-8)
	if i%2 == 1 {
		r = 7
	}
	return ui.Pose{Y: 28, Rotate: r, Scale: 0.8, Fade: 1}
}

func delayed(a ui.Animation, d time.Duration) ui.Animation {
	a.Delay = d
	return a
}

// stagger is the prototype's nth-child delays: i steps of d after first.
func stagger(a ui.Animation, first, d time.Duration, i int) ui.Animation {
	return delayed(a, first+time.Duration(i)*d)
}

// enter plays an entrance on e the first time id shows: e starts at from
// and goes to rest (to, as a hover lift) as a says. Later frames just go
// to to.
func (s *Shell) enter(c *ui.Context, e ui.Element, id string, from, to ui.Pose, a ui.Animation) ui.Element {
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
		e.AnimatePose(from, ui.Animation{Duration: time.Nanosecond})
		c.Invalidate()
		return e
	}
	return e.AnimatePose(to, a)
}

// hinge swings a card open from its top corner in 3D, as the prototype's
// hinge keyframes (perspective 1400, rotateY -80° → 0, translateX 30 → 0).
// A new run plays it again.
func hinge(e ui.Element, run uint64) {
	ry := e.Keyframes("hinge", []ui.Keyframe{{Value: -80}, {At: 800 * time.Millisecond, Value: 0, Ease: curveSpring}}, ui.KeyframeOptions{Run: run})
	op := e.Keyframes("hingeFade", []ui.Keyframe{{Value: 0}, {At: 280 * time.Millisecond, Value: 1}}, ui.KeyframeOptions{Run: run})
	tx := e.Keyframes("hingeX", []ui.Keyframe{{Value: 30}, {At: 800 * time.Millisecond, Value: 0, Ease: curveSpring}}, ui.KeyframeOptions{Run: run})
	e.TransformOrigin(1, 0).Perspective(1400).RotateY(ry).Translate(tx, 0).Opacity(op)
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

// lift is the hover pose of chips that tilt (odd ones one way, even ones
// the other).
func lift(e ui.Element, i int) ui.Pose {
	if !e.Hovered() {
		return ui.Pose{}
	}
	r := float32(-2.5)
	if i%2 == 1 {
		r = 2.5
	}
	return ui.Pose{Y: -4, Rotate: r}
}
