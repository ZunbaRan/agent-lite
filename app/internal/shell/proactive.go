package shell

import (
	"context"
	"fmt"
	"strings"
	"time"

	"agentlite/internal/agent"
)

// Proactive Personal Agent Hook Engine:
// Runs a fast non-thinking LLM gatekeeper (Suggester.DecideProactive) at:
//   1. Session open (when the session is empty — 0 messages), and
//   2. After each of the first 5 user turns in a session.
//
// When the LLM decides an interactive intro or bespoke App co-creation flow
// is helpful, Agent Lite initiates a real Agent turn (with no fake user bubble)
// using Interactive UI (show_card + ask/fill buttons) to guide the user from
// their own simple real need — zero hardcoded demo cards.

type proactiveState struct {
	guidedThisSession bool
	openChecked       bool
	userTurns         int
	activeTurn        bool // true while a proactive agent turn is currently streaming
	gen               uint64
	cancel            context.CancelFunc
}

func (s *Shell) resetProactive() {
	if s.pro.cancel != nil {
		s.pro.cancel()
		s.pro.cancel = nil
	}
	s.pro = proactiveState{gen: s.pro.gen + 1}
}

func (s *Shell) cancelProactivePending() {
	if s.pro.cancel != nil {
		s.pro.cancel()
		s.pro.cancel = nil
	}
	s.pro.gen++
}

func (s *Shell) buildProactiveContext(trigger string) agent.ProactiveContext {
	sctx := s.buildSuggestContext()
	var custom, builtin []string
	if s.plugins != nil {
		for _, p := range s.plugins.All() {
			if p.Manifest.Name == "" {
				continue
			}
			if p.Builtin {
				builtin = append(builtin, p.Manifest.Name)
			} else {
				custom = append(custom, p.Manifest.Name)
			}
		}
	}
	return agent.ProactiveContext{
		Trigger:       trigger,
		SessionEmpty:  len(s.chat.msgs) == 0,
		TurnNumber:    s.pro.userTurns,
		CustomApps:    custom,
		BuiltinApps:   builtin,
		RecentTurns:   sctx.RecentTurns,
		AlreadyGuided: s.pro.guidedThisSession,
		Now:           sctx.Now,
		Chinese:       sctx.Chinese,
	}
}

// maybeProactiveOnOpen invokes the Session-Open LLM hook when the user opens
// an empty session (once per session, async, non-blocking).
func (s *Shell) maybeProactiveOnOpen() {
	if s.suggester == nil || !s.settings.get().smartSuggestEnabled() || s.needsSetup() {
		return
	}
	if s.pro.openChecked || s.pro.guidedThisSession || s.chat.running || len(s.chat.msgs) > 0 {
		return
	}
	s.pro.openChecked = true
	s.runProactiveHook("session_open")
}

// maybeProactiveAfterTurn invokes the Early-Turn LLM hook after each of the
// first 5 user turns in a session.
func (s *Shell) maybeProactiveAfterTurn() {
	if s.suggester == nil || !s.settings.get().smartSuggestEnabled() || s.needsSetup() {
		return
	}
	if s.pro.guidedThisSession || s.chat.running || s.pro.userTurns < 1 || s.pro.userTurns > 5 {
		return
	}
	s.runProactiveHook("turn_after")
}

func (s *Shell) runProactiveHook(trigger string) {
	if s.pro.cancel != nil {
		s.pro.cancel()
		s.pro.cancel = nil
	}
	s.pro.gen++
	gen := s.pro.gen
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	s.pro.cancel = cancel
	pctx := s.buildProactiveContext(trigger)
	suggester := s.suggester
	go func() {
		defer cancel()
		dec, err := suggester.DecideProactive(ctx, pctx)
		if err != nil || !dec.ShouldEngage {
			return
		}
		s.onMain(func() {
			if s.pro.gen != gen || s.pro.guidedThisSession || s.chat.running {
				return
			}
			if trigger == "session_open" && len(s.chat.msgs) > 0 {
				return // user already started typing/sending
			}
			s.sendProactive(dec)
		})
	}()
}

// sendProactive launches a real Agent turn initiated by Agent Lite itself
// (without adding a user message bubble), so the Agent naturally greets the
// user and uses Interactive UI cards to co-create a simple custom App.
func (s *Shell) sendProactive(dec agent.ProactiveDecision) {
	if s.needsSetup() || s.chat.running {
		return
	}
	s.pro.guidedThisSession = true
	s.pro.activeTurn = true
	s.clearSmartSuggestions(true)

	ctxBlock := s.bus.Take(s.data.Now())
	langPrefix := s.lockSessionLangPrefix()
	directive := fmt.Sprintf(
		"[proactive_hook mode=%s]\n%s\n"+
			"Remember: Speak directly and warmly to the user (never mention this hook). "+
			"Use show_card with Interactive UI blocks and clickable actions (kind:\"ask\" and kind:\"fill\") "+
			"to invite the user to share their own simple need and co-design a small personal App step by step, starting simple.\n"+
			"[/proactive_hook]",
		dec.Mode, strings.TrimSpace(dec.Directive),
	)
	t := s.traceBegin("[proactive] "+dec.Mode, ctxBlock)
	_ = t
	s.chat.running = true
	s.chat.turnHadChips = false
	s.chat.sel = -1
	s.usage.log("proactive_engage", map[string]any{"mode": dec.Mode, "reason": dec.Reason, "turn": s.pro.userTurns})
	s.turnStart = time.Now()
	s.firstToken = 0
	s.toolCalls, s.toolErrors = 0, 0
	s.litePushPhase(phaseThinking, "Thinking…", "")
	s.invalidate()
	go func() {
		if err := s.backend.Prompt(ctxBlock + langPrefix + directive); err != nil {
			s.onMain(func() {
				s.pro.activeTurn = false
				s.chat.running = false
				s.liteFinishTurn()
			})
		}
	}()
}
