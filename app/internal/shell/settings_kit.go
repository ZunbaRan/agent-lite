package shell

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/theme"
)

// ==================== SETTINGS GRID & QUIET-M3E KIT ====================
//
// Preserves the 18-page Settings IA and aligned card/group layout (`sgPage`,
// `sgSection`, `sgCard`, `sGroup`, `sRow`) while rendering every control in
// Agent Lite's native Quiet-M3E visual language (capsule `Radius(999)` pills,
// buttons, and segmented strips; MD3 36×20 Slate switches; `lk.ROuter` 16px
// cards with generous breathing room; and borderless filled `lk.Field` inputs).

const (
	sgPagePadX = 28  // content area's sides → the cards' outer edges
	sgPagePadY = 20  // content area's top → the first card
	sgPageMaxW = 880 // the page column's widest
	sgCardGap  = 16  // one card, section or block → the next
	sgTitleGap = 8   // a section title → its card
	sgCardPadX = 20  // a card's edge → its text and controls
	sgCardPadY = 16  // a card's edge → its first and last line
	sgRadius   = 16  // Quiet-M3E outer tile radius (lk.ROuter)
	sgRule     = 1   // a card's border and the hairline between rows
	sgRowH     = 56  // a row's least height (mgBtnH 32 + 2*(sgRowPadY+2) 24)
	sgRowPadY  = 10  // a row's top and bottom
	sgRowGapX  = 20  // a row's title → its control
	sgStackY   = 12  // pieces stacked inside a card
	sgInlineX  = 8   // controls side by side
	sgTextY    = 3   // a title → its one-line description
	sgListGap  = 10  // item cards in a list

	mgBtnH      = 32 // standard Quiet-M3E capsule button
	mgBtnSmH    = 28 // compact Quiet-M3E capsule button
	mgBtnRadius = 999
	mgBtnPadX   = 16
	mgBtnSmPadX = 12

	sgSwitchW    = 36
	sgSwitchH    = 20
	sgSwitchKnob = 14

	sgInputH    = 34
	sgInputPadX = 12

	sgTabsH      = 34 // capsule segmented tab strip
	sgTabsPad    = 3
	sgTabsRadius = 999
	sgTabRadius  = 999

	sgNavW        = 212 // the Settings sidebar
	sgNavRowH     = 36
	sgNavRadius   = 999
	sgNavSearchH  = 34
	sgNavGroupGap = 10

	sgTextTitle = 13.5 // a row's title
	sgTextDesc  = 12   // a description
	sgTextCap   = 12   // a section caption
)

// ---------- kit scope ----------

var settingsKitDepth int

// withSettingsKit marks the structural Settings page scope (inline page headers
// and grouped sGroup rows) while keeping Quiet-M3E visual controls everywhere.
func withSettingsKit(fn func()) {
	settingsKitDepth++
	defer func() { settingsKitDepth-- }()
	fn()
}

// withoutSettingsKit runs fn with the Settings layout scope off.
func withoutSettingsKit(fn func()) {
	saved := settingsKitDepth
	settingsKitDepth = 0
	defer func() { settingsKitDepth = saved }()
	fn()
}

// inSettingsKit reports whether the view being built is inside Settings layout scope.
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

// sgSectionTitle renders a Quiet-M3E section heading over a grouped card.
func sgSectionTitle(title string) {
	ui.Text(title).Style(
		style.FontSize(sgTextCap), style.FontWeight(600),
		style.TextColor(theme.Ink2), style.Padding(4, 4, 0, 4), style.SingleLine(true),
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

// sgCardBoxStyle is a settings card's frame in Quiet-M3E tokens (`lk.Tile`,
// `lk.TileBorder`, `sgRadius`). `hl` rings it softly in the accent.
func sgCardBoxStyle(hl bool) style.Attr {
	lk := curLook()
	bc, bw := lk.TileBorder, float32(sgRule)
	if lk.TileBorderW > 0 {
		bw = lk.TileBorderW
	}
	if hl {
		bc, bw = lk.Accent.Primary.Alpha(0.48), 1.5
	}
	return style.Of(
		style.Width(style.Fill), style.Radius(sgRadius),
		style.Background(lk.Tile), style.BorderWidth(bw), style.BorderColor(bc),
	)
}

// sgCard is a card holding free-form content.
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

// sgRuleLine is the 1px divider between a card's rows (inset cleanly within sGroup cards).
func sgRuleLine() {
	if sgInGroup() {
		ui.Box().Style(style.Height(sgRule), style.Margin(0, sgCardPadX), style.Background(curLook().Divider), style.NoShrink(true))
		return
	}
	ui.Box().Style(style.Width(style.Fill), style.Height(sgRule), style.Background(curLook().Divider), style.NoShrink(true))
}

// ---------- group and rows ----------

var sgGroupStack []*int

func sgInGroup() bool { return len(sgGroupStack) > 0 }

func sgOutsideGroup(fn func()) {
	saved := sgGroupStack
	sgGroupStack = nil
	defer func() { sgGroupStack = saved }()
	fn()
}

// sGroup is a section caption over one Quiet-M3E card of rows.
func sGroup(key, title string, fn func()) ui.Element {
	return sgSection(key, title, func() {
		ui.Column().Key(key+"-card").Style(sgCardBoxStyle(false), style.Overflow(style.Clip), style.Gap(0)).Children(func() {
			n := 0
			sgGroupStack = append(sgGroupStack, &n)
			defer func() { sgGroupStack = sgGroupStack[:len(sgGroupStack)-1] }()
			withContainerDepth(1, fn)
		})
	})
}

// sgGroupItem is one row of the open group holding free-form content.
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
		bg = curLook().Accent.Container.Alpha(0.32)
	}
	return ui.Column().Key(key).Style(
		style.Width(style.Fill), style.MinHeight(sgRowH), style.Padding(sgRowPadY+2, sgCardPadX),
		style.Gap(10), style.Justify(style.Center), style.Background(bg),
	).Children(func() { sgOutsideGroup(body) })
}

// sgRowText renders a row's semibold title over its muted description.
func sgRowText(title, desc string) {
	ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(sgTextY)).Children(func() {
		ui.Text(title).Style(style.FontSize(sgTextTitle), style.FontWeight(600), style.TextColor(theme.Ink))
		if desc != "" {
			ui.Text(desc).Style(style.FontSize(sgTextDesc), style.LineHeight(1.45), style.TextColor(theme.Ink3))
		}
	})
}

// sRow is one settings row: title + description on the left, controls on the right.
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

// ---------- Quiet-M3E capsule buttons ----------

type mgVariant int

const (
	mgPrimary     mgVariant = iota // filled Accent.Primary capsule
	mgOutline                      // outlined transparent Quiet-M3E capsule
	mgGhost                        // text capsule in Accent.Primary
	mgDestructive                  // filled red capsule
	mgDanger                       // red text capsule, ErrBg on hover
)

func mgBtnStyle(v mgVariant, h, px float32) (st style.Attr, fg style.Color) {
	lk := curLook()
	base := style.Of(
		style.Height(h), style.Padding(0, px), style.Radius(mgBtnRadius), style.Gap(6),
		style.Align(style.Center), style.Justify(style.Center),
		style.Pressed(style.Scale(0.97)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	)
	switch v {
	case mgPrimary:
		return style.Of(base,
			style.Background(lk.Accent.Primary),
			style.Hover(style.Background(lk.Accent.Primary.Alpha(0.90))),
		), lk.Accent.OnPrimary
	case mgOutline:
		bdCol := theme.Outline
		fgCol := theme.Ink2
		if lk.E >= 0.5 {
			bdCol = lk.Identity.Primary.Alpha(0.30)
			fgCol = lk.Identity.OnContainer
		}
		return style.Of(base,
			style.Background(style.Transparent),
			style.BorderWidth(1), style.BorderColor(bdCol),
			style.Hover(style.Background(lk.RowHover)),
		), fgCol
	case mgDestructive:
		return style.Of(base,
			style.Background(theme.TomatoD),
			style.Hover(style.Background(theme.TomatoD.Alpha(0.90))),
		), theme.SurfaceLowest
	case mgDanger:
		return style.Of(base,
			style.Background(style.Transparent),
			style.Hover(style.Background(theme.ErrBg)),
		), theme.TomatoD
	default: // mgGhost
		return style.Of(base,
			style.Background(style.Transparent),
			style.Hover(style.Background(lk.RowHover)),
		), lk.Accent.Primary
	}
}

func mgBtn(key, label string, v mgVariant, small bool, onClick func()) ui.Element {
	h, px := float32(mgBtnH), float32(mgBtnPadX)
	fontSz := float32(12)
	if small {
		h, px, fontSz = mgBtnSmH, mgBtnSmPadX, 11.5
	}
	st, fg := mgBtnStyle(v, h, px)
	return ui.Row().Key(key).Style(st).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(fontSz), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	}).OnClick(onClick)
}

func mgIconBtn(key, label string, icon *ui.SVG, v mgVariant, small bool, onClick func()) ui.Element {
	h, px := float32(mgBtnH), float32(mgBtnPadX)
	fontSz := float32(12)
	if small {
		h, px, fontSz = mgBtnSmH, mgBtnSmPadX, 11.5
	}
	st, fg := mgBtnStyle(v, h, px)
	return ui.Row().Key(key).Style(st).Role(ui.RoleButton).Label(label).Children(func() {
		if icon != nil {
			ui.Icon(icon).Style(style.FontSize(13.5), style.TextColor(fg), style.NoShrink(true))
		}
		ui.Text(label).Style(style.FontSize(fontSz), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	}).OnClick(onClick)
}

// ---------- MD3 switch, Quiet-M3E filled input, capsule pill, note ----------

// sgSwitch renders Agent Lite's genuine MD3 36×20 switch (Accent.Primary when on,
// SurfaceHighest + 1px Outline + Ink3 knob when off).
func sgSwitch(key, label string, on bool, onToggle func()) ui.Element {
	lk := curLook()
	trackSt := style.Of(
		style.Width(sgSwitchW), style.Height(sgSwitchH), style.Padding(3),
		style.Radius(999), style.Align(style.Center),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	)
	thumbSz := float32(12)
	thumbCol := theme.Ink3
	if on {
		trackSt = style.Of(trackSt, style.Background(lk.Accent.Primary), style.Justify(style.End))
		thumbSz = sgSwitchKnob
		thumbCol = lk.Accent.OnPrimary
	} else {
		trackSt = style.Of(trackSt, style.Background(theme.SurfaceHighest), style.BorderWidth(1), style.BorderColor(theme.Outline), style.Justify(style.Start))
	}
	return ui.Row().Key(key).Style(trackSt).Role(ui.RoleButton).Label(label).Tooltip(label).Children(func() {
		ui.Box().Style(
			style.Width(thumbSz), style.Height(thumbSz), style.Radius(thumbSz/2),
			style.Background(thumbCol),
		)
	}).OnClick(onToggle)
}

// sgInputStyle renders Agent Lite's Quiet-M3E 34px filled borderless field.
func sgInputStyle() style.Attr {
	lk := curLook()
	return style.Of(
		style.Height(sgInputH), style.Padding(0, sgInputPadX), style.Radius(lk.RField),
		style.Background(lk.Field), style.BorderWidth(1), style.BorderColor(style.Transparent),
		style.FontSize(lk.Type.Body), style.TextColor(theme.Ink),
		style.Focused(style.Background(theme.SurfaceLowest), style.BorderColor(lk.Accent.Primary.Alpha(0.45))),
	)
}

// sgChip renders a Quiet-M3E capsule status pill.
func sgChip(label string, bg, fg style.Color) {
	ui.Box().Style(style.Padding(2, 9), style.Radius(999), style.Background(bg), style.NoShrink(true)).Children(func() {
		ui.Text(label).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	})
}

func sgDot(col style.Color, size float32) {
	ui.Box().Style(style.Width(size), style.Height(size), style.Radius(size/2), style.Background(col), style.NoShrink(true))
}

// sgNote renders a soft Quiet-M3E tonal info banner (zero hard border).
func sgNote(key string, fn func()) ui.Element {
	lk := curLook()
	return ui.Row().Key(key).Style(
		style.Width(style.Fill), style.Padding(10, 14), style.Radius(lk.RInner), style.Gap(8),
		style.Align(style.Center), style.Background(lk.TonalBg),
	).Children(fn)
}

func sgLink(key, label string, onClick func()) ui.Element {
	return ui.Box().Key(key).Style(style.Cursor(style.CursorPointer), style.NoShrink(true)).
		Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(sgTextDesc), style.FontWeight(600), style.TextColor(curLook().Accent.Primary), style.SingleLine(true))
	}).OnClick(onClick)
}

// ---------- Quiet-M3E capsule segmented tab strip ----------

type sgTab struct {
	ID    string
	Label string
	Dot   bool
	DotA  string
	A11y  string
	Tip   string
}

func sgTabStrip(key string, tabs []sgTab, active string, fill bool, onPick func(id string)) ui.Element {
	lk := curLook()
	return ui.Row().Key(key).Role(ui.RoleTabList).Style(
		style.Height(sgTabsH), style.Padding(sgTabsPad), style.Radius(sgTabsRadius), style.Gap(2),
		style.Align(style.Center), style.Background(lk.Track),
		style.When(fill, style.Width(style.Fill)), style.When(!fill, style.NoShrink(true)),
	).Children(func() {
		for _, t := range tabs {
			t := t
			on := t.ID == active
			fg, fw := theme.Ink2, style.Weight(500)
			st := style.Of(
				style.Height(sgTabsH-2*sgTabsPad), style.Padding(0, 13), style.Radius(sgTabRadius), style.Gap(6),
				style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer),
				style.When(fill, style.Grow(1), style.Basis(0), style.MinWidth(0)), style.When(!fill, style.NoShrink(true)),
			)
			if on {
				fg, fw = lk.SelFg, style.Weight(600)
				st = style.Of(st, style.Background(lk.SelBg))
			} else {
				st = style.Of(st, style.Background(style.Transparent), style.Hover(style.Background(lk.RowHover)))
			}
			a11y := t.Label
			if t.A11y != "" {
				a11y = t.A11y
			}
			tab := ui.Row().Key(key + "-" + t.ID).Style(st).Role(ui.RoleButton).Label(a11y).Children(func() {
				if t.Dot {
					ui.Row().Key(key + "-" + t.ID + "-dot").Label(t.DotA).Style(style.NoShrink(true)).Children(func() { sgDot(theme.OkFg, 6) })
				}
				ui.Text(t.Label).Style(style.FontSize(lk.Type.Meta), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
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

// ---------- left-list / right-detail split ----------

const sgSplitListW = 244

// sgSplitLayout draws a Quiet-M3E Left-List (244px) / Right-Detail split pane,
// matching the 模型服务商 layout across 连接器, MCP, Skill, 子代理 and 项目模板.
// In a floating card narrower than two columns it is one column: the list,
// then the detail of the row clicked, with a way back.
func sgSplitLayout(key string, detailHL bool, leftFn, rightFn func()) ui.Element {
	return sgResponsiveSplitLayout(activeSurfaceShell, key, "", nil, detailHL, leftFn, rightFn)
}

// splitDrills is the stack of split lists being built. A row built inside one
// opens the detail screen of the split on top.
var splitDrills []func()

func withSplitDrill(open, fn func()) {
	splitDrills = append(splitDrills, open)
	defer func() { splitDrills = splitDrills[:len(splitDrills)-1] }()
	fn()
}

// currentSplitDrill opens the detail screen of the split list being built. It
// is nil outside a card. Take it while building; call it from the handler.
func currentSplitDrill() func() {
	if len(splitDrills) == 0 {
		return nil
	}
	return splitDrills[len(splitDrills)-1]
}

// sgResponsiveSplitLayout is sgSplitLayout with the shell given. The narrow
// layout's state is the card's own (fragment.fields "drill:"+key). selectedID
// names the open item, so a new item is a new detail screen; onBack, when
// set, runs as the card returns to its list.
func sgResponsiveSplitLayout(s *Shell, key, selectedID string, onBack func(), detailHL bool, leftFn, rightFn func()) ui.Element {
	var f *fragment
	if s != nil {
		f = s.currentSurfaceFragment()
	}
	var drill func()
	if f != nil {
		drill = func() { f.setDrill(key, "detail") }
	}
	list := func() {
		withSplitDrill(drill, func() {
			withContainerDepth(1, func() { sgOutsideGroup(leftFn) })
		})
	}
	if f != nil && s.isCompactCardViewport() {
		if f.fields["drill:"+key] != "detail" {
			return ui.Column().Key(key+"-list").Style(
				sgCardBoxStyle(false), style.Width(style.Fill), style.Padding(6), style.Gap(1),
			).Children(list)
		}
		back := s.splitBack(key)
		return ui.Column().Key(key+"-drill-"+selectedID).Style(style.Width(style.Fill), style.Gap(sgCardGap)).Children(func() {
			ui.Row().Key(key+"-topbar").Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
				sgBackPill(key+"-back", s.tr("返回列表", "List"), func() {
					if onBack != nil {
						onBack()
					}
					back()
				})
			})
			ui.Column().Key(key+"-detail").Style(
				sgCardBoxStyle(detailHL), style.Width(style.Fill), style.MinWidth(0),
				style.Padding(sgCardPadY, sgCardPadX), style.Gap(sgStackY),
			).Children(func() {
				withContainerDepth(1, func() { sgOutsideGroup(rightFn) })
			})
		})
	}
	return ui.Row().Key(key).Style(
		style.Width(style.Fill), style.Align(style.Start), style.Gap(sgCardGap),
	).Children(func() {
		ui.Column().Key(key+"-list").Style(
			sgCardBoxStyle(false), style.Width(sgSplitListW), style.NoShrink(true),
			style.Padding(6), style.Gap(1),
		).Children(func() {
			list()
		})
		ui.Column().Key(key+"-detail").Style(
			sgCardBoxStyle(detailHL), style.Grow(1), style.MinWidth(0),
			style.Padding(sgCardPadY, sgCardPadX), style.Gap(sgStackY),
		).Children(func() {
			withContainerDepth(1, func() { sgOutsideGroup(rightFn) })
		})
	})
}

// sgBackPill is the "← label" capsule at the top of a card's detail screen.
func sgBackPill(key, label string, onClick func()) ui.Element {
	lk := curLook()
	return ui.Row().Key(key).Style(
		style.Height(mgBtnH), style.Padding(0, 12, 0, 9), style.Radius(999), style.Gap(5),
		style.Align(style.Center), style.NoShrink(true), style.Cursor(style.CursorPointer),
		style.Background(lk.TonalBg), style.Hover(style.Background(theme.SurfaceHigh)),
	).Role(ui.RoleButton).Label("← " + label).Children(func() {
		ui.Icon(lucide.ArrowLeft()).Style(style.FontSize(13), style.TextColor(lk.TonalFg), style.NoShrink(true))
		ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(lk.TonalFg), style.SingleLine(true))
	}).OnClick(onClick)
}

// sgSplitGroupLabel renders a quiet section caption inside a 244px split list card.
func sgSplitGroupLabel(key, title string) {
	if title == "" {
		return
	}
	ui.Text(title).Key(key).Style(
		style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3),
		style.Padding(8, 10, 3, 10), style.SingleLine(true),
	)
}

// sgSplitCompactRow renders one capsule item row in a 244px split list card.
func sgSplitCompactRow(key, monogram, title, tip string, active, dotOn bool, dotCol style.Color, dotLabel string, onClick func()) ui.Element {
	if drill := currentSplitDrill(); drill != nil {
		pick := onClick
		onClick = func() {
			drill()
			if pick != nil {
				pick()
			}
		}
	}
	lk := curLook()
	bg, hover := style.Transparent, theme.SurfaceHigh
	fg, fw := theme.Ink2, style.Weight(500)
	monoBg, monoFg := lk.TonalBg, lk.TonalFg
	if active {
		bg, hover = theme.SecContainer, theme.SecContainer
		fg, fw = theme.OnSecContainer, style.Weight(600)
		monoBg, monoFg = theme.SurfaceLowest.Alpha(0.82), theme.OnSecContainer
	}
	row := ui.Row().Key(key).Style(
		style.Width(style.Fill), style.Height(sgNavRowH), style.Padding(0, 10), style.Radius(999), style.Gap(8),
		style.Align(style.Center), style.Background(bg), style.Hover(style.Background(hover)), style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(title).Children(func() {
		if monogram != "" {
			ui.Box().Style(
				style.Width(22), style.Height(22), style.Radius(7), style.Background(monoBg),
				style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
			).Children(func() {
				fs := float32(9.5)
				if len([]rune(monogram)) == 1 && len(monogram) > 1 {
					fs = 10.5
				}
				ui.Text(monogram).Style(style.FontSize(fs), style.FontWeight(700), style.TextColor(monoFg), style.SingleLine(true))
			})
		}
		ui.Text(title).Style(
			style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg),
			style.Grow(1), style.MinWidth(0), style.SingleLine(true),
		)
		if dotOn {
			d := ui.Row().Key(key + "-dot").Style(style.NoShrink(true)).Children(func() {
				sgDot(dotCol, 6)
			})
			if dotLabel != "" {
				d.Label(dotLabel)
			}
		}
	})
	if tip != "" {
		row.Tooltip(tip)
	}
	if onClick != nil {
		row.OnClick(onClick)
	}
	return row
}
