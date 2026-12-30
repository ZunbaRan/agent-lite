package theme

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestMarkOutlineGeometryAndIdleZeroFrames(t *testing.T) {
	leaves := MarkOutline(2, 2, 32, 3)
	for i, leaf := range leaves {
		if len(leaf) == 0 {
			t.Fatalf("leaf %d has no points", i)
		}
		for _, pt := range leaf {
			if pt[0] < 1.9 || pt[0] > 34.1 || pt[1] < 1.9 || pt[1] > 34.1 {
				t.Fatalf("leaf %d point %v out of [2, 34] bounds", i, pt)
			}
		}
	}

	var painted ui.Rect
	ts := ui.NewTester(func() {
		MarkGap(8, 3, false, time.Now()).Key("idle-mark").Draw(func(_ *ui.Painter, rc ui.Rect) {
			painted = rc
		})
	}, 64, 64)
	if ts.FrameRequested() {
		t.Fatal("idle MarkGap requested animation frame")
	}
	if painted.W != 19 || painted.H != 19 {
		t.Fatalf("MarkGap(8, 3) bounds = %vx%v, want 19x19", painted.W, painted.H)
	}
}
