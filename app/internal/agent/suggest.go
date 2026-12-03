package agent

import "context"

// NextStep is one context-aware follow-up suggestion returned by Layer 1.
type NextStep struct {
	Prompt string `json:"prompt"`
	Tag    string `json:"tag,omitempty"`
	App    string `json:"app,omitempty"` // optional seed hint: todo|note|reminder|timer|today|agent|...
}

// NextSuggestions is the Layer 1 response shown when the input box is empty
// (Claude Code-style ghost prompt + 2-3 context-aware next steps).
type NextSuggestions struct {
	Ghost string     `json:"ghost"`
	Items []NextStep `json:"items"`
}

// SuggestContext carries lightweight, privacy-safe desktop & conversation
// context for LLM suggestions. It intentionally NEVER includes clipboard text.
type SuggestContext struct {
	RecentTurns []string // last 2 turns (compact user/assistant lines)
	OpenCards   []string // currently visible desktop card/app titles
	Apps        []string // available app names (first-party + custom L2)
	Now         string   // local weekday & time, e.g. "Thu 17:05"
	Chinese     bool     // preferred UI/conversation language hint
}

// Suggester powers Layer 1 (turn-end contextual next prompts) and Layer 2
// (debounced inline ghost-text sentence completion) via a fast, non-thinking
// model call. Implementations must honor ctx cancellation promptly.
type Suggester interface {
	SuggestNext(ctx context.Context, sctx SuggestContext) (NextSuggestions, error)
	CompleteDraft(ctx context.Context, draft string, sctx SuggestContext) (string, error)
}
