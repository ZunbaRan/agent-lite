package shell

import (
	"context"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/control"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/serve"
)

// The desktop app's side of the team server.
//
// All of it goes through one control.TeamDevice per Shell: the same value
// control.Headless uses. It reads and writes <dataDir>/server_client.json and
// drives one embedded serve.Host. Settings -> Team (team_server_gui.go) and
// the live control socket (ControlBridge, below) share that one TeamDevice,
// so `agent-lite server ...` talking to the running app and the buttons in
// the app see and change the same hosted server and the same connection.

// teamServerState is the Shell's team server state. core fields are guarded
// by mu; ui belongs to the UI thread.
type teamServerState struct {
	mu       sync.Mutex
	dataDir  string        // explicit data directory; "" derives it from the Shell
	hostOpts serve.Options // FakeAgent and Logf for the embedded host (tests)
	host     *serve.Host
	dev      *control.TeamDevice
	devDir   string

	// inline runs team actions and refreshes on the calling goroutine
	// instead of a worker (tests).
	inline bool

	ui teamUIState
}

// teamCore returns the Shell's TeamDevice, its embedded host and the data
// directory they use, creating them on first use.
func (s *Shell) teamCore() (*control.TeamDevice, *serve.Host, string) {
	t := &s.team
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.host == nil {
		t.host = serve.NewHost(t.hostOpts)
	}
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
		t.dev = control.NewTeamDevice(dir, t.host)
		t.devDir = dir
	}
	return t.dev, t.host, dir
}

// SetTeamDataDir sets the directory that holds server_client.json. It is
// ignored while the embedded server runs: the running server and the stored
// preferences must stay in one place.
func (s *Shell) SetTeamDataDir(dir string) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return
	}
	t := &s.team
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.host != nil && t.host.Server() != nil {
		return
	}
	t.dataDir = dir
}

// teamChanged tells the Settings -> Team cards that the team state changed
// outside of them (the control socket, startup) so that they reload.
func (s *Shell) teamChanged() {
	s.onMain(func() { s.team.ui.loaded = false })
}

// teamHostAndJoin starts the embedded team server if it is not running and
// connects this device to it as its admin, with no code typed.
func (s *Shell) teamHostAndJoin(ctx context.Context, req control.HostServerStartRequest) (control.HostServerStatusResponse, error) {
	dev, _, _ := s.teamCore()
	req.JoinAsAdmin = true
	return dev.HostServerStart(ctx, req)
}

// HostTeamServerAsAdmin is the one-click "Host & Auto-Join as Local Admin":
// it starts the embedded team server (empty request fields fall back on the
// stored preferences), registers this Mac as an admin device through
// Server.EnsureLocalAdminDevice, stores the token in server_client.json and
// refreshes Settings -> Team. With the server already running it only joins.
func (s *Shell) HostTeamServerAsAdmin(ctx context.Context, req control.HostServerStartRequest) (control.HostServerStatusResponse, error) {
	st, err := s.teamHostAndJoin(ctx, req)
	s.teamChanged()
	return st, err
}

// StartHostedTeamServerIfEnabled starts the embedded team server in the
// background when the stored preference says it is hosted here (it is set by
// starting the server and cleared by stopping it). Off by default.
func (s *Shell) StartHostedTeamServerIfEnabled() {
	// Attach the workspace first: a device that is already connected starts
	// its link and its replicas' first sync here, at launch.
	s.teamProjects()
	dev, _, dir := s.teamCore()
	if !control.LoadServerClient(dir).Host.Enabled {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := dev.HostServerStart(ctx, control.HostServerStartRequest{}); err != nil {
			log.Printf("team server: start at launch: %v", err)
		}
		s.teamChanged()
	}()
}

// Close stops the embedded team server, if one runs. The stored "hosted
// here" preference is kept, so the next launch hosts it again. Call it when
// the app quits.
func (s *Shell) Close() {
	t := &s.team
	t.mu.Lock()
	host, dev := t.host, t.dev
	t.mu.Unlock()
	if dev != nil {
		dev.Close()
	}
	if host == nil {
		return
	}
	if _, err := host.HostStop(); err != nil {
		log.Printf("team server: stop: %v", err)
	}
}

// teamPrimaryURL is the address to hand to teammates: the first LAN URL of
// the hosted server, or its local URL when it is not reachable from the LAN.
func teamPrimaryURL(h control.HostServerStatusResponse) string {
	if len(h.LANURLs) > 0 {
		return h.LANURLs[0]
	}
	return h.LocalURL
}

// teamShareURL returns the address a teammate should use for the server this
// device is connected to. The device that hosts the server is connected over
// loopback, which is of no use to anyone else: for it the hosted server's
// LAN address is returned.
func (s *Shell) teamShareURL(connURL, connServerID string) string {
	_, host, _ := s.teamCore()
	if connServerID != "" && host.Server() != nil {
		if hs := host.HostStatus(); hs.Running && hs.ServerID == connServerID {
			if u := teamPrimaryURL(hs); u != "" {
				return u
			}
		}
	}
	return connURL
}

func teamJoinCommand(url, code string) string {
	return "agent-lite server join " + url + " --code " + code
}

// ---------- control.TeamBackend ----------

var _ control.TeamBackend = (*ControlBridge)(nil)

func (b *ControlBridge) teamDevice() *control.TeamDevice {
	b.s.teamProjects() // the workspace is attached before the device is used
	dev, _, _ := b.s.teamCore()
	return dev
}

func (b *ControlBridge) ServerStatus(ctx context.Context) (control.ServerStatusResponse, error) {
	return b.teamDevice().ServerStatus(ctx)
}

func (b *ControlBridge) ServerJoin(ctx context.Context, req control.ServerJoinRequest) (control.ServerStatusResponse, error) {
	res, err := b.teamDevice().ServerJoin(ctx, req)
	b.s.teamChanged()
	return res, err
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
		_, _, dir := b.s.teamCore()
		cfg := control.LoadServerClient(dir)
		inv.JoinCommand = teamJoinCommand(b.s.teamShareURL(cfg.URL, cfg.ServerID), inv.Code)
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
