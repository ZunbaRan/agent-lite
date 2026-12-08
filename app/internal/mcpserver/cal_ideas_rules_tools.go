package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
)

// SetIdeasScanner wires the Shell's read-all / write-ideas-only Ideas analyzer
// runner so `ideas_manage(action:"scan_now")` can trigger an immediate pass.
func (s *Server) SetIdeasScanner(fn func(ctx context.Context) (string, error)) {
	s.ideasScanner = fn
}

func (s *Server) addCalendarIdeasRulesTools() {
	// 1. calendar_manage (Calendar Events + Gantt projection + Todo/Reminder/Project bidirectional linking)
	calHandler := func(ctx context.Context, in struct {
		Action     string `json:"action" jsonschema:"list, upcoming, add, update, delete, gantt, or link"`
		ID         string `json:"id,omitempty" jsonschema:"calendar event ID (for update/delete/link)"`
		Title      string `json:"title,omitempty" jsonschema:"event title (for add/update)"`
		StartAt    string `json:"start_at,omitempty" jsonschema:"local ISO datetime e.g. 2026-12-09T14:00 or 2026-12-09"`
		EndAt      string `json:"end_at,omitempty" jsonschema:"local ISO datetime (optional; defaults to +1h or +1d)"`
		AllDay     bool   `json:"all_day,omitempty" jsonschema:"true for all-day events"`
		Category   string `json:"category,omitempty" jsonschema:"meeting, milestone, focus, deadline, or personal"`
		ProjectID  string `json:"project_id,omitempty" jsonschema:"optional linked project slug"`
		Location   string `json:"location,omitempty" jsonschema:"optional location or meeting link"`
		Notes      string `json:"notes,omitempty" jsonschema:"optional notes"`
		TodoID     string `json:"todo_id,omitempty" jsonschema:"todo ID to link (for add/link) or update Gantt range"`
		ReminderID string `json:"reminder_id,omitempty" jsonschema:"reminder ID to link (for add/link)"`
		Days       int    `json:"days,omitempty" jsonschema:"window days for upcoming/gantt (default 14)"`
		Progress   int    `json:"progress,omitempty" jsonschema:"optional 0..100 progress when updating linked todo range"`
	}) (*Result, any, error) {
		if s.Data == nil || s.Data.Calendar == nil {
			return fail("calendar store is not configured")
		}
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "upcoming"
		}
		if isBGWorker(ctx) && act != "list" && act != "upcoming" && act != "gantt" {
			return fail("background workers have read-only access to calendar_manage (action=%q blocked)", act)
		}
		now := s.Data.Now()
		switch act {
		case "list", "upcoming":
			days := in.Days
			if days <= 0 {
				days = 14
			}
			var evs []apps.CalendarEvent
			if act == "list" {
				evs = s.Data.Calendar.List()
			} else {
				evs = s.Data.Calendar.Upcoming(days)
			}
			if len(evs) == 0 {
				return textResult("No calendar events in range.", map[string]any{"events": []any{}})
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "%d calendar event(s):\n", len(evs))
			for _, ev := range evs {
				proj := ""
				if ev.ProjectID != "" {
					proj = " #" + ev.ProjectID
				}
				links := ""
				if len(ev.LinkedTodoIDs) > 0 || len(ev.LinkedReminderIDs) > 0 {
					links = fmt.Sprintf(" [todos:%d rems:%d]", len(ev.LinkedTodoIDs), len(ev.LinkedReminderIDs))
				}
				fmt.Fprintf(&sb, "- [%s] %s (%s → %s, %s%s)%s\n",
					ev.ID, ev.Title, ev.StartAt.Format("01-02 15:04"), ev.EndAt.Format("01-02 15:04"), ev.Category, proj, links)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"events": evs})

		case "add":
			st, hasTime, err := parseFlexTime(in.StartAt, now)
			if err != nil {
				return fail("start_at: %v", err)
			}
			var en time.Time
			if strings.TrimSpace(in.EndAt) != "" {
				en, _, err = parseFlexTime(in.EndAt, now)
				if err != nil {
					return fail("end_at: %v", err)
				}
			}
			allDay := in.AllDay || !hasTime
			var todoIDs, remIDs []string
			if in.TodoID != "" {
				todoIDs = []string{in.TodoID}
			}
			if in.ReminderID != "" {
				remIDs = []string{in.ReminderID}
			}
			ev, err := s.Data.Calendar.Add(apps.NewCalendarEvent{
				Title:             in.Title,
				StartAt:           st,
				EndAt:             en,
				AllDay:            allDay,
				Category:          in.Category,
				ProjectID:         in.ProjectID,
				Location:          in.Location,
				Notes:             in.Notes,
				LinkedTodoIDs:     todoIDs,
				LinkedReminderIDs: remIDs,
			})
			if err != nil {
				return fail("%v", err)
			}
			if in.TodoID != "" {
				_ = s.Data.Todos.LinkCalendar(in.TodoID, ev.ID)
			}
			if in.ReminderID != "" {
				_ = s.Data.Reminders.LinkWithProject(in.ReminderID, in.ProjectID, in.TodoID, ev.ID)
			}
			return textResult(fmt.Sprintf("已添加日程 [%s] %q（%s → %s）", ev.ID, ev.Title, ev.StartAt.Format("01-02 15:04"), ev.EndAt.Format("01-02 15:04")), ev)

		case "update":
			ev, err := s.Data.Calendar.Update(in.ID, func(e *apps.CalendarEvent) {
				if strings.TrimSpace(in.Title) != "" {
					e.Title = strings.TrimSpace(in.Title)
				}
				if strings.TrimSpace(in.StartAt) != "" {
					if t, _, perr := parseFlexTime(in.StartAt, now); perr == nil {
						e.StartAt = t
					}
				}
				if strings.TrimSpace(in.EndAt) != "" {
					if t, _, perr := parseFlexTime(in.EndAt, now); perr == nil {
						e.EndAt = t
					}
				}
				if in.Category != "" {
					e.Category = in.Category
				}
				if in.ProjectID != "" {
					e.ProjectID = in.ProjectID
				}
				if in.Location != "" {
					e.Location = in.Location
				}
				if in.Notes != "" {
					e.Notes = in.Notes
				}
			})
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已更新日程 [%s] %q", ev.ID, ev.Title), ev)

		case "delete":
			ev, ok := s.Data.Calendar.Get(in.ID)
			if !ok {
				return fail("calendar event %q not found", in.ID)
			}
			if !s.confirm(ctx, ConfirmRequest{
				Title: fmt.Sprintf("Delete calendar event %q?", ev.Title),
				Items: []string{fmt.Sprintf("%s (%s → %s)", ev.Title, ev.StartAt.Format("01-02 15:04"), ev.EndAt.Format("01-02 15:04"))},
				Verb:  "Delete",
			}) {
				return textResult("rejected by user", map[string]any{"rejected": true})
			}
			if _, err := s.Data.Calendar.Delete([]string{in.ID}); err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已删除日程 [%s] %q", ev.ID, ev.Title), map[string]any{"deleted": ev.ID})

		case "link":
			// Flexibly link CalendarEvent <-> Todo <-> Reminder, and/or set Todo Gantt range.
			var linked []string
			if in.ID != "" && in.TodoID != "" {
				if err := s.Data.Calendar.LinkTodo(in.ID, in.TodoID); err != nil {
					return fail("%v", err)
				}
				linked = append(linked, fmt.Sprintf("event:%s <-> todo:%s", in.ID, in.TodoID))
			}
			if in.ID != "" && in.ReminderID != "" {
				if err := s.Data.Calendar.LinkReminder(in.ID, in.ReminderID); err != nil {
					return fail("%v", err)
				}
				linked = append(linked, fmt.Sprintf("event:%s <-> reminder:%s", in.ID, in.ReminderID))
			}
			if in.TodoID != "" && in.ReminderID != "" {
				if err := s.Data.Reminders.LinkWithProject(in.ReminderID, in.ProjectID, in.TodoID, in.ID); err != nil {
					return fail("%v", err)
				}
				linked = append(linked, fmt.Sprintf("todo:%s <-> reminder:%s", in.TodoID, in.ReminderID))
			}
			if in.TodoID != "" && (in.StartAt != "" || in.EndAt != "" || in.ProjectID != "" || in.Progress > 0) {
				var stPtr, enPtr *time.Time
				if in.StartAt != "" {
					if t, _, err := parseFlexTime(in.StartAt, now); err == nil {
						stPtr = &t
					}
				}
				if in.EndAt != "" {
					if t, _, err := parseFlexTime(in.EndAt, now); err == nil {
						enPtr = &t
					}
				}
				var progPtr *int
				if in.Progress > 0 {
					p := in.Progress
					progPtr = &p
				}
				if _, err := s.Data.Todos.SetScheduleMeta(in.TodoID, stPtr, enPtr, in.ProjectID, "", progPtr); err != nil {
					return fail("%v", err)
				}
				linked = append(linked, fmt.Sprintf("todo:%s schedule updated", in.TodoID))
			}
			if len(linked) == 0 {
				return fail("provide at least two of id/todo_id/reminder_id (or todo_id + start_at/end_at/project_id)")
			}
			return textResult("已建立关联："+strings.Join(linked, "；"), map[string]any{"linked": linked})

		case "gantt":
			days := in.Days
			if days <= 0 {
				days = 14
			}
			winStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -1)
			winEnd := winStart.AddDate(0, 0, days+1)
			items := s.Data.GanttTimeline(winStart, winEnd, in.ProjectID)
			if len(items) == 0 {
				return textResult("Gantt timeline has no scheduled events, dated todos, or reminders in this window.", map[string]any{"items": []any{}})
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "Gantt timeline (%s → %s, %d items):\n", winStart.Format("01-02"), winEnd.Format("01-02"), len(items))
			for _, it := range items {
				proj := ""
				if it.ProjectID != "" {
					proj = " #" + it.ProjectID
				}
				fmt.Fprintf(&sb, "- [%s:%s]%s %s (%s → %s)\n", it.Kind, it.ID, proj, it.Title, it.StartAt.Format("01-02 15:04"), it.EndAt.Format("01-02 15:04"))
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"items": items})

		default:
			return fail("calendar action must be list, upcoming, add, update, delete, gantt, or link; got %q", in.Action)
		}
	}
	addOn(s, "calendar_manage", "Manage first-class Calendar events, project Gantt timelines (combining Calendar + Todos + Reminders), and bidirectional links between Calendar, Todos, Reminders, and Projects.", calHandler, s.srv, s.studioSrv, s.workerSrv)

	// 2. ideas_manage (Quiet proactive Ideas inbox — built-in hourly read-all / write-ideas-only background analyzer)
	ideasHandler := func(ctx context.Context, in struct {
		Action          string `json:"action" jsonschema:"list, add, act, convert_automation, dismiss, or scan_now"`
		ID              string `json:"id,omitempty" jsonschema:"idea ID (for act/convert_automation/dismiss)"`
		Title           string `json:"title,omitempty" jsonschema:"idea title (for add)"`
		Rationale       string `json:"rationale,omitempty" jsonschema:"why this idea matters now (for add)"`
		Source          string `json:"source,omitempty" jsonschema:"exact project/wiki/calendar citation (for add)"`
		SuggestedPrompt string `json:"suggested_prompt,omitempty" jsonschema:"prompt to execute or schedule if user approves"`
		SuggestedKind   string `json:"suggested_kind,omitempty" jsonschema:"execute, watch, or monitor"`
		ProjectID       string `json:"project_id,omitempty" jsonschema:"optional project slug"`
		TopicKey        string `json:"topic_key,omitempty" jsonschema:"optional dedup key"`
		CronExpr        string `json:"cron_expr,omitempty" jsonschema:"optional cron for convert_automation"`
		IntervalSeconds int    `json:"interval_seconds,omitempty" jsonschema:"optional interval seconds for convert_automation"`
	}) (*Result, any, error) {
		if s.Data == nil || s.Data.Ideas == nil {
			return fail("ideas store is not configured")
		}
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "list"
		}
		switch act {
		case "list":
			list := s.Data.Ideas.List(apps.IdeaActive)
			lastAt, lastRes := s.Data.Ideas.LastScanInfo()
			if len(list) == 0 {
				msg := "Ideas 收件箱当前为空（宁缺毋滥，无新建议）。"
				if lastAt != nil {
					msg += fmt.Sprintf(" 上次扫描：%s（%s）", lastAt.Format("01-02 15:04"), lastRes)
				}
				return textResult(msg, map[string]any{"ideas": []any{}, "last_result": lastRes})
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "Active Ideas (%d):\n", len(list))
			for _, it := range list {
				fmt.Fprintf(&sb, "- [%s] %s (%s) — %s [source: %s]\n", it.ID, it.Title, it.SuggestedKind, it.Rationale, it.Source)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"ideas": list})

		case "add":
			// Only allowed to write to ideas list (zero side effects on any other store).
			created, ok := s.Data.Ideas.AddCandidate(apps.IdeaCandidate{
				Title:           in.Title,
				Rationale:       in.Rationale,
				Source:          in.Source,
				SuggestedPrompt: in.SuggestedPrompt,
				SuggestedKind:   in.SuggestedKind,
				ProjectID:       in.ProjectID,
				TopicKey:        in.TopicKey,
			})
			if !ok {
				return textResult("Skipped idea (duplicate, recently dismissed, or empty).", map[string]any{"added": false})
			}
			return textResult(fmt.Sprintf("已静默存入 Ideas 收件箱：[%s] %s", created.ID, created.Title), created)

		case "act":
			if isBGWorker(ctx) {
				return fail("background workers cannot mark ideas acted")
			}
			it, err := s.Data.Ideas.SetStatus(in.ID, apps.IdeaActed)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已采用 Idea [%s] %s", it.ID, it.Title), it)

		case "dismiss":
			if isBGWorker(ctx) {
				return fail("background workers cannot dismiss ideas")
			}
			it, err := s.Data.Ideas.SetStatus(in.ID, apps.IdeaDismissed)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已忽略 Idea [%s] %s（同类建议 7 天内不再打扰）", it.ID, it.Title), it)

		case "convert_automation":
			if isBGWorker(ctx) {
				return fail("background workers cannot convert ideas into automations")
			}
			var target *apps.Idea
			for _, it := range s.Data.Ideas.List("") {
				if it.ID == in.ID {
					cp := it
					target = &cp
					break
				}
			}
			if target == nil {
				return fail("idea %q not found", in.ID)
			}
			ns := apps.NewSchedule{
				Title:        target.Title,
				Action:       apps.ActionPrompt,
				Category:     "watch",
				Prompt:       target.SuggestedPrompt,
				DeliveryMode: "inbox",
			}
			if target.ProjectID != "" {
				ns.MountedProjects = []string{target.ProjectID}
			}
			if target.SuggestedKind == "monitor" || in.CronExpr != "" {
				ns.Category = "monitor"
				ns.Kind = apps.ScheduleCron
				ns.CronExpr = in.CronExpr
				if ns.CronExpr == "" {
					ns.CronExpr = "0 9 * * 1-5"
				}
			} else if in.IntervalSeconds >= 60 {
				ns.Kind = apps.ScheduleInterval
				ns.Interval = time.Duration(in.IntervalSeconds) * time.Second
			} else {
				ns.Kind = apps.ScheduleInterval
				ns.Interval = time.Hour
				ns.Condition = target.Rationale
			}
			sc, err := s.Data.Schedules.Add(ns)
			if err != nil {
				return fail("%v", err)
			}
			_, _ = s.Data.Ideas.SetStatus(target.ID, apps.IdeaConverted)
			return textResult(fmt.Sprintf("已将 Idea %q 转为自动任务 [%s]（%s）", target.Title, sc.ID, sc.Category), sc)

		case "scan_now":
			if s.ideasScanner == nil {
				return fail("ideas scanner is not wired")
			}
			summary, err := s.ideasScanner(ctx)
			if err != nil {
				return fail("ideas scan failed: %v", err)
			}
			return textResult(summary, map[string]any{"summary": summary})

		default:
			return fail("ideas action must be list, add, act, convert_automation, dismiss, or scan_now; got %q", in.Action)
		}
	}
	addOn(s, "ideas_manage", "Manage the quiet Ideas inbox (built-in hourly read-all / write-ideas-only background analyzer; zero-noise; one-click execute, convert to automation, or 7-day suppress).", ideasHandler, s.srv, s.studioSrv, s.workerSrv)

	// 3. rules_manage (PRD Chapter 6: 3-tier Rules Governance — Mandatory > Optional > Personal > Project)
	rulesHandler := func(ctx context.Context, in struct {
		Action  string `json:"action" jsonschema:"list, set_optional, toggle_optional, delete_optional, propose_mandatory, or check_conflict"`
		Slug    string `json:"slug,omitempty" jsonschema:"optional rulebook slug (e.g. hk-ma-review)"`
		Title   string `json:"title,omitempty" jsonschema:"human title for the rulebook"`
		Content string `json:"content,omitempty" jsonschema:"rule markdown content or mandatory rule line"`
		Enabled *bool  `json:"enabled,omitempty" jsonschema:"enable or disable toggleable rulebook (default true)"`
	}) (*Result, any, error) {
		if s.memStore == nil {
			return fail("workspace store is not configured")
		}
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "list"
		}
		if isBGWorker(ctx) && act != "list" && act != "check_conflict" {
			return fail("background workers have read-only access to rules_manage (action=%q blocked)", act)
		}
		switch act {
		case "list":
			snap := s.memStore.ListRules()
			var sb strings.Builder
			sb.WriteString("3-Tier Rules Hierarchy (Global Mandatory > Global Optional > Personal > Project):\n")
			fmt.Fprintf(&sb, "- [L1 LOCKED] %s (%s)\n", snap.Mandatory.Title, snap.Mandatory.Path)
			for _, opt := range snap.Optional {
				st := "OFF"
				if opt.Enabled {
					st = "ON"
				}
				fmt.Fprintf(&sb, "- [L2 OPTIONAL %s] %s (slug:%s)\n", st, opt.Title, opt.Slug)
			}
			fmt.Fprintf(&sb, "- [L3 PERSONAL] %s (%s)\n", snap.Personal.Title, snap.Personal.Path)
			return textResult(strings.TrimSpace(sb.String()), snap)

		case "set_optional":
			en := true
			if in.Enabled != nil {
				en = *in.Enabled
			}
			it, err := s.memStore.SetOptionalRule(in.Slug, in.Title, in.Content, en)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已保存 L2 可选规则 [%s] %s（enabled=%v）", it.Slug, it.Title, it.Enabled), it)

		case "toggle_optional":
			en := true
			if in.Enabled != nil {
				en = *in.Enabled
			}
			it, err := s.memStore.ToggleOptionalRule(in.Slug, en)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已切换 L2 可选规则 [%s] %s -> enabled=%v", it.Slug, it.Title, it.Enabled), it)

		case "delete_optional":
			if !s.confirm(ctx, ConfirmRequest{
				Title: fmt.Sprintf("Delete optional rulebook %q?", in.Slug),
				Items: []string{"Remove org/rules/" + memory.SanitizeSlug(in.Slug) + ".md"},
				Verb:  "Delete Rule",
			}) {
				return textResult("rejected by user", map[string]any{"rejected": true})
			}
			if err := s.memStore.DeleteOptionalRule(in.Slug); err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已删除 L2 可选规则 %q", in.Slug), map[string]any{"deleted": in.Slug})

		case "propose_mandatory":
			// PRD Ch. 6: Promoting to global locked org/AGENTS.md ALWAYS requires explicit confirmation.
			if strings.TrimSpace(in.Content) == "" {
				return fail("content is required to propose a mandatory global rule")
			}
			if !s.confirm(ctx, ConfirmRequest{
				Title:  "沉淀为 L1 全局强制规则（org/AGENTS.md）？",
				Items:  []string{strings.TrimSpace(in.Content), "写入后将锁定为最高优先级规则，对所有会话与项目生效"},
				Verb:   "批准合入全局规则",
				Detail: "PRD 第 6 章规则沉淀闭环：严禁静默污染全局规则，须明确审批后合入。",
			}) {
				return textResult("rejected by user", map[string]any{"rejected": true})
			}
			p, err := s.memStore.AppendMandatoryRule(in.Content)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已批准并合入 L1 全局强制规则（%s）", p), map[string]any{"path": p})

		case "check_conflict":
			conflicts := memory.CheckRuleConflict(in.Content)
			if len(conflicts) == 0 {
				return textResult("No conflicts with locked L1 mandatory redlines.", map[string]any{"conflicts": []string{}})
			}
			return textResult("Rule conflicts detected: "+strings.Join(conflicts, "; "), map[string]any{"conflicts": conflicts})

		default:
			return fail("rules action must be list, set_optional, toggle_optional, delete_optional, propose_mandatory, or check_conflict; got %q", in.Action)
		}
	}
	addOn(s, "rules_manage", "Manage 3-tier Rules governance (L1 Global Mandatory locked org/AGENTS.md > L2 Global Optional toggleable org/rules/*.md > L3 Personal USER.md > Project AGENTS.md) with conflict checking and confirm-gated promotion.", rulesHandler, s.srv, s.studioSrv, s.workerSrv)
}

func parseFlexTime(raw string, now time.Time) (t time.Time, hasTime bool, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, fmt.Errorf("empty datetime")
	}
	if strings.HasPrefix(s, "+") {
		d, derr := time.ParseDuration(strings.TrimPrefix(s, "+"))
		if derr != nil || d <= 0 {
			return time.Time{}, false, fmt.Errorf("invalid relative duration %q", raw)
		}
		return now.Add(d), true, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"} {
		if parsed, perr := time.ParseInLocation(layout, s, now.Location()); perr == nil {
			return parsed, true, nil
		}
	}
	if parsed, perr := time.ParseInLocation("2006-01-02", s, now.Location()); perr == nil {
		return parsed, false, nil
	}
	return time.Time{}, false, fmt.Errorf("cannot parse time %q (use YYYY-MM-DD, YYYY-MM-DDTHH:MM, or +1h)", raw)
}
