package uikit

import (
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/pkg/appkit"
)

const (
	// TypingYieldWindow is the mandatory human-first cooldown after any keystroke
	// during which foreground Agent actions targeting the control/app must yield.
	TypingYieldWindow = 2 * time.Second

	rippleDuration    = 750 * time.Millisecond
	highlightDuration = 1400 * time.Millisecond
)

// TargetEntry stores the live screen geometry, user interaction state, and
// AgentFX animation timestamps for a single addressable control URI.
type TargetEntry struct {
	ControlURI  string
	AppID       string
	ActionURI   string
	Bounds      map[HostKind]ui.Rect
	Hovered     map[HostKind]bool
	LastTypedAt time.Time

	FXSeq            uint64
	FXStart          time.Time
	FXRippleUntil    time.Time
	FXHighlightUntil time.Time
	FXVerb           string
}

// TargetTracker tracks rendered control rectangles across Board, FloatingCard, and
// PinDock surfaces, records hover & typing timestamps for 2-second ActionBus yield,
// and coordinates synchronized AgentFX ripples on active foreground calls.
type TargetTracker struct {
	mu       sync.RWMutex
	targets  map[string]*TargetEntry
	onFX     func(ev appkit.AgentFXEvent)
}

// NewTargetTracker creates an empty TargetTracker.
func NewTargetTracker() *TargetTracker {
	return &TargetTracker{
		targets: map[string]*TargetEntry{},
	}
}

// SetOnFX registers an optional UI repaint callback invoked whenever TriggerFX fires.
func (t *TargetTracker) SetOnFX(fn func(ev appkit.AgentFXEvent)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.onFX = fn
	t.mu.Unlock()
}

// BindContainer wires this TargetTracker into c as both its UserActivityChecker
// (Step 3 yield gate) and its OnAgentFX listener (Step 5 ripple/pulse).
func (t *TargetTracker) BindContainer(c *appkit.Container) func() {
	if t == nil || c == nil {
		return func() {}
	}
	c.SetActivityChecker(t)
	unsub := c.OnAgentFX(func(ev appkit.AgentFXEvent) {
		t.TriggerFX(ev)
	})
	return func() {
		unsub()
	}
}

func (t *TargetTracker) ensureLocked(controlURI string) *TargetEntry {
	e, ok := t.targets[controlURI]
	if !ok {
		e = &TargetEntry{
			ControlURI: controlURI,
			Bounds:     map[HostKind]ui.Rect{},
			Hovered:    map[HostKind]bool{},
		}
		if appID, _, _, valid := appkit.ParseControlURI(controlURI); valid {
			e.AppID = appID
		}
		t.targets[controlURI] = e
	}
	return e
}

// RegisterTarget records a control's live rendered rectangle on host.
func (t *TargetTracker) RegisterTarget(controlURI, appID, actionURI string, host HostKind, rect ui.Rect) {
	if t == nil {
		return
	}
	uri := canonicalTrackerURI(appID, controlURI)
	if uri == "" {
		return
	}
	if host == "" {
		host = HostBoard
	}
	t.mu.Lock()
	e := t.ensureLocked(uri)
	if appID != "" {
		e.AppID = appID
	}
	if actionURI != "" {
		if _, _, canonAct, ok := appkit.ResolveActionURI(e.AppID, actionURI); ok {
			e.ActionURI = canonAct
		} else {
			e.ActionURI = actionURI
		}
	}
	e.Bounds[host] = rect
	t.mu.Unlock()
}

// SetHovered updates the pointer hover state of controlURI on host.
func (t *TargetTracker) SetHovered(controlURI string, host HostKind, hovered bool) {
	if t == nil {
		return
	}
	uri := canonicalTrackerURI("", controlURI)
	if uri == "" {
		return
	}
	if host == "" {
		host = HostBoard
	}
	t.mu.Lock()
	e := t.ensureLocked(uri)
	if hovered {
		e.Hovered[host] = true
	} else {
		delete(e.Hovered, host)
	}
	t.mu.Unlock()
}

// NotifyUserTyping records a user keystroke at time.Now() on controlURI so
// ActionBus yields for the next 2 seconds.
func (t *TargetTracker) NotifyUserTyping(controlURI string) {
	t.NotifyUserTypingAt(controlURI, time.Now())
}

// NotifyUserTypingAt records a user keystroke at an explicit timestamp.
func (t *TargetTracker) NotifyUserTypingAt(controlURI string, at time.Time) {
	if t == nil {
		return
	}
	uri := canonicalTrackerURI("", controlURI)
	if uri == "" {
		return
	}
	t.mu.Lock()
	e := t.ensureLocked(uri)
	e.LastTypedAt = at
	t.mu.Unlock()
}

// ShouldYield implements appkit.UserActivityChecker.
// Returns true if the target control (or any control bound to actionURI / appID)
// is currently hovered OR received user typing within TypingYieldWindow (2s).
func (t *TargetTracker) ShouldYield(appID, controlURI, actionURI string, now time.Time) bool {
	if t == nil {
		return false
	}
	normCtrl := canonicalTrackerURI(appID, controlURI)
	normAct := strings.TrimSpace(actionURI)
	if normAct != "" {
		if _, _, cAct, ok := appkit.ResolveActionURI(appID, normAct); ok {
			normAct = cAct
		}
	}

	t.mu.RLock()
	defer t.mu.RUnlock()

	isBusy := func(e *TargetEntry) bool {
		if e == nil {
			return false
		}
		for _, h := range e.Hovered {
			if h {
				return true
			}
		}
		if !e.LastTypedAt.IsZero() {
			dt := now.Sub(e.LastTypedAt)
			if dt >= 0 && dt < TypingYieldWindow {
				return true
			}
		}
		return false
	}

	// 1. Exact control match
	if normCtrl != "" {
		if e, ok := t.targets[normCtrl]; ok && isBusy(e) {
			return true
		}
	}
	// 2. Action-bound or same-app typing/hover match
	for _, e := range t.targets {
		if normAct != "" && e.ActionURI == normAct && isBusy(e) {
			return true
		}
		// Any active typing (< 2s) in the same app also yields writes to prevent clobbering forms!
		if appID != "" && e.AppID == appID && !e.LastTypedAt.IsZero() {
			dt := now.Sub(e.LastTypedAt)
			if dt >= 0 && dt < TypingYieldWindow {
				return true
			}
		}
	}
	return false
}

// TriggerFX activates click-ripple and highlight-pulse state on the matching control(s)
// across all mounted hosts (Board, FloatingCard, and PinDock simultaneously).
func (t *TargetTracker) TriggerFX(ev appkit.AgentFXEvent) {
	if t == nil {
		return
	}
	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	normCtrl := canonicalTrackerURI(ev.AppID, ev.ControlURI)
	normAct := strings.TrimSpace(ev.ActionURI)

	t.mu.Lock()
	matched := false
	apply := func(e *TargetEntry) {
		e.FXSeq++
		e.FXStart = ts
		e.FXRippleUntil = ts.Add(rippleDuration)
		e.FXHighlightUntil = ts.Add(highlightDuration)
		e.FXVerb = ev.Verb
		matched = true
	}
	if normCtrl != "" {
		apply(t.ensureLocked(normCtrl))
	}
	if normAct != "" {
		for _, e := range t.targets {
			if e.ActionURI == normAct && e.ControlURI != normCtrl {
				apply(e)
			}
		}
	}
	cb := t.onFX
	t.mu.Unlock()

	if matched && cb != nil {
		cb(ev)
	}
}

// ActiveFX returns the normalized ripple progress [0..1] and highlight alpha [0..1]
// for controlURI at timestamp now. Returns active=false when idle so views request 0 frames.
func (t *TargetTracker) ActiveFX(controlURI string, now time.Time) (rippleProgress float32, highlightAlpha float32, seq uint64, active bool) {
	if t == nil {
		return 0, 0, 0, false
	}
	uri := canonicalTrackerURI("", controlURI)
	t.mu.RLock()
	e, ok := t.targets[uri]
	if !ok || e == nil || e.FXSeq == 0 || now.After(e.FXHighlightUntil) {
		t.mu.RUnlock()
		return 0, 0, 0, false
	}
	start := e.FXStart
	ripUntil := e.FXRippleUntil
	hlUntil := e.FXHighlightUntil
	fxSeq := e.FXSeq
	t.mu.RUnlock()

	if now.Before(start) {
		return 0, 1, fxSeq, true
	}
	if !now.After(ripUntil) {
		total := float64(ripUntil.Sub(start))
		if total > 0 {
			rippleProgress = float32(now.Sub(start)) / float32(total)
		}
	} else {
		rippleProgress = 1
	}
	totalHL := float64(hlUntil.Sub(start))
	if totalHL > 0 {
		rem := float32(hlUntil.Sub(now)) / float32(totalHL)
		if rem > 0 {
			highlightAlpha = min(1, rem*1.25)
		}
	}
	return rippleProgress, highlightAlpha, fxSeq, true
}

// Snapshot returns a copy of the tracked TargetEntry for controlURI.
func (t *TargetTracker) Snapshot(controlURI string) (TargetEntry, bool) {
	if t == nil {
		return TargetEntry{}, false
	}
	uri := canonicalTrackerURI("", controlURI)
	t.mu.RLock()
	defer t.mu.RUnlock()
	e, ok := t.targets[uri]
	if !ok || e == nil {
		return TargetEntry{}, false
	}
	cp := *e
	cp.Bounds = maps.Clone(e.Bounds)
	cp.Hovered = maps.Clone(e.Hovered)
	return cp, true
}

func canonicalTrackerURI(defaultAppID, raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if uri, _, _, _, ok := appkit.NormalizeControlURI(s); ok {
		return uri
	}
	if defaultAppID != "" && !strings.Contains(s, ":") {
		return appkit.ControlURI(defaultAppID, s, nil)
	}
	return s
}
