package shell

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"image/color"
	"math"
	"sync"

	"agentlite/internal/pixelart"
)

// psOutfitCount is the number of playable/NPC outfits with 3x3 sprite sheets.
const psOutfitCount = 6

//go:embed assets/pixelstroll/*.png assets/pixelstroll/index.json
var psAssetFS embed.FS

type psSprite struct {
	w, h     int
	pix      []uint8 // tightly packed RGBA (w*h*4)
	emissive bool
}

type psSpriteOpts struct {
	canopy    bool
	scale     float32
	inhale    bool
	mirror    bool
	lift      float32
	swayPx    float32
	swayStart float32
	decal     bool
	tintR     float32
	tintG     float32
	tintB     float32
	nightAmt  float32
	lampAmt   float32
}

type psAssetIndexEntry struct {
	W        int  `json:"w"`
	H        int  `json:"h"`
	Emissive bool `json:"emissive"`
}

var (
	psAtlasOnce sync.Once
	psAtlasMap  map[string]*psSprite
	psAtlasErr  error
)

func psSpriteAtlas() map[string]*psSprite {
	psAtlasOnce.Do(func() {
		psAtlasMap = make(map[string]*psSprite, 160)
		idxBytes, err := psAssetFS.ReadFile("assets/pixelstroll/index.json")
		if err != nil {
			psAtlasErr = fmt.Errorf("read pixelstroll index.json: %w", err)
			return
		}
		var idx map[string]psAssetIndexEntry
		if err := json.Unmarshal(idxBytes, &idx); err != nil {
			psAtlasErr = fmt.Errorf("parse pixelstroll index.json: %w", err)
			return
		}
		for name, meta := range idx {
			pngBytes, err := psAssetFS.ReadFile("assets/pixelstroll/" + name + ".png")
			if err != nil {
				psAtlasErr = fmt.Errorf("read sprite %s: %w", name, err)
				return
			}
			w, h, pix, err := pixelart.DecodeSpriteRGBA(bytes.NewReader(pngBytes))
			if err != nil {
				psAtlasErr = fmt.Errorf("decode sprite %s: %w", name, err)
				return
			}
			psAtlasMap[name] = &psSprite{
				w:        w,
				h:        h,
				pix:      pix,
				emissive: meta.Emissive,
			}
		}
	})
	return psAtlasMap
}

func psGetSprite(name string) *psSprite {
	return psSpriteAtlas()[name]
}

// buildFenceSprite programmatically paints a Kynseed-palette wooden picket fence
// sprite with 4x14 capped posts, dual 2px rails, and dark plum outline.
func buildFenceSprite(spanPx int, horizontal bool) *psSprite {
	outCol := pixelart.Outline
	woodDark := pixelart.PlankSeam
	woodMid := pixelart.Plank1
	woodLight := pixelart.Plank2
	woodHi := pixelart.PlankHi

	if horizontal {
		w := spanPx + 2
		h := 16 // 14px tall posts + 1px outline top & bottom
		pix := make([]uint8, w*h*4)
		setPx := func(x, y int, c color.RGBA) {
			if x < 0 || x >= w || y < 0 || y >= h {
				return
			}
			o := (y*w + x) * 4
			pix[o+0], pix[o+1], pix[o+2], pix[o+3] = c.R, c.G, c.B, 255
		}
		// Two horizontal 2px rails (y=5..6 and y=10..11) with top highlight & bottom seam
		for x := 1; x < w-1; x++ {
			for _, ry := range []int{5, 10} {
				setPx(x, ry-1, outCol)
				setPx(x, ry, woodHi)
				setPx(x, ry+1, woodMid)
				setPx(x, ry+2, outCol)
			}
		}
		// 4x14 capped wooden posts spaced cleanly along the span
		postStep := 18
		for px := 1; px <= w-5; px += postStep {
			drawFencePost(setPx, px, 1, outCol, woodDark, woodMid, woodLight, woodHi)
		}
		drawFencePost(setPx, w-5, 1, outCol, woodDark, woodMid, woodLight, woodHi)
		return &psSprite{w: w, h: h, pix: pix}
	}

	// Vertical fence running along Y (spanPx tall + 14px post height)
	w := 10
	h := spanPx + 14
	pix := make([]uint8, w*h*4)
	setPx := func(x, y int, c color.RGBA) {
		if x < 0 || x >= w || y < 0 || y >= h {
			return
		}
		o := (y*w + x) * 4
		pix[o+0], pix[o+1], pix[o+2], pix[o+3] = c.R, c.G, c.B, 255
	}
	// Dual vertical rails along center
	for y := 6; y < h-4; y++ {
		setPx(2, y, outCol)
		setPx(3, y, woodDark)
		setPx(4, y, woodMid)
		setPx(5, y, woodLight)
		setPx(6, y, woodHi)
		setPx(7, y, outCol)
	}
	// Capped 4x14 wooden posts spaced every 20px vertically
	for py := 1; py <= h-15; py += 20 {
		drawFencePost(setPx, 3, py, outCol, woodDark, woodMid, woodLight, woodHi)
	}
	drawFencePost(setPx, 3, h-15, outCol, woodDark, woodMid, woodLight, woodHi)
	return &psSprite{w: w, h: h, pix: pix}
}

func drawFencePost(setPx func(x, y int, c color.RGBA), x0, y0 int, outCol, dark, mid, light, hi color.RGBA) {
	// Outer 1px plum outline around 4x14 post
	for y := y0 - 1; y <= y0+14; y++ {
		setPx(x0-1, y, outCol)
		setPx(x0+4, y, outCol)
	}
	for x := x0; x < x0+4; x++ {
		setPx(x, y0-1, outCol)
		setPx(x, y0+14, outCol)
	}
	// Post cap (top 2 rows bright highlight + bevel)
	setPx(x0, y0, hi)
	setPx(x0+1, y0, hi)
	setPx(x0+2, y0, hi)
	setPx(x0+3, y0, light)
	setPx(x0, y0+1, light)
	setPx(x0+1, y0+1, hi)
	setPx(x0+2, y0+1, light)
	setPx(x0+3, y0+1, dark)
	// Post shaft
	for y := y0 + 2; y < y0+13; y++ {
		setPx(x0, y, light)
		setPx(x0+1, y, mid)
		setPx(x0+2, y, mid)
		setPx(x0+3, y, dark)
	}
	// Base shadow row
	for x := x0; x < x0+4; x++ {
		setPx(x, y0+13, dark)
	}
}

// buildBridgeRailSprite paints a crisp Kynseed-palette wooden bridge balustrade
// (thick posts + upper handrail + lower rail + plum outline) spanning spanPx wide.
func buildBridgeRailSprite(spanPx int) *psSprite {
	outCol := pixelart.Outline
	woodDark := pixelart.PlankSeam
	woodMid := pixelart.Plank1
	woodLight := pixelart.Plank2
	woodHi := pixelart.PlankHi

	w := spanPx + 2
	h := 18
	pix := make([]uint8, w*h*4)
	setPx := func(x, y int, c color.RGBA) {
		if x < 0 || x >= w || y < 0 || y >= h {
			return
		}
		o := (y*w + x) * 4
		pix[o+0], pix[o+1], pix[o+2], pix[o+3] = c.R, c.G, c.B, 255
	}
	// Upper handrail (y=4..6) and lower rail (y=10..11)
	for x := 1; x < w-1; x++ {
		setPx(x, 3, outCol)
		setPx(x, 4, woodHi)
		setPx(x, 5, woodLight)
		setPx(x, 6, woodDark)
		setPx(x, 7, outCol)

		setPx(x, 9, outCol)
		setPx(x, 10, woodLight)
		setPx(x, 11, woodMid)
		setPx(x, 12, outCol)
	}
	// Sturdy bridge posts every 22px + both ends
	for px := 1; px <= w-6; px += 22 {
		drawFencePost(setPx, px, 2, outCol, woodDark, woodMid, woodLight, woodHi)
	}
	drawFencePost(setPx, w-6, 2, outCol, woodDark, woodMid, woodLight, woodHi)
	return &psSprite{w: w, h: h, pix: pix}
}

// renderSprite blits a 2D Kynseed sprite into the shared depth buffer with exact
// grass-consistent depth sorting, integer sway, optional horizontal mirror, and
// day/night + emissive window/lamp lighting.
func (e *psEngine) renderSprite(camX, camY int, sp *psSprite, footX, footY float32, o psSpriteOpts) {
	if sp == nil || sp.w <= 0 || sp.h <= 0 {
		return
	}
	sw, sh := sp.w, sp.h
	if o.scale > 0 && o.scale != 1 {
		sw = max(1, int(float32(sw)*o.scale+0.5))
		sh = max(1, int(float32(sh)*o.scale+0.5))
	}
	baseX := int(footX+0.5) - sw/2
	baseY := int(footY-o.lift+0.5) - sh + 1

	// Fast frustum rejection (including max sway margin)
	swayMargin := int(math.Abs(float64(o.swayPx))) + 2
	if baseX+sw+swayMargin < camX || baseX-swayMargin >= camX+psViewW ||
		baseY+sh < camY || baseY >= camY+psViewH {
		return
	}

	pix := e.fb.Pix
	depth := e.depth
	sPix := sp.pix

	inCloud := o.nightAmt < 0.5 && e.cloudShadow(footX, footY) > 0.45
	wcx := max(0, min(psWorldW-1, int(footX)))
	wcy := max(0, min(psWorldH-1, int(footY)))
	lm := float32(e.lightMap[wcy*psWorldW+wcx]) * 0.01

	emissive := sp.emissive
	hasSway := o.swayPx != 0
	invH := float32(1.0)
	if sh > 1 {
		invH = 1.0 / float32(sh-1)
	}
	swayDenom := float32(1.0) - o.swayStart
	if swayDenom <= 0.01 {
		swayDenom = 0.01
	}

	rStart := max(0, camY-baseY)
	rEnd := min(sh, camY+psViewH-baseY)
	footDepthBase := footY * psCosE

	for row := rStart; row < rEnd; row++ {
		sy := baseY + row - camY
		var d float32
		if o.decal {
			d = float32(camY+sy)*psCosE + 0.3
		} else {
			hAbove := float32(sh-1-row) + o.lift
			d = footDepthBase + hAbove*psSinE
		}

		rowShift := 0
		lightShift := float32(1)
		if hasSway {
			frac := float32(sh-1-row) * invH
			if frac > o.swayStart {
				t := (frac - o.swayStart) / swayDenom
				bend := o.swayPx * t * t
				if o.canopy {
					// Fixed branch stiffness varies by layer. The trunk stays anchored.
					layer := psFastSin(float32(row)*0.21 + footX*0.07)
					bend = o.swayPx * t * (0.91 + 0.09*layer)
					lightShift += bend * layer * 0.025
				}
				rowShift = int(math.Round(float64(bend)))
			}
		}

		sxBase := baseX + rowShift - camX
		cStart := max(0, -sxBase)
		cEnd := min(sw, psViewW-sxBase)
		if cStart >= cEnd {
			continue
		}

		sample := row
		if o.inhale && row < sh*2/3 {
			if row == 0 {
				continue
			}
			sample--
		}
		if sh != sp.h {
			sample = (sample*sp.h + sp.h/2) / sh
		}

		for col := cStart; col < cEnd; col++ {
			srcCol := col
			if o.mirror {
				srcCol = sw - 1 - col
			}
			if sw != sp.w {
				srcCol = (srcCol*sp.w + sp.w/2) / sw
			}
			so := (sample*sp.w + srcCol) * 4
			if sPix[so+3] < 128 {
				continue
			}

			sx := sxBase + col
			pIdx := sy*psViewW + sx
			if d < depth[pIdx] {
				continue
			}
			depth[pIdx] = d

			r := float32(sPix[so]) * lightShift
			g := float32(sPix[so+1]) * lightShift
			b := float32(sPix[so+2]) * lightShift

			if emissive && r > 220 && g > 160 && b < 150 {
				if o.nightAmt > 0.15 || o.lampAmt > 0.35 {
					boost := 1.0 + 0.18*max(o.nightAmt, o.lampAmt)
					r = min(255, r*boost)
					g = min(255, g*boost*0.97)
				}
			} else {
				if inCloud {
					r *= 0.84
					g *= 0.84
					b *= 0.90
				}
				r, g, b = applyDayNightPixel(r, g, b, o.tintR, o.tintG, o.tintB, o.nightAmt, o.lampAmt, lm, false)
			}

			po := pIdx * 4
			pix[po+0] = psClampU8(r)
			pix[po+1] = psClampU8(g)
			pix[po+2] = psClampU8(b)
			pix[po+3] = 255
		}
	}
}

// renderCharacterSprite draws a 3x3 animated Kynseed character sprite with
// cardinal snapping, discrete 4-frame walk cycle [0,1,0,2], and west mirroring.
func (e *psEngine) renderCharacterSprite(camX, camY int, wx, wy float32, outfit int, facing, walkPhase float32, moving, isProtagonist bool, tintR, tintG, tintB, nightAmt, lampAmt float32) {
	scale := float32(1)
	if e.scene == "ridge" {
		scale -= 0.17 * clampF32((485-wy)/253, 0, 1)
	}
	oi := psMod(outfit, psOutfitCount)
	dir := snapCardinalDir(facing)
	dirIdx := 0 // 0=down, 1=right, 2=up
	mirror := false
	switch dir {
	case 0:
		dirIdx = 0
	case 1:
		dirIdx = 1
	case 2:
		dirIdx = 2
	case 3:
		dirIdx = 1
		mirror = true
	}
	frameIdx := 0
	if moving {
		switch int(walkPhase) & 3 {
		case 1:
			frameIdx = 1
		case 3:
			frameIdx = 2
		}
	}
	sp := e.charSprites[oi][dirIdx][frameIdx]
	if sp == nil {
		return
	}
	lift := float32(0)
	if moving && e.scene == "" && psOnStairs(wx, wy) {
		lift = 1.8 * float32(math.Abs(float64(psFastSin(walkPhase*1.57))))
	}
	e.renderSprite(camX, camY, sp, wx, wy, psSpriteOpts{
		scale: scale, lift: lift, inhale: !moving && psFastSin(e.simTime*2.59+wx*0.13+wy*0.04) > 0.4,
		mirror:   mirror,
		tintR:    tintR,
		tintG:    tintG,
		tintB:    tintB,
		nightAmt: nightAmt,
		lampAmt:  lampAmt,
	})
	if isProtagonist {
		e.renderProtagonistChevron(camX, camY, wx, wy, float32(sp.h)*scale+lift+8.0+psFastSin(e.simTime*4.5)*2.0)
	}
}

// renderAnimalSprite draws a 3-view Q-version Kynseed farm animal (or courier cat).
func (e *psEngine) renderAnimalSprite(camX, camY int, wx, wy float32, kind string, facing, phase float32, moving bool, tintR, tintG, tintB, nightAmt, lampAmt float32) {
	views, ok := e.animalSprites[kind]
	if !ok {
		views = e.animalSprites["dog_shiba"]
	}
	dir := snapCardinalDir(facing)
	dirIdx := 0
	mirror := false
	switch dir {
	case 0:
		dirIdx = 0
	case 1:
		dirIdx = 1
	case 2:
		dirIdx = 2
	case 3:
		dirIdx = 1
		mirror = true
	}
	poses := views[dirIdx]
	sp := poses.rest
	if moving {
		sp = poses.walk[int(phase*8)&7]
	} else if psFastSin(e.simTime*2.7+wx*0.13+wy*0.07) > 0.36 {
		sp = poses.breathe
	}
	e.renderSprite(camX, camY, sp, wx, wy, psSpriteOpts{
		mirror:   mirror,
		tintR:    tintR,
		tintG:    tintG,
		tintB:    tintB,
		nightAmt: nightAmt,
		lampAmt:  lampAmt,
	})
}
