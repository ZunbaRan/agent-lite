package control

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"time"

	"agentlite/internal/exec"
	"agentlite/internal/hybrid/link"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// Team Projects on a device: TeamDevice owns the workspace's project.Team
// and the WebSocket link that tells it when to pull. Both exist only once a
// workspace is attached, and the link runs only while a server is connected.

// ProjectMemberRequest adds a member to a Team Project or changes a role.
type ProjectMemberRequest struct {
	User string `json:"user"` // user ID or @handle
	Role string `json:"role"` // "owner" | "editor" | "viewer"
}

// ProjectPinRequest sets or clears "keep for offline".
type ProjectPinRequest struct {
	Pinned bool `json:"pinned"`
}

// ProjectLeaveRequest removes a Team Project's replica from this device.
type ProjectLeaveRequest struct {
	Quit bool `json:"quit,omitempty"` // also give up the membership
}

// ProjectMembersResponse lists the members of a project.
type ProjectMembersResponse struct {
	Members []project.Member `json:"members"`
}

// AttachWorkspace gives the device the workspace its Team Projects live in.
// When a server is already connected it attaches to it and starts the link.
// It returns the workspace's registry, which serves local projects when no
// server is connected.
func (h *TeamDevice) AttachWorkspace(mem *memory.Store, hooks project.TeamHooks) *project.Team {
	if h == nil || mem == nil {
		return nil
	}
	team := project.NewTeam(mem, hooks)
	h.mu.Lock()
	h.projects = team
	h.mu.Unlock()
	if cfg := h.loadServerClient(); cfg.Connected() {
		h.connectProjects(cfg)
	}
	return team
}

// Projects returns the workspace's registry, or nil before AttachWorkspace.
func (h *TeamDevice) Projects() *project.Team {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.projects
}

// connectProjects attaches the workspace to the stored server and starts the
// link. The first sync happens when the link is welcomed.
func (h *TeamDevice) connectProjects(cfg ServerClientConfig) {
	team := h.Projects()
	if team == nil || !cfg.Connected() {
		return
	}
	h.stopLink()
	team.Connect(project.ServerConn{
		URL:            cfg.URL,
		ResolveURL:     func() string { return h.activeBaseURL(h.loadServerClient()) },
		TLSFingerprint: cfg.TLSFingerprint,
		Token:          cfg.Token, ServerID: cfg.ServerID, ServerName: cfg.ServerName,
		UID: cfg.UID, Handle: cfg.Handle, DisplayName: cfg.DisplayName,
	})
	// Stopping the link cancels a sync it started, so Stop never waits on
	// the network.
	base, stop := context.WithCancel(context.Background())
	executor := h.Executor()
	expectedServerID := cfg.ServerID
	pinFP := cfg.TLSFingerprint
	lnk := link.New(link.Options{
		URL: cfg.URL, URLs: cfg.CandidateURLs(), TLSFingerprint: pinFP, Token: cfg.Token, DeviceID: cfg.DeviceID,
		AppVersion: AppVersion, DeviceName: cfg.DeviceName, Platform: runtime.GOOS,
		Roles:    []string{wire.RoleClient, wire.RoleExecutor},
		ToolHash: exec.ToolHash(), L1Hash: CanonicalL1Hash(),
		VerifyURL: func(vCtx context.Context, baseURL string) bool {
			if expectedServerID == "" {
				return true
			}
			pr, _ := ProbeServerEndpointPinned(vCtx, baseURL, expectedServerID, pinFP, 1500*time.Millisecond)
			return pr.Reachable
		},
		OnActiveURL: func(active string) {
			h.recordGoodURL(active)
		},
		OnWelcome: executor.HandleWelcome,
		OnCall:    executor.HandleCall,
		OnCancel:  executor.HandleCancel,
		OnConnect: func(wire.Welcome) {
			ctx, cancel := context.WithTimeout(base, 2*time.Minute)
			defer cancel()
			h.syncThreads(ctx)
			_ = team.SyncAll(ctx)
			h.notifyIMChanged(expectedServerID, "", "", 0)
		},
		OnChanged: func(c wire.Changed) {
			ctx, cancel := context.WithTimeout(base, 2*time.Minute)
			defer cancel()
			if c.Kind == wire.KindThreads || c.Kind == wire.KindDevices {
				h.syncThreads(ctx)
				return
			}
			if c.Kind == wire.KindIM || c.Kind == wire.KindIMKnocks {
				h.notifyIMChanged(expectedServerID, c.Kind, c.ID, c.Seq)
				return
			}
			team.HandleChanged(ctx, c.Kind, c.ID, c.Seq)
		},
	})
	h.mu.Lock()
	h.lnk, h.lnkStop = lnk, stop
	h.mu.Unlock()
	lnk.Start()
}

func (h *TeamDevice) stopLink() {
	h.mu.Lock()
	lnk, stop := h.lnk, h.lnkStop
	h.lnk, h.lnkStop = nil, nil
	h.mu.Unlock()
	if stop != nil {
		stop()
	}
	if lnk != nil {
		lnk.Stop()
	}
}

// disconnectProjects stops the link and detaches the workspace.
func (h *TeamDevice) disconnectProjects(deleteReplicas bool) {
	h.stopLink()
	if team := h.Projects(); team != nil {
		team.Disconnect(deleteReplicas)
	}
}

// Close stops the device's link to its server. The connection stays stored.
func (h *TeamDevice) Close() {
	if h == nil {
		return
	}
	h.stopLink()
	h.StopPeerLinks()
	_, _ = h.StopLANGateway()
	h.mu.Lock()
	executor := h.executor
	h.mu.Unlock()
	if executor != nil {
		executor.Close()
	}
}

// LinkConnected reports whether the WebSocket link is up.
func (h *TeamDevice) LinkConnected() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	lnk := h.lnk
	h.mu.Unlock()
	return lnk != nil && lnk.Connected()
}

// ProjectAPIError maps the errors of package project to control errors.
func ProjectAPIError(err error) error {
	var ae *APIError
	var ce *project.ConflictError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ae):
		return err
	case errors.As(err, &ce), errors.Is(err, memory.ErrVersionConflict):
		return &APIError{Status: http.StatusConflict, Code: CodeVersionConflict, Message: err.Error()}
	case errors.Is(err, project.ErrVault):
		return ErrInvalidArg("保密项目的内容不能发布或分享到团队服务器: " + err.Error())
	case errors.Is(err, project.ErrOffline):
		return &APIError{Status: http.StatusServiceUnavailable, Code: CodeBusy, Message: err.Error()}
	case errors.Is(err, project.ErrUnauthorized):
		return ErrUnauthorized(err.Error())
	case errors.Is(err, project.ErrForbidden):
		return ErrForbidden(err.Error())
	case errors.Is(err, project.ErrGone):
		return ErrGone(err.Error())
	case errors.Is(err, project.ErrNotFound):
		return ErrNotFound(err.Error())
	case errors.Is(err, project.ErrInvalid), errors.Is(err, project.ErrLocalOnly):
		return ErrInvalidArg(err.Error())
	}
	return ErrInternal(err.Error())
}

// connectedTeam returns the registry when the primary server is connected.
func (h *TeamDevice) connectedTeam() (*project.Team, error) {
	team := h.Projects()
	if team == nil {
		return nil, ErrUnsupportedHeadless("team projects need a workspace")
	}
	if !team.Connected() {
		return nil, errNoTeamServer()
	}
	return team, nil
}

// anyConnectedTeam returns the registry when either the primary server or a
// secondary LAN peer host is connected.
func (h *TeamDevice) anyConnectedTeam() (*project.Team, error) {
	team := h.Projects()
	if team == nil {
		return nil, ErrUnsupportedHeadless("team projects need a workspace")
	}
	if !team.AnyConnected() {
		return nil, errNoTeamServer()
	}
	return team, nil
}

// ProjectInfo returns a project with its scope, role and members. It works
// for local projects too, connected or not.
func (h *TeamDevice) ProjectInfo(ctx context.Context, id string) (project.Info, error) {
	team := h.Projects()
	if team == nil {
		return project.Info{}, ErrUnsupportedHeadless("team projects need a workspace")
	}
	inf, err := team.All().Info(ctx, id)
	if err != nil {
		if errors.Is(err, project.ErrNotFound) || strings.Contains(err.Error(), "not found") {
			return project.Info{}, ErrNotFound(err.Error())
		}
		return project.Info{}, ProjectAPIError(err)
	}
	return inf, nil
}

// PublishProject publishes a local project to the connected server.
func (h *TeamDevice) PublishProject(ctx context.Context, id string) (project.Info, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return project.Info{}, err
	}
	inf, err := team.Publish(ctx, id)
	return inf, ProjectAPIError(err)
}

// JoinTeamProject creates (or syncs) this device's replica of a Team Project.
func (h *TeamDevice) JoinTeamProject(ctx context.Context, id string) (project.Info, error) {
	team, err := h.anyConnectedTeam()
	if err != nil {
		return project.Info{}, err
	}
	inf, err := team.Join(ctx, id)
	return inf, ProjectAPIError(err)
}

// LeaveTeamProject deletes this device's replica of a Team Project.
func (h *TeamDevice) LeaveTeamProject(ctx context.Context, id string, quit bool) (DeleteResponse, error) {
	team, err := h.anyConnectedTeam()
	if err != nil {
		return DeleteResponse{}, err
	}
	if err := team.Leave(ctx, id, quit); err != nil {
		return DeleteResponse{}, ProjectAPIError(err)
	}
	return DeleteResponse{Deleted: true, ID: memory.SanitizeSlug(id)}, nil
}

// PinProject sets or clears "keep for offline" on a replica.
func (h *TeamDevice) PinProject(ctx context.Context, id string, pinned bool) (project.Info, error) {
	team, err := h.anyConnectedTeam()
	if err != nil {
		return project.Info{}, err
	}
	inf, err := team.Pin(ctx, id, pinned)
	return inf, ProjectAPIError(err)
}

// ListProjectMembers returns a project's members, fresh from the server when
// it can be reached.
func (h *TeamDevice) ListProjectMembers(ctx context.Context, id string) ([]project.Member, error) {
	team := h.Projects()
	if team == nil {
		return nil, ErrUnsupportedHeadless("team projects need a workspace")
	}
	inf, err := team.All().Info(ctx, id)
	if err != nil {
		return nil, ErrNotFound(err.Error())
	}
	if inf.Origin != nil && team.Connected() {
		if members, rerr := team.RefreshMembers(ctx, inf.ID); rerr == nil {
			return members, nil
		}
	}
	return inf.Members, nil
}

// SetProjectMember adds a member to a Team Project or changes a role.
func (h *TeamDevice) SetProjectMember(ctx context.Context, id string, req ProjectMemberRequest) ([]project.Member, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return nil, err
	}
	role, ok := project.ParseRole(req.Role)
	if !ok {
		return nil, ErrInvalidArg("role must be owner, editor or viewer")
	}
	if strings.TrimSpace(req.User) == "" {
		return nil, ErrInvalidArg("user is required (a user ID or @handle)")
	}
	members, err := team.SetMember(ctx, id, req.User, role)
	return members, ProjectAPIError(err)
}

// RemoveProjectMember removes a member from a Team Project.
func (h *TeamDevice) RemoveProjectMember(ctx context.Context, id, uid string) ([]project.Member, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return nil, err
	}
	members, err := team.RemoveMember(ctx, id, uid)
	return members, ProjectAPIError(err)
}

// ProjectWorkLogBackend is implemented by a Backend that serves the claim
// board and the memory log of Team Projects. It is optional, so it is not
// part of TeamBackend.
type ProjectWorkLogBackend interface {
	ProjectWorkLog() (project.WorkLog, error)
}

// ---------- Headless ----------

// ProjectWorkLog returns the claim board and memory log: the server's own
// when this Headless is a member's tenant on it, otherwise those of the
// connected server or LAN peer host.
func (h *Headless) ProjectWorkLog() (project.WorkLog, error) {
	if o := project.MemberOverlayOf(h.mem); o != nil {
		return o, nil
	}
	team, err := h.team.anyConnectedTeam()
	if err != nil {
		return nil, err
	}
	return team, nil
}

// ConnectedWorkLog exposes the connected project.WorkLog (primary or LAN peer)
// for live desktop ControlBridge callers.
func (h *TeamDevice) ConnectedWorkLog() (project.WorkLog, error) {
	return h.anyConnectedTeam()
}

func (h *Headless) ProjectInfo(ctx context.Context, id string) (project.Info, error) {
	return h.team.ProjectInfo(ctx, id)
}
func (h *Headless) PublishProject(ctx context.Context, id string) (project.Info, error) {
	return h.team.PublishProject(ctx, id)
}
func (h *Headless) JoinTeamProject(ctx context.Context, id string) (project.Info, error) {
	return h.team.JoinTeamProject(ctx, id)
}
func (h *Headless) LeaveTeamProject(ctx context.Context, id string, quit bool) (DeleteResponse, error) {
	return h.team.LeaveTeamProject(ctx, id, quit)
}
func (h *Headless) PinProject(ctx context.Context, id string, pinned bool) (project.Info, error) {
	return h.team.PinProject(ctx, id, pinned)
}
func (h *Headless) ListProjectMembers(ctx context.Context, id string) ([]project.Member, error) {
	return h.team.ListProjectMembers(ctx, id)
}
func (h *Headless) SetProjectMember(ctx context.Context, id string, req ProjectMemberRequest) ([]project.Member, error) {
	return h.team.SetProjectMember(ctx, id, req)
}
func (h *Headless) RemoveProjectMember(ctx context.Context, id, uid string) ([]project.Member, error) {
	return h.team.RemoveProjectMember(ctx, id, uid)
}

// headlessTeamHooks connects the workspace's Team Projects to the headless
// device state: sessions.json follows a published project to its new ID, and
// a replica that goes away is unmounted from every session.
func (h *Headless) headlessTeamHooks() project.TeamHooks {
	rewrite := func(fn func(rec *SessionSummary) bool) {
		h.sessMu.Lock()
		defer h.sessMu.Unlock()
		disk := h.loadSessionsLocked()
		changed := false
		for i := range disk.Sessions {
			if fn(&disk.Sessions[i]) {
				changed = true
			}
		}
		if changed {
			_ = h.saveSessionsLocked(disk)
		}
	}
	return project.TeamHooks{
		Mounted: func(projectID string) bool {
			h.sessMu.Lock()
			defer h.sessMu.Unlock()
			for _, rec := range h.loadSessionsLocked().Sessions {
				if rec.Project == projectID || rec.AnchorProject == projectID || slices.Contains(rec.MountedProjects, projectID) {
					return true
				}
			}
			return false
		},
		Rekeyed: func(oldID, newID string) {
			rewrite(func(rec *SessionSummary) bool {
				changed := false
				if rec.Project == oldID {
					rec.Project, changed = newID, true
				}
				if rec.AnchorProject == oldID {
					rec.AnchorProject, changed = newID, true
				}
				for i, p := range rec.MountedProjects {
					if p == oldID {
						rec.MountedProjects[i], changed = newID, true
					}
				}
				return changed
			})
		},
		Removed: func(projectID string) {
			rewrite(func(rec *SessionSummary) bool {
				changed := false
				if n := len(rec.MountedProjects); n > 0 {
					rec.MountedProjects = slices.DeleteFunc(rec.MountedProjects, func(p string) bool { return p == projectID })
					changed = len(rec.MountedProjects) != n
				}
				if rec.Project == projectID {
					rec.Project, changed = "", true
				}
				return changed
			})
		},
	}
}
