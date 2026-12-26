package theme

import (
	"math"
	"strings"

	"github.com/egoist/mygo/style"
)

// Host identifies the visual surface hosting a view tree.
// Expressiveness scales monotonically from Calm Board (0.0) to Expressive Lite (1.0).
type Host uint8

const (
	HostBoard     Host = iota // Full desktop Board page (E = 0.00)
	HostBoardSlot             // Narrow/split slot inside Board (E = 0.15)
	HostChat                  // Floating L2 Chat panel (E = 0.55)
	HostCard                  // Torn-out floating surface card (E = 0.80)
	HostLite                  // Native Lite / Expressive desktop card (E = 1.00)
)

// Density classifies the available horizontal width into 4 responsive tiers.
type Density uint8

const (
	DensityCompact  Density = iota // < 480 DIPs
	DensityMedium                  // 480 .. < 768 DIPs
	DensityExpanded                // 768 .. < 1024 DIPs
	DensityWide                    // >= 1024 DIPs
)

// MetricMode controls how KPI / summary metrics render for the current Look.
type MetricMode uint8

const (
	MetricStrip  MetricMode = iota // Single unified tile with divider-separated metric cells
	MetricPills                    // Compact wrapping pill badges ("Label Value")
	MetricHidden                   // Omitted on ultra-narrow (< 340px) surfaces
)

// TypeScale defines the 6 canonical font sizes (DIPs) for a Look.
type TypeScale struct {
	Display float32 // Page title
	Title   float32 // Card / primary section title
	Heading float32 // Group / subsection heading
	Body    float32 // Default prose and row labels
	Meta    float32 // Subtitles, secondary descriptions, badges
	Caption float32 // Micro labels, timestamps, eyebrows
}

// LookCtx is the pure input to Resolve.
type LookCtx struct {
	Host  Host
	Width float32 // Available container width in DIPs (0 uses host default)
	Seed  string  // Canonical seed name, app ID, or empty (defaults to SeedSlate)
	Skin  string  // SkinPaper | SkinDark | SkinGlass (empty reads active Skin())
}

// Look is the resolved visual dialect for a surface: one grammar (typography,
// spacing, controls, one-container hierarchy) expressed across two dialects
// (Calm Board for E < 0.5 vs Expressive Card/Lite/Chat for E >= 0.5).
type Look struct {
	Host    Host
	Density Density
	E       float32 // Expressiveness in [0, 1]

	// Accent is the interactive control color (step switch at E >= 0.5: calm uses
	// unified Slate; expressive uses Identity so hues never muddy).
	// Identity is always the surface's own Seed (used for title dot, icons, washes).
	Accent   SeedPalette
	Identity SeedPalette

	Canvas      style.Color
	Tile        style.Color
	TileBorder  style.Color
	TileBorderW float32
	RowHover    style.Color
	Divider     style.Color
	Track       style.Color
	Thumb       style.Color
	Field       style.Color

	SelBg   style.Color
	SelFg   style.Color
	TonalBg style.Color
	TonalFg style.Color

	ROuter float32 // Outer tile radius: round(16 + 6*E)
	RInner float32 // Inner row/hover radius: round(10 + 4*E)
	RField float32 // Input field radius: round(10 + 2*E)

	PadPageV float32
	PadPageH float32
	PadTileV float32
	PadTileH float32
	Gap      float32
	GapTight float32

	Type   TypeScale
	Metric MetricMode
	Wash   bool
}

// seedForSkin returns the SeedPalette for a seed/app ID under an explicit skin,
// keeping Resolve completely pure and independent of global skin state.
func seedForSkin(name, skin string) SeedPalette {
	id := SeedSlate
	if strings.TrimSpace(name) != "" {
		id = CanonicalSeed(name)
	}
	if IsDarkSkin(skin) {
		return darkSeed(id)
	}
	return lightSeed(id)
}

// Resolve computes the complete adaptive Look for a surface context.
//
// Resolution rules:
//   - Base expressiveness E:
//     HostBoard=0.00, HostBoardSlot=0.15, HostChat=0.55, HostCard=0.80, HostLite=1.00.
//     If Host != HostBoard and 0 < Width < 420, E = min(1, E + 0.15).
//   - Density from Width (Width <= 0 defaults to Expanded for Board, Medium otherwise):
//     <480 Compact, <768 Medium, <1024 Expanded, >=1024 Wide.
//   - Accent & Identity:
//     Identity = seed(c.Seed, skin) (empty -> SeedSlate).
//     Accent = Identity when E >= 0.5, else seed(SeedSlate, skin) (step switch, never hue-mix).
//   - Geometry:
//     ROuter = round(16 + 6*E), RInner = round(10 + 4*E), RField = round(10 + 2*E).
//   - MetricMode:
//     Width > 0 && Width < 340 -> MetricHidden;
//     HostCard / HostLite / DensityCompact -> MetricPills;
//     otherwise -> MetricStrip.
func Resolve(c LookCtx) Look {
	skin := c.Skin
	if skin == "" {
		skin = Skin()
	}
	switch skin {
	case SkinDark, SkinSoftDark, SkinGlass:
	default:
		skin = SkinPaper
	}

	// 1. Expressiveness E in [0, 1].
	var e float32
	switch c.Host {
	case HostBoard:
		e = 0.0
	case HostBoardSlot:
		e = 0.15
	case HostChat:
		e = 0.55
	case HostCard:
		e = 0.80
	case HostLite:
		e = 1.00
	default:
		e = 0.0
	}
	if c.Host != HostBoard && c.Width > 0 && c.Width < 420 {
		e = min(float32(1.0), e+0.15)
	}

	// 2. Density tier.
	var density Density
	switch {
	case c.Width <= 0:
		if c.Host == HostBoard {
			density = DensityExpanded
		} else {
			density = DensityMedium
		}
	case c.Width < 480:
		density = DensityCompact
	case c.Width < 768:
		density = DensityMedium
	case c.Width < 1024:
		density = DensityExpanded
	default:
		density = DensityWide
	}

	// 3. Identity & Accent (step at E >= 0.5, never hue-mix).
	identity := seedForSkin(c.Seed, skin)
	accent := seedForSkin(SeedSlate, skin)
	if e >= 0.5 {
		accent = identity
	}

	// 4. Radii.
	rOuter := float32(math.Round(float64(16 + 6*e)))
	rInner := float32(math.Round(float64(10 + 4*e)))
	rField := float32(math.Round(float64(10 + 2*e)))

	// 5. Type scale.
	var ts TypeScale
	switch density {
	case DensityCompact:
		ts = TypeScale{Display: 19, Title: 15, Heading: 13.5, Body: 13, Meta: 12, Caption: 11}
	case DensityMedium:
		ts = TypeScale{Display: 22, Title: 15.5, Heading: 14, Body: 13, Meta: 12, Caption: 11}
	default: // DensityExpanded, DensityWide
		ts = TypeScale{Display: 24, Title: 16, Heading: 14, Body: 13, Meta: 12, Caption: 11}
	}

	// 6. Padding & gaps.
	padPageV, padPageH := float32(28), float32(32)
	padTileV, padTileH := float32(18), float32(20)
	gap, gapTight := float32(16), float32(8)
	if c.Host == HostCard || c.Host == HostLite || c.Host == HostChat || density == DensityCompact {
		padPageV, padPageH = 4, 2
		padTileV, padTileH = 14, 16
		gap, gapTight = 12, 6
	}

	// 7. Metric presentation mode.
	metric := MetricStrip
	if c.Width > 0 && c.Width < 340 {
		metric = MetricHidden
	} else if c.Host == HostCard || c.Host == HostLite || density == DensityCompact {
		metric = MetricPills
	}

	lk := Look{
		Host:     c.Host,
		Density:  density,
		E:        e,
		Accent:   accent,
		Identity: identity,
		ROuter:   rOuter,
		RInner:   rInner,
		RField:   rField,
		PadPageV: padPageV,
		PadPageH: padPageH,
		PadTileV: padTileV,
		PadTileH: padTileH,
		Gap:      gap,
		GapTight: gapTight,
		Type:     ts,
		Metric:   metric,
	}

	// 8. Surface & control colors per skin + calm/expressive dialect.
	expressive := e >= 0.5
	switch skin {
	case SkinDark:
		darkInk := style.Hex("#F2F3F7")
		darkLowest := style.Hex("#15161B")
		darkTile := style.Hex("#1D1F27")
		if !expressive {
			lk.Canvas = darkLowest
			lk.Tile = darkTile
			lk.TileBorder = PureWhite.Alpha(0.07)
			lk.TileBorderW = 1
			lk.Divider = PureWhite.Alpha(0.07)
			lk.RowHover = PureWhite.Alpha(0.045)
			lk.Track = style.Hex("#1F222B")
			lk.Thumb = style.Hex("#363B4A")
			lk.Field = style.Hex("#252730")
			lk.SelBg = lk.Thumb
			lk.SelFg = darkInk
			lk.TonalBg = style.Hex("#262934")
			lk.TonalFg = darkInk
			lk.Wash = false
		} else {
			solidCont := identity.Container.Over(darkTile)
			lk.Canvas = darkLowest
			lk.Tile = darkLowest.MixOklab(identity.Container.Alpha(1), 0.18*e)
			lk.TileBorder = style.Transparent
			lk.TileBorderW = 0
			lk.Divider = identity.OnContainer.Alpha(0.10)
			lk.RowHover = identity.OnContainer.Alpha(0.06)
			lk.Track = darkLowest.MixOklab(identity.Container.Alpha(1), 0.14)
			lk.Thumb = style.Hex("#2E313D")
			lk.Field = lk.Track
			lk.SelBg = solidCont
			lk.SelFg = identity.OnContainer
			lk.TonalBg = solidCont
			lk.TonalFg = identity.OnContainer
			lk.Wash = true
		}

	case SkinSoftDark:
		softInk := style.Hex("#E2E2E7")
		softLowest := style.Hex("#1E1E22")
		softTile := style.Hex("#26262B")
		if !expressive {
			lk.Canvas = softLowest
			lk.Tile = softTile
			lk.TileBorder = PureWhite.Alpha(0.075)
			lk.TileBorderW = 1
			lk.Divider = style.Hex("#333339")
			lk.RowHover = PureWhite.Alpha(0.05)
			lk.Track = style.Hex("#2A2A2F")
			lk.Thumb = style.Hex("#3C3C43")
			lk.Field = style.Hex("#2A2A2F")
			lk.SelBg = lk.Thumb
			lk.SelFg = softInk
			lk.TonalBg = style.Hex("#2D2D33")
			lk.TonalFg = softInk
			lk.Wash = false
		} else {
			solidCont := identity.Container.Over(softTile)
			lk.Canvas = softLowest
			lk.Tile = softLowest.MixOklab(identity.Container.Alpha(1), 0.17*e)
			lk.TileBorder = style.Transparent
			lk.TileBorderW = 0
			lk.Divider = identity.OnContainer.Alpha(0.10)
			lk.RowHover = identity.OnContainer.Alpha(0.06)
			lk.Track = softLowest.MixOklab(identity.Container.Alpha(1), 0.14)
			lk.Thumb = style.Hex("#34343A")
			lk.Field = lk.Track
			lk.SelBg = solidCont
			lk.SelFg = identity.OnContainer
			lk.TonalBg = solidCont
			lk.TonalFg = identity.OnContainer
			lk.Wash = true
		}

	case SkinGlass:
		paperInk := style.Hex("#1A1C21")
		if !expressive {
			lk.Canvas = style.RGBA(247, 248, 250, 0.72)
			lk.Tile = style.RGBA(255, 255, 255, 0.88)
			lk.TileBorder = paperInk.Alpha(0.07)
			lk.TileBorderW = 1
			lk.Divider = paperInk.Alpha(0.06)
			lk.RowHover = paperInk.Alpha(0.04)
			lk.Track = style.RGBA(237, 238, 242, 0.78)
			lk.Thumb = style.RGBA(255, 255, 255, 0.94)
			lk.Field = style.RGBA(237, 238, 242, 0.80)
			lk.SelBg = lk.Thumb
			lk.SelFg = paperInk
			lk.TonalBg = style.RGBA(237, 238, 242, 0.85)
			lk.TonalFg = paperInk
			lk.Wash = false
		} else {
			lk.Canvas = style.RGBA(255, 255, 255, 0.84)
			lk.Tile = PureWhite.MixOklab(identity.Container, 0.35*e).Alpha(0.90)
			lk.TileBorder = style.Transparent
			lk.TileBorderW = 0
			lk.Divider = identity.OnContainer.Alpha(0.08)
			lk.RowHover = identity.OnContainer.Alpha(0.05)
			lk.Track = PureWhite.MixOklab(identity.Container, 0.5).Alpha(0.84)
			lk.Thumb = style.RGBA(255, 255, 255, 0.94)
			lk.Field = PureWhite.MixOklab(identity.Container, 0.45).Alpha(0.86)
			lk.SelBg = identity.Container.Alpha(0.92)
			lk.SelFg = identity.OnContainer
			lk.TonalBg = identity.Container.Alpha(0.92)
			lk.TonalFg = identity.OnContainer
			lk.Wash = true
		}

	default: // SkinPaper
		if !expressive {
			lk.Canvas = PureWhite
			lk.Tile = PureWhite
			lk.TileBorder = style.Hex("#DDE0E8")
			lk.TileBorderW = 1
			lk.Divider = style.Hex("#E2E4EA")
			lk.RowHover = style.Hex("#E7E9F0")
			lk.Track = style.Hex("#EDEFF5")
			lk.Thumb = style.Hex("#DCE2F7")
			lk.Field = style.Hex("#EDEFF5")
			lk.SelBg = style.Hex("#DCE2F7")
			lk.SelFg = style.Hex("#2B3346")
			lk.TonalBg = style.Hex("#F3F4F9")
			lk.TonalFg = style.Hex("#2B3346")
			lk.Wash = false
		} else {
			lk.Canvas = PureWhite
			lk.Tile = PureWhite.MixOklab(identity.Container, 0.35*e)
			lk.TileBorder = style.Transparent
			lk.TileBorderW = 0
			lk.Divider = identity.OnContainer.Alpha(0.08)
			lk.RowHover = identity.OnContainer.Alpha(0.05)
			lk.Track = PureWhite.MixOklab(identity.Container, 0.5)
			lk.Thumb = PureWhite
			lk.Field = PureWhite.MixOklab(identity.Container, 0.45)
			lk.SelBg = identity.Container
			lk.SelFg = identity.OnContainer
			lk.TonalBg = identity.Container
			lk.TonalFg = identity.OnContainer
			lk.Wash = true
		}
	}

	// Monochrome hover guard: a row's hover is a neutral wash, never a tint
	// of the surface's seed.
	lk.RowHover = neutralHoverFor(lk.RowHover, skin)

	return lk
}

// relativeLuminance computes WCAG 2.1 relative luminance for an sRGB color.
func relativeLuminance(c style.Color) float64 {
	lin := func(v uint8) float64 {
		x := float64(v) / 255.0
		if x <= 0.04045 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

// ContrastRatio returns the WCAG 2.1 contrast ratio (>= 1.0, <= 21.0) between
// colors a and b. If either color has partial alpha it is composited over the
// opaque counterpart (or white if both are translucent).
func ContrastRatio(a, b style.Color) float64 {
	ca, cb := a, b
	if ca.A < 255 && cb.A == 255 {
		ca = ca.Over(cb)
	} else if cb.A < 255 && ca.A == 255 {
		cb = cb.Over(ca)
	} else if ca.A < 255 && cb.A < 255 {
		cb = cb.Over(PureWhite)
		ca = ca.Over(cb)
	}
	la := relativeLuminance(ca)
	lb := relativeLuminance(cb)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// OnColor returns either dark ink (#1A1C21) or PureWhite, whichever yields the
// higher WCAG contrast ratio against bg.
func OnColor(bg style.Color) style.Color {
	darkInk := style.Hex("#1A1C21")
	if ContrastRatio(PureWhite, bg) >= ContrastRatio(darkInk, bg) {
		return PureWhite
	}
	return darkInk
}
