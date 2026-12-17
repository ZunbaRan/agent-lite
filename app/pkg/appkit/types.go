package appkit

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"agentlite/internal/pbhost"
)

// Standard ActionBus sentinel errors.
var (
	ErrAppNotFound       = errors.New("appkit: app not found")
	ErrActionNotFound    = errors.New("appkit: action not found")
	ErrControlNotFound   = errors.New("appkit: control not found")
	ErrBGWorkerReadOnly  = errors.New("appkit: background worker may only invoke read-only actions")
	ErrConfirmRejected   = errors.New("appkit: action rejected at HITL confirmation gate")
	ErrUndoNotAvailable  = errors.New("appkit: no undoable operation available")
	ErrAlreadyUndone     = errors.New("appkit: operation has already been undone")
	ErrControlNotPinable = errors.New("appkit: control is not detachable")
)

// RiskTier classifies the side-effect & approval policy of an ActionSpec.
type RiskTier string

const (
	RiskReadOnly RiskTier = "read"    // Silent read-only query; allowed for BG workers
	RiskWrite    RiskTier = "write"   // Mutates app state; logged to ledger with optional Undo
	RiskConfirm  RiskTier = "confirm" // Requires explicit HITL confirmation via ConfirmFunc
)

// NormalizeRisk normalizes a raw risk string (defaulting empty to RiskWrite, or
// RiskReadOnly when readOnlyHint is true).
func NormalizeRisk(raw RiskTier, readOnlyHint bool) RiskTier {
	switch raw {
	case RiskReadOnly:
		return RiskReadOnly
	case RiskConfirm:
		return RiskConfirm
	case RiskWrite:
		return RiskWrite
	default:
		if readOnlyHint {
			return RiskReadOnly
		}
		return RiskWrite
	}
}

// AppDescriptor is the unified container contract for built-in apps, declarative
// L2 apps, and .almod v3 developer modules.
type AppDescriptor struct {
	ID          string
	Name        string
	Version     string
	Description string
	Seed        string // V6 HCT Seed (slate|moss|iris|terracotta|ochre|teal|rose)
	Icon        string // Canonical Lucide icon name
	Collections []pbhost.CollectionSpec
	Actions     []ActionSpec
	Controls    []ControlSpec
	Surfaces    []SurfaceViewSpec
	Triggers    []TriggerSpec
	SkillMD     string
}

// ActionSpec declares one callable operation mounted on ActionBus.
type ActionSpec struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	Risk        RiskTier
	ExposeAgent bool
	Handler     func(ctx ActionContext, args map[string]any) (ActionResult, error)
}

// ActionContext is passed into ActionSpec.Handler during ActionBus.Dispatch.
type ActionContext struct {
	context.Context
	AppID               string
	ActionName          string
	ActionURI           string
	ControlURI          string
	SessionID           string
	Principal           string // "human" | "agent" | "cli" | "worker"
	IsForegroundSession bool
	IsBGWorker          bool
	Storage             *AppStorage
}

// ActionResult is the structured outcome of an ActionSpec execution.
type ActionResult struct {
	OK              bool                            `json:"ok"`
	Summary         string                          `json:"summary,omitempty"`
	Data            map[string]any                  `json:"data,omitempty"`
	LedgerID        string                          `json:"ledger_id,omitempty"`
	CanUndo         bool                            `json:"can_undo,omitempty"`
	Yielded         bool                            `json:"yielded,omitempty"`
	YieldDurationMs int64                           `json:"yield_duration_ms,omitempty"`
	Undo            func(ctx context.Context) error `json:"-"`
}

// ControlSpec declares an addressable, optionally tear-out-able native micro-control.
type ControlSpec struct {
	ID             string
	Kind           string // "button" | "toggle" | "field" | "select" | "kpi" | "widget"
	Label          string
	Subtitle       string
	Action         string // action name or action://<app>/<name>
	DefaultArgs    map[string]any
	BindKVKey      string // optional key in <app_id>__kv
	BindCountQuery string // optional "<collection>[?field=val]" live count binding
	Detachable     bool
	CompactSize    [2]int // [width, height] in DIPs (e.g. [220, 72])
	Snapshot       func(ctx context.Context, st *AppStorage, params map[string]string) ControlSnapshot
}

// ControlSnapshot is the zero-UI headless state projection of a ControlSpec.
type ControlSnapshot struct {
	URI         string         `json:"uri"`
	AppID       string         `json:"app_id"`
	ControlID   string         `json:"control_id,omitempty"`
	Kind        string         `json:"kind"` // "button" | "toggle" | "field" | "select" | "kpi" | "widget"
	Label       string         `json:"label"`
	Subtitle    string         `json:"subtitle,omitempty"`
	Value       any            `json:"value,omitempty"`
	Enabled     bool           `json:"enabled"`
	Pinned      bool           `json:"pinned,omitempty"`
	Detachable  bool           `json:"detachable,omitempty"`
	Action      string         `json:"action,omitempty"` // canonical action://<app>/<name>
	Seed        string         `json:"seed,omitempty"`
	CompactSize [2]int         `json:"compact_size,omitempty"`
	Meta        map[string]any `json:"meta,omitempty"`
}

// SurfaceViewSpec declares a full page/card view owned by an AppDescriptor.
type SurfaceViewSpec struct {
	ID              string          `json:"id"`
	Title           string          `json:"title"`
	Subtitle        string          `json:"subtitle,omitempty"`
	Kind            string          `json:"kind,omitempty"` // "native" | "declarative" | "webview"
	Entry           string          `json:"entry,omitempty"`
	Board           bool            `json:"board,omitempty"`
	Detachable      bool            `json:"detachable,omitempty"`
	DefaultW        int             `json:"default_w,omitempty"`
	DefaultH        int             `json:"default_h,omitempty"`
	DeclarativeTree json.RawMessage `json:"declarative_tree,omitempty"`
}

// TriggerSpec declares an event-bus or zero-token check trigger for an AppDescriptor.
type TriggerSpec struct {
	ID        string `json:"id"`
	Event     string `json:"event,omitempty"`
	CheckExpr string `json:"check_expr,omitempty"`
	Action    string `json:"action"`
}

// InvocationMeta carries caller identity & session scope through context.Context.
type InvocationMeta struct {
	SessionID  string
	Principal  string // "human" | "agent" | "cli" | "worker"
	IsBGWorker bool
	ControlURI string // optional control surface URI that initiated or is targeted by this call
}

type invocationCtxKey struct{}

// WithInvocation attaches trusted InvocationMeta to ctx.
func WithInvocation(ctx context.Context, meta InvocationMeta) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, invocationCtxKey{}, meta)
}

// InvocationFromContext retrieves InvocationMeta from ctx, if present.
func InvocationFromContext(ctx context.Context) (InvocationMeta, bool) {
	if ctx == nil {
		return InvocationMeta{}, false
	}
	m, ok := ctx.Value(invocationCtxKey{}).(InvocationMeta)
	return m, ok
}

// ConfirmPrompt describes a RiskConfirm action awaiting HITL approval.
type ConfirmPrompt struct {
	AppID      string
	AppName    string
	ActionName string
	ActionURI  string
	Title      string
	Summary    string
	Args       map[string]any
}

// ConfirmFunc blocks until the user approves or rejects a RiskConfirm prompt.
type ConfirmFunc func(ctx context.Context, prompt ConfirmPrompt) (bool, error)

// UserActivityChecker reports whether the human user is currently hovering over
// or typed within the last 2 seconds into the target control/app surface.
type UserActivityChecker interface {
	ShouldYield(appID, controlURI, actionURI string, now time.Time) bool
}

// UserActivityCheckFunc adapts a function to UserActivityChecker.
type UserActivityCheckFunc func(appID, controlURI, actionURI string, now time.Time) bool

func (f UserActivityCheckFunc) ShouldYield(appID, controlURI, actionURI string, now time.Time) bool {
	if f == nil {
		return false
	}
	return f(appID, controlURI, actionURI, now)
}

// AgentFXEvent is emitted ONLY for the active foreground session when an action completes,
// driving click ripples and highlight pulses on Board, FloatingCard, or PinDock controls.
type AgentFXEvent struct {
	AppID      string    `json:"app_id"`
	ActionName string    `json:"action_name"`
	ActionURI  string    `json:"action_uri"`
	ControlURI string    `json:"control_uri,omitempty"`
	SessionID  string    `json:"session_id,omitempty"`
	Principal  string    `json:"principal,omitempty"`
	Verb       string    `json:"verb,omitempty"`
	Summary    string    `json:"summary,omitempty"`
	Timestamp  time.Time `json:"timestamp"`
}

// InlineCardRefEvent notifies the active foreground chat session about an app/control touch
// so the chat stream can attach or update a clickable inlineCardRef capsule.
type InlineCardRefEvent struct {
	AppID      string `json:"app_id"`
	AppName    string `json:"app_name"`
	ActionURI  string `json:"action_uri"`
	ControlURI string `json:"control_uri,omitempty"`
	SurfaceURI string `json:"surface_uri,omitempty"`
	SessionID  string `json:"session_id"`
	Summary    string `json:"summary,omitempty"`
}

// LedgerEntry records a completed write/confirm action on ActionBus with optional Undo rollback.
type LedgerEntry struct {
	ID         string                          `json:"id"`
	Timestamp  time.Time                       `json:"timestamp"`
	AppID      string                          `json:"app_id"`
	ActionName string                          `json:"action_name"`
	ActionURI  string                          `json:"action_uri"`
	ControlURI string                          `json:"control_uri,omitempty"`
	SessionID  string                          `json:"session_id,omitempty"`
	Principal  string                          `json:"principal,omitempty"`
	Risk       RiskTier                        `json:"risk"`
	Summary    string                          `json:"summary,omitempty"`
	CanUndo    bool                            `json:"can_undo"`
	Undone     bool                            `json:"undone"`
	undoFn     func(ctx context.Context) error
}
