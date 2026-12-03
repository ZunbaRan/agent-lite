package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// The cards' bodies, as the prototype's (.tabs, .trow, .ck, .nrow, .mini,
// .crow, .setrow). Timers, the clipboard, snippets and Today are not in
// the prototype; they use the same parts.

var todoFilters = []apps.Filter{apps.FilterToday, apps.FilterOpen, apps.FilterDone}

var clipFilterIDs = []string{"all", "text", "link", "image", "file", "pinned"}
var clipFilterNames = []string{"All", "Text", "Links", "Images", "Files", "Pinned"}

func clipFilter(i int) apps.ClipFilter {
	if i < 0 || i >= len(clipFilterIDs) {
		return apps.ClipAll
	}
	return apps.ClipFilter(clipFilterIDs[i])
}

func muted(c *ui.Context, s string) ui.Element {
	return ui.Text(c, s).FontSize(12).TextColor(theme.Ink3)
}

// section is a heading inside a card (.lab).
func section(c *ui.Context, s string) {
	lab(c, s).Margin(6, 0, 0, 0)
}

// iconButton is a small round button with a text glyph, for row actions.
func iconButton(c *ui.Context, key any, label, glyph string) bool {
	return roundButton(c, key, label, glyph, 28, theme.Ink3, theme.White)
}

func emptyState(c *ui.Context, s string) {
	fine(c, s).Padding(12, 0)
}

// trow is the prototype's .trow: a row that deals in and shades on hover.
func (f *fragment) trow(c *ui.Context, key string, i int) ui.Element {
	r := ui.Row(c.Key(key)).Gap(10).Padding(8).Radius(12).AlignItems(ui.Center)
	if r.Hovered() {
		r.Background(theme.Paper2)
	}
	f.s.enter(c, r, fmt.Sprintf("f:%s:row:%s", f.inst, key), poseDealIn, ui.Pose{}, stagger(curve(curveSpring, 500), 0, 40*time.Millisecond, min(i, 5)))
	return r
}

// checkbox is a V6 M3 Expressive morphing checkbox: rounded square when open,
// full circle tinted in the card's Seed Primary when checked.
func (f *fragment) checkbox(c *ui.Context, key string, label string, on bool) bool {
	seed := f.seed()
	rad := float32(7)
	if on {
		rad = 11
	}
	b := ui.Box(c.Key(key)).Size(22, 22).Radius(rad).Border(2, seed.Primary.Alpha(0.6)).Background(theme.Elevated).Label(label).
		Role(ui.RoleCheckBox).Checked(on).Cursor(ui.CursorPointer).Focusable()
	pose := ui.Pose{}
	switch {
	case b.Pressed():
		pose = ui.Pose{Scale: 0.78}
	case b.Hovered():
		pose = ui.Pose{Scale: 1.06}
	}
	if on {
		b.Background(seed.Primary).Border(2, seed.Primary)
	}
	b.TransformOrigin(0.5, 0.5).AnimatePose(pose, curve(curveSpring, 450))
	return b.Children(func() {
		if on {
			ck := ui.Box(c.Key("tick")).Margin(ui.Auto)
			f.s.enter(c, ck, "f:"+f.inst+":ck:"+key, ui.Pose{Scale: 0.6}, ui.Pose{}, curve(curveSpring, 500))
			ck.Children(func() { ui.Icon(c, iconTick).FontSize(11).TextColor(seed.OnPrimary) })
			// burst: a ring that grows and fades
			ring := ui.Box(c.Key("burst")).Absolute().Left(-8).Top(-8).Size(34, 34).Radius(17).Border(2, seed.Primary).PassThrough()
			k := ring.Keyframes("burst", []ui.Keyframe{{Value: 0.7}, {At: 500 * time.Millisecond, Value: 1.5, Ease: curveOut}})
			o := ring.Keyframes("bursto", []ui.Keyframe{{Value: 1}, {At: 500 * time.Millisecond, Value: 0, Ease: curveOut}})
			ring.Scale(k, k).Opacity(o)
		}
	}).Clicked()
}

// trash is the row's delete button: hidden until the row is hovered.
func trash(c *ui.Context, key, label string, show bool) bool {
	b := ui.Box(c.Key(key)).Size(28, 28).Radius(14).Label(label).Tooltip(label).Cursor(ui.CursorPointer)
	fg := theme.Ink3
	if b.Hovered() {
		b.Background(theme.White)
		fg = theme.TomatoD
	}
	pose := ui.Pose{Scale: 0.5, Rotate: -30, Fade: 1}
	if show {
		pose = ui.Pose{}
	}
	b.AnimatePose(pose, curve(curveSpring, 450))
	return b.Children(func() {
		ui.Icon(c, iconTrash).FontSize(14).TextColor(fg).Margin(ui.Auto)
	}).Clicked() && show
}

// input is a .txt field; it notes when the user types in the card, so the
// agent yields.
func (f *fragment) input(c *ui.Context, key string, v *string, placeholder, label string) ui.Element {
	in := field(ui.TextInput(c.Key(key), v).Placeholder(placeholder).Label(label))
	if in.Changed() {
		f.typedAt = time.Now()
	}
	return in
}

// ---------- catalog ("Everything") ----------

func (f *fragment) catalog(c *ui.Context) {
	s := f.s
	iris := theme.Seed(theme.SeedIris)

	// Count total capabilities and apps for the Hero overview strip.
	totalCaps := 0
	for _, cp := range s.reg.All() {
		if len(cp.Needs) == 0 {
			totalCaps++
		}
	}
	totalApps := 0
	if s.plugins != nil {
		totalApps = len(s.plugins.All())
	}

	// V6 Hero Overview Strip + 1-click Guided Demo CTA.
	ui.Row(c.Key("cat-hero")).Padding(10, 12).Gap(10).Radius(16).Background(iris.Container).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, fmt.Sprintf("%d 项能力 · %d 个桌面应用", totalCaps, totalApps)).Font(theme.Display).FontSize(13).FontWeight(800).TextColor(iris.OnContainer).SingleLine()
			ui.Text(c, "点任意能力立即运行，或一键看 10 秒互动演示").FontSize(11).TextColor(iris.OnContainer).Opacity(0.82).SingleLine()
		})
		demoBtn := ui.Row(c.Key("cat-demo")).Padding(6, 12).Radius(999).Background(iris.Primary).Gap(5).AlignItems(ui.Center).
			Cursor(ui.CursorPointer).Role(ui.RoleButton).Label("互动演示")
		if demoBtn.Hovered() {
			demoBtn.Opacity(0.9)
		}
		if demoBtn.Children(func() {
			ui.Icon(c, iconSpark).FontSize(11).TextColor(iris.OnPrimary)
			ui.Text(c, "互动演示").FontSize(11.5).FontWeight(750).TextColor(iris.OnPrimary).NoWrap()
		}).Clicked() {
			s.startGuidedDemo()
		}
	})

	// M3 Expressive ConnectedGroup filter tabs (All / Apps / Actions).
	tabsSeed(c, "cat-tabs", iris, &f.filter, "全部", "打开应用", "让 Agent 执行")

	f.input(c, "q", &f.query, "Search what I can do", "Search capabilities")

	// Quick Live Showcase pills when browsing unfiltered.
	if strings.TrimSpace(f.query) == "" && f.filter == 0 {
		ui.Row(c.Key("cat-quick")).Gap(6).Children(func() {
			quickDemo := func(key, title, sub string, seedName string, fn func()) {
				sd := theme.Seed(seedName)
				tile := ui.Column(c.Key(key)).Grow(1).Basis(0).MinWidth(0).Padding(8, 9).Gap(3).
					Radius(14).Background(theme.Paper2).Border(1, theme.Line).Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(title)
				if tile.Hovered() {
					tile.Background(iris.Container).Border(1, iris.Primary.Alpha(0.3))
				}
				if tile.Children(func() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						kit.CloverIcon(c, "ico", sd, iconSpark, 20)
						ui.Text(c, title).FontSize(11.5).FontWeight(750).TextColor(theme.Ink).SingleLine()
					})
					ui.Text(c, sub).FontSize(10).TextColor(theme.Ink3).SingleLine()
				}).Clicked() {
					fn()
				}
			}
			quickDemo("q-desk", "工作台", "铺开 3 张卡片", theme.SeedTeal, s.demoWorkspace)
			quickDemo("q-chart", "交互图表", "图表+滑块演示", theme.SeedIris, s.demoInteractiveCard)
			quickDemo("q-l2", "造个 App", "一句话建应用", theme.SeedMoss, s.demoBuildL2App)
		})
	}

	type catGroup struct {
		app  string
		name string
		seed string
	}
	groups := []catGroup{
		{"today", "Today", theme.SeedTeal},
		{"todo", "Todos", theme.SeedTerracotta},
		{"note", "Notes", theme.SeedOchre},
		{"reminder", "Reminders", theme.SeedIris},
		{"timer", "Focus Timer", theme.SeedTerracotta},
		{"clip", "Clipboard", theme.SeedRose},
		{"snippet", "Snippets", theme.SeedRose},
		{"text", "Writing & Quick Tools", theme.SeedMoss},
		{"builtin", "Agent Lite System", theme.SeedSlate},
	}
	// Also append any custom L2 apps dynamically so self-built apps appear in Everything.
	if s.plugins != nil {
		for _, p := range s.plugins.All() {
			if p.Builtin {
				continue
			}
			sd := p.Manifest.Tone
			if sd == "" {
				sd = theme.SeedMoss
			}
			groups = append(groups, catGroup{app: p.Manifest.ID, name: p.Manifest.Name, seed: sd})
		}
	}

	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Gap(6).Padding(2, 0, 6, 0).Children(func() {
			shown := 0
			for _, g := range groups {
				var caps []capability.Capability
				for _, cp := range s.reg.All() {
					if cp.App != g.app || len(cp.Needs) > 0 {
						continue
					}
					if f.filter == 1 && cp.Kind != capability.Open {
						continue
					}
					if f.filter == 2 && cp.Kind != capability.Ask {
						continue
					}
					if !apps.Matches(cp.Label+" "+cp.When+" "+g.name, f.query) {
						continue
					}
					caps = append(caps, cp)
				}
				if len(caps) == 0 {
					continue
				}
				shown += len(caps)
				gSeed := theme.Seed(g.seed)
				ui.Row(c.Key("g"+g.app)).Gap(7).AlignItems(ui.Center).Margin(6, 0, 2, 0).Children(func() {
					ui.Box(c).Size(8, 8).Radius(4).Background(gSeed.Primary)
					lab(c, g.name)
					ui.Spacer(c)
					ui.Text(c, fmt.Sprint(len(caps))).Font(mono).FontSize(10).FontWeight(700).TextColor(theme.Ink3)
				})
				for _, cp := range caps {
					cp := cp
					r := ui.Row(c.Key(cp.ID)).Gap(10).Padding(8, 10).Radius(14).Background(theme.Paper2).
						Border(1, theme.Line).AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(cp.Label).Role(ui.RoleButton)
					to := ui.Pose{}
					// V6 Option B: hover stays locked to host Iris seed; only 26px left Clover shows App Seed.
					if r.Hovered() {
						r.Background(iris.Container).Border(1, iris.Primary.Alpha(0.28))
						to = ui.Pose{X: 3}
					}
					r.AnimatePose(to, curve(curveSpring, 450))
					if r.Children(func() {
						icon, kind := iconWindow, "Open"
						badgeBg, badgeFg := theme.Paper, theme.Ink2
						if cp.Kind == capability.Ask {
							icon, kind = iconSpark, "Ask"
							badgeBg, badgeFg = iris.Container, iris.OnContainer
						}
						kit.CloverIcon(c, "ico", gSeed, icon, 26)
						ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
							ui.Text(c, cp.Label).FontSize(13).FontWeight(650).TextColor(theme.Ink).SingleLine()
							if strings.TrimSpace(cp.When) != "" {
								ui.Text(c, cp.When).FontSize(10.5).TextColor(theme.Ink3).SingleLine()
							}
						})
						ui.Box(c.Key("tag")).Padding(2, 8).Radius(999).Background(badgeBg).Children(func() {
							ui.Text(c, kind).FontSize(10).FontWeight(700).TextColor(badgeFg).NoWrap()
						})
					}).Clicked() {
						ch, err := s.reg.Chip(cp.ID, "", nil, "catalog")
						if err == nil {
							s.runChip(ch)
						}
					}
				}
			}
			if shown == 0 {
				emptyState(c, "没有找到匹配的能力。")
			}
		})
	})
}

// ---------- todos ----------

func (f *fragment) todos(c *ui.Context) {
	s := f.s
	now := s.data.Now()
	labels := []string{
		fmt.Sprintf("Today %d", len(s.data.Todos.List(apps.FilterToday))),
		fmt.Sprintf("Open %d", len(s.data.Todos.List(apps.FilterOpen))),
		fmt.Sprintf("Done %d", len(s.data.Todos.List(apps.FilterDone))),
	}
	if tabsSeed(c, "tabs", theme.Seed(theme.SeedTerracotta), &f.filter, labels...) {
		f.params["filter"] = string(todoFilters[f.filter])
	}
	in := f.input(c, "add", &f.draft, "Add a todo, press Enter", "Add a todo")
	if in.Submitted() && strings.TrimSpace(f.draft) != "" {
		n := apps.NewTodo{Title: f.draft}
		if p, ok := apps.ParseDate(f.draft, now); ok && p.Rest != "" {
			at := p.At
			n.Title, n.Due, n.DueTime = p.Rest, &at, p.HasTime
		}
		if added, _, err := s.data.Todos.Add(n); err == nil {
			s.action(f, "todo:item:added", fmt.Sprintf("user added todo %q", added[0].Title))
		}
		f.draft = ""
	}
	list := s.data.Todos.List(todoFilters[f.filter])
	ui.Scroll(c.Key("rows")).Grow(1).Children(func() {
		ui.Column(c).Gap(2).Children(func() {
			if len(list) == 0 {
				emptyState(c, "Nothing here.")
			}
			for i, td := range list {
				f.todoRow(c, td, i, now)
			}
		})
	})
}

// todoMeta is the line under a todo: Overdue, Today, Done…
func todoMeta(td apps.Todo, now time.Time) (string, bool) {
	switch {
	case td.Done:
		return "Done", false
	case td.Overdue(now):
		return "Overdue · " + td.DueLabel(now), true
	case td.Due == nil:
		return "Later", false
	}
	l := td.DueLabel(now)
	return strings.ToUpper(l[:1]) + l[1:], false
}

func (f *fragment) todoRow(c *ui.Context, td apps.Todo, i int, now time.Time) {
	s := f.s
	r := f.trow(c, td.ID, i)
	fx := f.rowFxStyle(c, r, td.ID)
	selected := s.side.master == f && s.side.kind == "todo" && s.side.itemID == td.ID
	if selected {
		r.Background(theme.Elevated).Border(1.5, theme.Tomato)
	}
	hov := r.Hovered()
	r.Children(func() {
		if f.checkbox(c, "ck"+td.ID, "Done: "+td.Title, td.Done) {
			done := !td.Done
			if _, undo, err := s.data.Todos.SetDone([]string{td.ID}, done); err == nil {
				verb := "completed"
				if !done {
					verb = "reopened"
				}
				s.action(f, "todo:item:"+verb, fmt.Sprintf("user %s todo %q", verb, td.Title))
				if done {
					f.cardToast("Done: "+apps.Shorten(td.Title, 30), undo)
				}
			}
		}
		body := ui.Column(c.Key("b"+td.ID)).Grow(1).MinWidth(0).Cursor(ui.CursorPointer).Label(td.Title)
		if body.Children(func() {
			ui.Row(c).AlignItems(ui.Center).Children(func() {
				txt := ui.Text(c, td.Title).Shrink(1)
				if td.Done {
					txt.TextColor(theme.Ink3).Strikethrough().DecorationColor(theme.Ink3).DecorationThickness(1.5)
				}
				typingCaret(c, fx)
			})
			meta, od := todoMeta(td, now)
			m := ui.Text(c, meta).FontSize(11).TextColor(theme.Ink3)
			if od {
				m.TextColor(theme.TomatoD).FontWeight(700)
			}
		}).Clicked() {
			s.openSidecar(f, "todo", td.ID)
		}
		if trash(c, "del"+td.ID, "Delete "+td.Title, hov) {
			if _, undo, err := s.data.Todos.Delete([]string{td.ID}); err == nil {
				s.action(f, "todo:item:deleted", fmt.Sprintf("user deleted todo %q", td.Title))
				f.cardToast("Deleted "+apps.Shorten(td.Title, 30), undo)
			}
		}
	})
}

// ---------- notes ----------

func (f *fragment) notes(c *ui.Context) {
	s := f.s
	now := s.data.Now()
	f.input(c, "q", &f.query, "Search notes", "Search notes")
	in := f.input(c, "add", &f.draft, "Quick note, press Enter", "New note")
	if in.Submitted() && strings.TrimSpace(f.draft) != "" {
		if n, _, err := s.data.Notes.Add(f.draft, nil); err == nil {
			s.action(f, "note:item:added", fmt.Sprintf("user saved note %q", n.Title()))
		}
		f.draft = ""
	}
	list := s.data.Notes.Recent(f.query, 0)
	ui.Scroll(c.Key("rows")).Grow(1).Children(func() {
		ui.Column(c).Gap(2).Children(func() {
			if len(list) == 0 {
				msg := "No notes yet."
				if f.query != "" {
					msg = "No notes match."
				}
				emptyState(c, msg)
			}
			for i, n := range list {
				n := n
				selected := s.side.master == f && s.side.kind == "note" && s.side.itemID == n.ID
				r := ui.Column(c.Key(n.ID)).Gap(2).Padding(8, 10).Margin(0, -6).Radius(12).Cursor(ui.CursorPointer).Label(n.Title()).Role(ui.RoleButton)
				fx := f.rowFxStyle(c, r, n.ID)
				to := ui.Pose{}
				if selected {
					r.Background(theme.Elevated).Border(1.5, theme.Sun)
				} else if r.Hovered() {
					r.Background(theme.Paper2)
					to = ui.Pose{X: 4, Rotate: -0.5}
				}
				f.s.enter(c, r, "f:"+f.inst+":row:"+n.ID, poseDealIn, to, stagger(curve(curveSpring, 500), 0, 40*time.Millisecond, min(i, 5)))
				if r.Children(func() {
					ui.Text(c, n.Title()).FontWeight(700).SingleLine()
					ui.Row(c).AlignItems(ui.Center).Children(func() {
						rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(n.Text), n.Title()))
						ui.Text(c, apps.DayLabel(n.Created, false, now)+" · "+strings.Join(strings.Fields(rest), " ")).FontSize(12).TextColor(theme.Ink3).SingleLine().Shrink(1)
						typingCaret(c, fx)
					})
				}).Clicked() {
					s.openSidecar(f, "note", n.ID)
					s.action(f, "note:item:opened", fmt.Sprintf("user opened note %q", n.Title()))
				}
			}
		})
	})
}

// ---------- reminders ----------

func (f *fragment) reminders(c *ui.Context) {
	s := f.s
	now := s.data.Now()
	in := f.input(c, "add", &f.draft, "Remind me… “stretch in 30 min”", "New reminder")
	if in.Submitted() && strings.TrimSpace(f.draft) != "" {
		if p, ok := apps.ParseDate(f.draft, now); ok && p.Rest != "" && p.HasTime {
			if r, _, err := s.data.Reminders.Set(p.Rest, p.At); err == nil {
				s.action(f, "reminder:item:set", fmt.Sprintf("user set reminder %q for %s", r.Text, r.At.Format("15:04")))
				f.draft, f.err = "", ""
			} else {
				f.err = err.Error()
			}
		} else {
			f.err = "Add a time, as “in 20 min” or “4pm”."
		}
	}
	if f.err != "" {
		ui.Text(c.Key("err"), f.err).FontSize(12).FontWeight(600).TextColor(theme.TomatoD)
	}
	fired := s.data.Reminders.Unseen()
	up := s.data.Reminders.Upcoming()
	ui.Scroll(c.Key("rows")).Grow(1).Children(func() {
		ui.Column(c).Gap(2).Children(func() {
			if len(fired)+len(up) == 0 {
				emptyState(c, "No reminders.")
			}
			i := 0
			row := func(r apps.Reminder, due bool) {
				rw := f.trow(c, r.ID, i)
				i++
				fx := f.rowFxStyle(c, rw, r.ID)
				if s.side.master == f && s.side.kind == "reminder" && s.side.itemID == r.ID {
					rw.Background(theme.Elevated).Border(1.5, theme.Blue)
				}
				rw.Children(func() {
					body := ui.Column(c.Key("rb"+r.ID)).Grow(1).MinWidth(0).Cursor(ui.CursorPointer).Label(r.Text)
					if body.Children(func() {
						ui.Row(c).AlignItems(ui.Center).Children(func() {
							ui.Text(c, r.Text).Shrink(1)
							typingCaret(c, fx)
						})
						l := apps.DayLabel(r.At, true, now)
						ui.Text(c, strings.ToUpper(l[:1])+l[1:]).FontSize(11).TextColor(theme.Ink3)
					}).Clicked() {
						s.openSidecar(f, "reminder", r.ID)
					}
					if due {
						b := ui.Text(c.Key("due"), "Due now").FontSize(10.5).FontWeight(800).TextColor(theme.White).Background(theme.Blue).Radius(999).Padding(2, 8)
						// ringBadge: a shake every 1.4 s
						k := b.Loop("ring", 1400*time.Millisecond, ui.Linear)
						rot := float32(0)
						switch {
						case k > 0.6 && k <= 0.7:
							rot = -10 * (k - 0.6) / 0.1
						case k > 0.7 && k <= 0.8:
							rot = -10 + 19*(k-0.7)/0.1
						case k > 0.8 && k <= 0.9:
							rot = 9 - 14*(k-0.8)/0.1
						case k > 0.9:
							rot = -5 + 5*(k-0.9)/0.1
						}
						b.Rotate(rot)
					}
					if mini(c, "sn"+r.ID, "Snooze") {
						s.data.Reminders.Snooze(r.ID, 10*time.Minute)
						s.action(f, "reminder:item:snoozed", fmt.Sprintf("user snoozed reminder %q by 10 minutes", r.Text))
						f.cardToast("Snoozed 10 minutes", nil)
					}
					label := "Cancel"
					if due {
						label = "Done"
					}
					if mini(c, "x"+r.ID, label) {
						if due {
							s.data.Reminders.MarkSeen()
						} else if _, undo, err := s.data.Reminders.Cancel([]string{r.ID}); err == nil {
							s.action(f, "reminder:item:cancelled", fmt.Sprintf("user cancelled reminder %q", r.Text))
							f.cardToast("Reminder cancelled", undo)
						}
					}
				})
			}
			for _, r := range fired {
				row(r, true)
			}
			for _, r := range up {
				row(r, false)
			}
		})
	})
}

func humanDur(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()+0.5))
	case d < 48*time.Hour:
		h := int(d.Hours())
		m := int(d.Minutes()) % 60
		if m == 0 {
			return fmt.Sprintf("%d h", h)
		}
		return fmt.Sprintf("%d h %d min", h, m)
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// ---------- timers ----------

func (f *fragment) timers(c *ui.Context) {
	s := f.s
	now := s.data.Now()
	seed := theme.Seed(theme.SeedTerracotta)
	running := s.data.Timers.Running()
	if len(running) > 0 {
		c.After(time.Second - time.Duration(now.Nanosecond())) // tick each second
	}
	// Preset Connected Button Group row (preserves "5 min", "10 min", "Focus 25" labels).
	ui.Row(c).Gap(5).Children(func() {
		for _, q := range []struct {
			label string
			d     time.Duration
			kind  apps.TimerKind
			focus bool
		}{
			{"5 min", 5 * time.Minute, apps.KindTimer, false},
			{"10 min", 10 * time.Minute, apps.KindTimer, false},
			{"Focus 25", apps.DefaultFocus, apps.KindFocus, true},
		} {
			q := q
			b := ui.Box(c.Key(q.label)).Grow(1).Basis(0).MinHeight(30).Padding(4, 8).Cursor(ui.CursorPointer).
				Role(ui.RoleButton).Label(q.label)
			bg, fg, rad := theme.Paper2, theme.Ink2, float32(10)
			if q.focus {
				bg, fg, rad = seed.Primary, seed.OnPrimary, 999
				b.Grow(1.22)
			} else if b.Hovered() {
				bg = theme.Paper3
			}
			if b.Radius(rad).Background(bg).Children(func() {
				ui.Text(c, q.label).FontSize(11.5).FontWeight(700).TextColor(fg).Margin(ui.Auto).SingleLine()
			}).Clicked() {
				if tm, err := s.data.Timers.Start(q.d, "", q.kind); err == nil {
					s.action(f, "timer:item:started", fmt.Sprintf("user started a %s %s", apps.FormatClock(tm.Length), tm.Kind))
				}
			}
		}
	})
	in := f.input(c, "add", &f.draft, "“tea 4 min”, “focus report 45”", "New timer")
	if in.Submitted() {
		if d, label, kind, ok := parseTimer(f.draft); ok {
			if tm, err := s.data.Timers.Start(d, label, kind); err == nil {
				s.action(f, "timer:item:started", fmt.Sprintf("user started %s (%s)", tm.Title(), apps.FormatClock(tm.Length)))
				f.draft, f.err = "", ""
			}
		} else {
			f.err = "Give a length in minutes, as “tea 4”."
		}
	}
	if f.err != "" {
		ui.Text(c, f.err).FontSize(12).FontWeight(600).TextColor(theme.TomatoD)
	}
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Gap(10).Children(func() {
			if len(running) == 0 {
				// Idle M3 Expressive hero preview with 12-lobe Scalloped Cookie start button.
				ui.Column(c.Key("idle-hero")).Padding(12).Gap(10).Radius(18).Background(theme.Paper2).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
						ui.Column(c).Grow(1).Gap(4).Children(func() {
							ui.Text(c, "25:00").Font(theme.Display).FontSize(34).FontWeight(800).LetterSpacing(-1).FontFeatures("tnum")
							fine(c, "Tap cookie to start a focus session")
						})
						if kit.CookieHero(c, "start-cookie", seed, 62, "Start Focus", false, now, func() {
							ui.Text(c, "▶").FontSize(18).FontWeight(800).TextColor(seed.OnPrimary)
						}) {
							if tm, err := s.data.Timers.Start(apps.DefaultFocus, "Focus", apps.KindFocus); err == nil {
								s.action(f, "timer:item:started", fmt.Sprintf("user started a %s %s", apps.FormatClock(tm.Length), tm.Kind))
							}
						}
					})
					kit.WavyProgress(c, "idle-wave", seed, 0.14, false, now)
				})
				return
			}
			for i, tm := range running {
				tm := tm
				card := ui.Column(c.Key(tm.ID)).Padding(12).Gap(8).Radius(18).Background(theme.Paper2)
				f.rowFxStyle(c, card, tm.ID)
				f.s.enter(c, card, "f:"+f.inst+":row:"+tm.ID, poseDealIn, ui.Pose{}, stagger(springy, 0, 40*time.Millisecond, i))
				card.Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
						ui.Column(c).Grow(1).Gap(3).Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
								ui.Text(c, tm.Title()).FontWeight(750).SingleLine()
								kit.SeedPill(c, string(tm.Kind), seed)
							})
							clock := ui.Text(c, apps.FormatClock(tm.Remaining(now))).Font(theme.Display).FontSize(34).FontWeight(800).LetterSpacing(-1).FontFeatures("tnum")
							if tm.Paused {
								clock.TextColor(theme.Ink3)
							}
						})
						// 12-lobe Scalloped Cookie Play/Pause hero button (spins while active!).
						lbl := "Pause"
						glyph := "❚❚"
						if tm.Paused {
							lbl = "Resume"
							glyph = "▶"
						}
						if kit.CookieHero(c, "p"+tm.ID, seed, 60, lbl, !tm.Paused, now, func() {
							ui.Text(c, glyph).FontSize(14).FontWeight(800).TextColor(seed.OnPrimary)
						}) {
							s.data.Timers.Pause(tm.ID, !tm.Paused)
						}
					})
					kit.WavyProgress(c, "w"+tm.ID, seed, float32(tm.Progress(now)), !tm.Paused, now)
					ui.Row(c).Gap(6).Children(func() {
						if mini(c, "e"+tm.ID, "+5 min") {
							s.data.Timers.Extend(tm.ID, 5*time.Minute)
						}
						if mini(c, "s"+tm.ID, "Stop") {
							_, undo := s.data.Timers.Cancel([]string{tm.ID})
							s.action(f, "timer:item:stopped", fmt.Sprintf("user stopped %s", tm.Title()))
							f.cardToast("Timer stopped", undo)
						}
					})
				})
			}
		})
	})
}

// parseTimer reads "tea 4", "focus report 45", "4 min tea".
func parseTimer(s string) (time.Duration, string, apps.TimerKind, bool) {
	words := strings.Fields(s)
	kind := apps.KindTimer
	var label []string
	var mins float64
	found := false
	for _, w := range words {
		lw := strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(w, "min"), "m"))
		if v, err := parseFloat(lw); err == nil && !found {
			mins, found = v, true
			continue
		}
		switch strings.ToLower(w) {
		case "min", "mins", "minutes", "分钟":
			continue
		case "focus", "专注":
			kind = apps.KindFocus
			continue
		}
		label = append(label, w)
	}
	if !found && kind == apps.KindFocus {
		return apps.DefaultFocus, strings.Join(label, " "), kind, true
	}
	if !found || mins <= 0 {
		return 0, "", kind, false
	}
	return time.Duration(mins * float64(time.Minute)), strings.Join(label, " "), kind, true
}

func parseFloat(s string) (float64, error) {
	var v float64
	_, err := fmt.Sscanf(s, "%g", &v)
	if err != nil || strings.ContainsAny(s, "abcdefghijklnopqrstuvwxyz") {
		return 0, fmt.Errorf("not a number")
	}
	return v, nil
}

// ---------- clipboard ----------

func (f *fragment) clips(c *ui.Context) {
	s := f.s
	st := s.settings.get()
	now := s.data.Now()
	if st.clipPaused(now) {
		ui.Row(c).Padding(8, 8, 8, 12).Radius(12).Background(theme.WaitBg).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "History is paused").FontSize(12).FontWeight(600).TextColor(theme.WaitFg).Grow(1)
			if mini(c, "resume", "Resume") {
				s.setClipPaused(false, 0)
			}
		})
	}
	f.input(c, "search", &f.query, "Search what you copied", "Search clipboard history")
	if k, ok := seg(c, "kinds", f.filter, clipFilterNames...); ok {
		f.filter = k
	}
	list := s.data.Clips.Search(f.query, clipFilter(f.filter), 0)
	ui.Scroll(c.Key("rows")).Grow(1).Children(func() {
		ui.Column(c).Gap(2).Children(func() {
			if len(list) == 0 {
				msg := "Copy something in any app and it shows up here."
				if f.query != "" {
					msg = "Nothing matches."
				}
				emptyState(c, msg)
			}
			for i, cl := range list {
				cl := cl
				r := f.trow(c, cl.ID, i).Cursor(ui.CursorPointer).Tooltip("Click to copy").Label(cl.Preview())
				hovered := r.Hovered()
				if r.Children(func() {
					glyph := map[apps.ClipKind]string{apps.ClipText: "¶", apps.ClipLink: "↗", apps.ClipImage: "▣", apps.ClipFile: "▤"}[cl.Kind]
					ui.Text(c, glyph).FontSize(12).FontWeight(700).TextColor(theme.Ink3).Width(14)
					ui.Column(c).Grow(1).MinWidth(0).Children(func() {
						ui.Text(c, cl.Preview()).SingleLine()
						meta := apps.DayLabel(cl.Used, true, now)
						if cl.Pinned {
							meta = "Pinned · " + meta
						}
						ui.Text(c, meta).FontSize(11).TextColor(theme.Ink3)
					})
					if hovered {
						pin := "Pin"
						if cl.Pinned {
							pin = "Unpin"
						}
						if iconButton(c, "pin"+cl.ID, pin, "📌") {
							s.data.Clips.SetPinned(cl.ID, !cl.Pinned)
						}
						if cl.Kind == apps.ClipText || cl.Kind == apps.ClipLink {
							if iconButton(c, "ask"+cl.ID, "Ask the agent about this", "✦") {
								s.attachClip(cl)
							}
							if iconButton(c, "note"+cl.ID, "Save as note", "✎") {
								if _, _, err := s.data.Notes.Add(cl.Text, nil); err == nil {
									f.cardToast("Saved as note", nil)
									s.usage.log("clip_reuse", map[string]any{"how": "note"})
								}
							}
						}
						if iconButton(c, "del"+cl.ID, "Delete", "✕") {
							_, undo := s.data.Clips.Delete([]string{cl.ID})
							f.cardToast("Removed from history", undo)
						}
					}
				}).Clicked() {
					s.recopyClip(cl)
					f.cardToast("Copied", nil)
				}
			}
		})
	})
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		fine(c, fmt.Sprintf("%s · kept 30 days", countWord(s.data.Clips.Count(), "item", "items"))).Grow(1)
		if f.confirmClear {
			if btnEl(c, "Cancel", btnGhost, true).Clicked() {
				f.confirmClear = false
			}
			if btnEl(c, "Clear all", btnDanger, true).Clicked() {
				n := s.data.Clips.Clear()
				f.confirmClear = false
				f.cardToast(fmt.Sprintf("Cleared %d items (pinned kept)", n), nil)
			}
		} else if btnEl(c, "Clear history…", btnGhost, true).Clicked() {
			f.confirmClear = true
		}
	})
}

// recopyClip puts a clip back on the clipboard.
func (s *Shell) recopyClip(cl apps.Clip) {
	switch cl.Kind {
	case apps.ClipText, apps.ClipLink:
		s.copyText(cl.Text)
	case apps.ClipFile:
		s.copyFiles(cl.Files)
	case apps.ClipImage:
		s.copyImage(s.data.Clips.ImagePath(cl))
	}
	s.data.Clips.Add(apps.Captured{Text: cl.Text, Files: cl.Files}) // moves it to the top
	s.usage.log("clip_reuse", map[string]any{"how": "copy"})
	s.bus.Publish(bus.Event{Name: "clip:item:reused", Text: "user copied an item from clipboard history"})
}

// attachClip puts a clip's text into the chat input, so the user can say
// what to do with it. It reaches the model only when they send.
func (s *Shell) attachClip(cl apps.Clip) {
	s.chat.attached = cl.Text
	s.usage.log("clip_reuse", map[string]any{"how": "ask"})
	s.showPanel("clip")
	s.focusInput = true
}

// ---------- snippets ----------

func (f *fragment) snippets(c *ui.Context) {
	s := f.s
	if f.editing != "" {
		label := "New snippet"
		if f.editing != "new" {
			label = "Edit snippet"
		}
		ui.Text(c, label).Font(theme.Display).FontSize(16).FontWeight(800)
		f.input(c, "t", &f.editT, "Title, as Home address", "Title")
		ta := ui.TextArea(c, &f.editX).Placeholder("Text. Use {name} for parts that change.").Label("Text").Height(160)
		field(ta)
		ui.Row(c).Gap(6).Justify(ui.End).Children(func() {
			if btnEl(c, "Cancel", btnGhost, true).Clicked() {
				f.editing = ""
			}
			if btnEl(c, "Save", btnPrimary, true).Disabled(strings.TrimSpace(f.editX) == "").Clicked() {
				var err error
				if f.editing == "new" {
					_, err = s.data.Snippets.Add(f.editT, f.editX)
				} else {
					_, err = s.data.Snippets.Edit(f.editing, f.editT, f.editX)
				}
				if err == nil {
					s.action(f, "snippet:item:saved", fmt.Sprintf("user saved snippet %q", f.editT))
					f.editing = ""
				}
			}
		})
		return
	}
	if f.filling != "" {
		sn, ok := s.data.Snippets.Get(f.filling)
		if !ok {
			f.filling = ""
			return
		}
		ui.Text(c, sn.Title).Font(theme.Display).FontSize(16).FontWeight(800)
		for _, name := range sn.Fields() {
			v := f.fields[name]
			if f.input(c, "fld"+name, &v, name, name).Changed() {
				f.fields[name] = v
			}
		}
		ui.Text(c, sn.Fill(f.fields)).LineHeight(1.55).Background(theme.White).Radius(12).Padding(10, 12).Border(1, theme.Line)
		ui.Row(c).Gap(6).Justify(ui.End).Children(func() {
			if btnEl(c, "Cancel", btnGhost, true).Clicked() {
				f.filling = ""
			}
			if btnEl(c, "Copy", btnPrimary, true).Clicked() {
				s.copyText(sn.Fill(f.fields))
				s.data.Snippets.Used(sn.ID)
				f.cardToast("Copied", nil)
				f.filling = ""
			}
		})
		return
	}
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		f.input(c, "q", &f.query, "Search snippets", "Search snippets").Grow(1)
		if btnEl(c, "New", btnPrimary, true).Clicked() {
			f.editing, f.editT, f.editX = "new", "", ""
		}
	})
	list := s.data.Snippets.List(f.query)
	ui.Scroll(c.Key("rows")).Grow(1).Children(func() {
		ui.Column(c).Gap(2).Children(func() {
			if len(list) == 0 {
				emptyState(c, "Save texts you paste often: an address, a signature, a standard reply.")
			}
			for i, sn := range list {
				sn := sn
				r := f.trow(c, sn.ID, i).Cursor(ui.CursorPointer).Tooltip("Click to copy").Label(sn.Title)
				f.rowFxStyle(c, r, sn.ID)
				hovered := r.Hovered()
				if r.Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
						ui.Text(c, sn.Title).FontWeight(700).SingleLine()
						ui.Text(c, apps.Shorten(strings.Join(strings.Fields(sn.Text), " "), 60)).FontSize(12).TextColor(theme.Ink3).SingleLine()
					})
					if hovered {
						if iconButton(c, "ed"+sn.ID, "Edit", "✎") {
							f.editing, f.editT, f.editX = sn.ID, sn.Title, sn.Text
						}
						if iconButton(c, "del"+sn.ID, "Delete", "✕") {
							_, undo := s.data.Snippets.Delete([]string{sn.ID})
							f.cardToast("Snippet deleted", undo)
						}
					}
				}).Clicked() && f.editing == "" {
					if len(sn.Fields()) > 0 {
						f.filling, f.fields = sn.ID, map[string]string{}
						return
					}
					s.copyText(sn.Text)
					s.data.Snippets.Used(sn.ID)
					f.cardToast("Copied", nil)
					s.action(f, "snippet:item:copied", fmt.Sprintf("user copied snippet %q", sn.Title))
				}
			}
		})
	})
}

// ---------- today ----------

func (f *fragment) today(c *ui.Context) {
	s := f.s
	now := s.data.Now()
	i := 0
	todoRow := func(td apps.Todo) {
		f.todoRow(c, td, i, now)
		i++
	}
	if f.params["mode"] == "review" {
		r := s.data.Review()
		ui.Scroll(c).Grow(1).Children(func() {
			ui.Column(c).Gap(2).Children(func() {
				section(c, fmt.Sprintf("Done today (%d)", len(r.Done)))
				if len(r.Done) == 0 {
					fine(c, "Nothing ticked off yet.")
				}
				for _, td := range r.Done {
					todoRow(td)
				}
				if len(r.Focus) > 0 {
					var total time.Duration
					for _, x := range r.Focus {
						total += x.Length
					}
					section(c, "Focus")
					ui.Text(c, fmt.Sprintf("%d sessions, %s", len(r.Focus), humanDur(total)))
				}
				section(c, fmt.Sprintf("Still open (%d)", len(r.StillOpen)))
				for _, td := range r.StillOpen {
					todoRow(td)
				}
			})
		})
		if len(r.StillOpen) > 0 && btnEl(c, "Move open ones to tomorrow", btnPrimary, true).Clicked() {
			var ids []string
			for _, td := range r.StillOpen {
				ids = append(ids, td.ID)
			}
			if undo, err := s.data.MoveToTomorrow(ids); err == nil {
				s.action(f, "todo:items:moved", fmt.Sprintf("user moved %d todos to tomorrow", len(ids)))
				f.cardToast(fmt.Sprintf("Moved %d to tomorrow", len(ids)), undo)
			}
			s.usage.log("today_card", map[string]any{"which": "review", "action": "move"})
		}
		return
	}
	b := s.data.Brief()
	tealSeed := theme.Seed(theme.SeedTeal)
	doneN := len(s.data.Todos.List(apps.FilterDone))
	openN := len(s.data.Todos.List(apps.FilterOpen))
	totalN := doneN + openN
	pct := 100
	if totalN > 0 {
		pct = (doneN * 100) / totalN
	}
	// V6 Fig 2-inspired Today Hero row: date + status pill + 12-lobe completion Cookie.
	ui.Row(c.Key("today-hero")).AlignItems(ui.Center).Gap(10).Children(func() {
		ui.Column(c).Grow(1).Gap(4).Children(func() {
			ui.Text(c, now.Format("Monday, Jan 2")).Font(theme.Display).FontSize(17.5).FontWeight(800).LetterSpacing(-0.32)
			statusPill(c, fmt.Sprintf("%d open · %d upcoming", openN, len(b.Reminders)), theme.OkBg, theme.OkFg).AlignSelf(ui.Start)
		})
		kit.CookieHero(c, "today-cookie", tealSeed, 52, "Daily completion", false, now, func() {
			ui.Text(c, fmt.Sprintf("%d%%", pct)).Font(theme.Display).FontSize(12.5).FontWeight(800).TextColor(tealSeed.OnPrimary).FontFeatures("tnum")
		})
	})
	// Two Fig 2-style SparklineKPI tiles (Teal Seed).
	ui.Row(c.Key("today-kpis")).Gap(8).Children(func() {
		kit.SparklineKPI(c, "tk1", tealSeed, "Completed", fmt.Sprint(doneN), fmt.Sprintf("/%d", max(1, totalN)), "today's pace", []float32{0.5, 1.0, 1.3, float32(max(1, doneN))})
		kit.SparklineKPI(c, "tk2", tealSeed, "Upcoming", fmt.Sprint(len(b.Reminders)), "rem", fmt.Sprintf("%d timers", len(b.Timers)), []float32{1, 1.4, 1.1, float32(max(1, len(b.Reminders)+1))})
	})
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Gap(2).Children(func() {
			if b.Empty() {
				emptyState(c, "A clear day. Add a todo or set a reminder.")
			}
			if len(b.Overdue) > 0 {
				section(c, fmt.Sprintf("Overdue (%d)", len(b.Overdue)))
				for _, td := range b.Overdue {
					todoRow(td)
				}
			}
			if len(b.DueToday) > 0 {
				section(c, fmt.Sprintf("Due today (%d)", len(b.DueToday)))
				for _, td := range b.DueToday {
					todoRow(td)
				}
			}
			if len(b.Reminders) > 0 {
				section(c, "Reminders")
				for _, r := range b.Reminders {
					ui.Column(c.Key(r.ID)).Gap(4).Padding(8, 10).Radius(14).Background(theme.Paper2).Children(func() {
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							kit.SeedPill(c, r.At.In(now.Location()).Format("15:04"), tealSeed)
							ui.Text(c, r.Text).FontWeight(600).Grow(1).SingleLine()
						})
						kit.WavyProgress(c, "rw"+r.ID, tealSeed, 0.55, false, now)
					})
				}
			}
			if len(b.Timers) > 0 {
				section(c, "Running")
				for _, tm := range b.Timers {
					ui.Text(c.Key(tm.ID), tm.Title()+" · "+apps.FormatClock(tm.Remaining(now))+" left").Padding(4, 8)
				}
			}
			if len(b.CarriedOver) > 0 {
				section(c, fmt.Sprintf("Carried over (%d)", len(b.CarriedOver)))
				for _, td := range b.CarriedOver {
					todoRow(td)
				}
			}
		})
	})
	ui.Row(c).Gap(6).Children(func() {
		if btnEl(c, "Plan my day", btnPrimary, true).Clicked() {
			ch, _ := s.reg.Chip("todo:plan-day", "", nil, "today")
			s.usage.log("today_card", map[string]any{"which": "brief", "action": "plan"})
			s.runChip(ch)
		}
		if first, ok := b.First(); ok && btnEl(c, "Focus on the first one", btnPlain, true).Clicked() {
			if _, err := s.data.Timers.Start(apps.DefaultFocus, first.Title, apps.KindFocus); err == nil {
				s.usage.log("today_card", map[string]any{"which": "brief", "action": "focus"})
				s.openFragment("timer:list", nil, "today")
			}
		}
	})
}
