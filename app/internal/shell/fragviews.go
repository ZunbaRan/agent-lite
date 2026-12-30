package shell

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/theme"
	"agentlite/pkg/appkit"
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

func muted(s string) ui.Element {
	return ui.Text(s).Style(style.FontSize(12), style.TextColor(theme.Ink3))
}

// section is a heading inside a card (.lab).
func section(s string) {
	lab(s).Style(style.Margin(6, 0, 0, 0))
}

// iconButton is a small round button with a text glyph, for row actions.
func iconButton(key any, label, glyph string) ui.Element {
	return roundButton(key, label, glyph, 28, theme.Ink3, theme.White)
}

func emptyState(s string) {
	fine(s).Style(style.Padding(12, 0))
}

// trow is the prototype's .trow: a row that deals in and shades on hover.
func (f *fragment) trow(key string, i int) ui.Element {
	r := ui.Row().Key(key).Group().Style(
		style.Gap(10), style.Padding(8), style.Radius(12), style.Align(style.Center),
		style.Hover(style.Background(theme.Paper2)),
	)
	f.s.enter(r, fmt.Sprintf("f:%s:row:%s", f.inst, key), poseDealIn, style.Transform{}, stagger(curve(curveSpring, 500), 0, 40*time.Millisecond, min(i, 5)))
	return r
}

// checkbox is a V6 M3 Expressive morphing checkbox: rounded square when open,
// full circle tinted in the card's Seed Primary when checked.
func (f *fragment) checkbox(key string, label string, on bool) ui.Element {
	seed := f.seed()
	rad := float32(7)
	st := style.Of(
		style.Width(22), style.Height(22),
		style.BorderWidth(2), style.BorderColor(seed.Primary.Alpha(0.6)),
		style.Background(theme.Elevated),
		style.Cursor(style.CursorPointer), style.Origin(0.5, 0.5),
		style.Hover(style.Scale(1.06)),
		style.Pressed(style.Scale(0.78)),
		ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: curve(curveSpring, 450)}),
	)
	if on {
		rad = 11
		st = style.Of(st, style.Background(seed.Primary), style.BorderColor(seed.Primary))
	}
	st = style.Of(st, style.Radius(rad))
	burstKey := "f:" + f.inst + ":burst:" + key
	if !on && f.s.seen != nil {
		delete(f.s.seen, burstKey)
	}
	b := ui.Box().Key(key).Style(st).Label(label).
		Role(ui.RoleCheckBox).Checked(on).Focusable()
	return b.Children(func() {
		if on {
			ck := ui.Box().Key("tick").Style(style.Margin(style.AutoMargin))
			f.s.enter(ck, "f:"+f.inst+":ck:"+key, style.Transform{Scale: 0.6}, style.Transform{}, curve(curveSpring, 500))
			ck.Children(func() {
				ui.Icon(iconTick).Style(style.FontSize(11), style.TextColor(seed.OnPrimary))
			})
			if f.s.seen == nil {
				f.s.seen = map[string]bool{}
			}
			if !f.s.seen[burstKey] {
				f.s.seen[burstKey] = true
				k := ui.Keyframes([]ui.Keyframe{{Value: 0.7}, {At: 500 * time.Millisecond, Value: 1.5, Ease: curveOut}})
				o := ui.Keyframes([]ui.Keyframe{{Value: 1}, {At: 500 * time.Millisecond, Value: 0, Ease: curveOut}})
				ui.Box().Key("burst").Style(
					style.Position(style.Absolute), style.Left(-8), style.Top(-8),
					style.Width(34), style.Height(34), style.Radius(17),
					style.BorderWidth(2), style.BorderColor(seed.Primary),
					style.Origin(0.5, 0.5),
					ui.LivePose(func() style.Transform {
						v := k.Get()
						return style.Transform{Scale: v}
					}),
					ui.LiveOpacity(o),
				).PassThrough(true)
			}
		}
	})
}

// trash is the row's delete button: hidden until the parent trow (Group) is hovered.
func trash(key, label string) ui.Element {
	return ui.Box().Key(key).Group().Style(
		style.Width(28), style.Height(28), style.Radius(14),
		style.Cursor(style.CursorPointer), style.Origin(0.5, 0.5),
		style.Opacity(0), style.Scale(0.5), style.Rotate(-30),
		style.GroupHover(style.Opacity(1), style.Scale(1), style.Rotate(0)),
		style.Hover(style.Background(theme.White)),
		ui.Animate(&ui.Transition{Pose: true, Opacity: true, Colors: true, Animation: curve(curveSpring, 450)}),
	).Label(label).Tooltip(label).Role(ui.RoleButton).Children(func() {
		ui.Icon(iconTrash).Style(
			style.FontSize(14), style.TextColor(theme.Ink3),
			style.GroupHover(style.TextColor(theme.TomatoD)),
			style.Margin(style.AutoMargin),
		)
	})
}

// input is a .txt field; it notes when the user types in the card, so the
// agent yields.
func (f *fragment) input(key string, v *string, placeholder, label string) *ui.TextInputElement {
	in := f.s.bindInput(f.inst+":"+key, v, func(string) {
		f.typedAt = time.Now()
		f.s.notifyAppKitTypingForFragment(f)
	})
	in.Placeholder(placeholder)
	in.Key(key).Label(label).Style(fieldStyle())
	return in
}

// ---------- catalog ("Everything") ----------

func (f *fragment) catalog() {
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

	// V6 Hero Overview Strip (bilingual, zero developer jargon).
	ui.Row().Key("cat-hero").Style(style.Padding(10, 12), style.Gap(10), style.Radius(16), style.Background(iris.Container), style.Align(style.Center)).Children(func() {
		kit.CloverIcon("cat-ico", iris, iconSpark, 28)
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(s.tr(fmt.Sprintf("%d 项能力 · %d 个桌面应用", totalCaps, totalApps), fmt.Sprintf("%d abilities · %d desktop apps", totalCaps, totalApps))).
				Style(style.Font(theme.Display), style.FontSize(13), style.FontWeight(600), style.TextColor(iris.OnContainer), style.SingleLine(true))
			ui.Text(s.tr("点击任意项立即打开，或在对话里定制专属小应用", "Click any item to launch, or ask in chat to build your own mini-app")).
				Style(style.FontSize(11), style.TextColor(iris.OnContainer), style.Opacity(0.82), style.SingleLine(true))
		})
	})

	// M3 Expressive ConnectedGroup filter tabs (All / Apps / Actions).
	tabsSeed("cat-tabs", iris, f.filter, func(next int) {
		f.filter = next
		s.invalidate()
	}, s.tr("全部", "All"), s.tr("打开应用", "Open apps"), s.tr("让助理执行", "Ask assistant"))

	qSig := s.strSig(f.inst+":q", &f.query)
	f.input("q", &f.query, s.tr("搜索应用或能力（支持中英文）", "Search what I can do"), s.tr("搜索应用或能力", "Search capabilities"))

	type catGroup struct {
		app  string
		name string
		seed string
	}
	groups := []catGroup{
		{"disk", s.tr("磁盘体检", "Mac Pulse"), theme.SeedTeal},
		{"today", s.tr("今日", "Today"), theme.SeedTeal},
		{"calendar", s.tr("日程与甘特图", "Calendar & Gantt"), theme.SeedIris},
		{"todo", s.tr("待办", "Todos"), theme.SeedTerracotta},
		{"note", s.tr("笔记", "Notes"), theme.SeedOchre},
		{"reminder", s.tr("提醒", "Reminders"), theme.SeedIris},
		{"timer", s.tr("专注计时", "Focus Timer"), theme.SeedTerracotta},
		{"clip", s.tr("剪贴板", "Clipboard"), theme.SeedRose},
		{"snippet", s.tr("常用片段", "Snippets"), theme.SeedRose},
		{"text", s.tr("写作与实用工具", "Writing & Quick Tools"), theme.SeedMoss},
		{"builtin", s.tr("系统与设置", "System"), theme.SeedSlate},
	}
	// Also append any custom apps dynamically so self-built apps appear in Everything.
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

	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Dynamic(func() {
			q := qSig.Get()
			if q == "" && f.query != "" {
				q = f.query
			}
			ui.Column().Style(style.Gap(6), style.Padding(2, 0, 20, 0)).Children(func() {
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
						if !apps.Matches(s.capSearchText(cp, g.name), q) {
							continue
						}
						caps = append(caps, cp)
					}
					if len(caps) == 0 {
						continue
					}
					shown += len(caps)
					gSeed := theme.Seed(g.seed)
					ui.Row().Key("g"+g.app).Style(style.Gap(7), style.Align(style.Center), style.Margin(6, 0, 2, 0)).Children(func() {
						ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(gSeed.Primary))
						lab(g.name)
						ui.Spacer()
						ui.Text(fmt.Sprint(len(caps))).Style(style.Font(mono), style.FontSize(10), style.FontWeight(600), style.TextColor(theme.Ink3))
					})
					for _, cp := range caps {
						cp := cp
						dispLabel, dispDesc := s.capDisplay(cp)
						// V6 Option B: hover stays locked to host Iris seed; only 26px left Clover shows App Seed.
						ui.Row().Key(cp.ID).Style(
							style.Gap(10), style.Padding(8, 10), style.Radius(14),
							style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
							style.Align(style.Center), style.Cursor(style.CursorPointer),
							style.Hover(style.Background(iris.Container), style.BorderColor(iris.Primary.Alpha(0.28)), style.X(3)),
							ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: curve(curveSpring, 450)}),
						).Label(dispLabel).Role(ui.RoleButton).Children(func() {
							icon, kind := s.appIcon(cp.ID), s.tr("打开", "Open")
							badgeBg, badgeFg := theme.Paper, theme.Ink2
							if cp.Kind == capability.Ask {
								icon, kind = iconSpark, s.tr("执行", "Ask")
								badgeBg, badgeFg = iris.Container, iris.OnContainer
							}
							kit.CloverIcon("ico", gSeed, icon, 26)
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
								ui.Text(dispLabel).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
								if strings.TrimSpace(dispDesc) != "" {
									ui.Text(dispDesc).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
								}
							})
							ui.Box().Key("tag").Style(style.Padding(2, 8), style.Radius(999), style.Background(badgeBg)).Children(func() {
								ui.Text(kind).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(badgeFg), style.NoWrap(true))
							})
						}).OnClick(func() {
							if cp.Kind == capability.Open && cp.Fragment != "" {
								if sid := s.splashIDFor(cp.Fragment); sid != "" {
									s.usage.log("chip_click", map[string]any{"id": cp.ID, "kind": string(cp.Kind), "source": "catalog"})
									s.settings.used(cp.ID)
									s.openFragment(sid, nil, "catalog")
									return
								}
							}
							ch, err := s.reg.Chip(cp.ID, "", nil, "catalog")
							if err == nil {
								s.runChip(ch)
							}
						})
					}
				}
				if shown == 0 {
					emptyState(s.tr("没有找到匹配的能力。", "No matching abilities found."))
				}
			})
		})
	})
}

// ---------- todos ----------

func (f *fragment) todos() {
	s := f.s
	now := s.data.Now()
	labels := []string{
		fmt.Sprintf("%s %d", s.tr("今天", "Today"), len(s.data.Todos.List(apps.FilterToday))),
		fmt.Sprintf("%s %d", s.tr("待办", "Open"), len(s.data.Todos.List(apps.FilterOpen))),
		fmt.Sprintf("%s %d", s.tr("已完成", "Done"), len(s.data.Todos.List(apps.FilterDone))),
	}
	tabsSeed("tabs", theme.Seed(theme.SeedTerracotta), f.filter, func(next int) {
		f.filter = next
		f.params["filter"] = string(todoFilters[f.filter])
		s.invalidate()
	}, labels...)
	ui.Row().Key("todo-links").Style(style.Gap(5), style.Align(style.Center)).Children(func() {
		fine(s.tr("联动视图：", "Linked:")).Style(style.Grow(1))
		mini("td-open-cal", s.tr("日程", "Calendar")).OnClick(func() {
			f.visit("calendar:view")
		})
		mini("td-open-gantt", s.tr("甘特图", "Gantt")).OnClick(func() {
			f.visit("calendar:gantt")
		})
		mini("td-open-rem", s.tr("提醒", "Reminders")).OnClick(func() {
			f.visit("reminder:list")
		})
		f.renderQuickPinChip("surface:control:todos:complete-next", "贴磁贴", "Pin")
	})
	addSig := s.strSig(f.inst+":add", &f.draft)
	addInp := f.input("add", &f.draft, s.tr("添加一条待办，按回车保存", "Add a todo, press Enter"), s.tr("添加待办", "Add a todo"))
	addInp.OnSubmit(func() {
		draft := addSig.Peek()
		if strings.TrimSpace(draft) == "" {
			return
		}
		hctx := appkit.WithInvocation(f.s.appActionCtx(), appkit.InvocationMeta{
			Principal:  "human",
			ControlURI: "surface:control:todos:quick-add",
		})
		_, _ = s.AppContainer().Bus().Dispatch(hctx, "action://todos/quick_add", map[string]any{"title": draft})
		s.setStr(f.inst+":add", &f.draft, "")
		s.invalidate()
	})
	f.attachControlTarget(addInp.Key("add"), "todos", "quick-add", "quick_add", 10)
	list := s.data.Todos.List(todoFilters[f.filter])
	ui.ScrollView().Key("rows").TrackScroll(f.pageScroll()).Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(2), style.Padding(0, 0, 24, 0)).Children(func() {
			if len(list) == 0 {
				emptyState(s.tr("暂无待办事项。", "Nothing here."))
			}
			for i, td := range list {
				f.todoRow(td, i, now)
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
	if l == "" {
		return "", false
	}
	return strings.ToUpper(l[:1]) + l[1:], false
}

func (s *Shell) todoMetaDisplay(td apps.Todo, now time.Time) (string, bool) {
	meta, od := todoMeta(td, now)
	if !s.isZH() {
		return meta, od
	}
	switch {
	case td.Done:
		return "已完成", false
	case td.Overdue(now):
		return "已逾期 · " + s.localizeDayLabel(td.DueLabel(now)), true
	case td.Due == nil:
		return "无截止时间", false
	}
	return s.localizeDayLabel(td.DueLabel(now)), false
}

func (f *fragment) todoRow(td apps.Todo, i int, now time.Time) {
	s := f.s
	r := f.trow(td.ID, i)
	fx := f.rowFxStyle(r, td.ID)
	selected := s.side.master == f && s.side.kind == "todo" && s.side.itemID == td.ID
	if selected {
		r.Style(style.Background(theme.Elevated), style.BorderWidth(1.5), style.BorderColor(theme.Tomato))
	}
	r.Children(func() {
		f.checkbox("ck"+td.ID, s.tr("完成：", "Done: ")+td.Title, td.Done).OnClick(func() {
			done := !td.Done
			if _, undo, err := s.data.Todos.SetDone([]string{td.ID}, done); err == nil {
				verb := "completed"
				if !done {
					verb = "reopened"
				}
				s.action(f, "todo:item:"+verb, fmt.Sprintf("user %s todo %q", verb, td.Title))
				if done {
					f.cardToast(s.tr("已完成：", "Done: ")+apps.Shorten(td.Title, 30), undo)
				}
			}
		})
		ui.Column().Key("b"+td.ID).Style(style.Grow(1), style.MinWidth(0), style.Cursor(style.CursorPointer)).Label(td.Title).Children(func() {
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				txtSt := style.Of(style.Shrink(1))
				if td.Done {
					txtSt = style.Of(txtSt, style.TextColor(theme.Ink3), style.Strikethrough(true), style.DecorationColor(theme.Ink3), style.DecorationThickness(1.5))
				}
				ui.Text(td.Title).Style(txtSt)
				f.typingCaret(fx)
			})
			meta, od := s.todoMetaDisplay(td, now)
			if td.ProjectID != "" {
				meta += " · #" + td.ProjectID
			}
			if td.CalendarEventID != "" {
				meta += s.tr(" · 📅日程", " · 📅Event")
			}
			if td.ReminderID != "" {
				meta += s.tr(" · 🔔提醒", " · 🔔Alert")
			}
			metaSt := style.Of(style.FontSize(11), style.TextColor(theme.Ink3))
			if od {
				metaSt = style.Of(metaSt, style.TextColor(theme.TomatoD), style.FontWeight(600))
			}
			ui.Text(meta).Style(metaSt)
		}).OnClick(func() {
			s.openSidecar(f, "todo", td.ID)
		})
		trash("del"+td.ID, s.tr("删除 ", "Delete ")+td.Title).OnClick(func() {
			if _, undo, err := s.data.Todos.Delete([]string{td.ID}); err == nil {
				s.action(f, "todo:item:deleted", fmt.Sprintf("user deleted todo %q", td.Title))
				f.cardToast(s.tr("已删除 ", "Deleted ")+apps.Shorten(td.Title, 30), undo)
			}
		})
	})
}

// ---------- notes ----------

func (f *fragment) notes() {
	s := f.s
	now := s.data.Now()
	qSig := s.strSig(f.inst+":q", &f.query)
	f.input("q", &f.query, s.tr("搜索笔记", "Search notes"), s.tr("搜索笔记", "Search notes"))
	addSig := s.strSig(f.inst+":add", &f.draft)
	f.input("add", &f.draft, s.tr("快速记一条笔记，按回车保存", "Quick note, press Enter"), s.tr("新建笔记", "New note")).OnSubmit(func() {
		draft := addSig.Peek()
		if strings.TrimSpace(draft) == "" {
			return
		}
		if n, _, err := s.data.Notes.Add(draft, nil); err == nil {
			s.action(f, "note:item:added", fmt.Sprintf("user saved note %q", n.Title()))
		}
		s.setStr(f.inst+":add", &f.draft, "")
		s.invalidate()
	})
	ui.ScrollView().Key("rows").TrackScroll(f.pageScroll()).Style(style.Grow(1)).Children(func() {
		ui.Dynamic(func() {
			q := qSig.Get()
			if q == "" && f.query != "" {
				q = f.query
			}
			list := s.data.Notes.Recent(q, 0)
			ui.Column().Style(style.Gap(2)).Children(func() {
				if len(list) == 0 {
					msg := s.tr("还没有笔记。", "No notes yet.")
					if q != "" {
						msg = s.tr("没有匹配的笔记。", "No notes match.")
					}
					emptyState(msg)
				}
				for i, n := range list {
					n := n
					selected := s.side.master == f && s.side.kind == "note" && s.side.itemID == n.ID
					rowSt := style.Of(style.Gap(2), style.Padding(8, 10), style.Margin(0, -6), style.Radius(12), style.Cursor(style.CursorPointer))
					if selected {
						rowSt = style.Of(rowSt, style.Background(theme.Elevated), style.BorderWidth(1.5), style.BorderColor(theme.Sun))
					} else {
						rowSt = style.Of(rowSt, style.Hover(style.Background(theme.Paper2), style.X(4), style.Rotate(-0.5)))
					}
					r := ui.Column().Key(n.ID).Style(rowSt).Label(n.Title()).Role(ui.RoleButton)
					fx := f.rowFxStyle(r, n.ID)
					f.s.enter(r, "f:"+f.inst+":row:"+n.ID, poseDealIn, style.Transform{}, stagger(curve(curveSpring, 500), 0, 40*time.Millisecond, min(i, 5)))
					r.Children(func() {
						ui.Text(n.Title()).Style(style.FontWeight(600), style.SingleLine(true))
						ui.Row().Style(style.Align(style.Center)).Children(func() {
							rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(n.Text), n.Title()))
							ui.Text(s.localizeDayLabel(apps.DayLabel(n.Created, false, now))+" · "+strings.Join(strings.Fields(rest), " ")).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.SingleLine(true), style.Shrink(1))
							f.typingCaret(fx)
						})
					}).OnClick(func() {
						s.openSidecar(f, "note", n.ID)
						s.action(f, "note:item:opened", fmt.Sprintf("user opened note %q", n.Title()))
					})
				}
			})
		})
	})
}

// ---------- reminders ----------

func (f *fragment) reminders() {
	s := f.s
	now := s.data.Now()
	ui.Row().Key("rem-links").Style(style.Gap(5), style.Align(style.Center)).Children(func() {
		fine(s.tr("联动视图：", "Linked:")).Style(style.Grow(1))
		mini("rm-open-cal", s.tr("日程", "Calendar")).OnClick(func() {
			f.visit("calendar:view")
		})
		mini("rm-open-gantt", s.tr("甘特图", "Gantt")).OnClick(func() {
			f.visit("calendar:gantt")
		})
		mini("rm-open-todo", s.tr("待办", "Todos")).OnClick(func() {
			f.visit("todo:list")
		})
	})
	addSig := s.strSig(f.inst+":add", &f.draft)
	f.input("add", &f.draft, s.tr("提醒我… 例如“30 分钟后休息”", "Remind me… “stretch in 30 min”"), s.tr("新建提醒", "New reminder")).OnSubmit(func() {
		draft := addSig.Peek()
		if strings.TrimSpace(draft) == "" {
			return
		}
		if p, ok := apps.ParseDate(draft, s.data.Now()); ok && p.Rest != "" && p.HasTime {
			if r, _, err := s.data.Reminders.Set(p.Rest, p.At); err == nil {
				s.action(f, "reminder:item:set", fmt.Sprintf("user set reminder %q for %s", r.Text, r.At.Format("15:04")))
				s.setStr(f.inst+":add", &f.draft, "")
				f.err = ""
			} else {
				f.err = err.Error()
			}
		} else {
			f.err = s.tr("请加上时间，例如“20 分钟后”或“下午 4 点”。", "Add a time, as “in 20 min” or “4pm”.")
		}
		s.invalidate()
	})
	if f.err != "" {
		ui.Text(f.err).Key("err").Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.TomatoD))
	}
	fired := s.data.Reminders.Unseen()
	up := s.data.Reminders.Upcoming()
	ui.ScrollView().Key("rows").TrackScroll(f.pageScroll()).Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(2)).Children(func() {
			if len(fired)+len(up) == 0 {
				emptyState(s.tr("暂无提醒。", "No reminders."))
			}
			i := 0
			row := func(r apps.Reminder, due bool) {
				rw := f.trow(r.ID, i)
				i++
				fx := f.rowFxStyle(rw, r.ID)
				if s.side.master == f && s.side.kind == "reminder" && s.side.itemID == r.ID {
					rw.Style(style.Background(theme.Elevated), style.BorderWidth(1.5), style.BorderColor(theme.Blue))
				}
				rw.Children(func() {
					ui.Column().Key("rb"+r.ID).Style(style.Grow(1), style.MinWidth(0), style.Cursor(style.CursorPointer)).Label(r.Text).Children(func() {
						ui.Row().Style(style.Align(style.Center)).Children(func() {
							ui.Text(r.Text).Style(style.Shrink(1))
							f.typingCaret(fx)
						})
						l := apps.DayLabel(r.At, true, now)
						disp := s.localizeDayLabel(l)
						if !s.isZH() && len(disp) > 0 {
							disp = strings.ToUpper(disp[:1]) + disp[1:]
						}
						if r.ProjectID != "" {
							disp += " · #" + r.ProjectID
						}
						if r.LinkedEventID != "" {
							disp += s.tr(" · 📅日程", " · 📅Event")
						}
						if r.LinkedTodoID != "" {
							disp += s.tr(" · ✓待办", " · ✓Todo")
						}
						ui.Text(disp).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					}).OnClick(func() {
						s.openSidecar(f, "reminder", r.ID)
					})
					if due {
						k := ui.Loop(1400*time.Millisecond, ui.Linear)
						ui.Text(s.tr("已到点", "Due now")).Key("due").Style(
							style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.White),
							style.Background(theme.Blue), style.Radius(999), style.Padding(2, 8),
							style.Origin(0.5, 0.5),
							ui.LivePose(func() style.Transform {
								v := k.Get()
								rot := float32(0)
								switch {
								case v > 0.6 && v <= 0.7:
									rot = -10 * (v - 0.6) / 0.1
								case v > 0.7 && v <= 0.8:
									rot = -10 + 19*(v-0.7)/0.1
								case v > 0.8 && v <= 0.9:
									rot = 9 - 14*(v-0.8)/0.1
								case v > 0.9:
									rot = -5 + 5*(v-0.9)/0.1
								}
								return style.Transform{Rotate: rot}
							}),
						)
					}
					mini("sn"+r.ID, s.tr("推迟", "Snooze")).OnClick(func() {
						s.data.Reminders.Snooze(r.ID, 10*time.Minute)
						s.action(f, "reminder:item:snoozed", fmt.Sprintf("user snoozed reminder %q by 10 minutes", r.Text))
						f.cardToast(s.tr("已推迟 10 分钟", "Snoozed 10 minutes"), nil)
					})
					label := s.tr("取消", "Cancel")
					if due {
						label = s.tr("完成", "Done")
					}
					mini("x"+r.ID, label).OnClick(func() {
						if _, undo, err := s.data.Reminders.Cancel([]string{r.ID}); err == nil {
							if due {
								s.action(f, "reminder:item:done", fmt.Sprintf("user completed due reminder %q", r.Text))
								f.cardToast(s.tr("已完成提醒", "Reminder completed"), undo)
							} else {
								s.action(f, "reminder:item:cancelled", fmt.Sprintf("user cancelled reminder %q", r.Text))
								f.cardToast(s.tr("已取消提醒", "Reminder cancelled"), undo)
							}
						}
					})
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

func (f *fragment) timers() {
	c := ui.Current()
	s := f.s
	now := s.data.Now()
	seed := theme.Seed(theme.SeedTerracotta)
	running := s.data.Timers.Running()
	if len(running) > 0 {
		cancel := c.After(time.Second-time.Duration(now.Nanosecond()), func() { s.invalidate() })
		ui.OnCleanup(cancel)
	}
	// Preset Connected Button Group row (wired to AppKit ActionBus + UIKitTracker + Pin Dock).
	ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
		for _, q := range []struct {
			key     string
			ctrlID  string
			actName string
			label   string
			focus   bool
		}{
			{"5m", "timer-5m", "start_preset", s.tr("5 分钟", "5 min"), false},
			{"10m", "timer-10m", "start_preset", s.tr("10 分钟", "10 min"), false},
			{"focus25", "focus-25", "start_focus", s.tr("专注 25 分钟", "Focus 25"), true},
		} {
			q := q
			fg := theme.Ink2
			rad := float32(10)
			st := style.Of(style.Grow(1), style.Basis(0), style.MinHeight(30), style.Padding(4, 8), style.Cursor(style.CursorPointer))
			if q.focus {
				fg = seed.OnPrimary
				rad = 999
				st = style.Of(st, style.Grow(1.22), style.Radius(999), style.Background(seed.Primary))
			} else {
				st = style.Of(st, style.Radius(10), style.Background(theme.Paper2), style.Hover(style.Background(theme.Paper3)))
			}
			btn := ui.Box().Key(q.key).Style(st).Role(ui.RoleButton).Label(q.label).Children(func() {
				ui.Text(q.label).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg), style.Margin(style.AutoMargin), style.SingleLine(true))
			})
			f.attachControlTarget(btn, "timers", q.ctrlID, q.actName, rad)
			ctrlURI := appkit.ControlURI("timers", q.ctrlID, nil)
			btn.OnClick(func() {
				hctx := appkit.WithInvocation(s.appActionCtx(), appkit.InvocationMeta{
					Principal:  "human",
					ControlURI: ctrlURI,
				})
				_, _ = s.AppContainer().Bus().InvokeControl(hctx, ctrlURI, nil)
			})
		}
		f.renderQuickPinChip("surface:control:timers:focus-25", "贴磁贴", "Pin")
	})
	addSig := s.strSig(f.inst+":add", &f.draft)
	f.input("add", &f.draft, s.tr("“泡茶 4 分钟”、“专注写周报 45”", "“tea 4 min”, “focus report 45”"), s.tr("新建计时", "New timer")).OnSubmit(func() {
		draft := addSig.Peek()
		if d, label, kind, ok := parseTimer(draft); ok {
			if tm, err := s.data.Timers.Start(d, label, kind); err == nil {
				s.action(f, "timer:item:started", fmt.Sprintf("user started %s (%s)", tm.Title(), apps.FormatClock(tm.Length)))
				s.setStr(f.inst+":add", &f.draft, "")
				f.err = ""
			}
		} else {
			f.err = s.tr("请带上分钟数，例如“泡茶 4”。", "Give a length in minutes, as “tea 4”.")
		}
		s.invalidate()
	})
	if f.err != "" {
		ui.Text(f.err).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.TomatoD))
	}
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(10)).Children(func() {
			if len(running) == 0 {
				// Idle M3 Expressive hero preview with 12-lobe Scalloped Cookie start button.
				ui.Column().Key("idle-hero").Style(style.Padding(12), style.Gap(10), style.Radius(18), style.Background(theme.Paper2)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.Gap(4)).Children(func() {
							ui.Text("25:00").Style(style.Font(theme.Display), style.FontSize(34), style.FontWeight(600), style.LetterSpacing(-1), style.FontFeatures("tnum"))
							fine(s.tr("点击右侧按钮开启一轮专注", "Tap cookie to start a focus session"))
						})
						kit.CookieHero("start-cookie", seed, 62, s.tr("开始专注", "Start Focus"), false, now, func() {
							ui.Text("▶").Style(style.FontSize(18), style.FontWeight(600), style.TextColor(seed.OnPrimary))
						}).OnClick(func() {
							if tm, err := s.data.Timers.Start(apps.DefaultFocus, s.tr("专注", "Focus"), apps.KindFocus); err == nil {
								s.action(f, "timer:item:started", fmt.Sprintf("user started a %s %s", apps.FormatClock(tm.Length), tm.Kind))
							}
						})
					})
					kit.WavyProgress("idle-wave", seed, 0.14, false, now)
				})
				return
			}
			for i, tm := range running {
				tm := tm
				card := ui.Column().Key(tm.ID).Style(style.Padding(12), style.Gap(8), style.Radius(18), style.Background(theme.Paper2))
				f.rowFxStyle(card, tm.ID)
				f.s.enter(card, "f:"+f.inst+":row:"+tm.ID, poseDealIn, style.Transform{}, stagger(springy, 0, 40*time.Millisecond, i))
				card.Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.Gap(3)).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
								title := tm.Title()
								kindLbl := string(tm.Kind)
								if s.isZH() {
									if tm.Kind == apps.KindFocus {
										kindLbl = "专注"
										if title == "Focus" || title == "专注" {
											title = "番茄专注"
										}
									} else {
										kindLbl = "计时"
										if title == "Timer" || title == "计时" {
											title = "倒计时"
										}
									}
								}
								ui.Text(title).Style(style.FontWeight(600), style.SingleLine(true))
								if !strings.EqualFold(title, kindLbl) {
									kit.SeedPill(kindLbl, seed)
								}
							})
							clockSt := style.Of(style.Font(theme.Display), style.FontSize(34), style.FontWeight(600), style.LetterSpacing(-1), style.FontFeatures("tnum"))
							if tm.Paused {
								clockSt = style.Of(clockSt, style.TextColor(theme.Ink3))
							}
							ui.Text(apps.FormatClock(tm.Remaining(now))).Style(clockSt)
						})
						// 12-lobe Scalloped Cookie Play/Pause hero button (spins while active!).
						lbl := s.tr("暂停", "Pause")
						glyph := "❚❚"
						if tm.Paused {
							lbl = s.tr("继续", "Resume")
							glyph = "▶"
						}
						kit.CookieHero("p"+tm.ID, seed, 60, lbl, !tm.Paused, now, func() {
							ui.Text(glyph).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(seed.OnPrimary))
						}).OnClick(func() {
							s.data.Timers.Pause(tm.ID, !tm.Paused)
						})
					})
					kit.WavyProgress("w"+tm.ID, seed, float32(tm.Progress(now)), !tm.Paused, now)
					ui.Row().Style(style.Gap(6)).Children(func() {
						mini("e"+tm.ID, s.tr("+5 分钟", "+5 min")).OnClick(func() {
							s.data.Timers.Extend(tm.ID, 5*time.Minute)
						})
						mini("s"+tm.ID, s.tr("停止", "Stop")).OnClick(func() {
							_, undo := s.data.Timers.Cancel([]string{tm.ID})
							s.action(f, "timer:item:stopped", fmt.Sprintf("user stopped %s", tm.Title()))
							f.cardToast(s.tr("计时已停止", "Timer stopped"), undo)
						})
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

func (f *fragment) clips() {
	s := f.s
	st := s.settings.get()
	now := s.data.Now()
	if st.clipPaused(now) {
		ui.Row().Style(style.Padding(8, 8, 8, 12), style.Radius(12), style.Background(theme.WaitBg), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("剪贴板记录已暂停", "History is paused")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.WaitFg), style.Grow(1))
			mini("resume", s.tr("恢复", "Resume")).OnClick(func() {
				s.setClipPaused(false, 0)
			})
		})
	}
	qSig := s.strSig(f.inst+":search", &f.query)
	f.input("search", &f.query, s.tr("搜索复制过的内容", "Search what you copied"), s.tr("搜索剪贴板历史", "Search clipboard history"))
	filterLabels := clipFilterNames
	if s.isZH() {
		filterLabels = []string{"全部", "文本", "链接", "图片", "文件", "置顶"}
	}
	seg("kinds", f.filter, func(k int) {
		f.filter = k
		f.previewClipID = ""
		s.invalidate()
	}, filterLabels...)

	ui.Dynamic(func() {
		q := qSig.Get()
		if q == "" && f.query != "" {
			q = f.query
		}
		list := s.data.Clips.Search(q, clipFilter(f.filter), 0)
		// Inline expanded image preview for wide/detailed screenshots before copying.
		if f.previewClipID != "" {
			var prev *apps.Clip
			for i := range list {
				if list[i].ID == f.previewClipID && list[i].Kind == apps.ClipImage {
					prev = &list[i]
					break
				}
			}
			if prev == nil {
				f.previewClipID = ""
			} else if src := s.clipPreviewImage(s.data.Clips.ImagePath(*prev)); src != nil {
				pClip := *prev
				ui.Column().Key("imgprev-"+pClip.ID).Style(style.Padding(8), style.Gap(8), style.Radius(14), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
					ui.Box().Key("imgbox").Style(style.Width(style.Fill), style.Height(156), style.Radius(10), style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line), style.Overflow(style.ClipY)).Children(func() {
						imgSrc := src
						ui.Image(func() ui.ImageSource { return imgSrc }).Style(style.Width(style.Fill), style.Height(style.Fill))
					})
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						fine(s.localizeClipPreview(pClip)+" · "+s.localizeDayLabel(apps.DayLabel(pClip.Used, true, now))).Style(style.Grow(1), style.SingleLine(true))
						mini("prev-cp", s.tr("复制图片", "Copy image")).OnClick(func() {
							s.recopyClip(pClip)
							f.cardToast(s.tr("已复制图片", "Copied image"), nil)
						})
						mini("prev-close", s.tr("收起", "Close")).OnClick(func() {
							f.previewClipID = ""
							s.invalidate()
						})
					})
				})
			}
		}
		ui.ScrollView().Key("rows").TrackScroll(f.pageScroll()).Style(style.Grow(1)).Children(func() {
			ui.Column().Style(style.Gap(2), style.Padding(0, 0, 28, 0)).Children(func() {
				if len(list) == 0 {
					msg := s.tr("在任意应用复制文字、图片或链接后会自动出现在这里。", "Copy something in any app and it shows up here.")
					if q != "" {
						msg = s.tr("没有找到匹配记录。", "Nothing matches.")
					}
					emptyState(msg)
				}
				limit := 80
				if f.params != nil && f.params["all"] == "1" {
					limit = len(list)
				}
				visibleList := list
				if len(visibleList) > limit {
					visibleList = visibleList[:limit]
				}
				for i, cl := range visibleList {
					cl := cl
					dispPrev := s.localizeClipPreview(cl)
					hovered := ui.NewSignal(false)
					r := f.trow(cl.ID, i).OnHover(func(in bool) { hovered.Set(in) })
					r.Children(func() {
						if cl.Kind == apps.ClipImage {
							if thumb := s.clipThumb(s.data.Clips.ImagePath(cl)); thumb != nil {
								tbSt := style.Of(
									style.Width(44), style.Height(34), style.Radius(8),
									style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
									style.Overflow(style.ClipY), style.NoShrink(true), style.Cursor(style.CursorPointer),
								)
								if f.previewClipID == cl.ID {
									tbSt = style.Of(tbSt, style.BorderWidth(1.5), style.BorderColor(theme.Blue))
								}
								ui.Box().Key("th-"+cl.ID).Style(tbSt).Role(ui.RoleButton).
									Label(s.tr("预览图片", "Preview image")).Tooltip(s.tr("点击放大预览", "Click to preview")).Children(func() {
									imgThumb := thumb
									ui.Image(func() ui.ImageSource { return imgThumb }).Style(style.Width(44), style.Height(34))
								}).OnClick(func() {
									if f.previewClipID == cl.ID {
										f.previewClipID = ""
									} else {
										f.previewClipID = cl.ID
									}
									s.invalidate()
								})
							} else {
								ui.Text("▣").Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink3), style.Width(14))
							}
						} else {
							glyph := map[apps.ClipKind]string{apps.ClipText: "¶", apps.ClipLink: "↗", apps.ClipImage: "▣", apps.ClipFile: "▤"}[cl.Kind]
							ui.Text(glyph).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink3), style.Width(14))
						}
						ui.Column().Key("cp-"+cl.ID).Style(style.Grow(1), style.MinWidth(0), style.Cursor(style.CursorPointer)).
							Tooltip(s.tr("点击复制（图片点缩略图可放大预览）", "Click to copy (click thumbnail to preview)")).
							Label(dispPrev).Role(ui.RoleButton).Children(func() {
							ui.Text(dispPrev).Style(style.SingleLine(true))
							meta := s.localizeDayLabel(apps.DayLabel(cl.Used, true, now))
							if cl.Pinned {
								meta = s.tr("已置顶 · ", "Pinned · ") + meta
							}
							ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink3))
						}).OnClick(func() {
							s.recopyClip(cl)
							f.cardToast(s.tr("已复制", "Copied"), nil)
						})
						ui.Show(func() bool { return cl.Pinned || hovered.Get() }, func() {
							pin := s.tr("置顶", "Pin")
							pinIcon := iconPin
							pinSeed := theme.Seed(theme.SeedTerracotta)
							pinStyle := iconStyle{size: 26, fg: theme.Ink3, hover: theme.Paper2, iconPx: 14}
							if cl.Pinned {
								pin = s.tr("取消置顶", "Unpin")
								if hovered.Peek() {
									pinIcon = iconPinOff
								}
								pinStyle = iconStyle{size: 26, fg: pinSeed.Primary, hover: pinSeed.Container, on: pinSeed.Container, onFg: pinSeed.Primary, isOn: true, iconPx: 14}
							}
							iconBtn("pin"+cl.ID, pin, pinIcon, pinStyle).OnClick(func() {
								s.data.Clips.SetPinned(cl.ID, !cl.Pinned)
							})
						})
						ui.Show(hovered.Get, func() {
							ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Children(func() {
								if cl.Kind == apps.ClipText || cl.Kind == apps.ClipLink {
									iconBtn("ask"+cl.ID, s.tr("发给助理处理", "Ask the agent about this"), iconSpark, iconStyle{size: 26, fg: theme.Ink2, hover: theme.Paper2, iconPx: 14}).OnClick(func() {
										s.attachClip(cl)
									})
									iconBtn("note"+cl.ID, s.tr("存为笔记", "Save as note"), iconEdit, iconStyle{size: 26, fg: theme.Ink2, hover: theme.Paper2, iconPx: 14}).OnClick(func() {
										if _, _, err := s.data.Notes.Add(cl.Text, nil); err == nil {
											f.cardToast(s.tr("已存为笔记", "Saved as note"), nil)
											s.usage.log("clip_reuse", map[string]any{"how": "note"})
										}
									})
								}
								iconBtn("del"+cl.ID, s.tr("删除", "Delete"), iconClose, iconStyle{size: 26, fg: theme.Ink3, hover: theme.Paper2, turn: 90, iconPx: 13}).OnClick(func() {
									_, undo := s.data.Clips.Delete([]string{cl.ID})
									if f.previewClipID == cl.ID {
										f.previewClipID = ""
									}
									f.cardToast(s.tr("已从历史中删除", "Removed from history"), undo)
								})
							})
						})
					})
				}
				if len(list) > len(visibleList) {
					ui.Row().Key("clip-load-more-row").Style(style.Padding(8, 0), style.Justify(style.Center)).Children(func() {
						btnEl(
							fmt.Sprintf(s.tr("显示全部 %d 条记录", "Show all %d items"), len(list)),
							btnGhost, true,
						).Key("clip-load-more").OnClick(func() {
							if f.params == nil {
								f.params = map[string]string{}
							}
							f.params["all"] = "1"
							s.invalidate()
						})
					})
				}
			})
		})
		totalClips := s.data.Clips.Count()
		countText := s.tr(fmt.Sprintf("共 %d 条 · 保留 30 天", totalClips), fmt.Sprintf("%s · kept 30 days", countWord(totalClips, "item", "items")))
		if f.filter != 0 || strings.TrimSpace(q) != "" {
			countText = s.tr(fmt.Sprintf("显示 %d / 共 %d 条 · 保留 30 天", len(list), totalClips), fmt.Sprintf("%d of %d · kept 30 days", len(list), totalClips))
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			fine(countText).Style(style.Grow(1))
			if f.confirmClear {
				btnEl(s.tr("取消", "Cancel"), btnGhost, true).Key("clip-cancel-clear").OnClick(func() {
					f.confirmClear = false
					s.invalidate()
				})
				btnEl(s.tr("确认清空", "Clear all"), btnDanger, true).Key("clip-confirm-clear").OnClick(func() {
					n := s.data.Clips.Clear()
					f.confirmClear = false
					f.previewClipID = ""
					f.cardToast(s.tr(fmt.Sprintf("已清空 %d 条记录（保留已置顶）", n), fmt.Sprintf("Cleared %d items (pinned kept)", n)), nil)
				})
			} else {
				btnEl(s.tr("清空历史…", "Clear history…"), btnGhost, true).Key("clip-clear").OnClick(func() {
					f.confirmClear = true
					s.invalidate()
				})
			}
		})
	})
}

type clipThumbAsyncStore struct {
	mu              sync.Mutex
	thumbs          map[string]ui.ImageSource
	previews        map[string]ui.ImageSource
	pending         map[string]bool
	sem             chan struct{}
	notifyScheduled bool
}

var (
	clipThumbStoresMu sync.Mutex
	clipThumbStores   = map[*Shell]*clipThumbAsyncStore{}
)

func getClipThumbStore(s *Shell) *clipThumbAsyncStore {
	clipThumbStoresMu.Lock()
	defer clipThumbStoresMu.Unlock()
	st, ok := clipThumbStores[s]
	if !ok {
		st = &clipThumbAsyncStore{
			thumbs:   map[string]ui.ImageSource{},
			previews: map[string]ui.ImageSource{},
			pending:  map[string]bool{},
			sem:      make(chan struct{}, 2),
		}
		clipThumbStores[s] = st
	}
	return st
}

// decodeDownsampledClipBitmap decodes an image and immediately downsamples it
// into a compact RGBA buffer so 2048x1268 Retina screenshots occupy ~48 KB in
// the thumbnail cache instead of 10.4 MB each (preventing cache thrashing & GC stalls).
func decodeDownsampledClipBitmap(path string, maxW, maxH int) ui.ImageSource {
	data, err := readFile(path)
	if err != nil || len(data) == 0 {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		// Fallback to MyGo's decoder for formats outside stdlib (e.g. WebP).
		src, dErr := ui.DecodeImage(data)
		if dErr != nil {
			return nil
		}
		return src
	}
	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil
	}
	dstW, dstH := srcW, srcH
	if dstW > maxW || dstH > maxH {
		scaleW := float64(maxW) / float64(dstW)
		scaleH := float64(maxH) / float64(dstH)
		scale := min(scaleW, scaleH)
		dstW = max(1, int(float64(dstW)*scale+0.5))
		dstH = max(1, int(float64(dstH)*scale+0.5))
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	if nrgba, ok := img.(*image.NRGBA); ok {
		for y := 0; y < dstH; y++ {
			sy := b.Min.Y + (y*srcH)/dstH
			srcRowOff := (sy - nrgba.Rect.Min.Y) * nrgba.Stride
			dstRowOff := y * dst.Stride
			for x := 0; x < dstW; x++ {
				sx := b.Min.X + (x*srcW)/dstW
				si := srcRowOff + (sx-nrgba.Rect.Min.X)*4
				r := uint32(nrgba.Pix[si])
				g := uint32(nrgba.Pix[si+1])
				bl := uint32(nrgba.Pix[si+2])
				a := uint32(nrgba.Pix[si+3])
				di := dstRowOff + x*4
				dst.Pix[di] = uint8((r*a + 127) / 255)
				dst.Pix[di+1] = uint8((g*a + 127) / 255)
				dst.Pix[di+2] = uint8((bl*a + 127) / 255)
				dst.Pix[di+3] = uint8(a)
			}
		}
	} else if rgba, ok := img.(*image.RGBA); ok {
		for y := 0; y < dstH; y++ {
			sy := b.Min.Y + (y*srcH)/dstH
			srcRowOff := (sy - rgba.Rect.Min.Y) * rgba.Stride
			dstRowOff := y * dst.Stride
			for x := 0; x < dstW; x++ {
				sx := b.Min.X + (x*srcW)/dstW
				si := srcRowOff + (sx-rgba.Rect.Min.X)*4
				di := dstRowOff + x*4
				copy(dst.Pix[di:di+4], rgba.Pix[si:si+4])
			}
		}
	} else {
		for y := 0; y < dstH; y++ {
			sy := b.Min.Y + (y*srcH)/dstH
			dstRowOff := y * dst.Stride
			for x := 0; x < dstW; x++ {
				sx := b.Min.X + (x*srcW)/dstW
				r, g, bl, a := img.At(sx, sy).RGBA()
				di := dstRowOff + x*4
				dst.Pix[di] = uint8(r >> 8)
				dst.Pix[di+1] = uint8(g >> 8)
				dst.Pix[di+2] = uint8(bl >> 8)
				dst.Pix[di+3] = uint8(a >> 8)
			}
		}
	}
	return ui.NewBitmap(dst)
}

func (s *Shell) loadClipBitmap(path string, preview bool) ui.ImageSource {
	if path == "" {
		return nil
	}
	maxW, maxH, maxEntries := 128, 96, 512
	if preview {
		maxW, maxH, maxEntries = 960, 540, 24
	}
	st := getClipThumbStore(s)
	cacheKey := path
	if preview {
		cacheKey = "prev:" + path
	}

	st.mu.Lock()
	targetMap := st.thumbs
	if preview {
		targetMap = st.previews
	}
	if src, ok := targetMap[path]; ok {
		st.mu.Unlock()
		return src
	}
	// Headless ui.Tester runs synchronously so deterministic tests see thumbnails on frame 1.
	if s.panel == nil {
		st.mu.Unlock()
		src := decodeDownsampledClipBitmap(path, maxW, maxH)
		st.mu.Lock()
		if len(targetMap) >= maxEntries {
			evict := maxEntries / 3
			for k := range targetMap {
				delete(targetMap, k)
				if evict--; evict <= 0 {
					break
				}
			}
		}
		targetMap[path] = src
		st.mu.Unlock()
		return src
	}
	if st.pending[cacheKey] {
		st.mu.Unlock()
		return nil
	}
	st.pending[cacheKey] = true
	st.mu.Unlock()

	go func() {
		st.sem <- struct{}{}
		src := decodeDownsampledClipBitmap(path, maxW, maxH)
		<-st.sem

		st.mu.Lock()
		delete(st.pending, cacheKey)
		if len(targetMap) >= maxEntries {
			evict := maxEntries / 3
			for k := range targetMap {
				delete(targetMap, k)
				if evict--; evict <= 0 {
					break
				}
			}
		}
		targetMap[path] = src
		shouldNotify := !st.notifyScheduled
		if shouldNotify {
			st.notifyScheduled = true
		}
		st.mu.Unlock()

		if shouldNotify {
			time.Sleep(32 * time.Millisecond)
			st.mu.Lock()
			st.notifyScheduled = false
			st.mu.Unlock()
			s.onMain(func() {
				s.invalidate()
			})
		}
	}()
	return nil
}

// clipThumb lazily decodes and downsamples a 44x34 (@2x Retina) Clipboard thumbnail off the UI thread.
func (s *Shell) clipThumb(path string) ui.ImageSource {
	return s.loadClipBitmap(path, false)
}

// clipPreviewImage lazily decodes and downsamples a medium Clipboard preview image off the UI thread.
func (s *Shell) clipPreviewImage(path string) ui.ImageSource {
	return s.loadClipBitmap(path, true)
}

// recopyClip puts a clip back on the clipboard.
func (s *Shell) recopyClip(cl apps.Clip) {
	cap := apps.Captured{Text: cl.Text, Files: cl.Files, Source: cl.Source}
	switch cl.Kind {
	case apps.ClipText, apps.ClipLink:
		s.copyText(cl.Text)
	case apps.ClipFile:
		s.copyFiles(cl.Files)
	case apps.ClipImage:
		imgPath := s.data.Clips.ImagePath(cl)
		s.copyImage(imgPath)
		if imgPath != "" {
			if png, err := os.ReadFile(imgPath); err == nil && len(png) > 0 {
				cap.PNG = png
				cap.W = cl.W
				cap.H = cl.H
			}
		}
	}
	s.data.Clips.Add(cap) // moves it to the top (preserving image payload/hash)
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

func (f *fragment) snippets() {
	s := f.s
	qSig := s.strSig(f.inst+":q", &f.query)
	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		f.input("q", &f.query, s.tr("搜索常用片段", "Search snippets"), s.tr("搜索常用片段", "Search snippets")).Style(style.Grow(1))
		btnEl(s.tr("新建", "New"), btnPrimary, true).Key("sn-new").OnClick(func() {
			s.openSidecar(f, "snippet_edit", "new")
		})
	})
	ui.ScrollView().Key("rows").TrackScroll(f.pageScroll()).Style(style.Grow(1)).Children(func() {
		ui.Dynamic(func() {
			q := qSig.Get()
			if q == "" && f.query != "" {
				q = f.query
			}
			list := s.data.Snippets.List(q)
			ui.Column().Style(style.Gap(2)).Children(func() {
				if len(list) == 0 {
					emptyState(s.tr("保存你经常粘贴的文本：地址、签名、常用回复模板。", "Save texts you paste often: an address, a signature, a standard reply."))
				}
				for i, sn := range list {
					sn := sn
					hovered := ui.NewSignal(false)
					r := f.trow(sn.ID, i).OnHover(func(in bool) { hovered.Set(in) })
					f.rowFxStyle(r, sn.ID)
					r.Children(func() {
						ui.Column().Key("sn-cp-"+sn.ID).Style(style.Grow(1), style.MinWidth(0), style.Gap(1), style.Cursor(style.CursorPointer)).
							Tooltip(s.tr("点击复制或打开填写卡", "Click to copy or fill")).Label(sn.Title).Role(ui.RoleButton).Children(func() {
							ui.Text(sn.Title).Style(style.FontWeight(600), style.SingleLine(true))
							ui.Text(apps.Shorten(strings.Join(strings.Fields(sn.Text), " "), 60)).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.SingleLine(true))
						}).OnClick(func() {
							if flds := sn.Fields(); len(flds) > 0 {
								s.openSidecar(f, "snippet_fill", sn.ID)
								return
							}
							s.copyText(sn.Text)
							s.data.Snippets.Used(sn.ID)
							f.cardToast(s.tr("已复制", "Copied"), nil)
							s.action(f, "snippet:item:copied", fmt.Sprintf("user copied snippet %q", sn.Title))
						})
						ui.Show(hovered.Get, func() {
							ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Children(func() {
								iconButton("ed"+sn.ID, "Edit", "✎").OnClick(func() {
									s.openSidecar(f, "snippet_edit", sn.ID)
								})
								iconButton("del"+sn.ID, "Delete", "✕").OnClick(func() {
									_, undo := s.data.Snippets.Delete([]string{sn.ID})
									f.cardToast(s.tr("已删除片段", "Snippet deleted"), undo)
								})
							})
						})
					})
				}
			})
		})
	})
}

// ---------- today ----------

func (f *fragment) today() {
	s := f.s
	now := s.data.Now()
	i := 0
	todoRow := func(td apps.Todo) {
		f.todoRow(td, i, now)
		i++
	}
	if f.params["mode"] == "review" {
		r := s.data.Review()
		ui.ScrollView().Style(style.Grow(1)).Children(func() {
			ui.Column().Style(style.Gap(2)).Children(func() {
				section(fmt.Sprintf("Done today (%d)", len(r.Done)))
				if len(r.Done) == 0 {
					fine("Nothing ticked off yet.")
				}
				for _, td := range r.Done {
					todoRow(td)
				}
				if len(r.Focus) > 0 {
					var total time.Duration
					for _, x := range r.Focus {
						total += x.Length
					}
					section("Focus")
					ui.Textf("%d sessions, %s", len(r.Focus), humanDur(total))
				}
				section(fmt.Sprintf("Still open (%d)", len(r.StillOpen)))
				for _, td := range r.StillOpen {
					todoRow(td)
				}
			})
		})
		if len(r.StillOpen) > 0 {
			btnEl("Move open ones to tomorrow", btnPrimary, true).Key("rev-move").OnClick(func() {
				var ids []string
				for _, td := range r.StillOpen {
					ids = append(ids, td.ID)
				}
				if undo, err := s.data.MoveToTomorrow(ids); err == nil {
					s.action(f, "todo:items:moved", fmt.Sprintf("user moved %d todos to tomorrow", len(ids)))
					f.cardToast(fmt.Sprintf("Moved %d to tomorrow", len(ids)), undo)
				}
				s.usage.log("today_card", map[string]any{"which": "review", "action": "move"})
			})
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
	ui.Row().Key("today-hero").Style(style.Align(style.Center), style.Gap(10)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Gap(4)).Children(func() {
			ui.Text(now.Format("Monday, Jan 2")).Style(style.Font(theme.Display), style.FontSize(17.5), style.FontWeight(600), style.LetterSpacing(-0.32))
			statusPill(fmt.Sprintf("%d open · %d upcoming", openN, len(b.Reminders)), theme.OkBg, theme.OkFg).Style(style.AlignSelf(style.Start))
		})
		kit.CookieHero("today-cookie", tealSeed, 52, s.tr("查看待办清单", "Open Todos"), false, now, func() {
			ui.Textf("%d%%", pct).Style(style.Font(theme.Display), style.FontSize(12.5), style.FontWeight(600), style.TextColor(tealSeed.OnPrimary), style.FontFeatures("tnum"))
		}).OnClick(func() {
			f.visit("todo:list")
		})
	})
	// Two Fig 2-style SparklineKPI tiles (Teal Seed).
	ui.Row().Key("today-kpis").Style(style.Gap(8)).Children(func() {
		kit.SparklineKPI("tk1", tealSeed, "Completed", fmt.Sprint(doneN), fmt.Sprintf("/%d", max(1, totalN)), "today's pace", []float32{0.5, 1.0, 1.3, float32(max(1, doneN))})
		kit.SparklineKPI("tk2", tealSeed, "Upcoming", fmt.Sprint(len(b.Reminders)), "rem", fmt.Sprintf("%d timers", len(b.Timers)), []float32{1, 1.4, 1.1, float32(max(1, len(b.Reminders)+1))})
	})
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(2)).Children(func() {
			if b.Empty() {
				emptyState("A clear day. Add a todo or set a reminder.")
			}
			if len(b.Overdue) > 0 {
				section(fmt.Sprintf("Overdue (%d)", len(b.Overdue)))
				for _, td := range b.Overdue {
					todoRow(td)
				}
			}
			if len(b.DueToday) > 0 {
				section(fmt.Sprintf("Due today (%d)", len(b.DueToday)))
				for _, td := range b.DueToday {
					todoRow(td)
				}
			}
			if len(b.Reminders) > 0 {
				section("Reminders")
				for _, r := range b.Reminders {
					ui.Column().Key(r.ID).Style(style.Gap(4), style.Padding(8, 10), style.Radius(14), style.Background(theme.Paper2)).Children(func() {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							kit.SeedPill(r.At.In(now.Location()).Format("15:04"), tealSeed)
							ui.Text(r.Text).Style(style.FontWeight(600), style.Grow(1), style.SingleLine(true))
						})
						kit.WavyProgress("rw"+r.ID, tealSeed, 0.55, false, now)
					})
				}
			}
			if len(b.Timers) > 0 {
				section("Running")
				for _, tm := range b.Timers {
					ui.Text(tm.Title() + " · " + apps.FormatClock(tm.Remaining(now)) + " left").Key(tm.ID).Style(style.Padding(4, 8))
				}
			}
			if len(b.CarriedOver) > 0 {
				section(fmt.Sprintf("Carried over (%d)", len(b.CarriedOver)))
				for _, td := range b.CarriedOver {
					todoRow(td)
				}
			}
		})
	})
	ui.Row().Style(style.Gap(6)).Children(func() {
		btnEl("Plan my day", btnPrimary, true).Key("today-plan").OnClick(func() {
			ch, _ := s.reg.Chip("todo:plan-day", "", nil, "today")
			s.usage.log("today_card", map[string]any{"which": "brief", "action": "plan"})
			s.runChip(ch)
		})
		if first, ok := b.First(); ok {
			first := first
			btnEl("Focus on the first one", btnPlain, true).Key("today-focus").OnClick(func() {
				if _, err := s.data.Timers.Start(apps.DefaultFocus, first.Title, apps.KindFocus); err == nil {
					s.usage.log("today_card", map[string]any{"which": "brief", "action": "focus"})
					f.visit("timer:list")
				}
			})
		}
	})
}
