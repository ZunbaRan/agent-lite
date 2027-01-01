package shell

import (
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// A held ball keeps the press through every rebuild: hiding the petals and
// streaming events invalidate the shell while it is dragged.
func TestFloatingBallPressSurvivesRebuilds(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.setLanguage(LangEN)
	s.ballDimmed = true
	bt := ui.NewTester(s.ballView, ballWin, ballWin)
	bt.Frame()

	center := ui.Point{X: ballWin / 2, Y: ballWin / 2}
	bt.Press(center, 0)
	// The headless shell has no ball window, so the drag is begun by hand.
	s.ballDragging, s.ballDragMoved = true, true
	s.ballDragGen++

	s.hidePetals()
	s.invalidate()
	bt.Frame()
	for range 5 { // as streaming does
		s.ballIn = !s.ballIn
		s.invalidate()
		bt.Advance(30 * time.Millisecond)
	}
	bt.MoveTo(ui.Point{X: ballWin/2 + 6, Y: ballWin / 2})
	if !s.ballDragging || !s.ballDragMoved {
		t.Fatal("a rebuild ended the drag while the button was held")
	}

	s.ballClickAt = time.Time{} // ballClicked sets it again

	// The release must reach the same element that was pressed.
	bt.Release(center)
	if s.ballDragging {
		t.Fatal("the release never reached the ball: its element was replaced under the press")
	}
	if !s.ballClickAt.IsZero() {
		t.Fatal("a drag's end counted as a click")
	}
}

func TestFloatingBallFinishDragIsIdempotent(t *testing.T) {
	e := newEnv(t)
	s := e.s
	press := func(moved bool) uint64 {
		s.ballDragging, s.ballDragMoved, s.ballDragAbort = true, moved, false
		s.ballDragGen++
		s.ballClickAt = time.Time{}
		return s.ballDragGen
	}
	clicked := func() bool { return !s.ballClickAt.IsZero() } // ballClicked sets it

	gen := press(false)
	s.finishBallDrag(gen-1, false)
	if !s.ballDragging {
		t.Fatal("an earlier drag's ticker ended a newer press")
	}
	s.finishBallDrag(gen, true)
	if s.ballDragging || clicked() {
		t.Fatal("a canceled press must end without a click")
	}

	gen = press(false)
	s.ballDragAbort = true
	s.finishBallDrag(gen, false)
	if clicked() {
		t.Fatal("a press the window lost must end without a click")
	}

	gen = press(true)
	s.finishBallDrag(gen, false)
	if clicked() || s.ballDraggedAt.IsZero() {
		t.Fatal("a drag's end must not click")
	}

	gen = press(false)
	s.finishBallDrag(gen, false)
	if !clicked() {
		t.Fatal("a press that did not move must open Lite")
	}
	s.ballClickAt = time.Time{}
	s.finishBallDrag(gen, false) // the release after the ticker: no second click
	if clicked() {
		t.Fatal("the second end of one press clicked again")
	}
}

func TestFloatingBallDragTarget(t *testing.T) {
	s := &Shell{ballDragCursor: mygo.Point{X: 100, Y: 100}, ballDragWin: mygo.Point{X: 60, Y: 50}}
	if _, _, drag := s.ballDragTarget(mygo.Point{X: 102, Y: 102}); drag {
		t.Fatal("a small tremor became a drag")
	}
	x, y, drag := s.ballDragTarget(mygo.Point{X: 104, Y: 100})
	if !drag || x != 64 || y != 50 {
		t.Fatalf("target = %d,%d drag=%v, want 64,50 true", x, y, drag)
	}
	s.ballDragMoved = true
	if x, y, drag = s.ballDragTarget(mygo.Point{X: 100, Y: 100}); !drag || x != 60 || y != 50 {
		t.Fatalf("a drag back to its start must still move the ball: %d,%d %v", x, y, drag)
	}
}
