// Package theme implements Agent Lite's Theme 2.0 design tokens across three
// runtime-switchable skins (Warm Paper default, Dark Ink, Frosted Glass),
// semantic per-app tones, embedded fonts (Inter, Bricolage Grotesque), and
// the four-dot mark.
package theme

import (
	_ "embed"
	"log"
	"math"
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
	Ink      = ui.Hex("#17151C")
	Ink2     = ui.Hex("#4A4652")
	Ink3     = ui.Hex("#625D6B")
	Paper    = ui.Hex("#FBF8F3")
	Paper2   = ui.Hex("#F3EEE5")
	Paper3   = ui.Hex("#EAE3D7") // paper2 hovered
	Line     = ui.Hex("#E7E0D4")
	White    = ui.Hex("#FFFFFF") // card elevated surface in Paper; dark surface in Dark
	Elevated = ui.Hex("#FFFFFF")
	InvBg    = ui.Hex("#17151C")
	InvFg    = ui.Hex("#FFFFFF")

	Tomato  = ui.Hex("#FF5A36")
	TomatoD = ui.Hex("#C92F0E")
	Sun     = ui.Hex("#FFC531")
	Blue    = ui.Hex("#3D63FF")
	Mint    = ui.Hex("#22D39A")
	Lilac   = ui.Hex("#B9A1FF")
	Teal    = ui.Hex("#14B8A6")
	Pink    = ui.Hex("#FF7EB6")
	Lime    = ui.Hex("#B4F03C")
	Graph   = ui.Hex("#2A2733")
	Hook    = ui.Hex("#8C86A0")

	// Status pills.
	OkBg, OkFg     = ui.Hex("#D3F6E9"), ui.Hex("#0B6B49")
	RunBg, RunFg   = ui.Hex("#ECE5FF"), ui.Hex("#4A2BB5")
	WaitBg, WaitFg = ui.Hex("#FFF0C2"), ui.Hex("#7A5300")
	ErrBg, ErrFg   = ui.Hex("#FFE1D9"), ui.Hex("#A3260B")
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

// ToneFor returns the tone of an app ("todo", "clip", …); the agent's
// lilac for anything else.
func ToneFor(app string) Tone {
	if t, ok := tones[app]; ok {
		return t
	}
	return tones["agent"]
}

// ToneByName resolves a color name ("blue", "mint", "sun", "tomato", "lilac", "teal", "pink").
func ToneByName(name string) Tone {
	switch name {
	case "tomato":
		return Tone{Tomato, PureInk}
	case "sun":
		return Tone{Sun, PureInk}
	case "blue":
		return Tone{Blue, PureWhite}
	case "mint":
		return Tone{Mint, PureInk}
	case "teal":
		return Tone{Teal, PureWhite}
	case "pink":
		return Tone{Pink, PureInk}
	case "lime":
		return Tone{Lime, PureInk}
	case "lilac":
		return Tone{Lilac, PureInk}
	}
	return Tone{Blue, PureWhite}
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
		Ink = ui.Hex("#F5F2EB")
		Ink2 = ui.Hex("#C2BDCB")
		Ink3 = ui.Hex("#8E889B")
		Paper = ui.Hex("#18161E")
		Paper2 = ui.Hex("#23202C")
		Paper3 = ui.Hex("#2E2A3A")
		Line = ui.RGBA(255, 255, 255, 0.11)
		White = ui.Hex("#211E29")
		Elevated = ui.Hex("#252230")
		InvBg = ui.Hex("#F5F2EB")
		InvFg = ui.Hex("#17151C")
		TomatoD = ui.Hex("#FF7A5C")

		OkBg, OkFg = ui.RGBA(34, 211, 154, 0.18), ui.Hex("#5EEAD4")
		RunBg, RunFg = ui.RGBA(185, 161, 255, 0.2), ui.Hex("#D6C7FF")
		WaitBg, WaitFg = ui.RGBA(255, 197, 49, 0.18), ui.Hex("#FFD970")
		ErrBg, ErrFg = ui.RGBA(255, 90, 54, 0.2), ui.Hex("#FF8E75")

	case SkinGlass:
		Ink = ui.Hex("#17151C")
		Ink2 = ui.Hex("#3E3A47")
		Ink3 = ui.Hex("#5B5566")
		Paper = ui.RGBA(252, 250, 247, 0.88)
		Paper2 = ui.RGBA(255, 255, 255, 0.62)
		Paper3 = ui.RGBA(255, 255, 255, 0.84)
		Line = ui.RGBA(255, 255, 255, 0.72)
		White = ui.RGBA(255, 255, 255, 0.82)
		Elevated = ui.RGBA(255, 255, 255, 0.88)
		InvBg = ui.Hex("#17151C")
		InvFg = ui.Hex("#FFFFFF")
		TomatoD = ui.Hex("#C92F0E")

		OkBg, OkFg = ui.RGBA(211, 246, 233, 0.85), ui.Hex("#0B6B49")
		RunBg, RunFg = ui.RGBA(236, 229, 255, 0.85), ui.Hex("#4A2BB5")
		WaitBg, WaitFg = ui.RGBA(255, 240, 194, 0.85), ui.Hex("#7A5300")
		ErrBg, ErrFg = ui.RGBA(255, 225, 217, 0.85), ui.Hex("#A3260B")

	default: // SkinPaper
		Ink = ui.Hex("#17151C")
		Ink2 = ui.Hex("#4A4652")
		Ink3 = ui.Hex("#625D6B")
		Paper = ui.Hex("#FBF8F3")
		Paper2 = ui.Hex("#F3EEE5")
		Paper3 = ui.Hex("#EAE3D7")
		Line = ui.Hex("#E7E0D4")
		White = ui.Hex("#FFFFFF")
		Elevated = ui.Hex("#FFFFFF")
		InvBg = ui.Hex("#17151C")
		InvFg = ui.Hex("#FFFFFF")
		TomatoD = ui.Hex("#C92F0E")

		OkBg, OkFg = ui.Hex("#D3F6E9"), ui.Hex("#0B6B49")
		RunBg, RunFg = ui.Hex("#ECE5FF"), ui.Hex("#4A2BB5")
		WaitBg, WaitFg = ui.Hex("#FFF0C2"), ui.Hex("#7A5300")
		ErrBg, ErrFg = ui.Hex("#FFE1D9"), ui.Hex("#A3260B")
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

// MarkGap is Mark with the gap between the dots given (the ball's dots
// spread when it is hovered).
func MarkGap(c *ui.Context, dot, gap float32, busy bool, now time.Time) ui.Element {
	colors := [4]ui.Color{Tomato, Sun, Blue, Mint}
	delays := [4]float64{0, 0.14, 0.42, 0.28}
	box := ui.Column(c).Gap(gap).Size(dot*2+gap, dot*2+gap)
	if busy {
		ms := float64(now.UnixMilli())
		// a quarter turn every 1.1 s, eased
		k := math.Mod(ms/1100, 1)
		turn := float32(math.Floor(ms/1100)*90 + 90*(1-math.Pow(1-k, 3)))
		box.Rotate(turn)
	}
	return box.Children(func() {
		for r := range 2 {
			ui.Row(c.Key(r)).Gap(gap).Children(func() {
				for col := range 2 {
					i := r*2 + col
					s := float32(1)
					if busy {
						ph := math.Mod(float64(now.UnixMilli())/550+delays[i]*2, 2)
						if ph > 1 {
							ph = 2 - ph
						}
						s = float32(1 - 0.45*ph)
					}
					ui.Box(c.Key(col)).Size(dot, dot).Radius(dot/2).Background(colors[i]).Scale(s, s)
				}
			})
		}
	})
}
