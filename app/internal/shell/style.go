package shell

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// The prototype's controls, one helper per CSS class (.btn, .mini,
// .icon-btn, .txt, .tabs, .seg, .sw, .kbd, .lab, .fine, .pill, .card).
// Views call these instead of stock widgets so the look stays in one
// place.

type btnKind int

const (
	btnPlain   btnKind = iota // .btn: paper2
	btnPrimary                // .btn.primary: ink
	btnDanger                 // .btn.danger: tomato-d
	btnGhost                  // .btn.ghost: a line ring
)

// btnEl is a .btn pill; sm makes it .btn.sm.
func btnEl(label string, kind btnKind, sm bool) ui.Element {
	sizeAttr := style.Of(style.Padding(6, 15), style.MinHeight(32))
	if sm {
		sizeAttr = style.Of(style.Padding(3, 12), style.MinHeight(28), style.FontSize(12))
	}
	bg, hoverBg, fg := theme.Paper2, theme.Paper3, theme.Ink
	var extra style.Attr
	switch kind {
	case btnPrimary:
		bg, fg = theme.InvBg, theme.InvFg
		if theme.Skin() == theme.SkinDark {
			hoverBg = style.Hex("#E3DED2")
		} else {
			hoverBg = style.Hex("#2C2933")
		}
	case btnDanger:
		bg, hoverBg, fg = theme.TomatoD, style.Hex("#A9260A"), theme.PureWhite
	case btnGhost:
		bg, hoverBg = style.Transparent, theme.Paper2
		extra = style.Of(style.BorderWidth(1.5), style.BorderColor(theme.Line))
	}
	return ui.Button(label).Style(
		style.Radius(999), style.FontWeight(650),
		style.BorderWidth(0), style.BorderColor(style.Transparent),
		style.Shadow(style.BoxShadow{}),
		sizeAttr,
		style.Background(bg), style.TextColor(fg),
		extra,
		style.Hover(style.Background(hoverBg), style.Y(-1)),
		style.Pressed(style.Scale(0.9)),
		ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
	)
}

// button is a paper pill.
func button(label string) ui.Element { return btnEl(label, btnPlain, false) }

// primaryButton is an ink pill, for the main action.
func primaryButton(label string) ui.Element { return btnEl(label, btnPrimary, false) }

// dangerButton is a tomato pill, for deletes.
func dangerButton(label string) ui.Element { return btnEl(label, btnDanger, false) }

// ghostButton is a pill with only a line around it.
func ghostButton(label string) ui.Element { return btnEl(label, btnGhost, false) }

// mini is the prototype's .mini: a crisp small pill that contrasts cleanly on
// both Paper and Paper2 surfaces and turns inverted on hover.
func mini(key any, label string) ui.Element {
	return ui.Box().Key(key).Group().Style(
		style.Padding(2, 11), style.MinHeight(26), style.Radius(999),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
		style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Hover(style.Background(theme.InvBg), style.BorderColor(style.Transparent)),
		style.Pressed(style.Scale(0.88)),
		ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
	).Label(label).Role(ui.RoleButton).Focusable().Children(func() {
		ui.Text(label).Style(
			style.FontSize(11.5), style.FontWeight(650),
			style.TextColor(theme.Ink),
			style.GroupHover(style.TextColor(theme.InvFg)),
			style.Margin(style.AutoMargin), style.SingleLine(true),
		)
	})
}

// iconBtn is the prototype's .icon-btn: a round, borderless button with an
// icon that turns on hover (90°, or 120° for the gear) and squeezes when
// pressed. size is 34 in the panel's header, 30 in a card's.
type iconStyle struct {
	size        float32
	fg, hover   style.Color
	turn        float32 // degrees on hover; 0 scales instead
	on, onFg    style.Color
	isOn        bool
	iconPx      float32
	tooltipless bool
}

func iconBtn(key any, label string, icon *ui.SVG, st iconStyle) ui.Element {
	if st.size == 0 {
		st.size = 34
	}
	if st.iconPx == 0 {
		st.iconPx = 16
	}
	fg := st.fg
	var baseBg style.Attr
	if st.isOn {
		baseBg = style.Background(st.on)
		fg = st.onFg
	}
	hoverPose := style.Scale(1.12)
	if st.turn != 0 {
		hoverPose = style.Rotate(st.turn)
	}
	hoverAttr := style.Hover(hoverPose)
	if !st.isOn {
		hoverAttr = style.Hover(style.Background(st.hover), hoverPose)
	}
	b := ui.Box().Key(key).Style(
		style.Width(st.size), style.Height(st.size), style.Radius(st.size/2),
		style.Cursor(style.CursorPointer), style.Origin(0.5, 0.5),
		baseBg,
		hoverAttr,
		style.Pressed(style.Scale(0.85)),
		ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: curve(curveSpring, 450)}),
	).Label(label).Role(ui.RoleButton).Focusable()
	if !st.tooltipless {
		b.Tooltip(label)
	}
	return b.Children(func() {
		ui.Icon(icon).Style(style.FontSize(st.iconPx), style.TextColor(fg), style.Margin(style.AutoMargin))
	})
}

// roundButton is an icon button with a text glyph, for the few places
// without an icon.
func roundButton(key any, label, glyph string, size float32, fg, hover style.Color) ui.Element {
	return ui.Box().Key(key).Style(
		style.Width(size), style.Height(size), style.Radius(size/2),
		style.Cursor(style.CursorPointer),
		style.Hover(style.Background(hover)),
		style.Pressed(style.Scale(0.85)),
		ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
	).Label(label).Role(ui.RoleButton).Tooltip(label).Children(func() {
		ui.Text(glyph).Style(style.FontSize(size*0.42), style.TextColor(fg), style.Margin(style.AutoMargin))
	})
}

// fieldStyle returns the prototype's .txt input style attribute: paper2, white
// with an ink ring when focused.
func fieldStyle() style.Attr {
	return style.Of(
		style.Radius(12), style.Padding(7, 12), style.MinHeight(34),
		style.BorderWidth(1.5), style.BorderColor(style.Transparent),
		style.Background(theme.Paper2), style.PlaceholderColor(theme.Ink3),
		style.Focused(style.Background(theme.White), style.BorderColor(theme.Ink)),
	)
}

// field styles a text input or area as the prototype's .txt.
func field(in ui.Element) ui.Element {
	return in.Style(fieldStyle())
}

// tabsSeed renders a V6 Material 3 Expressive Connected Button Group tinted
// with the App's SeedPalette: unselected items use soft rounded rectangles
// (Radius 10) while the active item morphs into a full pill in seed.Primary.
func tabsSeed(key any, seed theme.SeedPalette, sel int, onChange func(int), labels ...string) {
	ui.Row().Key(key).Style(style.Gap(4)).Role(ui.RoleTabList).Children(func() {
		for i, l := range labels {
			i, l := i, l
			active := i == sel
			fg := theme.Ink2
			st := style.Of(
				style.Basis(0), style.MinWidth(0), style.MinHeight(30), style.Padding(0, 8),
				style.Cursor(style.CursorPointer),
				style.Pressed(style.Scale(0.94)),
				ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
			)
			if active {
				st = style.Of(st, style.Grow(1.22), style.Radius(999), style.Background(seed.Primary))
				fg = seed.OnPrimary
			} else {
				st = style.Of(st, style.Grow(1), style.Radius(10), style.Background(theme.Paper2), style.Hover(style.Background(theme.Paper3)))
			}
			t := ui.Box().Key(i).Style(st).Label(l).Focusable().Role(ui.RoleTab).Children(func() {
				ui.Text(l).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(fg), style.Margin(style.AutoMargin), style.SingleLine(true))
			})
			if !active && onChange != nil {
				t.OnClick(func() { onChange(i) })
			}
		}
	})
}

// tabs renders a V6 Connected Button Group using the default Slate Seed.
func tabs(key any, sel int, onChange func(int), labels ...string) {
	tabsSeed(key, theme.Seed(theme.SeedSlate), sel, onChange, labels...)
}

// segSeed renders a compact V6 Connected Button Group for settings rows.
func segSeed(key any, seed theme.SeedPalette, sel int, onChange func(int), labels ...string) {
	ui.Row().Key(key).Style(style.Gap(3), style.AlignSelf(style.Start)).Children(func() {
		for i, l := range labels {
			i, l := i, l
			active := i == sel
			fg, w := theme.Ink2, style.Weight(550)
			st := style.Of(style.Padding(2, 10), style.MinHeight(26), style.Cursor(style.CursorPointer), style.NoShrink(true))
			if active {
				st = style.Of(st, style.Radius(999), style.Background(seed.Primary))
				fg, w = seed.OnPrimary, 700
			} else {
				st = style.Of(st, style.Radius(9), style.Background(theme.Paper2), style.Hover(style.Background(theme.Paper3)))
			}
			b := ui.Box().Key(i).Style(st).Label(l).Role(ui.RoleButton).Focusable().Children(func() {
				ui.Text(l).Style(style.FontSize(11.5), style.FontWeight(w), style.TextColor(fg), style.Margin(style.AutoMargin), style.SingleLine(true))
			})
			if !active && onChange != nil {
				b.OnClick(func() { onChange(i) })
			}
		}
	})
}

// seg is the compact settings connected selector (Slate Seed).
func seg(key any, sel int, onChange func(int), labels ...string) {
	segSeed(key, theme.Seed(theme.SeedSlate), sel, onChange, labels...)
}

// sw is the prototype's .sw switch: sand when off, blue with a white knob when on.
func sw(key any, label string, on bool, onToggle func(bool)) {
	bg, knob := style.Hex("#D6CFC2"), theme.PureWhite
	if theme.Skin() == theme.SkinDark {
		bg = style.Hex("#3A3548")
	}
	x := float32(3)
	if on {
		bg, knob, x = theme.Blue, theme.PureWhite, 21
	}
	b := ui.Box().Key(key).Style(
		style.Width(44), style.Height(26), style.Radius(13),
		style.Cursor(style.CursorPointer), style.Background(bg),
		ui.Animate(&ui.Transition{Colors: true, Animation: curve(curveOut, 200)}),
	).Label(label).Role(ui.RoleSwitch).Checked(on).Focusable().Children(func() {
		ui.Box().Style(
			style.Position(style.Absolute), style.Top(3), style.Left(x),
			style.Width(20), style.Height(20), style.Radius(10),
			style.Background(knob),
			style.Shadow(style.BoxShadow{X: 0, Y: 2, Blur: 4, Spread: 0, Color: style.RGBA(0, 0, 0, 0.2)}),
			ui.Animate(&ui.Transition{Position: true, Size: true, Animation: curve(curveSpring, 500)}),
		)
	})
	if onToggle != nil {
		b.OnClick(func() { onToggle(!on) })
	}
}

// kbd is a key cap, as the prototype's .kbd.
func kbd(s string) ui.Element {
	return ui.Text(s).Style(style.Font("ui-monospace, SF Mono, Menlo"), style.FontSize(11.5), style.Background(theme.White), style.Radius(7), style.Padding(3, 8), style.BorderWidth(1), style.BorderColor(theme.Line), style.Shadow(style.BoxShadow{X: 0, Y: 2, Blur: 0, Spread: 0, Color: theme.Line}))
}

// lab is the prototype's .lab: a small upper-case label.
func lab(s string) ui.Element {
	return ui.Text(strings.ToUpper(s)).Style(style.FontSize(11), style.FontWeight(700), style.LetterSpacing(0.66), style.TextColor(theme.Ink3))
}

// fine is the prototype's .fine: small, muted text.
func fine(s string) ui.Element {
	return ui.Text(s).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
}

// mono is the monospace face of trace ids and tool names.
const mono = "ui-monospace, SF Mono, Menlo"

// cardBox is the prototype's .card: white, a line ring and a soft shadow.
func cardBox() ui.Element {
	return ui.Column().Style(style.Padding(14), style.Gap(10), style.Radius(18), style.Background(theme.White), style.BorderWidth(1), style.BorderColor(theme.Line), style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 20, Spread: -14, Color: style.RGBA(0, 0, 0, 0.3)}))
}

// cardTitle is a card's display line (.card-title).
func cardTitle(s string) ui.Element {
	return ui.Text(s).Style(style.Font(theme.Display), style.FontSize(16), style.FontWeight(800), style.LetterSpacing(-0.24))
}

// statusPill is the prototype's .pill: ok, run, wait or err.
func statusPill(s string, bg, fg style.Color) ui.Element {
	return ui.Text(s).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(fg), style.Background(bg), style.Radius(999), style.Padding(1, 9), style.SingleLine(true))
}

// eyebrow is a card's small upper-case heading with a dot (.eyebrow).
func eyebrow(s string, dot style.Color) {
	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(dot))
		ui.Text(strings.ToUpper(s)).Style(style.FontSize(11), style.FontWeight(700), style.LetterSpacing(0.66), style.TextColor(theme.Ink2), style.SingleLine(true))
	})
}

// toneOf is the tone of a capability or fragment ID ("todo:list" → todo's).
// Acting on copied text is the clipboard's.
func toneOf(id string) theme.Tone {
	app, _, _ := strings.Cut(id, ":")
	if app == "text" {
		app = "clip"
	}
	return theme.ToneFor(app)
}

// sunInk is the spark color on white for sun-toned chips: sun itself is
// too light there (the prototype darkens it with a filter).
func sparkColor(t theme.Tone) style.Color {
	switch t.Fill {
	case theme.Sun:
		return style.Hex("#9C7600")
	case theme.Lime:
		return style.Hex("#6E9A12")
	case theme.Mint:
		return style.Hex("#189E73")
	case theme.Teal:
		return style.Hex("#0F8C7E")
	case theme.Pink:
		return style.Hex("#C25E8A")
	case theme.Lilac:
		return style.Hex("#7E66C4")
	case theme.Tomato:
		return style.Hex("#C04428")
	case theme.Blue:
		return style.Hex("#2E4ABF")
	}
	return t.Fill
}

// caretColor cycles the prototype's streaming caret through the mark's
// four colors (steps of 300 ms).
func caretColor(now time.Time) style.Color {
	return [4]style.Color{theme.Tomato, theme.Sun, theme.Blue, theme.Mint}[(now.UnixMilli()/300)%4]
}
