package shell

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

// Full simulated-UI desktop control for the Agent (Item #5):
// Every spatial & app-control action runs through the exact same Shell UI
// transitions a user triggers, displays the agent's visible lime pointer
// ("Agent · dragging", "Agent · resizing", "Agent · focusing") with smooth
// glide animations, and yields whenever the user's pointer is on that card.

func (s *Shell) windowInfoOf(f *fragment, maxZ int) mcpserver.WindowInfo {
	var r rect
	if f.placed != nil {
		r = *f.placed
	} else if f.win != nil {
		wb := f.win.Bounds()
		r = rect{X: wb.X + cardPad, Y: wb.Y + cardPad, Width: wb.Width - 2*cardPad, Height: wb.Height - 2*cardPad}
	} else {
		w, h := s.ownCardSize(f, s.frags.work)
		r = rect{Width: w, Height: h}
	}
	return mcpserver.WindowInfo{
		Instance: f.inst,
		ID:       f.id,
		Title:    f.title(),
		X:        r.X,
		Y:        r.Y,
		Width:    r.Width,
		Height:   r.Height,
		Group:    s.groupOf(f),
		Stowed:   f.stowed || f.autoStow,
		InBoard:  f.inBoard,
		Focused:  s.showing(f) && f.z == maxZ && maxZ > 0,
	}
}

func (s *Shell) findTargetFragment(target string) *fragment {
	q := strings.TrimSpace(target)
	if q == "" {
		return nil
	}
	if f := s.frags.byInst(q); f != nil {
		return f
	}
	if f := s.frags.byID(q); f != nil {
		return f
	}
	ql := strings.ToLower(q)
	for _, f := range s.frags.open {
		if strings.EqualFold(f.title(), q) || strings.Contains(strings.ToLower(f.title()), ql) || strings.Contains(strings.ToLower(f.id), ql) {
			return f
		}
	}
	return nil
}

func (s *Shell) setInstWork(inst, verb, target string, live bool, linger time.Duration) {
	if s.work == nil {
		s.work = map[string]*cardWork{}
	}
	w := s.work[inst]
	if w == nil {
		w = &cardWork{}
		s.work[inst] = w
	}
	w.verb = verb
	w.target = target
	w.live = live
	w.wait = false
	if live {
		w.click++
	}
	if linger > 0 {
		w.until = time.Now().Add(linger)
	}
}

func (s *Shell) yieldOnFragment(ctx context.Context, f *fragment) {
	if s.panel == nil || f == nil {
		return
	}
	start := time.Now()
	var hook *traceEvent
	for {
		on := false
		s.mainWait(func() {
			on = f.hovered || time.Since(f.typedAt) < 2*time.Second
			if on && hook == nil {
				hook = s.traceHook("before_tool · yield", stWait, fmt.Sprintf("{\n  \"card\": %q\n}", f.id))
				if w := s.work[f.inst]; w != nil {
					w.wait = true
				}
			}
		})
		if !on || ctx.Err() != nil || time.Since(start) > 45*time.Second {
			break
		}
		time.Sleep(120 * time.Millisecond)
	}
	if hook != nil {
		s.mainWait(func() {
			hook.finish(stOK, "the user left the card after "+fmtDur(time.Since(start)))
			if w := s.work[f.inst]; w != nil {
				w.wait = false
			}
		})
	}
}

// DesktopSnapshot returns a live snapshot of open cards, work area, and settings.
func (s *Shell) DesktopSnapshot() mcpserver.DesktopSnapshot {
	var snap mcpserver.DesktopSnapshot
	s.mainWait(func() {
		st := s.settings.get()
		a := s.cardArea()
		maxZ := 0
		for _, f := range s.frags.open {
			if s.showing(f) && f.z > maxZ {
				maxZ = f.z
			}
		}
		wins := make([]mcpserver.WindowInfo, 0, len(s.frags.open))
		for _, f := range s.frags.open {
			if !f.parked() {
				wins = append(wins, s.windowInfoOf(f, maxZ))
			}
		}
		availW := a.work.Width
		if a.right > a.work.X && a.right < a.work.X+a.work.Width {
			availW = max(360, a.right-a.work.X)
		}
		snap = mcpserver.DesktopSnapshot{
			Arrange:     st.Arrange,
			Mode:        st.Mode,
			Theme:       st.Theme,
			Language:    st.Language,
			SessionLang: s.chat.sessionLang,
			ActiveBoard: s.board.activeID,
			WorkArea:    [4]int{a.work.X, a.work.Y, availW, a.work.Height},
			Windows:     wins,
		}
	})
	return snap
}

// MoveCard visibly grabs a card's header with the agent's lime pointer and
// glides it to the requested screen position or semantic anchor.
func (s *Shell) MoveCard(ctx context.Context, target string, x, y *int, dx, dy int, anchor string) (mcpserver.WindowInfo, error) {
	var f *fragment
	var findErr error
	s.mainWait(func() {
		f = s.findTargetFragment(target)
		if f == nil {
			findErr = fmt.Errorf("card %q not found", target)
			return
		}
		if f.inBoard != "" {
			s.DetachBoardSlot(f.inBoard, f.id)
		}
		if f.parked() {
			s.focusCard(f)
		}
		f.stowed, f.autoStow = false, false
		s.frags.z++
		f.z = s.frags.z
		s.setInstWork(f.inst, "dragging", "header", true, 1600*time.Millisecond)
		s.invalidate()
	})
	if findErr != nil {
		return mcpserver.WindowInfo{}, findErr
	}

	s.yieldOnFragment(ctx, f)
	if s.panel != nil {
		time.Sleep(240 * time.Millisecond) // let the user see the lime pointer grip the header first
	}

	var info mcpserver.WindowInfo
	s.mainWait(func() {
		a := s.cardArea()
		work := a.work
		if work.Width <= 0 || work.Height <= 0 {
			work = rect{X: 0, Y: 33, Width: 1440, Height: 867}
		}
		cardWork := work
		if a.right > work.X && a.right < work.X+work.Width {
			cardWork.Width = max(360, a.right-work.X)
		}
		cur := rect{X: cardWork.X + 40, Y: cardWork.Y + handleRoom, Width: fragW, Height: fragH}
		if f.placed != nil {
			cur = *f.placed
		} else {
			cur.Width, cur.Height = s.ownCardSize(f, cardWork)
		}
		w, h := cur.Width, cur.Height
		if s.frags.mode == "stack" || s.frags.mode == "group" {
			w, h = s.ownCardSize(f, cardWork)
		}
		nx, ny := cur.X, cur.Y
		switch strings.ToLower(strings.TrimSpace(anchor)) {
		case "left", "top-left":
			nx, ny = cardWork.X+16, cardWork.Y+handleRoom
		case "right", "top-right":
			nx, ny = cardWork.X+cardWork.Width-cardGap-w, cardWork.Y+handleRoom
		case "center":
			nx, ny = cardWork.X+(cardWork.Width-w)/2, cardWork.Y+(cardWork.Height-h)/2
		case "bottom-left":
			nx, ny = cardWork.X+16, cardWork.Y+cardWork.Height-dockRoom-h
		case "bottom-right":
			nx, ny = cardWork.X+cardWork.Width-cardGap-w, cardWork.Y+cardWork.Height-dockRoom-h
		}
		if x != nil {
			nx = *x
		}
		if y != nil {
			ny = *y
		}
		nx += dx
		ny += dy
		nx, ny = clampCardPos(cardWork, nx, ny, w, h)
		dst := rect{X: nx, Y: ny, Width: w, Height: h}

		st := s.settings.get()
		if st.Arrange == "group" {
			r := dst
			f.loose = &r
			f.placed = &r
		} else {
			if st.Arrange != "free" {
				s.switchToFreeKeepingOthers(f)
			}
			f.placed = &dst
		}

		if f.win != nil && s.panel != nil {
			if g, ok := f.prepareFrame(dst); ok {
				s.runGlides([]cardGlide{g})
			}
			f.win.ShowInactive()
			s.toLayer(f.win)
		}
		s.followCardHandle(f, dst)
		s.setInstWork(f.inst, "dragging", "header", false, 1100*time.Millisecond)
		s.invalidate()
		info = s.windowInfoOf(f, s.frags.z)
	})
	return info, nil
}

// ResizeCard visibly places the agent's lime pointer on a card's resize grip
// and resizes it smoothly just like a human dragging the corner.
func (s *Shell) ResizeCard(ctx context.Context, target string, width, height int) (mcpserver.WindowInfo, error) {
	var f *fragment
	var findErr error
	s.mainWait(func() {
		f = s.findTargetFragment(target)
		if f == nil {
			findErr = fmt.Errorf("card %q not found", target)
			return
		}
		if f.inBoard != "" {
			s.DetachBoardSlot(f.inBoard, f.id)
		}
		if f.parked() {
			s.focusCard(f)
		}
		f.stowed, f.autoStow = false, false
		s.frags.z++
		f.z = s.frags.z
		s.setInstWork(f.inst, "resizing", "resize", true, 1400*time.Millisecond)
		s.invalidate()
	})
	if findErr != nil {
		return mcpserver.WindowInfo{}, findErr
	}

	s.yieldOnFragment(ctx, f)
	if s.panel != nil {
		time.Sleep(220 * time.Millisecond)
	}

	var info mcpserver.WindowInfo
	s.mainWait(func() {
		work := s.cardArea().work
		if work.Width <= 0 || work.Height <= 0 {
			work = rect{X: 0, Y: 33, Width: 1440, Height: 867}
		}
		cur := rect{X: work.X + 40, Y: work.Y + handleRoom, Width: fragW, Height: fragH}
		if f.placed != nil {
			cur = *f.placed
		} else {
			cur.Width, cur.Height = s.ownCardSize(f, work)
		}
		nw, nh := cur.Width, cur.Height
		if width > 0 {
			nw = clamp(width, 260, max(260, work.Width-32))
		}
		if height > 0 {
			nh = clamp(height, 200, max(200, work.Height-handleRoom-dockRoom))
		}
		nx, ny := clampCardPos(work, cur.X, cur.Y, nw, nh)
		dst := rect{X: nx, Y: ny, Width: nw, Height: nh}

		sz := [2]int{nw, nh}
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
			r := dst
			f.loose = &r
			f.placed = &r
		} else {
			if st.Arrange != "free" {
				s.switchToFreeKeepingOthers(f)
			}
			f.placed = &dst
		}
		if f.win != nil && s.panel != nil {
			f.moving = true
			f.win.SetBounds(rect{X: dst.X - cardPad, Y: dst.Y - cardPad, Width: dst.Width + 2*cardPad, Height: dst.Height + 2*cardPad})
			f.moving = false
			f.win.ShowInactive()
			s.toLayer(f.win)
		}
		s.followCardHandle(f, dst)
		s.setInstWork(f.inst, "resizing", "resize", false, 1100*time.Millisecond)
		s.invalidate()
		info = s.windowInfoOf(f, s.frags.z)
	})
	return info, nil
}

// ArrangeDesktop drives real desktop layout, focus, grouping, stow/restore, and
// Blueprint Board operations through the Shell UI layer.
func (s *Shell) ArrangeDesktop(_ context.Context, action, target, group, boardID string) (string, error) {
	var msg string
	var err error
	s.mainWait(func() {
		switch strings.ToLower(strings.TrimSpace(action)) {
		case "tidy", "stack", "group", "free":
			a := strings.ToLower(strings.TrimSpace(action))
			s.setArrange(a)
			msg = "arranged desktop to " + a
		case "stow":
			s.stowAll()
			msg = fmt.Sprintf("stowed %d window(s)", s.stowedCount())
		case "restore":
			s.restoreAll()
			msg = "restored stowed windows"
		case "close_all":
			s.closeAllCards()
			msg = "closed all desktop cards"
		case "close", "close_card":
			f := s.findTargetFragment(target)
			if f == nil {
				err = fmt.Errorf("card %q not found", target)
				return
			}
			title := f.title()
			s.closeFragment(f, "agent")
			msg = "closed " + title
		case "stow_card":
			f := s.findTargetFragment(target)
			if f == nil {
				err = fmt.Errorf("card %q not found", target)
				return
			}
			s.stowPage(f)
			msg = "stowed " + f.title()
		case "focus":
			f := s.findTargetFragment(target)
			if f == nil {
				err = fmt.Errorf("card %q not found", target)
				return
			}
			s.focusCard(f)
			s.setInstWork(f.inst, "focusing", "header", false, 900*time.Millisecond)
			if f.win != nil {
				f.win.Show()
				f.win.Focus()
			}
			msg = "focused " + f.title()
		case "move_to_group":
			f := s.findTargetFragment(target)
			if f == nil {
				err = fmt.Errorf("card %q not found", target)
				return
			}
			gid := s.resolveGroupID(group)
			if gid == "" {
				err = fmt.Errorf("group %q not found (available: %s)", group, s.groupNames())
				return
			}
			s.moveToGroup(f, gid)
			msg = fmt.Sprintf("moved %s to group %s", f.title(), gid)
		case "restore_group_sizes":
			gid := s.resolveGroupID(group)
			if gid == "" {
				err = fmt.Errorf("group %q not found", group)
				return
			}
			s.restoreGroupSizes(gid)
			msg = "restored original sizes for group " + gid
		case "assemble_board":
			bid := strings.TrimSpace(boardID)
			focusID := ""
			if f := s.findTargetFragment(target); f != nil {
				focusID = f.id
				if bid == "" {
					if bp, _ := s.findBlueprint(f.id); bp != nil {
						bid = bp.ID
					}
				}
			}
			if bid == "" {
				bid = "system-console"
			}
			if s.blueprintByID(bid) == nil {
				err = fmt.Errorf("board blueprint %q not found", bid)
				return
			}
			s.AssembleBoardFocused(bid, focusID)
			msg = "assembled board " + bid
		case "split_board":
			s.SplitBoard()
			msg = "split board back into desktop cards"
		case "detach_board_slot":
			bid := strings.TrimSpace(boardID)
			if bid == "" {
				bid = s.board.activeID
			}
			if bid == "" || target == "" {
				err = fmt.Errorf("board_id and target fragment ID are required")
				return
			}
			f := s.DetachBoardSlot(bid, target)
			msg = "detached " + f.title()
		default:
			err = fmt.Errorf("unknown arrange action %q", action)
		}
	})
	return msg, err
}

func (s *Shell) resolveGroupID(q string) string {
	ql := strings.ToLower(strings.TrimSpace(q))
	if ql == "" {
		return ""
	}
	for _, g := range s.groups() {
		if strings.ToLower(g.ID) == ql || strings.ToLower(g.Name) == ql {
			return g.ID
		}
	}
	return ""
}

// ControlApp toggles real Agent Lite settings and views through UI setters.
func (s *Shell) ControlApp(_ context.Context, setting, value string) (string, error) {
	var msg string
	var err error
	k := strings.ToLower(strings.TrimSpace(setting))
	v := strings.ToLower(strings.TrimSpace(value))
	s.mainWait(func() {
		switch k {
		case "theme":
			if v == "soft" || v == "soft-dark" || v == "soft_dark" {
				v = theme.SkinSoftDark
			}
			if v != theme.SkinPaper && v != theme.SkinSoftDark && v != theme.SkinDark && v != theme.SkinGlass {
				err = fmt.Errorf("theme must be paper, softdark, dark, or glass")
				return
			}
			s.settings.update(func(x *Settings) { x.Theme = v })
			theme.SetSkin(v)
			s.syncAllWindowVibrancy()
			s.invalidate()
			msg = "theme switched to " + v
		case "mode":
			if v != ModeLite && v != ModePanel {
				err = fmt.Errorf("mode must be lite or panel")
				return
			}
			s.setMode(v == ModeLite)
			msg = "mode switched to " + v
		case "cards_layer":
			if v != "bottom" && v != "floating" {
				err = fmt.Errorf("cards_layer must be bottom or floating")
				return
			}
			s.settings.update(func(x *Settings) { x.CardsLayer = v })
			s.relayer()
			s.arrange()
			msg = "cards_layer set to " + v
		case "card_motion":
			if !slices.Contains(CardMotions, v) {
				err = fmt.Errorf("card_motion must be one of %v", CardMotions)
				return
			}
			s.setCardMotion(v)
			msg = "card_motion set to " + v
		case "make_room":
			on := v == "true" || v == "1" || v == "on"
			s.settings.update(func(x *Settings) { x.MakeRoom = on })
			s.arrange()
			msg = fmt.Sprintf("make_room set to %v", on)
		case "smart_suggest":
			on := v == "true" || v == "1" || v == "on"
			s.settings.update(func(x *Settings) { x.SmartSuggest = &on })
			if !on {
				s.clearSmartSuggestions(true)
			}
			msg = fmt.Sprintf("smart_suggest set to %v", on)
		case "language":
			if v != LangZH && v != LangEN {
				err = fmt.Errorf("language must be zh or en")
				return
			}
			s.setLanguage(v)
			if s.chat.sessionLang != "" && s.chat.sessionLang != v {
				msg = fmt.Sprintf("default language set to %s (current session stays %s)", v, s.chat.sessionLang)
			} else {
				msg = "default language set to " + v
			}
		case "panel":
			if v == "open" || v == "show" {
				s.showPanel("agent")
				msg = "opened chat panel"
			} else {
				s.hidePanel()
				msg = "closed chat panel"
			}
		case "sidecar":
			s.closeSidecar()
			msg = "closed sidecar"
		case "inline_html_widgets":
			on := v == "true" || v == "1" || v == "on"
			s.SetInlineHTMLWidgetsEnabled(on)
			msg = fmt.Sprintf("inline_html_widgets set to %v", on)
		case "widget_m0_probe":
			msg, err = s.runInlineWidgetM0ProbeCommand(value)
		default:
			err = fmt.Errorf("unknown app setting %q", setting)
		}
	})
	return msg, err
}

var (
	_ mcpserver.DesktopController = (*Shell)(nil)
	_ mcpserver.DesktopController = (*shellUI)(nil)
)

// Forward DesktopController through *shellUI (returned by Shell.UI()) so the
// MCP server's live UI bridge always sees the real desktop windows.
func (u *shellUI) DesktopSnapshot() mcpserver.DesktopSnapshot {
	return (*Shell)(u).DesktopSnapshot()
}
func (u *shellUI) MoveCard(ctx context.Context, target string, x, y *int, dx, dy int, anchor string) (mcpserver.WindowInfo, error) {
	return (*Shell)(u).MoveCard(ctx, target, x, y, dx, dy, anchor)
}
func (u *shellUI) ResizeCard(ctx context.Context, target string, width, height int) (mcpserver.WindowInfo, error) {
	return (*Shell)(u).ResizeCard(ctx, target, width, height)
}
func (u *shellUI) ArrangeDesktop(ctx context.Context, action, target, group, boardID string) (string, error) {
	return (*Shell)(u).ArrangeDesktop(ctx, action, target, group, boardID)
}
func (u *shellUI) ControlApp(ctx context.Context, setting, value string) (string, error) {
	return (*Shell)(u).ControlApp(ctx, setting, value)
}
