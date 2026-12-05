// Package theme implements Agent Lite's Theme 2.0 design tokens across three
// runtime-switchable skins (Warm Paper default, Dark Ink, Frosted Glass),
// semantic per-app tones, embedded fonts (Inter, Bricolage Grotesque), and
// the four-dot mark.
package theme

import (
	_ "embed"
	"log"
	"sync"
	"time"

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
	SkinPaper = "paper" // Warm Paper (default)
	SkinDark  = "dark"  // Dark Ink
	SkinGlass = "glass" // Frosted Glass
)

// Skins lists the selectable skins in UI order.
var Skins = []string{SkinPaper, SkinDark, SkinGlass}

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
	PureInk   = ui.Hex("#17151C")
	PureWhite = ui.Hex("#FFFFFF")
)

// Active skin tokens (updated by SetSkin on the main thread).
var (
	Ink      = ui.Hex("#16181D")
	Ink2     = ui.Hex("#525866")
	Ink3     = ui.Hex("#7D8391")
	Paper    = ui.Hex("#FFFFFF")
	Paper2   = ui.Hex("#F2F3F5")
	Paper3   = ui.Hex("#E9EBEF") // paper2 hovered
	Line     = ui.RGBA(22, 24, 29, 0.08)
	White    = ui.Hex("#FFFFFF") // card elevated surface in Paper; dark surface in Dark
	Elevated = ui.Hex("#FFFFFF")
	InvBg    = ui.Hex("#16181D")
	InvFg    = ui.Hex("#FFFFFF")

	Tomato  = ui.Hex("#B8563A") // V6 Terracotta
	TomatoD = ui.Hex("#9B4229")
	Sun     = ui.Hex("#9A7228") // V6 Ochre
	Blue    = ui.Hex("#435B8C") // V6 Slate
	Mint    = ui.Hex("#55612E") // V6 Moss
	Lilac   = ui.Hex("#6D5A9E") // V6 Iris
	Teal    = ui.Hex("#2D7278") // V6 Teal
	Pink    = ui.Hex("#9E5263") // V6 Rose
	Lime    = ui.Hex("#55612E")
	Graph   = ui.Hex("#2A2733")
	Hook    = ui.Hex("#8C86A0")

	// Status pills.
	OkBg, OkFg     = ui.Hex("#DDF3E4"), ui.Hex("#1F6E3D")
	RunBg, RunFg   = ui.Hex("#ECE7F8"), ui.Hex("#3F3166")
	WaitBg, WaitFg = ui.Hex("#FDECC8"), ui.Hex("#8C5311")
	ErrBg, ErrFg   = ui.Hex("#F9E6DF"), ui.Hex("#6E2B19")
)

// Tone is a mini-app's color and the text color on it.
type Tone struct{ Fill, On ui.Color }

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
	case SkinDark, SkinGlass:
	default:
		skin = SkinPaper
	}
	skinMu.Lock()
	defer skinMu.Unlock()
	currentSkin = skin
	switch skin {
	case SkinDark:
		Ink = ui.Hex("#F2F3F7")
		Ink2 = ui.Hex("#A6ACBC")
		Ink3 = ui.Hex("#788092")
		Paper = ui.Hex("#1B1C22")
		Paper2 = ui.Hex("#252730")
		Paper3 = ui.Hex("#2E313D")
		Line = ui.RGBA(255, 255, 255, 0.085)
		White = ui.Hex("#1B1C22")
		Elevated = ui.Hex("#252730")
		InvBg = ui.Hex("#F2F3F7")
		InvFg = ui.Hex("#16181D")
		Blue = ui.Hex("#8FAEE6") // AAA 7.4:1 contrast on dark #252730 for links & badges
		TomatoD = ui.Hex("#F09C82")

		OkBg, OkFg = ui.RGBA(52, 211, 153, 0.16), ui.Hex("#7EE7B8")
		RunBg, RunFg = ui.RGBA(196, 179, 242, 0.18), ui.Hex("#E0D5FA")
		WaitBg, WaitFg = ui.RGBA(251, 191, 36, 0.16), ui.Hex("#FCD34D")
		ErrBg, ErrFg = ui.RGBA(240, 156, 130, 0.18), ui.Hex("#FAD0C3")

	case SkinGlass:
		Ink = ui.Hex("#16181D")
		Ink2 = ui.Hex("#474D5C")
		Ink3 = ui.Hex("#6C7383")
		Paper = ui.RGBA(255, 255, 255, 0.78)
		Paper2 = ui.RGBA(242, 244, 248, 0.64)
		Paper3 = ui.RGBA(255, 255, 255, 0.84)
		Line = ui.RGBA(255, 255, 255, 0.76)
		White = ui.RGBA(255, 255, 255, 0.82)
		Elevated = ui.RGBA(255, 255, 255, 0.86)
		InvBg = ui.Hex("#435B8C")
		InvFg = ui.Hex("#FFFFFF")
		Blue = ui.Hex("#435B8C")
		TomatoD = ui.Hex("#B8563A")

		OkBg, OkFg = ui.RGBA(221, 243, 228, 0.90), ui.Hex("#1F6E3D")
		RunBg, RunFg = ui.RGBA(236, 231, 248, 0.90), ui.Hex("#3F3166")
		WaitBg, WaitFg = ui.RGBA(253, 236, 200, 0.90), ui.Hex("#8C5311")
		ErrBg, ErrFg = ui.RGBA(249, 230, 223, 0.90), ui.Hex("#6E2B19")

	default: // SkinPaper (V6 Clean M3E Paper)
		Ink = ui.Hex("#16181D")
		Ink2 = ui.Hex("#525866")
		Ink3 = ui.Hex("#7D8391")
		Paper = ui.Hex("#FFFFFF")
		Paper2 = ui.Hex("#F2F3F5")
		Paper3 = ui.Hex("#E9EBEF")
		Line = ui.RGBA(22, 24, 29, 0.08)
		White = ui.Hex("#FFFFFF")
		Elevated = ui.Hex("#FFFFFF")
		InvBg = ui.Hex("#16181D")
		InvFg = ui.Hex("#FFFFFF")
		Blue = ui.Hex("#435B8C")
		TomatoD = ui.Hex("#B8563A")

		OkBg, OkFg = ui.Hex("#DDF3E4"), ui.Hex("#1F6E3D")
		RunBg, RunFg = ui.Hex("#ECE7F8"), ui.Hex("#3F3166")
		WaitBg, WaitFg = ui.Hex("#FDECC8"), ui.Hex("#8C5311")
		ErrBg, ErrFg = ui.Hex("#F9E6DF"), ui.Hex("#6E2B19")
	}
	cachedTheme = buildThemeLocked(skin)
}

func buildThemeLocked(skin string) *ui.Theme {
	var t *ui.Theme
	if skin == SkinDark {
		t = ui.DarkTheme()
	} else {
		t = ui.LightTheme()
	}
	t.Background = Paper
	t.Surface = Paper2
	t.SurfaceHover = Paper3
	if skin == SkinDark {
		t.SurfacePressed = ui.Hex("#383447")
		t.AccentHover = ui.Hex("#E4DFD4")
		t.AccentPressed = ui.Hex("#CFC9BC")
	} else {
		t.SurfacePressed = ui.Hex("#E0D8CA")
		t.AccentHover = ui.Hex("#2C2933")
		t.AccentPressed = ui.Hex("#000000")
	}
	t.Border = Line
	t.Text = Ink
	t.TextMuted = Ink3
	t.Accent = InvBg
	t.AccentText = InvFg
	t.Danger = TomatoD
	t.Warning = ui.Hex("#D99A00")
	t.Success = Mint
	t.Selection = Blue.Alpha(0.24)
	t.Focus = Ink.Alpha(0.55)
	t.Inverse, t.InverseText = InvBg, InvFg
	t.Scrollbar = Ink.Alpha(0.25)
	t.Radius = 12
	t.FontSize = 13
	t.Font = Body
	return t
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
	if Skin() == SkinDark {
		return e.Shadow(0, 14, 30, -10, ui.RGBA(0, 0, 0, 0.58))
	}
	return e.Shadow(0, 12, 24, -12, ui.RGBA(0, 0, 0, 0.35))
}

// Mark draws the four-dot mark (tomato, sun, blue, mint). dot is a dot's
// size. busy hops the dots and turns the mark; the caller keeps frames
// coming while it does.
func Mark(c *ui.Context, dot float32, busy bool, now time.Time) ui.Element {
	return MarkGap(c, dot, max(2, dot*0.38), busy, now)
}

// MarkGap draws the four-dot mark with the given dot spacing. When busy, it
// uses GPU-composited ui.Loop animations so callers NEVER need c.After(33ms)
// full view-tree rebuilds while streaming!
func MarkGap(c *ui.Context, dot, gap float32, busy bool, _ time.Time) ui.Element {
	colors := [4]ui.Color{ui.Hex("#F09C82"), ui.Hex("#E4BD73"), ui.Hex("#8FAEE6"), ui.Hex("#79C7CE")}
	box := ui.Column(c).Gap(gap).Size(dot*2+gap, dot*2+gap)
	if busy {
		turn := box.Loop("mrot", 4400*time.Millisecond, ui.Linear) * 360
		box.TransformOrigin(0.5, 0.5).Rotate(turn)
	}
	return box.Children(func() {
		for r := range 2 {
			ui.Row(c.Key(r)).Gap(gap).Children(func() {
				for col := range 2 {
					i := r*2 + col
					b := ui.Box(c.Key(col)).Size(dot, dot).Radius(dot / 2).Background(colors[i])
					if busy {
						// Staggered period per dot gives organic breathing motion purely on GPU.
						dur := time.Duration(920+i*140) * time.Millisecond
						k := b.Loop("mhop", dur, ui.Bounce(ui.EaseInOut))
						sc := 0.62 + 0.38*k
						b.TransformOrigin(0.5, 0.5).Scale(sc, sc)
					}
				}
			})
		}
	})
}
