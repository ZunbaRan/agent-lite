package serve

import (
	"strings"
	"sync"
	"time"

	"agentlite/internal/control"
)

// Host runs at most one Server inside a longer-lived process and implements
// control.TeamHost, the seam through which the desktop app (Settings → Team)
// and /v1/server/host/* start and stop it. The zero value is not usable;
// call NewHost.
type Host struct {
	base Options // FakeAgent and Logf carried into every server it starts

	mu  sync.Mutex
	srv *Server
	// The passport of this machine (SetLocalIdentity), for HostJoinLocal.
	personID  string
	devicePub string
}

var _ control.TeamHost = (*Host)(nil)

// NewHost returns a Host. Of base, only FakeAgent and Logf are used; the
// rest comes with each HostStart request.
func NewHost(base Options) *Host {
	return &Host{base: Options{FakeAgent: base.FakeAgent, Logf: base.Logf}}
}

// Server returns the running server, or nil.
func (h *Host) Server() *Server {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.srv
}

// HostStatus describes the hosted server, or reports that none is running.
func (h *Host) HostStatus() control.HostServerStatusResponse {
	h.mu.Lock()
	srv := h.srv
	h.mu.Unlock()
	if srv == nil {
		return control.HostServerStatusResponse{Supported: true}
	}
	return srv.StatusSnapshot()
}

// HostStart starts a server with the request's settings. With one already
// running it returns that server's status when the settings match and
// refuses otherwise: stop it first.
func (h *Host) HostStart(req control.HostServerStartRequest) (control.HostServerStatusResponse, error) {
	opts := h.base
	opts.Listen = strings.TrimSpace(req.Listen)
	opts.DataDir = strings.TrimSpace(req.DataDir)
	opts.Name = strings.TrimSpace(req.Name)
	if req.ServerShell != nil {
		opts.ServerShell = *req.ServerShell
	}
	if d := strings.TrimSpace(req.IdleUnload); d != "" {
		if d == "never" || d == "off" {
			opts.IdleUnload = -1
		} else {
			parsed, err := time.ParseDuration(d)
			if err != nil {
				return control.HostServerStatusResponse{}, control.ErrInvalidArg("idle_unload must be a duration such as 30m")
			}
			opts.IdleUnload = parsed
		}
	}
	opts.LANOnly = req.LANOnly
	opts.AllowedProjects = append([]string(nil), req.AllowedProjects...)
	if opts.LANOnly {
		opts.ServerShell = false // New does the same
	}
	if opts.DataDir == "" {
		return control.HostServerStatusResponse{}, control.ErrInvalidArg("data_dir is required")
	}
	if opts.Listen == "" {
		opts.Listen = control.DefaultServerListen
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.srv != nil {
		cur := h.srv.opts
		if cur.Listen == opts.Listen && cur.DataDir == opts.DataDir && cur.ServerShell == opts.ServerShell && cur.LANOnly == opts.LANOnly {
			// The projects it shares can change while it runs. A request
			// that names none leaves them as they are.
			if len(req.AllowedProjects) > 0 {
				h.srv.SetAllowedProjects(req.AllowedProjects)
			}
			return h.srv.StatusSnapshot(), nil
		}
		return control.HostServerStatusResponse{}, control.ErrBusy("a team server is already running here; stop it before changing its settings")
	}
	srv, err := New(opts)
	if err != nil {
		return control.HostServerStatusResponse{}, control.ErrInternal(err.Error())
	}
	if err := srv.Start(); err != nil {
		_ = srv.Stop()
		return control.HostServerStatusResponse{}, control.ErrInternal(err.Error())
	}
	srv.SetLocalIdentity(h.personID, h.devicePub)
	h.srv = srv
	return srv.StatusSnapshot(), nil
}

// SetLocalIdentity gives the host the passport of this machine: its PersonID
// and its device key (base64). HostJoinLocal then finds the admin account by
// person, not only by device or handle, and records the key. Call it before
// HostJoinLocal; it also reaches a server that is running already.
func (h *Host) SetLocalIdentity(personID, devicePubKey string) {
	h.mu.Lock()
	h.personID, h.devicePub = strings.TrimSpace(personID), strings.TrimSpace(devicePubKey)
	srv := h.srv
	h.mu.Unlock()
	if srv != nil {
		srv.SetLocalIdentity(personID, devicePubKey)
	}
}

// HostAllowProjects replaces the Team Projects the running server shares
// (Server.SetAllowedProjects). An empty list lifts the limit.
func (h *Host) HostAllowProjects(ids []string) (control.HostServerStatusResponse, error) {
	h.mu.Lock()
	srv := h.srv
	h.mu.Unlock()
	if srv == nil {
		return control.HostServerStatusResponse{}, control.ErrInvalidArg("no team server is running here")
	}
	srv.SetAllowedProjects(ids)
	return srv.StatusSnapshot(), nil
}

// HostStop stops the hosted server. Stopping when none runs is not an error.
func (h *Host) HostStop() (control.HostServerStatusResponse, error) {
	h.mu.Lock()
	srv := h.srv
	h.srv = nil
	h.mu.Unlock()
	if srv == nil {
		return control.HostServerStatusResponse{Supported: true}, nil
	}
	err := srv.Stop()
	return control.HostServerStatusResponse{Supported: true}, err
}

// HostJoinLocal registers this machine as an admin device of the hosted
// server (see Server.EnsureLocalAdminDevice).
func (h *Host) HostJoinLocal(displayName, handle, deviceID, deviceName, appVersion string) (control.ServerRedeemResponse, error) {
	h.mu.Lock()
	srv := h.srv
	h.mu.Unlock()
	if srv == nil {
		return control.ServerRedeemResponse{}, control.ErrInvalidArg("no team server is running here")
	}
	return srv.EnsureLocalAdminDevice(displayName, handle, deviceID, deviceName, appVersion)
}
