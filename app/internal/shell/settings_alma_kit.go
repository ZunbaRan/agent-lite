package shell

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// ==================== ALMA SETTINGS KIT ====================
//
// The settings grid and its one set of controls (Alma's settings_grid.go and
// settings_kit.go). Settings pages use these names, never a number of their
// own, so every card on every page starts on one line, ends on one line and
// sits the same distance from the next.
//
//	┌ content area ─────────────────────────────────────────────┐
//	│ ← sgPagePadX →┌ card ──────────────────────┐← sgPagePadX → │
//	│               │← sgCardPadX  text  ctrl  → │               │
//	│               ├──── sgRuleLine ────────────┤               │
//	│               │ row: sgRowH tall at least  │               │
//	│               └────────────────────────────┘               │
//	│                 ↕ sgCardGap                                │
//
// Everything drawn inside withSettingsKit also gets the kit through the
// console helpers: consolePrimaryBtn / consoleQuietBtn / consoleTintedBtn /
// consoleGhostBtn, consoleToggleSwitch, consoleInputStyle, consoleCard,
// consolePage, consolePill and consoleSegmented check inSettingsKit() and
// draw the Alma control instead of the Board's pill.

const (
	sgPagePadX = 20  // content area's sides → the cards' outer edges
	sgPagePadY = 20  // content area's top → the first card
	sgPageMaxW = 880 // the page column's widest
	sgCardGap  = 16  // one card, section or block → the next
	sgTitleGap = 6   // a section title → its card
	sgCardPadX = 14  // a card's edge → its text and controls
	sgCardPadY = 12  // a card's edge → its first and last line
	sgRadius   = 12  // a card's corners
	sgRule     = 1   // a card's border and the hairline between rows
	sgRowH     = 48  // a row's least height
	sgRowPadY  = 8   // a row's top and bottom
	sgRowGapX  = 20  // a row's title → its control
	sgStackY   = 12  // pieces stacked inside a card
	sgInlineX  = 8   // controls side by side
	sgTextY    = 2   // a title → its one-line description
	sgListGap  = 8   // item cards in a list

	mgBtnH      = 27 // a button
	mgBtnSmH    = 26 // a small button
	mgBtnRadius = 6
	mgBtnPadX   = 12
	mgBtnSmPadX = 10

	sgSwitchW    = 32
	sgSwitchH    = 19
	sgSwitchKnob = 15

	sgInputH    = 27
	sgInputPadX = 10

	sgTabsH      = 32.5 // a tab strip
	sgTabsPad    = 3
	sgTabsRadius = 7
	sgTabRadius  = 6

	sgNavW        = 212 // the Settings sidebar
	sgNavRowH     = 30
	sgNavRadius   = 7
	sgNavSearchH  = 26
	sgNavGroupGap = 10

	sgTextTitle = 12.5 // a row's title, a button's label
	sgTextDesc  = 11.5 // a description
	sgTextCap   = 11   // a section caption
)

// ---------- kit scope ----------

var settingsKitDepth int

// withSettingsKit runs fn with the Alma kit on: the console helpers called
// inside draw Alma controls.
func withSettingsKit(fn func()) {
	settingsKitDepth++
	defer func() { settingsKitDepth-- }()
	fn()
}

// withoutSettingsKit runs fn with the kit off (a Board surface drawn from
// inside a Settings page).
func withoutSettingsKit(fn func()) {
	saved := settingsKitDepth
	settingsKitDepth = 0
	defer func() { settingsKitDepth = saved }()
	fn()
}

// inSettingsKit reports whether the view being built is a Settings page.
func inSettingsKit() bool { return settingsKitDepth > 0 }

// ---------- page, section, card ----------

// sgPage is a page's root column: at most sgPageMaxW wide and centred, its
// cards and sections sgCardGap apart.
func sgPage(key string, fn func()) ui.Element {
	return ui.Column().Key(key).Style(
		style.Width(style.Fill), style.MaxWidth(sgPageMaxW), style.Margin(0, style.AutoMargin),
		style.Gap(sgCardGap),
	).Children(fn)
}

// sgSectionTitle is a section's caption: 11px semibold capitals in muted
// ink, 2px in from the card's edge.
func sgSectionTitle(title string) {
	ui.Text(strings.ToUpper(title)).Style(
		style.FontSize(sgTextCap), style.FontWeight(600), style.LetterSpacing(0.55),
		style.TextColor(theme.Ink3), style.Padding(6, 2, 0, 2), style.SingleLine(true),
	)
}

// sgSection is a caption over the card (or block) fn draws.
func sgSection(key, title string, fn func()) ui.Element {
	return ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(sgTitleGap)).Children(func() {
		if title != "" {
			sgSectionTitle(title)
		}
		fn()
	})
}

// sgCardBoxStyle is a settings card's frame: fill, border and corners, no
// padding. hl rings it in the accent (a search or deep-link target).
func sgCardBoxStyle(hl bool) style.Attr {
	bc, bw := theme.Line, float32(sgRule)
	if hl {
		bc, bw = curLook().Accent.Primary.Alpha(0.55), 1.5
	}
	return style.Of(
		style.Width(style.Fill), style.Radius(sgRadius),
		style.Background(theme.SurfaceLowest), style.BorderWidth(bw), style.BorderColor(bc),
	)
}

// sgCard is a card holding free-form content: sgCardPadX in from its sides,
// sgCardPadY from its top and bottom, its pieces sgStackY apart.
func sgCard(key string, fn func()) ui.Element {
	return sgCardHL(key, false, fn)
}

func sgCardHL(key string, hl bool, fn func()) ui.Element {
	return ui.Column().Key(key).Style(
		sgCardBoxStyle(hl), style.Padding(sgCardPadY, sgCardPadX), style.Gap(sgStackY),
	).Children(func() {
		withContainerDepth(1, func() { sgOutsideGroup(fn) })
	})
}

// sgRuleLine is the 1px hairline between a card's rows, edge to edge.
func sgRuleLine() {
	ui.Box().Style(style.Width(style.Fill), style.Height(sgRule), style.Background(theme.Line), style.NoShrink(true))
}

// ---------- group and rows ----------

// A group is one card of rows split by hairlines. The stack counts the rows
// drawn so far in the open group, so each row after the first draws its own
// rule above it and a row that draws nothing leaves no stray line.
var sgGroupStack []*int

func sgInGroup() bool { return len(sgGroupStack) > 0 }

// sgOutsideGroup runs fn as free-form card content: rows drawn in it are
// not rows of the enclosing group.
func sgOutsideGroup(fn func()) {
	saved := sgGroupStack
	sgGroupStack = nil
	defer func() { sgGroupStack = saved }()
	fn()
}

// sGroup is a section caption over one card of rows. Everything fn draws
// through sRow, sgGroupItem or renderSettingItem becomes a row of the card.
func sGroup(key, title string, fn func()) ui.Element {
	return sgSection(key, title, func() {
		ui.Column().Key(key+"-card").Style(sgCardBoxStyle(false), style.Gap(0)).Children(func() {
			n := 0
			sgGroupStack = append(sgGroupStack, &n)
			defer func() { sgGroupStack = sgGroupStack[:len(sgGroupStack)-1] }()
			withContainerDepth(1, fn)
		})
	})
}

// sgGroupItem is one row of the open group holding free-form content: the
// rule above it (but for the first), the card's side padding, its pieces
// sgInlineX+2 apart. hl tints it (a search or deep-link target).
func sgGroupItem(key string, hl bool, body func()) ui.Element {
	if sgInGroup() {
		n := sgGroupStack[len(sgGroupStack)-1]
		if *n > 0 {
			sgRuleLine()
		}
		*n++
	}
	bg := style.Transparent
	if hl {
		bg = curLook().Accent.Primary.Alpha(0.07)
	}
	return ui.Column().Key(key).Style(
		style.Width(style.Fill), style.MinHeight(sgRowH), style.Padding(sgRowPadY+2, sgCardPadX),
		style.Gap(10), style.Justify(style.Center), style.Background(bg),
	).Children(func() { sgOutsideGroup(body) })
}

// sgRowText is a row's title over its one-line description.
func sgRowText(title, desc string) {
	ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(sgTextY)).Children(func() {
		ui.Text(title).Style(style.FontSize(sgTextTitle), style.FontWeight(500), style.TextColor(theme.Ink))
		if desc != "" {
			ui.Text(desc).Style(style.FontSize(sgTextDesc), style.LineHeight(1.4), style.TextColor(theme.Ink3))
		}
	})
}

// sRow is one settings row: a title and description on the left, the
// control fn draws on the right, sgRowGapX apart, sgRowH tall at least.
func sRow(key, title, desc string, control func()) ui.Element {
	return sgGroupItem(key, false, func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(sgRowGapX)).Children(func() {
			sgRowText(title, desc)
			if control != nil {
				ui.Row().Style(style.Align(style.Center), style.Gap(sgInlineX), style.NoShrink(true)).Children(control)
			}
		})
	})
}

// ---------- button ----------

type mgVariant int

const (
	mgPrimary     mgVariant = iota // accent fill
	mgOutline                      // muted fill
	mgGhost                        // fill on hover only
	mgDestructive                  // red fill
	mgDanger                       // red text, fill on hover only
)

// mgBtnColors is a variant's fill, hover fill and ink.
func mgBtnColors(v mgVariant) (bg, hover, fg style.Color) {
	lk := curLook()
	switch v {
	case mgPrimary:
		return lk.Accent.Primary, lk.Accent.Primary.Alpha(0.90), lk.Accent.OnPrimary
	case mgOutline:
		return theme.SurfaceContainer, theme.SurfaceContainer.Mix(theme.Ink, 0.07), theme.Ink
	case mgDestructive:
		return theme.TomatoD, theme.TomatoD.Alpha(0.90), theme.SurfaceLowest
	case mgDanger:
		return style.Transparent, theme.ErrBg, theme.TomatoD
	default:
		return style.Transparent, theme.RowHover(), theme.Ink2
	}
}

// mgBtn is the one Settings button: mgBtnH tall (mgBtnSmH small), radius 6,
// a 12.5px/500 label, no border or shadow, scale .96 while pressed.
func mgBtn(key, label string, v mgVariant, small bool, onClick func()) ui.Element {
	h, px := float32(mgBtnH), float32(mgBtnPadX)
	if small {
		h, px = mgBtnSmH, mgBtnSmPadX
	}
	bg, hover, fg := mgBtnColors(v)
	return ui.Row().Key(key).Style(
		style.Height(h), style.Padding(0, px), style.Radius(mgBtnRadius), style.Gap(6),
		style.Align(style.Center), style.Justify(style.Center),
		style.Background(bg), style.Hover(style.Background(hover)), style.Pressed(style.Scale(0.96)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(sgTextTitle), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	}).OnClick(onClick)
}

// mgIconBtn is mgBtn with a leading 13px icon.
func mgIconBtn(key, label string, icon *ui.SVG, v mgVariant, small bool, onClick func()) ui.Element {
	h, px := float32(mgBtnH), float32(mgBtnPadX)
	if small {
		h, px = mgBtnSmH, mgBtnSmPadX
	}
	bg, hover, fg := mgBtnColors(v)
	return ui.Row().Key(key).Style(
		style.Height(h), style.Padding(0, px), style.Radius(mgBtnRadius), style.Gap(6),
		style.Align(style.Center), style.Justify(style.Center),
		style.Background(bg), style.Hover(style.Background(hover)), style.Pressed(style.Scale(0.96)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		if icon != nil {
			ui.Icon(icon).Style(style.FontSize(13), style.TextColor(fg), style.NoShrink(true))
		}
		ui.Text(label).Style(style.FontSize(sgTextTitle), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	}).OnClick(onClick)
}

// ---------- switch, input, chip, dot ----------

// sgSwitch is the one Settings switch: 32×19, neutral. Off is the line
// colour, on is the foreground ink; a 15px knob slides to the far end.
func sgSwitch(key, label string, on bool, onToggle func()) ui.Element {
	track, knob := theme.Outline, theme.SurfaceLowest
	just := style.Start
	if on {
		track, just = theme.Ink, style.End
	}
	return ui.Row().Key(key).Style(
		style.Width(sgSwitchW), style.Height(sgSwitchH), style.Padding((sgSwitchH-sgSwitchKnob)/2),
		style.Radius(sgSwitchH/2), style.Align(style.Center), style.Justify(just),
		style.Background(track), style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Tooltip(label).Children(func() {
		ui.Box().Style(
			style.Width(sgSwitchKnob), style.Height(sgSwitchKnob), style.Radius(sgSwitchKnob/2),
			style.Background(knob),
		)
	}).OnClick(onToggle)
}

// sgInputStyle is the one Settings field: 27 tall, a 1px border, radius 6,
// and a ring in the accent while it has the focus.
func sgInputStyle() style.Attr {
	return style.Of(
		style.Height(sgInputH), style.Padding(0, sgInputPadX), style.Radius(mgBtnRadius),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.FontSize(sgTextTitle), style.TextColor(theme.Ink),
		style.Focused(style.BorderColor(curLook().Accent.Primary.Alpha(0.70))),
	)
}

// sgChip is a small status tag: padding 2×8, radius 5.
func sgChip(label string, bg, fg style.Color) {
	ui.Box().Style(style.Padding(2, 8), style.Radius(5), style.Background(bg), style.NoShrink(true)).Children(func() {
		ui.Text(label).Style(style.FontSize(sgTextCap), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	})
}

// sgDot is a status dot, size across (8, or 6 small).
func sgDot(col style.Color, size float32) {
	ui.Box().Style(style.Width(size), style.Height(size), style.Radius(size/2), style.Background(col), style.NoShrink(true))
}

// sgNote is a quiet one-line note box: padding 10, radius 6, 1px border.
func sgNote(key string, fn func()) ui.Element {
	return ui.Row().Key(key).Style(
		style.Width(style.Fill), style.Padding(8, 10), style.Radius(mgBtnRadius), style.Gap(8),
		style.Align(style.Center), style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Background(theme.SurfaceLow),
	).Children(fn)
}

// sgLink is an inline text link in the accent.
func sgLink(key, label string, onClick func()) ui.Element {
	return ui.Box().Key(key).Style(style.Cursor(style.CursorPointer), style.NoShrink(true)).
		Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(sgTextDesc), style.FontWeight(500), style.TextColor(curLook().Accent.Primary), style.SingleLine(true))
	}).OnClick(onClick)
}

// ---------- tab strip ----------

type sgTab struct {
	ID    string
	Label string
	Dot   bool   // a 6px green dot before the label (connected / active)
	DotA  string // what the dot says to assistive tech ("Telegram 已连接")
	A11y  string // the accessible label, when it must say more than Label
	Tip   string // a tooltip
}

// sgTabStrip is a segmented tab strip: a muted box sgTabsH tall, its tabs of
// equal width (fill) or hugging their labels, the active one a card-white
// tab with radius 6.
func sgTabStrip(key string, tabs []sgTab, active string, fill bool, onPick func(id string)) ui.Element {
	return ui.Row().Key(key).Role(ui.RoleTabList).Style(
		style.Height(sgTabsH), style.Padding(sgTabsPad), style.Radius(sgTabsRadius), style.Gap(2),
		style.Align(style.Center), style.Background(theme.SurfaceContainer),
		style.When(fill, style.Width(style.Fill)), style.When(!fill, style.NoShrink(true)),
	).Children(func() {
		for _, t := range tabs {
			t := t
			on := t.ID == active
			fg := theme.Ink2
			st := style.Of(
				style.Height(sgTabsH-2*sgTabsPad), style.Padding(0, 10), style.Radius(sgTabRadius), style.Gap(6),
				style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer),
				style.When(fill, style.Grow(1), style.Basis(0), style.MinWidth(0)), style.When(!fill, style.NoShrink(true)),
			)
			if on {
				fg = theme.Ink
				st = style.Of(st, style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line))
			} else {
				st = style.Of(st, style.Hover(style.Background(theme.RowHover())))
			}
			a11y := t.Label
			if t.A11y != "" {
				a11y = t.A11y
			}
			tab := ui.Row().Key(key + "-" + t.ID).Style(st).Role(ui.RoleButton).Label(a11y).Children(func() {
				if t.Dot {
					ui.Row().Key(key + "-" + t.ID + "-dot").Label(t.DotA).Style(style.NoShrink(true)).Children(func() { sgDot(theme.OkFg, 6) })
				}
				ui.Text(t.Label).Style(style.FontSize(sgTextTitle), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
			})
			if t.Tip != "" {
				tab.Tooltip(t.Tip)
			}
			if onPick != nil {
				tab.OnClick(func() { onPick(t.ID) })
			}
		}
	})
}
