package shell

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/theme"
)

// calendarView renders `calendar:view` (396×560 mobile-adapted card):
//   - Top: Interactive 7-column Monthly Calendar Grid (prev/next month, Today,
//     per-day Event/Todo/Reminder indicator dots, click any date to inspect)
//   - Bottom: Linked Day Agenda / All Upcoming list (events + dated todos + reminders)
//   - Quick jump buttons to standalone wide `calendar:gantt`, `todo:list`, and `reminder:list`.
func (f *fragment) calendarView() {
	s := f.s
	if f.fields == nil {
		f.fields = map[string]string{}
	}
	seed := theme.Seed(theme.SeedIris)

	ui.Column().Key("cal-root").Style(style.Grow(1), style.MinHeight(0), style.Gap(8)).Children(func() {
		lookDynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			now := s.data.Now()

			// Top bar: quick jumps to Gantt / Todos / Reminders + Add Event button
			ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
				mini("cal-open-gantt", s.tr("甘特图 ↗", "Gantt ↗")).OnClick(func() {
					s.openFragment("calendar:gantt", nil, "user")
				})
				mini("cal-jump-todo", s.tr("待办", "Todos")).OnClick(func() {
					s.openFragment("todo:list", nil, "user")
				})
				mini("cal-jump-rem", s.tr("提醒", "Alerts")).OnClick(func() {
					s.openFragment("reminder:list", nil, "user")
				})
				ui.Box().Style(style.Grow(1))
				adding := f.fields["add_ev"] == "1"
				addLbl := s.tr("+ 日程", "+ Event")
				if adding {
					addLbl = s.tr("取消", "Cancel")
				}
				ui.Box().Key("cal-add-toggle").Style(
					style.Padding(4, 10), style.Radius(999), style.Background(seed.Primary),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(addLbl).Children(func() {
					ui.Text(addLbl).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(seed.OnPrimary), style.SingleLine(true))
				}).OnClick(func() {
					if adding {
						f.fields["add_ev"] = ""
					} else {
						selDay := f.selectedCalDay(now)
						f.fields["ev_date"] = selDay.Format("2006-01-02") + " 10:00"
						s.setStr(f.inst+":cal-date", nil, f.fields["ev_date"])
						f.fields["add_ev"] = "1"
					}
					s.invalidate()
				})
			})

			if f.fields["add_ev"] == "1" {
				f.calendarQuickAdd(seed)
			}
		})

		ui.ScrollView().Key("cal-scroll").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			lookDynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				now := s.data.Now()
				ui.Column().Style(style.Gap(10), style.Padding(0, 4, 12, 0)).Children(func() {
					f.calendarMonthGrid(now, seed)
					f.calendarLinkedAgenda(now, seed)
				})
			})
		})
	})
}

// calendarGanttView renders `calendar:gantt` as its own dedicated wide horizontal
// timeline card (620×490) so it never squeezes or resizes `calendar:view`, and
// can be placed side-by-side with the Monthly Calendar card.
func (f *fragment) calendarGanttView() {
	s := f.s
	if f.fields == nil {
		f.fields = map[string]string{}
	}
	seed := theme.Seed(theme.SeedIris)

	ui.Column().Key("gantt-root").Style(style.Grow(1), style.MinHeight(0), style.Gap(8)).Children(func() {
		lookDynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			now := s.data.Now()

			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				mini("gantt-open-cal", s.tr("月历 ↗", "Calendar ↗")).OnClick(func() {
					s.openFragment("calendar:view", nil, "user")
				})
				mini("gantt-open-todo", s.tr("待办", "Todos")).OnClick(func() {
					s.openFragment("todo:list", nil, "user")
				})
				mini("gantt-open-rem", s.tr("提醒", "Alerts")).OnClick(func() {
					s.openFragment("reminder:list", nil, "user")
				})
				ui.Box().Style(style.Grow(1))
				adding := f.fields["add_ev"] == "1"
				addLbl := s.tr("+ 日程", "+ Event")
				if adding {
					addLbl = s.tr("取消", "Cancel")
				}
				ui.Box().Key("gantt-add-toggle").Style(
					style.Padding(4, 10), style.Radius(999), style.Background(seed.Primary),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(addLbl).Children(func() {
					ui.Text(addLbl).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(seed.OnPrimary), style.SingleLine(true))
				}).OnClick(func() {
					if adding {
						f.fields["add_ev"] = ""
					} else {
						f.fields["ev_date"] = now.Format("2006-01-02") + " 10:00"
						s.setStr(f.inst+":cal-date", nil, f.fields["ev_date"])
						f.fields["add_ev"] = "1"
					}
					s.invalidate()
				})
			})

			if f.fields["add_ev"] == "1" {
				f.calendarQuickAdd(seed)
			}
		})

		ui.ScrollView().Key("gantt-scroll").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			lookDynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				f.calendarGanttBody()
			})
		})
	})
}

func (f *fragment) selectedCalDay(now time.Time) time.Time {
	if raw := f.fields["cal_sel"]; raw != "" {
		if t, err := time.ParseInLocation("2006-01-02", raw, now.Location()); err == nil {
			return t
		}
	}
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
}

func (f *fragment) viewedCalMonth(now time.Time) time.Time {
	if raw := f.fields["cal_ym"]; raw != "" {
		if t, err := time.ParseInLocation("2006-01", raw, now.Location()); err == nil {
			return t
		}
	}
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
}

// calendarMonthGrid renders a crisp 7-column Monday-first Monthly Calendar Grid
// with per-day Event (iris), Todo (moss), and Reminder (ochre) indicator dots.
func (f *fragment) calendarMonthGrid(now time.Time, seed theme.SeedPalette) {
	s := f.s
	monthStart := f.viewedCalMonth(now)
	selDay := f.selectedCalDay(now)
	todayKey := now.Format("2006-01-02")
	selKey := selDay.Format("2006-01-02")

	// Monday-first grid offset: Mon=0 .. Sun=6.
	wd := (int(monthStart.Weekday()) + 6) % 7
	gridStart := monthStart.AddDate(0, 0, -wd)
	// Determine 5 vs 6 rows cleanly so there's no wasted empty bottom row.
	nextMonth := monthStart.AddDate(0, 1, 0)
	daysInMonth := int(nextMonth.Sub(monthStart).Hours() / 24)
	rows := 5
	if wd+daysInMonth > 35 {
		rows = 6
	}
	gridEnd := gridStart.AddDate(0, 0, rows*7)

	// Precompute day indicator dots in O(N).
	type dayDots struct {
		ev, td, rm bool
	}
	dots := map[string]dayDots{}
	markRange := func(st, en time.Time, kind string) {
		if en.Before(gridStart) || !st.Before(gridEnd) {
			return
		}
		cur := time.Date(st.Year(), st.Month(), st.Day(), 0, 0, 0, 0, now.Location())
		last := time.Date(en.Year(), en.Month(), en.Day(), 0, 0, 0, 0, now.Location())
		if cur.Before(gridStart) {
			cur = gridStart
		}
		if !last.Before(gridEnd) {
			last = gridEnd.AddDate(0, 0, -1)
		}
		for !cur.After(last) {
			k := cur.Format("2006-01-02")
			d := dots[k]
			switch kind {
			case "ev":
				d.ev = true
			case "td":
				d.td = true
			case "rm":
				d.rm = true
			}
			dots[k] = d
			cur = cur.AddDate(0, 0, 1)
		}
	}
	if s.data != nil {
		if s.data.Calendar != nil {
			for _, ev := range s.data.Calendar.InRange(gridStart, gridEnd) {
				en := ev.EndAt
				if ev.AllDay && en.Hour() == 0 && en.Minute() == 0 && en.After(ev.StartAt) {
					en = en.Add(-time.Minute)
				}
				markRange(ev.StartAt, en, "ev")
			}
		}
		if s.data.Todos != nil {
			for _, td := range s.data.Todos.List(apps.FilterOpen) {
				if td.Due != nil {
					markRange(*td.Due, *td.Due, "td")
				} else if td.StartAt != nil {
					markRange(*td.StartAt, *td.StartAt, "td")
				}
			}
		}
		if s.data.Reminders != nil {
			for _, rm := range s.data.Reminders.Upcoming() {
				markRange(rm.At, rm.At, "rm")
			}
		}
	}

	moss := theme.Seed(theme.SeedMoss)
	ochre := theme.Seed(theme.SeedOchre)

	monthTitle := fmt.Sprintf("%d年 %d月", monthStart.Year(), int(monthStart.Month()))
	if !s.isZH() {
		monthTitle = monthStart.Format("January 2006")
	}

	ui.Column().Key("cal-month-card").Style(
		style.Padding(10), style.Radius(16), style.Gap(6),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		// Month header: < 2026年 12月 > + 今天
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Box().Key("cal-prev-m").Style(
				style.Width(26), style.Height(26), style.Radius(13), style.Background(theme.Elevated),
				style.Hover(style.Background(seed.Container)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("上个月", "Previous month")).Children(func() {
				ui.Icon(lucide.ChevronLeft()).Style(style.FontSize(13), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
			}).OnClick(func() {
				f.fields["cal_ym"] = monthStart.AddDate(0, -1, 0).Format("2006-01")
				s.invalidate()
			})
			ui.Box().Style(style.Grow(1)).Children(func() {
				ui.Text(monthTitle).Style(style.Font(theme.Display), style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Margin(style.AutoMargin))
			})
			mini("cal-today-btn", s.tr("今天", "Today")).OnClick(func() {
				f.fields["cal_ym"] = now.Format("2006-01")
				f.fields["cal_sel"] = todayKey
				f.fields["cal_list_mode"] = "day"
				s.invalidate()
			})
			ui.Box().Key("cal-next-m").Style(
				style.Width(26), style.Height(26), style.Radius(13), style.Background(theme.Elevated),
				style.Hover(style.Background(seed.Container)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("下个月", "Next month")).Children(func() {
				ui.Icon(lucide.ChevronRight()).Style(style.FontSize(13), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
			}).OnClick(func() {
				f.fields["cal_ym"] = monthStart.AddDate(0, 1, 0).Format("2006-01")
				s.invalidate()
			})
		})

		// 7-column weekday header
		weekLabels := []string{"一", "二", "三", "四", "五", "六", "日"}
		if !s.isZH() {
			weekLabels = []string{"Mo", "Tu", "We", "Th", "Fr", "Sa", "Su"}
		}
		ui.Row().Style(style.Gap(2)).Children(func() {
			for idx, wl := range weekLabels {
				col := theme.Ink3
				if idx >= 5 {
					col = theme.Ink3.Alpha(0.7)
				}
				ui.Box().Style(style.Grow(1), style.Height(18)).Children(func() {
					ui.Text(wl).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(col), style.Margin(style.AutoMargin))
				})
			}
		})

		// Calendar day cells
		for r := 0; r < rows; r++ {
			ui.Row().Key(fmt.Sprintf("cal-wk-%d", r)).Style(style.Gap(2)).Children(func() {
				for col := 0; col < 7; col++ {
					dt := gridStart.AddDate(0, 0, r*7+col)
					dk := dt.Format("2006-01-02")
					inMonth := dt.Month() == monthStart.Month()
					isToday := dk == todayKey
					isSel := dk == selKey
					dd := dots[dk]

					cellBg := style.Transparent
					txtCol := theme.Ink
					fw := style.FontWeight(600)
					if !inMonth {
						txtCol = theme.Ink3.Alpha(0.45)
						fw = style.FontWeight(500)
					}
					if isSel {
						cellBg = seed.Primary
						txtCol = seed.OnPrimary
						fw = style.FontWeight(600)
					} else if isToday {
						cellBg = seed.Container
						txtCol = seed.Primary
						fw = style.FontWeight(600)
					}

					cellSt := style.Of(
						style.Grow(1), style.Height(36), style.Radius(10),
						style.Background(cellBg), style.Cursor(style.CursorPointer),
						style.Align(style.Center), style.Justify(style.Center), style.Gap(2),
					)
					if !isSel {
						cellSt = style.Of(cellSt, style.Hover(style.Background(theme.Elevated)))
					}
					ui.Column().Key("cd-"+dk).Style(cellSt).Role(ui.RoleButton).Label(dk).Children(func() {
						ui.Text(fmt.Sprintf("%d", dt.Day())).Style(style.FontSize(11.5), fw, style.TextColor(txtCol), style.FontFeatures("tnum"))
						ui.Row().Style(style.Gap(2), style.Height(5), style.Align(style.Center)).Children(func() {
							dotCol := func(c style.Color) style.Color {
								if isSel {
									return seed.OnPrimary
								}
								return c
							}
							if dd.ev {
								ui.Box().Style(style.Width(4), style.Height(4), style.Radius(2), style.Background(dotCol(seed.Primary)))
							}
							if dd.td {
								ui.Box().Style(style.Width(4), style.Height(4), style.Radius(2), style.Background(dotCol(moss.Primary)))
							}
							if dd.rm {
								ui.Box().Style(style.Width(4), style.Height(4), style.Radius(2), style.Background(dotCol(ochre.Primary)))
							}
						})
					}).OnClick(func() {
						f.fields["cal_sel"] = dk
						f.fields["cal_ym"] = dt.Format("2006-01")
						f.fields["cal_list_mode"] = "day"
						if f.fields["add_ev"] == "1" {
							f.fields["ev_date"] = dk + " 10:00"
							s.setStr(f.inst+":cal-date", nil, f.fields["ev_date"])
						}
						s.invalidate()
					})
				}
			})
		}

		// Tiny dot legend
		ui.Row().Style(style.Gap(10), style.Align(style.Center), style.Padding(2, 2, 0, 2)).Children(func() {
			ui.Box().Style(style.Grow(1))
			for _, lg := range []struct {
				c style.Color
				t string
			}{
				{seed.Primary, s.tr("日程", "Event")},
				{moss.Primary, s.tr("待办", "Todo")},
				{ochre.Primary, s.tr("提醒", "Alert")},
			} {
				ui.Row().Style(style.Gap(3), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Width(5), style.Height(5), style.Radius(3), style.Background(lg.c))
					ui.Text(lg.t).Style(style.FontSize(9.5), style.TextColor(theme.Ink3))
				})
			}
		})
	})
}

func (f *fragment) calendarQuickAdd(seed theme.SeedPalette) {
	s := f.s
	titleDraft := f.fields["ev_title"]
	dateDraft := f.fields["ev_date"]
	if dateDraft == "" {
		dateDraft = f.selectedCalDay(s.data.Now()).Format("2006-01-02") + " 10:00"
		f.fields["ev_date"] = dateDraft
	}
	durDraft := f.fields["ev_dur"]
	if durDraft == "" {
		durDraft = "1h"
		f.fields["ev_dur"] = durDraft
	}

	titleSig := s.strSig(f.inst+":cal-title", &titleDraft)
	dateSig := s.strSig(f.inst+":cal-date", &dateDraft)
	durSig := s.strSig(f.inst+":cal-dur", &durDraft)

	submit := func() {
		title := strings.TrimSpace(titleSig.Peek())
		if title == "" {
			return
		}
		rawDate := strings.TrimSpace(dateSig.Peek())
		now := s.data.Now()
		st := now.Add(time.Hour)
		allDay := false
		for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02"} {
			if t, err := time.ParseInLocation(layout, rawDate, now.Location()); err == nil {
				st = t
				allDay = layout == "2006-01-02"
				break
			}
		}
		en := st.Add(time.Hour)
		if d, err := time.ParseDuration(strings.TrimSpace(durSig.Peek())); err == nil && d > 0 {
			en = st.Add(d)
		} else if strings.HasSuffix(strings.TrimSpace(durSig.Peek()), "d") {
			var days int
			if _, err := fmt.Sscanf(strings.TrimSpace(durSig.Peek()), "%dd", &days); err == nil && days > 0 {
				en = st.AddDate(0, 0, days)
				allDay = true
			}
		}
		var projID string
		if mounts := s.SessionMountedProjects(s.sess.activeID); len(mounts) > 0 {
			projID = mounts[0]
		}
		ev, err := s.data.Calendar.Add(apps.NewCalendarEvent{
			Title:     title,
			StartAt:   st,
			EndAt:     en,
			AllDay:    allDay,
			Category:  "meeting",
			ProjectID: projID,
		})
		if err != nil {
			s.toast(err.Error())
			return
		}
		f.fields["ev_title"] = ""
		titleSig.Set("")
		f.fields["add_ev"] = ""
		f.fields["cal_sel"] = st.Format("2006-01-02")
		f.fields["cal_ym"] = st.Format("2006-01")
		s.toast(s.tr("已添加日程：", "Added event: ") + ev.Title)
		s.invalidate()
	}

	ui.Column().Key("cal-add-form").Style(
		style.Padding(10), style.Radius(14), style.Gap(6),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		s.bindInput(f.inst+":cal-title", &titleDraft, func(v string) { f.fields["ev_title"] = v }).
			Placeholder(s.tr("日程名称，如 客户条款谈判 / 尽调里程碑…", "Event title…")).
			OnSubmit(submit).Key("cal-in-title").Label(s.tr("日程名称", "Title")).Style(fieldStyle())
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			s.bindInput(f.inst+":cal-date", &dateDraft, func(v string) { f.fields["ev_date"] = v }).
				Placeholder("2026-12-09 10:00").Key("cal-in-date").Label(s.tr("开始时间", "Start")).Style(fieldStyle(), style.Grow(1))
			s.bindInput(f.inst+":cal-dur", &durDraft, func(v string) { f.fields["ev_dur"] = v }).
				Placeholder("1h / 3d").Key("cal-in-dur").Label(s.tr("时长", "Duration")).Style(fieldStyle(), style.Width(76))
			btnEl(s.tr("保存", "Save"), btnPrimary, true).Key("cal-in-save").OnClick(submit)
		})
	})
}

// calendarLinkedAgenda renders the bottom linked list under the Monthly Grid:
// toggles cleanly between Selected Day (events + todos + reminders for that date)
// and All Upcoming (30-day event list).
func (f *fragment) calendarLinkedAgenda(now time.Time, seed theme.SeedPalette) {
	s := f.s
	selDay := f.selectedCalDay(now)
	selKey := selDay.Format("2006-01-02")
	dayEnd := selDay.Add(24*time.Hour - time.Nanosecond)
	mode := f.fields["cal_list_mode"]
	if mode == "" {
		mode = "day"
	}

	dayEvents := s.data.Calendar.InRange(selDay, dayEnd)
	upcomingEvents := s.data.Calendar.Upcoming(30)

	var dayTodos []apps.Todo
	for _, td := range s.data.Todos.List(apps.FilterAll) {
		if td.Due != nil && td.Due.In(now.Location()).Format("2006-01-02") == selKey {
			dayTodos = append(dayTodos, td)
		} else if td.StartAt != nil && td.StartAt.In(now.Location()).Format("2006-01-02") == selKey {
			dayTodos = append(dayTodos, td)
		}
	}
	var dayRems []apps.Reminder
	for _, rm := range s.data.Reminders.All() {
		if rm.At.In(now.Location()).Format("2006-01-02") == selKey {
			dayRems = append(dayRems, rm)
		}
	}

	dayCount := len(dayEvents) + len(dayTodos) + len(dayRems)
	dayTabIdx := 0
	if mode == "upcoming" {
		dayTabIdx = 1
	}

	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		segSeed("cal-list-mode", seed, dayTabIdx, func(next int) {
			if next == 0 {
				f.fields["cal_list_mode"] = "day"
			} else {
				f.fields["cal_list_mode"] = "upcoming"
			}
			s.invalidate()
		},
			fmt.Sprintf(s.tr("%s 当日 (%d)", "%s (%d)"), selDay.Format("01/02"), dayCount),
			fmt.Sprintf(s.tr("全部近期 (%d)", "Upcoming (%d)"), len(upcomingEvents)),
		)
	})

	if mode == "upcoming" {
		if len(upcomingEvents) == 0 {
			ui.Box().Style(style.Padding(12), style.Radius(14), style.Background(theme.Paper2.Alpha(0.7))).Children(func() {
				ui.Text(s.tr("未来 30 天暂无日程 · 点击右上角「+ 日程」新建，或在月历上点选日期", "No upcoming events in the next 30 days.")).
					Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.LineHeight(1.4))
			})
			return
		}
		for _, ev := range upcomingEvents {
			f.renderCalendarEventCard(ev, now)
		}
		return
	}

	// Selected-day unified view: Events + Dated Todos + Reminders
	if dayCount == 0 {
		ui.Box().Style(style.Padding(12), style.Radius(14), style.Background(theme.Paper2.Alpha(0.7))).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("%s 暂无安排 · 点右上角「+ 日程」直接为当天新建日程", "Nothing scheduled on %s — click + Event to add one."), selDay.Format("01月02日"))).
				Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.LineHeight(1.4))
		})
		return
	}

	for _, ev := range dayEvents {
		f.renderCalendarEventCard(ev, now)
	}
	moss := theme.Seed(theme.SeedMoss)
	for _, td := range dayTodos {
		td := td
		ui.Row().Key("cd-td-"+td.ID).Style(
			style.Padding(8, 10), style.Radius(12), style.Gap(8), style.Align(style.Center),
			style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			f.checkbox("calck-"+td.ID, td.Title, td.Done).OnClick(func() {
				_, _, _ = s.data.Todos.SetDone([]string{td.ID}, !td.Done)
				s.invalidate()
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
				tSt := style.Of(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
				if td.Done {
					tSt = style.Of(tSt, style.TextColor(theme.Ink3), style.Strikethrough(true))
				}
				ui.Text(td.Title).Style(tSt)
				ui.Text(s.tr("待办截止", "Todo due")).Style(style.FontSize(10), style.TextColor(moss.Primary))
			})
		})
	}
	ochre := theme.Seed(theme.SeedOchre)
	for _, rm := range dayRems {
		rm := rm
		ui.Row().Key("cd-rm-"+rm.ID).Style(
			style.Padding(8, 10), style.Radius(12), style.Gap(8), style.Align(style.Center),
			style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Icon(lucide.Bell()).Style(style.FontSize(13), style.TextColor(ochre.Primary), style.NoShrink(true))
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
				ui.Text(rm.Text).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
				ui.Text(fmt.Sprintf(s.tr("提醒 · %s", "Alert · %s"), rm.At.Format("15:04"))).Style(style.FontSize(10), style.TextColor(ochre.Primary))
			})
		})
	}
}

func (f *fragment) renderCalendarEventCard(ev apps.CalendarEvent, now time.Time) {
	s := f.s
	evSeed := theme.Seed(ev.Seed)
	ui.Column().Key("ag-ev-"+ev.ID).Style(
		style.Padding(10, 12), style.Radius(14), style.Gap(5),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Key("ag-ev-hdr-"+ev.ID).Style(style.Gap(8), style.Align(style.Center), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(ev.Title).Children(func() {
			ui.Box().Style(style.Width(4), style.Height(28), style.Radius(2), style.Background(evSeed.Primary), style.NoShrink(true))
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(ev.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
				timeStr := fmt.Sprintf("%s → %s", ev.StartAt.Format("01-02 15:04"), ev.EndAt.Format("15:04"))
				if ev.AllDay || ev.EndAt.Sub(ev.StartAt) >= 20*time.Hour {
					timeStr = fmt.Sprintf("%s → %s", ev.StartAt.Format("01-02"), ev.EndAt.Format("01-02"))
				}
				meta := timeStr + " · " + ev.Category
				if ev.ProjectID != "" {
					meta += " · #" + ev.ProjectID
				}
				if ev.Location != "" {
					meta += " · " + ev.Location
				}
				ui.Text(meta).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
			})
		}).OnClick(func() {
			s.openSidecar(f, "calendar_event", ev.ID)
		})
		if len(ev.LinkedTodoIDs) > 0 || len(ev.LinkedReminderIDs) > 0 {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				if len(ev.LinkedTodoIDs) > 0 {
					statusPill(fmt.Sprintf(s.tr("关联待办 %d", "%d todos"), len(ev.LinkedTodoIDs)), evSeed.Container, evSeed.Primary)
				}
				if len(ev.LinkedReminderIDs) > 0 {
					statusPill(fmt.Sprintf(s.tr("关联提醒 %d", "%d alerts"), len(ev.LinkedReminderIDs)), theme.Elevated, theme.Ink2)
				}
			})
		}
		ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Grow(1))
			mini("ev-mkrem-"+ev.ID, s.tr("+ 15分前提醒", "+ Alert")).OnClick(func() {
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
			mini("ev-mktodo-"+ev.ID, s.tr("+ 关联待办", "+ Todo")).OnClick(func() {
				st := ev.StartAt
				if added, _, err := s.data.Todos.Add(apps.NewTodo{Title: s.tr("准备：", "Prep: ") + ev.Title, Due: &st, DueTime: !ev.AllDay}); err == nil && len(added) > 0 {
					_ = s.data.Calendar.LinkTodo(ev.ID, added[0].ID)
					if ev.ProjectID != "" {
						_, _ = s.data.Todos.SetScheduleMeta(added[0].ID, nil, nil, ev.ProjectID, "", nil)
					}
					s.toast(s.tr("已生成关联待办", "Created linked todo"))
					s.invalidate()
				}
			})
			mini("ev-del-"+ev.ID, s.tr("删除", "Del")).OnClick(func() {
				_, _ = s.data.Calendar.Delete([]string{ev.ID})
				s.invalidate()
			})
		})
	})
}

func (f *fragment) ganttDays() int {
	switch f.fields["gantt_zoom"] {
	case "7":
		return 7
	case "30":
		return 30
	}
	return 14
}

func (f *fragment) calendarGanttBody() {
	s := f.s
	now := s.data.Now()
	days := f.ganttDays()
	projFilter := f.fields["gantt_proj"]

	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	winStart := todayStart.AddDate(0, 0, -1)
	winEnd := winStart.AddDate(0, 0, days)
	totalSecs := winEnd.Sub(winStart).Seconds()
	if totalSecs <= 0 {
		totalSecs = 1
	}

	items := s.data.GanttTimeline(winStart, winEnd, projFilter)

	var projIDs []string
	if s.mem != nil {
		for _, p := range s.mem.ListProjects(false) {
			projIDs = append(projIDs, p.ID)
		}
	}
	for _, it := range items {
		if it.ProjectID != "" && !slices.Contains(projIDs, it.ProjectID) {
			projIDs = append(projIDs, it.ProjectID)
		}
	}

	seed := theme.Seed(theme.SeedIris)
	cardW := 620
	if f.userSize != nil && f.userSize[0] > 0 {
		cardW = f.userSize[0]
	} else if f.placed != nil && f.placed.Width > 0 {
		cardW = f.placed.Width
	}
	availW := float64(max(360, cardW-56))
	labelW := clampFloat(availW*0.28, 120, 158)
	trackW := availW - labelW - 16
	if trackW < 220 {
		trackW = 220
	}

	ui.Column().Key("gantt-body").Style(style.Gap(8), style.Padding(0, 4, 12, 0)).Children(func() {
		// Zoom & legend bar
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			for _, z := range []struct {
				val, lbl string
			}{
				{"7", s.tr("7 天", "7d")},
				{"14", s.tr("14 天", "14d")},
				{"30", s.tr("30 天", "30d")},
			} {
				z := z
				active := (z.val == "14" && f.fields["gantt_zoom"] == "") || f.fields["gantt_zoom"] == z.val
				bg, fg := theme.Paper2, theme.Ink2
				if active {
					bg, fg = seed.Primary, seed.OnPrimary
				}
				ui.Box().Key("gz-"+z.val).Style(
					style.Padding(3, 8), style.Radius(999), style.Background(bg),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(z.lbl).Children(func() {
					ui.Text(z.lbl).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
				}).OnClick(func() {
					f.fields["gantt_zoom"] = z.val
					s.invalidate()
				})
			}
			ui.Box().Style(style.Grow(1))
			ui.Text(s.tr("● 日程  ■ 待办  ◆ 提醒", "● Event  ■ Todo  ◆ Alert")).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.SingleLine(true))
		})

		if len(projIDs) > 0 {
			ui.Row().Style(style.Gap(5), style.Wrap(true)).Children(func() {
				abg, afg := theme.Paper2, theme.Ink2
				if projFilter == "" {
					abg, afg = seed.Container, seed.Primary
				}
				ui.Box().Key("gp-all").Style(style.Padding(2, 8), style.Radius(999), style.Background(abg), style.Cursor(style.CursorPointer)).
					Role(ui.RoleButton).Label("All projects").Children(func() {
					ui.Text(s.tr("全部项目", "All")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(afg), style.SingleLine(true))
				}).OnClick(func() {
					f.fields["gantt_proj"] = ""
					s.invalidate()
				})
				for _, pid := range projIDs {
					pid := pid
					bg, fg := theme.Paper2, theme.Ink2
					if projFilter == pid {
						bg, fg = seed.Container, seed.Primary
					}
					ui.Box().Key("gp-"+pid).Style(style.Padding(2, 8), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer)).
						Role(ui.RoleButton).Label(pid).Children(func() {
						ui.Text("#"+pid).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						f.fields["gantt_proj"] = pid
						s.invalidate()
					})
				}
			})
		}

		// Pixel-aligned timeline date scale header
		tickCount := 6
		todayFrac := todayStart.Sub(winStart).Seconds() / totalSecs
		todayPx := float32(todayFrac * trackW)

		ui.Row().Key("gantt-hdr").Style(
			style.Padding(6, 8), style.Radius(10), style.Background(theme.Paper2),
			style.Gap(8), style.Align(style.Center),
		).Children(func() {
			ui.Text(s.tr("事项 / 项目", "Item / Project")).Style(style.Width(float32(labelW)), style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.Ink3), style.NoShrink(true))
			ui.Box().Style(style.Width(float32(trackW)), style.Height(18), style.NoShrink(true)).Children(func() {
				if todayFrac >= 0 && todayFrac <= 0.92 {
					lx := clampFloat(todayFrac*trackW-10, 0, trackW-28)
					ui.Text(s.tr("今天", "Today")).Style(
						style.Position(style.Absolute), style.Left(float32(lx)), style.Top(2),
						style.FontSize(10), style.FontWeight(600), style.TextColor(seed.Primary), style.SingleLine(true),
					)
				}
				step := float64(days) / float64(tickCount)
				for i := 1; i < tickCount; i++ {
					dayOff := int(float64(i)*step + 0.5)
					dt := winStart.AddDate(0, 0, dayOff)
					if dt.Year() == now.Year() && dt.Month() == now.Month() && dt.Day() == now.Day() {
						continue
					}
					frac := dt.Sub(winStart).Seconds() / totalSecs
					px := frac * trackW
					if px < float64(todayPx)+34 || px > trackW-32 {
						continue
					}
					ui.Text(dt.Format("01/02")).Style(
						style.Position(style.Absolute), style.Left(float32(px-12)), style.Top(2),
						style.FontSize(9.5), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true),
					)
				}
			})
		})

		if len(items) == 0 {
			ui.Box().Style(style.Padding(16), style.Radius(14), style.Background(theme.Paper2.Alpha(0.7))).Children(func() {
				ui.Text(s.tr("当前时间窗口内没有排期项 · 点击「+ 日程」或给待办/提醒设置日期，即刻在甘特图呈现时间跨度", "No items in this window — add an event or set dates on todos/reminders to see Gantt bars.")).
					Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.LineHeight(1.45))
			})
			return
		}

		for idx, it := range items {
			it := it
			itSeed := theme.Seed(it.Seed)
			startFrac := clampFloat(it.StartAt.Sub(winStart).Seconds()/totalSecs, 0, 0.98)
			endFrac := clampFloat(it.EndAt.Sub(winStart).Seconds()/totalSecs, startFrac+0.03, 1.0)
			barLeft := float32(startFrac * trackW)
			barW := float32((endFrac - startFrac) * trackW)
			if barW < 14 {
				barW = 14
			}

			kindGlyph := "●"
			if it.Kind == "todo" {
				kindGlyph = "■"
			} else if it.Kind == "reminder" {
				kindGlyph = "◆"
			}

			selected := f.selected == it.ID
			rowBg := theme.Paper2.Alpha(0.45)
			if idx%2 == 1 {
				rowBg = theme.Elevated.Alpha(0.75)
			}
			if selected {
				rowBg = seed.Container.Alpha(0.55)
			}

			ui.Column().Key("gr-"+it.ID).Style(
				style.Padding(6, 8), style.Radius(10), style.Gap(4),
				style.Background(rowBg), style.Cursor(style.CursorPointer),
			).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Width(float32(labelW)), style.MinWidth(0), style.Gap(1), style.NoShrink(true)).Children(func() {
						ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
							ui.Text(kindGlyph).Style(style.FontSize(9), style.TextColor(itSeed.Primary), style.NoShrink(true))
							titleSt := style.Of(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true), style.Grow(1))
							if it.Done {
								titleSt = style.Of(titleSt, style.TextColor(theme.Ink3), style.Strikethrough(true))
							}
							ui.Text(it.Title).Style(titleSt)
						})
						sub := it.StartAt.Format("01/02")
						if !it.IsPoint && it.EndAt.Format("01/02") != it.StartAt.Format("01/02") {
							sub += "→" + it.EndAt.Format("01/02")
						}
						if it.ProjectID != "" {
							sub += " #" + it.ProjectID
						}
						if len(it.LinkedTodoIDs) > 0 || len(it.LinkedReminderIDs) > 0 || it.LinkedEventID != "" {
							sub += " 🔗"
						}
						ui.Text(sub).Style(style.FontSize(9.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					})

					ui.Box().Style(
						style.Width(float32(trackW)), style.Height(24), style.Radius(6),
						style.Background(theme.Line.Alpha(0.28)), style.NoShrink(true),
					).Children(func() {
						if todayPx >= 0 && float64(todayPx) <= trackW {
							ui.Box().Style(
								style.Position(style.Absolute), style.Left(todayPx), style.Top(0),
								style.Width(1.5), style.Height(24), style.Background(seed.Primary.Alpha(0.55)),
							).PassThrough(true)
						}
						if it.IsPoint {
							ui.Box().Style(
								style.Position(style.Absolute), style.Left(barLeft), style.Top(5),
								style.Width(14), style.Height(14), style.Radius(3),
								style.Rotate(45), style.Background(itSeed.Primary),
							)
						} else {
							barCol := itSeed.Primary
							if it.Done {
								barCol = theme.Ink3.Alpha(0.5)
							}
							ui.Box().Style(
								style.Position(style.Absolute), style.Left(barLeft), style.Top(4),
								style.Width(barW), style.Height(16), style.Radius(8),
								style.Background(barCol.Alpha(0.85)),
							).Children(func() {
								if it.Progress > 0 && it.Progress < 100 {
									pw := barW * float32(it.Progress) / 100.0
									ui.Box().Style(
										style.Position(style.Absolute), style.Left(0), style.Top(0),
										style.Width(pw), style.Height(16), style.Radius(8),
										style.Background(barCol),
									)
								}
							})
						}
					})
				})

				if selected {
					ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
						ui.Icon(lucide.Link2()).Style(style.FontSize(11), style.TextColor(theme.Ink3))
						fine(fmt.Sprintf("%s · %s → %s", it.Kind, it.StartAt.Format("01-02 15:04"), it.EndAt.Format("01-02 15:04"))).Style(style.Grow(1), style.SingleLine(true))
						if it.Kind == "todo" {
							lbl := s.tr("标为完成", "Complete")
							if it.Done {
								lbl = s.tr("重新打开", "Reopen")
							}
							mini("g-done-"+it.ID, lbl).OnClick(func() {
								_, _, _ = s.data.Todos.SetDone([]string{it.ID}, !it.Done)
								s.invalidate()
							})
							mini("g-open-todo-"+it.ID, s.tr("打开待办", "Open Todos")).OnClick(func() {
								s.openFragment("todo:list", nil, "user")
							})
						} else if it.Kind == "reminder" {
							mini("g-open-rem-"+it.ID, s.tr("打开提醒", "Open Alerts")).OnClick(func() {
								s.openFragment("reminder:list", nil, "user")
							})
						} else if it.Kind == "event" {
							mini("g-del-ev-"+it.ID, s.tr("删除日程", "Delete")).OnClick(func() {
								_, _ = s.data.Calendar.Delete([]string{it.ID})
								f.selected = ""
								s.invalidate()
							})
						}
					})
				}
			}).OnClick(func() {
				if f.selected == it.ID {
					f.selected = ""
				} else {
					f.selected = it.ID
				}
				s.invalidate()
			})
		}
	})
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
