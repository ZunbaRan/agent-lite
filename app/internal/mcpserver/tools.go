package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/quick"
)

func sprintf(format string, args ...any) string {
	if len(args) == 0 {
		return format
	}
	return fmt.Sprintf(format, args...)
}

// ---------- UI tools ----------

type chipIn struct {
	ID string `json:"id" jsonschema:"a capability ID from the list in your instructions"`
}
type showChipsIn struct {
	Chips []chipIn `json:"chips" jsonschema:"1 to 4 chips to show under your reply"`
}
type openFragmentIn struct {
	ID     string            `json:"id" jsonschema:"a capability ID of kind open, as todo:list"`
	Params map[string]string `json:"params,omitempty" jsonschema:"optional: filter (todo:list: open|today|overdue|done|all), query (note:list, clip:history, snippet:list), kind (clip:history: text|link|image|file|pinned)"`
}
type updateFragmentIn struct {
	Instance string            `json:"instance" jsonschema:"the instance returned by open_fragment"`
	Params   map[string]string `json:"params" jsonschema:"the params to change"`
}
type closeFragmentIn struct {
	Instance string `json:"instance" jsonschema:"the instance returned by open_fragment"`
}
type showCardIn struct {
	Card card.Card `json:"card" jsonschema:"Interactive UI v2 card: title, optional tone (blue|mint|sun|tomato|lilac|teal|pink), blocks (markdown, list, kv, kpi_grid, chart [bar|line|area|donut], compare, timeline, tabs, checklist, simulator) and actions (copy, open, ask)"`
}

func (s *Server) addUITools() {
	add(s, "show_chips", "Show 1 to 4 capability chips under your reply. Call it after each reply.",
		func(ctx context.Context, in showChipsIn) (*Result, any, error) {
			ids := make([]string, len(in.Chips))
			for i, c := range in.Chips {
				ids[i] = c.ID
			}
			if err := s.Reg.Validate(ids); err != nil {
				return fail("%v", err)
			}
			chips := make([]capability.Chip, 0, len(ids))
			for _, id := range ids {
				ch, _ := s.Reg.Chip(id, "", nil, "agent")
				chips = append(chips, ch)
			}
			s.UI.ShowChips(chips)
			return textResult("OK", nil)
		})

	add(s, "open_fragment", "Open a fragment (a small window next to the chat) showing one app view, as todo:list. Prefer this over describing a list in text.",
		func(ctx context.Context, in openFragmentIn) (*Result, any, error) {
			c, ok := s.Reg.Get(in.ID)
			if !ok || c.Kind != capability.Open {
				return fail("id must be a capability of kind open; got %q. Valid: %s", in.ID, strings.Join(s.openIDs(), ", "))
			}
			if f := in.Params["filter"]; f != "" && in.ID == "todo:list" && !validFilter(f) {
				return fail("filter must be one of %v; got %q", apps.ValidFilters, f)
			}
			inst, sum, err := s.UI.OpenFragment(c.Fragment, in.Params)
			if err != nil {
				return fail("could not open %s: %v", in.ID, err)
			}
			return textResult(fmt.Sprintf("opened %s (instance %s): %s", in.ID, inst, sum), map[string]any{"instance": inst, "summary": sum})
		})

	add(s, "update_fragment", "Change the params of an open fragment, as its filter or search.",
		func(ctx context.Context, in updateFragmentIn) (*Result, any, error) {
			sum, err := s.UI.UpdateFragment(in.Instance, in.Params)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(sum, map[string]any{"summary": sum})
		})

	add(s, "close_fragment", "Close an open fragment.",
		func(ctx context.Context, in closeFragmentIn) (*Result, any, error) {
			if err := s.UI.CloseFragment(in.Instance); err != nil {
				return fail("%v", err)
			}
			return textResult("closed", nil)
		})

	add(s, "show_card", "Show an Interactive UI v2 card in chat (pinnable to desktop): metrics (kpi_grid), charts (bar/line/area/donut), comparison matrices (compare), timelines, interactive tabs, checklists, live simulators, or markdown with Copy.",
		func(ctx context.Context, in showCardIn) (*Result, any, error) {
			if err := in.Card.Validate(func(id string) bool {
				c, ok := s.Reg.Get(id)
				return ok && c.Kind == capability.Open
			}); err != nil {
				return fail("%v", err)
			}
			s.UI.ShowCard(in.Card)
			return textResult("shown", nil)
		})

	add(s, "catalog_list", "List every capability ID with when to use it.",
		func(ctx context.Context, _ struct{}) (*Result, any, error) {
			return textResult(s.Reg.SystemList(), nil)
		})

	add(s, "quick_calc", "Compute math, unit conversions, time zones and date arithmetic exactly, as \"1280*0.85\", \"5 ft in cm\", \"3pm Tokyo in Beijing\", \"days until Dec 25\". Use it instead of computing in your head.",
		func(ctx context.Context, in struct {
			Expr string `json:"expr" jsonschema:"the expression or question"`
		}) (*Result, any, error) {
			a, ok := quick.Ask(in.Expr, s.Data.Now())
			if !ok {
				if v, err := quick.Eval(in.Expr); err == nil {
					return textResult(quick.FormatNumber(v), nil)
				} else {
					return fail("could not compute %q (%v). Supported: arithmetic (+ - * / ^ %% sqrt), \"N unit in unit\", \"TIME CITY in CITY\", \"time in CITY\", \"days until DATE\", \"DATE + N days\", \"what day is DATE\"", in.Expr, err)
				}
			}
			return textResult(a.Text, map[string]any{"answer": a.Text, "value": a.Copy})
		})

	add(s, "clip_copy", "Put text on the user's clipboard (it also joins the clipboard history).",
		func(ctx context.Context, in struct {
			Text string `json:"text" jsonschema:"the text to copy"`
		}) (*Result, any, error) {
			if strings.TrimSpace(in.Text) == "" {
				return fail("text must not be empty")
			}
			if err := s.UI.CopyText(in.Text); err != nil {
				return fail("could not copy: %v", err)
			}
			return textResult("copied", nil)
		})
}

func validFilter(f string) bool {
	for _, x := range apps.ValidFilters {
		if string(x) == f {
			return true
		}
	}
	return false
}

func (s *Server) openIDs() []string {
	var out []string
	for _, c := range s.Reg.All() {
		if c.Kind == capability.Open {
			out = append(out, c.ID)
		}
	}
	return out
}

// ---------- times from the model ----------

// parseWhen reads a due date or reminder time: ISO 8601 ("2026-11-11T16:00",
// "2026-11-11T16:00:00+08:00", "2026-11-11") or a phrase ("tomorrow 4pm").
func parseWhen(s string, now time.Time) (time.Time, bool, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			return t, true, nil
		}
	}
	if t, err := time.ParseInLocation("2006-01-02", s, now.Location()); err == nil {
		return t, false, nil
	}
	if p, ok := apps.ParseDate(s, now); ok && p.Rest == "" {
		return p.At, p.HasTime, nil
	}
	return time.Time{}, false, fmt.Errorf("could not read time %q; use ISO 8601 local time as \"%s\" or a date as \"%s\"",
		s, now.Add(time.Hour).Format("2006-01-02T15:04"), now.Format("2006-01-02"))
}

// listItems turns todos into card items.
func todoItems(ts []apps.Todo, now time.Time) []card.Item {
	items := make([]card.Item, 0, len(ts))
	for _, t := range ts {
		items = append(items, card.Item{ID: t.ID, Title: t.Title, Meta: t.DueLabel(now)})
	}
	return items
}
