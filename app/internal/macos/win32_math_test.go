package macos

import (
	"image/color"
	"testing"
	"time"
)

func TestDIPToPixel(t *testing.T) {
	for _, c := range []struct{ v, dpi, want int }{
		{100, 96, 100}, {-100, 96, -100}, {100, 144, 150}, {101, 120, 126}, {-101, 120, -126}, {-3, 144, -4}, {3, 144, 5},
	} {
		if got := dipToPixel(c.v, c.dpi); got != c.want {
			t.Errorf("dipToPixel(%d, %d) = %d, want %d", c.v, c.dpi, got, c.want)
		}
	}
}

func TestSharedDPI(t *testing.T) {
	if d, ok := sharedDPI([]int{144, 144}); !ok || d != 144 {
		t.Errorf("same scale: %d %v", d, ok)
	}
	for _, dpis := range [][]int{nil, {0}, {96, 144}, {96, 0}} {
		if d, ok := sharedDPI(dpis); ok {
			t.Errorf("sharedDPI(%v) = %d, want none", dpis, d)
		}
	}
}

func TestBGRXToRGBA(t *testing.T) {
	img, err := bgrxToRGBA([]byte{3, 2, 1, 0, 30, 20, 10, 99}, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := img.RGBAAt(0, 0), (color.RGBA{1, 2, 3, 255}); got != want {
		t.Errorf("first row = %v, want %v", got, want)
	}
	if got, want := img.RGBAAt(0, 1), (color.RGBA{10, 20, 30, 255}); got != want {
		t.Errorf("second row = %v, want %v", got, want)
	}
	if _, err := bgrxToRGBA([]byte{1, 2, 3}, 1, 1); err == nil {
		t.Error("a short buffer must be refused")
	}
}

// Windows allows a slower double tap than macOS.
func TestDoubleTapDetectorWindow(t *testing.T) {
	taps := func(d doubleTapCmdDetector) bool {
		at := time.Unix(0, 0)
		d.step(at, cgEventFlagCommand, 0, 0)
		d.step(at.Add(100*time.Millisecond), 0, 0, 0)
		d.step(at.Add(250*time.Millisecond), cgEventFlagCommand, 0, 0)
		return d.step(at.Add(350*time.Millisecond), 0, 0, 0)
	}
	if taps(doubleTapCmdDetector{}) {
		t.Error("350ms is over the default window")
	}
	if !taps(doubleTapCmdDetector{window: 360 * time.Millisecond}) {
		t.Error("350ms is within a 360ms window")
	}
}
