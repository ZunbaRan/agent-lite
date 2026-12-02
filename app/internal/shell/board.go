package shell

import (
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/plugin"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// Paradigm A — Blueprint Board Assembly (ROADMAP_V5 Phase 2).
//
// Only fragments declared as slots of a shared BoardBlueprint can assemble
// into that board. Unrelated independent cards (Todos, Notes, Reminders, …)
// stay completely decoupled and are never forced into the board.
//
// Shell chrome transition rule:
// - Floating piece state: compact single-row colored handle (~38px).
// - Assembled board state: sheds heavy colored headers, collapsing each slot's
//   top chrome to a 3px semantic accent bar + clean paper header row with a
//   subtle Detach action that highlights on hover.

// BoardSlot defines one pre-designed slot inside a BoardBlueprint.
type BoardSlot struct {
	FragmentID string
	Label      string
	Tone       string
	Row        int // 0-based grid row
	ColSpan    int // relative column span in a 12-column row
}

// BoardBlueprint defines a pre-designed multi-module full page.
type BoardBlueprint struct {
	ID    string
	Title string
	Desc  string
	Slots []BoardSlot
}

// BoardBlueprints holds all registered pre-designed page blueprints.
var BoardBlueprints = []BoardBlueprint{
	{
		ID:    "system-console",
		Title: "System Console",
		Desc:  "Apps, MCP servers, Skills, and Settings in one unified surface",
		Slots: []BoardSlot{
			{FragmentID: "builtin:apps", Label: "Apps", Tone: "teal", Row: 0, ColSpan: 6},
			{FragmentID: "builtin:mcp", Label: "MCP Servers", Tone: "blue", Row: 0, ColSpan: 6},
			{FragmentID: "builtin:skills", Label: "Skills", Tone: "lilac", Row: 1, ColSpan: 6},
			{FragmentID: "builtin:settings", Label: "Settings", Tone: "lilac", Row: 1, ColSpan: 6},
		},
	},
}

// FindBlueprint returns the blueprint and slot for fragmentID, if it belongs to one.
func FindBlueprint(fragmentID string) (*BoardBlueprint, *BoardSlot) {
	for i := range BoardBlueprints {
		bp := &BoardBlueprints[i]
		for j := range bp.Slots {
			if bp.Slots[j].FragmentID == fragmentID {
				return bp, &bp.Slots[j]
			}
		}
	}
	return nil, nil
}

// BlueprintByID looks up a registered blueprint by ID.
func BlueprintByID(id string) *BoardBlueprint {
	for i := range BoardBlueprints {
		if BoardBlueprints[i].ID == id {
			return &BoardBlueprints[i]
		}
	}
	return nil
}

// findBlueprint resolves both static first-party blueprints and dynamic
// Blueprint Specs declared by discovered L2 plugins.
func (s *Shell) findBlueprint(fragmentID string) (*BoardBlueprint, *BoardSlot) {
	if bp, sl := FindBlueprint(fragmentID); bp != nil {
		return bp, sl
	}
	if s.plugins == nil {
		return nil, nil
	}
	for _, p := range s.plugins.All() {
		if p.Manifest.Board == nil {
			continue
		}
		bp := pluginBoardBlueprint(p.Manifest.Board)
		for j := range bp.Slots {
			if bp.Slots[j].FragmentID == fragmentID {
				return bp, &bp.Slots[j]
			}
		}
	}
	return nil, nil
}

func (s *Shell) blueprintByID(id string) *BoardBlueprint {
	if bp := BlueprintByID(id); bp != nil {
		return bp
	}
	if s.plugins == nil {
		return nil
	}
	for _, p := range s.plugins.All() {
		if p.Manifest.Board != nil && p.Manifest.Board.ID == id {
			return pluginBoardBlueprint(p.Manifest.Board)
		}
	}
	return nil
}

func pluginBoardBlueprint(spec *plugin.BoardSpec) *BoardBlueprint {
	if spec == nil {
		return nil
	}
	slots := make([]BoardSlot, 0, len(spec.Slots))
	for _, sl := range spec.Slots {
		tone := sl.Tone
		if tone == "" {
			tone = "blue"
		}
		slots = append(slots, BoardSlot{
			FragmentID: sl.FragmentID,
			Label:      sl.Label,
			Tone:       tone,
			Row:        sl.Row,
			ColSpan:    sl.ColSpan,
		})
	}
	return &BoardBlueprint{ID: spec.ID, Title: spec.Title, Desc: spec.Desc, Slots: slots}
}

type boardState struct {
	activeID string
	win      *mygo.Window
	docked   map[string]bool      // fragmentID -> was already open on desktop before assembly
	slots    map[string]*fragment // fragmentID -> active fragment instance rendered inside the board
	run      uint64
}

// BoardActive reports whether a Blueprint Board is currently assembled.
func (s *Shell) BoardActive() string { return s.board.activeID }

// AssembleBoard merges all currently open fragments belonging to boardID into
// a single unified board surface (destroying their separate OS/GPU windows to
// save IOSurface memory) and auto-hydrates any remaining slots of that
// blueprint. Unrelated desktop fragments remain untouched.
func (s *Shell) AssembleBoard(boardID string) {
	bp := s.blueprintByID(boardID)
	if bp == nil {
		return
	}
	if s.board.activeID != "" && s.board.activeID != boardID {
		s.SplitBoard()
	}

	s.board.activeID = boardID
	s.board.docked = map[string]bool{}
	s.board.slots = map[string]*fragment{}
	s.board.run++

	for _, sl := range bp.Slots {
		if existing := s.frags.byID(sl.FragmentID); existing != nil {
			s.board.docked[sl.FragmentID] = true
			existing.inBoard = boardID
			// Release individual OS window/GPU surface while preserving Go view state.
			if existing.win != nil {
				existing.animGen++
				existing.win.Hide()
				w := existing.win
				existing.win = nil
				mygo.RunOnMain(w.Destroy)
			}
			s.board.slots[sl.FragmentID] = existing
		} else {
			// Auto-hydrate missing sibling slot purely in memory (no separate window).
			s.board.slots[sl.FragmentID] = &fragment{
				s:      s,
				inst:   "board-" + sl.FragmentID,
				id:     sl.FragmentID,
				params: map[string]string{},
				opened: time.Now(),
				inBoard: boardID,
			}
		}
	}

	if s.panel != nil {
		s.ensureBoardWindow(bp)
	}
	s.arrange()
	s.invalidate()
}

// SplitBoard disassembles the active Blueprint Board back into floating
// desktop pieces for the fragments that belong to s.frags.open.
func (s *Shell) SplitBoard() {
	if s.board.activeID == "" {
		return
	}
	bid := s.board.activeID
	s.board.activeID = ""
	s.board.slots = nil
	s.board.docked = nil

	if s.board.win != nil {
		w := s.board.win
		s.board.win = nil
		w.Hide()
		mygo.RunOnMain(w.Destroy)
	}

	for _, f := range s.frags.open {
		if f.inBoard == bid {
			f.inBoard = ""
			if s.panel != nil && f.win == nil && !f.stowed && !f.autoStow {
				s.recreateFragWindow(f)
			}
		}
	}
	s.arrange()
	s.invalidate()
}

// DetachBoardSlot pops a single slot out of the active Blueprint Board onto
// the desktop as a standalone floating card (closing the unified board view so
// the detached piece is immediately ready to interact with).
func (s *Shell) DetachBoardSlot(boardID, fragID string) *fragment {
	if s.board.activeID == boardID {
		s.SplitBoard()
	}
	f := s.openFragment(fragID, nil, "user")
	s.toast("Detached " + f.title())
	return f
}

func (s *Shell) recreateFragWindow(f *fragment) {
	w, h := cardSize(f.id)
	if f.size != nil {
		w, h = f.size[0], f.size[1]
	}
	f.win = mygo.NewWindow(mygo.WindowOptions{
		Title: f.id, Panel: true, Hidden: true, Frameless: true, Transparent: true,
		DisableShadow: true, Width: w + 2*cardPad, Height: h + 2*cardPad, DisableResize: true,
		Content: ui.View(f.view),
	})
	f.win.OnMove(func() { s.cardMoved(f) })
	f.win.OnFocus(func() { s.cardFocused(f) })
	f.win.OnClose(func(e *mygo.CloseEvent) {
		if s.quitting {
			return
		}
		e.PreventDefault()
		s.closeFragment(f, "user")
	})
	f.win.OnBlur(s.blurred)
	f.win.Show()
	s.toLayer(f.win)
}

func (s *Shell) ensureBoardWindow(bp *BoardBlueprint) {
	w := s.cardArea().work
	bw := min(960, max(740, w.Width-40))
	bh := min(760, max(560, w.Height-40))
	bx := w.X + (w.Width-bw)/2
	by := w.Y + (w.Height-bh)/2

	if s.board.win == nil {
		s.board.win = mygo.NewWindow(mygo.WindowOptions{
			Title: bp.Title, Panel: true, Hidden: true, Frameless: true, Transparent: true,
			DisableShadow: true, Width: bw + 2*cardPad, Height: bh + 2*cardPad,
			Content: ui.View(s.boardView),
		})
		s.board.win.OnClose(func(e *mygo.CloseEvent) {
			if s.quitting {
				return
			}
			e.PreventDefault()
			s.SplitBoard()
		})
		s.board.win.OnBlur(s.blurred)
	}
	s.board.win.SetPosition(bx-cardPad, by-cardPad)
	s.board.win.SetSize(bw+2*cardPad, bh+2*cardPad)
	s.board.win.Show()
	s.toLayer(s.board.win)
	s.board.win.Focus()
	s.board.win.Invalidate()
}

// boardView renders the assembled Blueprint Board inside a single GPU surface.
func (s *Shell) boardView(c *ui.Context) {
	s.runQueued()
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	bp := s.blueprintByID(s.board.activeID)
	if bp == nil {
		return
	}
	c.OnShortcut(0, ui.KeyEscape, func() { s.SplitBoard() })

	pad := float32(0)
	if s.panel != nil {
		pad = cardPad
	}

	dockedN := 0
	for _, sl := range bp.Slots {
		if s.board.docked[sl.FragmentID] {
			dockedN++
		}
	}
	hydratedN := len(bp.Slots) - dockedN

	var decoupled []string
	for _, f := range s.frags.open {
		if f.inBoard == "" {
			decoupled = append(decoupled, f.title())
		}
	}

	bpSeed := theme.Seed(bp.ID)
	if len(bp.Slots) > 0 && bp.Slots[0].Tone != "" && bp.ID != "system-console" {
		bpSeed = theme.Seed(bp.Slots[0].Tone)
	}

	ui.Box(c.Key("bwrap")).Fill().Padding(pad).Children(func() {
		shell := ui.Column(c.Key("board")).Fill().Radius(24).Background(theme.Paper).ClipX().ClipY().
			Border(1, theme.Line).Shadow(0, 18, 36, -12, ui.RGBA(0, 0, 0, 0.38))
		shell.Children(func() {
			// Hero-only subtle top-right organic wash for the assembled Board.
			kit.OrganicWashOverlay(c, "bwash", bpSeed)
			// Clean V6 M3 Expressive board header row with Clover badge + Split back.
			ui.Row(c.Key("btop")).Padding(12, 16, 10, 16).Gap(10).AlignItems(ui.Center).
				Background(ui.Transparent).DragWindow().Children(func() {
				kit.CloverGlyph(c, "bclover", bpSeed, "▦", 34)
				ui.Text(c, bp.Title).Font(theme.Display).FontSize(16).FontWeight(800).LetterSpacing(-0.25).SingleLine()
				statusPill(c, fmt.Sprintf("1 GPU Surface · %d docked + %d hydrated", dockedN, hydratedN), theme.OkBg, theme.OkFg)
				if len(decoupled) > 0 {
					fine(c, fmt.Sprintf("Decoupled: %s", joinShort(decoupled, 3))).Grow(1).SingleLine()
				} else {
					ui.Spacer(c)
				}
				splitBtn := ui.Box(c.Key("split")).Padding(5, 13).MinHeight(30).Radius(999).
					Background(bpSeed.Primary).Cursor(ui.CursorPointer).Role(ui.RoleButton).Label("Split back").Shrink(0)
				if splitBtn.Children(func() {
					ui.Text(c, "Split back").FontSize(12).FontWeight(700).TextColor(bpSeed.OnPrimary).Margin(ui.Auto).SingleLine()
				}).Clicked() {
					s.SplitBoard()
				}
			})
			ui.Box(c).Height(1).Background(theme.Line)

			// Bento grid rows: each tile sheds heavy chrome -> 3px semantic accent bar + lightweight header.
			maxRow := 0
			for _, sl := range bp.Slots {
				if sl.Row > maxRow {
					maxRow = sl.Row
				}
			}
			ui.Scroll(c.Key("bgrid")).Grow(1).Children(func() {
				ui.Column(c).Padding(14).Gap(13).Children(func() {
					for r := 0; r <= maxRow; r++ {
						var rowSlots []BoardSlot
						for _, sl := range bp.Slots {
							if sl.Row == r {
								rowSlots = append(rowSlots, sl)
							}
						}
						if len(rowSlots) == 0 {
							continue
						}
						ui.Row(c.Key(r)).Gap(13).Children(func() {
							for _, sl := range rowSlots {
								sl := sl
								s.boardTileView(c, bp.ID, sl)
							}
						})
					}
				})
			})
		})
	})
}

func (s *Shell) boardTileView(c *ui.Context, boardID string, sl BoardSlot) {
	f := s.board.slots[sl.FragmentID]
	if f == nil {
		return
	}
	tone := theme.ToneByName(sl.Tone)
	docked := s.board.docked[sl.FragmentID]

	tile := ui.Column(c.Key(sl.FragmentID)).Grow(float32(max(1, sl.ColSpan))).Basis(0).MinWidth(0).Height(310).
		Radius(18).Background(theme.Elevated).Border(1, theme.Line).ClipX().ClipY()
	hov := tile.Hovered()
	if hov {
		tile.Border(1, theme.Ink3.Alpha(0.45))
	}

	tile.Children(func() {
		// 3px semantic top accent bar (replaces heavy floating colored header).
		ui.Box(c.Key("bar")).Height(3).FillWidth().Background(tone.Fill)

		// Clean single-row tile header (~38px): color dot + title + compact origin badge + subtle Detach.
		ui.Row(c.Key("th")).Padding(8, 12).Gap(7).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Size(7, 7).Radius(3.5).Background(tone.Fill)
			ui.Text(c, sl.Label).Font(theme.Display).FontSize(13.5).FontWeight(750).SingleLine().Grow(1).MinWidth(0)
			if docked {
				statusPill(c, "Docked", theme.OkBg, theme.OkFg)
			} else {
				statusPill(c, "Hydrated", theme.Paper2, theme.Ink3)
			}
			det := ui.Box(c.Key("det")).Padding(2, 8).MinHeight(24).Radius(999).
				Background(theme.Paper2).Cursor(ui.CursorPointer).Label("Detach " + sl.Label).Shrink(0)
			if hov || det.Hovered() {
				det.Opacity(1)
			} else {
				det.Opacity(0.58)
			}
			if det.Hovered() {
				det.Background(theme.InvBg)
			}
			fg := theme.Ink2
			if det.Hovered() {
				fg = theme.InvFg
			}
			if det.Children(func() {
				ui.Text(c, "Detach").FontSize(10.5).FontWeight(650).TextColor(fg).Margin(ui.Auto).SingleLine()
			}).Clicked() {
				s.DetachBoardSlot(boardID, sl.FragmentID)
			}
		})
		ui.Box(c).Height(1).Background(theme.Line)

		// Slot body reusing the exact same fragment view logic.
		ui.Column(c.Key("tb")).Grow(1).MinHeight(0).Padding(10, 12, 12, 12).Gap(8).Children(func() {
			f.body(c)
		})
	})
}

func joinShort(items []string, maxShow int) string {
	if len(items) == 0 {
		return ""
	}
	if len(items) <= maxShow {
		return joinComma(items)
	}
	return joinComma(items[:maxShow]) + fmt.Sprintf(" +%d", len(items)-maxShow)
}

func joinComma(items []string) string {
	out := ""
	for i, x := range items {
		if i > 0 {
			out += " / "
		}
		out += x
	}
	return out
}

// Ensure slices import is used cleanly if extended.
var _ = slices.Contains[[]string, string]
