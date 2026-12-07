// Package kit provides Agent Lite V5's shared native UI primitives (Theme 2.0
// tokens, cards, 3px semantic-accent tiles, status pills, list rows, KPI
// tiles, and empty states) for both first-party views and L2/L3 plugins.
package kit

import (
	"strings"

	s "github.com/egoist/mygo/style"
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
func SectionLabel(text string) ui.Element {
	return ui.Text(strings.ToUpper(text)).Style(s.FontSize(10.5), s.FontWeight(700), s.LetterSpacing(0.65), s.TextColor(theme.Ink3))
}

// Muted renders secondary hint text.
func Muted(text string) ui.Element {
	return ui.Text(text).Style(s.FontSize(11.5), s.TextColor(theme.Ink3))
}

// Pill renders a rounded semantic status capsule.
func Pill(text, variant string) ui.Element {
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
	return ui.Text(text).Style(s.FontSize(10.5), s.FontWeight(700), s.TextColor(fg), s.Background(bg), s.Radius(999), s.Padding(1.5, 8), s.SingleLine(true))
}

// SurfaceCard renders a standard elevated card container matching the active skin.
func SurfaceCard() ui.Element {
	return ui.Column().Style(s.Padding(12), s.Gap(8), s.Radius(16), s.Background(theme.Elevated), s.BorderWidth(1), s.BorderColor(theme.Line))
}

// TileFrame renders a lightweight Blueprint Board tile with a 3px semantic
// top accent line and a clean paper header row.
func TileFrame(key any, title, toneName, badge string, body func()) {
	t := theme.ToneByName(toneName)
	ui.Column().Key(key).Style(s.Radius(18), s.Background(theme.Elevated), s.BorderWidth(1), s.BorderColor(theme.Line), s.Overflow(s.ClipY)).Children(func() {
		ui.Box().Style(s.Height(3), s.Width(s.Fill), s.Background(t.Fill))
		ui.Row().Style(s.Padding(8, 12), s.Gap(7), s.Align(s.Center)).Children(func() {
			ui.Box().Style(s.Width(7), s.Height(7), s.Radius(3.5), s.Background(t.Fill))
			ui.Text(title).Style(s.Font(theme.Display), s.FontSize(13.5), s.FontWeight(750), s.SingleLine(true), s.Grow(1), s.MinWidth(0))
			if badge != "" {
				Pill(badge, "ok")
			}
		})
		ui.Box().Style(s.Height(1), s.Background(theme.Line))
		ui.Column().Style(s.Padding(10, 12, 12, 12), s.Gap(8)).Children(body)
	})
}

// KPITile renders a metric tile with display numeral and optional trend delta pill.
func KPITile(key any, label, value, delta, deltaVariant string) {
	ui.Column().Key(key).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Padding(9, 10), s.Gap(3), s.Radius(13), s.Background(theme.Paper2), s.BorderWidth(1), s.BorderColor(theme.Line)).Children(func() {
		ui.Text(label).Style(s.FontSize(10.5), s.FontWeight(650), s.TextColor(theme.Ink3), s.SingleLine(true))
		ui.Text(value).Style(s.Font(theme.Display), s.FontSize(19), s.FontWeight(800), s.LetterSpacing(-0.4), s.FontFeatures("tnum"), s.SingleLine(true))
		if delta != "" {
			if deltaVariant == "" {
				deltaVariant = "ok"
			}
			Pill(delta, deltaVariant).Style(s.AlignSelf(s.Start))
		}
	})
}

// ListRow renders an interactive mobile-card list item with selected accent highlight.
// Chain .OnClick(fn) on the returned element to handle activation.
func ListRow(key any, title, subtitle, toneName string, selected bool) ui.Element {
	t := theme.ToneByName(toneName)
	st := s.Of(
		s.Gap(8), s.Padding(8, 10), s.Radius(12), s.Background(theme.Paper2),
		s.Align(s.Center), s.Cursor(s.CursorPointer),
	)
	if selected {
		st = s.Of(st, s.Background(theme.Elevated), s.BorderWidth(1.5), s.BorderColor(t.Fill))
	} else {
		st = s.Of(st, s.Hover(s.Background(theme.Paper3)))
	}
	return ui.Row().Key(key).Style(st).Label(title).Role(ui.RoleButton).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(title).Style(s.FontSize(12.5), s.FontWeight(650), s.SingleLine(true))
			if subtitle != "" {
				Muted(subtitle).Style(s.SingleLine(true))
			}
		})
		ui.Text("›").Style(s.FontSize(13), s.TextColor(theme.Ink3))
	})
}

// EmptyState renders a centered muted message inside an empty view.
func EmptyState(msg string) {
	Muted(msg).Style(s.Padding(14, 4))
}
