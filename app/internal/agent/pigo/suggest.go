package pigo

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/builtins"
	"pi-go/pkg/ai/deepseek"

	"agentlite/internal/agent"
	"agentlite/internal/memory"
)

type draftCacheEntry struct {
	suffix  string
	expires time.Time
}

// SuggestConfig is where the Suggester finds a model: any provider the
// user configured, not DeepSeek alone.
type SuggestConfig struct {
	// AgentDir holds auth.json (API keys and OAuth sign-ins: OpenAI/Codex,
	// Claude Subscription, GitHub Copilot) and models.json (Custom API
	// providers and pinned models).
	AgentDir string
	// Model is the chat's active model: "deepseek-v4-flash", or
	// "provider/model" for another provider. Its provider is preferred.
	Model string
	// AuxModel is Settings' fast auxiliary slot, tried first when set.
	AuxModel string
	// Keys are the API keys Settings holds, by pi-go provider ID
	// (deepseek, anthropic, google, openrouter).
	Keys map[string]string
}

// streamFunc is Registry.Stream, replaceable in tests.
type streamFunc func(ctx context.Context, model ai.Model, tx ai.TranscriptContext, opts ai.StreamOptions) *ai.EventStream

// errNoSuggestModel says no configured provider can answer: the caller
// falls back to its local, model-free suggestions.
var errNoSuggestModel = errors.New("suggester unavailable: no configured provider or model")

// Suggester implements agent.Suggester on pi-go's registry of every
// built-in provider plus the user's auth.json and models.json. It picks a
// fast model of whichever provider is configured (see candidates) and
// runs it with Reasoning=ThinkingOff for sub-second, low-token prompt
// suggestions.
type Suggester struct {
	mu         sync.RWMutex
	apiKey     string // the DeepSeek key of the first-run setup
	reg        *ai.Registry
	cfg        SuggestConfig
	loadedDir  string // the AgentDir whose auth.json and models.json are loaded
	stream     streamFunc
	baseURL    string // optional test override
	draftCache map[string]draftCacheEntry

	replies replyCache
}

// NewSuggester builds a suggester over every built-in provider. apiKey is
// the DeepSeek key, when there is one; ConfigureSuggest tells it of the
// rest.
func NewSuggester(apiKey string) *Suggester {
	reg := ai.NewRegistry()
	builtins.Register(reg)
	return &Suggester{
		apiKey: apiKey,
		reg:    reg,
		stream: reg.Stream,
	}
}

// SetAPIKey updates the DeepSeek API key dynamically (e.g. after Setup).
func (s *Suggester) SetAPIKey(key string) {
	s.mu.Lock()
	s.apiKey = key
	s.mu.Unlock()
}

// ConfigureSuggest points the suggester at the user's providers: the
// agent folder's auth.json and models.json, the active and auxiliary
// models, and Settings' API keys. It is cheap to call before every
// suggestion: the files are loaded again only when the folder changes,
// and auth.json is re-read as each key is resolved.
func (s *Suggester) ConfigureSuggest(agentDir, model, auxModel string, keys map[string]string) {
	s.Configure(SuggestConfig{AgentDir: agentDir, Model: model, AuxModel: auxModel, Keys: keys})
}

// Configure is ConfigureSuggest with the config as one value.
func (s *Suggester) Configure(cfg SuggestConfig) {
	cfg.AgentDir = strings.TrimSpace(cfg.AgentDir)
	cfg.Model = strings.TrimSpace(cfg.Model)
	cfg.AuxModel = strings.TrimSpace(cfg.AuxModel)
	keys := make(map[string]string, len(cfg.Keys))
	for id, k := range cfg.Keys {
		if id, k = strings.TrimSpace(id), strings.TrimSpace(k); id != "" && k != "" {
			keys[id] = k
		}
	}
	cfg.Keys = keys
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	if cfg.AgentDir == "" {
		return
	}
	// models.json may have changed (a Custom API provider added in
	// Settings): load it each time. It is a small local file.
	_ = s.reg.LoadModelsJSON(filepath.Join(cfg.AgentDir, "models.json"))
	if s.loadedDir == cfg.AgentDir && s.reg.AuthStorage() != nil {
		return
	}
	if store, err := ai.LoadAuthStorage(filepath.Join(cfg.AgentDir, "auth.json")); err == nil {
		s.reg.SetAuthStorage(store)
		s.loadedDir = cfg.AgentDir
	}
}

// fastScore ranks a model ID by how likely it is the provider's small,
// fast one: suggestions want an answer in a second, not the best prose.
func fastScore(id string) int {
	id = strings.ToLower(id)
	score := 0
	for _, w := range []string{"flash-lite", "nano"} {
		if strings.Contains(id, w) {
			score += 6
		}
	}
	for _, w := range []string{"flash", "haiku", "mini", "lite", "small", "fast", "instant", "spark"} {
		if strings.Contains(id, w) {
			score += 4
		}
	}
	for _, w := range []string{"pro", "opus", "max", "ultra", "reasoner", "thinking", "deep-research", "image", "audio", "embed", "tts"} {
		if strings.Contains(id, w) {
			score -= 5
		}
	}
	return score
}

// fastModelOf is the provider's fastest-looking model, if any looks fast.
func fastModelOf(models []ai.Model, provider string) (ai.Model, bool) {
	var best ai.Model
	bestScore := 0
	for _, m := range models {
		if m.Provider != provider {
			continue
		}
		if sc := fastScore(m.ID); sc > bestScore {
			best, bestScore = m, sc
		}
	}
	return best, bestScore > 0
}

// keyFor is the credential to send to provider: Settings' key, else what
// auth.json holds (an API key, or an OAuth token, refreshed when it has
// expired), else models.json's.
func (s *Suggester) keyFor(ctx context.Context, cfg SuggestConfig, legacyKey, provider string) string {
	if k := cfg.Keys[provider]; k != "" {
		return k
	}
	if provider == deepseek.ProviderID && strings.TrimSpace(legacyKey) != "" {
		return legacyKey
	}
	if store := s.reg.AuthStorage(); store != nil {
		_ = store.Reload()
		if k, ok, err := store.ResolveOrRefreshKey(ctx, provider, nil); err == nil && ok && k != "" {
			return k
		}
		if k, ok := store.ResolveKey(provider, nil); ok && k != "" {
			return k
		}
	}
	return s.reg.ResolveAPIKey(provider, "", map[string]string{})
}

type suggestCandidate struct {
	model ai.Model
	key   string
}

// candidates are the models to try, best first:
//  1. Settings' auxiliary model, as given;
//  2. the active provider's fast model, then the active model itself;
//  3. DeepSeek Flash, with the setup's key;
//  4. the fast model (else the first) of every other provider that has a
//     credential: OpenAI/Codex OAuth, Anthropic, Claude Subscription,
//     Google Gemini, OpenRouter, GitHub Copilot, a Custom API.
//
// Only models whose provider has a credential are returned.
func (s *Suggester) candidates(ctx context.Context) []suggestCandidate {
	s.mu.RLock()
	cfg, legacyKey := s.cfg, s.apiKey
	s.mu.RUnlock()

	all := s.reg.AllModels()
	var out []suggestCandidate
	seen := map[string]bool{}
	keys := map[string]string{}
	keyOf := func(provider string) string {
		k, ok := keys[provider]
		if !ok {
			k = s.keyFor(ctx, cfg, legacyKey, provider)
			keys[provider] = k
		}
		return k
	}
	add := func(m ai.Model, ok bool) {
		id := m.Provider + "/" + m.ID
		if !ok || seen[id] {
			return
		}
		k := keyOf(m.Provider)
		if k == "" {
			return
		}
		seen[id] = true
		out = append(out, suggestCandidate{model: m, key: k})
	}
	// named are the models a Settings model name means: "provider/model"
	// of a registered provider, else every provider's model of that ID
	// (Settings keeps a bare ID for whichever provider is signed in).
	named := func(name string) []ai.Model {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		if p, id, ok := strings.Cut(name, "/"); ok && p != "" && id != "" {
			if _, has := s.reg.Provider(p); has {
				if m, ok := s.reg.ResolveModel(p, id); ok {
					return []ai.Model{m}
				}
				return nil
			}
		}
		var out []ai.Model
		for _, m := range all {
			if strings.EqualFold(m.ID, name) {
				out = append(out, m)
			}
		}
		return out
	}

	for _, m := range named(cfg.AuxModel) {
		add(m, true)
	}
	active := named(cfg.Model)
	for _, m := range active {
		if keyOf(m.Provider) != "" {
			add(fastModelOf(all, m.Provider))
		}
	}
	for _, m := range active {
		add(m, true)
	}
	add(s.reg.ResolveModel(deepseek.ProviderID, "deepseek-v4-flash"))
	var providers []string
	first := map[string]ai.Model{}
	for _, m := range all {
		if _, ok := first[m.Provider]; !ok {
			first[m.Provider] = m
			providers = append(providers, m.Provider)
		}
	}
	for _, p := range providers {
		if fm, ok := fastModelOf(all, p); ok {
			add(fm, true)
		} else {
			add(first[p], true)
		}
	}
	return out
}

// Available reports whether some configured provider can answer.
func (s *Suggester) Available() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return len(s.candidates(ctx)) > 0
}

// CallModel exposes the lightweight fast-model runner for Knowledge-Wiki
// Analyzer->Organizer compilation and Dreaming passes.
func (s *Suggester) CallModel(ctx context.Context, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	return s.call(ctx, sysPrompt, userPrompt, maxTokens)
}

// suggestAttempts is how many providers one call tries: the preferred
// one, and one more when it fails (a signed-out OAuth, a plan without the
// model). A provider that failed is not asked again with another model.
const suggestAttempts = 2

func (s *Suggester) call(ctx context.Context, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	cands := s.candidates(ctx)
	if len(cands) == 0 {
		return "", errNoSuggestModel
	}
	var lastErr error
	failed := map[string]bool{}
	for _, c := range cands {
		if len(failed) >= suggestAttempts || ctx.Err() != nil {
			break
		}
		if failed[c.model.Provider] {
			continue
		}
		out, err := s.callModel(ctx, c, sysPrompt, userPrompt, maxTokens)
		if err == nil {
			return out, nil
		}
		failed[c.model.Provider] = true
		lastErr = err
	}
	if lastErr == nil {
		lastErr = ctx.Err()
	}
	return "", lastErr
}

func (s *Suggester) callModel(ctx context.Context, c suggestCandidate, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	s.mu.RLock()
	base, stream := s.baseURL, s.stream
	s.mu.RUnlock()
	mdl := c.model
	if base != "" {
		mdl.BaseURL = base
	}
	tx := ai.NormalizeContext(sysPrompt, nil, []ai.Message{
		ai.NewUserTextMessage(userPrompt),
	})
	events := stream(ctx, mdl, tx, ai.StreamOptions{
		APIKey:    c.key,
		Reasoning: ai.ThinkingOff,
		MaxTokens: maxTokens,
	})
	var sb strings.Builder
	for ev := range events.Events() {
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

// ==================== One answer per turn: single-flight + LRU ====================

// repliesCacheSize is how many turns' suggestions are kept: a reopened
// chat, or the panel and the Console asking of the same turn, costs
// nothing.
const repliesCacheSize = 256

type replyCall struct {
	done chan struct{}
	res  agent.NextSuggestions
	err  error
}

// replyCache keeps a turn's suggestions by the turn's text, and has a
// second asker of a turn still being written wait for the first.
type replyCache struct {
	mu       sync.Mutex
	cache    map[string]agent.NextSuggestions
	order    []string // least recently used first
	inflight map[string]*replyCall
}

// replyKey names a turn: SHA-1 of what the user asked and what the agent
// answered.
func replyKey(ask, reply string) string {
	sum := sha1.Sum([]byte(strings.TrimSpace(ask) + "\x00" + strings.TrimSpace(reply)))
	return hex.EncodeToString(sum[:])
}

func (c *replyCache) get(key string) (agent.NextSuggestions, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	res, ok := c.cache[key]
	if ok {
		c.touch(key)
	}
	return res, ok
}

// touch makes key the most recently used.
func (c *replyCache) touch(key string) {
	for i, k := range c.order {
		if k == key {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	c.order = append(c.order, key)
}

func (c *replyCache) put(key string, res agent.NextSuggestions) {
	if c.cache == nil {
		c.cache = map[string]agent.NextSuggestions{}
	}
	c.cache[key] = res
	c.touch(key)
	for len(c.order) > repliesCacheSize {
		delete(c.cache, c.order[0])
		c.order = c.order[1:]
	}
}

// do returns key's kept answer, or waits for the call already writing it,
// or runs write. Only an answer the model made is kept.
func (c *replyCache) do(ctx context.Context, key string, write func() (agent.NextSuggestions, error)) (agent.NextSuggestions, error) {
	if res, ok := c.get(key); ok {
		return res, nil
	}
	c.mu.Lock()
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.res, call.err
		case <-ctx.Done():
			return agent.NextSuggestions{}, ctx.Err()
		}
	}
	if c.inflight == nil {
		c.inflight = map[string]*replyCall{}
	}
	call := &replyCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	call.res, call.err = write()

	c.mu.Lock()
	delete(c.inflight, key)
	if call.err == nil {
		c.put(key, call.res)
	}
	c.mu.Unlock()
	close(call.done)
	return call.res, call.err
}

// turnOf is the turn a context ends with: what the user last asked and
// what the agent answered.
func turnOf(sctx agent.SuggestContext) (ask, reply string) {
	n := len(sctx.RecentTurns)
	switch {
	case n >= 2:
		return sctx.RecentTurns[n-2], sctx.RecentTurns[n-1]
	case n == 1:
		return "", sctx.RecentTurns[0]
	}
	return "", ""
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

const nextPromptSystem = `You suggest what the user of Agent Lite is most likely to send next. Your suggestions appear as tap-to-send reply pills above the message box after the assistant finishes its turn, with an optional highlighter quote ("highlight_quote") marking the ONE sentence in the latest assistant reply that needs the user's decision.

Return ONLY valid JSON matching:
{"ghost":"<optional 1 concise next prompt, or empty>","highlight_quote":"<exact verbatim substring from latest assistant reply, or empty string>","items":[{"prompt":"<the full reply>","lead":"<bold core choice>","tail":"<optional quieter continuation>","recommended":false}]}

"items": write 0 to 3 replies. Each is a complete message the user could send as is, in the user's own voice, addressed to the assistant — for example "Run the tests", "Push it and open a PR", "Why did the first approach fail?", "好，提交吧", "改成用环境变量配置".
- Ground every reply in the assistant's last message: answer the question it asked, accept what it offered to do, pick one of the options it listed, or ask for the obvious next step.
- When the assistant asked a question or listed options, the replies answer it: one reply per option, the most likely first.
- Never copy a sentence or clause of the assistant's message as a reply. A reply is what the user says back, not what the assistant said.
- Ultra-short: at most 12 English words (about 20 characters in Chinese or Japanese). Plain text, no markdown, no quotes, no trailing period.
- No filler: no thanks, praise, "OK", "summarize", "tell me more", or bare "continue" — unless the assistant stopped mid-task and is waiting for the go-ahead.
- When the turn is complete and nothing naturally follows (the assistant answered and asked or offered nothing), return "items": []. Zero replies is a good answer; never pad.
- Write in the language the user writes in (their last message); if it is missing, the language of the assistant's message.
- Split each reply into "lead" (the bold core stance or action) + "tail" (an optional quieter detail); lead + tail must equal prompt exactly, or leave tail empty for a short reply.
- Mark AT MOST ONE item "recommended": true, and ONLY when a genuine user choice or decision exists and one answer is clearly the recommended one (especially when "highlight_quote" is non-empty).

"highlight_quote":
- ONLY populate when the latest assistant reply genuinely asks the user to make a decision, confirm a next step, choose between options, or manually perform an action (e.g. a button, an authorization or a testing step buried in a long reply).
- MUST be an EXACT verbatim substring (8 to 110 chars, a single sentence or clause, no newlines) copied character-for-character from the latest assistant reply. NEVER paraphrase or invent text!
- Leave "" for routine informational answers, completed summaries, or casual replies with no blocking user decision or action.

"ghost": an optional concise inline prompt (<= 22 Chinese chars or <= 55 English chars) offering a DISTINCT angle from "items". Leave "" when "items" is empty.

- NEVER suggest repeating an action ALREADY listed under "Already completed in the latest turn".
- NEVER suggest switching to a theme/setting ALREADY active (check "Current appearance theme").
- Never invent private info. Output raw JSON only, no markdown fences.`

// SuggestNext generates Layer 1 reply suggestions for the turn a context
// ends with: 0 to 3 ultra-short replies in the user's voice, an optional
// highlight_quote, and an optional ghost prompt. A turn is answered once:
// its suggestions are kept by the turn's text (a 256-entry LRU), and
// askers of a turn still being written share the one call.
//
// A nil error means the model answered, even with no items: nothing
// follows naturally, and the caller shows none. An error means no model
// could answer (none configured, or the call failed): only then may a
// caller fall back to its local, model-free suggestions.
func (s *Suggester) SuggestNext(ctx context.Context, sctx agent.SuggestContext) (agent.NextSuggestions, error) {
	res, _, err := s.SuggestNextMade(ctx, sctx)
	return res, err
}

// SuggestNextMade is SuggestNext, saying outright whether the model
// answered (made): true with zero items is "show nothing", false is "no
// model: fall back".
func (s *Suggester) SuggestNextMade(ctx context.Context, sctx agent.SuggestContext) (res agent.NextSuggestions, made bool, err error) {
	ask, reply := turnOf(sctx)
	write := func() (agent.NextSuggestions, error) {
		lang := "English"
		if sctx.Chinese {
			lang = "Chinese"
		}
		userMsg := fmt.Sprintf("Preferred language: %s\n%s\nThe user's likely next replies (0 to 3) and optional highlight_quote, as JSON:", lang, formatSuggestContext(sctx))
		raw, err := s.call(ctx, nextPromptSystem, userMsg, 280)
		if err != nil {
			return agent.NextSuggestions{}, err
		}
		return parseNextSuggestions(raw)
	}
	if strings.TrimSpace(reply) == "" {
		res, err = write()
	} else {
		res, err = s.replies.do(ctx, replyKey(ask, reply), write)
	}
	if err != nil {
		return agent.NextSuggestions{}, false, err
	}
	// The cache hands out one value to many askers: give each its own items.
	res.Items = append([]agent.NextStep(nil), res.Items...)
	return res, true, nil
}

// Reply pills are ultra-short: at most about 12 English words, or about
// 20 Chinese characters. A longer one is the assistant's sentence, not the
// user's answer, and is dropped rather than cut mid-thought.
const (
	replyMaxWords    = 14 // 12, with a little grace for articles
	replyMaxCJKRunes = 26 // ~20, with a little grace for punctuation
	replyMaxRunes    = 72
)

var (
	replyMdLink = regexp.MustCompile(`\[([^\]\n]*)\]\([^)\n]*\)`)
	replyMdMark = regexp.MustCompile("\\*\\*(.+?)\\*\\*|__(.+?)__|~~(.+?)~~|`([^`\n]*)`")
	replyLead   = regexp.MustCompile(`^(?:[-*•>]\s*|\d+[.)、]\s*)`)
)

const replyQuotes = "\"'“”‘’「」『』"

// cleanReply is one line of plain text, without the quotes, list mark,
// markdown or trailing period a model may add.
func cleanReply(t string) string {
	t = strings.Join(strings.Fields(t), " ")
	// Markup first: "**Run it**" is bold, not a list item starting with "*".
	t = replyMdLink.ReplaceAllString(t, "$1")
	t = replyMdMark.ReplaceAllString(t, "$1$2$3$4")
	t = replyLead.ReplaceAllString(t, "")
	t = strings.Trim(t, replyQuotes+" ")
	t = strings.TrimRight(t, ".。")
	return strings.TrimSpace(t)
}

func hasCJK(s string) bool {
	for _, r := range s {
		if (r >= 0x3040 && r <= 0x30FF) || (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0xAC00 && r <= 0xD7AF) {
			return true
		}
	}
	return false
}

// replyTooLong reports whether a reply is longer than a quick reply.
func replyTooLong(p string) bool {
	n := utf8.RuneCountInString(p)
	if n > replyMaxRunes {
		return true
	}
	if hasCJK(p) {
		return n > replyMaxCJKRunes
	}
	return len(strings.Fields(p)) > replyMaxWords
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
		p := cleanReply(it.Prompt)
		lead := sanitizeLine(it.Lead, 48)
		tail := sanitizeLine(it.Tail, 48)
		if p == "" && lead != "" {
			p = cleanReply(lead + tail)
		}
		if utf8.RuneCountInString(p) < 2 || replyTooLong(p) || seen[strings.ToLower(p)] {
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
