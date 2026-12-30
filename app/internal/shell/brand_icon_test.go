package shell

import (
	"bytes"
	"image"
	"image/png"
	"testing"
)

func TestTrayIconTemplatePNG(t *testing.T) {
	raw := trayIcon()
	if len(raw) == 0 {
		t.Fatal("trayIcon returned empty bytes")
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("trayIcon decode: %v", err)
	}
	if got := img.Bounds(); got != image.Rect(0, 0, 36, 36) {
		t.Fatalf("trayIcon bounds = %v, want 36x36", got)
	}
	nrgba, ok := img.(*image.NRGBA)
	if !ok {
		t.Fatalf("trayIcon image type = %T, want *image.NRGBA", img)
	}
	// Outer 2px inset and central star aperture must remain clear, while all
	// four pinwheel leaves carry solid template ink.
	if a := nrgba.NRGBAAt(0, 0).A; a != 0 {
		t.Fatalf("corner pixel alpha = %d, want 0", a)
	}
	if a := nrgba.NRGBAAt(18, 18).A; a != 0 {
		t.Fatalf("center star pixel alpha = %d, want 0", a)
	}
	for _, pt := range [][2]int{{9, 7}, {28, 9}, {26, 28}, {7, 26}} {
		c := nrgba.NRGBAAt(pt[0], pt[1])
		if c.R != 0 || c.G != 0 || c.B != 0 || c.A < 200 {
			t.Fatalf("leaf pixel %v = %+v, want black template ink with high alpha", pt, c)
		}
	}
}
