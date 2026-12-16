package modelbroker

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"pi-go/pkg/ai"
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
	reg := deepseek.NewDefaultRegistry()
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

func (b *HostBroker) SetDefaultModel(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cfg.DefaultModel = defaultModel(id)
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
	if cfg.APIKey == "" && cfg.FallbackFunc != nil {
		return ai.Model{Provider: "host", ID: "fallback"}, true
	}
	id := cfg.DefaultModel
	switch tier {
	case TierFast:
		id = flashModel
	case TierQuality:
		id = proModel
	}
	model, ok := b.reg.ResolveModel(deepseek.ProviderID, id)
	if !ok && tier == TierQuality {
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
	for _, tier := range []Tier{TierFast, TierDefault, TierQuality} {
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

func prepare(cfg Config, req ChatRequest) (ai.TranscriptContext, int, error) {
	if len(req.Messages) == 0 || req.MaxOutputTokens < 0 {
		return ai.TranscriptContext{}, 0, ErrInvalidRequest
	}
	if t := req.Temperature; t != nil && (math.IsNaN(*t) || *t < 0 || *t > 2) {
		return ai.TranscriptContext{}, 0, ErrInvalidRequest
	}
	chars := utf8.RuneCountInString(req.System)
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
		switch msg.Role {
		case "system":
			systems = append(systems, msg.Content)
		case "user":
			messages = append(messages, ai.NewUserTextMessage(msg.Content))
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
	// character, including the broker's structured-output instruction.
	chars += max(0, len(systems)-1) * 2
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
	case TierFast, TierDefault, TierQuality:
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
	model, ok := b.resolve(cfg, req.Tier)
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
	if cfg.APIKey == "" {
		stream = fallbackStream(ctx, cfg.FallbackFunc, tx, limit)
	} else {
		stream = cfg.StreamFunc(ctx, model, tx, ai.StreamOptions{
			APIKey: cfg.APIKey, Temperature: req.Temperature, MaxTokens: limit, Reasoning: ai.ThinkingOff, Timeout: timeout,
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
