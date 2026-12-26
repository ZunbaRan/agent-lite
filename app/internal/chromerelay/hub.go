// Package chromerelay connects Agent Lite to the user's own, logged-in Chrome
// through a small Manifest V3 extension (see extension/). The extension dials a
// WebSocket on 127.0.0.1; the agent then works in tabs it opened itself.
//
// Trust is set up once, by hand:
//
//  1. StartPairing makes a 6-digit code that is shown to the user in Agent Lite.
//  2. The user types it into the extension's popup, which posts it together
//     with its chrome.runtime.id.
//  3. The hub answers with a random credential, once, and pins that exact
//     chrome-extension:// origin. It keeps only the credential's hash.
//
// No route ever returns a credential for anything but a correct code, and web
// pages cannot reach any route: every request passes internal/originguard.
package chromerelay

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentlite/internal/lanhub"
	"agentlite/internal/originguard"
)

const (
	pairPath = "/relay/pair"
	wsPath   = "/relay/ws"

	// DefaultPairingTTL is used when StartPairing gets no positive duration.
	DefaultPairingTTL = 3 * time.Minute
	maxPairingTTL     = 10 * time.Minute
	maxPairingTries   = 5

	pingInterval = 15 * time.Second
	staleAfter   = 45 * time.Second
	authTimeout  = 5 * time.Second
	callTimeout  = 30 * time.Second
)

var (
	// ErrNotConnected means no paired extension is online.
	ErrNotConnected = errors.New("chromerelay: the Chrome extension is not connected")
	// ErrClosed means the hub was closed.
	ErrClosed = errors.New("chromerelay: hub is closed")

	extensionIDRE = regexp.MustCompile(`^[a-p]{32}$`)
)

// Config configures a Hub. The zero value listens on a random loopback port
// and forgets its pairing on exit.
type Config struct {
	// Addr is a loopback host:port. With port 0 the hub reuses the port saved
	// in StatePath, so a paired extension finds it again after a restart.
	Addr string
	// StatePath stores the pairing (extension ID and credential hash).
	StatePath string
	// ExtensionDir is where the extension is exported by default.
	ExtensionDir string
}

// Pairing is an open pairing window. Show Code and Port to the user only.
type Pairing struct {
	Code      string
	Port      int
	ExpiresAt time.Time
}

// Status describes the hub without any secret.
type Status struct {
	Listening     bool      `json:"listening"`
	Port          int       `json:"port,omitempty"`
	Paired        bool      `json:"paired"`
	ExtensionID   string    `json:"extension_id,omitempty"`
	PairedAt      time.Time `json:"paired_at,omitzero"`
	Connected     bool      `json:"connected"`
	LastSeen      time.Time `json:"last_seen,omitzero"`
	PairingActive bool      `json:"pairing_active"`
}

// savedState is the only thing written to disk. CredentialHash is a SHA-256 of
// 32 random bytes, so it needs no salt or stretching.
type savedState struct {
	Port           int       `json:"port,omitempty"`
	ExtensionID    string    `json:"extension_id,omitempty"`
	CredentialHash string    `json:"credential_sha256,omitempty"`
	PairedAt       time.Time `json:"paired_at,omitzero"`
}

type activePairing struct {
	code    string
	expires time.Time
	tries   int
}

// Hub is the app's side of the relay. It is safe for concurrent use.
type Hub struct {
	cfg                      Config
	pingEvery, evictAfter    time.Duration
	authWithin, callDeadline time.Duration

	mu      sync.Mutex
	closed  bool
	ln      net.Listener
	srv     *http.Server
	state   savedState
	guard   *originguard.Guard // pins state.ExtensionID
	pairing *activePairing
	client  *client

	// browserSession changes when Chrome restarts, which renumbers its tabs.
	browserSession string
	tabs           map[string]map[int]bool        // session -> tabs it owns
	uploads        map[string]map[string]struct{} // session -> approved files
}

// New makes a hub and loads a saved pairing. Start listens.
func New(cfg Config) (*Hub, error) {
	if strings.TrimSpace(cfg.Addr) == "" {
		cfg.Addr = "127.0.0.1:0"
	}
	host, _, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		return nil, fmt.Errorf("chromerelay: bad address %q: %w", cfg.Addr, err)
	}
	if ip, err := netip.ParseAddr(host); err != nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("chromerelay: address %q is not a loopback IP", cfg.Addr)
	}
	h := &Hub{
		cfg:          cfg,
		pingEvery:    pingInterval,
		evictAfter:   staleAfter,
		authWithin:   authTimeout,
		callDeadline: callTimeout,
		tabs:         map[string]map[int]bool{},
		uploads:      map[string]map[string]struct{}{},
	}
	if cfg.StatePath != "" {
		raw, err := os.ReadFile(cfg.StatePath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("chromerelay: read pairing: %w", err)
		}
		var st savedState
		// A damaged file means pairing again, not a relay that won't start.
		if err == nil && json.Unmarshal(raw, &st) == nil {
			if !extensionIDRE.MatchString(st.ExtensionID) || len(st.CredentialHash) != 2*sha256.Size {
				st = savedState{Port: st.Port}
			}
			h.state = st
		}
	}
	h.repinLocked()
	return h, nil
}

// repinLocked rebuilds the origin guard for the current pairing.
func (h *Hub) repinLocked() {
	cfg := originguard.Config{ExtensionPaths: []string{wsPath}}
	if h.state.ExtensionID != "" {
		cfg.ExtensionIDs = []string{h.state.ExtensionID}
	}
	h.guard = originguard.New(cfg)
}

func (h *Hub) saveLocked() error {
	if h.cfg.StatePath == "" {
		return nil
	}
	raw, err := json.MarshalIndent(h.state, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(h.cfg.StatePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".relay-*") // mode 0600
	if err != nil {
		return err
	}
	_, werr := tmp.Write(raw)
	if err := errors.Join(werr, tmp.Close()); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), h.cfg.StatePath); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// Start listens on the configured loopback address.
func (h *Hub) Start() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrClosed
	}
	if h.ln != nil {
		return nil
	}
	var ln net.Listener
	host, port, _ := net.SplitHostPort(h.cfg.Addr)
	if port == "0" && h.state.Port > 0 {
		ln, _ = net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(h.state.Port)))
	}
	if ln == nil {
		var err error
		if ln, err = net.Listen("tcp", h.cfg.Addr); err != nil {
			return fmt.Errorf("chromerelay: listen: %w", err)
		}
	}
	if p := ln.Addr().(*net.TCPAddr).Port; p != h.state.Port {
		h.state.Port = p
		if err := h.saveLocked(); err != nil {
			_ = ln.Close()
			return fmt.Errorf("chromerelay: save port: %w", err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+pairPath, h.servePair)
	mux.HandleFunc("GET "+wsPath, h.serveWS)
	h.ln = ln
	h.srv = &http.Server{
		Handler:           loopbackOnly(mux),
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	go h.srv.Serve(ln)
	return nil
}

// Close stops listening and drops the extension. The pairing stays valid.
func (h *Hub) Close() error {
	h.mu.Lock()
	h.closed = true
	h.pairing = nil
	srv, c := h.srv, h.client
	h.srv, h.ln, h.client = nil, nil, nil
	h.mu.Unlock()
	if c != nil {
		c.shut()
	}
	if srv != nil {
		return srv.Close()
	}
	return nil
}

// Status reports the current state.
func (h *Hub) Status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := Status{
		Listening:     h.ln != nil,
		Paired:        h.state.ExtensionID != "",
		ExtensionID:   h.state.ExtensionID,
		PairedAt:      h.state.PairedAt,
		Connected:     h.client != nil,
		PairingActive: h.pairing != nil && time.Now().Before(h.pairing.expires),
	}
	if st.Listening {
		st.Port = h.state.Port
	}
	if h.client != nil {
		st.LastSeen = h.client.seen()
	}
	return st
}

// StartPairing opens a pairing window and returns its one-time code. It
// replaces an open window. The current pairing keeps working until a new
// extension completes this one.
func (h *Hub) StartPairing(ttl time.Duration) (Pairing, error) {
	if ttl <= 0 {
		ttl = DefaultPairingTTL
	}
	ttl = min(ttl, maxPairingTTL)
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return Pairing{}, fmt.Errorf("chromerelay: random code: %w", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return Pairing{}, ErrClosed
	}
	if h.ln == nil {
		return Pairing{}, errors.New("chromerelay: hub is not listening")
	}
	p := &activePairing{code: fmt.Sprintf("%06d", n), expires: time.Now().Add(ttl)}
	h.pairing = p
	return Pairing{Code: p.code, Port: h.state.Port, ExpiresAt: p.expires}, nil
}

// CancelPairing closes an open pairing window.
func (h *Hub) CancelPairing() {
	h.mu.Lock()
	h.pairing = nil
	h.mu.Unlock()
}

// Revoke forgets the paired extension: its credential stops working at once
// and its origin is no longer accepted.
func (h *Hub) Revoke() error {
	h.mu.Lock()
	c := h.client
	h.client = nil
	h.state = savedState{Port: h.state.Port}
	h.tabs = map[string]map[int]bool{}
	h.repinLocked()
	err := h.saveLocked()
	h.mu.Unlock()
	if c != nil {
		c.dismiss("revoked")
	}
	if err != nil {
		return fmt.Errorf("chromerelay: save revocation: %w", err)
	}
	return nil
}

func loopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !originguard.IsLoopbackRemote(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// originExtensionID returns the ID in a chrome-extension:// Origin header.
func originExtensionID(r *http.Request) string {
	u, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || u.Scheme != "chrome-extension" || !extensionIDRE.MatchString(u.Host) {
		return ""
	}
	return u.Host
}

type pairRequest struct {
	Code        string `json:"code"`
	ExtensionID string `json:"extension_id"`
}

type pairResponse struct {
	Credential string `json:"credential"`
}

// servePair trades a correct one-time code for a credential.
func (h *Hub) servePair(w http.ResponseWriter, r *http.Request) {
	// Any extension may knock while a window is open, and nobody else may: the
	// guard is built for the caller's own ID on this path only.
	id := originExtensionID(r)
	if id == "" {
		http.Error(w, "forbidden: pairing is only possible from a browser extension", http.StatusForbidden)
		return
	}
	guard := originguard.Config{ExtensionIDs: []string{id}, ExtensionPaths: []string{pairPath}}
	if err := guard.Check(r); err != nil {
		http.Error(w, "forbidden: "+err.Error(), http.StatusForbidden)
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
		return
	}
	var req pairRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.ExtensionID != id {
		http.Error(w, "extension_id does not match the caller", http.StatusForbidden)
		return
	}

	secret := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, secret); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	credential := base64.RawURLEncoding.EncodeToString(secret)

	h.mu.Lock()
	p := h.pairing
	if p == nil || !time.Now().Before(p.expires) {
		h.pairing = nil
		h.mu.Unlock()
		http.Error(w, "no pairing in progress; start one in Agent Lite", http.StatusForbidden)
		return
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(req.Code)), []byte(p.code)) != 1 {
		p.tries++
		if p.tries >= maxPairingTries {
			h.pairing = nil
		}
		h.mu.Unlock()
		http.Error(w, "wrong code", http.StatusForbidden)
		return
	}
	h.pairing = nil // one use, whatever happens next
	prev := h.state
	h.state = savedState{Port: prev.Port, ExtensionID: id, CredentialHash: hashCredential(credential), PairedAt: time.Now().UTC()}
	if err := h.saveLocked(); err != nil {
		h.state = prev
		h.mu.Unlock()
		http.Error(w, "could not save the pairing", http.StatusInternalServerError)
		return
	}
	h.repinLocked()
	h.tabs = map[string]map[int]bool{}
	old := h.client
	h.client = nil
	h.mu.Unlock()
	if old != nil {
		old.dismiss("revoked")
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(pairResponse{Credential: credential})
}

func hashCredential(c string) string {
	sum := sha256.Sum256([]byte(c))
	return hex.EncodeToString(sum[:])
}

// message is every frame in both directions.
type message struct {
	Type string `json:"type"` // auth, ready, ping, pong, cmd, result, event, bye

	// auth
	Credential     string `json:"credential,omitempty"`
	BrowserSession string `json:"browser_session,omitempty"`

	// cmd and result
	ID     int64           `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params any             `json:"params,omitempty"`
	OK     bool            `json:"ok,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RemoteError    `json:"error,omitempty"`

	// event: "tab_opened" (from an owned tab) or "tab_closed"
	Event       string `json:"event,omitempty"`
	TabID       int    `json:"tab_id,omitempty"`
	OpenerTabID int    `json:"opener_tab_id,omitempty"`

	// bye
	Reason string `json:"reason,omitempty"`
}

// serveWS upgrades a pinned extension and serves it until it goes away. The
// credential comes in the first frame: a browser cannot set headers on a
// WebSocket, and a URL would end up in logs.
func (h *Hub) serveWS(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	guard, pinned := h.guard, h.state.ExtensionID
	h.mu.Unlock()
	if err := guard.Check(r); err != nil {
		http.Error(w, "forbidden: "+err.Error(), http.StatusForbidden)
		return
	}
	// The guard passes clients that send no Origin; only the extension may
	// connect here.
	if pinned == "" || originExtensionID(r) != pinned {
		http.Error(w, "forbidden: not the paired extension", http.StatusForbidden)
		return
	}
	ws, err := lanhub.UpgradeWS(w, r)
	if err != nil {
		http.Error(w, "expected a WebSocket upgrade", http.StatusBadRequest)
		return
	}
	c := &client{ws: ws, pending: map[int64]chan message{}, lastSeen: time.Now()}

	timer := time.AfterFunc(h.authWithin, func() { _ = ws.Close() })
	raw, err := ws.ReadMessage()
	if !timer.Stop() || err != nil {
		_ = ws.Close()
		return
	}
	var auth message
	if json.Unmarshal(raw, &auth) != nil || auth.Type != "auth" {
		c.dismiss("unauthorized")
		return
	}
	h.mu.Lock()
	ok := !h.closed && h.state.ExtensionID == pinned && h.state.CredentialHash != "" &&
		subtle.ConstantTimeCompare([]byte(hashCredential(auth.Credential)), []byte(h.state.CredentialHash)) == 1
	if !ok {
		h.mu.Unlock()
		c.dismiss("unauthorized")
		return
	}
	old := h.client
	h.client = c
	if auth.BrowserSession == "" || auth.BrowserSession != h.browserSession {
		h.tabs = map[string]map[int]bool{}
		h.browserSession = auth.BrowserSession
	}
	h.mu.Unlock()
	if old != nil {
		old.shut()
	}

	defer func() {
		h.mu.Lock()
		if h.client == c {
			h.client = nil
		}
		h.mu.Unlock()
		c.shut()
	}()
	if ws.SendReliable(message{Type: "ready"}) != nil {
		return
	}
	go h.keepAlive(c)
	for {
		raw, err := ws.ReadMessage()
		if err != nil {
			return
		}
		c.touch()
		var m message
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		switch m.Type {
		case "result":
			c.deliver(m)
		case "event":
			h.handleEvent(c, m)
		}
	}
}

// keepAlive pings at the message level. Protocol pings are answered by Chrome's
// network stack and do not keep a Manifest V3 service worker awake; messages do.
func (h *Hub) keepAlive(c *client) {
	tick := time.NewTicker(h.pingEvery)
	defer tick.Stop()
	for {
		select {
		case <-c.ws.Done():
			return
		case <-tick.C:
		}
		if time.Since(c.seen()) >= h.evictAfter {
			h.mu.Lock()
			if h.client == c {
				h.client = nil
			}
			h.mu.Unlock()
			c.shut()
			return
		}
		_ = c.ws.SendReliable(message{Type: "ping"})
	}
}

// client is one connected extension.
type client struct {
	ws *lanhub.WSConn

	mu       sync.Mutex
	gone     bool
	nextID   int64
	pending  map[int64]chan message
	lastSeen time.Time
}

func (c *client) touch() {
	c.mu.Lock()
	c.lastSeen = time.Now()
	c.mu.Unlock()
}

func (c *client) seen() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSeen
}

func (c *client) deliver(m message) {
	c.mu.Lock()
	ch := c.pending[m.ID]
	delete(c.pending, m.ID)
	c.mu.Unlock()
	if ch != nil {
		ch <- m // buffered, and each ID is delivered once
	}
}

// shut closes the socket and fails every waiting call.
func (c *client) shut() {
	c.mu.Lock()
	c.gone = true
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.mu.Unlock()
	_ = c.ws.Close()
}

// dismiss tells the extension why it is dropped, so it forgets its credential
// instead of dialing again. The caller has already detached c from the hub.
func (c *client) dismiss(reason string) {
	_ = c.ws.SendReliable(message{Type: "bye", Reason: reason})
	time.AfterFunc(250*time.Millisecond, c.shut) // let the frame leave
}

func (c *client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	ch := make(chan message, 1)
	c.mu.Lock()
	if c.gone {
		c.mu.Unlock()
		return nil, ErrNotConnected
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	if err := c.ws.SendReliable(message{Type: "cmd", ID: id, Method: method, Params: params}); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotConnected, err)
	}
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("chromerelay: %s: %w", method, ctx.Err())
	case m, ok := <-ch:
		switch {
		case !ok:
			return nil, ErrNotConnected
		case m.Error != nil:
			return nil, m.Error
		case !m.OK:
			return nil, &RemoteError{Code: "failed", Message: method + " failed"}
		}
		return m.Result, nil
	}
}
