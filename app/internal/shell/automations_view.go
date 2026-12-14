package shell

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/theme"
)

// ==================== MERGE-SAFE PER-SHELL AUTOMATIONS UI STATE ====================

type automationsUIState struct {
	addOpen      bool
	name         string
	presetKind   string // "once" | "hourly" | "daily" | "cron"
	expr         string
	prompt       string
	lastErr      string
	kindTab      string // "once" | "recurring"
	statusFilter string // "all" | "active" | "paused" | "done"
}

var (
	automationsExtMu sync.Mutex
	automationsExt   = map[*Shell]*automationsUIState{}
)

func autoViewExt(s *Shell) *automationsUIState {
	automationsExtMu.Lock()
	defer automationsExtMu.Unlock()
	st, ok := automationsExt[s]
	if !ok {
		st = &automationsUIState{
			presetKind:   "daily",
			expr:         "0 9 * * *",
			kindTab:      "recurring",
			statusFilter: "all",
		}
		automationsExt[s] = st
	}
	return st
}

// ==================== SCHEDULER BRIDGE HELPERS ====================

// parseDailyExprToCron accepts either a 5-field cron expression ("0 9 * * *")
// or a simple HH:MM time ("09:30") and returns a valid 5-field daily cron.
func parseDailyExprToCron(expr string) string {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return "0 9 * * *"
	}
	if len(strings.Fields(expr)) == 5 {
		return expr
	}
	parts := strings.Split(expr, ":")
	if len(parts) == 2 {
		h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		m, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 == nil && err2 == nil && h >= 0 && h <= 23 && m >= 0 && m <= 59 {
			return fmt.Sprintf("%d %d * * *", m, h)
		}
	}
	return expr
}

func (s *Shell) automationsCreate(title, presetKind, expr, prompt string) (apps.ScheduledTask, error) {
	if s.data == nil || s.data.Schedules == nil {
		return apps.ScheduledTask{}, errors.New(s.tr("调度器尚未初始化", "Scheduler is not initialized"))
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return apps.ScheduledTask{}, errors.New(s.tr("请输入任务名称", "Task name is required"))
	}
	expr = strings.TrimSpace(expr)
	prompt = strings.TrimSpace(prompt)

	ns := apps.NewSchedule{
		Title:  title,
		Prompt: prompt,
	}
	switch presetKind {
	case "once":
		ns.Kind = apps.ScheduleOnce
		now := time.Now()
		if s.data != nil {
			now = s.data.Now()
		}
		at := parseOnceTaskSpec(expr, now)
		ns.RunAt = &at
	case "hourly":
		ns.Kind = apps.ScheduleInterval
		if expr == "" {
			expr = "1h"
		}
		dur, err := time.ParseDuration(expr)
		if err != nil {
			if mins, nerr := strconv.Atoi(expr); nerr == nil && mins > 0 {
				dur = time.Duration(mins) * time.Minute
			} else {
				return apps.ScheduledTask{}, fmt.Errorf(s.tr("无效的时间间隔 %q（例如 1h、30m）", "invalid interval %q (e.g. 1h, 30m)"), expr)
			}
		}
		ns.Interval = dur
	case "daily":
		ns.Kind = apps.ScheduleCron
		ns.CronExpr = parseDailyExprToCron(expr)
	default: // "cron"
		ns.Kind = apps.ScheduleCron
		if expr == "" {
			expr = "0 9 * * 1-5"
		}
		ns.CronExpr = expr
	}

	sc, err := s.data.Schedules.Add(ns)
	if err != nil {
		return apps.ScheduledTask{}, err
	}
	s.invalidate()
	return sc, nil
}

func (s *Shell) automationsSetEnabled(id string, enabled bool) error {
	if s.data == nil || s.data.Schedules == nil {
		return errors.New("scheduler unavailable")
	}
	_, err := s.data.Schedules.SetPaused(id, !enabled)
	if err == nil {
		s.invalidate()
	}
	return err
}

func (s *Shell) automationsRunNow(id string) (apps.ScheduledTask, error) {
	if s.data == nil || s.data.Schedules == nil {
		return apps.ScheduledTask{}, errors.New("scheduler unavailable")
	}
	fired, err := s.data.Schedules.TriggerNow(id)
	if err != nil {
		return apps.ScheduledTask{}, err
	}
	if s.bus != nil && s.usage != nil {
		s.scheduleFired(fired)
	}
	s.invalidate()
	return fired, nil
}

// triggerAutomationNow triggers a scheduled task and dispatches its real
// execution handler (s.scheduleFired), shared by both Automations and Tasks views.
func (s *Shell) triggerAutomationNow(id string) (apps.ScheduledTask, error) {
	return s.automationsRunNow(id)
}

func (s *Shell) automationsDelete(id string) error {
	if s.data == nil || s.data.Schedules == nil {
		return errors.New("scheduler unavailable")
	}
	err := s.data.Schedules.Delete(id)
	if err == nil {
		s.invalidate()
	}
	return err
}

func (s *Shell) automationExprLabel(sc apps.ScheduledTask) string {
	switch sc.Kind {
	case apps.ScheduleCron:
		if strings.TrimSpace(sc.CronExpr) != "" {
			return "cron · " + sc.CronExpr
		}
		return "cron"
	case apps.ScheduleInterval:
		if sc.IntervalSeconds > 0 {
			d := time.Duration(sc.IntervalSeconds) * time.Second
			return "interval · " + d.String()
		}
		return "interval"
	case apps.ScheduleOnce:
		if sc.RunAt != nil {
			return "once · " + sc.RunAt.Format("01-02 15:04")
		}
		return "once"
	default:
		return string(sc.Kind)
	}
}

func (s *Shell) automationTimeLabel(t *time.Time, fallback string) string {
	if t == nil || t.IsZero() {
		return fallback
	}
	return t.Format("01-02 15:04")
}

// ==================== QUIET M3E BRIGHT AUTOMATIONS VIEW ====================

// consoleAutomationsView renders the Tasks manager split cleanly into
// "一次性任务" (one-shot) and "周期任务" (recurring), with a secondary status filter.
func (s *Shell) consoleAutomationsView() {
	st := autoViewExt(s)
	var scheds []apps.ScheduledTask
	if s.data != nil && s.data.Schedules != nil {
		scheds = s.data.Schedules.List(true)
	}

	var onceList, recList []apps.ScheduledTask
	activeCount, pausedCount, doneCount, totalRuns := 0, 0, 0, 0
	for _, sc := range scheds {
		totalRuns += sc.RunCount
		isOn := sc.Enabled && !sc.Paused && !sc.Completed
		if sc.Completed {
			doneCount++
		} else if isOn {
			activeCount++
		} else {
			pausedCount++
		}
		if sc.Kind == apps.ScheduleOnce {
			onceList = append(onceList, sc)
		} else {
			recList = append(recList, sc)
		}
	}
	if st.kindTab == "" {
		st.kindTab = "recurring"
	}
	if st.statusFilter == "" {
		st.statusFilter = "all"
	}

	baseList := recList
	if st.kindTab == "once" {
		baseList = onceList
	}
	var filtered []apps.ScheduledTask
	for _, sc := range baseList {
		isOn := sc.Enabled && !sc.Paused && !sc.Completed
		switch st.statusFilter {
		case "active":
			if !isOn {
				continue
			}
		case "paused":
			if sc.Completed || isOn {
				continue
			}
		case "done":
			if !sc.Completed {
				continue
			}
		}
		filtered = append(filtered, sc)
	}

	s.consolePage(
		"c-automations",
		s.tr("任务", "Tasks"),
		s.tr("管理一次性任务与周期任务，支持按状态筛选、启停与立即执行。", "Manage one-shot and recurring tasks with status filters and instant run."),
		func() {
			s.consolePrimaryBtn("auto-new-btn", s.tr("+ 新建任务", "+ New Task"), func() {
				st.addOpen = !st.addOpen
				st.lastErr = ""
				if st.addOpen && st.kindTab == "once" {
					st.presetKind = "once"
					s.setStr("auto:in:expr", &st.expr, "+30m")
				}
				s.invalidate()
			})
		},
		func() {
			// Primary 2-tab bar (一次性任务 / 周期任务) + Secondary status filter
			ui.Row().Key("auto-filter-row").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
				ui.Row().Key("auto-kind-tabs").Style(
					style.Height(34), style.Padding(3), style.Gap(2), style.Radius(999),
					style.Background(theme.SurfaceContainer), style.Align(style.Center),
				).Children(func() {
					kt := func(id, lbl string, n int) {
						act := st.kindTab == id
						bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
						if act {
							bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
						}
						txt := fmt.Sprintf("%s (%d)", lbl, n)
						ui.Box().Key("auto-kt-"+id).Style(
							style.Padding(5, 13), style.Radius(999), style.Background(bg),
							style.Hover(style.Background(func() style.Color {
								if act {
									return bg
								}
								return theme.SurfaceHigh
							}())),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(txt).Children(func() {
							ui.Text(txt).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg))
						}).OnClick(func() {
							st.kindTab = id
							s.invalidate()
						})
					}
					kt("once", s.tr("一次性任务", "One-Shot"), len(onceList))
					kt("recurring", s.tr("周期任务", "Recurring"), len(recList))
				})

				ui.Spacer()

				// Secondary status filter pills
				ui.Row().Key("auto-status-pills").Style(style.Gap(4), style.Align(style.Center)).Children(func() {
					sf := func(id, lbl string) {
						act := st.statusFilter == id
						bg, fg, fw := theme.SurfaceLow, theme.Ink2, style.Weight(500)
						if act {
							bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
						}
						ui.Box().Key("auto-sf-"+id).Style(
							style.Padding(4, 10), style.Radius(999), style.Background(bg),
							style.Hover(style.Background(func() style.Color {
								if act {
									return bg
								}
								return theme.SurfaceHigh
							}())),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(lbl).Children(func() {
							ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg))
						}).OnClick(func() {
							st.statusFilter = id
							s.invalidate()
						})
					}
					sf("all", s.tr("全部状态", "All Status"))
					sf("active", s.tr("运行中", "Active"))
					sf("paused", s.tr("已暂停", "Paused"))
					sf("done", s.tr("已完成", "Done"))
				})
			})

			if st.lastErr != "" {
				s.consoleFilledCard("auto-err-bar", func() {
					ui.Text(st.lastErr).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.ErrFg))
				})
			}

			// Inline "+ 新建任务" Form
			if st.addOpen {
				submitAuto := func() {
					title := s.strSig("auto:in:name", &st.name).Peek()
					expr := s.strSig("auto:in:expr", &st.expr).Peek()
					prompt := s.strSig("auto:in:prompt", &st.prompt).Peek()
					sc, err := s.automationsCreate(title, st.presetKind, expr, prompt)
					if err != nil {
						st.lastErr = err.Error()
						s.invalidate()
						return
					}
					st.lastErr = ""
					st.addOpen = false
					if sc.Kind == apps.ScheduleOnce {
						st.kindTab = "once"
					} else {
						st.kindTab = "recurring"
					}
					s.setStr("auto:in:name", &st.name, "")
					s.setStr("auto:in:prompt", &st.prompt, "")
					s.viewsSetNotice(s.tr("已创建任务：", "Task created: ") + sc.Title)
				}

				s.consoleCard("auto-add-form", func() {
					ui.Text(s.tr("新建任务", "Create Task")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))

					// Schedule type pills: 一次性 / 每小时 / 每天 / Cron
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("任务类型：", "Type:")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
						for _, opt := range []struct{ id, lbl, defExpr string }{
							{"once", s.tr("一次性", "One-Shot"), "+30m"},
							{"hourly", s.tr("每小时", "Hourly"), "1h"},
							{"daily", s.tr("每天", "Daily"), "0 9 * * *"},
							{"cron", "Cron", "0 9 * * 1-5"},
						} {
							opt := opt
							active := st.presetKind == opt.id
							bg, fg := theme.SurfaceContainer, theme.Ink2
							weight := 500
							if active {
								bg, fg = theme.SecContainer, theme.OnSecContainer
								weight = 600
							}
							ui.Box().Key("auto-kind-"+opt.id).Style(
								style.Padding(4, 12), style.Radius(999), style.Background(bg),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(opt.lbl).Children(func() {
								ui.Text(opt.lbl).Style(style.FontSize(12), style.FontWeight(weight), style.TextColor(fg))
							}).OnClick(func() {
								st.presetKind = opt.id
								s.setStr("auto:in:expr", &st.expr, opt.defExpr)
								s.invalidate()
							})
						}
					})

					ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
						s.bindInput("auto:in:name", &st.name, nil).
							Placeholder(s.tr("任务名称（如：监管动态巡检）", "Task name")).
							OnSubmit(submitAuto).Key("auto-in-name").Style(style.Grow(1), style.MinWidth(180), s.consoleInputStyle())
						exprHint := s.tr("Cron 表达式（如 0 9 * * 1-5）", "Cron expression")
						if st.presetKind == "once" {
							exprHint = s.tr("执行时间（如 +30m、15:30、明天 9点）", "Run time (e.g. +30m, 15:30)")
						} else if st.presetKind == "hourly" {
							exprHint = s.tr("间隔时长（如 1h、30m）", "Interval (e.g. 1h, 30m)")
						} else if st.presetKind == "daily" {
							exprHint = s.tr("每日 Cron 或 09:00", "Daily cron or 09:00")
						}
						s.bindInput("auto:in:expr", &st.expr, nil).
							Placeholder(exprHint).
							OnSubmit(submitAuto).Key("auto-in-expr").Style(style.Width(220), s.consoleInputStyle())
					})

					s.bindInput("auto:in:prompt", &st.prompt, nil).
						Placeholder(s.tr("执行指令（留空则到点发送桌面提醒）", "Agent prompt (leave empty for desktop alert)")).
						OnSubmit(submitAuto).Key("auto-in-prompt").Style(style.Width(style.Fill), s.consoleInputStyle())

					ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
						s.consoleQuietBtn("auto-cancel", s.tr("取消", "Cancel"), func() {
							st.addOpen = false
							st.lastErr = ""
							s.invalidate()
						})
						s.consolePrimaryBtn("auto-create", s.tr("创建任务", "Create"), submitAuto)
					})
				})
			}

			// Adaptive Bento Grid: KPI Stats + Filtered Task List + Quick Actions.
			// Shifts smoothly across 4-col (Board) -> 3-col (Wide) -> 2-col (Medium Card) -> 1-col (Compact Card).
			openPreset := func(kind, name, expr, prompt string) {
				st.addOpen = true
				st.lastErr = ""
				st.presetKind = kind
				s.setStr("auto:in:name", &st.name, name)
				s.setStr("auto:in:expr", &st.expr, expr)
				s.setStr("auto:in:prompt", &st.prompt, prompt)
				s.invalidate()
			}

			s.renderBentoGrid("auto-bento", BentoSpec{
				Gap: 12,
				Areas: map[BentoTier][]string{
					BentoUltra: {
						"kpi-active kpi-rec kpi-once kpi-runs",
						"tasks tasks tasks quick",
					},
					BentoWide: {
						"kpi-active kpi-rec kpi-once",
						"tasks tasks quick",
						"tasks tasks kpi-runs",
					},
					BentoMedium: {
						"kpi-active kpi-rec",
						"kpi-once kpi-runs",
						"quick quick",
						"tasks tasks",
					},
					BentoCompact: {
						"kpi-active",
						"kpi-rec",
						"kpi-once",
						"kpi-runs",
						"quick",
						"tasks",
					},
				},
				Tiles: []BentoTile{
					{
						ID: "kpi-active",
						Render: func(BentoPlacement) {
							s.bentoMetricTile(
								"auto-kpi-active",
								s.tr("运行中任务", "Active Tasks"),
								fmt.Sprint(activeCount),
								fmt.Sprintf(s.tr("已暂停 %d 项", "%d paused"), pausedCount),
								st.statusFilter == "active",
								func() {
									if st.statusFilter == "active" {
										st.statusFilter = "all"
									} else {
										st.statusFilter = "active"
									}
									s.invalidate()
								},
							)
						},
					},
					{
						ID: "kpi-rec",
						Render: func(BentoPlacement) {
							s.bentoMetricTile(
								"auto-kpi-rec",
								s.tr("周期调度", "Recurring Jobs"),
								fmt.Sprint(len(recList)),
								s.tr("Cron / 间隔轮询", "Cron & intervals"),
								st.kindTab == "recurring",
								func() {
									st.kindTab = "recurring"
									s.invalidate()
								},
							)
						},
					},
					{
						ID: "kpi-once",
						Render: func(BentoPlacement) {
							s.bentoMetricTile(
								"auto-kpi-once",
								s.tr("单次定时", "One-Shot Jobs"),
								fmt.Sprint(len(onceList)),
								s.tr("到点自动触发", "Scheduled once"),
								st.kindTab == "once",
								func() {
									st.kindTab = "once"
									s.invalidate()
								},
							)
						},
					},
					{
						ID: "kpi-runs",
						Render: func(BentoPlacement) {
							s.bentoMetricTile(
								"auto-kpi-runs",
								s.tr("累计执行", "Total Runs"),
								fmt.Sprint(totalRuns),
								fmt.Sprintf(s.tr("已完成 %d 项", "%d completed"), doneCount),
								st.statusFilter == "done",
								func() {
									if st.statusFilter == "done" {
										st.statusFilter = "all"
									} else {
										st.statusFilter = "done"
									}
									s.invalidate()
								},
							)
						},
					},
					{
						ID: "quick",
						Render: func(p BentoPlacement) {
							s.consoleCard("auto-quick-card", func() {
								ui.Text(s.tr("快捷模板", "Quick Actions")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
								ui.Text(s.tr("一键填充常用调度预设", "Prefill common schedules")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
								wrapDir := p.Tier == BentoMedium
								quickItem := func(k, lbl, sub string, fn func()) {
									ui.Column().Key(k).Style(
										style.Width(style.Fill), style.MinWidth(0), style.Padding(8, 10), style.Radius(10), style.Gap(2),
										style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)),
										style.Cursor(style.CursorPointer),
									).Role(ui.RoleButton).Label(lbl).Children(func() {
										ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
										ui.Text(sub).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
									}).OnClick(fn)
								}
								renderPresets := func() {
									quickItem("auto-qp-daily", s.tr("每日 09:00 早报", "Daily 09:00 Brief"), "0 9 * * *", func() {
										openPreset("daily", s.tr("每日工作早报", "Daily Morning Brief"), "0 9 * * *", s.tr("汇总今日日程、待办与收件箱重点事项", "Summarize today's calendar, todos, and inbox highlights"))
									})
									quickItem("auto-qp-once", s.tr("30 分钟后提醒", "Remind in 30m"), "+30m", func() {
										openPreset("once", s.tr("阶段进度提醒", "Follow-up Reminder"), "+30m", "")
									})
									quickItem("auto-qp-hourly", s.tr("每小时巡检模板", "Hourly Check"), "1h", func() {
										openPreset("hourly", s.tr("每小时状态巡检", "Hourly Status Check"), "1h", s.tr("检查关键任务进度，如有异常立即汇报", "Inspect active jobs and report anomalies"))
									})
								}
								if wrapDir {
									ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
										ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
											quickItem("auto-qp-daily", s.tr("每日 09:00 早报", "Daily 09:00 Brief"), "0 9 * * *", func() {
												openPreset("daily", s.tr("每日工作早报", "Daily Morning Brief"), "0 9 * * *", s.tr("汇总今日日程、待办与收件箱重点事项", "Summarize today's calendar, todos, and inbox highlights"))
											})
										})
										ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
											quickItem("auto-qp-once", s.tr("30 分钟后提醒", "Remind in 30m"), "+30m", func() {
												openPreset("once", s.tr("阶段进度提醒", "Follow-up Reminder"), "+30m", "")
											})
										})
									})
								} else {
									ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(renderPresets)
								}
							})
						},
					},
					{
						ID: "tasks",
						Render: func(p BentoPlacement) {
							s.consoleCard("auto-list-card", func() {
								listTitle := s.tr("周期任务", "Recurring Tasks")
								if st.kindTab == "once" {
									listTitle = s.tr("一次性任务", "One-Shot Tasks")
								}
								ui.Row().Style(style.Align(style.Center)).Children(func() {
									ui.Text(fmt.Sprintf("%s（%d）", listTitle, len(filtered))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
								})

								if len(filtered) == 0 {
									s.consoleFilledCard("auto-empty", func() {
										ui.Text(s.tr("暂无匹配任务", "No matching tasks")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
										ui.Text(s.tr("点击右上角「+ 新建任务」创建一次性任务或周期任务。", "Click + New Task to create a one-shot or recurring task.")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
									})
									return
								}

								compactRow := p.Tier == BentoCompact
								for _, sc := range filtered {
									sc := sc
									isOn := sc.Enabled && !sc.Paused && !sc.Completed
									stLbl, stBg, stFg := s.tr("运行中", "Active"), theme.OkBg, theme.OkFg
									if sc.Completed {
										stLbl, stBg, stFg = s.tr("已完成", "Completed"), theme.SurfaceContainer, theme.Ink3
									} else if !isOn {
										stLbl, stBg, stFg = s.tr("已暂停", "Paused"), theme.WaitBg, theme.WaitFg
									}

									ui.Column().Key("auto-row-"+sc.ID).Style(
										style.Width(style.Fill), style.Padding(12, 14), style.Radius(14), style.Gap(8),
										style.Background(theme.SurfaceLow),
									).Children(func() {
										ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Wrap(compactRow)).Children(func() {
											if !sc.Completed {
												sw("auto-sw-"+sc.ID, fmt.Sprintf("Toggle %s", sc.Title), isOn, func(next bool) {
													if err := s.automationsSetEnabled(sc.ID, next); err != nil {
														st.lastErr = err.Error()
														s.invalidate()
													}
												})
											}
											ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Overflow(style.Clip), style.Gap(4)).Children(func() {
												ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
													ui.Text(sc.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
													s.consolePill(s.automationExprLabel(sc), theme.SecContainer, theme.OnSecContainer)
													if sc.Category == "watch" || sc.Category == "monitor" {
														s.consolePill(s.tr("条件监控", "Monitor"), theme.RunBg, theme.RunFg)
													}
													s.consolePill(stLbl, stBg, stFg)
												})
												lastRun := s.automationTimeLabel(sc.LastRunAt, s.tr("尚未运行", "Never"))
												nextRun := s.automationTimeLabel(sc.NextRunAt, "—")
												timing := fmt.Sprintf("%s %s · %s %s · %s %d",
													s.tr("上次运行：", "Last: "), lastRun,
													s.tr("下次运行：", "Next: "), nextRun,
													s.tr("累计次数：", "Runs: "), sc.RunCount,
												)
												ui.Text(timing).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
											})
											ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
												if !sc.Completed {
													s.consoleQuietBtn("auto-run-"+sc.ID, s.tr("立即执行", "Run Now"), func() {
														if _, err := s.automationsRunNow(sc.ID); err != nil {
															st.lastErr = err.Error()
															s.invalidate()
															return
														}
														st.lastErr = ""
														s.viewsSetNotice(s.tr("已立即执行：", "Triggered now: ") + sc.Title)
													})
												}
												s.consoleGhostBtn("auto-del-"+sc.ID, s.tr("删除", "Delete"), func() {
													if err := s.automationsDelete(sc.ID); err != nil {
														st.lastErr = err.Error()
														s.invalidate()
													}
												})
											})
										})

										if sc.Prompt != "" || sc.Condition != "" || sc.LastSummary != "" || sc.LastError != "" {
											ui.Column().Style(
												style.Padding(8, 10), style.Radius(10), style.Gap(3),
												style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
											).Children(func() {
												if sc.Condition != "" {
													ui.Text(s.tr("触发条件：", "Condition: ")+sc.Condition).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
												}
												if sc.Prompt != "" {
													ui.Text(sc.Prompt).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
												}
												if sc.LastError != "" {
													ui.Text(s.tr("最近错误：", "Last error: ")+sc.LastError).Style(style.FontSize(11), style.TextColor(theme.ErrFg))
												} else if sc.LastSummary != "" {
													ui.Text(s.tr("最近摘要：", "Last summary: ")+oneLine(sc.LastSummary, 90)).Style(style.FontSize(11), style.TextColor(theme.Ink3))
												}
											})
										}
									})
								}
							})
						},
					},
				},
			})
		},
	)
}
