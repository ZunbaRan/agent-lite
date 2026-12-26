package agent

import "context"

// NextStep is one context-aware follow-up suggestion returned by Layer 1.
type NextStep struct {
	Prompt      string `json:"prompt"`
	Lead        string `json:"lead,omitempty"`        // bold core choice (e.g. "改成只展开有问题的")
	Tail        string `json:"tail,omitempty"`        // quieter continuation (e.g. "，通过的收起一行")
	Recommended bool   `json:"recommended,omitempty"` // true for the single arrow-pointed top choice
	Tag         string `json:"tag,omitempty"`
	App         string `json:"app,omitempty"` // optional seed hint: todo|note|reminder|timer|today|agent|...
}

// NextSuggestions is the Layer 1 response shown when the input box is empty
// (Claude Code-style ghost prompt, optional Amp-style verbatim highlight quote
// from the latest assistant reply, and 2-3 context-aware next steps).
type NextSuggestions struct {
	Ghost          string     `json:"ghost"`
	HighlightQuote string     `json:"highlight_quote,omitempty"`
	Items          []NextStep `json:"items"`
}

// SuggestContext carries lightweight, privacy-safe desktop & conversation
// context for LLM suggestions. It intentionally NEVER includes clipboard text.
type SuggestContext struct {
	RecentTurns    []string // last 2 turns (compact user/assistant lines)
	CompletedTools []string // tool actions already completed in the latest turn (avoid suggesting duplicates)
	OpenCards      []string // currently visible desktop card/app titles
	Apps           []string // available app names (first-party + custom L2)
	Theme          string   // active appearance theme: paper | dark | glass
	Now            string   // local weekday & time, e.g. "Thu 17:05"
	Chinese        bool     // preferred UI/conversation language hint
}

// ProactiveContext gives the lightweight proactive hook LLM enough signal
// to decide whether Agent Lite should proactively speak up (on empty session
// open or during the first 5 turns) and guide the user via Interactive UI.
// Clipboard history is NEVER included.
type ProactiveContext struct {
	Trigger       string   // "session_open" | "turn_after"
	SessionEmpty  bool     // true when 0 messages exist in the current session
	TurnNumber    int      // 0 for session_open; 1..5 for early turns
	CustomApps    []string // user's self-built L2 app names
	BuiltinApps   []string // first-party app names
	RecentTurns   []string // last 3 turns (user + agent summary)
	AlreadyGuided bool     // whether proactive guidance already fired this session
	Now           string
	Chinese       bool
}

// ProactiveDecision is the LLM hook's judgment on whether to initiate a
// proactive personal-agent message and Interactive UI co-creation flow.
type ProactiveDecision struct {
	ShouldEngage bool   `json:"should_engage"`
	Mode         string `json:"mode"`      // "welcome_intro" | "co_create_app" | "none"
	Reason       string `json:"reason"`    // short rationale (for trace/debug)
	Directive    string `json:"directive"` // concrete internal directive for the main Agent
}

// Suggester powers Layer 1 (turn-end contextual next prompts), Layer 2
// (debounced inline ghost-text sentence completion), and the Proactive
// Onboarding Hook via fast, non-thinking model calls.
type Suggester interface {
	SuggestNext(ctx context.Context, sctx SuggestContext) (NextSuggestions, error)
	CompleteDraft(ctx context.Context, draft string, sctx SuggestContext) (string, error)
	DecideProactive(ctx context.Context, pctx ProactiveContext) (ProactiveDecision, error)
}
