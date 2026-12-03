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
