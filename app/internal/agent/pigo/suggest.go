package pigo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/deepseek"

	"agentlite/internal/agent"
	"agentlite/internal/memory"
)

// Suggester implements agent.Suggester on top of pi-go's DeepSeek Flash driver
// with Reasoning=ThinkingOff for sub-second, low-token prompt suggestions.
type Suggester struct {
	mu      sync.RWMutex
	apiKey  string
	reg     *ai.Registry
	model   ai.Model
	hasMdl  bool
	baseURL string // optional test override
}

// NewSuggester builds a lightweight DeepSeek V4 Flash suggester.
func NewSuggester(apiKey string) *Suggester {
	reg := deepseek.NewDefaultRegistry()
	mdl, ok := reg.ResolveModel("deepseek", "deepseek-v4-flash")
	return &Suggester{
		apiKey: apiKey,
		reg:    reg,
		model:  mdl,
		hasMdl: ok,
	}
}

// SetAPIKey updates the DeepSeek API key dynamically (e.g. after Setup).
func (s *Suggester) SetAPIKey(key string) {
	s.mu.Lock()
	s.apiKey = key
	s.mu.Unlock()
}

func (s *Suggester) call(ctx context.Context, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	s.mu.RLock()
	key := s.apiKey
	mdl := s.model
	ok := s.hasMdl
	base := s.baseURL
	s.mu.RUnlock()

	if !ok || strings.TrimSpace(key) == "" {
		return "", errors.New("suggester unavailable: missing model or api key")
	}
	if base != "" {
		mdl.BaseURL = base
	}
	tx := ai.NormalizeContext(sysPrompt, nil, []ai.Message{
		ai.NewUserTextMessage(userPrompt),
	})
	stream := s.reg.Stream(ctx, mdl, tx, ai.StreamOptions{
		APIKey:    key,
		Reasoning: ai.ThinkingOff,
		MaxTokens: maxTokens,
	})
	var sb strings.Builder
	for ev := range stream.Events() {
		switch ev.Type {
		case ai.AssistantEventTextDelta:
			sb.WriteString(ev.Delta)
		case ai.AssistantEventError:
			if ev.Error != nil && ev.Error.ErrorMessage != "" {
				return "", errors.New(ev.Error.ErrorMessage)
			}
			return "", errors.New("suggester stream error")
		}
	}
	return strings.TrimSpace(sb.String()), nil
}

func formatSuggestContext(sctx agent.SuggestContext) string {
	var b strings.Builder
	if sctx.Now != "" {
		fmt.Fprintf(&b, "Time: %s\n", sctx.Now)
	}
	if len(sctx.OpenCards) > 0 {
		fmt.Fprintf(&b, "Open desktop cards: %s\n", strings.Join(sctx.OpenCards, ", "))
	}
	if len(sctx.Apps) > 0 {
		fmt.Fprintf(&b, "Installed apps: %s\n", strings.Join(sctx.Apps, ", "))
	}
	if len(sctx.RecentTurns) > 0 {
		b.WriteString("Recent conversation:\n")
		for _, line := range sctx.RecentTurns {
			b.WriteString("- ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

const nextPromptSystem = `You predict what the user of a macOS floating desktop assistant (Agent Lite) is most likely to ask NEXT.
Return ONLY valid JSON matching:
{"ghost":"<1 concise next prompt>","items":[{"prompt":"<concrete prompt>","tag":"<2-4 char label>","app":"<todo|note|reminder|timer|today|agent>"}]}

Rules:
- Match the user's language (Chinese if recent conversation is Chinese or language hint is zh; otherwise English).
- "ghost" is the single best immediate follow-up prompt (<= 22 Chinese chars or <= 55 English chars).
- "items" has 2 to 3 distinct, concrete, actionable next prompts referencing actual topics/apps in context (NO generic filler like "summarize" unless genuinely relevant).
- Never invent private info. Keep every prompt crisp and natural. Output raw JSON only, no markdown fences.`

// SuggestNext generates Layer 1 empty-box ghost prompt + 2-3 contextual next steps.
func (s *Suggester) SuggestNext(ctx context.Context, sctx agent.SuggestContext) (agent.NextSuggestions, error) {
	lang := "English"
	if sctx.Chinese {
		lang = "Chinese"
	}
	userMsg := fmt.Sprintf("Preferred language: %s\n%s\nPredict the best next prompts as JSON.", lang, formatSuggestContext(sctx))
	raw, err := s.call(ctx, nextPromptSystem, userMsg, 180)
	if err != nil {
		return agent.NextSuggestions{}, err
	}
	return parseNextSuggestions(raw)
}

func parseNextSuggestions(raw string) (agent.NextSuggestions, error) {
	clean := strings.TrimSpace(raw)
	clean = strings.TrimPrefix(clean, "```json")
	clean = strings.TrimPrefix(clean, "```")
	clean = strings.TrimSuffix(clean, "```")
	clean = strings.TrimSpace(clean)
	if start := strings.IndexByte(clean, '{'); start >= 0 {
		clean = clean[start:]
	}
	repaired := ai.RepairJSON(clean)
	var out agent.NextSuggestions
	if err := json.Unmarshal([]byte(repaired), &out); err != nil {
		return agent.NextSuggestions{}, err
	}
	out.Ghost = sanitizeLine(out.Ghost, 60)
	filtered := out.Items[:0]
	seen := map[string]bool{}
	for _, it := range out.Items {
		p := sanitizeLine(it.Prompt, 64)
		if p == "" || seen[strings.ToLower(p)] {
			continue
		}
		seen[strings.ToLower(p)] = true
		it.Prompt = p
		it.Tag = sanitizeLine(it.Tag, 12)
		it.App = strings.ToLower(strings.TrimSpace(it.App))
		filtered = append(filtered, it)
		if len(filtered) == 3 {
			break
		}
	}
	out.Items = filtered
	if out.Ghost == "" && len(out.Items) > 0 {
		out.Ghost = out.Items[0].Prompt
	}
	return out, nil
}

const completeDraftSystem = `You provide ultra-short inline ghost-text autocomplete for a desktop assistant's prompt input (like Perplexity/Copilot).
Given the user's unfinished input prefix and brief desktop context, output ONLY the exact continuation suffix that naturally finishes the user's thought.

Rules:
- Output ONLY the suffix to append directly after the user's draft (NEVER repeat the draft itself).
- Keep it short: <= 16 Chinese chars or <= 40 English chars, single line, no quotes, no markdown, no explanations.
- NEVER append mechanical suffixes like " — 拆成待办事项" or " — save as note".
- If the user's input is ALREADY a complete question or command (e.g. "你都有什么功能", "今天有什么待办", or ends with ?/？/。/.), output an EMPTY string.
- If unsure, output an EMPTY string. Silence is always better than a clumsy completion.`

// CompleteDraft generates Layer 2 inline ghost-text continuation for an unfinished draft.
func (s *Suggester) CompleteDraft(ctx context.Context, draft string, sctx agent.SuggestContext) (string, error) {
	if strings.TrimSpace(draft) == "" {
		return "", nil
	}
	userMsg := fmt.Sprintf("%sDraft prefix: %q\nSuffix:", formatSuggestContext(sctx), draft)
	raw, err := s.call(ctx, completeDraftSystem, userMsg, 28)
	if err != nil {
		return "", err
	}
	return cleanGhostSuffix(draft, raw), nil
}

func cleanGhostSuffix(draft, raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == `""` || s == "''" || strings.EqualFold(s, "none") || strings.EqualFold(s, "null") {
		return ""
	}
	// Take only the first line and strip wrapping quotes/backticks.
	if nl := strings.IndexAny(s, "\r\n"); nl >= 0 {
		s = s[:nl]
	}
	s = strings.Trim(s, "\"'`")
	// If the model accidentally echoed the draft prefix, strip it cleanly.
	if strings.HasPrefix(strings.ToLower(s), strings.ToLower(draft)) {
		s = s[len(draft):]
	}
	// Reject awkward mechanical dash-suffixes.
	if strings.HasPrefix(strings.TrimSpace(s), "—") || strings.HasPrefix(strings.TrimSpace(s), "--") {
		return ""
	}
	runes := []rune(s)
	if len(runes) == 0 || len(runes) > 48 {
		return ""
	}
	return s
}

func sanitizeLine(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	r := []rune(s)
	if len(r) > maxRunes {
		return string(r[:maxRunes])
	}
	return s
}

const proactiveDecisionSystem = `You are the proactive engagement gatekeeper for Agent Lite, a personal desktop AI assistant on macOS.
Decide whether Agent Lite should proactively speak up RIGHT NOW and guide the user with Interactive UI (show_card + clickable ask/fill buttons) using ONE of two guidance tiers:

1. "beginner_intro" (Lightweight 1-step onboarding):
   - Best when trigger == "session_open" AND session_empty == true AND user has 0 custom apps (or asks broadly "你都能做什么" for the first time).
   - Directive: warmly introduce yourself in 1-2 short human sentences, then use show_card (Interactive UI with clickable ask/fill actions) inviting them to pick OR describe ONE tiny daily need to turn into a simple 3-field mini-app — AND include an option for "深度定制一个多模块页面系统" in case they want to build something bigger.

2. "deep_studio" (Deep Multi-Module System Co-Creation):
   - Best when the user already has >= 1 custom app, OR in turns 1..5 explicitly expresses wanting a richer multi-view dashboard / workflow / personal management system (CRM, study hub, content pipeline, finance+habit workspace, etc.).
   - Directive: think like a UX-first product designer — design the complete coherent PC webpage architecture first, then split it into 2-4 focused cards/views (each with its ideal width: ~360px mobile lists vs 460-640px wide dashboards/tables, never cramming one overlong scrolling card). Run a 2-3 turn structured Interactive UI interview (tabs / checklist / compare + ask/fill buttons) to confirm modules, collections, KPIs, and a 2-4 slot Blueprint Board (manifest.board) before building the full multi-view L2 system live.

Return ONLY valid JSON:
{"should_engage":true|false,"mode":"beginner_intro|deep_studio|none","reason":"<brief rationale>","directive":"<concrete internal instruction for the main Agent if should_engage is true, else empty>"}

When should_engage = false:
- already_guided == true (never nag twice in one session)
- turn_number > 5
- The user is focused on a concrete, self-contained task (setting a timer, quick calculation, quick todo, editing an existing app) — do NOT interrupt focused work.

Match the user's language in "directive". Output raw JSON only, no markdown fences.`

// DecideProactive runs the fast non-thinking LLM hook that judges whether the
// personal agent should proactively initiate an Interactive UI onboarding or
// custom-app co-creation conversation.
func (s *Suggester) DecideProactive(ctx context.Context, pctx agent.ProactiveContext) (agent.ProactiveDecision, error) {
	if pctx.AlreadyGuided || pctx.TurnNumber > 5 {
		return agent.ProactiveDecision{ShouldEngage: false, Mode: "none"}, nil
	}
	lang := "English"
	if pctx.Chinese {
		lang = "Chinese"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Trigger: %s\nSessionEmpty: %v\nTurnNumber: %d\nAlreadyGuided: %v\nPreferredLanguage: %s\nTime: %s\n",
		pctx.Trigger, pctx.SessionEmpty, pctx.TurnNumber, pctx.AlreadyGuided, lang, pctx.Now)
	fmt.Fprintf(&b, "UserCustomApps (%d): %s\n", len(pctx.CustomApps), strings.Join(pctx.CustomApps, ", "))
	if len(pctx.BuiltinApps) > 0 {
		fmt.Fprintf(&b, "BuiltinApps: %s\n", strings.Join(pctx.BuiltinApps, ", "))
	}
	if len(pctx.RecentTurns) > 0 {
		b.WriteString("RecentConversation:\n")
		for _, line := range pctx.RecentTurns {
			b.WriteString("- ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	raw, err := s.call(ctx, proactiveDecisionSystem, b.String(), 220)
	if err != nil {
		return agent.ProactiveDecision{}, err
	}
	return parseProactiveDecision(raw)
}

func parseProactiveDecision(raw string) (agent.ProactiveDecision, error) {
	clean := strings.TrimSpace(raw)
	clean = strings.TrimPrefix(clean, "```json")
	clean = strings.TrimPrefix(clean, "```")
	clean = strings.TrimSuffix(clean, "```")
	clean = strings.TrimSpace(clean)
	if start := strings.IndexByte(clean, '{'); start >= 0 {
		clean = clean[start:]
	}
	repaired := ai.RepairJSON(clean)
	var out agent.ProactiveDecision
	if err := json.Unmarshal([]byte(repaired), &out); err != nil {
		return agent.ProactiveDecision{}, err
	}
	out.Mode = strings.ToLower(strings.TrimSpace(out.Mode))
	out.Reason = sanitizeLine(out.Reason, 120)
	out.Directive = strings.TrimSpace(out.Directive)
	if !out.ShouldEngage || out.Directive == "" {
		out.ShouldEngage = false
		if out.Mode == "" {
			out.Mode = "none"
		}
	}
	return out, nil
}

const boundaryDistillSystem = `You are Agent Lite's low-frequency boundary memory distiller (called ONLY at context compaction or when a Side Chat is promoted/closed).
Return ONLY valid JSON matching:
{"action":"discard|daily|update_event|create_event","event_slug":"<slug>","event_title":"<short title>","overview_update":"<optional concise markdown <=50 lines>","note":"<concise bullet summary>","user_fact":"<optional single durable user preference, usually empty>"}

Strict anti-sprawl rules:
1. Prefer "update_event" when the transcript clearly belongs to an existing slug in ActiveEvents (or BoundEvent). NEVER create a synonym duplicate folder!
2. Prefer "daily" for transient, miscellaneous, or one-off tasks/questions that do not warrant a long-lived event folder.
3. Use "discard" for pure small talk, simple calculations, or empty noise.
4. Use "create_event" ONLY when AllowNewEvent=true AND the transcript represents a substantial multi-step ongoing initiative not covered by ActiveEvents.
5. Set "user_fact" ONLY for a genuinely stable cross-project user preference/constraint not already in UserProfile. NEVER include API keys, passwords, or secrets.
6. Match the user's language (Simplified Chinese if transcript is Chinese). Output raw JSON only, no markdown fences.`

// DistillMemory runs a fast non-thinking Flash pass at explicit session
// boundaries (Compaction or Side Chat promotion/close) to route durable context
// into events/<slug>/OVERVIEW.md + notes.md or daily/.
func (s *Suggester) DistillMemory(ctx context.Context, in memory.DistillInput) (memory.DistillPlan, error) {
	if strings.TrimSpace(in.Transcript) == "" {
		return memory.DistillPlan{Action: "discard"}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Source: %s\nAllowNewEvent: %v\n", in.SourceLabel, in.AllowNewEvent)
	if strings.TrimSpace(in.BoundEvent) != "" {
		fmt.Fprintf(&b, "BoundEvent: %s\n", in.BoundEvent)
	}
	if strings.TrimSpace(in.UserProfile) != "" {
		b.WriteString("\nCurrent UserProfile (USER.md):\n")
		b.WriteString(in.UserProfile)
		b.WriteByte('\n')
	}
	if strings.TrimSpace(in.ActiveIndex) != "" {
		b.WriteString("\nActiveEvents (L0 INDEX):\n")
		b.WriteString(in.ActiveIndex)
		b.WriteByte('\n')
	} else {
		b.WriteString("\nActiveEvents: (none)\n")
	}
	tr := strings.TrimSpace(in.Transcript)
	if r := []rune(tr); len(r) > 3600 {
		tr = string(r[len(r)-3600:])
	}
	b.WriteString("\nTranscript / Compaction Summary:\n")
	b.WriteString(tr)

	raw, err := s.call(ctx, boundaryDistillSystem, b.String(), 650)
	if err != nil {
		return memory.DistillPlan{}, err
	}
	return parseDistillPlan(raw)
}

func parseDistillPlan(raw string) (memory.DistillPlan, error) {
	clean := strings.TrimSpace(raw)
	clean = strings.TrimPrefix(clean, "```json")
	clean = strings.TrimPrefix(clean, "```")
	clean = strings.TrimSuffix(clean, "```")
	clean = strings.TrimSpace(clean)
	if start := strings.IndexByte(clean, '{'); start >= 0 {
		clean = clean[start:]
	}
	repaired := ai.RepairJSON(clean)
	var out memory.DistillPlan
	if err := json.Unmarshal([]byte(repaired), &out); err != nil {
		return memory.DistillPlan{}, err
	}
	out.Action = strings.ToLower(strings.TrimSpace(out.Action))
	out.EventSlug = memory.SanitizeSlug(out.EventSlug)
	return out, nil
}

var _ memory.Distiller = (*Suggester)(nil)
