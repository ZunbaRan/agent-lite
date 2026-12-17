package shell

import (
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// A pane has one native window. Pages keep their own fragment identity, fields,
// scroll state and preferred size even when another tab owns the window.
type cardPane struct {
	current  *fragment
	history  cardHistory
	detached bool
}
type cardHistory struct{ back, forward []string }

type tabGesture struct {
	id      string
	start   ui.Point
	dragged bool
}

type pageState struct {
	gesture            tabGesture
	pane               *cardPane
	menu               string
	event, resumeEvent string
	pinned             bool
	scroll             *ui.ScrollState
	scrollY            float32
}

func (f *fragment) hasPageDraft() bool {
	if f.draft != "" || f.editing != "" || f.editT != "" || f.keyDraft != "" || f.excludeDraft != "" || f.fields["ev_title"] != "" {
		return true
	}
	for _, text := range f.l2Drafts {
		if text != "" {
			return true
		}
	}
	return false
}

func (f *fragment) parked() bool { return f.page.pane != nil && f.page.pane.current != f }
func (f *fragment) pane() *cardPane {
	if f.page.pane == nil {
		f.page.pane = &cardPane{current: f}
	}
	return f.page.pane
}

func (f *fragment) appKey() string {
	switch {
	case f.pinnedCard != nil || strings.HasPrefix(f.id, "pinned:") || isSplashID(f.id):
		return ""
	case f.id == "builtin:settings" || f.id == "builtin:setting" || strings.HasPrefix(f.id, "surface:setting:") || strings.HasPrefix(f.id, "surface:settings:"):
		return "settings"
	case strings.HasPrefix(f.id, "surface:module:"):
		key, _, _ := strings.Cut(strings.TrimPrefix(f.id, "surface:"), "/")
		return key
	case f.id == "builtin:trace" || f.id == "builtin:tools" || f.id == "builtin:detail" || f.id == "builtin:diff":
		return "trace"
	case f.id == "surface:calendar" || f.id == "calendar:view" || f.id == "calendar:gantt":
		return "calendar"
	}
	if f.s.plugins != nil {
		if p, ok := f.s.plugins.ByView(f.id); ok && !p.Builtin {
			return "plugin:" + p.Manifest.ID
		}
	}
	return ""
}

// A group hidden by the user must never be resurrected by tab navigation.
func (s *Shell) mainSibling(f *fragment) *fragment {
	app := f.appKey()
	if app == "" {
		return nil
	}
	st := s.settings.get()
	for _, other := range s.frags.open {
		if other != f && other.appKey() == app && !other.parked() && s.canRecall(other, st) && !other.pane().detached {
			return other
		}
	}
	return nil
}

func (f *fragment) peers() []*fragment {
	p := f.pane()
	var out []*fragment
	st := f.s.settings.get()
	for _, other := range f.s.frags.open {
		if other != f && other.page.pane == p && f.s.canRecall(other, st) {
			out = append(out, other)
		}
	}
	return out
}

func (s *Shell) paneCount() int {
	n := 0
	for _, f := range s.frags.open {
		if !f.parked() && f.inBoard == "" {
			n++
		}
	}
	return n
}

// Keep history by instance rather than title or capability. A closed card
// cannot be mistaken for a newly created card with the same name.
func pushVisit(stack []string, id string) []string {
	if len(stack) >= 48 {
		stack = stack[len(stack)-47:]
	}
	return append(slices.Clone(stack), id)
}
func (f *fragment) linkFrom(from *fragment) {
	if from == nil || f == from || from.inst == "" || f.appIsResult() || from.appIsResult() {
		return
	}
	f.pane().history = cardHistory{back: pushVisit(from.pane().history.back, from.inst)}
}

func (f *fragment) hierarchical() bool {
	app := f.appKey()
	return app == "settings" || app == "trace"
}

func (f *fragment) appIsResult() bool {
	return f.pinnedCard != nil || strings.HasPrefix(f.id, "pinned:") || strings.HasPrefix(f.id, "artifact:") || strings.HasPrefix(f.id, "surface:artifact:") || f.id == "builtin:artifacts" || f.id == "surface:resources"
}

func (f *fragment) nextVisit(forward bool) (*fragment, int) {
	h := f.pane().history
	path := h.back
	if forward {
		path = h.forward
	}
	if len(path) == 0 {
		return nil, -1
	}
	st := f.s.settings.get()
	for i := len(path) - 1; i >= 0; i-- {
		next := f.s.frags.byInst(path[i])
		if next != f && f.s.canRecall(next, st) {
			return next, i
		}
	}
	return nil, -1
}

func (f *fragment) travel(forward bool) {
	if !forward && f.page.event != "" {
		id := f.page.event
		f.s.closeSidecar()
		f.page.resumeEvent = id
		f.s.invalidate()
		return
	}
	if forward && f.page.resumeEvent != "" {
		id := f.page.resumeEvent
		f.page.resumeEvent = ""
		if _, ok := f.s.data.Calendar.Get(id); ok {
			f.s.openSidecar(f, "calendar_event", id)
			return
		}
	}
	next, i := f.nextVisit(forward)
	if next == nil {
		return
	}
	h := f.pane().history
	if forward {
		h.forward = h.forward[:i]
		h.back = pushVisit(h.back, f.inst)
	} else {
		h.back = h.back[:i]
		h.forward = pushVisit(h.forward, f.inst)
	}
	f.page.menu = ""
	f.s.focusCard(next)
	next.pane().history = h
	f.s.invalidate()
}

// visit is for an explicit link inside a page. AI launches have no artificial
// source, and selecting a detached destination respects the existing window.
func (f *fragment) visit(id string) *fragment {
	s := f.s
	f.page.menu = ""
	f.page.resumeEvent = ""
	if id == f.id {
		s.invalidate()
		return f
	}
	if !s.pageAllowed(id) {
		return nil
	}
	h := f.pane().history
	dst := s.openFragment(id, nil, "user")
	if dst != nil && dst != f && !dst.appIsResult() && !f.appIsResult() && f.inst != "" && f.inBoard == "" {
		dst.pane().history = cardHistory{back: pushVisit(h.back, f.inst)}
		s.invalidate()
	}
	return dst
}

func (f *fragment) pageScroll() *ui.ScrollState {
	if f.page.scroll == nil {
		f.page.scroll = ui.NewScrollState()
	}
	return f.page.scroll
}

func (s *Shell) selectPage(f *fragment) {
	p := f.pane()
	prev := p.current
	if prev == f {
		return
	}
	if prev == s.side.master {
		s.closeSidecar()
	}
	prev.page.menu = ""
	prev.page.resumeEvent = ""
	if prev.page.scroll != nil {
		prev.page.scrollY = prev.page.scroll.Y()
	}
	prev.animGen++
	prev.dragGen++
	prev.autoFitGen++
	prev.gliding, prev.hovered, prev.moving = false, false, false
	f.page.menu = ""
	if f.page.scroll != nil {
		f.page.scroll.ScrollTo(0, f.page.scrollY)
	}
	f.win, prev.win = prev.win, nil
	p.current = f
	if f.win != nil {
		f.win.SetTitle(f.title())
	}
	// Keep the leading corner on the same display. A wide view such as
	// Gantt may need more horizontal room than its monthly sibling.
	if prev.placed != nil {
		origin := *prev.placed
		if prev.home != nil {
			origin = *prev.home
		}
		work := s.cardArea().work
		w, h := s.ownCardSize(f, work)
		x, y := clampCardPos(work, origin.X, origin.Y, w, h)
		r := rect{X: x, Y: y, Width: w, Height: h}
		f.home = &r
		if prev.loose != nil {
			f.loose = &r
		}
	}
}

// A previously hidden tab may have outlived the window that owned it.
func (s *Shell) ensurePageWindow(f *fragment) {
	if f.page.pane == nil && f.win == nil && f.inBoard == "" && s.panel != nil && s.canRecall(f, s.settings.get()) {
		if !s.joinPage(f) {
			s.createPageWindow(f, s.planArrange())
		}
	}
}

func (s *Shell) joinPage(f *fragment) bool {
	if other := s.mainSibling(f); other != nil && s.canRecall(f, s.settings.get()) {
		f.page.pane = other.pane()
		f.linkFrom(other)
		if !f.stowed {
			s.selectPage(f)
		}
		s.applyArrangePlan(s.planArrange(), f)
		return true
	}
	f.pane()
	return false
}

func (s *Shell) releasePage(f *fragment) {
	if f.page.pane == nil {
		return
	}
	if !f.parked() {
		peers := f.peers()
		var next *fragment
		for _, other := range peers {
			if next == nil || (next.stowed && !other.stowed) || (next.stowed == other.stowed && other.z > next.z) {
				next = other
			}
		}
		if next != nil {
			if f.stowed {
				next.stowed = true
			}
			s.selectPage(next)
		} else {
			// A revoked sibling must not inherit the closing native window.
			for _, other := range s.frags.open {
				if other != f && other.page.pane == f.page.pane {
					other.page.pane = nil
				}
			}
		}
	}
	f.page.pane = nil
}

// Splitting a direct deep link should also work on the first visit.
func (f *fragment) splitCompanion() string {
	if f.pane().detached || f.appKey() == "" {
		return ""
	}
	if f.hierarchical() {
		path := f.cardPath()
		if len(path) > 1 {
			id := path[len(path)-2].id
			if f.s.frags.byID(id) == nil && f.s.pageAllowed(id) {
				return id
			}
		}
		return ""
	}
	for _, link := range f.pageLinks() {
		if link.id != f.id && f.s.frags.byID(link.id) == nil {
			return link.id
		}
	}
	return ""
}

func (s *Shell) detachPage(f *fragment, at *mygo.Point) {
	if !s.canRecall(f, s.settings.get()) || f.pane().detached {
		return
	}
	if len(f.peers()) == 0 {
		if id := f.splitCompanion(); id != "" {
			s.openFragment(id, nil, "user")
		}
	}
	if len(f.peers()) == 0 || s.frags.byInst(f.inst) != f {
		return
	}
	prev := f.pane().current
	anchor := prev.placed
	history := f.pane().history
	s.releasePage(f)
	f.page.pane = &cardPane{current: f, detached: true, history: history}
	f.stowed, f.autoStow = false, false
	f.page.menu = ""
	f.placed, f.home, f.loose = nil, nil, nil
	work := s.cardArea().work
	w, h := s.ownCardSize(f, work)
	if anchor != nil || at != nil {
		var x, y int
		if at != nil {
			x, y = at.X-w/2, at.Y-20
		} else {
			x, y = anchor.X-w-12, anchor.Y
			if x < work.X {
				x = anchor.X + anchor.Width + 12
			}
		}
		x, y = clampCardPos(work, x, y, w, h)
		r := rect{X: x, Y: y, Width: w, Height: h}
		f.home, f.loose = &r, &r
	}
	s.frags.z++
	f.z = s.frags.z
	if s.panel != nil {
		s.createPageWindow(f, s.planArrange())
	} else {
		s.arrange()
	}
}

func (s *Shell) mergePage(f *fragment) {
	if !f.pane().detached || !s.canRecall(f, s.settings.get()) {
		return
	}
	other := s.mainSibling(f)
	if other == nil {
		return
	}
	f.page.menu = ""
	f.animGen++
	f.dragGen++
	f.gliding = false
	if f.win != nil {
		w := f.win
		f.win = nil
		w.Hide()
		go mygo.RunOnMain(w.Destroy)
	}
	f.page.pane = other.pane()
	f.placed, f.loose, f.home = nil, nil, nil
	s.focusCard(f)
}

func (s *Shell) siblingStates(f *fragment) (open, stowed bool) {
	if f.appKey() == "" {
		return
	}
	st := s.settings.get()
	for _, g := range s.frags.open {
		if g == f || g.appKey() != f.appKey() || !s.recallListed(g, st) {
			continue
		}
		if g.stowed || g.autoStow {
			stowed = true
		} else {
			open = true
		}
	}
	return
}

func (s *Shell) pageAllowed(id string) bool {
	g := s.frags.byID(id)
	if g == nil {
		g = &fragment{s: s, id: id}
	}
	return s.canRecall(g, s.settings.get())
}

func (s *Shell) stowPage(f *fragment) {
	if !s.canRecall(f, s.settings.get()) {
		return
	}
	f.page.menu = ""
	if !f.parked() {
		for _, next := range f.peers() {
			if !next.stowed && s.recallListed(next, s.settings.get()) {
				s.selectPage(next)
				break
			}
		}
	}
	if !f.parked() && f.placed != nil {
		r := *f.placed
		f.home = &r
	}
	f.stowed = true
	s.arrange()
}

func (s *Shell) stowApp(f *fragment, hide bool) {
	if f.appKey() == "" {
		return
	}
	for _, g := range s.frags.open {
		if g.appKey() != f.appKey() || !s.canRecall(g, s.settings.get()) || (hide && !s.recallListed(g, s.settings.get())) {
			continue
		}
		if hide && !g.parked() && g.placed != nil && !g.stowed {
			r := *g.placed
			g.home = &r
		}
		g.page.menu = ""
		g.stowed = hide
	}
	if !hide {
		s.frags.allStowed = false
	}
	s.arrange()
}
