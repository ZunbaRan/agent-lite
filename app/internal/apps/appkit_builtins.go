package apps

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"agentlite/pkg/appkit"
)

// BuiltinAppDescriptors returns the canonical zero-UI AppDescriptors for Agent Lite's
// first-party Timers ("timers") and Todos ("todos") applications, shared identically
// between the live GUI Shell (Board, Floating Cards, Pin Dock) and Headless CLI / control.sock.
func BuiltinAppDescriptors(data *Data, onUserAction ...func(appID, event, summary string)) []appkit.AppDescriptor {
	var notify func(string, string, string)
	if len(onUserAction) > 0 {
		notify = onUserAction[0]
	}
	return []appkit.AppDescriptor{
		buildTimersAppDescriptor(data, notify),
		buildTodosAppDescriptor(data, notify),
	}
}

func buildTimersAppDescriptor(data *Data, notify func(appID, event, summary string)) appkit.AppDescriptor {
	startTimer := func(actx appkit.ActionContext, minutes float64, label string, kind TimerKind) (appkit.ActionResult, error) {
		if data == nil || data.Timers == nil {
			return appkit.ActionResult{}, fmt.Errorf("timers store is unavailable")
		}
		dur := time.Duration(minutes * float64(time.Minute))
		if dur <= 0 {
			if kind == KindFocus {
				dur = DefaultFocus
			} else {
				dur = 5 * time.Minute
			}
		}
		tm, err := data.Timers.Start(dur, label, kind)
		if err != nil {
			return appkit.ActionResult{}, err
		}
		summary := fmt.Sprintf("started %s (%s)", tm.Title(), FormatClock(tm.Length))
		if actx.Principal == "human" && notify != nil {
			notify("timers", "timer:item:started", fmt.Sprintf("user started a %s %s", FormatClock(tm.Length), tm.Kind))
		}
		tmID := tm.ID
		return appkit.ActionResult{
			OK:      true,
			Summary: summary,
			Data: map[string]any{
				"id":       tm.ID,
				"label":    tm.Title(),
				"kind":     string(tm.Kind),
				"duration": FormatClock(tm.Length),
			},
			Undo: func(context.Context) error {
				data.Timers.Cancel([]string{tmID})
				return nil
			},
		}, nil
	}

	return appkit.AppDescriptor{
		ID:          "timers",
		Name:        "Focus Timer",
		Version:     "1.0.0",
		Description: "Countdown timers and 25-minute Pomodoro focus sessions with detachable desktop quick controls.",
		Seed:        "teal",
		Icon:        "clock",
		Actions: []appkit.ActionSpec{
			{
				Name:        "status",
				Description: "Inspect currently running timers and remaining countdowns.",
				Risk:        appkit.RiskReadOnly,
				ExposeAgent: true,
				Handler: func(_ appkit.ActionContext, _ map[string]any) (appkit.ActionResult, error) {
					if data == nil || data.Timers == nil {
						return appkit.ActionResult{OK: true, Summary: "no timers running", Data: map[string]any{"running": 0}}, nil
					}
					now := data.Now()
					running := data.Timers.Running()
					items := make([]map[string]any, 0, len(running))
					for _, tm := range running {
						items = append(items, map[string]any{
							"id":        tm.ID,
							"title":     tm.Title(),
							"kind":      string(tm.Kind),
							"paused":    tm.Paused,
							"remaining": FormatClock(tm.Remaining(now)),
						})
					}
					return appkit.ActionResult{
						OK:      true,
						Summary: data.Timers.Summary(),
						Data: map[string]any{
							"running": len(running),
							"timers":  items,
						},
					}, nil
				},
			},
			{
				Name:        "start_focus",
				Description: "Start a 25-minute Pomodoro focus session (reversible via Undo).",
				Risk:        appkit.RiskWrite,
				ExposeAgent: true,
				Handler: func(actx appkit.ActionContext, args map[string]any) (appkit.ActionResult, error) {
					mins := parseFloatArg(args, "minutes", 25)
					label := parseStringArg(args, "label", "")
					return startTimer(actx, mins, label, KindFocus)
				},
			},
			{
				Name:        "start_preset",
				Description: "Start a countdown timer for the given minutes and optional label (reversible via Undo).",
				Risk:        appkit.RiskWrite,
				ExposeAgent: true,
				Handler: func(actx appkit.ActionContext, args map[string]any) (appkit.ActionResult, error) {
					mins := parseFloatArg(args, "minutes", 5)
					label := parseStringArg(args, "label", "")
					kindStr := strings.ToLower(parseStringArg(args, "kind", string(KindTimer)))
					kind := KindTimer
					if kindStr == string(KindFocus) {
						kind = KindFocus
					} else if kindStr == string(KindBreak) {
						kind = KindBreak
					}
					return startTimer(actx, mins, label, kind)
				},
			},
			{
				Name:        "toggle_pause",
				Description: "Pause or resume the active countdown timer (reversible via Undo).",
				Risk:        appkit.RiskWrite,
				ExposeAgent: true,
				Handler: func(_ appkit.ActionContext, args map[string]any) (appkit.ActionResult, error) {
					if data == nil || data.Timers == nil {
						return appkit.ActionResult{}, fmt.Errorf("timers store is unavailable")
					}
					targetID := parseStringArg(args, "id", parseStringArg(args, "record", ""))
					var target Timer
					found := false
					if targetID != "" {
						target, found = data.Timers.Get(targetID)
					} else if running := data.Timers.Running(); len(running) > 0 {
						target, found = running[0], true
					}
					if !found || target.Done {
						return appkit.ActionResult{}, fmt.Errorf("no active timer to pause or resume")
					}
					prevPaused := target.Paused
					updated, ok := data.Timers.Pause(target.ID, !prevPaused)
					if !ok {
						return appkit.ActionResult{}, fmt.Errorf("timer %s is no longer active", target.ID)
					}
					verb := "paused"
					if !updated.Paused {
						verb = "resumed"
					}
					id := updated.ID
					return appkit.ActionResult{
						OK:      true,
						Summary: fmt.Sprintf("%s %s", verb, updated.Title()),
						Data:    map[string]any{"id": id, "paused": updated.Paused},
						Undo: func(context.Context) error {
							data.Timers.Pause(id, prevPaused)
							return nil
						},
					}, nil
				},
			},
			{
				Name:        "cancel_active",
				Description: "Stop the active timer (or specified timer id) with one-step Undo restore.",
				Risk:        appkit.RiskWrite,
				ExposeAgent: true,
				Handler: func(actx appkit.ActionContext, args map[string]any) (appkit.ActionResult, error) {
					if data == nil || data.Timers == nil {
						return appkit.ActionResult{}, fmt.Errorf("timers store is unavailable")
					}
					targetID := parseStringArg(args, "id", parseStringArg(args, "record", ""))
					if targetID == "" {
						running := data.Timers.Running()
						if len(running) == 0 {
							return appkit.ActionResult{}, fmt.Errorf("no running timer to stop")
						}
						targetID = running[0].ID
					}
					removed, undo := data.Timers.Cancel([]string{targetID})
					if len(removed) == 0 {
						return appkit.ActionResult{}, fmt.Errorf("timer %q not found or already finished", targetID)
					}
					if actx.Principal == "human" && notify != nil {
						notify("timers", "timer:item:stopped", fmt.Sprintf("user stopped %s", removed[0].Title()))
					}
					return appkit.ActionResult{
						OK:      true,
						Summary: fmt.Sprintf("stopped %s", removed[0].Title()),
						Data:    map[string]any{"id": removed[0].ID, "stopped": len(removed)},
						Undo: func(context.Context) error {
							undo()
							return nil
						},
					}, nil
				},
			},
		},
		Controls: []appkit.ControlSpec{
			{
				ID:          "focus-25",
				Kind:        "button",
				Label:       "Focus 25",
				Action:      "start_focus",
				DefaultArgs: map[string]any{"minutes": 25},
				Detachable:  true,
				CompactSize: [2]int{210, 68},
				Snapshot: func(_ context.Context, _ *appkit.AppStorage, _ map[string]string) appkit.ControlSnapshot {
					sub := "25:00"
					val := 0
					if data != nil && data.Timers != nil {
						running := data.Timers.Running()
						val = len(running)
						if len(running) > 0 {
							sub = FormatClock(running[0].Remaining(data.Now()))
						}
					}
					return appkit.ControlSnapshot{
						Kind:       "button",
						Label:      "Focus 25",
						Subtitle:   sub,
						Value:      val,
						Enabled:    true,
						Detachable: true,
						Action:     appkit.ActionURI("timers", "start_focus"),
						Seed:       "teal",
					}
				},
			},
			{
				ID:          "timer-5m",
				Kind:        "button",
				Label:       "5 min",
				Subtitle:    "5:00",
				Action:      "start_preset",
				DefaultArgs: map[string]any{"minutes": 5, "kind": "timer"},
				Detachable:  true,
				CompactSize: [2]int{180, 64},
			},
			{
				ID:          "timer-10m",
				Kind:        "button",
				Label:       "10 min",
				Subtitle:    "10:00",
				Action:      "start_preset",
				DefaultArgs: map[string]any{"minutes": 10, "kind": "timer"},
				Detachable:  true,
				CompactSize: [2]int{180, 64},
			},
			{
				ID:          "pause-resume",
				Kind:        "toggle",
				Label:       "Pause / Resume",
				Action:      "toggle_pause",
				Detachable:  true,
				CompactSize: [2]int{190, 64},
				Snapshot: func(_ context.Context, _ *appkit.AppStorage, _ map[string]string) appkit.ControlSnapshot {
					enabled := false
					activeRunning := false
					lbl := "Pause"
					sub := "Idle"
					if data != nil && data.Timers != nil {
						if r := data.Timers.Running(); len(r) > 0 {
							enabled = true
							activeRunning = !r[0].Paused
							sub = FormatClock(r[0].Remaining(data.Now()))
							if r[0].Paused {
								lbl = "Resume"
							}
						}
					}
					return appkit.ControlSnapshot{
						Kind:       "toggle",
						Label:      lbl,
						Subtitle:   sub,
						Value:      activeRunning,
						Enabled:    enabled,
						Detachable: true,
						Action:     appkit.ActionURI("timers", "toggle_pause"),
						Seed:       "teal",
					}
				},
			},
			{
				ID:          "stop-active",
				Kind:        "button",
				Label:       "Stop Timer",
				Action:      "cancel_active",
				Detachable:  true,
				CompactSize: [2]int{180, 64},
				Snapshot: func(_ context.Context, _ *appkit.AppStorage, _ map[string]string) appkit.ControlSnapshot {
					n := 0
					sub := "None active"
					if data != nil && data.Timers != nil {
						r := data.Timers.Running()
						n = len(r)
						if n > 0 {
							sub = fmt.Sprintf("%s · %s", r[0].Title(), FormatClock(r[0].Remaining(data.Now())))
						}
					}
					return appkit.ControlSnapshot{
						Kind:       "button",
						Label:      "Stop Timer",
						Subtitle:   sub,
						Value:      n,
						Enabled:    n > 0,
						Detachable: true,
						Action:     appkit.ActionURI("timers", "cancel_active"),
						Seed:       "teal",
					}
				},
			},
		},
		Surfaces: []appkit.SurfaceViewSpec{{
			ID:         "list",
			Title:      "Focus Timer",
			Kind:       "native",
			Board:      true,
			Detachable: true,
			DefaultW:   360,
			DefaultH:   460,
		}},
	}
}

func buildTodosAppDescriptor(data *Data, notify func(appID, event, summary string)) appkit.AppDescriptor {
	return appkit.AppDescriptor{
		ID:          "todos",
		Name:        "Todos",
		Version:     "1.0.0",
		Description: "Personal task list with natural-language due dates, detachable one-click completion controls, and Undo.",
		Seed:        "terracotta",
		Icon:        "list-checks",
		Actions: []appkit.ActionSpec{
			{
				Name:        "status",
				Description: "Read open, due-today, overdue, and completed todo counts.",
				Risk:        appkit.RiskReadOnly,
				ExposeAgent: true,
				Handler: func(_ appkit.ActionContext, _ map[string]any) (appkit.ActionResult, error) {
					if data == nil || data.Todos == nil {
						return appkit.ActionResult{OK: true, Summary: "0 open"}, nil
					}
					return appkit.ActionResult{
						OK:      true,
						Summary: data.Todos.Summary(),
						Data: map[string]any{
							"open":    len(data.Todos.List(FilterOpen)),
							"today":   len(data.Todos.List(FilterToday)),
							"overdue": len(data.Todos.List(FilterOverdue)),
							"done":    len(data.Todos.List(FilterDone)),
						},
					}, nil
				},
			},
			{
				Name:        "quick_add",
				Description: "Create a new todo item (parsing natural due date expressions) with Undo support.",
				Risk:        appkit.RiskWrite,
				ExposeAgent: true,
				Handler: func(actx appkit.ActionContext, args map[string]any) (appkit.ActionResult, error) {
					if data == nil || data.Todos == nil {
						return appkit.ActionResult{}, fmt.Errorf("todos store is unavailable")
					}
					raw := strings.TrimSpace(parseStringArg(args, "title", parseStringArg(args, "text", "")))
					if raw == "" {
						return appkit.ActionResult{}, fmt.Errorf("title is required")
					}
					item := NewTodo{Title: raw, SessionID: actx.SessionID}
					if p, ok := ParseDate(raw, data.Now()); ok && p.Rest != "" {
						at := p.At
						item.Title, item.Due, item.DueTime = p.Rest, &at, p.HasTime
					}
					added, undo, err := data.Todos.Add(item)
					if err != nil {
						return appkit.ActionResult{}, err
					}
					td := added[0]
					if actx.Principal == "human" && notify != nil {
						notify("todos", "todo:item:added", fmt.Sprintf("user added todo %q", td.Title))
					}
					return appkit.ActionResult{
						OK:      true,
						Summary: fmt.Sprintf("added todo %q", td.Title),
						Data:    map[string]any{"id": td.ID, "title": td.Title},
						Undo: func(context.Context) error {
							undo()
							return nil
						},
					}, nil
				},
			},
			{
				Name:        "complete_next",
				Description: "Complete the highest-priority open todo (or specific id/record) with one-step Undo.",
				Risk:        appkit.RiskWrite,
				ExposeAgent: true,
				Handler: func(actx appkit.ActionContext, args map[string]any) (appkit.ActionResult, error) {
					if data == nil || data.Todos == nil {
						return appkit.ActionResult{}, fmt.Errorf("todos store is unavailable")
					}
					targetID := parseStringArg(args, "id", parseStringArg(args, "record", ""))
					if targetID == "" {
						open := data.Todos.List(FilterOpen)
						if len(open) == 0 {
							return appkit.ActionResult{}, fmt.Errorf("no open todos to complete")
						}
						targetID = open[0].ID
					}
					changed, undo, err := data.Todos.SetDone([]string{targetID}, true)
					if err != nil {
						return appkit.ActionResult{}, err
					}
					if len(changed) == 0 {
						return appkit.ActionResult{}, fmt.Errorf("todo %q not found or already completed", targetID)
					}
					td := changed[0]
					if actx.Principal == "human" && notify != nil {
						notify("todos", "todo:item:completed", fmt.Sprintf("user completed todo %q", td.Title))
					}
					return appkit.ActionResult{
						OK:      true,
						Summary: fmt.Sprintf("completed %q", td.Title),
						Data:    map[string]any{"id": td.ID, "title": td.Title, "done": true},
						Undo: func(context.Context) error {
							undo()
							return nil
						},
					}, nil
				},
			},
			{
				Name:        "toggle_item",
				Description: "Toggle completion state of a specific todo by id/record with Undo.",
				Risk:        appkit.RiskWrite,
				ExposeAgent: true,
				Handler: func(actx appkit.ActionContext, args map[string]any) (appkit.ActionResult, error) {
					if data == nil || data.Todos == nil {
						return appkit.ActionResult{}, fmt.Errorf("todos store is unavailable")
					}
					targetID := parseStringArg(args, "id", parseStringArg(args, "record", ""))
					if targetID == "" {
						if open := data.Todos.List(FilterOpen); len(open) > 0 {
							targetID = open[0].ID
						}
					}
					if targetID == "" {
						return appkit.ActionResult{}, fmt.Errorf("id or record parameter is required")
					}
					cur, ok := data.Todos.Get(targetID)
					if !ok {
						return appkit.ActionResult{}, fmt.Errorf("todo %q not found", targetID)
					}
					nextDone := !cur.Done
					if rawVal, hasVal := args["value"]; hasVal {
						if b, bok := rawVal.(bool); bok {
							nextDone = b
						}
					}
					changed, undo, err := data.Todos.SetDone([]string{targetID}, nextDone)
					if err != nil {
						return appkit.ActionResult{}, err
					}
					verb := "completed"
					if !nextDone {
						verb = "reopened"
					}
					if actx.Principal == "human" && notify != nil {
						notify("todos", "todo:item:"+verb, fmt.Sprintf("user %s todo %q", verb, cur.Title))
					}
					return appkit.ActionResult{
						OK:      true,
						Summary: fmt.Sprintf("%s %q", verb, cur.Title),
						Data:    map[string]any{"id": cur.ID, "title": cur.Title, "done": nextDone, "changed": len(changed)},
						Undo: func(context.Context) error {
							undo()
							return nil
						},
					}, nil
				},
			},
			{
				Name:        "clear_completed",
				Description: "Delete all completed todos (requires HITL confirmation; reversible via Undo).",
				Risk:        appkit.RiskConfirm,
				ExposeAgent: true,
				Handler: func(_ appkit.ActionContext, _ map[string]any) (appkit.ActionResult, error) {
					if data == nil || data.Todos == nil {
						return appkit.ActionResult{}, fmt.Errorf("todos store is unavailable")
					}
					done := data.Todos.List(FilterDone)
					if len(done) == 0 {
						return appkit.ActionResult{OK: true, Summary: "no completed todos to clear", Data: map[string]any{"deleted": 0}}, nil
					}
					ids := make([]string, len(done))
					for i, td := range done {
						ids[i] = td.ID
					}
					removed, undo, err := data.Todos.Delete(ids)
					if err != nil {
						return appkit.ActionResult{}, err
					}
					return appkit.ActionResult{
						OK:      true,
						Summary: fmt.Sprintf("cleared %d completed todos", len(removed)),
						Data:    map[string]any{"deleted": len(removed)},
						Undo: func(context.Context) error {
							undo()
							return nil
						},
					}, nil
				},
			},
		},
		Controls: []appkit.ControlSpec{
			{
				ID:          "complete-next",
				Kind:        "button",
				Label:       "Complete Next",
				Action:      "complete_next",
				Detachable:  true,
				CompactSize: [2]int{220, 68},
				Snapshot: func(_ context.Context, _ *appkit.AppStorage, _ map[string]string) appkit.ControlSnapshot {
					openN := 0
					sub := "All caught up"
					if data != nil && data.Todos != nil {
						open := data.Todos.List(FilterOpen)
						openN = len(open)
						if openN > 0 {
							sub = Shorten(open[0].Title, 28)
						}
					}
					return appkit.ControlSnapshot{
						Kind:       "button",
						Label:      "Complete Next",
						Subtitle:   sub,
						Value:      openN,
						Enabled:    openN > 0,
						Detachable: true,
						Action:     appkit.ActionURI("todos", "complete_next"),
						Seed:       "terracotta",
					}
				},
			},
			{
				ID:          "open-kpi",
				Kind:        "kpi",
				Label:       "Open Todos",
				Detachable:  true,
				CompactSize: [2]int{180, 68},
				Snapshot: func(_ context.Context, _ *appkit.AppStorage, _ map[string]string) appkit.ControlSnapshot {
					openN, overdueN := 0, 0
					if data != nil && data.Todos != nil {
						openN = len(data.Todos.List(FilterOpen))
						overdueN = len(data.Todos.List(FilterOverdue))
					}
					sub := "0 overdue"
					if overdueN > 0 {
						sub = fmt.Sprintf("%d overdue", overdueN)
					}
					return appkit.ControlSnapshot{
						Kind:       "kpi",
						Label:      "Open Todos",
						Subtitle:   sub,
						Value:      openN,
						Enabled:    true,
						Detachable: true,
						Seed:       "terracotta",
					}
				},
			},
			{
				ID:          "quick-add",
				Kind:        "field",
				Label:       "Add a todo",
				Action:      "quick_add",
				Detachable:  true,
				CompactSize: [2]int{240, 68},
			},
			{
				ID:          "toggle",
				Kind:        "toggle",
				Label:       "Toggle Todo",
				Action:      "toggle_item",
				Detachable:  true,
				CompactSize: [2]int{220, 64},
				Snapshot: func(_ context.Context, _ *appkit.AppStorage, params map[string]string) appkit.ControlSnapshot {
					recID := ""
					if params != nil {
						recID = strings.TrimSpace(params["record"])
					}
					lbl := "Toggle Todo"
					sub := ""
					done := false
					enabled := false
					if data != nil && data.Todos != nil {
						if recID != "" {
							if td, ok := data.Todos.Get(recID); ok {
								lbl = td.Title
								done = td.Done
								enabled = true
								sub = td.DueLabel(data.Now())
							}
						} else if open := data.Todos.List(FilterOpen); len(open) > 0 {
							lbl = open[0].Title
							done = open[0].Done
							enabled = true
						}
					}
					return appkit.ControlSnapshot{
						Kind:       "toggle",
						Label:      lbl,
						Subtitle:   sub,
						Value:      done,
						Enabled:    enabled,
						Detachable: true,
						Action:     appkit.ActionURI("todos", "toggle_item"),
						Seed:       "terracotta",
					}
				},
			},
		},
		Surfaces: []appkit.SurfaceViewSpec{{
			ID:         "list",
			Title:      "Todos",
			Kind:       "native",
			Board:      true,
			Detachable: true,
			DefaultW:   360,
			DefaultH:   460,
		}},
	}
}

func parseStringArg(args map[string]any, key, fallback string) string {
	if args == nil {
		return fallback
	}
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func parseFloatArg(args map[string]any, key string, fallback float64) float64 {
	if args == nil {
		return fallback
	}
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
			return f
		}
	}
	return fallback
}
