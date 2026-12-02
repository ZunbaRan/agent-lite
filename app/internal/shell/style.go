package shell

import (
	"strings"
	"time"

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
func btnEl(c *ui.Context, label string, kind btnKind, sm bool) ui.Element {
	b := ui.Button(c, label).Radius(999).FontWeight(650).Border(0, ui.Transparent).Shadow(0, 0, 0, 0, ui.Transparent)
	if sm {
		b.Padding(3, 12).MinHeight(28).FontSize(12)
	} else {
		b.Padding(6, 15).MinHeight(32)
	}
	hov := b.Hovered()
	bg, fg := theme.Paper2, theme.Ink
	switch kind {
	case btnPrimary:
		bg, fg = theme.InvBg, theme.InvFg
		if hov {
			if theme.Skin() == theme.SkinDark {
				bg = ui.Hex("#E3DED2")
			} else {
				bg = ui.Hex("#2C2933")
			}
		}
	case btnDanger:
		bg, fg = theme.TomatoD, theme.PureWhite
		if hov {
			bg = ui.Hex("#A9260A")
		}
	case btnGhost:
		bg = ui.Transparent
		b.Border(1.5, theme.Line)
	default:
		if hov {
			bg = theme.Paper3
		}
	}
	b.Background(bg).TextColor(fg)
	pose := ui.Pose{}
	switch {
	case b.Pressed():
		pose = ui.Pose{Scale: 0.9}
	case hov:
		pose = ui.Pose{Y: -1}
	}
	b.AnimatePose(pose, snap)
	return b
}

// button is a paper pill.
func button(c *ui.Context, label string) ui.Element { return btnEl(c, label, btnPlain, false) }

// primaryButton is an ink pill, for the main action.
func primaryButton(c *ui.Context, label string) ui.Element { return btnEl(c, label, btnPrimary, false) }

// dangerButton is a tomato pill, for deletes.
func dangerButton(c *ui.Context, label string) ui.Element { return btnEl(c, label, btnDanger, false) }

// ghostButton is a pill with only a line around it.
func ghostButton(c *ui.Context, label string) ui.Element { return btnEl(c, label, btnGhost, false) }

// mini is the prototype's .mini: a crisp small pill that contrasts cleanly on
// both Paper and Paper2 surfaces and turns inverted on hover.
func mini(c *ui.Context, key any, label string) bool {
	b := ui.Box(c.Key(key)).Padding(2, 11).MinHeight(26).Radius(999).Label(label).Cursor(ui.CursorPointer).Focusable().Shrink(0)
	bg, fg := theme.Elevated, theme.Ink
	if b.Hovered() {
		bg, fg = theme.InvBg, theme.InvFg
		b.Border(1, ui.Transparent)
	} else {
		b.Border(1, theme.Line)
	}
	if b.Pressed() {
		b.AnimatePose(ui.Pose{Scale: 0.88}, snap)
	} else {
		b.AnimatePose(ui.Pose{}, snap)
	}
	return b.Background(bg).Children(func() {
		ui.Text(c, label).FontSize(11.5).FontWeight(650).TextColor(fg).Margin(ui.Auto).SingleLine()
	}).Clicked()
}

// iconBtn is the prototype's .icon-btn: a round, borderless button with an
// icon that turns on hover (90°, or 120° for the gear) and squeezes when
// pressed. size is 34 in the panel's header, 30 in a card's.
type iconStyle struct {
	size        float32
	fg, hover   ui.Color
	turn        float32 // degrees on hover; 0 scales instead
	on, onFg    ui.Color
	isOn        bool
	iconPx      float32
	tooltipless bool
}

func iconBtn(c *ui.Context, key any, label string, icon *ui.SVG, st iconStyle) bool {
	if st.size == 0 {
		st.size = 34
	}
	if st.iconPx == 0 {
		st.iconPx = 16
	}
	b := ui.Box(c.Key(key)).Size(st.size, st.size).Radius(st.size / 2).Label(label).Cursor(ui.CursorPointer).Focusable()
	if !st.tooltipless {
		b.Tooltip(label)
	}
	fg := st.fg
	hov := b.Hovered()
	switch {
	case st.isOn:
		b.Background(st.on)
		fg = st.onFg
	case hov:
		b.Background(st.hover)
	}
	pose := ui.Pose{}
	switch {
	case b.Pressed():
		pose = ui.Pose{Scale: 0.85}
	case hov && st.turn != 0:
		pose = ui.Pose{Rotate: st.turn}
	case hov:
		pose = ui.Pose{Scale: 1.12}
	}
	b.TransformOrigin(0.5, 0.5).AnimatePose(pose, curve(curveSpring, 450))
	return b.Children(func() {
		ui.Icon(c, icon).FontSize(st.iconPx).TextColor(fg).Margin(ui.Auto)
	}).Clicked()
}

// roundButton is an icon button with a text glyph, for the few places
// without an icon.
func roundButton(c *ui.Context, key any, label, glyph string, size float32, fg, hover ui.Color) bool {
	b := ui.Box(c.Key(key)).Size(size, size).Radius(size / 2).Label(label).Tooltip(label).Cursor(ui.CursorPointer)
	if b.Hovered() {
		b.Background(hover)
	}
	if b.Pressed() {
		b.AnimatePose(ui.Pose{Scale: 0.85}, snap)
	} else {
		b.AnimatePose(ui.Pose{}, snap)
	}
	return b.Children(func() {
		ui.Text(c, glyph).FontSize(size * 0.42).TextColor(fg).Margin(ui.Auto)
	}).Clicked()
}

// field styles a text input as the prototype's .txt: paper2, white with an
// ink ring when focused.
func field(in ui.Element) ui.Element {
	in.Radius(12).Padding(7, 12).MinHeight(34).Border(1.5, ui.Transparent).Background(theme.Paper2).PlaceholderColor(theme.Ink3)
	if in.Focused() {
		in.Background(theme.White).Border(1.5, theme.Ink)
	}
	return in
}

// tabsSeed renders a V6 Material 3 Expressive Connected Button Group tinted
// with the App's SeedPalette: unselected items use soft rounded rectangles
// (Radius 10) while the active item morphs into a full pill in seed.Primary.
func tabsSeed(c *ui.Context, key any, seed theme.SeedPalette, sel *int, labels ...string) bool {
	changed := false
	ui.Row(c.Key(key)).Gap(4).Role(ui.RoleTabList).Children(func() {
		for i, l := range labels {
			active := i == *sel
			t := ui.Box(c.Key(i)).Basis(0).MinWidth(0).MinHeight(30).Padding(0, 8).Label(l).
				Cursor(ui.CursorPointer).Focusable().Role(ui.RoleTab)
			fg := theme.Ink2
			if active {
				t.Grow(1.22).Radius(999).Background(seed.Primary).Selected(true)
				fg = seed.OnPrimary
			} else {
				t.Grow(1).Radius(10).Background(theme.Paper2)
				if t.Hovered() {
					t.Background(theme.Paper3)
				}
			}
			if t.Pressed() {
				t.AnimatePose(ui.Pose{Scale: 0.94}, snap)
			} else {
				t.AnimatePose(ui.Pose{}, snap)
			}
			if t.Children(func() {
				ui.Text(c, l).FontSize(12).FontWeight(650).TextColor(fg).Margin(ui.Auto).SingleLine()
			}).Clicked() && !active {
				*sel, changed = i, true
			}
		}
	})
	return changed
}

// tabs renders a V6 Connected Button Group using the default Slate Seed.
func tabs(c *ui.Context, key any, sel *int, labels ...string) bool {
	return tabsSeed(c, key, theme.Seed(theme.SeedSlate), sel, labels...)
}

// segSeed renders a compact V6 Connected Button Group for settings rows.
func segSeed(c *ui.Context, key any, seed theme.SeedPalette, sel int, labels ...string) (int, bool) {
	out, changed := sel, false
	ui.Row(c.Key(key)).Gap(3).AlignSelf(ui.Start).Children(func() {
		for i, l := range labels {
			active := i == sel
			b := ui.Box(c.Key(i)).Padding(2, 10).MinHeight(26).Label(l).Cursor(ui.CursorPointer).Focusable().Shrink(0)
			fg, w := theme.Ink2, 550
			if active {
				b.Radius(999).Background(seed.Primary)
				fg, w = seed.OnPrimary, 700
			} else {
				b.Radius(9).Background(theme.Paper2)
				if b.Hovered() {
					b.Background(theme.Paper3)
				}
			}
			if b.Children(func() {
				ui.Text(c, l).FontSize(11.5).FontWeight(w).TextColor(fg).Margin(ui.Auto).SingleLine()
			}).Clicked() && !active {
				out, changed = i, true
			}
		}
	})
	return out, changed
}

// seg is the compact settings connected selector (Slate Seed).
func seg(c *ui.Context, key any, sel int, labels ...string) (int, bool) {
	return segSeed(c, key, theme.Seed(theme.SeedSlate), sel, labels...)
}

// sw is the prototype's .sw switch: sand when off, ink with a sun knob
// when on. It reports whether it was flipped.
func sw(c *ui.Context, key any, label string, on *bool) bool {
	b := ui.Box(c.Key(key)).Size(44, 26).Radius(13).Label(label).Role(ui.RoleSwitch).Checked(*on).Cursor(ui.CursorPointer).Focusable()
	bg, knob := ui.Hex("#D6CFC2"), theme.PureWhite
	if theme.Skin() == theme.SkinDark {
		bg = ui.Hex("#3A3548")
	}
	x := float32(3)
	if *on {
		bg, knob, x = theme.InvBg, theme.Sun, 21
	}
	w := float32(20)
	if b.Pressed() {
		w = 26
		if *on {
			x = 15
		}
	}
	b.Background(bg)
	left := b.AnimateTo("knob", x, curve(curveSpring, 500))
	width := b.AnimateTo("knobw", w, curve(curveOut, 200))
	clicked := b.Children(func() {
		ui.Box(c).Absolute().Top(3).Left(left).Size(width, 20).Radius(10).Background(knob).Shadow(0, 2, 4, 0, ui.RGBA(0, 0, 0, 0.2))
	}).Clicked()
	if clicked {
		*on = !*on
	}
	return clicked
}

// kbd is a key cap, as the prototype's .kbd.
func kbd(c *ui.Context, s string) ui.Element {
	return ui.Text(c, s).Font("ui-monospace, SF Mono, Menlo").FontSize(11.5).Background(theme.White).Radius(7).Padding(3, 8).
		Border(1, theme.Line).Shadow(0, 2, 0, 0, theme.Line)
}

// lab is the prototype's .lab: a small upper-case label.
func lab(c *ui.Context, s string) ui.Element {
	return ui.Text(c, strings.ToUpper(s)).FontSize(11).FontWeight(700).LetterSpacing(0.66).TextColor(theme.Ink3)
}

// fine is the prototype's .fine: small, muted text.
func fine(c *ui.Context, s string) ui.Element {
	return ui.Text(c, s).FontSize(11.5).TextColor(theme.Ink3)
}

// mono is the monospace face of trace ids and tool names.
const mono = "ui-monospace, SF Mono, Menlo"

// cardBox is the prototype's .card: white, a line ring and a soft shadow.
func cardBox(c *ui.Context) ui.Element {
	return ui.Column(c).Padding(14).Gap(10).Radius(18).Background(theme.White).
		Border(1, theme.Line).Shadow(0, 8, 20, -14, ui.RGBA(0, 0, 0, 0.3))
}

// cardTitle is a card's display line (.card-title).
func cardTitle(c *ui.Context, s string) ui.Element {
	return ui.Text(c, s).Font(theme.Display).FontSize(16).FontWeight(800).LetterSpacing(-0.24)
}

// statusPill is the prototype's .pill: ok, run, wait or err.
func statusPill(c *ui.Context, s string, bg, fg ui.Color) ui.Element {
	return ui.Text(c, s).FontSize(11).FontWeight(700).TextColor(fg).Background(bg).Radius(999).Padding(1, 9).SingleLine()
}

// eyebrow is a card's small upper-case heading with a dot (.eyebrow).
func eyebrow(c *ui.Context, s string, dot ui.Color) {
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		ui.Box(c).Size(8, 8).Radius(4).Background(dot)
		ui.Text(c, strings.ToUpper(s)).FontSize(11).FontWeight(700).LetterSpacing(0.66).TextColor(theme.Ink2).SingleLine()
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
func sparkColor(t theme.Tone) ui.Color {
	switch t.Fill {
	case theme.Sun:
		return ui.Hex("#9C7600")
	case theme.Lime:
		return ui.Hex("#6E9A12")
	case theme.Mint:
		return ui.Hex("#189E73")
	case theme.Teal:
		return ui.Hex("#0F8C7E")
	case theme.Pink:
		return ui.Hex("#C25E8A")
	case theme.Lilac:
		return ui.Hex("#7E66C4")
	case theme.Tomato:
		return ui.Hex("#C04428")
	case theme.Blue:
		return ui.Hex("#2E4ABF")
	}
	return t.Fill
}

// caretColor cycles the prototype's streaming caret through the mark's
// four colors (steps of 300 ms).
func caretColor(now time.Time) ui.Color {
	return [4]ui.Color{theme.Tomato, theme.Sun, theme.Blue, theme.Mint}[(now.UnixMilli()/300)%4]
}
