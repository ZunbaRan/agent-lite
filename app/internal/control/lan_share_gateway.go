package control

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentlite/internal/hybrid/link"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/langateway"
	"agentlite/internal/lanhub"
)

// PeerHostStatus reports the live connection and probe state of one joined
// secondary LAN or peer project host from server_client.json Peers[].
type PeerHostStatus struct {
	ServerID       string `json:"server_id"`
	ServerName     string `json:"server_name,omitempty"`
	URL            string `json:"url"`
	ActiveURL      string `json:"active_url,omitempty"`
	TLSFingerprint string `json:"tls_fingerprint,omitempty"`
	UID            string `json:"uid,omitempty"`
	Handle         string `json:"handle,omitempty"`
	DisplayName    string `json:"display_name,omitempty"`
	Role           string `json:"role,omitempty"`
	LANOnly        bool   `json:"lan_only,omitempty"`
	LinkConnected  bool   `json:"link_connected"`
	Reachable      bool   `json:"reachable"`
	LatencyMs      int64  `json:"latency_ms,omitempty"`
	Error          string `json:"error,omitempty"`
}

// LANGatewayStatusResponse reports the live state of this device's opt-in
// Magpie-style LAN Model API Relay (internal/langateway).
type LANGatewayStatusResponse struct {
	Running           bool             `json:"running"`
	Listen            string           `json:"listen,omitempty"`
	Port              int              `json:"port,omitempty"`
	Dialects          []string         `json:"dialects,omitempty"`
	LocalBaseURL      string           `json:"local_base_url,omitempty"`
	LANBaseURLs       []string         `json:"lan_base_urls,omitempty"`
	SecureLANBaseURLs []string         `json:"secure_lan_base_urls,omitempty"`
	TLSFingerprint    string           `json:"tls_fingerprint,omitempty"`
	Keys              []langateway.Key `json:"keys"`
}

type peerLinkEntry struct {
	peer PeerHostConn
	lnk  *link.Link
	stop context.CancelFunc
}

type deviceLANRuntime struct {
	mu        sync.Mutex
	peerLinks map[string]*peerLinkEntry // serverID -> client-only WS link
	gateway   *langateway.Gateway
	gwListen  string
}

var (
	devLANMu  sync.Mutex
	devLANMap = map[*TeamDevice]*deviceLANRuntime{}
)

func lanRuntimeFor(h *TeamDevice) *deviceLANRuntime {
	devLANMu.Lock()
	defer devLANMu.Unlock()
	rt := devLANMap[h]
	if rt == nil {
		rt = &deviceLANRuntime{peerLinks: map[string]*peerLinkEntry{}}
		devLANMap[h] = rt
	}
	return rt
}

func (p PeerHostConn) CandidateURLs() []string {
	var out []string
	seen := map[string]bool{}
	add := func(u string) {
		u = strings.TrimRight(strings.TrimSpace(u), "/")
		if u != "" && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	add(p.LastGoodURL)
	add(p.URL)
	for _, a := range p.AlternateURLs {
		add(a)
	}
	return out
}

// PeerClient builds a Pinned-TLS REST client for one secondary peer host.
func (h *TeamDevice) PeerClient(serverID string) (*Client, PeerHostConn, error) {
	if h == nil {
		return nil, PeerHostConn{}, ErrInvalidArg("team device unavailable")
	}
	cfg := h.loadServerClient()
	peer, ok := cfg.PeerByServerID(strings.TrimSpace(serverID))
	if !ok || strings.TrimSpace(peer.Token) == "" {
		return nil, PeerHostConn{}, ErrNotFound("peer host not connected: " + serverID)
	}
	active := peer.URL
	if strings.TrimSpace(peer.LastGoodURL) != "" {
		active = peer.LastGoodURL
	}
	rt := lanRuntimeFor(h)
	rt.mu.Lock()
	if ent := rt.peerLinks[peer.ServerID]; ent != nil && ent.lnk != nil && ent.lnk.Connected() {
		if u := strings.TrimSpace(ent.lnk.ActiveURL()); u != "" {
			active = u
		}
	}
	rt.mu.Unlock()
	cli, err := NewPinnedHTTPClientWithDialTimeout(active, peer.Token, peer.TLSFingerprint, 2500*time.Millisecond)
	if err != nil {
		return nil, peer, err
	}
	return cli, peer, nil
}

// SyncPeerLinks reconciles background WebSocket links for all secondary Peers[]
// stored in server_client.json.
//
// SECURITY INVARIANT: Peer links ALWAYS announce strictly Roles: [wire.RoleClient]
// and NEVER attach Executor OnCall/OnCancel handlers, so a coworker's LAN host
// can never trigger remote shell or file tool execution on a guest machine.
func (h *TeamDevice) SyncPeerLinks(
	onConnect func(serverID string),
	onChanged func(serverID string, c wire.Changed),
) {
	if h == nil {
		return
	}
	cfg := h.loadServerClient()
	rt := lanRuntimeFor(h)

	desired := map[string]PeerHostConn{}
	for _, p := range cfg.Peers {
		sid := strings.TrimSpace(p.ServerID)
		if sid == "" || strings.TrimSpace(p.Token) == "" || strings.TrimSpace(p.URL) == "" {
			continue
		}
		if cfg.Connected() && sid == cfg.ServerID {
			continue // primary link already covers this server
		}
		desired[sid] = p
	}

	var toStop []*peerLinkEntry
	var toStart []*peerLinkEntry

	rt.mu.Lock()
	for sid, ent := range rt.peerLinks {
		want, ok := desired[sid]
		if !ok || ent.peer.Token != want.Token || ent.peer.URL != want.URL || ent.peer.TLSFingerprint != want.TLSFingerprint {
			toStop = append(toStop, ent)
			delete(rt.peerLinks, sid)
		}
	}
	for sid, p := range desired {
		if _, exists := rt.peerLinks[sid]; exists {
			continue
		}
		pCopy := p
		baseCtx, stop := context.WithCancel(context.Background())
		lnk := link.New(link.Options{
			URL:            pCopy.URL,
			URLs:           pCopy.CandidateURLs(),
			TLSFingerprint: pCopy.TLSFingerprint,
			Token:          pCopy.Token,
			DeviceID:       cfg.DeviceID,
			AppVersion:     AppVersion,
			DeviceName:     cfg.DeviceName,
			Platform:       runtime.GOOS,
			// STRICT CLIENT-ONLY ROLE: never RoleExecutor on peer links!
			Roles: []string{wire.RoleClient},
			VerifyURL: func(vCtx context.Context, baseURL string) bool {
				pr, _ := ProbeServerEndpointPinned(vCtx, baseURL, pCopy.ServerID, pCopy.TLSFingerprint, 1500*time.Millisecond)
				return pr.Reachable
			},
			OnActiveURL: func(active string) {
				norm, err := NormalizeServerURL(active)
				if err != nil {
					return
				}
				_, _ = h.updateServerClient(func(c *ServerClientConfig) {
					for i := range c.Peers {
						if c.Peers[i].ServerID == pCopy.ServerID {
							c.Peers[i].LastGoodURL = norm
						}
					}
				})
			},
			OnConnect: func(wire.Welcome) {
				if onConnect != nil {
					ctx, cancel := context.WithTimeout(baseCtx, 90*time.Second)
					defer cancel()
					_ = ctx
					onConnect(pCopy.ServerID)
				}
			},
			OnChanged: func(c wire.Changed) {
				if onChanged != nil && baseCtx.Err() == nil {
					onChanged(pCopy.ServerID, c)
				}
			},
		})
		ent := &peerLinkEntry{peer: pCopy, lnk: lnk, stop: stop}
		rt.peerLinks[sid] = ent
		toStart = append(toStart, ent)
	}
	rt.mu.Unlock()

	for _, ent := range toStop {
		if ent.stop != nil {
			ent.stop()
		}
		if ent.lnk != nil {
			ent.lnk.Stop()
		}
	}
	for _, ent := range toStart {
		ent.lnk.Start()
	}
}

// StopPeerLinks stops all secondary peer WebSocket links.
func (h *TeamDevice) StopPeerLinks() {
	if h == nil {
		return
	}
	rt := lanRuntimeFor(h)
	rt.mu.Lock()
	entries := make([]*peerLinkEntry, 0, len(rt.peerLinks))
	for sid, ent := range rt.peerLinks {
		entries = append(entries, ent)
		delete(rt.peerLinks, sid)
	}
	rt.mu.Unlock()
	for _, ent := range entries {
		if ent.stop != nil {
			ent.stop()
		}
		if ent.lnk != nil {
			ent.lnk.Stop()
		}
	}
}

// PeerStatuses probes reachability across all stored secondary Peers[] concurrently.
func (h *TeamDevice) PeerStatuses(ctx context.Context) []PeerHostStatus {
	if h == nil {
		return nil
	}
	cfg := h.loadServerClient()
	if len(cfg.Peers) == 0 {
		return nil
	}
	rt := lanRuntimeFor(h)
	out := make([]PeerHostStatus, len(cfg.Peers))
	var wg sync.WaitGroup
	for i, p := range cfg.Peers {
		i, p := i, p
		rt.mu.Lock()
		ent := rt.peerLinks[p.ServerID]
		linkUp := ent != nil && ent.lnk != nil && ent.lnk.Connected()
		activeURL := p.URL
		if ent != nil && ent.lnk != nil && ent.lnk.ActiveURL() != "" {
			activeURL = ent.lnk.ActiveURL()
		} else if p.LastGoodURL != "" {
			activeURL = p.LastGoodURL
		}
		rt.mu.Unlock()

		out[i] = PeerHostStatus{
			ServerID:       p.ServerID,
			ServerName:     p.ServerName,
			URL:            p.URL,
			ActiveURL:      activeURL,
			TLSFingerprint: p.TLSFingerprint,
			UID:            p.UID,
			Handle:         p.Handle,
			DisplayName:    p.DisplayName,
			Role:           p.Role,
			LANOnly:        p.LANOnly,
			LinkConnected:  linkUp,
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			best, res, ok := probeCandidateEndpointsPinned(ctx, p.CandidateURLs(), p.ServerID, p.TLSFingerprint, 1500*time.Millisecond)
			if ok {
				out[i].Reachable = true
				out[i].ActiveURL = best
				for _, r := range res {
					if r.Active || r.URL == best {
						out[i].LatencyMs = r.LatencyMs
						break
					}
				}
			} else if len(res) > 0 {
				out[i].Error = res[0].Error
			}
		}()
	}
	wg.Wait()
	return out
}

// ServerLeavePeer revokes this device's token on a secondary peer host and
// removes it from Peers[].
func (h *TeamDevice) ServerLeavePeer(ctx context.Context, serverID string) error {
	if h == nil {
		return ErrInvalidArg("team device unavailable")
	}
	serverID = strings.TrimSpace(serverID)
	if serverID == "" {
		return ErrInvalidArg("server_id is required")
	}
	cfg := h.loadServerClient()
	if cli, _, err := h.PeerClient(serverID); err == nil {
		revCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, _ = cli.Do(revCtx, http.MethodDelete, "/v2/auth/devices/"+url.PathEscape(cfg.DeviceID), nil, nil)
		cancel()
		_ = cli.Close()
	}
	_, err := h.updateServerClient(func(c *ServerClientConfig) {
		c.RemovePeer(serverID)
	})
	return err
}

// JoinInviteURL parses an `agentlite://join?...` deep link (with pinned TLS
// fingerprint, code, project_id, and peer flag) and redeems it via ServerJoin.
func (h *TeamDevice) JoinInviteURL(ctx context.Context, rawInviteURL, displayName, handle string) (ServerStatusResponse, InviteLinkParams, error) {
	parsed, ok := ParseInviteLink(rawInviteURL)
	if !ok || strings.TrimSpace(parsed.URL) == "" {
		return ServerStatusResponse{}, InviteLinkParams{}, ErrInvalidArg("invalid agentlite://join invite link")
	}
	cfg := h.loadServerClient()
	asPeer := parsed.AsPeer
	if !asPeer && cfg.Connected() {
		// If already connected to a different primary server, join as a peer
		// rather than forcing the user to leave their Team Server!
		if pr, info := ProbeServerEndpointPinned(ctx, parsed.URL, "", parsed.TLSFingerprint, 1500*time.Millisecond); pr.Reachable {
			if info.ServerID != "" && info.ServerID != cfg.ServerID {
				asPeer = true
			}
		}
	}
	st, err := h.ServerJoin(ctx, ServerJoinRequest{
		URL:            parsed.URL,
		AlternateURLs:  parsed.AlternateURLs,
		Code:           parsed.Code,
		TLSFingerprint: parsed.TLSFingerprint,
		DisplayName:    displayName,
		Handle:         handle,
		AsPeer:         asPeer,
	})
	return st, parsed, err
}

// ---------- Magpie-Style LAN Model API Gateway ----------

func (h *TeamDevice) lanGatewayDir() string {
	if h == nil || strings.TrimSpace(h.dataDir) == "" {
		return ""
	}
	return filepath.Join(h.dataDir, "lan_gateway")
}

func lanGatewayEndpoints(boundAddr, tlsFP string) (port int, localBase string, lanBases, secureBases []string) {
	if strings.TrimSpace(boundAddr) == "" {
		return 0, "", nil, nil
	}
	_, portStr, err := net.SplitHostPort(boundAddr)
	if err != nil {
		return 0, "", nil, nil
	}
	port, _ = strconv.Atoi(portStr)
	if port <= 0 {
		return 0, "", nil, nil
	}
	localBase = "http://127.0.0.1:" + strconv.Itoa(port) + "/v1"
	for _, ip := range lanhub.DetectLANIPv4s() {
		httpBase := "http://" + net.JoinHostPort(ip, strconv.Itoa(port)) + "/v1"
		lanBases = append(lanBases, httpBase)
		if tlsFP != "" {
			secureBases = append(secureBases, "https://"+net.JoinHostPort(ip, strconv.Itoa(port))+"/v1")
		}
	}
	if len(lanBases) == 0 {
		lanBases = []string{localBase}
	}
	return port, localBase, lanBases, secureBases
}

// StartLANGateway starts (or updates upstreams on) the opt-in LAN Model API Relay.
func (h *TeamDevice) StartLANGateway(listen string, upstreams []langateway.Upstream, enableTLS bool) (LANGatewayStatusResponse, error) {
	dir := h.lanGatewayDir()
	if dir == "" {
		return LANGatewayStatusResponse{}, ErrInvalidArg("data directory is required for LAN gateway")
	}
	if strings.TrimSpace(listen) == "" {
		listen = langateway.DefaultListen
	}
	rt := lanRuntimeFor(h)
	rt.mu.Lock()
	defer rt.mu.Unlock()

	if rt.gateway != nil && rt.gwListen == listen {
		if err := rt.gateway.SetUpstreams(upstreams); err != nil {
			return LANGatewayStatusResponse{}, ErrInvalidArg(err.Error())
		}
		return statusFromGatewayLocked(rt.gateway), nil
	}
	if rt.gateway != nil {
		_ = rt.gateway.Stop()
		rt.gateway = nil
	}
	gw, err := langateway.New(langateway.Options{
		DataDir:   dir,
		Listen:    listen,
		Upstreams: upstreams,
		TLS:       enableTLS,
	})
	if err != nil {
		return LANGatewayStatusResponse{}, ErrInvalidArg(err.Error())
	}
	if err := gw.Start(); err != nil {
		_ = gw.Stop()
		return LANGatewayStatusResponse{}, ErrInternal(err.Error())
	}
	rt.gateway = gw
	rt.gwListen = listen
	return statusFromGatewayLocked(gw), nil
}

// StopLANGateway stops the running LAN Model API Relay while preserving stored keys.
func (h *TeamDevice) StopLANGateway() (LANGatewayStatusResponse, error) {
	if h == nil {
		return LANGatewayStatusResponse{}, nil
	}
	rt := lanRuntimeFor(h)
	rt.mu.Lock()
	gw := rt.gateway
	rt.gateway = nil
	rt.gwListen = ""
	rt.mu.Unlock()
	if gw != nil {
		_ = gw.Stop()
	}
	return h.LANGatewayStatus()
}

func statusFromGatewayLocked(gw *langateway.Gateway) LANGatewayStatusResponse {
	addr := gw.Addr()
	fp := gw.TLSFingerprint()
	port, localBase, lanBases, secureBases := lanGatewayEndpoints(addr, fp)
	keys := gw.Store().List()
	if keys == nil {
		keys = []langateway.Key{}
	}
	return LANGatewayStatusResponse{
		Running:           addr != "",
		Listen:            addr,
		Port:              port,
		Dialects:          gw.Dialects(),
		LocalBaseURL:      localBase,
		LANBaseURLs:       lanBases,
		SecureLANBaseURLs: secureBases,
		TLSFingerprint:    fp,
		Keys:              keys,
	}
}

// LANGatewayStatus returns the live relay status and stored Gateway Keys.
func (h *TeamDevice) LANGatewayStatus() (LANGatewayStatusResponse, error) {
	dir := h.lanGatewayDir()
	if dir == "" {
		return LANGatewayStatusResponse{Keys: []langateway.Key{}}, nil
	}
	rt := lanRuntimeFor(h)
	rt.mu.Lock()
	gw := rt.gateway
	rt.mu.Unlock()
	if gw != nil {
		return statusFromGatewayLocked(gw), nil
	}
	st, err := langateway.OpenStore(dir)
	if err != nil {
		return LANGatewayStatusResponse{Keys: []langateway.Key{}}, err
	}
	keys := st.List()
	if keys == nil {
		keys = []langateway.Key{}
	}
	return LANGatewayStatusResponse{Running: false, Keys: keys}, nil
}

func (h *TeamDevice) lanGatewayStore() (*langateway.Store, error) {
	dir := h.lanGatewayDir()
	if dir == "" {
		return nil, ErrInvalidArg("data directory is required")
	}
	rt := lanRuntimeFor(h)
	rt.mu.Lock()
	gw := rt.gateway
	rt.mu.Unlock()
	if gw != nil {
		return gw.Store(), nil
	}
	return langateway.OpenStore(dir)
}

// CreateLANGatewayKey creates a named `sk-al-lan-...` key with model filter & token quota.
func (h *TeamDevice) CreateLANGatewayKey(name string, allowedModels []string, maxTokens int64) (langateway.Key, string, error) {
	st, err := h.lanGatewayStore()
	if err != nil {
		return langateway.Key{}, "", err
	}
	return st.Create(name, allowedModels, maxTokens)
}

// RevokeLANGatewayKey toggles revocation on an existing Gateway Key.
func (h *TeamDevice) RevokeLANGatewayKey(id string, revoked bool) (langateway.Key, error) {
	st, err := h.lanGatewayStore()
	if err != nil {
		return langateway.Key{}, err
	}
	return st.Revoke(id, revoked)
}

// DeleteLANGatewayKey permanently removes a Gateway Key from the store.
func (h *TeamDevice) DeleteLANGatewayKey(id string) error {
	st, err := h.lanGatewayStore()
	if err != nil {
		return err
	}
	return st.Delete(id)
}
