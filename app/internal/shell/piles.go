package shell

import (
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo"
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
				Content: ui.View(func(c *ui.Context) { s.pileView(c, g) }),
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
		w.Invalidate()
	}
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

func (s *Shell) pileView(c *ui.Context, g string) {
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	c.OnShortcut(0, ui.KeyEscape, func() { s.collapseHandle() })

	expanded := s.frags.pileExpanded == g
	var p ui.Element
	if expanded {
		p = s.expandedHandleView(c, g)
	} else if g == deckHandleKey {
		p = s.compactDeckHandleView(c)
	} else {
		p = s.compactGroupHandleView(c, g)
	}

	if w := int(p.LayoutBounds().W + 0.5); w > 0 {
		want := w + 4 // safety cushion against subpixel rounding clip
		if want != s.frags.pileW[g] {
			if s.frags.pileW == nil {
				s.frags.pileW = map[string]int{}
			}
			s.frags.pileW[g] = want
			go mygo.RunOnMain(func() { s.placePile(g) })
		}
	}
}

func (s *Shell) compactGroupHandleView(c *ui.Context, g string) ui.Element {
	grp := s.groupByID(g)
	cards := s.pileCards(g)
	p := ui.Row(c.Key("pilet")).Margin(pilePad).Height(pileCompactH).Padding(0, 5, 0, 7).Gap(6).Radius(999).AlignItems(ui.Center).AlignSelf(ui.Start).
		Background(ui.RGBA(23, 21, 28, 0.90)).Border(1, ui.RGBA(255, 255, 255, 0.11)).
		Shadow(0, 10, 22, -10, ui.RGBA(0, 0, 0, 0.65)).DragWindow().Cursor(ui.CursorGrab).
		Tooltip("Drag to move the whole pile")
	s.enter(c, p, "pl:"+g, poseDealIn, ui.Pose{}, curve(curveSpring, 550))
	p.Children(func() {
		ui.Column(c.Key("grip")).Gap(2).Margin(0, 2, 0, 0).Opacity(0.55).Children(func() {
			for r := range 3 {
				ui.Row(c.Key(r)).Gap(2).Children(func() {
					ui.Box(c.Key(0)).Size(3, 3).Radius(1.5).Background(theme.White)
					ui.Box(c.Key(1)).Size(3, 3).Radius(1.5).Background(theme.White)
				})
			}
		})
		ui.Box(c).Size(8, 8).Radius(3).Background(grp.Tone.Fill)
		ui.Text(c, grp.Name).FontSize(11.5).FontWeight(700).TextColor(theme.White).NoWrap()
		ui.Text(c, fmt.Sprint(len(cards))).FontSize(10.5).FontWeight(700).TextColor(grp.Tone.On).Background(grp.Tone.Fill).Radius(999).Padding(0, 7).LineHeight(1.6)
		if len(cards) > 1 && pileButton(c, "Next", "Bring the next window in "+grp.Name+" forward") {
			back := cards[0]
			s.frags.z++
			back.z = s.frags.z
			s.arrange()
		}
		if pileButton(c, "Spread", "Tidy just "+grp.Name) {
			s.focusGroup(g)
			s.setArrange("tidy")
		}
		if pileButton(c, "Original", "Restore original sizes for "+grp.Name) {
			s.restoreGroupSizes(g)
		}
		ui.Box(c).Size(1, 13).Background(ui.RGBA(255, 255, 255, 0.16)).Margin(0, 1)
		if pileExpandButton(c, "Expand window controls") {
			s.expandHandle(g)
		}
	})
	return p
}

func (s *Shell) compactDeckHandleView(c *ui.Context) ui.Element {
	mode := s.settings.get().Arrange
	modeName, modeIcon := arrangeModeLabel(mode)
	n := len(s.frags.open)
	p := ui.Row(c.Key("decklet")).Margin(pilePad).Height(pileCompactH).Padding(0, 5, 0, 9).Gap(7).Radius(999).AlignItems(ui.Center).AlignSelf(ui.Start).
		Background(ui.RGBA(23, 21, 28, 0.90)).Border(1, ui.RGBA(255, 255, 255, 0.11)).
		Shadow(0, 10, 22, -10, ui.RGBA(0, 0, 0, 0.65)).Role(ui.RoleToolbar).Label("Window controls")
	s.enter(c, p, "pl:"+deckHandleKey, poseDealIn, ui.Pose{}, curve(curveSpring, 550))
	p.Children(func() {
		ui.Icon(c, modeIcon).FontSize(12.5).TextColor(theme.Sun)
		ui.Text(c, countWord(n, "window", "windows")).FontSize(11.5).FontWeight(700).FontFeatures("tnum").TextColor(theme.White).NoWrap()
		ui.Text(c, "· "+modeName).FontSize(11).FontWeight(600).TextColor(ui.Hex("#B8B2C4")).NoWrap()
		if k := s.stowedCount(); k > 0 {
			if pileButton(c, fmt.Sprintf("Restore %d", k), "Restore stowed windows") {
				s.restoreAll()
			}
		} else if pileButton(c, "Stow", "Stow all windows") {
			s.stowAll()
		}
		ui.Box(c).Size(1, 13).Background(ui.RGBA(255, 255, 255, 0.16)).Margin(0, 1)
		if pileExpandButton(c, "Expand window controls") {
			s.expandHandle(deckHandleKey)
		}
	})
	return p
}

func (s *Shell) expandedHandleView(c *ui.Context, g string) ui.Element {
	mode := s.settings.get().Arrange
	n := len(s.frags.open)
	// Match the compact handle's exact sleek pill DNA: slim 30px height,
	// full-pill Radius(999), matching dark glass surface & compact pill chips.
	row := ui.Row(c.Key("hexp")).Margin(pilePad).Height(pileExpandedH).Padding(0, 5, 0, 9).Gap(4).AlignItems(ui.Center).AlignSelf(ui.Start).
		Radius(999).Background(ui.RGBA(23, 21, 28, 0.92)).Border(1, ui.RGBA(255, 255, 255, 0.12)).
		Shadow(0, 12, 26, -10, ui.RGBA(0, 0, 0, 0.72)).Role(ui.RoleToolbar).Label("Arrange windows").
		TransformOrigin(0.08, 0.5)
	if s.frags.pileExpandRun > 0 {
		k := row.Keyframes("hexpMotion", []ui.Keyframe{
			{Value: 0},
			{At: 260 * time.Millisecond, Value: 1, Ease: curveSpring},
		}, ui.KeyframeOptions{Run: s.frags.pileExpandRun})
		row.Scale(0.84+0.16*k, 0.94+0.06*k).Opacity(min(float32(1), max(float32(0), k*2.5)))
	}
	row.Children(func() {
		if g != deckHandleKey {
			grp := s.groupByID(g)
			cards := s.pileCards(g)
			ui.Row(c).Gap(5).AlignItems(ui.Center).Padding(0, 4, 0, 0).Children(func() {
				ui.Box(c).Size(7, 7).Radius(3.5).Background(grp.Tone.Fill)
				ui.Text(c, grp.Name).FontSize(11).FontWeight(700).TextColor(theme.White).NoWrap()
				ui.Text(c, fmt.Sprint(len(cards))).FontSize(10).FontWeight(700).TextColor(grp.Tone.On).Background(grp.Tone.Fill).Radius(999).Padding(0, 6).LineHeight(1.5)
			})
		} else {
			ui.Text(c, countWord(n, "window", "windows")).FontSize(11).FontWeight(650).FontFeatures("tnum").TextColor(ui.Hex("#C9C4D2")).Padding(0, 4, 0, 0).NoWrap()
		}
		ui.Box(c).Size(1, 13).Background(ui.RGBA(255, 255, 255, 0.14)).Margin(0, 1)

		handleBarButton(c, "Tidy", iconTidy, mode == "tidy", func() { s.setArrange("tidy") })
		handleBarButton(c, "Stack", iconStack, mode == "stack", func() { s.setArrange("stack") })
		handleBarButton(c, "By group", iconGroup, mode == "group", func() { s.setArrange("group") })
		handleBarButton(c, "Manage", iconManage, s.manageOpen(), func() {
			s.collapseHandle()
			s.openManage()
		})
		if k := s.stowedCount(); k > 0 {
			handleBarButton(c, fmt.Sprintf("Restore %d", k), iconStow, true, func() {
				s.collapseHandle()
				s.restoreAll()
			})
		} else {
			handleBarButton(c, "Stow", iconStow, false, func() {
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
			b := ui.Box(c.Key("g"+grp.ID)).Height(21).Padding(0, 8).Radius(999).Background(ui.RGBA(255, 255, 255, 0.12)).
				Label("Show group " + grp.Name).Cursor(ui.CursorPointer)
			if b.Hovered() {
				b.Background(ui.RGBA(255, 255, 255, 0.22))
			}
			if b.Children(func() {
				ui.Row(c).Gap(5).AlignItems(ui.Center).Fill().Children(func() {
					ui.Box(c).Size(7, 7).Radius(3.5).Background(grp.Tone.Fill)
					ui.Text(c, fmt.Sprintf("%s · %d", grp.Name, k)).FontSize(10.5).FontWeight(650).TextColor(theme.White).NoWrap()
				})
			}).Clicked() {
				s.setGroupHidden(grp.ID, false)
			}
		}
		ui.Box(c).Size(1, 13).Background(ui.RGBA(255, 255, 255, 0.14)).Margin(0, 1)
		handleBarButton(c, "Close all", nil, false, func() {
			s.collapseHandle()
			s.closeAllCards()
		})
		cb := ui.Box(c.Key("handle-collapse")).Size(21, 21).Radius(10.5).Label("Collapse window controls").Cursor(ui.CursorPointer).Role(ui.RoleButton)
		if cb.Hovered() {
			cb.Background(ui.RGBA(255, 255, 255, 0.16))
		}
		if cb.Children(func() {
			ui.Icon(c, iconClose).FontSize(11).TextColor(ui.Hex("#C9C4D2")).Margin(ui.Auto)
		}).Clicked() {
			s.collapseHandle()
		}
	})
	return row
}

func handleBarButton(c *ui.Context, label string, icon *ui.SVG, sel bool, fn func()) {
	b := ui.Box(c.Key("hb-" + label)).Height(21).Padding(0, 8).Radius(999).Label(label).Cursor(ui.CursorPointer).Role(ui.RoleButton)
	fg := theme.White
	switch {
	case sel:
		b.Background(theme.Sun)
		fg = theme.Ink
	case b.Hovered():
		b.Background(ui.RGBA(255, 255, 255, 0.18))
	default:
		b.Background(ui.RGBA(255, 255, 255, 0.08))
	}
	if b.Pressed() {
		b.AnimatePose(ui.Pose{Scale: 0.92}, snap)
	} else {
		b.AnimatePose(ui.Pose{}, snap)
	}
	if b.Children(func() {
		ui.Row(c).Gap(4).AlignItems(ui.Center).Fill().Children(func() {
			if icon != nil {
				ui.Icon(c, icon).FontSize(11).TextColor(fg)
			}
			ui.Text(c, label).FontSize(10.5).FontWeight(700).TextColor(fg).NoWrap()
		})
	}).Clicked() {
		fn()
	}
}

func pileExpandButton(c *ui.Context, label string) bool {
	b := ui.Box(c.Key("hexpand")).Height(20).Padding(0, 8).Radius(999).
		Background(ui.RGBA(255, 255, 255, 0.14)).Label(label).
		Tooltip("Expand layout, stow, and manage controls").Cursor(ui.CursorPointer).Role(ui.RoleButton)
	fg := theme.White
	if b.Hovered() {
		b.Background(theme.Sun)
		fg = theme.Ink
	}
	if b.Pressed() {
		b.AnimatePose(ui.Pose{Scale: 0.9}, snap)
	} else {
		b.AnimatePose(ui.Pose{}, snap)
	}
	return b.Children(func() {
		ui.Row(c).Gap(4).AlignItems(ui.Center).Margin(ui.Auto).Children(func() {
			ui.Icon(c, iconTidy).FontSize(10.5).TextColor(fg)
			ui.Text(c, "Layout").FontSize(10.5).FontWeight(700).TextColor(fg).NoWrap()
		})
	}).Clicked()
}

func pileButton(c *ui.Context, label, desc string) bool {
	b := ui.Box(c.Key(label)).Height(20).Padding(0, 9).Radius(999).Background(ui.RGBA(255, 255, 255, 0.12)).Label(desc).Cursor(ui.CursorPointer)
	if b.Hovered() {
		b.Background(ui.RGBA(255, 255, 255, 0.26))
	}
	if b.Pressed() {
		b.AnimatePose(ui.Pose{Scale: 0.9}, snap)
	} else {
		b.AnimatePose(ui.Pose{}, snap)
	}
	return b.Children(func() {
		ui.Text(c, label).FontSize(10.5).FontWeight(700).TextColor(theme.White).Margin(ui.Auto)
	}).Clicked()
}
