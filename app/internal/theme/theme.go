// Package theme implements Agent Lite's Theme 2.0 design tokens across three
// runtime-switchable skins (Warm Paper default, Dark Ink, Frosted Glass),
// semantic per-app tones, embedded fonts (Inter, Bricolage Grotesque), and
// the brand mark.
package theme

import (
	_ "embed"
	"log"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Fonts (SIL Open Font License; the licenses sit beside them in fonts/).
var (
	//go:embed fonts/Inter.ttf
	interTTF []byte
	//go:embed fonts/BricolageGrotesque.ttf
	bricolageTTF []byte
)

// Font families.
const (
	Body    = "Inter, PingFang SC"
	Display = "Bricolage Grotesque, Inter, PingFang SC"
)

// Skins supported by Theme 2.0.
const (
	SkinPaper    = "paper"    // Warm Paper (default)
	SkinDark     = "dark"     // Dark Ink
	SkinSoftDark = "softdark" // Soft Dark (low-glare cool blue-slate)
	SkinGlass    = "glass"    // Frosted Glass (Tahoe NativeGlass)
)

// Skins lists the selectable skins in UI order.
var Skins = []string{SkinPaper, SkinDark, SkinSoftDark, SkinGlass}

// IsDarkSkin reports whether skin is a dark-surface palette ("dark" or "softdark").
func IsDarkSkin(skin string) bool {
	return skin == SkinDark || skin == SkinSoftDark
}

// IsDark reports whether the currently active skin uses a dark surface palette.
func IsDark() bool {
	return IsDarkSkin(Skin())
}

var registerOnce sync.Once

// RegisterFonts adds the embedded fonts. Call it before the first window.
func RegisterFonts() {
	registerOnce.Do(func() {
		if err := ui.RegisterFont(interTTF, "Inter"); err != nil {
			log.Printf("font Inter: %v", err)
		}
		if err := ui.RegisterFont(bricolageTTF, "Bricolage Grotesque"); err != nil {
			log.Printf("font Bricolage Grotesque: %v", err)
		}
	})
}

// Fixed ink/white constants used on saturated semantic fills regardless of skin.
var (
	PureInk   = style.Hex("#17151C")
	PureWhite = style.Hex("#FFFFFF")
)

// Active skin tokens (updated by SetSkin on the main thread).
// Defaults match SkinPaper (Quiet M3E Bright).
var (
	Ink              = style.Hex("#1A1C21")
	Ink2             = style.Hex("#44474F")
	Ink3             = style.Hex("#6B6E77")
	Surface          = style.Hex("#F8F9FC")
	SurfaceLowest    = style.Hex("#FFFFFF")
	SurfaceLow       = style.Hex("#F3F4F9")
	SurfaceContainer = style.Hex("#EDEFF5")
	SurfaceHigh      = style.Hex("#E7E9F0")
	SurfaceHighest   = style.Hex("#E1E3EA")
	Outline          = style.Hex("#DDE0E8")
	SecContainer     = style.Hex("#DCE2F7")
	OnSecContainer   = style.Hex("#2B3346")

	// Recessed code-block well & adaptive inline-code wash (strictly between Canvas and Card).
	CodeBlockBg   = style.Hex("#F4F5F9")
	CodeBlockEdge = style.Hex("#E5E7EE")
	InlineCodeBg  = Ink.Alpha(0.07)

	// Legacy aliases kept in sync with MD3 surface tokens.
	Paper    = Surface
	Paper2   = SurfaceContainer
	Paper3   = SurfaceHigh
	Line     = style.Hex("#E2E4EA")
	White    = SurfaceLowest
	Elevated = SurfaceLowest
	InvBg    = style.Hex("#1A1C21")
	InvFg    = style.Hex("#FFFFFF")

	// Elevation shadows (only for composer & floating layers).
	Elev1 = style.BoxShadow{X: 0, Y: 2, Blur: 6, Spread: -2, Color: style.RGBA(26, 28, 33, 0.08)}
	Elev2 = style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: -8, Color: style.RGBA(26, 28, 33, 0.16)}
	Elev3 = style.BoxShadow{X: 0, Y: 24, Blur: 48, Spread: -16, Color: style.RGBA(26, 28, 33, 0.24)}

	// PopShadow is a floating menu, dropdown or popover's elevation and
	// TipShadow a tooltip, toast or compact floating pill's: two compact
	// layers each (a tucked drop with negative spread and a contact edge).
	PopShadow, TipShadow = compactShadows(false)

	Tomato  = style.Hex("#B8563A") // V6 Terracotta
	TomatoD = style.Hex("#9B4229")
	Sun     = style.Hex("#916B23") // V6 Ochre (WCAG AA >= 4.5:1 on PureWhite)
	Blue    = style.Hex("#335CBD") // V6 Slate (Vibrant)
	Mint    = style.Hex("#55612E") // V6 Moss
	Lilac   = style.Hex("#6D5A9E") // V6 Iris
	Teal    = style.Hex("#2D7278") // V6 Teal
	Pink    = style.Hex("#9E5263") // V6 Rose
	Lime    = style.Hex("#55612E")
	Graph   = style.Hex("#2A2733")
	Hook    = style.Hex("#8C86A0")

	// Status pills.
	OkBg, OkFg     = style.Hex("#DDF3E4"), style.Hex("#1F6E3D")
	RunBg, RunFg   = style.Hex("#ECE7F8"), style.Hex("#3F3166")
	WaitBg, WaitFg = style.Hex("#FDECC8"), style.Hex("#8C5311")
	ErrBg, ErrFg   = style.Hex("#F9E6DF"), style.Hex("#6E2B19")
)

// Tone is a mini-app's color and the text color on it.
type Tone struct{ Fill, On style.Color }

var tones = map[string]Tone{
	"todo":     {Tomato, PureInk},
	"reminder": {Blue, PureWhite},
	"note":     {Sun, PureInk},
	"clip":     {Mint, PureInk},
	"timer":    {Lime, PureInk},
	"snippet":  {Pink, PureInk},
	"today":    {Teal, PureInk},
	"agent":    {Lilac, PureInk},
	"builtin":  {Lilac, PureInk},
	"pinned":   {Blue, PureWhite},
}

// ToneFor returns the M3 Expressive Seed primary tone for an app ("todo", "clip", …).
func ToneFor(app string) Tone {
	s := Seed(app)
	return Tone{Fill: s.Primary, On: s.OnPrimary}
}

// ToneByName resolves a Seed or legacy color name ("slate", "moss", "blue", "mint", …).
func ToneByName(name string) Tone {
	s := Seed(name)
	return Tone{Fill: s.Primary, On: s.OnPrimary}
}

var (
	skinMu      sync.RWMutex
	currentSkin = SkinPaper
	cachedTheme *ui.Theme
)

// Skin returns the currently active skin ID ("paper", "dark", or "glass").
func Skin() string {
	skinMu.RLock()
	defer skinMu.RUnlock()
	return currentSkin
}

// SetSkin switches the active skin and refreshes all semantic tokens.
func SetSkin(skin string) {
	switch skin {
	case SkinDark, SkinSoftDark, SkinGlass:
	default:
		skin = SkinPaper
	}
	skinMu.Lock()
	defer skinMu.Unlock()
	currentSkin = skin
	switch skin {
	case SkinDark:
		Ink = style.Hex("#F2F3F7")
		Ink2 = style.Hex("#A6ACBC")
		Ink3 = style.Hex("#788092")
		Surface = style.Hex("#1B1C22")
		SurfaceLowest = style.Hex("#15161B")
		SurfaceLow = style.Hex("#1F2027")
		SurfaceContainer = style.Hex("#252730")
		SurfaceHigh = style.Hex("#2E313D")
		SurfaceHighest = style.Hex("#363946")
		Outline = style.Hex("#3F4350")
		SecContainer = style.Hex("#3A4358")
		OnSecContainer = style.Hex("#DCE2F7")
		CodeBlockBg = style.Hex("#1E2027")
		CodeBlockEdge = style.Hex("#2C2F3A")
		InlineCodeBg = Ink.Alpha(0.10)
		Paper = Surface
		Paper2 = SurfaceContainer
		Paper3 = SurfaceHigh
		Line = style.RGBA(255, 255, 255, 0.085)
		White = SurfaceLowest
		Elevated = SurfaceLowest
		InvBg = style.Hex("#F2F3F7")
		InvFg = style.Hex("#16181D")
		Blue = style.Hex("#8FAEE6") // AAA 7.4:1 contrast on dark #252730 for links & badges
		TomatoD = style.Hex("#F09C82")
		Elev1 = style.BoxShadow{X: 0, Y: 2, Blur: 8, Spread: -2, Color: style.RGBA(0, 0, 0, 0.35)}
		Elev2 = style.BoxShadow{X: 0, Y: 10, Blur: 28, Spread: -8, Color: style.RGBA(0, 0, 0, 0.45)}
		Elev3 = style.BoxShadow{X: 0, Y: 24, Blur: 48, Spread: -16, Color: style.RGBA(0, 0, 0, 0.60)}
		PopShadow, TipShadow = compactShadows(true)

		OkBg, OkFg = style.RGBA(52, 211, 153, 0.16), style.Hex("#7EE7B8")
		RunBg, RunFg = style.RGBA(196, 179, 242, 0.18), style.Hex("#E0D5FA")
		WaitBg, WaitFg = style.RGBA(251, 191, 36, 0.16), style.Hex("#FCD34D")
		ErrBg, ErrFg = style.RGBA(240, 156, 130, 0.18), style.Hex("#FAD0C3")

	case SkinSoftDark:
		// calibrated low-glare cool blue-slate dark palette (12.28:1 AAA contrast, reduced halation).
		Ink = style.Hex("#E2E2E7")
		Ink2 = style.Hex("#B9B9C1")
		Ink3 = style.Hex("#96969F")
		Surface = style.Hex("#222226")
		SurfaceLowest = style.Hex("#1E1E22")
		SurfaceLow = style.Hex("#242429")
		SurfaceContainer = style.Hex("#2A2A2F")
		SurfaceHigh = style.Hex("#34343A")
		SurfaceHighest = style.Hex("#3C3C43")
		Outline = style.Hex("#3A3A41")
		SecContainer = style.Hex("#394052")
		OnSecContainer = style.Hex("#E2E6F5")
		CodeBlockBg = style.Hex("#26262B")
		CodeBlockEdge = style.Hex("#333339")
		InlineCodeBg = Ink.Alpha(0.10)
		Paper = Surface
		Paper2 = SurfaceContainer
		Paper3 = SurfaceHigh
		Line = style.Hex("#333339")
		White = SurfaceLowest
		Elevated = SurfaceLowest
		InvBg = style.Hex("#E2E2E7")
		InvFg = style.Hex("#1A1A1E")
		Blue = style.Hex("#96B5EE")
		TomatoD = style.Hex("#F28B82")
		Elev1 = style.BoxShadow{X: 0, Y: 2, Blur: 8, Spread: -2, Color: style.RGBA(0, 0, 0, 0.32)}
		Elev2 = style.BoxShadow{X: 0, Y: 10, Blur: 28, Spread: -8, Color: style.RGBA(0, 0, 0, 0.42)}
		Elev3 = style.BoxShadow{X: 0, Y: 24, Blur: 48, Spread: -16, Color: style.RGBA(0, 0, 0, 0.55)}
		PopShadow, TipShadow = compactShadows(true)

		OkBg, OkFg = style.RGBA(52, 211, 153, 0.16), style.Hex("#86EBC0")
		RunBg, RunFg = style.RGBA(196, 179, 242, 0.18), style.Hex("#E3D9FB")
		WaitBg, WaitFg = style.RGBA(251, 191, 36, 0.16), style.Hex("#FDE073")
		ErrBg, ErrFg = style.RGBA(242, 139, 130, 0.18), style.Hex("#FACAC5")

	case SkinGlass:
		Ink = style.Hex("#1A1C21")
		Ink2 = style.Hex("#44474F")
		Ink3 = style.Hex("#6B6E77")
		Surface = style.RGBA(255, 255, 255, 0.78)
		SurfaceLowest = style.RGBA(255, 255, 255, 0.88)
		SurfaceLow = style.RGBA(243, 244, 249, 0.72)
		SurfaceContainer = style.RGBA(237, 239, 245, 0.72)
		SurfaceHigh = style.RGBA(231, 233, 240, 0.84)
		SurfaceHighest = style.RGBA(225, 227, 234, 0.86)
		Outline = style.RGBA(221, 224, 232, 0.85)
		SecContainer = style.RGBA(220, 226, 247, 0.90)
		OnSecContainer = style.Hex("#2B3346")
		CodeBlockBg = style.RGBA(244, 245, 249, 0.80)
		CodeBlockEdge = style.RGBA(225, 228, 236, 0.85)
		InlineCodeBg = Ink.Alpha(0.07)
		Paper = Surface
		Paper2 = SurfaceContainer
		Paper3 = SurfaceHigh
		Line = style.RGBA(255, 255, 255, 0.76)
		White = SurfaceLowest
		Elevated = SurfaceLowest
		InvBg = style.Hex("#335CBD")
		InvFg = style.Hex("#FFFFFF")
		Blue = style.Hex("#335CBD")
		TomatoD = style.Hex("#B8563A")
		Elev1 = style.BoxShadow{X: 0, Y: 2, Blur: 6, Spread: -2, Color: style.RGBA(26, 28, 33, 0.08)}
		Elev2 = style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: -8, Color: style.RGBA(26, 28, 33, 0.16)}
		Elev3 = style.BoxShadow{X: 0, Y: 24, Blur: 48, Spread: -16, Color: style.RGBA(26, 28, 33, 0.24)}
		PopShadow, TipShadow = compactShadows(false)

		OkBg, OkFg = style.RGBA(221, 243, 228, 0.90), style.Hex("#1F6E3D")
		RunBg, RunFg = style.RGBA(236, 231, 248, 0.90), style.Hex("#3F3166")
		WaitBg, WaitFg = style.RGBA(253, 236, 200, 0.90), style.Hex("#8C5311")
		ErrBg, ErrFg = style.RGBA(249, 230, 223, 0.90), style.Hex("#6E2B19")

	default: // SkinPaper (Quiet M3E Bright)
		Ink = style.Hex("#1A1C21")
		Ink2 = style.Hex("#44474F")
		Ink3 = style.Hex("#6B6E77")
		Surface = style.Hex("#F8F9FC")
		SurfaceLowest = style.Hex("#FFFFFF")
		SurfaceLow = style.Hex("#F3F4F9")
		SurfaceContainer = style.Hex("#EDEFF5")
		SurfaceHigh = style.Hex("#E7E9F0")
		SurfaceHighest = style.Hex("#E1E3EA")
		Outline = style.Hex("#DDE0E8")
		SecContainer = style.Hex("#DCE2F7")
		OnSecContainer = style.Hex("#2B3346")
		CodeBlockBg = style.Hex("#F4F5F9")
		CodeBlockEdge = style.Hex("#E5E7EE")
		InlineCodeBg = Ink.Alpha(0.07)
		Paper = Surface
		Paper2 = SurfaceContainer
		Paper3 = SurfaceHigh
		Line = style.Hex("#E2E4EA")
		White = SurfaceLowest
		Elevated = SurfaceLowest
		InvBg = style.Hex("#1A1C21")
		InvFg = style.Hex("#FFFFFF")
		Blue = style.Hex("#335CBD")
		TomatoD = style.Hex("#B8563A")
		Elev1 = style.BoxShadow{X: 0, Y: 2, Blur: 6, Spread: -2, Color: style.RGBA(26, 28, 33, 0.08)}
		Elev2 = style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: -8, Color: style.RGBA(26, 28, 33, 0.16)}
		Elev3 = style.BoxShadow{X: 0, Y: 24, Blur: 48, Spread: -16, Color: style.RGBA(26, 28, 33, 0.24)}
		PopShadow, TipShadow = compactShadows(false)

		OkBg, OkFg = style.Hex("#DDF3E4"), style.Hex("#1F6E3D")
		RunBg, RunFg = style.Hex("#ECE7F8"), style.Hex("#3F3166")
		WaitBg, WaitFg = style.Hex("#FDECC8"), style.Hex("#8C5311")
		ErrBg, ErrFg = style.Hex("#F9E6DF"), style.Hex("#6E2B19")
	}
	cachedTheme = buildThemeLocked(skin)
}

func buildThemeLocked(skin string) *ui.Theme {
	var t *ui.Theme
	if IsDarkSkin(skin) {
		t = ui.DarkTheme()
	} else {
		t = ui.LightTheme()
	}
	t.Background = Surface
	t.Surface = SurfaceContainer
	t.SurfaceHover = SurfaceHigh
	if IsDarkSkin(skin) {
		t.SurfacePressed = SurfaceHighest
		t.AccentHover = style.Hex("#E4DFD4")
		t.AccentPressed = style.Hex("#CFC9BC")
	} else {
		t.SurfacePressed = SurfaceHighest
		t.AccentHover = style.Hex("#2B4FA6")
		t.AccentPressed = style.Hex("#24438E")
	}
	t.Border = Line
	t.Text = Ink
	t.TextMuted = Ink3
	t.Accent = InvBg
	t.AccentText = InvFg
	t.Danger = TomatoD
	t.Warning = style.Hex("#D99A00")
	t.Success = Mint
	// OKLab/OKLCH perceptual cool-slate selection (H ~ 250°) preserving syntax-highlight ink contrast.
	if IsDarkSkin(skin) {
		t.Selection = style.Hex("#526E9E").Alpha(0.46)
	} else {
		t.Selection = style.Hex("#BFD3F5").Alpha(0.58)
	}
	t.Focus = Ink.Alpha(0.55)
	t.Inverse, t.InverseText = InvBg, InvFg
	t.Scrollbar = Ink.Alpha(0.25)
	t.Radius = 12
	t.FontSize = 13
	t.Font = Body
	return t
}

// SelectionForSeed returns an OKLab-blended selection highlight matched to a
// card's HCT Seed while keeping underlying ink & syntax highlights legible.
func SelectionForSeed(seed string) style.Color {
	sp := Seed(seed)
	if IsDark() {
		return SurfaceContainer.MixOklab(sp.Primary, 0.42).Alpha(0.48)
	}
	return PureWhite.MixOklab(sp.Container, 0.72).Alpha(0.62)
}

// Pieces returns the active *ui.Theme matching the current skin.
func Pieces() *ui.Theme {
	skinMu.RLock()
	t := cachedTheme
	skinMu.RUnlock()
	if t != nil {
		return t
	}
	skinMu.Lock()
	defer skinMu.Unlock()
	if cachedTheme == nil {
		cachedTheme = buildThemeLocked(currentSkin)
	}
	return cachedTheme
}

// Shadow is the prototype's --sh for floating things.
func Shadow(e ui.Element) ui.Element {
	if IsDark() {
		return e.Style(style.Shadow(style.BoxShadow{X: 0, Y: 14, Blur: 30, Spread: -10, Color: style.RGBA(0, 0, 0, 0.55)}))
	}
	if FlatLight() {
		return e.Style(style.Shadow(flatRing))
	}
	return e.Style(style.Shadow(style.BoxShadow{X: 0, Y: 12, Blur: 24, Spread: -12, Color: style.RGBA(20, 22, 30, 0.28)}))
}

// ==================== The brand mark ====================

// The mark is four curved leaves, one per quadrant, each the last one
// turned by 90 degrees around an open four-pointed star. markFacet and
// markFold are the geometry of the app icon too: scripts/gen-icon.swift
// has the same numbers, and the two change together.

// markCurve is a cubic segment: two control points and its end.
type markCurve [3][2]float32

// markStart is where both outlines start, on the leaf's outer side.
var markStart = [2]float32{0, .62}

// markFacet is the top-left leaf in its cell, where (0,0) is the mark's
// outer corner and (1,1) the corner nearest its center. The leading tip
// reaches past x = 1, over the hollow of the next leaf.
var markFacet = []markCurve{
	{{0, .25}, {.25, 0}, {.64, 0}},               // broad outer shoulder
	{{.83, 0}, {1.02, 0}, {1.208, 0}},            // top edge
	{{1.265, 0}, {1.303, .034}, {1.305, .085}},   // leading tip
	{{1.31, .247}, {1.289, .397}, {1.239, .546}}, // swept edge
	{{1.158, .787}, {.882, .873}, {.546, .761}},  // inner corner: the star
	{{.397, .711}, {.247, .69}, {.085, .695}},    // hollow for the next leaf
	{{.034, .697}, {0, .667}, {0, .62}},          // heel
}

// markFold is the leaf's lit outer plane, down to the crease from its tip
// to its heel.
var markFold = []markCurve{
	{{0, .25}, {.25, 0}, {.64, 0}},
	{{.83, 0}, {1.02, 0}, {1.208, 0}},
	{{1.236, 0}, {1.26, .009}, {1.277, .023}},
	{{.738, .232}, {.312, .454}, {.023, .676}}, // crease
	{{.009, .662}, {0, .643}, {0, .62}},
}

// markTones are the leaves' colors, clockwise from the top left: coral,
// ochre, teal, iris. Body is the plane by the star, Lit the fold.
var markTones = [4]struct{ Body, Lit style.Color }{
	{style.Hex("#DE7053"), style.Hex("#F0A087")},
	{style.Hex("#D09F45"), style.Hex("#EAC36F")},
	{style.Hex("#46A4AC"), style.Hex("#7CCDD3")},
	{style.Hex("#5F84D7"), style.Hex("#97B5EE")},
}

// markFrame places the mark: its center, a leaf's cell size and the
// channel between two cells.
type markFrame struct{ cx, cy, unit, channel float32 }

// at maps a cell point of leaf i, clockwise from the top left.
func (f markFrame) at(i int, pt [2]float32) (x, y float32) {
	x, y = (pt[0]-1)*f.unit-f.channel/2, (pt[1]-1)*f.unit-f.channel/2
	for range i {
		x, y = -y, x
	}
	return f.cx + x, f.cy + y
}

// path is an outline of leaf i.
func (f markFrame) path(i int, curves []markCurve) *ui.Path {
	var p ui.Path
	p.MoveTo(f.at(i, markStart))
	for _, c := range curves {
		ax, ay := f.at(i, c[0])
		bx, by := f.at(i, c[1])
		x, y := f.at(i, c[2])
		p.CubeTo(ax, ay, bx, by, x, y)
	}
	p.Close()
	return &p
}

// MarkOutline is the mark's silhouette as four polygons, for rasterizers
// without a ui.Painter (the menu bar icon). The mark fills the square of
// the given size at (x, y); channel is the space between its cells.
func MarkOutline(x, y, size, channel float32) [4][][2]float32 {
	const steps = 12 // per curve
	f := markFrame{x + size/2, y + size/2, (size - channel) / 2, channel}
	var out [4][][2]float32
	for i := range out {
		from := markStart
		for _, c := range markFacet {
			for s := 1; s <= steps; s++ {
				t := float32(s) / steps
				u := 1 - t
				var pt [2]float32
				for k := range pt {
					pt[k] = u*u*u*from[k] + 3*u*u*t*c[0][k] + 3*u*t*t*c[1][k] + t*t*t*c[2][k]
				}
				px, py := f.at(i, pt)
				out[i] = append(out[i], [2]float32{px, py})
			}
			from = c[2]
		}
	}
	return out
}

// Mark draws the brand mark, dot*2 and a small gap across. busy breathes
// the leaves' halos; idle marks request zero frames.
func Mark(dot float32, busy bool, now time.Time) ui.Element {
	return MarkGap(dot, max(2, dot*0.38), busy, now)
}

// MarkGap draws the brand mark dot*2+gap across. The leaves always reach
// the box's sides; half the gap opens the channels between them, so a
// larger gap blooms the mark from its center, continuously as gap moves.
//
// Busy, each leaf breathes: a halo of its own color spreading out and back
// along its outline (Agent Lite's activity-avatar-breathe), never a change of
// geometry, so nothing around the mark moves. The breathe paints from the
// mark's own Draw on the shared 30fps grid, so no caller rebuilds a view
// while streaming; it holds its frame and asks for none while no Agent
// Lite window has the focus (MotionActive), and under ReduceMotion it is
// still.
func MarkGap(dot, gap float32, busy bool, _ time.Time) ui.Element {
	anim := busy && !ui.Current().Preferences().ReduceMotion
	sz := dot*2 + gap
	box := ui.Box().Style(style.Width(sz), style.Height(sz))
	box.Draw(func(p *ui.Painter, rc ui.Rect) {
		size := min(rc.W, rc.H)
		channel := max(0, size-dot*2) / 2
		f := markFrame{rc.X + rc.W/2, rc.Y + rc.H/2, (size - channel) / 2, channel}
		var leaves [4]*ui.Path
		for i := range leaves {
			leaves[i] = f.path(i, markFacet)
		}
		if anim {
			// Every halo goes under every leaf.
			now := p.Now()
			for i, leaf := range leaves {
				lag := time.Duration(i) * BreathePeriod / 4
				t := float32((MotionRan(now)+lag)%BreathePeriod) / float32(BreathePeriod)
				k, alpha := BreatheAt(t)
				// A stroke straddles the outline, so half of it shows.
				// Two of them soften the halo's edge.
				if spread := max(1, dot*0.5) * k; spread > 0.05 {
					c := markTones[i].Lit.Alpha(alpha * 0.6)
					p.StrokePath(leaf, spread*2, c)
					p.StrokePath(leaf, spread, c)
				}
			}
			if MotionActive() {
				p.RepaintAfter(LoopNext(now))
			}
		}
		for i, leaf := range leaves {
			p.FillPath(leaf, markTones[i].Body)
			p.FillPath(f.path(i, markFold), markTones[i].Lit)
		}
	})
	if anim {
		RepaintOnMotionChange(box)
	}
	return box
}

// ==================== Calm Motion: hovers, compact shadows, the paused clock ====================

// flatRing is Flat Light Mode's elevation: a hairline, no blur.
var flatRing = style.BoxShadow{Spread: 1, Color: style.RGBA(26, 28, 33, 0.07)}

// compactShadows returns the two-layer pop and tip shadows of a skin that
// keeps drop shadows.
func compactShadows(dark bool) (pop, tip []style.BoxShadow) {
	if dark {
		return []style.BoxShadow{
				{X: 0, Y: 4, Blur: 12, Spread: -3, Color: style.RGBA(0, 0, 0, 0.28)},
				{X: 0, Y: 1, Blur: 3, Spread: 0, Color: style.RGBA(0, 0, 0, 0.16)},
			}, []style.BoxShadow{
				{X: 0, Y: 2, Blur: 6, Spread: -1, Color: style.RGBA(0, 0, 0, 0.25)},
				{X: 0, Y: 1, Blur: 2, Spread: 0, Color: style.RGBA(0, 0, 0, 0.18)},
			}
	}
	return []style.BoxShadow{
			{X: 0, Y: 4, Blur: 12, Spread: -3, Color: style.RGBA(20, 22, 30, 0.12)},
			{X: 0, Y: 1, Blur: 3, Spread: 0, Color: style.RGBA(20, 22, 30, 0.06)},
		}, []style.BoxShadow{
			{X: 0, Y: 2, Blur: 6, Spread: -1, Color: style.RGBA(20, 22, 30, 0.12)},
			{X: 0, Y: 1, Blur: 2, Spread: 0, Color: style.RGBA(20, 22, 30, 0.06)},
		}
}

// FlatLight reports whether the active skin suppresses drop shadows (false in Quiet-M3E).
func FlatLight() bool { return false }

// Chromatic is whether c is a colour rather than a grey: its channels
// more than 24 apart.
func Chromatic(c style.Color) bool {
	hi := max(c.R, c.G, c.B)
	lo := min(c.R, c.G, c.B)
	return int(hi)-int(lo) > 24
}

// RowHover is a list row's hover wash: the foreground at 6% on a light
// skin and 9% on a dark one. It is always neutral.
func RowHover() style.Color {
	if IsDark() {
		return Ink.Alpha(0.09)
	}
	return Ink.Alpha(0.06)
}

// HoverFill is a ghost or outline control's hover surface: the skin's
// SurfaceHigh while that is a grey, and the neutral wash otherwise, so a
// hover never tints a control.
func HoverFill() style.Color { return NeutralHover(SurfaceHigh) }

// NeutralHover guards a hover colour: c while it is a grey, and RowHover's
// neutral foreground wash when c is chromatic.
func NeutralHover(c style.Color) style.Color {
	if Chromatic(c) {
		return RowHover()
	}
	return c
}

// neutralHoverFor is NeutralHover for an explicit skin (Resolve is pure).
func neutralHoverFor(c style.Color, skin string) style.Color {
	if !Chromatic(c) {
		return c
	}
	if IsDarkSkin(skin) {
		return style.Hex("#F2F3F7").Alpha(0.09)
	}
	return style.Hex("#1A1C21").Alpha(0.06)
}

// PausedClock is the run time of an endless animation that pauses while
// the app is behind another: it counts only the time it ran, so the
// animation holds its frame in the background and goes on from that frame
// on focus (CSS's animation-play-state: paused). ran is what it ran before
// at, the moment it last resumed; at is zero while it is paused.
type PausedClock struct {
	ran time.Duration
	at  time.Time
}

// Advance moves the clock to now, running or paused, and returns how long
// the animation has run.
func (c *PausedClock) Advance(now time.Time, running bool) time.Duration {
	switch {
	case running && c.at.IsZero():
		c.at = now // resumed
	case !running && !c.at.IsZero():
		c.ran += max(now.Sub(c.at), 0) // paused: bank the run
		c.at = time.Time{}
	}
	return c.Ran(now)
}

// Ran is how long the animation has run by now, without moving the clock.
func (c *PausedClock) Ran(now time.Time) time.Duration {
	if c.at.IsZero() {
		return c.ran
	}
	return c.ran + max(now.Sub(c.at), 0)
}

// Running reports whether the clock is counting.
func (c *PausedClock) Running() bool { return !c.at.IsZero() }

// The endless decorations' shared timing: one 30fps wall-clock grid and
// one 2s period, so every shimmer and breathe in every window moves in
// the same frames.
const (
	LoopFPS       = 30
	ShimmerPeriod = 2 * time.Second
	BreathePeriod = 2 * time.Second
)

// LoopNext is how long from now until the next frame of the shared grid.
func LoopNext(now time.Time) time.Duration {
	tick := time.Second / LoopFPS
	return tick - time.Duration(now.UnixNano()%int64(tick))
}

// ShimmerAt is a shimmer's sweep at now (0-1, linear), on the shared
// wall-clock phase: every label sweeps together.
func ShimmerAt(now time.Time) float32 {
	return float32(now.UnixNano()%int64(ShimmerPeriod)) / float32(ShimmerPeriod)
}

var breatheEase = ui.CubicBezier(.42, 0, .58, 1)

// BreatheAt is a breathing halo at linear progress t (0-1): k, how far
// the halo has spread (0 → 1 → 0, eased), and its alpha (.35 → .12 → .35).
func BreatheAt(t float32) (k, alpha float32) {
	k = t * 2
	if k > 1 {
		k = 2 - k
	}
	k = breatheEase(max(0, min(1, k)))
	return k, .35 + (.12-.35)*k
}

var (
	motionMu    sync.Mutex
	motionOn    = true
	motionClock = PausedClock{at: time.Now()}
	motionSig   = ui.NewSignal(true)
)

// SetMotionActive tells the decorations whether any Agent Lite window has
// the focus. While none has, the endless ones (the mark's breathe, the
// status shimmer, the composer ring) hold their frame and ask for no
// frames at all. Call it on the main thread as the focus changes.
func SetMotionActive(on bool) {
	motionMu.Lock()
	changed := motionOn != on
	motionOn = on
	motionClock.Advance(time.Now(), on)
	motionMu.Unlock()
	if changed {
		motionSig.Set(on)
	}
}

// MotionActive reports whether the endless decorations run.
func MotionActive() bool {
	motionMu.Lock()
	defer motionMu.Unlock()
	return motionOn
}

// MotionRan is how long the endless decorations have run by now: the time
// with an Agent Lite window focused only.
func MotionRan(now time.Time) time.Duration {
	motionMu.Lock()
	defer motionMu.Unlock()
	return motionClock.Ran(now)
}

// RepaintOnMotionChange paints e again when the decorations pause or
// resume, so a drawing that stopped asking for frames starts again on
// focus. Call it while building e.
func RepaintOnMotionChange(e ui.Element) {
	ui.Effect(func() {
		_ = motionSig.Get()
		if e.Valid() {
			e.Repaint()
		}
	})
}
