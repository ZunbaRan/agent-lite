package shell

import (
	"bytes"
	"image"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// metalSafeMaxSide stays comfortably below Apple Metal's 16384px 2D texture
	// dimension limit while avoiding giant single-allocation GPU surfaces on
	// full-page webpage screenshots or long document stitches.
	metalSafeTriggerHeight = 4096
	metalSafeTileHeight    = 2048
)

// SliceTallImage splits images taller than maxTileH (or > metalSafeTriggerHeight)
// into contiguous horizontal strips so Metal never hits its 16384px texture cap.
// Images within normal height bounds return a single-element slice with zero copy.
func SliceTallImage(img image.Image, maxTileH int) []image.Image {
	if img == nil {
		return nil
	}
	if maxTileH <= 0 {
		maxTileH = metalSafeTileHeight
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	if h <= metalSafeTriggerHeight && h <= maxTileH*2 {
		return []image.Image{img}
	}

	type subImager interface {
		SubImage(r image.Rectangle) image.Image
	}
	si, canSub := img.(subImager)
	var tiles []image.Image
	for y := b.Min.Y; y < b.Max.Y; y += maxTileH {
		yEnd := min(y+maxTileH, b.Max.Y)
		rect := image.Rect(b.Min.X, y, b.Max.X, yEnd)
		if canSub {
			// Copy into a zero-origin NRGBA strip so GPU upload reads contiguous stride.
			sub := si.SubImage(rect)
			dst := image.NewNRGBA(image.Rect(0, 0, w, yEnd-y))
			draw.Draw(dst, dst.Bounds(), sub, rect.Min, draw.Src)
			tiles = append(tiles, dst)
		} else {
			dst := image.NewNRGBA(image.Rect(0, 0, w, yEnd-y))
			draw.Draw(dst, dst.Bounds(), img, rect.Min, draw.Src)
			tiles = append(tiles, dst)
		}
	}
	return tiles
}

// DecodeTallBitmapTiles decodes raw image bytes and returns 1 or more GPU-safe
// vertical tile bitmaps along with the full logical (width, height).
func DecodeTallBitmapTiles(raw []byte) (tiles []*ui.Bitmap, width int, height int, err error) {
	cfg, _, cfgErr := image.DecodeConfig(bytes.NewReader(raw))
	if cfgErr == nil && cfg.Height <= metalSafeTriggerHeight && cfg.Width <= metalSafeTriggerHeight {
		bm, decErr := ui.DecodeBitmap(raw)
		if decErr != nil {
			return nil, 0, 0, decErr
		}
		w, h := bm.Size()
		return []*ui.Bitmap{bm}, w, h, nil
	}
	img, _, decErr := image.Decode(bytes.NewReader(raw))
	if decErr != nil {
		return nil, 0, 0, decErr
	}
	b := img.Bounds()
	strips := SliceTallImage(img, metalSafeTileHeight)
	out := make([]*ui.Bitmap, 0, len(strips))
	for _, st := range strips {
		out = append(out, ui.NewBitmap(st))
	}
	return out, b.Dx(), b.Dy(), nil
}

// renderTiledBitmaps renders a vertical stack of sliced bitmap strips seamlessly
// inside a scrollable container when an image exceeds normal viewport height.
func renderTiledBitmaps(tiles []*ui.Bitmap) {
	if len(tiles) == 0 {
		return
	}
	if len(tiles) == 1 {
		ui.Image(tiles[0]).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill))
		return
	}
	ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
			for i, bm := range tiles {
				_, th := bm.Size()
				ui.Image(bm).Fit(ui.Contain).Key(i).Style(style.Width(style.Fill), style.Height(float32(th)))
			}
		})
	})
}

// TrimOffscreen evicts decoded thumbnail bitmaps not present in keepHashes when
// the cache holds more than maxIdleEntries items, keeping long visual sessions lean
// while preserving on-disk thumbnails for instant re-decode on scroll back.
func (c *artifactThumbCache) TrimOffscreen(keepHashes map[string]bool, maxIdleEntries int) int {
	if c == nil {
		return 0
	}
	if maxIdleEntries <= 0 {
		maxIdleEntries = 24
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) <= maxIdleEntries {
		return 0
	}
	evicted := 0
	for el := c.lru.Back(); el != nil && len(c.items) > maxIdleEntries; {
		prev := el.Prev()
		it := el.Value.(thumbItem)
		if keepHashes != nil && keepHashes[it.key.hash] {
			el = prev
			continue
		}
		c.lru.Remove(el)
		delete(c.items, it.key)
		c.used -= it.cost
		if it.bitmap != nil {
			it.bitmap.ReleasePixels()
		}
		evicted++
		el = prev
	}
	if c.used < 0 {
		c.used = 0
	}
	return evicted
}
