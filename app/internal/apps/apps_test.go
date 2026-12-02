package apps

import (
	"os"
	"strings"
	"testing"
	"time"

	"agentlite/internal/store"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }

func open(t *testing.T) (*Data, *fakeClock, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	sh, _ := time.LoadLocation("Asia/Shanghai")
	clk := &fakeClock{time.Date(2026, 11, 10, 9, 0, 0, 0, sh)} // Tuesday
	d, err := Open(s, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	return d, clk, dir
}

func TestParseDate(t *testing.T) {
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, sh) // Tue 09:00
	cases := []struct {
		in, at, rest string
		hasTime      bool
	}{
		{"call bank tomorrow 4pm", "2026-11-11 16:00", "call bank", true},
		{"send invoice by Friday", "2026-11-13 00:00", "send invoice", false},
		{"pay rent next monday", "2026-11-16 00:00", "pay rent", false},
		{"dentist Dec 3 at 10:30", "2026-12-03 10:30", "dentist", true},
		{"stretch in 2 hours", "2026-11-10 11:00", "stretch", true},
		{"tea in 4 min", "2026-11-10 09:04", "tea", true},
		{"交报告 周五", "2026-11-13 00:00", "交报告", false},
		{"明天下午4点半 打电话给银行", "2026-11-11 16:30", "打电话给银行", true},
		{"10分钟后 喝水", "2026-11-10 09:10", "喝水", true},
		{"standup at 8:30", "2026-11-11 08:30", "standup", true}, // already past today
		{"report 2026-12-01", "2026-12-01 00:00", "report", false},
		{"tonight watch the game", "2026-11-10 20:00", "watch the game", true},
	}
	for _, c := range cases {
		p, ok := ParseDate(c.in, now)
		if !ok {
			t.Errorf("%q: not parsed", c.in)
			continue
		}
		if got := p.At.Format("2006-01-02 15:04"); got != c.at || p.Rest != c.rest || p.HasTime != c.hasTime {
			t.Errorf("%q: got %s %q time=%v, want %s %q time=%v", c.in, got, p.Rest, p.HasTime, c.at, c.rest, c.hasTime)
		}
	}
	for _, s := range []string{"buy milk", "call mom", "read 3 chapters"} {
		if p, ok := ParseDate(s, now); ok {
			t.Errorf("%q: unexpected date %v", s, p.At)
		}
	}
}

func TestTodosOrderAndUndo(t *testing.T) {
	d, clk, dir := open(t)
	yesterday := clk.t.AddDate(0, 0, -1)
	later := clk.t.AddDate(0, 0, 3)
	today4 := time.Date(2026, 11, 10, 16, 0, 0, 0, clk.t.Location())
	added, undo, err := d.Todos.Add(
		NewTodo{Title: "later"},
		NewTodo{Title: "overdue", Due: &yesterday},
		NewTodo{Title: "in 3 days", Due: &later},
		NewTodo{Title: "today 4pm", Due: &today4, DueTime: true},
	)
	if err != nil || len(added) != 4 {
		t.Fatal(err)
	}
	var titles []string
	for _, x := range d.Todos.List(FilterToday) {
		titles = append(titles, x.Title)
	}
	if got := strings.Join(titles, ","); got != "overdue,today 4pm,later" {
		t.Errorf("today order %q", got)
	}
	if s := d.Todos.Summary(); s != "4 open, 1 overdue, 1 due today" {
		t.Errorf("summary %q", s)
	}
	// Survives a reload.
	s2, _ := store.Open(dir)
	d2, _ := Open(s2, clk.now)
	if n := len(d2.Todos.List(FilterAll)); n != 4 {
		t.Errorf("reloaded %d todos", n)
	}
	undo()
	if n := len(d.Todos.List(FilterAll)); n != 0 {
		t.Errorf("after undo %d todos", n)
	}
	if _, _, err := d.Todos.Add(NewTodo{Title: "  "}); err == nil {
		t.Error("empty title accepted")
	}
}

func TestDoneDeleteUndo(t *testing.T) {
	d, clk, _ := open(t)
	added, _, _ := d.Todos.Add(NewTodo{Title: "a"}, NewTodo{Title: "b"})
	changed, undoDone, _ := d.Todos.SetDone([]string{added[0].ID}, true)
	if len(changed) != 1 || len(d.Todos.List(FilterDone)) != 1 {
		t.Fatal("not done")
	}
	undoDone()
	if len(d.Todos.List(FilterDone)) != 0 {
		t.Error("undo done failed")
	}
	d.Todos.SetDone([]string{added[0].ID}, true)
	removed, undoDel, _ := d.Todos.Delete([]string{added[0].ID})
	if len(removed) != 1 || len(d.Todos.List(FilterAll)) != 1 {
		t.Fatal("not deleted")
	}
	undoDel()
	if len(d.Todos.List(FilterAll)) != 2 {
		t.Error("undo delete failed")
	}
	// Review sees what was done today; move open ones to tomorrow.
	r := d.Review()
	if len(r.Done) != 1 {
		t.Errorf("review done %d", len(r.Done))
	}
	clk.add(time.Hour)
	undo, err := d.MoveToTomorrow([]string{added[1].ID})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := d.Todos.Get(added[1].ID)
	if b.Due == nil || b.DueLabel(clk.t) != "tomorrow" {
		t.Errorf("moved due %v", b.Due)
	}
	undo()
	b, _ = d.Todos.Get(added[1].ID)
	if b.Due != nil {
		t.Error("undo move failed")
	}
}

func TestRemindersFire(t *testing.T) {
	d, clk, _ := open(t)
	if _, _, err := d.Reminders.Set("past", clk.t.Add(-time.Hour)); err == nil {
		t.Error("past reminder accepted")
	}
	r, _, err := d.Reminders.Set("call bank", clk.t.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if due := d.Reminders.Due(); len(due) != 0 {
		t.Fatal("fired early")
	}
	clk.add(10 * time.Minute)
	due := d.Reminders.Due()
	if len(due) != 1 || due[0].ID != r.ID {
		t.Fatalf("due %v", due)
	}
	if len(d.Reminders.Due()) != 0 {
		t.Error("fired twice")
	}
	if len(d.Reminders.Unseen()) != 1 {
		t.Error("not unseen")
	}
	d.Reminders.MarkSeen()
	if len(d.Reminders.Unseen()) != 0 {
		t.Error("still unseen")
	}
	if _, ok := d.Reminders.Snooze(r.ID, 5*time.Minute); !ok || len(d.Reminders.Upcoming()) != 1 {
		t.Error("snooze failed")
	}
}

func TestTimers(t *testing.T) {
	d, clk, _ := open(t)
	tm, err := d.Timers.Start(0, "report", KindFocus)
	if err != nil || tm.Length != DefaultFocus {
		t.Fatalf("%v %v", tm.Length, err)
	}
	if _, err := d.Timers.Start(0, "", KindTimer); err == nil {
		t.Error("zero timer accepted")
	}
	clk.add(10 * time.Minute)
	d.Timers.Pause(tm.ID, true)
	clk.add(time.Hour) // paused: no time passes for it
	x, _ := d.Timers.Get(tm.ID)
	if x.Remaining(clk.t) != 15*time.Minute {
		t.Errorf("remaining %v", x.Remaining(clk.t))
	}
	d.Timers.Pause(tm.ID, false)
	d.Timers.Extend(tm.ID, 5*time.Minute)
	clk.add(19 * time.Minute)
	if len(d.Timers.Due()) != 0 {
		t.Error("ended early")
	}
	clk.add(time.Minute)
	if due := d.Timers.Due(); len(due) != 1 || due[0].Label != "report" {
		t.Fatalf("due %v", due)
	}
	if len(d.Timers.FinishedToday()) != 1 {
		t.Error("focus not counted")
	}
	if FormatClock(65*time.Second) != "1:05" || FormatClock(3723*time.Second) != "1:02:03" {
		t.Error("clock format")
	}
}

func TestClips(t *testing.T) {
	d, clk, _ := open(t)
	a, isNew, err := d.Clips.Add(Captured{Text: "https://example.com/a", Source: "com.apple.Safari"})
	if err != nil || !isNew || a.Kind != ClipLink {
		t.Fatalf("%v %v %v", a.Kind, isNew, err)
	}
	clk.add(time.Second)
	b, _, _ := d.Clips.Add(Captured{Text: "line one\nline two\n\nline three"})
	if b.Kind != ClipText || b.Lines() != 3 {
		t.Errorf("kind %s lines %d", b.Kind, b.Lines())
	}
	clk.add(time.Second)
	// Copying the link again moves it to the top, no duplicate.
	a2, isNew, _ := d.Clips.Add(Captured{Text: "https://example.com/a"})
	if isNew || a2.ID != a.ID || d.Clips.Count() != 2 {
		t.Errorf("dedupe failed: new=%v count=%d", isNew, d.Clips.Count())
	}
	if l, _ := d.Clips.Latest(); l.ID != a.ID {
		t.Error("not moved to top")
	}
	img, _, err := d.Clips.Add(Captured{PNG: []byte("\x89PNGfake"), W: 10, H: 20})
	if err != nil || img.Kind != ClipImage {
		t.Fatal(err)
	}
	if _, err := os.Stat(d.Clips.ImagePath(img)); err != nil {
		t.Error("image not stored")
	}
	if got := d.Clips.Search("line two", ClipAll, 0); len(got) != 1 || got[0].ID != b.ID {
		t.Errorf("search %v", got)
	}
	if got := d.Clips.Search("", ClipFilter(ClipLink), 0); len(got) != 1 {
		t.Errorf("filter links %d", len(got))
	}
	d.Clips.SetPinned(b.ID, true)
	if n := d.Clips.Clear(); n != 2 || d.Clips.Count() != 1 {
		t.Errorf("clear removed %d, left %d", n, d.Clips.Count())
	}
	if _, err := os.Stat(d.Clips.ImagePath(img)); err == nil {
		t.Error("image left after clear")
	}
	// Age limit.
	d.Clips.SetPinned(b.ID, false)
	clk.add(31 * 24 * time.Hour)
	d.Clips.Add(Captured{Text: "fresh"})
	if d.Clips.Count() != 1 {
		t.Errorf("old clips kept: %d", d.Clips.Count())
	}
	if !Foreign("这是一段中文文本", false) || Foreign("plain English text", false) || !Foreign("plain English text", true) {
		t.Error("foreign detection")
	}
}

func TestSnippets(t *testing.T) {
	d, _, _ := open(t)
	s, err := d.Snippets.Add("", "Hi {name}, your order {order} ships {day}. Thanks, {name}")
	if err != nil {
		t.Fatal(err)
	}
	if f := s.Fields(); strings.Join(f, ",") != "name,order,day" {
		t.Errorf("fields %v", f)
	}
	got := s.Fill(map[string]string{"name": "Wang", "order": "#42"})
	if got != "Hi Wang, your order #42 ships {day}. Thanks, Wang" {
		t.Errorf("fill %q", got)
	}
	if s.Title == "" {
		t.Error("no title")
	}
	d.Snippets.Add("Address", "1 Main St")
	d.Snippets.Used(s.ID)
	if l := d.Snippets.List(""); l[0].ID != s.ID {
		t.Error("most used not first")
	}
	if l := d.Snippets.List("main"); len(l) != 1 {
		t.Error("search")
	}
}

func TestBrief(t *testing.T) {
	d, clk, _ := open(t)
	y := clk.t.AddDate(0, 0, -1)
	d.Todos.Add(NewTodo{Title: "old undated"})
	clk.add(24 * time.Hour)
	d.Todos.Add(NewTodo{Title: "overdue", Due: &y}, NewTodo{Title: "new undated"})
	d.Reminders.Set("lunch", clk.t.Add(3*time.Hour))
	b := d.Brief()
	if len(b.Overdue) != 1 || len(b.CarriedOver) != 1 || len(b.Reminders) != 1 {
		t.Errorf("brief %+v", b)
	}
	if f, ok := b.First(); !ok || f.Title != "overdue" {
		t.Errorf("first %v", f.Title)
	}
}

func TestDayLabelConvertsTimezone(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 2, 15, 30, 0, 0, shanghai)
	// Stored in UTC (09:30Z == 17:30 CST) should render local 17:30, not 09:30.
	utcAt := time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC)
	if got := DayLabel(utcAt, true, now); got != "today 17:30" {
		t.Fatalf("DayLabel(UTC, CST) = %q, want %q", got, "today 17:30")
	}
	// Stored UTC timestamp on previous UTC day (2026-12-01 20:00Z == 2026-12-02 04:00 CST) is still "today".
	earlyToday := time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)
	if got := DayLabel(earlyToday, true, now); got != "today 04:00" {
		t.Fatalf("DayLabel(early UTC, CST) = %q, want %q", got, "today 04:00")
	}
}
