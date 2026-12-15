package pixelart

import (
	"image/color"
	"math"
	"sync"
)

// Lab represents a color in Björn Ottosson's OKLab perceptual color space.
type Lab struct {
	L, A, B float64
}

func srgbToLinear(u uint8) float64 {
	v := float64(u) / 255.0
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

func linearToSRGB(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 255
	}
	var s float64
	if v <= 0.0031308 {
		s = 12.92 * v
	} else {
		s = 1.055*math.Pow(v, 1.0/2.4) - 0.055
	}
	n := int(math.Round(s * 255.0))
	if n < 0 {
		return 0
	}
	if n > 255 {
		return 255
	}
	return uint8(n)
}

// RGBAToOKLab converts an sRGB color.RGBA to OKLab.
func RGBAToOKLab(c color.RGBA) Lab {
	r := srgbToLinear(c.R)
	g := srgbToLinear(c.G)
	b := srgbToLinear(c.B)

	l := 0.4122214708*r + 0.5363325363*g + 0.0514459929*b
	m := 0.2119034982*r + 0.6806995451*g + 0.1073969566*b
	s := 0.0883024619*r + 0.2817188376*g + 0.6299787005*b

	l_ := math.Cbrt(l)
	m_ := math.Cbrt(m)
	s_ := math.Cbrt(s)

	return Lab{
		L: 0.2104542553*l_ + 0.7936177850*m_ - 0.0040720468*s_,
		A: 1.9779984951*l_ - 2.4285922050*m_ + 0.4505937099*s_,
		B: 0.0259040371*l_ + 0.7827717662*m_ - 0.8086757660*s_,
	}
}

// OKLabToRGBA converts an OKLab color back to opaque sRGB color.RGBA.
func OKLabToRGBA(lab Lab) color.RGBA {
	l_ := lab.L + 0.3963377774*lab.A + 0.2158037573*lab.B
	m_ := lab.L - 0.1055613458*lab.A - 0.0638541728*lab.B
	s_ := lab.L - 0.0894841775*lab.A - 1.2914855480*lab.B

	l := l_ * l_ * l_
	m := m_ * m_ * m_
	s := s_ * s_ * s_

	r := +4.0767416621*l - 3.3077115913*m + 0.2309699292*s
	g := -1.2684380046*l + 2.6097574011*m - 0.3413193965*s
	b := -0.0041960863*l - 0.7034186147*m + 1.7076147010*s

	return color.RGBA{
		R: linearToSRGB(r),
		G: linearToSRGB(g),
		B: linearToSRGB(b),
		A: 255,
	}
}

// DistSq returns squared Euclidean distance in OKLab space.
func DistSq(x, y Lab) float64 {
	dl := x.L - y.L
	da := x.A - y.A
	db := x.B - y.B
	return dl*dl + da*da + db*db
}

// Dist returns Euclidean distance in OKLab space.
func Dist(x, y Lab) float64 {
	return math.Sqrt(DistSq(x, y))
}

var (
	nearestMu    sync.RWMutex
	nearestCache = make(map[uint32]uint8, 4096)
)

// Nearest returns the index in MasterPalette closest to c in OKLab space.
// Transparent pixels (A < 128) map to index 0. Opaque pixels map to 1..len(MasterPalette)-1.
func Nearest(c color.RGBA) uint8 {
	if c.A < 128 {
		return 0
	}
	key := (uint32(c.R) << 16) | (uint32(c.G) << 8) | uint32(c.B)
	nearestMu.RLock()
	if idx, ok := nearestCache[key]; ok {
		nearestMu.RUnlock()
		return idx
	}
	nearestMu.RUnlock()

	idx := NearestOKLab(RGBAToOKLab(c))

	nearestMu.Lock()
	nearestCache[key] = idx
	nearestMu.Unlock()
	return idx
}

// NearestOKLab returns the opaque MasterPalette index (1..N-1) closest to lab.
func NearestOKLab(lab Lab) uint8 {
	bestIdx := uint8(1)
	bestDist := math.MaxFloat64
	for i := 1; i < len(masterLabs); i++ {
		d := DistSq(lab, masterLabs[i])
		if d < bestDist {
			bestDist = d
			bestIdx = uint8(i)
		}
	}
	return bestIdx
}
