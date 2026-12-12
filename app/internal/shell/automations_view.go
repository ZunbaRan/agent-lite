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
	addOpen    bool
	name       string
	presetKind string // "hourly" | "daily" | "cron"
	expr       string
	prompt     string
	lastErr    string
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
			presetKind: "daily",
			expr:       "0 9 * * *",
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

// consoleAutomationsView renders the Quiet M3E Bright Automations & Scheduled
// Tasks manager wired directly to s.data.Schedules.
func (s *Shell) consoleAutomationsView() {
	st := autoViewExt(s)
	var scheds []apps.ScheduledTask
	if s.data != nil && s.data.Schedules != nil {
		scheds = s.data.Schedules.List(true)
	}

	activeCnt, pausedCnt, watchCnt := 0, 0, 0
	for _, sc := range scheds {
		if sc.Category == "watch" || sc.Category == "monitor" {
			watchCnt++
		}
		if sc.Completed {
			continue
		}
		if sc.Enabled && !sc.Paused {
			activeCnt++
		} else {
			pausedCnt++
		}
	}

	s.consolePage(
		"c-automations",
		s.tr("自动化与定时任务", "Automations & Schedules"),
		s.tr("集中管理定时轮询、周期巡检与条件监控任务，支持一键启停与手动立即执行。", "Manage recurring cron jobs, interval automations, and condition monitors."),
		func() {
			s.consolePrimaryBtn("auto-new-btn", s.tr("+ 新建定时任务", "+ New Automation"), func() {
				st.addOpen = !st.addOpen
				st.lastErr = ""
				s.invalidate()
			})
		},
		func() {
			// Summary metrics strip (Quiet M3E Filled surface)
			ui.Row().Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
				s.bizKPICard("auto-k-total", s.tr("全部任务", "Total Jobs"), fmt.Sprint(len(scheds)), s.tr("持久化于 schedules.json", "Persisted schedules"))
				s.bizKPICard("auto-k-active", s.tr("运行中", "Active"), fmt.Sprint(activeCnt), s.tr("按计划自动触发", "Armed & running"))
				s.bizKPICard("auto-k-paused", s.tr("已暂停", "Paused"), fmt.Sprint(pausedCnt), s.tr("随时可重新开启", "Paused"))
				s.bizKPICard("auto-k-watch", s.tr("条件监控", "Monitors"), fmt.Sprint(watchCnt), s.tr("满足条件自动通知", "Watch & monitor"))
			})

			if st.lastErr != "" {
				s.consoleFilledCard("auto-err-bar", func() {
					ui.Text(st.lastErr).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.ErrFg))
				})
			}

			// Inline "+ 新建定时任务" Form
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
					s.setStr("auto:in:name", &st.name, "")
					s.setStr("auto:in:prompt", &st.prompt, "")
					s.viewsSetNotice(s.tr("已创建定时任务：", "Automation created: ") + sc.Title)
				}

				s.consoleCard("auto-add-form", func() {
					ui.Text(s.tr("新建定时任务", "Create Scheduled Automation")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))

					// Schedule type pills: 每小时 / 每天 / Cron
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("调度频率：", "Schedule:")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
						for _, opt := range []struct{ id, lbl, defExpr string }{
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

					ui.Row().Style(style.Gap(8)).Children(func() {
						s.bindInput("auto:in:name", &st.name, nil).
							Placeholder(s.tr("任务名称（如：每日晨会简报）", "Automation name")).
							OnSubmit(submitAuto).Key("auto-in-name").Style(style.Grow(1), s.consoleInputStyle())
						exprHint := s.tr("Cron 表达式（如 0 9 * * 1-5）", "Cron expression")
						if st.presetKind == "hourly" {
							exprHint = s.tr("间隔时长（如 1h、30m）", "Interval (e.g. 1h, 30m)")
						} else if st.presetKind == "daily" {
							exprHint = s.tr("每日 Cron 或 09:00", "Daily cron or 09:00")
						}
						s.bindInput("auto:in:expr", &st.expr, nil).
							Placeholder(exprHint).
							OnSubmit(submitAuto).Key("auto-in-expr").Style(style.Width(220), s.consoleInputStyle())
					})

					s.bindInput("auto:in:prompt", &st.prompt, nil).
						Placeholder(s.tr("执行 Prompt（留空则仅发送轻量桌面提醒）", "Agent prompt (leave empty for notification only)")).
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

			// Scheduled Tasks & Monitors List
			s.consoleCard("auto-list-card", func() {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("已注册定时任务与监控（%d）", "Scheduled Jobs & Monitors (%d)"), len(scheds))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					ui.Text(s.tr("由内置低功耗调度器自动评估触发", "Driven by native adaptive scheduler")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
				})

				if len(scheds) == 0 {
					s.consoleFilledCard("auto-empty", func() {
						ui.Text(s.tr("暂无定时任务或条件监控", "No scheduled automations yet")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("点击右上角「+ 新建定时任务」创建按小时、每天或 Cron 表达式运行的自动巡检与提醒。", "Click + New Automation to create hourly, daily, or cron scheduled jobs.")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
					})
					return
				}

				for _, sc := range scheds {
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
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10)).Children(func() {
							if !sc.Completed {
								sw("auto-sw-"+sc.ID, fmt.Sprintf("Toggle %s", sc.Title), isOn, func(next bool) {
									if err := s.automationsSetEnabled(sc.ID, next); err != nil {
										st.lastErr = err.Error()
										s.invalidate()
									}
								})
							}
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Overflow(style.Clip), style.Gap(4)).Children(func() {
								ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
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
	)
}
