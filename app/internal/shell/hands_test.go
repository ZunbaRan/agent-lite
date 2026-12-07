package shell

import (
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
)

// The user's hands on the cards: every card takes typing and clicks.
func TestHandsOnCards(t *testing.T) {
	e := newEnv(t)
	open := func(id string) (*fragment, *ui.Tester) {
		f := e.s.openFragment(id, nil, "user")
		w, h := cardSize(id)
		tt := ui.NewTester(f.view, float32(w), float32(h))
		settle(tt)
		return f, tt
	}
	click := func(tt *ui.Tester, label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v\n%q", label, err, tt.Texts())
		}
		settle(tt)
	}
	enter := func(tt *ui.Tester, field, text string) {
		t.Helper()
		click(tt, field)
		tt.Type(text)
		tt.Key(0, ui.KeyEnter)
		settle(tt)
	}

	// Todos: add, tick, undo, delete.
	e.s.setLanguage(LangEN)
	_, tt := open("todo:list")
	enter(tt, "Add a todo", "water plants")
	click(tt, "Done: water plants")
	if l := e.data.Todos.List(apps.FilterDone); len(l) != 1 {
		t.Fatalf("tick: done %v", l)
	}
	click(tt, "Undo")
	if l := e.data.Todos.List(apps.FilterDone); len(l) != 0 {
		t.Errorf("undo: done %v", l)
	}
	r, ok := tt.Find("water plants")
	if !ok {
		t.Fatalf("no row: %q", tt.Texts())
	}
	tt.MoveTo(ui.Point{X: r.X + 4, Y: r.Y + 4}) // the trash shows on hover
	settle(tt)
	click(tt, "Delete water plants")
	if l := e.data.Todos.List(apps.FilterAll); len(l) != 0 {
		t.Errorf("delete: %v", l)
	}

	// Notes: add, open it in the horizontal Master-Detail sidecar, delete it.
	_, tt = open("note:list")
	enter(tt, "New note", "Wifi is on the fridge")
	if l := e.data.Notes.Recent("", 10); len(l) != 1 {
		t.Fatalf("notes %v", l)
	}
	click(tt, "Wifi is on the fridge")
	st := ui.NewTester(e.s.sidecarView, sidecarW, sidecarH)
	settle(st)
	click(st, "Delete")
	if l := e.data.Notes.Recent("", 10); len(l) != 0 {
		t.Errorf("note delete: %v", l)
	}

	// Reminders: one without a time is refused, one with a time is set.
	f, tt := open("reminder:list")
	enter(tt, "New reminder", "stretch")
	if f.err == "" || len(e.data.Reminders.Upcoming()) != 0 {
		t.Errorf("no time: err %q, pending %v", f.err, e.data.Reminders.Upcoming())
	}
	enter(tt, "New reminder", " in 30 min")
	if p := e.data.Reminders.Upcoming(); len(p) != 1 || !p[0].At.Equal(e.now.Add(30*time.Minute)) {
		t.Errorf("reminders %+v", p)
	}

	// Timers: typed, then stopped.
	_, tt = open("timer:list")
	enter(tt, "New timer", "tea 4 min")
	if r := e.data.Timers.Running(); len(r) != 1 || r[0].Label != "tea" {
		t.Fatalf("timers %+v", r)
	}
	click(tt, "Stop")
	if r := e.data.Timers.Running(); len(r) != 0 {
		t.Errorf("stop: %+v", r)
	}

	// Clipboard: a click copies the row.
	e.data.Clips.Add(apps.Captured{Text: "tracking 1Z999AA1"})
	_, tt = open("clip:history")
	click(tt, "tracking 1Z999AA1")
	if e.s.testClipboard != "tracking 1Z999AA1" {
		t.Errorf("copied %q", e.s.testClipboard)
	}
}

// A pile dragged by its label stays where it was dropped.
func TestPileStaysWhereDropped(t *testing.T) {
	e := newEnv(t)
	a := e.s.openFragment("todo:list", nil, "user")
	b := e.s.openFragment("note:list", nil, "user")
	e.s.setArrange("group")
	g := e.s.groupOf(a)
	if e.s.groupOf(b) != g {
		t.Skip("todos and notes are not in one group")
	}
	at := mygo.Point{X: 420, Y: 380}
	e.s.dropPile(g, at)
	if e.s.frags.tops[g] != at {
		t.Fatalf("pile at %v, dropped at %v", e.s.frags.tops[g], at)
	}
	// It keeps the spot through another arrange.
	e.s.openFragment("timer:list", nil, "user")
	if e.s.frags.tops[g] != at {
		t.Errorf("pile moved to %v", e.s.frags.tops[g])
	}
}
