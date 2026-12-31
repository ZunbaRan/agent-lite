package control

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"agentlite/internal/exec"
	"agentlite/internal/hybrid/link"
	"agentlite/internal/lanhub"
	"agentlite/internal/passport"
	"agentlite/internal/project"
	"agentlite/internal/store"
)

// ---------- Device-scoped team settings (server_client.json) ----------

// ServerClientFile is the name of the device-scoped file, inside the data
// directory, that holds this device's team server connection and the
// preferences of the server it hosts. It is separate from setting.json so
// that the token is never rewritten (or dropped) by code that only knows the
// settings it owns.
const ServerClientFile = "server_client.json"

// Defaults of a hosted team server.
const (
	DefaultServerListen     = ":19880"
	DefaultServerName       = "Agent Lite Team"
	DefaultServerIdleUnload = "30m"
)

// ServerHostPrefs are the stored preferences of the team server this app hosts.
type ServerHostPrefs struct {
	Enabled     bool   `json:"enabled,omitempty"` // host at startup
	Listen      string `json:"listen,omitempty"`
	DataDir     string `json:"data_dir,omitempty"`
	Name        string `json:"name,omitempty"`
	ServerShell bool   `json:"server_shell,omitempty"`
	IdleUnload  string `json:"idle_unload,omitempty"`
}

// PeerHostConn describes one additional LAN or secondary project host joined
// alongside (or without) the primary Dedicated Team Server. Peer links are
// strictly client-only (never announcing RoleExecutor).
type PeerHostConn struct {
	ServerID       string    `json:"server_id"`
	ServerName     string    `json:"server_name,omitempty"`
	URL            string    `json:"url"`
	AlternateURLs  []string  `json:"alternate_urls,omitempty"`
	LastGoodURL    string    `json:"last_good_url,omitempty"`
	TLSFingerprint string    `json:"tls_fingerprint,omitempty"`
	Token          string    `json:"token"`
	UID            string    `json:"uid,omitempty"`
	PersonID       string    `json:"person_id,omitempty"`
	Handle         string    `json:"handle,omitempty"`
	DisplayName    string    `json:"display_name,omitempty"`
	Role           string    `json:"role,omitempty"`
	LANOnly        bool      `json:"lan_only,omitempty"`
	AddedAt        time.Time `json:"added_at,omitempty"`
}

// ServerClientConfig is the content of server_client.json.
type ServerClientConfig struct {
	// DeviceID identifies this device to every server it joins. It is made
	// once and kept when the device leaves a server.
	DeviceID   string `json:"device_id,omitempty"`
	DeviceName string `json:"device_name,omitempty"`

	URL            string   `json:"server_url,omitempty"`
	AlternateURLs  []string `json:"server_alternate_urls,omitempty"`
	LastGoodURL    string   `json:"server_last_good_url,omitempty"`
	TLSFingerprint string   `json:"server_tls_fingerprint,omitempty"`
	Token          string   `json:"server_token,omitempty"`
	UID            string   `json:"server_uid,omitempty"`
	PersonID       string   `json:"server_person_id,omitempty"`
	Handle         string   `json:"server_handle,omitempty"`
	DisplayName    string   `json:"server_display_name,omitempty"`
	Role           string   `json:"server_role,omitempty"`
	ServerID       string   `json:"server_id,omitempty"`
	ServerName     string   `json:"server_name,omitempty"`

	Peers []PeerHostConn  `json:"peers,omitempty"`
	Host  ServerHostPrefs `json:"host"`
}

// UpsertPeer inserts or updates a secondary peer host by ServerID.
func (c *ServerClientConfig) UpsertPeer(p PeerHostConn) {
	if c == nil || strings.TrimSpace(p.ServerID) == "" {
		return
	}
	if p.AddedAt.IsZero() {
		p.AddedAt = time.Now().UTC()
	}
	for i := range c.Peers {
		if c.Peers[i].ServerID == p.ServerID {
			if !c.Peers[i].AddedAt.IsZero() {
				p.AddedAt = c.Peers[i].AddedAt
			}
			c.Peers[i] = p
			return
		}
	}
	c.Peers = append(c.Peers, p)
}

// RemovePeer removes a secondary peer host by ServerID.
func (c *ServerClientConfig) RemovePeer(serverID string) bool {
	if c == nil || strings.TrimSpace(serverID) == "" {
		return false
	}
	out := c.Peers[:0]
	removed := false
	for _, p := range c.Peers {
		if p.ServerID == serverID {
			removed = true
			continue
		}
		out = append(out, p)
	}
	c.Peers = out
	return removed
}

// PeerByServerID looks up a secondary peer host connection by ServerID.
func (c ServerClientConfig) PeerByServerID(serverID string) (PeerHostConn, bool) {
	for _, p := range c.Peers {
		if p.ServerID == serverID {
			return p, true
		}
	}
	return PeerHostConn{}, false
}

// NormalizeAlternateURLs normalizes, deduplicates, and caps a list of backup /
// Tailscale server URLs (excluding primaryURL if given).
func NormalizeAlternateURLs(rawList []string, primaryURL string) ([]string, error) {
	primaryNorm := ""
	if strings.TrimSpace(primaryURL) != "" {
		if n, err := NormalizeServerURL(primaryURL); err == nil {
			primaryNorm = n
		}
	}
	seen := map[string]bool{}
	if primaryNorm != "" {
		seen[primaryNorm] = true
	}
	var out []string
	for _, raw := range rawList {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == '\n' || r == '\r' || r == ';'
		}) {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			norm, err := NormalizeServerURL(part)
			if err != nil {
				return nil, err
			}
			if seen[norm] {
				continue
			}
			seen[norm] = true
			out = append(out, norm)
			if len(out) >= 8 {
				return out, nil
			}
		}
	}
	return out, nil
}

// ConfiguredURLs returns the primary URL followed by all deduplicated AlternateURLs.
func (c ServerClientConfig) ConfiguredURLs() []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		if n, err := NormalizeServerURL(raw); err == nil && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	add(c.URL)
	for _, u := range c.AlternateURLs {
		add(u)
	}
	return out
}

// CandidateURLs returns all configured server endpoints ordered with LastGoodURL
// first (if still among the configured URLs), then primary URL, then alternates.
func (c ServerClientConfig) CandidateURLs() []string {
	configured := c.ConfiguredURLs()
	if len(configured) <= 1 {
		return configured
	}
	last, err := NormalizeServerURL(c.LastGoodURL)
	if err != nil {
		return configured
	}
	found := false
	for _, u := range configured {
		if u == last {
			found = true
			break
		}
	}
	if !found {
		return configured
	}
	out := make([]string, 0, len(configured))
	out = append(out, last)
	for _, u := range configured {
		if u != last {
			out = append(out, u)
		}
	}
	return out
}

// Connected reports whether a server URL and token are stored.
func (c ServerClientConfig) Connected() bool {
	return strings.TrimSpace(c.URL) != "" && strings.TrimSpace(c.Token) != ""
}

// LoadServerClient reads <dataDir>/server_client.json. A missing or unreadable
// file is an empty configuration.
func LoadServerClient(dataDir string) ServerClientConfig {
	var cfg ServerClientConfig
	b, err := os.ReadFile(filepath.Join(dataDir, ServerClientFile))
	if err != nil || len(b) == 0 {
		return cfg
	}
	_ = json.Unmarshal(b, &cfg)
	return cfg
}

// SaveServerClient writes <dataDir>/server_client.json atomically with 0600
// permissions: it holds a bearer token.
func SaveServerClient(dataDir string, cfg ServerClientConfig) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteAtomic(filepath.Join(dataDir, ServerClientFile), append(b, '\n'))
}

// NewDeviceID returns "d-" followed by a 26-character, time-ordered,
// Crockford base32 identifier (the ULID layout: 48 bits of milliseconds and
// 80 random bits).
func NewDeviceID() string {
	return "d-" + NewULID(time.Now())
}

// NewULID returns a 26-character ULID for t: 10 characters of milliseconds
// followed by 16 random characters.
func NewULID(t time.Time) string {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	out := make([]byte, 26)
	ms := uint64(t.UnixMilli())
	for i := 9; i >= 0; i-- {
		out[i] = alphabet[ms&31]
		ms >>= 5
	}
	var rnd [10]byte
	_, _ = rand.Read(rnd[:])
	// 80 random bits as two 40-bit halves of 8 characters each.
	for half := 0; half < 2; half++ {
		var v uint64
		for _, c := range rnd[half*5 : half*5+5] {
			v = v<<8 | uint64(c)
		}
		for i := 7; i >= 0; i-- {
			out[10+half*8+i] = alphabet[v&31]
			v >>= 5
		}
	}
	return string(out)
}

// ---------- Tenant confinement ----------

// PathWithin reports whether p lies inside root once symbolic links are
// resolved. A relative p is taken relative to root. A path that starts with
// "~" is never inside: tools expand it to the home of the server's OS user.
func PathWithin(root, p string) bool { return exec.PathWithin(root, p) }

// confinePath refuses a working directory outside ConfineRoot. With no
// ConfineRoot (every desktop and CLI use) it accepts everything, as before.
func (h *Headless) confinePath(field, raw string) error {
	if h == nil || h.confineRoot == "" || strings.TrimSpace(raw) == "" {
		return nil
	}
	if !PathWithin(h.confineRoot, raw) {
		return ErrForbidden(field + " must be inside this account's workspace on the server")
	}
	return nil
}

// toolGuardFor adapts HeadlessOptions.ToolGuard to one agent backend. It
// returns nil when no guard is configured, which leaves pigo unchanged.
func (h *Headless) toolGuardFor(sessionID, cwd string) func(toolName string, input map[string]any) (bool, string) {
	if h == nil || h.toolGuard == nil {
		return nil
	}
	guard := h.toolGuard
	return func(toolName string, input map[string]any) (bool, string) {
		return guard(sessionID, cwd, toolName, input)
	}
}

// ---------- TeamBackend ----------

// TeamDevice is this device's side of the team features: its connection to a
// team server (stored in <dataDir>/server_client.json) and, when a TeamHost
// is given, the server it hosts. It needs nothing but the data directory, so
// Headless, the desktop bridge and the CLI can all share it.
type TeamDevice struct {
	dataDir string
	host    TeamHost
	mu      sync.Mutex

	projects *project.Team // set by AttachWorkspace
	lnk      *link.Link    // runs while a server is connected
	lnkStop  func()        // cancels the syncs the link started

	hooks       DeviceHooks
	executor    *exec.LocalExecutor // created by Executor
	onIMChanged func(serverID, kind, id string, seq uint64)
}

// SetOnIMChanged registers an optional listener notified when the primary Team
// Server WebSocket connects (kind == "") or delivers wire.KindIM / wire.KindIMKnocks.
func (h *TeamDevice) SetOnIMChanged(fn func(serverID, kind, id string, seq uint64)) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.onIMChanged = fn
	h.mu.Unlock()
}

func (h *TeamDevice) notifyIMChanged(serverID, kind, id string, seq uint64) {
	if h == nil {
		return
	}
	h.mu.Lock()
	fn := h.onIMChanged
	h.mu.Unlock()
	if fn != nil {
		fn(serverID, kind, id, seq)
	}
}

// NewTeamDevice returns the team side of the device whose data directory is
// dataDir. host may be nil: hosting is then reported as unsupported.
func NewTeamDevice(dataDir string, host TeamHost) *TeamDevice {
	return &TeamDevice{dataDir: dataDir, host: host}
}

var (
	_ TeamBackend = (*TeamDevice)(nil)
	_ TeamBackend = (*Headless)(nil)
)

// Headless serves the team routes through its TeamDevice.
func (h *Headless) ServerStatus(ctx context.Context) (ServerStatusResponse, error) {
	return h.team.ServerStatus(ctx)
}
func (h *Headless) ServerJoin(ctx context.Context, req ServerJoinRequest) (ServerStatusResponse, error) {
	return h.team.ServerJoin(ctx, req)
}
func (h *Headless) ServerLeave(ctx context.Context, deleteReplicas bool) (ServerStatusResponse, error) {
	return h.team.ServerLeave(ctx, deleteReplicas)
}
func (h *Headless) ServerCreateInvite(ctx context.Context, req ServerInviteRequest) (ServerInvite, error) {
	return h.team.ServerCreateInvite(ctx, req)
}
func (h *Headless) ServerListUsers(ctx context.Context) ([]ServerUser, error) {
	return h.team.ServerListUsers(ctx)
}
func (h *Headless) ServerCreateUser(ctx context.Context, req ServerUserCreateRequest) (ServerUserCreateResponse, error) {
	return h.team.ServerCreateUser(ctx, req)
}
func (h *Headless) ServerUpdateUser(ctx context.Context, user string, patch ServerUserPatch) (ServerUser, error) {
	return h.team.ServerUpdateUser(ctx, user, patch)
}
func (h *Headless) ServerSetPassword(ctx context.Context, req ServerPasswordRequest) (ServerUser, error) {
	return h.team.ServerSetPassword(ctx, req)
}
func (h *Headless) ServerListDevices(ctx context.Context) ([]ServerDevice, error) {
	return h.team.ServerListDevices(ctx)
}
func (h *Headless) ServerRevokeDevice(ctx context.Context, deviceID string) (DeleteResponse, error) {
	return h.team.ServerRevokeDevice(ctx, deviceID)
}
func (h *Headless) HostServerStatus(ctx context.Context) (HostServerStatusResponse, error) {
	return h.team.HostServerStatus(ctx)
}
func (h *Headless) HostServerStart(ctx context.Context, req HostServerStartRequest) (HostServerStatusResponse, error) {
	return h.team.HostServerStart(ctx, req)
}
func (h *Headless) HostServerStop(ctx context.Context) (HostServerStatusResponse, error) {
	return h.team.HostServerStop(ctx)
}

func errNoTeamServer() *APIError {
	return ErrInvalidArg("no team server connected (run `agent-lite server join <url> --code <code>`)")
}

func (h *TeamDevice) loadServerClient() ServerClientConfig {
	return LoadServerClient(h.dataDir)
}

// updateServerClient applies fn to the stored configuration under the team lock.
func (h *TeamDevice) updateServerClient(fn func(cfg *ServerClientConfig)) (ServerClientConfig, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cfg := h.loadServerClient()
	fn(&cfg)
	if err := SaveServerClient(h.dataDir, cfg); err != nil {
		return cfg, ErrInternal("save " + ServerClientFile + ": " + err.Error())
	}
	return cfg, nil
}

func (h *TeamDevice) activeBaseURL(cfg ServerClientConfig) string {
	if l := h.Link(); l != nil && l.Connected() {
		if u := strings.TrimSpace(l.ActiveURL()); u != "" {
			return u
		}
	}
	cands := cfg.CandidateURLs()
	if len(cands) > 0 {
		return cands[0]
	}
	return cfg.URL
}

func (h *TeamDevice) recordGoodURL(goodURL string) {
	norm, err := NormalizeServerURL(goodURL)
	if err != nil {
		return
	}
	cfg := h.loadServerClient()
	if !cfg.Connected() || cfg.LastGoodURL == norm {
		return
	}
	_, _ = h.updateServerClient(func(c *ServerClientConfig) {
		if c.Connected() {
			c.LastGoodURL = norm
		}
	})
}

func (h *TeamDevice) teamClient(cfg ServerClientConfig) (*Client, error) {
	if !cfg.Connected() {
		return nil, errNoTeamServer()
	}
	cands := cfg.CandidateURLs()
	if len(cands) <= 1 {
		return NewPinnedHTTPClient(h.activeBaseURL(cfg), cfg.Token, cfg.TLSFingerprint)
	}
	// If the WebSocket link is currently live on an endpoint, prefer it directly.
	if l := h.Link(); l != nil && l.Connected() {
		if active := strings.TrimSpace(l.ActiveURL()); active != "" {
			return NewPinnedHTTPClient(active, cfg.Token, cfg.TLSFingerprint)
		}
	}
	// Fast parallel probe (1.4s cap) across primary + alternate/Tailscale URLs,
	// verifying ServerID before handing over the bearer token.
	chosen, probes, ok := probeCandidateEndpointsPinned(context.Background(), cands, cfg.ServerID, cfg.TLSFingerprint, 1400*time.Millisecond)
	_ = probes
	if ok && chosen != "" {
		h.recordGoodURL(chosen)
		return NewPinnedHTTPClient(chosen, cfg.Token, cfg.TLSFingerprint)
	}
	return NewPinnedHTTPClientWithDialTimeout(h.activeBaseURL(cfg), cfg.Token, cfg.TLSFingerprint, 1600*time.Millisecond)
}

func probeCandidateEndpoints(ctx context.Context, urls []string, expectedServerID string, timeout time.Duration) (bestURL string, results []EndpointProbeResult, anyReachable bool) {
	return probeCandidateEndpointsPinned(ctx, urls, expectedServerID, "", timeout)
}

func probeCandidateEndpointsPinned(ctx context.Context, urls []string, expectedServerID, tlsFingerprint string, timeout time.Duration) (bestURL string, results []EndpointProbeResult, anyReachable bool) {
	if len(urls) == 0 {
		return "", nil, false
	}
	results = make([]EndpointProbeResult, len(urls))
	var wg sync.WaitGroup
	for i, u := range urls {
		i, u := i, u
		wg.Add(1)
		go func() {
			defer wg.Done()
			pr, _ := ProbeServerEndpointPinned(ctx, u, expectedServerID, tlsFingerprint, timeout)
			results[i] = pr
		}()
	}
	wg.Wait()
	for i := range results {
		if results[i].Reachable {
			anyReachable = true
			if bestURL == "" {
				bestURL = results[i].URL
				results[i].Active = true
			}
		}
	}
	return bestURL, results, anyReachable
}

func statusFromServerClient(cfg ServerClientConfig) ServerStatusResponse {
	tsIPs := lanhub.DetectTailscaleIPv4s()
	if !cfg.Connected() {
		return ServerStatusResponse{
			LocalTailscaleIPs: tsIPs,
			AlternateURLs:     cfg.AlternateURLs,
		}
	}
	active := cfg.URL
	if cands := cfg.CandidateURLs(); len(cands) > 0 {
		active = cands[0]
	}
	return ServerStatusResponse{
		Connected:         true,
		URL:               cfg.URL,
		ActiveURL:         active,
		AlternateURLs:     cfg.AlternateURLs,
		LocalTailscaleIPs: tsIPs,
		ServerID:          cfg.ServerID,
		ServerName:        cfg.ServerName,
		UID:               cfg.UID,
		Handle:            cfg.Handle,
		DisplayName:       cfg.DisplayName,
		Role:              cfg.Role,
		DeviceID:          cfg.DeviceID,
	}
}

// ProbeReachability runs a fast (<=1.5s) multi-endpoint reachability check across
// the primary URL and any configured backup / Tailscale URLs without blocking the UI.
func (h *TeamDevice) ProbeReachability(ctx context.Context) ServerStatusResponse {
	cfg := h.loadServerClient()
	res := statusFromServerClient(cfg)
	if !res.Connected {
		return res
	}
	cands := cfg.ConfiguredURLs()
	ordered := cfg.CandidateURLs()
	bestURL, probes, ok := probeCandidateEndpointsPinned(ctx, ordered, cfg.ServerID, cfg.TLSFingerprint, 1500*time.Millisecond)
	// Order endpoints in UI order (Primary first, then AlternateURLs).
	byURL := make(map[string]EndpointProbeResult, len(probes))
	for _, p := range probes {
		byURL[p.URL] = p
	}
	res.Endpoints = make([]EndpointProbeResult, 0, len(cands))
	for _, u := range cands {
		if p, exists := byURL[u]; exists {
			res.Endpoints = append(res.Endpoints, p)
		}
	}
	if !ok || bestURL == "" {
		res.Reachable = false
		if len(probes) > 0 && probes[0].Error != "" {
			res.Error = probes[0].Error
		} else {
			res.Error = "team server " + cfg.URL + " unreachable"
		}
		return res
	}
	// Verify authenticated /v2/auth/whoami on the winning endpoint.
	cli, err := NewPinnedHTTPClientWithDialTimeout(bestURL, cfg.Token, cfg.TLSFingerprint, 1500*time.Millisecond)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer cli.Close()
	wCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var who ServerWhoAmI
	if _, err := cli.Do(wCtx, http.MethodGet, "/v2/auth/whoami", nil, &who); err != nil {
		res.Error = err.Error()
		return res
	}
	h.recordGoodURL(bestURL)
	res.Reachable = true
	res.ActiveURL = bestURL
	if who.DisplayName != cfg.DisplayName || who.Role != cfg.Role || who.ServerName != cfg.ServerName {
		if updated, uerr := h.updateServerClient(func(c *ServerClientConfig) {
			if c.Token != cfg.Token {
				return
			}
			c.DisplayName, c.Role, c.ServerName = who.DisplayName, who.Role, who.ServerName
			c.LastGoodURL = bestURL
		}); uerr == nil {
			res.DisplayName, res.Role, res.ServerName = updated.DisplayName, updated.Role, updated.ServerName
		}
	}
	return res
}

// SetAlternateURLs updates the backup / Tailscale URLs for this device and
// refreshes the background WebSocket link so failover takes effect immediately.
func (h *TeamDevice) SetAlternateURLs(rawList []string) (ServerClientConfig, error) {
	cfg := h.loadServerClient()
	alts, err := NormalizeAlternateURLs(rawList, cfg.URL)
	if err != nil {
		return cfg, err
	}
	saved, err := h.updateServerClient(func(c *ServerClientConfig) {
		c.AlternateURLs = alts
		if c.LastGoodURL != "" && c.LastGoodURL != c.URL {
			keep := false
			for _, a := range alts {
				if a == c.LastGoodURL {
					keep = true
					break
				}
			}
			if !keep {
				c.LastGoodURL = c.URL
			}
		}
	})
	if err != nil {
		return saved, err
	}
	if saved.Connected() {
		h.connectProjects(saved)
	}
	return saved, nil
}

// ServerStatus reports the stored connection and checks it against the server.
func (h *TeamDevice) ServerStatus(ctx context.Context) (ServerStatusResponse, error) {
	return h.ProbeReachability(ctx), nil
}

// ServerJoin redeems an invite code, or signs in with a handle and a password
// when no code is given, and stores the device token.
func (h *TeamDevice) ServerJoin(ctx context.Context, req ServerJoinRequest) (ServerStatusResponse, error) {
	base, err := NormalizeServerURL(req.URL)
	if err != nil {
		return ServerStatusResponse{}, err
	}
	alts, err := NormalizeAlternateURLs(req.AlternateURLs, base)
	if err != nil {
		return ServerStatusResponse{}, err
	}
	code := strings.TrimSpace(req.Code)
	handle := strings.TrimSpace(req.Handle)
	if code == "" && (handle == "" || req.Password == "") {
		return ServerStatusResponse{}, ErrInvalidArg("an invite code, or a handle and its password, is required")
	}
	cfg := h.loadServerClient()
	pinFP := strings.TrimSpace(req.TLSFingerprint)
	deviceID := strings.TrimSpace(cfg.DeviceID)
	if deviceID == "" {
		deviceID = NewDeviceID()
	}
	deviceName := strings.TrimSpace(req.DeviceName)
	if deviceName == "" {
		deviceName = strings.TrimSpace(cfg.DeviceName)
	}
	if deviceName == "" {
		deviceName = defaultDeviceName()
	}

	var pp *passport.Passport
	if strings.TrimSpace(h.dataDir) != "" {
		pp, _ = passport.BindDevice(h.dataDir, deviceID, deviceName)
	}
	rawReqDisplay := strings.TrimSpace(req.DisplayName)
	displayName := rawReqDisplay
	if displayName == "" && pp != nil && strings.TrimSpace(pp.DisplayName) != "" {
		displayName = strings.TrimSpace(pp.DisplayName)
	}
	if displayName == "" {
		displayName = defaultDisplayName()
	}
	if handle == "" && code != "" && pp != nil && strings.TrimSpace(pp.PreferredHandle) != "" {
		if rawReqDisplay == "" || (pp.Onboarded && strings.EqualFold(rawReqDisplay, strings.TrimSpace(pp.DisplayName))) {
			handle = strings.TrimSpace(pp.PreferredHandle)
		}
	}

	// If primary URL is unreachable and alternate/Tailscale URLs were supplied,
	// pick the first reachable candidate for the join handshake while keeping
	// base as the stored primary URL and alts as AlternateURLs.
	joinURL := base
	var learnedTS []string
	var probedInfo ServerInfo
	if len(alts) > 0 {
		allJoin := append([]string{base}, alts...)
		if best, _, ok := probeCandidateEndpointsPinned(ctx, allJoin, "", pinFP, 1800*time.Millisecond); ok && best != "" {
			joinURL = best
		}
	}
	if pr, info := ProbeServerEndpointPinned(ctx, joinURL, "", pinFP, 1500*time.Millisecond); pr.Reachable {
		probedInfo = info
		learnedTS = info.TailscaleURLs
	}

	samePrimaryServer := cfg.Connected() && code != "" && probedInfo.ServerID != "" && probedInfo.ServerID == cfg.ServerID
	if cfg.Connected() && !req.AsPeer && !samePrimaryServer {
		return ServerStatusResponse{}, ErrInvalidArg("already connected to " + cfg.URL + " (run `agent-lite server leave` first, or join LAN project with as_peer=true)")
	}

	bearerForRedeem := ""
	if samePrimaryServer {
		bearerForRedeem = cfg.Token
	} else if peer, ok := cfg.PeerByServerID(probedInfo.ServerID); ok && code != "" {
		bearerForRedeem = peer.Token
	}
	cli, err := NewPinnedHTTPClient(joinURL, bearerForRedeem, pinFP)
	if err != nil {
		return ServerStatusResponse{}, err
	}
	defer cli.Close()
	var res ServerRedeemResponse
	enter := func() error {
		if code == "" {
			_, err := cli.Do(ctx, http.MethodPost, "/v2/auth/login", ServerLoginRequest{
				Handle:     handle,
				Password:   req.Password,
				DeviceID:   deviceID,
				DeviceName: deviceName,
				Platform:   runtime.GOOS,
				AppVersion: AppVersion,
			}, &res)
			return err
		}
		redeemReq := ServerRedeemRequest{
			Code:        code,
			DisplayName: displayName,
			Handle:      handle,
			DeviceID:    deviceID,
			DeviceName:  deviceName,
			Platform:    runtime.GOOS,
			AppVersion:  AppVersion,
			Password:    req.Password,
		}
		if pp != nil {
			if pp.DeviceID != deviceID && strings.TrimSpace(h.dataDir) != "" {
				if rebound, berr := passport.BindDevice(h.dataDir, deviceID, deviceName); berr == nil {
					pp = rebound
				}
			}
			redeemReq.PersonID = pp.PersonID
			redeemReq.DevicePubKey = pp.DevicePub
			redeemReq.DeviceCert = pp.DeviceCert
			if strings.TrimSpace(probedInfo.ChallengeNonce) != "" {
				sigFP := ""
				if strings.HasPrefix(joinURL, "https://") {
					sigFP, _ = passport.NormalizeFingerprint(pinFP)
				}
				if sig, serr := pp.SignChallenge(probedInfo.ChallengeNonce, probedInfo.ServerID, sigFP, passport.PurposeRedeem); serr == nil {
					redeemReq.ChallengeNonce = probedInfo.ChallengeNonce
					redeemReq.ChallengeSig = sig
				}
			}
		}
		_, err := cli.Do(ctx, http.MethodPost, "/v2/auth/redeem", redeemReq, &res)
		return err
	}
	err = enter()
	var ae *APIError
	if errors.As(err, &ae) && ae.Code == CodeInvalidArg && strings.Contains(ae.Message, "another user of this server") {
		// Somebody else used this computer before. Their device stays theirs;
		// this account gets a device of its own.
		deviceID = NewDeviceID()
		err = enter()
	}
	if err != nil {
		return ServerStatusResponse{}, err
	}
	if strings.TrimSpace(res.Token) == "" {
		return ServerStatusResponse{}, ErrInternal("the server returned no token")
	}
	effPin := pinFP
	if effPin == "" && strings.HasPrefix(base, "https://") {
		effPin = res.TLSFingerprint
	}
	mergedAlts, _ := NormalizeAlternateURLs(append(append([]string{}, alts...), learnedTS...), base)
	if req.AsPeer {
		saved, uerr := h.updateServerClient(func(c *ServerClientConfig) {
			if c.DeviceID == "" {
				c.DeviceID = res.DeviceID
			}
			if c.DeviceName == "" {
				c.DeviceName = deviceName
			}
			c.UpsertPeer(PeerHostConn{
				ServerID:       res.ServerID,
				ServerName:     res.ServerName,
				URL:            base,
				AlternateURLs:  mergedAlts,
				LastGoodURL:    joinURL,
				TLSFingerprint: effPin,
				Token:          res.Token,
				UID:            res.UID,
				PersonID:       res.PersonID,
				Handle:         res.Handle,
				DisplayName:    res.DisplayName,
				Role:           res.Role,
				LANOnly:        probedInfo.LANOnly,
			})
		})
		if uerr != nil {
			return ServerStatusResponse{}, uerr
		}
		if saved.Connected() {
			return h.ProbeReachability(ctx), nil
		}
		return ServerStatusResponse{
			Connected:   true,
			Reachable:   true,
			URL:         base,
			ActiveURL:   joinURL,
			ServerID:    res.ServerID,
			ServerName:  res.ServerName,
			UID:         res.UID,
			Handle:      res.Handle,
			DisplayName: res.DisplayName,
			Role:        res.Role,
			DeviceID:    res.DeviceID,
		}, nil
	}
	saved, err := h.updateServerClient(func(c *ServerClientConfig) {
		applyRedeem(c, base, deviceName, res)
		c.TLSFingerprint = effPin
		c.PersonID = res.PersonID
		c.AlternateURLs = mergedAlts
		c.LastGoodURL = joinURL
	})
	if err != nil {
		return ServerStatusResponse{}, err
	}
	h.connectProjects(saved)
	out := statusFromServerClient(saved)
	out.Reachable = true
	out.ActiveURL = joinURL
	return out, nil
}

func applyRedeem(c *ServerClientConfig, baseURL, deviceName string, res ServerRedeemResponse) {
	c.DeviceID = res.DeviceID
	c.DeviceName = deviceName
	c.URL = baseURL
	c.Token = res.Token
	c.UID = res.UID
	c.Handle = res.Handle
	c.DisplayName = res.DisplayName
	c.Role = res.Role
	c.ServerID = res.ServerID
	c.ServerName = res.ServerName
}

// ServerLeave revokes this device's token on the server (best effort) and
// forgets the connection. The device ID and the host preferences are kept.
// Team Project replicas stay on disk as read-only caches unless
// deleteReplicas is set.
func (h *TeamDevice) ServerLeave(ctx context.Context, deleteReplicas bool) (ServerStatusResponse, error) {
	cfg := h.loadServerClient()
	if !cfg.Connected() {
		return ServerStatusResponse{}, errNoTeamServer()
	}
	h.disconnectProjects(deleteReplicas)
	if fn := h.deviceHooks().OnThreads; fn != nil {
		fn(nil) // the threads stay on the server; this device cannot reach them
	}
	if cli, err := h.teamClient(cfg); err == nil {
		revokeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, _ = cli.Do(revokeCtx, http.MethodDelete, "/v2/auth/devices/"+url.PathEscape(cfg.DeviceID), nil, nil)
		cancel()
		_ = cli.Close()
	}
	if _, err := h.updateServerClient(func(c *ServerClientConfig) {
		c.URL, c.Token, c.UID, c.Handle, c.DisplayName, c.Role, c.ServerID, c.ServerName = "", "", "", "", "", "", "", ""
		c.AlternateURLs, c.LastGoodURL = nil, ""
	}); err != nil {
		return ServerStatusResponse{}, err
	}
	return ServerStatusResponse{}, nil
}

func (h *TeamDevice) ServerCreateInvite(ctx context.Context, req ServerInviteRequest) (ServerInvite, error) {
	cfg := h.loadServerClient()
	cli, err := h.teamClient(cfg)
	if err != nil {
		return ServerInvite{}, err
	}
	defer cli.Close()
	var inv ServerInvite
	if _, err := cli.Do(ctx, http.MethodPost, "/v2/auth/invites", req, &inv); err != nil {
		return ServerInvite{}, err
	}
	if inv.Code != "" {
		// The command a teammate runs, with the address this device uses.
		inv.JoinCommand = "agent-lite server join " + cfg.URL + " --code " + inv.Code
	}
	return inv, nil
}

// ServerCreateDeviceInvite asks the connected server for a short-lived code
// that adds another device to this device's own user. It is not part of
// TeamBackend: the desktop app calls it directly.
func (h *TeamDevice) ServerCreateDeviceInvite(ctx context.Context) (ServerInvite, error) {
	cfg := h.loadServerClient()
	cli, err := h.teamClient(cfg)
	if err != nil {
		return ServerInvite{}, err
	}
	defer cli.Close()
	var inv ServerInvite
	if _, err := cli.Do(ctx, http.MethodPost, "/v2/auth/device-invites", nil, &inv); err != nil {
		return ServerInvite{}, err
	}
	if inv.Code != "" {
		inv.JoinCommand = "agent-lite server join " + cfg.URL + " --code " + inv.Code
	}
	return inv, nil
}

func (h *TeamDevice) ServerListUsers(ctx context.Context) ([]ServerUser, error) {
	cli, err := h.teamClient(h.loadServerClient())
	if err != nil {
		return nil, err
	}
	defer cli.Close()
	users := []ServerUser{}
	if _, err := cli.Do(ctx, http.MethodGet, "/v2/users", nil, &users); err != nil {
		return nil, err
	}
	return users, nil
}

// teamCall sends one request to the connected server.
func (h *TeamDevice) teamCall(ctx context.Context, method, path string, body, out any) error {
	cli, err := h.teamClient(h.loadServerClient())
	if err != nil {
		return err
	}
	defer cli.Close()
	_, err = cli.Do(ctx, method, path, body, out)
	return err
}

// ServerCreateUser creates an account on the connected server (admin only).
func (h *TeamDevice) ServerCreateUser(ctx context.Context, req ServerUserCreateRequest) (ServerUserCreateResponse, error) {
	var res ServerUserCreateResponse
	if err := h.teamCall(ctx, http.MethodPost, "/v2/users", req, &res); err != nil {
		return ServerUserCreateResponse{}, err
	}
	if res.Invite != nil && res.Invite.Code != "" {
		res.Invite.JoinCommand = "agent-lite server join " + h.loadServerClient().URL + " --code " + res.Invite.Code
	}
	return res, nil
}

// ServerUpdateUser changes the name, role or status of a user, given as a
// uid or an @handle.
func (h *TeamDevice) ServerUpdateUser(ctx context.Context, user string, patch ServerUserPatch) (ServerUser, error) {
	user = strings.TrimSpace(user)
	if user == "" {
		return ServerUser{}, ErrInvalidArg("user is required")
	}
	var res ServerUser
	err := h.teamCall(ctx, http.MethodPatch, "/v2/users/"+url.PathEscape(user), patch, &res)
	return res, err
}

// ServerSetPassword changes this user's own password or, for an admin,
// resets another user's.
func (h *TeamDevice) ServerSetPassword(ctx context.Context, req ServerPasswordRequest) (ServerUser, error) {
	var res ServerUser
	err := h.teamCall(ctx, http.MethodPost, "/v2/auth/password", req, &res)
	return res, err
}

// PlainRemoteURL reports whether a password typed for this server address
// would cross the network unencrypted.
func PlainRemoteURL(raw string) bool {
	base, err := NormalizeServerURL(raw)
	if err != nil {
		return false
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	return !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback())
}

func (h *TeamDevice) ServerListDevices(ctx context.Context) ([]ServerDevice, error) {
	cli, err := h.teamClient(h.loadServerClient())
	if err != nil {
		return nil, err
	}
	defer cli.Close()
	devices := []ServerDevice{}
	// all=1 is honoured for admins; everyone else gets their own devices.
	if _, err := cli.Do(ctx, http.MethodGet, "/v2/devices?all=1", nil, &devices); err != nil {
		return nil, err
	}
	return devices, nil
}

func (h *TeamDevice) ServerRevokeDevice(ctx context.Context, deviceID string) (DeleteResponse, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return DeleteResponse{}, ErrInvalidArg("device id is required")
	}
	cli, err := h.teamClient(h.loadServerClient())
	if err != nil {
		return DeleteResponse{}, err
	}
	defer cli.Close()
	var res DeleteResponse
	if _, err := cli.Do(ctx, http.MethodDelete, "/v2/auth/devices/"+url.PathEscape(deviceID), nil, &res); err != nil {
		return DeleteResponse{}, err
	}
	return res, nil
}

// ---------- Hosted team server ----------

func errHostUnsupported() *APIError {
	return ErrUnsupportedHeadless("this process cannot host a team server: run `agent-lite serve`, or host it from the desktop app")
}

// hostPrefsWithDefaults fills the defaults a hosted server starts with.
func (h *TeamDevice) hostPrefsWithDefaults(p ServerHostPrefs) ServerHostPrefs {
	if strings.TrimSpace(p.Listen) == "" {
		p.Listen = DefaultServerListen
	}
	if strings.TrimSpace(p.DataDir) == "" {
		p.DataDir = filepath.Join(h.dataDir, "team-server")
	}
	if strings.TrimSpace(p.Name) == "" {
		p.Name = DefaultServerName
	}
	if strings.TrimSpace(p.IdleUnload) == "" {
		p.IdleUnload = DefaultServerIdleUnload
	}
	return p
}

func (h *TeamDevice) hostStatusFrom(prefs ServerHostPrefs) HostServerStatusResponse {
	prefs = h.hostPrefsWithDefaults(prefs)
	var st HostServerStatusResponse
	if h.host != nil {
		st = h.host.HostStatus()
		st.Supported = true
	}
	st.Enabled = prefs.Enabled
	if !st.Running {
		st.Listen = prefs.Listen
		st.DataDir = prefs.DataDir
		st.Name = prefs.Name
		st.ServerShell = prefs.ServerShell
		st.IdleUnload = prefs.IdleUnload
	}
	return st
}

func (h *TeamDevice) HostServerStatus(ctx context.Context) (HostServerStatusResponse, error) {
	return h.hostStatusFrom(h.loadServerClient().Host), nil
}

func (h *TeamDevice) HostServerStart(ctx context.Context, req HostServerStartRequest) (HostServerStatusResponse, error) {
	if h.host == nil {
		return HostServerStatusResponse{}, errHostUnsupported()
	}
	if d := strings.TrimSpace(req.IdleUnload); d != "" {
		if _, err := time.ParseDuration(d); err != nil {
			return HostServerStatusResponse{}, ErrInvalidArg("idle_unload must be a duration such as 30m")
		}
	}
	// The request overrides the stored preferences and becomes the new ones.
	saved, err := h.updateServerClient(func(c *ServerClientConfig) {
		if v := strings.TrimSpace(req.Listen); v != "" {
			c.Host.Listen = v
		}
		if v := strings.TrimSpace(req.DataDir); v != "" {
			c.Host.DataDir = v
		}
		if v := strings.TrimSpace(req.Name); v != "" {
			c.Host.Name = v
		}
		if req.ServerShell != nil {
			c.Host.ServerShell = *req.ServerShell
		}
		if v := strings.TrimSpace(req.IdleUnload); v != "" {
			c.Host.IdleUnload = v
		}
		c.Host.Enabled = true
	})
	if err != nil {
		return HostServerStatusResponse{}, err
	}
	prefs := h.hostPrefsWithDefaults(saved.Host)
	shell := prefs.ServerShell
	st, err := h.host.HostStart(HostServerStartRequest{
		Listen:      prefs.Listen,
		DataDir:     prefs.DataDir,
		Name:        prefs.Name,
		ServerShell: &shell,
		IdleUnload:  prefs.IdleUnload,
	})
	if err != nil {
		var ae *APIError
		if errors.As(err, &ae) {
			return HostServerStatusResponse{}, err
		}
		return HostServerStatusResponse{}, ErrInternal("start team server: " + err.Error())
	}
	if req.JoinAsAdmin {
		if err := h.joinHostedServer(st, req); err != nil {
			return HostServerStatusResponse{}, err
		}
	}
	return h.hostStatusFrom(saved.Host), nil
}

// joinHostedServer connects this device to the server it hosts, as an admin,
// without a bootstrap code. A device already connected to that same server
// is left alone; one connected elsewhere is refused.
func (h *TeamDevice) joinHostedServer(st HostServerStatusResponse, req HostServerStartRequest) error {
	cfg := h.loadServerClient()
	if cfg.Connected() {
		if cfg.ServerID != "" && cfg.ServerID == st.ServerID {
			return nil
		}
		return ErrInvalidArg("already connected to " + cfg.URL + " (run `agent-lite server leave` first)")
	}
	if strings.TrimSpace(st.LocalURL) == "" {
		return ErrInternal("the hosted server reported no address")
	}
	deviceID := strings.TrimSpace(cfg.DeviceID)
	if deviceID == "" {
		deviceID = NewDeviceID()
	}
	deviceName := strings.TrimSpace(cfg.DeviceName)
	if deviceName == "" {
		deviceName = defaultDeviceName()
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = defaultDisplayName()
	}
	res, err := h.host.HostJoinLocal(displayName, strings.TrimSpace(req.Handle), deviceID, deviceName, AppVersion)
	if err != nil {
		var ae *APIError
		if errors.As(err, &ae) {
			return err
		}
		return ErrInternal("join hosted server: " + err.Error())
	}
	saved, err := h.updateServerClient(func(c *ServerClientConfig) {
		applyRedeem(c, st.LocalURL, deviceName, res)
	})
	if err == nil {
		h.connectProjects(saved)
	}
	return err
}

func (h *TeamDevice) HostServerStop(ctx context.Context) (HostServerStatusResponse, error) {
	if h.host == nil {
		return HostServerStatusResponse{}, errHostUnsupported()
	}
	if _, err := h.host.HostStop(); err != nil {
		return HostServerStatusResponse{}, ErrInternal("stop team server: " + err.Error())
	}
	saved, err := h.updateServerClient(func(c *ServerClientConfig) {
		c.Host.Enabled = false
	})
	if err != nil {
		return HostServerStatusResponse{}, err
	}
	return h.hostStatusFrom(saved.Host), nil
}

func defaultDeviceName() string {
	if name, err := os.Hostname(); err == nil && strings.TrimSpace(name) != "" {
		return strings.TrimSuffix(strings.TrimSpace(name), ".local")
	}
	return runtime.GOOS + " device"
}

func defaultDisplayName() string {
	if u, err := user.Current(); err == nil {
		if n := strings.TrimSpace(u.Name); n != "" {
			return n
		}
		if n := strings.TrimSpace(u.Username); n != "" {
			return n
		}
	}
	return "User"
}
