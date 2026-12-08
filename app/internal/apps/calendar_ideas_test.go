package apps

import (
	"context"
	"testing"
	"time"

	"agentlite/internal/store"
)

func TestCalendar_Todo_Reminder_Linking_And_Gantt(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)
	d, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	// 1. Add a Calendar event spanning 3 days for project "xinghai-ma".
	ev, err := d.Calendar.Add(NewCalendarEvent{
		Title:     "尽调现场访谈",
		StartAt:   now.Add(24 * time.Hour),
		EndAt:     now.Add(72 * time.Hour),
		Category:  "milestone",
		ProjectID: "xinghai-ma",
	})
	if err != nil {
		t.Fatalf("Calendar.Add: %v", err)
	}

	// 2. Add a Todo and link it bidirectionally with the event + set Gantt start/due/progress.
	due := now.Add(48 * time.Hour)
	added, _, err := d.Todos.Add(NewTodo{Title: "准备访谈问题清单", Due: &due})
	if err != nil || len(added) != 1 {
		t.Fatalf("Todos.Add: %v", err)
	}
	tdID := added[0].ID
	if err := d.Calendar.LinkTodo(ev.ID, tdID); err != nil {
		t.Fatalf("LinkTodo: %v", err)
	}
	prog := 40
	if _, err := d.Todos.SetScheduleMeta(tdID, &now, &due, "xinghai-ma", "high", &prog); err != nil {
		t.Fatalf("SetScheduleMeta: %v", err)
	}

	// 3. Add a Reminder linked to both Todo and CalendarEvent.
	rem, _, err := d.Reminders.SetLinked("访谈前确认录音笔", now.Add(23*time.Hour), "xinghai-ma", tdID, ev.ID)
	if err != nil {
		t.Fatalf("SetLinked: %v", err)
	}
	if err := d.Calendar.LinkReminder(ev.ID, rem.ID); err != nil {
		t.Fatalf("LinkReminder: %v", err)
	}

	// Verify bidirectional links persisted.
	gotEv, ok := d.Calendar.Get(ev.ID)
	if !ok || len(gotEv.LinkedTodoIDs) != 1 || len(gotEv.LinkedReminderIDs) != 1 {
		t.Fatalf("event links missing: %+v", gotEv)
	}
	gotTd, ok := d.Todos.Get(tdID)
	if !ok || gotTd.CalendarEventID != ev.ID || gotTd.ReminderID != rem.ID || gotTd.Progress != 40 {
		t.Fatalf("todo links/progress missing: %+v", gotTd)
	}

	// 4. GanttTimeline combines all 3 (event + todo + reminder) for the project.
	gantt := d.GanttTimeline(now.Add(-24*time.Hour), now.Add(10*24*time.Hour), "xinghai-ma")
	if len(gantt) != 3 {
		t.Fatalf("expected 3 gantt items (event+todo+reminder), got %d: %+v", len(gantt), gantt)
	}
	kinds := map[string]bool{}
	for _, it := range gantt {
		kinds[it.Kind] = true
	}
	if !kinds["event"] || !kinds["todo"] || !kinds["reminder"] {
		t.Fatalf("expected event, todo, reminder kinds in gantt, got %+v", kinds)
	}
}

func TestIdeas_HourlyBuiltin_ZeroNoise_And_Suppression(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)
	d, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	// 1. Built-in hourly Ideas schedule is idempotent.
	sc1, err := d.Schedules.EnsureBuiltinIdeasSchedule()
	if err != nil || sc1.Action != ActionIdeasScan || sc1.IntervalSeconds != 3600 {
		t.Fatalf("unexpected builtin ideas schedule: %+v err=%v", sc1, err)
	}
	sc2, err := d.Schedules.EnsureBuiltinIdeasSchedule()
	if err != nil || sc2.ID != sc1.ID {
		t.Fatalf("EnsureBuiltinIdeasSchedule should be idempotent: %s vs %s", sc1.ID, sc2.ID)
	}

	// 2. Zero-noise pass: LLM returns {"ideas":[]} -> 0 ideas added.
	quietLLM := func(ctx context.Context, sys, user string, maxTokens int) (string, error) {
		return `{"ideas":[]}`, nil
	}
	added, err := d.Ideas.RunAnalysis(context.Background(), quietLLM, "Active project: xinghai-ma")
	if err != nil || len(added) != 0 || d.Ideas.ActiveCount() != 0 {
		t.Fatalf("expected 0 ideas on quiet pass, got added=%d err=%v", len(added), err)
	}

	// 3. Real high-signal pass adds 1 idea; second identical pass deduplicates; dismissing suppresses for 7d.
	signalLLM := func(ctx context.Context, sys, user string, maxTokens int) (string, error) {
		return `{"ideas":[{"title":"补充明早客户会背景提纲","rationale":"明早10点有星海并购谈判会，但尚未准备议题单","source":"calendar: 12-09 10:00","suggested_prompt":"帮我起草明早星海并购谈判会的议题提纲","suggested_kind":"execute","project_id":"xinghai-ma","topic_key":"xinghai-meeting-prep"}]}`, nil
	}
	added, err = d.Ideas.RunAnalysis(context.Background(), signalLLM, "Upcoming meeting 12-09 10:00")
	if err != nil || len(added) != 1 {
		t.Fatalf("expected 1 idea added, got %d err=%v", len(added), err)
	}
	// Duplicate run adds 0.
	added2, _ := d.Ideas.RunAnalysis(context.Background(), signalLLM, "Upcoming meeting 12-09 10:00")
	if len(added2) != 0 {
		t.Fatalf("expected duplicate idea suppressed, got %d", len(added2))
	}
	// Dismiss -> 7-day suppression prevents re-creation.
	if _, err := d.Ideas.SetStatus(added[0].ID, IdeaDismissed); err != nil {
		t.Fatalf("SetStatus(dismissed): %v", err)
	}
	added3, _ := d.Ideas.RunAnalysis(context.Background(), signalLLM, "Upcoming meeting 12-09 10:00")
	if len(added3) != 0 {
		t.Fatalf("expected dismissed topic suppressed for 7 days, got %d", len(added3))
	}

	// 4. Watch automation auto-completes cleanly via CompleteWatch.
	w, err := d.Schedules.Add(NewSchedule{
		Title:     "盯高伟绅回信",
		Kind:      ScheduleInterval,
		Action:    ActionPrompt,
		Category:  "watch",
		Condition: "收到对方对 SPA 第8.2条回复",
		Interval:  30 * time.Minute,
		Prompt:    "检查是否有回复",
	})
	if err != nil {
		t.Fatalf("Schedules.Add watch: %v", err)
	}
	doneW, err := d.Schedules.CompleteWatch(w.ID, "对方已回复接受10%上限")
	if err != nil || !doneW.Completed || len(doneW.History) != 1 {
		t.Fatalf("CompleteWatch unexpected: %+v err=%v", doneW, err)
	}
}
