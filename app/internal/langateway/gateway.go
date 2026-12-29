// Package langateway is the LAN model relay: a small listener through which
// the people a host invited use the host's model provider, without ever
// seeing the host's API key.
//
// A guest gets a key of the gateway's own ("sk-al-lan-…"), limited to some
// models and to a number of tokens, and points any OpenAI- or
// Anthropic-compatible client at the gateway:
//
//	GET  /v1/models             the models the key may use
//	POST /v1/chat/completions   forwarded to the host's OpenAI-dialect provider
//	POST /v1/messages           forwarded to the host's Anthropic-dialect provider
//	GET  /v1/usage              the key's own quota
//
// A request is forwarded in the dialect it came in: nothing is translated.
// The gateway checks the key and the model, reserves the tokens the request
// may cost, swaps the guest's key for the provider's, streams the answer
// back as it arrives, and books the tokens the provider reports.
//
// Only a provider API key can be relayed. A sign-in (OAuth), a subscription
// or an ACP agent belongs to one person and is refused (Upstream.validate):
// relaying it would lend out an account, not a metered key.
//
// The package uses the standard library and package passport (for TLS on
// the same port) only, and keeps all of its state in a Gateway value.
package langateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/passport"
)

const (
	// DefaultListen is the relay's port on every interface.
	DefaultListen = ":19881"

	DialectOpenAI    = "openai"
	DialectAnthropic = "anthropic"

	tlsCertFile = "lan_gateway_tls.pem"
	tlsKeyFile  = "lan_gateway_tls_key.pem"

	maxRequestBody  = 32 << 20
	maxJSONResponse = 64 << 20
	// defaultOutputReserve is reserved for the answer of a request that
	// does not say how long it may be.
	defaultOutputReserve = 1024
	// maxInputEstimate bounds the estimate of a request's own tokens: an
	// attached image is many bytes and few tokens.
	maxInputEstimate      = 200_000
	defaultPerKeyRequests = 4
	badKeyLimit           = 20 // wrong keys per minute and address
	anthropicVersion      = "2023-06-01"
)

// Upstream is a provider the gateway forwards to.
type Upstream struct {
	// Dialect is "openai" (POST {BaseURL}/chat/completions) or "anthropic"
	// (POST {BaseURL}/messages).
	Dialect string
	// BaseURL is the provider's API root with its version segment, such as
	// "https://api.openai.com/v1" or "https://api.anthropic.com/v1".
	BaseURL string
	// APIKey is the provider's API key. It never leaves the host.
	APIKey string
	// AuthKind says what APIKey is: "" or "api_key". Anything else ("oauth",
	// "subscription", "acp", …) is refused.
	AuthKind string
	// Models are the models offered to guests. An entry may end in "*".
	// Empty offers whatever a guest's key allows.
	Models []string
	// NoUsageInjection leaves a streaming OpenAI-dialect request as it is.
	// By default the gateway asks the provider to report the tokens of a
	// stream (stream_options.include_usage), which is how it knows them.
	NoUsageInjection bool
}

func normalizeDialect(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case "openai", "openai-compatible", "openai_compatible", "openai-completions", "openai_completions", "chat_completions", "chat-completions":
		return DialectOpenAI
	case "anthropic", "anthropic-messages", "anthropic_messages", "messages":
		return DialectAnthropic
	}
	return ""
}

// sessionCredential reports whether key has the shape of a sign-in token
// rather than a provider API key: an Anthropic OAuth access or refresh
// token, or a JWT (the access token of a ChatGPT or Codex sign-in).
func sessionCredential(key string) bool {
	return strings.HasPrefix(key, "sk-ant-oat") || strings.HasPrefix(key, "sk-ant-ort") ||
		(strings.HasPrefix(key, "eyJ") && strings.Count(key, ".") == 2)
}

// validate returns u in canonical form, or why it cannot be relayed. The
// error never contains the key.
func (u Upstream) validate() (Upstream, error) {
	d := normalizeDialect(u.Dialect)
	if d == "" {
		return Upstream{}, fmt.Errorf("langateway: provider dialect %q is not supported (openai or anthropic)", u.Dialect)
	}
	u.Dialect = d
	kind := strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(strings.TrimSpace(u.AuthKind)))
	switch kind {
	case "", "api_key", "apikey", "key":
	default:
		return Upstream{}, fmt.Errorf("langateway: a %q credential cannot be relayed: only a provider API key can be shared on the LAN", u.AuthKind)
	}
	u.AuthKind = "api_key"
	u.APIKey = strings.TrimSpace(u.APIKey)
	switch {
	case u.APIKey == "":
		return Upstream{}, fmt.Errorf("langateway: the %s provider has no API key", d)
	case strings.ContainsAny(u.APIKey, " \t\r\n"):
		return Upstream{}, fmt.Errorf("langateway: the %s provider's API key is malformed", d)
	case strings.HasPrefix(u.APIKey, KeyPrefix):
		return Upstream{}, errors.New("langateway: a gateway key cannot be a provider's key")
	case sessionCredential(u.APIKey):
		return Upstream{}, fmt.Errorf("langateway: the %s credential is a sign-in token, not an API key: it cannot be relayed", d)
	}
	base, err := url.Parse(strings.TrimSpace(u.BaseURL))
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.User != nil {
		return Upstream{}, fmt.Errorf("langateway: the %s provider needs an http(s) base URL", d)
	}
	base.RawQuery, base.Fragment = "", ""
	u.BaseURL = strings.TrimRight(base.String(), "/")
	if u.Models, err = cleanModels(u.Models); err != nil {
		return Upstream{}, err
	}
	return u, nil
}

// ValidateUpstream reports why u cannot be relayed, or nil.
func ValidateUpstream(u Upstream) error {
	_, err := u.validate()
	return err
}

// Options configures a Gateway.
type Options struct {
	// DataDir holds lan_gateway.json and, with TLS, the certificate. Required.
	DataDir string
	// Listen is the TCP address. Empty means DefaultListen.
	Listen string
	// Upstreams are the providers to forward to: at most one per dialect.
	// SetUpstreams changes them while the gateway runs.
	Upstreams []Upstream
	// TLS also answers TLS on the same port, with a self-signed certificate
	// kept in DataDir; clients pin TLSFingerprint. Plain HTTP keeps working.
	TLS bool
	// AllowPublic lets addresses outside the local network in. By default
	// only loopback, private, link-local and Tailscale addresses are served.
	AllowPublic bool
	// MaxConcurrentPerKey is how many requests one key may have running.
	// 0 means 4.
	MaxConcurrentPerKey int
	// HTTPClient reaches the providers. nil makes one without an overall
	// timeout, since answers are streams.
	HTTPClient *http.Client
	// Logf receives one line per notable event. nil is silent. No line ever
	// holds a key.
	Logf func(format string, args ...any)
	// Now replaces the clock (tests).
	Now func() time.Time
}

// Gateway is one relay. See the package comment.
type Gateway struct {
	opts   Options
	store  *Store
	client *http.Client
	cert   *tls.Certificate
	fp     string

	mu        sync.Mutex
	upstreams map[string]Upstream // dialect → provider
	running   map[string]int      // key ID → requests in flight
	badKeys   map[string][]time.Time

	lifeMu  sync.Mutex
	ln      net.Listener
	httpSrv *http.Server
	stopped bool
}

// New opens the key store of opts.DataDir and checks the providers. It does
// not listen: call Start, or mount Handler.
func New(opts Options) (*Gateway, error) {
	store, err := OpenStore(opts.DataDir)
	if err != nil {
		return nil, err
	}
	if opts.Now != nil {
		store.now = opts.Now
	}
	if strings.TrimSpace(opts.Listen) == "" {
		opts.Listen = DefaultListen
	}
	if opts.MaxConcurrentPerKey <= 0 {
		opts.MaxConcurrentPerKey = defaultPerKeyRequests
	}
	g := &Gateway{
		opts:    opts,
		store:   store,
		client:  opts.HTTPClient,
		running: map[string]int{},
		badKeys: map[string][]time.Time{},
	}
	if g.client == nil {
		g.client = &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 5 * time.Minute,
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       90 * time.Second,
			ForceAttemptHTTP2:     true,
		}}
	}
	if err := g.SetUpstreams(opts.Upstreams); err != nil {
		return nil, err
	}
	if opts.TLS {
		dir := strings.TrimSpace(opts.DataDir)
		cert, fp, err := passport.LoadOrCreateTLSCert(filepath.Join(dir, tlsCertFile), filepath.Join(dir, tlsKeyFile), "agent-lite lan gateway")
		if err != nil {
			return nil, fmt.Errorf("langateway: TLS certificate: %w", err)
		}
		g.cert, g.fp = &cert, fp
	}
	return g, nil
}

// Store returns the key store, for the host to make and revoke keys.
func (g *Gateway) Store() *Store { return g.store }

// TLSFingerprint returns the pin of the gateway's certificate, or "" when
// it does not answer TLS.
func (g *Gateway) TLSFingerprint() string { return g.fp }

// SetUpstreams replaces the providers. All of them must be valid; on an
// error nothing changes.
func (g *Gateway) SetUpstreams(list []Upstream) error {
	next := map[string]Upstream{}
	for _, u := range list {
		v, err := u.validate()
		if err != nil {
			return err
		}
		if _, dup := next[v.Dialect]; dup {
			return fmt.Errorf("langateway: two %s providers; the gateway forwards each dialect to one", v.Dialect)
		}
		next[v.Dialect] = v
	}
	g.mu.Lock()
	g.upstreams = next
	g.mu.Unlock()
	return nil
}

// Dialects returns the dialects that have a provider, sorted.
func (g *Gateway) Dialects() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.upstreams))
	for d := range g.upstreams {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

func (g *Gateway) upstream(dialect string) (Upstream, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	u, ok := g.upstreams[dialect]
	return u, ok
}

func (g *Gateway) now() time.Time {
	if g.opts.Now != nil {
		return g.opts.Now()
	}
	return time.Now()
}

func (g *Gateway) logf(format string, args ...any) {
	if g.opts.Logf != nil {
		g.opts.Logf(format, args...)
	}
}

// ---------- Listener ----------

// Start binds the listener and serves in the background. Calling it on a
// running gateway does nothing; a stopped one cannot be started again.
func (g *Gateway) Start() error {
	g.lifeMu.Lock()
	defer g.lifeMu.Unlock()
	if g.stopped {
		return errors.New("langateway: the gateway was stopped")
	}
	if g.ln != nil {
		return nil
	}
	ln, err := net.Listen("tcp", g.opts.Listen)
	if err != nil {
		return fmt.Errorf("langateway: listen %s: %w", g.opts.Listen, err)
	}
	if g.cert != nil {
		ln = passport.WrapTLSListener(ln, *g.cert)
	}
	g.ln = ln
	g.httpSrv = &http.Server{
		Handler:           g.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	srv := g.httpSrv
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			g.logf("langateway: listener stopped: %v", err)
		}
	}()
	g.logf("langateway: relaying on %s", ln.Addr())
	return nil
}

// Stop closes the listener and the streams in flight. It is safe to call
// more than once and on a gateway that was never started.
func (g *Gateway) Stop() error {
	g.lifeMu.Lock()
	if g.stopped {
		g.lifeMu.Unlock()
		return nil
	}
	g.stopped = true
	srv := g.httpSrv
	g.lifeMu.Unlock()
	if srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		return srv.Close() // streams still running
	}
	return nil
}

// Addr returns the bound address, or "" before Start.
func (g *Gateway) Addr() string {
	g.lifeMu.Lock()
	defer g.lifeMu.Unlock()
	if g.ln == nil {
		return ""
	}
	return g.ln.Addr().String()
}

// ---------- HTTP ----------

// Handler returns the relay's HTTP handler. Start serves it; an embedder
// may mount it on a listener of its own.
func (g *Gateway) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.opts.AllowPublic && !localPeer(r.RemoteAddr) {
			writeErr(w, dialectOf(r), http.StatusForbidden, "permission_error", "this relay serves the local network only")
			return
		}
		switch strings.TrimSuffix(r.URL.Path, "/") {
		case "/healthz":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "agent-lite-lan-gateway", "dialects": g.Dialects()})
		case "/v1/models":
			g.handleModels(w, r)
		case "/v1/usage":
			g.handleUsage(w, r)
		case "/v1/chat/completions":
			g.relay(w, r, DialectOpenAI, "/chat/completions")
		case "/v1/messages":
			g.relay(w, r, DialectAnthropic, "/messages")
		default:
			writeErr(w, dialectOf(r), http.StatusNotFound, "not_found_error", "the LAN relay has no such route: "+r.URL.Path)
		}
	})
}

// localPeer reports whether a connection comes from this machine or its
// local networks: loopback, private (RFC 1918, fc00::/7), link-local and
// the Tailscale range 100.64.0.0/10.
func localPeer(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i] // an IPv6 zone
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 100 && v4[1]&0xC0 == 64
	}
	return false
}

func peerIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// dialectOf guesses which kind of client sent r, to answer an error in the
// shape it reads.
func dialectOf(r *http.Request) string {
	if strings.HasPrefix(r.URL.Path, "/v1/messages") || r.Header.Get("x-api-key") != "" || r.Header.Get("anthropic-version") != "" {
		return DialectAnthropic
	}
	return DialectOpenAI
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		status, raw = http.StatusInternalServerError, []byte(`{"error":{"message":"internal error","type":"api_error"}}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// writeErr answers an error of the gateway itself in the dialect's shape.
func writeErr(w http.ResponseWriter, dialect string, status int, kind, msg string) {
	if dialect == DialectAnthropic {
		writeJSON(w, status, map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": msg}})
		return
	}
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": msg, "type": kind, "code": kind}})
}

// presentedKey reads the guest's key: "Authorization: Bearer …" as OpenAI
// clients send it, or "x-api-key: …" as Anthropic clients do.
func presentedKey(r *http.Request) string {
	if h := strings.TrimSpace(r.Header.Get("Authorization")); len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return strings.TrimSpace(r.Header.Get("x-api-key"))
}

// tooManyBadKeys reports whether ip sent too many wrong keys in the last
// minute; with note set it also counts one more.
func (g *Gateway) tooManyBadKeys(ip string, note bool) bool {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	kept := g.badKeys[ip][:0]
	for _, at := range g.badKeys[ip] {
		if now.Sub(at) < time.Minute {
			kept = append(kept, at)
		}
	}
	if note {
		kept = append(kept, now)
		if len(g.badKeys) > 4096 { // a flood of addresses: start over
			g.badKeys = map[string][]time.Time{}
		}
	}
	if len(kept) == 0 {
		delete(g.badKeys, ip)
	} else {
		g.badKeys[ip] = kept
	}
	return len(kept) > badKeyLimit
}

// authenticate resolves the guest's key, answering the refusal itself.
func (g *Gateway) authenticate(w http.ResponseWriter, r *http.Request) (Key, bool) {
	d := dialectOf(r)
	ip := peerIP(r)
	if g.tooManyBadKeys(ip, false) {
		w.Header().Set("Retry-After", "60")
		writeErr(w, d, http.StatusTooManyRequests, "rate_limit_error", "too many wrong keys from this address; wait a minute")
		return Key{}, false
	}
	secret := presentedKey(r)
	if secret == "" {
		writeErr(w, d, http.StatusUnauthorized, "authentication_error", "a LAN relay key is required (Authorization: Bearer "+KeyPrefix+"…)")
		return Key{}, false
	}
	key, ok := g.store.lookup(secret)
	if !ok {
		g.tooManyBadKeys(ip, true)
		writeErr(w, d, http.StatusUnauthorized, "authentication_error", "this key is not one of this LAN relay's")
		return Key{}, false
	}
	if key.Revoked {
		writeErr(w, d, http.StatusUnauthorized, "authentication_error", "this LAN relay key was revoked by the host")
		return Key{}, false
	}
	return key, true
}

func (g *Gateway) handleUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, dialectOf(r), http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		return
	}
	key, ok := g.authenticate(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":             key.Name,
		"allowed_models":   key.AllowedModels,
		"max_tokens_quota": key.MaxTokensQuota,
		"used_tokens":      key.UsedTokens,
		"remaining_tokens": key.Remaining(), // -1: no limit
		"requests":         key.Requests,
	})
}

// handleModels lists the models the key may use: what the providers offer,
// narrowed by the key. Patterns are not models and are left out. Each entry
// has the fields both dialects read.
func (g *Gateway) handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, dialectOf(r), http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		return
	}
	key, ok := g.authenticate(w, r)
	if !ok {
		return
	}
	g.mu.Lock()
	ups := make([]Upstream, 0, len(g.upstreams))
	for _, u := range g.upstreams {
		ups = append(ups, u)
	}
	g.mu.Unlock()
	sort.Slice(ups, func(i, j int) bool { return ups[i].Dialect < ups[j].Dialect })

	pattern := func(m string) bool { return strings.ContainsAny(m, "*?[") }
	seen := map[string]bool{}
	data := []map[string]any{}
	add := func(id, dialect string) {
		if pattern(id) || seen[id] {
			return
		}
		seen[id] = true
		data = append(data, map[string]any{
			"id": id, "object": "model", "type": "model", "display_name": id,
			"created": 0, "owned_by": "agent-lite-lan", "dialect": dialect,
		})
	}
	for _, u := range ups {
		for _, m := range u.Models {
			if key.AllowsModel(m) {
				add(m, u.Dialect)
			}
		}
	}
	// A provider that names no models offers what the key names.
	for _, m := range key.AllowedModels {
		for _, u := range ups {
			if len(u.Models) == 0 {
				add(m, u.Dialect)
				break
			}
		}
	}
	out := map[string]any{"object": "list", "data": data, "has_more": false}
	if len(data) > 0 {
		out["first_id"], out["last_id"] = data[0]["id"], data[len(data)-1]["id"]
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------- The relay ----------

// requestProbe is what the gateway reads of a request body.
type requestProbe struct {
	Model               string `json:"model"`
	Stream              bool   `json:"stream"`
	MaxTokens           *int64 `json:"max_tokens"`
	MaxCompletionTokens *int64 `json:"max_completion_tokens"`
	StreamOptions       *struct {
		IncludeUsage *bool `json:"include_usage"`
	} `json:"stream_options"`
}

// estimateTokens is a rough count of the tokens in n bytes of JSON text. It
// only sizes a reservation; what is booked is what the provider reports.
func estimateTokens(n int) int64 {
	return min(int64(n+2)/3, maxInputEstimate)
}

// withStreamUsage returns body with stream_options.include_usage set, so
// that the provider ends the stream with the tokens it used. Every other
// field is kept byte for byte.
func withStreamUsage(body []byte) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, err
	}
	opts := map[string]json.RawMessage{}
	if raw, ok := obj["stream_options"]; ok && string(bytes.TrimSpace(raw)) != "null" {
		if err := json.Unmarshal(raw, &opts); err != nil {
			return nil, err
		}
	}
	opts["include_usage"] = json.RawMessage("true")
	raw, err := json.Marshal(opts)
	if err != nil {
		return nil, err
	}
	obj["stream_options"] = raw
	return json.Marshal(obj)
}

// acquire takes one of the key's request slots.
func (g *Gateway) acquire(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.running[id] >= g.opts.MaxConcurrentPerKey {
		return false
	}
	g.running[id]++
	return true
}

func (g *Gateway) release(id string) {
	g.mu.Lock()
	if g.running[id] <= 1 {
		delete(g.running, id)
	} else {
		g.running[id]--
	}
	g.mu.Unlock()
}

// relay forwards one request of dialect to its provider at BaseURL+path.
func (g *Gateway) relay(w http.ResponseWriter, r *http.Request, dialect, path string) {
	if r.Method != http.MethodPost {
		writeErr(w, dialect, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		return
	}
	key, ok := g.authenticate(w, r)
	if !ok {
		return
	}
	up, ok := g.upstream(dialect)
	if !ok {
		writeErr(w, dialect, http.StatusServiceUnavailable, "api_error", "this host relays no "+dialect+" provider")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, dialect, http.StatusRequestEntityTooLarge, "invalid_request_error", "the request is too large for the LAN relay")
		} else {
			writeErr(w, dialect, http.StatusBadRequest, "invalid_request_error", "the request body could not be read")
		}
		return
	}
	var probe requestProbe
	if err := json.Unmarshal(body, &probe); err != nil {
		writeErr(w, dialect, http.StatusBadRequest, "invalid_request_error", "the request body is not JSON")
		return
	}
	model := strings.TrimSpace(probe.Model)
	if model == "" {
		writeErr(w, dialect, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	if !key.AllowsModel(model) || (len(up.Models) > 0 && !matchModel(up.Models, model)) {
		writeErr(w, dialect, http.StatusForbidden, "permission_error", "this LAN relay key may not use the model "+model)
		return
	}
	if dialect == DialectOpenAI && probe.Stream && !up.NoUsageInjection &&
		(probe.StreamOptions == nil || probe.StreamOptions.IncludeUsage == nil || !*probe.StreamOptions.IncludeUsage) {
		if patched, perr := withStreamUsage(body); perr == nil {
			body = patched
		}
	}

	// Reserve what the request may cost, so that requests running at once
	// cannot spend the same tokens.
	input := estimateTokens(len(body))
	output := int64(defaultOutputReserve)
	switch {
	case probe.MaxCompletionTokens != nil && *probe.MaxCompletionTokens > 0:
		output = *probe.MaxCompletionTokens
	case probe.MaxTokens != nil && *probe.MaxTokens > 0:
		output = *probe.MaxTokens
	}
	want := input + output
	reserved, left := g.store.reserve(key.ID, want)
	if !reserved {
		if cur, found := g.store.Get(key.ID); !found || cur.Revoked {
			writeErr(w, dialect, http.StatusUnauthorized, "authentication_error", "this LAN relay key was revoked by the host")
			return
		}
		writeErr(w, dialect, http.StatusTooManyRequests, "insufficient_quota",
			fmt.Sprintf("this LAN relay key has %d tokens left and the request may need %d; ask the host for more, or lower max_tokens", left, want))
		return
	}
	used := int64(0)
	defer func() { g.store.settle(key.ID, want, used) }()

	if !g.acquire(key.ID) {
		w.Header().Set("Retry-After", "2")
		writeErr(w, dialect, http.StatusTooManyRequests, "rate_limit_error", "this LAN relay key has too many requests running; wait for one to finish")
		return
	}
	defer g.release(key.ID)

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, up.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		writeErr(w, dialect, http.StatusBadGateway, "api_error", "the LAN relay could not build the provider request")
		return
	}
	// Only what the provider needs goes on: never the guest's key, cookies
	// or addresses.
	req.Header.Set("Content-Type", "application/json")
	if accept := r.Header.Get("Accept"); accept != "" {
		req.Header.Set("Accept", accept)
	}
	if dialect == DialectAnthropic {
		req.Header.Set("x-api-key", up.APIKey)
		version := strings.TrimSpace(r.Header.Get("anthropic-version"))
		if version == "" {
			version = anthropicVersion
		}
		req.Header.Set("anthropic-version", version)
		if beta := r.Header.Values("anthropic-beta"); len(beta) > 0 {
			req.Header.Set("anthropic-beta", strings.Join(beta, ","))
		}
	} else {
		req.Header.Set("Authorization", "Bearer "+up.APIKey)
	}

	resp, err := g.client.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return // the guest went away
		}
		g.logf("langateway: %s provider unreachable for key %s: %v", dialect, key.ID, scrub(err.Error(), up.APIKey))
		writeErr(w, dialect, http.StatusBadGateway, "api_error", "the host's "+dialect+" provider could not be reached")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		// The provider's words about the host's key are not for guests.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		g.logf("langateway: the %s provider refused the host's key (HTTP %d)", dialect, resp.StatusCode)
		writeErr(w, dialect, http.StatusBadGateway, "api_error", "the host's "+dialect+" provider refused the host's credentials")
		return
	}
	for _, h := range []string{"Content-Type", "Retry-After", "Request-Id", "X-Request-Id"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.Header().Set("Cache-Control", "no-store")

	if resp.StatusCode >= 400 {
		// A refusal costs nothing. Pass it on without the host's key, in
		// case the provider quotes it.
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write([]byte(scrub(string(raw), up.APIKey)))
		return
	}

	var t tally
	if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(resp.StatusCode)
		pipeSSE(w, resp.Body, &t)
	} else {
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxJSONResponse))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(raw)
		if rerr == nil {
			var doc struct {
				Usage *usageProbe `json:"usage"`
			}
			if json.Unmarshal(raw, &doc) == nil {
				t.add(doc.Usage)
			}
		}
		t.outBytes = int64(len(raw))
	}
	used = t.tokens(input)
	g.logf("langateway: key %s (%s) used %d tokens of %s", key.ID, key.Name, used, model)
}

// scrub removes the provider's key from text that leaves the host.
func scrub(text, apiKey string) string {
	if apiKey == "" {
		return text
	}
	return strings.ReplaceAll(text, apiKey, "[redacted]")
}

// ---------- Usage accounting ----------

// usageProbe reads the token counts of either dialect.
type usageProbe struct {
	// OpenAI
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
	// Anthropic
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
}

// tally gathers what an answer cost. A stream reports its counts in pieces,
// each cumulative, so the largest of each wins.
type tally struct {
	in, out, total int64
	outBytes       int64 // the text of the answer, for when nothing is reported
}

func (t *tally) add(u *usageProbe) {
	if u == nil {
		return
	}
	t.in = max(t.in, u.PromptTokens+u.InputTokens+u.CacheCreationInputTokens+u.CacheReadInputTokens)
	t.out = max(t.out, u.CompletionTokens+u.OutputTokens)
	t.total = max(t.total, u.TotalTokens)
}

// tokens is what to book: what the provider reported, else an estimate from
// the size of the request and of the answer. An answer is never free.
func (t *tally) tokens(inputEstimate int64) int64 {
	if n := max(t.total, t.in+t.out); n > 0 {
		return n
	}
	return inputEstimate + (t.outBytes+2)/3
}

// sseProbe is what the gateway reads of one event of a stream.
type sseProbe struct {
	Usage   *usageProbe `json:"usage"`
	Message *struct {
		Usage *usageProbe `json:"usage"`
	} `json:"message"`
	Choices []struct {
		Delta struct {
			Content json.RawMessage `json:"content"`
		} `json:"delta"`
	} `json:"choices"`
	Delta *struct {
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		Thinking    string `json:"thinking"`
	} `json:"delta"`
}

// pipeSSE copies a server-sent event stream to the guest as it arrives,
// flushing at the end of every line, and reads the usage out of its events:
// the last chunk of an OpenAI stream, message_start and message_delta of an
// Anthropic one. It stops when either side does.
func pipeSSE(w http.ResponseWriter, body io.Reader, t *tally) {
	rc := http.NewResponseController(w)
	br := bufio.NewReaderSize(body, 32<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			if _, werr := w.Write(line); werr != nil {
				return // the guest went away; what was seen so far is booked
			}
			_ = rc.Flush()
			if data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:")); ok {
				data = bytes.TrimSpace(data)
				if len(data) > 0 && data[0] == '{' {
					var ev sseProbe
					if json.Unmarshal(data, &ev) == nil {
						t.add(ev.Usage)
						if ev.Message != nil {
							t.add(ev.Message.Usage)
						}
						for _, c := range ev.Choices {
							t.outBytes += int64(len(c.Delta.Content))
						}
						if ev.Delta != nil {
							t.outBytes += int64(len(ev.Delta.Text) + len(ev.Delta.PartialJSON) + len(ev.Delta.Thinking))
						}
					}
				}
			}
		}
		if err != nil {
			return
		}
	}
}
