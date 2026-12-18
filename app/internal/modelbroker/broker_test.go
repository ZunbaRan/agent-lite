package modelbroker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/deepseek"
	"pi-go/pkg/ai/openai"
)

func request() ChatRequest {
	return ChatRequest{Messages: []Message{{Role: "user", Content: "问"}}}
}

func reply(text string, usage *ai.Usage) *ai.EventStream {
	s := ai.NewEventStream(1)
	s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: text})
	final := ai.Message{Role: ai.RoleAssistant, RawText: text, Usage: usage, StopReason: ai.StopComplete}
	s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Message: &final})
	s.End(&final)
	return s
}

func fixedReply(text string, usage *ai.Usage) ai.StreamFn {
	return func(context.Context, ai.Model, ai.TranscriptContext, ai.StreamOptions) *ai.EventStream {
		return reply(text, usage)
	}
}

func TestCapabilities(t *testing.T) {
	ctx := t.Context()
	b := NewHostBroker(Config{StreamFunc: fixedReply("ok", nil)})
	c := Caller{ModuleID: "test"}
	caps := b.Capabilities(ctx, c)
	if caps.Available || len(caps.Tiers) != 2 || caps.MaxInputChars != 32000 || caps.MaxOutputTokens != 2048 || caps.DailyTokenLimit != 50000 {
		t.Fatalf("initial capabilities %+v", caps)
	}
	if _, err := b.Complete(ctx, c, request()); err != ErrModelUnavailable {
		t.Fatal(err)
	}
	b.SetAPIKey("key")
	b.SetDefaultModel("deepseek-chat")
	c.AllowedTiers = []Tier{TierFast, TierDefault, TierQuality}
	c.MaxOutputTokens, c.DailyTokenLimit = 48, 500
	caps = b.Capabilities(ctx, c)
	if !caps.Available || len(caps.Tiers) != 3 || caps.MaxOutputTokens != 48 || caps.DailyTokenLimit != 500 {
		t.Fatal(caps)
	}
	for i, id := range []string{"deepseek-v4-flash", "deepseek-chat", "deepseek-v4-pro"} {
		info := caps.Tiers[i]
		if info.Tier != c.AllowedTiers[i] || info.Provider != "deepseek" || !info.Available || info.Model != id || info.MaxOutputTokens != 48 {
			t.Fatal(info)
		}
		req := request()
		req.Tier = info.Tier
		resp, err := b.Complete(ctx, c, req)
		if err != nil || resp.Model != id || resp.Tier != req.Tier {
			t.Fatal(resp, err)
		}
	}
	p := deepseek.Provider()
	p.Models = slices.DeleteFunc(p.Models, func(m ai.Model) bool { return m.ID == "deepseek-v4-pro" })
	b.reg.RegisterProvider(p)
	c.AllowedTiers = []Tier{TierQuality}
	caps = b.Capabilities(ctx, c)
	if !caps.Available || len(caps.Tiers) != 1 || caps.Tiers[0].Model != "deepseek-chat" {
		t.Fatal(caps)
	}
	req := request()
	req.Tier = TierQuality
	if r, err := b.Complete(ctx, c, req); err != nil || r.Model != caps.Tiers[0].Model {
		t.Fatal(r, err)
	}
	b.SetDefaultModel("missing")
	if b.Capabilities(ctx, c).Available {
		t.Fatal("unresolvable model")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Exercise Registry.Stream, pi-go's actual request encoder and its SSE decoder
// without a listening socket or external credentials.
func TestCompleteRegistry(t *testing.T) {
	b := New(Config{APIKey: "test", BaseURL: "https://test.invalid/v1", MaxOutputTokens: 100})
	driver := openai.New()
	driver.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if r.URL.String() != "https://test.invalid/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test" {
			t.Error("wrong endpoint or credential", r.URL)
		}
		var body struct {
			Model       string
			Tools       json.RawMessage
			Messages    []Message
			MaxTokens   int `json:"max_tokens"`
			Temperature float64
			Thinking    struct{ Type string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Model != "deepseek-v4-flash" || body.Tools != nil || body.Thinking.Type != "disabled" || body.MaxTokens != 40 || body.Temperature != 0.4 ||
			!reflect.DeepEqual(body.Messages, []Message{{Role: "system", Content: "sys\n\nextra"}, {Role: "user", Content: "one"}, {Role: "assistant", Content: "two"}, {Role: "user", Content: "three"}}) {
			t.Errorf("request %+v", body)
		}
		const sse = `data: {"choices":[{"index":0,"delta":{"content":"你"}}]}

data: {"choices":[{"index":0,"delta":{"content":"好"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"prompt_cache_hit_tokens":3,"completion_tokens":2}}

data: [DONE]

`
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})}
	b.reg.RegisterAPIDriver(driver)
	temp := 0.4
	req := ChatRequest{System: "sys", Messages: []Message{{Role: "system", Content: "extra"}, {Role: "user", Content: "one"}, {Role: "assistant", Content: "two"}, {Role: "user", Content: "three"}}, Temperature: &temp, MaxOutputTokens: 80}
	resp, err := b.Complete(t.Context(), Caller{ModuleID: "m", MaxOutputTokens: 40}, req)
	if err != nil || resp.Tier != TierDefault || resp.Text != "你好" || resp.Usage != (Usage{11, 2, 13}) {
		t.Fatal(resp, err)
	}
	if snapshot := b.Usage("m", 0); snapshot.UsedTokens != 13 || snapshot.RequestsMinute != 1 {
		t.Fatal(snapshot)
	}
}

func TestValidation(t *testing.T) {
	b := New(Config{APIKey: "key", MaxInputChars: 2, StreamFunc: fixedReply("a", nil)})
	c := Caller{ModuleID: "m"}
	for _, tier := range []Tier{TierDefault, TierQuality} {
		req := request()
		req.Tier = tier
		if _, err := b.Complete(t.Context(), Caller{ModuleID: "m", AllowedTiers: []Tier{TierFast}}, req); err != ErrPermissionDenied {
			t.Fatal(err)
		}
	}
	req := request()
	req.Tier = TierQuality
	if _, err := b.Complete(t.Context(), c, req); err != ErrPermissionDenied {
		t.Fatal(err)
	}
	if _, err := b.Complete(t.Context(), Caller{ModuleID: " "}, request()); err != ErrPermissionDenied {
		t.Fatal(err)
	}
	for _, bad := range []ChatRequest{
		{}, {Messages: []Message{{Role: "tool", Content: "a"}}}, {Messages: []Message{{Role: "mcp", Content: "b"}}},
		{System: "一二", Messages: request().Messages}, {Messages: request().Messages, MaxOutputTokens: -1},
		{Tier: "other", Messages: request().Messages}, {Messages: request().Messages, ResponseFormat: &ResponseFormat{Type: "xml"}},
	} {
		if _, err := b.Complete(t.Context(), c, bad); err != ErrInvalidRequest {
			t.Fatal(bad, err)
		}
	}
	for _, temp := range []float64{-0.1, 2.1, math.NaN()} {
		req := request()
		req.Temperature = &temp
		if _, err := b.Complete(t.Context(), c, req); err != ErrInvalidRequest {
			t.Fatal(temp, err)
		}
	}
	if u := b.Usage("m", 0); u.UsedTokens != 0 || u.RequestsMinute != 0 {
		t.Fatal(u)
	}
	req = request()
	req.System = "字"
	if _, err := b.Complete(t.Context(), c, req); err != nil {
		t.Fatal(err)
	}
}

func TestStructuredOutput(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{" ```json\n{\"ok\":true}\n``` ", `{"ok":true}`}, {"```\n{}\n```", "{}"}, {" {} ", "{}"},
		{"{\"bad\":}", ""}, {"{} extra", ""}, {"```json\n{}", ""},
	} {
		b := New(Config{APIKey: "key", StreamFunc: func(_ context.Context, _ ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
			if sys := tx.Messages[0]; sys.Role != ai.RoleSystem || !strings.HasPrefix(sys.RawText, "original") || !strings.Contains(sys.RawText, "JSON") {
				t.Errorf("system %+v", sys)
			}
			return reply(tc.raw, nil)
		}})
		req := request()
		req.System = "original"
		req.ResponseFormat = &ResponseFormat{Type: "json_object"}
		r, err := b.Complete(t.Context(), Caller{ModuleID: "m"}, req)
		if tc.want == "" {
			if err != ErrInvalidStructuredOutput {
				t.Fatal(tc.raw, r, err)
			}
		} else if err != nil || r.Text != tc.want {
			t.Fatal(tc.raw, r, err)
		}
		if b.Usage("m", 0).UsedTokens == 0 {
			t.Fatal("missing usage")
		}
	}
}

func TestStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	s := ai.NewEventStream(1)
	s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: "one"})
	b := New(Config{APIKey: "key", StreamFunc: func(ctx context.Context, _ ai.Model, _ ai.TranscriptContext, o ai.StreamOptions) *ai.EventStream {
		if o.Timeout != 120*time.Second || o.MaxTokens != 2048 || o.Reasoning != ai.ThinkingOff {
			t.Error("unexpected options")
		}
		return s
	}})
	defer s.End(nil)
	var events []ChatEvent
	err := b.Stream(ctx, Caller{ModuleID: "m"}, request(), func(ev ChatEvent) error {
		events = append(events, ev)
		// The producer can only continue after the first live delta.
		if len(events) == 1 {
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: " two"})
			s.End(&ai.Message{RawText: "one two", Usage: &ai.Usage{Input: 4, Output: 2}})
		}
		return nil
	})
	if err != nil || len(events) != 3 || events[0].Type != "delta" || events[0].Text != "one" || events[1].Text != " two" || events[2].Type != "done" || events[2].Usage == nil || *events[2].Usage != (Usage{4, 2, 6}) {
		t.Fatal(events, err)
	}
}

func TestStreamInterrupted(t *testing.T) {
	sinkErr := errors.New("consumer closed")
	for _, tc := range []struct {
		name string
		want error
	}{{"cancel", context.Canceled}, {"emit", sinkErr}, {"provider", ErrModelUnavailable}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := ai.NewEventStream(1)
			defer s.End(nil)
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: "已输出"})
			if tc.name == "provider" {
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventError, Error: &ai.Message{Usage: &ai.Usage{}}})
			}
			var upstream context.Context
			b := New(Config{APIKey: "key", StreamTimeout: time.Second, GlobalConcurrency: 1, StreamFunc: func(ctx context.Context, _ ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
				if upstream != nil {
					return reply("new", nil)
				}
				upstream = ctx
				return s
			}})
			c := Caller{ModuleID: "m"}
			err := b.Stream(ctx, c, request(), func(ev ChatEvent) error {
				if ev.Type != "delta" {
					t.Error(ev)
				}
				switch tc.name {
				case "cancel":
					cancel()
				case "emit":
					return sinkErr
				}
				return nil
			})
			if err != tc.want || upstream.Err() == nil {
				t.Fatal(err)
			}
			if u := b.Usage("m", 0); u.UsedTokens != 4 || u.RequestsMinute != 1 {
				t.Fatal(u)
			}
			if _, err = b.Complete(t.Context(), c, request()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestContextDeadline(t *testing.T) {
	b := New(Config{RequestTimeout: 20 * time.Millisecond, StreamTimeout: 20 * time.Millisecond, FallbackFunc: func(ctx context.Context, _, _ string, _ int) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}})
	c := Caller{ModuleID: "m"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.Complete(ctx, c, request()); err != context.Canceled {
		t.Fatal(err)
	}
	if b.Usage("m", 0).RequestsMinute != 0 {
		t.Fatal("pre-canceled request was admitted")
	}
	if _, err := b.Complete(t.Context(), c, request()); err != context.DeadlineExceeded {
		t.Fatal(err)
	}
	if err := b.Stream(t.Context(), c, request(), func(ChatEvent) error { t.Error("unexpected event"); return nil }); err != context.DeadlineExceeded {
		t.Fatal(err)
	}
}

func TestSetAPIKeyAndFallback(t *testing.T) {
	ctx := t.Context()
	c := Caller{ModuleID: "m"}
	req := request()
	req.System = "system"
	req.MaxOutputTokens = 10
	b := New(Config{MaxOutputTokens: 12, StreamFunc: func(_ context.Context, m ai.Model, _ ai.TranscriptContext, o ai.StreamOptions) *ai.EventStream {
		if o.Timeout != 30*time.Second || o.MaxTokens != 10 {
			t.Error("invalid options")
		}
		return reply(o.APIKey+" "+m.ID, nil)
	}})
	b.SetFallbackFunc(func(_ context.Context, sys, input string, n int) (string, error) {
		if sys != "system" || input != "问" || n != 10 {
			t.Error(sys, input, n)
		}
		return "local", nil
	})
	if caps := b.Capabilities(ctx, c); !caps.Available || caps.Tiers[0].Provider != "host" {
		t.Fatal(caps)
	}
	for _, tc := range []struct{ key, model, want string }{
		{"", "", "local"}, {"A", "deepseek-chat", "A deepseek-chat"}, {"B", "", "B deepseek-v4-flash"}, {"  ", "", "local"},
	} {
		b.SetAPIKey(tc.key)
		b.SetDefaultModel(tc.model)
		resp, err := b.Complete(ctx, c, req)
		if err != nil || resp.Text != tc.want {
			t.Fatal(resp, err)
		}
	}
	var got []string
	if err := b.Stream(ctx, c, req, func(ev ChatEvent) error { got = append(got, ev.Type+ev.Text); return nil }); err != nil || !slices.Equal(got, []string{"deltalocal", "done"}) {
		t.Fatal(got, err)
	}
	b.SetFallbackFunc(nil)
	if _, err := b.Complete(ctx, c, req); err != ErrModelUnavailable {
		t.Fatal(err)
	}
}

func TestConcurrentUpdates(t *testing.T) {
	ctx := t.Context()
	c := Caller{ModuleID: "m"}
	fn := func(context.Context, string, string, int) (string, error) { return "ok", nil }
	b := New(Config{APIKey: "x", StreamFunc: fixedReply("ok", nil), RPM: 300})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			b.SetFallbackFunc(fn)
			b.SetAPIKey("")
			b.SetDefaultModel("deepseek-chat")
			b.SetAPIKey("x")
			b.SetDefaultModel("")
			b.SetFallbackFunc(nil)
		}
	}()
	for i := 0; i < 100; i++ {
		if !b.Capabilities(ctx, c).Available {
			t.Fatal("no provider")
		}
		if r, err := b.Complete(ctx, c, request()); err != nil || r.Text != "ok" {
			t.Fatal(r, err)
		}
	}
	wg.Wait()
}

// Hold a real reservation open until the test releases the producer.
func hold(t *testing.T, b *HostBroker, c Caller, req ChatRequest, started <-chan *ai.EventStream) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { _, err := b.Complete(ctx, c, req); done <- err }()
	var s *ai.EventStream
	select {
	case s = <-started:
	case err := <-done:
		t.Fatalf("request did not stay open: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	t.Cleanup(func() { s.End(nil) })
	return func() {
		s.End(&ai.Message{Usage: &ai.Usage{Input: 1, Output: 2}})
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func gated(started chan<- *ai.EventStream) ai.StreamFn {
	return func(ctx context.Context, _ ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(1)
		select {
		case started <- s:
		default:
			s.End(nil)
		}
		return s
	}
}

func TestConcurrency(t *testing.T) {
	started := make(chan *ai.EventStream, 2)
	b := New(Config{APIKey: "key", GlobalConcurrency: 2, StreamFunc: gated(started), RequestTimeout: 3 * time.Second})
	releaseA := hold(t, b, Caller{ModuleID: "a"}, request(), started)
	if _, err := b.Complete(t.Context(), Caller{ModuleID: "a", InstanceID: "other"}, request()); err != ErrRateLimited {
		t.Fatal(err)
	}
	releaseB := hold(t, b, Caller{ModuleID: "b"}, request(), started)
	if _, err := b.Complete(t.Context(), Caller{ModuleID: "c"}, request()); err != ErrRateLimited {
		t.Fatal(err)
	}
	if u := b.Usage("c", 0); u.UsedTokens != 0 || u.RequestsMinute != 0 {
		t.Fatal(u)
	}
	releaseA()
	releaseC := hold(t, b, Caller{ModuleID: "c"}, request(), started)
	releaseC()
	releaseB()
}

func TestSlidingRPM(t *testing.T) {
	now := time.Date(2026, 1, 1, 23, 59, 30, 0, time.UTC)
	b := New(Config{APIKey: "key", StreamFunc: fixedReply("ok", nil), RPM: 2, Now: func() time.Time { return now }})
	call := func(id string, want error) {
		t.Helper()
		if _, err := b.Complete(t.Context(), Caller{ModuleID: id}, request()); err != want {
			t.Fatal(now, id, err)
		}
	}
	call("m", nil)
	now = now.Add(20 * time.Second)
	call("m", nil)
	now = now.Add(39 * time.Second)
	call("m", ErrRateLimited)
	call("n", nil)
	if u := b.Usage("m", 0); u.RequestsMinute != 2 || u.UsedTokens != 0 || u.Day != "2026-01-02" {
		t.Fatal(u)
	}
	now = now.Add(time.Second)
	call("m", nil)
	call("m", ErrRateLimited)
	now = now.Add(20 * time.Second)
	call("m", nil)
}

func TestDailyReservation(t *testing.T) {
	now := time.Date(2026, 1, 1, 23, 59, 30, 0, time.FixedZone("host", 8*3600))
	started := make(chan *ai.EventStream, 1)
	b := New(Config{APIKey: "key", PerModuleConcurrency: 2, StreamFunc: gated(started), Now: func() time.Time { return now }, RequestTimeout: 3 * time.Second})
	c := Caller{ModuleID: "m", DailyTokenLimit: 15, MaxOutputTokens: 8}
	release := hold(t, b, c, request(), started)
	if u := b.Usage("m", 15); u.UsedTokens != 9 || u.RemainingTokens != 6 || !u.ResetAt.Equal(now.Add(30*time.Second)) {
		t.Fatal(u)
	}
	if _, err := b.Complete(t.Context(), c, request()); err != ErrQuotaExceeded {
		t.Fatal(err)
	}
	release()
	if u := b.Usage("m", 15); u.UsedTokens != 3 || u.RequestsMinute != 1 {
		t.Fatal(u)
	}
	release = hold(t, b, c, request(), started)
	now = now.Add(30 * time.Second)
	if u := b.Usage("m", 15); u.UsedTokens != 0 || u.RemainingTokens != 15 {
		t.Fatal(u)
	}
	release()
	if u := b.Usage("m", 15); u.UsedTokens != 0 {
		t.Fatal(u)
	}
}

func TestActualUsageExceedsBudget(t *testing.T) {
	b := New(Config{APIKey: "key", MaxOutputTokens: 5, DefaultDailyTokens: 10, StreamFunc: fixedReply("ok", &ai.Usage{Input: 11, Output: 2})})
	c := Caller{ModuleID: "m"}
	if _, err := b.Complete(t.Context(), c, request()); err != nil {
		t.Fatal(err)
	}
	if u := b.Usage("m", 0); u.UsedTokens != 13 || u.RemainingTokens != 0 {
		t.Fatal(u)
	}
	if _, err := b.Complete(t.Context(), c, request()); err != ErrQuotaExceeded {
		t.Fatal(err)
	}
}

func TestFailedCallPartialUsage(t *testing.T) {
	b := New(Config{FallbackFunc: func(context.Context, string, string, int) (string, error) {
		return "partial", errors.New("failed")
	}})
	c := Caller{ModuleID: "m"}
	if _, err := b.Complete(t.Context(), c, request()); err != ErrModelUnavailable {
		t.Fatal(err)
	}
	if u := b.Usage("m", 0); u.UsedTokens != 8 {
		t.Fatal(u)
	}
}

func TestUpstreamToolRejected(t *testing.T) {
	b := New(Config{APIKey: "key", StreamFunc: func(context.Context, ai.Model, ai.TranscriptContext, ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(1)
		s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventToolCallStart})
		s.End(nil)
		return s
	}})
	if err := b.Stream(t.Context(), Caller{ModuleID: "m"}, request(), func(ChatEvent) error {
		t.Error("tool response must not be forwarded")
		return nil
	}); err != ErrModelUnavailable {
		t.Fatal(err)
	}
}

func makeMiniPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	img.SetNRGBA(2, 2, color.NRGBA{R: 255, G: 80, B: 40, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTierVisionAndMultimodalMessages(t *testing.T) {
	ctx := t.Context()
	pngBytes := makeMiniPNG(t)
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)

	var sawImageURLs []string
	var sawModel string

	b := New(Config{
		APIKey:       "vision-key",
		DefaultModel: "deepseek-chat", // text-only default; TierVision must still resolve vision-capable model!
		BaseURL:      "https://vision.invalid/v1",
	})
	driver := openai.New()
	driver.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		sawModel, _ = payload["model"].(string)
		if msgs, ok := payload["messages"].([]any); ok {
			for _, rawM := range msgs {
				m, _ := rawM.(map[string]any)
				if parts, ok := m["content"].([]any); ok {
					for _, rawP := range parts {
						p, _ := rawP.(map[string]any)
						if p["type"] == "image_url" {
							if iu, ok := p["image_url"].(map[string]any); ok {
								if u, _ := iu["url"].(string); u != "" {
									sawImageURLs = append(sawImageURLs, u)
								}
							}
						}
					}
				}
			}
		}
		const sse = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"seen\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":300,\"completion_tokens\":4}}\n\ndata: [DONE]\n\n"
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(sse)),
		}, nil
	})}
	b.reg.RegisterAPIDriver(driver)

	// Default caller (empty AllowedTiers) cannot access TierVision unless permitted.
	if _, err := b.Complete(ctx, Caller{ModuleID: "unpriv"}, ChatRequest{
		Tier:     TierVision,
		Messages: []Message{{Role: "user", Content: "look"}},
	}); err != ErrPermissionDenied {
		t.Fatalf("expected ErrPermissionDenied for unprivileged TierVision call, got %v", err)
	}

	priv := Caller{ModuleID: "vision-mod", AllowedTiers: []Tier{TierFast, TierVision}}
	caps := b.Capabilities(ctx, priv)
	if !caps.Available || len(caps.Tiers) != 2 || caps.Tiers[1].Tier != TierVision || caps.Tiers[1].Model != "deepseek-v4-flash" {
		t.Fatalf("unexpected TierVision capabilities: %+v", caps)
	}

	resp, err := b.Complete(ctx, priv, ChatRequest{
		Tier: TierVision,
		Messages: []Message{{
			Role:          "user",
			Content:       "Compare both images",
			Images:        [][]byte{pngBytes},
			ImageDataURLs: []string{dataURL},
		}},
	})
	if err != nil || resp.Text != "seen" || resp.Tier != TierVision || sawModel != "deepseek-v4-flash" {
		t.Fatalf("TierVision Complete: resp=%+v sawModel=%q err=%v", resp, sawModel, err)
	}
	if len(sawImageURLs) != 2 || sawImageURLs[0] != dataURL || sawImageURLs[1] != dataURL {
		t.Fatalf("expected 2 serialized data:image/png URLs on wire, got %v", sawImageURLs)
	}

	// Reject invalid multimodal payloads cleanly.
	for _, bad := range []Message{
		{Role: "assistant", Content: "no", Images: [][]byte{pngBytes}},
		{Role: "user", Content: "bad url", ImageDataURLs: []string{"https://example.com/a.png"}},
		{Role: "user", Content: "bad b64", ImageDataURLs: []string{"data:image/png;base64,!!!not-base64!!!"}},
	} {
		if _, err := b.Complete(ctx, priv, ChatRequest{Tier: TierVision, Messages: []Message{bad}}); err != ErrInvalidRequest {
			t.Fatalf("expected ErrInvalidRequest for %+v, got %v", bad, err)
		}
	}
}

func TestGenerateFastTitleAndEvaluateVisualQA(t *testing.T) {
	ctx := t.Context()

	t.Run("GenerateFastTitle_uses_TierFast_MaxOutput32_and_strips_quotes_punctuation", func(t *testing.T) {
		var gotTier Tier
		var gotMax int
		b := New(Config{
			APIKey: "key",
			StreamFunc: func(_ context.Context, m ai.Model, _ ai.TranscriptContext, opts ai.StreamOptions) *ai.EventStream {
				if m.ID == "deepseek-v4-flash" {
					gotTier = TierFast
				}
				gotMax = opts.MaxTokens
				return reply(`"《季度预算与现金流复盘报告！》。"`, &ai.Usage{Input: 20, Output: 8})
			},
		})
		title, err := GenerateFastTitle(ctx, b, "帮我整理一下 Q4 季度预算与现金流复盘报告的重点结论", "zh")
		if err != nil {
			t.Fatalf("GenerateFastTitle error: %v", err)
		}
		if gotTier != TierFast || gotMax != 32 {
			t.Fatalf("expected TierFast & MaxTokens=32, got tier=%s max=%d", gotTier, gotMax)
		}
		n := utf8.RuneCountInString(title)
		if n < 6 || n > 14 {
			t.Fatalf("expected 6-14 rune title, got %d (%q)", n, title)
		}
		if strings.ContainsAny(title, "\"'《》。！!.,") {
			t.Fatalf("expected quotes & punctuation stripped from title, got %q", title)
		}
		if _, err := GenerateFastTitle(ctx, b, "   ", "en"); err != ErrInvalidRequest {
			t.Fatalf("expected ErrInvalidRequest on blank userText, got %v", err)
		}
	})

	t.Run("EvaluateVisualQA_text_and_multimodal", func(t *testing.T) {
		pngBytes := makeMiniPNG(t)
		var sawImages int
		b := New(Config{
			APIKey: "key",
			StreamFunc: func(_ context.Context, _ ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
				sawImages = 0
				var body strings.Builder
				for _, m := range tx.Messages {
					body.WriteString(m.TextContent())
					for _, blk := range m.Content {
						if blk.Type == ai.ContentImage {
							sawImages++
						}
					}
				}
				if strings.Contains(body.String(), "overlapping button") {
					return reply("```json\n{\"passed\": false, \"issues\": [\"Submit button overlaps footer\", \"Contrast below 4.5:1\"]}\n```", nil)
				}
				return reply(`{"passed": true, "issues": []}`, nil)
			},
		})

		passed, issues, err := EvaluateVisualQA(ctx, b, "Toolbar rendered cleanly with all 4 icons visible.", "All 4 toolbar icons visible; no overlap.")
		if err != nil || !passed || len(issues) != 0 {
			t.Fatalf("expected QA pass, got passed=%v issues=%v err=%v", passed, issues, err)
		}

		passed, issues, err = EvaluateVisualQAWithImages(ctx, b, "OCR shows overlapping button at bottom right", "No overlapping controls", pngBytes)
		if err != nil || passed || len(issues) != 2 || sawImages != 1 {
			t.Fatalf("expected QA failure with 2 issues & 1 attached image, got passed=%v issues=%v sawImages=%d err=%v",
				passed, issues, sawImages, err)
		}
	})
}
