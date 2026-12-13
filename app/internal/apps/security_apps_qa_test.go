package apps

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"agentlite/internal/store"
)

func openTestAppsData(t *testing.T, dirPath string, clk Clock) *Data {
	t.Helper()
	dir, err := store.Open(dirPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	d, err := Open(dir, clk)
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	return d
}

func TestP1_5_ArtifactsSaveFilePathTraversal(t *testing.T) {
	ws := t.TempDir()
	d := openTestAppsData(t, t.TempDir(), nil)

	badProjectIDs := []string{"..", "../outside", "../../etc", "a/b", `a\b`, "proj/../../escape", "."}
	for _, pid := range badProjectIDs {
		if _, err := d.Artifacts.SaveFile(ws, pid, "report.md", []byte("x")); err == nil {
			t.Errorf("expected SaveFile to reject traversal projectID %q", pid)
		}
	}
	badNames := []string{"", ".", "..", "../evil.txt", `sub\evil.txt`}
	for _, fn := range badNames {
		if _, err := d.Artifacts.SaveFile(ws, "clean-proj", fn, []byte("x")); err == nil {
			t.Errorf("expected SaveFile to reject bad filename %q", fn)
		}
	}

	art, err := d.Artifacts.SaveFile(ws, "clean-proj", "summary.md", []byte("# ok"))
	if err != nil {
		t.Fatalf("expected valid SaveFile to succeed, got: %v", err)
	}
	projectsRoot := filepath.Join(ws, "projects")
	rel, err := filepath.Rel(projectsRoot, art.Path)
	if err != nil || strings.HasPrefix(rel, "..") {
		t.Fatalf("saved path %q escaped projects root %q", art.Path, projectsRoot)
	}
}

func TestP1_6_UTF8SafeTruncationApps(t *testing.T) {
	d := openTestAppsData(t, t.TempDir(), nil)
	// Clips.Add > ClipMaxText with 3-byte Chinese runes.
	longZh := strings.Repeat("剪贴板中文测试", ClipMaxText/9+50)
	clip, _, err := d.Clips.Add(Captured{Text: longZh})
	if err != nil {
		t.Fatalf("Clips.Add: %v", err)
	}
	if !utf8.ValidString(clip.Text) || len(clip.Text) > ClipMaxText {
		t.Fatalf("clip text invalid UTF-8 or > ClipMaxText: valid=%v len=%d", utf8.ValidString(clip.Text), len(clip.Text))
	}

	// normalizeIdeaTopic > 64 bytes with 3-byte Chinese runes.
	topic := normalizeIdeaTopic(strings.Repeat("主动洞察主题中文", 10), "")
	if !utf8.ValidString(topic) || len(topic) > 64 {
		t.Fatalf("idea topic invalid UTF-8 or > 64 bytes: valid=%v len=%d topic=%q", utf8.ValidString(topic), len(topic), topic)
	}
}

func TestP1_12_SchedulesCronAndTriggerNow(t *testing.T) {
	// 1. Non-UTC half-hour offset (IST UTC+05:30).
	ist := time.FixedZone("IST", 5*3600+30*60)
	after := time.Date(2026, 12, 13, 8, 15, 0, 0, ist)
	next, err := NextCronTime("0 10 * * *", after)
	if err != nil {
		t.Fatalf("NextCronTime IST: %v", err)
	}
	if next.Hour() != 10 || next.Minute() != 0 || next.Day() != 13 {
		t.Fatalf("expected 10:00 IST on Dec 13, got %v", next)
	}

	// 2. parseCronField 7-7 and 4-7/2.
	sun, err := parseCronField("7-7", 0, 6, true)
	if err != nil || !sun[0] || len(sun) != 1 {
		t.Fatalf("expected 7-7 -> {0}, got %v err=%v", sun, err)
	}
	step, err := parseCronField("4-7/2", 0, 6, true)
	if err != nil || !step[4] || !step[6] || step[0] || len(step) != 2 {
		t.Fatalf("expected 4-7/2 -> {4,6} (no bogus Sunday 0), got %v err=%v", step, err)
	}

	// 3. Feb-29 leap year horizon (>2 years away from 2025).
	febNext, err := NextCronTime("0 9 29 2 *", time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("expected Feb 29 2028 to match, got err=%v", err)
	}
	if febNext.Year() != 2028 || febNext.Month() != time.February || febNext.Day() != 29 {
		t.Fatalf("unexpected Feb 29 match: %v", febNext)
	}

	// 4. TriggerNow respects Paused, Completed, and MaxRuns.
	d := openTestAppsData(t, t.TempDir(), nil)
	sc, err := d.Schedules.Add(NewSchedule{
		Title:    "Limited",
		Kind:     ScheduleInterval,
		Action:   ActionNotify,
		Interval: time.Minute,
		MaxRuns:  2,
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := d.Schedules.SetPaused(sc.ID, true); err != nil {
		t.Fatalf("SetPaused: %v", err)
	}
	if _, err := d.Schedules.TriggerNow(sc.ID); err == nil {
		t.Fatalf("expected TriggerNow to reject paused schedule")
	}
	_, _ = d.Schedules.SetPaused(sc.ID, false)
	if _, err := d.Schedules.TriggerNow(sc.ID); err != nil {
		t.Fatalf("run 1 failed: %v", err)
	}
	r2, err := d.Schedules.TriggerNow(sc.ID)
	if err != nil || !r2.Completed {
		t.Fatalf("run 2 should succeed and mark completed: r2=%+v err=%v", r2, err)
	}
	if _, err := d.Schedules.TriggerNow(sc.ID); err == nil {
		t.Fatalf("expected TriggerNow to reject completed/max-runs schedule")
	}
}

func TestP1_13_CorruptJSONBackup(t *testing.T) {
	dirPath := t.TempDir()
	files := []string{"schedules.json", "inbox.json", "ideas.json", "artifacts.json"}
	for _, fn := range files {
		if err := os.WriteFile(filepath.Join(dirPath, fn), []byte("{corrupt json!!!"), 0o600); err != nil {
			t.Fatalf("write corrupt %s: %v", fn, err)
		}
	}
	_ = openTestAppsData(t, dirPath, nil)
	for _, fn := range files {
		bak := filepath.Join(dirPath, fn+".corrupt")
		b, err := os.ReadFile(bak)
		if err != nil || string(b) != "{corrupt json!!!" {
			t.Fatalf("expected backup %s to preserve corrupt JSON, err=%v got=%q", bak, err, string(b))
		}
	}
}

func TestP2_HygieneAppsFixes(t *testing.T) {
	dirPath := t.TempDir()
	baseNow := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	curNow := baseNow
	d := openTestAppsData(t, dirPath, func() time.Time { return curNow })

	// 1. Clips.Delete removes PNG file and undo restores it.
	clip, _, err := d.Clips.Add(Captured{PNG: []byte("fake-png-bytes"), W: 10, H: 10})
	if err != nil {
		t.Fatalf("Clips.Add PNG: %v", err)
	}
	imgPath := d.Clips.ImagePath(clip)
	if _, err := os.Stat(imgPath); err != nil {
		t.Fatalf("expected PNG on disk: %v", err)
	}
	_, undo := d.Clips.Delete([]string{clip.ID})
	if _, err := os.Stat(imgPath); !os.IsNotExist(err) {
		t.Fatalf("expected Clips.Delete to remove orphan PNG on disk")
	}
	undo()
	if _, err := os.Stat(imgPath); err != nil {
		t.Fatalf("expected undo to restore PNG on disk: %v", err)
	}

	// 2. CalendarEvents.InRange strict midnight boundary.
	d0 := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	d1 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	_, _ = d.Calendar.Add(NewCalendarEvent{Title: "Yesterday Ends Midnight", StartAt: d0.Add(-time.Hour), EndAt: d0})
	_, _ = d.Calendar.Add(NewCalendarEvent{Title: "Today Morning", StartAt: d0, EndAt: d0.Add(time.Hour)})
	_, _ = d.Calendar.Add(NewCalendarEvent{Title: "Tomorrow Starts Midnight", StartAt: d1, EndAt: d1.Add(time.Hour)})
	inRange := d.Calendar.InRange(d0, d1)
	if len(inRange) != 1 || inRange[0].Title != "Today Morning" {
		t.Fatalf("expected only Today Morning in [d0, d1), got %+v", inRange)
	}

	// 3. Timers.Extend rejects negative & Due saves pruned finished timers.
	tm, err := d.Timers.Start(2*time.Minute, "Tea", KindTimer)
	if err != nil {
		t.Fatalf("Timers.Start: %v", err)
	}
	if _, ok := d.Timers.Extend(tm.ID, -5*time.Minute); ok {
		t.Fatalf("expected negative Timers.Extend to be rejected")
	}
	curNow = baseNow.Add(3 * time.Minute)
	if due := d.Timers.Due(); len(due) != 1 {
		t.Fatalf("expected timer to finish, got %d", len(due))
	}
	// Advance 25 hours so finished timer is pruned AND persisted.
	curNow = baseNow.Add(28 * time.Hour)
	_ = d.Timers.Due()
	reopened := openTestAppsData(t, dirPath, func() time.Time { return curNow })
	if len(reopened.Timers.items) != 0 {
		t.Fatalf("expected pruned finished timer to be saved on disk, got %d", len(reopened.Timers.items))
	}

	// 4. DayLabel across DST 23-hour spring-forward day.
	ny, err := time.LoadLocation("America/New_York")
	if err == nil {
		dstNow := time.Date(2026, 3, 8, 1, 0, 0, 0, ny) // spring forward day (23 hours)
		dstTmr := time.Date(2026, 3, 9, 10, 0, 0, 0, ny)
		if lbl := DayLabel(dstTmr, false, dstNow); lbl != "tomorrow" {
			t.Fatalf("expected DayLabel across 23h DST day to be 'tomorrow', got %q", lbl)
		}
	}

	// 5. ParseDate strict ISO date validation & ignore "第3点".
	if _, ok := ParseDate("deadline 2026-02-31", baseNow); ok {
		t.Fatalf("expected invalid ISO date 2026-02-31 to be rejected")
	}
	if pd, ok := ParseDate("关于方案的第3点建议需要讨论", baseNow); ok {
		t.Fatalf("expected '第3点' NOT to parse as clock time, got %+v", pd)
	}

	// 6. Inbox.Add > 200 evicts done before pending.
	firstPending, err := d.Inbox.Add(NewInboxItem{Title: "Oldest Pending Must Survive"})
	if err != nil {
		t.Fatalf("Inbox.Add pending: %v", err)
	}
	for i := 0; i < 205; i++ {
		it, err := d.Inbox.Add(NewInboxItem{Title: fmt.Sprintf("Done item %d", i)})
		if err != nil {
			t.Fatalf("Inbox.Add done %d: %v", i, err)
		}
		_, _ = d.Inbox.SetStatus(it.ID, InboxDone, "resolved")
	}
	if _, ok := d.Inbox.Get(firstPending.ID); !ok {
		t.Fatalf("expected pending inbox item to survive eviction of done items")
	}
}
