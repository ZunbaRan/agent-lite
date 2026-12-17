package appkit

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"
)

const (
	defaultYieldPollInterval = 25 * time.Millisecond
	defaultMaxYieldWait      = 10 * time.Second
	maxLedgerEntries         = 256
)

// ActionBus executes all human UI clicks, desktop Pin Dock button presses,
// Agent app_control invocations, and control.sock CLI calls through one 5-stage pipeline:
//   1. Permission & Sandbox Gate (BGWorker strictly restricted to RiskReadOnly)
//   2. HITL Confirm Gate (RiskConfirm blocks on ConfirmFunc)
//   3. Foreground Human-Machine Yield Gate (active foreground session waits if hovered or typed < 2s)
//   4. Handler Execution & pbhost Persistence
//   5. Operation Ledger + Undo Registration + State Broadcast + Foreground-Only AgentFX & InlineCardRef
type ActionBus struct {
	c *Container

	mu           sync.Mutex
	nextSeq      uint64
	ledger       []LedgerEntry
	pollInterval time.Duration
	maxYieldWait time.Duration
	nowFn        func() time.Time
}

func newActionBus(c *Container) *ActionBus {
	return &ActionBus{
		c:            c,
		pollInterval: defaultYieldPollInterval,
		maxYieldWait: defaultMaxYieldWait,
		nowFn:        time.Now,
	}
}

// SetYieldTiming configures polling interval and max wait bound for foreground yield (useful in fast tests).
func (b *ActionBus) SetYieldTiming(pollInterval, maxWait time.Duration) {
	b.mu.Lock()
	if pollInterval > 0 {
		b.pollInterval = pollInterval
	}
	if maxWait > 0 {
		b.maxYieldWait = maxWait
	}
	b.mu.Unlock()
}

// SetClock overrides the clock used by ActionBus (defaults to time.Now).
func (b *ActionBus) SetClock(fn func() time.Time) {
	if fn == nil {
		fn = time.Now
	}
	b.mu.Lock()
	b.nowFn = fn
	b.mu.Unlock()
}

func (b *ActionBus) now() time.Time {
	b.mu.Lock()
	fn := b.nowFn
	b.mu.Unlock()
	return fn()
}

// InvokeControl resolves a control URI (e.g. "surface:control:timers:focus-25")
// and dispatches its bound ActionSpec through the 5-stage ActionBus pipeline,
// merging any ControlSpec.DefaultArgs and query parameters (such as ?record=<id>).
func (b *ActionBus) InvokeControl(ctx context.Context, rawControlURI string, args map[string]any) (ActionResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	uri, appID, ctrlID, params, ok := NormalizeControlURI(rawControlURI)
	if !ok {
		return ActionResult{}, fmt.Errorf("%w: invalid control URI %q", ErrControlNotFound, rawControlURI)
	}
	_, ctrl, err := b.c.lookupControl(appID, ctrlID)
	if err != nil {
		return ActionResult{}, err
	}
	if strings.TrimSpace(ctrl.Action) == "" {
		return ActionResult{}, fmt.Errorf("%w: control %s has no bound action", ErrActionNotFound, uri)
	}
	merged := map[string]any{}
	for k, v := range ctrl.DefaultArgs {
		merged[k] = v
	}
	for k, v := range params {
		if _, exists := merged[k]; !exists {
			merged[k] = v
		}
	}
	for k, v := range args {
		merged[k] = v
	}
	inv, _ := b.resolveInvocation(ctx)
	inv.ControlURI = uri
	return b.Dispatch(WithInvocation(ctx, inv), ctrl.Action, merged)
}

// Dispatch executes actionURI ("action://<app_id>/<action_name>") through the 5-stage pipeline.
func (b *ActionBus) Dispatch(ctx context.Context, rawActionURI string, args map[string]any) (ActionResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	appID, actionName, canonicalURI, ok := ResolveActionURI("", rawActionURI)
	if !ok {
		return ActionResult{}, fmt.Errorf("%w: invalid action URI %q", ErrActionNotFound, rawActionURI)
	}
	app, spec, err := b.c.lookupAction(appID, actionName)
	if err != nil {
		return ActionResult{}, err
	}
	risk := NormalizeRisk(spec.Risk, false)

	// Resolve caller invocation scope and foreground status.
	inv, isForeground := b.resolveInvocation(ctx)
	targetControlURI := strings.TrimSpace(inv.ControlURI)
	if targetControlURI != "" {
		if norm, _, _, _, valid := NormalizeControlURI(targetControlURI); valid {
			targetControlURI = norm
		}
	} else {
		// Automatically bind to the primary ControlSpec associated with this action
		// so Agent invocations by actionURI still yield to and ripple the exact button!
		for _, ctrl := range app.Controls {
			if ctrl.Action == canonicalURI {
				targetControlURI = ControlURI(app.ID, ctrl.ID, nil)
				break
			}
		}
	}

	// ---- Step 1: Permission & Sandbox Gate ----
	if inv.IsBGWorker && risk != RiskReadOnly {
		return ActionResult{}, fmt.Errorf("%w: cannot invoke %s (risk=%s)", ErrBGWorkerReadOnly, canonicalURI, risk)
	}

	// ---- Step 2: HITL Confirmation Gate ----
	if risk == RiskConfirm {
		b.c.mu.RLock()
		confirmFn := b.c.confirmFn
		b.c.mu.RUnlock()
		if confirmFn == nil {
			return ActionResult{}, fmt.Errorf("%w: no ConfirmFunc configured for %s", ErrConfirmRejected, canonicalURI)
		}
		approved, cerr := confirmFn(ctx, ConfirmPrompt{
			AppID:      app.ID,
			AppName:    app.Name,
			ActionName: spec.Name,
			ActionURI:  canonicalURI,
			Title:      fmt.Sprintf("%s · %s", app.Name, spec.Name),
			Summary:    spec.Description,
			Args:       maps.Clone(args),
		})
		if cerr != nil {
			return ActionResult{}, cerr
		}
		if !approved {
			return ActionResult{}, fmt.Errorf("%w: %s", ErrConfirmRejected, canonicalURI)
		}
	}

	// ---- Step 3: Foreground Human-Machine Yield Gate ----
	// Strictly scoped to active foreground non-human callers: background workers and
	// non-active sessions NEVER block on foreground hover/typing and NEVER touch focus.
	var yielded bool
	var yieldDur time.Duration
	if isForeground && !inv.IsBGWorker && inv.Principal != "human" && risk != RiskReadOnly {
		b.c.mu.RLock()
		checker := b.c.activityChecker
		b.c.mu.RUnlock()
		if checker != nil {
			b.mu.Lock()
			poll := b.pollInterval
			maxWait := b.maxYieldWait
			b.mu.Unlock()

			waitStart := b.now()
			for checker.ShouldYield(app.ID, targetControlURI, canonicalURI, b.now()) {
				yielded = true
				if b.now().Sub(waitStart) >= maxWait {
					break
				}
				timer := time.NewTimer(poll)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ActionResult{}, ctx.Err()
				case <-timer.C:
				}
			}
			if yielded {
				yieldDur = b.now().Sub(waitStart)
			}
		}
	}

	// ---- Step 4: Execute Handler & pbhost Storage Persistence ----
	if spec.Handler == nil {
		return ActionResult{}, fmt.Errorf("appkit: action %s has nil Handler", canonicalURI)
	}
	execArgs := map[string]any{}
	if args != nil {
		maps.Copy(execArgs, args)
	}
	actCtx := ActionContext{
		Context:             ctx,
		AppID:               app.ID,
		ActionName:          spec.Name,
		ActionURI:           canonicalURI,
		ControlURI:          targetControlURI,
		SessionID:           inv.SessionID,
		Principal:           inv.Principal,
		IsForegroundSession: isForeground,
		IsBGWorker:          inv.IsBGWorker,
		Storage:             b.c.Storage(app.ID),
	}
	res, err := spec.Handler(actCtx, execArgs)
	res.Yielded = yielded
	if yielded {
		res.YieldDurationMs = max(1, yieldDur.Milliseconds())
	}
	if err != nil {
		return res, err
	}
	if !res.OK && (res.Summary != "" || res.Data != nil || res.Undo != nil) {
		res.OK = true
	}

	// ---- Step 5: Ledger Registration, State Broadcast & Foreground-Only FX ----
	ts := b.now()
	if risk != RiskReadOnly || res.Undo != nil {
		b.mu.Lock()
		b.nextSeq++
		entryID := fmt.Sprintf("op-%d", b.nextSeq)
		entry := LedgerEntry{
			ID:         entryID,
			Timestamp:  ts,
			AppID:      app.ID,
			ActionName: spec.Name,
			ActionURI:  canonicalURI,
			ControlURI: targetControlURI,
			SessionID:  inv.SessionID,
			Principal:  inv.Principal,
			Risk:       risk,
			Summary:    res.Summary,
			CanUndo:    res.Undo != nil,
			undoFn:     res.Undo,
		}
		b.ledger = append(b.ledger, entry)
		if len(b.ledger) > maxLedgerEntries {
			b.ledger = b.ledger[len(b.ledger)-maxLedgerEntries:]
		}
		b.mu.Unlock()
		res.LedgerID = entryID
		res.CanUndo = entry.CanUndo
	}

	// Broadcast state change so passive views & Pin Dock snapshots refresh.
	if risk != RiskReadOnly {
		b.c.notifyStateChanged(app.ID)
	}

	// Strictly gate visual pointer/ripple FX & chat inlineCardRef to the active foreground session!
	if isForeground && !inv.IsBGWorker && inv.Principal != "human" {
		b.c.notifyAgentFX(AgentFXEvent{
			AppID:      app.ID,
			ActionName: spec.Name,
			ActionURI:  canonicalURI,
			ControlURI: targetControlURI,
			SessionID:  inv.SessionID,
			Principal:  inv.Principal,
			Verb:       inferActionVerb(spec.Name, risk),
			Summary:    res.Summary,
			Timestamp:  ts,
		})
		if inv.Principal == "agent" && risk != RiskReadOnly {
			surfURI := ""
			if len(app.Surfaces) > 0 {
				surfURI = SurfaceURI(app.ID, app.Surfaces[0].ID, nil)
			}
			b.c.notifyInlineCardRef(InlineCardRefEvent{
				AppID:      app.ID,
				AppName:    app.Name,
				ActionURI:  canonicalURI,
				ControlURI: targetControlURI,
				SurfaceURI: surfURI,
				SessionID:  inv.SessionID,
				Summary:    res.Summary,
			})
		}
	}

	return res, nil
}

func (b *ActionBus) resolveInvocation(ctx context.Context) (inv InvocationMeta, isForeground bool) {
	explicit, hasExplicit := InvocationFromContext(ctx)
	b.c.mu.RLock()
	resolver := b.c.invocationResolver
	activeFn := b.c.activeSessionFn
	b.c.mu.RUnlock()

	if resolver != nil {
		if resolved, ok := resolver(ctx); ok {
			inv = resolved
		}
	}
	if hasExplicit {
		if explicit.SessionID != "" {
			inv.SessionID = explicit.SessionID
		}
		if explicit.Principal != "" {
			inv.Principal = explicit.Principal
		}
		if explicit.IsBGWorker {
			inv.IsBGWorker = true
		}
		if explicit.ControlURI != "" {
			inv.ControlURI = explicit.ControlURI
		}
	}
	if inv.IsBGWorker && inv.Principal == "" {
		inv.Principal = "worker"
	}
	if inv.Principal == "" {
		inv.Principal = "agent"
	}
	if inv.IsBGWorker {
		return inv, false
	}
	if inv.Principal == "human" {
		return inv, true
	}
	if activeFn != nil {
		activeSess := strings.TrimSpace(activeFn())
		if activeSess == "" {
			return inv, false
		}
		return inv, strings.TrimSpace(inv.SessionID) == activeSess
	}
	// Standalone container without a multi-session host treats non-worker calls as foreground.
	return inv, true
}

// Undo rolls back either a specific ledgerID or (when ledgerID == "") the most recent
// reversible operation (optionally scoped to appFilter).
func (b *ActionBus) Undo(ctx context.Context, ledgerID string, appFilter ...string) (LedgerEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	wantID := strings.TrimSpace(ledgerID)
	wantApp := ""
	if len(appFilter) > 0 {
		wantApp = strings.TrimSpace(appFilter[0])
	}

	b.mu.Lock()
	targetIdx := -1
	for i := len(b.ledger) - 1; i >= 0; i-- {
		e := b.ledger[i]
		if wantID != "" {
			if e.ID == wantID {
				targetIdx = i
				break
			}
			continue
		}
		if wantApp != "" && e.AppID != wantApp {
			continue
		}
		if e.CanUndo && !e.Undone && e.undoFn != nil {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		b.mu.Unlock()
		if wantID != "" {
			return LedgerEntry{}, fmt.Errorf("%w: ledger entry %q not found", ErrUndoNotAvailable, wantID)
		}
		return LedgerEntry{}, ErrUndoNotAvailable
	}
	entry := b.ledger[targetIdx]
	if entry.Undone {
		b.mu.Unlock()
		return entry, fmt.Errorf("%w: %s", ErrAlreadyUndone, entry.ID)
	}
	if !entry.CanUndo || entry.undoFn == nil {
		b.mu.Unlock()
		return entry, fmt.Errorf("%w: %s is not reversible", ErrUndoNotAvailable, entry.ID)
	}
	undoFn := entry.undoFn
	b.mu.Unlock()

	if err := undoFn(ctx); err != nil {
		return LedgerEntry{}, err
	}

	b.mu.Lock()
	// Re-locate by ID in case new entries appended while undoFn ran.
	for i := range b.ledger {
		if b.ledger[i].ID == entry.ID {
			b.ledger[i].Undone = true
			entry = b.ledger[i]
			break
		}
	}
	b.mu.Unlock()

	entry.undoFn = nil
	b.c.notifyStateChanged(entry.AppID)
	return entry, nil
}

// Ledger returns a snapshot copy of recorded operations (oldest to newest, without closures).
func (b *ActionBus) Ledger() []LedgerEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]LedgerEntry, len(b.ledger))
	for i, e := range b.ledger {
		e.undoFn = nil
		out[i] = e
	}
	return out
}

func inferActionVerb(actionName string, risk RiskTier) string {
	if risk == RiskReadOnly {
		return "reading"
	}
	lower := strings.ToLower(actionName)
	switch {
	case strings.Contains(lower, "start") || strings.Contains(lower, "focus"):
		return "starting"
	case strings.Contains(lower, "stop") || strings.Contains(lower, "cancel"):
		return "stopping"
	case strings.Contains(lower, "toggle") || strings.Contains(lower, "complete"):
		return "ticking"
	case strings.Contains(lower, "delete") || strings.Contains(lower, "remove"):
		return "deleting"
	case strings.Contains(lower, "add") || strings.Contains(lower, "create"):
		return "adding"
	default:
		return "clicking"
	}
}
