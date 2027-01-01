package shell

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/control"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

// ==================== FEATURE #16: LIVE HUMAN TAKE-OVER + LAST-TURN PARTIAL DELIVERY & MISSING-ONLY RETRY ====================
//
// Three cohesive long-task control primitives stored in per-*Shell sync.Map (`takeoverExt(s)`):
//   1. Live Human Take-Over (`1-021 Manus Take over`): async `RequestHumanTakeover`
//      pauses cleanly, alerts via `surfaceHITL`, lets the user take over the step
//      manually, attach an optional handback note, and click Handback or Skip.
//   2. Last-Turn Graceful Partial Delivery Guard (`2-031 Browser Use`): tracks
//      tool-loop steps against BudgetLimit (default 45) and blocks exploration tools
//      on turn `N-1` with a structured final-turn synthesis directive.
//   3. Partial Delivery Ledger & Missing-Only Retry (`3-096 石头科技`): tracks
//      completed vs missing/blocked batch items, locks any user-edited items
//      (`ManualLocked = true`), and offers one-click missing-only retry that
//      explicitly preserves locked items.

// DefaultTurnBudgetLimit mirrors control.DefaultUnattendedMaxTurns (45).
const DefaultTurnBudgetLimit = control.DefaultUnattendedMaxTurns

// FinalTurnSynthesisDirective is returned by BeforeToolCall on step BudgetLimit-1
// when the model attempts another exploration tool call instead of delivering.
const FinalTurnSynthesisDirective = "FINAL TURN BUDGET REACHED: Stop searching immediately. Synthesize and deliver all completed results gathered so far, and explicitly list any remaining incomplete/blocked items in a missing-items summary."

// TakeoverRequest describes an agent request for temporary human take-over.
type TakeoverRequest struct {
	SessionID    string `json:"session_id,omitempty"`
	Reason       string `json:"reason"`
	TargetURL    string `json:"target_url,omitempty"`
	AppName      string `json:"app_name,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

// TakeoverResult is returned to the waiting agent once the user finishes or skips.
type TakeoverResult struct {
	Completed    bool      `json:"completed"`
	Skipped      bool      `json:"skipped,omitempty"`
	HandbackNote string    `json:"handback_note,omitempty"`
	ResumedAt    time.Time `json:"resumed_at"`
}

// TakeoverSession represents one live or recently settled human take-over step.
type TakeoverSession struct {
	ID           string          `json:"id"`
	SessionID    string          `json:"session_id"`
	Reason       string          `json:"reason"`
	TargetURL    string          `json:"target_url,omitempty"`
	AppName      string          `json:"app_name,omitempty"`
	Instructions string          `json:"instructions,omitempty"`
	Active       bool            `json:"active"`
	TakingOver   bool            `json:"taking_over,omitempty"`
	Dismissed    bool            `json:"dismissed,omitempty"`
	StartedAt    time.Time       `json:"started_at"`
	HandbackNote string          `json:"handback_note,omitempty"`
	Result       *TakeoverResult `json:"result,omitempty"`
	resultCh     chan TakeoverResult
	hook         *traceEvent
}

// TurnBudgetGuard tracks per-turn tool-loop steps against BudgetLimit.
type TurnBudgetGuard struct {
	SessionID       string `json:"session_id"`
	BudgetLimit     int    `json:"budget_limit"`
	UsedSteps       int    `json:"used_steps"`
	FinalTurnHit    bool   `json:"final_turn_hit"`
	LastBlockedTool string `json:"last_blocked_tool,omitempty"`
}

// PartialItem represents one row in a partial batch delivery ledger.
type PartialItem struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	Value        string `json:"value,omitempty"`
	Status       string `json:"status"` // "done" | "missing" | "blocked"
	Reason       string `json:"reason,omitempty"`
	ManualLocked bool   `json:"manual_locked,omitempty"`
}

// PartialDeliveryLedger tracks completed vs missing/blocked items for a session.
type PartialDeliveryLedger struct {
	ID        string        `json:"id"`
	SessionID string        `json:"session_id"`
	Title     string        `json:"title"`
	Items     []PartialItem `json:"items"`
	UpdatedAt time.Time     `json:"updated_at"`
	Dismissed bool          `json:"dismissed,omitempty"`
}

type takeoverState struct {
	mu       sync.Mutex
	sessions map[string]*TakeoverSession
	budgets  map[string]*TurnBudgetGuard
	ledgers  map[string]*PartialDeliveryLedger
	noteBufs map[string]*string
}

var (
	takeoverExts sync.Map // *Shell -> *takeoverState
	takeoverSeq  atomic.Uint64
)

func takeoverExt(s *Shell) *takeoverState {
	if s == nil {
		return &takeoverState{
			sessions: map[string]*TakeoverSession{},
			budgets:  map[string]*TurnBudgetGuard{},
			ledgers:  map[string]*PartialDeliveryLedger{},
			noteBufs: map[string]*string{},
		}
	}
	if v, ok := takeoverExts.Load(s); ok {
		return v.(*takeoverState)
	}
	st := &takeoverState{
		sessions: map[string]*TakeoverSession{},
		budgets:  map[string]*TurnBudgetGuard{},
		ledgers:  map[string]*PartialDeliveryLedger{},
		noteBufs: map[string]*string{},
	}
	actual, _ := takeoverExts.LoadOrStore(s, st)
	return actual.(*takeoverState)
}

func (s *Shell) resolveTakeoverSessID(sessionID string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" && s != nil {
		sid = strings.TrimSpace(s.activeSessID())
	}
	if sid == "" {
		sid = mainSessionID
	}
	return sid
}

func cloneTakeoverSession(ts *TakeoverSession) TakeoverSession {
	if ts == nil {
		return TakeoverSession{}
	}
	cp := *ts
	cp.resultCh = nil
	cp.hook = nil
	if ts.Result != nil {
		r := *ts.Result
		cp.Result = &r
	}
	return cp
}

// ==================== 1. LIVE HUMAN TAKE-OVER ====================

// RequestHumanTakeover pauses the calling goroutine until the user manually
// completes the step and hands back control (or skips, or ctx cancels).
func (s *Shell) RequestHumanTakeover(ctx context.Context, req TakeoverRequest) (TakeoverResult, error) {
	if s == nil {
		return TakeoverResult{}, fmt.Errorf("shell is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sid := s.resolveTakeoverSessID(req.SessionID)
	ts := &TakeoverSession{
		ID:           fmt.Sprintf("to-%d", takeoverSeq.Add(1)),
		SessionID:    sid,
		Reason:       strings.TrimSpace(req.Reason),
		TargetURL:    strings.TrimSpace(req.TargetURL),
		AppName:      strings.TrimSpace(req.AppName),
		Instructions: strings.TrimSpace(req.Instructions),
		Active:       true,
		StartedAt:    time.Now(),
		resultCh:     make(chan TakeoverResult, 1),
	}
	if ts.Reason == "" {
		ts.Reason = s.tr("需要人工完成交互操作后继续", "Manual step required before continuing")
	}

	st := takeoverExt(s)
	st.mu.Lock()
	st.sessions[sid] = ts
	emptyNote := ""
	st.noteBufs[ts.ID] = &emptyNote
	st.mu.Unlock()

	s.onMain(func() {
		ts.hook = s.traceHook("human_takeover", stWait, fmt.Sprintf("{\n  \"session\": %q,\n  \"reason\": %q,\n  \"target_url\": %q\n}", sid, ts.Reason, ts.TargetURL))
		body := ts.Instructions
		if body == "" {
			body = ts.TargetURL
		}
		if body == "" {
			body = ts.AppName
		}
		if body == "" {
			body = s.tr("完成后点击「我已完成，交还给 Agent 继续」", "Click handback when ready to resume")
		}
		s.surfaceHITL(hitlNotice{
			ID:        "takeover-" + ts.ID,
			Title:     s.tr("Agent 请求人工接管这一步", "Agent Requested Human Take-Over"),
			Subtitle:  ts.Reason,
			Body:      body,
			Group:     "hitl-takeover",
			SessionID: sid,
			PopLite:   true,
		})
		s.invalidate()
	})

	select {
	case res := <-ts.resultCh:
		return res, nil
	case <-ctx.Done():
		st.mu.Lock()
		if ts.Active {
			ts.Active = false
			ts.TakingOver = false
		}
		st.mu.Unlock()
		s.onMain(func() {
			ts.hook.finish(stErr, "takeover cancelled")
			s.invalidate()
		})
		return TakeoverResult{}, ctx.Err()
	}
}

// RequestTakeoverTool implements mcpserver.TakeoverController.
func (s *Shell) RequestTakeoverTool(ctx context.Context, sessionID string, req mcpserver.TakeoverRequest) (mcpserver.TakeoverResult, error) {
	res, err := s.RequestHumanTakeover(ctx, TakeoverRequest{
		SessionID:    sessionID,
		Reason:       req.Reason,
		TargetURL:    req.TargetURL,
		AppName:      req.AppName,
		Instructions: req.Instructions,
	})
	if err != nil {
		return mcpserver.TakeoverResult{}, err
	}
	return mcpserver.TakeoverResult{
		Completed:    res.Completed,
		Skipped:      res.Skipped,
		HandbackNote: res.HandbackNote,
		ResumedAt:    res.ResumedAt,
	}, nil
}

// ActiveTakeoverSession returns the current (or recently resolved non-dismissed)
// TakeoverSession for sessionID.
func (s *Shell) ActiveTakeoverSession(sessionID string) (TakeoverSession, bool) {
	if s == nil {
		return TakeoverSession{}, false
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	ts := st.sessions[sid]
	if ts == nil || ts.Dismissed {
		return TakeoverSession{}, false
	}
	return cloneTakeoverSession(ts), true
}

// BeginHumanTakeover marks the active take-over session as in human hands and
// opens TargetURL in the OS browser when running with real windows.
func (s *Shell) BeginHumanTakeover(sessionID string) bool {
	if s == nil {
		return false
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	ts := st.sessions[sid]
	if ts == nil || !ts.Active {
		st.mu.Unlock()
		return false
	}
	ts.TakingOver = true
	targetURL := ts.TargetURL
	st.mu.Unlock()

	if targetURL != "" && s.panel != nil {
		_ = openExternalURL(targetURL)
	}
	if s.IsConsoleVisible() {
		s.consoleToast(s.tr("已进入人工接管，操作完成后点击交还给 Agent", "Take-over active — click handback when done"))
	}
	s.invalidate()
	return true
}

// CompleteHumanTakeover unblocks RequestHumanTakeover with either Completed=true
// (handback) or Skipped=true (skip step), carrying the optional handback note.
func (s *Shell) CompleteHumanTakeover(sessionID, handbackNote string, skipped bool) bool {
	if s == nil {
		return false
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	ts := st.sessions[sid]
	if ts == nil || !ts.Active {
		st.mu.Unlock()
		return false
	}
	note := strings.TrimSpace(handbackNote)
	if note == "" {
		if ptr := st.noteBufs[ts.ID]; ptr != nil {
			note = strings.TrimSpace(*ptr)
		}
	}
	ts.Active = false
	ts.TakingOver = false
	ts.HandbackNote = note
	res := TakeoverResult{
		Completed:    !skipped,
		Skipped:      skipped,
		HandbackNote: note,
		ResumedAt:    time.Now(),
	}
	ts.Result = &res
	ch := ts.resultCh
	hook := ts.hook
	st.mu.Unlock()

	if skipped {
		hook.finish(stOK, "skipped by user")
	} else {
		hook.finish(stOK, "handed back by user")
	}
	select {
	case ch <- res:
	default:
	}
	if s.IsConsoleVisible() {
		if skipped {
			s.consoleToast(s.tr("已跳过该步骤并继续执行", "Skipped step — agent resumed"))
		} else {
			s.consoleToast(s.tr("✓ 已交还给 Agent 继续执行", "✓ Handed back to agent"))
		}
	}
	s.invalidate()
	return true
}

// DismissTakeoverReceipt hides a resolved takeover receipt pill.
func (s *Shell) DismissTakeoverReceipt(sessionID string) {
	if s == nil {
		return
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	if ts := st.sessions[sid]; ts != nil && !ts.Active {
		ts.Dismissed = true
	}
	st.mu.Unlock()
	s.invalidate()
}

// ==================== 2. LAST-TURN GRACEFUL PARTIAL DELIVERY GUARD (2-031) ====================

func (s *Shell) ensureTurnBudgetLocked(st *takeoverState, sid string) *TurnBudgetGuard {
	g := st.budgets[sid]
	if g == nil {
		g = &TurnBudgetGuard{
			SessionID:   sid,
			BudgetLimit: DefaultTurnBudgetLimit,
		}
		st.budgets[sid] = g
	}
	if g.BudgetLimit <= 0 {
		g.BudgetLimit = DefaultTurnBudgetLimit
	}
	return g
}

// SetSessionTurnBudget configures the per-turn tool-loop step cap for sessionID.
func (s *Shell) SetSessionTurnBudget(sessionID string, limit int) {
	if s == nil {
		return
	}
	sid := s.resolveTakeoverSessID(sessionID)
	if limit <= 0 {
		limit = DefaultTurnBudgetLimit
	}
	st := takeoverExt(s)
	st.mu.Lock()
	g := s.ensureTurnBudgetLocked(st, sid)
	g.BudgetLimit = limit
	st.mu.Unlock()
}

// ResetTurnBudget clears step counts on TurnDone / new turn start while keeping BudgetLimit.
func (s *Shell) ResetTurnBudget(sessionID string) {
	if s == nil {
		return
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	if g := st.budgets[sid]; g != nil {
		g.UsedSteps = 0
		g.FinalTurnHit = false
		g.LastBlockedTool = ""
	}
	st.mu.Unlock()
}

// TurnBudgetStatus returns a snapshot of sessionID's turn budget guard.
func (s *Shell) TurnBudgetStatus(sessionID string) TurnBudgetGuard {
	if s == nil {
		return TurnBudgetGuard{BudgetLimit: DefaultTurnBudgetLimit}
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return *s.ensureTurnBudgetLocked(st, sid)
}

func isTurnBudgetExplorationTool(toolName string) bool {
	base := normalizedToolName(toolName)
	switch base {
	case "bash", "bg_proc_start", "terminal_exec",
		"web_search", "web_fetch", "fetch", "web_browse",
		"read", "read_file", "view_file", "hashline_read",
		"grep", "search", "find", "glob", "ls", "list_dir",
		"note_search", "subagent", "bg_task_dispatch":
		return true
	}
	if strings.HasPrefix(base, "browser_") || strings.HasPrefix(base, "desktop_") {
		return true
	}
	return strings.Contains(base, "search") || strings.Contains(base, "fetch") || strings.Contains(base, "browse")
}

// CheckTurnBudgetBeforeToolCall enforces the final-turn graceful partial delivery
// guard inside BeforeToolCall. Once tool-loop step reaches BudgetLimit - 1, any
// search/browse/fetch/bash exploration tool is blocked with FinalTurnSynthesisDirective,
// while delivery/synthesis tools (show_card, send_file, write, artifact_manage) remain allowed.
func (s *Shell) CheckTurnBudgetBeforeToolCall(sessionID, toolName string, _ map[string]any) (bool, string) {
	if s == nil {
		return false, ""
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()

	g := s.ensureTurnBudgetLocked(st, sid)
	nextStep := g.UsedSteps + 1
	finalThreshold := g.BudgetLimit - 1
	if finalThreshold < 1 {
		finalThreshold = 1
	}

	if nextStep >= finalThreshold && isTurnBudgetExplorationTool(toolName) {
		g.FinalTurnHit = true
		g.LastBlockedTool = toolName
		return true, FinalTurnSynthesisDirective
	}
	g.UsedSteps = nextStep
	return false, ""
}

// ==================== 3. PARTIAL DELIVERY LEDGER & MISSING-ONLY RETRY (3-096) ====================

func clonePartialLedger(l *PartialDeliveryLedger) PartialDeliveryLedger {
	if l == nil {
		return PartialDeliveryLedger{}
	}
	cp := *l
	cp.Items = slices.Clone(l.Items)
	return cp
}

func normalizePartialStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "done", "completed", "ok":
		return "done"
	case "blocked", "denied", "error":
		return "blocked"
	default:
		return "missing"
	}
}

// SetPartialDeliveryLedger registers or updates a session's partial delivery ledger,
// automatically preserving any existing ManualLocked items when IDs match.
func (s *Shell) SetPartialDeliveryLedger(sessionID string, ledger PartialDeliveryLedger) PartialDeliveryLedger {
	if s == nil {
		return ledger
	}
	sid := s.resolveTakeoverSessID(sessionID)
	if strings.TrimSpace(ledger.ID) == "" {
		ledger.ID = fmt.Sprintf("pdl-%d", takeoverSeq.Add(1))
	}
	ledger.SessionID = sid
	if ledger.UpdatedAt.IsZero() {
		ledger.UpdatedAt = time.Now()
	}
	for i := range ledger.Items {
		if strings.TrimSpace(ledger.Items[i].ID) == "" {
			ledger.Items[i].ID = fmt.Sprintf("item-%d", i+1)
		}
		ledger.Items[i].Status = normalizePartialStatus(ledger.Items[i].Status)
	}

	st := takeoverExt(s)
	st.mu.Lock()
	if prev := st.ledgers[sid]; prev != nil {
		locked := map[string]PartialItem{}
		for _, it := range prev.Items {
			if it.ManualLocked {
				locked[it.ID] = it
			}
		}
		for i := range ledger.Items {
			if prevLocked, ok := locked[ledger.Items[i].ID]; ok {
				ledger.Items[i] = prevLocked
			}
		}
	}
	stored := clonePartialLedger(&ledger)
	st.ledgers[sid] = &stored
	out := clonePartialLedger(&stored)
	st.mu.Unlock()

	s.invalidate()
	return out
}

// GetPartialDeliveryLedger returns the active non-dismissed ledger for sessionID.
func (s *Shell) GetPartialDeliveryLedger(sessionID string) (PartialDeliveryLedger, bool) {
	if s == nil {
		return PartialDeliveryLedger{}, false
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	l := st.ledgers[sid]
	if l == nil || l.Dismissed {
		return PartialDeliveryLedger{}, false
	}
	return clonePartialLedger(l), true
}

// EditPartialDeliveryItem applies a user's manual edit to itemID and permanently
// sets ManualLocked=true so missing-only retries never overwrite the user's work.
func (s *Shell) EditPartialDeliveryItem(sessionID, itemID, newValue string) bool {
	if s == nil {
		return false
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	l := st.ledgers[sid]
	if l == nil {
		st.mu.Unlock()
		return false
	}
	found := false
	for i := range l.Items {
		if l.Items[i].ID == itemID {
			l.Items[i].Value = newValue
			l.Items[i].ManualLocked = true
			if strings.TrimSpace(newValue) != "" {
				l.Items[i].Status = "done"
			}
			l.UpdatedAt = time.Now()
			found = true
			break
		}
	}
	st.mu.Unlock()
	if found {
		s.invalidate()
	}
	return found
}

// MergePartialDeliveryRetryResult merges newly fetched retry results into the
// ledger while strictly skipping any item with ManualLocked=true.
func (s *Shell) MergePartialDeliveryRetryResult(sessionID string, updates []PartialItem) (updatedIDs []string, skippedLockedIDs []string) {
	if s == nil {
		return nil, nil
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	l := st.ledgers[sid]
	if l == nil {
		st.mu.Unlock()
		return nil, nil
	}
	byID := map[string]int{}
	for i := range l.Items {
		byID[l.Items[i].ID] = i
	}
	for _, u := range updates {
		idx, ok := byID[u.ID]
		if !ok {
			u.Status = normalizePartialStatus(u.Status)
			l.Items = append(l.Items, u)
			byID[u.ID] = len(l.Items) - 1
			updatedIDs = append(updatedIDs, u.ID)
			continue
		}
		if l.Items[idx].ManualLocked {
			skippedLockedIDs = append(skippedLockedIDs, u.ID)
			continue
		}
		l.Items[idx].Value = u.Value
		l.Items[idx].Status = normalizePartialStatus(u.Status)
		l.Items[idx].Reason = u.Reason
		updatedIDs = append(updatedIDs, u.ID)
	}
	l.UpdatedAt = time.Now()
	st.mu.Unlock()
	s.invalidate()
	return updatedIDs, skippedLockedIDs
}

// BuildMissingOnlyRetryPrompt constructs a targeted retry prompt covering ONLY
// items with Status != "done" (and never ManualLocked), while explicitly listing
// every ManualLocked item so the agent leaves human edits untouched.
func (s *Shell) BuildMissingOnlyRetryPrompt(sessionID string) (prompt string, missingIDs []string, lockedIDs []string) {
	ledger, ok := s.GetPartialDeliveryLedger(sessionID)
	if !ok {
		return "", nil, nil
	}
	var missingLines []string
	var lockedLines []string
	for _, it := range ledger.Items {
		if it.ManualLocked {
			lockedIDs = append(lockedIDs, it.ID)
			lockedLines = append(lockedLines, fmt.Sprintf("- [%s] %s = %s", it.ID, it.Label, it.Value))
			continue
		}
		if it.Status != "done" {
			missingIDs = append(missingIDs, it.ID)
			line := fmt.Sprintf("- [%s] %s (%s)", it.ID, it.Label, it.Status)
			if strings.TrimSpace(it.Reason) != "" {
				line += " — " + strings.TrimSpace(it.Reason)
			}
			missingLines = append(missingLines, line)
		}
	}
	if len(missingIDs) == 0 {
		return "", nil, lockedIDs
	}

	var sb strings.Builder
	sb.WriteString(s.tr("【仅补跑剩余缺项】请只处理以下尚未完成的条目，不要重复执行已完成项：\n", "[Missing-Only Retry] Retry ONLY the incomplete items below; do NOT redo completed items:\n"))
	sb.WriteString(strings.Join(missingLines, "\n"))
	if len(lockedLines) > 0 {
		sb.WriteString("\n\n")
		sb.WriteString(s.tr("【严禁覆盖人工修改】以下条目已由人工锁定，必须原样保留、不得改写：\n", "[Preserve Manual Edits] The following items are manually locked and MUST remain untouched:\n"))
		sb.WriteString(strings.Join(lockedLines, "\n"))
	}
	return sb.String(), missingIDs, lockedIDs
}

// TriggerMissingOnlyRetry builds and dispatches the missing-only retry prompt.
func (s *Shell) TriggerMissingOnlyRetry(sessionID string) (string, bool) {
	if s == nil {
		return "", false
	}
	sid := s.resolveTakeoverSessID(sessionID)
	prompt, missingIDs, _ := s.BuildMissingOnlyRetryPrompt(sid)
	if len(missingIDs) == 0 || prompt == "" {
		if s.IsConsoleVisible() {
			s.consoleToast(s.tr("当前没有待补跑的缺项", "No remaining missing items to retry"))
		}
		return "", false
	}
	if sid == s.activeSessID() {
		s.dispatchAttachments(prompt, "partial-retry", false, nil, nil, false)
	} else if b := s.backendForSession(sid); b != nil {
		go func() { _ = b.Prompt(prompt) }()
	}
	if s.IsConsoleVisible() {
		s.consoleToast(fmt.Sprintf(s.tr("已发起仅缺项补跑（%d 项）", "Started missing-only retry (%d items)"), len(missingIDs)))
	}
	return prompt, true
}

// DismissPartialDeliveryLedger hides the partial delivery card for sessionID.
func (s *Shell) DismissPartialDeliveryLedger(sessionID string) {
	if s == nil {
		return
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	if l := st.ledgers[sid]; l != nil {
		l.Dismissed = true
	}
	st.mu.Unlock()
	s.invalidate()
}

// ==================== UI CARDS (QUIET-M3E, ZERO IDLE FRAMES) ====================

// renderTakeoverCard renders the live human take-over banner/card in Chat & Workbench.
func (s *Shell) renderTakeoverCard(sessionID string) {
	ts, ok := s.ActiveTakeoverSession(sessionID)
	if !ok {
		return
	}
	accent := s.consoleAccent()
	sid := ts.SessionID

	if !ts.Active && ts.Result != nil {
		statusTxt := s.tr("✓ 已完成人工接管并交还给 Agent", "✓ Handed back to Agent")
		bg, fg := theme.OkBg, theme.OkFg
		if ts.Result.Skipped {
			statusTxt = s.tr("↷ 已跳过人工接管步骤", "↷ Skipped take-over step")
			bg, fg = theme.SurfaceLow, theme.Ink2
		}
		ui.Row().Key("to-done-"+ts.ID).Style(
			style.Width(style.Fill), style.Padding(8, 14), style.Radius(999), style.Gap(8), style.Align(style.Center),
			style.Background(bg), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Text(statusTxt).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg), style.NoShrink(true))
			if ts.Result.HandbackNote != "" {
				ui.Text("· " + ts.Result.HandbackNote).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			} else {
				ui.Spacer()
			}
			iconBtn("to-done-x-"+ts.ID, s.tr("关闭接管回执", "Dismiss"), lucide.X(), iconStyle{
				size: 22, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 12,
			}).OnClick(func() {
				s.DismissTakeoverReceipt(sid)
			})
		})
		return
	}

	st := takeoverExt(s)
	st.mu.Lock()
	notePtr := st.noteBufs[ts.ID]
	if notePtr == nil {
		v := ts.HandbackNote
		notePtr = &v
		st.noteBufs[ts.ID] = notePtr
	}
	st.mu.Unlock()

	ui.Column().Key("to-card-"+ts.ID).Style(
		style.Width(style.Fill), style.Padding(14, 16), style.Radius(14), style.Gap(10),
		style.Background(theme.SurfaceLowest),
		style.BorderWidth(1.5), style.BorderColor(accent.Primary),
	).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(accent.Container)).Children(func() {
				lbl := s.tr("等待接管", "Take-Over")
				if ts.TakingOver {
					lbl = s.tr("人工操作中", "In Control")
				}
				ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(accent.OnContainer))
			})
			ui.Text(s.tr("🧑‍💻 Agent 请求人工接管这一步", "🧑‍💻 Agent Requested Human Take-Over")).Style(
				style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink),
			)
		})

		if ts.Reason != "" {
			ui.Text(ts.Reason).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink))
		}
		if ts.Instructions != "" {
			ui.Text(ts.Instructions).Style(style.FontSize(12), style.TextColor(theme.Ink2))
		}
		if ts.TargetURL != "" || ts.AppName != "" {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				if ts.AppName != "" {
					s.consolePill(s.tr("应用：", "App: ")+ts.AppName, theme.SurfaceLow, theme.Ink2)
				}
				if ts.TargetURL != "" {
					ui.Text(ts.TargetURL).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
					s.consoleQuietBtn("to-open-"+ts.ID, s.tr("打开目标页", "Open Target"), func() {
						if s.panel != nil {
							_ = openExternalURL(ts.TargetURL)
						} else if s.IsConsoleVisible() {
							s.consoleToast(ts.TargetURL)
						}
					})
				}
			})
		}

		// Handback note input (Quiet-M3E consoleInputStyle)
		s.bindInput("to-note-"+ts.ID, notePtr, nil).
			Placeholder(s.tr("可选交接备注（如：已选企业版·年付）", "Optional handback note (e.g. selected Enterprise annual)")).
			Key("to-note-in-" + ts.ID).
			Label(s.tr("交接备注", "Handback note")).
			Style(s.consoleInputStyle(), style.Width(style.Fill))

		ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Align(style.Center), style.Wrap(true)).Children(func() {
			s.consoleQuietBtn("to-skip-"+ts.ID, s.tr("跳过此项继续", "Skip & Continue"), func() {
				s.CompleteHumanTakeover(sid, *notePtr, true)
			})
			if !ts.TakingOver {
				s.consoleTintedBtn("to-begin-"+ts.ID, s.tr("接管操作", "Take Over"), func() {
					s.BeginHumanTakeover(sid)
				})
			}
			s.consolePrimaryBtn("to-handback-"+ts.ID, s.tr("我已完成，交还给 Agent 继续", "Done, Hand Back to Agent"), func() {
				s.CompleteHumanTakeover(sid, *notePtr, false)
			})
		})
	})
}

// renderPartialDeliveryCard renders the "📦 部分完成交付卡（已完成 X/Y · 附缺项清单）"
// card with manual-lock badges and one-click missing-only retry.
func (s *Shell) renderPartialDeliveryCard(sessionID string) {
	ledger, ok := s.GetPartialDeliveryLedger(sessionID)
	if !ok || len(ledger.Items) == 0 {
		return
	}
	sid := ledger.SessionID
	doneCount, missingCount := 0, 0
	for _, it := range ledger.Items {
		if it.Status == "done" {
			doneCount++
		} else {
			missingCount++
		}
	}
	totalCount := len(ledger.Items)
	header := fmt.Sprintf(
		s.tr("📦 部分完成交付卡（已完成 %d/%d · 附缺项清单）", "📦 Partial Delivery (%d/%d Done · Missing Checklist)"),
		doneCount, totalCount,
	)

	ui.Column().Key("pdl-card-"+ledger.ID).Style(
		style.Width(style.Fill), style.Padding(14, 16), style.Radius(14), style.Gap(10),
		style.Background(theme.SurfaceLowest),
		style.BorderWidth(1), style.BorderColor(theme.WaitFg.Alpha(0.45)),
	).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(header).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0))
			iconBtn("pdl-x-"+ledger.ID, s.tr("收起部分交付卡", "Dismiss"), lucide.X(), iconStyle{
				size: 24, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 12,
			}).OnClick(func() {
				s.DismissPartialDeliveryLedger(sid)
			})
		})
		if strings.TrimSpace(ledger.Title) != "" {
			ui.Text(ledger.Title).Style(style.FontSize(12), style.TextColor(theme.Ink2))
		}

		ui.Column().Key("pdl-items-"+ledger.ID).Style(style.Gap(5)).Children(func() {
			for i, it := range ledger.Items {
				badgeTxt := s.tr("已完成", "Done")
				badgeBg, badgeFg := theme.OkBg, theme.OkFg
				switch it.Status {
				case "missing":
					badgeTxt = s.tr("缺项", "Missing")
					badgeBg, badgeFg = theme.WaitBg, theme.WaitFg
				case "blocked":
					badgeTxt = s.tr("受阻", "Blocked")
					badgeBg, badgeFg = theme.ErrBg, theme.TomatoD
				}
				ui.Row().Key(fmt.Sprintf("pdl-it-%s-%d", ledger.ID, i)).Style(
					style.Width(style.Fill), style.Padding(7, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
					style.Background(theme.SurfaceLow),
				).Children(func() {
					ui.Box().Style(style.Padding(2, 7), style.Radius(999), style.Background(badgeBg), style.NoShrink(true)).Children(func() {
						ui.Text(badgeTxt).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(badgeFg))
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
							ui.Text(it.Label).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
							if it.ManualLocked {
								ui.Box().Style(style.Padding(1, 6), style.Radius(999), style.Background(theme.SecContainer)).Children(func() {
									ui.Text(s.tr("🔒 人工已锁定", "🔒 Manual Lock")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(theme.OnSecContainer))
								})
							}
						})
						if it.Value != "" {
							ui.Text(it.Value).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
						} else if it.Reason != "" {
							ui.Text(it.Reason).Style(style.FontSize(11), style.TextColor(theme.Ink3))
						}
					})
				})
			}
		})

		if missingCount > 0 {
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Align(style.Center)).Children(func() {
				s.consolePrimaryBtn("pdl-retry-"+ledger.ID, s.tr("↻ 仅补跑剩余缺项（保留人工修改）", "↻ Retry Missing Only (Keep Manual Edits)"), func() {
					s.TriggerMissingOnlyRetry(sid)
				})
			})
		}
	})
}
