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
		if cur.Listen == opts.Listen && cur.DataDir == opts.DataDir && cur.ServerShell == opts.ServerShell {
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
	h.srv = srv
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
