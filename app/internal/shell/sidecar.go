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
	sidecarW   = 332
	sidecarH   = 410
	sidecarGap = 12
)

type sidecarState struct {
	master *fragment
	kind   string // "note" | "todo" | "reminder"
	itemID string
	onLeft bool // true when placed to the left of master near right screen edge
	win    *mygo.Window
	run    uint64

	// Local edit drafts synced when switching items.
	draftTitle string
	draftBody  string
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
	if s.board.activeID != "" && master.inBoard != "" {
		// Inside a board, detach or ignore separate floating sidecar.
		return
	}
	changed := s.side.master != master || s.side.kind != kind || s.side.itemID != itemID
	s.side.master = master
	s.side.kind = kind
	s.side.itemID = itemID
	s.side.copied = false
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
	s.side.master = nil
	s.side.kind = ""
	s.side.itemID = ""
	s.side.draftTitle = ""
	s.side.draftBody = ""
	s.side.copied = false
	if s.side.win != nil {
		w := s.side.win
		s.side.win = nil
		w.Hide()
		mygo.RunOnMain(w.Destroy)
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
	if s.side.master == nil {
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
				box := ui.Column().Key("scard").Style(style.Width(style.Fill), style.Height(style.Fill), style.Radius(22), style.Background(theme.Paper), style.Overflow(style.ClipY), style.BorderWidth(1.5), style.BorderColor(seed.Primary.Alpha(0.38)), style.Shadow(style.BoxShadow{X: 0, Y: 16, Blur: 32, Spread: -12, Color: style.RGBA(0, 0, 0, 0.36)}))
				s.enter(box, fmt.Sprintf("sc:%d", s.side.run), from, style.Transform{}, curve(curveSpring, 420))
				box.Children(func() {
					// V6 M3 Expressive pure-paper sidecar header (zero organic wash):
					// inherits the master App's Seed via its 4-leaf Clover badge.
					ui.Row().Key("sh").Style(style.Padding(10, 12), style.Gap(8), style.Align(style.Center), style.Background(style.Transparent)).Children(func() {
						kit.CloverGlyph("sclover", seed, s.side.master.glyph(), 28)
						ui.Text(s.side.master.title()+" › Detail").Style(style.Font(theme.Display), style.FontSize(13), style.FontWeight(750), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						mini("tear", "Tear off").OnClick(func() {
							s.tearOffSidecar()
						})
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
						case "l2":
							s.sidecarL2Body()
						}
					})
				})
			})
		})
	})
}

func (s *Shell) sidecarNoteBody() {
	n, ok := s.data.Notes.Get(s.side.itemID)
	if !ok {
		emptyState("This note was deleted.")
		return
	}
	now := s.data.Now()
	ui.Text(n.Title()).Style(style.Font(theme.Display), style.FontSize(17), style.FontWeight(800), style.LetterSpacing(-0.3))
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
	ui.Text(r.Text).Style(style.Font(theme.Display), style.FontSize(17), style.FontWeight(800), style.LetterSpacing(-0.3))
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
