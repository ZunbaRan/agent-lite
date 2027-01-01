package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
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
// By default, enforcement applies ONLY to unattended/scheduled runs or sessions
// that explicitly configured a budget via SetSessionTurnBudget / ConfigureTurnBudget.
type TurnBudgetGuard struct {
	SessionID       string `json:"session_id"`
	BudgetLimit     int    `json:"budget_limit"`
	UsedSteps       int    `json:"used_steps"`
	FinalTurnHit    bool   `json:"final_turn_hit"`
	LastBlockedTool string `json:"last_blocked_tool,omitempty"`
	Explicit        bool   `json:"explicit,omitempty"`
	Enforced        bool   `json:"enforced,omitempty"`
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
	mu            sync.Mutex
	sessions      map[string]*TakeoverSession
	budgets       map[string]*TurnBudgetGuard
	ledgers       map[string]*PartialDeliveryLedger
	noteBufs      map[string]*string
	pendingRetry  map[string]bool
	lastParsedMsg map[string]int
}

var (
	takeoverExts sync.Map // *Shell -> *takeoverState
	takeoverSeq  atomic.Uint64

	rePartialFence       = regexp.MustCompile("(?is)```\\s*partial[_-]delivery\\s*\\r?\\n([\\s\\S]*?)\\r?\\n```")
	reChecklistItem      = regexp.MustCompile(`^\s*[-*]\s*\[([xX !✓✔×-])\]\s*(.+)$`)
	reBracketItemID      = regexp.MustCompile(`^\[([A-Za-z0-9._-]+)\]\s*(.+)$`)
	reParenStatus        = regexp.MustCompile(`^(.*?)\s*\((done|completed|missing|blocked|denied|error)\)\s*(?:[—–:-]\s*(.*))?$`)
)

func takeoverExt(s *Shell) *takeoverState {
	if s == nil {
		return &takeoverState{
			sessions:      map[string]*TakeoverSession{},
			budgets:       map[string]*TurnBudgetGuard{},
			ledgers:       map[string]*PartialDeliveryLedger{},
			noteBufs:      map[string]*string{},
			pendingRetry:  map[string]bool{},
			lastParsedMsg: map[string]int{},
		}
	}
	if v, ok := takeoverExts.Load(s); ok {
		return v.(*takeoverState)
	}
	st := &takeoverState{
		sessions:      map[string]*TakeoverSession{},
		budgets:       map[string]*TurnBudgetGuard{},
		ledgers:       map[string]*PartialDeliveryLedger{},
		noteBufs:      map[string]*string{},
		pendingRetry:  map[string]bool{},
		lastParsedMsg: map[string]int{},
	}
	actual, _ := takeoverExts.LoadOrStore(s, st)
	return actual.(*takeoverState)
}

func (s *Shell) cleanupTakeoverState() {
	if s == nil {
		return
	}
	takeoverExts.Delete(s)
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
	if existing := st.sessions[sid]; existing != nil && existing.Active {
		existingID := existing.ID
		st.mu.Unlock()
		return TakeoverResult{}, fmt.Errorf("a human take-over (%s) is already active for session %s; finish or skip it before requesting another", existingID, sid)
	}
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
			ts.Dismissed = true
			ts.Result = &TakeoverResult{
				Completed:    false,
				Skipped:      true,
				HandbackNote: "takeover timed out or cancelled",
				ResumedAt:    time.Now(),
			}
			delete(st.noteBufs, ts.ID)
		}
		st.mu.Unlock()
		s.onMain(func() {
			delete(s.strSigs, "to-note-"+ts.ID)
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

// CompleteTakeover unblocks the specific takeoverID with Completed=true.
func (s *Shell) CompleteTakeover(sessionID, takeoverID, handbackNote string) bool {
	return s.completeHumanTakeoverByID(sessionID, takeoverID, handbackNote, false)
}

// SkipTakeover unblocks the specific takeoverID with Skipped=true.
func (s *Shell) SkipTakeover(sessionID, takeoverID, handbackNote string) bool {
	return s.completeHumanTakeoverByID(sessionID, takeoverID, handbackNote, true)
}

// CompleteHumanTakeover unblocks RequestHumanTakeover with either Completed=true
// (handback) or Skipped=true (skip step), carrying the optional handback note.
func (s *Shell) CompleteHumanTakeover(sessionID, handbackNote string, skipped bool) bool {
	return s.completeHumanTakeoverByID(sessionID, "", handbackNote, skipped)
}

func (s *Shell) completeHumanTakeoverByID(sessionID, takeoverID, handbackNote string, skipped bool) bool {
	if s == nil {
		return false
	}
	sid := s.resolveTakeoverSessID(sessionID)
	tid := strings.TrimSpace(takeoverID)
	st := takeoverExt(s)
	st.mu.Lock()
	ts := st.sessions[sid]
	if ts == nil || !ts.Active || (tid != "" && ts.ID != tid) {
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
	tsID := ts.ID
	delete(st.noteBufs, tsID)
	st.mu.Unlock()

	s.onMainNoInv(func() {
		delete(s.strSigs, "to-note-"+tsID)
	})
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
		delete(st.noteBufs, ts.ID)
	}
	st.mu.Unlock()
	s.invalidate()
}

// ==================== 2. LAST-TURN GRACEFUL PARTIAL DELIVERY GUARD (2-031) ====================

func (s *Shell) isUnattendedBudgetSession(sid string) bool {
	if s == nil {
		return false
	}
	if strings.HasPrefix(sid, "cron-") || strings.HasPrefix(sid, "bot-") {
		return true
	}
	if s.SessionKind(sid) == "bot" || s.SessionRuntimeProfile(sid) == "bot" {
		return true
	}
	sp := spendExt(s)
	sp.mu.Lock()
	_, active := sp.baselines[normalizeSessID(sid)]
	sp.mu.Unlock()
	return active
}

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

// ConfigureTurnBudget configures an explicit per-turn tool-loop step cap for sessionID.
func (s *Shell) ConfigureTurnBudget(sessionID string, limit int) {
	s.SetSessionTurnBudget(sessionID, limit)
}

// SetSessionTurnBudget configures the per-turn tool-loop step cap for sessionID
// and enables turn-budget enforcement for that session. Passing limit < 0
// disables explicit enforcement for interactive sessions.
func (s *Shell) SetSessionTurnBudget(sessionID string, limit int) {
	if s == nil {
		return
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	g := s.ensureTurnBudgetLocked(st, sid)
	if limit < 0 {
		g.Explicit = false
		g.Enforced = false
		g.BudgetLimit = DefaultTurnBudgetLimit
		st.mu.Unlock()
		return
	}
	if limit == 0 {
		limit = DefaultTurnBudgetLimit
	}
	g.BudgetLimit = limit
	g.Explicit = true
	g.Enforced = true
	st.mu.Unlock()
}

// ResetTurnBudget processes any structured partial-delivery output emitted by
// the finishing turn (or missing-only retry merge) and then clears step counts
// on TurnDone / new turn start while keeping BudgetLimit and Explicit config.
func (s *Shell) ResetTurnBudget(sessionID string) {
	if s == nil {
		return
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	finalTurnHit := false
	if g := st.budgets[sid]; g != nil {
		finalTurnHit = g.FinalTurnHit
		g.UsedSteps = 0
		g.FinalTurnHit = false
		g.LastBlockedTool = ""
	}
	st.mu.Unlock()

	msgID, replyText := s.latestTurnReplyForSession(sid)
	if strings.TrimSpace(replyText) != "" {
		s.ObserveTurnDonePartialDelivery(sid, replyText, msgID, finalTurnHit)
	}
}

// TurnBudgetStatus returns a snapshot of sessionID's turn budget guard.
func (s *Shell) TurnBudgetStatus(sessionID string) TurnBudgetGuard {
	if s == nil {
		return TurnBudgetGuard{BudgetLimit: DefaultTurnBudgetLimit}
	}
	sid := s.resolveTakeoverSessID(sessionID)
	unattended := s.isUnattendedBudgetSession(sid)
	st := takeoverExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	cp := *s.ensureTurnBudgetLocked(st, sid)
	cp.Enforced = cp.Explicit || unattended
	return cp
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
// guard inside BeforeToolCall ONLY for unattended/scheduled runs or sessions
// that explicitly configured a turn budget via ConfigureTurnBudget /
// SetSessionTurnBudget. Normal interactive Chat and Workbench sessions are never
// throttled. Once tool-loop step reaches BudgetLimit - 1, exploration tools are
// blocked with FinalTurnSynthesisDirective, while delivery/synthesis tools remain allowed.
func (s *Shell) CheckTurnBudgetBeforeToolCall(sessionID, toolName string, _ map[string]any) (bool, string) {
	if s == nil {
		return false, ""
	}
	sid := s.resolveTakeoverSessID(sessionID)
	unattended := s.isUnattendedBudgetSession(sid)
	st := takeoverExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()

	g := st.budgets[sid]
	if (g == nil || !g.Explicit) && !unattended {
		return false, ""
	}
	g = s.ensureTurnBudgetLocked(st, sid)
	g.Enforced = true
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
	byLabel := map[string]int{}
	for i := range l.Items {
		byID[l.Items[i].ID] = i
		if normLbl := strings.ToLower(strings.TrimSpace(l.Items[i].Label)); normLbl != "" {
			byLabel[normLbl] = i
		}
	}
	for _, u := range updates {
		idx, ok := byID[u.ID]
		if !ok && strings.TrimSpace(u.Label) != "" {
			idx, ok = byLabel[strings.ToLower(strings.TrimSpace(u.Label))]
		}
		if !ok {
			if strings.TrimSpace(u.ID) == "" {
				u.ID = fmt.Sprintf("item-%d", len(l.Items)+1)
			}
			u.Status = normalizePartialStatus(u.Status)
			l.Items = append(l.Items, u)
			byID[u.ID] = len(l.Items) - 1
			if normLbl := strings.ToLower(strings.TrimSpace(u.Label)); normLbl != "" {
				byLabel[normLbl] = len(l.Items) - 1
			}
			updatedIDs = append(updatedIDs, u.ID)
			continue
		}
		if l.Items[idx].ManualLocked {
			skippedLockedIDs = append(skippedLockedIDs, l.Items[idx].ID)
			continue
		}
		l.Items[idx].Value = u.Value
		l.Items[idx].Status = normalizePartialStatus(u.Status)
		l.Items[idx].Reason = u.Reason
		updatedIDs = append(updatedIDs, l.Items[idx].ID)
	}
	l.Dismissed = false
	l.UpdatedAt = time.Now()
	st.mu.Unlock()
	s.invalidate()
	return updatedIDs, skippedLockedIDs
}

// ParsePartialDeliveryOutput extracts structured partial-delivery items from a
// turn's reply text. A fenced ```partial_delivery JSON block is always parsed;
// Markdown checklists are parsed when allowChecklist is true (after the
// last-turn budget guard fired or a missing-only retry turn completed).
func ParsePartialDeliveryOutput(reply string, allowChecklist bool) (PartialDeliveryLedger, bool) {
	text := strings.TrimSpace(reply)
	if text == "" {
		return PartialDeliveryLedger{}, false
	}
	if m := rePartialFence.FindStringSubmatch(text); len(m) >= 2 {
		var parsed PartialDeliveryLedger
		if err := json.Unmarshal([]byte(strings.TrimSpace(m[1])), &parsed); err == nil && len(parsed.Items) > 0 {
			for i := range parsed.Items {
				parsed.Items[i].Status = normalizePartialStatus(parsed.Items[i].Status)
				if strings.TrimSpace(parsed.Items[i].ID) == "" {
					parsed.Items[i].ID = fmt.Sprintf("item-%d", i+1)
				}
			}
			return parsed, true
		}
	}
	if !allowChecklist {
		return PartialDeliveryLedger{}, false
	}
	var items []PartialItem
	sectionStatus := ""
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		low := strings.ToLower(line)
		if strings.HasPrefix(line, "#") || strings.HasSuffix(line, ":") || strings.HasSuffix(line, "：") {
			switch {
			case strings.Contains(low, "blocked") || strings.Contains(line, "受阻"):
				sectionStatus = "blocked"
			case strings.Contains(low, "missing") || strings.Contains(low, "incomplete") || strings.Contains(line, "缺项") || strings.Contains(line, "未完成"):
				sectionStatus = "missing"
			case strings.Contains(low, "completed") || strings.Contains(low, "done") || strings.Contains(line, "已完成"):
				sectionStatus = "done"
			}
			continue
		}
		if cm := reChecklistItem.FindStringSubmatch(line); len(cm) == 3 {
			mark := strings.ToLower(strings.TrimSpace(cm[1]))
			body := strings.TrimSpace(cm[2])
			status := "missing"
			switch mark {
			case "x", "✓", "✔":
				status = "done"
			case "!", "×":
				status = "blocked"
			}
			items = append(items, parsePartialChecklistBody(body, status, len(items)+1))
			continue
		}
		if sectionStatus != "" && (strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ")) {
			body := strings.TrimSpace(line[2:])
			if body != "" {
				items = append(items, parsePartialChecklistBody(body, sectionStatus, len(items)+1))
			}
		}
	}
	if len(items) == 0 {
		return PartialDeliveryLedger{}, false
	}
	return PartialDeliveryLedger{Items: items}, true
}

func parsePartialChecklistBody(body, defaultStatus string, seq int) PartialItem {
	it := PartialItem{
		ID:     fmt.Sprintf("item-%d", seq),
		Status: normalizePartialStatus(defaultStatus),
	}
	rest := strings.TrimSpace(body)
	if bm := reBracketItemID.FindStringSubmatch(rest); len(bm) == 3 {
		it.ID = strings.TrimSpace(bm[1])
		rest = strings.TrimSpace(bm[2])
	}
	if pm := reParenStatus.FindStringSubmatch(rest); len(pm) >= 3 {
		rest = strings.TrimSpace(pm[1])
		it.Status = normalizePartialStatus(pm[2])
		if len(pm) >= 4 && strings.TrimSpace(pm[3]) != "" {
			if it.Status == "done" {
				it.Value = strings.TrimSpace(pm[3])
			} else {
				it.Reason = strings.TrimSpace(pm[3])
			}
		}
	}
	for _, sep := range []string{" — ", " – ", " = ", ": ", "：", "="} {
		if k, v, ok := strings.Cut(rest, sep); ok {
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if k != "" {
				it.Label = k
				if it.Status == "done" {
					if it.Value == "" {
						it.Value = v
					}
				} else if it.Reason == "" {
					it.Reason = v
				}
				return it
			}
		}
	}
	it.Label = rest
	return it
}

func (s *Shell) latestTurnReplyForSession(sid string) (int, string) {
	if s == nil {
		return 0, ""
	}
	var msgs []*message
	if sid == s.activeSessID() {
		msgs = s.chat.msgs
	} else if cst := s.sess.cache[sid]; cst != nil {
		msgs = cst.msgs
	}
	if len(msgs) == 0 {
		return 0, ""
	}
	var fallbackID int
	var fallbackText string
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m == nil {
			continue
		}
		if m.role == roleUser {
			break
		}
		if m.role == roleAgent && strings.TrimSpace(m.text) != "" {
			if !m.provisional {
				return m.id, m.text
			}
			if fallbackText == "" {
				fallbackID, fallbackText = m.id, m.text
			}
		}
	}
	return fallbackID, fallbackText
}

// ObserveTurnDonePartialDelivery connects real TurnDone outputs into the
// partial delivery ledger and automatic missing-only retry merge pipeline.
func (s *Shell) ObserveTurnDonePartialDelivery(sessionID, replyText string, msgID int, finalTurnHit bool) bool {
	if s == nil || strings.TrimSpace(replyText) == "" {
		return false
	}
	sid := s.resolveTakeoverSessID(sessionID)
	st := takeoverExt(s)
	st.mu.Lock()
	if msgID > 0 && st.lastParsedMsg[sid] == msgID {
		st.mu.Unlock()
		return false
	}
	pendingRetry := st.pendingRetry[sid]
	hasExistingLedger := st.ledgers[sid] != nil
	st.mu.Unlock()

	parsed, ok := ParsePartialDeliveryOutput(replyText, finalTurnHit || pendingRetry)
	if !ok || len(parsed.Items) == 0 {
		if pendingRetry {
			st.mu.Lock()
			delete(st.pendingRetry, sid)
			st.mu.Unlock()
		}
		return false
	}

	st.mu.Lock()
	if msgID > 0 {
		st.lastParsedMsg[sid] = msgID
	}
	delete(st.pendingRetry, sid)
	st.mu.Unlock()

	if pendingRetry && hasExistingLedger {
		s.MergePartialDeliveryRetryResult(sid, parsed.Items)
		return true
	}
	s.SetPartialDeliveryLedger(sid, parsed)
	return true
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
	sb.WriteString("\n\n")
	sb.WriteString(s.tr("完成后请附一个 ```partial_delivery JSON 代码块（沿用上方条目 id）以便自动合并结果。", "Return a ```partial_delivery JSON block preserving the item IDs above so results merge automatically."))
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
	st := takeoverExt(s)
	st.mu.Lock()
	st.pendingRetry[sid] = true
	st.mu.Unlock()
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
				s.SkipTakeover(sid, ts.ID, *notePtr)
			})
			if !ts.TakingOver {
				s.consoleTintedBtn("to-begin-"+ts.ID, s.tr("接管操作", "Take Over"), func() {
					s.BeginHumanTakeover(sid)
				})
			}
			s.consolePrimaryBtn("to-handback-"+ts.ID, s.tr("我已完成，交还给 Agent 继续", "Done, Hand Back to Agent"), func() {
				s.CompleteTakeover(sid, ts.ID, *notePtr)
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
