// Package kit provides Agent Lite V5's shared native UI primitives (Theme 2.0
// tokens, cards, 3px semantic-accent tiles, status pills, list rows, KPI
// tiles, and empty states) for both first-party views and L2/L3 plugins.
package kit

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// Theme returns the active Theme 2.0 *ui.Theme (Warm Paper / Dark Ink / Frosted Glass).
func Theme() *ui.Theme { return theme.Pieces() }

// Skin returns the active skin name ("paper", "dark", or "glass").
func Skin() string { return theme.Skin() }

// Tone resolves a semantic color name ("blue", "mint", "sun", "tomato", "lilac", "teal", "pink", "lime").
func Tone(name string) theme.Tone { return theme.ToneByName(name) }

// SectionLabel renders a crisp uppercase micro-heading.
func SectionLabel(c *ui.Context, text string) ui.Element {
	return ui.Text(c, strings.ToUpper(text)).FontSize(10.5).FontWeight(700).
		LetterSpacing(0.65).TextColor(theme.Ink3)
}

// Muted renders secondary hint text.
func Muted(c *ui.Context, text string) ui.Element {
	return ui.Text(c, text).FontSize(11.5).TextColor(theme.Ink3)
}

// Pill renders a rounded semantic status capsule.
func Pill(c *ui.Context, text, variant string) ui.Element {
	bg, fg := theme.Paper2, theme.Ink2
	switch variant {
	case "ok":
		bg, fg = theme.OkBg, theme.OkFg
	case "run":
		bg, fg = theme.RunBg, theme.RunFg
	case "warn":
		bg, fg = theme.WaitBg, theme.WaitFg
	case "err":
		bg, fg = theme.ErrBg, theme.ErrFg
	}
	return ui.Text(c, text).FontSize(10.5).FontWeight(700).TextColor(fg).
		Background(bg).Radius(999).Padding(1.5, 8).SingleLine()
}

// SurfaceCard renders a standard elevated card container matching the active skin.
func SurfaceCard(c *ui.Context) ui.Element {
	return ui.Column(c).Padding(12).Gap(8).Radius(16).
		Background(theme.Elevated).Border(1, theme.Line)
}

// TileFrame renders a lightweight Blueprint Board tile with a 3px semantic
// top accent line and a clean paper header row.
func TileFrame(c *ui.Context, key any, title, toneName, badge string, body func()) {
	t := theme.ToneByName(toneName)
	ui.Column(c.Key(key)).Radius(18).Background(theme.Elevated).Border(1, theme.Line).ClipX().ClipY().Children(func() {
		ui.Box(c).Height(3).FillWidth().Background(t.Fill)
		ui.Row(c).Padding(8, 12).Gap(7).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Size(7, 7).Radius(3.5).Background(t.Fill)
			ui.Text(c, title).Font(theme.Display).FontSize(13.5).FontWeight(750).SingleLine().Grow(1).MinWidth(0)
			if badge != "" {
				Pill(c, badge, "ok")
			}
		})
		ui.Box(c).Height(1).Background(theme.Line)
		ui.Column(c).Padding(10, 12, 12, 12).Gap(8).Children(body)
	})
}

// KPITile renders a metric tile with display numeral and optional trend delta pill.
func KPITile(c *ui.Context, key any, label, value, delta, deltaVariant string) {
	ui.Column(c.Key(key)).Grow(1).Basis(0).MinWidth(0).Padding(9, 10).Gap(3).
		Radius(13).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
		ui.Text(c, label).FontSize(10.5).FontWeight(650).TextColor(theme.Ink3).SingleLine()
		ui.Text(c, value).Font(theme.Display).FontSize(19).FontWeight(800).
			LetterSpacing(-0.4).FontFeatures("tnum").SingleLine()
		if delta != "" {
			if deltaVariant == "" {
				deltaVariant = "ok"
			}
			Pill(c, delta, deltaVariant).AlignSelf(ui.Start)
		}
	})
}

// ListRow renders an interactive mobile-card list item with selected accent highlight.
func ListRow(c *ui.Context, key any, title, subtitle, toneName string, selected bool) bool {
	t := theme.ToneByName(toneName)
	r := ui.Row(c.Key(key)).Gap(8).Padding(8, 10).Radius(12).Background(theme.Paper2).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(title).Role(ui.RoleButton)
	switch {
	case selected:
		r.Background(theme.Elevated).Border(1.5, t.Fill)
	case r.Hovered():
		r.Background(theme.Paper3)
	}
	return r.Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, title).FontSize(12.5).FontWeight(650).SingleLine()
			if subtitle != "" {
				Muted(c, subtitle).SingleLine()
			}
		})
		ui.Text(c, "›").FontSize(13).TextColor(theme.Ink3)
	}).Clicked()
}

// EmptyState renders a centered muted message inside an empty view.
func EmptyState(c *ui.Context, msg string) {
	Muted(c, msg).Padding(14, 4)
}
