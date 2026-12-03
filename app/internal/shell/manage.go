package shell

import (
	"fmt"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// Manage (PROTOTYPE_V2 §4): a sheet over the desktop with one lane per
// group. Drag a card to another lane to move it there, or onto "+ New
// group". A lane hides, focuses or closes its group; typing in its name
// renames it.

type manageState struct {
	open     bool   // tests: the sheet is up
	dragging string // the card being dragged
	names    map[string]string
}

func (s *Shell) manageOpen() bool {
	if s.panel == nil {
		return s.mg.open
	}
	return s.manage != nil && s.manage.IsVisible()
}

func (s *Shell) openManage() {
	s.mg.open = true
	s.mg.names = map[string]string{}
	s.usage.log("manage_open", nil)
	if s.panel == nil {
		return
	}
	if s.manage == nil {
		s.manage = mygo.NewWindow(mygo.WindowOptions{
			Title: "Agent Lite Windows", Panel: true, Hidden: true, Frameless: true, Transparent: true,
			DisableShadow: true, DisableResize: true, Width: 1200, Height: 800, Content: ui.View(s.manageView),
		})
		s.manage.OnClose(func(e *mygo.CloseEvent) {
			if s.quitting {
				return
			}
			e.PreventDefault()
			s.closeManage()
		})
	}
	w := s.cardArea().work
	s.manage.SetBounds(w)
	s.replay("m:")
	s.manage.Show()
	s.manage.SetAlwaysOnTop(true)
	s.updateDock()
}

func (s *Shell) closeManage() {
	s.mg.open, s.mg.dragging = false, ""
	if s.manage != nil {
		// Destroy the full-screen overlay shell immediately to return its
		// ~45 MB Metal IOSurface to macOS; all group & card state stays intact.
		w := s.manage
		s.manage = nil
		w.Destroy()
	}
	s.updateDock()
}

func (s *Shell) manageView(c *ui.Context) {
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	c.OnShortcut(0, ui.KeyEscape, s.closeManage)
	sheet := ui.Column(c.Key("mgr")).Fill().Background(ui.RGBA(18, 16, 24, 0.9)).Padding(46, 26, 26, 26).Gap(16)
	s.enter(c, sheet, "m:open", poseMgrIn, ui.Pose{}, curve(curveOut, 450))
	sheet.Children(func() {
		ui.Row(c.Key("mgr-h")).Gap(16).AlignItems(ui.End).Children(func() {
			ui.Text(c, "Windows").Font(theme.Display).FontSize(32).FontWeight(800).LetterSpacing(-1).LineHeight(1).TextColor(theme.White)
			ui.Text(c, "Drag cards between groups. A group hides, focuses and tidies as one. Rename a group by typing in its name.").
				FontSize(11.5).TextColor(ui.Hex("#C9C4D2")).Grow(1)
			b := btnEl(c, "Done", btnPrimary, false).Background(theme.Sun).TextColor(theme.Ink)
			if b.Clicked() {
				s.closeManage()
			}
		})
		groups := s.groups()
		n := len(groups) + 1 // and the new lane
		ui.Scroll(c.Key("lanes")).Grow(1).Children(func() {
			ui.Column(c).Gap(14).Children(func() {
				for r := 0; r*3 < n; r++ {
					ui.Row(c.Key(r)).Gap(14).AlignItems(ui.Stretch).Children(func() {
						for i := r * 3; i < min(n, r*3+3); i++ {
							if i < len(groups) {
								s.lane(c, groups[i], i)
							} else {
								s.newLane(c, i)
							}
						}
						for i := n; i < r*3+3; i++ {
							ui.Box(c.Key(fmt.Sprint("pad", i))).Grow(1).Basis(0)
						}
					})
				}
			})
		})
	})
}

// lane is one group: its name, its actions, its cards.
func (s *Shell) lane(c *ui.Context, g cardGroup, i int) {
	var cards []*fragment
	for _, f := range s.frags.open {
		if s.groupOf(f) == g.ID {
			cards = append(cards, f)
		}
	}
	hidden := s.groupHidden(g.ID)
	l := ui.Column(c.Key(g.ID)).Grow(1).Basis(0).MinWidth(0).MinHeight(170).Background(theme.Paper).Radius(20).Padding(12).Gap(10).
		Label("Group " + g.Name)
	if inst, ok := ui.Drop[string](l); ok {
		if f := s.frags.byInst(inst); f != nil && s.groupOf(f) != g.ID {
			s.moveToGroup(f, g.ID)
			s.usage.log("manage_move", nil)
		}
		s.mg.dragging = ""
	}
	to := ui.Pose{}
	if s.mg.dragging != "" && l.Hovered() {
		l.Border(3, g.Tone.Fill)
		to = ui.Pose{Scale: 1.02}
	}
	if hidden {
		l.Opacity(0.72)
	}
	s.enter(c, l, fmt.Sprint("m:lane:", g.ID), poseDealIn, to, stagger(curve(curveSpring, 550), 0, 50*time.Millisecond, i))
	l.Children(func() {
		ui.Row(c.Key("h")).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Size(12, 12).Radius(4).Background(g.Tone.Fill)
			name, ok := s.mg.names[g.ID]
			if !ok {
				name = g.Name
			}
			in := ui.TextInput(c.Key("name"), &name).Label("Group name").Font(theme.Display).FontSize(16).FontWeight(800).
				Padding(2, 4).Radius(6).Background(ui.Transparent).Border(0, ui.Transparent).Grow(1).MinWidth(0)
			if in.Focused() {
				in.Background(theme.Paper2)
			}
			if in.Changed() {
				if s.mg.names == nil {
					s.mg.names = map[string]string{}
				}
				s.mg.names[g.ID] = name
				if name != "" {
					s.renameGroup(g.ID, name)
				}
			}
			ui.Text(c, fmt.Sprint(len(cards))).Font(mono).FontSize(11).Background(theme.Paper2).Radius(999).Padding(1, 8).MinWidth(12).TextAlign(ui.Center)
		})
		ui.Row(c.Key("acts")).Gap(4).Wrap().Children(func() {
			label := "Hide"
			if hidden {
				label = "Show"
			}
			if mini(c, "hide", label) {
				s.setGroupHidden(g.ID, !hidden)
			}
			if mini(c, "focus", "Focus") {
				s.focusGroup(g.ID)
			}
			if len(cards) > 0 && mini(c, "orig", "Original size") {
				s.closeManage()
				s.restoreGroupSizes(g.ID)
			}
			if mini(c, "close", "Close all") {
				for _, f := range cards {
					s.closeFragment(f, "manage")
				}
			}
		})
		ui.Column(c.Key("cards")).Gap(8).Children(func() {
			if len(cards) == 0 {
				ui.Text(c.Key("empty"), "Drop windows here").FontSize(12).TextColor(theme.Ink3).TextAlign(ui.Center).
					Padding(16).Radius(12).Border(2, theme.Line).BorderStyle(ui.BorderDashed)
			}
			for r := 0; r*2 < len(cards); r++ {
				ui.Row(c.Key(r)).Gap(8).Children(func() {
					for k := r * 2; k < min(len(cards), r*2+2); k++ {
						s.miniCard(c, cards[k], k)
					}
					if r*2+1 >= len(cards) {
						ui.Box(c.Key("pad")).Grow(1).Basis(0)
					}
				})
			}
		})
		if g.ID == "agent" && len(cards) > 0 {
			ui.Row(c.Key("wiring")).Gap(5).Wrap().AlignItems(ui.Center).Children(func() {
				lab(c, "Wiring")
				ui.Text(c, "trace → list → detail → diff").Font(mono).FontSize(10.5).Background(ui.Hex("#E3F8F4")).TextColor(ui.Hex("#0B5E55")).Radius(6).Padding(2, 6)
			})
		}
	})
}

// miniCard is a card in a lane: its header, its id and three gray lines.
// Drag it to another lane; click it to bring it forward.
func (s *Shell) miniCard(c *ui.Context, f *fragment, i int) {
	tone := f.tone()
	m := ui.Column(c.Key(f.inst)).Grow(1).Basis(0).MinWidth(0).Gap(2).Radius(12).Background(theme.White).Border(1, theme.Line).ClipX().ClipY().
		Padding(0, 0, 8, 0).Cursor(ui.CursorGrab).Label(f.title()).Role(ui.RoleButton).Drag(f.inst)
	if m.Dragging() {
		s.mg.dragging = f.inst
	}
	to := ui.Pose{}
	if m.Hovered() {
		to = ui.Pose{Y: -3, Rotate: -1.2}
		m.Shadow(0, 12, 20, -12, ui.RGBA(0, 0, 0, 0.4))
	}
	s.enter(c, m, "m:card:"+f.inst, poseDealIn, to, stagger(curve(curveSpring, 500), 0, 40*time.Millisecond, i))
	if m.Children(func() {
		ui.Text(c, f.title()).FontSize(12).FontWeight(700).TextColor(tone.On).Background(tone.Fill).Padding(6, 8).SingleLine()
		ui.Text(c, f.sub()).Font(mono).FontSize(10).TextColor(theme.Ink3).Padding(4, 8, 0, 8).SingleLine()
		ui.Column(c).Gap(4).Padding(4, 8, 0, 8).Children(func() {
			for k, w := range []float32{100, 70, 45} {
				ui.Box(c.Key(k)).Height(5).Radius(3).Background(theme.Paper2).WidthPercent(w)
			}
		})
	}).Clicked() {
		s.closeManage()
		s.focusCard(f)
	}
}

// newLane makes a group: drop a card on it, or click it.
func (s *Shell) newLane(c *ui.Context, i int) {
	l := ui.Column(c.Key("newlane")).Grow(1).Basis(0).MinHeight(170).Radius(20).Border(2, ui.RGBA(255, 255, 255, 0.3)).BorderStyle(ui.BorderDashed).
		Justify(ui.Center).AlignItems(ui.Center).Gap(4).Cursor(ui.CursorPointer).Label("New group").Role(ui.RoleButton)
	if inst, ok := ui.Drop[string](l); ok {
		if f := s.frags.byInst(inst); f != nil {
			s.moveToGroup(f, s.addGroup())
		}
		s.mg.dragging = ""
	}
	if s.mg.dragging != "" && l.Hovered() {
		l.Border(2, theme.White).Background(ui.RGBA(255, 255, 255, 0.06))
	}
	s.enter(c, l, "m:newlane", poseDealIn, ui.Pose{}, stagger(curve(curveSpring, 550), 0, 50*time.Millisecond, i))
	if l.Children(func() {
		ui.Text(c, "+ New group").FontWeight(700).TextColor(theme.White)
		ui.Text(c, "Drop a window here").FontSize(11.5).TextColor(ui.Hex("#C9C4D2"))
	}).Clicked() {
		s.addGroup()
	}
}

// focusCard brings a card forward: its group shows, it leaves the shelf.
func (s *Shell) focusCard(f *fragment) {
	if g := s.groupOf(f); s.groupHidden(g) {
		s.setGroupHidden(g, false)
	}
	if f.stowed || f.autoStow {
		s.restoreCard(f)
		return
	}
	s.frags.z++
	f.z = s.frags.z
	s.arrange()
	if f.win != nil {
		f.win.Show()
		s.toLayer(f.win)
	}
}
