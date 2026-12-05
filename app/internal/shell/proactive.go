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
	pendingGreeting   bool // true while async desktop observation is preparing the opening greeting (prevents empty-suggestions flash)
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
	s.pro.pendingGreeting = false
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

// maybeProactiveOnOpen runs when the user opens a fresh empty session:
//   - If macOS permissions haven't been granted/prompted yet on a live Mac,
//     surface the interactive Permission Authorization card directly in chat.
//   - Otherwise observe live desktop context (time, active apps/windows, disk,
//     IM apps, optional screen capture) and greet the user naturally based on
//     what they're actually working on right now.
func (s *Shell) maybeProactiveOnOpen() {
	if s.needsSetup() || s.sess.restoring || s.pro.openChecked || s.pro.guidedThisSession || s.pro.pendingGreeting || s.chat.running || len(s.chat.msgs) > 0 {
		return
	}
	if s.panel != nil && !s.settings.get().PermPromptSeen && !s.currentPermissions().AllGranted() {
		s.pro.openChecked = true
		s.addMsg(&message{role: roleCard, setup: "permissions", done: true})
		s.invalidate()
		return
	}
	if s.suggester == nil || !s.settings.get().smartSuggestEnabled() {
		return
	}
	s.pro.openChecked = true
	if s.panel != nil {
		s.triggerContextAwareGreeting()
		return
	}
	s.runProactiveHook("session_open")
}

// triggerContextAwareGreeting observes the live macOS desktop asynchronously
// and kicks off a warm, context-aware opening turn (e.g. noticing the time and
// what app/project the user is actively working in, then offering Disk Pulse
// and Work-to-Todo guidance).
func (s *Shell) triggerContextAwareGreeting() {
	if s.needsSetup() || s.chat.running || s.pro.guidedThisSession {
		return
	}
	s.pro.pendingGreeting = true
	s.pro.gen++
	gen := s.pro.gen
	go func() {
		snap := s.ObserveDesktopContext()
		s.onMain(func() {
			s.pro.pendingGreeting = false
			if s.pro.gen != gen || s.pro.guidedThisSession || s.chat.running {
				return
			}
			// Remove any inline permissions setup card once user moved forward.
			s.chat.msgs = removeSetupKind(s.chat.msgs, "permissions")
			dec := agent.ProactiveDecision{
				ShouldEngage: true,
				Mode:         "context_greeting",
				Reason:       "new session desktop context",
				Directive: fmt.Sprintf(
					"Live desktop snapshot right now:\n%s\n"+
						"1. Greet the user naturally like a perceptive friend right beside them, referencing ONLY the current time and what app/project they are actively working on right now (e.g. '快 1 点了还在 Antigravity 折腾 agent-lite 啊'). Do NOT randomly mention disk GB numbers in the greeting unless a low-disk warning is present above.\n"+
						"2. Follow agent-lite-proactive: show ONE clean interactive card introducing your best first-step tools — (a) Disk Pulse (`disk:analyzer`, visual Mobile-App-Mode storage & work radar), (b) analyzing current desktop work into todos, and (c) setting up daily work-message-to-todo sync (Feishu CLI vs WeChat desktop capture). In `list` blocks, keep `meta` to a short 2-char badge (e.g. `空间`, `工作`, `消息`) so every row aligns cleanly!",
					snap.PromptSummary(),
				),
			}
			s.sendProactive(dec)
		})
	}()
}

func removeSetupKind(msgs []*message, kind string) []*message {
	out := msgs[:0]
	for _, m := range msgs {
		if m.setup == kind {
			continue
		}
		out = append(out, m)
	}
	return out
}

// maybeProactiveAfterTurn invokes the Early-Turn LLM hook ONLY when the user
// explicitly signals interest in building a custom mini-app/dashboard, so
// ordinary Q&A, recall, project planning, or tool turns are NEVER hijacked.
func (s *Shell) maybeProactiveAfterTurn() {
	if s.suggester == nil || !s.settings.get().smartSuggestEnabled() || s.needsSetup() {
		return
	}
	if s.pro.guidedThisSession || s.chat.running || s.pro.userTurns < 1 || s.pro.userTurns > 5 {
		return
	}
	uText, _ := s.latestTurnText()
	if !hasExplicitAppBuildIntent(uText) {
		return
	}
	s.runProactiveHook("turn_after")
}

func hasExplicitAppBuildIntent(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return false
	}
	for _, kw := range []string{
		"小应用", "专属应用", "做个应用", "建个应用", "搭个看板", "建个看板", "做个工具", "定制系统",
		"mini-app", "mini app", "build an app", "create an app", "make an app", "custom app", "dashboard",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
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
			"Use show_card with crisp Interactive UI blocks and 1-click actions (open disk:analyzer, ask to analyze current work, ask about Feishu/WeChat work-to-todo source; never suggest boring chore trackers like water/habit logging).\n"+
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
