package macos

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

func renderScaledTextPNG(t *testing.T, lines []string) []byte {
	t.Helper()
	const scale = 4
	smallW, smallH := 240, 28+len(lines)*20
	small := image.NewRGBA(image.Rect(0, 0, smallW, smallH))
	draw.Draw(small, small.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)

	d := &font.Drawer{
		Dst:  small,
		Src:  image.NewUniform(color.Black),
		Face: basicfont.Face7x13,
	}
	for idx, line := range lines {
		d.Dot = fixed.P(14, 22+idx*20)
		d.DrawString(line)
	}

	big := image.NewRGBA(image.Rect(0, 0, smallW*scale, smallH*scale))
	xdraw.NearestNeighbor.Scale(big, big.Bounds(), small, small.Bounds(), xdraw.Src, nil)

	var buf bytes.Buffer
	if err := png.Encode(&buf, big); err != nil {
		t.Fatalf("encode synthetic OCR PNG: %v", err)
	}
	return buf.Bytes()
}

func TestVisionOCRRecognizePNGBytesAndImageText(t *testing.T) {
	pngBytes := renderScaledTextPNG(t, []string{"Agent Lite 2026", "Vision OCR"})

	if runtime.GOOS != "darwin" {
		if _, err := RecognizePNGBytes(pngBytes, nil); err == nil {
			t.Fatalf("expected non-darwin error from RecognizePNGBytes")
		}
		if _, err := RecognizeImageText("nonexistent.png", nil); err == nil {
			t.Fatalf("expected non-darwin error from RecognizeImageText")
		}
		return
	}

	got, err := RecognizePNGBytes(pngBytes, nil)
	if err != nil {
		t.Fatalf("RecognizePNGBytes failed: %v", err)
	}
	t.Logf("Vision OCR recognized:\n%s", got)
	if !strings.Contains(strings.ToLower(got), "2026") && !strings.Contains(strings.ToLower(got), "agent") {
		t.Fatalf("expected Vision OCR output to recognize rendered text, got %q", got)
	}
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) >= 2 {
		// Verify top-to-bottom ordering ("Agent Lite 2026" appears above "Vision OCR").
		if !strings.Contains(strings.ToLower(lines[0]), "agent") && !strings.Contains(lines[0], "2026") {
			t.Fatalf("expected top line first in top-to-bottom sort, got lines=%q", lines)
		}
	}

	tmpPath := filepath.Join(t.TempDir(), "ocr-sample.png")
	if err := os.WriteFile(tmpPath, pngBytes, 0o644); err != nil {
		t.Fatalf("write temp PNG: %v", err)
	}
	gotFromFile, err := RecognizeImageText(tmpPath, []string{"en-US"})
	if err != nil {
		t.Fatalf("RecognizeImageText failed: %v", err)
	}
	if strings.TrimSpace(gotFromFile) == "" {
		t.Fatalf("expected non-empty OCR result from RecognizeImageText")
	}

	// Corrupt bytes must return an error cleanly without crashing.
	if _, err := RecognizePNGBytes([]byte("not-an-image"), nil); err == nil {
		t.Fatalf("expected error on invalid image bytes")
	}
}
