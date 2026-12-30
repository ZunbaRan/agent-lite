package pigo

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"pi-go/pkg/ai"
	"pi-go/pkg/codemode"
	"pi-go/pkg/compaction"
	"pi-go/pkg/session"

	"agentlite/internal/agent"
)

const defaultPreCompactInstructions = "Summarize key ongoing topics, decisions, active project/event slugs, and unfinished tasks concisely."

type preparedCompaction struct {
	sessionFile        string
	cutLeafID          string
	firstKeptEntryID   string
	customInstructions string
	result             *compaction.Result
}

type preCompactionState struct {
	mu           sync.Mutex
	inFlightLeaf string
	inFlightFile string
	inFlightDone chan struct{}
	cancel       context.CancelFunc
	prepared     *preparedCompaction
}

// StartPreCompact asynchronously pre-computes a context compaction summary in
// the background without locking the runtime or stalling user prompts. Once
// ready, the next threshold or manual compaction swaps the summary in <1ms via
// OnSessionBeforeCompact while preserving lossless archive and gap-backstop.
func (b *Backend) StartPreCompact(customInstructions string) bool {
	if b == nil {
		return false
	}
	rt := b.inner.Runtime()
	if rt == nil || b.IsCompacting() {
		return false
	}
	sm := rt.SessionManager()
	if sm == nil || rt.Agent() == nil {
		return false
	}
	leafPtr := sm.LeafID()
	if leafPtr == nil || *leafPtr == "" {
		return false
	}
	cutLeafID := *leafPtr
	sessFile := sm.SessionFile()
	branch := slices.Clone(sm.GetBranch(""))
	if len(branch) == 0 {
		return false
	}
	prep := compaction.PrepareCompaction(branch, compaction.DefaultSettings)
	if prep == nil || prep.FirstKeptEntryID == "" {
		return false
	}

	instr := strings.TrimSpace(customInstructions)

	b.precompact.mu.Lock()
	if b.precompact.inFlightDone != nil && b.precompact.inFlightFile == sessFile && b.precompact.inFlightLeaf == cutLeafID {
		b.precompact.mu.Unlock()
		return false
	}
	if p := b.precompact.prepared; p != nil && p.sessionFile == sessFile &&
		(p.cutLeafID == cutLeafID || p.firstKeptEntryID == prep.FirstKeptEntryID) &&
		(instr == "" || p.customInstructions == instr) {
		b.precompact.mu.Unlock()
		return true
	}
	if b.precompact.cancel != nil {
		b.precompact.cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	doneCh := make(chan struct{})
	b.precompact.inFlightLeaf = cutLeafID
	b.precompact.inFlightFile = sessFile
	b.precompact.inFlightDone = doneCh
	b.precompact.cancel = cancel
	b.precompact.mu.Unlock()

	model := rt.Agent().Model()
	thinking := rt.Agent().ThinkingLevel()
	reg := rt.Registry()
	sessionID := sm.SessionID()

	b.mu.Lock()
	envCopy := make(map[string]string, len(b.cfg.Env))
	for k, v := range b.cfg.Env {
		envCopy[k] = v
	}
	b.mu.Unlock()

	baseStream := b.cfg.StreamFn
	if baseStream == nil && reg != nil {
		baseStream = func(sCtx context.Context, m ai.Model, tx ai.TranscriptContext, sOpts ai.StreamOptions) *ai.EventStream {
			return reg.Stream(sCtx, m, tx, sOpts)
		}
	}
	if baseStream == nil {
		b.precompact.mu.Lock()
		if b.precompact.inFlightDone == doneCh {
			b.precompact.inFlightDone = nil
			b.precompact.cancel = nil
		}
		b.precompact.mu.Unlock()
		close(doneCh)
		cancel()
		return false
	}
	streamFn := b.wrapStreamFn(baseStream)
	apiKey := ""
	if reg != nil && model.API != ai.VirtualModelAPI {
		apiKey = reg.ResolveAPIKey(model.Provider, "", envCopy)
	}

	go func() {
		defer func() {
			b.precompact.mu.Lock()
			if b.precompact.inFlightDone == doneCh {
				b.precompact.inFlightDone = nil
				b.precompact.cancel = nil
			}
			b.precompact.mu.Unlock()
			close(doneCh)
			cancel()
		}()

		res, err := compaction.Compact(ctx, prep, compaction.Options{
			Model:              model,
			StreamFn:           streamFn,
			APIKey:             apiKey,
			Env:                envCopy,
			Thinking:           thinking,
			CustomInstructions: instr,
			SessionID:          sessionID,
		})
		if err != nil || res == nil || strings.TrimSpace(res.Summary) == "" {
			return
		}
		b.precompact.mu.Lock()
		if ctx.Err() == nil {
			b.precompact.prepared = &preparedCompaction{
				sessionFile:        sessFile,
				cutLeafID:          cutLeafID,
				firstKeptEntryID:   res.FirstKeptEntryID,
				customInstructions: instr,
				result:             res,
			}
		}
		b.precompact.mu.Unlock()
	}()
	return true
}

// HasPreparedCompaction reports whether a valid background pre-compaction
// summary is ready for the active session branch.
func (b *Backend) HasPreparedCompaction() bool {
	if b == nil {
		return false
	}
	rt := b.inner.Runtime()
	if rt == nil || rt.SessionManager() == nil {
		return false
	}
	sm := rt.SessionManager()
	b.precompact.mu.Lock()
	p := b.precompact.prepared
	b.precompact.mu.Unlock()
	return isPreparedCompactionValid(sm, p, "")
}

func isPreparedCompactionValid(sm *session.Manager, p *preparedCompaction, customInstructions string) bool {
	if sm == nil || p == nil || p.result == nil || p.firstKeptEntryID == "" {
		return false
	}
	if sm.SessionFile() != p.sessionFile {
		return false
	}
	reqInstr := strings.TrimSpace(customInstructions)
	if reqInstr != "" && p.customInstructions != "" && reqInstr != p.customInstructions {
		return false
	}
	if reqInstr != "" && p.customInstructions == "" && reqInstr != defaultPreCompactInstructions {
		return false
	}
	branch := sm.GetBranch("")
	lastCompactionIdx := -1
	keptIdx := -1
	for i, e := range branch {
		if e.Type == session.EntryTypeCompaction {
			lastCompactionIdx = i
		}
		if e.ID == p.firstKeptEntryID {
			keptIdx = i
		}
	}
	// firstKeptEntryID must still be on the active branch and strictly after any
	// earlier compaction entry (meaning no newer compaction superseded it).
	return keptIdx >= 0 && keptIdx > lastCompactionIdx
}

func (b *Backend) takePreparedCompaction(sm *session.Manager, customInstructions string) *compaction.Result {
	if b == nil || sm == nil {
		return nil
	}
	sessFile := sm.SessionFile()
	b.precompact.mu.Lock()
	waitCh := b.precompact.inFlightDone
	sameFile := b.precompact.inFlightFile == sessFile
	b.precompact.mu.Unlock()

	// If a background pre-compaction for this exact session is already mid-flight,
	// join it briefly instead of firing a duplicate summarization LLM request.
	if waitCh != nil && sameFile {
		select {
		case <-waitCh:
		case <-time.After(25 * time.Second):
		}
	}

	b.precompact.mu.Lock()
	defer b.precompact.mu.Unlock()
	p := b.precompact.prepared
	if !isPreparedCompactionValid(sm, p, customInstructions) {
		return nil
	}
	b.precompact.prepared = nil
	cp := *p.result
	return &cp
}

func (b *Backend) cancelPreCompact() {
	if b == nil {
		return
	}
	b.precompact.mu.Lock()
	cancel := b.precompact.cancel
	b.precompact.cancel = nil
	b.precompact.inFlightDone = nil
	b.precompact.prepared = nil
	b.precompact.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// maybeAutoPreCompact starts background pre-compaction after TurnDone when a
// session on a >=64k context window reaches ~72% of its effective context budget.
func (b *Backend) maybeAutoPreCompact() {
	if b == nil || b.IsCompacting() {
		return
	}
	rt := b.inner.Runtime()
	if rt == nil || rt.IsStreaming() || rt.SessionManager() == nil {
		return
	}
	cw := modelContextWindow(rt)
	if cw < 64_000 {
		return
	}
	effectiveLimit := cw - compaction.DefaultSettings.ReserveTokens
	if effectiveLimit <= 32_000 {
		return
	}
	triggerAt := (effectiveLimit * 72) / 100
	sm := rt.SessionManager()
	est := compaction.EstimateProjectedContextTokens(sm.BuildProjection(), sm.GetBranch(""))
	if est.Tokens < triggerAt {
		return
	}
	b.StartPreCompact(defaultPreCompactInstructions)
}

// inspectAndRepairSessionTail detects dangling unanswered tool calls or an
// interrupted user prompt on the active session branch, appends synthetic
// interrupted toolResult entries when needed so provider tool_use -> tool_result
// pairing never breaks, and records InterruptedTurn metadata for Desktop/Server UX.
func (b *Backend) inspectAndRepairSessionTail() {
	if b == nil {
		return
	}
	rt := b.inner.Runtime()
	if rt == nil || rt.SessionManager() == nil {
		b.clearInterruptedTurn()
		return
	}
	sm := rt.SessionManager()
	tail := sm.InspectUnfinishedTail()
	var info agent.InterruptedTurn
	if len(tail.MissingToolCalls) > 0 {
		names := make([]string, 0, len(tail.MissingToolCalls))
		for _, tc := range tail.MissingToolCalls {
			if tc.Name != "" {
				names = append(names, strings.TrimPrefix(tc.Name, "mcp__lite__"))
			}
		}
		if repaired, err := sm.RepairInterruptedToolCalls(""); err == nil && len(repaired) > 0 {
			if rt.Agent() != nil {
				rt.Agent().ReplaceMessages(sm.BuildContext().Messages)
			}
			b.invalidateStats()
		}
		info.RepairedToolCalls = names
	} else if tail.EndsWithUnansweredUser {
		clean := stripInternalDirectives(tail.LastUserText)
		if clean != "" {
			info.UnansweredUser = true
			info.LastUserText = clean
		}
	}

	b.interruptedMu.Lock()
	b.interruptedTurn = info
	b.interruptedMu.Unlock()
}

func (b *Backend) clearInterruptedTurn() {
	if b == nil {
		return
	}
	b.interruptedMu.Lock()
	b.interruptedTurn = agent.InterruptedTurn{}
	b.interruptedMu.Unlock()
}

// ConsumeInterruptedTurn atomically returns and clears any interrupted-turn
// recovery info detected when opening or switching to the active session.
func (b *Backend) ConsumeInterruptedTurn() (agent.InterruptedTurn, bool) {
	if b == nil {
		return agent.InterruptedTurn{}, false
	}
	b.interruptedMu.Lock()
	info := b.interruptedTurn
	b.interruptedTurn = agent.InterruptedTurn{}
	b.interruptedMu.Unlock()
	if !info.Interrupted() {
		return agent.InterruptedTurn{}, false
	}
	return info, true
}

// ContinueInterruptedTurn resumes an interrupted session branch from its
// repaired toolResult or unanswered user prompt without adding a duplicate user turn.
func (b *Backend) ContinueInterruptedTurn() error {
	b.clearInterruptedTurn()
	return b.inner.Continue()
}

// ExtractDetailSubjectFiles extracts deduplicated file paths from structured
// tool execution Details (such as codemode CallRecord.Subject{"path": ...}).
func ExtractDetailSubjectFiles(details any) []string {
	if details == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	addPath := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	scanSubjectMap := func(m map[string]any) {
		for _, k := range []string{"path", "file_path", "file"} {
			if s, ok := m[k].(string); ok {
				addPath(s)
			}
		}
	}

	dm, ok := details.(map[string]any)
	if !ok {
		raw, err := json.Marshal(details)
		if err != nil || json.Unmarshal(raw, &dm) != nil {
			return nil
		}
	}
	switch calls := dm["calls"].(type) {
	case []codemode.CallRecord:
		for _, c := range calls {
			if len(c.Subject) > 0 {
				scanSubjectMap(c.Subject)
			}
		}
	case []any:
		for _, item := range calls {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if sub, ok := cm["subject"].(map[string]any); ok {
				scanSubjectMap(sub)
			}
		}
	default:
		if dm["calls"] != nil {
			if raw, err := json.Marshal(dm["calls"]); err == nil {
				var recs []codemode.CallRecord
				if json.Unmarshal(raw, &recs) == nil {
					for _, c := range recs {
						if len(c.Subject) > 0 {
							scanSubjectMap(c.Subject)
						}
					}
				}
			}
		}
	}
	if sub, ok := dm["subject"].(map[string]any); ok {
		scanSubjectMap(sub)
	}
	return out
}
