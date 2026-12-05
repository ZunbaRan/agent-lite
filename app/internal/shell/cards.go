package shell

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/macos"
	"agentlite/internal/theme"
)

// Cards (the fragments' windows) live on their own: they stay when the
// panel or capsule closes, and the dock arranges them (PROTOTYPE_V2 §4,
// V3 §2, V4 §1): Tidy, Stack, By group, Manage, Stow / Restore, Close all.

// cardGroup is a named set of cards with a color (PROTOTYPE_V2 §4).
type cardGroup struct {
	ID, Name string
	Tone     theme.Tone
	ToneName string
}

// The tones a group can have, in the order new groups take them.
var toneOrder = []string{"tomato", "mint", "graph", "blue", "sun", "lilac", "teal", "pink", "lime"}

func toneNamed(n string) theme.Tone {
	switch n {
	case "tomato":
		return theme.Tone{Fill: theme.Tomato, On: theme.Ink}
	case "mint":
		return theme.Tone{Fill: theme.Mint, On: theme.Ink}
	case "graph":
		return theme.Tone{Fill: theme.Graph, On: theme.White}
	case "blue":
		return theme.Tone{Fill: theme.Blue, On: theme.White}
	case "sun":
		return theme.Tone{Fill: theme.Sun, On: theme.Ink}
	case "teal":
		return theme.Tone{Fill: theme.Teal, On: theme.Ink}
	case "pink":
		return theme.Tone{Fill: theme.Pink, On: theme.Ink}
	case "lime":
		return theme.Tone{Fill: theme.Lime, On: theme.Ink}
	}
	return theme.Tone{Fill: theme.Lilac, On: theme.Ink}
}

// groups are the groups, as the user named them.
func (s *Shell) groups() []cardGroup {
	var out []cardGroup
	for _, g := range s.settings.get().Groups {
		out = append(out, cardGroup{ID: g.ID, Name: g.Name, Tone: toneNamed(g.Tone), ToneName: g.Tone})
	}
	return out
}

func (s *Shell) groupByID(id string) cardGroup {
	gs := s.groups()
	for _, g := range gs {
		if g.ID == id {
			return g
		}
	}
	return gs[0]
}

func defaultGroup(cardID string) string {
	switch cardID {
	case "timer:list", "snippet:list", "clip:history":
		return "tools"
	case "builtin:trace", "builtin:tools", "builtin:detail", "builtin:diff", "builtin:tasks":
		return "agent"
	}
	return "personal"
}

func (s *Shell) groupOf(f *fragment) string {
	st := s.settings.get()
	g, ok := st.CardGroups[f.id]
	if !ok {
		g = defaultGroup(f.id)
	}
	if !slices.ContainsFunc(st.Groups, func(d GroupDef) bool { return d.ID == g }) {
		return st.Groups[0].ID
	}
	return g
}

// addGroup makes a new group with the next free tone and returns its ID.
func (s *Shell) addGroup() string {
	var id string
	s.settings.update(func(x *Settings) {
		if len(x.Groups) == 0 {
			x.Groups = slices.Clone(defaultGroups)
		}
		used := map[string]bool{}
		for _, g := range x.Groups {
			used[g.Tone] = true
		}
		tone := toneOrder[len(x.Groups)%len(toneOrder)]
		for _, t := range toneOrder {
			if !used[t] {
				tone = t
				break
			}
		}
		id = fmt.Sprintf("g%d", time.Now().UnixNano()%1e9)
		x.Groups = append(x.Groups, GroupDef{ID: id, Name: fmt.Sprintf("Group %d", len(x.Groups)+1), Tone: tone})
	})
	return id
}

func (s *Shell) renameGroup(id, name string) {
	s.settings.update(func(x *Settings) {
		if len(x.Groups) == 0 {
			x.Groups = slices.Clone(defaultGroups)
		}
		for i := range x.Groups {
			if x.Groups[i].ID == id {
				x.Groups[i].Name = name
			}
		}
	})
	s.invalidate()
}

func (s *Shell) groupHidden(g string) bool {
	return slices.Contains(s.settings.get().HiddenGroups, g)
}

// showing reports whether a card is on screen as a card (not a pill, not
// in a hidden group).
func (s *Shell) showing(f *fragment) bool {
	return f.inBoard == "" && !f.stowed && !f.autoStow && !s.groupHidden(s.groupOf(f))
}

// cardArea is where cards go: the display of the panel (or the capsule,
// or the ball), left of whichever of them shows.
func (s *Shell) cardArea() area {
	if s.panel == nil {
		// Tests: no app, no screens. A MacBook-sized work area.
		w := rect{X: 0, Y: 33, Width: 1512, Height: 900}
		return area{work: w, right: w.X + w.Width - 96}
	}
	d := mygo.Screen.PrimaryDisplay()
	right := 0
	switch {
	case s.panel != nil && s.panel.IsVisible():
		b := s.panel.Bounds()
		d, right = mygo.Screen.DisplayMatching(b), b.X+panelPad
	case s.ball != nil && s.ball.IsVisible():
		b := s.ball.Bounds()
		d = mygo.Screen.DisplayMatching(b)
	}
	w := d.WorkArea
	if right <= w.X || right > w.X+w.Width {
		right = w.X + w.Width - 96 // keep the ball's column free
	}
	return area{work: w, right: right}
}

// liteDock reports whether the dock overlaps the shelf's left column.
// Since the dock stays centered and Lite opens above the ball, it never
// crowds the left shelf.
func (s *Shell) liteDock() bool { return false }

// arrange lays the cards out as the dock says, tucks stowed ones onto the
// shelf, and updates the dock, the shelf and the pile labels.
func (s *Shell) arrange() {
	a := s.cardArea()
	a.apps = s.liveApps()
	st := s.settings.get()
	mode := st.Arrange

	// The shelf: cards the user stowed, then cards with no room.
	var shelved []string
	for _, f := range s.frags.open {
		if f.stowed && !s.groupHidden(s.groupOf(f)) {
			shelved = append(shelved, f.inst)
		}
	}
	// Cards tucked away for lack of room get another chance.
	for _, f := range s.frags.open {
		f.autoStow = false
	}
	var vis []*fragment
	for _, f := range s.frags.open {
		if s.showing(f) {
			vis = append(vis, f)
		}
	}
	// The first time 8 or more cards are open in Tidy, they pile up by
	// group, once (PROTOTYPE_V3 §2).
	if mode == "tidy" && len(vis) >= 8 && !st.AutoPiled {
		mode = "group"
		s.settings.update(func(x *Settings) { x.Arrange, x.AutoPiled = "group", true })
		s.showHint(fmt.Sprintf("%d windows open: related ones now pile up by group", len(vis)))
	}
	byZ := slices.Clone(vis)
	slices.SortStableFunc(byZ, func(x, y *fragment) int { return x.z - y.z })
	lite := s.liteDock()
	groupIdx := func(f *fragment) int {
		return slices.IndexFunc(s.groups(), func(g cardGroup) bool { return g.ID == s.groupOf(f) })
	}

	frames := map[string]rect{}
	tops := map[string]mygo.Point{}
	oldRots := map[string]float32{}
	for _, f := range s.frags.open {
		oldRots[f.inst] = f.rot
		f.rot = 0
	}
	switch mode {
	case "tidy":
		_, top := shelfLayout(a.work, shelved, lite)
		if len(shelved) > 0 {
			a.shelfTop = top
		}
		var items []slot
		order := slices.Clone(vis)
		slices.SortStableFunc(order, func(x, y *fragment) int {
			// Keep the Workspace slide-out card anchored in Column 0 right beside the Chat Panel.
			if x.id == "builtin:workspace" && y.id != "builtin:workspace" {
				return -1
			}
			if y.id == "builtin:workspace" && x.id != "builtin:workspace" {
				return 1
			}
			return groupIdx(x) - groupIdx(y)
		})
		for _, f := range order {
			pw, ph := s.ownCardSize(f, a.work)
			maxH := 0
			if f.id == "builtin:setting" {
				maxH = ph
			}
			items = append(items, slot{key: f.inst, weight: cardWeight(f.id), prefW: pw, prefH: ph, maxH: maxH})
		}
		var over []string
		frames, over = tidyLayout(a, items)
		for _, inst := range over {
			if f := s.frags.byInst(inst); f != nil {
				f.autoStow = true
				shelved = append(shelved, inst)
			}
		}
	case "stack":
		// Match prototype stackLayout: uniform 300×380 cards fanned like sticky
		// notes with alternating tilts on back cards and 0° on the front card.
		tilts := []float32{-4, 3, -2.5, 4, -3, 2}
		x0 := max(a.work.X+16, a.right-cardGap-stackW-(len(byZ)-1)*26)
		for i, f := range byZ {
			x := min(x0+i*26, a.right-cardGap-stackW)
			y := min(a.top()+28+i*30, a.bottom()-stackH)
			frames[f.inst] = rect{X: x, Y: y, Width: stackW, Height: stackH}
			if i == len(byZ)-1 {
				f.rot = 0
			} else {
				f.rot = tilts[i%len(tilts)]
			}
		}
	case "group":
		var piles []pile
		for _, g := range s.groups() {
			p := pile{group: g.ID}
			for _, f := range byZ {
				if s.groupOf(f) == g.ID && f.loose == nil {
					p.keys = append(p.keys, f.inst)
				}
			}
			if len(p.keys) > 0 {
				piles = append(piles, p)
			}
		}
		frames, tops = pileLayout(a, piles, s.frags.pileAt)
		for _, f := range vis {
			if f.loose != nil {
				frames[f.inst] = *f.loose
			}
		}
	default: // free: cards stay where the user put them; new ones cascade cleanly without stacking dead-on
		occupied := make([]rect, 0, len(vis))
		for _, f := range vis {
			if f.home != nil {
				frames[f.inst] = *f.home
				occupied = append(occupied, *f.home)
			} else if f.placed != nil {
				occupied = append(occupied, *f.placed)
			}
		}
		overlapsOrigin := func(x, y int) bool {
			for _, r := range occupied {
				if abs(r.X-x) < 24 && abs(r.Y-y) < 24 {
					return true
				}
			}
			return false
		}
		for _, f := range vis {
			if f.home != nil || f.placed != nil {
				continue
			}
			w, h := s.ownCardSize(f, a.work)
			if f.id == "builtin:workspace" && s.panel != nil && s.panel.IsVisible() {
				pb := s.panel.Bounds()
				px := pb.X + panelPad
				py := pb.Y + panelPad
				ph := min(s.panelCardH(), max(380, a.work.Height-24))
				wx := max(a.work.X+8, px-12-w)
				wy := clamp(py, a.work.Y+8, max(a.work.Y+8, a.work.Y+a.work.Height-ph-8))
				fr := rect{X: wx, Y: wy, Width: w, Height: ph}
				frames[f.inst] = fr
				occupied = append(occupied, fr)
				continue
			}
			baseX := max(a.work.X+8, a.right-cardGap-w)
			baseY := a.top() + 28
			maxY := max(a.top()+8, a.bottom()-h)
			x, y := baseX, min(baseY, maxY)
			for step := 1; step <= 10 && overlapsOrigin(x, y); step++ {
				cx := baseX - step*36
				cy := baseY + step*28
				if cx < a.work.X+16 {
					cx = a.work.X + 16 + ((step * 36) % max(40, baseX-a.work.X-16))
				}
				if cy > maxY {
					cy = a.top() + 28 + ((step * 28) % max(40, maxY-a.top()))
				}
				x, y = cx, min(cy, maxY)
			}
			fr := rect{X: x, Y: y, Width: w, Height: h}
			frames[f.inst] = fr
			occupied = append(occupied, fr)
		}
	}
	// Unified Deck Handle (Scheme A): when cards are visible outside By group
	// piles (Tidy / Stack / Free, or By group where every card was restored
	// loose), anchor the unified handle directly above the currently focused
	// visible card (highest z-order).
	if len(vis) > 0 && len(tops) == 0 {
		bestSet := false
		var bestZ int
		var best rect
		for _, f := range vis {
			var r rect
			if fr, ok := frames[f.inst]; ok {
				r = fr
			} else if f.placed != nil {
				r = *f.placed
			} else {
				continue
			}
			if !bestSet || f.z > bestZ || (f.z == bestZ && (r.Y < best.Y || (r.Y == best.Y && r.X > best.X))) {
				best = r
				bestZ = f.z
				bestSet = true
			}
		}
		if bestSet {
			tops[deckHandleKey] = mygo.Point{X: best.X, Y: best.Y}
		}
	}
	pills, shelfTop := shelfLayout(a.work, shelved, lite)
	for i, k := range shelved {
		if f := s.frags.byInst(k); f != nil {
			f.shelfIdx = i
		}
	}
	// A card that went to the shelf or came back plays its entrance again.
	for _, f := range s.frags.open {
		now := f.stowed || f.autoStow
		if now != f.wasShelved {
			f.wasShelved = now
			s.replay("f:" + f.inst + ":")
			if !now {
				f.run++
			}
		}
	}
	for k, r := range pills {
		frames[k] = r
	}
	s.frags.shelfTop = 0
	if len(shelved) > 0 {
		s.frags.shelfTop = shelfTop
	}
	s.frags.work = a.work
	s.frags.tops = tops
	prevMode := s.frags.mode
	s.frags.mode = mode

	if s.panel == nil {
		return // tests: no windows
	}
	var glides []cardGlide
	for _, f := range s.frags.open {
		if f.win == nil {
			continue
		}
		if s.groupHidden(s.groupOf(f)) {
			f.win.Hide()
			continue
		}
		if r, ok := frames[f.inst]; ok {
			if g, ok := f.prepareFrame(r); ok {
				glides = append(glides, g)
			}
		}
		if oldRots[f.inst] != f.rot || prevMode != mode {
			f.win.Invalidate()
		}
		if !f.stowed && !f.autoStow {
			f.home = nil
		}
	}
	// Show back to front so the front card ends on top.
	for _, f := range byZ {
		if f.win != nil && !s.groupHidden(s.groupOf(f)) {
			wasVis := f.win.IsVisible()
			f.win.ShowInactive()
			if !wasVis {
				s.toLayer(f.win)
			}
		}
	}
	for _, f := range s.frags.open {
		if f.win != nil && (f.stowed || f.autoStow) && !s.groupHidden(s.groupOf(f)) {
			wasVis := f.win.IsVisible()
			f.win.ShowInactive()
			if !wasVis {
				s.toLayer(f.win)
			}
		}
	}
	if len(glides) > 0 {
		s.runGlides(glides)
	}
	s.updatePiles()
	s.updateDock()
}

type cardGlide struct {
	f              *fragment
	gen            uint64
	startX, startY int
	endX, endY     int
	w, h           int
}

// prepareFrame applies any size change ONCE up-front (centered on the old
// frame) and returns a position-only glide plan so macOS never reallocates
// GPU surfaces or forces synchronous display:YES repaints mid-flight.
func (f *fragment) prepareFrame(r rect) (cardGlide, bool) {
	wr := rect{X: r.X - cardPad, Y: r.Y - cardPad, Width: r.Width + 2*cardPad, Height: r.Height + 2*cardPad}
	if w := f.s.frags.work; w.Height > 0 && wr.Y < w.Y {
		wr.Y = w.Y
	}
	f.animGen++
	gen := f.animGen
	start := f.win.Bounds()
	// New or hidden windows jump straight into place and play their entrance.
	if !f.win.IsVisible() || start == wr {
		f.moving = true
		if start != wr {
			f.win.SetBounds(wr)
		}
		wb := f.win.Bounds()
		actual := rect{X: wb.X + cardPad, Y: wb.Y + cardPad, Width: wb.Width - 2*cardPad, Height: wb.Height - 2*cardPad}
		f.placed = &actual
		f.moving = false
		return cardGlide{}, false
	}
	if start.Width != wr.Width || start.Height != wr.Height {
		sx := start.X + (start.Width-wr.Width)/2
		sy := start.Y + (start.Height-wr.Height)/2
		if w := f.s.frags.work; w.Height > 0 && sy < w.Y {
			sy = w.Y
		}
		f.moving = true
		f.win.SetBounds(rect{X: sx, Y: sy, Width: wr.Width, Height: wr.Height})
		start = f.win.Bounds()
		f.moving = false
	}
	target := rect{X: wr.X + cardPad, Y: wr.Y + cardPad, Width: wr.Width - 2*cardPad, Height: wr.Height - 2*cardPad}
	f.placed = &target
	if start.X == wr.X && start.Y == wr.Y {
		return cardGlide{}, false
	}
	return cardGlide{
		f: f, gen: gen,
		startX: start.X, startY: start.Y,
		endX: wr.X, endY: wr.Y,
		w: wr.Width, h: wr.Height,
	}, true
}

// runGlides moves all transitioning cards together in ONE synchronized 60fps
// loop using native zero-redraw setFrameOrigin: on macOS, eliminating
// multi-goroutine main-thread contention and per-frame full repaints.
func (s *Shell) runGlides(glides []cardGlide) {
	primaryH := mygo.Screen.PrimaryDisplay().Bounds.Height
	go func() {
		const dur = 240 * time.Millisecond
		tick := time.NewTicker(16 * time.Millisecond)
		defer tick.Stop()
		t0 := time.Now()
		for range tick.C {
			u := float64(time.Since(t0)) / float64(dur)
			done := u >= 1
			if done {
				u = 1
			}
			// Smooth quartic ease-out: snappy launch, velvet landing.
			inv := 1 - u
			e := 1 - inv*inv*inv*inv
			active := 0
			mygo.RunOnMain(func() {
				if s.quitting {
					return
				}
				for _, g := range glides {
					f := g.f
					if f.win == nil || f.animGen != g.gen || f.resizing {
						continue
					}
					active++
					cx := lerpInt(g.startX, g.endX, e)
					cy := lerpInt(g.startY, g.endY, e)
					if done {
						cx, cy = g.endX, g.endY
					}
					f.moving = true
					if !macos.MoveWindow(f.win.NativeHandle(), cx, cy, g.h, primaryH) {
						f.win.SetPosition(cx, cy)
					}
					if done {
						wb := f.win.Bounds()
						actual := rect{X: wb.X + cardPad, Y: wb.Y + cardPad, Width: wb.Width - 2*cardPad, Height: wb.Height - 2*cardPad}
						f.placed = &actual
					}
					f.moving = false
				}
			})
			if done || active == 0 {
				return
			}
		}
	}()
}

// clampCardPos keeps a restored (w×h) card inside the work area while
// anchored as close as possible to the user's drop point (x, y).
func clampCardPos(work rect, x, y, w, h int) (int, int) {
	if work.Width <= 0 || work.Height <= 0 {
		return x, y
	}
	minX := work.X + 8
	maxX := max(minX, work.X+work.Width-w-8)
	minY := work.Y + handleRoom
	maxY := max(minY, work.Y+work.Height-dockRoom-h)
	return clamp(x, minX, maxX), clamp(y, minY, maxY)
}

// cardResized runs when the user finishes dragging a card's resize corner.
// It remembers the explicit width/height on the fragment (and persists it in
// settings.json for non-ephemeral cards) so Stack / By group can compact the
// card temporarily and restore the user's size whenever it is dragged out or
// expanded again.
func (s *Shell) cardResized(f *fragment) {
	if f.win == nil || f.moving || f.stowed || f.autoStow || f.resizing {
		return
	}
	f.animGen++
	wb := f.win.Bounds()
	b := rect{X: wb.X + cardPad, Y: wb.Y + cardPad, Width: wb.Width - 2*cardPad, Height: wb.Height - 2*cardPad}
	if s.side.master == f {
		s.placeSidecar()
	}
	f.placed = &b
	sz := [2]int{b.Width, b.Height}
	f.userSize = &sz
	if !strings.HasPrefix(f.id, "pinned:") {
		s.settings.update(func(x *Settings) {
			if x.CardSizes == nil {
				x.CardSizes = map[string][2]int{}
			}
			x.CardSizes[f.id] = sz
		})
	}
	st := s.settings.get()
	if st.Arrange == "group" {
		r := b
		f.loose = &r
		s.arrange()
		return
	}
	if st.Arrange != "free" {
		s.switchToFreeKeepingOthers(f)
	} else if f.rot != 0 {
		f.rot = 0
		f.win.Invalidate()
	}
}

// switchToFreeKeepingOthers switches out of Tidy/Stack into Free mode while
// keeping every card other than skip where it currently sits and straightening
// any stacked tilt angles.
func (s *Shell) switchToFreeKeepingOthers(skip *fragment) {
	wasStack := s.frags.mode == "stack" || s.settings.get().Arrange == "stack"
	s.frags.mode = "free"
	for _, g := range s.frags.open {
		if g.win == nil || !s.showing(g) {
			continue
		}
		g.animGen++
		if g != skip {
			gb := g.win.Bounds()
			logical := rect{X: gb.X + cardPad, Y: gb.Y + cardPad, Width: gb.Width - 2*cardPad, Height: gb.Height - 2*cardPad}
			g.placed = &logical
		}
		if g.rot != 0 || wasStack {
			g.rot = 0
			g.win.Invalidate()
		}
	}
	s.settings.update(func(x *Settings) { x.Arrange = "free" })
	s.updateDock()
}

// cardMoved runs continuously while the user drags a card's native window.
// Critical: NEVER call SetBounds/arrange on f during live OnMove frames, or
// macOS performWindowDragWithEvent fights back and violently jitters in place.
// All drop-target checks and compacted->original size restorations run once
// dragging settles (finishCardDrag).
func (s *Shell) cardMoved(f *fragment) {
	if f.win == nil || f.moving || f.stowed || f.autoStow || f.resizing {
		return
	}
	f.animGen++
	f.draggedAt = time.Now()
	wb := f.win.Bounds()
	b := rect{X: wb.X + cardPad, Y: wb.Y + cardPad, Width: wb.Width - 2*cardPad, Height: wb.Height - 2*cardPad}
	if f.placed != nil && *f.placed == b {
		return
	}
	if s.side.master == f {
		s.placeSidecar()
	}
	f.placed = &b
	s.frags.z++
	f.z = s.frags.z
	st := s.settings.get()
	if st.Arrange == "group" {
		g := s.groupOf(f)
		otherPiled := 0
		for _, o := range s.frags.open {
			if o != f && s.showing(o) && s.groupOf(o) == g && o.loose == nil {
				otherPiled++
			}
		}
		if f.loose == nil && otherPiled == 0 {
			// Single-card pile (e.g. "Personal 1"): move the pile anchor and its
			// handle smoothly right along with the card — zero snap-back!
			if s.frags.pileAt == nil {
				s.frags.pileAt = map[string]mygo.Point{}
			}
			if s.frags.tops == nil {
				s.frags.tops = map[string]mygo.Point{}
			}
			pt := mygo.Point{X: b.X, Y: b.Y}
			s.frags.pileAt[g] = pt
			s.frags.tops[g] = pt
			if s.pileWs[g] != nil {
				s.placePile(g)
			}
		} else {
			// Detach cleanly from a multi-card pile while dragging; drop-target
			// and size restoration happen once the user releases the mouse.
			r := b
			f.loose = &r
		}
		s.scheduleCardDragSettle(f)
		return
	}
	if st.Arrange != "free" {
		if s.frags.mode == "stack" || st.Arrange == "stack" {
			f.dragFromStack = true
		}
		s.switchToFreeKeepingOthers(f)
		if f.dragFromStack {
			s.scheduleCardDragSettle(f)
		}
	} else if f.rot != 0 {
		f.rot = 0
		f.win.Invalidate()
	}
	// Keep the unified deck handle riding smoothly right above the focused/dragged card.
	s.followCardHandle(f, b)
}

func (s *Shell) scheduleCardDragSettle(f *fragment) {
	if s.panel == nil {
		return
	}
	f.dragGen++
	gen := f.dragGen
	time.AfterFunc(180*time.Millisecond, func() {
		s.onMain(func() {
			if f.dragGen != gen || f.win == nil || f.resizing || f.stowed || f.autoStow || s.quitting {
				return
			}
			s.finishCardDrag(f)
		})
	})
}

// finishCardDrag runs once after the user finishes dragging a card (mouse up).
func (s *Shell) finishCardDrag(f *fragment) {
	if f.win == nil || f.moving || f.resizing || f.stowed || f.autoStow {
		return
	}
	wb := f.win.Bounds()
	b := rect{X: wb.X + cardPad, Y: wb.Y + cardPad, Width: wb.Width - 2*cardPad, Height: wb.Height - 2*cardPad}
	work := s.cardArea().work
	st := s.settings.get()

	if f.dragFromStack {
		f.dragFromStack = false
		ownW, ownH := s.ownCardSize(f, work)
		if b.Width != ownW || b.Height != ownH {
			rx, ry := clampCardPos(work, b.X, b.Y, ownW, ownH)
			restored := rect{X: rx, Y: ry, Width: ownW, Height: ownH}
			f.moving = true
			f.win.SetBounds(rect{X: rx - cardPad, Y: ry - cardPad, Width: ownW + 2*cardPad, Height: ownH + 2*cardPad})
			f.placed = &restored
			f.moving = false
			b = restored
			s.followCardHandle(f, b)
		}
		return
	}

	if st.Arrange != "group" {
		return
	}
	curGroup := s.groupOf(f)
	// Dropped on another group's pile: join that group and compact into it.
	for g, p := range s.frags.tops {
		if g == curGroup || g == deckHandleKey {
			continue
		}
		if b.X+b.Width/2 >= p.X && b.X+b.Width/2 <= p.X+pileW+3*pileStepX && b.Y >= p.Y-40 && b.Y <= p.Y+pileH+3*pilePeek {
			f.loose = nil
			s.moveToGroup(f, g)
			return
		}
	}
	otherPiled := 0
	for _, o := range s.frags.open {
		if o != f && s.showing(o) && s.groupOf(o) == curGroup && o.loose == nil {
			otherPiled++
		}
	}
	if otherPiled > 0 {
		if p, ok := s.frags.tops[curGroup]; ok && abs(b.X-p.X) < 36 && abs(b.Y-p.Y) < 48 {
			f.loose = nil // dropped back on its own multi-card pile -> re-dock
			s.arrange()
			return
		}
	}
	if f.loose != nil {
		// Dragged out of a multi-card pile: smoothly restore remembered/natural size.
		ownW, ownH := s.ownCardSize(f, work)
		rx, ry := clampCardPos(work, b.X, b.Y, ownW, ownH)
		r := rect{X: rx, Y: ry, Width: ownW, Height: ownH}
		f.loose = &r
		s.arrange()
	}
}

// followCardHandle anchors the unified deck handle cleanly above the currently
// focused (or actively dragged) card when not in By group pile mode.
func (s *Shell) followCardHandle(f *fragment, r rect) {
	if f == nil || !s.showing(f) || s.frags.mode == "group" {
		return
	}
	if s.frags.tops == nil {
		s.frags.tops = map[string]mygo.Point{}
	}
	s.frags.tops[deckHandleKey] = mygo.Point{X: r.X, Y: r.Y}
	if s.pileWs[deckHandleKey] != nil {
		s.placePile(deckHandleKey)
	} else {
		s.updatePiles()
	}
}

// restoreGroupSizes restores every card in group g to its exact own/original
// (remembered user-dragged or natural content-fitted) width & height and lays
// them out side-by-side without overlap.
func (s *Shell) restoreGroupSizes(g string) {
	if s.groupHidden(g) {
		s.settings.update(func(x *Settings) {
			x.HiddenGroups = slices.DeleteFunc(x.HiddenGroups, func(h string) bool { return h == g })
		})
	}
	var cards []*fragment
	for _, f := range s.frags.open {
		if s.groupOf(f) != g || f.inBoard != "" {
			continue
		}
		f.stowed, f.autoStow, f.fresh, f.newN = false, false, false, 0
		cards = append(cards, f)
	}
	if len(cards) == 0 {
		return
	}
	slices.SortStableFunc(cards, func(x, y *fragment) int { return x.z - y.z })
	a := s.cardArea()
	mode := s.settings.get().Arrange
	if mode == "group" {
		// Anchor any other active piles where they currently sit so they never
		// slide onto the space where group g's cards are expanding, and shift
		// rightEdge left of any other group's already-expanded loose cards.
		for og, pt := range s.frags.tops {
			if og == g {
				continue
			}
			if s.frags.pileAt == nil {
				s.frags.pileAt = map[string]mygo.Point{}
			}
			if _, ok := s.frags.pileAt[og]; !ok {
				s.frags.pileAt[og] = pt
			}
		}
		for _, o := range s.frags.open {
			if s.groupOf(o) == g || o.loose == nil || !s.showing(o) {
				continue
			}
			if o.loose.X < a.right && o.loose.X-cardGap >= a.work.X+280 {
				a.right = min(a.right, o.loose.X)
			}
		}
	}
	items := make([]sizedCard, 0, len(cards))
	for _, f := range cards {
		w, h := s.ownCardSize(f, a.work)
		items = append(items, sizedCard{key: f.inst, w: w, h: h})
	}
	frames := flowOriginalLayout(a, items)

	if mode == "group" {
		for _, f := range cards {
			if r, ok := frames[f.inst]; ok {
				rr := r
				f.loose = &rr
			}
		}
	} else {
		// Preserve cards from other groups where they currently sit, switch to
		// free mode, and restore every card in g to its exact original frame.
		for _, o := range s.frags.open {
			if s.groupOf(o) == g || o.win == nil || !s.showing(o) {
				continue
			}
			ob := o.win.Bounds()
			logical := rect{X: ob.X + cardPad, Y: ob.Y + cardPad, Width: ob.Width - 2*cardPad, Height: ob.Height - 2*cardPad}
			o.placed = &logical
		}
		for _, f := range cards {
			if r, ok := frames[f.inst]; ok {
				rr := r
				f.home = &rr
			}
		}
		s.settings.update(func(x *Settings) { x.Arrange = "free" })
	}
	s.frags.allStowed = false
	s.usage.log("cards_restore_group_sizes", map[string]any{"group": g, "n": len(cards)})
	s.arrange()
	s.showHint(fmt.Sprintf("Restored original sizes for %s", s.groupByID(g).Name))
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func lerpInt(a, b int, t float64) int {
	d := float64(b-a) * t
	if d < 0 {
		return a + int(d-0.5)
	}
	return a + int(d+0.5)
}

// cardFocused brings a card forward. In a pile, clicking a card behind
// brings it to the front; in Tidy/Free, the unified handle follows this card.
func (s *Shell) cardFocused(f *fragment) {
	s.frags.z++
	f.z = s.frags.z
	if m := s.settings.get().Arrange; m == "group" || m == "stack" {
		s.arrange()
		return
	}
	if f.placed != nil {
		s.followCardHandle(f, *f.placed)
	} else if f.win != nil {
		wb := f.win.Bounds()
		s.followCardHandle(f, rect{X: wb.X + cardPad, Y: wb.Y + cardPad, Width: wb.Width - 2*cardPad, Height: wb.Height - 2*cardPad})
	}
}

func (s *Shell) setArrange(mode string) {
	// Choosing an arrangement brings every stowed card back first; By
	// group also gathers the loose cards back into their piles.
	for _, f := range s.frags.open {
		f.stowed, f.fresh, f.newN = false, false, 0
		if mode == "group" {
			f.loose = nil
		}
	}
	if mode == "group" {
		s.frags.pileAt = nil
	}
	s.frags.allStowed = false
	s.settings.update(func(x *Settings) { x.Arrange = mode })
	s.usage.log("cards_arrange", map[string]any{"mode": mode, "n": len(s.frags.open)})
	s.arrange()
}

// stowAll sends every open card — and the main Chat panel if open — to the shelf.
func (s *Shell) stowAll() {
	s.closeSidecar()
	s.SplitBoard()
	running := false
	for _, f := range s.frags.open {
		if s.groupHidden(s.groupOf(f)) || f.stowed {
			continue
		}
		if f.win != nil && !f.autoStow {
			wb := f.win.Bounds()
			b := rect{X: wb.X + cardPad, Y: wb.Y + cardPad, Width: wb.Width - 2*cardPad, Height: wb.Height - 2*cardPad}
			f.home = &b
		}
		f.stowed = true
		if s.pillRunning(f) {
			running = true
		}
	}
	if s.panelShowing() {
		s.stowPanel()
	}
	s.frags.allStowed = true
	s.usage.log("cards_stow", map[string]any{"n": s.dockWindowCount()})
	s.arrange()
	if running || s.chat.running {
		s.showHint("The agent is still working: watch the shelf. Press Restore to bring the cards back")
	}
}

// restoreAll brings every stowed card — and the stowed Chat panel — back.
func (s *Shell) restoreAll() {
	for _, f := range s.frags.open {
		f.stowed, f.fresh, f.newN = false, false, 0
	}
	restoreChat := s.panelStowed
	s.panelStowed = false
	s.frags.allStowed = false
	s.usage.log("cards_restore", map[string]any{"n": s.dockWindowCount()})
	if restoreChat {
		s.showPanel("restore")
	}
	s.arrange()
}

func (s *Shell) restoreCard(f *fragment) {
	f.stowed, f.fresh, f.newN = false, false, 0
	if f.autoStow {
		// No room for it: make room by stowing the oldest card showing.
		for _, g := range s.frags.open {
			if g != f && s.showing(g) {
				if g.win != nil {
					wb := g.win.Bounds()
					b := rect{X: wb.X + cardPad, Y: wb.Y + cardPad, Width: wb.Width - 2*cardPad, Height: wb.Height - 2*cardPad}
					g.home = &b
				}
				g.stowed = true
				break
			}
		}
	}
	s.frags.allStowed = false
	s.frags.z++
	f.z = s.frags.z
	s.arrange()
	if f.win != nil {
		f.win.Show()
		s.toLayer(f.win)
	}
}

func (s *Shell) stowedCount() int {
	n := 0
	for _, f := range s.frags.open {
		if f.stowed && !s.groupHidden(s.groupOf(f)) {
			n++
		}
	}
	if s.panelStowed {
		n++
	}
	return n
}

// dockWindowCount reports all active desktop windows managed by the Dock:
// every open fragment card plus the main Chat panel when open or stowed.
func (s *Shell) dockWindowCount() int {
	n := len(s.frags.open)
	if s.panelShowing() || s.panelStowed {
		n++
	}
	return n
}

func (s *Shell) closeAllCards() {
	for _, f := range slices.Clone(s.frags.open) {
		s.closeFragment(f, "close-all")
	}
	if s.panelShowing() || s.panelStowed {
		s.hidePanel()
	}
	s.frags.allStowed = false
}

func (s *Shell) setGroupHidden(g string, hidden bool) {
	s.settings.update(func(x *Settings) {
		x.HiddenGroups = slices.DeleteFunc(x.HiddenGroups, func(h string) bool { return h == g })
		if hidden {
			x.HiddenGroups = append(x.HiddenGroups, g)
		}
	})
	s.arrange()
}

// focusGroup shows one group and hides the others.
func (s *Shell) focusGroup(g string) {
	var hide []string
	for _, o := range s.groups() {
		if o.ID != g {
			hide = append(hide, o.ID)
		}
	}
	s.settings.update(func(x *Settings) { x.HiddenGroups = hide })
	s.arrange()
}

func (s *Shell) moveToGroup(f *fragment, g string) {
	s.settings.update(func(x *Settings) {
		if x.CardGroups == nil {
			x.CardGroups = map[string]string{}
		}
		if g == defaultGroup(f.id) {
			delete(x.CardGroups, f.id)
		} else {
			x.CardGroups[f.id] = g
		}
	})
	if s.groupHidden(g) {
		s.setGroupHidden(g, false)
		return
	}
	s.arrange()
}

// ---------- the stowed pill ----------

// pillRunning reports whether something runs on a stowed card: the agent
// working on it, a timer ticking, the trace of a running turn.
func (s *Shell) pillRunning(f *fragment) bool {
	if w := s.work[f.appName()]; w != nil && w.live {
		return true
	}
	switch f.id {
	case "builtin:trace":
		return s.chat.running
	case "timer:list":
		return len(s.data.Timers.Running()) > 0
	}
	return false
}

// pillView is a stowed card: its colored header shrunk to a pill on the
// shelf, saying what is happening on it. A click brings it back.
func (f *fragment) pillView(c *ui.Context) {
	s := f.s
	tone := f.tone()
	running := s.pillRunning(f)
	status := "idle"
	switch {
	case s.work[f.appName()] != nil && s.work[f.appName()].live:
		status = s.work[f.appName()].verb + "…"
	case running:
		status = "running"
	case f.newN > 0:
		status = fmt.Sprintf("+%d new", f.newN)
	case f.fresh:
		status = "new"
	case f.autoStow:
		status = "no room"
	}
	pad := float32(0)
	if s.panel != nil {
		pad = cardPad
	}
	wrap := ui.Box(c.Key("pwrap")).Fill().Padding(pad)
	wrap.Children(func() {
		p := ui.Row(c.Key("pill")).Fill().Radius(17).Background(tone.Fill).Padding(0, 10, 0, 13).Gap(8).
			AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(f.title() + ", " + status).Role(ui.RoleButton).ClipX().
			Border(1, ui.RGBA(255, 255, 255, 0.14)).
			Shadow(0, 10, 20, -8, ui.RGBA(0, 0, 0, 0.55))
		to := ui.Pose{}
		if p.Hovered() {
			to = ui.Pose{X: 4}
		}
		s.enter(c, p, "f:"+f.inst+":pill", ui.Pose{Y: 6, Scale: 0.96, Fade: 1}, to, stagger(curve(curveSpring, 450), 0, 45*time.Millisecond, f.shelfIdx))
		if p.Children(func() {
			if running {
				// A shimmer runs across a pill while something runs on it.
				k := p.Loop("sweep", 1500*time.Millisecond, ui.Linear)
				ui.Box(c.Key("shine")).Absolute().Top(0).Bottom(0).Left(-120 + 400*k).Width(90).PassThrough().
					LinearGradient(ui.LinearGradient{From: ui.RGBA(255, 255, 255, 0), To: ui.RGBA(255, 255, 255, 0.5), Angle: 100})
			}
			ui.Text(c, f.title()).Font(theme.Display).FontSize(12.5).FontWeight(800).TextColor(tone.On).SingleLine().Grow(1)
			chip := ui.Row(c).Gap(5).AlignItems(ui.Center).Padding(2, 8, 2, 6).Radius(999).Background(ui.RGBA(0, 0, 0, 0.14))
			chip.Children(func() {
				dot := ui.Box(c.Key("dot")).Size(6, 6).Radius(3).Background(tone.On)
				if running {
					k := dot.Loop("livep", time.Second, ui.Bounce(ui.EaseInOut))
					dot.Opacity(1-0.5*k).Scale(1-0.5*k, 1-0.5*k)
				} else {
					dot.Opacity(0.45)
				}
				ui.Text(c, status).FontSize(10.5).FontWeight(700).TextColor(tone.On).NoWrap()
			})
		}).Clicked() {
			s.restoreCard(f)
		}
	})
}

// ---------- the shelf header ----------

const shelfPad = 8

func (s *Shell) updateShelf() {
	if s.panel == nil {
		return
	}
	n := s.stowedCount() + s.autoStowedCount()
	if n == 0 {
		if s.shelf != nil {
			w := s.shelf
			s.shelf = nil
			w.Destroy()
		}
		return
	}
	if s.shelf == nil {
		s.shelf = mygo.NewWindow(mygo.WindowOptions{
			Title: "Agent Lite Shelf", Panel: true, Hidden: true, Frameless: true, Transparent: true,
			DisableShadow: true, DisableResize: true, Width: 300 + 2*shelfPad, Height: 30 + 2*shelfPad, Content: ui.View(s.shelfView),
		})
	}
	w := s.frags.work
	shelfTop := s.frags.shelfTop
	if w.Width == 0 {
		w = mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint()).WorkArea
	}
	if shelfTop == 0 {
		shelfTop = w.Y + w.Height - 54
	}
	r := rect{X: w.X + 24 - shelfPad, Y: shelfTop - 40 - shelfPad, Width: 300 + 2*shelfPad, Height: 30 + 2*shelfPad}
	if s.shelf.Bounds() != r {
		s.shelf.SetBounds(r)
	}
	if !s.shelf.IsVisible() {
		s.replay("s:open")
		s.shelf.ShowInactive()
	} else {
		s.shelf.Invalidate()
	}
}

func (s *Shell) autoStowedCount() int {
	n := 0
	for _, f := range s.frags.open {
		if f.autoStow {
			n++
		}
	}
	return n
}

func (s *Shell) shelfView(c *ui.Context) {
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	running := 0
	for _, f := range s.frags.open {
		if (f.stowed || f.autoStow) && s.pillRunning(f) {
			running++
		}
	}
	if s.panelStowed && s.chat.running {
		running++
	}
	n := s.stowedCount() + s.autoStowedCount()
	label := fmt.Sprintf("%d in the background", n)
	if running > 0 {
		label += fmt.Sprintf(" · %d running", running)
	}
	h := ui.Row(c.Key("shelf-h")).Margin(shelfPad).Height(30).Radius(15).Background(ui.RGBA(23, 21, 28, 0.92)).Border(1, ui.RGBA(255, 255, 255, 0.12)).
		Padding(0, 4, 0, 11).Gap(8).AlignItems(ui.Center).AlignSelf(ui.Start).Shadow(0, 8, 18, -8, ui.RGBA(0, 0, 0, 0.55))
	s.enter(c, h, "s:open", poseDealIn, ui.Pose{}, curve(curveSpring, 500))
	h.Children(func() {
		dot := ui.Box(c.Key("dot")).Size(7, 7).Radius(3.5).Background(theme.Hook)
		if running > 0 {
			dot.Background(theme.Lime)
			k := dot.Loop("livep", time.Second, ui.Bounce(ui.EaseInOut))
			dot.Opacity(1-0.5*k).Scale(1-0.5*k, 1-0.5*k)
		}
		ui.Text(c, label).FontSize(11.5).FontWeight(700).TextColor(theme.White).SingleLine()
		b := ui.Box(c.Key("restore")).Height(22).Padding(0, 11).Radius(11).Background(theme.Sun).Label("Restore").Cursor(ui.CursorPointer)
		if b.Children(func() {
			ui.Text(c, "Restore").FontSize(11).FontWeight(750).TextColor(theme.Ink).Margin(ui.Auto)
		}).Clicked() {
			s.restoreAll()
		}
	})
}

// ---------- the dock ----------

const (
	dockH       = 44
	dockDotSize = 44
	dockPad     = 12 // room for the dock's shadow
)

func (s *Shell) openDock() {
	if s.frags.dockOpen && !s.frags.dockClosing {
		return
	}
	s.frags.dockOpen = true
	s.frags.dockClosing = false
	s.frags.dockGen++
	s.frags.dockRun++
	if s.dock != nil {
		s.placeDock()
		s.dock.Invalidate()
	}
}

func (s *Shell) collapseDock() {
	s.collapseHandle()
	if !s.frags.dockOpen || s.frags.dockClosing {
		return
	}
	s.frags.dockOpen = false
	s.frags.dockClosing = false
}

// shouldShowDock reports whether desktop card controls are active (at least one
// desktop App card is open and Manage isn't covering the screen). Under Scheme A,
// controls live directly inside the unified card handle (when visible) or the
// main floating ball's Restore badge/petal (when stowed), never as a second orb.
func (s *Shell) shouldShowDock() bool {
	return len(s.frags.open) > 0 && !s.manageOpen()
}

func (s *Shell) updateDock() {
	s.updateShelf()
	if s.panel == nil {
		return
	}
	// Scheme A: never spawn a second floating orb beside the main Agent Lite ball.
	// Destroy any legacy dock window and refresh the main ball (for stowed badge).
	if s.dock != nil {
		w := s.dock
		s.dock = nil
		s.frags.dockOpen = false
		s.frags.dockClosing = false
		w.Destroy()
	}
	if s.ball != nil {
		s.ball.Invalidate()
	}
}

// dockDotPos returns the collapsed dock dot's top-left screen position:
// wherever the user dragged it, or by default on the bottom-right side beside
// the floating ball.
func (s *Shell) dockDotPos(w rect) (int, int) {
	if p := s.settings.get().DockPos; p != nil {
		for _, d := range mygo.Screen.Displays() {
			wa := d.WorkArea
			if p.X >= wa.X-dockDotSize/2 && p.X <= wa.X+wa.Width-dockDotSize/2 &&
				p.Y >= wa.Y-dockDotSize/2 && p.Y <= wa.Y+wa.Height-dockDotSize/2 {
				return p.X, p.Y
			}
		}
	}
	// Default on the right side, aligned with the floating ball's vertical center
	// and spaced cleanly to its left so it never collides with Lite or Petals.
	dotX := w.X + w.Width - 30 - ballSize - 16 - dockDotSize
	dotY := w.Y + w.Height - 30 - (ballSize+dockDotSize)/2
	return dotX, dotY
}

func (s *Shell) placeDock() {
	w := s.frags.work
	if w.Width == 0 {
		w = mygo.Screen.PrimaryDisplay().WorkArea
	}
	dotX, dotY := s.dockDotPos(w)
	if s.panel != nil {
		if dw := mygo.Screen.DisplayNearestPoint(mygo.Point{X: dotX + dockDotSize/2, Y: dotY + dockDotSize/2}).WorkArea; dw.Width > 0 {
			w = dw
		}
	}
	var r rect
	if !s.frags.dockOpen && !s.frags.dockClosing {
		s.frags.dockOriginX = 0.5
		r = rect{X: dotX - dockPad, Y: dotY - dockPad, Width: dockDotSize + 2*dockPad, Height: dockH + 2*dockPad}
	} else {
		visW := max(580, s.frags.dockW)
		width := visW + 2*dockPad
		dotCX := dotX + dockDotSize/2
		// Anchor the expanded bar to the dot: right-aligned when the dot sits
		// on the right side (never overlapping the floating ball), left-aligned
		// on the left side, and centered otherwise.
		var barX int
		switch {
		case dotCX > w.X+w.Width*2/3:
			barX = dotX + dockDotSize - visW
		case dotCX < w.X+w.Width/3:
			barX = dotX
		default:
			barX = dotCX - visW/2
		}
		barX = clamp(barX, w.X+12, w.X+w.Width-12-visW)
		barY := clamp(dotY, w.Y+12, w.Y+w.Height-12-dockH)
		ox := float32(dotCX-barX) / float32(visW)
		if ox < 0.08 {
			ox = 0.08
		} else if ox > 0.92 {
			ox = 0.92
		}
		s.frags.dockOriginX = ox
		r = rect{X: barX - dockPad, Y: barY - dockPad, Width: width, Height: dockH + 2*dockPad}
	}
	s.frags.dockMoving = true
	if s.dock.Bounds() != r {
		s.dock.SetBounds(r)
	}
	s.frags.dockMoving = false
}

func (s *Shell) dockView(c *ui.Context) {
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	n := len(s.frags.open)

	// Default collapsed state: a compact draggable dark circle dot with a
	// window-count badge so it never crowds the desktop. Holding & dragging
	// moves the dot anywhere; a normal click expands the full control bar.
	if !s.frags.dockOpen && !s.frags.dockClosing {
		ui.Box(c.Key("dock-dot-wrap")).Fill().Padding(dockPad).Children(func() {
			dot := ui.Box(c.Key("dock-dot")).Size(dockDotSize, dockDotSize).Margin(ui.Auto).Radius(dockDotSize/2).
				Background(ui.RGBA(23, 21, 28, 0.94)).Border(1, ui.RGBA(255, 255, 255, 0.14)).
				Shadow(0, 14, 28, -10, ui.RGBA(0, 0, 0, 0.78)).Cursor(ui.CursorPointer).
				Role(ui.RoleButton).Label("Expand window controls").Tooltip("Click to expand · Drag to move").TransformOrigin(0.5, 0.5)
			_, _, held := dot.Dragged()
			if held && s.dock != nil && s.panel != nil {
				p := mygo.Screen.CursorScreenPoint()
				if !s.frags.dockDragging {
					x, y := s.dock.Position()
					s.frags.dockDragging = true
					s.frags.dockDragMoved = false
					s.frags.dockDragCursor = p
					s.frags.dockDragWin = mygo.Point{X: x, Y: y}
				}
				ddx := p.X - s.frags.dockDragCursor.X
				ddy := p.Y - s.frags.dockDragCursor.Y
				if ddx*ddx+ddy*ddy >= 16 {
					s.frags.dockDragMoved = true
					s.frags.dockDraggedAt = time.Now()
					nx, ny := s.frags.dockDragWin.X+ddx, s.frags.dockDragWin.Y+ddy
					s.frags.dockDragGen++
					gen := s.frags.dockDragGen
					go mygo.RunOnMain(func() {
						if s.dock == nil || s.frags.dockDragGen != gen || s.quitting {
							return
						}
						s.frags.dockMoving = true
						primaryH := mygo.Screen.PrimaryDisplay().Bounds.Height
						if !macos.MoveWindow(s.dock.NativeHandle(), nx, ny, dockH+2*dockPad, primaryH) {
							s.dock.SetPosition(nx, ny)
						}
						s.frags.dockMoving = false
						dx, dy := nx+dockPad, ny+dockPad
						if cur := s.settings.get().DockPos; cur == nil || cur.X != dx || cur.Y != dy {
							s.settings.update(func(st *Settings) { st.DockPos = &Point{dx, dy} })
						}
					})
				}
				c.After(16 * time.Millisecond)
			} else if s.frags.dockDragging {
				moved := s.frags.dockDragMoved
				s.frags.dockDragging = false
				s.frags.dockDragMoved = false
				if moved {
					s.frags.dockDraggedAt = time.Now()
				}
			}
			pose := ui.Pose{}
			switch {
			case held:
				pose = ui.Pose{Scale: 0.92}
			case dot.Hovered():
				pose = ui.Pose{Scale: 1.1}
			}
			dot.AnimatePose(pose, curve(curveSpring, 420))
			if dot.Children(func() {
				ui.Icon(c, iconTidy).FontSize(17).TextColor(theme.PureWhite).Margin(ui.Auto)
				if n > 0 {
					ui.Box(c.Key("dock-cnt")).Absolute().Top(-3).Right(-3).MinWidth(19).Height(19).Radius(9.5).Padding(0, 5).
						Background(theme.Sun).Border(2, ui.Hex("#1D1B22")).Children(func() {
						ui.Text(c, fmt.Sprint(n)).FontSize(10.5).FontWeight(800).FontFeatures("tnum").TextColor(theme.PureInk).Margin(ui.Auto)
					})
				}
			}).Clicked() && !s.frags.dockDragMoved && time.Since(s.frags.dockDraggedAt) > 150*time.Millisecond {
				s.openDock()
			}
		})
		return
	}

	mode := s.settings.get().Arrange
	originX := s.frags.dockOriginX
	if originX == 0 {
		originX = 0.5
	}
	outer := ui.Box(c.Key("dock-bar-wrap")).Fill().Padding(dockPad)
	var row ui.Element
	outer.Children(func() {
		row = ui.Row(c.Key("dock")).Height(dockH).Margin(0, ui.Auto).Padding(5).Gap(4).AlignItems(ui.Center).
			Radius(18).Background(ui.RGBA(23, 21, 28, 0.92)).Border(1, ui.RGBA(255, 255, 255, 0.08)).
			Shadow(0, 20, 40, -16, ui.RGBA(0, 0, 0, 0.8)).Role(ui.RoleToolbar).Label("Arrange windows").
			TransformOrigin(originX, 0.5)
		if s.frags.dockRun > 0 {
			if s.frags.dockClosing {
				k := row.Keyframes("dockMotion", []ui.Keyframe{
					{Value: 1},
					{At: 170 * time.Millisecond, Value: 0, Ease: curveIn},
				}, ui.KeyframeOptions{Run: s.frags.dockRun})
				row.Scale(0.25+0.75*k, 0.78+0.22*k).Opacity(k)
			} else {
				k := row.Keyframes("dockMotion", []ui.Keyframe{
					{Value: 0},
					{At: 360 * time.Millisecond, Value: 1, Ease: curveSpring},
				}, ui.KeyframeOptions{Run: s.frags.dockRun})
				op := min(float32(1), max(float32(0), k*2.2))
				row.Scale(0.25+0.75*k, 0.78+0.22*k).Opacity(op)
			}
		}
		row.Children(func() {
			ui.Text(c, countWord(n, "window", "windows")).FontSize(12).FontFeatures("tnum").TextColor(ui.Hex("#C9C4D2")).Padding(0, 10, 0, 8).NoWrap()
			dockButton(c, "Tidy", iconTidy, mode == "tidy", func() { s.setArrange("tidy") })
			dockButton(c, "Stack", iconStack, mode == "stack", func() { s.setArrange("stack") })
			dockButton(c, "By group", iconGroup, mode == "group", func() { s.setArrange("group") })
			dockButton(c, "Manage", iconManage, s.manageOpen(), s.openManage)
			if k := s.stowedCount(); k > 0 {
				dockButton(c, fmt.Sprintf("Restore %d", k), iconStow, true, s.restoreAll)
			} else {
				dockButton(c, "Stow", iconStow, false, s.stowAll)
			}
			for _, g := range s.groups() {
				if !s.groupHidden(g.ID) {
					continue
				}
				k := 0
				for _, f := range s.frags.open {
					if s.groupOf(f) == g.ID {
						k++
					}
				}
				if k == 0 {
					continue
				}
				g := g
				b := ui.Box(c.Key("g"+g.ID)).Height(34).Padding(0, 12).Radius(13).Background(ui.RGBA(255, 255, 255, 0.1)).
					Label("Show group " + g.Name).Cursor(ui.CursorPointer)
				if b.Hovered() {
					b.Background(ui.RGBA(255, 255, 255, 0.16))
				}
				if b.Children(func() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Fill().Children(func() {
						ui.Box(c).Size(8, 8).Radius(3).Background(g.Tone.Fill)
						ui.Text(c, fmt.Sprintf("%s · %d", g.Name, k)).FontSize(12.5).FontWeight(600).TextColor(theme.White).NoWrap()
					})
				}).Clicked() {
					s.setGroupHidden(g.ID, false)
				}
			}
			ui.Box(c).Size(1, 20).Background(ui.RGBA(255, 255, 255, 0.14)).Margin(0, 2)
			dockButton(c, "Close all", nil, false, s.closeAllCards)
			// Compact collapse button to tuck the bar back into a circle dot.
			cb := ui.Box(c.Key("dock-collapse")).Size(28, 28).Radius(14).Label("Collapse window controls").Cursor(ui.CursorPointer).Role(ui.RoleButton)
			if cb.Hovered() {
				cb.Background(ui.RGBA(255, 255, 255, 0.14))
			}
			if cb.Children(func() {
				ui.Icon(c, iconClose).FontSize(12).TextColor(ui.Hex("#C9C4D2")).Margin(ui.Auto)
			}).Clicked() {
				s.collapseDock()
			}
		})
	})
	// The window takes the row's width while expanded.
	if !s.frags.dockClosing {
		if w := int(row.LayoutBounds().W + 0.5); w > 0 && w != s.frags.dockW {
			s.frags.dockW = w
			go mygo.RunOnMain(func() {
				if s.dock != nil && s.frags.dockOpen {
					s.placeDock()
				}
			})
		}
	}
}

func dockButton(c *ui.Context, label string, icon *ui.SVG, sel bool, fn func()) {
	b := ui.Box(c.Key(label)).Height(34).Padding(0, 12).Radius(13).Label(label).Cursor(ui.CursorPointer).Role(ui.RoleButton)
	fg := theme.White
	switch {
	case sel:
		b.Background(theme.Sun)
		fg = theme.Ink
	case b.Hovered():
		b.Background(ui.RGBA(255, 255, 255, 0.12))
	}
	if b.Pressed() {
		b.AnimatePose(ui.Pose{Scale: 0.9}, curve(curveSpring, 400))
	} else {
		b.AnimatePose(ui.Pose{}, curve(curveSpring, 400))
	}
	if b.Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Fill().Children(func() {
			if icon != nil {
				ui.Icon(c, icon).FontSize(14).TextColor(fg)
			}
			ui.Text(c, label).FontSize(12.5).FontWeight(600).TextColor(fg).NoWrap()
		})
	}).Clicked() {
		fn()
	}
}

// groupNames lists the groups' names, for messages.
func (s *Shell) groupNames() string {
	var n []string
	for _, g := range s.groups() {
		n = append(n, g.Name)
	}
	return strings.Join(n, ", ")
}
