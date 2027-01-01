package shell

import (
	"context"
	"path/filepath"
	"strings"
	"sync"

	"agentlite/internal/apps"
	"agentlite/internal/control"
	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// The desktop app's client side of a Team Server.
//
// Agent Lite client and Agent Lite Server (`agent-lite serve`) are separate
// roles: the desktop client connects to a Team Server as a client and never
// hosts a server inside the client app.
//
// All client operations go through one control.TeamDevice per Shell (with a
// nil ServerHoster). Settings -> Team (team_server_gui.go) and the live
// control socket (ControlBridge, below) share that one TeamDevice, so
// `agent-lite server ...` talking to the running app and the buttons in the
// app see and change the same connection.

// teamServerState is the Shell's team server client state. core fields are
// guarded by mu; ui belongs to the UI thread.
type teamServerState struct {
	mu      sync.Mutex
	dataDir string // explicit data directory; "" derives it from the Shell
	dev     *control.TeamDevice
	devDir  string

	// inline runs team actions and refreshes on the calling goroutine
	// instead of a worker (tests).
	inline bool

	ui teamUIState
}

// teamCore returns the Shell's client TeamDevice and the data directory it
// uses, creating it on first use.
func (s *Shell) teamCore() (*control.TeamDevice, string) {
	t := &s.team
	t.mu.Lock()
	defer t.mu.Unlock()
	dir := strings.TrimSpace(t.dataDir)
	if dir == "" && s.dir != nil && s.dir.Path() != "" {
		// The app keeps its stores in <userData>/data; server_client.json
		// lives next to setting.json, in <userData>.
		dir = filepath.Dir(s.dir.Path())
	}
	if dir == "" {
		dir = control.DefaultDataDir()
	}
	if t.dev == nil || t.devDir != dir {
		if t.dev != nil {
			t.dev.Close() // its link belongs to the directory left behind
		}
		t.dev = control.NewTeamDevice(dir, nil)
		t.devDir = dir
	}
	return t.dev, dir
}

// SetTeamDataDir sets the directory that holds server_client.json.
func (s *Shell) SetTeamDataDir(dir string) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return
	}
	t := &s.team
	t.mu.Lock()
	defer t.mu.Unlock()
	t.dataDir = dir
}

// teamChanged tells the Settings -> Team card that the team state changed
// outside of it (the control socket, startup) so that it reloads.
func (s *Shell) teamChanged() {
	s.onMain(func() { s.team.ui.loaded = false })
}

// InitTeamClient attaches the workspace at launch so a client already
// connected to a Team Server starts its event link and syncs Team Project
// replicas immediately. Any legacy Host.Enabled flag from older builds is
// cleared so the desktop client remains purely a client.
func (s *Shell) InitTeamClient() {
	s.teamProjects()
	_, dir := s.teamCore()
	cfg := control.LoadServerClient(dir)
	if cfg.Host.Enabled {
		cfg.Host.Enabled = false
		_ = control.SaveServerClient(dir, cfg)
	}
	s.syncTeamPeerLinksAndProjects()
	s.taskReceipts.resume(s.dir, s.teamProjects())
	_ = s.IMService()
	s.SyncIMRuntimeHosts()
	if !s.team.inline {
		s.resumePersistedLANSharesAsync()
	}
}

// Close closes the TeamDevice link and background schedulers when the app quits.
func (s *Shell) Close() {
	s.closeLoops()
	s.dropTaskRelays("")
	s.taskReceipts.close()
	s.closeIMRuntime()
	s.stopEmbeddedLANProjectHost()
	t := &s.team
	t.mu.Lock()
	dev := t.dev
	t.mu.Unlock()
	if dev != nil {
		dev.Close()
	}
}

func teamJoinCommand(url, code string) string {
	return "agent-lite server join " + url + " --code " + code
}

// ---------- control.TeamBackend ----------

var (
	_ control.TeamBackend       = (*ControlBridge)(nil)
	_ control.LANProjectBackend = (*ControlBridge)(nil)
)

func (b *ControlBridge) teamDevice() *control.TeamDevice {
	b.s.teamProjects() // the workspace is attached before the device is used
	dev, _ := b.s.teamCore()
	return dev
}

func (b *ControlBridge) ServerStatus(ctx context.Context) (control.ServerStatusResponse, error) {
	return b.teamDevice().ServerStatus(ctx)
}

func (b *ControlBridge) ServerJoin(ctx context.Context, req control.ServerJoinRequest) (control.ServerStatusResponse, error) {
	res, err := b.teamDevice().ServerJoin(ctx, req)
	if err == nil {
		b.s.syncTeamPeerLinksAndProjects()
	}
	b.s.teamChanged()
	b.s.onMain(func() {
		lanGWUI(b.s).loaded = false
		b.s.invalidate()
	})
	return res, err
}

func (b *ControlBridge) ShareProjectLAN(ctx context.Context, projectID, role string) (control.ProjectLANShareResponse, error) {
	id := strings.TrimSpace(projectID)
	if id == "" {
		return control.ProjectLANShareResponse{}, control.ErrInvalidArg("project_id is required")
	}
	if b.s.mem != nil {
		id = b.s.mem.ResolveProjectAlias(id)
	}
	old := id
	st, err := b.s.ShareProjectOnLAN(ctx, id, role)
	if err != nil {
		return control.ProjectLANShareResponse{}, control.ErrInvalidArg(err.Error())
	}
	b.s.runOnUI(func() {
		if st.ProjectID != "" && st.ProjectID != old {
			b.s.teamRekeyUI(old, st.ProjectID)
		}
		lanGWUI(b.s).loaded = false
		b.s.invalidate()
	})
	return control.ProjectLANShareResponse{
		Active:         st.Active,
		ProjectID:      st.ProjectID,
		HostServerID:   st.HostServerID,
		Role:           st.Role,
		InviteCode:     st.InviteCode,
		InviteLink:     st.InviteLink,
		WebCollabURL:   st.WebCollabURL,
		TLSFingerprint: st.TLSFingerprint,
	}, nil
}

func (b *ControlBridge) UnshareProjectLAN(ctx context.Context, projectID string) (control.DeleteResponse, error) {
	id := strings.TrimSpace(projectID)
	if id == "" {
		return control.DeleteResponse{}, control.ErrInvalidArg("project_id is required")
	}
	if b.s.mem != nil {
		id = b.s.mem.ResolveProjectAlias(id)
	}
	if err := b.s.UnshareProjectOnLAN(ctx, id); err != nil {
		return control.DeleteResponse{}, control.ErrInvalidArg(err.Error())
	}
	b.s.onMain(func() {
		lanGWUI(b.s).loaded = false
		b.s.invalidate()
	})
	return control.DeleteResponse{ID: id, Deleted: true}, nil
}

func (b *ControlBridge) JoinInviteLink(ctx context.Context, req control.ServerJoinLinkRequest) (control.ServerJoinLinkResponse, error) {
	dev := b.teamDevice()
	st, parsed, err := dev.JoinInviteURL(ctx, strings.TrimSpace(req.InviteLink), req.DisplayName, req.Handle)
	if err != nil {
		return control.ServerJoinLinkResponse{}, err
	}
	b.s.syncTeamPeerLinksAndProjects()
	joinedProj := strings.TrimSpace(parsed.ProjectID)
	if joinedProj != "" {
		if _, jerr := b.s.joinProjectOnSpecificOrAnyHost(ctx, parsed.ServerID, joinedProj); jerr == nil {
			b.s.onMain(func() {
				b.s.console.activeProjectID = joinedProj
			})
		}
	}
	b.s.teamChanged()
	b.s.onMain(func() {
		lanGWUI(b.s).loaded = false
		b.s.invalidate()
	})
	return control.ServerJoinLinkResponse{
		Server:    st,
		PeerURL:   parsed.URL,
		ServerID:  parsed.ServerID,
		ProjectID: joinedProj,
		AsPeer:    parsed.AsPeer || st.ServerID != parsed.ServerID,
	}, nil
}

func (b *ControlBridge) ServerLeave(ctx context.Context, deleteReplicas bool) (control.ServerStatusResponse, error) {
	res, err := b.teamDevice().ServerLeave(ctx, deleteReplicas)
	b.s.teamChanged()
	return res, err
}

func (b *ControlBridge) ServerCreateInvite(ctx context.Context, req control.ServerInviteRequest) (control.ServerInvite, error) {
	inv, err := b.teamDevice().ServerCreateInvite(ctx, req)
	if err != nil {
		return inv, err
	}
	if inv.Code != "" {
		_, dir := b.s.teamCore()
		cfg := control.LoadServerClient(dir)
		inv.JoinCommand = teamJoinCommand(cfg.URL, inv.Code)
	}
	return inv, nil
}

func (b *ControlBridge) ServerListUsers(ctx context.Context) ([]control.ServerUser, error) {
	return b.teamDevice().ServerListUsers(ctx)
}

func (b *ControlBridge) ServerCreateUser(ctx context.Context, req control.ServerUserCreateRequest) (control.ServerUserCreateResponse, error) {
	res, err := b.teamDevice().ServerCreateUser(ctx, req)
	b.s.teamChanged()
	return res, err
}

func (b *ControlBridge) ServerUpdateUser(ctx context.Context, user string, patch control.ServerUserPatch) (control.ServerUser, error) {
	res, err := b.teamDevice().ServerUpdateUser(ctx, user, patch)
	b.s.teamChanged()
	return res, err
}

func (b *ControlBridge) ServerSetPassword(ctx context.Context, req control.ServerPasswordRequest) (control.ServerUser, error) {
	res, err := b.teamDevice().ServerSetPassword(ctx, req)
	b.s.teamChanged()
	return res, err
}

func (b *ControlBridge) ServerListDevices(ctx context.Context) ([]control.ServerDevice, error) {
	return b.teamDevice().ServerListDevices(ctx)
}

func (b *ControlBridge) ServerRevokeDevice(ctx context.Context, deviceID string) (control.DeleteResponse, error) {
	res, err := b.teamDevice().ServerRevokeDevice(ctx, deviceID)
	b.s.teamChanged()
	return res, err
}

func (b *ControlBridge) HostServerStatus(ctx context.Context) (control.HostServerStatusResponse, error) {
	return b.teamDevice().HostServerStatus(ctx)
}

func (b *ControlBridge) HostServerStart(ctx context.Context, req control.HostServerStartRequest) (control.HostServerStatusResponse, error) {
	res, err := b.teamDevice().HostServerStart(ctx, req)
	b.s.teamChanged()
	return res, err
}

func (b *ControlBridge) HostServerStop(ctx context.Context) (control.HostServerStatusResponse, error) {
	res, err := b.teamDevice().HostServerStop(ctx)
	b.s.teamChanged()
	return res, err
}

// ---------- Team Projects ----------

func (b *ControlBridge) refreshUI() {
	b.s.runOnUI(func() { b.s.invalidate() })
}

func (b *ControlBridge) ProjectInfo(ctx context.Context, id string) (project.Info, error) {
	return b.teamDevice().ProjectInfo(ctx, id)
}

func (b *ControlBridge) PublishProject(ctx context.Context, id string) (project.Info, error) {
	dev := b.teamDevice()
	old := memory.SanitizeSlug(id)
	if b.s.mem != nil {
		old = b.s.mem.ResolveProjectAlias(id)
	}
	inf, err := dev.PublishProject(ctx, id)
	if err != nil {
		return inf, err
	}
	b.s.runOnUI(func() {
		b.s.teamRekeyUI(old, inf.ID)
		b.s.invalidate()
	})
	return inf, nil
}

func (b *ControlBridge) JoinTeamProject(ctx context.Context, id string) (project.Info, error) {
	inf, err := b.teamDevice().JoinTeamProject(ctx, id)
	b.refreshUI()
	return inf, err
}

func (b *ControlBridge) LeaveTeamProject(ctx context.Context, id string, quit bool) (control.DeleteResponse, error) {
	res, err := b.teamDevice().LeaveTeamProject(ctx, id, quit)
	if err == nil {
		b.s.runOnUI(func() {
			b.s.UnmountProjectFromAllSessions(res.ID)
			b.s.invalidate()
		})
	}
	return res, err
}

func (b *ControlBridge) PinProject(ctx context.Context, id string, pinned bool) (project.Info, error) {
	inf, err := b.teamDevice().PinProject(ctx, id, pinned)
	b.refreshUI()
	return inf, err
}

func (b *ControlBridge) ListProjectMembers(ctx context.Context, id string) ([]project.Member, error) {
	return b.teamDevice().ListProjectMembers(ctx, id)
}

func (b *ControlBridge) SetProjectMember(ctx context.Context, id string, req control.ProjectMemberRequest) ([]project.Member, error) {
	members, err := b.teamDevice().SetProjectMember(ctx, id, req)
	b.refreshUI()
	return members, err
}

func (b *ControlBridge) RemoveProjectMember(ctx context.Context, id, uid string) ([]project.Member, error) {
	members, err := b.teamDevice().RemoveProjectMember(ctx, id, uid)
	b.refreshUI()
	return members, err
}

// ---------- Snapshots, proposals and shared deliverables ----------

func (b *ControlBridge) collabChanged(projectID string) {
	if b.s.mem != nil {
		projectID = b.s.mem.ResolveProjectAlias(projectID)
	}
	b.s.collabStale(projectID)
	b.refreshUI()
}

func (b *ControlBridge) ListSnapshots(ctx context.Context, projectID string) ([]project.SnapshotMeta, error) {
	return b.teamDevice().ListSnapshots(ctx, projectID)
}

func (b *ControlBridge) GetSnapshot(ctx context.Context, projectID, snapshotID string) (project.Snapshot, error) {
	return b.teamDevice().FindSnapshot(ctx, projectID, snapshotID)
}

// ShareSnapshot shares part of one of this Mac's threads. Only the finished
// snapshot leaves the device.
func (b *ControlBridge) ShareSnapshot(ctx context.Context, req control.ShareSnapshotRequest) (project.SnapshotMeta, error) {
	dev := b.teamDevice()
	var read func() control.ThreadSource
	found := false
	b.s.runOnUI(func() {
		id := strings.TrimSpace(req.SessionID)
		if id == "" {
			id = b.s.activeSessID()
		} else {
			id = b.resolveSessionIDLocked(id)
		}
		read, found = b.s.threadSource(id)
	})
	if !found {
		return project.SnapshotMeta{}, control.ErrNotFound("session not found: " + req.SessionID)
	}
	meta, err := dev.ShareThread(ctx, req, read())
	if err == nil {
		b.collabChanged(meta.ProjectID)
	}
	return meta, err
}

func (b *ControlBridge) DeleteSnapshot(ctx context.Context, projectID, snapshotID string) (control.DeleteResponse, error) {
	res, err := b.teamDevice().DeleteSnapshot(ctx, projectID, snapshotID)
	b.collabChanged(projectID)
	return res, err
}

// ForkSnapshot opens a new private thread that starts from a snapshot.
func (b *ControlBridge) ForkSnapshot(ctx context.Context, req control.ForkSnapshotRequest) (control.SessionSummary, error) {
	snap, err := b.teamDevice().FindSnapshot(ctx, req.ProjectID, strings.TrimSpace(req.SnapshotID))
	if err != nil {
		return control.SessionSummary{}, err
	}
	var out control.SessionSummary
	b.s.runOnUI(func() {
		var rec SessionRecord
		if rec, err = b.s.forkFromSnapshot(snap, req.Title); err == nil {
			out = sessionSummaryFromRecord(rec)
		}
	})
	if err != nil {
		return control.SessionSummary{}, control.ErrInternal(err.Error())
	}
	return out, nil
}

func (b *ControlBridge) ListProposals(ctx context.Context, projectID, status string) ([]project.Proposal, error) {
	return b.teamDevice().ListProposals(ctx, projectID, status)
}

func (b *ControlBridge) CreateProposal(ctx context.Context, projectID string, p project.Proposal) (project.Proposal, error) {
	out, err := b.teamDevice().CreateProposal(ctx, projectID, p)
	b.collabChanged(projectID)
	return out, err
}

func (b *ControlBridge) DecideProposal(ctx context.Context, projectID, proposalID, decision string) (project.Proposal, error) {
	out, err := b.teamDevice().DecideProposal(ctx, projectID, proposalID, decision)
	if out.ID != "" {
		b.s.ObserveLoopProposalDecision(projectID, out)
	}
	b.collabChanged(projectID)
	return out, err
}

func (b *ControlBridge) GetProjectWriteMode(ctx context.Context, projectID string) (control.ProjectWriteMode, error) {
	return b.teamDevice().GetProjectWriteMode(ctx, projectID)
}

func (b *ControlBridge) SetProjectWriteMode(ctx context.Context, projectID, mode string) (control.ProjectWriteMode, error) {
	out, err := b.teamDevice().SetProjectWriteMode(ctx, projectID, mode)
	b.refreshUI()
	return out, err
}

func (b *ControlBridge) ListProjectArtifacts(ctx context.Context, projectID string) ([]project.Artifact, error) {
	return b.teamDevice().ListProjectArtifacts(ctx, projectID)
}

// PublishProjectArtifact copies an artifact of the library, or a file, into a
// Team Project.
func (b *ControlBridge) PublishProjectArtifact(ctx context.Context, req control.PublishArtifactRequest) (project.Artifact, error) {
	b.teamDevice() // attach the workspace before the UI thread is taken
	var publish func(ctx context.Context) (project.Artifact, error)
	b.s.runOnUI(func() { publish = b.s.artifactPublisher(req) })
	out, err := publish(ctx)
	if err == nil {
		b.collabChanged(req.ProjectID)
	}
	return out, err
}

func (b *ControlBridge) DeviceExecutorStatus(ctx context.Context) (control.DeviceExecutorStatusResponse, error) {
	return b.teamDevice().DeviceExecutorStatus(ctx)
}

func (b *ControlBridge) ListProjectAutomations(ctx context.Context, projectID string) ([]apps.ScheduledTask, error) {
	return b.teamDevice().ListProjectAutomations(ctx, projectID)
}

func (b *ControlBridge) SaveProjectAutomation(ctx context.Context, projectID string, req control.ProjectAutomationRequest) (apps.ScheduledTask, error) {
	return b.teamDevice().SaveProjectAutomation(ctx, projectID, req)
}

func (b *ControlBridge) DeleteProjectAutomation(ctx context.Context, projectID, id string) (control.DeleteResponse, error) {
	return b.teamDevice().DeleteProjectAutomation(ctx, projectID, id)
}

func (b *ControlBridge) ProjectWorkLog() (project.WorkLog, error) {
	return b.teamDevice().ConnectedWorkLog()
}
