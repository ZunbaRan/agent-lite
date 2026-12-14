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

// btnEl is an adaptive pill button; sm makes it compact.
func btnEl(label string, kind btnKind, sm bool) ui.Element {
	sizeAttr := style.Of(style.Padding(6, 15), style.MinHeight(32))
	if sm {
		sizeAttr = style.Of(style.Padding(3, 12), style.MinHeight(28), style.FontSize(12))
	}
	lk := curLook()
	bg, hoverBg, fg := lk.TonalBg, lk.TonalBg.Mix(theme.Ink, 0.06), lk.TonalFg
	var extra style.Attr
	switch kind {
	case btnPrimary:
		bg, hoverBg, fg = lk.Accent.Primary, lk.Accent.Primary.Alpha(0.90), lk.Accent.OnPrimary
	case btnDanger:
		bg, hoverBg, fg = theme.TomatoD, theme.TomatoD.Alpha(0.88), theme.PureWhite
	case btnGhost:
		bd := theme.Outline
		if lk.E >= 0.5 {
			bd = lk.Identity.Primary.Alpha(0.30)
		}
		bg, hoverBg, fg = style.Transparent, lk.RowHover, theme.Ink2
		extra = style.Of(style.BorderWidth(1), style.BorderColor(bd))
	}
	return ui.Button(label).Style(
		style.Radius(999), style.FontWeight(500),
		style.BorderWidth(0), style.BorderColor(style.Transparent),
		sizeAttr,
		style.Background(bg), style.TextColor(fg),
		extra,
		style.Hover(style.Background(hoverBg)),
		style.Pressed(style.Scale(0.96)),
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

// mini is a compact adaptive outlined pill button.
func mini(key any, label string) ui.Element {
	lk := curLook()
	bd := theme.Outline
	if lk.E >= 0.5 {
		bd = lk.Identity.Primary.Alpha(0.28)
	}
	return ui.Box().Key(key).Group().Style(
		style.Padding(2, 11), style.MinHeight(26), style.Radius(999),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
		style.Background(lk.Tile), style.BorderWidth(1), style.BorderColor(bd),
		style.Hover(style.Background(lk.RowHover), style.BorderColor(bd)),
		style.Pressed(style.Scale(0.95)),
		ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
	).Label(label).Role(ui.RoleButton).Focusable().Children(func() {
		ui.Text(label).Style(
			style.FontSize(11.5), style.FontWeight(500),
			style.TextColor(theme.Ink),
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

// fieldStyle returns the MD3 outlined text input style: SurfaceLowest resting,
// Primary ring when focused.
func fieldStyle() style.Attr {
	return style.Of(
		style.Radius(12), style.Padding(7, 12), style.MinHeight(34),
		style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.Background(theme.SurfaceLowest), style.PlaceholderColor(theme.Ink3),
		style.Focused(style.Background(theme.SurfaceLowest), style.BorderColor(theme.Blue)),
	)
}

// field styles a text input or area as the prototype's .txt.
func field(in ui.Element) ui.Element {
	return in.Style(fieldStyle())
}

// tabsSeed renders an adaptive Connected Button Group.
func tabsSeed(key any, seed theme.SeedPalette, sel int, onChange func(int), labels ...string) {
	lk := curLook()
	slate := theme.Seed(theme.SeedSlate)
	activeBg, activeFg := seed.Container, seed.OnContainer
	useCalmThumb := false
	if seed.Primary == slate.Primary {
		activeBg, activeFg = lk.SelBg, lk.SelFg
		useCalmThumb = lk.E < 0.5
	}
	ui.Row().Key(key).Style(style.Gap(4)).Role(ui.RoleTabList).Children(func() {
		for i, l := range labels {
			i, l := i, l
			active := i == sel
			fg, fw := theme.Ink2, style.Weight(500)
			st := style.Of(
				style.Basis(0), style.MinWidth(0), style.MinHeight(30), style.Padding(0, 8),
				style.Cursor(style.CursorPointer),
				style.Pressed(style.Scale(0.96)),
				ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
			)
			if active {
				st = style.Of(st, style.Grow(1.15), style.Radius(999), style.Background(activeBg))
				if useCalmThumb {
					st = style.Of(st, style.Shadow(style.BoxShadow{X: 0, Y: 1, Blur: 3, Color: theme.Ink.Alpha(0.08)}))
				}
				fg, fw = activeFg, 600
			} else {
				st = style.Of(st, style.Grow(1), style.Radius(lk.RInner), style.Background(lk.Track), style.Hover(style.Background(lk.RowHover)))
			}
			t := ui.Box().Key(i).Style(st).Label(l).Focusable().Role(ui.RoleTab).Children(func() {
				ui.Text(l).Style(style.FontSize(lk.Type.Meta), style.FontWeight(fw), style.TextColor(fg), style.Margin(style.AutoMargin), style.SingleLine(true))
			})
			if !active && onChange != nil {
				t.OnClick(func() { onChange(i) })
			}
		}
	})
}

// tabs renders a Connected Button Group using curLook().Accent.
func tabs(key any, sel int, onChange func(int), labels ...string) {
	tabsSeed(key, curLook().Accent, sel, onChange, labels...)
}

// segSeed renders a compact adaptive segmented selector for settings rows.
func segSeed(key any, seed theme.SeedPalette, sel int, onChange func(int), labels ...string) {
	lk := curLook()
	slate := theme.Seed(theme.SeedSlate)
	activeBg, activeFg := seed.Container, seed.OnContainer
	useCalmThumb := false
	if seed.Primary == slate.Primary {
		activeBg, activeFg = lk.SelBg, lk.SelFg
		useCalmThumb = lk.E < 0.5
	}
	ui.Row().Key(key).Style(style.Gap(2), style.Padding(2), style.Radius(999), style.Background(lk.Track), style.AlignSelf(style.Start)).Children(func() {
		for i, l := range labels {
			i, l := i, l
			active := i == sel
			fg, w := theme.Ink2, style.Weight(500)
			st := style.Of(style.Padding(2, 10), style.MinHeight(24), style.Cursor(style.CursorPointer), style.NoShrink(true), style.Radius(999))
			if active {
				st = style.Of(st, style.Background(activeBg))
				if useCalmThumb {
					st = style.Of(st, style.Shadow(style.BoxShadow{X: 0, Y: 1, Blur: 3, Color: theme.Ink.Alpha(0.08)}))
				}
				fg, w = activeFg, 600
			} else {
				st = style.Of(st, style.Background(style.Transparent), style.Hover(style.Background(lk.RowHover)))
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

// seg is the compact settings connected selector using curLook().Accent.
func seg(key any, sel int, onChange func(int), labels ...string) {
	segSeed(key, curLook().Accent, sel, onChange, labels...)
}

// sw is an adaptive MD3 switch (38×22): SurfaceHighest + Outline + Ink3 knob when off,
// curLook().Accent.Primary + OnPrimary knob when on, zero knob shadow.
func sw(key any, label string, on bool, onToggle func(bool)) {
	lk := curLook()
	bg, knob, bdW, bdC := theme.SurfaceHighest, theme.Ink3, float32(1), theme.Outline
	knobSz, x, top := float32(14), float32(3), float32(3)
	if on {
		bg, knob, bdW, bdC = lk.Accent.Primary, lk.Accent.OnPrimary, 0, style.Transparent
		knobSz, x, top = 16, 19, 3
	}
	b := ui.Box().Key(key).Style(
		style.Width(38), style.Height(22), style.Radius(11),
		style.Cursor(style.CursorPointer), style.Background(bg),
		style.BorderWidth(bdW), style.BorderColor(bdC),
		ui.Animate(&ui.Transition{Colors: true, Animation: curve(curveOut, 200)}),
	).Label(label).Role(ui.RoleSwitch).Checked(on).Focusable().Children(func() {
		ui.Box().Style(
			style.Position(style.Absolute), style.Top(top), style.Left(x),
			style.Width(knobSz), style.Height(knobSz), style.Radius(knobSz/2),
			style.Background(knob),
			ui.Animate(&ui.Transition{Position: true, Size: true, Colors: true, Animation: curve(curveSpring, 500)}),
		)
	})
	if onToggle != nil {
		b.OnClick(func() { onToggle(!on) })
	}
}

// kbd is a flat MD3 key cap.
func kbd(s string) ui.Element {
	return ui.Text(s).Style(style.Font("ui-monospace, SF Mono, Menlo"), style.FontSize(11.5), style.Background(theme.SurfaceLowest), style.Radius(7), style.Padding(2, 7), style.BorderWidth(1), style.BorderColor(theme.Outline))
}

// lab is a small upper-case section label.
func lab(s string) ui.Element {
	return ui.Text(strings.ToUpper(s)).Style(style.FontSize(11), style.FontWeight(600), style.LetterSpacing(0.66), style.TextColor(theme.Ink3))
}

// fine is small muted text.
func fine(s string) ui.Element {
	return ui.Text(s).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
}

// mono is the monospace face of trace ids and tool names.
const mono = "ui-monospace, SF Mono, Menlo"

// cardBox follows the One-Container Rule: depth 0 renders as a full adaptive
// Tile; nested depth >= 1 renders as a borderless transparent section.
func cardBox() ui.Element {
	lk := curLook()
	bg, borderW, borderC, radius, padV, padH, flat := tileChrome(lk, curContainerDepth())
	if flat {
		return ui.Column().Style(style.Padding(padV, 0), style.Gap(10), style.Background(style.Transparent), style.BorderWidth(0))
	}
	return ui.Column().Style(style.Padding(padV, padH), style.Gap(10), style.Radius(radius), style.Background(bg), style.BorderWidth(borderW), style.BorderColor(borderC))
}

// cardTitle is a card's display heading.
func cardTitle(s string) ui.Element {
	return ui.Text(s).Style(style.Font(theme.Display), style.FontSize(15.5), style.FontWeight(600), style.LetterSpacing(-0.2))
}

// statusPill is a compact tonal status badge.
func statusPill(s string, bg, fg style.Color) ui.Element {
	return ui.Text(s).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg), style.Background(bg), style.Radius(999), style.Padding(2, 9), style.SingleLine(true))
}

// eyebrow is a card's small upper-case heading with a dot.
func eyebrow(s string, dot style.Color) {
	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(dot))
		ui.Text(strings.ToUpper(s)).Style(style.FontSize(11), style.FontWeight(600), style.LetterSpacing(0.66), style.TextColor(theme.Ink2), style.SingleLine(true))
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

// sparkColor returns an accessible accent color on light/dark surfaces for a tone.
func sparkColor(t theme.Tone) style.Color {
	switch t.Fill {
	case theme.Sun:
		return theme.Seed(theme.SeedOchre).Primary
	case theme.Lime:
		return theme.Seed(theme.SeedMoss).Primary
	case theme.Mint:
		return theme.Seed(theme.SeedTeal).Primary
	case theme.Teal:
		return theme.Seed(theme.SeedTeal).Primary
	case theme.Pink:
		return theme.Seed(theme.SeedRose).Primary
	case theme.Lilac:
		return theme.Seed(theme.SeedIris).Primary
	case theme.Tomato:
		return theme.Seed(theme.SeedTerracotta).Primary
	case theme.Blue:
		return theme.Seed(theme.SeedSlate).Primary
	}
	return t.Fill
}

// caretColor cycles the prototype's streaming caret through the mark's
// four colors (steps of 300 ms).
func caretColor(now time.Time) style.Color {
	return [4]style.Color{theme.Tomato, theme.Sun, theme.Blue, theme.Mint}[(now.UnixMilli()/300)%4]
}
