package pigo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/deepseek"

	"agentlite/internal/agent"
	"agentlite/internal/memory"
)

type draftCacheEntry struct {
	suffix  string
	expires time.Time
}

// Suggester implements agent.Suggester on top of pi-go's DeepSeek Flash driver
// with Reasoning=ThinkingOff for sub-second, low-token prompt suggestions.
type Suggester struct {
	mu         sync.RWMutex
	apiKey     string
	reg        *ai.Registry
	model      ai.Model
	hasMdl     bool
	baseURL    string // optional test override
	draftCache map[string]draftCacheEntry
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

// CallModel exposes the lightweight DeepSeek Flash runner for Knowledge-Wiki
// Analyzer->Organizer compilation and Dreaming passes.
func (s *Suggester) CallModel(ctx context.Context, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	return s.call(ctx, sysPrompt, userPrompt, maxTokens)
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
	if sctx.Theme != "" {
		fmt.Fprintf(&b, "Current appearance theme: %s\n", sctx.Theme)
	}
	if len(sctx.OpenCards) > 0 {
		fmt.Fprintf(&b, "Open desktop cards: %s\n", strings.Join(sctx.OpenCards, ", "))
	}
	if len(sctx.Apps) > 0 {
		fmt.Fprintf(&b, "Installed apps: %s\n", strings.Join(sctx.Apps, ", "))
	}
	if len(sctx.CompletedTools) > 0 {
		b.WriteString("Already completed in the latest turn:\n")
		for _, line := range sctx.CompletedTools {
			b.WriteString("- ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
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

const nextPromptSystem = `You power two subtle, high-signal UI helpers for Agent Lite after an assistant reply:
1. Context-aware next reply suggestions (with optional bold lead + muted tail and at most one recommended pick).
2. An optional Amp-style highlighter quote ("highlight_quote") that highlights the ONE sentence in the latest assistant reply requiring the user's decision or action.

Return ONLY valid JSON matching:
{"ghost":"<1 concise next prompt>","highlight_quote":"<exact verbatim substring from latest assistant reply, or empty string>","items":[{"prompt":"<full concrete prompt>","lead":"<bold core choice>","tail":"<optional quieter continuation>","recommended":false,"tag":"<2-4 char label>","app":"<todo|note|reminder|timer|today|agent>"}]}

Rules:
- Match the user's language (Chinese if recent conversation is Chinese or language hint is zh; otherwise English).
- "highlight_quote":
  * ONLY populate when the latest assistant reply genuinely asks the user to make a decision, confirm a next step, choose between options, or manually perform an action (e.g. clicking a button/authorization/testing step buried in a long reply).
  * MUST be an EXACT verbatim substring (8 to 110 chars, single sentence or clause, no newlines) copied character-for-character from the latest assistant reply. NEVER paraphrase or invent text!
  * Leave "" for routine informational answers, completed summaries, or casual replies with no blocking user decision/action.
- "items": 2 to 3 distinct, concrete, actionable next replies referencing actual topics/options in context (NO generic filler like "summarize" unless genuinely relevant).
  * When the assistant offered a choice or asked a question, make "items" the direct user replies (e.g. Option A vs Option B).
  * Split each item cleanly into "lead" (bold core stance/action) + "tail" (optional quieter detail; lead + tail should equal prompt, or leave tail empty for short prompts).
  * Mark AT MOST ONE item with "recommended": true, and ONLY when there is a clear recommended answer or obvious primary next step (especially when "highlight_quote" is non-empty).
- "ghost" is a concise inline prompt (<= 22 Chinese chars or <= 55 English chars) offering a DISTINCT angle from "items" — NEVER rephrase or duplicate "items[0]"!
- NEVER suggest repeating an action ALREADY listed under "Already completed in the latest turn".
- NEVER suggest switching to a theme/setting ALREADY active (check "Current appearance theme").
- Never invent private info. Output raw JSON only, no markdown fences.`

// SuggestNext generates Layer 1 empty-box ghost prompt, optional highlight_quote,
// and 2-3 contextual next steps.
func (s *Suggester) SuggestNext(ctx context.Context, sctx agent.SuggestContext) (agent.NextSuggestions, error) {
	lang := "English"
	if sctx.Chinese {
		lang = "Chinese"
	}
	userMsg := fmt.Sprintf("Preferred language: %s\n%s\nPredict the best next prompts and optional highlight_quote as JSON.", lang, formatSuggestContext(sctx))
	raw, err := s.call(ctx, nextPromptSystem, userMsg, 280)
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
	hq := sanitizeLine(out.HighlightQuote, 130)
	hq = strings.Trim(hq, `"'`)
	if len([]rune(hq)) < 5 {
		hq = ""
	}
	out.HighlightQuote = hq

	filtered := out.Items[:0]
	seen := map[string]bool{}
	hasRec := false
	for _, it := range out.Items {
		p := sanitizeLine(it.Prompt, 72)
		lead := sanitizeLine(it.Lead, 48)
		tail := sanitizeLine(it.Tail, 48)
		if p == "" && lead != "" {
			p = strings.TrimSpace(lead + tail)
		}
		if p == "" || seen[strings.ToLower(p)] {
			continue
		}
		seen[strings.ToLower(p)] = true
		// Keep lead/tail strictly aligned with prompt; discard malformed splits.
		if lead != "" {
			if strings.HasPrefix(p, lead) {
				tail = p[len(lead):]
			} else {
				lead, tail = "", ""
			}
		} else {
			tail = ""
		}
		if it.Recommended {
			if hasRec {
				it.Recommended = false
			} else {
				hasRec = true
			}
		}
		it.Prompt = p
		it.Lead = lead
		it.Tail = tail
		it.Tag = sanitizeLine(it.Tag, 12)
		it.App = strings.ToLower(strings.TrimSpace(it.App))
		filtered = append(filtered, it)
		if len(filtered) == 3 {
			break
		}
	}
	out.Items = filtered
	// Keep Ghost Text genuinely complementary: if the model echoed or lightly
	// rephrased one of the visible suggestion bubbles, suppress the duplicate ghost
	// rather than cluttering both the bubbles and the composer with the same idea.
	if out.Ghost != "" {
		for _, it := range out.Items {
			if promptsTooSimilar(out.Ghost, it.Prompt) {
				out.Ghost = ""
				break
			}
		}
	}
	return out, nil
}

func promptsTooSimilar(a, b string) bool {
	na := strings.ToLower(strings.TrimSpace(a))
	nb := strings.ToLower(strings.TrimSpace(b))
	if na == "" || nb == "" {
		return false
	}
	if na == nb || strings.Contains(na, nb) || strings.Contains(nb, na) {
		return true
	}
	ta := promptBigrams(na)
	tb := promptBigrams(nb)
	if len(ta) < 3 || len(tb) < 3 {
		return false
	}
	hits := 0
	for k := range ta {
		if tb[k] {
			hits++
		}
	}
	denom := min(len(ta), len(tb))
	return denom > 0 && float64(hits)/float64(denom) >= 0.55
}

func promptBigrams(s string) map[string]bool {
	out := map[string]bool{}
	var runes []rune
	for _, r := range s {
		if (r >= 0x4E00 && r <= 0x9FFF) || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			runes = append(runes, r)
		}
	}
	for i := 0; i+1 < len(runes); i++ {
		out[string(runes[i:i+2])] = true
	}
	return out
}

const completeDraftSystem = `You provide ultra-short inline ghost-text autocomplete for a desktop assistant's prompt input (like Perplexity/Copilot).
Given the user's unfinished input prefix and brief desktop context, output ONLY the exact continuation suffix that naturally finishes the user's thought.

Rules:
- Output ONLY the suffix to append directly after the user's draft (NEVER repeat the draft itself).
- Keep it short: <= 16 Chinese chars or <= 40 English chars, single line, no quotes, no markdown, no explanations.
- NEVER append mechanical suffixes like " — 拆成待办事项" or " — save as note".
- If the user's input is ALREADY a complete question or command (e.g. "你都有什么功能", "今天有什么待办", or ends with ?/？/。/.), output an EMPTY string.
- If unsure, output an EMPTY string. Silence is always better than a clumsy completion.`

// CompleteDraft generates Layer 2 inline ghost-text continuation for an unfinished draft,
// backed by a lightweight 60s TTL cache so backspace/retype hits in 0ms.
func (s *Suggester) CompleteDraft(ctx context.Context, draft string, sctx agent.SuggestContext) (string, error) {
	if strings.TrimSpace(draft) == "" {
		return "", nil
	}
	cacheKey := draft
	if len(sctx.RecentTurns) > 0 {
		cacheKey += "|" + sctx.RecentTurns[len(sctx.RecentTurns)-1]
	}
	now := time.Now()
	s.mu.RLock()
	if s.draftCache != nil {
		if e, ok := s.draftCache[cacheKey]; ok && now.Before(e.expires) {
			s.mu.RUnlock()
			return e.suffix, nil
		}
	}
	s.mu.RUnlock()

	userMsg := fmt.Sprintf("%sDraft prefix: %q\nSuffix:", formatSuggestContext(sctx), draft)
	raw, err := s.call(ctx, completeDraftSystem, userMsg, 28)
	if err != nil {
		return "", err
	}
	suffix := cleanGhostSuffix(draft, raw)
	s.mu.Lock()
	if s.draftCache == nil {
		s.draftCache = make(map[string]draftCacheEntry, 64)
	}
	if len(s.draftCache) >= 64 {
		for k, v := range s.draftCache {
			if now.After(v.expires) || len(s.draftCache) >= 64 {
				delete(s.draftCache, k)
				if len(s.draftCache) <= 32 {
					break
				}
			}
		}
	}
	s.draftCache[cacheKey] = draftCacheEntry{suffix: suffix, expires: now.Add(60 * time.Second)}
	s.mu.Unlock()
	return suffix, nil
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
Decide whether Agent Lite should proactively speak up RIGHT NOW with Interactive UI (show_card + clickable ask/fill buttons):

1. "beginner_intro" (Lightweight 1-step onboarding):
   - ONLY when trigger == "session_open" AND session_empty == true.

2. "deep_studio" (Deep Multi-Module Custom App Co-Creation):
   - ONLY when the user in their latest message EXPLICITLY asks to build/create a custom mini-app, desktop dashboard, or personal management system (e.g. "帮我做个小应用", "搭个看板", "build an app/tracker").
   - NEVER trigger on ordinary project discussions, fact recall, Q&A, setting changes, web search, todos, notes, or reminders!

Return ONLY valid JSON:
{"should_engage":true|false,"mode":"beginner_intro|deep_studio|none","reason":"<brief rationale>","directive":"<concrete internal instruction if should_engage is true, else empty>"}

When should_engage = false (DEFAULT when in doubt!):
- already_guided == true (never nag twice in one session)
- turn_number > 5
- Any normal conversation, recall question, project planning, search, todo, note, timer, or setting request where the user did NOT explicitly ask to build a custom app.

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
{"action":"discard|daily|update_event|create_event","event_slug":"<slug>","event_title":"<short title>","overview_update":"<merged L1 markdown <=55 lines, or empty>","note":"<concise bullet summary>","user_fact":"<optional single durable user preference, usually empty>"}

Strict Read-Modify-Merge & anti-sprawl rules:
1. Prefer "update_event" when the transcript clearly belongs to an existing slug in ActiveEvents (or BoundEvent). NEVER create a synonym duplicate folder!
2. CRITICAL MERGE RULE: When updating an existing event AND ExistingOverview is provided, "overview_update" MUST **preserve** the original "# <Title>", creation date, existing phases/timeline, and prior decisions — ONLY merge/add the new decisions or update explicitly superseded items (e.g. updated budget). NEVER discard prior sections! If ExistingOverview is NOT provided, leave "overview_update" empty and put the new points in "note".
2a. L0 ENTITY LINE: Keep a concise entity bullet near the top of "overview_update" matching the user's language ("- 关键实体：..." for Chinese, "- Entities: ..." for English/other) with 3–5 distinguishing nouns across people/orgs, places, key objects/deliverables, or anchor dates (e.g. "- 关键实体：父母、京都、柏悦酒店" or "- Entities: Acme Corp, Tokyo, Q4 Deck") so L0 directory metadata stays sharp when many events run concurrently.
2b. DEDUP RULE: Check ExistingNotesTail (if provided). If the key conclusions from Transcript were ALREADY saved in ExistingNotesTail during the chat, set "note" to "" (empty) so we do NOT duplicate L2 entries! Also never start "note" with a redundant "### YYYY-MM-DD" timestamp header (the store adds timestamps automatically).
3. Prefer "daily" for transient, miscellaneous, or one-off tasks/questions that do not warrant a long-lived event folder.
4. Use "discard" for pure small talk, simple calculations, or empty noise.
5. Use "create_event" ONLY when AllowNewEvent=true AND the transcript represents a substantial multi-step ongoing initiative not covered by ActiveEvents.
6. Set "user_fact" ONLY for a genuinely stable cross-project user preference/constraint not already in UserProfile. NEVER include API keys, passwords, or secrets.
7. Match the user's language (Simplified Chinese if transcript is Chinese). Output raw JSON only, no markdown fences.`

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
	if strings.TrimSpace(in.ExistingOverview) != "" {
		b.WriteString("\nExistingOverview of BoundEvent (MUST preserve its # Title and existing sections while merging new decisions):\n")
		b.WriteString(strings.TrimSpace(in.ExistingOverview))
		b.WriteByte('\n')
	}
	if strings.TrimSpace(in.ExistingNotesTail) != "" {
		b.WriteString("\nExistingNotesTail of BoundEvent (already saved in L2 notes.md — do NOT duplicate in \"note\"):\n")
		b.WriteString(strings.TrimSpace(in.ExistingNotesTail))
		b.WriteByte('\n')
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
