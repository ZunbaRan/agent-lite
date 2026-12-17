package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/control"
	"agentlite/internal/sysmgr"
)

func (a *cliApp) cmdTodo(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		fs := newFlagSet("todo list")
		filter := fs.String("filter", "open", "today|open|done|all|overdue")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		var items []apps.Todo
		if _, err := a.client.Do(a.ctx, http.MethodGet, control.PathWithQuery("/v1/apps/todos", map[string]string{"filter": *filter}), nil, &items); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(items)
			return nil
		}
		for _, t := range items {
			mark := "[ ]"
			if t.Done {
				mark = "[x]"
			}
			fmt.Fprintf(a.out, "%s %-12s %s\n", mark, t.ID, t.Title)
		}
		return nil

	case "add", "create":
		fs := newFlagSet("todo add")
		due := fs.String("due", "", "due date/time")
		priority := fs.String("priority", "", "high|normal|low")
		project := fs.String("project", "", "project slug")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		title := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if title == "" {
			return control.ErrInvalidArg("usage: agent-lite todo add [--due ...] <title>")
		}
		var item apps.Todo
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/todos", control.CreateTodoRequest{
			Title:    title,
			Due:      *due,
			Priority: *priority,
			Project:  *project,
		}, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "added todo %s: %s\n", item.ID, item.Title)
		return nil

	case "toggle", "done":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite todo toggle <id>")
		}
		var item apps.Todo
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/todos/"+url.PathEscape(args[1])+"/toggle", control.ToggleTodoRequest{}, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "todo %s done=%v\n", item.ID, item.Done)
		return nil

	case "rm", "delete":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite todo rm <id>")
		}
		var res control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodDelete, "/v1/apps/todos/"+url.PathEscape(args[1]), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "deleted todo %s\n", res.ID)
		return nil

	default:
		return control.ErrInvalidArg("unknown todo subcommand: " + args[0] + " (use list|add|toggle|rm)")
	}
}

func (a *cliApp) cmdNote(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		fs := newFlagSet("note list")
		q := fs.String("q", "", "search query")
		limit := fs.Int("limit", 50, "max results")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		path := control.PathWithQuery("/v1/apps/notes", map[string]string{"q": *q, "limit": strconv.Itoa(*limit)})
		var items []apps.Note
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &items); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(items)
			return nil
		}
		for _, n := range items {
			fmt.Fprintf(a.out, "%-12s %s\n", n.ID, n.Title())
		}
		return nil

	case "add", "create":
		fs := newFlagSet("note add")
		title := fs.String("title", "", "note title")
		tagsStr := fs.String("tags", "", "comma-separated tags")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		body := strings.TrimSpace(strings.Join(fs.Args(), " "))
		var tags []string
		for _, t := range strings.Split(*tagsStr, ",") {
			if t = strings.TrimSpace(t); t != "" {
				tags = append(tags, t)
			}
		}
		var item apps.Note
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/notes", control.CreateNoteRequest{
			Title: *title,
			Body:  body,
			Tags:  tags,
		}, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "added note %s: %s\n", item.ID, item.Title())
		return nil

	case "rm", "delete":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite note rm <id>")
		}
		var res control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodDelete, "/v1/apps/notes/"+url.PathEscape(args[1]), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "deleted note %s\n", res.ID)
		return nil

	default:
		return control.ErrInvalidArg("unknown note subcommand: " + args[0] + " (use list|add|rm)")
	}
}

func (a *cliApp) cmdReminder(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		fs := newFlagSet("reminder list")
		all := fs.Bool("all", false, "include fired reminders")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		path := "/v1/apps/reminders"
		if *all {
			path += "?all=1"
		}
		var items []apps.Reminder
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &items); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(items)
			return nil
		}
		for _, r := range items {
			fmt.Fprintf(a.out, "%-12s %s  %s\n", r.ID, r.At.Format("2006-01-02 15:04"), r.Text)
		}
		return nil

	case "add", "create":
		fs := newFlagSet("reminder add")
		at := fs.String("at", "", "time (RFC3339 or duration like 10m)")
		project := fs.String("project", "", "project slug")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		text := strings.TrimSpace(strings.Join(fs.Args(), " "))
		var item apps.Reminder
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/reminders", control.CreateReminderRequest{
			Text:    text,
			At:      *at,
			Project: *project,
		}, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "added reminder %s at %s: %s\n", item.ID, item.At.Format(time.RFC3339), item.Text)
		return nil

	case "rm", "delete", "cancel":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite reminder rm <id>")
		}
		var res control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodDelete, "/v1/apps/reminders/"+url.PathEscape(args[1]), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "deleted reminder %s\n", res.ID)
		return nil

	default:
		return control.ErrInvalidArg("unknown reminder subcommand: " + args[0] + " (use list|add|rm)")
	}
}

func (a *cliApp) cmdTimer(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		var items []apps.Timer
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/apps/timers", nil, &items); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(items)
			return nil
		}
		for _, tm := range items {
			fmt.Fprintf(a.out, "%-12s %-14s %s\n", tm.ID, tm.Length, tm.Title())
		}
		return nil

	case "start", "add":
		fs := newFlagSet("timer start")
		label := fs.String("label", "", "timer label")
		kind := fs.String("kind", "timer", "timer|focus|break")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		durStr := strings.TrimSpace(strings.Join(fs.Args(), " "))
		var item apps.Timer
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/timers", control.CreateTimerRequest{
			Label:    *label,
			Duration: durStr,
			Kind:     *kind,
		}, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "started timer %s (%s): %s\n", item.ID, item.Length, item.Title())
		return nil

	case "stop", "rm", "delete", "cancel":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite timer stop <id>")
		}
		var res control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodDelete, "/v1/apps/timers/"+url.PathEscape(args[1]), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "stopped timer %s\n", res.ID)
		return nil

	default:
		return control.ErrInvalidArg("unknown timer subcommand: " + args[0] + " (use list|start|stop)")
	}
}

func (a *cliApp) cmdSchedule(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		fs := newFlagSet("schedule list")
		all := fs.Bool("all", false, "include completed schedules")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		path := "/v1/apps/schedules"
		if *all {
			path += "?all=1"
		}
		var items []apps.ScheduledTask
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &items); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(items)
			return nil
		}
		for _, sc := range items {
			extra := ""
			if sc.EffectiveMode() == apps.ScheduleModeCheckScript {
				extra = fmt.Sprintf(" [check_script checked=%d woke=%d]", sc.CheckCount, sc.WakeCount)
			}
			fmt.Fprintf(a.out, "%-12s %-10s %-14s %s%s\n", sc.ID, sc.Kind, sc.CronExpr, sc.Title, extra)
		}
		return nil

	case "add", "create":
		fs := newFlagSet("schedule add")
		name := fs.String("name", "", "schedule name")
		cronExpr := fs.String("cron", "", "5-field cron expression")
		intervalStr := fs.String("interval", "", "repeat interval e.g. 10m")
		runAt := fs.String("at", "", "one-shot run time")
		mode := fs.String("mode", "", "schedule mode: prompt (default) or check_script")
		script := fs.String("script", "", "inline JS check_script source")
		scriptFile := fs.String("script-file", "", "path to JS check_script file")
		timeoutMs := fs.Int("timeout-ms", 0, "check_script timeout in milliseconds (default 15000, max 30000)")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		checkScript := strings.TrimSpace(*script)
		if *scriptFile != "" {
			raw, err := os.ReadFile(*scriptFile)
			if err != nil {
				return control.ErrInvalidArg("read --script-file: " + err.Error())
			}
			checkScript = strings.TrimSpace(string(raw))
		}
		prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
		intervalSecs := 0
		if *intervalStr != "" {
			d, err := time.ParseDuration(*intervalStr)
			if err != nil {
				return control.ErrInvalidArg("invalid --interval: " + err.Error())
			}
			intervalSecs = int(d.Seconds())
		}
		var item apps.ScheduledTask
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/schedules", control.CreateScheduleRequest{
			Name:            *name,
			Mode:            strings.TrimSpace(*mode),
			CheckScript:     checkScript,
			ScriptTimeoutMs: *timeoutMs,
			Cron:            *cronExpr,
			IntervalSeconds: intervalSecs,
			RunAt:           *runAt,
			Prompt:          prompt,
			TargetSession:   a.opts.Session,
		}, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "added schedule %s (%s): %s\n", item.ID, item.EffectiveMode(), item.Title)
		return nil

	case "test", "dry-run":
		fs := newFlagSet("schedule test")
		id := fs.String("id", "", "existing schedule ID to dry-run")
		title := fs.String("name", "", "optional task title for task.info()")
		script := fs.String("script", "", "inline JS check_script source")
		scriptFile := fs.String("script-file", "", "path to JS check_script file")
		timeoutMs := fs.Int("timeout-ms", 0, "check_script timeout in milliseconds")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		checkScript := strings.TrimSpace(*script)
		if *scriptFile != "" {
			raw, err := os.ReadFile(*scriptFile)
			if err != nil {
				return control.ErrInvalidArg("read --script-file: " + err.Error())
			}
			checkScript = strings.TrimSpace(string(raw))
		}
		if checkScript == "" && len(fs.Args()) > 0 {
			checkScript = strings.TrimSpace(strings.Join(fs.Args(), " "))
		}
		var res control.TestScheduleScriptResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/schedules/test", control.TestScheduleScriptRequest{
			ScheduleID:      strings.TrimSpace(*id),
			Title:           strings.TrimSpace(*title),
			CheckScript:     checkScript,
			ScriptTimeoutMs: *timeoutMs,
		}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "dry-run wake=%v (%dms, %d tool calls)\n", res.Wake, res.DurationMs, res.ToolCalls)
		if res.Wake {
			fmt.Fprintf(a.out, "tier=%s complete_watch=%v\nprompt: %s\n", res.Tier, res.CompleteWatch, res.Prompt)
		}
		if len(res.StateUpdated) > 0 || len(res.StateDeleted) > 0 {
			fmt.Fprintf(a.out, "state diff (uncommitted): updated=%v deleted=%v\n", res.StateUpdated, res.StateDeleted)
		}
		return nil

	case "rm", "delete":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite schedule rm <id>")
		}
		var res control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodDelete, "/v1/apps/schedules/"+url.PathEscape(args[1]), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "deleted schedule %s\n", res.ID)
		return nil

	default:
		return control.ErrInvalidArg("unknown schedule subcommand: " + args[0] + " (use list|add|test|rm)")
	}
}

func (a *cliApp) cmdInbox(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		fs := newFlagSet("inbox list")
		kind := fs.String("kind", "", "a2a|approval|deadline|triage")
		status := fs.String("status", "", "pending|done|snoozed")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		path := control.PathWithQuery("/v1/apps/inbox", map[string]string{"kind": *kind, "status": *status})
		var items []apps.InboxItem
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &items); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(items)
			return nil
		}
		for _, it := range items {
			fmt.Fprintf(a.out, "%-12s %-10s %-8s %s\n", it.ID, it.Kind, it.Status, it.Title)
		}
		return nil

	case "add", "create":
		fs := newFlagSet("inbox add")
		kind := fs.String("kind", "triage", "a2a|approval|deadline|triage")
		body := fs.String("body", "", "details")
		source := fs.String("source", "cli", "source label")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		title := strings.TrimSpace(strings.Join(fs.Args(), " "))
		var item apps.InboxItem
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/inbox", control.CreateInboxRequest{
			Title:  title,
			Body:   *body,
			Kind:   *kind,
			Source: *source,
		}, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "added inbox item %s: %s\n", item.ID, item.Title)
		return nil

	case "resolve":
		fs := newFlagSet("inbox resolve")
		resolution := fs.String("resolution", "", "resolution note")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() < 1 {
			return control.ErrInvalidArg("usage: agent-lite inbox resolve <id>")
		}
		var item apps.InboxItem
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/inbox/"+url.PathEscape(fs.Arg(0))+"/resolve", control.ResolveInboxRequest{
			Status:     apps.InboxDone,
			Resolution: *resolution,
		}, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "resolved inbox item %s\n", item.ID)
		return nil

	case "rm", "delete":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite inbox rm <id>")
		}
		var res control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodDelete, "/v1/apps/inbox/"+url.PathEscape(args[1]), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "deleted inbox item %s\n", res.ID)
		return nil

	default:
		return control.ErrInvalidArg("unknown inbox subcommand: " + args[0] + " (use list|add|resolve|rm)")
	}
}

func (a *cliApp) cmdIdea(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		fs := newFlagSet("idea list")
		status := fs.String("status", "", "active|acted|converted|dismissed")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		var res control.IdeasResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, control.PathWithQuery("/v1/apps/ideas", map[string]string{"status": *status}), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		for _, it := range res.Ideas {
			fmt.Fprintf(a.out, "%-14s %-10s %s\n", it.ID, it.Status, it.Title)
		}
		return nil

	case "scan":
		var res control.IdeasResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/ideas", control.IdeasActionRequest{Action: "scan"}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "ideas scan complete (%d items)\n", len(res.Ideas))
		return nil

	case "dismiss":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite idea dismiss <id>")
		}
		var item apps.Idea
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/ideas/"+url.PathEscape(args[1])+"/dismiss", nil, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "dismissed idea %s\n", item.ID)
		return nil

	default:
		return control.ErrInvalidArg("unknown idea subcommand: " + args[0] + " (use list|scan|dismiss)")
	}
}

func (a *cliApp) cmdArtifact(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		fs := newFlagSet("artifact list")
		kind := fs.String("kind", "all", "cards|files|all")
		project := fs.String("project", "", "project slug")
		q := fs.String("q", "", "search query")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		path := control.PathWithQuery("/v1/apps/artifacts", map[string]string{
			"kind":    *kind,
			"project": *project,
			"q":       *q,
		})
		var res control.ArtifactsResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		for _, c := range res.Cards {
			fmt.Fprintf(a.out, "[card] %-12s %s\n", c.ID, c.Title)
		}
		for _, f := range res.Files {
			fmt.Fprintf(a.out, "[file] %-14s %s (%d bytes)\n", f.ID, f.Name, f.Size)
		}
		return nil

	case "rm", "delete":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite artifact rm <id>")
		}
		var res control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodDelete, "/v1/apps/artifacts/"+url.PathEscape(args[1]), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "deleted artifact %s\n", res.ID)
		return nil

	default:
		return control.ErrInvalidArg("unknown artifact subcommand: " + args[0] + " (use list|rm)")
	}
}

func (a *cliApp) cmdClip(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		fs := newFlagSet("clip list")
		q := fs.String("q", "", "search query")
		limit := fs.Int("limit", 30, "max clips")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		path := control.PathWithQuery("/v1/apps/clips", map[string]string{"q": *q, "limit": strconv.Itoa(*limit)})
		var items []apps.Clip
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &items); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(items)
			return nil
		}
		for _, c := range items {
			fmt.Fprintf(a.out, "%-12s %-6s %s\n", c.ID, c.Kind, c.Preview())
		}
		return nil

	case "add":
		text := strings.TrimSpace(strings.Join(args[1:], " "))
		if text == "" {
			return control.ErrInvalidArg("usage: agent-lite clip add <text>")
		}
		var item apps.Clip
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/clips", control.CreateClipRequest{Text: text, Source: "cli"}, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "added clip %s\n", item.ID)
		return nil

	case "rm", "delete":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite clip rm <id>")
		}
		var res control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodDelete, "/v1/apps/clips/"+url.PathEscape(args[1]), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "deleted clip %s\n", res.ID)
		return nil

	default:
		return control.ErrInvalidArg("unknown clip subcommand: " + args[0] + " (use list|add|rm)")
	}
}

func (a *cliApp) cmdSkill(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		var items []control.SkillItem
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/skills", nil, &items); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(items)
			return nil
		}
		for _, sk := range items {
			state := "on"
			if !sk.Enabled {
				state = "off"
			}
			fmt.Fprintf(a.out, "%-24s %-4s %s\n", sk.ID, state, sk.Description)
		}
		return nil

	case "enable", "disable":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite skill " + args[0] + " <name>")
		}
		en := strings.ToLower(args[0]) == "enable"
		var item control.SkillItem
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/skills/"+url.PathEscape(args[1])+"/toggle", control.ToggleRequest{Enabled: &en}, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "skill %s enabled=%v\n", item.ID, item.Enabled)
		return nil

	default:
		return control.ErrInvalidArg("unknown skill subcommand: " + args[0] + " (use list|enable|disable)")
	}
}

func (a *cliApp) cmdMCP(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		var items []sysmgr.MCPServer
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/mcp", nil, &items); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(items)
			return nil
		}
		for _, srv := range items {
			state := "on"
			if !srv.IsEnabled() {
				state = "off"
			}
			fmt.Fprintf(a.out, "%-20s %-4s %-10s %s\n", srv.Name, state, srv.EffectiveExposure(), srv.TransportSummary())
		}
		return nil

	case "enable", "disable":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite mcp " + args[0] + " <name>")
		}
		en := strings.ToLower(args[0]) == "enable"
		var item sysmgr.MCPServer
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/mcp/"+url.PathEscape(args[1])+"/toggle", control.ToggleRequest{Enabled: &en}, &item); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(item)
			return nil
		}
		fmt.Fprintf(a.out, "mcp %s enabled=%v\n", item.Name, item.IsEnabled())
		return nil

	default:
		return control.ErrInvalidArg("unknown mcp subcommand: " + args[0] + " (use list|enable|disable)")
	}
}

func (a *cliApp) cmdQuick(args []string) error {
	expr := strings.TrimSpace(strings.Join(args, " "))
	if expr == "" {
		return control.ErrInvalidArg("usage: agent-lite quick <expression>")
	}
	var res control.QuickResponse
	if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/apps/quick", control.QuickRequest{Query: expr}, &res); err != nil {
		return err
	}
	if a.opts.JSON {
		a.emitJSON(res)
		return nil
	}
	if !res.Matched {
		fmt.Fprintln(a.out, "(no quick answer)")
		return nil
	}
	fmt.Fprintln(a.out, res.Text)
	return nil
}
