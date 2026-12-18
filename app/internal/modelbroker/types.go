package modelbroker

import (
	"context"
	"errors"
	"time"
)

// Common sentinel errors returned by Broker implementations so callers and HTTP
// gateways can map them to stable error codes.
var (
	ErrPermissionDenied        = errors.New("permission_denied")
	ErrQuotaExceeded           = errors.New("quota_exceeded")
	ErrRateLimited             = errors.New("rate_limited")
	ErrModelUnavailable        = errors.New("model_unavailable")
	ErrInvalidRequest          = errors.New("invalid_request")
	ErrInvalidStructuredOutput = errors.New("invalid_structured_output")
)

// Tier is a logical model tier exposed to external modules instead of raw
// vendor model IDs or credentials.
type Tier string

const (
	TierFast    Tier = "fast"
	TierDefault Tier = "default"
	TierQuality Tier = "quality"
	TierVision  Tier = "vision"
)

// Caller identifies the module/instance making a Broker request.
type Caller struct {
	ModuleID        string
	InstanceID      string
	CallerKind      string // "webview" | "sidecar" | "native" | "action"
	AllowedTiers    []Tier
	MaxOutputTokens int
	DailyTokenLimit int
}

// Message is one chat turn sent to the Broker.
type Message struct {
	Role          string   `json:"role"` // "system" | "user" | "assistant"
	Content       string   `json:"content"`
	Images        [][]byte `json:"images,omitempty"`          // optional raw PNG/JPEG/GIF/WebP bytes (user turns)
	ImageDataURLs []string `json:"image_data_urls,omitempty"` // optional data:image/...;base64,... URLs (user turns)
}

// ResponseFormat optionally requests structured JSON output.
type ResponseFormat struct {
	Type string `json:"type"` // "" | "text" | "json_object"
}

// ChatRequest is a tool-free inference request from a module.
type ChatRequest struct {
	Tier            Tier            `json:"tier,omitempty"`
	System          string          `json:"system,omitempty"`
	Messages        []Message       `json:"messages"`
	MaxOutputTokens int             `json:"max_output_tokens,omitempty"`
	Temperature     *float64        `json:"temperature,omitempty"`
	ResponseFormat  *ResponseFormat `json:"response_format,omitempty"`
	Stream          bool            `json:"stream,omitempty"`
}

// Usage records token consumption for one inference request.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

// ChatResponse is the non-streaming result of Complete.
type ChatResponse struct {
	Text  string `json:"text"`
	Tier  Tier   `json:"tier"`
	Model string `json:"model"`
	Usage Usage  `json:"usage"`
}

// ChatEvent is emitted during Stream.
type ChatEvent struct {
	Type  string `json:"type"` // "delta" | "done" | "error"
	Text  string `json:"text,omitempty"`
	Model string `json:"model,omitempty"`
	Tier  Tier   `json:"tier,omitempty"`
	Usage *Usage `json:"usage,omitempty"`
	Error string `json:"error,omitempty"`
}

// TierInfo describes one logical tier currently available on the host.
type TierInfo struct {
	Tier            Tier   `json:"tier"`
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	Available       bool   `json:"available"`
	MaxOutputTokens int    `json:"max_output_tokens"`
}

// Capabilities describes what a caller is permitted to use on this host.
type Capabilities struct {
	Available       bool       `json:"available"`
	Tiers           []TierInfo `json:"tiers"`
	MaxInputChars   int        `json:"max_input_chars"`
	MaxOutputTokens int        `json:"max_output_tokens"`
	DailyTokenLimit int        `json:"daily_token_limit"`
}

// UsageSnapshot summarizes one module's current daily usage and limits.
type UsageSnapshot struct {
	ModuleID        string    `json:"module_id"`
	Day             string    `json:"day"`
	UsedTokens      int       `json:"used_tokens"`
	DailyTokenLimit int       `json:"daily_token_limit"`
	RemainingTokens int       `json:"remaining_tokens"`
	RequestsMinute  int       `json:"requests_minute"`
	RPM             int       `json:"rpm"`
	ResetAt         time.Time `json:"reset_at"`
}

// Broker mediates all module LLM requests on top of the host's configured
// providers without exposing credentials, tools, or agent sessions.
type Broker interface {
	Capabilities(ctx context.Context, caller Caller) Capabilities
	Complete(ctx context.Context, caller Caller, req ChatRequest) (ChatResponse, error)
	Stream(ctx context.Context, caller Caller, req ChatRequest, emit func(ChatEvent) error) error
	Usage(moduleID string, dailyLimit int) UsageSnapshot
}
