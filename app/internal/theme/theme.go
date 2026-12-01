// Package theme is the prototype's "Pieces" look (PROTOTYPE_V2–V4, the
// design canvas): warm paper, ink, one tone per mini-app, Inter for text,
// Bricolage Grotesque for display lines, and the four-dot mark.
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

// Tokens, as the prototype's :root.
var (
	Ink    = ui.Hex("#17151C")
	Ink2   = ui.Hex("#4A4652")
	Ink3   = ui.Hex("#625D6B")
	Paper  = ui.Hex("#FBF8F3")
	Paper2 = ui.Hex("#F3EEE5")
	Paper3 = ui.Hex("#EAE3D7") // paper2 hovered
	Line   = ui.Hex("#E7E0D4")
	White  = ui.Hex("#FFFFFF")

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
	"todo":     {Tomato, Ink},
	"reminder": {Blue, White},
	"note":     {Sun, Ink},
	"clip":     {Mint, Ink},
	"timer":    {Lime, Ink},
	"snippet":  {Pink, Ink},
	"today":    {Teal, Ink},
	"agent":    {Lilac, Ink},
	"builtin":  {Lilac, Ink},
}

// ToneFor returns the tone of an app ("todo", "clip", …); the agent's
// lilac for anything else.
func ToneFor(app string) Tone {
	if t, ok := tones[app]; ok {
		return t
	}
	return tones["agent"]
}

var (
	pieces     *ui.Theme
	piecesOnce sync.Once
)

// Pieces returns the app's theme. It is light only, as the prototype.
func Pieces() *ui.Theme {
	piecesOnce.Do(func() {
		t := ui.LightTheme()
		t.Background = Paper
		t.Surface = Paper2
		t.SurfaceHover = Paper3
		t.SurfacePressed = ui.Hex("#E0D8CA")
		t.Border = Line
		t.Text = Ink
		t.TextMuted = Ink3
		t.Accent = Ink
		t.AccentHover = ui.Hex("#2C2933")
		t.AccentPressed = ui.Hex("#000000")
		t.AccentText = White
		t.Danger = TomatoD
		t.Warning = ui.Hex("#D99A00")
		t.Success = Mint
		t.Selection = Blue.Alpha(0.22)
		t.Focus = Ink.Alpha(0.6)
		t.Inverse, t.InverseText = Ink, White
		t.Scrollbar = Ink.Alpha(0.25)
		t.Radius = 12
		t.FontSize = 13
		t.Font = Body
		pieces = t
	})
	return pieces
}

// Shadow is the prototype's --sh for floating things.
func Shadow(e ui.Element) ui.Element {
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
