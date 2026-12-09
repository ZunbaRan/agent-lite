package shell

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/mcpserver"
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
	ID     string
	Title  string
	Desc   string
	Layout string // "console" (sidebar nav + full-height stage) or "bento" (asymmetric dashboard grid)
	Slots  []BoardSlot
}

// BoardBlueprints holds all registered pre-designed page blueprints.
var BoardBlueprints = []BoardBlueprint{
	{
		ID:     "system-console",
		Title:  "System Console",
		Desc:   "Settings, Apps, MCP servers, and Skills in one unified console",
		Layout: "console",
		Slots: []BoardSlot{
			{FragmentID: "builtin:settings", Label: "Settings", Tone: "lilac", Row: 0, ColSpan: 4},
			{FragmentID: "builtin:apps", Label: "Apps", Tone: "teal", Row: 0, ColSpan: 8},
			{FragmentID: "builtin:mcp", Label: "MCP Servers", Tone: "blue", Row: 1, ColSpan: 6},
			{FragmentID: "builtin:skills", Label: "Skills", Tone: "lilac", Row: 1, ColSpan: 6},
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
	activeID   string
	selectedID string
	win        *mygo.Window
	docked     map[string]bool      // fragmentID -> was already open on desktop before assembly
	slots      map[string]*fragment // fragmentID -> active fragment instance rendered inside the board
	run        uint64
}

// BoardActive reports whether a Blueprint Board is currently assembled.
func (s *Shell) BoardActive() string { return s.board.activeID }

// AssembleBoard merges all currently open fragments belonging to boardID into
// a single unified board surface (destroying their separate OS/GPU windows to
// save IOSurface memory) and auto-hydrates any remaining slots of that
// blueprint. Unrelated desktop fragments remain untouched.
func (s *Shell) AssembleBoard(boardID string) {
	s.AssembleBoardFocused(boardID, "")
}

// AssembleBoardFocused assembles boardID and focuses focusFragID in console
// layouts (falling back to the first docked slot or the first blueprint slot).
func (s *Shell) AssembleBoardFocused(boardID, focusFragID string) {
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

	firstDocked := ""
	hasFocus := false
	for _, sl := range bp.Slots {
		if sl.FragmentID == focusFragID {
			hasFocus = true
		}
		if existing := s.frags.byID(sl.FragmentID); existing != nil {
			s.board.docked[sl.FragmentID] = true
			if firstDocked == "" {
				firstDocked = sl.FragmentID
			}
			existing.inBoard = boardID
			// Release individual OS window/GPU surface while preserving Go view state.
			if existing.win != nil {
				existing.animGen++
				existing.win.Hide()
				w := existing.win
				existing.win = nil
				go mygo.RunOnMain(w.Destroy)
			}
			s.board.slots[sl.FragmentID] = existing
		} else {
			// Auto-hydrate missing sibling slot purely in memory (no separate window).
			s.board.slots[sl.FragmentID] = &fragment{
				s:       s,
				inst:    "board-" + sl.FragmentID,
				id:      sl.FragmentID,
				params:  map[string]string{},
				opened:  time.Now(),
				inBoard: boardID,
			}
		}
	}

	switch {
	case hasFocus:
		s.board.selectedID = focusFragID
	case firstDocked != "":
		s.board.selectedID = firstDocked
	case len(bp.Slots) > 0:
		s.board.selectedID = bp.Slots[0].FragmentID
	default:
		s.board.selectedID = ""
	}

	s.arrange()
	if s.panel != nil {
		s.ensureBoardWindow(bp)
	}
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
	s.board.selectedID = ""
	s.board.slots = nil
	s.board.docked = nil

	if s.board.win != nil {
		w := s.board.win
		s.board.win = nil
		w.Hide()
		go mygo.RunOnMain(w.Destroy)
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

// CloseBoard closes the active Blueprint Board and closes the fragments docked
// inside it, giving users an intuitive one-click × exit (unlike SplitBoard,
// which pops docked modules back out as floating desktop cards).
func (s *Shell) CloseBoard() {
	if s.board.activeID == "" {
		return
	}
	bid := s.board.activeID
	s.board.activeID = ""
	s.board.selectedID = ""
	s.board.slots = nil
	s.board.docked = nil

	if s.board.win != nil {
		w := s.board.win
		s.board.win = nil
		w.Hide()
		go mygo.RunOnMain(w.Destroy)
	}

	var toClose []*fragment
	for _, f := range s.frags.open {
		if f.inBoard == bid {
			f.inBoard = ""
			toClose = append(toClose, f)
		}
	}
	for _, f := range toClose {
		s.closeFragment(f, "board-close")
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
	w, h := s.ownCardSize(f, s.cardArea().work)
	f.win = mygo.NewWindow(mygo.WindowOptions{
		Title: f.title(), Panel: true, Hidden: true, Frameless: true, Transparent: true,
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
		winTitle := bp.Title
		if bp.ID == "system-console" {
			winTitle = s.tr("系统控制台", bp.Title)
		}
		s.board.win = mygo.NewWindow(mygo.WindowOptions{
			Title: winTitle, Panel: true, Hidden: true, Frameless: true, Transparent: true,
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
	s.invalidate()
}

// boardView renders the assembled Blueprint Board inside a single GPU surface.
func (s *Shell) boardView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))
	ui.Shortcut(0, ui.KeyEscape, func() { s.SplitBoard() })

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			bp := s.blueprintByID(s.board.activeID)
			if bp == nil {
				return
			}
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

			ui.Box().Key("bwrap").Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(pad)).Children(func() {
				shell := ui.Column().Key("board").Style(style.Width(style.Fill), style.Height(style.Fill), style.Radius(24), style.Background(theme.Paper), style.Overflow(style.Clip), style.BorderWidth(1), style.BorderColor(theme.Line), style.Shadow(style.BoxShadow{X: 0, Y: 6, Blur: 16, Spread: -6, Color: style.RGBA(0, 0, 0, 0.16)}))
				shell.Children(func() {
					// Clean V6 M3 Expressive board header row with Lucide Clover badge + Split back + Close ×.
					headerIcon := s.appIcon("builtin:apps")
					boardTitle := bp.Title
					if bp.ID == "system-console" {
						headerIcon = iconGear
						boardTitle = s.tr("系统控制台", bp.Title)
					}
					devMode := s.settings.get().DeveloperMode
					ui.Row().Key("btop").Style(style.Padding(12, 16, 10, 16), style.Gap(10), style.Align(style.Center), style.Background(style.Transparent), style.NoShrink(true)).DragWindow().Children(func() {
						kit.CloverIcon("bclover", bpSeed, headerIcon, 34)
						ui.Text(boardTitle).Style(style.Font(theme.Display), style.FontSize(16), style.FontWeight(800), style.LetterSpacing(-0.25), style.SingleLine(true))
						if devMode {
							statusPill(fmt.Sprintf("1 GPU Surface · %d docked + %d hydrated", dockedN, hydratedN), theme.OkBg, theme.OkFg)
							if len(decoupled) > 0 {
								fine(fmt.Sprintf("Decoupled: %s", joinShort(decoupled, 3))).Style(style.Grow(1), style.SingleLine(true))
							} else {
								ui.Spacer()
							}
						} else {
							ui.Spacer()
						}
						iconBtn("bclose", "Close "+bp.Title, iconClose, iconStyle{size: 30, fg: theme.Ink2, hover: theme.Paper2, turn: 90, iconPx: 14}).OnClick(func() {
							s.CloseBoard()
						})
					})
					ui.Box().Style(style.Height(1), style.Background(theme.Line))

					if bp.Layout == "console" {
						s.boardConsoleView(bp, bpSeed)
					} else {
						s.boardBentoView(bp)
					}
				})
			})
		})
	})
}

// boardConsoleView renders a genuine full-page console layout (Left Navigation
// Rail + Right Full-Height Primary Stage) designed whole-page-first, where any
// module can still be detached back out onto the desktop as a standalone card.
func (s *Shell) boardConsoleView(bp *BoardBlueprint, _ theme.SeedPalette) {
	if len(bp.Slots) == 0 {
		return
	}
	activeIdx := 0
	for i, sl := range bp.Slots {
		if sl.FragmentID == s.board.selectedID {
			activeIdx = i
			break
		}
	}
	activeSlot := bp.Slots[activeIdx]
	activeFrag := s.board.slots[activeSlot.FragmentID]

	ui.Row().Key("bconsole").Style(style.Grow(1), style.Basis(0), style.MinHeight(0), style.Width(style.Fill), style.Overflow(style.ClipY)).Children(func() {
		// Left Navigation Rail: pure module navigation (no noisy per-row Detach buttons).
		devMode := s.settings.get().DeveloperMode
		ui.Column().Key("brail").Style(style.Width(232), style.Height(style.Fill), style.Background(theme.Paper2), style.Padding(14, 10, 12, 10), style.Gap(5), style.NoShrink(true), style.Overflow(style.ClipY)).Children(func() {
			ui.Box().Style(style.Padding(0, 8, 4, 8)).Children(func() {
				lab(s.tr("功能模块", "Modules"))
			})
			for _, sl := range bp.Slots {
				sl := sl
				selected := sl.FragmentID == activeSlot.FragmentID
				docked := s.board.docked[sl.FragmentID]
				seed := theme.Seed(sl.FragmentID)
				slTitle := s.consoleSlotLabel(sl)

				rowSt := style.Of(
					style.Padding(9, 10), style.Gap(9), style.Align(style.Center),
					style.Radius(14), style.Cursor(style.CursorPointer),
					style.BorderWidth(1), style.BorderColor(style.Transparent),
				)
				if selected {
					rowSt = style.Of(rowSt,
						style.Background(theme.Paper), style.BorderColor(theme.Line),
						style.Shadow(style.BoxShadow{X: 0, Y: 4, Blur: 12, Spread: -8, Color: style.RGBA(0, 0, 0, 0.16)}),
					)
				} else {
					rowSt = style.Of(rowSt, style.Hover(style.Background(theme.Paper.Alpha(0.72)), style.BorderColor(theme.Line.Alpha(0.5))))
				}
				row := ui.Row().Key("nav-"+sl.FragmentID).Style(rowSt).Role(ui.RoleButton).Label(sl.Label)

				row.Children(func() {
					// Subtle 3px semantic left indicator on the selected module.
					barCol := style.Transparent
					if selected {
						barCol = seed.Primary
					}
					ui.Box().Style(style.Width(3), style.Height(22), style.Radius(2), style.Background(barCol), style.NoShrink(true))

					iconBg, iconFg := seed.Container, seed.OnContainer
					if selected {
						iconBg, iconFg = seed.Primary, seed.OnPrimary
					}
					ui.Box().Style(style.Width(28), style.Height(28), style.Radius(9), style.Background(iconBg), style.NoShrink(true)).Children(func() {
						ui.Icon(s.appIcon(sl.FragmentID)).Style(style.FontSize(14), style.TextColor(iconFg), style.Margin(style.AutoMargin))
					})

					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
						ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
							w := style.Weight(650)
							tc := theme.Ink2
							if selected {
								w = 780
								tc = theme.Ink
							}
							ui.Text(slTitle).Style(style.Font(theme.Display), style.FontSize(13), style.FontWeight(w), style.TextColor(tc), style.SingleLine(true))
							if devMode && docked {
								ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(theme.OkFg), style.NoShrink(true))
							}
						})
						if sub := s.consoleSlotSummary(sl.FragmentID); sub != "" {
							ui.Text(sub).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
						}
					})
				}).OnClick(func() {
					s.board.selectedID = sl.FragmentID
					s.invalidate()
				})
			}

			ui.Spacer()

			// Rail footer: quick jump to Background Tasks (detached utility card).
			ui.Box().Style(style.Height(1), style.Background(theme.Line), style.Margin(4, 6))
			tasksSub := s.tr("打开独立卡片", "Open standalone card")
			if n := s.runningBGCount(); n > 0 {
				tasksSub = s.tr(fmt.Sprintf("%d 个进行中", n), fmt.Sprintf("%d running", n))
			}
			tbtn := ui.Row().Key("nav-tasks").Style(
				style.Padding(8, 10), style.Gap(9), style.Align(style.Center), style.Radius(12),
				style.Hover(style.Background(theme.Paper.Alpha(0.8))),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label("Open Background Tasks")
			tbtn.Children(func() {
				ui.Box().Style(style.Width(24), style.Height(24), style.Radius(8), style.Background(theme.Paper), style.BorderWidth(1), style.BorderColor(theme.Line), style.NoShrink(true)).Children(func() {
					ui.Icon(s.appIcon("builtin:tasks")).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(s.tr("后台任务", "Background Tasks")).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink2), style.SingleLine(true))
					ui.Text(tasksSub).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				ui.Text("↗").Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
			}).OnClick(func() {
				s.openFragment("builtin:tasks", nil, "user")
			})
		})

		ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(theme.Line))

		// Right Primary Stage: full-height, generous spacing, cleanly clipped & scrollable.
		ui.Column().Key("bstage").Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.MinHeight(0), style.Height(style.Fill), style.Background(theme.Paper), style.Overflow(style.ClipY)).Children(func() {
			activeSeed := theme.Seed(activeSlot.FragmentID)
			docked := s.board.docked[activeSlot.FragmentID]
			devMode := s.settings.get().DeveloperMode
			ui.Row().Key("shdr").Style(style.Padding(14, 22, 12, 22), style.Gap(12), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				kit.CloverIcon("sicon-"+activeSlot.FragmentID, activeSeed, s.appIcon(activeSlot.FragmentID), 36)
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text(s.consoleSlotLabel(activeSlot)).Style(style.Font(theme.Display), style.FontSize(17), style.FontWeight(800), style.LetterSpacing(-0.2), style.SingleLine(true))
						if devMode {
							if docked {
								statusPill("Docked", theme.OkBg, theme.OkFg)
							} else {
								statusPill("Hydrated", theme.Paper2, theme.Ink3)
							}
						}
					})
					if desc := s.consoleSlotDesc(activeSlot.FragmentID); desc != "" {
						ui.Text(desc).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					}
				})
				popBtn := ui.Box().Key("pop-"+activeSlot.FragmentID).Group().Style(
					style.Padding(5, 11), style.MinHeight(28), style.Radius(999),
					style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Hover(style.Background(theme.InvBg), style.BorderColor(theme.InvBg)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label("Detach " + activeSlot.Label)
				popBtn.Children(func() {
					ui.Text(s.tr("独立弹出 ↗", "Pop out ↗")).Style(
						style.FontSize(11), style.FontWeight(650),
						style.TextColor(theme.Ink2), style.GroupHover(style.TextColor(theme.InvFg)),
						style.Margin(style.AutoMargin), style.SingleLine(true),
					)
				}).OnClick(func() {
					s.DetachBoardSlot(bp.ID, activeSlot.FragmentID)
				})
			})
			ui.Box().Style(style.Height(1), style.Background(theme.Line))

			if activeFrag != nil {
				ui.Column().Key("sbody-"+activeSlot.FragmentID).Style(style.Grow(1), style.Basis(0), style.MinHeight(0), style.Width(style.Fill), style.Overflow(style.ClipY), style.Padding(14, 22, 18, 22), style.Gap(10)).Children(func() {
					activeFrag.body()
				})
			}
		})
	})
}

func (s *Shell) consoleSlotLabel(sl BoardSlot) string {
	switch sl.FragmentID {
	case "builtin:settings":
		return s.tr("偏好设置", sl.Label)
	case "builtin:apps":
		return s.tr("我的应用", sl.Label)
	case "builtin:mcp":
		return s.tr("扩展工具", sl.Label)
	case "builtin:skills":
		return s.tr("助理技能", sl.Label)
	}
	return sl.Label
}

func (s *Shell) consoleSlotSummary(fragID string) string {
	switch fragID {
	case "builtin:settings":
		st := s.settings.get()
		model := "V4 Flash"
		if strings.Contains(st.Model, "pro") {
			model = "V4 Pro"
		}
		mode := s.tr("面板", "Panel")
		if st.Mode == ModeLite {
			mode = "Lite"
		}
		return model + " · " + mode
	case "builtin:apps":
		if s.plugins != nil {
			n := len(s.plugins.All())
			return s.tr(fmt.Sprintf("%d 个应用", n), fmt.Sprintf("%d apps", n))
		}
		return s.tr("应用列表", "Apps")
	case "builtin:mcp":
		n := 0
		if s.mcpStore != nil {
			if list, err := s.mcpStore.List(); err == nil {
				n = len(list)
			}
		}
		noun := "servers"
		if n == 1 {
			noun = "server"
		}
		return s.tr(fmt.Sprintf("%d 个服务 · %d 工具", n, len(mcpserver.Tools())), fmt.Sprintf("%d %s · %d tools", n, noun, len(mcpserver.Tools())))
	case "builtin:skills":
		n := 0
		if s.skStore != nil {
			if list, err := s.skStore.List(); err == nil {
				n = len(list)
			}
		}
		return s.tr(fmt.Sprintf("%d 项技能", n), fmt.Sprintf("%d skills", n))
	}
	return ""
}

func (s *Shell) consoleSlotDesc(fragID string) string {
	switch fragID {
	case "builtin:settings":
		return s.tr("密钥、模型与思考深度、语言、外观、快捷键与桌面卡片习惯", "API key, model & thinking depth, language, appearance, shortcuts, and desktop card behavior")
	case "builtin:apps":
		return s.tr("浏览、打开或管理内置小工具与你的专属桌面应用", "Browse, launch, and manage built-in tools and your custom desktop apps")
	case "builtin:mcp":
		return s.tr("管理内置与外部连接的扩展工具服务", "Manage built-in and external tool servers connected to your assistant")
	case "builtin:skills":
		return s.tr("查看或自定义助理按需启用的专项能力与行为规范", "View or customize specialized guidelines your assistant loads on demand")
	}
	return ""
}

// boardBentoView renders asymmetric multi-module dashboards (e.g., L2 apps)
// with compact top summary rows and taller primary work rows.
func (s *Shell) boardBentoView(bp *BoardBlueprint) {
	maxRow := 0
	for _, sl := range bp.Slots {
		if sl.Row > maxRow {
			maxRow = sl.Row
		}
	}
	ui.ScrollView().Key("bgrid").Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Padding(14), style.Gap(13)).Children(func() {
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
				rowH := float32(360)
				if maxRow > 0 && r == 0 && len(rowSlots) >= 2 {
					rowH = 240
				} else if maxRow == 0 {
					rowH = 540
				}
				ui.Row().Key(r).Style(style.Gap(13)).Children(func() {
					for _, sl := range rowSlots {
						sl := sl
						s.boardTileView(bp.ID, sl, rowH)
					}
				})
			}
		})
	})
}

func (s *Shell) boardTileView(boardID string, sl BoardSlot, tileH float32) {
	f := s.board.slots[sl.FragmentID]
	if f == nil {
		return
	}
	tone := theme.ToneByName(sl.Tone)
	docked := s.board.docked[sl.FragmentID]

	tile := ui.Column().Key(sl.FragmentID).Group().Style(
		style.Grow(float32(max(1, sl.ColSpan))), style.Basis(0), style.MinWidth(0), style.Height(tileH),
		style.Radius(18), style.Background(theme.Elevated),
		style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Hover(style.BorderColor(theme.Ink3.Alpha(0.45))),
		style.Overflow(style.ClipY),
	)

	tile.Children(func() {
		// 3px semantic top accent bar (replaces heavy floating colored header).
		ui.Box().Key("bar").Style(style.Height(3), style.Width(style.Fill), style.Background(tone.Fill))

		// Clean single-row tile header (~38px): Lucide icon + title + origin badge + subtle Detach.
		ui.Row().Key("th").Style(style.Padding(8, 12), style.Gap(7), style.Align(style.Center)).Children(func() {
			ui.Icon(s.appIcon(sl.FragmentID)).Style(style.FontSize(13), style.TextColor(tone.Fill), style.NoShrink(true))
			ui.Text(sl.Label).Style(style.Font(theme.Display), style.FontSize(13.5), style.FontWeight(750), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
			if docked {
				statusPill("Docked", theme.OkBg, theme.OkFg)
			} else {
				statusPill("Hydrated", theme.Paper2, theme.Ink3)
			}
			det := ui.Box().Key("det").Style(
				style.Padding(2, 8), style.MinHeight(24), style.Radius(999),
				style.Background(theme.Paper2), style.Opacity(0.58),
				style.GroupHover(style.Opacity(1)),
				style.Hover(style.Opacity(1), style.Background(theme.InvBg)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label("Detach " + sl.Label)
			det.Children(func() {
				ui.Text("Detach").Style(style.FontSize(10.5), style.FontWeight(650), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin), style.SingleLine(true))
			}).OnClick(func() {
				s.DetachBoardSlot(boardID, sl.FragmentID)
			})
		})
		ui.Box().Style(style.Height(1), style.Background(theme.Line))

		// Slot body reusing the exact same fragment view logic.
		ui.Column().Key("tb").Style(style.Grow(1), style.MinHeight(0), style.Padding(10, 12, 12, 12), style.Gap(8)).Children(func() {
			f.body()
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
