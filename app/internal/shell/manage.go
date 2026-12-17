package shell

import (
	"fmt"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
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
	s.recordRecentApp("windows")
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

func (s *Shell) manageView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))
	ui.Shortcut(0, ui.KeyEscape, s.closeManage)
	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		sheet := ui.Column().Key("mgr").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGBA(18, 16, 24, 0.9)), style.Padding(46, 26, 26, 26), style.Gap(16))
		s.enter(sheet, "m:open", poseMgrIn, style.Transform{}, curve(curveOut, 450))
		sheet.Children(func() {
			ui.Row().Key("mgr-h").Style(style.Gap(16), style.Align(style.End)).Children(func() {
				ui.Text("Windows").Style(style.Font(theme.Display), style.FontSize(32), style.FontWeight(600), style.LetterSpacing(-1), style.LineHeight(1), style.TextColor(theme.White))
				ui.Text("Drag cards between groups. A group hides, focuses and tidies as one. Rename a group by typing in its name.").
					Style(style.FontSize(11.5), style.TextColor(style.Hex("#C9C4D2")), style.Grow(1))
				b := btnEl("Done", btnPrimary, false).Style(style.Background(theme.Sun), style.TextColor(theme.PureInk))
				b.OnClick(func() {
					s.closeManage()
				})
			})
			ui.ScrollView().Key("lanes").Style(style.Grow(1)).Children(func() {
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					groups := s.groups()
					n := len(groups) + 1 // and the new lane
					ui.Column().Style(style.Gap(14)).Children(func() {
						for r := 0; r*3 < n; r++ {
							ui.Row().Key(r).Style(style.Gap(14), style.Align(style.Stretch)).Children(func() {
								for i := r * 3; i < min(n, r*3+3); i++ {
									if i < len(groups) {
										s.lane(groups[i], i)
									} else {
										s.newLane(i)
									}
								}
								for i := n; i < r*3+3; i++ {
									ui.Box().Key(fmt.Sprint("pad", i)).Style(style.Grow(1), style.Basis(0))
								}
							})
						}
					})
				})
			})
		})
	})
}

// lane is one group: its name, its actions, its cards.
func (s *Shell) lane(g cardGroup, i int) {
	var cards []*fragment
	for _, f := range s.frags.open {
		if !f.parked() && s.groupOf(f) == g.ID {
			cards = append(cards, f)
		}
	}
	hidden := s.groupHidden(g.ID)
	over := ui.NewSignal(false)
	l := ui.Column().Key(g.ID).Style(
		style.Grow(1), style.Basis(0), style.MinWidth(0), style.MinHeight(170),
		style.Background(theme.Paper), style.Radius(20), style.Padding(12), style.Gap(10),
		style.Dynamic(func() style.Attr {
			if over.Get() {
				return style.Of(style.BorderWidth(3), style.BorderColor(g.Tone.Fill), style.Scale(1.02))
			}
			return style.Attr{}
		}),
	).Label("Group " + g.Name)
	l.OnDrop(func(inst string, _ ui.Point) {
		over.Set(false)
		if f := s.frags.byInst(inst); f != nil && s.groupOf(f) != g.ID {
			s.moveToGroup(f, g.ID)
			s.usage.log("manage_move", nil)
		}
		s.mg.dragging = ""
	})
	l.OnDragOver(func(_ string, in bool) {
		over.Set(in)
	})
	if hidden {
		l.Style(style.Opacity(0.72))
	}
	s.enter(l, fmt.Sprint("m:lane:", g.ID), poseDealIn, style.Transform{}, stagger(curve(curveSpring, 550), 0, 50*time.Millisecond, i))
	l.Children(func() {
		ui.Row().Key("h").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Width(12), style.Height(12), style.Radius(4), style.Background(g.Tone.Fill))
			name, ok := s.mg.names[g.ID]
			if !ok {
				name = g.Name
			}
			sig := s.strSig("mg:"+g.ID, &name)
			ui.TextInput(sig).Key("name").Label("Group name").OnChange(func() {
				v := sig.Peek()
				if s.mg.names == nil {
					s.mg.names = map[string]string{}
				}
				s.mg.names[g.ID] = v
				if v != "" {
					s.renameGroup(g.ID, v)
				}
			}).Style(
				style.Font(theme.Display), style.FontSize(16), style.FontWeight(600),
				style.Padding(2, 4), style.Radius(6), style.Background(style.Transparent),
				style.Focused(style.Background(theme.Paper2)),
				style.BorderWidth(0), style.BorderColor(style.Transparent),
				style.Grow(1), style.MinWidth(0),
			)
			ui.Text(fmt.Sprint(len(cards))).Style(style.Font(mono), style.FontSize(11), style.Background(theme.Paper2), style.Radius(999), style.Padding(1, 8), style.MinWidth(12), style.TextAlign(style.Center))
		})
		if len(cards) > 0 || hidden {
			ui.Row().Key("acts").Style(style.Gap(4), style.Wrap(true)).Children(func() {
				label := "Hide"
				if hidden {
					label = "Show"
				}
				mini("hide", label).OnClick(func() {
					s.setGroupHidden(g.ID, !hidden)
				})
				if len(cards) > 0 {
					mini("focus", "Focus").OnClick(func() {
						s.closeManage()
						s.focusGroup(g.ID)
					})
					mini("orig", "Original size").OnClick(func() {
						s.closeManage()
						s.restoreGroupSizes(g.ID)
					})
					mini("close", "Close all").OnClick(func() {
						for _, f := range cards {
							s.closeFragment(f, "manage")
						}
					})
				}
			})
		}
		ui.Column().Key("cards").Style(style.Gap(8)).Children(func() {
			if len(cards) == 0 {
				ui.Text("Drop windows here").Key("empty").Style(style.FontSize(12), style.TextColor(theme.Ink3), style.TextAlign(style.Center), style.Padding(16), style.Radius(12), style.BorderWidth(2), style.BorderColor(theme.Line), style.BorderStyle(style.Dashed))
			}
			for r := 0; r*2 < len(cards); r++ {
				ui.Row().Key(r).Style(style.Gap(8)).Children(func() {
					for k := r * 2; k < min(len(cards), r*2+2); k++ {
						s.miniCard(cards[k], k)
					}
					if r*2+1 >= len(cards) {
						ui.Box().Key("pad").Style(style.Grow(1), style.Basis(0))
					}
				})
			}
		})
		if g.ID == "agent" && len(cards) > 0 {
			ui.Row().Key("wiring").Style(style.Gap(5), style.Wrap(true), style.Align(style.Center)).Children(func() {
				lab("Wiring")
				ui.Text("trace → list → detail → diff").Style(style.Font(mono), style.FontSize(10.5), style.Background(style.Hex("#E3F8F4")), style.TextColor(style.Hex("#0B5E55")), style.Radius(6), style.Padding(2, 6))
			})
		}
	})
}

// miniCard is a card in a lane: its header, its id and three gray lines.
// Drag it to another lane; click it to bring it forward.
func (s *Shell) miniCard(f *fragment, i int) {
	tone := f.tone()
	m := ui.Column().Key(f.inst).Style(
		style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2), style.Radius(12),
		style.Background(theme.White), style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Overflow(style.ClipY), style.Padding(0, 0, 8, 0), style.Cursor(style.CursorGrab),
		style.Hover(
			style.Y(-3), style.Rotate(-1.2),
			style.Shadow(style.BoxShadow{X: 0, Y: 12, Blur: 20, Spread: -12, Color: style.RGBA(0, 0, 0, 0.4)}),
		),
	).Label(f.title()).Role(ui.RoleButton).Drag(f.inst)
	m.OnDragging(func(d bool) {
		if d {
			s.mg.dragging = f.inst
		} else if s.mg.dragging == f.inst {
			s.mg.dragging = ""
		}
	})
	s.enter(m, "m:card:"+f.inst, poseDealIn, style.Transform{}, stagger(curve(curveSpring, 500), 0, 40*time.Millisecond, i))
	m.Children(func() {
		ui.Text(f.title()).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(tone.On), style.Background(tone.Fill), style.Padding(6, 8), style.SingleLine(true))
		ui.Text(f.sub()).Style(style.Font(mono), style.FontSize(10), style.TextColor(theme.Ink3), style.Padding(4, 8, 0, 8), style.SingleLine(true))
		ui.Column().Style(style.Gap(4), style.Padding(4, 8, 0, 8)).Children(func() {
			for k, w := range []float32{100, 70, 45} {
				ui.Box().Key(k).Style(style.Height(5), style.Radius(3), style.Background(theme.Paper2), style.Width(style.Percent(w)))
			}
		})
	}).OnClick(func() {
		s.closeManage()
		s.focusCard(f)
	})
}

// newLane makes a group: drop a card on it, or click it.
func (s *Shell) newLane(i int) {
	over := ui.NewSignal(false)
	l := ui.Column().Key("newlane").Style(
		style.Grow(1), style.Basis(0), style.MinHeight(170), style.Radius(20),
		style.BorderWidth(2), style.BorderColor(style.RGBA(255, 255, 255, 0.3)), style.BorderStyle(style.Dashed),
		style.Justify(style.Center), style.Align(style.Center), style.Gap(4), style.Cursor(style.CursorPointer),
		style.Dynamic(func() style.Attr {
			if over.Get() {
				return style.Of(style.BorderWidth(2), style.BorderColor(theme.White), style.Background(style.RGBA(255, 255, 255, 0.06)))
			}
			return style.Attr{}
		}),
	).Label("New group").Role(ui.RoleButton)
	l.OnDrop(func(inst string, _ ui.Point) {
		over.Set(false)
		if f := s.frags.byInst(inst); f != nil {
			s.moveToGroup(f, s.addGroup())
		}
		s.mg.dragging = ""
	})
	l.OnDragOver(func(_ string, in bool) {
		over.Set(in)
	})
	s.enter(l, "m:newlane", poseDealIn, style.Transform{}, stagger(curve(curveSpring, 550), 0, 50*time.Millisecond, i))
	l.Children(func() {
		ui.Text("+ New group").Style(style.FontWeight(600), style.TextColor(theme.White))
		ui.Text("Drop a window here").Style(style.FontSize(11.5), style.TextColor(style.Hex("#C9C4D2")))
	}).OnClick(func() {
		s.addGroup()
	})
}

// focusCard brings a card forward: its group shows, it leaves the shelf.
func (s *Shell) focusCard(f *fragment) {
	s.ensurePageWindow(f)
	if f.parked() {
		f.linkFrom(f.pane().current)
		s.selectPage(f)
	}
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
