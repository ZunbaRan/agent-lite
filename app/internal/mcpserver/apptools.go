package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/card"
)

// Result is a tool result.
type Result = mcp.CallToolResult

type idsIn struct {
	IDs []string `json:"ids" jsonschema:"item IDs from a list result"`
}

type todoItemIn struct {
	Title string `json:"title" jsonschema:"short task text"`
	Due   string `json:"due,omitempty" jsonschema:"optional due: ISO 8601 local time (2026-11-11T16:00) or a date (2026-11-11)"`
}

func (s *Server) addAppTools() {
	d := s.Data

	// ----- todos -----
	add(s, "todo_list", "List todos. Filters: open, today (overdue, due today, undated), overdue, done, all.",
		func(ctx context.Context, in struct {
			Filter string `json:"filter,omitempty" jsonschema:"open (default), today, overdue, done or all"`
		}) (*Result, any, error) {
			f := apps.Filter(in.Filter)
			if f == "" {
				f = apps.FilterOpen
			}
			if !validFilter(string(f)) {
				return fail("filter must be one of %v; got %q", apps.ValidFilters, in.Filter)
			}
			now := d.Now()
			list := d.Todos.List(f)
			var b strings.Builder
			fmt.Fprintf(&b, "%d todos (%s):\n", len(list), f)
			type row struct {
				ID, Title, Due string
				Overdue, Done  bool
			}
			rows := []row{}
			for _, t := range list {
				due := ""
				if t.Due != nil {
					due = t.Due.Format("2006-01-02")
					if t.DueTime {
						due = t.Due.Format("2006-01-02T15:04")
					}
				}
				fmt.Fprintf(&b, "- [%s] %s", t.ID, t.Title)
				if due != "" {
					fmt.Fprintf(&b, " (due %s", t.DueLabel(now))
					if t.Overdue(now) {
						b.WriteString(", overdue")
					}
					b.WriteString(")")
				}
				if t.Done {
					b.WriteString(" ✓")
				}
				b.WriteString("\n")
				rows = append(rows, row{t.ID, t.Title, due, t.Overdue(now), t.Done})
			}
			return textResult(b.String(), map[string]any{"todos": rows})
		})

	add(s, "todo_add", "Add one or more todos in one call (1 to 20).",
		func(ctx context.Context, in struct {
			Items []todoItemIn `json:"items" jsonschema:"the todos to add"`
		}) (*Result, any, error) {
			if len(in.Items) == 0 || len(in.Items) > 20 {
				return fail("items must hold 1 to 20 todos, got %d", len(in.Items))
			}
			now := d.Now()
			inv, _ := InvocationFromContext(ctx)
			var news []apps.NewTodo
			for i, it := range in.Items {
				n := apps.NewTodo{Title: it.Title, SessionID: inv.SessionID}
				if it.Due != "" {
					at, hasTime, err := parseWhen(it.Due, now)
					if err != nil {
						return fail("items[%d].due: %v", i, err)
					}
					n.Due, n.DueTime = &at, hasTime
				}
				news = append(news, n)
			}
			added, undo, err := d.Todos.Add(news...)
			if err != nil {
				return fail("%v", err)
			}
			title := "Added a todo"
			if len(added) > 1 {
				title = fmt.Sprintf("Added %d todos", len(added))
			}
			s.showCard(ctx, card.Card{Title: title, Blocks: []card.Block{{Type: "list", Items: todoItems(added, now)}},
				Actions: []card.Action{{ID: "open", Label: "Open Todos", Kind: "open", Target: "todo:list"}}, Undo: undo})
			return textResult(fmt.Sprintf("added %d: %s", len(added), idList(added)), nil)
		})

	add(s, "todo_complete", "Mark todos as done.",
		func(ctx context.Context, in idsIn) (*Result, any, error) {
			if bad := s.unknown(in.IDs, func(id string) bool { _, ok := d.Todos.Get(id); return ok }); bad != "" {
				return fail("unknown todo IDs %s; call todo_list for valid IDs", bad)
			}
			changed, undo, err := d.Todos.SetDone(in.IDs, true)
			if err != nil {
				return fail("%v", err)
			}
			if len(changed) > 0 {
				s.showCard(ctx, card.Card{Title: fmt.Sprintf("Completed %d", len(changed)), Blocks: []card.Block{{Type: "list", Items: todoItems(changed, d.Now())}}, Undo: undo})
			}
			return textResult(fmt.Sprintf("completed %d", len(changed)), nil)
		})

	add(s, "todo_update", "Change todos: a new title, a new due date, or clear_due to remove it. Use it to reschedule.",
		func(ctx context.Context, in struct {
			IDs      []string `json:"ids" jsonschema:"todo IDs"`
			Title    string   `json:"title,omitempty" jsonschema:"new title (only with one ID)"`
			Due      string   `json:"due,omitempty" jsonschema:"new due: ISO 8601 local time or a date"`
			ClearDue bool     `json:"clear_due,omitempty" jsonschema:"remove the due date"`
		}) (*Result, any, error) {
			if bad := s.unknown(in.IDs, func(id string) bool { _, ok := d.Todos.Get(id); return ok }); bad != "" {
				return fail("unknown todo IDs %s; call todo_list for valid IDs", bad)
			}
			if in.Title != "" && len(in.IDs) != 1 {
				return fail("title can change only one todo at a time, got %d IDs", len(in.IDs))
			}
			if in.Title == "" && in.Due == "" && !in.ClearDue {
				return fail("nothing to change: give title, due or clear_due")
			}
			u := apps.Update{ClearDue: in.ClearDue}
			if in.Title != "" {
				u.Title = &in.Title
			}
			if in.Due != "" {
				at, hasTime, err := parseWhen(in.Due, d.Now())
				if err != nil {
					return fail("due: %v", err)
				}
				u.Due, u.DueTime = &at, hasTime
			}
			changed, undo, err := d.Todos.Update(in.IDs, u)
			if err != nil {
				return fail("%v", err)
			}
			s.showCard(ctx, card.Card{Title: fmt.Sprintf("Updated %d", len(changed)), Blocks: []card.Block{{Type: "list", Items: todoItems(changed, d.Now())}}, Undo: undo})
			return textResult(fmt.Sprintf("updated %d", len(changed)), nil)
		})

	add(s, "todo_delete", "Delete todos. The app asks the user to confirm; if the result says \"rejected by user\", accept it and do not retry.",
		func(ctx context.Context, in idsIn) (*Result, any, error) {
			var items []string
			for _, id := range in.IDs {
				t, ok := d.Todos.Get(id)
				if !ok {
					return fail("unknown todo ID %q; call todo_list for valid IDs", id)
				}
				items = append(items, t.Title)
			}
			if len(items) == 0 {
				return fail("ids must not be empty")
			}
			if !s.confirm(ctx, ConfirmRequest{Title: fmt.Sprintf("Delete %s?", count(len(items), "todo")), Items: items, Verb: "Delete"}) {
				return textResult("rejected by user", nil)
			}
			removed, undo, err := d.Todos.Delete(in.IDs)
			if err != nil {
				return fail("%v", err)
			}
			s.showCard(ctx, card.Card{Title: fmt.Sprintf("Deleted %s", count(len(removed), "todo")), Undo: undo,
				Blocks: []card.Block{{Type: "list", Items: todoItems(removed, d.Now())}}})
			return textResult(fmt.Sprintf("deleted %d", len(removed)), nil)
		})

	// ----- notes -----
	add(s, "note_add", "Save a note.",
		func(ctx context.Context, in struct {
			Text string   `json:"text" jsonschema:"the note text; first line is its title"`
			Tags []string `json:"tags,omitempty" jsonschema:"optional tags"`
		}) (*Result, any, error) {
			n, undo, err := d.Notes.Add(in.Text, in.Tags)
			if err != nil {
				return fail("%v", err)
			}
			s.showCard(ctx, card.Card{Title: "Saved a note", Blocks: []card.Block{{Type: "markdown", Text: apps.Shorten(n.Text, 400)}},
				Actions: []card.Action{{ID: "open", Label: "Open Notes", Kind: "open", Target: "note:list"}}, Undo: undo})
			return textResult("saved note "+n.ID, nil)
		})

	add(s, "note_search", "Search notes by words; an empty query lists the newest.",
		func(ctx context.Context, in struct {
			Query string `json:"query,omitempty" jsonschema:"words to find"`
		}) (*Result, any, error) {
			list := d.Notes.Recent(in.Query, 20)
			var b strings.Builder
			fmt.Fprintf(&b, "%d notes:\n", len(list))
			for _, n := range list {
				fmt.Fprintf(&b, "- [%s] %s: %s\n", n.ID, n.Created.Format("2006-01-02"), apps.Shorten(strings.ReplaceAll(n.Text, "\n", " "), 300))
			}
			return textResult(b.String(), nil)
		})

	add(s, "note_delete", "Delete notes. The app asks the user to confirm; if the result says \"rejected by user\", accept it.",
		func(ctx context.Context, in idsIn) (*Result, any, error) {
			var items []string
			for _, id := range in.IDs {
				n, ok := d.Notes.Get(id)
				if !ok {
					return fail("unknown note ID %q; call note_search for valid IDs", id)
				}
				items = append(items, n.Title())
			}
			if len(items) == 0 {
				return fail("ids must not be empty")
			}
			if !s.confirm(ctx, ConfirmRequest{Title: fmt.Sprintf("Delete %s?", count(len(items), "note")), Items: items, Verb: "Delete"}) {
				return textResult("rejected by user", nil)
			}
			removed, undo, err := d.Notes.Delete(in.IDs)
			if err != nil {
				return fail("%v", err)
			}
			s.showCard(ctx, card.Card{Title: fmt.Sprintf("Deleted %s", count(len(removed), "note")), Undo: undo})
			return textResult(fmt.Sprintf("deleted %d", len(removed)), nil)
		})

	// ----- reminders -----
	add(s, "reminder_set", "Set a reminder. It fires a notification at the time.",
		func(ctx context.Context, in struct {
			Text string `json:"text" jsonschema:"what to remind about"`
			At   string `json:"at" jsonschema:"ISO 8601 local time, as 2026-11-11T16:00"`
		}) (*Result, any, error) {
			now := d.Now()
			at, hasTime, err := parseWhen(in.At, now)
			if err != nil {
				return fail("at: %v", err)
			}
			if !hasTime {
				at = time.Date(at.Year(), at.Month(), at.Day(), 9, 0, 0, 0, at.Location())
			}
			r, undo, err := d.Reminders.Set(in.Text, at)
			if err != nil {
				return fail("%v", err)
			}
			s.showCard(ctx, card.Card{Title: "Reminder set", Undo: undo,
				Blocks:  []card.Block{{Type: "kv", Pairs: [][2]string{{"What", r.Text}, {"When", apps.DayLabel(r.At, true, now)}}}},
				Actions: []card.Action{{ID: "open", Label: "Reminders", Kind: "open", Target: "reminder:list"}}})
			return textResult(fmt.Sprintf("set %s for %s", r.ID, r.At.Format("2006-01-02T15:04")), nil)
		})

	add(s, "reminder_list", "List upcoming reminders.",
		func(ctx context.Context, _ struct{}) (*Result, any, error) {
			up := d.Reminders.Upcoming()
			var b strings.Builder
			fmt.Fprintf(&b, "%d upcoming:\n", len(up))
			for _, r := range up {
				fmt.Fprintf(&b, "- [%s] %s at %s\n", r.ID, r.Text, r.At.Format("2006-01-02T15:04"))
			}
			return textResult(b.String(), nil)
		})

	add(s, "reminder_cancel", "Cancel reminders. The app asks the user to confirm; if the result says \"rejected by user\", accept it.",
		func(ctx context.Context, in idsIn) (*Result, any, error) {
			var items []string
			now := d.Now()
			for _, id := range in.IDs {
				r, ok := d.Reminders.Get(id)
				if !ok {
					return fail("unknown reminder ID %q; call reminder_list for valid IDs", id)
				}
				items = append(items, r.Text+" — "+apps.DayLabel(r.At, true, now))
			}
			if len(items) == 0 {
				return fail("ids must not be empty")
			}
			if !s.confirm(ctx, ConfirmRequest{Title: fmt.Sprintf("Cancel %s?", count(len(items), "reminder")), Items: items, Verb: "Cancel reminders"}) {
				return textResult("rejected by user", nil)
			}
			removed, undo, err := d.Reminders.Cancel(in.IDs)
			if err != nil {
				return fail("%v", err)
			}
			s.showCard(ctx, card.Card{Title: fmt.Sprintf("Cancelled %s", count(len(removed), "reminder")), Undo: undo})
			return textResult(fmt.Sprintf("cancelled %d", len(removed)), nil)
		})

	// ----- timers -----
	add(s, "timer_start", "Start a countdown timer or a focus session (kind focus, 25 minutes by default).",
		func(ctx context.Context, in struct {
			Minutes float64 `json:"minutes,omitempty" jsonschema:"length in minutes (1 second to 24 hours); focus defaults to 25"`
			Label   string  `json:"label,omitempty" jsonschema:"what it is for"`
			Kind    string  `json:"kind,omitempty" jsonschema:"timer (default) or focus"`
		}) (*Result, any, error) {
			kind := apps.TimerKind(in.Kind)
			if kind == "" {
				kind = apps.KindTimer
			}
			if kind != apps.KindTimer && kind != apps.KindFocus {
				return fail("kind must be timer or focus; got %q", in.Kind)
			}
			t, err := d.Timers.Start(time.Duration(in.Minutes*float64(time.Minute)), in.Label, kind)
			if err != nil {
				return fail("%v", err)
			}
			if _, _, err := s.openFragment(ctx, "timer:list", nil); err != nil {
				return fail("timer started but its card could not open: %v", err)
			}
			return textResult(fmt.Sprintf("started %s: %s, %s", t.ID, t.Title(), apps.FormatClock(t.Length)), nil)
		})

	add(s, "timer_list", "List running timers.",
		func(ctx context.Context, _ struct{}) (*Result, any, error) {
			now := d.Now()
			r := d.Timers.Running()
			var b strings.Builder
			fmt.Fprintf(&b, "%d running:\n", len(r))
			for _, t := range r {
				state := ""
				if t.Paused {
					state = ", paused"
				}
				fmt.Fprintf(&b, "- [%s] %s (%s): %s left%s\n", t.ID, t.Title(), t.Kind, apps.FormatClock(t.Remaining(now)), state)
			}
			return textResult(b.String(), nil)
		})

	add(s, "timer_cancel", "Stop timers.",
		func(ctx context.Context, in idsIn) (*Result, any, error) {
			removed, undo := d.Timers.Cancel(in.IDs)
			if len(removed) == 0 {
				return fail("no running timer with IDs %v; call timer_list", in.IDs)
			}
			s.showCard(ctx, card.Card{Title: fmt.Sprintf("Stopped %s", count(len(removed), "timer")), Undo: undo})
			return textResult(fmt.Sprintf("stopped %d", len(removed)), nil)
		})

	// ----- snippets -----
	add(s, "snippet_list", "List saved snippets (texts the user pastes often), with their {placeholders}.",
		func(ctx context.Context, in struct {
			Query string `json:"query,omitempty" jsonschema:"words to find"`
		}) (*Result, any, error) {
			list := d.Snippets.List(in.Query)
			var b strings.Builder
			fmt.Fprintf(&b, "%d snippets:\n", len(list))
			for _, sn := range list {
				fmt.Fprintf(&b, "- [%s] %s: %s\n", sn.ID, sn.Title, apps.Shorten(strings.ReplaceAll(sn.Text, "\n", " "), 300))
			}
			return textResult(b.String(), nil)
		})

	add(s, "snippet_add", "Save a snippet. Put parts that change each time in {braces}.",
		func(ctx context.Context, in struct {
			Title string `json:"title" jsonschema:"short name, as Home address"`
			Text  string `json:"text" jsonschema:"the text, with optional {placeholders}"`
		}) (*Result, any, error) {
			sn, err := d.Snippets.Add(in.Title, in.Text)
			if err != nil {
				return fail("%v", err)
			}
			s.showCard(ctx, card.Card{Title: "Saved snippet “" + sn.Title + "”",
				Blocks:  []card.Block{{Type: "markdown", Text: apps.Shorten(sn.Text, 400)}},
				Actions: []card.Action{{ID: "open", Label: "Snippets", Kind: "open", Target: "snippet:list"}},
				Undo:    func() { d.Snippets.Delete([]string{sn.ID}) }})
			return textResult("saved snippet "+sn.ID, nil)
		})

	add(s, "snippet_delete", "Delete snippets. The app asks the user to confirm; if the result says \"rejected by user\", accept it.",
		func(ctx context.Context, in idsIn) (*Result, any, error) {
			var items []string
			for _, id := range in.IDs {
				sn, ok := d.Snippets.Get(id)
				if !ok {
					return fail("unknown snippet ID %q; call snippet_list for valid IDs", id)
				}
				items = append(items, sn.Title)
			}
			if len(items) == 0 {
				return fail("ids must not be empty")
			}
			if !s.confirm(ctx, ConfirmRequest{Title: fmt.Sprintf("Delete %s?", count(len(items), "snippet")), Items: items, Verb: "Delete"}) {
				return textResult("rejected by user", nil)
			}
			removed, undo := d.Snippets.Delete(in.IDs)
			s.showCard(ctx, card.Card{Title: fmt.Sprintf("Deleted %s", count(len(removed), "snippet")), Undo: undo})
			return textResult(fmt.Sprintf("deleted %d", len(removed)), nil)
		})
}

// confirm blocks on the user's answer, up to ConfirmTimeout.
func (s *Server) confirm(ctx context.Context, req ConfirmRequest) bool {
	if s.UI == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, ConfirmTimeout)
	defer cancel()
	return s.UI.Confirm(ctx, req)
}

func (s *Server) unknown(ids []string, exists func(string) bool) string {
	if len(ids) == 0 {
		return "(none given)"
	}
	var bad []string
	for _, id := range ids {
		if !exists(id) {
			bad = append(bad, fmt.Sprintf("%q", id))
		}
	}
	return strings.Join(bad, ", ")
}

func idList(ts []apps.Todo) string {
	b, _ := json.Marshal(func() []string {
		var out []string
		for _, t := range ts {
			out = append(out, t.ID)
		}
		return out
	}())
	return string(b)
}

func count(n int, w string) string {
	if n == 1 {
		return "1 " + w
	}
	return fmt.Sprintf("%d %ss", n, w)
}
