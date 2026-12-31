package serve

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"pi-go/pkg/ai"

	"agentlite/internal/applog"
	"agentlite/internal/control"
	"agentlite/internal/exec"
	"agentlite/internal/lanhub"
	"agentlite/internal/memory"
	"agentlite/internal/passport"
	"agentlite/internal/project"
	"agentlite/internal/sandboxrun"
	"agentlite/internal/thread"
)

// Options configures a Server.
type Options struct {
	// DataDir is the server's data directory (server.json, server.db,
	// users/<uid>/). Required.
	DataDir string
	// Listen is the TCP address, such as ":19880" or "127.0.0.1:0".
	// Empty means control.DefaultServerListen.
	Listen string
	// Name is the server's display name. Empty keeps the stored name.
	Name string
	// ServerShell allows the shell tool for server-side agents inside an
	// OS-native sandbox (Seatbelt on macOS, Bubblewrap on Linux, or srt).
	// Off by default; fails closed if no working OS sandbox is present.
	ServerShell bool
	// SandboxDriver selects a specific OS sandbox driver ("seatbelt", "bwrap",
	// or "srt"). Empty picks the platform default and runs SelfTest.
	SandboxDriver string
	// IdleUnload is how long an idle tenant stays loaded. 0 means
	// DefaultIdleUnload; a negative value never unloads.
	IdleUnload time.Duration
	// FakeAgent gives tenants the fake agent backend (tests).
	FakeAgent bool
	// FailForwardTimeout is how long a tool call waits for a device whose
	// connection was lost. 0 means exec.FailForwardTimeout.
	FailForwardTimeout time.Duration
	// ThreadIdleUnload is how long an idle synced thread keeps its agent.
	// 0 means thread.IdleUnload.
	ThreadIdleUnload time.Duration
	// ThreadStreamFn replaces the model of synced threads (tests).
	ThreadStreamFn ai.StreamFn
	// AutomationLoopback lets project_refresh fetch from this machine itself
	// (tests). Otherwise a project's editors could reach the services that
	// only listen on the server's own loopback address.
	AutomationLoopback bool
	// LANOnly makes this a LAN host: it shares Team Projects (files, rooms,
	// the claim board, the memory log) and nothing else. The tenants of
	// /v1, synced threads, cloud environments, the server shell and project
	// automations are off: no agent runs on this machine for a guest.
	LANOnly bool
	// AllowedProjects, when not empty, are the only Team Projects (by ID)
	// this server shows and serves. Server.SetAllowedProjects changes it.
	AllowedProjects []string
	// Logf receives one line per notable event. nil logs through applog.
	Logf func(format string, args ...any)
}

// Server is one team server instance. See the package comment.
type Server struct {
	opts    Options
	dataDir string
	meta    Meta
	db      *sql.DB
	tenants *tenantSet
	shared  *project.Shared // Team Projects: <data>/shared + the project tables
	hub     *wsHub          // /v2/ws connections
	rooms   *roomSet        // collaboration rooms of shared deliverables
	router  *exec.Router    // tool calls of synced threads to their devices
	threads *thread.Registry
	sandbox *sandboxrun.Manager
	autoMu  sync.Mutex // guards every project's automations.json

	// The certificate of the listener (tls.go); nil when it could not be made.
	tlsCert    *tls.Certificate
	tlsFP      string
	challenges *challenger

	clockMu sync.RWMutex
	clock   func() time.Time

	// mu guards the small in-memory state below.
	mu               sync.Mutex
	seen             map[string]time.Time
	redeemFails      map[string][]time.Time
	bootstrapCode    string
	bootstrapExpires time.Time
	allowed          map[string]bool // nil = every project
	guests           guestGate       // the web portal's limits and its long polls (collab_web.go)
	localPersonID    string          // SetLocalIdentity
	localDevicePub   string

	// lifeMu guards the listener lifecycle.
	lifeMu    sync.Mutex
	ln        net.Listener
	httpSrv   *http.Server
	startedAt time.Time
	stopped   bool
	stopCh    chan struct{}
	wg        sync.WaitGroup
}

// New opens (creating on first use) the data directory: server.json,
// server.db and, while no user exists, a fresh bootstrap code. It does not
// listen; call Start. Always pair New with Stop, which closes the database.
func New(opts Options) (*Server, error) {
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		return nil, errors.New("serve: a data directory is required")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.Listen) == "" {
		opts.Listen = control.DefaultServerListen
	}
	if opts.LANOnly {
		opts.ServerShell = false
	}
	challenges, err := newChallenger()
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(abs, "users"), 0o700); err != nil {
		return nil, fmt.Errorf("serve: create data directory: %w", err)
	}
	meta, err := loadOrCreateMeta(abs, opts.Name, time.Now())
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	db, err := openDB(filepath.Join(abs, "server.db"))
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	s := &Server{
		opts:        opts,
		dataDir:     abs,
		meta:        meta,
		db:          db,
		clock:       time.Now,
		seen:        map[string]time.Time{},
		redeemFails: map[string][]time.Time{},
		stopCh:      make(chan struct{}),
		challenges:  challenges,
	}
	s.allowed = projectSet(opts.AllowedProjects)
	s.loadTLS()
	s.tenants = newTenantSet(s)
	s.hub = newWSHub()
	s.rooms = newRoomSet()
	s.router = s.newRouter()
	s.threads = s.newThreadRegistry()
	s.sandbox = sandboxrun.NewManager(context.Background(), abs, opts.ServerShell, opts.SandboxDriver)
	if opts.ServerShell && !s.sandbox.Active() {
		s.logf("WARNING: --server-shell requested, but OS sandbox failed self-test (%v); shell execution remains disabled", s.sandbox.InitError())
	} else if s.sandbox.Active() {
		s.logf("cloud OS sandbox active (driver=%s)", s.sandbox.DriverName())
	}
	shared, err := project.OpenShared(filepath.Join(abs, "shared"), db, project.SharedOptions{
		Now:      s.now,
		OnChange: s.onProjectChange,
		Online:   s.onlineUsers,
	})
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("serve: shared projects: %w", err)
	}
	s.shared = shared
	if err := s.ensureBootstrap(); err != nil {
		_ = shared.Close()
		_ = db.Close()
		return nil, fmt.Errorf("serve: bootstrap: %w", err)
	}
	return s, nil
}

func (s *Server) now() time.Time {
	s.clockMu.RLock()
	fn := s.clock
	s.clockMu.RUnlock()
	return fn()
}

// setClock replaces the clock (tests).
func (s *Server) setClock(fn func() time.Time) {
	s.clockMu.Lock()
	s.clock = fn
	s.clockMu.Unlock()
}

func (s *Server) logf(format string, args ...any) {
	if s.opts.Logf != nil {
		s.opts.Logf(format, args...)
		return
	}
	applog.Info("serve", fmt.Sprintf(format, args...))
}

func (s *Server) idleUnload() time.Duration {
	if s.opts.IdleUnload == 0 {
		return DefaultIdleUnload
	}
	return s.opts.IdleUnload
}

// Start binds the listener and serves in the background. Calling it on a
// running server does nothing; a stopped server cannot be started again
// (make a new one).
func (s *Server) Start() error {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.stopped {
		return errServerStopped
	}
	if s.ln != nil {
		return nil
	}
	ln, err := net.Listen("tcp", s.opts.Listen)
	if err != nil {
		return fmt.Errorf("serve: listen %s: %w", s.opts.Listen, err)
	}
	if cert, ok := s.tlsCertificate(); ok {
		// One port for http:// and https:// (tls.go).
		ln = passport.WrapTLSListener(ln, cert)
	}
	s.ln = ln
	s.startedAt = s.now()
	s.httpSrv = &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	httpSrv := s.httpSrv
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			s.logf("listener stopped: %v", err)
		}
	}()
	if idle := s.idleUnload(); idle > 0 {
		every := idle / 2
		if every < time.Second {
			every = time.Second
		}
		if every > time.Minute {
			every = time.Minute
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			tick := time.NewTicker(every)
			defer tick.Stop()
			for {
				select {
				case <-s.stopCh:
					return
				case <-tick.C:
					if n := s.tenants.unloadIdle(idle); n > 0 {
						s.logf("unloaded %d idle tenant(s)", n)
					}
				}
			}
		}()
	}
	s.wg.Add(3)
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			select {
			case <-s.stopCh:
				cancel()
			case <-ctx.Done():
			}
		}()
		if n := s.threads.RecoverInterrupted(ctx); n > 0 {
			s.logf("auto-recovered %d interrupted server thread(s)", n)
		}
	}()
	go s.runEvery(time.Minute, func() {
		if n := s.threads.UnloadIdle(); n > 0 {
			s.logf("unloaded %d idle thread(s)", n)
		}
	})
	go s.runEvery(schedulerInterval, s.RunDueAutomations)
	s.logf("team server %q listening on %s", s.meta.Name, ln.Addr())
	return nil
}

// runEvery calls fn on a timer until the server stops. The caller adds it to s.wg.
func (s *Server) runEvery(every time.Duration, fn func()) {
	defer s.wg.Done()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-tick.C:
			fn()
		}
	}
}

// Stop shuts the server down: it stops accepting, gives requests in flight
// five seconds, closes every tenant and the database. It is safe to call
// more than once and on a server that was never started.
func (s *Server) Stop() error {
	s.lifeMu.Lock()
	if s.stopped {
		s.lifeMu.Unlock()
		return nil
	}
	s.stopped = true
	httpSrv := s.httpSrv
	close(s.stopCh)
	s.lifeMu.Unlock()

	var err error
	if httpSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if serr := httpSrv.Shutdown(ctx); serr != nil {
			_ = httpSrv.Close() // requests still running, such as a chat stream
		}
		cancel()
	}
	s.hub.closeAll() // hijacked connections are not part of Shutdown
	s.rooms.closeAll()
	s.wg.Wait()
	s.threads.Close() // before the tenants their agents run in
	if s.sandbox != nil {
		s.sandbox.Close()
	}
	s.tenants.closeAll()
	if cerr := s.shared.Close(); cerr != nil {
		err = cerr
	}
	if cerr := s.db.Close(); cerr != nil {
		err = cerr
	}
	return err
}

// Running reports whether the listener is up.
func (s *Server) Running() bool {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	return s.ln != nil && !s.stopped
}

// Addr returns the bound address ("127.0.0.1:54321"), or "" before Start.
func (s *Server) Addr() string {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Meta returns the server's identity (server.json).
func (s *Server) Meta() Meta { return s.meta }

// DataDir returns the absolute data directory.
func (s *Server) DataDir() string { return s.dataDir }

// hostPort returns the host and port to describe the server by: the bound
// address once listening, the configured one before.
func (s *Server) hostPort() (host, port string) {
	addr := s.Addr()
	if addr == "" {
		addr = s.opts.Listen
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", ""
	}
	return host, port
}

func allInterfaces(host string) bool {
	if host == "" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsUnspecified()
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// LocalURL returns the URL for a client on the same machine.
func (s *Server) LocalURL() string {
	host, port := s.hostPort()
	if port == "" {
		return ""
	}
	if allInterfaces(host) || loopbackHost(host) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// LANURLs returns the URLs teammates on the local network can reach: one per
// LAN IPv4 address when listening on every interface, the bound address when
// it is a specific one, and none when it is loopback only.
func (s *Server) LANURLs() []string {
	host, port := s.hostPort()
	if port == "" {
		return nil
	}
	switch {
	case allInterfaces(host):
		ips := lanhub.DetectLANIPv4s()
		out := make([]string, 0, len(ips))
		for _, ip := range ips {
			out = append(out, "http://"+net.JoinHostPort(ip, port))
		}
		return out
	case loopbackHost(host):
		return nil
	default:
		return []string{"http://" + net.JoinHostPort(host, port)}
	}
}

// TailscaleURLs returns the server's Tailscale overlay URLs (100.64.0.0/10)
// when listening on all interfaces or on an explicit Tailscale IP.
func (s *Server) TailscaleURLs() []string {
	host, port := s.hostPort()
	if port == "" {
		return nil
	}
	switch {
	case allInterfaces(host):
		ips := lanhub.DetectTailscaleIPv4s()
		out := make([]string, 0, len(ips))
		for _, ip := range ips {
			out = append(out, "http://"+net.JoinHostPort(ip, port))
		}
		return out
	case loopbackHost(host):
		return nil
	default:
		if ip := net.ParseIP(host); ip != nil && lanhub.IsPureTailscaleIP(ip) {
			return []string{"http://" + net.JoinHostPort(host, port)}
		}
		return nil
	}
}

// PrimaryURL is the address to print in a join command: the first LAN URL,
// then Tailscale URL, or the local one when the server is loopback-only.
func (s *Server) PrimaryURL() string {
	if urls := s.LANURLs(); len(urls) > 0 {
		return urls[0]
	}
	if ts := s.TailscaleURLs(); len(ts) > 0 {
		return ts[0]
	}
	return s.LocalURL()
}

// StatusSnapshot describes the server for a status line or a settings page.
func (s *Server) StatusSnapshot() control.HostServerStatusResponse {
	s.lifeMu.Lock()
	running := s.ln != nil && !s.stopped
	started := s.startedAt
	stopped := s.stopped
	s.lifeMu.Unlock()

	st := control.HostServerStatusResponse{
		Supported:       true,
		Running:         running,
		Listen:          s.opts.Listen,
		Addr:            s.Addr(),
		DataDir:         s.dataDir,
		Name:            s.meta.Name,
		ServerID:        s.meta.ServerID,
		ServerShell:     s.opts.ServerShell && s.sandbox.Active(),
		SandboxDriver:   s.sandbox.DriverName(),
		SandboxActive:   s.sandbox.Active(),
		IdleUnload:      s.idleUnload().String(),
		LANOnly:         s.opts.LANOnly,
		AllowedProjects: s.AllowedProjects(),
		TLSFingerprint:  s.tlsFP,
	}
	if s.opts.IdleUnload < 0 {
		st.IdleUnload = "never"
	}
	if running {
		st.LocalURL = s.LocalURL()
		st.LANURLs = s.LANURLs()
		st.SecureLANURLs = s.SecureLANURLs()
		st.TailscaleURLs = s.TailscaleURLs()
		st.StartedAt = started.UTC().Format(time.RFC3339)
	}
	if stopped {
		return st // the database is closed
	}
	st.BootstrapCode = s.BootstrapCode()
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE status = 'active'`).Scan(&st.Users)
	_ = s.db.QueryRow(`SELECT COUNT(DISTINCT device_id) FROM auth_tokens WHERE revoked_at IS NULL`).Scan(&st.Devices)
	st.OnlineUsers = len(s.onlineSet())
	st.LoadedTenants = len(s.tenants.loaded())
	return st
}

// Info is the public description served at GET /v2/info.
func (s *Server) Info() control.ServerInfo {
	var pwUsers int
	if !s.stopped && s.db != nil {
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE status = 'active' AND password_hash <> ''`).Scan(&pwUsers)
	}
	return control.ServerInfo{
		ServerID:        s.meta.ServerID,
		Name:            s.meta.Name,
		Version:         control.AppVersion,
		LANURLs:         s.LANURLs(),
		SecureLANURLs:   s.SecureLANURLs(),
		TailscaleURLs:   s.TailscaleURLs(),
		TLSFingerprint:  s.tlsFP,
		LANOnly:         s.opts.LANOnly,
		SandboxDriver:   s.sandbox.DriverName(),
		SandboxActive:   s.sandbox.Active(),
		NeedsBootstrap:  s.BootstrapCode() != "",
		HasPasswordAuth: pwUsers > 0,
	}
}

// ---------- LAN host limits ----------

// errLANOnly answers the routes a LAN host does not have. It is a 404, as
// for any route a server does not know, so a client that tries the newer
// route first and falls back needs no special case.
func errLANOnly(what string) *control.APIError {
	return control.ErrNotFound(what + " are not available on a LAN host: it shares projects and runs no agents")
}

func projectSet(ids []string) map[string]bool {
	var set map[string]bool
	for _, id := range ids {
		if id = memory.SanitizeSlug(id); id != "" {
			if set == nil {
				set = map[string]bool{}
			}
			set[id] = true
		}
	}
	return set
}

// SetAllowedProjects replaces the Team Projects this server shows and
// serves. An empty list lifts the limit.
func (s *Server) SetAllowedProjects(ids []string) {
	set := projectSet(ids)
	s.mu.Lock()
	s.allowed = set
	s.mu.Unlock()
}

// AllowedProjects returns the IDs the server is limited to, sorted, or nil
// when it serves every project.
func (s *Server) AllowedProjects() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.allowed) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.allowed))
	for id := range s.allowed {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// projectsLimited reports whether the server is limited to some projects.
func (s *Server) projectsLimited() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.allowed) > 0
}

// projectAllowed reports whether the server serves the project id.
func (s *Server) projectAllowed(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.allowed) == 0 || s.allowed[memory.SanitizeSlug(id)]
}

// allowCreatedProject adds a project an admin just published to a limited
// server's list: the host shares what it publishes. The list lives in
// memory; whoever starts the server keeps it (Options.AllowedProjects).
func (s *Server) allowCreatedProject(id string) {
	id = memory.SanitizeSlug(id)
	s.mu.Lock()
	if len(s.allowed) > 0 && id != "" {
		s.allowed[id] = true
	}
	s.mu.Unlock()
}

// ---------- HTTP ----------

// Handler returns the server's HTTP handler. Start serves it; tests and
// embedders may mount it themselves.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if pv := recover(); pv != nil {
				applog.LogPanic("serve", pv)
				writeError(w, control.ErrInternal(fmt.Sprintf("internal panic: %v", pv)))
			}
		}()
		path := r.URL.Path
		if s.opts.LANOnly {
			if what := lanOnlyOff(path); what != "" {
				// The same answer with and without a token: nothing is
				// behind these routes here.
				writeError(w, errLANOnly(what))
				return
			}
		}
		switch {
		case strings.HasPrefix(path, "/v1/"):
			s.handleV1(w, r)
		case path == "/v2/ws":
			s.handleWS(w, r)
		case path == "/v2/projects" || strings.HasPrefix(path, "/v2/projects/"):
			s.handleProjects(w, r)
		case path == "/v2/threads" || strings.HasPrefix(path, "/v2/threads/"):
			s.handleThreads(w, r)
		case path == "/v2/envs" || strings.HasPrefix(path, "/v2/envs/"):
			s.handleEnvs(w, r)
		case strings.HasPrefix(path, "/v2/blobs/"):
			s.handleBlobs(w, r)
		case path == "/v2/im" || strings.HasPrefix(path, "/v2/im/"):
			s.handleIM(w, r) // also on a LAN host
		case path == "/collab" || strings.HasPrefix(path, "/collab/"):
			s.handleCollabWeb(w, r)
		case strings.HasPrefix(path, "/v2/"):
			data, err := s.dispatchV2(r, strings.TrimSuffix(path, "/"))
			if err != nil {
				writeError(w, err)
				return
			}
			writeOK(w, data)
		case path == "/healthz":
			writeOK(w, map[string]any{"ok": true, "server_id": s.meta.ServerID})
		default:
			s.serveWeb(w, r)
		}
	})
}

// lanOnlyOff names what a LAN host does not serve at path, or "".
func lanOnlyOff(path string) string {
	switch {
	case strings.HasPrefix(path, "/v1/"):
		return "personal workspaces (/v1)"
	case path == "/v2/threads" || strings.HasPrefix(path, "/v2/threads/"):
		return "synced threads"
	case path == "/v2/envs" || strings.HasPrefix(path, "/v2/envs/"):
		return "cloud environments"
	}
	return ""
}

func writeOK(w http.ResponseWriter, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		writeError(w, control.ErrInternal(err.Error()))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(control.Envelope{OK: true, Transport: control.TransportServer, Data: raw})
}

func writeError(w http.ResponseWriter, err error) {
	var ae *control.APIError
	if !errors.As(err, &ae) || ae == nil {
		ae = control.ErrInternal(err.Error())
	}
	status := ae.Status
	if status == 0 {
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(control.Envelope{OK: false, Transport: control.TransportServer, Error: ae})
}

func methodNotAllowed(m string) *control.APIError {
	return &control.APIError{Status: http.StatusMethodNotAllowed, Code: control.CodeInvalidArg, Message: "method not allowed: " + m}
}

// decodeBody reads a JSON body of at most 1 MiB. With optional set, an empty
// body leaves dst untouched.
func decodeBody(r *http.Request, dst any, optional bool) error {
	if r.Body == nil {
		if optional {
			return nil
		}
		return control.ErrInvalidArg("request body is required")
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return control.ErrInvalidArg("read body: " + err.Error())
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		if optional {
			return nil
		}
		return control.ErrInvalidArg("request body is required")
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return control.ErrInvalidArg("invalid JSON body: " + err.Error())
	}
	return nil
}

func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// dispatchV2 serves the multi-user routes. Every response is a
// control.Envelope.
func (s *Server) dispatchV2(r *http.Request, path string) (any, error) {
	m := r.Method

	// Routes that need no token.
	switch path {
	case "/v2/info":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		info := s.Info()
		info.ChallengeNonce = s.ChallengeNonce()
		return info, nil

	case "/v2/auth/redeem":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		key := clientKey(r)
		if !s.redeemAllowed(key) {
			return nil, &control.APIError{Status: http.StatusTooManyRequests, Code: control.CodeBusy, Message: "too many wrong codes; wait a minute and try again"}
		}
		var req control.ServerRedeemRequest
		if err := decodeBody(r, &req, false); err != nil {
			return nil, err
		}
		// A device that is signed in here says so with its token: redeeming
		// then adds its account to the invite's project. A token that is
		// not valid counts for nothing; the code decides.
		var caller *redeemCaller
		if token := bearerToken(r); token != "" {
			if id, aerr := s.authenticate(r); aerr == nil {
				caller = &redeemCaller{id: id, token: token}
			}
		}
		res, err := s.redeem(req, caller, r.TLS != nil)
		if err != nil {
			var ae *control.APIError
			if errors.As(err, &ae) && (ae.Code == control.CodeNotFound || ae.Code == control.CodeGone) {
				s.noteRedeemFailure(key)
			}
			return nil, err
		}
		s.logf("@%s joined (%s, device %s)", res.Handle, res.Role, res.DeviceID)
		return res, nil

	case "/v2/auth/login":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req control.ServerLoginRequest
		if err := decodeBody(r, &req, false); err != nil {
			return nil, err
		}
		res, err := s.login(req, clientKey(r))
		if err != nil {
			return nil, err
		}
		s.logf("@%s signed in (device %s)", res.Handle, res.DeviceID)
		return res, nil
	}

	id, err := s.authenticate(r)
	if err != nil {
		return nil, err
	}

	switch path {
	case "/v2/auth/whoami":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return control.ServerWhoAmI{
			UID:         id.UID,
			Handle:      id.Handle,
			DisplayName: id.DisplayName,
			Role:        id.Role,
			DeviceID:    id.DeviceID,
			ServerID:    s.meta.ServerID,
			ServerName:  s.meta.Name,
			AppVersion:  control.AppVersion,
		}, nil

	case "/v2/auth/invites":
		switch m {
		case http.MethodGet:
			if !id.admin() {
				return nil, control.ErrForbidden("only an admin can list invites")
			}
			return s.ListInvites()
		case http.MethodPost:
			var req control.ServerInviteRequest
			if err := decodeBody(r, &req, true); err != nil {
				return nil, err
			}
			return s.createInviteFor(id, req)
		}
		return nil, methodNotAllowed(m)

	case "/v2/auth/device-invites":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		return s.CreateInvite(InviteRequest{Kind: kindDevice, UID: id.UID, CreatedBy: id.UID})

	case "/v2/auth/password":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req control.ServerPasswordRequest
		if err := decodeBody(r, &req, false); err != nil {
			return nil, err
		}
		return s.setPassword(&id, req, "")

	case "/v2/users":
		switch m {
		case http.MethodGet:
			users, err := s.ListUsers()
			if err != nil {
				return nil, err
			}
			for i := range users {
				if !id.admin() && users[i].UID != id.UID {
					users[i].HasPassword = false
				}
			}
			return users, nil
		case http.MethodPost:
			if !id.admin() {
				return nil, control.ErrForbidden("only an admin can create accounts")
			}
			var req control.ServerUserCreateRequest
			if err := decodeBody(r, &req, false); err != nil {
				return nil, err
			}
			res, err := s.createUser(id.UID, req)
			if err != nil {
				return nil, err
			}
			s.logf("@%s created by @%s (%s)", res.User.Handle, id.Handle, res.User.Role)
			return res, nil
		}
		return nil, methodNotAllowed(m)

	case "/v2/devices":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		q := r.URL.Query()
		uid := id.UID
		if id.admin() {
			if all := strings.ToLower(strings.TrimSpace(q.Get("all"))); all == "1" || all == "true" || all == "yes" {
				uid = ""
			} else if u := strings.TrimSpace(q.Get("uid")); u != "" {
				uid = u
			}
		}
		devices, err := s.listDevices(uid)
		if err != nil {
			return nil, err
		}
		for i := range devices {
			devices[i].Current = devices[i].DeviceID == id.DeviceID
		}
		return devices, nil

	case "/v2/admin/status":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		if !id.admin() {
			return nil, control.ErrForbidden("only an admin can read the server status")
		}
		st := s.StatusSnapshot()
		st.DataDir = "" // a path on the host is of no use to a remote admin
		return st, nil

	case "/v2/admin/overview":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		if !id.admin() {
			return nil, control.ErrForbidden("only an admin can read the global server overview")
		}
		return s.adminOverview(id)
	}

	if rest, ok := strings.CutPrefix(path, "/v2/admin/projects/"); ok && strings.HasSuffix(rest, "/join") {
		pid := strings.TrimSuffix(rest, "/join")
		if pid != "" && !strings.Contains(pid, "/") {
			if m != http.MethodPost {
				return nil, methodNotAllowed(m)
			}
			if !id.admin() {
				return nil, control.ErrForbidden("only an admin can join any server project")
			}
			return s.adminJoinProject(id, pid)
		}
	}

	if rest, ok := strings.CutPrefix(path, "/v2/auth/invites/"); ok && rest != "" && !strings.Contains(rest, "/") {
		if m != http.MethodDelete {
			return nil, methodNotAllowed(m)
		}
		if !id.admin() {
			return nil, control.ErrForbidden("only an admin can delete invites")
		}
		if err := s.DeleteInvite(rest, id.UID); err != nil {
			return nil, err
		}
		return control.DeleteResponse{Deleted: true, ID: rest}, nil
	}
	if rest, ok := strings.CutPrefix(path, "/v2/auth/devices/"); ok && rest != "" && !strings.Contains(rest, "/") {
		if m != http.MethodDelete {
			return nil, methodNotAllowed(m)
		}
		if err := s.revokeDevice(&id, rest); err != nil {
			return nil, err
		}
		s.logf("device %s revoked by @%s", rest, id.Handle)
		return control.DeleteResponse{Deleted: true, ID: rest}, nil
	}
	if rest, ok := strings.CutPrefix(path, "/v2/users/"); ok && rest != "" && !strings.Contains(rest, "/") {
		if m != http.MethodPatch {
			return nil, methodNotAllowed(m)
		}
		var patch control.ServerUserPatch
		if err := decodeBody(r, &patch, false); err != nil {
			return nil, err
		}
		return s.patchUser(id, rest, patch)
	}
	return nil, control.ErrNotFound("unknown endpoint: " + m + " " + path)
}

// createInviteFor applies the role rules of POST /v2/auth/invites: admins
// invite anyone; a project owner may invite members limited to that project.
func (s *Server) createInviteFor(id identity, req control.ServerInviteRequest) (control.ServerInvite, error) {
	in := InviteRequest{
		Kind:        kindUser,
		Role:        req.Role,
		ProjectID:   strings.TrimSpace(req.ProjectID),
		ProjectRole: req.ProjectRole,
		MaxUses:     req.MaxUses,
		CreatedBy:   id.UID,
	}
	if ttl := strings.TrimSpace(req.TTL); ttl != "" {
		d, err := time.ParseDuration(ttl)
		if err != nil || d <= 0 {
			return control.ServerInvite{}, control.ErrInvalidArg("ttl must be a positive duration such as 72h")
		}
		in.TTL = d
	}
	if !id.admin() {
		if in.ProjectID == "" || !s.isProjectOwner(id.UID, in.ProjectID) {
			return control.ServerInvite{}, control.ErrForbidden("only an admin can create invites")
		}
		if r := strings.ToLower(strings.TrimSpace(in.Role)); r != "" && r != roleMember {
			return control.ServerInvite{}, control.ErrForbidden("only an admin can invite an admin")
		}
		in.Role = roleMember
	}
	return s.CreateInvite(in)
}
