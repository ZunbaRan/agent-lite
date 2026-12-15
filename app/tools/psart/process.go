package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"agentlite/internal/pixelart"
)

type manifestScale struct {
	Ref    int `json:"ref"`
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
}

type manifestGroup struct {
	Indices []int `json:"indices"`
	Ref     int   `json:"ref"`
	Width   int   `json:"width,omitempty"`
	Height  int   `json:"height,omitempty"`
}

type manifestItem struct {
	Raw         string          `json:"raw"`
	Names       []string        `json:"names"`
	Scale       manifestScale   `json:"scale"`
	Groups      []manifestGroup `json:"groups,omitempty"`
	FlipIndices []int           `json:"flipIndices,omitempty"`
	MergeGap    int             `json:"mergeGap"`
	Outline     bool            `json:"outline"`
	Emissive    bool            `json:"emissive"`
	Frames      bool            `json:"frames"`
	BgTol       float64         `json:"bgTol,omitempty"`
	MinArea     int             `json:"minArea,omitempty"`
	RowTol      float64         `json:"rowTol,omitempty"`
}

type indexEntry struct {
	W        int  `json:"w"`
	H        int  `json:"h"`
	Emissive bool `json:"emissive,omitempty"`
}

type processedSprite struct {
	name     string
	img      *image.Paletted
	emissive bool
}

func runProcess(args []string) error {
	fs := flag.NewFlagSet("process", flag.ContinueOnError)
	manifestFlag := fs.String("manifest", "", "path to manifest.json")
	rawFlag := fs.String("raw", "", "directory containing raw generated PNG/JPG images")
	outFlag := fs.String("out", "", "output directory for paletted PNG sprites and index.json")
	debugFlag := fs.String("debug", "", "output directory for debug images and contact.png")
	onlyFlag := fs.String("only", "", "optional comma-separated raw filenames to process (debug/iteration)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *manifestFlag == "" || *rawFlag == "" || *outFlag == "" {
		return fmt.Errorf("-manifest, -raw, and -out are required")
	}

	rawData, err := os.ReadFile(*manifestFlag)
	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}
	var items []manifestItem
	if err := json.Unmarshal(rawData, &items); err != nil {
		return fmt.Errorf("parse manifest: %w", err)
	}

	onlySet := map[string]bool{}
	if strings.TrimSpace(*onlyFlag) != "" {
		for _, s := range strings.Split(*onlyFlag, ",") {
			s = strings.TrimSpace(s)
			if s != "" {
				onlySet[s] = true
			}
		}
	}

	if err := os.MkdirAll(*outFlag, 0o755); err != nil {
		return err
	}
	if *debugFlag != "" {
		if err := os.MkdirAll(*debugFlag, 0o755); err != nil {
			return err
		}
	}

	index := make(map[string]indexEntry)
	if len(onlySet) > 0 {
		// Preserve existing index entries when doing partial -only run
		if prev, err := os.ReadFile(filepath.Join(*outFlag, "index.json")); err == nil {
			_ = json.Unmarshal(prev, &index)
		}
	}

	var allSprites []processedSprite
	var errs []string

	for _, item := range items {
		if len(onlySet) > 0 && !onlySet[item.Raw] {
			continue
		}
		rawPath := filepath.Join(*rawFlag, item.Raw)
		sprites, err := processItem(rawPath, item, *debugFlag)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", item.Raw, err))
			continue
		}
		for _, sp := range sprites {
			outPath := filepath.Join(*outFlag, sp.name+".png")
			if err := pixelart.WritePalettedPNG(outPath, sp.img); err != nil {
				return fmt.Errorf("write %s: %w", outPath, err)
			}
			b := sp.img.Bounds()
			index[sp.name] = indexEntry{W: b.Dx(), H: b.Dy(), Emissive: sp.emissive}
			allSprites = append(allSprites, sp)
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("%d manifest item(s) failed:\n  - %s", len(errs), strings.Join(errs, "\n  - "))
	}

	// Write sorted index.json
	idxBytes, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*outFlag, "index.json"), append(idxBytes, '\n'), 0o644); err != nil {
		return err
	}

	if *debugFlag != "" && len(allSprites) > 0 {
		contactPath := filepath.Join(*debugFlag, "contact.png")
		if err := writeContactSheet(contactPath, allSprites); err != nil {
			return err
		}
		fmt.Printf("Wrote contact sheet (%d sprites): %s\n", len(allSprites), contactPath)
	}

	fmt.Printf("Processed %d sprites into %s (index entries: %d)\n", len(allSprites), *outFlag, len(index))
	return nil
}

type compBox struct {
	id   int
	rect image.Rectangle
	area int
}

func processItem(rawPath string, item manifestItem, debugDir string) ([]processedSprite, error) {
	srcImg, err := decodeAnyImage(rawPath)
	if err != nil {
		return nil, err
	}
	b := srcImg.Bounds()
	w, h := b.Dx(), b.Dy()
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, bl, a := srcImg.At(b.Min.X+x, b.Min.Y+y).RGBA()
			rgba.SetRGBA(x, y, color.RGBA{
				R: uint8(r >> 8),
				G: uint8(g >> 8),
				B: uint8(bl >> 8),
				A: uint8(a >> 8),
			})
		}
	}

	// 1. Background removal: border median color + flood-fill (OKLab < bgTol) + inner magenta (< 0.08)
	bgTol := item.BgTol
	if bgTol <= 0 {
		bgTol = 0.12
	}
	bgColor := borderMedianColor(rgba)
	bgLab := pixelart.RGBAToOKLab(bgColor)
	magentaLab := pixelart.RGBAToOKLab(color.RGBA{255, 0, 255, 255})

	isBg := make([]bool, w*h)
	pixLabs := make([]pixelart.Lab, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := rgba.RGBAAt(x, y)
			pixLabs[y*w+x] = pixelart.RGBAToOKLab(c)
			if c.A < 128 {
				isBg[y*w+x] = true
			}
		}
	}

	// Flood-fill from image border
	queue := make([]int, 0, (w+h)*4)
	tryPush := func(x, y int) {
		idx := y*w + x
		if isBg[idx] {
			return
		}
		if pixelart.Dist(pixLabs[idx], bgLab) < bgTol {
			isBg[idx] = true
			queue = append(queue, idx)
		}
	}
	for x := 0; x < w; x++ {
		tryPush(x, 0)
		tryPush(x, h-1)
	}
	for y := 1; y < h-1; y++ {
		tryPush(0, y)
		tryPush(w-1, y)
	}
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		cx, cy := cur%w, cur/w
		if cx > 0 {
			tryPush(cx-1, cy)
		}
		if cx+1 < w {
			tryPush(cx+1, cy)
		}
		if cy > 0 {
			tryPush(cx, cy-1)
		}
		if cy+1 < h {
			tryPush(cx, cy+1)
		}
	}

	// Enclosed magenta holes
	for i := range isBg {
		if !isBg[i] && pixelart.Dist(pixLabs[i], magentaLab) < 0.08 {
			isBg[i] = true
		}
	}

	// 2. Dilate by mergeGap and find 8-connected components
	fg := make([]bool, w*h)
	for i := range fg {
		fg[i] = !isBg[i]
	}
	gap := item.MergeGap
	if gap < 0 {
		gap = 0
	}
	dilated := dilateMask(fg, w, h, gap)

	labels := make([]int, w*h)
	nextLabel := 0
	bfsQ := make([]int, 0, 1024)
	for i := 0; i < w*h; i++ {
		if !dilated[i] || labels[i] != 0 {
			continue
		}
		nextLabel++
		labels[i] = nextLabel
		bfsQ = bfsQ[:0]
		bfsQ = append(bfsQ, i)
		for head := 0; head < len(bfsQ); head++ {
			cur := bfsQ[head]
			cx, cy := cur%w, cur/w
			for dy := -1; dy <= 1; dy++ {
				ny := cy + dy
				if ny < 0 || ny >= h {
					continue
				}
				for dx := -1; dx <= 1; dx++ {
					if dx == 0 && dy == 0 {
						continue
					}
					nx := cx + dx
					if nx < 0 || nx >= w {
						continue
					}
					nIdx := ny*w + nx
					if dilated[nIdx] && labels[nIdx] == 0 {
						labels[nIdx] = nextLabel
						bfsQ = append(bfsQ, nIdx)
					}
				}
			}
		}
	}

	// Compute tight bounding boxes on actual foreground pixels
	boxes := make([]compBox, nextLabel+1)
	for i := range boxes {
		boxes[i] = compBox{id: i, rect: image.Rectangle{Min: image.Pt(w, h), Max: image.Pt(0, 0)}}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			idx := y*w + x
			if !fg[idx] {
				continue
			}
			lb := labels[idx]
			if lb == 0 {
				continue
			}
			cb := &boxes[lb]
			cb.area++
			if x < cb.rect.Min.X {
				cb.rect.Min.X = x
			}
			if y < cb.rect.Min.Y {
				cb.rect.Min.Y = y
			}
			if x+1 > cb.rect.Max.X {
				cb.rect.Max.X = x + 1
			}
			if y+1 > cb.rect.Max.Y {
				cb.rect.Max.Y = y + 1
			}
		}
	}

	minArea := item.MinArea
	if minArea <= 0 {
		minArea = max(36, (w*h)/4000)
	}
	comps := make([]compBox, 0, nextLabel)
	for lb := 1; lb <= nextLabel; lb++ {
		if boxes[lb].area >= minArea && boxes[lb].rect.Dx() >= 4 && boxes[lb].rect.Dy() >= 4 {
			comps = append(comps, boxes[lb])
		}
	}

	// Sort components by row (y-clustering with tolerance = rowTol * medianHeight), then by x
	rowTol := item.RowTol
	if rowTol <= 0 {
		rowTol = 0.5
	}
	comps = sortComponentsByRow(comps, rowTol)

	if len(comps) != len(item.Names) {
		if debugDir != "" {
			stem := strings.TrimSuffix(filepath.Base(item.Raw), filepath.Ext(item.Raw))
			_ = writeDebugBoxes(filepath.Join(debugDir, stem+"_err.png"), rgba, isBg, comps)
		}
		return nil, fmt.Errorf("found %d component(s), expected %d (%v)", len(comps), len(item.Names), item.Names)
	}

	// 3. Compute scale per component (uniform scale for sheet, or per-group uniform scale)
	scales := make([]float64, len(comps))
	if len(item.Groups) > 0 {
		for _, grp := range item.Groups {
			if grp.Ref < 0 || grp.Ref >= len(comps) {
				return nil, fmt.Errorf("invalid group ref %d", grp.Ref)
			}
			s, err := computeScale(comps[grp.Ref].rect, grp.Width, grp.Height)
			if err != nil {
				return nil, err
			}
			for _, idx := range grp.Indices {
				if idx < 0 || idx >= len(comps) {
					return nil, fmt.Errorf("invalid group index %d", idx)
				}
				scales[idx] = s
			}
		}
		// Fallback for any unassigned index
		for i := range scales {
			if scales[i] == 0 {
				s, err := computeScale(comps[item.Scale.Ref].rect, item.Scale.Width, item.Scale.Height)
				if err != nil {
					return nil, err
				}
				scales[i] = s
			}
		}
	} else {
		if item.Scale.Ref < 0 || item.Scale.Ref >= len(comps) {
			return nil, fmt.Errorf("invalid scale.ref %d for %d components", item.Scale.Ref, len(comps))
		}
		s, err := computeScale(comps[item.Scale.Ref].rect, item.Scale.Width, item.Scale.Height)
		if err != nil {
			return nil, err
		}
		for i := range scales {
			scales[i] = s
		}
	}

	// 4-6. Downsample + quantize + despeckle + outline (+ optional horizontal flip)
	flipSet := make(map[int]bool, len(item.FlipIndices))
	for _, fi := range item.FlipIndices {
		flipSet[fi] = true
	}
	results := make([]processedSprite, len(comps))
	for i, cb := range comps {
		palImg := downsampleComponent(rgba, fg, labels, cb, scales[i], w)
		despecklePaletted(palImg)
		if item.Outline {
			applyHueShiftedOutline(palImg)
		}
		if flipSet[i] {
			flipPalettedHorizontal(palImg)
		}
		results[i] = processedSprite{
			name:     item.Names[i],
			img:      palImg,
			emissive: item.Emissive,
		}
	}

	// 7. Pad frames to uniform canvas, bottom-center aligned
	if item.Frames && len(results) > 1 {
		maxW, maxH := 0, 0
		for _, r := range results {
			rb := r.img.Bounds()
			if rb.Dx() > maxW {
				maxW = rb.Dx()
			}
			if rb.Dy() > maxH {
				maxH = rb.Dy()
			}
		}
		for i := range results {
			src := results[i].img
			sb := src.Bounds()
			dst := pixelart.NewPaletted(maxW, maxH)
			offX := (maxW - sb.Dx()) / 2
			offY := maxH - sb.Dy()
			for y := 0; y < sb.Dy(); y++ {
				for x := 0; x < sb.Dx(); x++ {
					dst.SetColorIndex(offX+x, offY+y, src.ColorIndexAt(x, y))
				}
			}
			results[i].img = dst
		}
	}

	return results, nil
}

func computeScale(ref image.Rectangle, targetW, targetH int) (float64, error) {
	if targetW > 0 {
		return float64(targetW) / float64(ref.Dx()), nil
	}
	if targetH > 0 {
		return float64(targetH) / float64(ref.Dy()), nil
	}
	return 0, fmt.Errorf("scale must specify width or height")
}

func borderMedianColor(img *image.RGBA) color.RGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	n := 2*w + 2*h
	rs := make([]int, 0, n)
	gs := make([]int, 0, n)
	bs := make([]int, 0, n)
	add := func(x, y int) {
		c := img.RGBAAt(x, y)
		rs = append(rs, int(c.R))
		gs = append(gs, int(c.G))
		bs = append(bs, int(c.B))
	}
	for x := 0; x < w; x++ {
		add(x, 0)
		add(x, h-1)
	}
	for y := 1; y < h-1; y++ {
		add(0, y)
		add(w-1, y)
	}
	sort.Ints(rs)
	sort.Ints(gs)
	sort.Ints(bs)
	mid := len(rs) / 2
	return color.RGBA{R: uint8(rs[mid]), G: uint8(gs[mid]), B: uint8(bs[mid]), A: 255}
}

func dilateMask(src []bool, w, h, r int) []bool {
	if r <= 0 {
		out := make([]bool, len(src))
		copy(out, src)
		return out
	}
	// Separable horizontal then vertical pass using sliding sum (O(w*h))
	tmp := make([]bool, w*h)
	for y := 0; y < h; y++ {
		row := y * w
		cnt := 0
		for x := 0; x <= r && x < w; x++ {
			if src[row+x] {
				cnt++
			}
		}
		for x := 0; x < w; x++ {
			tmp[row+x] = cnt > 0
			if x-r >= 0 && src[row+x-r] {
				cnt--
			}
			if x+r+1 < w && src[row+x+r+1] {
				cnt++
			}
		}
	}
	out := make([]bool, w*h)
	for x := 0; x < w; x++ {
		cnt := 0
		for y := 0; y <= r && y < h; y++ {
			if tmp[y*w+x] {
				cnt++
			}
		}
		for y := 0; y < h; y++ {
			out[y*w+x] = cnt > 0
			if y-r >= 0 && tmp[(y-r)*w+x] {
				cnt--
			}
			if y+r+1 < h && tmp[(y+r+1)*w+x] {
				cnt++
			}
		}
	}
	return out
}

func sortComponentsByRow(comps []compBox, rowTol float64) []compBox {
	if len(comps) <= 1 {
		return comps
	}
	heights := make([]int, len(comps))
	for i, c := range comps {
		heights[i] = c.rect.Dy()
	}
	sort.Ints(heights)
	medH := float64(heights[len(heights)/2])
	tol := rowTol * medH

	sort.Slice(comps, func(i, j int) bool {
		ci := float64(comps[i].rect.Min.Y+comps[i].rect.Max.Y) * 0.5
		cj := float64(comps[j].rect.Min.Y+comps[j].rect.Max.Y) * 0.5
		return ci < cj
	})

	type row struct {
		sumY  float64
		items []compBox
	}
	var rows []row
	for _, c := range comps {
		cy := float64(c.rect.Min.Y+c.rect.Max.Y) * 0.5
		if len(rows) == 0 {
			rows = append(rows, row{sumY: cy, items: []compBox{c}})
			continue
		}
		last := &rows[len(rows)-1]
		meanY := last.sumY / float64(len(last.items))
		if math.Abs(cy-meanY) <= tol {
			last.items = append(last.items, c)
			last.sumY += cy
		} else {
			rows = append(rows, row{sumY: cy, items: []compBox{c}})
		}
	}

	out := make([]compBox, 0, len(comps))
	for _, r := range rows {
		sort.Slice(r.items, func(i, j int) bool {
			xi := r.items[i].rect.Min.X + r.items[i].rect.Max.X
			xj := r.items[j].rect.Min.X + r.items[j].rect.Max.X
			return xi < xj
		})
		out = append(out, r.items...)
	}
	return out
}

func downsampleComponent(rgba *image.RGBA, fg []bool, labels []int, cb compBox, scale float64, imgW int) *image.Paletted {
	r := cb.rect
	sw, sh := r.Dx(), r.Dy()
	tw := max(1, int(math.Round(float64(sw)*scale)))
	th := max(1, int(math.Round(float64(sh)*scale)))

	// Quantize source bounding region first (only pixels belonging to cb.id)
	qSrc := make([]uint8, sw*sh)
	for sy := 0; sy < sh; sy++ {
		wy := r.Min.Y + sy
		for sx := 0; sx < sw; sx++ {
			wx := r.Min.X + sx
			idx := wy*imgW + wx
			if fg[idx] && labels[idx] == cb.id {
				qSrc[sy*sw+sx] = pixelart.Nearest(rgba.RGBAAt(wx, wy))
			}
		}
	}

	dst := pixelart.NewPaletted(tw, th)
	invScale := 1.0 / scale
	var counts [256]int

	for ty := 0; ty < th; ty++ {
		sy0 := int(math.Floor(float64(ty) * invScale))
		sy1 := int(math.Ceil(float64(ty+1) * invScale))
		if sy0 < 0 {
			sy0 = 0
		}
		if sy1 > sh {
			sy1 = sh
		}
		if sy1 <= sy0 {
			sy1 = min(sh, sy0+1)
		}
		for tx := 0; tx < tw; tx++ {
			sx0 := int(math.Floor(float64(tx) * invScale))
			sx1 := int(math.Ceil(float64(tx+1) * invScale))
			if sx0 < 0 {
				sx0 = 0
			}
			if sx1 > sw {
				sx1 = sw
			}
			if sx1 <= sx0 {
				sx1 = min(sw, sx0+1)
			}

			total := 0
			trans := 0
			used := make([]uint8, 0, 16)
			for sy := sy0; sy < sy1; sy++ {
				row := sy * sw
				for sx := sx0; sx < sx1; sx++ {
					total++
					ci := qSrc[row+sx]
					if ci == 0 {
						trans++
					} else {
						if counts[ci] == 0 {
							used = append(used, ci)
						}
						counts[ci]++
					}
				}
			}

			var picked uint8
			if trans*2 > total {
				picked = 0
			} else {
				bestC := -1
				for _, ci := range used {
					if counts[ci] > bestC {
						bestC = counts[ci]
						picked = ci
					}
					counts[ci] = 0
				}
			}
			for _, ci := range used {
				counts[ci] = 0
			}
			dst.SetColorIndex(tx, ty, picked)
		}
	}
	return dst
}

func despecklePaletted(img *image.Paletted) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	orig := make([]uint8, len(img.Pix))
	copy(orig, img.Pix)

	at := func(x, y int) uint8 {
		if x < 0 || x >= w || y < 0 || y >= h {
			return 0
		}
		return orig[y*img.Stride+x]
	}

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			cur := at(x, y)
			ns := [4]uint8{at(x-1, y), at(x+1, y), at(x, y-1), at(x, y+1)}
			if cur == 0 {
				// Fill single interior transparent hole surrounded by 4 opaque pixels
				if x > 0 && x < w-1 && y > 0 && y < h-1 && ns[0] != 0 && ns[1] != 0 && ns[2] != 0 && ns[3] != 0 {
					maj := ns[0]
					bestN := 1
					for i := 0; i < 4; i++ {
						cnt := 0
						for j := 0; j < 4; j++ {
							if ns[j] == ns[i] {
								cnt++
							}
						}
						if cnt > bestN {
							bestN = cnt
							maj = ns[i]
						}
					}
					img.SetColorIndex(x, y, maj)
				}
				continue
			}

			// Opaque orphan pixel: all 4 neighbors differ from cur, and >= 3 share same color
			allDiff := ns[0] != cur && ns[1] != cur && ns[2] != cur && ns[3] != cur
			if !allDiff {
				continue
			}
			for i := 0; i < 4; i++ {
				if ns[i] == 0 {
					continue
				}
				cnt := 0
				for j := 0; j < 4; j++ {
					if ns[j] == ns[i] {
						cnt++
					}
				}
				if cnt >= 3 {
					img.SetColorIndex(x, y, ns[i])
					break
				}
			}
		}
	}
}

func flipPalettedHorizontal(img *image.Paletted) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	for y := 0; y < h; y++ {
		row := y * img.Stride
		for x := 0; x < w/2; x++ {
			img.Pix[row+x], img.Pix[row+w-1-x] = img.Pix[row+w-1-x], img.Pix[row+x]
		}
	}
}

func applyHueShiftedOutline(img *image.Paletted) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	orig := make([]uint8, len(img.Pix))
	copy(orig, img.Pix)

	at := func(x, y int) uint8 {
		if x < 0 || x >= w || y < 0 || y >= h {
			return 0
		}
		return orig[y*img.Stride+x]
	}

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			cur := at(x, y)
			if cur == 0 {
				continue
			}
			// Edge pixel adjacent to transparent (or border)
			if at(x-1, y) != 0 && at(x+1, y) != 0 && at(x, y-1) != 0 && at(x, y+1) != 0 {
				continue
			}
			lab := pixelart.RGBAToOKLab(pixelart.MasterPalette[cur])
			if lab.L < 0.30 {
				continue
			}
			dark := pixelart.Lab{
				L: lab.L * 0.55,
				A: lab.A + 0.01,
				B: lab.B - 0.02,
			}
			img.SetColorIndex(x, y, pixelart.NearestOKLab(dark))
		}
	}
}

func writeDebugBoxes(path string, rgba *image.RGBA, isBg []bool, comps []compBox) error {
	b := rgba.Bounds()
	w, h := b.Dx(), b.Dy()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if isBg[y*w+x] {
				if ((x/8)+(y/8))&1 == 0 {
					out.SetRGBA(x, y, color.RGBA{40, 40, 48, 255})
				} else {
					out.SetRGBA(x, y, color.RGBA{56, 56, 66, 255})
				}
			} else {
				out.SetRGBA(x, y, rgba.RGBAAt(x, y))
			}
		}
	}
	red := color.RGBA{255, 60, 60, 255}
	for _, cb := range comps {
		r := cb.rect
		for x := r.Min.X; x < r.Max.X; x++ {
			for t := 0; t < 2; t++ {
				if r.Min.Y+t < h {
					out.SetRGBA(x, r.Min.Y+t, red)
				}
				if r.Max.Y-1-t >= 0 {
					out.SetRGBA(x, r.Max.Y-1-t, red)
				}
			}
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for t := 0; t < 2; t++ {
				if r.Min.X+t < w {
					out.SetRGBA(r.Min.X+t, y, red)
				}
				if r.Max.X-1-t >= 0 {
					out.SetRGBA(r.Max.X-1-t, y, red)
				}
			}
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, out)
}

func writeContactSheet(path string, sprites []processedSprite) error {
	const zoom = 3
	const pad = 12
	const maxRowW = 2400

	// Shelf-pack sprites at 3x zoom
	type placement struct {
		sp   processedSprite
		x, y int
	}
	var placed []placement
	curX, curY, rowH := pad, pad, 0
	sheetW := 0

	for _, sp := range sprites {
		b := sp.img.Bounds()
		sw := b.Dx() * zoom
		sh := b.Dy() * zoom
		if curX > pad && curX+sw+pad > maxRowW {
			curX = pad
			curY += rowH + pad
			rowH = 0
		}
		placed = append(placed, placement{sp: sp, x: curX, y: curY})
		curX += sw + pad
		if curX > sheetW {
			sheetW = curX
		}
		if sh > rowH {
			rowH = sh
		}
	}
	sheetH := curY + rowH + pad
	if sheetW < 64 {
		sheetW = 64
	}
	if sheetH < 64 {
		sheetH = 64
	}

	out := image.NewRGBA(image.Rect(0, 0, sheetW, sheetH))
	// Subtle checkerboard background
	for y := 0; y < sheetH; y++ {
		for x := 0; x < sheetW; x++ {
			if ((x/12)+(y/12))&1 == 0 {
				out.SetRGBA(x, y, color.RGBA{58, 66, 62, 255})
			} else {
				out.SetRGBA(x, y, color.RGBA{70, 78, 74, 255})
			}
		}
	}

	for _, pl := range placed {
		src := pl.sp.img
		sb := src.Bounds()
		// Draw faint border around each sprite cell
		border := color.RGBA{130, 145, 140, 255}
		x0, y0 := pl.x-1, pl.y-1
		x1, y1 := pl.x+sb.Dx()*zoom, pl.y+sb.Dy()*zoom
		for x := x0; x <= x1; x++ {
			if x >= 0 && x < sheetW {
				if y0 >= 0 && y0 < sheetH {
					out.SetRGBA(x, y0, border)
				}
				if y1 >= 0 && y1 < sheetH {
					out.SetRGBA(x, y1, border)
				}
			}
		}
		for y := y0; y <= y1; y++ {
			if y >= 0 && y < sheetH {
				if x0 >= 0 && x0 < sheetW {
					out.SetRGBA(x0, y, border)
				}
				if x1 >= 0 && x1 < sheetW {
					out.SetRGBA(x1, y, border)
				}
			}
		}
		for sy := 0; sy < sb.Dy(); sy++ {
			for sx := 0; sx < sb.Dx(); sx++ {
				ci := src.ColorIndexAt(sx, sy)
				if ci == 0 {
					continue
				}
				c := pixelart.MasterPalette[ci]
				for dy := 0; dy < zoom; dy++ {
					for dx := 0; dx < zoom; dx++ {
						out.SetRGBA(pl.x+sx*zoom+dx, pl.y+sy*zoom+dy, c)
					}
				}
			}
		}
	}

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, out)
}
