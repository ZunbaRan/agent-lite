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

// ServerClientConfig is the content of server_client.json.
type ServerClientConfig struct {
	// DeviceID identifies this device to every server it joins. It is made
	// once and kept when the device leaves a server.
	DeviceID   string `json:"device_id,omitempty"`
	DeviceName string `json:"device_name,omitempty"`

	URL         string `json:"server_url,omitempty"`
	Token       string `json:"server_token,omitempty"`
	UID         string `json:"server_uid,omitempty"`
	Handle      string `json:"server_handle,omitempty"`
	DisplayName string `json:"server_display_name,omitempty"`
	Role        string `json:"server_role,omitempty"`
	ServerID    string `json:"server_id,omitempty"`
	ServerName  string `json:"server_name,omitempty"`

	Host ServerHostPrefs `json:"host"`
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

	hooks    DeviceHooks
	executor *exec.LocalExecutor // created by Executor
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

func (h *TeamDevice) teamClient(cfg ServerClientConfig) (*Client, error) {
	if !cfg.Connected() {
		return nil, errNoTeamServer()
	}
	return NewHTTPClientWithToken(cfg.URL, cfg.Token)
}

func statusFromServerClient(cfg ServerClientConfig) ServerStatusResponse {
	if !cfg.Connected() {
		return ServerStatusResponse{}
	}
	return ServerStatusResponse{
		Connected:   true,
		URL:         cfg.URL,
		ServerID:    cfg.ServerID,
		ServerName:  cfg.ServerName,
		UID:         cfg.UID,
		Handle:      cfg.Handle,
		DisplayName: cfg.DisplayName,
		Role:        cfg.Role,
		DeviceID:    cfg.DeviceID,
	}
}

// ServerStatus reports the stored connection and checks it against the server.
func (h *TeamDevice) ServerStatus(ctx context.Context) (ServerStatusResponse, error) {
	cfg := h.loadServerClient()
	res := statusFromServerClient(cfg)
	if !res.Connected {
		return res, nil
	}
	cli, err := h.teamClient(cfg)
	if err != nil {
		res.Error = err.Error()
		return res, nil
	}
	defer cli.Close()
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var who ServerWhoAmI
	if _, err := cli.Do(checkCtx, http.MethodGet, "/v2/auth/whoami", nil, &who); err != nil {
		res.Error = err.Error()
		return res, nil
	}
	res.Reachable = true
	// The server is the authority on what can change after joining.
	if who.DisplayName != cfg.DisplayName || who.Role != cfg.Role || who.ServerName != cfg.ServerName {
		if updated, uerr := h.updateServerClient(func(c *ServerClientConfig) {
			if c.Token != cfg.Token {
				return
			}
			c.DisplayName, c.Role, c.ServerName = who.DisplayName, who.Role, who.ServerName
		}); uerr == nil {
			fresh := statusFromServerClient(updated)
			fresh.Reachable = true
			return fresh, nil
		}
	}
	return res, nil
}

// ServerJoin redeems an invite code, or signs in with a handle and a password
// when no code is given, and stores the device token.
func (h *TeamDevice) ServerJoin(ctx context.Context, req ServerJoinRequest) (ServerStatusResponse, error) {
	base, err := NormalizeServerURL(req.URL)
	if err != nil {
		return ServerStatusResponse{}, err
	}
	code := strings.TrimSpace(req.Code)
	handle := strings.TrimSpace(req.Handle)
	if code == "" && (handle == "" || req.Password == "") {
		return ServerStatusResponse{}, ErrInvalidArg("an invite code, or a handle and its password, is required")
	}
	cfg := h.loadServerClient()
	if cfg.Connected() {
		return ServerStatusResponse{}, ErrInvalidArg("already connected to " + cfg.URL + " (run `agent-lite server leave` first)")
	}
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
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = defaultDisplayName()
	}

	cli, err := NewHTTPClientWithToken(base, "")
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
		_, err := cli.Do(ctx, http.MethodPost, "/v2/auth/redeem", ServerRedeemRequest{
			Code:        code,
			DisplayName: displayName,
			Handle:      handle,
			DeviceID:    deviceID,
			DeviceName:  deviceName,
			Platform:    runtime.GOOS,
			AppVersion:  AppVersion,
			Password:    req.Password,
		}, &res)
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
	saved, err := h.updateServerClient(func(c *ServerClientConfig) {
		applyRedeem(c, base, deviceName, res)
	})
	if err != nil {
		return ServerStatusResponse{}, err
	}
	h.connectProjects(saved)
	out := statusFromServerClient(saved)
	out.Reachable = true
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
