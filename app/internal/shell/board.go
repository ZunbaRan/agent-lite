package shell

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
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
				mygo.RunOnMain(w.Destroy)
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
		mygo.RunOnMain(w.Destroy)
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
			// Clean V6 M3 Expressive board header row with Lucide Clover badge + Split back + Close ×.
			headerIcon := s.appIcon("builtin:apps")
			boardTitle := bp.Title
			if bp.ID == "system-console" {
				headerIcon = iconGear
				boardTitle = s.tr("系统控制台", bp.Title)
			}
			devMode := s.settings.get().DeveloperMode
			ui.Row(c.Key("btop")).Padding(12, 16, 10, 16).Gap(10).AlignItems(ui.Center).
				Background(ui.Transparent).DragWindow().Shrink(0).Children(func() {
				kit.CloverIcon(c, "bclover", bpSeed, headerIcon, 34)
				ui.Text(c, boardTitle).Font(theme.Display).FontSize(16).FontWeight(800).LetterSpacing(-0.25).SingleLine()
				if devMode {
					statusPill(c, fmt.Sprintf("1 GPU Surface · %d docked + %d hydrated", dockedN, hydratedN), theme.OkBg, theme.OkFg)
					if len(decoupled) > 0 {
						fine(c, fmt.Sprintf("Decoupled: %s", joinShort(decoupled, 3))).Grow(1).SingleLine()
					} else {
						ui.Spacer(c)
					}
				} else {
					ui.Spacer(c)
				}
				if iconBtn(c, "bclose", "Close "+bp.Title, iconClose, iconStyle{size: 30, fg: theme.Ink2, hover: theme.Paper2, turn: 90, iconPx: 14}) {
					s.CloseBoard()
				}
			})
			ui.Box(c).Height(1).Background(theme.Line)

			if bp.Layout == "console" {
				s.boardConsoleView(c, bp, bpSeed)
			} else {
				s.boardBentoView(c, bp)
			}
		})
	})
}

// boardConsoleView renders a genuine full-page console layout (Left Navigation
// Rail + Right Full-Height Primary Stage) designed whole-page-first, where any
// module can still be detached back out onto the desktop as a standalone card.
func (s *Shell) boardConsoleView(c *ui.Context, bp *BoardBlueprint, _ theme.SeedPalette) {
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

	ui.Row(c.Key("bconsole")).Grow(1).Basis(0).MinHeight(0).FillWidth().ClipX().ClipY().Children(func() {
		// Left Navigation Rail: pure module navigation (no noisy per-row Detach buttons).
		devMode := s.settings.get().DeveloperMode
		ui.Column(c.Key("brail")).Width(232).FillHeight().Background(theme.Paper2).Padding(14, 10, 12, 10).Gap(5).Shrink(0).ClipY().Children(func() {
			ui.Box(c).Padding(0, 8, 4, 8).Children(func() {
				lab(c, s.tr("功能模块", "Modules"))
			})
			for _, sl := range bp.Slots {
				sl := sl
				selected := sl.FragmentID == activeSlot.FragmentID
				docked := s.board.docked[sl.FragmentID]
				seed := theme.Seed(sl.FragmentID)
				slTitle := s.consoleSlotLabel(sl)

				row := ui.Row(c.Key("nav-" + sl.FragmentID)).Padding(9, 10).Gap(9).AlignItems(ui.Center).
					Radius(14).Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(sl.Label)
				hov := row.Hovered()
				switch {
				case selected:
					row.Background(theme.Paper).Border(1, theme.Line).Shadow(0, 4, 12, -8, ui.RGBA(0, 0, 0, 0.16))
				case hov:
					row.Background(theme.Paper.Alpha(0.72)).Border(1, theme.Line.Alpha(0.5))
				default:
					row.Border(1, ui.Transparent)
				}

				if row.Children(func() {
					// Subtle 3px semantic left indicator on the selected module.
					barCol := ui.Transparent
					if selected {
						barCol = seed.Primary
					}
					ui.Box(c).Size(3, 22).Radius(2).Background(barCol).Shrink(0)

					iconBg, iconFg := seed.Container, seed.OnContainer
					if selected {
						iconBg, iconFg = seed.Primary, seed.OnPrimary
					}
					ui.Box(c).Size(28, 28).Radius(9).Background(iconBg).Shrink(0).Children(func() {
						ui.Icon(c, s.appIcon(sl.FragmentID)).FontSize(14).TextColor(iconFg).Margin(ui.Auto)
					})

					ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
						ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
							w := 650
							tc := theme.Ink2
							if selected {
								w = 780
								tc = theme.Ink
							}
							ui.Text(c, slTitle).Font(theme.Display).FontSize(13).FontWeight(w).TextColor(tc).SingleLine()
							if devMode && docked {
								ui.Box(c).Size(6, 6).Radius(3).Background(theme.OkFg).Shrink(0)
							}
						})
						if sub := s.consoleSlotSummary(sl.FragmentID); sub != "" {
							ui.Text(c, sub).FontSize(10.5).TextColor(theme.Ink3).SingleLine()
						}
					})
				}).Clicked() {
					s.board.selectedID = sl.FragmentID
				}
			}

			ui.Spacer(c)

			// Rail footer: quick jump to Background Tasks (detached utility card).
			ui.Box(c).Height(1).Background(theme.Line).Margin(4, 6)
			tasksSub := s.tr("打开独立卡片", "Open standalone card")
			if n := s.runningBGCount(); n > 0 {
				tasksSub = s.tr(fmt.Sprintf("%d 个进行中", n), fmt.Sprintf("%d running", n))
			}
			tbtn := ui.Row(c.Key("nav-tasks")).Padding(8, 10).Gap(9).AlignItems(ui.Center).
				Radius(12).Cursor(ui.CursorPointer).Role(ui.RoleButton).Label("Open Background Tasks")
			if tbtn.Hovered() {
				tbtn.Background(theme.Paper.Alpha(0.8))
			}
			if tbtn.Children(func() {
				ui.Box(c).Size(24, 24).Radius(8).Background(theme.Paper).Border(1, theme.Line).Shrink(0).Children(func() {
					ui.Icon(c, s.appIcon("builtin:tasks")).FontSize(12).TextColor(theme.Ink2).Margin(ui.Auto)
				})
				ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
					ui.Text(c, s.tr("后台任务", "Background Tasks")).FontSize(12).FontWeight(650).TextColor(theme.Ink2).SingleLine()
					ui.Text(c, tasksSub).FontSize(10).TextColor(theme.Ink3).SingleLine()
				})
				ui.Text(c, "↗").FontSize(11).TextColor(theme.Ink3).Shrink(0)
			}).Clicked() {
				s.openFragment("builtin:tasks", nil, "user")
			}
		})

		ui.Box(c).Width(1).FillHeight().Background(theme.Line)

		// Right Primary Stage: full-height, generous spacing, cleanly clipped & scrollable.
		ui.Column(c.Key("bstage")).Grow(1).Basis(0).MinWidth(0).MinHeight(0).FillHeight().Background(theme.Paper).ClipX().ClipY().Children(func() {
			activeSeed := theme.Seed(activeSlot.FragmentID)
			docked := s.board.docked[activeSlot.FragmentID]
			devMode := s.settings.get().DeveloperMode
			ui.Row(c.Key("shdr")).Padding(14, 22, 12, 22).Gap(12).AlignItems(ui.Center).Shrink(0).Children(func() {
				kit.CloverIcon(c, "sicon-"+activeSlot.FragmentID, activeSeed, s.appIcon(activeSlot.FragmentID), 36)
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, s.consoleSlotLabel(activeSlot)).Font(theme.Display).FontSize(17).FontWeight(800).LetterSpacing(-0.2).SingleLine()
						if devMode {
							if docked {
								statusPill(c, "Docked", theme.OkBg, theme.OkFg)
							} else {
								statusPill(c, "Hydrated", theme.Paper2, theme.Ink3)
							}
						}
					})
					if desc := s.consoleSlotDesc(activeSlot.FragmentID); desc != "" {
						ui.Text(c, desc).FontSize(11.5).TextColor(theme.Ink3).SingleLine()
					}
				})
				popBtn := ui.Box(c.Key("pop-" + activeSlot.FragmentID)).Padding(5, 11).MinHeight(28).Radius(999).
					Background(theme.Paper2).Border(1, theme.Line).Cursor(ui.CursorPointer).Role(ui.RoleButton).
					Label("Detach " + activeSlot.Label).Shrink(0)
				popFg := theme.Ink2
				if popBtn.Hovered() {
					popBtn.Background(theme.InvBg).Border(1, theme.InvBg)
					popFg = theme.InvFg
				}
				if popBtn.Children(func() {
					ui.Text(c, s.tr("独立弹出 ↗", "Pop out ↗")).FontSize(11).FontWeight(650).TextColor(popFg).Margin(ui.Auto).SingleLine()
				}).Clicked() {
					s.DetachBoardSlot(bp.ID, activeSlot.FragmentID)
				}
			})
			ui.Box(c).Height(1).Background(theme.Line)

			if activeFrag != nil {
				ui.Column(c.Key("sbody-"+activeSlot.FragmentID)).Grow(1).Basis(0).MinHeight(0).FillWidth().ClipX().ClipY().Padding(14, 22, 18, 22).Gap(10).Children(func() {
					activeFrag.body(c)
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
func (s *Shell) boardBentoView(c *ui.Context, bp *BoardBlueprint) {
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
				rowH := float32(360)
				if maxRow > 0 && r == 0 && len(rowSlots) >= 2 {
					rowH = 240
				} else if maxRow == 0 {
					rowH = 540
				}
				ui.Row(c.Key(r)).Gap(13).Children(func() {
					for _, sl := range rowSlots {
						sl := sl
						s.boardTileView(c, bp.ID, sl, rowH)
					}
				})
			}
		})
	})
}

func (s *Shell) boardTileView(c *ui.Context, boardID string, sl BoardSlot, tileH float32) {
	f := s.board.slots[sl.FragmentID]
	if f == nil {
		return
	}
	tone := theme.ToneByName(sl.Tone)
	docked := s.board.docked[sl.FragmentID]

	tile := ui.Column(c.Key(sl.FragmentID)).Grow(float32(max(1, sl.ColSpan))).Basis(0).MinWidth(0).Height(tileH).
		Radius(18).Background(theme.Elevated).Border(1, theme.Line).ClipX().ClipY()
	hov := tile.Hovered()
	if hov {
		tile.Border(1, theme.Ink3.Alpha(0.45))
	}

	tile.Children(func() {
		// 3px semantic top accent bar (replaces heavy floating colored header).
		ui.Box(c.Key("bar")).Height(3).FillWidth().Background(tone.Fill)

		// Clean single-row tile header (~38px): Lucide icon + title + origin badge + subtle Detach.
		ui.Row(c.Key("th")).Padding(8, 12).Gap(7).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, s.appIcon(sl.FragmentID)).FontSize(13).TextColor(tone.Fill).Shrink(0)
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
