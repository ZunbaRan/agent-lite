package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/scriptcheck"
	"agentlite/internal/theme"
)

const defaultCheckScriptStarter = `const todos = await tools.todo_list();
const openCount = todos.filter(t => !t.done).length;
const prev = state.get("open_count");
state.set("open_count", openCount);
// First run records baseline at 0 LLM tokens; subsequent runs wake only on changes.
if (prev === null || openCount === prev || openCount === 0) {
  return { wake: false };
}
return {
  wake: true,
  prompt: "Open todos changed (" + prev + " -> " + openCount + "). Summarize urgent items concisely.",
  tier: "AMBIENT"
};`

// ==================== MERGE-SAFE PER-SHELL AUTOMATIONS UI STATE ====================

type automationsUIState struct {
	addOpen         bool
	editingID       string
	name            string
	presetKind      string // "once" | "hourly" | "daily" | "cron"
	expr            string
	mode            string // "prompt" | "check_script"
	prompt          string
	checkScript     string
	timeoutStr      string
	testBusy        bool
	testSummary     string
	testPrompt      string
	testStateDiff   string
	testIsErr       bool
	expandedScripts map[string]bool
	lastErr         string
	kindTab         string // "once" | "recurring"
	statusFilter    string // "all" | "active" | "paused" | "done"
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
			presetKind:      "daily",
			expr:            "0 9 * * *",
			mode:            apps.ScheduleModePrompt,
			timeoutStr:      strconv.Itoa(apps.DefaultScriptTimeoutMs),
			expandedScripts: map[string]bool{},
			kindTab:         "recurring",
			statusFilter:    "all",
		}
		automationsExt[s] = st
	}
	if st.mode == "" {
		st.mode = apps.ScheduleModePrompt
	}
	if st.timeoutStr == "" {
		st.timeoutStr = strconv.Itoa(apps.DefaultScriptTimeoutMs)
	}
	if st.expandedScripts == nil {
		st.expandedScripts = map[string]bool{}
	}
	return st
}

func (st *automationsUIState) clearTestPreview() {
	st.testBusy = false
	st.testSummary = ""
	st.testPrompt = ""
	st.testStateDiff = ""
	st.testIsErr = false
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

func (s *Shell) buildScheduleSpecFromForm(
	title, presetKind, expr, mode, prompt, checkScript string,
	timeoutMs int,
) (apps.NewSchedule, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return apps.NewSchedule{}, errors.New(s.tr("请输入任务名称", "Task name is required"))
	}
	expr = strings.TrimSpace(expr)
	prompt = strings.TrimSpace(prompt)
	checkScript = strings.TrimSpace(checkScript)
	normMode := strings.ToLower(strings.TrimSpace(mode))
	if normMode == "" {
		normMode = apps.ScheduleModePrompt
	}
	if normMode == apps.ScheduleModeCheckScript && checkScript == "" {
		return apps.NewSchedule{}, errors.New(s.tr("请输入 Check script 预检脚本源码", "Check script source is required"))
	}

	ns := apps.NewSchedule{
		Title:           title,
		Mode:            normMode,
		Prompt:          prompt,
		CheckScript:     checkScript,
		ScriptTimeoutMs: timeoutMs,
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
				return apps.NewSchedule{}, fmt.Errorf(s.tr("无效的时间间隔 %q（例如 1h、15m）", "invalid interval %q (e.g. 1h, 15m)"), expr)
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
	return ns, nil
}

func (s *Shell) automationsCreate(title, presetKind, expr, prompt string) (apps.ScheduledTask, error) {
	return s.automationsCreateWithMode(title, presetKind, expr, apps.ScheduleModePrompt, prompt, "", 0)
}

func (s *Shell) automationsCreateWithMode(
	title, presetKind, expr, mode, prompt, checkScript string,
	timeoutMs int,
) (apps.ScheduledTask, error) {
	if s.data == nil || s.data.Schedules == nil {
		return apps.ScheduledTask{}, errors.New(s.tr("调度器尚未初始化", "Scheduler is not initialized"))
	}
	ns, err := s.buildScheduleSpecFromForm(title, presetKind, expr, mode, prompt, checkScript, timeoutMs)
	if err != nil {
		return apps.ScheduledTask{}, err
	}
	sc, err := s.data.Schedules.Add(ns)
	if err != nil {
		return apps.ScheduledTask{}, err
	}
	s.invalidate()
	return sc, nil
}

func (s *Shell) automationsUpdateWithMode(
	id, title, presetKind, expr, mode, prompt, checkScript string,
	timeoutMs int,
) (apps.ScheduledTask, error) {
	if s.data == nil || s.data.Schedules == nil {
		return apps.ScheduledTask{}, errors.New(s.tr("调度器尚未初始化", "Scheduler is not initialized"))
	}
	ns, err := s.buildScheduleSpecFromForm(title, presetKind, expr, mode, prompt, checkScript, timeoutMs)
	if err != nil {
		return apps.ScheduledTask{}, err
	}
	patch := apps.UpdateSchedule{
		Title:           &ns.Title,
		Kind:            &ns.Kind,
		Mode:            &ns.Mode,
		Prompt:          &ns.Prompt,
		CheckScript:     &ns.CheckScript,
		ScriptTimeoutMs: &ns.ScriptTimeoutMs,
	}
	switch ns.Kind {
	case apps.ScheduleOnce:
		patch.RunAt = ns.RunAt
	case apps.ScheduleInterval:
		patch.Interval = &ns.Interval
	case apps.ScheduleCron:
		patch.CronExpr = &ns.CronExpr
	}
	sc, err := s.data.Schedules.Update(id, patch)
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
		if fired.EffectiveMode() == apps.ScheduleModeCheckScript && s.panel == nil {
			// Run synchronously in headless tests so UI assertions see updated telemetry immediately.
			_, _ = s.RunScheduleCheckSync(context.Background(), fired)
			if fresh, ok := s.data.Schedules.Get(id); ok {
				fired = fresh
			}
		} else {
			s.scheduleFired(fired)
		}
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
		s.deleteScheduleScriptState(id)
		s.invalidate()
	}
	return err
}

func (s *Shell) automationsRunDryTest(st *automationsUIState) {
	if st.testBusy {
		return
	}
	scriptSrc := strings.TrimSpace(s.strSig("auto:in:script", &st.checkScript).Peek())
	if scriptSrc == "" {
		st.testIsErr = true
		st.testSummary = s.tr("请先填写 Check script 脚本内容", "Enter a Check script before running Test check")
		st.testPrompt = ""
		st.testStateDiff = ""
		s.invalidate()
		return
	}
	title := strings.TrimSpace(s.strSig("auto:in:name", &st.name).Peek())
	if title == "" {
		title = "Draft Check"
	}
	timeoutMs, _ := strconv.Atoi(strings.TrimSpace(s.strSig("auto:in:timeout", &st.timeoutStr).Peek()))
	timeoutMs = apps.NormalizeScriptTimeoutMs(timeoutMs)

	kind := string(apps.ScheduleCron)
	if st.presetKind == "once" {
		kind = string(apps.ScheduleOnce)
	} else if st.presetKind == "hourly" {
		kind = string(apps.ScheduleInterval)
	}
	schedID := st.editingID

	applyResult := func(res scriptcheck.Result, err error) {
		st.testBusy = false
		if err != nil {
			st.testIsErr = true
			st.testSummary = s.tr("试跑失败：", "Dry-run error: ") + err.Error()
			st.testPrompt = ""
			st.testStateDiff = ""
			s.invalidate()
			return
		}
		st.testIsErr = false
		if res.Wake {
			st.testSummary = fmt.Sprintf(
				s.tr("试跑完成（未落盘 · 未唤醒模型）：wake=true · tier=%s · 工具调用 %d 次 · %dms", "Dry-run OK (state uncommitted, 0 tokens): wake=true · tier=%s · %d tool calls · %dms"),
				res.Tier, res.ToolCalls, res.Duration.Milliseconds(),
			)
			st.testPrompt = res.Prompt
		} else {
			st.testSummary = fmt.Sprintf(
				s.tr("试跑完成（未落盘）：wake=false（0 LLM tokens 静默跳过）· 工具调用 %d 次 · %dms", "Dry-run OK (state uncommitted): wake=false (0 LLM tokens) · %d tool calls · %dms"),
				res.ToolCalls, res.Duration.Milliseconds(),
			)
			st.testPrompt = ""
		}
		if res.StateDiff.HasChanges() {
			if raw, jerr := json.Marshal(res.StateDiff); jerr == nil {
				st.testStateDiff = string(raw)
			}
		} else {
			st.testStateDiff = ""
		}
		s.invalidate()
	}

	if s.panel == nil {
		res, err := s.TestCheckScript(context.Background(), schedID, title, kind, scriptSrc, timeoutMs, nil)
		applyResult(res, err)
		return
	}

	st.testBusy = true
	st.testIsErr = false
	st.testSummary = s.tr("正在沙箱中试跑预检脚本…", "Running dry-run check script…")
	s.invalidate()
	go func() {
		res, err := s.TestCheckScript(context.Background(), schedID, title, kind, scriptSrc, timeoutMs, nil)
		s.onMain(func() {
			applyResult(res, err)
		})
	}()
}

func (s *Shell) openEditAutomation(st *automationsUIState, sc apps.ScheduledTask) {
	st.addOpen = true
	st.editingID = sc.ID
	st.lastErr = ""
	st.clearTestPreview()
	st.mode = sc.EffectiveMode()
	s.setStr("auto:in:name", &st.name, sc.Title)
	s.setStr("auto:in:prompt", &st.prompt, sc.Prompt)
	s.setStr("auto:in:script", &st.checkScript, sc.CheckScript)
	toMs := sc.ScriptTimeoutMs
	if toMs <= 0 {
		toMs = apps.DefaultScriptTimeoutMs
	}
	s.setStr("auto:in:timeout", &st.timeoutStr, strconv.Itoa(toMs))

	switch sc.Kind {
	case apps.ScheduleOnce:
		st.presetKind = "once"
		expr := "+30m"
		if sc.RunAt != nil {
			expr = sc.RunAt.Format("2006-01-02 15:04")
		}
		s.setStr("auto:in:expr", &st.expr, expr)
	case apps.ScheduleInterval:
		st.presetKind = "hourly"
		d := time.Duration(sc.IntervalSeconds) * time.Second
		if d <= 0 {
			d = time.Hour
		}
		s.setStr("auto:in:expr", &st.expr, d.String())
	default:
		st.presetKind = "cron"
		s.setStr("auto:in:expr", &st.expr, sc.CronExpr)
	}
	s.invalidate()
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
		s.tr("管理一次性任务与周期任务，支持零 Token 预检脚本（Check script）、试跑与立即执行。", "Manage one-shot and recurring tasks with zero-token Check scripts, dry-run testing, and instant run."),
		func() {
			s.consolePrimaryBtn("auto-new-btn", s.tr("+ 新建任务", "+ New Task"), func() {
				st.addOpen = true
				st.editingID = ""
				st.clearTestPreview()
				if st.kindTab == "once" {
					st.presetKind = "once"
					s.setStr("auto:in:expr", &st.expr, "+30m")
				}
				st.lastErr = ""
				s.invalidate()
			})
		},
		func() {
			// Primary 2-tab bar (一次性任务 / 周期任务) + Secondary status filter
			ui.Row().Key("auto-filter-row").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
				kindIdx := 1
				if st.kindTab == "once" {
					kindIdx = 0
				}
				s.consoleSegmented("auto-kind-tabs", []string{
					fmt.Sprintf("%s (%d)", s.tr("一次性任务", "One-Shot"), len(onceList)),
					fmt.Sprintf("%s (%d)", s.tr("周期任务", "Recurring"), len(recList)),
				}, kindIdx, func(i int) {
					if i == 0 {
						st.kindTab = "once"
					} else {
						st.kindTab = "recurring"
					}
					s.invalidate()
				})

				ui.Spacer()

				statusIDs := []string{"all", "active", "paused", "done"}
				statusIdx := 0
				for i, id := range statusIDs {
					if st.statusFilter == id {
						statusIdx = i
						break
					}
				}
				s.consoleFilterChips("auto-status-pills", []string{
					s.tr("全部状态", "All Status"),
					s.tr("运行中", "Active"),
					s.tr("已暂停", "Paused"),
					s.tr("已完成", "Done"),
				}, statusIdx, func(i int) {
					st.statusFilter = statusIDs[i]
					s.invalidate()
				})
			})

			if st.lastErr != "" && !st.addOpen { // the open dialog shows its own error
				s.consoleFilledCard("auto-err-bar", func() {
					ui.Text(st.lastErr).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.ErrFg))
				})
			}

			// "+ 新建任务" / "编辑任务" dialog: over the page, the task list does
			// not move.
			if st.addOpen {
				isEditing := st.editingID != ""
				isScriptMode := st.mode == apps.ScheduleModeCheckScript

				submitAuto := func() {
					title := s.strSig("auto:in:name", &st.name).Peek()
					expr := s.strSig("auto:in:expr", &st.expr).Peek()
					prompt := s.strSig("auto:in:prompt", &st.prompt).Peek()
					scriptSrc := ""
					timeoutMs := 0
					if st.mode == apps.ScheduleModeCheckScript {
						scriptSrc = s.strSig("auto:in:script", &st.checkScript).Peek()
						timeoutMs, _ = strconv.Atoi(strings.TrimSpace(s.strSig("auto:in:timeout", &st.timeoutStr).Peek()))
					}
					var (
						sc  apps.ScheduledTask
						err error
					)
					if isEditing {
						sc, err = s.automationsUpdateWithMode(st.editingID, title, st.presetKind, expr, st.mode, prompt, scriptSrc, timeoutMs)
					} else {
						sc, err = s.automationsCreateWithMode(title, st.presetKind, expr, st.mode, prompt, scriptSrc, timeoutMs)
					}
					if err != nil {
						st.lastErr = err.Error()
						s.invalidate()
						return
					}
					st.lastErr = ""
					st.addOpen = false
					st.editingID = ""
					st.clearTestPreview()
					if sc.Kind == apps.ScheduleOnce {
						st.kindTab = "once"
					} else {
						st.kindTab = "recurring"
					}
					s.setStr("auto:in:name", &st.name, "")
					s.setStr("auto:in:prompt", &st.prompt, "")
					s.setStr("auto:in:script", &st.checkScript, "")
					if isEditing {
						s.viewsSetNotice(s.tr("已更新任务：", "Task updated: ") + sc.Title)
					} else {
						s.viewsSetNotice(s.tr("已创建任务：", "Task created: ") + sc.Title)
					}
				}

				closeAutoForm := func() {
					st.addOpen = false
					st.editingID = ""
					st.lastErr = ""
					st.clearTestPreview()
					s.invalidate()
				}
				formTitle := s.tr("新建任务", "Create Task")
				if isEditing {
					formTitle = s.tr("编辑任务", "Edit Task")
				}
				s.consoleModalDialog("auto-add-form", formTitle, "", 540, closeAutoForm, func() {
					if st.lastErr != "" {
						ui.Text(st.lastErr).Key("auto-form-err").Style(style.FontSize(sgTextDesc), style.FontWeight(500), style.TextColor(theme.ErrFg))
					}
					// "Prompt | Check script" segmented switch
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
						modeIdx := 0
						if isScriptMode {
							modeIdx = 1
						}
						s.consoleSegmented("auto-mode-tabs", []string{"Prompt", "Check script"}, modeIdx, func(i int) {
							if i == 1 {
								st.mode = apps.ScheduleModeCheckScript
								if strings.TrimSpace(s.strSig("auto:in:script", &st.checkScript).Peek()) == "" {
									s.setStr("auto:in:script", &st.checkScript, defaultCheckScriptStarter)
								}
							} else {
								st.mode = apps.ScheduleModePrompt
							}
							st.clearTestPreview()
							s.invalidate()
						})
					})

					// Schedule type pills: 一次性 / 每小时 / 每天 / Cron
					ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text(s.tr("任务类型：", "Type:")).Style(style.FontSize(curLook().Type.Meta), style.FontWeight(500), style.TextColor(theme.Ink2))
						typeOpts := []struct{ id, lbl, defExpr string }{
							{"once", s.tr("一次性", "One-Shot"), "+30m"},
							{"hourly", s.tr("每小时", "Hourly"), "1h"},
							{"daily", s.tr("每天", "Daily"), "0 9 * * *"},
							{"cron", "Cron", "0 9 * * 1-5"},
						}
						typeLabels := make([]string, len(typeOpts))
						typeIdx := 0
						for i, o := range typeOpts {
							typeLabels[i] = o.lbl
							if st.presetKind == o.id {
								typeIdx = i
							}
						}
						s.consoleFilterChips("auto-kind-chips", typeLabels, typeIdx, func(i int) {
							st.presetKind = typeOpts[i].id
							s.setStr("auto:in:expr", &st.expr, typeOpts[i].defExpr)
							s.invalidate()
						})
					})

					ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
						s.bindInput("auto:in:name", &st.name, nil).
							Placeholder(s.tr("任务名称（如：监管动态巡检）", "Task name")).
							OnSubmit(submitAuto).Key("auto-in-name").Style(style.Grow(1), style.MinWidth(180), s.consoleInputStyle())
						exprHint := s.tr("Cron 表达式（如 0 9 * * 1-5）", "Cron expression")
						if st.presetKind == "once" {
							exprHint = s.tr("执行时间（如 +30m、15:30、明天 9点）", "Run time (e.g. +30m, 15:30)")
						} else if st.presetKind == "hourly" {
							exprHint = s.tr("间隔时长（如 15m、1h）", "Interval (e.g. 15m, 1h)")
						} else if st.presetKind == "daily" {
							exprHint = s.tr("每日 Cron 或 09:00", "Daily cron or 09:00")
						}
						s.bindInput("auto:in:expr", &st.expr, nil).
							Placeholder(exprHint).
							OnSubmit(submitAuto).Key("auto-in-expr").Style(style.Width(220), s.consoleInputStyle())
					})

					if isScriptMode {
						ui.Column().Key("auto-script-editor-box").Style(
							style.Width(style.Fill), style.Padding(10, 12), style.Radius(12), style.Gap(8),
							style.Background(theme.SurfaceLow),
						).Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
								ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(2)).Children(func() {
									ui.Text(s.tr("零 Token 只读预检脚本 (Pure-Go JS Sandbox)", "Zero-Token Check Script (Pure-Go JS Sandbox)")).Style(
										style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink),
									)
									ui.Text(s.tr("可用对象：tools.*（只读，上限 8 次）· state.*（去重游标）· task.info()；无变化返回 { wake: false } 消耗 0 token。", "Host APIs: tools.* (read-only, max 8 calls) · state.* (KV cursor) · task.info(); return { wake: false } for 0 tokens.")).Style(
										style.FontSize(11), style.TextColor(theme.Ink3),
									)
								})
								ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
									ui.Text(s.tr("超时(ms)", "Timeout(ms)")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
									s.bindInput("auto:in:timeout", &st.timeoutStr, nil).
										Placeholder("15000").Key("auto-in-timeout").
										Style(style.Width(76), style.Font(mono), s.consoleInputStyle())
									s.consoleTintedBtn("auto-test-check", "Test check", func() {
										s.automationsRunDryTest(st)
									})
								})
							})

							s.bindArea("auto:in:script", &st.checkScript, func(string) {
								if st.testSummary != "" || st.testPrompt != "" || st.testStateDiff != "" {
									st.clearTestPreview()
									s.invalidate()
								}
							}).
								Lines(6, 12).
								Placeholder("const body = await tools.web_fetch(\"https://example.com/feed.xml\");\nif (body === state.get(\"last\")) return { wake: false };\nstate.set(\"last\", body);\nreturn { wake: true, prompt: \"Feed updated\", tier: \"AMBIENT\" };").
								Key("auto-in-script").
								Style(style.Width(style.Fill), style.Font(mono), style.FontSize(12), style.LineHeight(1.45), s.consoleInputStyle())

							if st.testSummary != "" {
								resBg, resFg := theme.SurfaceContainer, theme.Ink
								if st.testIsErr {
									resBg, resFg = theme.ErrBg, theme.ErrFg
								}
								ui.Column().Key("auto-test-result").Style(
									style.Width(style.Fill), style.Padding(8, 10), style.Radius(10), style.Gap(4),
									style.Background(resBg),
								).Children(func() {
									ui.Text(st.testSummary).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(resFg))
									if st.testPrompt != "" {
										ui.Text(s.tr("拟唤醒 Prompt：", "Proposed wake prompt: ")+oneLine(st.testPrompt, 200)).Style(
											style.FontSize(11.5), style.TextColor(theme.Ink2),
										)
									}
									if st.testStateDiff != "" {
										ui.Text(s.tr("拟变更 State（试跑不落盘）：", "Proposed state diff (not persisted): ")+st.testStateDiff).Style(
											style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3),
										)
									}
								})
							}
						})

						s.bindInput("auto:in:prompt", &st.prompt, nil).
							Placeholder(s.tr("可选补充指令（当预检脚本返回 wake:true 时一并附带给模型）", "Optional companion instructions appended when wake:true")).
							OnSubmit(submitAuto).Key("auto-in-prompt").Style(style.Width(style.Fill), s.consoleInputStyle())
					} else {
						s.bindInput("auto:in:prompt", &st.prompt, nil).
							Placeholder(s.tr("执行指令（留空则到点发送桌面提醒）", "Agent prompt (leave empty for desktop alert)")).
							OnSubmit(submitAuto).Key("auto-in-prompt").Style(style.Width(style.Fill), s.consoleInputStyle())
					}

					modalFooter(func() {
						s.consoleQuietBtn("auto-cancel", s.tr("取消", "Cancel"), closeAutoForm)
						submitLbl := s.tr("创建任务", "Create")
						if isEditing {
							submitLbl = s.tr("保存修改", "Save")
						}
						s.consolePrimaryBtn("auto-create", submitLbl, submitAuto)
					})
				})
			}

			// Adaptive Bento Grid: KPI Stats + Filtered Task List + Quick Actions.
			openPreset := func(kind, mode, name, expr, prompt, script string) {
				st.addOpen = true
				st.editingID = ""
				st.lastErr = ""
				st.clearTestPreview()
				st.presetKind = kind
				st.mode = mode
				s.setStr("auto:in:name", &st.name, name)
				s.setStr("auto:in:expr", &st.expr, expr)
				s.setStr("auto:in:prompt", &st.prompt, prompt)
				s.setStr("auto:in:script", &st.checkScript, script)
				s.invalidate()
			}

			s.consoleMetrics("auto-metrics", []metricItem{
				{
					Label:  s.tr("运行中任务", "Active Tasks"),
					Value:  fmt.Sprint(activeCount),
					Meta:   fmt.Sprintf(s.tr("已暂停 %d 项", "%d paused"), pausedCount),
					Active: st.statusFilter == "active",
					OnClick: func() {
						if st.statusFilter == "active" {
							st.statusFilter = "all"
						} else {
							st.statusFilter = "active"
						}
						s.invalidate()
					},
				},
				{
					Label:  s.tr("周期调度", "Recurring Jobs"),
					Value:  fmt.Sprint(len(recList)),
					Meta:   s.tr("Cron / 间隔轮询", "Cron & intervals"),
					Active: st.kindTab == "recurring",
					OnClick: func() {
						st.kindTab = "recurring"
						s.invalidate()
					},
				},
				{
					Label:  s.tr("单次定时", "One-Shot Jobs"),
					Value:  fmt.Sprint(len(onceList)),
					Meta:   s.tr("到点自动触发", "Scheduled once"),
					Active: st.kindTab == "once",
					OnClick: func() {
						st.kindTab = "once"
						s.invalidate()
					},
				},
				{
					Label:  s.tr("累计执行", "Total Runs"),
					Value:  fmt.Sprint(totalRuns),
					Meta:   fmt.Sprintf(s.tr("已完成 %d 项", "%d completed"), doneCount),
					Active: st.statusFilter == "done",
					OnClick: func() {
						if st.statusFilter == "done" {
							st.statusFilter = "all"
						} else {
							st.statusFilter = "done"
						}
						s.invalidate()
					},
				},
			})

			s.renderBentoGrid("auto-bento", BentoSpec{
				Gap: 14,
				Areas: map[BentoTier][]string{
					BentoUltra: {
						"tasks tasks tasks quick",
					},
					BentoWide: {
						"tasks tasks quick",
					},
					BentoMedium: {
						"tasks tasks",
						"quick quick",
					},
					BentoCompact: {
						"tasks",
						"quick",
					},
				},
				Tiles: []BentoTile{
					{
						ID: "quick",
						Render: func(p BentoPlacement) {
							lk := curLook()
							s.consoleCard("auto-quick-card", func() {
								s.consoleSectionHeader(s.tr("快捷模板", "Quick Actions"), -1, nil)
								ui.Text(s.tr("一键填充常用调度预设", "Prefill common schedules")).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))
								presets := []struct {
									key, lbl, sub, kind, mode, title, expr, prompt, script string
								}{
									{
										"auto-qp-script", s.tr("零 Token 预检巡检", "Zero-Token Check Script"), "cron · */15 * * * *",
										"cron", apps.ScheduleModeCheckScript, s.tr("高频零成本预检", "Zero-Token Status Poll"), "*/15 * * * *",
										"", defaultCheckScriptStarter,
									},
									{
										"auto-qp-daily", s.tr("每日 09:00 早报", "Daily 09:00 Brief"), "0 9 * * *",
										"daily", apps.ScheduleModePrompt, s.tr("每日工作早报", "Daily Morning Brief"), "0 9 * * *",
										s.tr("汇总今日日程、待办与收件箱重点事项", "Summarize today's calendar, todos, and inbox highlights"), "",
									},
									{
										"auto-qp-once", s.tr("30 分钟后提醒", "Remind in 30m"), "+30m",
										"once", apps.ScheduleModePrompt, s.tr("阶段进度提醒", "Follow-up Reminder"), "+30m", "", "",
									},
									{
										"auto-qp-hourly", s.tr("每小时巡检模板", "Hourly Check"), "1h",
										"hourly", apps.ScheduleModePrompt, s.tr("每小时状态巡检", "Hourly Status Check"), "1h",
										s.tr("检查关键任务进度，如有异常立即汇报", "Inspect active jobs and report anomalies"), "",
									},
								}
								s.consoleList("auto-quick-list", len(presets), func(i int) {
									pr := presets[i]
									s.consoleRow(pr.key, func() {
										openPreset(pr.kind, pr.mode, pr.title, pr.expr, pr.prompt, pr.script)
									}, func() {
										ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
											ui.Text(pr.lbl).Style(style.FontSize(lk.Type.Body), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
											ui.Text(pr.sub).Style(style.Font(mono), style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.SingleLine(true))
										})
										ui.Text(s.tr("填充", "Use")).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(lk.Accent.Primary), style.NoShrink(true))
									}).Role(ui.RoleButton).Label(pr.lbl)
								})
							})
						},
					},
					{
						ID: "tasks",
						Render: func(p BentoPlacement) {
							lk := curLook()
							s.consoleCard("auto-list-card", func() {
								listTitle := s.tr("周期任务", "Recurring Tasks")
								if st.kindTab == "once" {
									listTitle = s.tr("一次性任务", "One-Shot Tasks")
								}
								s.consoleSectionHeader(listTitle, len(filtered), nil)

								if len(filtered) == 0 {
									ui.Column().Key("auto-empty").Style(style.Padding(16, 4), style.Gap(4)).Children(func() {
										ui.Text(s.tr("暂无匹配任务", "No matching tasks")).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink))
										ui.Text(s.tr("点击右上角「+ 新建任务」创建一次性任务或周期任务。", "Click + New Task to create a one-shot or recurring task.")).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))
									})
									return
								}

								compactRow := p.Tier == BentoCompact || p.Tier == BentoMedium
								s.consoleList("auto-tasks-list", len(filtered), func(i int) {
									sc := filtered[i]
									isScript := sc.EffectiveMode() == apps.ScheduleModeCheckScript
									isOn := sc.Enabled && !sc.Paused && !sc.Completed
									stLbl, stBg, stFg := s.tr("运行中", "Active"), theme.OkBg, theme.OkFg
									if sc.Completed {
										stLbl, stBg, stFg = s.tr("已完成", "Completed"), lk.TonalBg, theme.Ink3
									} else if sc.Paused && sc.ConsecutiveErrors >= apps.MaxConsecutiveScriptErrors {
										stLbl, stBg, stFg = s.tr("异常熔断暂停", "Circuit Paused"), theme.ErrBg, theme.ErrFg
									} else if !isOn {
										stLbl, stBg, stFg = s.tr("已暂停", "Paused"), theme.WaitBg, theme.WaitFg
									}

									s.consoleRow("auto-row-"+sc.ID, nil, func() {
										ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinWidth(0), style.Gap(6)).Children(func() {
											ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
												if !sc.Completed {
													s.consoleToggleSwitch("auto-sw-"+sc.ID, fmt.Sprintf("Toggle %s", sc.Title), isOn, func() {
														if err := s.automationsSetEnabled(sc.ID, !isOn); err != nil {
															st.lastErr = err.Error()
															s.invalidate()
														}
													})
												}
												minInfoW := float32(240)
												if compactRow {
													minInfoW = 260
												}
												ui.Column().Style(style.Grow(1), style.MinWidth(minInfoW), style.Overflow(style.Clip), style.Gap(3)).Children(func() {
													ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
														ui.Text(sc.Title).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
														s.consolePill(s.automationExprLabel(sc), lk.TonalBg, lk.TonalFg)
														if isScript {
															s.consolePill("Check script", theme.SecContainer, theme.OnSecContainer)
														} else if sc.Category == "watch" || sc.Category == "monitor" {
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
													if isScript {
														checkTelemetry := fmt.Sprintf("Checked %d · Woke %d", sc.CheckCount, sc.WakeCount)
														if sc.LastCheckStatus != "" {
															checkTelemetry += " · " + sc.LastCheckStatus
														}
														timing = checkTelemetry + " · " + timing
													}
													ui.Text(timing).Style(style.Font(mono), style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.SingleLine(true))
												})
												ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
													if isScript && strings.TrimSpace(sc.CheckScript) != "" {
														expanded := st.expandedScripts[sc.ID]
														prevLbl := s.tr("展开脚本", "Preview script")
														if expanded {
															prevLbl = s.tr("收起脚本", "Hide script")
														}
														s.consoleQuietBtn("auto-prev-"+sc.ID, prevLbl, func() {
															st.expandedScripts[sc.ID] = !expanded
															s.invalidate()
														})
													}
													if !sc.Completed {
														runLbl := s.tr("立即执行", "Run Now")
														if isScript {
															runLbl = "Run check now"
														}
														s.consoleTintedBtn("auto-run-"+sc.ID, runLbl, func() {
															if _, err := s.automationsRunNow(sc.ID); err != nil {
																st.lastErr = err.Error()
																s.invalidate()
																return
															}
															st.lastErr = ""
															s.viewsSetNotice(s.tr("已立即执行：", "Triggered now: ") + sc.Title)
														})
														s.consoleQuietBtn("auto-edit-"+sc.ID, s.tr("编辑", "Edit"), func() {
															s.openEditAutomation(st, sc)
														})
													}
													autoConfirmKey := "auto:" + sc.ID
													if s.isDeleteConfirmArmed(autoConfirmKey) {
														s.renderInlineDeleteConfirmPills("auto-del-"+sc.ID, s.tr("确认删除", "Delete"), true, func() {
															s.console.deleteConfirmKey = ""
															if err := s.automationsDelete(sc.ID); err != nil {
																st.lastErr = err.Error()
																s.viewsSetNotice(s.tr("删除定时任务失败：", "Failed to delete schedule: ") + err.Error())
																return
															}
															s.viewsSetNotice(s.tr("已删除定时任务：", "Deleted schedule: ") + sc.Title)
														})
													} else {
														s.consoleMutedGhostBtn("auto-del-"+sc.ID, s.tr("删除", "Delete"), true, func() {
															s.armDeleteConfirm(autoConfirmKey)
														})
													}
												})
											})

											if (isScript && st.expandedScripts[sc.ID]) || sc.Prompt != "" || sc.Condition != "" || sc.LastSummary != "" || sc.LastError != "" || sc.LastCheckError != "" {
												ui.Column().Style(style.Padding(0, 0, 0, 46), style.Gap(4)).Children(func() {
													if isScript && st.expandedScripts[sc.ID] && strings.TrimSpace(sc.CheckScript) != "" {
														ui.Column().Key("auto-script-preview-"+sc.ID).Style(
															style.Width(style.Fill), style.Padding(8, 10), style.Radius(10),
															style.Background(theme.SurfaceLow),
														).Children(func() {
															ui.Text(sc.CheckScript).Style(
																style.Font(mono), style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink2),
															)
														})
													}
													if sc.Condition != "" {
														ui.Text(s.tr("触发条件：", "Condition: ")+sc.Condition).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(theme.Ink2))
													}
													if sc.Prompt != "" {
														ui.Text(sc.Prompt).Style(style.FontSize(lk.Type.Meta), style.LineHeight(1.45), style.TextColor(theme.Ink2))
													}
													errTxt := sc.LastError
													if errTxt == "" {
														errTxt = sc.LastCheckError
													}
													if errTxt != "" {
														ui.Text(s.tr("最近错误：", "Last error: ")+errTxt).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.ErrFg))
													} else if sc.LastSummary != "" {
														ui.Text(s.tr("最近摘要：", "Last summary: ")+oneLine(sc.LastSummary, 90)).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
													}
												})
											}
										})
									})
								})
							})
						},
					},
				},
			})
		},
	)
}
