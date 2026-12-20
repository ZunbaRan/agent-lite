// Package gateway serves module webviews and the authenticated local Host API.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentlite/internal/lanhub"
	"agentlite/internal/modelbroker"
	"golang.org/x/net/html"
)

// HostHooks runs on HTTP goroutines. The shell must marshal UI work to its main thread.
type HostHooks interface {
	ResolveStaticDir(moduleID string) (dir string, generation uint64, ok bool)
	ThemeSnapshot(moduleID string) map[string]any
	InvokeAction(ctx context.Context, moduleID, action string, payload map[string]any) (any, error)
	KVGet(moduleID, key string) (value json.RawMessage, found bool, err error)
	KVSet(moduleID, key string, value json.RawMessage) error
	KVDelete(moduleID, key string) error
	KVList(moduleID, prefix string) ([]string, error)
	CurrentProjectDTO(moduleID, projectID string) (map[string]any, error)
	OpenModulePage(moduleID, pageID string) error
	OpenModuleSurface(moduleID, pageID string) error
}

type Gateway struct {
	hooks     HostHooks
	broker    modelbroker.Broker
	tokens    *TokenManager
	wsTickets *wsTicketStore
	lan       *lanhub.Hub

	mu     sync.Mutex
	server *http.Server
}

func New(hooks HostHooks, broker modelbroker.Broker, tokens *TokenManager) *Gateway {
	if tokens == nil {
		tokens = NewTokenManager()
	}
	return &Gateway{
		hooks:     hooks,
		broker:    broker,
		tokens:    tokens,
		wsTickets: newWSTicketStore(),
	}
}

func (g *Gateway) Tokens() *TokenManager { return g.tokens }

// Handler returns the HTTP handler configured for the given loopback port,
// useful for in-memory test servers when TCP loopback binding is restricted.
func (g *Gateway) Handler(port int) http.Handler { return g.handler(port) }

func (g *Gateway) Start() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.server != nil {
		return nil
	}
	if g.hooks == nil {
		return errors.New("missing host hooks")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	g.serve(ln)
	return nil
}

func (g *Gateway) serve(ln net.Listener) {
	g.server = &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           g.handler(ln.Addr().(*net.TCPAddr).Port),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go g.server.Serve(ln)
}

func (g *Gateway) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.server == nil {
		return nil
	}
	err := g.server.Close()
	g.server = nil
	return err
}

func (g *Gateway) BaseURL() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.server == nil {
		return ""
	}
	return "http://" + g.server.Addr
}

const (
	sdkPath = "/_sdk/agentlite-sdk.js"
	csp     = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; frame-ancestors 'none'; object-src 'none'"
)

func (g *Gateway) handler(port int) http.Handler {
	ip, local := "127.0.0.1:"+strconv.Itoa(port), "localhost:"+strconv.Itoa(port)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Vary", "Origin, Sec-Fetch-Site")
		if r.Host != ip && r.Host != local {
			fail(w, 403, "invalid_host", "Invalid gateway host")
			return
		}
		origins := r.Header.Values("Origin")
		if len(origins) == 0 && r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			fail(w, 403, "invalid_origin", "Invalid gateway origin")
			return
		}
		if len(origins) != 0 {
			if len(origins) != 1 || (origins[0] != "http://"+ip && origins[0] != "http://"+local) {
				fail(w, 403, "invalid_origin", "Invalid gateway origin")
				return
			}
			h.Set("Access-Control-Allow-Origin", origins[0])
			if r.Method == "OPTIONS" && r.Header.Get("Access-Control-Request-Method") != "" {
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE")
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		path := r.URL.Path
		switch {
		case r.Method == "GET" && strings.HasPrefix(path, "/v1/lan/ws/"):
			g.serveLANWebSocket(w, r)
		case strings.HasPrefix(path, "/v1/"):
			g.api(w, r)
		case r.Method == "GET" && path == sdkPath:
			h.Set("Content-Type", "text/javascript; charset=utf-8")
			io.WriteString(w, sdkJS)
		case r.Method == "GET" && path == collabSDKPath:
			h.Set("Content-Type", "text/javascript; charset=utf-8")
			io.WriteString(w, lanhub.CollabOverlayJS())
		case r.Method == "GET" && strings.HasPrefix(path, "/m-blob/"):
			g.serveModuleBlobPublic(w, r)
		case r.Method == "GET" && strings.HasPrefix(path, "/m/"):
			h.Set("Content-Security-Policy", csp)
			g.static(w, r)
		default:
			notFound(w)
		}
	})
}

func (g *Gateway) static(w http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/m/"), "/", 3)
	if len(parts) != 3 || strings.ContainsAny(r.URL.Path, "\\\x00") ||
		strings.Contains(strings.ToLower(r.URL.EscapedPath()), "%2f") ||
		!fs.ValidPath(parts[0]) || parts[0] == "." || strings.Contains(parts[0], ":") {
		notFound(w)
		return
	}
	path := parts[2]
	if strings.HasSuffix(path, "/") || path == "" {
		path += "index.html"
	}
	if !fs.ValidPath(path) || path == "." || strings.Contains(path, ":") {
		notFound(w)
		return
	}
	dir, gen, ok := g.hooks.ResolveStaticDir(parts[0])
	if !ok || dir == "" || parts[1] != strconv.FormatUint(gen, 10) {
		notFound(w)
		return
	}
	// Root.Open confines symlink resolution during the open itself, including
	// when a directory is replaced concurrently.
	root, err := os.OpenRoot(dir)
	if err != nil {
		notFound(w)
		return
	}
	defer root.Close()
	name := filepath.Clean(filepath.FromSlash(path))
	f, err := root.Open(name)
	if err != nil {
		notFound(w)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		notFound(w)
		return
	}
	ext := strings.ToLower(filepath.Ext(name))
	if ext == ".html" || ext == ".htm" {
		data, err := io.ReadAll(f)
		if err != nil {
			notFound(w)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(injectSDK(data))
		return
	}
	contentType := mime.TypeByExtension(ext)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	io.Copy(w, f)
}

// Tokenize without reserializing, so comments, inline JS and page formatting
// survive intact. A script in the body also counts as a manual inclusion.
func injectSDK(data []byte) []byte {
	const tag = `<script src="/_sdk/agentlite-sdk.js"></script>`
	z := html.NewTokenizer(bytes.NewReader(data))
	pos, offset := -1, 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		n := len(z.Raw())
		switch tt {
		case html.EndTagToken:
			if name, _ := z.TagName(); pos < 0 && string(name) == "head" {
				pos = offset
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			if sdkScript(z) {
				return data
			}
		}
		offset += n
	}
	if pos < 0 {
		pos = 0
	}
	out := make([]byte, 0, len(data)+len(tag))
	out = append(out, data[:pos]...)
	out = append(out, tag...)
	return append(out, data[pos:]...)
}

func sdkScript(z *html.Tokenizer) bool {
	name, more := z.TagName()
	if string(name) != "script" {
		return false
	}
	for more {
		var k, v []byte
		k, v, more = z.TagAttr()
		if string(k) == "src" {
			u, err := url.Parse(strings.TrimSpace(string(v)))
			return err == nil && u.Path == sdkPath && u.Host == "" && u.Scheme == ""
		}
	}
	return false
}

func (g *Gateway) api(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Values("Authorization")
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if len(auth) != 1 || !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		unauthorized(w)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	grant, release, ok := g.tokens.acquire(token, cancel)
	if !ok {
		unauthorized(w)
		return
	}
	defer release()

	module := grant.ModuleID
	path := r.URL.Path
	switch {
	case path == "/v1/host/context" && r.Method == "GET":
		if grant.Permissions == nil {
			grant.Permissions = map[string]bool{}
		}
		respond(w, map[string]any{
			"module_id": module, "generation": grant.Generation,
			"instance_id": grant.InstanceID, "project_id": grant.ProjectID,
			"permissions": grant.Permissions,
		}, nil)
	case path == "/v1/host/theme" && r.Method == "GET":
		respond(w, g.hooks.ThemeSnapshot(module), nil)
	case strings.HasPrefix(path, "/v1/llm/"):
		if !grant.Permissions["llm"] {
			forbidden(w)
			return
		}
		g.llm(ctx, w, r, grant)
	case path == "/v1/project/current" && r.Method == "GET":
		if !grant.Permissions["project_read"] || grant.ProjectID == "" {
			forbidden(w)
			return
		}
		result, err := g.hooks.CurrentProjectDTO(module, grant.ProjectID)
		respond(w, result, err)
	case path == "/v1/storage/blobs" || strings.HasPrefix(path, "/v1/storage/blobs/"):
		if allow, set := grant.Permissions["storage"]; set && !allow {
			forbidden(w)
			return
		}
		g.handleBlobsAPI(w, r, module)
	case path == "/v1/storage/kv" || strings.HasPrefix(path, "/v1/storage/kv/"):
		if allow, set := grant.Permissions["storage"]; set && !allow {
			forbidden(w)
			return
		}
		g.storage(w, r, module)
	case strings.HasPrefix(path, "/v1/agent/"):
		g.handleAgentSPI(w, r, grant)
	case strings.HasPrefix(path, "/v1/lan/"):
		g.handleLANSPI(ctx, w, r, grant)
	case strings.HasPrefix(path, "/v1/actions/") && r.Method == "POST":
		name := strings.TrimPrefix(path, "/v1/actions/")
		if !validSegment(name) {
			notFound(w)
			return
		}
		var payload map[string]any
		if !decode(w, r, &payload) {
			return
		}
		delete(payload, "module_id")
		result, err := g.hooks.InvokeAction(ctx, module, name, payload)
		respond(w, result, err)
	case g.handleExtendedUISPI(w, r, module):
		return
	case (path == "/v1/ui/open-page" || path == "/v1/ui/open-surface") && r.Method == "POST":
		var req struct {
			PageID string `json:"page_id"`
		}
		if !decode(w, r, &req) {
			return
		}
		if strings.TrimSpace(req.PageID) == "" {
			invalid(w)
			return
		}
		open := g.hooks.OpenModulePage
		if path == "/v1/ui/open-surface" {
			open = g.hooks.OpenModuleSurface
		}
		respond(w, map[string]bool{"ok": true}, open(module, req.PageID))
	default:
		notFound(w)
	}
}

func validSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}

func (g *Gateway) storage(w http.ResponseWriter, r *http.Request, module string) {
	if r.URL.Path == "/v1/storage/kv" && r.Method == "GET" {
		keys, err := g.hooks.KVList(module, r.URL.Query().Get("prefix"))
		if keys == nil {
			keys = []string{}
		}
		respond(w, map[string]any{"keys": keys}, err)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/v1/storage/kv/")
	if !validSegment(key) {
		notFound(w)
		return
	}
	switch r.Method {
	case "GET":
		value, found, err := g.hooks.KVGet(module, key)
		respond(w, map[string]any{"value": value, "found": found}, err)
	case "PUT":
		var req struct {
			Value json.RawMessage `json:"value"`
		}
		if !decode(w, r, &req) {
			return
		}
		if req.Value == nil {
			invalid(w)
			return
		}
		respond(w, map[string]bool{"ok": true}, g.hooks.KVSet(module, key, req.Value))
	case "DELETE":
		respond(w, map[string]bool{"ok": true}, g.hooks.KVDelete(module, key))
	default:
		notFound(w)
	}
}

func (g *Gateway) llm(ctx context.Context, w http.ResponseWriter, r *http.Request, grant SessionGrant) {
	if g.broker == nil {
		respond(w, nil, modelbroker.ErrModelUnavailable)
		return
	}
	caller := modelbroker.Caller{
		ModuleID: grant.ModuleID, InstanceID: grant.InstanceID, CallerKind: grant.CallerKind,
		AllowedTiers: grant.AllowedTiers, MaxOutputTokens: grant.MaxOutputTokens, DailyTokenLimit: grant.DailyTokenLimit,
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/v1/llm/capabilities":
		respond(w, g.broker.Capabilities(ctx, caller), nil)
	case r.Method == "GET" && r.URL.Path == "/v1/llm/usage":
		respond(w, g.broker.Usage(caller.ModuleID, caller.DailyTokenLimit), nil)
	case r.Method == "POST" && r.URL.Path == "/v1/llm/chat":
		var req modelbroker.ChatRequest
		if !decode(w, r, &req) {
			return
		}
		if req.Stream {
			g.stream(ctx, w, caller, req)
			return
		}
		result, err := g.broker.Complete(ctx, caller, req)
		respond(w, result, err)
	default:
		notFound(w)
	}
}

// Delay committing the SSE response until the first event so an immediate
// broker rejection can still carry its HTTP status and normal JSON envelope.
func (g *Gateway) stream(ctx context.Context, w http.ResponseWriter, caller modelbroker.Caller, req modelbroker.ChatRequest) {
	rc := http.NewResponseController(w)
	started, finished := false, false
	emit := func(ev modelbroker.ChatEvent) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if finished {
			return io.ErrClosedPipe
		}
		switch ev.Type {
		case "delta":
		case "done", "error":
			finished = true
		default:
			return errors.New("unknown broker event")
		}
		if !started {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			started = true
		}
		data, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if _, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data); err != nil {
			return err
		}
		return rc.Flush()
	}
	err := g.broker.Stream(ctx, caller, req, emit)
	if finished || ctx.Err() != nil {
		return
	}
	if err == nil {
		emit(modelbroker.ChatEvent{Type: "done"})
	} else if !started {
		respond(w, nil, err)
	} else {
		_, code := errorCode(err)
		emit(modelbroker.ChatEvent{Type: "error", Error: code})
	}
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	const maxBody = 4 << 20
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	data = bytes.TrimSpace(data)
	if err != nil || len(data) == 0 || data[0] != '{' || json.Unmarshal(data, dst) != nil {
		invalid(w)
		return false
	}
	return true
}

func errorCode(err error) (int, string) {
	switch {
	case errors.Is(err, modelbroker.ErrPermissionDenied):
		return 403, "permission_denied"
	case errors.Is(err, modelbroker.ErrQuotaExceeded):
		return 429, "quota_exceeded"
	case errors.Is(err, modelbroker.ErrRateLimited):
		return 429, "rate_limited"
	case errors.Is(err, modelbroker.ErrInvalidRequest):
		return 400, "invalid_request"
	case errors.Is(err, modelbroker.ErrModelUnavailable):
		return 503, "model_unavailable"
	case errors.Is(err, modelbroker.ErrInvalidStructuredOutput):
		return 502, "invalid_structured_output"
	default:
		return 502, "host_error"
	}
}

func respond(w http.ResponseWriter, result any, err error) {
	if err != nil {
		// Wrapped provider errors may include credentials or private paths.
		status, code := errorCode(err)
		fail(w, status, code, strings.ReplaceAll(code, "_", " "))
		return
	}
	data, err := json.Marshal(result)
	if err != nil {
		fail(w, 500, "internal_error", "Cannot encode response")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(data)
}

func fail(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func notFound(w http.ResponseWriter)  { fail(w, 404, "not_found", "Resource not found") }
func invalid(w http.ResponseWriter)   { fail(w, 400, "invalid_request", "Invalid request") }
func forbidden(w http.ResponseWriter) { fail(w, 403, "permission_denied", "Permission denied") }
func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	fail(w, 401, "unauthorized", "Invalid or expired token")
}
