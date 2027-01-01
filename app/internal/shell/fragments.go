package shell

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/card"
)

// MaxFragments is the normal card limit. In-progress pages are protected.
const MaxFragments = 12

// Fragment window size (mobile-adapted default proportion).
const fragW, fragH = 360, 460

// fragment is one open fragment.
type fragment struct {
	modelInput, modelAnswer string
	modelRunning            bool

	s      *Shell
	inst   string
	id     string // capability/fragment ID, as todo:list
	params map[string]string
	win    *mygo.Window
	opened time.Time
	err    string

	// layout (cards.go)
	z             int       // focus order: higher is in front
	rot           float32   // tilt degrees in Stack mode (0 outside Stack)
	placed        *rect     // the frame we gave the window last
	curW          int       // live logical card width (excluding cardPad), readable by Adaptive Bento
	curH          int       // live logical card height (excluding cardPad), readable by Adaptive Bento
	sizeSig       *ui.Signal[[2]int] // per-card reactive size signal (avoids global invalidate during live resize)
	moving        bool      // true while setFrame is moving the window programmatically
	gliding       bool      // true while runGlides is animating this window (guards async OnMove feedback)
	animGen       uint64    // cancels superseded window glide animations
	dragGen       uint64    // debounces post-drag settle after native window dragging ends
	draggedAt     time.Time // latest user window drag event (suppresses auto-fit resize mid-drag)
	dragFromStack bool      // true when drag began from compacted Stack mode
	entranceUntil time.Time // defers auto-fit SetBounds until entrance animation settles
	autoFitGen    uint64    // coalesces deferred post-entrance auto-fit calls
	home          *rect     // where it was before it went to the shelf
	stowed        bool      // the user stowed it: a pill on the shelf
	autoStow      bool      // no room for it: a pill until there is
	fresh         bool      // the agent opened or changed it while stowed
	inBoard       string    // Paradigm A: non-empty while merged into this Blueprint Board's single GPU surface

	shelfIdx   int     // its place on the shelf, for the sweep
	wasShelved bool    // shelved at the last layout
	newN       int     // changes the agent made while it was stowed ("+2 new")
	run        uint64  // bumps to play the hinge again
	userSize   *[2]int // the width/height explicitly dragged by the user (preserved across Stack/By group)
	measuredH  int     // latest full-content height measured after layout (clamped to 2/3 screen height)
	autoFitH   int     // last auto-fitted height applied to the OS window (prevents resize loops)

	page pageState
	recallScope cardRecallScope // origin of session-specific cards, never persisted

	// per-fragment metadata caches (avoid repeated filesystem scans in hot render paths)
	cachedSurfID   string
	cachedSurfSpec SurfaceSpec
	cachedSurfOK   bool
	cachedSurfLang bool
	cachedPrefW    int
	cachedPrefWSet bool

	// the agent and the user on the card (agentfx.go, cardframe.go)
	hovered   bool
	typedAt   time.Time
	rowPos    map[string]ui.Rect
	ptrShown  bool
	resizing  bool
	resizeGen uint64
	resizeW   float64
	resizeH   float64
	toast     *cardToastState
	loose     *rect // By group: dragged out of its pile, it stays here
	copied    string
	replacing bool // Settings: replacing the API key

	// view state
	draft         string
	query         string
	filter        int
	selected      string // drill-down item
	fields        map[string]string // snippet placeholders being filled
	filling       string            // snippet ID being filled
	editing       string            // snippet ID being edited ("new" for a new one)
	editT         string
	editX         string
	confirmClear  bool
	previewClipID string // Clipboard: image clip ID currently expanded for inline preview
	keyDraft      string
	keyMsg        string
	excludeDraft  string
	mcpTarget     string
	mcpExposure   int
	l2Drafts      map[string]string // quick-add input drafts for L2 declarative cards
	pinnedCard    *card.Card        // non-nil when this card was pinned from chat
}

type fragments struct {
	s    *Shell
	open []*fragment
	closed []string // recently closed built-in destination IDs
	n    int

	z              int  // the last focus order given out
	allStowed      bool // everything went to the shelf: new agent cards go there too
	shelfTop       int
	work           rect // the work area of the last layout
	dockW          int
	dockOpen       bool                  // expanded control bar vs compact circular dot
	dockClosing    bool                  // playing collapse animation back into the dot
	dockMoving     bool                  // true while placeDock moves/resizes the dock programmatically
	dockDragging   bool                  // true while the user holds & drags the collapsed dot
	dockDragMoved  bool                  // true once pointer moved past the click/drag threshold
	dockDragCursor mygo.Point            // screen cursor at press down
	dockDragWin    mygo.Point            // dock window origin at press down
	dockDragGen    uint64                // latest async SetPosition generation during drag
	dockDraggedAt  time.Time             // suppresses accidental Clicked() right after a drag
	dockOriginX    float32               // TransformOrigin X fraction toward the dot's anchor
	dockGen        uint64                // cancels superseded collapse timers
	dockRun        uint64                // bidirectional Keyframes run for dock expand/collapse
	apps           []rect                // other apps' windows the cards avoid (layer.go)
	appNames       []string              // their apps, for the hint
	tops           map[string]mygo.Point // By group: each pile's top-left; other modes: deckHandleKey top-left
	pileAt         map[string]mygo.Point // By group: where the user dragged a pile
	mode           string                // the arrangement of the last layout
	pileW          map[string]int        // pile labels' widths
	pileKey        map[string]string     // last rendered signature per handle (triggers unclipped re-measure)
	pileExpanded   string                // key of handle currently expanded into the full toolbar ("" = all compact)
	pileExpandRun  uint64                // animation run counter for handle expand/collapse
	pileMoving     bool                  // we move a pile label, not the user
	pilePlaced     map[string]rect       // last programmatic bounds per handle (guards async OnMove feedback)
}

func (fs *fragments) byInst(inst string) *fragment {
	for _, f := range fs.open {
		if f.inst == inst {
			return f
		}
	}
	return nil
}

func (fs *fragments) byID(id string) *fragment {
	for _, f := range fs.open {
		if f.id == id || (f.id == "builtin:setting" && strings.HasPrefix(id, "surface:setting:") && id == settingPageID(f.params["key"])) {
			return f
		}
	}
	return nil
}

func (fs *fragments) instances() []string {
	var out []string
	for _, f := range fs.open {
		out = append(out, f.inst+" ("+f.id+")")
	}
	return out
}

// setLiveSize records the card's live logical dimensions (excluding cardPad)
// on f and notifies f's fine-grained size signal only when dimensions changed,
// allowing Adaptive Bento grids to reflow at 60–120Hz without global invalidates.
func (f *fragment) setLiveSize(w, h int) {
	if f == nil || w <= 0 || h <= 0 {
		return
	}
	if f.curW == w && f.curH == h {
		return
	}
	f.curW, f.curH = w, h
	if f.sizeSig != nil {
		sz := [2]int{w, h}
		if f.sizeSig.Peek() != sz {
			f.sizeSig.Set(sz)
		}
	}
}

// liveSizeSig returns a per-fragment reactive signal carrying [width, height]
// in logical DIPs (excluding cardPad).
func (f *fragment) liveSizeSig() *ui.Signal[[2]int] {
	if f.sizeSig == nil {
		w, h := f.LiveSize()
		f.sizeSig = ui.NewSignal([2]int{w, h})
	}
	return f.sizeSig
}

// LiveSize returns the fragment's current logical (width, height) in DIPs.
func (f *fragment) LiveSize() (int, int) {
	if f == nil {
		return fragW, fragH
	}
	if f.curW > 0 && f.curH > 0 {
		return f.curW, f.curH
	}
	if f.placed != nil && f.placed.Width > 0 && f.placed.Height > 0 {
		return f.placed.Width, f.placed.Height
	}
	if f.userSize != nil && f.userSize[0] >= 260 && f.userSize[1] >= 200 {
		return f.userSize[0], f.userSize[1]
	}
	return cardSize(f.id)
}

// lookupOwnSurface caches SurfaceSpec lookup for surface:* fragments so hot
// render frames (title, seed, tone, glyph, header, body, size) don't rescan
// disk projects and MCP configs 6–8 times per frame.
func (f *fragment) lookupOwnSurface() (SurfaceSpec, bool) {
	if f == nil || f.s == nil {
		return SurfaceSpec{}, false
	}
	sid, ok := ParseSurfaceFragmentID(f.id)
	if !ok {
		return SurfaceSpec{}, false
	}
	isZH := f.s.isZH()
	if f.cachedSurfID == sid && f.cachedSurfLang == isZH && f.cachedSurfOK {
		return f.cachedSurfSpec, true
	}
	spec, found := f.s.LookupSurface(sid)
	f.cachedSurfID = sid
	f.cachedSurfLang = isZH
	f.cachedSurfSpec = spec
	f.cachedSurfOK = found
	return spec, found
}

// Serialized off-main-thread disk persistence queue so non-critical metadata
// writes (recent apps, usage logs, card sizes, arrange prefs) never stall the
// first pop-out / drag / resize frames on live macOS desktop windows.
var (
	bgPersistOnce sync.Once
	bgPersistCh   chan func()
)

func enqueueBgPersist(fn func()) {
	bgPersistOnce.Do(func() {
		bgPersistCh = make(chan func(), 128)
		go func() {
			for work := range bgPersistCh {
				if work != nil {
					work()
				}
			}
		}()
	})
	select {
	case bgPersistCh <- fn:
	default:
		go fn()
	}
}

// deferDiskWork runs fn synchronously in headless tests (s.panel == nil) so
// test assertions stay deterministic, and off the main UI thread on live
// desktop windows so disk I/O never blocks animation frames.
func (s *Shell) deferDiskWork(fn func()) {
	if fn == nil {
		return
	}
	if s == nil || s.panel == nil {
		fn()
		return
	}
	enqueueBgPersist(fn)
}

func (s *Shell) recordRecentAppAsync(viewOrID string) {
	if s == nil || s.settings == nil {
		return
	}
	appID := s.canonicalAppID(viewOrID)
	if appID == "" {
		return
	}
	s.deferDiskWork(func() {
		s.settings.usedApp(appID)
	})
}

func (s *Shell) logUsageAsync(event string, fields map[string]any) {
	if s == nil || s.usage == nil {
		return
	}
	u := s.usage
	s.deferDiskWork(func() {
		u.log(event, fields)
	})
}

func settingPageID(key string) string {
	return "surface:setting:" + normalizeSettingItemID(normalizeSettingKey(key))
}

// openFragment opens id, or brings it forward with new params when it is
// open. Past MaxFragments the oldest unprotected page closes.
func (s *Shell) openFragment(id string, params map[string]string, by string) *fragment {
	return s.openFragmentInit(id, params, by, nil)
}

func (s *Shell) openFragmentInit(id string, params map[string]string, by string, initFn func(*fragment)) *fragment {
	if id == "today:review" {
		id, params = "today:brief", merge(params, map[string]string{"mode": "review"})
	}
	// Do not overwrite a previous quick setting's key when opening another.
	if id == "builtin:setting" && params["key"] != "" {
		sid := settingPageID(params["key"])
		if s.frags.byID(sid) != nil || s.frags.byID(id) != nil {
			if _, ok := s.LookupSurface(sid); ok {
				id = sid
			}
		}
	}
	s.recordRecentAppAsync(id)
	if f := s.frags.byID(id); f != nil {
		f.setParams(params)
		if by == "reload" {
			// Background content reload on an already-open floating card: refresh its view
			// in place without calling win.Show() or focusCard() so active foreground apps never lose focus!
			s.invalidate()
			return f
		}
		s.ensurePageWindow(f)
		if f.parked() && !(by == "agent" && f.stowed) {
			s.focusCard(f)
			return f
		}
		switch {
		case (f.stowed || f.autoStow) && by == "agent":
			f.fresh = true
			s.invalidate()
		case f.stowed || f.autoStow:
			s.restoreCard(f)
		default:
			if s.groupHidden(s.groupOf(f)) {
				s.setGroupHidden(s.groupOf(f), false)
			}
			s.frags.z++
			f.z = s.frags.z
			if f.win != nil {
				wasVis := f.win.IsVisible()
				if !wasVis && f.win.NativeHandle() != 0 {
					s.toLayer(f.win)
				}
				f.win.Show()
				if !wasVis {
					s.toLayer(f.win)
				}
			}
		}
		s.logUsageAsync("fragment_open", map[string]any{"id": id, "by": by, "again": true})
		return f
	}
	// If every page is protected, temporarily exceed the limit. Never
	// discard input or a running task because another tab was opened.
	for len(s.frags.open) >= MaxFragments {
		i := slices.IndexFunc(s.frags.open, func(g *fragment) bool {
			return g.inBoard == "" && !g.hasPageDraft() && !g.page.pinned && s.working(g) == nil
		})
		if i < 0 {
			break
		}
		s.closeFragment(s.frags.open[i], "limit")
	}
	s.frags.n++
	s.frags.z++
	st := s.settings.get()
	f := &fragment{s: s, inst: "f" + strconv.Itoa(s.frags.n), id: id, params: map[string]string{}, opened: time.Now(), z: s.frags.z}
	if strings.HasPrefix(id, "pinned:") || strings.HasPrefix(id, "surface:project:") || strings.HasPrefix(id, "surface:artifact:") {
		f.recallScope = s.currentRecallScope()
	}
	if sz, ok := st.CardSizes[id]; ok && sz[0] >= 260 && sz[1] >= 200 {
		saved := sz
		f.userSize = &saved
	}
	// While everything is stowed, cards the agent opens go to the shelf.
	if s.frags.allStowed && by == "agent" {
		f.stowed, f.fresh = true, true
	}
	f.setParams(params)
	if initFn != nil {
		initFn(f)
	}
	s.frags.open = append(s.frags.open, f)
	s.bus.Publish(bus.Event{Name: id + ":opened", Text: "user sees " + id + " (" + f.summary() + ")"})
	s.logUsageAsync("fragment_open", map[string]any{"id": id, "by": by})
	if s.joinPage(f) {
		return f
	}
	if s.panel != nil {
		if g := s.groupOf(f); s.groupHidden(g) {
			s.settings.update(func(x *Settings) {
				x.HiddenGroups = slices.DeleteFunc(x.HiddenGroups, func(h string) bool { return h == g })
			})
		}
		s.createPageWindow(f, s.planArrange())
	} else {
		s.arrange()
	}
	return f
}

func (s *Shell) createPageWindow(f *fragment, plan arrangePlan) {
	st := s.settings.get()
	pane := f.pane()
	initRect, hasFrame := plan.frames[f.inst]
	if !hasFrame || initRect.Width <= 0 || initRect.Height <= 0 {
		w, h := s.ownCardSize(f, plan.area.work)
		initRect = rect{
			X:      max(plan.area.work.X+8, plan.area.right-cardGap-w),
			Y:      plan.area.top() + 28,
			Width:  w,
			Height: h,
		}
	}
	wr := cardWindowRect(initRect, plan.area.work)
	placed := initRect
	f.placed = &placed
	f.setLiveSize(initRect.Width, initRect.Height)
	f.entranceUntil = time.Now().Add(cardEntranceDuration(st.CardMotion) + 60*time.Millisecond)
	pos := mygo.Point{X: wr.X, Y: wr.Y}
	f.win = mygo.NewWindow(mygo.WindowOptions{
		Title: f.title(), Panel: true, Hidden: true, Frameless: true, Transparent: true,
		DisableShadow: true, Position: &pos, Width: wr.Width, Height: wr.Height, DisableResize: true,
		Content: ui.View(pane.view),
	})
	w := f.win
	if f.id == SurfaceFragmentID("chat") {
		w.OnFileDrop(func(e *mygo.FileDropEvent) {
			if e != nil {
				s.handleWindowFileDrop(e.Paths, "chat")
			}
		})
	}
	w.OnMove(func() {
		if pane.current.win == w {
			s.cardMoved(pane.current)
		}
	})
	w.OnFocus(func() {
		if pane.current.win == w {
			s.cardFocused(pane.current)
		}
	})
	w.OnClose(func(e *mygo.CloseEvent) {
		if s.quitting || pane.current.win != w {
			return
		}
		e.PreventDefault()
		s.requestPageClose(pane.current)
	})
	w.OnBlur(func() {
		if pane.current.win != w {
			return
		}
		if pane.current.page.menu != "" {
			pane.current.page.menu = ""
			s.invalidate()
		}
		s.blurred()
	})
	s.applyArrangePlan(plan, f)
}

func merge(a, b map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func (s *Shell) closeFragment(f *fragment, by string) {
	if f.id == "builtin:workspace" {
		f.clearMemoryEditorLock(s)
	}
	if s.side.master == f {
		s.closeSidecar()
	}
	// Closing a hierarchical window should not reveal a previously visited
	// ancestor. Preserve explicitly pinned, stowed or unfinished siblings.
	if (by == "user" || by == "dock") && f.hierarchical() && !f.parked() && f.page.pane != nil {
		for _, g := range f.peers() {
			if !g.page.pinned && !g.stowed && !g.hasPageDraft() && s.working(g) == nil {
				s.closeFragment(g, "history")
			}
		}
	}
	i := slices.Index(s.frags.open, f)
	if i < 0 {
		return
	}
	if by == "user" || by == "close-all" {
		s.rememberClosed(f)
	}
	s.releasePage(f)
	s.frags.open = slices.Delete(s.frags.open, i, i+1)
	f.animGen++
	f.gliding = false
	f.resizeGen++
	f.dragGen++
	f.autoFitGen++
	if f.win != nil {
		f.win.Hide()
		w := f.win
		f.win = nil
		// Defer native NSWindow teardown to the next runloop turn so closing a
		// card from inside its own OnClick handler never destroys AppKit state
		// re-entrantly during mouseUp dispatch.
		go mygo.RunOnMain(w.Destroy)
	}
	s.replay("f:" + f.inst + ":")
	s.logUsageAsync("fragment_close", map[string]any{"id": f.id, "by": by})
	if by != "history" && (by != "close-all" || len(s.frags.open) == 0) {
		s.arrange()
	}
	f.rowPos = nil
	f.sizeSig = nil
}

func (f *fragment) setParams(p map[string]string) {
	for k, v := range p {
		f.params[k] = v
	}
	if q, ok := p["query"]; ok {
		f.query = q
		f.s.setStr(f.inst+":q", &f.query, q)
		f.s.setStr(f.inst+":search", &f.query, q)
	}
	switch f.id {
	case "todo:list":
		if rawF, ok := p["filter"]; ok && rawF != "" {
			switch apps.Filter(rawF) {
			case apps.FilterOpen, apps.FilterAll:
				f.filter = 1
			case apps.FilterDone:
				f.filter = 2
			case apps.FilterToday, apps.FilterOverdue:
				f.filter = 0
			}
		} else if len(f.s.data.Todos.List(apps.FilterToday)) == 0 && len(f.s.data.Todos.List(apps.FilterOpen)) > 0 {
			// Smart landing: if Today has 0 items but Open has future tasks (e.g.
			// right after adding tomorrow's todo), show Open instead of "Nothing here."
			f.filter = 1
			f.params["filter"] = string(apps.FilterOpen)
		}
	case "clip:history":
		if k, ok := p["kind"]; ok {
			f.filter = max(0, slices.Index(clipFilterIDs, k))
		}
	case "disk:analyzer":
		if tb, ok := p["tab"]; ok {
			if n, err := strconv.Atoi(tb); err == nil && n >= 0 && n <= 2 {
				f.filter = n
			}
		}
	}
}

// summary is short state text for the agent. For the clipboard it gives
// counts only, never contents.
func (f *fragment) summary() string {
	if f.pinnedCard != nil {
		return "pinned card: " + f.pinnedCard.Title
	}
	if sid, ok := ParseSurfaceFragmentID(f.id); ok {
		if spec, found := f.lookupOwnSurface(); found {
			return fmt.Sprintf("surface %s (%s) open", spec.ID, spec.Title)
		}
		return fmt.Sprintf("surface %s open", sid)
	}
	d := f.s.data
	switch f.id {
	case "todo:list":
		return d.Todos.Summary()
	case "calendar:view", "calendar:gantt":
		if d.Calendar != nil {
			return d.Calendar.Summary()
		}
		return "calendar open"
	case "builtin:ideas":
		if d.Ideas != nil {
			return fmt.Sprintf("%d active ideas", d.Ideas.ActiveCount())
		}
		return "ideas open"
	case "builtin:rules":
		if f.s.mem != nil {
			snap := f.s.mem.ListRules()
			return fmt.Sprintf("1 mandatory, %d optional rules", len(snap.Optional))
		}
		return "rules open"
	case "builtin:connectors":
		if f.s.connStore != nil {
			all := f.s.connStore.List()
			active := 0
			for _, c := range all {
				if c.Status == "connected" {
					active++
				}
			}
			return fmt.Sprintf("%d connected, %d available connectors", active, len(all))
		}
		return "connectors open"
	case "builtin:artifacts":
		if d.Artifacts != nil {
			cards := len(d.Artifacts.ListCards("", ""))
			wsRoot := ""
			if f.s.mem != nil {
				wsRoot = f.s.mem.Root()
			}
			files := len(d.Artifacts.ListFiles(wsRoot, "", ""))
			return fmt.Sprintf("%d standalone cards, %d deliverable files", cards, files)
		}
		return "artifacts open"
	case "builtin:inbox":
		if d.Inbox != nil {
			return d.Inbox.Summary()
		}
		return "inbox open"
	case "builtin:a2a":
		st := f.s.A2ANode().Status()
		if !st.Running {
			return "LAN A2A offline"
		}
		return fmt.Sprintf("LAN A2A online (%s), %d peers", st.ListenAddr, st.OnlinePeers)
	case "note:list":
		if f.query != "" {
			return fmt.Sprintf("%d notes match", len(d.Notes.Recent(f.query, 0)))
		}
		return d.Notes.Summary()
	case "reminder:list":
		return d.Reminders.Summary()
	case "timer:list":
		return d.Timers.Summary()
	case "clip:history":
		n := len(d.Clips.Search(f.query, clipFilter(f.filter), 0))
		if f.query != "" {
			return countWord(n, "match", "matches") + " (the user picks one; you don't see items)"
		}
		return countWord(n, "item", "items") + " (contents stay with the user)"
	case "snippet:list":
		return d.Snippets.Summary()
	case "today:brief":
		b := d.Brief()
		return fmt.Sprintf("%d overdue, %d due today, %d reminders today", len(b.Overdue), len(b.DueToday), len(b.Reminders))
	case "builtin:mcp":
		if list, err := f.s.mcpStore.List(); err == nil {
			return fmt.Sprintf("%d MCP servers configured", len(list))
		}
	case "builtin:skills":
		if list, err := f.s.skStore.List(); err == nil {
			return fmt.Sprintf("%d skills available", len(list))
		}
	case "builtin:apps":
		return fmt.Sprintf("%d plugins loaded", len(f.s.plugins.All()))
	case "builtin:tasks":
		return fmt.Sprintf("%d running, %d total background tasks", f.s.runningBGCount(), len(f.s.bgTasks()))
	}
	if p, ok := f.s.plugins.ByView(f.id); ok && !p.Builtin {
		return p.Manifest.Name + " plugin open"
	}
	return "open"
}

func countWord(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// title is the fragment's header.
func (f *fragment) title() string {
	if isSplashID(f.id) {
		return f.s.splashTitle(f.id)
	}
	if f.pinnedCard != nil {
		return f.pinnedCard.Title
	}
	if sid, ok := ParseSurfaceFragmentID(f.id); ok {
		if spec, found := f.lookupOwnSurface(); found {
			return spec.Title
		}
		return sid
	}
	s := f.s
	switch f.id {
	case "builtin:catalog":
		return s.tr("功能大全", "Everything")
	case "todo:list":
		return s.tr("待办", "Todos")
	case "calendar:view":
		return s.tr("日程", "Calendar")
	case "calendar:gantt":
		return s.tr("甘特图日程", "Gantt Timeline")
	case "builtin:ideas":
		return s.tr("点子", "Ideas")
	case "builtin:rules":
		return s.tr("规则", "Rules")
	case "builtin:connectors":
		return s.tr("连接器", "Connectors")
	case "builtin:artifacts":
		return s.tr("成果库", "Artifacts")
	case "builtin:inbox":
		return s.tr("待办", "Todos")
	case "builtin:a2a":
		return s.tr("局域网 A2A", "LAN A2A")
	case "note:list":
		return s.tr("笔记", "Notes")
	case "reminder:list":
		return s.tr("提醒", "Reminders")
	case "timer:list":
		return s.tr("专注计时", "Timers")
	case "clip:history":
		return s.tr("剪贴板", "Clipboard")
	case "snippet:list":
		return s.tr("常用片段", "Snippets")
	case "today:brief":
		if f.params["mode"] == "review" {
			return s.tr("晚间回顾", "Review today")
		}
		return s.tr("今日概览", "Today")
	case "builtin:mcp":
		return s.tr("扩展工具", "MCP Servers")
	case "builtin:skills":
		return s.tr("助理技能", "Skills")
	case "builtin:apps":
		return s.tr("我的应用", "Apps")
	case "builtin:tasks":
		return s.tr("后台任务", "Background Tasks")
	case "builtin:settings":
		return s.tr("设置", "Settings")
	case "builtin:setting":
		return s.singleSettingTitle(f.params["key"])
	case "builtin:permissions":
		return s.tr("权限授权", "Mac Permissions")
	case "builtin:update":
		return s.tr("新版本升级", "App Update")
	case "builtin:workspace":
		return s.tr("工作区与对话", "Workspace & Chats")
	case "disk:analyzer":
		return s.tr("磁盘体检", "Mac Pulse")
	case "builtin:trace":
		return s.tr("执行轨迹", "Trace")
	case "builtin:tools":
		return s.tr("工具与钩子", "Tools & hooks")
	case "builtin:detail":
		r := f.s.trace.detail
		switch {
		case r.tool != "":
			return r.tool
		case r.hook != "":
			_, h, _ := strings.Cut(r.hook, " · ")
			if h == "" {
				h = r.hook
			}
			return h
		}
		if e := f.s.findEv(r); e != nil {
			return e.name
		}
		return s.tr("详情", "Detail")
	case "builtin:diff":
		return s.tr("变更对比", "Before → After")
	}
	if p, ok := f.s.plugins.ByView(f.id); ok {
		return p.Manifest.Name
	}
	return f.id
}

func (f *fragment) appName() string {
	switch f.id {
	case "todo:list", "today:brief":
		return "todo"
	case "note:list":
		return "note"
	case "reminder:list":
		return "reminder"
	case "timer:list":
		return "timer"
	case "snippet:list":
		return "snippet"
	case "clip:history":
		return "clip"
	}
	return ""
}

// action records a user action in a fragment for the agent's next turn.
func (s *Shell) action(f *fragment, name, text string) {
	s.bus.Publish(bus.Event{Name: name, Text: text})
	s.usage.log("fragment_action", map[string]any{"id": f.id, "action": name})
	s.invalidate()
}
