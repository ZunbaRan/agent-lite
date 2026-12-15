package pixelart

import (
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
)

// NewPaletted creates a new paletted image backed by MasterColorPalette.
func NewPaletted(w, h int) *image.Paletted {
	return image.NewPaletted(image.Rect(0, 0, w, h), MasterColorPalette)
}

// EncodePalettedPNG writes img as a best-compression paletted PNG.
func EncodePalettedPNG(w io.Writer, img *image.Paletted) error {
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	return enc.Encode(w, img)
}

// WritePalettedPNG writes img to path as a compressed paletted PNG.
func WritePalettedPNG(path string, img *image.Paletted) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return EncodePalettedPNG(f, img)
}

// DecodeSpriteRGBA decodes any PNG sprite into tightly packed RGBA bytes (w*h*4).
func DecodeSpriteRGBA(r io.Reader) (w, h int, pix []uint8, err error) {
	img, err := png.Decode(r)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("decode sprite png: %w", err)
	}
	b := img.Bounds()
	w, h = b.Dx(), b.Dy()
	pix = make([]uint8, w*h*4)

	switch src := img.(type) {
	case *image.Paletted:
		pal := make([]struct{ r, g, b, a uint8 }, len(src.Palette))
		for i, c := range src.Palette {
			cr, cg, cb, ca := c.RGBA()
			pal[i].r = uint8(cr >> 8)
			pal[i].g = uint8(cg >> 8)
			pal[i].b = uint8(cb >> 8)
			pal[i].a = uint8(ca >> 8)
		}
		for y := 0; y < h; y++ {
			sRow := (y + b.Min.Y - src.Rect.Min.Y) * src.Stride
			dRow := y * w * 4
			for x := 0; x < w; x++ {
				idx := src.Pix[sRow+(x+b.Min.X-src.Rect.Min.X)]
				p := pal[idx]
				o := dRow + x*4
				pix[o+0] = p.r
				pix[o+1] = p.g
				pix[o+2] = p.b
				pix[o+3] = p.a
			}
		}
	case *image.NRGBA:
		for y := 0; y < h; y++ {
			sRow := (y+b.Min.Y-src.Rect.Min.Y)*src.Stride + (b.Min.X-src.Rect.Min.X)*4
			copy(pix[y*w*4:(y+1)*w*4], src.Pix[sRow:sRow+w*4])
		}
	default:
		for y := 0; y < h; y++ {
			dRow := y * w * 4
			for x := 0; x < w; x++ {
				cr, cg, cb, ca := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				o := dRow + x*4
				if ca == 0 {
					continue
				}
				// Unpremultiply if needed
				if ca < 0xFFFF {
					pix[o+0] = uint8((cr * 0xFFFF / ca) >> 8)
					pix[o+1] = uint8((cg * 0xFFFF / ca) >> 8)
					pix[o+2] = uint8((cb * 0xFFFF / ca) >> 8)
					pix[o+3] = uint8(ca >> 8)
				} else {
					pix[o+0] = uint8(cr >> 8)
					pix[o+1] = uint8(cg >> 8)
					pix[o+2] = uint8(cb >> 8)
					pix[o+3] = 255
				}
			}
		}
	}
	return w, h, pix, nil
}
