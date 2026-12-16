package gateway

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/modelbroker"
)

type mockHost struct {
	dir    string
	kv     map[string]json.RawMessage
	opened string
}

func (h *mockHost) ResolveStaticDir(id string) (string, uint64, bool) {
	return h.dir, 7, id == "demo"
}
func (h *mockHost) ThemeSnapshot(id string) map[string]any { return map[string]any{"bg": id} }
func (h *mockHost) InvokeAction(_ context.Context, id, name string, payload map[string]any) (any, error) {
	return map[string]any{"module": id, "action": name, "payload": payload}, nil
}
func (h *mockHost) KVGet(id, key string) (json.RawMessage, bool, error) {
	v, ok := h.kv[id+"/"+key]
	return v, ok, nil
}
func (h *mockHost) KVSet(id, key string, v json.RawMessage) error {
	h.kv[id+"/"+key] = v
	return nil
}
func (h *mockHost) KVDelete(id, key string) error {
	delete(h.kv, id+"/"+key)
	return nil
}
func (h *mockHost) KVList(id, prefix string) ([]string, error) {
	var keys []string
	for k := range h.kv {
		if strings.HasPrefix(k, id+"/"+prefix) {
			keys = append(keys, strings.TrimPrefix(k, id+"/"))
		}
	}
	slices.Sort(keys)
	return keys, nil
}
func (h *mockHost) CurrentProjectDTO(id, project string) (map[string]any, error) {
	return map[string]any{"module": id, "project": project}, nil
}
func (h *mockHost) OpenModulePage(id, page string) error {
	h.opened = "page/" + id + "/" + page
	return nil
}
func (h *mockHost) OpenModuleSurface(id, page string) error {
	h.opened = "surface/" + id + "/" + page
	return nil
}

type fakeBroker struct {
	caller modelbroker.Caller
	req    modelbroker.ChatRequest
	err    error
	stream func(context.Context, func(modelbroker.ChatEvent) error) error
}

func (b *fakeBroker) Capabilities(_ context.Context, c modelbroker.Caller) modelbroker.Capabilities {
	b.caller = c
	return modelbroker.Capabilities{Available: true, MaxOutputTokens: c.MaxOutputTokens}
}
func (b *fakeBroker) Usage(module string, limit int) modelbroker.UsageSnapshot {
	return modelbroker.UsageSnapshot{ModuleID: module, DailyTokenLimit: limit}
}
func (b *fakeBroker) Complete(_ context.Context, c modelbroker.Caller, r modelbroker.ChatRequest) (modelbroker.ChatResponse, error) {
	b.caller, b.req = c, r
	return modelbroker.ChatResponse{Text: "reply", Tier: r.Tier}, b.err
}
func (b *fakeBroker) Stream(ctx context.Context, c modelbroker.Caller, r modelbroker.ChatRequest, emit func(modelbroker.ChatEvent) error) error {
	b.caller, b.req = c, r
	if b.stream != nil {
		return b.stream(ctx, emit)
	}
	if b.err != nil {
		return b.err
	}
	if err := emit(modelbroker.ChatEvent{Type: "delta", Text: "你好\n!"}); err != nil {
		return err
	}
	return emit(modelbroker.ChatEvent{Type: "done", Usage: &modelbroker.Usage{TotalTokens: 30}})
}

func grant() SessionGrant {
	return SessionGrant{ModuleID: "demo", Generation: 7, CallerKind: "webview", InstanceID: "w1", ProjectID: "p1",
		Permissions: map[string]bool{"llm": true, "project_read": true}, AllowedTiers: []modelbroker.Tier{"fast"},
		MaxOutputTokens: 90, DailyTokenLimit: 500}
}

func issue(t *testing.T, m *TokenManager, g SessionGrant) string {
	t.Helper()
	token, err := m.Issue(g)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestTokenLifecycle(t *testing.T) {
	var m TokenManager
	g := grant()
	a := issue(t, &m, g)
	b := issue(t, &m, g)
	if raw, err := hex.DecodeString(a); err != nil || len(raw) != 32 || a == b {
		t.Fatal("invalid bearer entropy or encoding")
	}
	g.Permissions["llm"] = false
	g.AllowedTiers[0] = "quality"
	for range 2 {
		v, ok := m.Lookup(a)
		if !ok || v.Token != a || !v.Permissions["llm"] || v.AllowedTiers[0] != "fast" {
			t.Fatal("grant was mutated")
		}
		delete(v.Permissions, "llm")
		v.AllowedTiers[0] = "quality"
	}
	g.InstanceID = "s1"
	g.CallerKind = "sidecar"
	c := issue(t, &m, g)
	g.ModuleID = "other"
	d := issue(t, &m, g)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	m.BindCancel(a, stop)
	m.BindCancel(a, func() {
		if _, ok := m.Lookup(a); !ok {
			t.Error("cancel revoked a valid token")
		}
	})
	m.CancelAllForModule("demo")
	if ctx.Err() == nil {
		t.Fatal("work is still active")
	}
	m.RevokeToken(a)
	m.RevokeToken(a)
	if _, ok := m.Lookup(a); ok {
		t.Fatal("revoked token accepted")
	}
	if _, ok := m.Lookup(b); !ok {
		t.Fatal("sibling token revoked")
	}
	m.RevokeInstance("w1")
	if _, ok := m.Lookup(b); ok {
		t.Fatal("revoked instance accepted")
	}
	if _, ok := m.Lookup(c); !ok {
		t.Fatal("other instance revoked")
	}
	m.RevokeModule("demo")
	if _, ok := m.Lookup(c); ok {
		t.Fatal("revoked module accepted")
	}
	if _, ok := m.Lookup(d); !ok {
		t.Fatal("unrelated grant revoked")
	}
	g.ExpiresAt = time.Now().Add(25 * time.Millisecond)
	exp := issue(t, &m, g)
	done := make(chan struct{})
	m.BindCancel(exp, func() { close(done) })
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("expiry did not cancel")
	}
	if _, ok := m.Lookup(exp); ok {
		t.Fatal("expired grant accepted")
	}
	g.CallerKind = "native"
	if _, err := m.Issue(g); err == nil {
		t.Fatal("non-module caller accepted")
	}
}

func TestConcurrentRevoke(t *testing.T) {
	m := NewTokenManager()
	for range 25 {
		key := issue(t, m, grant())
		var wg sync.WaitGroup
		var contexts []context.Context
		for range 10 {
			ctx, cancel := context.WithCancel(t.Context())
			contexts = append(contexts, ctx)
			wg.Go(func() { m.BindCancel(key, cancel); m.Lookup(key) })
		}
		wg.Go(func() { m.RevokeToken(key) })
		wg.Go(func() { m.CancelAllForModule("demo") })
		wg.Wait()
		for _, ctx := range contexts {
			if ctx.Err() == nil {
				t.Fatal("lost cancellation during revoke")
			}
		}
	}
}

const testHost = "127.0.0.1:35123"

type fixture struct {
	*Gateway
	host    *mockHost
	fake    *fakeBroker
	handler http.Handler
	token   string
}

func setup(t *testing.T) *fixture {
	h := &mockHost{dir: t.TempDir(), kv: map[string]json.RawMessage{}}
	b := &fakeBroker{}
	g := New(h, b, nil)
	return &fixture{g, h, b, g.handler(35123), issue(t, g.Tokens(), grant())}
}

func (f *fixture) request(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, "http://"+testHost+path, strings.NewReader(body))
	if f.token != "" {
		r.Header.Set("Authorization", "Bearer "+f.token)
	}
	return r
}

func (f *fixture) call(t *testing.T, method, path, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, f.request(method, path, body))
	if w.Code != status {
		t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, status, w.Body)
	}
	if status >= 400 {
		var envelope struct {
			Error struct{ Code, Message string }
		}
		if json.Unmarshal(w.Body.Bytes(), &envelope) != nil || envelope.Error.Code == "" || envelope.Error.Message == "" {
			t.Fatalf("invalid error body: %s", w.Body)
		}
	}
	return w
}

// Keep the full HTTP round trip in sandboxes that prohibit binding TCP.
type pipeListener struct {
	next   chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 35123}
}
func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.next:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func TestStartClose(t *testing.T) {
	f := setup(t)
	client := http.Client{Timeout: 3 * time.Second}
	if err := f.Start(); err != nil {
		if !errors.Is(err, os.ErrPermission) {
			t.Fatal(err)
		}
		t.Logf("using net.Pipe because loopback is denied: %v", err)
		ln := &pipeListener{next: make(chan net.Conn, 1), closed: make(chan struct{})}
		serverConn, clientConn := net.Pipe()
		defer clientConn.Close()
		ln.next <- serverConn
		f.serve(ln)
		client.Transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }}
	}
	t.Cleanup(func() { f.Close() })
	if !strings.HasPrefix(f.BaseURL(), "http://127.0.0.1:") {
		t.Fatal(f.BaseURL())
	}
	req, err := http.NewRequest("GET", f.BaseURL()+"/v1/host/context", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 || !strings.Contains(string(data), `"module_id":"demo"`) {
		t.Fatalf("%s: %s %v", resp.Status, data, err)
	}
	if err := f.Close(); err != nil || f.BaseURL() != "" {
		t.Fatalf("close failed: %v", err)
	}
}

func TestHostOriginAndAuth(t *testing.T) {
	f := setup(t)
	for _, tc := range []struct {
		host, origin string
		status       int
	}{
		{testHost, "", 200}, {"localhost:35123", "http://" + testHost, 200},
		{testHost, "http://localhost:35123", 200}, {"[::1]:35123", "", 403},
		{"localhost", "", 403}, {"127.0.0.1:80", "", 403}, {"evil.test:35123", "", 403},
		{testHost, "null", 403}, {testHost, "https://" + testHost, 403}, {testHost, "http://localhost:35123.evil.test", 403},
	} {
		r := f.request("GET", sdkPath, "")
		r.Host = tc.host
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		allow := w.Header().Get("Access-Control-Allow-Origin")
		if w.Code != tc.status || (w.Code == 200 && allow != tc.origin) || (w.Code != 200 && allow != "") {
			t.Errorf("%+v got %d origin %q", tc, w.Code, allow)
		}
	}
	f.tokens.RevokeToken(f.token)
	f.call(t, "GET", "/v1/host/context", "", 401)
	f.token = ""
	for _, path := range []string{"/v1/host/context?token=bogus", "/v1/host/theme", "/v1/project/current", "/v1/llm/chat", "/v1/storage/kv", "/v1/ui/open-page", "/v1/actions/demo"} {
		f.call(t, "GET", path, "", 401)
	}
}

func TestBrowserHeaders(t *testing.T) {
	f := setup(t)
	const path = "/v1/host/context"
	preflight := f.request("OPTIONS", path, "")
	preflight.Header.Del("Authorization")
	preflight.Header.Set("Origin", "http://localhost:35123")
	preflight.Header.Set("Access-Control-Request-Method", "GET")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, preflight)
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "http://localhost:35123" ||
		!strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Fatalf("unexpected preflight result: %d %v", w.Code, w.Header())
	}
	for _, tc := range []struct {
		header string
		values []string
		status int
	}{
		{"Sec-Fetch-Site", []string{"cross-site"}, 403},
		{"Origin", []string{"http://" + testHost, "https://example.com"}, 403},
		{"Authorization", []string{"Bearer " + f.token, "Bearer other"}, 401},
		{"Authorization", []string{"Basic " + f.token}, 401},
	} {
		r := f.request("GET", path, "")
		r.Header[tc.header] = tc.values
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%s: got %d want %d", tc.header, w.Code, tc.status)
		}
	}
}

func TestStatic(t *testing.T) {
	f := setup(t)
	f.token = ""
	f.host.dir = filepath.Join(f.host.dir, "public")
	if err := os.Mkdir(f.host.dir, 0700); err != nil {
		t.Fatal(err)
	}
	dir := f.host.dir
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const tag = `<script src="/_sdk/agentlite-sdk.js"></script>`
	const manual = `<head></head><script defer SRC='/_sdk/agentlite-sdk.js?v=1'></script>`
	write("index.html", "<head><!-- </head> --></HEAD><body>hello</body>")
	write("manual.htm", manual)
	write("fragment.HTML", "<p>fragment</p>")
	write("main.js", "const x = 1;")
	write("../private", "SECRET")
	for name, expected := range map[string]string{
		"":              "<head><!-- </head> -->" + tag + "</HEAD><body>hello</body>",
		"manual.htm":    manual,
		"fragment.HTML": tag + "<p>fragment</p>",
		"main.js":       "const x = 1;",
	} {
		w := f.call(t, "GET", "/m/demo/7/"+name, "", 200)
		if w.Body.String() != expected {
			t.Fatalf("%s got %s", name, w.Body)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Security-Policy") != "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; frame-ancestors 'none'; object-src 'none'" {
			t.Fatalf("missing static security headers: %v", w.Header())
		}
	}
	for _, path := range []string{"../private", "%2e%2e/private", "..%2fprivate", "..%5cprivate", "/private", "./main.js", "a/../main.js", "main.js%00.html"} {
		f.call(t, "GET", "/m/demo/7/"+path, "", 404)
	}
	f.call(t, "GET", "/m/demo/6/index.html", "", 404)
	f.call(t, "GET", "/m/other/7/index.html", "", 404)
	if err := os.Symlink("../private", filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	f.call(t, "GET", "/m/demo/7/escape", "", 404)
	if err := os.Symlink("..", filepath.Join(dir, "parent")); err != nil {
		t.Fatal(err)
	}
	f.call(t, "GET", "/m/demo/7/parent/private", "", 404)
}

func TestLLM(t *testing.T) {
	f := setup(t)
	w := f.call(t, "POST", "/v1/llm/chat", `{"module_id":"other","tier":"fast","messages":[{"role":"user","content":"hi"}],"max_output_tokens":12}`, 200)
	expected := modelbroker.Caller{ModuleID: "demo", InstanceID: "w1", CallerKind: "webview", AllowedTiers: []modelbroker.Tier{"fast"}, MaxOutputTokens: 90, DailyTokenLimit: 500}
	if !reflect.DeepEqual(f.fake.caller, expected) || f.fake.req.Stream || f.fake.req.Messages[0].Content != "hi" || f.fake.req.MaxOutputTokens != 12 || !strings.Contains(w.Body.String(), `"text":"reply"`) {
		t.Fatalf("unexpected caller/request/response: %+v %+v %s", f.fake.caller, f.fake.req, w.Body)
	}
	w = f.call(t, "GET", "/v1/llm/capabilities", "", 200)
	if !strings.Contains(w.Body.String(), `"max_output_tokens":90`) {
		t.Fatal(w.Body)
	}
	w = f.call(t, "GET", "/v1/llm/usage?module_id=other", "", 200)
	if !strings.Contains(w.Body.String(), `"module_id":"demo"`) || !strings.Contains(w.Body.String(), `"daily_token_limit":500`) {
		t.Fatal(w.Body)
	}
	w = f.call(t, "POST", "/v1/llm/chat", `{"stream":true}`, 200)
	if !f.fake.req.Stream || !reflect.DeepEqual(f.fake.caller, expected) || !w.Flushed || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") ||
		!strings.HasPrefix(w.Body.String(), "event: delta\ndata: "+`{"type":"delta","text":"你好\n!"}`+"\n\nevent: done\ndata: ") ||
		!strings.Contains(w.Body.String(), `"total_tokens":30`) || strings.Count(w.Body.String(), "event: done") != 1 {
		t.Fatalf("SSE: %s", w.Body)
	}
	f.fake.stream = func(ctx context.Context, emit func(modelbroker.ChatEvent) error) error {
		if err := emit(modelbroker.ChatEvent{Type: "delta", Text: "partial"}); err != nil {
			return err
		}
		return fmt.Errorf("private detail: %w", modelbroker.ErrModelUnavailable)
	}
	w = f.call(t, "POST", "/v1/llm/chat", `{"stream":true}`, 200)
	if !strings.Contains(w.Body.String(), "event: error\ndata: "+`{"type":"error","error":"model_unavailable"}`) || strings.Contains(w.Body.String(), "private") {
		t.Fatal(w.Body)
	}
}

func TestLLMErrors(t *testing.T) {
	f := setup(t)
	for err, status := range map[error]int{
		modelbroker.ErrPermissionDenied: 403, modelbroker.ErrQuotaExceeded: 429, modelbroker.ErrRateLimited: 429,
		modelbroker.ErrModelUnavailable: 503, modelbroker.ErrInvalidRequest: 400, modelbroker.ErrInvalidStructuredOutput: 502,
	} {
		f.fake.err = fmt.Errorf("private detail: %w", err)
		for _, body := range []string{"{}", `{"stream":true}`} {
			w := f.call(t, "POST", "/v1/llm/chat", body, status)
			if !strings.Contains(w.Body.String(), `"code":"`+err.Error()+`"`) || strings.Contains(w.Body.String(), "private") {
				t.Fatal(w.Body)
			}
		}
	}
	for _, body := range []string{"", "null", "{}{}", "[1]", "{"} {
		f.call(t, "POST", "/v1/llm/chat", body, 400)
	}
	g := grant()
	g.Permissions = nil
	f.token = issue(t, f.tokens, g)
	f.call(t, "GET", "/v1/llm/capabilities", "", 403)
	f.call(t, "GET", "/v1/llm/usage", "", 403)
	f.call(t, "POST", "/v1/llm/chat", "{}", 403)
}

func TestStreamCancellation(t *testing.T) {
	for _, mode := range []string{"disconnect", "revoke"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			started, done := make(chan struct{}), make(chan struct{})
			f.fake.stream = func(ctx context.Context, emit func(modelbroker.ChatEvent) error) error {
				if err := emit(modelbroker.ChatEvent{Type: "delta", Text: "first"}); err != nil {
					return err
				}
				close(started)
				<-ctx.Done()
				return ctx.Err()
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := f.request("POST", "/v1/llm/chat", `{"stream":true}`).WithContext(ctx)
			w := httptest.NewRecorder()
			go func() { defer close(done); f.handler.ServeHTTP(w, r) }()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("no delta")
			}
			if !w.Flushed || !strings.Contains(w.Body.String(), "first") {
				t.Fatal("delta buffered")
			}
			if mode == "disconnect" {
				cancel()
			} else {
				f.tokens.RevokeToken(f.token)
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("broker not cancelled")
			}
			if strings.Contains(w.Body.String(), "event: done") {
				t.Fatal("unexpected success on cancel")
			}
		})
	}
}

func TestHostActionsProjectAndUI(t *testing.T) {
	f := setup(t)
	w := f.call(t, "GET", "/v1/host/context?module_id=other", "", 200)
	var info map[string]any
	if json.Unmarshal(w.Body.Bytes(), &info) != nil || info["module_id"] != "demo" || info["generation"] != float64(7) || info["instance_id"] != "w1" || info["project_id"] != "p1" || info["permissions"] == nil || strings.Contains(w.Body.String(), f.token) {
		t.Fatal(w.Body)
	}
	w = f.call(t, "GET", "/v1/host/theme", "", 200)
	if w.Body.String() != `{"bg":"demo"}` {
		t.Fatal(w.Body)
	}
	w = f.call(t, "GET", "/v1/project/current?project_id=other", "", 200)
	if w.Body.String() != `{"module":"demo","project":"p1"}` {
		t.Fatal(w.Body)
	}
	w = f.call(t, "POST", "/v1/actions/play", `{"module_id":"other","track":42}`, 200)
	if w.Body.String() != `{"action":"play","module":"demo","payload":{"track":42}}` {
		t.Fatal(w.Body)
	}
	for _, kind := range []string{"page", "surface"} {
		f.call(t, "POST", "/v1/ui/open-"+kind, `{"module_id":"other","page_id":"main"}`, 200)
		if f.host.opened != kind+"/demo/main" {
			t.Fatal(f.host.opened)
		}
	}
	g := grant()
	g.ProjectID = ""
	f.token = issue(t, f.tokens, g)
	f.call(t, "GET", "/v1/project/current?project_id=p1", "", 403)
	g = grant()
	delete(g.Permissions, "project_read")
	f.token = issue(t, f.tokens, g)
	f.call(t, "GET", "/v1/project/current", "", 403)
}

func TestStorage(t *testing.T) {
	f := setup(t)
	const path = "/v1/storage/kv"
	const body = `{"module_id":"other","value":{"num":9007199254740993}}`
	f.call(t, "PUT", path+"/key", body, 200)
	f.call(t, "PUT", path+"/alt", `{"value":null}`, 200)
	f.call(t, "PUT", path+"/missing", "{}", 400)
	check := func(suffix, want string) {
		t.Helper()
		if got := f.call(t, "GET", path+suffix, "", 200).Body.String(); got != want {
			t.Fatalf("got %s want %s", got, want)
		}
	}
	check("", `{"keys":["alt","key"]}`)
	check("?prefix=k", `{"keys":["key"]}`)
	check("/key", `{"found":true,"value":{"num":9007199254740993}}`)
	check("/alt", `{"found":true,"value":null}`)
	f.call(t, "DELETE", path+"/key", "", 200)
	check("/key", `{"found":false,"value":null}`)
	g := grant()
	g.ModuleID = "other"
	f.token = issue(t, f.tokens, g)
	check("", `{"keys":[]}`)
	g.Permissions["storage"] = false
	f.token = issue(t, f.tokens, g)
	f.call(t, "GET", path, "", 403)
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		f.call(t, method, path+"/key", body, 403)
	}
}

// Execute the exact script served by the gateway when Node is available.
// No browser packages or network access are needed.
func TestBrowserSDK(t *testing.T) {
	f := setup(t)
	f.token = ""
	w := f.call(t, "GET", sdkPath, "", 200)
	if !strings.Contains(w.Header().Get("Content-Type"), "javascript") || w.Body.String() != sdkJS {
		t.Fatal("unexpected SDK resource")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node unavailable for JS runtime assertions")
	}
	const harness = `
const assert = require('node:assert/strict');
const vm = require('node:vm');
const script = require('node:fs').readFileSync(0,'utf8');
const css = new Map();
let expired, calls = 0;
function load() {
  const window = {};
  vm.runInNewContext(script, {
    window, TextDecoder, AbortController,
    document: {documentElement:{style:{setProperty:(k,v)=>css.set(k,v)}}},
    setTimeout(fn, delay) { assert.equal(delay,5000); expired = fn; },
    clearTimeout() {},
    async fetch(url, options) {
      calls++;
      assert.equal(options.headers.Authorization, 'Bearer test-secret');
      assert.ok(!url.includes('test-secret'));
      if (url === '/v1/host/context') return {ok:true,json:async()=>({module_id:'demo'})};
      if (url === '/v1/project/current') return {ok:false,status:403,json:async()=>({error:{code:'permission_denied',message:'denied'}})};
      assert.equal(url, '/v1/llm/chat');
      assert.equal(JSON.parse(options.body).stream,true);
      const bytes = Buffer.from('event: delta\ndata: {"type":"delta","text":"你好"}\n\nevent: done\ndata: {"type":"done"}\n\n');
      let i=0;
      return {ok:true,body:{getReader:()=>({
        async read(){return i<bytes.length ? {done:false,value:bytes.subarray(i,++i)} : {done:true}},
        async cancel(){},releaseLock(){}
      })}};
    }
  });
  return window;
}
(async()=>{
  const win=load(), host=win.AgentLite, init=win.__AGENTLITE_BOOTSTRAP__;
  assert.equal(host.host.ready,host.ready);
  const pending=host.context();
  await Promise.resolve();
  assert.equal(calls,0);
  init('test-secret',{theme:{bg:'red',ink2:'gray'}});
  assert.equal(win.__AGENTLITE_BOOTSTRAP__,undefined);
  init('replay',{theme:{bg:'wrong'}});
  assert.equal((await pending).module_id,'demo');
  assert.equal(css.get('--al-bg'),'red');
  assert.equal(css.get('--al-ink2'),'gray');
  let changed=0;
  const off=host.onThemeChange(()=>changed++);
  win.__AGENTLITE_EMIT__('theme',{vars:{'--al-bg':'blue'}});
  assert.equal(css.get('--al-bg'),'blue');
  off();
  win.__AGENTLITE_EMIT__('theme',{accent:'pink'});
  assert.equal(changed,1);
  assert.equal(css.get('--al-accent'),'pink');
  await assert.rejects(host.project.current(),{status:403,code:'permission_denied'});
  const callbacks=[],events=[];
  for await (const event of host.llm.stream({}, e=>callbacks.push(e.type))) events.push(event.text||event.type);
  assert.deepEqual(callbacks,['delta','done']);
  assert.deepEqual(events,['你好','done']);
  await host.llm.stream({},e=>callbacks.push(e.type));
  assert.equal(callbacks.length,4);
  const plain=[];
  for await (const event of host.llm.stream({})) plain.push(event.type);
  assert.deepEqual(plain,['delta','done']);
  const timeout=load();
  expired();
  await assert.rejects(timeout.AgentLite.ready,/timed out/);
  assert.equal(timeout.__AGENTLITE_BOOTSTRAP__,undefined);
  console.log('ok');
})().catch(err=>{console.error(err);process.exitCode=1});
`
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", harness)
	cmd.Stdin = strings.NewReader(w.Body.String())
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("SDK failure: %v %s", err, out)
	}
}
