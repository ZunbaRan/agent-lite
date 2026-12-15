package main

import (
	"bytes"
	"flag"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"

	_ "golang.org/x/image/webp"

	"agentlite/internal/pixelart"
)

func runPalette(args []string) error {
	fs := flag.NewFlagSet("palette", flag.ContinueOnError)
	refsFlag := fs.String("refs", "", "comma-separated reference image paths")
	kFlag := fs.Int("k", 40, "number of k-means clusters to extract")
	outFlag := fs.String("out", "internal/pixelart/palette_gen.go", "output Go file path")
	swatchFlag := fs.String("swatch", "", "optional swatch PNG output path")
	samplesFlag := fs.Int("samples", 200000, "total pixels to sample across references")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*refsFlag) == "" {
		return fmt.Errorf("-refs is required")
	}
	refPaths := strings.Split(*refsFlag, ",")
	rng := rand.New(rand.NewSource(42))

	perImg := *samplesFlag / len(refPaths)
	if perImg < 1000 {
		perImg = 1000
	}

	samples := make([]pixelart.Lab, 0, perImg*len(refPaths))
	for _, p := range refPaths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		img, err := decodeAnyImage(p)
		if err != nil {
			return fmt.Errorf("read ref %s: %w", p, err)
		}
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		for i := 0; i < perImg; i++ {
			x := b.Min.X + rng.Intn(w)
			y := b.Min.Y + rng.Intn(h)
			r, g, bl, a := img.At(x, y).RGBA()
			if a < 0x8000 {
				continue
			}
			c := color.RGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(bl >> 8), A: 255}
			samples = append(samples, pixelart.RGBAToOKLab(c))
		}
	}
	if len(samples) == 0 {
		return fmt.Errorf("no opaque pixels sampled")
	}

	k := *kFlag
	if k > len(samples) {
		k = len(samples)
	}

	// k-means++ initialization in OKLab space
	centers := make([]pixelart.Lab, 0, k)
	centers = append(centers, samples[rng.Intn(len(samples))])
	minDistSq := make([]float64, len(samples))
	for i := range minDistSq {
		minDistSq[i] = math.MaxFloat64
	}
	for len(centers) < k {
		last := centers[len(centers)-1]
		var total float64
		for i, s := range samples {
			d := pixelart.DistSq(s, last)
			if d < minDistSq[i] {
				minDistSq[i] = d
			}
			total += minDistSq[i]
		}
		if total <= 0 {
			centers = append(centers, samples[rng.Intn(len(samples))])
			continue
		}
		target := rng.Float64() * total
		var acc float64
		picked := len(samples) - 1
		for i, d := range minDistSq {
			acc += d
			if acc >= target {
				picked = i
				break
			}
		}
		centers = append(centers, samples[picked])
	}

	// Lloyd's k-means iterations
	assign := make([]int, len(samples))
	sumL := make([]float64, k)
	sumA := make([]float64, k)
	sumB := make([]float64, k)
	counts := make([]int, k)
	const maxIter = 25
	for iter := 0; iter < maxIter; iter++ {
		for j := 0; j < k; j++ {
			sumL[j], sumA[j], sumB[j], counts[j] = 0, 0, 0, 0
		}
		changed := 0
		for i, s := range samples {
			bestJ := 0
			bestD := math.MaxFloat64
			for j, c := range centers {
				d := pixelart.DistSq(s, c)
				if d < bestD {
					bestD = d
					bestJ = j
				}
			}
			if assign[i] != bestJ {
				assign[i] = bestJ
				changed++
			}
			sumL[bestJ] += s.L
			sumA[bestJ] += s.A
			sumB[bestJ] += s.B
			counts[bestJ]++
		}
		for j := 0; j < k; j++ {
			if counts[j] > 0 {
				inv := 1.0 / float64(counts[j])
				centers[j] = pixelart.Lab{
					L: sumL[j] * inv,
					A: sumA[j] * inv,
					B: sumB[j] * inv,
				}
			}
		}
		if iter > 3 && changed < len(samples)/500 {
			break
		}
	}

	// Sort clusters by population descending so the most representative Kynseed colors win dedup.
	type cluster struct {
		lab   pixelart.Lab
		count int
	}
	cls := make([]cluster, 0, k)
	for j := 0; j < k; j++ {
		if counts[j] > 0 {
			cls = append(cls, cluster{lab: centers[j], count: counts[j]})
		}
	}
	sort.Slice(cls, func(i, j int) bool { return cls[i].count > cls[j].count })

	// Deduplicate against FixedRoleColors and self (OKLab distance < 0.02), total <= 96 (index 0 transparent).
	maxExtra := 95 - len(pixelart.FixedRoleColors)
	existingLabs := make([]pixelart.Lab, 0, 96)
	for _, c := range pixelart.FixedRoleColors {
		existingLabs = append(existingLabs, pixelart.RGBAToOKLab(c))
	}

	selected := make([]color.RGBA, 0, maxExtra)
	for _, cl := range cls {
		if len(selected) >= maxExtra {
			break
		}
		rgba := pixelart.OKLabToRGBA(cl.lab)
		lab := pixelart.RGBAToOKLab(rgba)
		tooClose := false
		for _, ex := range existingLabs {
			if pixelart.Dist(lab, ex) < 0.02 {
				tooClose = true
				break
			}
		}
		if tooClose {
			continue
		}
		existingLabs = append(existingLabs, lab)
		selected = append(selected, rgba)
	}

	// Sort selected colors nicely by hue/lightness for clean diffs & readable swatches.
	sort.Slice(selected, func(i, j int) bool {
		li := pixelart.RGBAToOKLab(selected[i])
		lj := pixelart.RGBAToOKLab(selected[j])
		hi := math.Atan2(li.B, li.A)
		hj := math.Atan2(lj.B, lj.A)
		bi := int(math.Floor((hi + math.Pi) / (math.Pi / 6)))
		bj := int(math.Floor((hj + math.Pi) / (math.Pi / 6)))
		if bi != bj {
			return bi < bj
		}
		return li.L < lj.L
	})

	// Write palette_gen.go
	var buf bytes.Buffer
	buf.WriteString("// Code generated by tools/psart palette; DO NOT EDIT.\n\n")
	buf.WriteString("package pixelart\n\n")
	buf.WriteString("import \"image/color\"\n\n")
	buf.WriteString(fmt.Sprintf("// generatedPaletteColors contains %d OKLab k-means colors extracted from Kynseed references.\n", len(selected)))
	buf.WriteString("var generatedPaletteColors = []color.RGBA{\n")
	for _, c := range selected {
		buf.WriteString(fmt.Sprintf("\t{0x%02X, 0x%02X, 0x%02X, 0xFF},\n", c.R, c.G, c.B))
	}
	buf.WriteString("}\n")

	if err := os.MkdirAll(filepath.Dir(*outFlag), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(*outFlag, buf.Bytes(), 0o644); err != nil {
		return err
	}

	totalColors := 1 + len(pixelart.FixedRoleColors) + len(selected)
	fmt.Printf("Wrote %s: %d fixed + %d generated = %d total palette entries (including transparent 0)\n",
		*outFlag, len(pixelart.FixedRoleColors), len(selected), totalColors)

	if *swatchFlag != "" {
		if err := writePaletteSwatch(*swatchFlag, pixelart.FixedRoleColors, selected); err != nil {
			return err
		}
		fmt.Printf("Wrote swatch preview: %s\n", *swatchFlag)
	}
	return nil
}

func writePaletteSwatch(path string, fixed, extra []color.RGBA) error {
	all := make([]color.RGBA, 0, len(fixed)+len(extra))
	all = append(all, fixed...)
	all = append(all, extra...)
	const cols = 16
	const cell = 32
	rows := (len(all) + cols - 1) / cols
	img := image.NewRGBA(image.Rect(0, 0, cols*cell, rows*cell))
	for y := 0; y < rows*cell; y++ {
		for x := 0; x < cols*cell; x++ {
			img.SetRGBA(x, y, color.RGBA{30, 26, 36, 255})
		}
	}
	for i, c := range all {
		cx := (i % cols) * cell
		cy := (i / cols) * cell
		for y := cy + 2; y < cy+cell-2; y++ {
			for x := cx + 2; x < cx+cell-2; x++ {
				img.SetRGBA(x, y, c)
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}

func decodeAnyImage(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	return img, err
}
