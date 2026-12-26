package imbridge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func recv[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

func never[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("unexpected %s: %+v", what, v)
	case <-time.After(60 * time.Millisecond):
	}
}

// apiCall is a request a fake platform got.
type apiCall struct {
	Method, Path string
	Header       http.Header
	Query        map[string][]string
	Raw          []byte
	Body         map[string]any
}

// fakeAPI records requests and answers them by path suffix.
type fakeAPI struct {
	*httptest.Server
	mu     sync.Mutex
	calls  []apiCall
	routes map[string]func(w http.ResponseWriter, c apiCall)
}

func newFakeAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{routes: map[string]func(http.ResponseWriter, apiCall){}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		c := apiCall{Method: r.Method, Path: r.URL.Path, Header: r.Header, Query: r.URL.Query(), Raw: raw}
		_ = json.Unmarshal(raw, &c.Body)
		f.mu.Lock()
		f.calls = append(f.calls, c)
		best := ""
		for k := range f.routes {
			m, suffix, ok := strings.Cut(k, " ")
			if !ok {
				m, suffix = "", k
			}
			if (m == "" || m == r.Method) && strings.HasSuffix(r.URL.Path, suffix) && len(k) > len(best) {
				best = k
			}
		}
		h := f.routes[best]
		f.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, c)
	}))
	t.Cleanup(f.Server.Close)
	return f
}

func (f *fakeAPI) on(suffix string, h func(w http.ResponseWriter, c apiCall)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[suffix] = h
}

func (f *fakeAPI) json(suffix string, v any) {
	f.on(suffix, func(w http.ResponseWriter, _ apiCall) { writeJSON(w, 200, v) })
}

func (f *fakeAPI) got(suffix string) []apiCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, s, ok := strings.Cut(suffix, " ")
	if !ok {
		m, s = "", suffix
	}
	var out []apiCall
	for _, c := range f.calls {
		if strings.HasSuffix(c.Path, s) && (m == "" || m == c.Method) {
			out = append(out, c)
		}
	}
	return out
}

// ws upgrades requests to suffix and hands the server's end to h.
func (f *fakeAPI) ws(suffix string, h func(c *wsConn, r apiCall)) {
	f.on(suffix, func(w http.ResponseWriter, r apiCall) {
		rwc, br, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(err)
		}
		defer rwc.Close()
		_, _ = io.WriteString(rwc, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+
			wsAccept(r.Header.Get("Sec-WebSocket-Key"))+"\r\n\r\n")
		h(&wsConn{rwc: rwc, br: br.Reader, limit: wsDefaultLimit}, r)
	})
}

func (f *fakeAPI) wsURL(path string) string { return "ws" + strings.TrimPrefix(f.URL, "http") + path }

func (c *wsConn) sendJSON(v any) {
	raw, _ := json.Marshal(v)
	_ = c.Write(wsText, raw)
}

// drain reads until the other side is gone.
func (c *wsConn) drain() {
	for {
		if _, _, err := c.Read(); err != nil {
			return
		}
	}
}

// fakeChannel is a channel whose sends are recorded.
type fakeChannel struct {
	platform string
	mu       sync.Mutex
	sent     []string
	results  []SendResult // for the next sends; then all succeed
	hold     chan struct{}
}

func (f *fakeChannel) Platform() string                         { return f.platform }
func (f *fakeChannel) Account() string                          { return "acct" }
func (f *fakeChannel) StartChannel(context.Context, Sink) error { return nil }
func (f *fakeChannel) Close() error                             { return nil }
func (f *fakeChannel) ChannelStatus() ChannelStatus {
	return ChannelStatus{Platform: f.platform, Running: true}
}

func (f *fakeChannel) SendReply(_ context.Context, _ InboundEnvelope, text string) SendResult {
	if f.hold != nil {
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, text)
	if len(f.results) > 0 {
		r := f.results[0]
		f.results = f.results[1:]
		return r
	}
	return sentResult("m")
}

func (f *fakeChannel) texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

func testPipeline(t *testing.T, cfg PipelineConfig, access AccessPolicy) (*Pipeline, *fakeChannel) {
	t.Helper()
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.StopGrace == 0 {
		cfg.StopGrace = 50 * time.Millisecond
	}
	p := NewPipeline(cfg)
	t.Cleanup(p.Close)
	ch := &fakeChannel{platform: "fake"}
	p.AddChannel(ch, access, "")
	return p, ch
}

func dm(id, sender, text string) InboundEnvelope {
	return InboundEnvelope{Platform: "fake", AccountID: "acct", ChatID: "c-" + sender, MessageID: id, SenderID: sender, Text: text}
}

// collect returns a handler that passes messages on and answers nothing.
func collect(ch chan InboundEnvelope) Handler {
	return func(_ context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		ch <- env
		return "", nil
	}
}

// startOn runs a real channel on a pipeline of its own.
func startOn(t *testing.T, ch Channel, access AccessPolicy, h Handler) *Pipeline {
	t.Helper()
	p := NewPipeline(PipelineConfig{Handler: h, StateDir: t.TempDir(), StopGrace: 50 * time.Millisecond, Logf: func(string, ...any) {}})
	p.AddChannel(ch, access, "")
	if err := ch.StartChannel(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ch.Close()
		p.Close()
	})
	return p
}
