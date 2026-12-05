package shell

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
)

func TestBlueprintBoardAssemblyAndDecoupling(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	e.s.settings.update(func(x *Settings) { x.DeveloperMode = true })
	mcpCard := e.s.openFragment("builtin:mcp", nil, "test")
	skillsCard := e.s.openFragment("builtin:skills", nil, "test")
	todoCard := e.s.openFragment("todo:list", nil, "test")

	// Floating piece belonging to a blueprint shows the "Console" assemble action.
	ft := ui.NewTester(mcpCard.view, 350, 470)
	settle(ft)
	if !ft.HasText("Console") {
		t.Fatalf("expected Console button on blueprint fragment; texts=%q", ft.Texts())
	}
	if err := ft.Click("Console"); err != nil {
		t.Fatalf("click Console: %v", err)
	}
	ft.Frame()

	if e.s.BoardActive() != "system-console" {
		t.Fatalf("BoardActive = %q, want system-console", e.s.BoardActive())
	}
	// Sibling blueprint fragments merged into board; unrelated Todos stays decoupled.
	if mcpCard.inBoard != "system-console" || skillsCard.inBoard != "system-console" {
		t.Errorf("blueprint fragments should be marked inBoard")
	}
	if e.s.showing(mcpCard) || e.s.showing(skillsCard) {
		t.Errorf("merged fragments must not show as separate floating cards")
	}
	if todoCard.inBoard != "" || !e.s.showing(todoCard) {
		t.Errorf("unrelated Todos card must stay decoupled from system-console board")
	}

	// Verify assembled single-surface console board view.
	// Clicking Board from builtin:mcp should focus MCP Servers in the primary stage.
	if e.s.board.selectedID != "builtin:mcp" {
		t.Errorf("selectedID = %q, want builtin:mcp", e.s.board.selectedID)
	}
	bt := ui.NewTester(e.s.boardView, 920, 720)
	settle(bt)
	for _, want := range []string{"System Console", "1 GPU Surface · 2 docked + 2 hydrated", "Decoupled: Todos", "Apps", "MCP Servers", "Skills", "Settings"} {
		if !bt.HasText(want) {
			t.Errorf("board view missing %q; texts=%q", want, bt.Texts())
		}
	}

	// Switch to Settings via the left navigation rail: full-height Settings renders
	// without the redundant Manage [MCP][Skills][Apps][Tasks] row.
	if err := bt.Click("Settings"); err != nil {
		t.Fatalf("click Settings nav: %v", err)
	}
	bt.Frame()
	if e.s.board.selectedID != "builtin:settings" {
		t.Errorf("after clicking Settings nav, selectedID = %q, want builtin:settings", e.s.board.selectedID)
	}
	if !bt.HasText("DeepSeek API key") {
		t.Errorf("expected Settings stage content; texts=%q", bt.Texts())
	}
	if bt.HasText("MCP, skills, apps, and background tasks") {
		t.Errorf("redundant Manage row should be hidden inside System Console; texts=%q", bt.Texts())
	}

	// Switch to Apps then detach it -> becomes a standalone floating card.
	if err := bt.Click("Apps"); err != nil {
		t.Fatalf("click Apps nav: %v", err)
	}
	bt.Frame()
	if err := bt.Click("Detach Apps"); err != nil {
		t.Fatalf("click Detach Apps: %v", err)
	}
	bt.Frame()
	if e.s.BoardActive() != "" {
		t.Errorf("expected board to close after detaching slot")
	}
	if e.s.frags.byID("builtin:apps") == nil {
		t.Errorf("expected detached builtin:apps fragment to open on desktop")
	}
	if mcpCard.inBoard != "" || !e.s.showing(mcpCard) {
		t.Errorf("original docked fragment should restore to floating desktop state")
	}
}

func TestSidecarMasterDetailEditFlipAndTearOff(t *testing.T) {
	// 1. Placement flips left when master sits near the right screen edge.
	work := rect{X: 0, Y: 0, Width: 1000, Height: 700}
	_, left1 := sidecarPlacement(rect{X: 100, Y: 100, Width: 320, Height: 400}, work)
	if left1 {
		t.Errorf("expected sidecar on right when room is available")
	}
	pos2, left2 := sidecarPlacement(rect{X: 650, Y: 100, Width: 320, Height: 400}, work)
	if !left2 || pos2.X >= 650 {
		t.Errorf("expected sidecar to flip left near right edge, got pos=%+v onLeft=%v", pos2, left2)
	}

	// 2. Clicking a note keeps the list visible and opens the linked Sidecar for live editing.
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	note, _, err := e.data.Notes.Add("Design ideas\nInitial draft", nil)
	if err != nil {
		t.Fatalf("seed note: %v", err)
	}
	nf := e.s.openFragment("note:list", nil, "test")
	nt := ui.NewTester(nf.view, 320, 420)
	settle(nt)

	if err := nt.Click("Design ideas"); err != nil {
		t.Fatalf("click note row: %v", err)
	}
	nt.Frame()

	// Master list still visible (mobile card didn't get replaced!).
	if !nt.HasText("Design ideas") {
		t.Errorf("master list should remain visible when sidecar opens")
	}
	kind, itemID, _ := e.s.SidecarOpen()
	if kind != "note" || itemID != note.ID {
		t.Fatalf("sidecar = (%q, %q), want (note, %q)", kind, itemID, note.ID)
	}

	// Edit in sidecar and Tear off into a standalone pinned card.
	st := ui.NewTester(e.s.sidecarView, sidecarW, sidecarH)
	settle(st)
	if !st.HasText("Notes › Detail") {
		t.Fatalf("sidecar breadcrumb missing; texts=%q", st.Texts())
	}
	if err := st.Click("Tear off"); err != nil {
		t.Fatalf("click Tear off: %v", err)
	}
	st.Frame()
	if k, _, _ := e.s.SidecarOpen(); k != "" {
		t.Errorf("sidecar should close after tear off")
	}
	foundPinned := false
	for _, f := range e.s.frags.open {
		if f.pinnedCard != nil && f.pinnedCard.Title == "Design ideas" {
			foundPinned = true
		}
	}
	if !foundPinned {
		t.Errorf("expected torn-off note as standalone pinned card")
	}

	// 3. Todo sidecar closes automatically when its master card closes.
	added, _, _ := e.data.Todos.Add(apps.NewTodo{Title: "Check sidecar"})
	tf := e.s.openFragment("todo:list", nil, "test")
	e.s.openSidecar(tf, "todo", added[0].ID)
	if k, _, _ := e.s.SidecarOpen(); k != "todo" {
		t.Fatalf("expected todo sidecar open")
	}
	e.s.closeFragment(tf, "user")
	if k, _, _ := e.s.SidecarOpen(); k != "" {
		t.Errorf("sidecar should close when master card closes")
	}

	// 4. Smart sibling avoidance: when another card sits to the right and left has room, flip left.
	desktop := rect{X: 0, Y: 0, Width: 1512, Height: 950}
	notesR := rect{X: 396, Y: 49, Width: 336, Height: 458}
	todosR := rect{X: 744, Y: 49, Width: 336, Height: 520}
	pos, onLeft := sidecarPlacementAvoiding(notesR, desktop, []rect{todosR})
	if !onLeft || pos.X+pos.Width > notesR.X {
		t.Errorf("expected sidecar to flip left to avoid Todos, got pos=%+v onLeft=%v", pos, onLeft)
	}
}

func TestBallPulseWaveDoesNotPanic(t *testing.T) {
	e := newEnv(t)
	e.s.pulseRun = 1
	bt := ui.NewTester(e.s.ballView, ballWin, ballWin)
	bt.Frame()
	bt.Advance(200 * time.Millisecond)
	bt.Frame()
}

func TestBallIdleDimAndDragGuard(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	e.s.ballDimmed = true
	bt := ui.NewTester(e.s.ballView, ballWin, ballWin)
	bt.Frame()
	bt.Advance(450 * time.Millisecond)
	bt.Frame()

	// After a drag finishes within 150ms, clicking should not accidentally open Lite.
	e.s.ballDraggedAt = time.Now()
	if err := bt.Click("Open Agent Lite. Hover for more · Drag to move"); err != nil {
		t.Fatalf("click ball: %v", err)
	}
	bt.Frame()
	if e.s.liteVisible() {
		t.Fatalf("expected click immediately after drag to be suppressed")
	}
}
