package shell

import (
	"fmt"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/bus"
	"agentlite/internal/card"
	"agentlite/internal/theme"
)

// ==================== MERGE-SAFE PER-SHELL CARD UI STATE ====================
// Stores Console-local inline card collapse state without mutating consoleState
// in console.go. Per-card interactive widget state (active tab index, checklist
// toggles, simulator values) lives on card.Card.EnsureState() so it persists
// across re-renders AND stays synchronized if the user later pops the card out.

type consoleCardUIState struct {
	collapsed map[*card.Card]bool // default false => expanded
}

var (
	consoleCardsExtMu sync.Mutex
	consoleCardsExt   = map[*Shell]*consoleCardUIState{}
)

func consoleCardsState(s *Shell) *consoleCardUIState {
	consoleCardsExtMu.Lock()
	defer consoleCardsExtMu.Unlock()
	if st, ok := consoleCardsExt[s]; ok {
		return st
	}
	st := &consoleCardUIState{
		collapsed: map[*card.Card]bool{},
	}
	consoleCardsExt[s] = st
	return st
}

// consoleRenderCardMessage renders a full Interactive UI v2 Card (m.card != nil,
// e.g. multi-tab capability manuals, KPI dashboards, comparison tables,
// checklists, simulators, charts, and interactive action pills) directly inline
// inside the Console chat stream using Quiet M3E Bright styling.
func (s *Shell) consoleRenderCardMessage(m *message) {
	if m == nil || m.card == nil {
		return
	}
	cd := m.card
	dispTitle := strings.TrimSpace(s.localizeActionTitle(cd.Title))
	if dispTitle == "" {
		dispTitle = s.tr("交互卡片", "Interactive Card")
	}

	// Compact operational receipt (e.g. "✓ Added a todo · Undo") with no blocks/actions.
	if cd.Undo != nil && len(cd.Blocks) == 0 && len(cd.Actions) == 0 {
		s.consoleRenderUndoReceiptCard(m, cd, dispTitle)
		return
	}

	stUI := consoleCardsState(s)
	collapsed := stUI.collapsed[cd]
	seed := theme.Seed(cd.Tone)
	slate := theme.Seed(theme.SeedSlate)
	isDefaultTone := seed.Primary == slate.Primary

	badgeBg, badgeFg := seed.Container, seed.OnContainer
	if isDefaultTone {
		badgeBg, badgeFg = theme.SecContainer, theme.OnSecContainer
	}

	var copyAct *card.Action
	var footerActs []card.Action
	for i := range cd.Actions {
		if cd.Actions[i].Kind == "copy" && copyAct == nil {
			a := cd.Actions[i]
			copyAct = &a
			continue
		}
		footerActs = append(footerActs, cd.Actions[i])
	}

	tabCount := consoleCardTabCount(cd)
	metaPill := ""
	if tabCount > 0 {
		metaPill = fmt.Sprintf(s.tr("%d 个分页", "%d tabs"), tabCount)
	} else if len(cd.Blocks) > 0 {
		metaPill = cardArtifactSummary(cd)
	}

	headerTitle := dispTitle
	if cd.Faded {
		headerTitle += s.tr(" · 已撤销", " · undone")
	}

	// Outer Quiet M3E Bright inline card aligned cleanly to the 760px chat column.
	outer := ui.Column().Key(fmt.Sprintf("cm-%d", m.id)).Style(
		style.Width(style.Fill), style.MinWidth(0),
		style.Radius(18),
		style.Background(theme.SurfaceLowest),
		style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.Overflow(style.Clip),
	)
	width := outer.Size()
	outer.Children(func() {
		// ---- Card Header ----
		ui.Row().Key(fmt.Sprintf("cc-hdr-%d", m.id)).Style(
			style.Width(style.Fill), style.MinWidth(0),
			style.Padding(13, 18), style.Gap(10), style.Align(style.Center),
		).Children(func() {
			// Left: subtle icon badge + title + optional tab/summary pill
			ui.Row().Key("cc-hdr-left").Style(style.Grow(1), style.MinWidth(0), style.Gap(10), style.Align(style.Center)).Children(func() {
				ico := lucide.Sparkles()
				if tabCount > 0 {
					ico = lucide.BookOpen()
				}
				ui.Box().Key("cc-ico").Style(
					style.Width(28), style.Height(28), style.Radius(9),
					style.Background(badgeBg), style.NoShrink(true),
				).Children(func() {
					ui.Icon(ico).Style(style.FontSize(14), style.TextColor(badgeFg), style.Margin(style.AutoMargin))
				})

				ui.Column().Key("cc-title-col").Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.MinWidth(0)).Children(func() {
						ui.Text(headerTitle).Selectable().Style(
							style.Font(theme.Display), style.FontSize(14.5), style.FontWeight(600),
							style.TextColor(theme.Ink), style.SingleLine(true), style.MinWidth(0),
						)
						if metaPill != "" {
							ui.Box().Key("cc-meta-pill").Hidden(func() bool { return width.Get().Width < 480 }).Style(
								style.Padding(2, 8), style.Radius(999),
								style.Background(theme.SurfaceLow), style.NoShrink(true),
							).Children(func() {
								ui.Text(metaPill).Style(
									style.FontSize(11), style.FontWeight(500),
									style.TextColor(theme.Ink3), style.NoWrap(true),
								)
							})
						}
					})
					if collapsed {
						if sub := consoleCardCollapsedPreview(cd); sub != "" {
							ui.Text(sub).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
						}
					}
				})
			})

			// Right: quiet header controls (Copy, Artifacts, Pop-out, Collapse/Expand)
			ui.Row().Key("cc-hdr-right").Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				if copyAct != nil {
					copied := s.copiedCard == cd
					lbl := s.tr("复制", "Copy")
					ico := iconCopy
					if copied {
						lbl = s.tr("已复制", "Copied")
						ico = iconCheck
					}
					consoleCardQuietBtn(fmt.Sprintf("cc-copy-%d", m.id), lbl, ico, false, func() {
						s.consoleCardAction(cd, *copyAct)
					})
				}
				if cd.CanPin() {
					consoleCardQuietBtn(fmt.Sprintf("cc-res-%d", m.id), s.tr("查看成果库", "Artifacts"), lucide.Layers(), true, func() {
						s.consoleSwitchView(cViewResources)
					})
					pinLbl := s.tr("在浮窗打开", "Open in floating window")
					if s.isCardPinned(cd) {
						pinLbl = s.tr("切换浮窗", "Focus floating window")
					}
					consoleCardQuietBtn(fmt.Sprintf("cc-pin-%d", m.id), pinLbl, iconWindow, true, func() {
						s.pinCard(cd)
					})
				}

				toggleLbl := s.tr("收起", "Collapse")
				chevRot := float32(180)
				if collapsed {
					toggleLbl = s.tr("展开", "Expand")
					chevRot = 0
				}
				ui.Row().Key(fmt.Sprintf("cc-toggle-%d", m.id)).Style(
					style.Padding(5, 10), style.Radius(999), style.Gap(4), style.Align(style.Center),
					style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(toggleLbl).Children(func() {
					ui.Icon(lucide.ChevronDown()).Style(
						style.FontSize(12), style.TextColor(theme.Ink2), style.Rotate(chevRot),
					)
					ui.Text(toggleLbl).Style(
						style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.NoWrap(true),
					)
				}).OnClick(func() {
					stUI.collapsed[cd] = !collapsed
					s.invalidate()
				})
			})
		})

		if collapsed {
			return
		}

		// Hairline divider below header
		ui.Box().Key(fmt.Sprintf("cc-div-%d", m.id)).Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		// ---- Card Body & Interactive Blocks ----
		ui.Column().Key(fmt.Sprintf("cc-body-%d", m.id)).Style(
			style.Width(style.Fill), style.MinWidth(0),
			style.Padding(16, 18, 18, 18), style.Gap(14),
		).Children(func() {
			if len(cd.Blocks) > 0 {
				s.consoleCardBlocksView(cd, m.id, seed, isDefaultTone)
			}

			hasUndo := cd.Undo != nil && !cd.Faded
			if len(footerActs) > 0 || hasUndo {
				if len(cd.Blocks) > 0 {
					ui.Box().Key(fmt.Sprintf("cc-fdiv-%d", m.id)).Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
				}
				ui.Row().Key(fmt.Sprintf("cc-acts-%d", m.id)).Style(
					style.Width(style.Fill), style.Wrap(true), style.Gap(8), style.Align(style.Center),
				).Children(func() {
					for i, act := range footerActs {
						act := act
						actLbl := s.localizeActionLabel(act.Label)
						ui.Row().Key(fmt.Sprintf("cc-act-%d-%d", m.id, i)).Style(
							style.Padding(7, 14), style.Radius(999), style.Gap(6), style.Align(style.Center),
							style.Background(theme.SecContainer),
							style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(actLbl).Children(func() {
							switch act.Kind {
							case "open":
								ui.Icon(iconWindow).Style(style.FontSize(12), style.TextColor(theme.OnSecContainer))
							case "copy":
								ui.Icon(iconCopy).Style(style.FontSize(12), style.TextColor(theme.OnSecContainer))
							case "ask", "fill":
								ui.Icon(iconSpark).Style(style.FontSize(12), style.TextColor(theme.OnSecContainer))
							}
							ui.Text(actLbl).Style(
								style.FontSize(12.5), style.FontWeight(500),
								style.TextColor(theme.OnSecContainer), style.SingleLine(true),
							)
						}).OnClick(func() {
							s.consoleCardAction(cd, act)
						})
					}
					if hasUndo {
						ui.Spacer()
						undoLbl := s.tr("撤销", "Undo")
						ui.Row().Key(fmt.Sprintf("cc-undo-%d", m.id)).Style(
							style.Padding(6, 12), style.Radius(999), style.Gap(5), style.Align(style.Center),
							style.Background(style.Transparent), style.BorderWidth(1), style.BorderColor(theme.Outline),
							style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(undoLbl).Children(func() {
							ui.Icon(lucide.RotateCcw()).Style(style.FontSize(12), style.TextColor(theme.Ink2))
							ui.Text(undoLbl).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2), style.NoWrap(true))
						}).OnClick(func() {
							s.undoCard(cd)
							s.consoleToast(s.tr("已撤销操作", "Action undone"))
						})
					}
				})
			}
		})
	})
}

func (s *Shell) consoleRenderUndoReceiptCard(m *message, cd *card.Card, title string) {
	ui.Row().Key(fmt.Sprintf("cm-%d", m.id)).Style(
		style.Width(style.Fill), style.MinWidth(0),
		style.Padding(12, 16), style.Radius(16), style.Gap(10), style.Align(style.Center),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
	).Children(func() {
		ui.Box().Key("cc-ok").Style(
			style.Width(24), style.Height(24), style.Radius(12),
			style.Background(theme.OkBg), style.NoShrink(true),
		).Children(func() {
			ui.Icon(iconCheck).Style(style.FontSize(13), style.TextColor(theme.OkFg), style.Margin(style.AutoMargin))
		})
		ui.Text(title).Selectable().Style(
			style.FontSize(13.5), style.FontWeight(500), style.TextColor(theme.Ink),
			style.Grow(1), style.MinWidth(0),
		)
		if cd.Faded {
			ui.Text(s.tr("已撤销", "Undone")).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true))
		} else {
			undoLbl := s.tr("撤销", "Undo")
			ui.Box().Key(fmt.Sprintf("cc-undo-%d", m.id)).Style(
				style.Padding(5, 12), style.Radius(999),
				style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(undoLbl).Children(func() {
				ui.Text(undoLbl).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
			}).OnClick(func() {
				s.undoCard(cd)
				s.consoleToast(s.tr("已撤销操作", "Action undone"))
			})
		}
	})
}

func consoleCardQuietBtn(key, label string, ico *ui.SVG, iconOnly bool, onClick func()) {
	if iconOnly {
		ui.Box().Key(key).Style(
			style.Width(28), style.Height(28), style.Radius(999),
			style.Background(style.Transparent),
			style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(label).Tooltip(label).Children(func() {
			ui.Icon(ico).Style(style.FontSize(13.5), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
		}).OnClick(onClick)
		return
	}
	ui.Row().Key(key).Style(
		style.Padding(5, 10), style.Radius(999), style.Gap(5), style.Align(style.Center),
		style.Background(theme.SurfaceLow),
		style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Tooltip(label).Children(func() {
		ui.Icon(ico).Style(style.FontSize(12), style.TextColor(theme.Ink2))
		ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.NoWrap(true))
	}).OnClick(onClick)
}

func consoleCardTabCount(cd *card.Card) int {
	if cd == nil {
		return 0
	}
	n := 0
	for _, b := range cd.Blocks {
		if b.Type == "tabs" {
			n += len(b.Tabs)
		}
	}
	return n
}

func consoleCardCollapsedPreview(cd *card.Card) string {
	if cd == nil {
		return ""
	}
	for _, b := range cd.Blocks {
		switch b.Type {
		case "tabs":
			if len(b.Tabs) > 0 {
				lbls := make([]string, 0, len(b.Tabs))
				for _, tb := range b.Tabs {
					if t := strings.TrimSpace(tb.Label); t != "" {
						lbls = append(lbls, t)
					}
				}
				return strings.Join(lbls, " · ")
			}
		case "markdown", "text", "callout":
			if t := strings.TrimSpace(b.Text); t != "" {
				return consoleExcerpt(t, 64)
			}
		case "list":
			if len(b.Items) > 0 {
				return consoleExcerpt(b.Items[0].Title, 64)
			}
		case "kv":
			if len(b.Pairs) > 0 {
				return consoleExcerpt(b.Pairs[0][0]+": "+b.Pairs[0][1], 64)
			}
		}
	}
	return ""
}

// consoleCardBlocksView renders every Interactive UI v2 block adapted to
// Console's generous 760px desktop width and Quiet M3E Bright surface hierarchy.
func (s *Shell) consoleCardBlocksView(cd *card.Card, msgID int, seed theme.SeedPalette, isDefaultTone bool) {
	st := cd.EnsureState()
	mdOpts := s.imMarkdownOpts()
	insetMdOpts := s.markdownOptsWithCodeBg(theme.SurfaceLowest)

	for i, b := range cd.Blocks {
		b := b
		bKey := fmt.Sprintf("cb-%d-%d", msgID, i)
		switch strings.ToLower(strings.TrimSpace(b.Type)) {
		case "markdown", "text":
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			ui.Column().Key(bKey).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
				markdown.View(b.Text, mdOpts)
			})

		case "callout":
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			ui.Row().Key(bKey).Style(
				style.Width(style.Fill), style.MinWidth(0),
				style.Padding(11, 14), style.Radius(12), style.Gap(10), style.Align(style.Start),
				style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Icon(lucide.Lightbulb()).Style(
					style.FontSize(14), style.TextColor(seed.Primary),
					style.Margin(3, 0, 0, 0), style.NoShrink(true),
				)
				ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
					markdown.View(b.Text, insetMdOpts)
				})
			})

		case "divider":
			ui.Box().Key(bKey).Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		case "list":
			s.consoleCardListBlock(bKey, b.Items, seed, isDefaultTone)

		case "kv":
			s.consoleCardKVBlock(bKey, b.Pairs)

		case "kpi_grid":
			s.consoleCardKPIGridBlock(bKey, b.KPIs, seed)

		case "chart":
			if b.Chart != nil {
				ui.Column().Key(bKey).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
					s.renderChartBlock(i, b.Chart, seed, false)
				})
			}

		case "compare":
			if b.Compare != nil {
				s.consoleCardCompareBlock(bKey, b.Compare, seed)
			}

		case "timeline":
			if len(b.Steps) > 0 {
				ui.Column().Key(bKey).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
					s.renderTimelineBlock(i, b.Steps, seed)
				})
			}

		case "tabs":
			if len(b.Tabs) > 0 {
				s.consoleCardTabsBlock(bKey, i, b.Tabs, st, seed, isDefaultTone, insetMdOpts)
			}

		case "checklist":
			if len(b.Checks) > 0 {
				s.consoleCardChecklistBlock(bKey, i, b.Checks, st, seed)
			}

		case "simulator":
			if b.Sim != nil {
				ui.Column().Key(bKey).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
					s.renderSimulatorBlock(i, b.Sim, st, seed)
				})
			}
		}
	}
}

func (s *Shell) consoleCardListBlock(key string, items []card.Item, seed theme.SeedPalette, isDefaultTone bool) {
	pillBg, pillFg := seed.Container, seed.OnContainer
	if isDefaultTone {
		pillBg, pillFg = theme.SecContainer, theme.OnSecContainer
	}
	ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(9)).Children(func() {
		for j, it := range items {
			title := strings.TrimSpace(it.Title)
			meta := s.localizeDayLabel(strings.TrimSpace(it.Meta))
			longMeta := len([]rune(meta)) > 10 || strings.Contains(meta, "\n")
			if longMeta {
				ui.Column().Key(j).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Row().Style(style.Gap(9), style.Align(style.Start)).Children(func() {
						ui.Box().Style(
							style.Width(6), style.Height(6), style.Radius(2),
							style.Background(seed.Primary), style.NoShrink(true),
							style.Rotate(45), style.Margin(7, 0, 0, 0),
						)
						if title != "" {
							ui.Text(title).Selectable().Style(
								style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink),
								style.LineHeight(1.48), style.Grow(1), style.MinWidth(0),
							)
						} else {
							ui.Text(meta).Selectable().Style(
								style.FontSize(13), style.TextColor(theme.Ink2),
								style.LineHeight(1.55), style.Grow(1), style.MinWidth(0),
							)
						}
					})
					if title != "" {
						ui.Text(meta).Selectable().Style(
							style.FontSize(12.5), style.TextColor(theme.Ink2),
							style.LineHeight(1.55), style.Padding(0, 0, 0, 15),
						)
					}
				})
			} else {
				ui.Row().Key(j).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(9), style.Align(style.Start)).Children(func() {
					ui.Box().Style(
						style.Width(6), style.Height(6), style.Radius(2),
						style.Background(seed.Primary), style.NoShrink(true),
						style.Rotate(45), style.Margin(7, 0, 0, 0),
					)
					ui.Text(title).Selectable().Style(
						style.FontSize(13.5), style.TextColor(theme.Ink),
						style.LineHeight(1.5), style.Grow(1), style.MinWidth(0),
					)
					if meta != "" {
						ui.Text(meta).Selectable().Style(
							style.Font(theme.Display), style.FontWeight(600), style.FontSize(11.5),
							style.Background(pillBg), style.TextColor(pillFg),
							style.Radius(7), style.Padding(2, 8), style.FontFeatures("tnum"),
							style.SingleLine(true), style.NoShrink(true),
						)
					}
				})
			}
		}
	})
}

func (s *Shell) consoleCardKVBlock(key string, pairs [][2]string) {
	ui.Column().Key(key).Style(
		style.Width(style.Fill), style.MinWidth(0),
		style.Padding(11, 14), style.Radius(13), style.Gap(8),
		style.Background(theme.SurfaceLow),
	).Children(func() {
		for j, p := range pairs {
			kTxt := strings.TrimSpace(p[0])
			vTxt := strings.TrimSpace(p[1])
			if len([]rune(kTxt)) > 14 {
				ui.Column().Key(j).Style(style.Gap(2)).Children(func() {
					ui.Text(kTxt).Selectable().Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink3))
					ui.Text(vTxt).Selectable().Style(style.FontSize(13), style.TextColor(theme.Ink), style.LineHeight(1.52))
				})
			} else {
				ui.Row().Key(j).Style(style.Gap(14), style.Align(style.Start)).Children(func() {
					ui.Text(kTxt).Selectable().Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink3), style.Width(132), style.NoShrink(true))
					ui.Text(vTxt).Selectable().Style(style.FontSize(13), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.LineHeight(1.52))
				})
			}
		}
	})
}

func (s *Shell) consoleCardKPIGridBlock(key string, kpis []card.KPI, seed theme.SeedPalette) {
	grid := ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(10))
	size := grid.Size()
	grid.Children(func() {
		ui.DynamicOn(func() int {
			width := size.Get().Width
			if width >= 510 {
				return 4
			}
			return 2
		}, func(cols int) {
			for start := 0; start < len(kpis); start += cols {
				end := min(len(kpis), start+cols)
				ui.Row().Key(start).Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
					for j := start; j < end; j++ {
						k := kpis[j]
						ui.Column().Key(j).Style(
							style.Grow(1), style.Basis(0), style.MinWidth(0),
							style.Padding(12, 14), style.Gap(4), style.Radius(14),
							style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
						).Children(func() {
							ui.Text(k.Label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true))
							ui.Text(k.Value).Selectable().Style(
								style.Font(theme.Display), style.FontSize(20), style.FontWeight(600),
								style.LetterSpacing(-0.4), style.FontFeatures("tnum"), style.TextColor(theme.Ink), style.SingleLine(true),
							)
							if k.Delta != "" {
								bg, fg := kpiDeltaColors(k.Tone, seed)
								ui.Text(k.Delta).Style(
									style.FontSize(11), style.FontWeight(600), style.TextColor(fg), style.Background(bg),
									style.Radius(999), style.Padding(2, 8), style.AlignSelf(style.Start), style.SingleLine(true),
								)
							}
						})
					}
				})
			}
		})
	})
}

func (s *Shell) consoleCardCompareBlock(key string, cmp *card.CompareSpec, seed theme.SeedPalette) {
	ui.Column().Key(key).Style(
		style.Width(style.Fill), style.MinWidth(0),
		style.Radius(14), style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.Background(theme.SurfaceLowest), style.Overflow(style.ScrollX),
	).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(float32(28+130*len(cmp.Headers)))).Children(func() {
			ui.Row().Key("hdr").Style(style.Width(style.Fill), style.Padding(9, 14), style.Gap(10), style.Background(theme.SurfaceLow)).Children(func() {
				for colIdx, h := range cmp.Headers {
					col := theme.Ink2
					if cmp.HighlightCol > 0 && colIdx == cmp.HighlightCol {
						col = seed.Primary
					}
					ui.Text(h).Key(colIdx).Selectable().Style(
						style.FontSize(12), style.FontWeight(600), style.TextColor(col),
						style.Grow(1), style.Basis(0), style.MinWidth(0), style.LineHeight(1.35),
					)
				}
			})
			for rIdx, row := range cmp.Rows {
				ui.Box().Key(fmt.Sprintf("sep-%d", rIdx)).Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
				ui.Row().Key(rIdx).Style(style.Width(style.Fill), style.Padding(9, 14), style.Gap(10), style.Align(style.Start)).Children(func() {
					for colIdx := range cmp.Headers {
						val := ""
						if colIdx < len(row) {
							val = row[colIdx]
						}
						col, w := theme.Ink2, style.Weight(400)
						switch {
						case colIdx == 0:
							col, w = theme.Ink, 600
						case cmp.HighlightCol > 0 && colIdx == cmp.HighlightCol:
							col, w = theme.Ink, 600
						}
						ui.Text(val).Key(colIdx).Selectable().Style(
							style.FontSize(12.5), style.FontWeight(w), style.TextColor(col),
							style.Grow(1), style.Basis(0), style.MinWidth(0), style.LineHeight(1.45),
						)
					}
				})
			}
		})
	})
}

func (s *Shell) consoleCardTabsBlock(key string, blockIdx int, panes []card.TabPane, st *card.UIState, seed theme.SeedPalette, isDefaultTone bool, mdOpts *markdown.Options) {
	active := st.Tabs[blockIdx]
	if active < 0 || active >= len(panes) {
		active = 0
	}
	ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(10)).Children(func() {
		// Crisp Quiet M3E wrapping pill tab bar (SecContainer active pill)
		ui.Row().Key(fmt.Sprintf("ctabs-bar-%d", blockIdx)).Role(ui.RoleTabList).Style(
			style.Width(style.Fill), style.Wrap(true), style.Gap(6), style.Align(style.Center),
		).Children(func() {
			for idx, pane := range panes {
				idx := idx
				lbl := strings.TrimSpace(pane.Label)
				isActive := idx == active
				tabSt := style.Of(
					style.Padding(6, 13), style.Radius(999),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				)
				fg, fw := theme.Ink2, style.Weight(500)
				if isActive {
					tabSt = style.Of(tabSt,
						style.Background(theme.SecContainer),
						style.BorderWidth(1), style.BorderColor(theme.SecContainer),
					)
					fg, fw = theme.OnSecContainer, 600
				} else {
					tabSt = style.Of(tabSt,
						style.Background(theme.SurfaceLow),
						style.BorderWidth(1), style.BorderColor(theme.Outline),
						style.Hover(style.Background(theme.SurfaceHigh)),
					)
				}
				tabEl := ui.Box().Key(fmt.Sprintf("ctab-%d-%d", blockIdx, idx)).
					Style(tabSt).Role(ui.RoleTab).Label(lbl).Focusable().Children(func() {
					ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg), style.NoWrap(true))
				})
				if !isActive {
					tabEl.OnClick(func() {
						st.Tabs[blockIdx] = idx
						s.invalidate()
					})
				}
			}
		})

		// Active tab pane content
		p := panes[active]
		ui.Column().Key(fmt.Sprintf("ctab-pane-%d-%d", blockIdx, active)).Style(
			style.Width(style.Fill), style.MinWidth(0),
			style.Padding(14, 16), style.Radius(14), style.Gap(10),
			style.Background(theme.SurfaceLow),
		).Children(func() {
			hasContent := false
			if strings.TrimSpace(p.Text) != "" {
				hasContent = true
				ui.Column().Key("pane-md").Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
					markdown.View(p.Text, mdOpts)
				})
			}
			if len(p.Items) > 0 {
				hasContent = true
				s.consoleCardListBlock(fmt.Sprintf("pane-items-%d-%d", blockIdx, active), p.Items, seed, isDefaultTone)
			}
			if len(p.Pairs) > 0 {
				hasContent = true
				ui.Column().Key(fmt.Sprintf("pane-kv-%d-%d", blockIdx, active)).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(7)).Children(func() {
					for j, kv := range p.Pairs {
						kTxt := strings.TrimSpace(kv[0])
						vTxt := strings.TrimSpace(kv[1])
						if len([]rune(kTxt)) > 14 {
							ui.Column().Key(j).Style(style.Gap(2)).Children(func() {
								ui.Text(kTxt).Selectable().Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink3))
								ui.Text(vTxt).Selectable().Style(style.FontSize(13), style.TextColor(theme.Ink), style.LineHeight(1.5))
							})
						} else {
							ui.Row().Key(j).Style(style.Gap(14), style.Align(style.Start)).Children(func() {
								ui.Text(kTxt).Selectable().Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink3), style.Width(124), style.NoShrink(true))
								ui.Text(vTxt).Selectable().Style(style.FontSize(13), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.LineHeight(1.5))
							})
						}
					}
				})
			}
			if !hasContent {
				ui.Text(s.tr("此分页暂无内容", "No items in this tab")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			}
		})
	})
}

func (s *Shell) consoleCardChecklistBlock(key string, blockIdx int, checks []card.CheckItem, st *card.UIState, seed theme.SeedPalette) {
	ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(6)).Children(func() {
		for j, ch := range checks {
			ch := ch
			ckKey := card.CheckKey(blockIdx, j)
			done := st.Checks[ckKey]
			ui.Row().Key(j).Style(
				style.Width(style.Fill), style.MinWidth(0),
				style.Gap(10), style.Padding(9, 12), style.Radius(12),
				style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)),
				style.Align(style.Center), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(ch.Label).Children(func() {
				boxSt := style.Of(
					style.Width(18), style.Height(18), style.Radius(6),
					style.BorderWidth(1.5), style.BorderColor(theme.Ink3), style.NoShrink(true),
				)
				if done {
					boxSt = style.Of(
						style.Width(18), style.Height(18), style.Radius(9),
						style.Background(seed.Primary), style.BorderWidth(1.5), style.BorderColor(seed.Primary),
						style.NoShrink(true),
					)
				}
				ui.Box().Key("ck").Style(boxSt).Children(func() {
					if done {
						ui.Icon(iconCheck).Style(style.FontSize(11), style.TextColor(seed.OnPrimary), style.Margin(style.AutoMargin))
					}
				})
				txtSt := style.Of(style.FontSize(13), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0))
				if done {
					txtSt = style.Of(txtSt, style.TextColor(theme.Ink3))
				}
				ui.Text(ch.Label).Style(txtSt)
				if ch.Meta != "" {
					ui.Text(ch.Meta).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.NoShrink(true))
				}
			}).OnClick(func() {
				st.Checks[ckKey] = !done
				s.invalidate()
			})
		}
	})
}

// consoleCardAction executes an Interactive UI card Action cleanly inside
// Console without popping Mode 1 floating overlays.
func (s *Shell) consoleCardAction(cd *card.Card, a card.Action) {
	if a.Kind == "" {
		a.Kind = a.Type
	}
	switch a.Kind {
	case "copy":
		val := a.Value
		if strings.TrimSpace(val) == "" && cd != nil {
			val = formatCardPlainText(cd)
		}
		s.copyText(val)
		s.copiedCard = cd
		s.consoleToast(s.tr("已复制到剪贴板", "Copied to clipboard"))
		if s.bus != nil && cd != nil {
			s.bus.Publish(bus.Event{Name: "card:copied", Text: "user copied the result of “" + cd.Title + "”"})
		}
		s.invalidate()
	case "fill":
		s.setConsoleDraft(a.Prompt)
		s.setChatInput(a.Prompt)
		s.consoleToast(s.tr("已填入输入框", "Filled into composer"))
		s.invalidate()
	case "ask":
		if strings.TrimSpace(a.Prompt) != "" {
			s.send(a.Prompt, "card")
		}
	case "open", "open_artifact":
		s.cardAction(cd, a)
	}
}
