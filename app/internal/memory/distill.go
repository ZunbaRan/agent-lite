package memory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Distiller turns a compaction summary or closed/promoted side-chat transcript
// into a structured DistillPlan at explicit low-frequency lifecycle boundaries.
type Distiller interface {
	DistillMemory(ctx context.Context, in DistillInput) (DistillPlan, error)
}

// DistillInput is passed to the low-frequency boundary distiller (Compaction or
// Side-Chat promotion/close) to turn a transcript or compaction summary into a
// structured L0/L1/L2 update without touching the main chat loop.
type DistillInput struct {
	SourceLabel   string // e.g. "主聊压缩" | "旁聊沉淀: xxx"
	BoundEvent    string // optional existing event slug attached to this session
	AllowNewEvent bool   // false by default to prevent zombie event sprawl
	ActiveIndex   string // compact L0 INDEX.md digest
	UserProfile   string // current USER.md
	Transcript    string // compaction summary or dialogue turns
}

// DistillPlan is the structured decision returned by the boundary Flash distiller.
type DistillPlan struct {
	Action         string `json:"action"`                    // "discard" | "daily" | "update_event" | "create_event"
	EventSlug      string `json:"event_slug,omitempty"`      // target slug (existing or proposed)
	EventTitle     string `json:"event_title,omitempty"`     // human title when creating an event
	OverviewUpdate string `json:"overview_update,omitempty"` // concise L1 OVERVIEW.md (<=60 lines)
	Note           string `json:"note,omitempty"`            // L2 note to append to notes.md or daily/
	UserFact       string `json:"user_fact,omitempty"`       // optional durable preference for USER.md
}

// ApplyDistillPlan applies a DistillPlan deterministically with strict guardrails:
//   - Prevents zombie event proliferation when allowNewEvent is false.
//   - Respects active UI editor locks (never overwrites an OVERVIEW.md / USER.md being edited).
//   - Always rebuilds INDEX.md deterministically via Go code.
func (s *Store) ApplyDistillPlan(plan DistillPlan, allowNewEvent bool) (string, error) {
	action := strings.ToLower(strings.TrimSpace(plan.Action))
	note := strings.TrimSpace(plan.Note)
	overview := strings.TrimSpace(plan.OverviewUpdate)
	slug := SanitizeSlug(plan.EventSlug)
	title := strings.TrimSpace(plan.EventTitle)

	// Optional durable user preference update (strictly deduped & edit-lock safe).
	userAdded := false
	if fact := strings.TrimSpace(plan.UserFact); fact != "" && !secretPattern.MatchString(fact) {
		if !s.IsEditing("user", "") {
			curUser, _, _ := s.Read("user", "")
			if !strings.Contains(strings.ToLower(curUser), strings.ToLower(fact)) {
				if _, err := s.Append("user", "", fact); err == nil {
					userAdded = true
				}
			}
		}
	}

	if action == "discard" || (action == "" && note == "" && overview == "") {
		if userAdded {
			return "updated USER.md", nil
		}
		return "discarded (no durable event update)", nil
	}

	eventExists := func(sl string) bool {
		if sl == "" {
			return false
		}
		_, err := os.Stat(filepath.Join(s.root, "events", sl, "OVERVIEW.md"))
		return err == nil
	}

	switch action {
	case "create_event":
		if !allowNewEvent {
			// Guardrail: downgrade unsolicited auto-creation to daily catch-all.
			return s.applyDailyFallback(note, overview, title)
		}
		if slug == "" && title != "" {
			slug = SanitizeSlug(title)
		}
		if slug == "" {
			return s.applyDailyFallback(note, overview, title)
		}
		if eventExists(slug) {
			return s.applyEventUpdate(slug, overview, note)
		}
		if overview == "" {
			if title == "" {
				title = slug
			}
			overview = fmt.Sprintf("# %s\n\n- 创建时间：%s\n- 状态：进行中\n\n## 核心结论与现状\n%s\n",
				title, s.currentTime().Format("2006-01-02"), firstLineShort(note, 140))
		}
		if _, err := s.Write("event", slug, truncateLines(overview, MaxOverviewLines)); err != nil {
			return "", err
		}
		if note != "" {
			_, _ = s.Append("event", slug, note)
		}
		return fmt.Sprintf("created event %s", slug), nil

	case "update_event":
		if slug == "" || !eventExists(slug) {
			if allowNewEvent && slug != "" && (overview != "" || note != "") {
				plan.Action = "create_event"
				return s.ApplyDistillPlan(plan, true)
			}
			return s.applyDailyFallback(note, overview, title)
		}
		return s.applyEventUpdate(slug, overview, note)

	default: // "daily" or fallback
		return s.applyDailyFallback(note, overview, title)
	}
}

func (s *Store) applyEventUpdate(slug, overview, note string) (string, error) {
	if note != "" {
		if _, err := s.Append("event", slug, note); err != nil {
			return "", err
		}
	}
	if overview != "" && !s.IsEditing("event", slug) {
		cur, _, _ := s.Read("event", slug)
		expectedHash := ContentHash(cur)
		// Best-effort L1 OVERVIEW update; if user modified concurrently, L2 note above is already safe.
		_, _ = s.WriteIfUnchanged("event", slug, expectedHash, truncateLines(overview, MaxOverviewLines))
	}
	return fmt.Sprintf("updated event %s", slug), nil
}

func (s *Store) applyDailyFallback(note, overview, title string) (string, error) {
	body := strings.TrimSpace(note)
	if body == "" {
		body = strings.TrimSpace(overview)
	}
	if body == "" {
		return "no-op", nil
	}
	if title != "" && !strings.Contains(body, title) {
		body = fmt.Sprintf("**%s**\n%s", title, body)
	}
	if _, err := s.Append("daily", "today", body); err != nil {
		return "", err
	}
	return "saved to daily log", nil
}
