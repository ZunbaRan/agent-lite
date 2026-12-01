package capability

import (
	"strings"
	"testing"
	"time"
)

func ids(cs []Chip) string {
	var s []string
	for _, c := range cs {
		s = append(s, c.ID)
	}
	return strings.Join(s, ",")
}

func TestValidate(t *testing.T) {
	r := New()
	if err := r.Validate([]string{"todo:list", "reminder:set"}); err != nil {
		t.Fatal(err)
	}
	err := r.Validate([]string{"todo:bogus"})
	if err == nil || !strings.Contains(err.Error(), `"todo:bogus"`) || !strings.Contains(err.Error(), "todo:list") {
		t.Errorf("unknown: %v", err)
	}
	if err := r.Validate(nil); err == nil {
		t.Error("empty accepted")
	}
	if err := r.Validate([]string{"a", "b", "c", "d", "e"}); err == nil {
		t.Error("five accepted")
	}
	if err := r.Validate([]string{"todo:list", "todo:list"}); err == nil {
		t.Error("duplicate accepted")
	}
	// Chips that need a copied text are offered only by the app.
	if err := r.Validate([]string{"text:rewrite-clipboard"}); err == nil {
		t.Error("needy chip accepted from agent")
	}
	if strings.Contains(r.SystemList(), "clip:act-latest") {
		t.Error("needy capability listed in SYSTEM.md")
	}
}

func TestRankFirstRun(t *testing.T) {
	r := New()
	got := r.Rank(State{Now: time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)})
	if len(got) != 4 {
		t.Fatalf("got %d chips", len(got))
	}
	if ids(got) != "builtin:catalog,todo:add,reminder:set,clip:history" {
		t.Errorf("first run %s", ids(got))
	}
}

func TestRankOrder(t *testing.T) {
	r := New()
	s := State{
		Now:             time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC),
		UnseenReminders: []string{"Call the bank"},
		Overdue:         2,
		Copied:          &Copied{Text: "a\nb\nc\nd\ne", Kind: "text", Lines: 5, Age: 30 * time.Second},
		Used:            map[string]int{"builtin:catalog": 3},
	}
	got := r.Rank(s)
	if ids(got) != "clip:act-latest,reminder:list,todo:list,today:brief" {
		t.Errorf("order %s", ids(got))
	}
	if got[0].Label != "Make todos from copied text (5 lines)" || got[1].Label != "Reminder: Call the bank" || got[2].Label != "2 overdue todos" {
		t.Errorf("labels %q %q %q", got[0].Label, got[1].Label, got[2].Label)
	}
	if !strings.Contains(r.Prompt(got[0]), "a\nb\nc") {
		t.Error("copied text not in prompt")
	}
	// A stale copy is ignored.
	s.Copied.Age = 5 * time.Minute
	if ids(r.Rank(s))[:13] == "clip:act-late" {
		t.Error("stale copy offered")
	}
}

func TestCopyChip(t *testing.T) {
	cases := []struct {
		c     Copied
		id, l string
	}{
		{Copied{Text: "https://x.io", Kind: "link", Lines: 1}, "clip:act-latest", "Save copied link as note"},
		{Copied{Text: "你好世界，这是中文", Kind: "text", Lines: 1, Foreign: true}, "text:translate-clipboard", "Translate copied text"},
		{Copied{Text: "hello", Kind: "text", Lines: 1}, "text:rewrite-clipboard", "Rewrite copied text"},
	}
	for _, c := range cases {
		id, l, p := CopyChip(c.c, false)
		if id != c.id || l != c.l || p["text"] != c.c.Text {
			t.Errorf("%q: %s %q", c.c.Text, id, l)
		}
	}
}

func TestDiscoveryAndEvening(t *testing.T) {
	r := New()
	used := map[string]int{}
	for _, c := range r.All() {
		used[c.ID] = 1
	}
	delete(used, "snippet:list")
	got := r.Rank(State{Now: time.Date(2026, 11, 10, 19, 0, 0, 0, time.UTC), Used: used, Recent: []string{"todo:list"}})
	if got[0].ID != "today:review" || !strings.Contains(ids(got), "snippet:list") {
		t.Errorf("evening/discovery %s", ids(got))
	}
}
