package capability

import (
	"fmt"
	"strconv"
	"time"
)

// Copied describes the newest clipboard item, read locally. Its text goes
// into a chip's params only; it reaches the model when the user clicks.
type Copied struct {
	Text    string
	Kind    string // "text" or "link"
	Lines   int
	Age     time.Duration
	Foreign bool // in another language than the UI
}

// State is what the ranker looks at.
type State struct {
	Now             time.Time
	UIChinese       bool
	UnseenReminders []string // texts of fired reminders not yet seen
	Overdue         int
	DueToday        int
	Done            int
	Timers          int
	Copied          *Copied
	Recent          []string       // capability IDs, newest first
	Used            map[string]int // uses per capability ID
}

// FreshCopy is how recent a copy must be for the first chip to act on it.
const FreshCopy = 2 * time.Minute

// MaxChips is how many chips show at most.
const MaxChips = 4

// Rank picks up to four chips (plan §5.3): due items, a fresh copy, the
// time of day, recently used, and one capability never used.
func (r *Registry) Rank(s State) []Chip {
	var out []Chip
	seen := map[string]bool{}
	push := func(id, label string, params map[string]string, why string) bool {
		if len(out) >= MaxChips || seen[id] {
			return false
		}
		ch, err := r.Chip(id, label, params, "ranker")
		if err != nil {
			return false
		}
		seen[id] = true
		ch.Why = why
		out = append(out, ch)
		return true
	}

	// 1. Something just copied: act on it.
	if c := s.Copied; c != nil && c.Age <= FreshCopy && c.Text != "" {
		id, label, params := CopyChip(*c, s.UIChinese)
		push(id, label, params, "just copied")
	}

	// 2. Due items.
	if n := len(s.UnseenReminders); n > 0 {
		label := "Reminder: " + shorten(s.UnseenReminders[0], 28)
		if n > 1 {
			label = fmt.Sprintf("%d reminders went off", n)
		}
		push("reminder:list", label, nil, "went off")
	}
	if s.Overdue > 0 {
		push("todo:list", plural(s.Overdue, "overdue todo"), nil, strconv.Itoa(s.Overdue)+" overdue")
	} else if s.DueToday > 0 {
		push("todo:list", plural(s.DueToday, "todo")+" due today", nil, "due today")
	}
	if s.Timers > 0 {
		push("timer:list", plural(s.Timers, "timer")+" running", nil, "running")
	}

	// 3. Time of day.
	h := s.Now.Hour()
	switch {
	case h >= 5 && h < 11:
		push("today:brief", "Today", nil, "morning")
		push("todo:plan-day", "", nil, "morning")
	case h >= 18:
		push("today:review", "", nil, "evening")
	}

	// 4. Recently used, without the ones that need a copied text.
	for _, id := range s.Recent {
		if len(out) >= MaxChips-1 {
			break
		}
		push(id, "", nil, "recent")
	}

	// 5. Discovery: the first capability never used.
	for _, c := range r.All() {
		if len(out) >= MaxChips {
			break
		}
		if s.Used[c.ID] == 0 && len(c.Needs) == 0 && !seen[c.ID] && c.ID != "builtin:settings" {
			push(c.ID, "", nil, "new to you")
			break
		}
	}

	// Fill the rest with starters.
	for _, id := range Starters {
		push(id, "", nil, "try it")
	}
	return out
}

// Starters are the chips of a first run (plan §5.6).
var Starters = []string{"builtin:catalog", "todo:add", "reminder:set", "clip:history"}

// CopyChip picks the chip for a copied item (plan §5.8): several lines →
// make todos, a link → save as note, another language → translate, else
// rewrite.
func CopyChip(c Copied, uiChinese bool) (id, label string, params map[string]string) {
	switch {
	case c.Kind == "link":
		return "clip:act-latest", "Save copied link as note", map[string]string{
			"text": c.Text, "action": "Save this link as a note. Title it from the address; do not open it"}
	case c.Lines >= 3:
		a, _ := Action("todos")
		return "clip:act-latest", "Make todos from copied text (" + strconv.Itoa(c.Lines) + " lines)", map[string]string{
			"text": c.Text, "action": a.Prompt}
	case c.Foreign:
		dir := "into English"
		if uiChinese {
			dir = "into Chinese"
		}
		return "text:translate-clipboard", "Translate copied text", map[string]string{"text": c.Text, "direction": dir}
	}
	return "text:rewrite-clipboard", "Rewrite copied text", map[string]string{"text": c.Text}
}

func plural(n int, w string) string {
	if n == 1 {
		return "1 " + w
	}
	return strconv.Itoa(n) + " " + w + "s"
}

func shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
