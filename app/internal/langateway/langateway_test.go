package langateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentlite/internal/passport"
)

const providerKey = "sk-provider-0123456789abcdef"

// ---------- The key store ----------

func TestStoreKeysPersistAndStayPrivate(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if len(s.List()) != 0 {
		t.Fatalf("a new store has no keys")
	}
	key, secret, err := s.Create("  Mia's   laptop ", []string{"gpt-4o-mini", "claude-*", "gpt-4o-mini", " "}, 5000)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !strings.HasPrefix(secret, KeyPrefix) || len(secret) != len(KeyPrefix)+32 {
		t.Fatalf("secret %q does not look like %s + 32 characters", secret, KeyPrefix)
	}
	if key.Name != "Mia's laptop" || !strings.HasPrefix(key.ID, "lk-") || len(key.AllowedModels) != 2 || key.MaxTokensQuota != 5000 || key.Revoked || key.Hash == "" {
		t.Fatalf("unexpected key: %+v", key)
	}
	if !strings.HasPrefix(secret, strings.TrimSuffix(key.Prefix, "…")) || len(key.Prefix) > len(KeyPrefix)+8 {
		t.Fatalf("the prefix must recognise the key and no more: %q", key.Prefix)
	}
	_, other, err := s.Create("", nil, 0)
	if err != nil || other == secret {
		t.Fatalf("a second key: %v", err)
	}

	path := filepath.Join(dir, File)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the store was not written: %v", err)
	}
	if bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte(secret[len(KeyPrefix):])) {
		t.Fatalf("the store holds a key in clear")
	}
	if st, _ := os.Stat(path); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("%s has mode %v, want 0600", File, st.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*.tmp")); len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}

	if got, ok := s.lookup(secret); !ok || got.ID != key.ID {
		t.Fatalf("lookup of a key: %v %+v", ok, got)
	}
	for _, bad := range []string{"", "sk-al-lan-", secret + "x", secret[:len(secret)-1], strings.ToUpper(secret), "sk-other-" + secret[len(KeyPrefix):]} {
		if _, ok := s.lookup(bad); ok {
			t.Fatalf("lookup accepted %q", bad)
		}
	}
	if !key.AllowsModel("gpt-4o-mini") || !key.AllowsModel("claude-sonnet-5") || key.AllowsModel("gpt-4o") || key.AllowsModel("") {
		t.Fatalf("AllowsModel is wrong for %v", key.AllowedModels)
	}

	// Changes survive a restart.
	if _, err := s.Revoke(key.ID, true); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	s.settle(key.ID, 0, 123)
	again, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("OpenStore again: %v", err)
	}
	list := again.List()
	if len(list) != 2 || list[0].ID != key.ID || !list[0].Revoked || list[0].UsedTokens != 123 || list[0].Requests != 1 || list[0].LastUsedAt.IsZero() {
		t.Fatalf("after a restart: %+v", list)
	}
	if got, ok := again.lookup(secret); !ok || !got.Revoked {
		t.Fatalf("a revoked key is still known, as revoked")
	}
	if k, err := again.Revoke(key.ID, false); err != nil || k.Revoked {
		t.Fatalf("un-revoke: %v %+v", err, k)
	}
	if k, err := again.Update(key.ID, "Mia", []string{"gpt-4o"}, 9000); err != nil || k.Name != "Mia" || k.MaxTokensQuota != 9000 || k.UsedTokens != 123 || !k.AllowsModel("gpt-4o") || k.AllowsModel("claude-x") {
		t.Fatalf("Update: %v %+v", err, k)
	}
	if k, err := again.ResetUsage(key.ID); err != nil || k.UsedTokens != 0 || k.Remaining() != 9000 {
		t.Fatalf("ResetUsage: %v %+v", err, k)
	}
	if err := again.Delete(key.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := again.lookup(secret); ok {
		t.Fatalf("a deleted key still works")
	}
	if _, ok := again.lookup(other); !ok {
		t.Fatalf("deleting one key broke another")
	}
	_, revokeErr := again.Revoke("lk-nope", true)
	_, updateErr := again.Update("lk-nope", "", nil, 0)
	_, resetErr := again.ResetUsage("lk-nope")
	for name, err := range map[string]error{
		"Delete": again.Delete(key.ID), "Revoke": revokeErr, "Update": updateErr, "ResetUsage": resetErr,
	} {
		if !errors.Is(err, ErrKeyNotFound) {
			t.Fatalf("%s of an unknown key: want ErrKeyNotFound, got %v", name, err)
		}
	}

	// What cannot be a key.
	if _, _, err := again.Create("x", []string{"has space"}, 0); err == nil {
		t.Fatalf("a model name with a space must be refused")
	}
	if _, _, err := again.Create("x", []string{"bad[pattern"}, 0); err == nil {
		t.Fatalf("a broken pattern must be refused")
	}
	if _, _, err := again.Create("x", nil, -1); err == nil {
		t.Fatalf("a negative quota must be refused")
	}

	// A file that cannot be read is an error, and is never replaced.
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(dir); err == nil {
		t.Fatalf("a damaged store must not open")
	}
	if raw, _ := os.ReadFile(path); string(raw) != "{not json" {
		t.Fatalf("a damaged store was overwritten")
	}
	if _, err := OpenStore(" "); err == nil {
		t.Fatalf("a store needs a directory")
	}
}

func TestStoreReservesQuota(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, _, _ := s.Create("q", nil, 100)
	if ok, left := s.reserve(key.ID, 60); !ok || left != 100 {
		t.Fatalf("first reservation: %v %d", ok, left)
	}
	if ok, left := s.reserve(key.ID, 60); ok || left != 40 {
		t.Fatalf("a reservation over what is left must fail and say what is left: %v %d", ok, left)
	}
	s.settle(key.ID, 60, 30) // it used half of what it reserved
	if k, _ := s.Get(key.ID); k.UsedTokens != 30 || k.Remaining() != 70 {
		t.Fatalf("after settling: %+v", k)
	}
	if ok, _ := s.reserve(key.ID, 71); ok {
		t.Fatalf("71 of 70 must not fit")
	}
	if ok, _ := s.reserve(key.ID, 70); !ok {
		t.Fatalf("70 of 70 must fit")
	}
	s.settle(key.ID, 70, 90) // a provider may answer longer than estimated
	if k, _ := s.Get(key.ID); k.UsedTokens != 120 || k.Remaining() != 0 {
		t.Fatalf("an overrun is booked in full: %+v", k)
	}
	if ok, left := s.reserve(key.ID, 1); ok || left != 0 {
		t.Fatalf("a spent key reserves nothing: %v %d", ok, left)
	}

	// Requests at once cannot spend the same tokens.
	race, _, _ := s.Create("race", nil, 100)
	var won atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := s.reserve(race.ID, 10); ok {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 10 {
		t.Fatalf("%d reservations of 10 fit into 100", won.Load())
	}

	free, _, _ := s.Create("free", nil, 0)
	if ok, left := s.reserve(free.ID, 1<<40); !ok || left != -1 || free.Remaining() != -1 {
		t.Fatalf("a key without a quota: %v %d", ok, left)
	}
	_, _ = s.Revoke(free.ID, true)
	if ok, _ := s.reserve(free.ID, 1); ok {
		t.Fatalf("a revoked key reserves nothing")
	}
	if ok, _ := s.reserve("lk-nope", 1); ok {
		t.Fatalf("an unknown key reserves nothing")
	}
}

// ---------- Providers ----------

func TestOnlyAnAPIKeyCanBeRelayed(t *testing.T) {
	good := Upstream{Dialect: "openai", BaseURL: "https://api.example.com/v1/", APIKey: providerKey}
	v, err := good.validate()
	if err != nil || v.BaseURL != "https://api.example.com/v1" || v.AuthKind != "api_key" || v.Dialect != DialectOpenAI {
		t.Fatalf("a plain API key: %v %+v", err, v)
	}
	for _, kind := range []string{"api_key", "api-key", "API Key", "apikey", ""} {
		u := good
		u.AuthKind = kind
		if err := ValidateUpstream(u); err != nil {
			t.Fatalf("auth kind %q is an API key: %v", kind, err)
		}
	}
	jwt := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ1c2VyIn0.c2lnbmF0dXJl"
	bad := map[string]Upstream{
		"oauth":               {Dialect: "anthropic", BaseURL: "https://a.example/v1", APIKey: providerKey, AuthKind: "oauth"},
		"OAuth":               {Dialect: "anthropic", BaseURL: "https://a.example/v1", APIKey: providerKey, AuthKind: "OAuth"},
		"subscription":        {Dialect: "openai", BaseURL: "https://a.example/v1", APIKey: providerKey, AuthKind: "subscription"},
		"acp":                 {Dialect: "openai", BaseURL: "https://a.example/v1", APIKey: providerKey, AuthKind: "acp"},
		"an unknown kind":     {Dialect: "openai", BaseURL: "https://a.example/v1", APIKey: providerKey, AuthKind: "claude-code"},
		"anthropic oauth":     {Dialect: "anthropic", BaseURL: "https://a.example/v1", APIKey: "sk-ant-oat01-abcdefabcdef"},
		"anthropic refresh":   {Dialect: "anthropic", BaseURL: "https://a.example/v1", APIKey: "sk-ant-ort01-abcdefabcdef"},
		"a session JWT":       {Dialect: "openai", BaseURL: "https://a.example/v1", APIKey: jwt},
		"no key":              {Dialect: "openai", BaseURL: "https://a.example/v1", APIKey: "  "},
		"a key with a space":  {Dialect: "openai", BaseURL: "https://a.example/v1", APIKey: "sk abc"},
		"a gateway key":       {Dialect: "openai", BaseURL: "https://a.example/v1", APIKey: KeyPrefix + "abcdefabcdefabcdefabcdefabcdefab"},
		"no dialect":          {BaseURL: "https://a.example/v1", APIKey: providerKey},
		"an unknown dialect":  {Dialect: "gemini", BaseURL: "https://a.example/v1", APIKey: providerKey},
		"no base URL":         {Dialect: "openai", APIKey: providerKey},
		"a base URL of ftp":   {Dialect: "openai", BaseURL: "ftp://a.example/v1", APIKey: providerKey},
		"a URL with a login":  {Dialect: "openai", BaseURL: "https://user:pw@a.example/v1", APIKey: providerKey},
		"a broken model rule": {Dialect: "openai", BaseURL: "https://a.example/v1", APIKey: providerKey, Models: []string{"a b"}},
	}
	for name, u := range bad {
		err := ValidateUpstream(u)
		if err == nil {
			t.Fatalf("%s must be refused", name)
		}
		if key := strings.TrimSpace(u.APIKey); len(key) > 8 && strings.Contains(err.Error(), key) {
			t.Fatalf("%s: the error quotes the credential: %v", name, err)
		}
	}

	if _, err := New(Options{DataDir: t.TempDir(), Upstreams: []Upstream{bad["oauth"]}}); err == nil {
		t.Fatalf("a gateway must not start with an OAuth provider")
	}
	g, err := New(Options{DataDir: t.TempDir(), Upstreams: []Upstream{good}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := g.SetUpstreams([]Upstream{good, good}); err == nil {
		t.Fatalf("two providers of one dialect must be refused")
	}
	if err := g.SetUpstreams([]Upstream{good, bad["subscription"]}); err == nil {
		t.Fatalf("one bad provider refuses the whole change")
	}
	if got := g.Dialects(); len(got) != 1 || got[0] != DialectOpenAI {
		t.Fatalf("a refused change must leave the providers as they were: %v", got)
	}
	if err := g.SetUpstreams(nil); err != nil || len(g.Dialects()) != 0 {
		t.Fatalf("no providers at all is allowed: %v", err)
	}
}

func TestLocalPeer(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:5000":       true,
		"[::1]:5000":           true,
		"192.168.1.20:5000":    true,
		"10.0.0.7:1":           true,
		"172.16.9.9:1":         true,
		"172.32.0.1:1":         false,
		"169.254.10.1:1":       true,
		"[fe80::1%en0]:1":      true,
		"[fd12:3456::1]:1":     true,
		"100.64.0.1:1":         true,
		"100.127.255.254:1":    true,
		"100.128.0.1:1":        false,
		"8.8.8.8:53":           false,
		"[2001:4860::8888]:53": false,
		"not-an-address":       false,
		"":                     false,
	} {
		if got := localPeer(addr); got != want {
			t.Errorf("localPeer(%q) = %v, want %v", addr, got, want)
		}
	}
}

// ---------- The relay ----------

// provider is a model provider that answers both dialects and records what
// it was sent.
type provider struct {
	t *testing.T

	mu      sync.Mutex
	calls   int
	path    string
	header  http.Header
	body    map[string]any
	status  int           // an error to answer with, 0 = none
	noUsage bool          // leave the token counts out
	gate    chan struct{} // when set, a stream waits here after its first event
	hold    chan struct{} // when set, every answer waits here
}

func (p *provider) last() (path string, header http.Header, body map[string]any, calls int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.path, p.header, p.body, p.calls
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	p.mu.Lock()
	p.calls++
	p.path, p.header, p.body = r.URL.Path, r.Header.Clone(), body
	status, noUsage, gate, hold := p.status, p.noUsage, p.gate, p.hold
	p.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	if status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(status)
		// Some providers quote the key they refuse.
		_, _ = io.WriteString(w, `{"error":{"message":"problem with key `+providerKey+`","type":"upstream_error"}}`)
		return
	}
	stream, _ := body["stream"].(bool)
	anthropic := strings.HasSuffix(r.URL.Path, "/messages")
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Request-Id", "req_123")
		switch {
		case noUsage:
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"Hello there"}}]}`)
		case anthropic:
			_, _ = io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"Hello"}],"usage":{"input_tokens":12,"output_tokens":8}}`)
		default:
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"Hello"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)
		}
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	fl := w.(http.Flusher)
	send := func(s string) {
		_, _ = io.WriteString(w, s)
		fl.Flush()
	}
	wait := func() {
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}
	}
	if anthropic {
		send("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":25,\"output_tokens\":1}}}\n\n")
		wait()
		send("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello\"}}\n\n")
		send("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":15}}\n\n")
		send("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		return
	}
	send("data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n")
	wait()
	send("data: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\n")
	if opts, _ := body["stream_options"].(map[string]any); opts["include_usage"] == true && !noUsage {
		send("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3,\"total_tokens\":10}}\n\n")
	}
	send("data: [DONE]\n\n")
}

type rig struct {
	t       *testing.T
	up      *provider
	gateway *Gateway
	url     string // the gateway
	key     Key
	secret  string
}

// newRig starts a provider, and a gateway that relays both dialects to it.
func newRig(t *testing.T, tune func(o *Options, openai, anthropic *Upstream)) *rig {
	t.Helper()
	up := &provider{t: t}
	ups := httptest.NewServer(up)
	t.Cleanup(ups.Close)
	openai := Upstream{Dialect: "openai", BaseURL: ups.URL + "/v1", APIKey: providerKey, Models: []string{"gpt-4o-mini", "gpt-4o"}}
	anthropic := Upstream{Dialect: "anthropic", BaseURL: ups.URL + "/v1", APIKey: providerKey, AuthKind: "api_key"}
	opts := Options{DataDir: t.TempDir(), Listen: "127.0.0.1:0"}
	if tune != nil {
		tune(&opts, &openai, &anthropic)
	}
	opts.Upstreams = []Upstream{openai, anthropic}
	g, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	gs := httptest.NewServer(g.Handler())
	t.Cleanup(gs.Close)
	key, secret, err := g.Store().Create("Mia", []string{"gpt-4o-mini", "claude-*"}, 100_000)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return &rig{t: t, up: up, gateway: g, url: gs.URL, key: key, secret: secret}
}

func (r *rig) used() int64 {
	k, _ := r.gateway.Store().Get(r.key.ID)
	return k.UsedTokens
}

// post sends a request as an OpenAI client (Authorization) or an Anthropic
// one (x-api-key) would.
func (r *rig) post(path, secret, body string, anthropic bool) *http.Response {
	r.t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.url+path, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "session=guest-cookie")
	if secret != "" {
		if anthropic {
			req.Header.Set("x-api-key", secret)
		} else {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(raw)
}

// noSecrets fails when what a guest received holds the provider's key.
func noSecrets(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, providerKey) {
		t.Fatalf("%s leaks the provider's key: %s", what, text)
	}
}

func TestRelayOpenAI(t *testing.T) {
	r := newRig(t, nil)

	// ---- A JSON answer ----
	resp := r.post("/v1/chat/completions", r.secret, `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}],"max_tokens":50}`, false)
	text := readAll(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(text, `"content":"Hello"`) || resp.Header.Get("Request-Id") != "req_123" {
		t.Fatalf("JSON answer: %d %s", resp.StatusCode, text)
	}
	path, header, body, calls := r.up.last()
	if calls != 1 || path != "/v1/chat/completions" || body["model"] != "gpt-4o-mini" || body["max_tokens"] != float64(50) {
		t.Fatalf("what the provider got: %d %s %v", calls, path, body)
	}
	if header.Get("Authorization") != "Bearer "+providerKey {
		t.Fatalf("the provider must get the host's key, got %q", header.Get("Authorization"))
	}
	for name, values := range header {
		for _, v := range values {
			if strings.Contains(v, r.secret) || strings.Contains(v, "guest-cookie") {
				t.Fatalf("the guest's %s reached the provider", name)
			}
		}
	}
	if header.Get("Cookie") != "" || header.Get("X-Api-Key") != "" {
		t.Fatalf("headers that are not the provider's were forwarded: %v", header)
	}
	if r.used() != 15 {
		t.Fatalf("booked %d tokens, the provider reported 15", r.used())
	}

	// ---- A stream: passed on as it arrives, counted from its last event ----
	gate := make(chan struct{})
	r.up.mu.Lock()
	r.up.gate = gate
	r.up.mu.Unlock()
	resp = r.post("/v1/chat/completions", r.secret, `{"model":"gpt-4o-mini","stream":true,"temperature":0.25,"messages":[{"role":"user","content":"hi"}]}`, false)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	br := bufio.NewReader(resp.Body)
	first := make(chan string, 1)
	go func() {
		line, _ := br.ReadString('\n')
		first <- line
	}()
	select {
	case line := <-first:
		// The provider is still waiting at its gate: this event was not
		// held back until the end of the stream.
		if !strings.Contains(line, `"Hel"`) {
			t.Fatalf("first event: %q", line)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("the first event of a stream did not arrive while the provider was still sending")
	}
	close(gate)
	rest, _ := io.ReadAll(br)
	resp.Body.Close()
	if !strings.Contains(string(rest), `"lo"`) || !strings.Contains(string(rest), `"total_tokens":10`) || !strings.HasSuffix(string(rest), "data: [DONE]\n\n") {
		t.Fatalf("the rest of the stream: %q", rest)
	}
	_, _, body, _ = r.up.last()
	if opts, _ := body["stream_options"].(map[string]any); opts["include_usage"] != true {
		t.Fatalf("the gateway must ask a stream for its usage: %v", body)
	}
	if body["temperature"] != 0.25 || body["model"] != "gpt-4o-mini" {
		t.Fatalf("the rest of the request must be untouched: %v", body)
	}
	if r.used() != 25 {
		t.Fatalf("after the stream %d tokens are booked, want 15 + 10", r.used())
	}
	r.up.mu.Lock()
	r.up.gate = nil
	r.up.mu.Unlock()

	// ---- A provider that reports nothing: an estimate, never zero ----
	r.up.mu.Lock()
	r.up.noUsage = true
	r.up.mu.Unlock()
	before := r.used()
	readAll(t, r.post("/v1/chat/completions", r.secret, `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`, false))
	afterJSON := r.used()
	readAll(t, r.post("/v1/chat/completions", r.secret, `{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"hi"}]}`, false))
	if afterJSON <= before || r.used() <= afterJSON {
		t.Fatalf("an answer without usage must still cost something: %d → %d → %d", before, afterJSON, r.used())
	}
	if k, _ := r.gateway.Store().Get(r.key.ID); k.Requests != 4 || k.LastUsedAt.IsZero() {
		t.Fatalf("requests are counted: %+v", k)
	}
}

func TestRelayLeavesStreamOptionsAloneWhenAsked(t *testing.T) {
	r := newRig(t, func(_ *Options, openai, _ *Upstream) { openai.NoUsageInjection = true })
	readAll(t, r.post("/v1/chat/completions", r.secret, `{"model":"gpt-4o-mini","stream":true,"messages":[]}`, false))
	if _, _, body, _ := r.up.last(); body["stream_options"] != nil {
		t.Fatalf("NoUsageInjection must leave the request as it is: %v", body)
	}
	if r.used() <= 0 {
		t.Fatalf("a stream without usage is estimated")
	}
	// A client that asked for usage itself is not rewritten either way.
	patched, err := withStreamUsage([]byte(`{"model":"m","stream":true,"stream_options":{"include_usage":false,"x":1},"n":1.50}`))
	if err != nil || !strings.Contains(string(patched), `"include_usage":true`) || !strings.Contains(string(patched), `"x":1`) || !strings.Contains(string(patched), `"n":1.50`) {
		t.Fatalf("withStreamUsage: %v %s", err, patched)
	}
}

func TestRelayAnthropic(t *testing.T) {
	r := newRig(t, nil)
	resp := r.post("/v1/messages", r.secret, `{"model":"claude-sonnet-5","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`, true)
	text := readAll(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(text, `"text":"Hello"`) {
		t.Fatalf("JSON answer: %d %s", resp.StatusCode, text)
	}
	path, header, _, _ := r.up.last()
	if path != "/v1/messages" || header.Get("X-Api-Key") != providerKey || header.Get("Anthropic-Version") != anthropicVersion || header.Get("Authorization") != "" {
		t.Fatalf("what the provider got: %s %v", path, header)
	}
	if r.used() != 20 {
		t.Fatalf("booked %d tokens, the provider reported 12 + 8", r.used())
	}

	// The client's API version and betas go through; its key does not.
	req, _ := http.NewRequest(http.MethodPost, r.url+"/v1/messages", strings.NewReader(`{"model":"claude-sonnet-5","max_tokens":100,"stream":true,"messages":[]}`))
	req.Header.Set("x-api-key", r.secret)
	req.Header.Set("anthropic-version", "2024-10-22")
	req.Header.Set("anthropic-beta", "tools-2099")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	stream := readAll(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(stream, "event: message_start\n") || !strings.HasSuffix(stream, "data: {\"type\":\"message_stop\"}\n\n") {
		t.Fatalf("stream: %d %q", resp.StatusCode, stream)
	}
	_, header, body, _ := r.up.last()
	if header.Get("Anthropic-Version") != "2024-10-22" || header.Get("Anthropic-Beta") != "tools-2099" || header.Get("X-Api-Key") != providerKey {
		t.Fatalf("headers of the stream request: %v", header)
	}
	if body["stream_options"] != nil {
		t.Fatalf("an Anthropic request is never rewritten: %v", body)
	}
	if r.used() != 60 {
		t.Fatalf("after the stream %d tokens are booked, want 20 + 25 + 15", r.used())
	}

	// A refusal reads as an Anthropic error.
	resp = r.post("/v1/messages", r.secret, `{"model":"gpt-4o","max_tokens":10,"messages":[]}`, true)
	var out struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(readAll(t, resp)), &out); err != nil || resp.StatusCode != 403 || out.Type != "error" || out.Error.Type != "permission_error" {
		t.Fatalf("an Anthropic refusal: %d %+v %v", resp.StatusCode, out, err)
	}
}

func TestRelayRefusals(t *testing.T) {
	r := newRig(t, func(o *Options, _, _ *Upstream) { o.MaxConcurrentPerKey = 1 })
	ok := `{"model":"gpt-4o-mini","messages":[],"max_tokens":10}`
	status := func(resp *http.Response) (int, string) {
		text := readAll(t, resp)
		noSecrets(t, "a refusal", text)
		return resp.StatusCode, text
	}
	calls := func() int { _, _, _, n := r.up.last(); return n }

	if st, text := status(r.post("/v1/chat/completions", "", ok, false)); st != 401 || !strings.Contains(text, "authentication_error") {
		t.Fatalf("no key: %d %s", st, text)
	}
	if st, _ := status(r.post("/v1/chat/completions", KeyPrefix+strings.Repeat("a", 32), ok, false)); st != 401 {
		t.Fatalf("an unknown key: %d", st)
	}
	// The provider's own key is no key of the gateway.
	if st, _ := status(r.post("/v1/chat/completions", providerKey, ok, false)); st != 401 {
		t.Fatalf("the provider's key: %d", st)
	}
	// Models: the key's list, and the provider's.
	if st, text := status(r.post("/v1/chat/completions", r.secret, `{"model":"gpt-4o","messages":[]}`, false)); st != 403 || !strings.Contains(text, "gpt-4o") {
		t.Fatalf("a model outside the key's list: %d %s", st, text)
	}
	wide, wideSecret, _ := r.gateway.Store().Create("wide", nil, 0)
	if st, _ := status(r.post("/v1/chat/completions", wideSecret, `{"model":"o9-secret-model","messages":[]}`, false)); st != 403 {
		t.Fatalf("a model the host does not offer: %d", st)
	}
	if st, _ := status(r.post("/v1/chat/completions", r.secret, `{"messages":[]}`, false)); st != 400 {
		t.Fatalf("no model: %d", st)
	}
	if st, _ := status(r.post("/v1/chat/completions", r.secret, `{not json`, false)); st != 400 {
		t.Fatalf("a body that is not JSON: %d", st)
	}
	if calls() != 0 {
		t.Fatalf("a refused request reached the provider (%d calls)", calls())
	}

	// Quota: a request that may cost more than what is left never starts.
	small, smallSecret, _ := r.gateway.Store().Create("small", nil, 100)
	if st, text := status(r.post("/v1/chat/completions", smallSecret, `{"model":"gpt-4o-mini","messages":[],"max_tokens":5000}`, false)); st != 429 || !strings.Contains(text, "insufficient_quota") {
		t.Fatalf("over quota: %d %s", st, text)
	}
	if st, _ := status(r.post("/v1/chat/completions", smallSecret, `{"model":"gpt-4o-mini","messages":[],"max_completion_tokens":5000}`, false)); st != 429 {
		t.Fatalf("over quota by max_completion_tokens: %d", st)
	}
	if calls() != 0 {
		t.Fatalf("an over-quota request reached the provider")
	}
	if st, _ := status(r.post("/v1/chat/completions", smallSecret, `{"model":"gpt-4o-mini","messages":[],"max_tokens":20}`, false)); st != 200 {
		t.Fatalf("a request within the quota: %d", st)
	}
	if k, _ := r.gateway.Store().Get(small.ID); k.UsedTokens != 15 || k.Remaining() != 85 {
		t.Fatalf("the quota after one request: %+v", k)
	}
	if _, err := r.gateway.Store().Update(small.ID, "", nil, 10); err != nil {
		t.Fatal(err)
	}
	if st, _ := status(r.post("/v1/chat/completions", smallSecret, `{"model":"gpt-4o-mini","messages":[],"max_tokens":1}`, false)); st != 429 {
		t.Fatalf("a spent key: %d", st)
	}

	// A revoked key stops at once.
	_, _ = r.gateway.Store().Revoke(wide.ID, true)
	if st, text := status(r.post("/v1/chat/completions", wideSecret, ok, false)); st != 401 || !strings.Contains(text, "revoked") {
		t.Fatalf("a revoked key: %d %s", st, text)
	}

	// The provider's refusals: its words about the host's key stay here,
	// and a refusal costs nothing.
	before := r.used()
	n := calls()
	for _, upstream := range []int{401, 403} {
		r.up.mu.Lock()
		r.up.status = upstream
		r.up.mu.Unlock()
		if st, text := status(r.post("/v1/chat/completions", r.secret, ok, false)); st != 502 || strings.Contains(text, "problem with key") {
			t.Fatalf("the provider answering %d: %d %s", upstream, st, text)
		}
	}
	r.up.mu.Lock()
	r.up.status = 429
	r.up.mu.Unlock()
	resp := r.post("/v1/chat/completions", r.secret, ok, false)
	if st, text := status(resp); st != 429 || !strings.Contains(text, "[redacted]") || resp.Header.Get("Retry-After") != "7" {
		t.Fatalf("the provider's rate limit is passed on, without its key: %d %s", st, text)
	}
	r.up.mu.Lock()
	r.up.status = 0
	r.up.mu.Unlock()
	if calls() != n+3 || r.used() != before {
		t.Fatalf("refusals of the provider: %d calls, %d tokens booked", calls()-n, r.used()-before)
	}

	// One request at a time for this key.
	hold := make(chan struct{})
	r.up.mu.Lock()
	r.up.hold = hold
	r.up.mu.Unlock()
	done := make(chan int, 1)
	go func() {
		resp := r.post("/v1/chat/completions", r.secret, ok, false)
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		done <- resp.StatusCode
	}()
	deadline := time.Now().Add(4 * time.Second)
	for calls() == n+3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if st, text := status(r.post("/v1/chat/completions", r.secret, ok, false)); st != 429 || !strings.Contains(text, "rate_limit_error") {
		t.Fatalf("a second request at once: %d %s", st, text)
	}
	close(hold)
	if st := <-done; st != 200 {
		t.Fatalf("the first request: %d", st)
	}
	r.up.mu.Lock()
	r.up.hold = nil
	r.up.mu.Unlock()
	if st, _ := status(r.post("/v1/chat/completions", r.secret, ok, false)); st != 200 {
		t.Fatalf("after the first finished: %d", st)
	}

	// Routes and methods.
	for path, want := range map[string]int{"/v1/embeddings": 404, "/v1/messages/count_tokens": 404, "/": 404} {
		if st, _ := status(r.post(path, r.secret, ok, false)); st != want {
			t.Fatalf("POST %s = %d, want %d", path, st, want)
		}
	}
	get, err := http.Get(r.url + "/v1/chat/completions")
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := status(get); st != 405 {
		t.Fatalf("GET of a POST route: %d", st)
	}

	// No provider for a dialect.
	if err := r.gateway.SetUpstreams(nil); err != nil {
		t.Fatal(err)
	}
	if st, _ := status(r.post("/v1/messages", r.secret, `{"model":"claude-x","max_tokens":1,"messages":[]}`, true)); st != 503 {
		t.Fatalf("no provider: %d", st)
	}
}

func TestWrongKeysAreSlowedDownAndStrangersKeptOut(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var clock sync.Mutex
	r := newRig(t, func(o *Options, _, _ *Upstream) {
		o.Now = func() time.Time {
			clock.Lock()
			defer clock.Unlock()
			return now
		}
	})
	ok := `{"model":"gpt-4o-mini","messages":[]}`
	for i := 0; i <= badKeyLimit; i++ {
		resp := r.post("/v1/chat/completions", KeyPrefix+strings.Repeat("b", 32), ok, false)
		if readAll(t, resp); resp.StatusCode != 401 {
			t.Fatalf("wrong key %d: %d", i, resp.StatusCode)
		}
	}
	// Even the right key waits now: guessing is not worth it.
	resp := r.post("/v1/chat/completions", r.secret, ok, false)
	if readAll(t, resp); resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("after too many wrong keys: %d", resp.StatusCode)
	}
	clock.Lock()
	now = now.Add(61 * time.Second)
	clock.Unlock()
	resp = r.post("/v1/chat/completions", r.secret, ok, false)
	if readAll(t, resp); resp.StatusCode != 200 {
		t.Fatalf("a minute later: %d", resp.StatusCode)
	}

	// An address outside the local network is not served at all.
	h := r.gateway.Handler()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(ok))
	req.Header.Set("Authorization", "Bearer "+r.secret)
	req.RemoteAddr = "203.0.113.9:4444"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("a public address: %d", rec.Code)
	}
	open := newRig(t, func(o *Options, _, _ *Upstream) { o.AllowPublic = true })
	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.RemoteAddr = "203.0.113.9:4444"
	rec = httptest.NewRecorder()
	open.gateway.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("AllowPublic: %d", rec.Code)
	}
}

func TestModelsAndUsage(t *testing.T) {
	r := newRig(t, nil)
	get := func(path, secret string, anthropic bool) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, r.url+path, nil)
		if anthropic {
			req.Header.Set("x-api-key", secret)
		} else if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		_ = json.Unmarshal([]byte(readAll(t, resp)), &out)
		return resp.StatusCode, out
	}
	ids := func(out map[string]any) []string {
		var got []string
		list, _ := out["data"].([]any)
		for _, item := range list {
			m, _ := item.(map[string]any)
			if m["object"] != "model" || m["type"] != "model" {
				t.Fatalf("a model entry must read in both dialects: %v", m)
			}
			got = append(got, m["id"].(string))
		}
		return got
	}

	// Mia's key: gpt-4o-mini of the OpenAI provider's two; "claude-*" is a
	// pattern, not a model, and the Anthropic provider names none.
	st, out := get("/v1/models", r.secret, false)
	if got := ids(out); st != 200 || len(got) != 1 || got[0] != "gpt-4o-mini" || out["object"] != "list" {
		t.Fatalf("models of a limited key: %d %v", st, got)
	}
	_, wideSecret, _ := r.gateway.Store().Create("wide", []string{"gpt-4o", "claude-sonnet-5"}, 0)
	st, out = get("/v1/models", wideSecret, true)
	if got := strings.Join(ids(out), ","); st != 200 || got != "gpt-4o,claude-sonnet-5" {
		t.Fatalf("models of another key: %d %q", st, got)
	}
	if st, _ := get("/v1/models", "", false); st != 401 {
		t.Fatalf("models without a key: %d", st)
	}

	readAll(t, r.post("/v1/chat/completions", r.secret, `{"model":"gpt-4o-mini","messages":[]}`, false))
	st, out = get("/v1/usage", r.secret, false)
	if st != 200 || out["used_tokens"] != float64(15) || out["remaining_tokens"] != float64(100_000-15) || out["name"] != "Mia" || out["requests"] != float64(1) {
		t.Fatalf("usage: %d %v", st, out)
	}
	for _, v := range out {
		if s, _ := v.(string); strings.Contains(s, r.secret) || strings.Contains(s, r.key.Hash) {
			t.Fatalf("usage must not echo the key: %v", out)
		}
	}
	st, out = get("/healthz", "", false)
	if st != 200 || out["ok"] != true {
		t.Fatalf("healthz: %d %v", st, out)
	}
}

func TestGatewayListensOnOnePortWithAndWithoutTLS(t *testing.T) {
	dir := t.TempDir()
	g, err := New(Options{DataDir: dir, Listen: "127.0.0.1:0", TLS: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if g.Addr() != "" {
		t.Fatalf("New must not listen")
	}
	if err := g.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := g.Start(); err != nil {
		t.Fatalf("Start twice: %v", err)
	}
	addr, fp := g.Addr(), g.TLSFingerprint()
	if _, ok := passport.NormalizeFingerprint(fp); !ok || addr == "" {
		t.Fatalf("addr %q fingerprint %q", addr, fp)
	}

	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("plain http: %v", err)
	}
	if readAll(t, resp); resp.StatusCode != 200 {
		t.Fatalf("plain http: %d", resp.StatusCode)
	}
	pinned := &http.Client{Transport: &http.Transport{TLSClientConfig: passport.PinnedTLSConfig(fp)}}
	defer pinned.CloseIdleConnections()
	resp, err = pinned.Get("https://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("pinned https: %v", err)
	}
	if readAll(t, resp); resp.StatusCode != 200 {
		t.Fatalf("pinned https: %d", resp.StatusCode)
	}
	wrong := &http.Client{Transport: &http.Transport{TLSClientConfig: passport.PinnedTLSConfig("sha256:" + strings.Repeat("0", 64))}}
	defer wrong.CloseIdleConnections()
	if resp, err := wrong.Get("https://" + addr + "/healthz"); err == nil {
		resp.Body.Close()
		t.Fatalf("a wrong pin must refuse the gateway")
	}

	if err := g.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := g.Stop(); err != nil {
		t.Fatalf("Stop twice: %v", err)
	}
	if err := g.Start(); err == nil {
		t.Fatalf("a stopped gateway cannot start again")
	}
	if _, err := http.Get("http://" + addr + "/healthz"); err == nil {
		t.Fatalf("a stopped gateway still answers")
	}

	// The certificate, and so the pin, is kept; without TLS there is none.
	again, err := New(Options{DataDir: dir, TLS: true})
	if err != nil || again.TLSFingerprint() != fp {
		t.Fatalf("the fingerprint must survive a restart: %v %q", err, again.TLSFingerprint())
	}
	plain, err := New(Options{DataDir: t.TempDir()})
	if err != nil || plain.TLSFingerprint() != "" || plain.opts.Listen != DefaultListen || plain.opts.MaxConcurrentPerKey != defaultPerKeyRequests {
		t.Fatalf("defaults: %v %+v", err, plain.opts)
	}
	if err := plain.Stop(); err != nil {
		t.Fatalf("Stop of a gateway that never started: %v", err)
	}
	if _, err := New(Options{}); err == nil {
		t.Fatalf("a gateway needs a data directory")
	}
}
