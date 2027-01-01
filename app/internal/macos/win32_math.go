package macos

import (
	"errors"
	"image"
)

// The arithmetic of the Win32 side, which needs no Windows to test.

// dipToPixel scales a screen coordinate in DIPs to pixels at dpi, rounded to
// the nearest and halves up, for negative ones too: as the window's own
// SetPosition does where all displays share a scale.
func dipToPixel(v, dpi int) int {
	n, d := 2*v*dpi+96, 2*96
	q := n / d
	if n%d != 0 && n < 0 {
		q--
	}
	return q
}

// sharedDPI returns the DPI every display has; false if they differ, or one
// is unknown.
func sharedDPI(dpis []int) (int, bool) {
	if len(dpis) == 0 || dpis[0] <= 0 {
		return 0, false
	}
	for _, d := range dpis[1:] {
		if d != dpis[0] {
			return 0, false
		}
	}
	return dpis[0], true
}

// bgrxToRGBA converts a top-down 32-bit GDI bitmap. GDI leaves the fourth
// byte undefined, so the picture is opaque.
func bgrxToRGBA(pix []byte, w, h int) (*image.RGBA, error) {
	const noneSkipFirst, order32Little = 6, 0x2000
	img, ok := decodeWindowPixels(pix, w, h, w*4, 8, 32, noneSkipFirst|order32Little)
	if !ok {
		return nil, errors.New("macos: unreadable screen bitmap")
	}
	return img, nil
}
