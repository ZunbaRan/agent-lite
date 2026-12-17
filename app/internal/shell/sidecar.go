package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/card"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// Paradigm B — Spatial Horizontal Master-Detail Sidecar (ROADMAP_V5 Phase 2).
//
// Independent mobile-sized personal app cards (Todos, Notes, Reminders) keep
// their compact list visible while clicking an item springs a linked detail
// card out horizontally beside the master card (to the right, or flipping to
// the left near the right screen edge). Selecting another row updates the
// sidecar in place; "Tear off" converts it into a standalone desktop card.

const (
	sidecarW   = 372
	sidecarH   = 540
	sidecarGap = 12
)

type sidecarState struct {
	master *fragment
	kind   string // "note" | "todo" | "reminder"
	itemID string
	onLeft bool // true when placed to the left of master near right screen edge
	win    *mygo.Window
	run    uint64

	// Manual drag-resize dimensions preserved while sidecar stays open.
	userW     int
	userH     int
	resizing  bool
	resizeGen uint64

	// Local edit drafts synced when switching items.
	draftTitle string
	draftBody  string
	draftErr   string
	fillFields map[string]string
	copied     bool

	// L2 plugin record sidecar state (l2view.go).
	l2Plugin     string
	l2Collection string
	l2Fields     []string
	l2Drafts     map[string]string
}

// SidecarOpen reports the currently linked master-detail item (empty if closed).
func (s *Shell) SidecarOpen() (kind, itemID string, onLeft bool) {
	if s.side.master == nil {
		return "", "", false
	}
	return s.side.kind, s.side.itemID, s.side.onLeft
}

// openSidecar opens or updates the horizontal detail card linked to master.
func (s *Shell) openSidecar(master *fragment, kind, itemID string) {
	if master == nil || itemID == "" {
		return
	}
	if s.side.master != nil && s.side.master.page.event != "" {
		s.side.master.page.event = ""
	}
	if kind == "calendar_event" && master.id == "calendar:view" && master.inBoard == "" {
		s.closeSidecar()
		master.page.event = itemID
		master.page.resumeEvent = ""
		master.page.scrollY = master.pageScroll().Y()
	}
	changed := s.side.master != master || s.side.kind != kind || s.side.itemID != itemID
	s.side.master = master
	s.side.kind = kind
	s.side.itemID = itemID
	s.side.copied = false
	s.side.draftErr = ""
	if changed {
		s.side.run++
		s.syncSidecarDrafts()
	}

	s.placeSidecar()
	s.invalidate()
}

// closeSidecar dismisses the sidecar and destroys its OS/GPU window.
func (s *Shell) closeSidecar() {
	if s.side.master == nil && s.side.win == nil {
		return
	}
	if f := s.side.master; f != nil && f.page.event != "" {
		f.page.event = ""
		f.pageScroll().ScrollTo(0, f.page.scrollY)
	}
	s.side.master = nil
	s.side.kind = ""
	s.side.itemID = ""
	s.side.draftTitle = ""
	s.side.draftBody = ""
	s.side.draftErr = ""
	s.side.fillFields = nil
	s.side.copied = false
	s.side.userW = 0
	s.side.userH = 0
	s.side.resizing = false
	if s.side.win != nil {
		w := s.side.win
		s.side.win = nil
		w.Hide()
		go mygo.RunOnMain(w.Destroy)
	}
	s.invalidate()
}

func (s *Shell) syncSidecarDrafts() {
	s.setStr("side:title", &s.side.draftTitle, "")
	s.setStr("side:body", &s.side.draftBody, "")
	switch s.side.kind {
	case "note":
		if n, ok := s.data.Notes.Get(s.side.itemID); ok {
			s.setStr("side:body", &s.side.draftBody, n.Text)
		}
	case "todo":
		if td, ok := s.data.Todos.Get(s.side.itemID); ok {
			s.setStr("side:title", &s.side.draftTitle, td.Title)
		}
	case "reminder":
		if r, ok := s.data.Reminders.Get(s.side.itemID); ok {
			s.setStr("side:title", &s.side.draftTitle, r.Text)
		}
	case "snippet_edit":
		if s.side.itemID != "new" {
			if sn, ok := s.data.Snippets.Get(s.side.itemID); ok {
				s.setStr("side:title", &s.side.draftTitle, sn.Title)
				s.setStr("side:body", &s.side.draftBody, sn.Text)
			}
		}
	case "snippet_fill":
		s.side.fillFields = map[string]string{}
		if sn, ok := s.data.Snippets.Get(s.side.itemID); ok {
			for _, name := range sn.Fields() {
				s.setStr("side:fld:"+name, nil, "")
			}
		}
	case "skill":
		if s.side.itemID == "new" {
			s.setStr("side:title", &s.side.draftTitle, "")
			s.setStr("side:body", &s.side.draftBody, "# My Skill\n\n- ")
		} else if s.skStore != nil {
			if list, err := s.skStore.List(); err == nil {
				for _, sk := range list {
					if sk.ID == s.side.itemID {
						s.setStr("side:title", &s.side.draftTitle, sk.Name)
						s.setStr("side:body", &s.side.draftBody, sk.Content)
						break
					}
				}
			}
		}
	}
}

// sidecarPlacement computes the horizontal sidecar frame beside masterRect,
// preferring the right side and flipping left when near the right screen edge.
func sidecarPlacement(masterRect, work rect) (pos rect, onLeft bool) {
	h := min(sidecarH, max(320, masterRect.Height))
	y := clamp(masterRect.Y, work.Y, work.Y+max(0, work.Height-h))
	rightX := masterRect.X + masterRect.Width + sidecarGap
	if rightX+sidecarW <= work.X+work.Width {
		return rect{X: rightX, Y: y, Width: sidecarW, Height: h}, false
	}
	leftX := masterRect.X - sidecarGap - sidecarW
	if leftX >= work.X {
		return rect{X: leftX, Y: y, Width: sidecarW, Height: h}, true
	}
	// Fallback: clamp inside work area on whichever side has more room.
	if masterRect.X-work.X > (work.X+work.Width)-(masterRect.X+masterRect.Width) {
		return rect{X: work.X, Y: y, Width: sidecarW, Height: h}, true
	}
	return rect{X: max(work.X, work.X+work.Width-sidecarW), Y: y, Width: sidecarW, Height: h}, false
}

// sidecarPlacementAvoiding chooses the side beside masterRect that avoids
// colliding with other visible sibling cards when possible, preferring right.
func sidecarPlacementAvoiding(masterRect, work rect, others []rect) (pos rect, onLeft bool) {
	h := min(sidecarH, max(320, masterRect.Height))
	y := clamp(masterRect.Y, work.Y, work.Y+max(0, work.Height-h))
	rightRect := rect{X: masterRect.X + masterRect.Width + sidecarGap, Y: y, Width: sidecarW, Height: h}
	leftRect := rect{X: masterRect.X - sidecarGap - sidecarW, Y: y, Width: sidecarW, Height: h}
	rightFits := rightRect.X+rightRect.Width <= work.X+work.Width
	leftFits := leftRect.X >= work.X
	overlapsAny := func(r rect) bool {
		for _, o := range others {
			if r.X < o.X+o.Width && r.X+r.Width > o.X && r.Y < o.Y+o.Height && r.Y+r.Height > o.Y {
				return true
			}
		}
		return false
	}
	if rightFits && !overlapsAny(rightRect) {
		return rightRect, false
	}
	if leftFits && !overlapsAny(leftRect) {
		return leftRect, true
	}
	return sidecarPlacement(masterRect, work)
}

func (s *Shell) placeSidecar() {
	if s.side.master == nil || s.side.master.page.event != "" {
		return
	}
	work := s.cardArea().work
	mr := rect{X: work.X + 20, Y: work.Y + 20, Width: fragW, Height: fragH}
	if s.side.master.placed != nil {
		mr = *s.side.master.placed
	}
	if s.panel != nil && s.side.master.win != nil {
		b := s.side.master.win.Bounds()
		mr = rect{X: b.X + cardPad, Y: b.Y + cardPad, Width: b.Width - 2*cardPad, Height: b.Height - 2*cardPad}
	} else if s.panel != nil && s.side.master.inBoard != "" && s.board.win != nil {
		b := s.board.win.Bounds()
		mr = rect{X: b.X + cardPad, Y: b.Y + cardPad, Width: b.Width - 2*cardPad, Height: b.Height - 2*cardPad}
	}
	var others []rect
	for _, f := range s.frags.open {
		if f == s.side.master || f.inBoard != "" || f.stowed {
			continue
		}
		if s.panel != nil && f.win != nil && f.win.IsVisible() {
			b := f.win.Bounds()
			others = append(others, rect{X: b.X + cardPad, Y: b.Y + cardPad, Width: b.Width - 2*cardPad, Height: b.Height - 2*cardPad})
		} else if f.placed != nil {
			others = append(others, *f.placed)
		}
	}
	if s.panel != nil && s.panel.IsVisible() {
		b := s.panel.Bounds()
		others = append(others, rect{X: b.X + panelPad, Y: b.Y + panelPad, Width: b.Width - 2*panelPad, Height: b.Height - 2*panelPad})
	}
	pos, onLeft := sidecarPlacementAvoiding(mr, work, others)
	if s.side.userW > 0 {
		pos.Width = clamp(s.side.userW, 300, max(360, work.Width-40))
	}
	if s.side.userH > 0 {
		pos.Height = clamp(s.side.userH, 320, max(360, work.Height-40))
	}
	s.side.onLeft = onLeft

	if s.panel == nil {
		return
	}
	if s.side.win == nil {
		s.side.win = mygo.NewWindow(mygo.WindowOptions{
			Title: "Detail", Panel: true, Hidden: true, Frameless: true, Transparent: true,
			DisableShadow: true, Width: pos.Width + 2*cardPad, Height: pos.Height + 2*cardPad, DisableResize: true,
			Content: ui.View(s.sidecarView),
		})
		s.side.win.OnClose(func(e *mygo.CloseEvent) {
			if s.quitting {
				return
			}
			e.PreventDefault()
			s.closeSidecar()
		})
		s.side.win.OnBlur(s.blurred)
	}
	s.side.win.SetPosition(pos.X-cardPad, pos.Y-cardPad)
	s.side.win.SetSize(pos.Width+2*cardPad, pos.Height+2*cardPad)
	s.side.win.Show()
	s.toLayer(s.side.win)
	s.invalidate()
}

// canTearOffSidecar reports whether the active sidecar kind and item can be
// detached into a standalone pinned desktop card (prevents dead Tear off clicks).
func (s *Shell) canTearOffSidecar() bool {
	if s.side.master == nil {
		return false
	}
	switch s.side.kind {
	case "note":
		_, ok := s.data.Notes.Get(s.side.itemID)
		return ok
	case "todo":
		_, ok := s.data.Todos.Get(s.side.itemID)
		return ok
	case "reminder":
		_, ok := s.data.Reminders.Get(s.side.itemID)
		return ok
	case "l2":
		return s.l2SidecarTearOffCard() != nil
	case "snippet_edit", "snippet_fill":
		if s.side.itemID == "" || s.side.itemID == "new" {
			return false
		}
		_, ok := s.data.Snippets.Get(s.side.itemID)
		return ok
	case "inbox_item":
		if s.data.Inbox == nil {
			return false
		}
		_, ok := s.data.Inbox.Get(s.side.itemID)
		return ok
	case "calendar_event":
		if s.data.Calendar == nil {
			return false
		}
		_, ok := s.data.Calendar.Get(s.side.itemID)
		return ok
	default:
		return false
	}
}

// tearOffSidecar detaches the active sidecar item into a standalone pinned desktop card.
func (s *Shell) tearOffSidecar() *fragment {
	if s.side.master == nil {
		return nil
	}
	var cd *card.Card
	switch s.side.kind {
	case "note":
		if n, ok := s.data.Notes.Get(s.side.itemID); ok {
			cd = &card.Card{
				Title: n.Title(),
				Tone:  "sun",
				Blocks: []card.Block{
					{Type: "markdown", Text: n.Text},
				},
				Actions: []card.Action{
					{ID: "copy", Label: "Copy", Kind: "copy", Value: n.Text},
				},
			}
		}
	case "todo":
		if td, ok := s.data.Todos.Get(s.side.itemID); ok {
			meta, _ := todoMeta(td, s.data.Now())
			status := "Open"
			if td.Done {
				status = "Done"
			}
			cd = &card.Card{
				Title: td.Title,
				Tone:  "tomato",
				Blocks: []card.Block{
					{Type: "kv", Pairs: [][2]string{{"Status", status}, {"Due", meta}}},
				},
			}
		}
	case "reminder":
		if r, ok := s.data.Reminders.Get(s.side.itemID); ok {
			cd = &card.Card{
				Title: r.Text,
				Tone:  "blue",
				Blocks: []card.Block{
					{Type: "kv", Pairs: [][2]string{{"When", apps.DayLabel(r.At, true, s.data.Now())}}},
				},
			}
		}
	case "l2":
		cd = s.l2SidecarTearOffCard()
	case "snippet_edit", "snippet_fill":
		if sn, ok := s.data.Snippets.Get(s.side.itemID); ok {
			cd = &card.Card{
				Title:   sn.Title,
				Tone:    "rose",
				Blocks:  []card.Block{{Type: "markdown", Text: sn.Text}},
				Actions: []card.Action{{ID: "copy", Label: "Copy", Kind: "copy", Value: sn.Text}},
			}
		}
	case "inbox_item":
		if s.data.Inbox != nil {
			if it, ok := s.data.Inbox.Get(s.side.itemID); ok {
				var md strings.Builder
				if it.Source != "" {
					md.WriteString("*" + it.Source + "*\n\n")
				}
				md.WriteString(it.Body)
				if strings.TrimSpace(it.ReplyBody) != "" {
					md.WriteString("\n\n---\n\n**我的助理已回复**\n\n" + it.ReplyBody)
				}
				if strings.TrimSpace(it.Resolution) != "" {
					md.WriteString("\n\n> " + it.Resolution)
				}
				cd = &card.Card{
					Title:  it.Title,
					Tone:   "teal",
					Blocks: []card.Block{{Type: "markdown", Text: md.String()}},
				}
			}
		}
	case "calendar_event":
		if s.data.Calendar != nil {
			if ev, ok := s.data.Calendar.Get(s.side.itemID); ok {
				cd = &card.Card{
					Title: ev.Title,
					Tone:  "iris",
					Blocks: []card.Block{{
						Type: "kv",
						Pairs: [][2]string{
							{"Time", fmt.Sprintf("%s → %s", ev.StartAt.Format("2006-01-02 15:04"), ev.EndAt.Format("15:04"))},
							{"Category", ev.Category},
						},
					}},
				}
			}
		}
	}
	if cd == nil {
		return nil
	}
	s.closeSidecar()
	return s.pinCard(cd)
}

func (s *Shell) sidecarView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))
	ui.Shortcut(0, ui.KeyEscape, func() { s.closeSidecar() })

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			if s.side.master == nil {
				return
			}
			pad := float32(0)
			if s.panel != nil {
				pad = cardPad
			}
			seed := s.side.master.seed()

			ui.Box().Key("swrap").Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(pad)).Children(func() {
				from := style.Transform{X: -20, Scale: 0.95}
				if s.side.onLeft {
					from = style.Transform{X: 20, Scale: 0.95}
				}
				box := ui.Column().Key("scard").Style(style.Width(style.Fill), style.Height(style.Fill), style.Radius(22), style.Background(theme.SurfaceLowest), style.Overflow(style.Clip), style.BorderWidth(1), style.BorderColor(theme.Outline), style.Shadow(theme.Elev3))
				s.enter(box, fmt.Sprintf("sc:%d", s.side.run), from, style.Transform{}, curve(curveSpring, 420))
				box.Children(func() {
					// V6 M3 Expressive pure-paper sidecar header (zero organic wash):
					// inherits the master App's Seed via its 4-leaf Clover badge.
					ui.Row().Key("sh").Style(style.Padding(10, 12), style.Gap(8), style.Align(style.Center), style.Background(style.Transparent)).DragWindow().Children(func() {
						kit.CloverGlyph("sclover", seed, s.side.master.glyph(), 28)
						ui.Text(s.side.master.title()+" › Detail").Style(style.Font(theme.Display), style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						if s.canTearOffSidecar() {
							mini("tear", "Tear off").OnClick(func() {
								s.tearOffSidecar()
							})
						}
						iconBtn("sclose", "Close detail", iconClose, iconStyle{size: 24, fg: theme.Ink3, hover: theme.Paper2, turn: 90, iconPx: 12}).OnClick(func() {
							s.closeSidecar()
						})
					})
					ui.Box().Style(style.Height(1), style.Background(theme.Line))

					ui.Column().Key("sb").Style(style.Grow(1), style.MinHeight(0), style.Padding(13), style.Gap(10)).Children(func() {
						switch s.side.kind {
						case "note":
							s.sidecarNoteBody()
						case "todo":
							s.sidecarTodoBody()
						case "reminder":
							s.sidecarReminderBody()
						case "snippet_edit":
							s.sidecarSnippetEditBody()
						case "snippet_fill":
							s.sidecarSnippetFillBody()
						case "skill":
							s.sidecarSkillBody()
						case "calendar_event":
							s.sidecarCalendarEventBody()
						case "inbox_item":
							s.sidecarInboxBody()
						case "a2a_peer":
							s.sidecarA2APeerBody()
						case "l2":
							s.sidecarL2Body()
						}
					})
					s.sidecarResizeGrip()
				})
			})
		})
	})
}

func (s *Shell) sidecarResizeGrip() {
	var startCursor mygo.Point
	var startX, startY, startW, startH int
	g := ui.Box().Key("side-resize").Style(
		style.Position(style.Absolute), style.Right(0), style.Bottom(0),
		style.Width(26), style.Height(26), style.Padding(0, 4, 4, 0),
		style.Cursor(style.CursorResizeNWSE),
		style.Opacity(0.7), style.Hover(style.Opacity(1)), style.Pressed(style.Opacity(1)),
	).Label(s.tr("调整详情卡片大小", "Resize detail card")).Role(ui.RoleButton)
	g.OnPointer(func(ev ui.PointerEvent) {
		if s.side.win == nil || s.panel == nil {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			s.side.resizing = true
			b := s.side.win.Bounds()
			startX, startY, startW, startH = b.X, b.Y, b.Width, b.Height
			startCursor = mygo.Screen.CursorScreenPoint()
		case ui.PointerMove:
			if !s.side.resizing {
				return
			}
			p := mygo.Screen.CursorScreenPoint()
			nw := max(300+2*cardPad, startW+(p.X-startCursor.X))
			nh := max(320+2*cardPad, startH+(p.Y-startCursor.Y))
			b := s.side.win.Bounds()
			if nw != b.Width || nh != b.Height {
				s.side.resizeGen++
				gen := s.side.resizeGen
				s.side.userW = nw - 2*cardPad
				s.side.userH = nh - 2*cardPad
				next := rect{X: startX, Y: startY, Width: nw, Height: nh}
				go mygo.RunOnMain(func() {
					if s.side.win == nil || s.side.resizeGen != gen || s.quitting {
						return
					}
					s.side.win.SetBounds(next)
				})
			}
		case ui.PointerRelease, ui.PointerCancel:
			s.side.resizing = false
		}
	})
	g.Children(func() {
		ui.Icon(iconGrow).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin, 0, 0, style.AutoMargin))
	})
}

func (s *Shell) sidecarNoteBody() {
	n, ok := s.data.Notes.Get(s.side.itemID)
	if !ok {
		emptyState("This note was deleted.")
		return
	}
	now := s.data.Now()
	ui.Text(n.Title()).Style(style.Font(theme.Display), style.FontSize(17), style.FontWeight(600), style.LetterSpacing(-0.3))
	fine(apps.DayLabel(n.Created, true, now))
	bodySig := s.strSig("side:body", &s.side.draftBody)
	field(s.bindArea("side:body", &s.side.draftBody, nil).Placeholder("Note text…").Key("nb").Label("Note body")).Style(style.Grow(1))
	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		dirty := func() bool {
			v := strings.TrimSpace(bodySig.Get())
			return v != strings.TrimSpace(n.Text) && v != ""
		}
		btnEl("Save", btnPrimary, true).Disabled(func() bool { return !dirty() }).OnClick(func() {
			if updated, err := s.data.Notes.Update(n.ID, bodySig.Peek()); err == nil {
				s.setStr("side:body", &s.side.draftBody, updated.Text)
				s.action(s.side.master, "note:item:updated", fmt.Sprintf("user updated note %q", updated.Title()))
				s.toast("Saved note")
			}
		})
		cpLbl := "Copy"
		if s.side.copied {
			cpLbl = "Copied"
		}
		btnEl(cpLbl, btnPlain, true).OnClick(func() {
			s.copyText(n.Text)
			s.side.copied = true
			s.invalidate()
		})
		ui.Spacer()
		btnEl("Delete", btnGhost, true).OnClick(func() {
			if _, undo, err := s.data.Notes.Delete([]string{n.ID}); err == nil {
				s.action(s.side.master, "note:item:deleted", fmt.Sprintf("user deleted note %q", n.Title()))
				s.side.master.cardToast("Note deleted", undo)
				s.closeSidecar()
			}
		})
	})
}

func (s *Shell) sidecarTodoBody() {
	td, ok := s.data.Todos.Get(s.side.itemID)
	if !ok {
		emptyState("This todo was deleted.")
		return
	}
	now := s.data.Now()
	meta, od := todoMeta(td, now)
	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		if td.Done {
			statusPill("Done", theme.OkBg, theme.OkFg)
		} else if od {
			statusPill(meta, theme.ErrBg, theme.ErrFg)
		} else {
			statusPill(meta, theme.RunBg, theme.RunFg)
		}
		ui.Spacer()
		toggleLbl := "Mark done"
		if td.Done {
			toggleLbl = "Reopen"
		}
		mini("tdog", toggleLbl).OnClick(func() {
			if _, _, err := s.data.Todos.SetDone([]string{td.ID}, !td.Done); err == nil {
				s.action(s.side.master, "todo:item:updated", fmt.Sprintf("user toggled todo %q", td.Title))
			}
		})
	})
	lab("Title")
	titleSig := s.strSig("side:title", &s.side.draftTitle)
	saveTitle := func() {
		title := strings.TrimSpace(titleSig.Peek())
		if title == "" || title == td.Title {
			return
		}
		if _, _, err := s.data.Todos.Update([]string{td.ID}, apps.Update{Title: &title}); err == nil {
			s.action(s.side.master, "todo:item:updated", fmt.Sprintf("user renamed todo to %q", title))
			s.toast("Updated todo")
		}
	}
	field(s.bindInput("side:title", &s.side.draftTitle, nil).OnSubmit(saveTitle).Key("tdtitle").Label("Todo title"))
	btnEl("Save title", btnPrimary, true).Disabled(func() bool {
		t := strings.TrimSpace(titleSig.Get())
		return t == "" || t == td.Title
	}).OnClick(saveTitle)
	lab("Quick schedule")
	ui.Row().Style(style.Gap(6)).Children(func() {
		mini("d-today", "Today").OnClick(func() {
			t := now
			_, _, _ = s.data.Todos.Update([]string{td.ID}, apps.Update{Due: &t})
			s.invalidate()
		})
		mini("d-tmw", "Tomorrow").OnClick(func() {
			t := now.AddDate(0, 0, 1)
			_, _, _ = s.data.Todos.Update([]string{td.ID}, apps.Update{Due: &t})
			s.invalidate()
		})
		mini("d-clr", "No due").OnClick(func() {
			_, _, _ = s.data.Todos.Update([]string{td.ID}, apps.Update{ClearDue: true})
			s.invalidate()
		})
	})
	ui.Spacer()
	ui.Row().Style(style.Justify(style.End)).Children(func() {
		btnEl("Delete", btnGhost, true).OnClick(func() {
			if _, undo, err := s.data.Todos.Delete([]string{td.ID}); err == nil {
				s.action(s.side.master, "todo:item:deleted", fmt.Sprintf("user deleted todo %q", td.Title))
				s.side.master.cardToast("Deleted "+apps.Shorten(td.Title, 30), undo)
				s.closeSidecar()
			}
		})
	})
}

func (s *Shell) sidecarReminderBody() {
	r, ok := s.data.Reminders.Get(s.side.itemID)
	if !ok {
		emptyState("This reminder was cancelled.")
		return
	}
	now := s.data.Now()
	ui.Text(r.Text).Style(style.Font(theme.Display), style.FontSize(17), style.FontWeight(600), style.LetterSpacing(-0.3))
	statusPill(apps.DayLabel(r.At, true, now), theme.RunBg, theme.RunFg).Style(style.AlignSelf(style.Start))
	lab("Snooze")
	ui.Row().Style(style.Gap(6)).Children(func() {
		mini("s10", "+10 min").OnClick(func() {
			s.data.Reminders.Snooze(r.ID, 10*time.Minute)
			s.toast("Snoozed 10 min")
		})
		mini("s30", "+30 min").OnClick(func() {
			s.data.Reminders.Snooze(r.ID, 30*time.Minute)
			s.toast("Snoozed 30 min")
		})
		mini("s60", "+1 hour").OnClick(func() {
			s.data.Reminders.Snooze(r.ID, time.Hour)
			s.toast("Snoozed 1 hour")
		})
	})
	ui.Spacer()
	ui.Row().Style(style.Justify(style.End)).Children(func() {
		btnEl("Cancel reminder", btnGhost, true).OnClick(func() {
			if _, undo, err := s.data.Reminders.Cancel([]string{r.ID}); err == nil {
				s.action(s.side.master, "reminder:item:cancelled", fmt.Sprintf("user cancelled reminder %q", r.Text))
				s.side.master.cardToast("Reminder cancelled", undo)
				s.closeSidecar()
			}
		})
	})
}

func (s *Shell) sidecarSnippetEditBody() {
	isNew := s.side.itemID == "new"
	label := s.tr("新建常用片段", "New snippet")
	if !isNew {
		label = s.tr("编辑常用片段", "Edit snippet")
	}
	ui.Text(label).Style(style.Font(theme.Display), style.FontSize(16), style.FontWeight(600))
	titleSig := s.strSig("side:title", &s.side.draftTitle)
	bodySig := s.strSig("side:body", &s.side.draftBody)
	field(s.bindInput("side:title", &s.side.draftTitle, nil).Placeholder(s.tr("标题，例如：收货地址", "Title, as Home address")).Key("snt").Label("Title"))
	field(s.bindArea("side:body", &s.side.draftBody, nil).Placeholder(s.tr("正文内容，可用 {变量名} 表示需要填空的位置", "Text. Use {name} for parts that change.")).Key("snb").Label("Text")).Style(style.Grow(1))
	ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
		btnEl(s.tr("取消", "Cancel"), btnGhost, true).Key("sn-cancel").OnClick(func() {
			s.closeSidecar()
		})
		btnEl(s.tr("保存", "Save"), btnPrimary, true).Key("sn-save").Disabled(func() bool { return strings.TrimSpace(bodySig.Get()) == "" }).OnClick(func() {
			var err error
			if isNew {
				_, err = s.data.Snippets.Add(titleSig.Peek(), bodySig.Peek())
			} else {
				_, err = s.data.Snippets.Edit(s.side.itemID, titleSig.Peek(), bodySig.Peek())
			}
			if err == nil {
				s.action(s.side.master, "snippet:item:saved", fmt.Sprintf("user saved snippet %q", titleSig.Peek()))
				s.toast(s.tr("已保存片段", "Saved snippet"))
				s.closeSidecar()
			}
		})
	})
}

func (s *Shell) sidecarSnippetFillBody() {
	sn, ok := s.data.Snippets.Get(s.side.itemID)
	if !ok {
		emptyState(s.tr("该片段已删除。", "This snippet was deleted."))
		return
	}
	if s.side.fillFields == nil {
		s.side.fillFields = map[string]string{}
	}
	ui.Text(sn.Title).Style(style.Font(theme.Display), style.FontSize(16), style.FontWeight(600))
	fields := sn.Fields()
	fieldSigs := make([]*ui.Signal[string], len(fields))
	for i, name := range fields {
		name := name
		sig := s.strSig("side:fld:"+name, nil)
		fieldSigs[i] = sig
		in := ui.TextInput(sig).Placeholder(name)
		in.OnChange(func() {
			s.side.fillFields[name] = sig.Peek()
		})
		in.Key("fld-" + name).Label(name).Style(fieldStyle())
	}
	ui.Text(func() string {
		vals := make(map[string]string, len(fields))
		for i, name := range fields {
			vals[name] = fieldSigs[i].Get()
		}
		return sn.Fill(vals)
	}).Style(style.LineHeight(1.55), style.Background(theme.Paper2), style.Radius(12), style.Padding(10, 12), style.BorderWidth(1), style.BorderColor(theme.Line))
	ui.Spacer()
	ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
		btnEl(s.tr("取消", "Cancel"), btnGhost, true).Key("sn-fill-cancel").OnClick(func() {
			s.closeSidecar()
		})
		btnEl("Copy", btnPrimary, true).Key("sn-fill-copy").OnClick(func() {
			vals := make(map[string]string, len(fields))
			for i, name := range fields {
				vals[name] = fieldSigs[i].Peek()
			}
			s.copyText(sn.Fill(vals))
			s.data.Snippets.Used(sn.ID)
			if s.side.master != nil {
				s.side.master.cardToast(s.tr("已复制", "Copied"), nil)
			}
			s.closeSidecar()
		})
	})
}

func (s *Shell) sidecarSkillBody() {
	isNew := s.side.itemID == "new"
	var cur *sysmgr.Skill
	if !isNew && s.skStore != nil {
		if list, err := s.skStore.List(); err == nil {
			for i := range list {
				if list[i].ID == s.side.itemID {
					cur = &list[i]
					break
				}
			}
		}
	}
	readOnly := cur != nil && cur.Builtin
	title := s.tr("新建技能", "New skill")
	if cur != nil {
		title = cur.Name
	}
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(title).Style(style.Font(theme.Display), style.FontSize(15), style.FontWeight(600), style.Grow(1), style.SingleLine(true))
		if cur != nil && !cur.Builtin {
			iconButton("delsk", "Delete skill", "✕").OnClick(func() {
				if err := s.skStore.Delete(cur.ID); err != nil {
					s.side.draftErr = err.Error()
					s.invalidate()
				} else {
					s.closeSidecar()
					s.reloadAgentAsync("Deleted skill " + cur.Name)
				}
			})
		}
	})
	if s.side.draftErr != "" {
		ui.Text(s.side.draftErr).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.TomatoD))
	}
	if readOnly {
		ui.ScrollView().Key("sk-ro").Style(style.Grow(1)).Children(func() {
			ui.Column().Style(style.Gap(8), style.Padding(10), style.Radius(13), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
				statusPill(s.tr("内置技能 · 始终生效", "Built-in · always active"), theme.OkBg, theme.OkFg).Style(style.AlignSelf(style.Start))
				ui.Text(cur.Content).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.5)).Selectable()
			})
		})
		return
	}
	idSig := s.strSig("side:title", &s.side.draftTitle)
	bodySig := s.strSig("side:body", &s.side.draftBody)
	if isNew {
		field(s.bindInput("side:title", &s.side.draftTitle, nil).Placeholder("Skill name, e.g. weekly-report").Key("skid").Label("Skill name"))
	}
	field(s.bindArea("side:body", &s.side.draftBody, nil).Placeholder("Write instructions in Markdown (SKILL.md)…").Key("skbody").Label("Skill instructions")).Style(style.Grow(1))
	ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
		btnEl("Save skill", btnPrimary, true).Disabled(func() bool {
			id := s.side.itemID
			if isNew {
				id = idSig.Get()
			}
			return strings.TrimSpace(id) == "" || strings.TrimSpace(bodySig.Get()) == ""
		}).OnClick(func() {
			id := s.side.itemID
			if isNew {
				id = idSig.Peek()
			}
			saved, err := s.skStore.Save(id, bodySig.Peek())
			if err != nil {
				s.side.draftErr = err.Error()
				s.invalidate()
			} else {
				s.closeSidecar()
				s.reloadAgentAsync("Saved skill " + saved.Name)
			}
		})
	})
}

func (s *Shell) sidecarCalendarEventBody() {
	if s.data.Calendar == nil {
		return
	}
	ev, ok := s.data.Calendar.Get(s.side.itemID)
	if !ok {
		emptyState(s.tr("该日程已删除。", "This event was deleted."))
		return
	}
	now := s.data.Now()
	seed := theme.Seed(ev.Seed)
	ui.Text(ev.Title).Style(style.Font(theme.Display), style.FontSize(17), style.FontWeight(600), style.LetterSpacing(-0.3))
	timeStr := fmt.Sprintf("%s → %s", ev.StartAt.Format("2006-01-02 15:04"), ev.EndAt.Format("15:04"))
	if ev.AllDay || ev.EndAt.Sub(ev.StartAt) >= 20*time.Hour {
		timeStr = fmt.Sprintf("%s → %s", ev.StartAt.Format("2006-01-02"), ev.EndAt.Format("2006-01-02"))
	}
	statusPill(timeStr, seed.Container, seed.Primary).Style(style.AlignSelf(style.Start))
	if ev.ProjectID != "" {
		fine(s.tr("所属项目：", "Project: ") + "#" + ev.ProjectID)
	}
	if ev.Location != "" {
		fine(s.tr("地点：", "Location: ") + ev.Location)
	}
	if ev.Notes != "" {
		ui.Text(ev.Notes).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.LineHeight(1.45))
	}
	lab(s.tr("联动事项", "Linked items"))
	ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
		mini("sce-todo", s.tr("+ 关联待办", "+ Todo")).OnClick(func() {
			st := ev.StartAt
			if added, _, err := s.data.Todos.Add(apps.NewTodo{Title: s.tr("准备：", "Prep: ") + ev.Title, Due: &st, DueTime: !ev.AllDay}); err == nil && len(added) > 0 {
				_ = s.data.Calendar.LinkTodo(ev.ID, added[0].ID)
				s.toast(s.tr("已生成关联待办", "Created linked todo"))
				s.invalidate()
			}
		})
		mini("sce-rem", s.tr("+ 15分前提醒", "+ Alert")).OnClick(func() {
			at := ev.StartAt.Add(-15 * time.Minute)
			if at.Before(now) {
				at = now.Add(5 * time.Minute)
			}
			if rem, _, err := s.data.Reminders.SetLinked(ev.Title, at, ev.ProjectID, "", ev.ID); err == nil {
				_ = s.data.Calendar.LinkReminder(ev.ID, rem.ID)
				s.toast(s.tr("已创建关联提醒：", "Linked reminder: ") + rem.At.Format("01-02 15:04"))
				s.invalidate()
			}
		})
		mini("sce-gantt", s.tr("甘特图 ↗", "Gantt ↗")).OnClick(func() {
			if f := s.side.master; f != nil {
				f.visit("calendar:gantt")
			}
		})
	})
	ui.Spacer()
	ui.Row().Style(style.Justify(style.End)).Children(func() {
		btnEl(s.tr("删除日程", "Delete event"), btnGhost, true).OnClick(func() {
			_, _ = s.data.Calendar.Delete([]string{ev.ID})
			s.closeSidecar()
			s.invalidate()
		})
	})
}
