package shell

import (
	"fmt"
	"strings"
	"time"
)

// DeliveryTier classifies how an agent turn's text should be surfaced to the
// user (see MESSAGE_ROUTING.md).
type DeliveryTier int

const (
	// DeliveryBubble surfaces one crisp final speech bubble in the chat stream
	// (plus a privacy-safe OS notification on background wakeups when hidden).
	DeliveryBubble DeliveryTier = iota
	// DeliveryAmbient suppresses unsolicited chat bubbles and records a calm
	// entry in the derived attention/ambient queue + subtle orb pulse.
	DeliveryAmbient
	// DeliverySilent drops the turn from user-facing surfaces completely
	// (retained only in Trace and usage logs).
	DeliverySilent
)

// AmbientNote is an L1/L2 non-intrusive update emitted by an autonomous turn
// that opted into [AMBIENT] rather than interrupting the main chat stream.
type AmbientNote struct {
	ID        string
	Text      string
	At        time.Time
	Dismissed bool
}

// AttentionGroup orders derived inbox entries by urgency (DS-Bot inbox pattern):
// decide (needs user sign-off) > ready (background/ambient deliverable) > remind.
type AttentionGroup string

const (
	AttentionDecide AttentionGroup = "decide"
	AttentionReady  AttentionGroup = "ready"
	AttentionRemind AttentionGroup = "remind"
)

// AttentionItem is a single deduplicated entry in the derived attention view.
type AttentionItem struct {
	ID    string
	Group AttentionGroup
	Title string
	Meta  string
}

// parseDeliveryDirective extracts an explicit silent/ambient/notify directive
// emitted by an autonomous turn (e.g. background task wakeup or proactive check).
// User-initiated turns should NOT call this for suppression so asking about
// "NO_REPLY" in normal conversation is never accidentally swallowed.
func parseDeliveryDirective(raw string) (DeliveryTier, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DeliverySilent, ""
	}
	upper := strings.ToUpper(trimmed)

	// Exact silent sentinels or [SILENT] / [NO_REPLY] prefix.
	switch upper {
	case "NO_REPLY", "[NO_REPLY]", "SILENT", "[SILENT]":
		return DeliverySilent, ""
	}
	for _, pfx := range []string{"[SILENT]", "[NO_REPLY]", "NO_REPLY:"} {
		if strings.HasPrefix(upper, pfx) {
			return DeliverySilent, ""
		}
	}

	// Ambient / quiet non-bubble delivery.
	for _, pfx := range []string{"[AMBIENT]", "[QUIET]"} {
		if strings.HasPrefix(upper, pfx) {
			rest := strings.TrimSpace(trimmed[len(pfx):])
			rest = strings.TrimLeft(rest, ":：-— ")
			if rest == "" {
				return DeliverySilent, ""
			}
			return DeliveryAmbient, rest
		}
	}

	// Optional explicit notify/bubble prefix: strip marker, keep clean text.
	for _, pfx := range []string{"[NOTIFY]", "[BUBBLE]"} {
		if strings.HasPrefix(upper, pfx) {
			rest := strings.TrimSpace(trimmed[len(pfx):])
			rest = strings.TrimLeft(rest, ":：-— ")
			return DeliveryBubble, rest
		}
	}

	return DeliveryBubble, trimmed
}

// pruneProvisionalMsgs cleans up empty/duplicate pre-tool stubs belonging to
// turnID while PRESERVING substantive mid-loop commentary messages (Alma-style
// progress messages emitted before/between tool calls) so they remain visible
// in Personal Agent IM Chat, L2 Chat, and Workbench timelines.
// When keepLastIfOnly is true and turnID has no non-provisional agent message,
// the final non-empty provisional message is promoted to provisional=false so
// citations, jelly settle, and turn footers attach cleanly.
func (s *Shell) pruneProvisionalMsgs(turnID int, keepLastIfOnly bool) {
	if len(s.chat.msgs) == 0 {
		return
	}
	hasFinal := false
	finalText := ""
	lastProvIdx := -1
	for i, m := range s.chat.msgs {
		if m.role != roleAgent || (turnID > 0 && m.turn != turnID) {
			continue
		}
		trimmed := strings.TrimSpace(m.text)
		if !m.provisional {
			if trimmed != "" {
				hasFinal = true
				finalText = trimmed
			}
		} else if trimmed != "" {
			lastProvIdx = i
		}
	}

	promoteIdx := -1
	if keepLastIfOnly && !hasFinal && lastProvIdx >= 0 {
		promoteIdx = lastProvIdx
	}

	out := s.chat.msgs[:0]
	for i, m := range s.chat.msgs {
		if m.role == roleAgent && (turnID == 0 || m.turn == turnID) {
			if i == promoteIdx {
				m.provisional = false
				m.done = true
				out = append(out, m)
				continue
			}
			if m.provisional && len(m.parts)==0 {
				trimmed := strings.TrimSpace(m.text)
				// Drop only empty stubs or an exact duplicate of the final reply.
				if trimmed == "" || (hasFinal && trimmed == finalText) {
					continue
				}
				m.done = true
				out = append(out, m)
				continue
			}
		}
		out = append(out, m)
	}
	s.chat.msgs = out
}

// settleTurnMessages finalizes a completed turn's bubbles:
//  1. Collapses intermediate pre-tool narration bubbles (promoting the last one
//     if no post-tool reply followed).
//  2. For autonomous turns (background wakeups / proactive turns), applies the
//     explicit DeliveryDirective ([SILENT] / NO_REPLY / [AMBIENT] / bubble).
func (s *Shell) settleTurnMessages(turnID int, autonomous bool) (DeliveryTier, string) {
	s.pruneProvisionalMsgs(turnID, true)

	// Find the final user-facing agent message for this turn.
	lastIdx := -1
	for i := len(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m.role == roleAgent && (turnID == 0 || m.turn == turnID) {
			lastIdx = i
			break
		}
	}
	if lastIdx < 0 {
		if autonomous {
			return DeliverySilent, ""
		}
		return DeliveryBubble, ""
	}

	finalMsg := s.chat.msgs[lastIdx]
	if !autonomous {
		return DeliveryBubble, strings.TrimSpace(finalMsg.text)
	}

	tier, cleaned := parseDeliveryDirective(finalMsg.text)
	switch tier {
	case DeliverySilent:
		s.removeTurnAgentMsgs(turnID)
		return DeliverySilent, ""
	case DeliveryAmbient:
		s.removeTurnAgentMsgs(turnID)
		s.recordAmbientNote(cleaned)
		return DeliveryAmbient, cleaned
	default:
		finalMsg.text = cleaned
		return DeliveryBubble, cleaned
	}
}

func (s *Shell) removeTurnAgentMsgs(turnID int) {
	out := s.chat.msgs[:0]
	for _, m := range s.chat.msgs {
		if m.role == roleAgent && (turnID == 0 || m.turn == turnID) {
			continue
		}
		out = append(out, m)
	}
	s.chat.msgs = out
}

func (s *Shell) recordAmbientNote(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	s.ambientSeq++
	note := AmbientNote{
		ID:   fmt.Sprintf("ambient-%d", s.ambientSeq),
		Text: text,
		At:   s.data.Now(),
	}
	s.ambientNotes = append(s.ambientNotes, note)
	if len(s.ambientNotes) > 20 {
		s.ambientNotes = s.ambientNotes[len(s.ambientNotes)-20:]
	}
}

func (s *Shell) activeAmbientNotes() []AmbientNote {
	var out []AmbientNote
	for _, n := range s.ambientNotes {
		if !n.Dismissed {
			out = append(out, n)
		}
	}
	return out
}

func (s *Shell) dismissAmbientNotes() {
	for i := range s.ambientNotes {
		s.ambientNotes[i].Dismissed = true
	}
}

// attentionItems derives a single deduplicated priority queue of items that
// genuinely deserve the user's attention (decide > ready > remind) without
// duplicating underlying state.
func (s *Shell) attentionItems() []AttentionItem {
	var out []AttentionItem
	seen := map[string]bool{}
	push := func(it AttentionItem) {
		if it.ID == "" || seen[it.ID] {
			return
		}
		seen[it.ID] = true
		out = append(out, it)
	}

	// 1. Decide: pending confirmation cards blocking tool execution.
	for _, m := range s.chat.msgs {
		if m.confirm != nil && m.confirm.state == confirmPending {
			title := strings.TrimSpace(m.confirm.req.Title)
			if title == "" {
				title = "Action awaiting confirmation"
			}
			push(AttentionItem{
				ID:    fmt.Sprintf("confirm:%d", m.id),
				Group: AttentionDecide,
				Title: title,
				Meta:  "Confirm",
			})
		}
	}

	// 2. Ready: completed background tasks + undismissed ambient summaries.
	for _, t := range s.bgTasks() {
		if t.Status == "completed" {
			title := strings.TrimSpace(t.Title)
			if title == "" {
				title = t.ID
			}
			push(AttentionItem{
				ID:    "bg:" + t.ID,
				Group: AttentionReady,
				Title: title,
				Meta:  "Done",
			})
		}
	}
	for _, n := range s.activeAmbientNotes() {
		push(AttentionItem{
			ID:    n.ID,
			Group: AttentionReady,
			Title: oneLine(n.Text, 80),
			Meta:  "Quiet update",
		})
	}

	// 3. Remind: unseen fired reminders.
	for _, r := range s.data.Reminders.Unseen() {
		push(AttentionItem{
			ID:    "remind:" + r.ID,
			Group: AttentionRemind,
			Title: r.Text,
			Meta:  "Reminder",
		})
	}
	return out
}
