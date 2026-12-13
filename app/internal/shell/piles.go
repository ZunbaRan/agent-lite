package shell

import (
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// Unified Card Handles (Scheme A):
// - Eliminates the redundant second floating orb beside the main Agent Lite ball.
// - Every desktop card cluster carries a sleek dark glass capsule handle right
//   above the cards (per-group draggable pile handle in By group mode; a single
//   unified deck handle in Tidy / Stack / Free modes).
// - Clicking the expand button turns that handle in-place into the full window
//   control toolbar (Tidy / Stack / By group / Manage / Stow / Close all).
// - When all cards are stowed, the Restore entry moves onto the main floating
//   ball's badge and hover petals.

const (
	deckHandleKey = "_deck"
	pilePad       = 8
	pileCompactH  = 28
	pileExpandedH = 30
	pileGapY      = 8
)

func (s *Shell) expandHandle(g string) {
	if g == "" {
		return
	}
	s.frags.pileExpanded = g
	s.frags.pileExpandRun++
	if s.frags.pileKey != nil {
		delete(s.frags.pileKey, g)
	}
	s.updatePiles()
}

func (s *Shell) collapseHandle() {
	if s.frags.pileExpanded == "" {
		return
	}
	prev := s.frags.pileExpanded
	s.frags.pileExpanded = ""
	s.frags.pileExpandRun++
	if s.frags.pileKey != nil {
		delete(s.frags.pileKey, prev)
	}
	s.updatePiles()
}

func (s *Shell) updatePiles() {
	s.invalidate()
	if s.panel == nil {
		return
	}
	if s.pileWs == nil {
		s.pileWs = map[string]*mygo.Window{}
	}
	want := map[string]bool{}
	if !s.manageOpen() && s.board.activeID == "" {
		for g := range s.frags.tops {
			want[g] = true
		}
	}
	// If the previously expanded handle disappeared after a mode switch (e.g.,
	// _deck -> personal or personal -> _deck), carry expansion to an active key.
	if s.frags.pileExpanded != "" && !want[s.frags.pileExpanded] {
		next := ""
		if want[deckHandleKey] {
			next = deckHandleKey
		} else {
			for _, grp := range s.groups() {
				if want[grp.ID] {
					next = grp.ID
					break
				}
			}
		}
		s.frags.pileExpanded = next
	}

	for g, w := range s.pileWs {
		if !want[g] {
			w.Destroy()
			delete(s.pileWs, g)
		}
	}
	mode := s.settings.get().Arrange
	stowed := s.stowedCount()
	totalN := len(s.frags.open)
	for g := range want {
		g := g
		expanded := s.frags.pileExpanded == g
		w := s.pileWs[g]
		if w == nil {
			initW := 440
			initH := pileCompactH
			if expanded {
				initW = 780
				initH = pileExpandedH
			}
			w = mygo.NewWindow(mygo.WindowOptions{
				Title: "Agent Lite Pile", Panel: true, Hidden: true, Frameless: true, Transparent: true,
				DisableShadow: true, DisableResize: true, Width: initW + 2*pilePad, Height: initH + 2*pilePad,
				Content: ui.View(func() { s.pileView(g) }),
			})
			w.OnMove(func() { s.pileMoved(g) })
			s.pileWs[g] = w
		}
		// Whenever a handle's rendered signature changes (compact <-> expanded,
		// 1 -> 2 cards adding Next, mode label, stowed count, hidden groups),
		// widen temporarily so mygo measures the true unclipped pill width.
		var sig string
		if expanded {
			sig = fmt.Sprintf("exp:%s:%d:%d:%d", mode, totalN, stowed, s.hiddenGroupCount())
		} else if g == deckHandleKey {
			sig = fmt.Sprintf("deck:%s:%d:%d", mode, totalN, stowed)
		} else {
			grp := s.groupByID(g)
			cards := s.pileCards(g)
			sig = fmt.Sprintf("grp:%s:%v:%d", grp.Name, len(cards) > 1, len(cards)/10)
		}
		if s.frags.pileKey == nil {
			s.frags.pileKey = map[string]string{}
		}
		if s.frags.pileKey[g] != sig {
			s.frags.pileKey[g] = sig
			if s.frags.pileW == nil {
				s.frags.pileW = map[string]int{}
			}
			if expanded {
				s.frags.pileW[g] = 780
			} else {
				s.frags.pileW[g] = 440
			}
		}
		s.placePile(g)
		w.ShowInactive()
		s.toLayer(w)
	}
	s.invalidate()
}

func (s *Shell) hiddenGroupCount() int {
	n := 0
	for _, g := range s.groups() {
		if s.groupHidden(g.ID) {
			n++
		}
	}
	return n
}

func (s *Shell) placePile(g string) {
	w, p := s.pileWs[g], s.frags.tops[g]
	if w == nil {
		return
	}
	expanded := s.frags.pileExpanded == g
	h := pileCompactH
	gapY := pileGapY
	if expanded {
		h = pileExpandedH
		gapY = 6
	}
	visW := max(140, s.frags.pileW[g])
	x := p.X
	y := p.Y - h - gapY
	work := s.frags.work
	if work.Width > 0 && work.Height > 0 {
		x = clamp(x, work.X+10, max(work.X+10, work.X+work.Width-10-visW))
		y = clamp(y, work.Y+2, max(work.Y+2, work.Y+work.Height-h-8))
	}
	r := rect{X: x - pilePad, Y: y - pilePad, Width: visW + 2*pilePad, Height: h + 2*pilePad}
	if s.frags.pilePlaced == nil {
		s.frags.pilePlaced = map[string]rect{}
	}
	s.frags.pilePlaced[g] = r
	s.frags.pileMoving = true
	if w.Bounds() != r {
		w.SetBounds(r)
	}
	s.frags.pileMoving = false
}

// pileMoved runs when a group handle moved: when the user dragged it, the whole
// pile follows and stays there.
func (s *Shell) pileMoved(g string) {
	if s.frags.pileMoving || s.pileWs[g] == nil || g == deckHandleKey || s.frags.pileExpanded == g {
		return
	}
	b := s.pileWs[g].Bounds()
	if placed, ok := s.frags.pilePlaced[g]; ok && placed == b {
		return
	}
	p := mygo.Point{X: b.X + pilePad, Y: b.Y + pilePad + pileCompactH + pileGapY}
	if old, ok := s.frags.tops[g]; ok && old == p {
		return
	}
	s.dropPile(g, p)
}

// dropPile keeps a pile at p.
func (s *Shell) dropPile(g string, p mygo.Point) {
	if s.frags.pileAt == nil {
		s.frags.pileAt = map[string]mygo.Point{}
	}
	s.frags.pileAt[g] = p
	s.arrange()
}

// pileCards are a group's cards in its pile, back to front.
func (s *Shell) pileCards(g string) []*fragment {
	var out []*fragment
	for _, f := range s.frags.open {
		if s.groupOf(f) == g && s.showing(f) && f.loose == nil {
			out = append(out, f)
		}
	}
	slices.SortStableFunc(out, func(x, y *fragment) int { return x.z - y.z })
	return out
}

func arrangeModeLabel(mode string) (string, *ui.SVG) {
	switch mode {
	case "stack":
		return "Stack", iconStack
	case "group":
		return "By group", iconGroup
	case "free":
		return "Free", iconTidy
	default:
		return "Tidy", iconTidy
	}
}

func (s *Shell) pileView(g string) {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))
	ui.Shortcut(0, ui.KeyEscape, func() { s.collapseHandle() })

	ui.Themed(s.themeSig()).Style(style.Background(style.Transparent)).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			expanded := s.frags.pileExpanded == g
			var p ui.Element
			if expanded {
				p = s.expandedHandleView(g)
			} else if g == deckHandleKey {
				p = s.compactDeckHandleView()
			} else {
				p = s.compactGroupHandleView(g)
			}
			sz := p.Size()
			ui.Effect(func() {
				w := int(sz.Get().Width + 0.5)
				if w > 0 {
					want := w + 4 // safety cushion against subpixel rounding clip
					if want != s.frags.pileW[g] {
						if s.frags.pileW == nil {
							s.frags.pileW = map[string]int{}
						}
						s.frags.pileW[g] = want
						go mygo.RunOnMain(func() { s.placePile(g) })
					}
				}
			})
		})
	})
}

func (s *Shell) compactGroupHandleView(g string) ui.Element {
	grp := s.groupByID(g)
	cards := s.pileCards(g)
	p := ui.Row().Key("pilet").Style(style.Margin(pilePad), style.Height(pileCompactH), style.Padding(0, 5, 0, 7), style.Gap(6), style.Radius(999), style.Align(style.Center), style.AlignSelf(style.Start), style.Background(style.RGBA(23, 21, 28, 0.90)), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.11)), style.Shadow(style.BoxShadow{X: 0, Y: 10, Blur: 22, Spread: -10, Color: style.RGBA(0, 0, 0, 0.65)}), style.Cursor(style.CursorGrab)).DragWindow().
		Tooltip("Drag to move the whole pile")
	s.enter(p, "pl:"+g, poseDealIn, style.Transform{}, curve(curveSpring, 550))
	p.Children(func() {
		ui.Column().Key("grip").Style(style.Gap(2), style.Margin(0, 2, 0, 0), style.Opacity(0.55)).Children(func() {
			for r := range 3 {
				ui.Row().Key(r).Style(style.Gap(2)).Children(func() {
					ui.Box().Key(0).Style(style.Width(3), style.Height(3), style.Radius(1.5), style.Background(theme.White))
					ui.Box().Key(1).Style(style.Width(3), style.Height(3), style.Radius(1.5), style.Background(theme.White))
				})
			}
		})
		ui.Box().Style(style.Width(8), style.Height(8), style.Radius(3), style.Background(grp.Tone.Fill))
		ui.Text(grp.Name).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.White), style.NoWrap(true))
		ui.Text(fmt.Sprint(len(cards))).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(grp.Tone.On), style.Background(grp.Tone.Fill), style.Radius(999), style.Padding(0, 7), style.LineHeight(1.6))
		if len(cards) > 1 {
			pileButton("Next", "Bring the next window in "+grp.Name+" forward").OnClick(func() {
				back := cards[0]
				s.frags.z++
				back.z = s.frags.z
				s.arrange()
			})
		}
		pileButton("Spread", "Tidy just "+grp.Name).OnClick(func() {
			s.focusGroup(g)
			s.setArrange("tidy")
		})
		pileButton("Original", "Restore original sizes for "+grp.Name).OnClick(func() {
			s.restoreGroupSizes(g)
		})
		ui.Box().Style(style.Width(1), style.Height(13), style.Background(style.RGBA(255, 255, 255, 0.16)), style.Margin(0, 1))
		pileExpandButton("Expand window controls").OnClick(func() {
			s.expandHandle(g)
		})
	})
	return p
}

func (s *Shell) compactDeckHandleView() ui.Element {
	mode := s.settings.get().Arrange
	modeName, modeIcon := arrangeModeLabel(mode)
	n := len(s.frags.open)
	p := ui.Row().Key("decklet").Style(style.Margin(pilePad), style.Height(pileCompactH), style.Padding(0, 5, 0, 9), style.Gap(7), style.Radius(999), style.Align(style.Center), style.AlignSelf(style.Start), style.Background(style.RGBA(23, 21, 28, 0.90)), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.11)), style.Shadow(style.BoxShadow{X: 0, Y: 10, Blur: 22, Spread: -10, Color: style.RGBA(0, 0, 0, 0.65)})).Role(ui.RoleToolbar).Label("Window controls")
	s.enter(p, "pl:"+deckHandleKey, poseDealIn, style.Transform{}, curve(curveSpring, 550))
	p.Children(func() {
		ui.Icon(modeIcon).Style(style.FontSize(12.5), style.TextColor(theme.Sun))
		ui.Text(countWord(n, "window", "windows")).Style(style.FontSize(11.5), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(theme.White), style.NoWrap(true))
		ui.Text("· "+modeName).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(style.Hex("#B8B2C4")), style.NoWrap(true))
		if k := s.stowedCount(); k > 0 {
			pileButton(fmt.Sprintf("Restore %d", k), "Restore stowed windows").OnClick(func() {
				s.restoreAll()
			})
		} else {
			pileButton("Stow", "Stow all windows").OnClick(func() {
				s.stowAll()
			})
		}
		ui.Box().Style(style.Width(1), style.Height(13), style.Background(style.RGBA(255, 255, 255, 0.16)), style.Margin(0, 1))
		pileExpandButton("Expand window controls").OnClick(func() {
			s.expandHandle(deckHandleKey)
		})
	})
	return p
}

func (s *Shell) expandedHandleView(g string) ui.Element {
	mode := s.settings.get().Arrange
	n := len(s.frags.open)
	// Match the compact handle's exact sleek pill DNA: slim 30px height,
	// full-pill Radius(999), matching dark glass surface & compact pill chips.
	rowSt := style.Of(
		style.Margin(pilePad), style.Height(pileExpandedH), style.Padding(0, 5, 0, 9),
		style.Gap(4), style.Align(style.Center), style.AlignSelf(style.Start),
		style.Radius(999), style.Background(style.RGBA(23, 21, 28, 0.92)),
		style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.12)),
		style.Shadow(style.BoxShadow{X: 0, Y: 12, Blur: 26, Spread: -10, Color: style.RGBA(0, 0, 0, 0.72)}),
		style.Origin(0.08, 0.5),
	)
	if s.frags.pileExpandRun > 0 {
		k := ui.Keyframes([]ui.Keyframe{
			{Value: 0},
			{At: 260 * time.Millisecond, Value: 1, Ease: curveSpring},
		})
		rowSt = style.Of(
			rowSt,
			ui.LivePose(func() style.Transform {
				v := k.Get()
				return style.Transform{ScaleX: 0.84 + 0.16*v, ScaleY: 0.94 + 0.06*v}
			}),
			ui.LiveOpacity(func() float32 { return min(float32(1), max(float32(0), k.Get()*2.5)) }),
		)
	}
	row := ui.Row().Key(fmt.Sprintf("hexp-%d", s.frags.pileExpandRun)).Style(rowSt).Role(ui.RoleToolbar).Label("Arrange windows")
	row.Children(func() {
		if g != deckHandleKey {
			grp := s.groupByID(g)
			cards := s.pileCards(g)
			ui.Row().Style(style.Gap(5), style.Align(style.Center), style.Padding(0, 4, 0, 0)).Children(func() {
				ui.Box().Style(style.Width(7), style.Height(7), style.Radius(3.5), style.Background(grp.Tone.Fill))
				ui.Text(grp.Name).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.White), style.NoWrap(true))
				ui.Text(fmt.Sprint(len(cards))).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(grp.Tone.On), style.Background(grp.Tone.Fill), style.Radius(999), style.Padding(0, 6), style.LineHeight(1.5))
			})
		} else {
			ui.Text(countWord(n, "window", "windows")).Style(style.FontSize(11), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(style.Hex("#C9C4D2")), style.Padding(0, 4, 0, 0), style.NoWrap(true))
		}
		ui.Box().Style(style.Width(1), style.Height(13), style.Background(style.RGBA(255, 255, 255, 0.14)), style.Margin(0, 1))

		handleBarButton("Tidy", iconTidy, mode == "tidy", func() { s.setArrange("tidy") })
		handleBarButton("Stack", iconStack, mode == "stack", func() { s.setArrange("stack") })
		handleBarButton("By group", iconGroup, mode == "group", func() { s.setArrange("group") })
		handleBarButton("Manage", iconManage, s.manageOpen(), func() {
			s.collapseHandle()
			s.openManage()
		})
		if k := s.stowedCount(); k > 0 {
			handleBarButton(fmt.Sprintf("Restore %d", k), iconStow, true, func() {
				s.collapseHandle()
				s.restoreAll()
			})
		} else {
			handleBarButton("Stow", iconStow, false, func() {
				s.collapseHandle()
				s.stowAll()
			})
		}
		for _, grp := range s.groups() {
			if !s.groupHidden(grp.ID) {
				continue
			}
			k := 0
			for _, f := range s.frags.open {
				if s.groupOf(f) == grp.ID {
					k++
				}
			}
			if k == 0 {
				continue
			}
			grp := grp
			ui.Box().Key("g"+grp.ID).Style(
				style.Height(21), style.Padding(0, 8), style.Radius(999),
				style.Background(style.RGBA(255, 255, 255, 0.12)),
				style.Hover(style.Background(style.RGBA(255, 255, 255, 0.22))),
				style.Cursor(style.CursorPointer),
			).Label("Show group "+grp.Name).Role(ui.RoleButton).Children(func() {
				ui.Row().Style(style.Gap(5), style.Align(style.Center), style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					ui.Box().Style(style.Width(7), style.Height(7), style.Radius(3.5), style.Background(grp.Tone.Fill))
					ui.Textf("%s · %d", grp.Name, k).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.White), style.NoWrap(true))
				})
			}).OnClick(func() {
				s.setGroupHidden(grp.ID, false)
			})
		}
		ui.Box().Style(style.Width(1), style.Height(13), style.Background(style.RGBA(255, 255, 255, 0.14)), style.Margin(0, 1))
		handleBarButton("Close all", nil, false, func() {
			s.collapseHandle()
			s.closeAllCards()
		})
		ui.Box().Key("handle-collapse").Style(
			style.Width(21), style.Height(21), style.Radius(10.5),
			style.Hover(style.Background(style.RGBA(255, 255, 255, 0.16))),
			style.Cursor(style.CursorPointer),
		).Label("Collapse window controls").Role(ui.RoleButton).Children(func() {
			ui.Icon(iconClose).Style(style.FontSize(11), style.TextColor(style.Hex("#C9C4D2")), style.Margin(style.AutoMargin))
		}).OnClick(func() {
			s.collapseHandle()
		})
	})
	return row
}

func handleBarButton(label string, icon *ui.SVG, sel bool, fn func()) {
	fg := theme.White
	st := style.Of(
		style.Height(21), style.Padding(0, 8), style.Radius(999), style.Cursor(style.CursorPointer),
		style.Pressed(style.Scale(0.92)),
		ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
	)
	if sel {
		st = style.Of(st, style.Background(theme.Sun))
		fg = theme.PureInk
	} else {
		st = style.Of(st, style.Background(style.RGBA(255, 255, 255, 0.08)), style.Hover(style.Background(style.RGBA(255, 255, 255, 0.18))))
	}
	ui.Box().Key("hb-"+label).Style(st).Label(label).Role(ui.RoleButton).Children(func() {
		ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			if icon != nil {
				ui.Icon(icon).Style(style.FontSize(11), style.TextColor(fg))
			}
			ui.Text(label).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(fg), style.NoWrap(true))
		})
	}).OnClick(func() {
		fn()
	})
}

func pileExpandButton(label string) ui.Element {
	return ui.Box().Key("hexpand").Group().Style(
		style.Height(20), style.Padding(0, 8), style.Radius(999),
		style.Background(style.RGBA(255, 255, 255, 0.14)),
		style.Hover(style.Background(theme.Sun)),
		style.Pressed(style.Scale(0.9)),
		ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
		style.Cursor(style.CursorPointer),
	).Label(label).Tooltip("Expand layout, stow, and manage controls").Role(ui.RoleButton).Children(func() {
		ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Margin(style.AutoMargin)).Children(func() {
			ui.Icon(iconTidy).Style(style.FontSize(10.5), style.TextColor(theme.White), style.GroupHover(style.TextColor(theme.PureInk)))
			ui.Text("Layout").Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.White), style.GroupHover(style.TextColor(theme.PureInk)), style.NoWrap(true))
		})
	})
}

func pileButton(label, desc string) ui.Element {
	return ui.Box().Key(label).Style(
		style.Height(20), style.Padding(0, 9), style.Radius(999),
		style.Background(style.RGBA(255, 255, 255, 0.12)),
		style.Hover(style.Background(style.RGBA(255, 255, 255, 0.26))),
		style.Pressed(style.Scale(0.9)),
		ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
		style.Cursor(style.CursorPointer),
	).Label(desc).Role(ui.RoleButton).Children(func() {
		ui.Text(label).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.White), style.Margin(style.AutoMargin))
	})
}
