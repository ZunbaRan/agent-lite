package botroster

import (
	"fmt"
	"strings"
	"time"
)

const (
	// StewardSoftWaterMark triggers proactive context evaluation (compact vs switch).
	StewardSoftWaterMark = 0.80
	// StewardHardWaterMark forces immediate rollover or emergency checkpoint compaction.
	StewardHardWaterMark = 0.95
)

// StewardAction describes the context governance decision taken by Steward.
type StewardAction string

const (
	StewardNone    StewardAction = "none"
	StewardCompact StewardAction = "compact"
	StewardSwitch  StewardAction = "switch"
)

// TranscriptTurn summarizes one turn in a Bot's current Part for Steward analysis.
type TranscriptTurn struct {
	Role               string // "user" | "assistant" | "tool" | "peer"
	Text               string
	ToolName           string
	HasPendingToolCall bool
	HasUnresolvedWait  bool
}

// StewardDecision captures Steward's dual-mode context verdict.
type StewardDecision struct {
	Action           StewardAction `json:"action"`
	UsageRatio       float64       `json:"usage_ratio"`
	OpenThreads      []string      `json:"open_threads,omitempty"`
	Reason           string        `json:"reason"`
	CheckpointHeader string        `json:"checkpoint_header,omitempty"`
}

// PartRolloverResult is returned by PushThreadPart when rolling a logical thread
// onto a fresh underlying sessionId without altering its logical address.
type PartRolloverResult struct {
	LogicalAddress    string      `json:"logical_address"`
	ArchivedPart      SegmentMeta `json:"archived_part"`
	NewPartNumber     int         `json:"new_part_number"`
	PreviousSessionID string      `json:"previous_session_id"`
	NewSessionID      string      `json:"new_session_id"`
	HandoffPrompt     string      `json:"handoff_prompt"`
}

// ExtractOpenThreads scans recent turns to determine whether the Bot is mid-task
// (unfinished tool loop, unresolved peer wait, or unanswered trailing user request)
// or at a clean natural paragraph boundary ready for Part rollover.
func ExtractOpenThreads(turns []TranscriptTurn) []string {
	if len(turns) == 0 {
		return nil
	}
	var open []string
	for i := max(0, len(turns)-6); i < len(turns); i++ {
		t := turns[i]
		if t.HasPendingToolCall {
			lbl := "pending tool execution"
			if t.ToolName != "" {
				lbl = "pending tool: " + t.ToolName
			}
			open = append(open, lbl)
		}
		if t.HasUnresolvedWait {
			open = append(open, "awaiting peer coordination receipt")
		}
	}
	last := turns[len(turns)-1]
	if (last.Role == "user" || last.Role == "peer") && strings.TrimSpace(last.Text) != "" {
		open = append(open, "unanswered request: "+truncateRunes(strings.TrimSpace(last.Text), 72))
	}
	return open
}

// EvaluateSteward implements DS-Bot's 80% soft / 95% hard dual-mode governance:
//   - forceNewPart (/new-part): always switches to a fresh Part (StewardSwitch).
//   - < 0.80: StewardNone.
//   - >= 0.80 with no open threads (natural boundary): StewardSwitch (PushThreadPart).
//   - >= 0.80 mid-task (open threads > 0): StewardCompact ([Checkpoint N]) when < 0.95;
//     at >= 0.95 hard water mark, switches if no pending tool/wait, else emergency compact.
func EvaluateSteward(usageRatio float64, turns []TranscriptTurn, forceNewPart bool, nextCheckpointNum int) StewardDecision {
	if nextCheckpointNum <= 0 {
		nextCheckpointNum = 1
	}
	open := ExtractOpenThreads(turns)
	if forceNewPart {
		return StewardDecision{
			Action:      StewardSwitch,
			UsageRatio:  usageRatio,
			OpenThreads: open,
			Reason:      "explicit /new-part rollover requested",
		}
	}
	if usageRatio < StewardSoftWaterMark {
		return StewardDecision{
			Action:     StewardNone,
			UsageRatio: usageRatio,
			Reason:     "below 80% soft watermark",
		}
	}
	if len(open) == 0 {
		reason := "above 80% soft watermark at clean task boundary"
		if usageRatio >= StewardHardWaterMark {
			reason = "above 95% hard watermark at clean task boundary"
		}
		return StewardDecision{
			Action:     StewardSwitch,
			UsageRatio: usageRatio,
			Reason:     reason,
		}
	}
	// If at >= 95% hard watermark and only an unanswered text prompt (no mid-loop tool/wait),
	// roll over cleanly carrying the open thread into [Handoff · part N].
	hasMidLoopLock := false
	for _, item := range open {
		if strings.HasPrefix(item, "pending tool") || strings.HasPrefix(item, "awaiting peer") {
			hasMidLoopLock = true
			break
		}
	}
	if usageRatio >= StewardHardWaterMark && !hasMidLoopLock {
		return StewardDecision{
			Action:      StewardSwitch,
			UsageRatio:  usageRatio,
			OpenThreads: open,
			Reason:      "above 95% hard watermark; rolling over with open thread handoff",
		}
	}
	return StewardDecision{
		Action:           StewardCompact,
		UsageRatio:       usageRatio,
		OpenThreads:      open,
		Reason:           "mid-task context pressure; folding early tool outputs via Checkpoint",
		CheckpointHeader: BuildCheckpointSummary(nextCheckpointNum, turns, open),
	}
}

// BuildCheckpointSummary folds early verbose tool outputs into [Checkpoint N]
// while preserving recent user and teammate instructions verbatim.
func BuildCheckpointSummary(checkpointNum int, turns []TranscriptTurn, openThreads []string) string {
	if checkpointNum <= 0 {
		checkpointNum = 1
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "[Checkpoint %d]\n", checkpointNum)
	sb.WriteString("Earlier tool outputs have been folded to preserve context signal-to-noise.\n")
	if len(openThreads) > 0 {
		sb.WriteString("Active open items:\n")
		for _, ot := range openThreads {
			fmt.Fprintf(&sb, "- %s\n", ot)
		}
	}
	var recentDirectives []string
	for i := len(turns) - 1; i >= 0 && len(recentDirectives) < 3; i-- {
		t := turns[i]
		if (t.Role == "user" || t.Role == "peer") && strings.TrimSpace(t.Text) != "" {
			recentDirectives = append([]string{fmt.Sprintf("[%s] %s", t.Role, truncateRunes(strings.TrimSpace(t.Text), 160))}, recentDirectives...)
		}
	}
	if len(recentDirectives) > 0 {
		sb.WriteString("Recent verbatim instructions:\n")
		for _, d := range recentDirectives {
			fmt.Fprintf(&sb, "- %s\n", d)
		}
	}
	return strings.TrimSpace(sb.String())
}

// BuildPartHandoffHeader formats the [Handoff · part N] first-turn seed injected
// into the fresh underlying session after PushThreadPart.
func BuildPartHandoffHeader(newPartNum int, prevPart SegmentMeta) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "[Handoff · part %d]\n", newPartNum)
	fmt.Fprintf(&sb, "Archived previous segment: part %d (session=%s).\n", prevPart.Part, prevPart.SessionID)
	if s := strings.TrimSpace(prevPart.Summary); s != "" {
		fmt.Fprintf(&sb, "Prior segment summary:\n%s\n", s)
	}
	sb.WriteString("Use read_own_chat(mode=\"query\"|\"browse\") whenever you need verbatim details from archived segments.")
	return sb.String()
}

// PushThreadPart archives the current physical sessionId into Segments, switches
// to a fresh physical sessionId, and preserves the logical address unchanged so
// all in-flight coordination calls seamlessly route to the new Part.
func (r *Roster) PushThreadPart(logicalAddr, summary string, msgCount, tokenEst int) (PartRolloverResult, error) {
	parsed, err := ParseLogicalAddress(logicalAddr)
	if err != nil {
		return PartRolloverResult{}, err
	}
	now := time.Now().UTC()

	r.mu.Lock()
	defer r.mu.Unlock()

	switch parsed.Kind {
	case AddrKindMain, AddrKindForeground:
		bp, ok := r.bots[parsed.BotID]
		if !ok || bp == nil {
			return PartRolloverResult{}, ErrBotNotFound
		}
		oldSess := bp.ActiveSession
		if oldSess == "" {
			oldSess = bp.ID
		}
		partNum := len(bp.Segments) + 1
		seg := SegmentMeta{
			Part:          partNum,
			SessionID:     oldSess,
			Summary:       strings.TrimSpace(summary),
			MessageCount:  msgCount,
			TokenEstimate: tokenEst,
			ArchivedAt:    now,
		}
		bp.Segments = append(bp.Segments, seg)
		newPartNum := partNum + 1
		newSess := fmt.Sprintf("sess-%s-p%d-%d", bp.ID, newPartNum, now.UnixMilli()%100000)
		bp.ActiveSession = newSess
		bp.UpdatedAt = now
		if err := r.saveLocked(); err != nil {
			return PartRolloverResult{}, err
		}
		return PartRolloverResult{
			LogicalAddress:    parsed.Raw,
			ArchivedPart:      seg,
			NewPartNumber:     newPartNum,
			PreviousSessionID: oldSess,
			NewSessionID:      newSess,
			HandoffPrompt:     BuildPartHandoffHeader(newPartNum, seg),
		}, nil

	case AddrKindTask:
		tb, ok := r.taskThreads[parsed.WorkID]
		if !ok || tb.Terminated {
			return PartRolloverResult{}, fmt.Errorf("task thread %q is not active", parsed.Raw)
		}
		oldSess := tb.ActiveSession
		partNum := len(tb.Segments) + 1
		seg := SegmentMeta{
			Part:          partNum,
			SessionID:     oldSess,
			Summary:       strings.TrimSpace(summary),
			MessageCount:  msgCount,
			TokenEstimate: tokenEst,
			ArchivedAt:    now,
		}
		tb.Segments = append(tb.Segments, seg)
		newPartNum := partNum + 1
		newSess := fmt.Sprintf("task-%s-p%d", parsed.WorkID, newPartNum)
		tb.ActiveSession = newSess
		r.taskThreads[parsed.WorkID] = tb
		_ = r.saveLocked()
		return PartRolloverResult{
			LogicalAddress:    parsed.Raw,
			ArchivedPart:      seg,
			NewPartNumber:     newPartNum,
			PreviousSessionID: oldSess,
			NewSessionID:      newSess,
			HandoffPrompt:     BuildPartHandoffHeader(newPartNum, seg),
		}, nil

	case AddrKindRoom:
		key := parsed.RoomID + ":" + parsed.BotID
		tb, ok := r.roomThreads[key]
		if !ok || tb.Terminated {
			return PartRolloverResult{}, fmt.Errorf("room thread %q is not active", parsed.Raw)
		}
		oldSess := tb.ActiveSession
		partNum := len(tb.Segments) + 1
		seg := SegmentMeta{
			Part:          partNum,
			SessionID:     oldSess,
			Summary:       strings.TrimSpace(summary),
			MessageCount:  msgCount,
			TokenEstimate: tokenEst,
			ArchivedAt:    now,
		}
		tb.Segments = append(tb.Segments, seg)
		newPartNum := partNum + 1
		newSess := fmt.Sprintf("room-%s-%s-p%d", parsed.RoomID, parsed.BotID, newPartNum)
		tb.ActiveSession = newSess
		r.roomThreads[key] = tb
		_ = r.saveLocked()
		return PartRolloverResult{
			LogicalAddress:    parsed.Raw,
			ArchivedPart:      seg,
			NewPartNumber:     newPartNum,
			PreviousSessionID: oldSess,
			NewSessionID:      newSess,
			HandoffPrompt:     BuildPartHandoffHeader(newPartNum, seg),
		}, nil
	}

	return PartRolloverResult{}, fmt.Errorf("unsupported logical address %q", logicalAddr)
}

func truncateRunes(s string, maxR int) string {
	rs := []rune(s)
	if len(rs) <= maxR {
		return s
	}
	return string(rs[:maxR]) + "…"
}
