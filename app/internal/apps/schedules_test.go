package apps

import (
	"testing"
	"time"

	"agentlite/internal/store"
)

func TestSchedules_Once_Interval_Cron_Persistence(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	now := time.Date(2026, 12, 8, 8, 30, 0, 0, time.Local)
	d, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// 1. One-shot task at 09:00.
	runAt := now.Add(30 * time.Minute)
	once, err := d.Schedules.Add(NewSchedule{
		Title:   "Call CFO",
		Kind:    ScheduleOnce,
		Action:  ActionNotify,
		RunAt:   &runAt,
		Prompt:  "Confirm HK$5M liability cap",
	})
	if err != nil {
		t.Fatalf("Add once: %v", err)
	}

	// 2. Interval task every 15 minutes (prompt action).
	iv, err := d.Schedules.Add(NewSchedule{
		Title:           "Check SPA email",
		Kind:            ScheduleInterval,
		Action:          ActionPrompt,
		Interval:        15 * time.Minute,
		Prompt:          "Check inbox for SPA redlines",
		MountedProjects: []string{"xinghai-ma"},
	})
	if err != nil {
		t.Fatalf("Add interval: %v", err)
	}

	// 3. Cron task: daily at 23:00 (wiki_dream).
	cr, err := d.Schedules.Add(NewSchedule{
		Title:    "Nightly Wiki Dreaming",
		Kind:     ScheduleCron,
		Action:   ActionWikiDream,
		CronExpr: "0 23 * * *",
	})
	if err != nil {
		t.Fatalf("Add cron: %v", err)
	}
	if cr.NextRunAt == nil || cr.NextRunAt.Hour() != 23 || cr.NextRunAt.Minute() != 0 {
		t.Fatalf("unexpected cron next run: %v", cr.NextRunAt)
	}

	// Not due yet at 08:40.
	now = now.Add(10 * time.Minute)
	if due := d.Schedules.Due(); len(due) != 0 {
		t.Fatalf("expected 0 due at 08:40, got %d", len(due))
	}

	// At 08:46, interval task fires and reschedules +15m.
	now = now.Add(6 * time.Minute)
	due := d.Schedules.Due()
	if len(due) != 1 || due[0].ID != iv.ID || due[0].RunCount != 1 {
		t.Fatalf("expected interval task due at 08:46, got %+v", due)
	}
	gotIV, _ := d.Schedules.Get(iv.ID)
	if gotIV.Completed || gotIV.NextRunAt == nil || !gotIV.NextRunAt.After(now) {
		t.Fatalf("expected interval rescheduled after %v, got %+v", now, gotIV)
	}

	// At 09:00, one-shot fires and auto-completes.
	now = runAt
	due = d.Schedules.Due()
	if len(due) != 1 || due[0].ID != once.ID {
		t.Fatalf("expected once task due at 09:00, got %+v", due)
	}
	gotOnce, _ := d.Schedules.Get(once.ID)
	if !gotOnce.Completed || gotOnce.NextRunAt != nil {
		t.Fatalf("expected once task completed, got %+v", gotOnce)
	}

	// Pause & resume cron task.
	if _, err := d.Schedules.SetPaused(cr.ID, true); err != nil {
		t.Fatalf("SetPaused: %v", err)
	}
	now = time.Date(2026, 12, 8, 23, 5, 0, 0, time.Local)
	if due := d.Schedules.Due(); len(due) != 1 || due[0].ID != iv.ID {
		t.Fatalf("paused cron should not fire, got %+v", due)
	}
	resumed, err := d.Schedules.SetPaused(cr.ID, false)
	if err != nil || resumed.NextRunAt == nil || resumed.NextRunAt.Day() != 9 {
		t.Fatalf("expected resumed cron to schedule next day 23:00, got %+v err=%v", resumed, err)
	}

	// Reload from disk verifies persistence.
	d2, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if len(d2.Schedules.List(true)) != 3 {
		t.Fatalf("expected 3 persisted schedules, got %d", len(d2.Schedules.List(true)))
	}
}

func TestNextCronTime_Expressions(t *testing.T) {
	base := time.Date(2026, 12, 8, 8, 0, 0, 0, time.Local) // Tuesday
	cases := []struct {
		expr     string
		wantHour int
		wantMin  int
		wantDay  int
	}{
		{"*/15 * * * *", 8, 15, 8},
		{"30 9 * * 1-5", 9, 30, 8},
		{"0 9 * * 1", 9, 0, 14}, // next Monday
	}
	for _, tc := range cases {
		got, err := NextCronTime(tc.expr, base)
		if err != nil {
			t.Fatalf("NextCronTime(%q): %v", tc.expr, err)
		}
		if got.Hour() != tc.wantHour || got.Minute() != tc.wantMin || got.Day() != tc.wantDay {
			t.Fatalf("NextCronTime(%q) = %v, want day=%d %02d:%02d", tc.expr, got, tc.wantDay, tc.wantHour, tc.wantMin)
		}
	}
	if _, err := NextCronTime("bad cron", base); err == nil {
		t.Fatalf("expected error on invalid cron")
	}
}

func TestSchedules_CheckScriptTelemetryUpdateAndCircuitBreaker(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	d, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	if _, err := d.Schedules.Add(NewSchedule{
		Title:    "Missing script",
		Kind:     ScheduleInterval,
		Mode:     ScheduleModeCheckScript,
		Interval: time.Minute,
	}); err == nil {
		t.Fatalf("expected error when mode=check_script has empty CheckScript")
	}

	sc, err := d.Schedules.Add(NewSchedule{
		Title:           "GitHub Release Poll",
		Kind:            ScheduleInterval,
		Mode:            ScheduleModeCheckScript,
		CheckScript:     `return { wake: false };`,
		ScriptTimeoutMs: 45000, // clamped to 30000
		Interval:        5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("Add check_script: %v", err)
	}
	if sc.EffectiveMode() != ScheduleModeCheckScript || sc.ScriptTimeoutMs != MaxScriptTimeoutMs {
		t.Fatalf("unexpected created check_script schedule: %+v", sc)
	}

	// Noop -> CheckCount=1, WakeCount=0
	now = now.Add(5 * time.Minute)
	sc, ok := d.Schedules.RecordCheckNoop(sc.ID, "no new tag")
	if !ok || sc.CheckCount != 1 || sc.WakeCount != 0 || sc.LastCheckStatus != CheckStatusNoop {
		t.Fatalf("unexpected after noop: %+v", sc)
	}

	// Wake -> CheckCount=2, WakeCount=1
	now = now.Add(5 * time.Minute)
	sc, ok = d.Schedules.RecordCheckWake(sc.ID, "v2.0.0 released", false)
	if !ok || sc.CheckCount != 2 || sc.WakeCount != 1 || sc.LastCheckStatus != CheckStatusWoke {
		t.Fatalf("unexpected after wake: %+v", sc)
	}

	// 3 consecutive errors -> circuit breaker pauses task strictly on strike 3.
	for strike := 1; strike <= 4; strike++ {
		now = now.Add(time.Minute)
		got, tripped, found := d.Schedules.RecordCheckError(sc.ID, "timeout")
		if !found {
			t.Fatal("schedule missing")
		}
		wantTrip := strike == 3
		if tripped != wantTrip {
			t.Fatalf("strike %d: tripped=%v, want %v (paused=%v)", strike, tripped, wantTrip, got.Paused)
		}
		if strike >= 3 && !got.Paused {
			t.Fatalf("expected schedule auto-paused at strike %d", strike)
		}
	}

	// Resume resets ConsecutiveErrors to 0.
	resumed, err := d.Schedules.SetPaused(sc.ID, false)
	if err != nil || resumed.Paused || resumed.ConsecutiveErrors != 0 {
		t.Fatalf("expected resume to clear Paused and ConsecutiveErrors, got %+v err=%v", resumed, err)
	}

	// Update CheckScript persists cleanly across reopen.
	newScript := `return { wake: true, prompt: "updated" };`
	updated, err := d.Schedules.Update(sc.ID, UpdateSchedule{CheckScript: &newScript})
	if err != nil || updated.CheckScript != newScript {
		t.Fatalf("Update failed: %+v err=%v", updated, err)
	}
	d2, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	reloaded, ok := d2.Schedules.Get(sc.ID)
	if !ok || reloaded.CheckScript != newScript || reloaded.CheckCount != 6 || reloaded.WakeCount != 1 {
		t.Fatalf("unexpected reloaded check_script schedule: %+v", reloaded)
	}
}
