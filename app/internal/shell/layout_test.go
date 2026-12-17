package shell

import (
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/card"
)

func overlap(a, b rect) bool {
	return a.X < b.X+b.Width && b.X < a.X+a.Width && a.Y < b.Y+b.Height && b.Y < a.Y+a.Height
}

func TestTidyLayout(t *testing.T) {
	a := area{work: rect{X: 0, Y: 33, Width: 1512, Height: 900}, right: 1090}
	items := []slot{{key: "a", weight: 1.4}, {key: "b", weight: 1.2}, {key: "c", weight: 1}, {key: "d", weight: 0.8}}
	out, over := tidyLayout(a, items)
	if len(over) != 0 || len(out) != 4 {
		t.Fatalf("placed %d, over %v", len(out), over)
	}
	var rs []rect
	for k, r := range out {
		if r.X+r.Width > a.right || r.X < a.work.X || r.Y < a.top() || r.Y+r.Height > a.bottom() {
			t.Errorf("%s at %+v leaves the area", k, r)
		}
		rs = append(rs, r)
	}
	for i := range rs {
		for j := i + 1; j < len(rs); j++ {
			if overlap(rs[i], rs[j]) {
				t.Errorf("cards overlap: %+v %+v", rs[i], rs[j])
			}
		}
	}
	// Too many for the columns: the rest come back for the shelf.
	var many []slot
	for i := 0; i < 30; i++ {
		many = append(many, slot{key: string(rune('A' + i)), weight: 1})
	}
	out, over = tidyLayout(a, many)
	if len(over) == 0 || len(out)+len(over) != 30 {
		t.Errorf("placed %d, over %d", len(out), len(over))
	}
	// The shelf shortens the columns over it.
	a.shelfTop = 700
	out, _ = tidyLayout(a, many[:12])
	for _, r := range out {
		if r.X < a.work.X+16+pillW && r.Y+r.Height > a.shelfTop {
			t.Errorf("card %+v covers the shelf", r)
		}
	}
}

func TestPileLayout(t *testing.T) {
	a := area{work: rect{X: 0, Y: 33, Width: 1512, Height: 900}, right: 1090}
	out, tops := pileLayout(a, []pile{{"personal", []string{"a", "b", "c", "d", "e"}}, {"tools", []string{"x"}}}, nil)
	front, back := out["e"], out["d"]
	if front.Width != pileW || back.Width != front.Width || back.Height != front.Height || back.Y >= front.Y || back.X <= front.X {
		t.Errorf("front %+v, behind %+v", front, back)
	}
	if front.Y-out["a"].Y != 4*pilePeek {
		t.Errorf("four headers should peek in diagonal staircase: %+v / %+v", out["a"], front)
	}
	if overlap(out["x"], front) {
		t.Errorf("piles overlap: %+v %+v", out["x"], front)
	}
	// A pile dragged by its label stays where it was dropped.
	moved, _ := pileLayout(a, []pile{{"tools", []string{"x"}}}, map[string]mygo.Point{"tools": {X: 100, Y: 200}})
	if moved["x"].X != 100 || moved["x"].Y != 200 || tops["tools"] == (mygo.Point{}) {
		t.Errorf("moved pile %+v, tops %+v", moved["x"], tops)
	}
}

func TestShelfLayout(t *testing.T) {
	w := rect{X: 0, Y: 33, Width: 1512, Height: 900}
	out, top := shelfLayout(w, []string{"a", "b", "c"}, false)
	if out["a"].Y <= out["b"].Y || top != out["c"].Y {
		t.Errorf("pills %+v, top %d", out, top)
	}
	// In Lite mode the shelf sits higher, over the dock.
	lite, _ := shelfLayout(w, []string{"a"}, true)
	if lite["a"].Y >= out["a"].Y {
		t.Errorf("lite shelf %+v not above %+v", lite["a"], out["a"])
	}
}

func TestTidyMakesRoomAroundApps(t *testing.T) {
	a := area{work: rect{X: 0, Y: 33, Width: 1512, Height: 900}, right: 1090}
	// An app window over the right column's top half.
	a.apps = []rect{{X: 600, Y: 33, Width: 900, Height: 420}}
	out, over := tidyLayout(a, []slot{{key: "a", weight: 1}, {key: "b", weight: 1}, {key: "c", weight: 1}})
	for k, r := range out {
		for _, ap := range a.apps {
			if overlap(r, ap) {
				t.Errorf("card %s %+v under the app %+v", k, r, ap)
			}
		}
	}
	if len(out)+len(over) != 3 {
		t.Errorf("lost cards: %v %v", out, over)
	}
	// A window over everything: no room, all to the shelf.
	a.apps = []rect{{X: 0, Y: 0, Width: 1512, Height: 960}}
	out, over = tidyLayout(a, []slot{{key: "a", weight: 1}})
	if len(out) != 0 || len(over) != 1 {
		t.Errorf("full-screen app: placed %v, over %v", out, over)
	}
}

func TestNaturalCardSizeCapsAtTwoThirdsAndHonorsSplitPCWidth(t *testing.T) {
	e := newEnv(t)
	work := rect{X: 0, Y: 33, Width: 1512, Height: 900}
	if got := maxAutoCardHeight(work); got != 600 {
		t.Fatalf("maxAutoCardHeight = %d, want 600 (2/3 of 900)", got)
	}

	// Short interactive card fits its natural content height (< 600) at mobile width 376.
	shortCard := &card.Card{
		Title: "Quick Summary",
		Blocks: []card.Block{
			{Type: "kpi_grid", KPIs: []card.KPI{{Label: "A", Value: "1"}, {Label: "B", Value: "2"}}},
		},
	}
	fShort := e.s.pinCard(shortCard)
	w, h := e.s.naturalCardSize(fShort, work)
	if w != 376 || h <= 180 || h >= 600 {
		t.Errorf("short pinned card naturalSize = (%d,%d), want w=376 and 180<h<600", w, h)
	}

	// Very tall card caps cleanly at 2/3 screen height (600px) and honors wide PC width (540px).
	var manyChecks []card.CheckItem
	for i := 0; i < 20; i++ {
		manyChecks = append(manyChecks, card.CheckItem{Label: "Step item"})
	}
	tallWide := &card.Card{
		Title:  "Wide Dashboard Module",
		Width:  540,
		Blocks: []card.Block{{Type: "checklist", Checks: manyChecks}},
	}
	fTall := e.s.pinCard(tallWide)
	w2, h2 := e.s.naturalCardSize(fTall, work)
	if w2 != 540 || h2 != 600 {
		t.Errorf("tall wide card naturalSize = (%d,%d), want (540, 600)", w2, h2)
	}
}

func TestFlowOriginalLayoutNoOverlap(t *testing.T) {
	a := area{work: rect{X: 0, Y: 33, Width: 1512, Height: 900}, right: 1090}
	items := []sizedCard{
		{key: "a", w: 520, h: 420},
		{key: "b", w: 360, h: 320},
		{key: "c", w: 380, h: 500},
	}
	out := flowOriginalLayout(a, items)
	if len(out) != 3 {
		t.Fatalf("placed %d, want 3", len(out))
	}
	if out["a"].Width != 520 || out["a"].Height != 420 {
		t.Errorf("card a lost exact size: %+v", out["a"])
	}
	if out["b"].Width != 360 || out["b"].Height != 320 {
		t.Errorf("card b lost exact size: %+v", out["b"])
	}
	if out["c"].Width != 380 || out["c"].Height != 500 {
		t.Errorf("card c lost exact size: %+v", out["c"])
	}
	rs := []rect{out["a"], out["b"], out["c"]}
	for i := range rs {
		for j := i + 1; j < len(rs); j++ {
			if overlap(rs[i], rs[j]) {
				t.Errorf("flowOriginalLayout overlapped: %+v vs %+v", rs[i], rs[j])
			}
		}
	}
}

func TestRememberUserSizeAndRestoreGroupOriginalSizes(t *testing.T) {
	e := newEnv(t)
	todo := e.s.openFragment("todo:list", nil, "test")
	note := e.s.openFragment("note:list", nil, "test")
	timer := e.s.openFragment("timer:list", nil, "test") // in "tools" group

	// Simulate user manually dragging resize grip on todo:list (510x580) and note:list (420x500).
	todo.userSize = &[2]int{510, 580}
	note.userSize = &[2]int{420, 500}

	// Compact everything into By group piles.
	e.s.setArrange("group")
	if todo.loose != nil || note.loose != nil || timer.loose != nil {
		t.Fatalf("expected all cards compacted into piles after setArrange(group)")
	}
	// Remembered sizes must survive compaction untouched.
	work := e.s.cardArea().work
	tw, th := e.s.ownCardSize(todo, work)
	if tw != 510 || th != 580 {
		t.Fatalf("todo ownCardSize after group compaction = (%d,%d), want (510,580)", tw, th)
	}

	// Pile label exposes one-click "Original" button alongside Spread.
	pt := ui.NewTester(func() { e.s.pileView("personal") }, 340, 44)
	settle(pt)
	if !pt.HasText("Original") {
		t.Fatalf("pileView missing Original button; texts=%q", pt.Texts())
	}

	// One-click restore original sizes for the "personal" group:
	// todo & note expand as loose cards at their exact user sizes while "tools" stays piled.
	e.s.restoreGroupSizes("personal")
	if todo.loose == nil || todo.loose.Width != 510 || todo.loose.Height != 580 {
		t.Errorf("todo loose after restoreGroupSizes = %+v, want 510x580", todo.loose)
	}
	if note.loose == nil || note.loose.Width != 420 || note.loose.Height != 500 {
		t.Errorf("note loose after restoreGroupSizes = %+v, want 420x500", note.loose)
	}
	if timer.loose != nil {
		t.Errorf("unrelated tools group card should stay piled, got loose=%+v", timer.loose)
	}
	if overlap(*todo.loose, *note.loose) {
		t.Errorf("restored group cards should not overlap: %+v vs %+v", *todo.loose, *note.loose)
	}
	// Other active piles must stay anchored where they were instead of jumping
	// onto the freshly restored group's column.
	if _, anchored := e.s.frags.pileAt["tools"]; !anchored {
		t.Errorf("expected remaining tools pile to be anchored in place when personal restores")
	}
	// Restoring tools next must place timer cleanly to the left of personal's loose cards without overlap.
	e.s.restoreGroupSizes("tools")
	if timer.loose == nil {
		t.Fatalf("expected timer to expand after restoreGroupSizes(tools)")
	}
	if overlap(*timer.loose, *todo.loose) || overlap(*timer.loose, *note.loose) {
		t.Errorf("restored tools card overlaps personal loose cards: timer=%+v todo=%+v note=%+v", *timer.loose, *todo.loose, *note.loose)
	}
}

func TestUnifiedCardHandleAndBallStowRestore(t *testing.T) {
	e := newEnv(t)
	e.s.openFragment("todo:list", nil, "test")
	e.s.openFragment("note:list", nil, "test")

	// In Tidy mode, a single unified deck handle anchors above the top-most card
	// with full headroom so it never overlaps card headers.
	top, ok := e.s.frags.tops[deckHandleKey]
	if !ok {
		t.Fatalf("expected unified deck handle %q in Tidy mode; tops=%v", deckHandleKey, e.s.frags.tops)
	}
	if top.Y < e.s.frags.work.Y+handleRoom {
		t.Errorf("deck handle anchor Y=%d leaves insufficient headroom above card (work.Y=%d handleRoom=%d)", top.Y, e.s.frags.work.Y, handleRoom)
	}

	// Compact deck handle shows count, mode, Stow, and Layout expand button.
	ht := ui.NewTester(func() { e.s.pileView(deckHandleKey) }, 780, 64)
	settle(ht)
	for _, want := range []string{"2 cards", "Tidy", "Stow", "Layout"} {
		if !ht.HasText(want) {
			t.Errorf("compact deck handle missing %q; texts=%q", want, ht.Texts())
		}
	}

	if err := ht.Click("2 cards"); err != nil || !e.s.exploreOpen() || e.s.explore.tab != exploreCards {
		t.Fatalf("click count did not open cards: %v", err)
	}
	e.s.hideExplore()
	settle(ht)
	// Clicking Expand turns the handle in-place into the full arrangement toolbar.
	if err := ht.Click("Expand window controls"); err != nil {
		t.Fatalf("click expand: %v", err)
	}
	ht.Frame()
	if e.s.frags.pileExpanded != deckHandleKey {
		t.Fatalf("pileExpanded = %q, want %q", e.s.frags.pileExpanded, deckHandleKey)
	}
	for _, want := range []string{"Tidy", "Stack", "By group", "Manage", "Stow", "Close all"} {
		if !ht.HasText(want) {
			t.Errorf("expanded handle toolbar missing %q; texts=%q", want, ht.Texts())
		}
	}

	// Stowing from the expanded handle collapses the handle and moves Restore
	// onto the main floating ball's hover petals (no second orb!).
	if err := ht.Click("Stow"); err != nil {
		t.Fatalf("click Stow: %v", err)
	}
	ht.Frame()
	if e.s.frags.pileExpanded != "" {
		t.Errorf("expected handle to collapse after Stow, got %q", e.s.frags.pileExpanded)
	}
	if e.s.stowedCount() != 2 {
		t.Fatalf("stowedCount = %d, want 2", e.s.stowedCount())
	}
	ps := e.s.petalList()
	if len(ps) == 0 || ps[0].id != "restore" || ps[0].label != "恢复" || ps[0].sub != "· 2" {
		t.Fatalf("expected 恢复 · 2 as first main-ball petal, got %+v", ps)
	}

	// Main ball shows stowed badge and Restore brings windows back.
	bt := ui.NewTester(e.s.ballView, ballWin, ballWin)
	bt.Frame()
	if !bt.HasText("2") {
		t.Errorf("expected stowed count badge on main floating ball; texts=%q", bt.Texts())
	}
	ps[0].run()
	if e.s.stowedCount() != 0 {
		t.Fatalf("expected Restore petal to bring all cards back, stowedCount=%d", e.s.stowedCount())
	}
}

func TestDynamicRecentPetals(t *testing.T) {
	e := newEnv(t)

	// Default state: Explore anchored at top + 3 fallback apps + Chat anchored at bottom.
	ps := e.s.petalList()
	if len(ps) != 5 || ps[0].id != "explore" || ps[len(ps)-1].id != "chat" {
		t.Fatalf("expected Explore + 3 dynamic petals + Chat, got %+v", ps)
	}

	// Open 5 distinct apps -> petals keep Explore at top, then 3 most recently used, then Chat.
	for _, view := range []string{"builtin:inbox", "builtin:a2a", "disk:analyzer", "note:list", "calendar:view"} {
		f := e.s.openFragment(view, nil, "user")
		e.s.closeFragment(f, "test")
	}
	ps = e.s.petalList()
	if len(ps) != 5 {
		t.Fatalf("expected 5 petals, got %d (%+v)", len(ps), ps)
	}
	wantIDs := []string{"explore", "calendar", "note", "mac-pulse", "chat"}
	for i, want := range wantIDs {
		if ps[i].id != want {
			t.Fatalf("petal[%d].id = %q, want %q (all=%+v)", i, ps[i].id, want, ps)
		}
	}

	// Pinning an app keeps it anchored right after Explore even as other apps are opened.
	if !e.s.settings.togglePinnedApp("a2a") {
		t.Fatalf("expected togglePinnedApp(a2a) to pin")
	}
	f := e.s.openAppManual("inbox", "user")
	e.s.closeFragment(f, "test")
	ps = e.s.petalList()
	wantIDs2 := []string{"explore", "a2a", "inbox", "calendar", "chat"}
	for i, want := range wantIDs2 {
		if ps[i].id != want {
			t.Fatalf("after pin a2a + reopen inbox: petal[%d].id = %q, want %q", i, ps[i].id, want)
		}
	}
}
