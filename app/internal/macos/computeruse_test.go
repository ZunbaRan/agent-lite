package macos

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"runtime"
	"strconv"
	"testing"
)

func makeSolidTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: c}, image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test PNG: %v", err)
	}
	return buf.Bytes()
}

func TestDownscalePNGMaxWidth1280(t *testing.T) {
	// 1. Retina 2560x1600 window PNG downscales cleanly to 1280x800.
	largePNG := makeSolidTestPNG(t, 2560, 1600, color.RGBA{R: 40, G: 120, B: 220, A: 255})
	out, w, h, err := downscalePNGMaxWidth(largePNG, 1280)
	if err != nil {
		t.Fatalf("downscalePNGMaxWidth failed: %v", err)
	}
	if w != 1280 || h != 800 {
		t.Fatalf("unexpected downscaled dimensions: got %dx%d, want 1280x800", w, h)
	}
	decoded, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode downscaled PNG: %v", err)
	}
	if decoded.Bounds().Dx() != 1280 || decoded.Bounds().Dy() != 800 {
		t.Fatalf("decoded bounds mismatch: %v", decoded.Bounds())
	}

	// 2. <= 1280px wide PNG is returned untouched without upscaling.
	smallPNG := makeSolidTestPNG(t, 960, 600, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	outSmall, sw, sh, err := downscalePNGMaxWidth(smallPNG, 1280)
	if err != nil {
		t.Fatalf("downscalePNGMaxWidth small failed: %v", err)
	}
	if sw != 960 || sh != 600 || !bytes.Equal(outSmall, smallPNG) {
		t.Fatalf("expected <=1280 PNG to remain untouched: got %dx%d", sw, sh)
	}
}

func TestResolveActionScreenPointSpaces(t *testing.T) {
	// Window at (200, 300) of size 1000x750 points; Retina 2x screenshot scaled to 1280x960.
	sx, sy, err := resolveActionScreenPoint(BackgroundAction{
		Kind:        "click",
		X:           640,
		Y:           480,
		CoordSpace:  "screenshot1280",
		ScreenshotW: 1280,
		ScreenshotH: 960,
	}, 200, 300, 1000, 750, 0, 0)
	if err != nil {
		t.Fatalf("screenshot1280 mapping failed: %v", err)
	}
	if math.Abs(sx-700) > 1e-6 || math.Abs(sy-675) > 1e-6 {
		t.Fatalf("screenshot1280 center mismatch: got (%.2f, %.2f), want (700, 675)", sx, sy)
	}

	// Window-relative coordinates.
	wx, wy, err := resolveActionScreenPoint(BackgroundAction{
		Kind:       "click",
		X:          45,
		Y:          80,
		CoordSpace: "window",
	}, 200, 300, 1000, 750, 0, 0)
	if err != nil || wx != 245 || wy != 380 {
		t.Fatalf("window space mapping mismatch: got (%.1f, %.1f, %v)", wx, wy, err)
	}
}

func TestResolveKeyComboAndModifiers(t *testing.T) {
	code, flags, err := resolveKeyCombo("k", []string{"cmd", "shift"})
	if err != nil {
		t.Fatalf("resolveKeyCombo failed: %v", err)
	}
	if code != 0x28 || flags != (cgEventFlagCommand|cgEventFlagShift) {
		t.Fatalf("unexpected key combo result: code=%#x flags=%#x", code, flags)
	}

	code2, flags2, err := resolveKeyCombo("cmd+opt+return", nil)
	if err != nil {
		t.Fatalf("shorthand chord resolveKeyCombo failed: %v", err)
	}
	if code2 != 0x24 || flags2 != (cgEventFlagCommand|cgEventFlagOption) {
		t.Fatalf("unexpected shorthand chord result: code=%#x flags=%#x", code2, flags2)
	}

	if _, _, err := resolveKeyCombo("nonexistent_key_xyz", nil); err == nil {
		t.Fatalf("expected error for unknown key")
	}
}

func TestComputerUseDarwinResolutionAndGracefulCalls(t *testing.T) {
	selfPIDStr := strconv.Itoa(os.Getpid())
	if runtime.GOOS != "darwin" {
		if _, _, _, err := ResolveTargetAppPID(selfPIDStr); err == nil {
			t.Fatalf("expected error on non-darwin")
		}
		return
	}

	pid, _, _, err := ResolveTargetAppPID(selfPIDStr)
	if err != nil || pid != os.Getpid() {
		t.Fatalf("ResolveTargetAppPID(self) = (%d, %v), want %d", pid, err, os.Getpid())
	}

	if _, _, _, err := ResolveTargetAppPID("DefinitelyNotRunningApp_987654321"); err == nil {
		t.Fatalf("expected error for nonexistent app")
	}

	// Verify InspectAppAX either succeeds or returns os.ErrPermission cleanly.
	snap, axErr := InspectAppAX(selfPIDStr, 4)
	if axErr != nil && !errors.Is(axErr, os.ErrPermission) {
		t.Fatalf("unexpected InspectAppAX error: %v", axErr)
	}
	if axErr == nil && snap.PID != os.Getpid() {
		t.Fatalf("unexpected snapshot PID: %d", snap.PID)
	}

	// Posting a no-op empty type_text to self must preserve focus and never panic.
	outcome, actErr := PerformBackgroundAction(selfPIDStr, BackgroundAction{
		Kind: "type_text",
		Text: "",
	})
	if actErr != nil {
		t.Fatalf("PerformBackgroundAction empty type_text failed: %v", actErr)
	}
	if !outcome.FocusPreserved {
		t.Fatalf("expected FocusPreserved == true, got before=%q after=%q",
			outcome.FrontAppBefore, outcome.FrontAppAfter)
	}
}
