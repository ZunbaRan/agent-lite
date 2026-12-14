package shell

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

func TestMotionOptEntranceCurvesPure2DMonotonicAndZeroOvershoot(t *testing.T) {
	for _, motion := range CardMotions {
		t.Run(motion, func(t *testing.T) {
			dur := cardEntranceDuration(motion)
			if dur < 180*time.Millisecond || dur > 300*time.Millisecond {
				t.Fatalf("cardEntranceDuration(%q) = %v, want within [180ms, 300ms]", motion, dur)
			}
			ox, oy := cardEntranceOrigin(motion)
			if ox < 0 || ox > 1 || oy < 0 || oy > 1 {
				t.Fatalf("cardEntranceOrigin(%q) = (%v, %v), want within [0,1]", motion, ox, oy)
			}

			// Verify smooth monotonic progression across 100 samples with ZERO 3D warp
			// (Transform.Is3D() == false) and ZERO scale/position overshoot.
			prevOp := float32(-1)
			prevDist := float32(math.MaxFloat32)
			prevSc := float32(0)
			prevScX := float32(0)
			prevScY := float32(0)

			const steps = 100
			for i := 0; i <= steps; i++ {
				p := float32(i) / float32(steps)
				tr, op := evalCardEntrance(motion, p)

				if tr.Is3D() {
					t.Fatalf("motion %q at p=%.2f uses 3D transform (%+v); must remain pure 2D GPU affine", motion, p, tr)
				}
				if op < 0 || op > 1 {
					t.Fatalf("motion %q at p=%.2f opacity=%v out of [0,1]", motion, p, op)
				}
				if op+1e-5 < prevOp {
					t.Fatalf("motion %q opacity went backward at p=%.2f: %v < %v", motion, p, op, prevOp)
				}
				prevOp = op

				// Avoid abrupt 2-frame opacity pop: at p=0.25 opacity should still be smoothly ramping (< 0.5).
				if i == 25 && op >= 0.5 {
					t.Fatalf("motion %q opacity ramped too abruptly at p=0.25: got %v, want < 0.5", motion, op)
				}

				dist := abs32(tr.X) + abs32(tr.Y)
				if dist > prevDist+1e-4 {
					t.Fatalf("motion %q translation distance increased at p=%.2f: %v > %v", motion, p, dist, prevDist)
				}
				prevDist = dist

				sc := tr.Scale
				if sc == 0 {
					sc = 1
				}
				scX := tr.ScaleX
				if scX == 0 {
					scX = 1
				}
				scY := tr.ScaleY
				if scY == 0 {
					scY = 1
				}
				if sc > 1.0001 || scX > 1.0001 || scY > 1.0001 {
					t.Fatalf("motion %q overshot scale at p=%.2f: scale=%v sx=%v sy=%v", motion, p, sc, scX, scY)
				}
				if i > 0 && (sc+1e-4 < prevSc || scX+1e-4 < prevScX || scY+1e-4 < prevScY) {
					t.Fatalf("motion %q scale decreased at p=%.2f: (%v,%v,%v) < (%v,%v,%v)", motion, p, sc, scX, scY, prevSc, prevScX, prevScY)
				}
				prevSc, prevScX, prevScY = sc, scX, scY
			}

			// Tail snap must settle cleanly to exact identity Transform{} and opacity 1.
			trEnd, opEnd := evalCardEntrance(motion, 1.0)
			if trEnd != (style.Transform{}) || opEnd != 1 {
				t.Fatalf("motion %q at p=1.0 = (%+v, %v), want identity Transform{} and opacity 1", motion, trEnd, opEnd)
			}
			trSnap, opSnap := evalCardEntrance(motion, 0.999)
			if trSnap != (style.Transform{}) || opSnap != 1 {
				t.Fatalf("motion %q at p=0.999 = (%+v, %v), want identity snap", motion, trSnap, opSnap)
			}
		})
	}
}

func TestMotionOptGlideCurveMonotonicEaseOutAndDeduplicatedSteps(t *testing.T) {
	if g := evalGlideProgress(-0.5); g != 0 {
		t.Fatalf("evalGlideProgress(-0.5) = %v, want 0", g)
	}
	if g := evalGlideProgress(0); g != 0 {
		t.Fatalf("evalGlideProgress(0) = %v, want 0", g)
	}
	if g := evalGlideProgress(1); g != 1 {
		t.Fatalf("evalGlideProgress(1) = %v, want 1", g)
	}
	if g := evalGlideProgress(1.5); g != 1 {
		t.Fatalf("evalGlideProgress(1.5) = %v, want 1", g)
	}

	const frames = 28 // ~220ms at 120Hz (8ms ticks)
	prev := -1.0
	prevDelta := math.MaxFloat64
	lastX := 100
	for i := 0; i <= frames; i++ {
		u := float64(i) / float64(frames)
		e := evalGlideProgress(u)
		if e < prev || e > 1 {
			t.Fatalf("glide progress non-monotonic at step %d: %v < %v", i, e, prev)
		}
		if i > 0 {
			delta := e - prev
			if delta > prevDelta+1e-9 {
				t.Fatalf("cubic ease-out delta accelerated at step %d: %v > %v", i, delta, prevDelta)
			}
			prevDelta = delta
		}
		cx := lerpInt(100, 420, e)
		if cx < lastX || cx > 420 {
			t.Fatalf("lerpInt overshot or reversed at step %d: cx=%d lastX=%d", i, cx, lastX)
		}
		lastX = cx
		prev = e
	}
	if lastX != 420 {
		t.Fatalf("final glide X = %d, want 420", lastX)
	}
}

func TestMotionOptSingleInvalidationOnOpenCloseAndZeroMidFlightRestart(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)

	// 1. Opening a floating card must trigger AT MOST 1 global invalidation (not 3–5).
	revBefore := e.s.revSig().Peek()
	f := e.s.openFragment("todo:list", nil, "user")
	revAfterOpen := e.s.revSig().Peek()
	if delta := revAfterOpen - revBefore; delta != 1 {
		t.Fatalf("openFragment triggered %d invalidations (rev %d -> %d), want exactly 1", delta, revBefore, revAfterOpen)
	}
	if f.placed == nil || f.curW <= 0 || f.curH <= 0 {
		t.Fatalf("expected openFragment to populate placed & live curW/curH: placed=%+v cur=%dx%d", f.placed, f.curW, f.curH)
	}
	if f.curW != f.placed.Width || f.curH != f.placed.Height {
		t.Fatalf("curW/curH (%dx%d) != placed (%dx%d)", f.curW, f.curH, f.placed.Width, f.placed.Height)
	}

	// 2. Mount card view and fire unrelated s.rev ticks mid-entrance:
	//    f.run must stay untouched and the card must settle cleanly with 0 idle frames.
	ft := ui.NewTester(f.view, float32(f.curW), float32(f.curH))
	runBefore := f.run
	ft.Frame()
	ft.Advance(80 * time.Millisecond)
	e.s.invalidate() // unrelated app state tick mid-flight
	ft.Frame()
	e.s.invalidate()
	ft.Frame()
	if f.run != runBefore {
		t.Fatalf("unrelated rev ticks bumped f.run (%d -> %d), which would restart entrance mid-flight", runBefore, f.run)
	}
	settle(ft)
	if ft.Timers() != 0 || ft.FrameRequested() {
		t.Fatalf("card view did not settle cleanly after entrance: timers=%d frameReq=%v", ft.Timers(), ft.FrameRequested())
	}

	// 3. Opening a second card in Tidy mode also coalesces to 1 invalidation and updates both cards' live sizes.
	rev2 := e.s.revSig().Peek()
	f2 := e.s.openFragment("note:list", nil, "user")
	if delta := e.s.revSig().Peek() - rev2; delta != 1 {
		t.Fatalf("second openFragment triggered %d invalidations, want 1", delta)
	}
	if f2.curW <= 0 || f2.curH <= 0 {
		t.Fatalf("second card missing live size: %dx%d", f2.curW, f2.curH)
	}

	// 4. Clean teardown on closeFragment: 1 invalidation, generations bumped, gliding cleared, removed from open list.
	prevAnimGen := f.animGen
	prevResizeGen := f.resizeGen
	prevDragGen := f.dragGen
	f.gliding = true
	f.rowPos = map[string]ui.Rect{"r1": {W: 10, H: 10}}
	_ = f.liveSizeSig()

	revClose := e.s.revSig().Peek()
	e.s.closeFragment(f, "user")
	if delta := e.s.revSig().Peek() - revClose; delta != 1 {
		t.Fatalf("closeFragment triggered %d invalidations, want 1", delta)
	}
	if e.s.frags.byInst(f.inst) != nil {
		t.Fatalf("closed fragment still present in s.frags.open")
	}
	if f.gliding {
		t.Fatalf("closeFragment must clear f.gliding")
	}
	if f.animGen <= prevAnimGen || f.resizeGen <= prevResizeGen || f.dragGen <= prevDragGen {
		t.Fatalf("closeFragment must bump cancel generations: anim=%d resize=%d drag=%d", f.animGen, f.resizeGen, f.dragGen)
	}
	if f.rowPos != nil || f.sizeSig != nil {
		t.Fatalf("closeFragment must release rowPos and sizeSig for GC")
	}
}

func TestMotionOptLiveResizeDimensionsAndZeroGlobalThrash(t *testing.T) {
	e := newEnv(t)
	f := e.s.openFragment("todo:list", nil, "user")
	sig := f.liveSizeSig()
	revBefore := e.s.revSig().Peek()

	// Simulating 60–120Hz resize handle moves updates f.curW/f.curH and f.sizeSig
	// without touching global s.revSig() (zero thrashing of unrelated windows!).
	widths := []int{380, 420, 480, 560, 780, 1040}
	for _, w := range widths {
		f.setLiveSize(w, 520)
		if f.curW != w || f.curH != 520 {
			t.Fatalf("curW/curH = %dx%d, want %dx520", f.curW, f.curH, w)
		}
		gotW, gotH := f.LiveSize()
		if gotW != w || gotH != 520 {
			t.Fatalf("LiveSize() = %dx%d, want %dx520", gotW, gotH, w)
		}
		if sig.Peek() != ([2]int{w, 520}) {
			t.Fatalf("liveSizeSig = %v, want [%d 520]", sig.Peek(), w)
		}
	}
	if revAfter := e.s.revSig().Peek(); revAfter != revBefore {
		t.Fatalf("live card resize triggered %d global invalidations, want 0", revAfter-revBefore)
	}

	// Verify Bento breakpoint tier mapping for cross-breakpoint surface reflows.
	cases := [][2]int{{320, 0}, {479, 0}, {480, 1}, {767, 1}, {768, 2}, {1023, 2}, {1024, 3}, {1400, 3}}
	for _, tc := range cases {
		if got := cardBentoTier(tc[0]); got != tc[1] {
			t.Fatalf("cardBentoTier(%d) = %d, want %d", tc[0], got, tc[1])
		}
	}
}

func TestMotionOptPrePositionWindowRectAndSurfaceSpecCaching(t *testing.T) {
	work := rect{X: 0, Y: 33, Width: 1512, Height: 900}
	r := rect{X: 800, Y: 40, Width: 540, Height: 520}
	wr := cardWindowRect(r, work)
	if wr.X != r.X-cardPad || wr.Width != r.Width+2*cardPad || wr.Height != r.Height+2*cardPad {
		t.Fatalf("unexpected cardWindowRect: %+v", wr)
	}
	// Y=40 - cardPad(16) = 24 < work.Y(33), so cardWindowRect clamps top edge to work.Y.
	if wr.Y != work.Y {
		t.Fatalf("cardWindowRect.Y = %d, want clamped work.Y=%d", wr.Y, work.Y)
	}

	// Verify surface spec caching on a torn-out surface card (e.g. Koi Pond / Automations)
	// resolves accurately, caches hits, and refreshes when UI language changes.
	e := newEnv(t)
	f, err := e.s.TearOutSurface("automations")
	if err != nil {
		t.Fatalf("TearOutSurface(automations): %v", err)
	}
	spec1, ok1 := f.lookupOwnSurface()
	if !ok1 || spec1.ID != "automations" {
		t.Fatalf("lookupOwnSurface = (%+v, %v), want automations", spec1, ok1)
	}
	spec2, ok2 := f.lookupOwnSurface()
	if !ok2 || spec2.Title != spec1.Title {
		t.Fatalf("cached lookupOwnSurface mismatch: %+v vs %+v", spec2, spec1)
	}
	if !strings.Contains(f.title(), spec1.Title) {
		t.Fatalf("f.title() = %q, want %q", f.title(), spec1.Title)
	}

	// Toggling language invalidates the per-fragment language cache cleanly.
	e.s.setLanguage(LangEN)
	spec3, ok3 := f.lookupOwnSurface()
	if !ok3 || spec3.Title == spec1.Title {
		t.Fatalf("expected lookupOwnSurface to refresh title on language change: before=%q after=%q", spec1.Title, spec3.Title)
	}
}
