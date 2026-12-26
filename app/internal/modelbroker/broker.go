package modelbroker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/acp"
	"pi-go/pkg/ai/builtins"
	"pi-go/pkg/ai/deepseek"
)

const (
	flashModel      = "deepseek-v4-flash"
	proModel        = "deepseek-v4-pro"
	jsonInstruction = "Return only a valid JSON object, without Markdown fences or commentary."
)

type FallbackFunc = func(ctx context.Context, system, input string, maxTokens int) (string, error)

type Config struct {
	APIKey               string
	DefaultModel         string
	VisionModel          string
	GlobalConcurrency    int
	PerModuleConcurrency int
	RPM                  int
	DefaultDailyTokens   int
	MaxInputChars        int
	MaxOutputTokens      int
	RequestTimeout       time.Duration
	StreamTimeout        time.Duration
	BaseURL              string
	StreamFunc           ai.StreamFn // replaces Registry.Stream, with the same credential policy
	FallbackFunc         FallbackFunc
	Now                  func() time.Time

	// AuthPath is <agentDir>/auth.json. When set, API keys and OAuth sign-ins stored there
	// (Anthropic, Google, OpenRouter, OpenAI, Claude Subscription, GitHub Copilot) let a
	// provider-qualified DefaultModel such as "anthropic/claude-sonnet-5-6" be served.
	AuthPath string
	// ProviderKeys are API keys by provider ID. They win over AuthPath. A value may hold
	// several keys separated by commas or new lines; pi-go fails over between them.
	ProviderKeys map[string]string
}

// HostBroker keeps credentials, admission and usage local to the host.
type HostBroker struct {
	reg     *ai.Registry
	mu      sync.Mutex
	cfg     Config
	global  chan struct{}
	modules map[string]*moduleUsage
}

var _ Broker = (*HostBroker)(nil)

type moduleUsage struct {
	active int
	starts []time.Time
	day    string
	used   int // includes reservations for in-flight requests
}

func NewHostBroker(cfg Config) *HostBroker {
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.DefaultModel = defaultModel(cfg.DefaultModel)
	if cfg.GlobalConcurrency <= 0 {
		cfg.GlobalConcurrency = 3
	}
	if cfg.PerModuleConcurrency <= 0 {
		cfg.PerModuleConcurrency = 1
	}
	if cfg.RPM <= 0 {
		cfg.RPM = 10
	}
	if cfg.DefaultDailyTokens <= 0 {
		cfg.DefaultDailyTokens = 50000
	}
	if cfg.MaxInputChars <= 0 {
		cfg.MaxInputChars = 32000
	}
	if cfg.MaxOutputTokens <= 0 {
		cfg.MaxOutputTokens = 2048
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 30 * time.Second
	}
	if cfg.StreamTimeout <= 0 {
		cfg.StreamTimeout = 120 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	// Every built-in HTTP driver and provider, with Antigravity ACP between the core and the
	// extended set, as in pi-go's own default registry.
	reg := ai.NewRegistry()
	builtins.RegisterCore(reg)
	acp.Register(reg)
	builtins.RegisterExtended(reg)
	cfg.AuthPath = strings.TrimSpace(cfg.AuthPath)
	if cfg.AuthPath != "" {
		if store, err := ai.LoadAuthStorage(cfg.AuthPath); err == nil {
			reg.SetAuthStorage(store)
		}
	}
	keys := make(map[string]string, len(cfg.ProviderKeys))
	for id, key := range cfg.ProviderKeys {
		if id, key = strings.TrimSpace(id), normalizeKeys(key); id != "" && key != "" {
			keys[id] = key
		}
	}
	cfg.ProviderKeys = keys
	if cfg.StreamFunc == nil {
		cfg.StreamFunc = reg.Stream
	}
	return &HostBroker{
		reg: reg, cfg: cfg,
		global:  make(chan struct{}, cfg.GlobalConcurrency),
		modules: make(map[string]*moduleUsage),
	}
}

func New(cfg Config) *HostBroker { return NewHostBroker(cfg) }

func defaultModel(id string) string {
	if id = strings.TrimSpace(id); id == "" {
		return flashModel
	}
	return id
}

func (b *HostBroker) SetAPIKey(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cfg.APIKey = strings.TrimSpace(key)
}

// SetProviderKey sets, or with an empty key removes, the API key used for providerID.
func (b *HostBroker) SetProviderKey(providerID, key string) {
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		return
	}
	if providerID == deepseek.ProviderID {
		b.SetAPIKey(ai.PrimaryAPIKey(key))
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	// Config values are handed out by copy, so the map is replaced, never changed in place.
	next := make(map[string]string, len(b.cfg.ProviderKeys)+1)
	for id, k := range b.cfg.ProviderKeys {
		next[id] = k
	}
	if key = normalizeKeys(key); key == "" {
		delete(next, providerID)
	} else {
		next[providerID] = key
	}
	b.cfg.ProviderKeys = next
}

// SetAuthPath points the broker at <agentDir>/auth.json (see Config.AuthPath).
func (b *HostBroker) SetAuthPath(path string) {
	path = strings.TrimSpace(path)
	b.mu.Lock()
	b.cfg.AuthPath = path
	b.mu.Unlock()
	if path == "" {
		b.reg.SetAuthStorage(nil)
		return
	}
	if store, err := ai.LoadAuthStorage(path); err == nil {
		b.reg.SetAuthStorage(store)
	}
}

// normalizeKeys turns a key field with several keys into pi-go's comma-separated form.
func normalizeKeys(v string) string {
	return strings.Join(ai.SplitAPIKeys(v), ",")
}

// providerKey returns the credential to send to providerID: a configured key, else what
// auth.json holds (an API key, or an OAuth access token that has not expired). The process
// environment is not consulted, so a stray variable never redirects host traffic.
func (b *HostBroker) providerKey(cfg Config, providerID string) string {
	if key := cfg.ProviderKeys[providerID]; key != "" {
		return key
	}
	store := b.reg.AuthStorage()
	if store == nil {
		return ""
	}
	_ = store.Reload()
	key, _ := store.ResolveKey(providerID, nil)
	return key
}

// qualified resolves a "provider/model" ID of a provider other than DeepSeek that has a
// credential. OpenRouter model IDs contain a slash themselves, so only the first one splits.
func (b *HostBroker) qualified(cfg Config, id string) (ai.Model, string, bool) {
	providerID, modelID, found := strings.Cut(strings.TrimSpace(id), "/")
	if !found || providerID == "" || modelID == "" || providerID == deepseek.ProviderID {
		return ai.Model{}, "", false
	}
	model, ok := b.reg.ResolveModel(providerID, modelID)
	if !ok {
		return ai.Model{}, "", false
	}
	key := b.providerKey(cfg, providerID)
	return model, key, key != ""
}

func (b *HostBroker) SetDefaultModel(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cfg.DefaultModel = defaultModel(id)
}

func (b *HostBroker) SetVisionModel(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cfg.VisionModel = strings.TrimSpace(id)
}

func (b *HostBroker) SetFallbackFunc(fn FallbackFunc) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cfg.FallbackFunc = fn
}

func (b *HostBroker) config() Config {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cfg
}

func allowed(c Caller, tier Tier) bool {
	if len(c.AllowedTiers) == 0 {
		return tier == TierFast || tier == TierDefault
	}
	return slices.Contains(c.AllowedTiers, tier)
}

func (cfg Config) outputLimit(c Caller, requested int) int {
	limit := cfg.MaxOutputTokens
	if c.MaxOutputTokens > 0 {
		limit = min(limit, c.MaxOutputTokens)
	}
	if requested > 0 {
		limit = min(limit, requested)
	}
	return limit
}

func (cfg Config) dailyLimit(limit int) int {
	if limit > 0 {
		return limit
	}
	return cfg.DefaultDailyTokens
}

func (b *HostBroker) resolve(cfg Config, tier Tier) (ai.Model, bool) {
	model, _, ok := b.resolveWithKey(cfg, tier)
	return model, ok
}

// resolveWithKey picks the model for tier and the credential to call it with. An empty key
// with ok means the host fallback.
//
// The user's default model is served by its own provider when that provider has a
// credential. The fast, quality and vision tiers stay on DeepSeek while it has a key, and
// follow the default model's provider when it has none.
func (b *HostBroker) resolveWithKey(cfg Config, tier Tier) (ai.Model, string, bool) {
	if tier == TierDefault || cfg.APIKey == "" {
		id := cfg.DefaultModel
		if tier == TierVision && strings.TrimSpace(cfg.VisionModel) != "" {
			id = cfg.VisionModel
		}
		if model, key, ok := b.qualified(cfg, id); ok && (tier != TierVision || model.SupportsImages()) {
			return model, key, true
		}
	}
	model, ok := b.resolveDeepSeek(cfg, tier)
	return model, cfg.APIKey, ok
}

func (b *HostBroker) resolveDeepSeek(cfg Config, tier Tier) (ai.Model, bool) {
	if cfg.APIKey == "" && cfg.FallbackFunc != nil {
		return ai.Model{Provider: "host", ID: "fallback"}, true
	}
	id := cfg.DefaultModel
	switch tier {
	case TierFast:
		id = flashModel
	case TierQuality:
		id = proModel
	case TierVision:
		if strings.TrimSpace(cfg.VisionModel) != "" {
			id = strings.TrimSpace(cfg.VisionModel)
		} else {
			id = flashModel
		}
	}
	model, ok := b.reg.ResolveModel(deepseek.ProviderID, id)
	if tier == TierVision {
		if !ok || !model.SupportsImages() {
			if dm, dok := b.reg.ResolveModel(deepseek.ProviderID, cfg.DefaultModel); dok && dm.SupportsImages() {
				model, ok = dm, true
				id = dm.ID
			} else if fm, fok := b.reg.ResolveModel(deepseek.ProviderID, flashModel); fok && fm.SupportsImages() {
				model, ok = fm, true
				id = fm.ID
			} else if !ok {
				id = cfg.DefaultModel
				model, ok = b.reg.ResolveModel(deepseek.ProviderID, id)
			}
		}
	} else if !ok && tier == TierQuality {
		id = cfg.DefaultModel
		model, ok = b.reg.ResolveModel(deepseek.ProviderID, id)
	}
	if !ok {
		return ai.Model{Provider: deepseek.ProviderID, ID: id}, false
	}
	if cfg.BaseURL != "" {
		model.BaseURL = cfg.BaseURL
	}
	return model, cfg.APIKey != ""
}

func (b *HostBroker) Capabilities(_ context.Context, c Caller) Capabilities {
	cfg := b.config()
	caps := Capabilities{
		MaxInputChars: cfg.MaxInputChars, MaxOutputTokens: cfg.outputLimit(c, 0),
		DailyTokenLimit: cfg.dailyLimit(c.DailyTokenLimit),
	}
	if strings.TrimSpace(c.ModuleID) == "" {
		return caps
	}
	for _, tier := range []Tier{TierFast, TierDefault, TierQuality, TierVision} {
		if !allowed(c, tier) {
			continue
		}
		model, ok := b.resolve(cfg, tier)
		caps.Tiers = append(caps.Tiers, TierInfo{
			Tier: tier, Provider: model.Provider, Model: model.ID, Available: ok, MaxOutputTokens: caps.MaxOutputTokens,
		})
		caps.Available = caps.Available || ok
	}
	return caps
}

// The sliding minute and active slots survive midnight. Only the token
// counter belongs to a calendar day, in the host clock's location.
func (m *moduleUsage) refresh(now time.Time) {
	if day := now.Format(time.DateOnly); m.day != day {
		m.day, m.used = day, 0
	}
	cutoff := now.Add(-time.Minute)
	for len(m.starts) > 0 && !m.starts[0].After(cutoff) {
		m.starts = m.starts[1:]
	}
}

func (b *HostBroker) Usage(moduleID string, dailyLimit int) UsageSnapshot {
	moduleID = strings.TrimSpace(moduleID)
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.cfg.Now()
	m := b.modules[moduleID]
	if m == nil {
		m = &moduleUsage{}
	}
	m.refresh(now)
	limit := b.cfg.dailyLimit(dailyLimit)
	return UsageSnapshot{
		ModuleID: moduleID, Day: m.day, UsedTokens: m.used, DailyTokenLimit: limit,
		RemainingTokens: max(0, limit-m.used), RequestsMinute: len(m.starts), RPM: b.cfg.RPM,
		ResetAt: time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location()),
	}
}

// reserve commits all limits together. Rejected requests consume no slots,
// tokens or RPM. Settlement is tied to the day on which the call started.
func (b *HostBroker) reserve(c Caller, input, output int) (func(int), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.cfg.Now()
	m := b.modules[c.ModuleID]
	if m == nil {
		m = &moduleUsage{}
		b.modules[c.ModuleID] = m
	}
	m.refresh(now)
	if m.active >= b.cfg.PerModuleConcurrency || len(m.starts) >= b.cfg.RPM {
		return nil, ErrRateLimited
	}
	if b.cfg.dailyLimit(c.DailyTokenLimit)-m.used-input < output {
		return nil, ErrQuotaExceeded
	}
	select {
	case b.global <- struct{}{}:
	default:
		return nil, ErrRateLimited
	}
	day := m.day
	m.active++
	m.starts = append(m.starts, now)
	m.used += input + output
	return func(actual int) {
		b.mu.Lock()
		defer b.mu.Unlock()
		<-b.global
		m.active--
		if m.day == day {
			m.used += actual - (input + output)
		}
	}, nil
}

const (
	maxImagesPerMessage = 16
	maxImagePayloadSize = 12 << 20
)

func estimateBrokerImageTokens(byteLen int) int {
	est := byteLen / 750
	if est < 256 {
		return 256
	}
	if est > 1600 {
		return 1600
	}
	return est
}

func detectBrokerImageMIME(raw []byte) string {
	ct := http.DetectContentType(raw)
	if idx := strings.IndexByte(ct, ';'); idx > 0 {
		ct = strings.TrimSpace(ct[:idx])
	}
	if strings.HasPrefix(ct, "image/") {
		return ct
	}
	return "image/png"
}

func parseBrokerImageDataURL(raw string) (mime, b64 string, decodedBytes int, ok bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(s), "data:image/") {
		return "", "", 0, false
	}
	semi := strings.Index(s, ";base64,")
	if semi < 0 {
		return "", "", 0, false
	}
	mime = strings.ToLower(strings.TrimSpace(s[len("data:"):semi]))
	if !strings.HasPrefix(mime, "image/") || len(mime) <= len("image/") {
		return "", "", 0, false
	}
	b64 = strings.TrimSpace(s[semi+len(";base64,"):])
	if b64 == "" {
		return "", "", 0, false
	}
	decoded, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(b64, "="))
		if err != nil || len(decoded) == 0 {
			return "", "", 0, false
		}
		b64 = base64.StdEncoding.EncodeToString(decoded)
	}
	if len(decoded) == 0 || len(decoded) > maxImagePayloadSize {
		return "", "", 0, false
	}
	return mime, b64, len(decoded), true
}

func prepare(cfg Config, req ChatRequest) (ai.TranscriptContext, int, error) {
	if len(req.Messages) == 0 || req.MaxOutputTokens < 0 {
		return ai.TranscriptContext{}, 0, ErrInvalidRequest
	}
	if t := req.Temperature; t != nil && (math.IsNaN(*t) || *t < 0 || *t > 2) {
		return ai.TranscriptContext{}, 0, ErrInvalidRequest
	}
	chars := utf8.RuneCountInString(req.System)
	extraImageTokens := 0
	var systems []string
	if req.System != "" {
		systems = append(systems, req.System)
	}
	var messages []ai.Message
	for _, msg := range req.Messages {
		chars += utf8.RuneCountInString(msg.Content)
		if chars > cfg.MaxInputChars {
			return ai.TranscriptContext{}, 0, ErrInvalidRequest
		}
		hasImages := len(msg.Images) > 0 || len(msg.ImageDataURLs) > 0
		if hasImages && msg.Role != "user" {
			return ai.TranscriptContext{}, 0, ErrInvalidRequest
		}
		switch msg.Role {
		case "system":
			systems = append(systems, msg.Content)
		case "user":
			if !hasImages {
				messages = append(messages, ai.NewUserTextMessage(msg.Content))
				continue
			}
			if len(msg.Images)+len(msg.ImageDataURLs) > maxImagesPerMessage {
				return ai.TranscriptContext{}, 0, ErrInvalidRequest
			}
			blocks := make([]ai.ContentBlock, 0, 1+len(msg.Images)+len(msg.ImageDataURLs))
			if msg.Content != "" {
				blocks = append(blocks, ai.TextBlock(msg.Content))
			}
			for _, rawImg := range msg.Images {
				if len(rawImg) == 0 || len(rawImg) > maxImagePayloadSize {
					return ai.TranscriptContext{}, 0, ErrInvalidRequest
				}
				mime := detectBrokerImageMIME(rawImg)
				b64 := base64.StdEncoding.EncodeToString(rawImg)
				blocks = append(blocks, ai.ImageBlock(b64, mime))
				extraImageTokens += estimateBrokerImageTokens(len(rawImg))
			}
			for _, durl := range msg.ImageDataURLs {
				mime, b64, decLen, ok := parseBrokerImageDataURL(durl)
				if !ok {
					return ai.TranscriptContext{}, 0, ErrInvalidRequest
				}
				blocks = append(blocks, ai.ImageBlock(b64, mime))
				extraImageTokens += estimateBrokerImageTokens(decLen)
			}
			messages = append(messages, ai.NewUserBlocksMessage(blocks))
		case "assistant":
			messages = append(messages, ai.Message{
				Role: ai.RoleAssistant, ContentIsBlocks: true, StopReason: ai.StopComplete,
				Content: []ai.ContentBlock{{Type: ai.ContentText, Text: msg.Content}},
			})
		default:
			return ai.TranscriptContext{}, 0, ErrInvalidRequest
		}
	}
	if req.ResponseFormat != nil {
		switch req.ResponseFormat.Type {
		case "", "text":
		case "json_object":
			systems = append(systems, jsonInstruction)
			chars += len(jsonInstruction)
		default:
			return ai.TranscriptContext{}, 0, ErrInvalidRequest
		}
	}
	// Without provider usage, conservatively count one token per Unicode
	// character, including structured-output instructions and attached images.
	chars += max(0, len(systems)-1)*2 + extraImageTokens
	return ai.NormalizeContext(strings.Join(systems, "\n\n"), nil, messages), max(chars, 1), nil
}

func (b *HostBroker) Complete(ctx context.Context, c Caller, req ChatRequest) (ChatResponse, error) {
	resp, err := b.run(ctx, c, req, nil)
	if err != nil {
		return ChatResponse{}, err
	}
	if req.ResponseFormat != nil && req.ResponseFormat.Type == "json_object" {
		resp.Text = stripFence(resp.Text)
		if !json.Valid([]byte(resp.Text)) {
			return ChatResponse{}, ErrInvalidStructuredOutput
		}
	}
	return resp, nil
}

func stripFence(text string) string {
	text = strings.TrimSpace(text)
	const fence = "```"
	if len(text) >= 2*len(fence) && strings.HasPrefix(text, fence) && strings.HasSuffix(text, fence) {
		text = strings.TrimSpace(text[len(fence) : len(text)-len(fence)])
		if len(text) >= 4 && strings.EqualFold(text[:4], "json") {
			text = strings.TrimSpace(text[4:])
		}
	}
	return text
}

func (b *HostBroker) Stream(ctx context.Context, c Caller, req ChatRequest, emit func(ChatEvent) error) error {
	if emit == nil {
		return ErrInvalidRequest
	}
	resp, err := b.run(ctx, c, req, emit)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return emit(ChatEvent{Type: "done", Tier: resp.Tier, Model: resp.Model, Usage: &resp.Usage})
}

func (b *HostBroker) run(ctx context.Context, c Caller, req ChatRequest, emit func(ChatEvent) error) (ChatResponse, error) {
	var resp ChatResponse
	if err := ctx.Err(); err != nil {
		return resp, err
	}
	cfg := b.config()
	c.ModuleID = strings.TrimSpace(c.ModuleID)
	if c.ModuleID == "" {
		return resp, ErrPermissionDenied
	}
	if req.Tier == "" {
		req.Tier = TierDefault
	}
	switch req.Tier {
	case TierFast, TierDefault, TierQuality, TierVision:
	default:
		return resp, ErrInvalidRequest
	}
	if !allowed(c, req.Tier) {
		return resp, ErrPermissionDenied
	}
	tx, input, err := prepare(cfg, req)
	if err != nil {
		return resp, err
	}
	model, key, ok := b.resolveWithKey(cfg, req.Tier)
	if !ok {
		return resp, ErrModelUnavailable
	}
	limit := cfg.outputLimit(c, req.MaxOutputTokens)
	timeout := cfg.RequestTimeout
	if emit != nil {
		timeout = cfg.StreamTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	settle, err := b.reserve(c, input, limit)
	if err != nil {
		return resp, err
	}
	resp = ChatResponse{Tier: req.Tier, Model: model.ID, Usage: Usage{InputTokens: input, TotalTokens: input}}
	defer func() { settle(resp.Usage.TotalTokens) }()

	var stream *ai.EventStream
	if key == "" {
		stream = fallbackStream(ctx, cfg.FallbackFunc, tx, limit)
	} else {
		stream = cfg.StreamFunc(ctx, model, tx, ai.StreamOptions{
			APIKey: key, Temperature: req.Temperature, MaxTokens: limit, Reasoning: ai.ThinkingOff, Timeout: timeout,
		})
	}
	if stream == nil {
		return resp, ErrModelUnavailable
	}
	err = resp.consume(ctx, stream, emit)
	return resp, err
}

func (resp *ChatResponse) consume(ctx context.Context, stream *ai.EventStream, emit func(ChatEvent) error) error {
	var text strings.Builder
	delta := func(s string) error {
		if s == "" {
			return nil
		}
		n := utf8.RuneCountInString(s)
		resp.Usage.OutputTokens += n
		resp.Usage.TotalTokens += n
		if emit != nil {
			return emit(ChatEvent{Type: "delta", Text: s, Tier: resp.Tier, Model: resp.Model})
		}
		text.WriteString(s)
		return nil
	}
	events := stream.Events()
	// pi-go's forwarding goroutine can block on a full channel if an
	// interrupted consumer leaves queued deltas behind.
	defer func() {
		if events != nil {
			go func() {
				for range events {
				}
			}()
		}
	}()
	for events != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, open := <-events:
			if err := ctx.Err(); err != nil {
				return err
			}
			if !open {
				events = nil
				break
			}
			switch ev.Type {
			case ai.AssistantEventTextDelta:
				if err := delta(ev.Delta); err != nil {
					return err
				}
			case ai.AssistantEventError:
				resp.recordFailure(ev.Error)
				return ErrModelUnavailable
			case ai.AssistantEventToolCallStart, ai.AssistantEventToolCallDelta, ai.AssistantEventToolCallEnd:
				return ErrModelUnavailable
			}
		}
	}
	final := stream.Result()
	if final.StopReason == ai.StopError || final.StopReason == ai.StopAborted || final.StopReason == ai.StopToolUse || len(final.ToolCalls()) != 0 {
		resp.recordFailure(&final)
		return ErrModelUnavailable
	}
	var err error
	if resp.Usage.OutputTokens == 0 {
		err = delta(final.TextContent())
	}
	resp.recordUsage(final.Usage)
	if err != nil {
		return err
	}
	resp.Text = text.String()
	return ctx.Err()
}

// A failed call may report only prompt usage, or return partial text
// without emitting any deltas. Do not discard the generated portion.
func (resp *ChatResponse) recordFailure(msg *ai.Message) {
	if msg == nil {
		return
	}
	output := max(resp.Usage.OutputTokens, utf8.RuneCountInString(msg.TextContent()))
	resp.recordUsage(msg.Usage)
	if resp.Usage.OutputTokens == 0 {
		resp.Usage.OutputTokens = output
	}
	resp.Usage.TotalTokens = max(resp.Usage.TotalTokens, resp.Usage.InputTokens+resp.Usage.OutputTokens)
}

func (resp *ChatResponse) recordUsage(u *ai.Usage) {
	if u == nil {
		return
	}
	in := u.Input + u.CacheRead + u.CacheWrite
	total := max(u.TotalTokens, in+u.Output)
	if total > 0 {
		resp.Usage = Usage{InputTokens: in, OutputTokens: u.Output, TotalTokens: total}
	}
}

// Adapt a simple host callback to a single text delta. Keep single-turn input
// intact, and label turns when replaying a conversation.
func fallbackStream(ctx context.Context, fn FallbackFunc, tx ai.TranscriptContext, limit int) *ai.EventStream {
	var system string
	messages := tx.Messages
	if len(messages) > 0 && messages[0].Role == ai.RoleSystem {
		system = messages[0].TextContent()
		messages = messages[1:]
	}
	var input strings.Builder
	for i, msg := range messages {
		if i > 0 {
			input.WriteString("\n\n")
		}
		if len(messages) > 1 || msg.Role != ai.RoleUser {
			input.WriteString(string(msg.Role) + ": ")
		}
		input.WriteString(msg.TextContent())
	}
	stream := ai.NewEventStream(1)
	go func() {
		text, err := fn(ctx, system, input.String(), limit)
		final := ai.Message{Role: ai.RoleAssistant, RawText: text, StopReason: ai.StopComplete}
		if err != nil {
			final.StopReason = ai.StopError
		}
		stream.End(&final)
	}()
	return stream
}

// --- Role-Based Model Slot Helpers ---

func containsCJKRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

func sanitizeFastTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			s = t
			break
		}
	}
	for _, pfx := range []string{"Title:", "title:", "标题：", "标题:", "Topic:", "topic:"} {
		if strings.HasPrefix(s, pfx) {
			s = strings.TrimSpace(s[len(pfx):])
		}
	}
	// Strip quotes, markdown emphasis/headings, brackets, and punctuation.
	var cleaned []rune
	for _, r := range s {
		switch r {
		case '"', '\'', '`', '“', '”', '‘', '’', '«', '»', '《', '》', '【', '】',
			'[', ']', '(', ')', '{', '}', '*', '#', '_',
			'.', ',', '!', '?', ':', ';', '。', '，', '！', '？', '：', '；', '、', '…', '~', '～':
			continue
		case '\t', '\r', '\n':
			cleaned = append(cleaned, ' ')
		default:
			if unicode.IsControl(r) {
				continue
			}
			cleaned = append(cleaned, r)
		}
	}
	// Collapse consecutive spaces and leading/trailing dashes.
	fields := strings.Fields(string(cleaned))
	s = strings.Trim(strings.Join(fields, " "), "-—–/\\| ")
	if s == "" {
		return ""
	}

	runes := []rune(s)
	const maxTitleRunes = 14
	if len(runes) > maxTitleRunes {
		if containsCJKRune(s) {
			runes = runes[:maxTitleRunes]
		} else {
			// Prefer word-boundary cut within 14 chars when possible, otherwise hard-cut at 14 runes.
			cut := string(runes[:maxTitleRunes])
			if sp := strings.LastIndexByte(cut, ' '); sp >= 6 {
				cut = cut[:sp]
			}
			runes = []rune(strings.TrimSpace(cut))
		}
	}
	return strings.TrimSpace(string(runes))
}

// GenerateFastTitle generates a crisp 6–14 character conversation title without
// quotes or punctuation using TierFast (MaxOutputTokens: 32).
func GenerateFastTitle(ctx context.Context, b Broker, userText string, lang string) (string, error) {
	if b == nil {
		return "", ErrModelUnavailable
	}
	trimmed := strings.TrimSpace(userText)
	if trimmed == "" {
		return "", ErrInvalidRequest
	}
	if runes := []rune(trimmed); len(runes) > 800 {
		trimmed = string(runes[:800])
	}

	lowLang := strings.ToLower(strings.TrimSpace(lang))
	wantZh := strings.HasPrefix(lowLang, "zh") || (lowLang == "" && containsCJKRune(trimmed))
	sysPrompt := "Generate a crisp 6-14 character title summarizing the user's message. Output ONLY the plain title with NO quotes and NO punctuation."
	if wantZh {
		sysPrompt = "请将用户消息概括为 6 到 14 个字的简短中文标题。只输出纯标题文字，不要任何引号、书名号或标点符号。"
	}

	temp := 0.2
	caller := Caller{
		ModuleID:        "host.fast_title",
		CallerKind:      "native",
		AllowedTiers:    []Tier{TierFast, TierDefault},
		MaxOutputTokens: 32,
	}
	resp, err := b.Complete(ctx, caller, ChatRequest{
		Tier:            TierFast,
		System:          sysPrompt,
		Messages:        []Message{{Role: "user", Content: trimmed}},
		MaxOutputTokens: 32,
		Temperature:     &temp,
	})
	if err != nil {
		return "", err
	}
	title := sanitizeFastTitle(resp.Text)
	if title == "" {
		return "", ErrInvalidStructuredOutput
	}
	return title, nil
}

// GenerateFastTitle is a convenience method delegating to standalone GenerateFastTitle.
func (b *HostBroker) GenerateFastTitle(ctx context.Context, userText, lang string) (string, error) {
	return GenerateFastTitle(ctx, b, userText, lang)
}

// EvaluateVisualQA evaluates a UI description/OCR dump against a QA checklist
// using TierVision (falling back to TierDefault when text-only) and returns
// structured (passed, issues, err).
func EvaluateVisualQA(ctx context.Context, b Broker, descriptionOrOCR string, checklist string) (passed bool, issues []string, err error) {
	return EvaluateVisualQAWithImages(ctx, b, descriptionOrOCR, checklist)
}

// EvaluateVisualQAWithImages evaluates a UI description/OCR dump and optional
// raw PNG/JPEG screenshots against a QA checklist using TierVision.
func EvaluateVisualQAWithImages(ctx context.Context, b Broker, descriptionOrOCR string, checklist string, images ...[]byte) (passed bool, issues []string, err error) {
	if b == nil {
		return false, nil, ErrModelUnavailable
	}
	desc := strings.TrimSpace(descriptionOrOCR)
	var cleanImgs [][]byte
	for _, img := range images {
		if len(img) > 0 {
			cleanImgs = append(cleanImgs, img)
		}
	}
	if desc == "" && len(cleanImgs) == 0 {
		return false, nil, ErrInvalidRequest
	}
	chk := strings.TrimSpace(checklist)
	if chk == "" {
		chk = "Verify layout integrity, readable labels, absence of error states, and expected UI elements."
	}

	var prompt strings.Builder
	prompt.WriteString("Checklist:\n")
	prompt.WriteString(chk)
	if desc != "" {
		prompt.WriteString("\n\nObserved UI / OCR:\n")
		prompt.WriteString(desc)
	}

	temp := 0.0
	caller := Caller{
		ModuleID:        "host.visual_qa",
		CallerKind:      "native",
		AllowedTiers:    []Tier{TierVision, TierDefault, TierFast},
		MaxOutputTokens: 512,
	}
	req := ChatRequest{
		Tier:   TierVision,
		System: `Evaluate the UI state against the checklist. Return strictly JSON: {"passed": true|false, "issues": ["specific defect 1", ...]}. Use an empty array [] for "issues" when passed is true.`,
		Messages: []Message{{
			Role:    "user",
			Content: prompt.String(),
			Images:  cleanImgs,
		}},
		MaxOutputTokens: 512,
		Temperature:     &temp,
		ResponseFormat:  &ResponseFormat{Type: "json_object"},
	}
	resp, err := b.Complete(ctx, caller, req)
	if (err == ErrModelUnavailable || err == ErrPermissionDenied) && len(cleanImgs) == 0 {
		req.Tier = TierDefault
		resp, err = b.Complete(ctx, caller, req)
	}
	if err != nil {
		return false, nil, err
	}

	var parsed struct {
		Passed *bool    `json:"passed"`
		Issues []string `json:"issues"`
		Errors []string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(stripFence(resp.Text)), &parsed); err != nil || parsed.Passed == nil {
		return false, nil, ErrInvalidStructuredOutput
	}
	rawIssues := parsed.Issues
	if len(rawIssues) == 0 && len(parsed.Errors) > 0 {
		rawIssues = parsed.Errors
	}
	var outIssues []string
	for _, iss := range rawIssues {
		if t := strings.TrimSpace(iss); t != "" {
			outIssues = append(outIssues, t)
		}
	}
	if !*parsed.Passed && len(outIssues) == 0 {
		outIssues = []string{"visual QA checklist failed"}
	}
	if *parsed.Passed {
		return true, outIssues, nil
	}
	return false, outIssues, nil
}

// EvaluateVisualQA is a convenience method on HostBroker delegating to standalone EvaluateVisualQAWithImages.
func (b *HostBroker) EvaluateVisualQA(ctx context.Context, descriptionOrOCR, checklist string, images ...[]byte) (bool, []string, error) {
	return EvaluateVisualQAWithImages(ctx, b, descriptionOrOCR, checklist, images...)
}
