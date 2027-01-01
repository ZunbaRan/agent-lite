package shell

import (
	"runtime"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/macos"
)

// Dragging the ball. Pointer events only start and end a drag: between them a
// ticker follows the system's cursor and mouse button. Moves stop arriving
// when the cursor outruns the small ball window, or when the window gains or
// loses the keyboard under the press, and the ball must not be dropped while
// the button is still held.

const (
	// ballDragTick is how often a held ball follows the cursor.
	ballDragTick = 8 * time.Millisecond
	// ballDragGrace is how long after a press the button may still read as
	// up before the press counts as over: one made by assistive technology
	// or automation never holds the real button.
	ballDragGrace = 60 * time.Millisecond
	// ballDragSlop is the squared distance that makes a press a drag.
	ballDragSlop = 16
)

// ballDragPolled reports whether macos.LeftMouseDown works here. Elsewhere it
// is a stub, and pointer events alone drive the drag.
const ballDragPolled = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

// ballPointer handles the pointer's events on the ball. Main thread only.
func (s *Shell) ballPointer(ev ui.PointerEvent) {
	switch ev.Kind {
	case ui.PointerPress:
		now := time.Now()
		s.ballClickAt = now
		s.ballActiveAt = now
		s.ballDimmed = false
		s.ballHoverSince = time.Time{}
		if s.ball != nil && s.panel != nil {
			s.startBallDrag()
		}
	case ui.PointerMove:
		if !ballDragPolled && s.ballDragging && s.ball != nil && s.panel != nil {
			gen := s.ballDragGen
			go mygo.RunOnMain(func() {
				if s.ballDragging && s.ballDragGen == gen && !s.quitting {
					s.dragBallTo(mygo.Screen.CursorScreenPoint())
				}
			})
		}
	case ui.PointerRelease:
		s.finishBallDrag(s.ballDragGen, false)
	case ui.PointerCancel:
		if ballDragPolled && s.ballDragging && s.ball != nil && macos.LeftMouseDown() {
			// The window lost the press, not the user: the ticker carries on
			// until the button is let go.
			s.ballDragAbort = true
			return
		}
		s.finishBallDrag(s.ballDragGen, true)
	}
}

// startBallDrag begins a press on the ball, which becomes a drag once the
// cursor has moved far enough. Main thread only.
func (s *Shell) startBallDrag() {
	x, y := s.ball.Position()
	s.ballDragCursor = mygo.Screen.CursorScreenPoint()
	s.ballDragWin = mygo.Point{X: x, Y: y}
	s.ballDragging = true
	s.ballDragMoved = false
	s.ballDragAbort = false
	s.ballDragGen++
	if ballDragPolled {
		go s.runBallDrag(s.ballDragGen)
	}
}

// runBallDrag follows the cursor until drag gen is over.
func (s *Shell) runBallDrag(gen uint64) {
	tick := time.NewTicker(ballDragTick)
	defer tick.Stop()
	start, seenDown := time.Now(), false
	for range tick.C {
		live := false // stays false when the app has quit: RunOnMain drops the call
		mygo.RunOnMain(func() {
			if !s.ballDragging || s.ballDragGen != gen || s.ball == nil || s.quitting {
				return
			}
			down := macos.LeftMouseDown()
			seenDown = seenDown || down
			switch {
			case down:
				s.dragBallTo(mygo.Screen.CursorScreenPoint())
			case seenDown || time.Since(start) >= ballDragGrace:
				s.finishBallDrag(gen, false)
				return
			}
			live = true
		})
		if !live {
			return
		}
	}
}

// ballDragTarget is where the ball's window goes for a cursor at p, and
// whether the press has become a drag.
func (s *Shell) ballDragTarget(p mygo.Point) (x, y int, drag bool) {
	dx, dy := p.X-s.ballDragCursor.X, p.Y-s.ballDragCursor.Y
	return s.ballDragWin.X + dx, s.ballDragWin.Y + dy, s.ballDragMoved || dx*dx+dy*dy >= ballDragSlop
}

// dragBallTo moves the held ball with the cursor at p. It saves nothing:
// finishBallDrag does, once. Main thread only.
func (s *Shell) dragBallTo(p mygo.Point) {
	x, y, drag := s.ballDragTarget(p)
	if !drag {
		return
	}
	if !s.ballDragMoved {
		s.ballDragMoved = true
		s.hidePetals()
	}
	s.ballDraggedAt = time.Now()
	if cx, cy := s.ball.Position(); cx == x && cy == y {
		return
	}
	primaryH := mygo.Screen.PrimaryDisplay().Bounds.Height
	if !macos.MoveWindow(s.ball.NativeHandle(), x, y, ballWin, primaryH) {
		s.ball.SetPosition(x, y)
	}
	if s.liteVisible() {
		s.placeLite()
	}
}

// finishBallDrag ends drag gen: one that moved saves the ball's place, one
// that did not is a click unless canceled. The ticker and the pointer's
// release both call it; whichever is second finds nothing to end. Main
// thread only.
func (s *Shell) finishBallDrag(gen uint64, canceled bool) {
	if !s.ballDragging || s.ballDragGen != gen {
		return
	}
	moved := s.ballDragMoved
	canceled = canceled || s.ballDragAbort
	s.ballDragging, s.ballDragMoved, s.ballDragAbort = false, false, false
	s.ballActiveAt = time.Now()
	switch {
	case moved:
		s.ballDraggedAt = time.Now()
		if s.ball != nil {
			x, y := s.ball.Position()
			at := Point{x + ballPad, y + ballPad} // the disc's top-left
			s.deferDiskWork(func() {
				s.settings.update(func(st *Settings) { st.BallPos = &at })
			})
		}
		s.invalidate()
	case !canceled:
		s.ballClicked()
	}
}
