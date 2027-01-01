package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/lanhub"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/serve"
	"agentlite/internal/theme"
)

// ==================== AD-HOC LAN PROJECT HOST, PROMOTION & CO-CREATION ROOMS ====================

// LANProjectShareStatus describes an active Ad-Hoc LAN share of a project from
// this desktop client's restricted LANOnly embedded host.
type LANProjectShareStatus struct {
	Active         bool      `json:"active"`
	ProjectID      string    `json:"project_id"`
	HostServerID   string    `json:"host_server_id,omitempty"`
	Role           string    `json:"role"` // "editor" | "viewer"
	InviteCode     string    `json:"invite_code,omitempty"`
	InviteLink     string    `json:"invite_link,omitempty"`
	WebCollabURL   string    `json:"web_collab_url,omitempty"`
	TLSFingerprint string    `json:"tls_fingerprint,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type localRoomBoard struct {
	Version  int                   `json:"version"`
	Messages []project.RoomMessage `json:"messages"`
	TaskRuns []project.TaskRun     `json:"task_runs"`
}

type projectRoomCache struct {
	revision uint64
	loaded   bool
	loadedAt time.Time
	busy     bool
	err      string
	messages []project.RoomMessage
	taskRuns []project.TaskRun
	primary  bool

	// Below this line only the UI thread touches these fields.
	showMine, posting bool
	options           roomTaskOptions
	picker            *roomMemberPicker
}

type roomTaskOptions struct {
	restricted, local bool
	members           []string
}

type roomMemberPicker struct {
	loading bool
	problem string
	members []project.Member
}

type shellLANCollabRuntime struct {
	mu              sync.Mutex
	lanHost         *serve.Host
	lanServerID     string
	sharedByProj    map[string]LANProjectShareStatus
	taskRunByThread map[string]string // sessionID -> projID\x00taskRunID
	threadByTaskRun map[string]string // taskRunID -> sessionID

	// UI state (touched on UI thread)
	modalProjID  string
	shareRole    string // "editor" | "viewer"
	shareBusy    bool
	shareErr     string
	sessionPanel *taskSessionPanel
	attempts     map[taskAttemptKey]*project.SessionAction
	roomCaches   map[string]*projectRoomCache
	roomDrafts   map[string]string
	touchesDraft map[string]string
	roomScrolls  map[string]*ui.ScrollState
}

var (
	lanCollabMu  sync.Mutex
	lanCollabMap = map[*Shell]*shellLANCollabRuntime{}
)

func lanCollab(s *Shell) *shellLANCollabRuntime {
	lanCollabMu.Lock()
	defer lanCollabMu.Unlock()
	rt := lanCollabMap[s]
	if rt == nil {
		rt = &shellLANCollabRuntime{
			sharedByProj: map[string]LANProjectShareStatus{},
			shareRole:    "editor",
			roomCaches:   map[string]*projectRoomCache{},
			attempts:     map[taskAttemptKey]*project.SessionAction{},
			roomDrafts:   map[string]string{},
			touchesDraft: map[string]string{},
			roomScrolls:  map[string]*ui.ScrollState{},
		}
		lanCollabMap[s] = rt
	}
	return rt
}

func (s *Shell) roomScrollFor(projID string) *ui.ScrollState {
	rt := lanCollab(s)
	if sc := rt.roomScrolls[projID]; sc != nil {
		return sc
	}
	sc := ui.NewScrollState()
	rt.roomScrolls[projID] = sc
	return sc
}

func (s *Shell) markProjectRoomStale(projID string) {
	rt := lanCollab(s)
	rt.mu.Lock()
	if c := rt.roomCaches[projID]; c != nil {
		c.revision++
		c.loaded = false
	}
	rt.mu.Unlock()
}

// syncTeamPeerLinksAndProjects reconciles secondary Peers[] from server_client.json
// onto both project.Team.ConnectPeers and TeamDevice.SyncPeerLinks (strictly
// client-only WS links).
func (s *Shell) syncTeamPeerLinksAndProjects() {
	if s == nil {
		return
	}
	t := s.teamProjects()
	dev, dir := s.teamCore()
	if t == nil || dev == nil {
		return
	}
	cfg := control.LoadServerClient(dir)
	var peerConns []project.ServerConn
	for _, p := range cfg.Peers {
		if strings.TrimSpace(p.ServerID) == "" || strings.TrimSpace(p.Token) == "" || strings.TrimSpace(p.URL) == "" {
			continue
		}
		if cfg.Connected() && p.ServerID == cfg.ServerID {
			continue
		}
		pCopy := p
		activeURL := pCopy.URL
		if strings.TrimSpace(pCopy.LastGoodURL) != "" {
			activeURL = pCopy.LastGoodURL
		}
		peerConns = append(peerConns, project.ServerConn{
			URL:            activeURL,
			TLSFingerprint: pCopy.TLSFingerprint,
			Token:          pCopy.Token,
			ServerID:       pCopy.ServerID,
			ServerName:     pCopy.ServerName,
			UID:            pCopy.UID,
			Handle:         pCopy.Handle,
			DisplayName:    pCopy.DisplayName,
		})
	}
	t.ConnectPeers(peerConns)

	dev.SyncPeerLinks(
		func(serverID string) {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			_ = t.SyncHost(ctx, serverID)
			s.handleWireIMChanged(serverID, "", "")
			s.onMain(func() { s.invalidate() })
		},
		func(serverID string, c wire.Changed) {
			if c.Kind == wire.KindIM || c.Kind == wire.KindIMKnocks {
				s.handleWireIMChanged(serverID, c.Kind, c.ID)
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			t.HandleChangedForHost(ctx, serverID, c.Kind, c.ID, c.Seq)
			if c.Kind == project.ChangeKindSession {
				return
			}
			if c.ID != "" {
				s.markProjectRoomStale(c.ID)
			}
			s.onMain(func() { s.invalidate() })
		},
	)
}

func (s *Shell) joinProjectOnSpecificOrAnyHost(ctx context.Context, serverID, projectID string) (project.Info, error) {
	t := s.teamProjects()
	if t == nil {
		return project.Info{}, project.ErrOffline
	}
	if strings.TrimSpace(serverID) != "" {
		if inf, err := t.JoinOnHost(ctx, serverID, projectID); err == nil {
			return inf, nil
		}
	}
	return t.Join(ctx, projectID)
}

func (s *Shell) stopEmbeddedLANProjectHost() {
	if s == nil {
		return
	}
	rt := lanCollab(s)
	rt.mu.Lock()
	host := rt.lanHost
	rt.lanHost = nil
	rt.lanServerID = ""
	rt.sharedByProj = map[string]LANProjectShareStatus{}
	rt.mu.Unlock()
	if host != nil {
		_, _ = host.HostStop()
	}
}

func (s *Shell) allowedSharedProjectIDsLocked(rt *shellLANCollabRuntime) []string {
	out := make([]string, 0, len(rt.sharedByProj))
	for pid, st := range rt.sharedByProj {
		if st.Active {
			out = append(out, pid)
		}
	}
	sort.Strings(out)
	return out
}

// ShareProjectOnLAN starts (or updates) this Mac's restricted LANOnly embedded
// project host, publishes projectID into it if still local, and mints both a
// Pinned-TLS `agentlite://join` link and a zero-install `/collab/<id>` web URL.
func (s *Shell) ShareProjectOnLAN(ctx context.Context, projectID, defaultRole string) (LANProjectShareStatus, error) {
	if s == nil || s.mem == nil {
		return LANProjectShareStatus{}, errors.New("workspace unavailable")
	}
	if pMeta, err := s.mem.GetProject(projectID); err == nil {
		if viewsExt(s).projectScope(pMeta) == "isolated" {
			return LANProjectShareStatus{}, errors.New(s.tr("仅本机隔离（保密）项目禁止开启局域网共享", "Isolated vault projects cannot be shared on LAN"))
		}
	}
	defaultRole = strings.ToLower(strings.TrimSpace(defaultRole))
	if defaultRole != "viewer" {
		defaultRole = "editor"
	}

	dev, dir := s.teamCore()
	t := s.teamProjects()
	if dev == nil || t == nil {
		return LANProjectShareStatus{}, errors.New("team runtime unavailable")
	}
	pp := s.LocalPassport()

	rt := lanCollab(s)
	rt.mu.Lock()
	host := rt.lanHost
	if host == nil {
		host = serve.NewHost(serve.Options{Listen: "0.0.0.0:19882", LANOnly: true})
		rt.lanHost = host
	}
	allowed := s.allowedSharedProjectIDsLocked(rt)
	if project.TeamProjectID(projectID) && !slices.Contains(allowed, projectID) {
		allowed = append(allowed, projectID)
	}
	rt.mu.Unlock()

	if pp != nil {
		host.SetLocalIdentity(pp.PersonID, pp.DevicePub)
	}
	hostDataDir := filepath.Join(dir, "lan_host")
	hostName := s.shellLocalMember().DisplayName
	if strings.TrimSpace(hostName) == "" {
		hostName = s.shellLocalMember().Handle
	}
	hostTitle := hostName + " 的 Mac"
	shellOff := false

	st, err := host.HostStart(control.HostServerStartRequest{
		Listen:          "0.0.0.0:19882",
		DataDir:         hostDataDir,
		Name:            hostTitle,
		ServerShell:     &shellOff,
		LANOnly:         true,
		AllowedProjects: allowed,
	})
	if err != nil {
		// Fallback to an OS-assigned port if :19882 is already occupied
		st, err = host.HostStart(control.HostServerStartRequest{
			Listen:          "0.0.0.0:0",
			DataDir:         hostDataDir,
			Name:            hostTitle,
			ServerShell:     &shellOff,
			LANOnly:         true,
			AllowedProjects: allowed,
		})
		if err != nil {
			return LANProjectShareStatus{}, err
		}
	}

	cfg := control.LoadServerClient(dir)
	devID := strings.TrimSpace(cfg.DeviceID)
	if devID == "" {
		devID = control.NewDeviceID()
	}
	devName := strings.TrimSpace(cfg.DeviceName)
	if devName == "" {
		devName = "Mac"
	}
	me := s.shellLocalMember()
	joinRes, err := host.HostJoinLocal(me.DisplayName, me.Handle, devID, devName, control.AppVersion)
	if err != nil {
		return LANProjectShareStatus{}, err
	}

	// Register this Mac's own LANOnly host in Peers[] so primary Team Server stays untouched!
	cfg.DeviceID = joinRes.DeviceID
	cfg.DeviceName = devName
	localPeerURL := st.LocalURL
	cfg.UpsertPeer(control.PeerHostConn{
		ServerID:       st.ServerID,
		ServerName:     hostTitle,
		URL:            localPeerURL,
		LastGoodURL:    localPeerURL,
		TLSFingerprint: st.TLSFingerprint,
		Token:          joinRes.Token,
		UID:            joinRes.UID,
		PersonID:       joinRes.PersonID,
		Handle:         joinRes.Handle,
		DisplayName:    joinRes.DisplayName,
		Role:           joinRes.Role,
		LANOnly:        true,
	})
	if err := control.SaveServerClient(dir, cfg); err != nil {
		return LANProjectShareStatus{}, err
	}
	s.syncTeamPeerLinksAndProjects()

	targetID := projectID
	if !project.TeamProjectID(targetID) {
		pubInf, perr := t.PublishToHost(ctx, st.ServerID, targetID)
		if perr != nil {
			return LANProjectShareStatus{}, perr
		}
		targetID = pubInf.ID
	}

	// Lock AllowedProjects strictly to the set of actively shared LAN projects
	rt.mu.Lock()
	rt.lanServerID = st.ServerID
	prev := rt.sharedByProj[targetID]
	prev.Active = true
	prev.ProjectID = targetID
	prev.HostServerID = st.ServerID
	prev.Role = defaultRole
	prev.TLSFingerprint = st.TLSFingerprint
	prev.UpdatedAt = time.Now()
	rt.sharedByProj[targetID] = prev
	finalAllowed := s.allowedSharedProjectIDsLocked(rt)
	rt.mu.Unlock()
	_, _ = host.HostAllowProjects(finalAllowed)

	// Mint a multi-use project-scoped native invite code + Pinned-TLS agentlite://join URL
	cli, _, err := dev.PeerClient(st.ServerID)
	if err != nil {
		return LANProjectShareStatus{}, err
	}
	defer cli.Close()

	var inv control.ServerInvite
	_, err = cli.Do(ctx, http.MethodPost, "/v2/auth/invites", control.ServerInviteRequest{
		Role:        "member",
		ProjectID:   targetID,
		ProjectRole: defaultRole,
		MaxUses:     16,
		TTL:         "24h",
	}, &inv)
	if err != nil {
		return LANProjectShareStatus{}, err
	}

	primaryShareURL := st.LocalURL
	var altShareURLs []string
	if len(st.SecureLANURLs) > 0 {
		primaryShareURL = st.SecureLANURLs[0]
		if len(st.SecureLANURLs) > 1 {
			altShareURLs = append(altShareURLs, st.SecureLANURLs[1:]...)
		}
	} else if len(st.LANURLs) > 0 {
		primaryShareURL = st.LANURLs[0]
		if len(st.LANURLs) > 1 {
			altShareURLs = append(altShareURLs, st.LANURLs[1:]...)
		}
	}
	altShareURLs = append(altShareURLs, st.TailscaleURLs...)

	inviteURI := control.FormatInviteLink(control.InviteLinkParams{
		URL:            primaryShareURL,
		AlternateURLs:  altShareURLs,
		ServerID:       st.ServerID,
		ServerName:     hostTitle,
		TLSFingerprint: st.TLSFingerprint,
		Code:           inv.Code,
		ProjectID:      targetID,
		AsPeer:         true,
	})

	// Mint a Zero-Install Web Guest `/collab/<id>?token=...` link over plain HTTP
	webCollabURL := ""
	if wsInfo, werr := t.CreateWebShare(ctx, targetID, project.WebShareRequest{
		Role:       defaultRole,
		TTLSeconds: 86400,
	}); werr == nil {
		if len(wsInfo.LANURLs) > 0 {
			webCollabURL = wsInfo.LANURLs[0]
		} else if wsInfo.URL != "" {
			webCollabURL = wsInfo.URL
		} else if wsInfo.Path != "" {
			httpBase := st.LocalURL
			if len(st.LANURLs) > 0 {
				httpBase = st.LANURLs[0]
			}
			webCollabURL = strings.TrimRight(httpBase, "/") + wsInfo.Path
		}
	}

	out := LANProjectShareStatus{
		Active:         true,
		ProjectID:      targetID,
		HostServerID:   st.ServerID,
		Role:           defaultRole,
		InviteCode:     inv.Code,
		InviteLink:     inviteURI,
		WebCollabURL:   webCollabURL,
		TLSFingerprint: st.TLSFingerprint,
		UpdatedAt:      time.Now(),
	}
	rt.mu.Lock()
	rt.sharedByProj[targetID] = out
	rt.mu.Unlock()
	s.savePersistedLANShares(dir)
	return out, nil
}

const persistedLANSharesFile = "lan_shared_projects.json"

func (s *Shell) savePersistedLANShares(dir string) {
	if s == nil || strings.TrimSpace(dir) == "" {
		return
	}
	rt := lanCollab(s)
	rt.mu.Lock()
	saved := map[string]string{}
	for pid, st := range rt.sharedByProj {
		if st.Active && strings.TrimSpace(pid) != "" {
			role := st.Role
			if role != "viewer" {
				role = "editor"
			}
			saved[pid] = role
		}
	}
	rt.mu.Unlock()
	p := filepath.Join(dir, persistedLANSharesFile)
	if len(saved) == 0 {
		_ = os.Remove(p)
		return
	}
	if raw, err := json.MarshalIndent(saved, "", "  "); err == nil {
		_ = os.WriteFile(p, raw, 0o600)
	}
}

func (s *Shell) resumePersistedLANSharesAsync() {
	if s == nil {
		return
	}
	_, dir := s.teamCore()
	if strings.TrimSpace(dir) == "" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(dir, persistedLANSharesFile))
	if err != nil || len(raw) == 0 {
		return
	}
	var saved map[string]string
	if json.Unmarshal(raw, &saved) != nil || len(saved) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		restored := false
		for pid, role := range saved {
			if s.mem != nil {
				if _, err := s.mem.GetProject(pid); err != nil {
					continue
				}
			}
			if _, err := s.ShareProjectOnLAN(ctx, pid, role); err == nil {
				restored = true
			}
		}
		if restored {
			s.onMain(func() { s.invalidate() })
		}
	}()
}

// UnshareProjectOnLAN revokes zero-install web access and removes projectID from
// AllowedProjects on this Mac's LANOnly host (stopping the listener if none remain).
func (s *Shell) UnshareProjectOnLAN(ctx context.Context, projectID string) error {
	rt := lanCollab(s)
	rt.mu.Lock()
	host := rt.lanHost
	lanSID := rt.lanServerID
	delete(rt.sharedByProj, projectID)
	remaining := s.allowedSharedProjectIDsLocked(rt)
	rt.mu.Unlock()
	_, teamDir := s.teamCore()
	s.savePersistedLANShares(teamDir)

	if t := s.teamProjects(); t != nil {
		_ = t.RevokeWebShare(ctx, projectID)
	}
	if host == nil {
		return nil
	}
	if len(remaining) == 0 {
		_, _ = host.HostStop()
		if lanSID != "" {
			dev, _ := s.teamCore()
			_ = dev.ServerLeavePeer(ctx, lanSID)
			s.syncTeamPeerLinksAndProjects()
		}
		rt.mu.Lock()
		rt.lanHost = nil
		rt.lanServerID = ""
		rt.mu.Unlock()
		return nil
	}
	_, err := host.HostAllowProjects(remaining)
	return err
}

// LANProjectShareInfo returns the active LAN share info for projectID, if any.
func (s *Shell) LANProjectShareInfo(projectID string) (LANProjectShareStatus, bool) {
	rt := lanCollab(s)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	st, ok := rt.sharedByProj[projectID]
	return st, ok && st.Active
}

// PromoteLANProjectToTeamServer migrates a LAN-shared project atomically to the
// primary Dedicated Team Server and leaves a `moved_to` redirect for LAN peers.
func (s *Shell) PromoteLANProjectToTeamServer(ctx context.Context, projectID string) (project.Info, error) {
	t := s.teamProjects()
	if t == nil || !t.Connected() {
		return project.Info{}, errors.New(s.tr("请先在「设置 → 团队」连接独立团队服务器后再执行一键迁移", "Connect to a Dedicated Team Server first before promoting"))
	}
	inf, err := t.PromoteProjectToPrimary(ctx, projectID)
	if err != nil {
		return project.Info{}, err
	}
	rt := lanCollab(s)
	rt.mu.Lock()
	delete(rt.sharedByProj, projectID)
	rt.mu.Unlock()
	_, teamDir := s.teamCore()
	s.savePersistedLANShares(teamDir)
	return inf, nil
}

// ==================== TOP-BAR ORIGIN BADGE & LAN SHARE MODAL ====================

func (s *Shell) renderProjectOriginBadge(p memory.ProjectMeta, scope string) {
	accent := s.consoleAccent()
	if scope == "isolated" {
		s.consolePill(s.tr("🔒 本机私密", "🔒 Local Private"), theme.WaitBg, theme.WaitFg)
		return
	}
	if share, ok := s.LANProjectShareInfo(p.ID); ok && share.Active {
		s.consolePill(s.tr("📡 局域网共享中", "📡 Sharing on LAN"), theme.OkBg, theme.OkFg)
		return
	}
	if project.TeamProjectID(p.ID) {
		if !s.isPrimaryServerTeamProject(p.ID) {
			hostLbl := ""
			if t := s.teamProjects(); t != nil {
				if hc, ok := t.HostConnFor(p.ID); ok {
					hostLbl = strings.TrimSpace(hc.ServerName)
					if hostLbl == "" {
						hostLbl = hc.URL
					}
				}
			}
			if hostLbl == "" && p.Origin != nil && p.Origin.ServerID != "" {
				_, dir := s.teamCore()
				if peer, ok := control.LoadServerClient(dir).PeerByServerID(p.Origin.ServerID); ok {
					hostLbl = strings.TrimSpace(peer.ServerName)
					if hostLbl == "" {
						hostLbl = peer.URL
					}
				}
			}
			if hostLbl == "" {
				hostLbl = "LAN"
			}
			s.consolePill(s.tr("📡 局域网协作 · ", "📡 LAN · ")+hostLbl, theme.SecContainer, theme.OnSecContainer)
			return
		}
		if s.team.ui.connChecked && !s.isCloudReachable() {
			s.consolePill(s.tr("☁️ 团队 · 离线", "☁️ Team · Offline"), theme.SurfaceContainer, theme.Ink3)
			return
		}
		s.consolePill(s.tr("☁️ 团队", "☁️ Team"), accent.Container, accent.OnContainer)
		return
	}
	s.consolePill(s.tr("💻 个人", "💻 Personal"), theme.SurfaceLow, theme.Ink2)
}

func (s *Shell) isPrimaryServerTeamProject(projectID string) bool {
	if !project.TeamProjectID(projectID) {
		return false
	}
	if s == nil {
		return true
	}
	if _, sharedHere := s.LANProjectShareInfo(projectID); sharedHere {
		return false
	}
	originServerID := ""
	if s.mem != nil {
		slug := s.mem.ResolveProjectAlias(projectID)
		if pm, err := s.mem.GetProject(slug); err == nil && pm.Origin != nil {
			originServerID = strings.TrimSpace(pm.Origin.ServerID)
		}
	}
	t := s.teamProjects()
	if originServerID == "" && t != nil {
		if hc, ok := t.HostConnFor(projectID); ok {
			originServerID = strings.TrimSpace(hc.ServerID)
		}
	}
	_, dir := s.teamCore()
	cfg := control.LoadServerClient(dir)
	primarySID := strings.TrimSpace(cfg.ServerID)
	if primarySID == "" && t != nil {
		primarySID = strings.TrimSpace(t.Conn().ServerID)
	}
	if originServerID != "" {
		if peer, ok := cfg.PeerByServerID(originServerID); ok && (peer.LANOnly || peer.ServerID != primarySID) {
			return false
		}
		if primarySID != "" && originServerID != primarySID {
			return false
		}
		if primarySID == "" && len(cfg.Peers) > 0 {
			return false
		}
	}
	if t != nil {
		if hc, ok := t.HostConnFor(projectID); ok && hc.ServerID != "" && t.Conn().ServerID != "" && hc.ServerID != t.Conn().ServerID {
			return false
		}
		if !t.Connected() && len(t.Peers()) > 0 {
			return false
		}
	}
	return true
}

func (s *Shell) renderProjectLANShareButton(p memory.ProjectMeta, scope string) {
	if scope == "isolated" {
		return
	}
	rt := lanCollab(s)
	_, active := s.LANProjectShareInfo(p.ID)
	lbl := s.tr("共享", "Share")
	if active {
		lbl = s.tr("共享中", "Sharing")
	}
	s.consoleQuietBtn("cp-lan-share-btn-"+p.ID, lbl, func() {
		rt.modalProjID = p.ID
		rt.shareErr = ""
		if s.isPrimaryServerTeamProject(p.ID) {
			st := teamProj(s)
			st.membersOpen = p.ID
			st.mu.Lock()
			st.usersAt = time.Time{}
			st.mu.Unlock()
		}
		s.invalidate()
	})
}

func (s *Shell) renderTeamProjectShareModal(p memory.ProjectMeta, closeModal func()) {
	inf, hasInfo := s.teamProjectInfo(p.ID)
	s.consoleModalDialog(
		"cp-lan-share-modal",
		s.tr("项目成员与共享", "Members & Sharing"),
		s.tr("管理团队项目成员权限、离线副本与协作方式。", "Manage team project members, roles, and offline access."),
		540,
		closeModal,
		func() {
			if hasInfo {
				ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
					s.consolePill(s.tr("你的身份：", "Role: ")+s.roleLabel(inf.MyRole), theme.SurfaceContainer, theme.Ink2)
					if o := inf.Origin; o != nil {
						syncTxt := s.tr("尚未同步", "Not synced yet")
						if !o.SyncedAt.IsZero() {
							syncTxt = s.tr("同步于 ", "Synced ") + o.SyncedAt.Local().Format("01-02 15:04")
						}
						ui.Text(syncTxt).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
						ui.Spacer()
						pinLbl := s.tr("保留离线副本", "Keep Offline Copy")
						if o.Pinned {
							pinLbl = s.tr("已保留离线副本 ✓", "Kept Offline ✓")
						}
						pinned := o.Pinned
						s.consoleQuietBtn("cp-team-pin-btn", pinLbl, func() {
							if t := s.teamProjects(); t != nil {
								ctx, cancel := teamCtx(2 * time.Minute)
								defer cancel()
								if _, err := t.Pin(ctx, p.ID, !pinned); err != nil {
									s.viewsSetNotice(s.teamErrText(err))
								}
								s.invalidate()
							}
						})
					}
				})
				s.collabWriteMode(p)
				if inf.MyRole.CanManage() {
					teamProj(s).membersOpen = p.ID
					s.teamMemberManager(p)
				} else if len(inf.Members) > 0 {
					ui.Column().Style(style.Gap(6), style.Padding(6, 0, 0, 0)).Children(func() {
						ui.Text(fmt.Sprintf(s.tr("项目成员（%d）", "Members (%d)"), len(inf.Members))).
							Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
						for _, m := range inf.Members {
							ui.Row().Key("cp-ro-mem-"+m.UID).Style(
								style.Padding(6, 10), style.Radius(8), style.Background(theme.Paper2), style.Align(style.Center), style.Gap(8),
							).Children(func() {
								ui.Text(memberName(m)).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
								ui.Text("@"+m.Handle).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1))
								ui.Text(s.roleLabel(m.Role)).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
							})
						}
					})
				}
			} else {
				ui.Text(s.tr("当前离线，连接团队服务器后可管理成员与角色。", "Offline — connect to the team server to manage members and roles.")).
					Style(style.FontSize(12), style.TextColor(theme.Ink3))
			}
			modalFooter(func() {
				s.consolePrimaryBtn("cp-team-share-close", s.tr("完成", "Done"), closeModal)
			})
		},
	)
}

func (s *Shell) renderProjectLANShareModal(p memory.ProjectMeta) {
	rt := lanCollab(s)
	if rt.modalProjID != p.ID {
		return
	}
	closeModal := func() {
		rt.modalProjID = ""
		rt.shareErr = ""
		s.invalidate()
	}
	if s.isPrimaryServerTeamProject(p.ID) {
		s.renderTeamProjectShareModal(p, closeModal)
		return
	}
	share, active := s.LANProjectShareInfo(p.ID)

	s.consoleModalDialog(
		"cp-lan-share-modal",
		s.tr("共享此项目", "Share This Project"),
		s.tr("无需部署服务器，直接将项目共享给同局域网成员（仅同步项目文件与讨论，不开放本机终端执行权限）。", "Share this project over LAN (syncs project files and discussion only; never grants remote shell execution on your Mac)."),
		540,
		closeModal,
		func() {
			if rt.shareErr != "" {
				ui.Text(rt.shareErr).Style(style.FontSize(12), style.TextColor(theme.ErrFg))
			}

			roleIdx := 0
			if rt.shareRole == "viewer" {
				roleIdx = 1
			}
			s.consoleSegmented("cp-lan-role-seg", []string{
				s.tr("可协作编辑 (Editor)", "Collaborator (Editor)"),
				s.tr("只读审阅 (Viewer)", "Read-Only (Viewer)"),
			}, roleIdx, func(i int) {
				if i == 1 {
					rt.shareRole = "viewer"
				} else {
					rt.shareRole = "editor"
				}
				s.invalidate()
			})

			if active {
				ui.Column().Key("cp-lan-links-box").Style(
					style.Width(style.Fill), style.Padding(10, 12), style.Radius(12), style.Gap(8),
					style.Background(theme.Paper2),
				).Children(func() {
					ui.Text(s.tr("1. Agent Lite 客户端邀请链接（自签 TLS 证书指纹已锁定）：", "1. Native Agent Lite Invite Link (Pinned TLS):")).
						Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
					s.teamCopyRow("cp-lan-inv-uri", share.InviteLink)

					if share.WebCollabURL != "" {
						ui.Text(s.tr("2. 免安装浏览器访客入口（零证书报错，打开即协作）：", "2. Zero-Install Browser Guest Portal:")).
							Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
						s.teamCopyRow("cp-lan-web-url", share.WebCollabURL)
					}
					if ip := lanhub.PrimaryLANIPv4(); ip != "" {
						ui.Text(fmt.Sprintf(s.tr("本机局域网 IP：%s · TLS 指纹：%s", "LAN IP: %s · TLS Pin: %s"), ip, clipMiddle(share.TLSFingerprint, 26))).
							Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
					}
				})
			}

			// Show live incoming A2A Knock requests right inside the project share modal too!
			s.renderA2AKnockApprovalRows()

			modalFooter(func() {
				if active {
					if s.teamConnected() {
						s.consoleQuietBtn("cp-lan-promote", s.tr("☁️ 一键迁移至团队服务器", "☁️ Promote to Team Server"), func() {
							if rt.shareBusy {
								return
							}
							rt.shareBusy = true
							s.invalidate()
							go func() {
								ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
								defer cancel()
								inf, err := s.PromoteLANProjectToTeamServer(ctx, p.ID)
								s.onMain(func() {
									rt.shareBusy = false
									if err != nil {
										rt.shareErr = err.Error()
									} else {
										rt.modalProjID = ""
										s.console.activeProjectID = inf.ID
										s.viewsSetNotice(s.tr("已将局域网项目无缝迁移至团队服务器，同伴副本将自动跟随切换！", "Promoted LAN project to Dedicated Team Server!"))
									}
									s.invalidate()
								})
							}()
						})
					}
					s.consoleQuietBtn("cp-lan-stop", s.tr("停止共享", "Stop Sharing"), func() {
						go func() {
							ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
							defer cancel()
							_ = s.UnshareProjectOnLAN(ctx, p.ID)
							s.onMain(func() {
								rt.modalProjID = ""
								s.viewsSetNotice(s.tr("已关闭该项目的局域网共享", "Stopped LAN sharing for this project"))
								s.invalidate()
							})
						}()
					})
				}
				s.consoleQuietBtn("cp-lan-close", s.tr("关闭", "Close"), closeModal)
				btnLbl := s.tr("开启局域网共享", "Start LAN Share")
				if active {
					btnLbl = s.tr("刷新邀请链接", "Refresh Links")
				}
				if rt.shareBusy {
					btnLbl = s.tr("处理中…", "Working…")
				}
				s.consolePrimaryBtn("cp-lan-go", btnLbl, func() {
					if rt.shareBusy {
						return
					}
					rt.shareBusy = true
					rt.shareErr = ""
					role := rt.shareRole
					run := func() (LANProjectShareStatus, error) {
						ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
						defer cancel()
						return s.ShareProjectOnLAN(ctx, p.ID, role)
					}
					if s.team.inline {
						res, err := run()
						rt.shareBusy = false
						if err != nil {
							rt.shareErr = err.Error()
						} else if res.ProjectID != "" && res.ProjectID != p.ID {
							s.console.activeProjectID = res.ProjectID
							rt.modalProjID = res.ProjectID
						}
						s.invalidate()
						return
					}
					s.invalidate()
					go func() {
						res, err := run()
						s.onMain(func() {
							rt.shareBusy = false
							if err != nil {
								rt.shareErr = err.Error()
							} else if res.ProjectID != "" && res.ProjectID != p.ID {
								s.console.activeProjectID = res.ProjectID
								rt.modalProjID = res.ProjectID
							}
							s.invalidate()
						})
					}()
				})
			})
		},
	)
}

func clipMiddle(str string, maxLen int) string {
	if len(str) <= maxLen || maxLen < 10 {
		return str
	}
	half := (maxLen - 1) / 2
	return str[:half] + "…" + str[len(str)-half:]
}

// ==================== PROJECT CO-CREATION ROOM & PARALLEL TASK RUNS ====================

func (s *Shell) localRoomBoardPath(projID string) string {
	p := s.claudeProjectConfigPath(projID)
	if p == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(p), "room_board.json")
}

func (s *Shell) loadLocalRoomBoard(projID string) localRoomBoard {
	var b localRoomBoard
	p := s.localRoomBoardPath(projID)
	if p == "" {
		return b
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return b
	}
	_ = json.Unmarshal(raw, &b)
	return b
}

func (s *Shell) saveLocalRoomBoard(projID string, b localRoomBoard) error {
	p := s.localRoomBoardPath(projID)
	if p == "" {
		return errors.New("project workspace unavailable")
	}
	b.Version = 1
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o600)
}

// ListProjectRoomState fetches ordered Co-Creation Room messages and parallel TaskRuns.
func (s *Shell) ListProjectRoomState(ctx context.Context, projectID string) ([]project.RoomMessage, []project.TaskRun, error) {
	if project.TeamProjectID(projectID) {
		if t := s.teamProjects(); t != nil && t.AnyConnected() {
			msgs, merr := t.RoomMessages(ctx, projectID, project.DefaultRoomID, 0, 120)
			runs, rerr := t.TaskRuns(ctx, projectID)
			if merr != nil {
				return msgs, runs, merr
			}
			return msgs, runs, rerr
		}
	}
	b := s.loadLocalRoomBoard(projectID)
	return b.Messages, b.TaskRuns, nil
}

// PostProjectRoomMessage posts a human/agent message into the project's Co-Creation
// Room and spawns a parallel TaskRun record whenever `@agent` is mentioned.
func (s *Shell) PostProjectRoomMessage(ctx context.Context, projectID, body string, touches []string) (project.RoomPostResult, error) {
	return s.postProjectRoomMessage(ctx, projectID, body, touches, roomTaskOptions{})
}

func callsRoomAgent(mentions []project.RoomMention) bool {
	return slices.ContainsFunc(mentions, func(m project.RoomMention) bool { return m.Kind == project.MentionAgent })
}

func (s *Shell) postProjectRoomMessage(ctx context.Context, projectID, body string, touches []string, options roomTaskOptions) (project.RoomPostResult, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return project.RoomPostResult{}, errors.New("message body is empty")
	}
	mentions := project.ParseRoomMentions(body)
	wantsAgent := callsRoomAgent(mentions)

	if project.TeamProjectID(projectID) {
		if t := s.teamProjects(); t != nil && t.AnyConnected() {
			in := project.RoomMessageInput{
				RoomID:       project.DefaultRoomID,
				Body:         body,
				SpawnTaskRun: wantsAgent,
				Touches:      touches,
			}
			if wantsAgent && options.restricted {
				in.RestrictSession = true
				in.SessionMembers = options.members
			}
			res, err := t.PostRoomMessage(ctx, projectID, in)
			if err == nil {
				s.markProjectRoomStale(projectID)
			}
			return res, err
		}
		if wantsAgent && options.restricted {
			// Never publish through an unscoped fallback after a restricted request.
			return project.RoomPostResult{}, project.ErrOffline
		}
	}

	// Local project Co-Creation Room board
	me := s.shellLocalMember()
	now := time.Now().UTC()
	b := s.loadLocalRoomBoard(projectID)
	seq := int64(len(b.Messages) + 1)
	msg := project.RoomMessage{
		ID:          "rm-" + control.NewULID(now)[:12],
		ProjectID:   projectID,
		RoomID:      project.DefaultRoomID,
		Seq:         seq,
		Author:      "@" + strings.TrimPrefix(me.Handle, "@"),
		DisplayName: me.DisplayName,
		AuthorKind:  "human",
		Body:        body,
		Mentions:    mentions,
		CreatedAt:   now,
	}
	var tr *project.TaskRun
	if wantsAgent {
		title := body
		if r := []rune(title); len(r) > 48 {
			title = string(r[:48]) + "…"
		}
		var wiID string
		var claimEpoch int64
		var overlaps []string
		if len(touches) > 0 {
			if cr, cerr := s.ClaimProjectWork(ctx, mcpserver.ProjectWorkRequest{
				ProjectID:    projectID,
				Title:        title,
				Touches:      touches,
				ThreadID:     "room:" + msg.ID,
				LeaseMinutes: 30,
			}); cerr == nil && !cr.Conflict {
				wiID = cr.Item.ID
				claimEpoch = cr.Item.ClaimEpoch
				overlaps = cr.OverlapWarnings
			}
		}
		run := project.TaskRun{
			ID:              "tr-" + control.NewULID(now)[:12],
			ProjectID:       projectID,
			RoomID:          project.DefaultRoomID,
			SourceMsgID:     msg.ID,
			SourceMsgSeq:    msg.Seq,
			Title:           title,
			Prompt:          body,
			RequestedBy:     msg.Author,
			Status:          project.TaskRunQueued,
			WorkItemID:      wiID,
			ClaimEpoch:      claimEpoch,
			Touches:         append([]string(nil), touches...),
			OverlapWarnings: overlaps,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		msg.TaskRunID = run.ID
		b.TaskRuns = append(b.TaskRuns, run)
		tr = &run
	}
	b.Messages = append(b.Messages, msg)
	if err := s.saveLocalRoomBoard(projectID, b); err != nil {
		return project.RoomPostResult{}, err
	}
	s.markProjectRoomStale(projectID)
	return project.RoomPostResult{Message: msg, TaskRun: tr}, nil
}

// TransitionProjectTaskRun updates a parallel TaskRun's state (e.g. queued -> running -> landed).
func (s *Shell) TransitionProjectTaskRun(ctx context.Context, projectID, runID, nextStatus, summary string) (project.TaskRun, error) {
	runner := "@" + strings.TrimPrefix(s.shellLocalMember().Handle, "@")
	if project.TeamProjectID(projectID) {
		if t := s.teamProjects(); t != nil && t.AnyConnected() {
			tr, err := t.UpdateTaskRun(ctx, projectID, runID, project.TaskRunUpdate{
				StartIfQueued: nextStatus == project.TaskRunRunning,
				Status:        nextStatus,
				RunnerNode:    runner,
				Summary:       summary,
			})
			if err == nil {
				s.markProjectRoomStale(projectID)
			}
			return tr, err
		}
		return project.TaskRun{}, project.ErrOffline
	}
	b := s.loadLocalRoomBoard(projectID)
	for i := range b.TaskRuns {
		if b.TaskRuns[i].ID == runID {
			b.TaskRuns[i].Status = nextStatus
			b.TaskRuns[i].RunnerNode = runner
			if summary != "" {
				b.TaskRuns[i].Summary = summary
			}
			b.TaskRuns[i].UpdatedAt = time.Now().UTC()
			if nextStatus == project.TaskRunLanded && b.TaskRuns[i].WorkItemID != "" {
				_, _ = s.ReleaseProjectWork(ctx, mcpserver.ProjectWorkRequest{
					ProjectID:  projectID,
					ItemID:     b.TaskRuns[i].WorkItemID,
					NextStatus: project.WorkDone,
				})
			}
			_ = s.saveLocalRoomBoard(projectID, b)
			s.markProjectRoomStale(projectID)
			return b.TaskRuns[i], nil
		}
	}
	return project.TaskRun{}, project.ErrNotFound
}

func (s *Shell) ensureProjectRoomLoaded(projID string) *projectRoomCache {
	rt := lanCollab(s)
	rt.mu.Lock()
	c := rt.roomCaches[projID]
	if c == nil {
		c = &projectRoomCache{}
		rt.roomCaches[projID] = c
	}
	revision := c.revision
	needLoad := !c.busy && (!c.loaded || time.Since(c.loadedAt) > 6*time.Second)
	if needLoad && !s.team.inline && project.TeamProjectID(projID) {
		c.busy = true
	}
	rt.mu.Unlock()

	if !needLoad {
		return c
	}
	apply := func(msgs []project.RoomMessage, runs []project.TaskRun, primary bool, err error) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		c.busy = false
		// A role change can arrive during a GET. Discard the old projection
		// and keep the cache stale so the next frame requests current rights.
		if c.revision != revision {
			return
		}
		c.messages, c.taskRuns, c.primary = msgs, runs, primary
		c.err = ""
		if err != nil {
			c.err = err.Error()
		}
		c.loaded, c.loadedAt = true, time.Now()
	}
	if s.team.inline || !project.TeamProjectID(projID) {
		msgs, runs, err := s.ListProjectRoomState(context.Background(), projID)
		apply(msgs, runs, s.isPrimaryServerTeamProject(projID), err)
		return c
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		msgs, runs, err := s.ListProjectRoomState(ctx, projID)
		primary := s.isPrimaryServerTeamProject(projID)
		s.onMain(func() { apply(msgs, runs, primary, err) })
	}()
	return c
}

func (s *Shell) projectRoomBadgeCount(projID string) int {
	rt := lanCollab(s)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	c := rt.roomCaches[projID]
	if c == nil {
		return 0
	}
	active := 0
	for _, tr := range c.taskRuns {
		switch tr.Status {
		case project.TaskRunQueued, project.TaskRunRunning, project.TaskRunReady, project.TaskRunNeedsRebase, project.TaskRunNeedsDecision:
			active++
		}
	}
	return active
}

func (s *Shell) projectHasSavedRoomMessages(projID string) bool {
	rt := lanCollab(s)
	rt.mu.Lock()
	if c := rt.roomCaches[projID]; c != nil && c.loaded {
		has := len(c.messages) > 0 || len(c.taskRuns) > 0
		rt.mu.Unlock()
		return has
	}
	rt.mu.Unlock()
	if project.TeamProjectID(projID) {
		return false
	}
	b := s.loadLocalRoomBoard(projID)
	return len(b.Messages) > 0 || len(b.TaskRuns) > 0
}

// projectShouldShowRoomTab reports whether the right pane should show the
// shared "讨论" tab: hidden on solo personal/private projects unless already
// shared or carrying saved discussion history.
func (s *Shell) projectShouldShowRoomTab(p memory.ProjectMeta) bool {
	if s.projectHasSavedRoomMessages(p.ID) {
		return true
	}
	if viewsExt(s).projectScope(p) == "isolated" {
		return false
	}
	if project.TeamProjectID(p.ID) {
		return true
	}
	if _, active := s.LANProjectShareInfo(p.ID); active {
		return true
	}
	return len(s.projectMembersFor(p)) > 1
}

func taskRunStatusPill(s *Shell, status string) (string, style.Color, style.Color) {
	switch status {
	case project.TaskRunQueued:
		return s.tr("等待执行", "Waiting"), theme.Paper3, theme.Ink2
	case project.TaskRunRunning:
		return s.tr("进行中", "Running"), theme.RunBg, theme.RunFg
	case project.TaskRunReady, project.TaskRunLanding, project.TaskRunLanded:
		return s.tr("已完成", "Done"), theme.OkBg, theme.OkFg
	case project.TaskRunNeedsRebase, project.TaskRunNeedsDecision:
		return s.tr("等你决定", "Needs You"), theme.WaitBg, theme.WaitFg
	case project.TaskRunFailed:
		return s.tr("失败", "Failed"), theme.ErrBg, theme.ErrFg
	default:
		return status, theme.Paper3, theme.Ink3
	}
}

func (s *Shell) startRoomTaskRunOnThisMac(ctx context.Context, projID string, tr project.TaskRun) error {
	return s.startRoomTaskRun(ctx, projID, tr, ProjTargetAuto)
}

func (s *Shell) startRoomTaskRun(ctx context.Context, projID string, tr project.TaskRun, target string) error {
	started, err := s.TransitionProjectTaskRun(ctx, projID, tr.ID, project.TaskRunRunning, s.tr("正在后台执行任务…", "Running in background task…"))
	if err != nil {
		s.markProjectRoomStale(projID)
		return err
	}
	if started.Status != project.TaskRunRunning {
		return errors.New(s.tr("任务状态已变化，请刷新后重试", "Task state changed. Refresh and try again."))
	}
	_, err = s.spawnProjectThreadForRun(mcpserver.ProjectThreadSpawnRequest{
		ProjectID: projID,
		Title:     started.Title,
		Prompt:    started.Prompt,
		Target:    target,
	}, promptMedia{}, tr.ID)
	if err != nil {
		reason := err.Error()
		if project.TeamProjectID(projID) {
			reason = s.tr("执行端未能启动任务", "Could not start on the execution device")
		}
		_, _ = s.TransitionProjectTaskRun(ctx, projID, tr.ID, project.TaskRunFailed, reason)
		return err
	}
	return nil
}

func (s *Shell) linkedThreadForTaskRun(runID string) string {
	if s == nil || strings.TrimSpace(runID) == "" {
		return ""
	}
	rt := lanCollab(s)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.threadByTaskRun[strings.TrimSpace(runID)]
}

// Resolve the member list on the hosting server, which can be a peer rather
// than the signed-in primary server. Opening the picker is the only trigger.
func (s *Shell) openRoomMemberPicker(pid string, c *projectRoomCache) {
	q := &roomMemberPicker{loading: true}
	c.picker = q
	c.options.restricted = true
	s.invalidate()
	t := s.teamProjects()
	work := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		var info project.Info
		err := project.ErrOffline
		if conn, ok := t.HostConnFor(pid); ok {
			info, err = project.NewClient(conn).Info(ctx, pid)
		}
		finish := func() {
			if c.picker != q {
				return
			}
			q.loading = false
			if err != nil {
				q.problem = s.teamErrText(err)
				return
			}
			for _, m := range info.Members {
				if m.UID != "" && m.UID != info.Me.UID {
					q.members = append(q.members, m)
				}
			}
		}
		if s.team.inline {
			finish()
		} else {
			s.onMain(finish)
		}
	}
	if s.team.inline {
		work()
	} else {
		go work()
	}
}

func (s *Shell) renderRoomTaskOptions(pid string, c *projectRoomCache, primary bool) {
	o := &c.options
	hint := func(t string) {
		ui.Text(t).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.LineHeight(1.4))
	}
	choice := func(key, label string, active bool, click func()) {
		if active {
			s.consoleTintedBtn(key, label, click)
		} else {
			s.consoleQuietBtn(key, label, click)
		}
	}
	ui.Column().Key("cp-room-options-"+pid).Style(style.Width(style.Fill), style.Padding(8, 14, 0, 14), style.Gap(4), style.NoShrink(true)).Children(func() {
		hint(s.tr("本条讨论和任务卡全项目可见。以下范围仅适用于后续会话。", "Everyone in the project sees this message and task card. Choose who can see the follow-up session."))
		ui.Row().Style(style.Align(style.Center), style.Wrap(true), style.Gap(5)).Children(func() {
			choice("cp-audience-all", s.tr("项目成员", "Project members"), !o.restricted, func() {
				o.restricted, o.members, c.picker = false, nil, nil
				s.invalidate()
			})
			choice("cp-audience-self", s.tr("仅发起人", "Creator only"), o.restricted && len(o.members) == 0, func() {
				o.restricted, o.members, c.picker = true, nil, nil
				s.invalidate()
			})
			label := s.tr("指定成员…", "Select members…")
			if len(o.members) > 0 {
				label = fmt.Sprintf(s.tr("指定成员 · %d", "Selected · %d"), len(o.members))
			}
			choice("cp-audience-members", label, len(o.members) > 0, func() {
				if c.picker != nil {
					c.picker = nil
					s.invalidate()
					return
				}
				s.openRoomMemberPicker(pid, c)
			})
			if primary {
				label := s.tr("本机执行，可转交", "Run locally to allow delegation")
				if o.local {
					label = "✓ " + label
				}
				choice("cp-room-local", label, o.local, func() { o.local = !o.local; s.invalidate() })
			}
		})
		if q := c.picker; q != nil {
			switch {
			case q.loading:
				hint(s.tr("读取成员…", "Loading members…"))
			case q.problem != "":
				hint(q.problem)
				s.consoleQuietBtn("cp-audience-retry", s.tr("重新加载成员", "Reload members"), func() { s.openRoomMemberPicker(pid, c) })
			case len(q.members) == 0:
				hint(s.tr("暂无其他项目成员", "No other members"))
			default:
				ui.ScrollView().Key("cp-audience-list-"+pid).Style(style.Width(style.Fill), style.MaxHeight(120)).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(4)).Children(func() {
						for _, member := range q.members {
							uid := member.UID
							label := "@" + strings.TrimPrefix(member.Handle, "@")
							if !member.Role.CanEdit() {
								label += s.tr(" · 只读", " · Read only")
							}
							selected := slices.Contains(o.members, uid)
							if selected {
								label = "✓ " + label
							}
							choice("cp-select-"+uid, label, selected, func() {
								if i := slices.Index(o.members, uid); i >= 0 {
									o.members = slices.Delete(o.members, i, i+1)
								} else {
									o.members = append(o.members, uid)
								}
								s.invalidate()
							})
						}
					})
				})
			}
		}
	})
}

func (s *Shell) renderClaudeProjectRoomTab(p memory.ProjectMeta, cfg ClaudeProjectConfig) {
	if v := lanCollab(s).sessionPanel; v != nil && v.pid == p.ID {
		ui.Dynamic(func() {
			if v.redraw != nil {
				_ = v.redraw.Get()
			}
			s.renderTaskSession(v, cfg)
		})
		return
	}
	accent := s.consoleAccent()
	rt := lanCollab(s)
	cache := s.ensureProjectRoomLoaded(p.ID)
	rt.mu.Lock()
	msgs := append([]project.RoomMessage(nil), cache.messages...)
	runs := append([]project.TaskRun(nil), cache.taskRuns...)
	roomErr, primary, loaded := cache.err, cache.primary, cache.loaded
	rt.mu.Unlock()
	if !loaded || roomErr != "" {
		// The public card survives access changes. Assignment is session-only.
		for i := range runs {
			runs[i].AssignedToMe = false
			runs[i].Assignee, runs[i].AssigneeHandle = "", ""
		}
	}
	team := project.TeamProjectID(p.ID)

	runByID := map[string]project.TaskRun{}
	for _, tr := range runs {
		runByID[tr.ID] = tr
	}

	ui.Column().Key("cp-room-tab-"+p.ID).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	).Children(func() {
		// Top strip: concise room summary + refresh
		ui.Row().Style(
			style.Padding(8, 14), style.Align(style.Center), style.Gap(8),
			style.Background(theme.Surface), style.NoShrink(true),
		).Children(func() {
			heading := s.tr("所有成员可见 · 输入 @agent 可交代共享任务", "Visible to all members · @agent starts a shared task")
			if cache.showMine {
				heading = s.tr("我负责的任务", "Tasks assigned to me")
			}
			ui.Text(heading).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0))
			if team {
				label := s.tr("我负责的", "Assigned to me")
				if cache.showMine {
					label = s.tr("全部讨论", "All discussions")
				}
				s.consoleQuietBtn("cp-room-mine", label, func() { cache.showMine = !cache.showMine; s.markProjectRoomStale(p.ID); s.invalidate() })
			}
			s.consoleQuietBtn("cp-room-refresh", s.tr("刷新", "Refresh"), func() {
				s.markProjectRoomStale(p.ID)
				s.invalidate()
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		if roomErr != "" {
			ui.Box().Style(style.Padding(6, 14), style.Background(theme.ErrBg), style.NoShrink(true)).Children(func() {
				ui.Text(roomErr).Style(style.FontSize(11.5), style.TextColor(theme.ErrFg))
			})
		}

		if cache.showMine {
			ui.ScrollView().Key("cp-room-mine-"+p.ID).TrackScroll(s.roomScrollFor(p.ID+":mine")).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(12, 14), style.Gap(10)).Children(func() {
					// The server filters assignment by this user's current session access.
					// Never infer it from public discussion text, handles or local threads.
					anyMine := false
					for i := len(runs) - 1; i >= 0; i-- {
						run := runs[i]
						if run.AssignedToMe {
							s.renderInlineTaskRunCard(p.ID, run)
							anyMine = true
						}
					}
					if !anyMine && roomErr == "" {
						label := s.tr("暂无你负责的任务", "No tasks assigned to you")
						if !loaded {
							label = s.tr("正在获取任务…", "Loading tasks…")
						}
						ui.Text(label).Style(style.FontSize(12), style.TextColor(theme.Ink2))
					}
				})
			})
			return
		}
		// Messages + Inline Task cards feed
		sv := ui.ScrollView().Key("cp-room-sv-"+p.ID).TrackScroll(s.roomScrollFor(p.ID)).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		)
		sv.Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(12, 14, 20, 14), style.Gap(10)).Children(func() {
				if len(msgs) == 0 && len(runs) == 0 {
					ui.Column().Key("cp-room-empty").Style(
						style.Width(style.Fill), style.Padding(20, 16), style.Radius(14), style.Gap(6),
						style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Text(s.tr("所有项目成员都能看到这里的讨论", "Shared Project Discussion")).
							Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("在这里和成员同步进展，或输入 @agent 交代一项大家都看得到的任务。\n平时你自己的思考和草稿，直接在左侧「项目助手」聊就行（仅你自己可见）。", "Discuss progress with teammates, or mention @agent to assign a shared task.\nUse the left Project Assistant for your own private exploration.")).
							Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
					})
				}

				for _, m := range msgs {
					m := m
					ui.Column().Key("cp-rmsg-"+m.ID).Style(
						style.Width(style.Fill), style.Padding(10, 12), style.Radius(12), style.Gap(6),
						style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
							who := strings.TrimSpace(m.DisplayName)
							if who == "" {
								who = m.Author
							}
							ui.Text(who).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
							ui.Text(m.Author).Style(style.Font(mono), style.FontSize(11), style.TextColor(accent.Primary))
							if m.AuthorKind == "agent" {
								s.consolePill("✦ AI", accent.Container, accent.OnContainer)
							}
							ui.Spacer()
							if !m.CreatedAt.IsZero() {
								ui.Text(m.CreatedAt.Local().Format("15:04")).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
							}
						})
						ui.Text(m.Body).Style(style.FontSize(12.5), style.LineHeight(1.48), style.TextColor(theme.Ink))

						if m.TaskRunID != "" {
							if tr, ok := runByID[m.TaskRunID]; ok {
								s.renderInlineTaskRunCard(p.ID, tr)
							}
						}
					})
				}
			})
		})

		// Clean single-row composer at bottom of 讨论
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
		draftKey := "cp:room:in:" + p.ID
		curDraft := rt.roomDrafts[p.ID]

		draft := s.strSig(draftKey, &curDraft)
		if team && !cache.posting {
			ui.Dynamic(func() {
				if callsRoomAgent(project.ParseRoomMentions(draft.Get())) {
					s.renderRoomTaskOptions(p.ID, cache, primary)
				}
			})
		}
		submitMsg := func() {
			txt := strings.TrimSpace(draft.Peek())
			if txt == "" || cache.posting {
				return
			}
			cache.posting = true
			s.invalidate()
			options := cache.options
			options.members = slices.Clone(options.members)
			target := ProjTargetAuto
			if primary && options.local {
				target = ProjTargetLocal
			}
			work := func() {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				res, err := s.postProjectRoomMessage(ctx, p.ID, txt, nil, options)
				posted := err == nil
				// Auto-start only the task this user just posted.
				if posted && res.TaskRun != nil {
					err = s.startRoomTaskRun(ctx, p.ID, *res.TaskRun, target)
				}
				finish := func() {
					cache.posting = false
					if posted && strings.TrimSpace(draft.Peek()) == txt {
						s.setStr(draftKey, &curDraft, "")
						rt.roomDrafts[p.ID] = ""
						cache.options, cache.picker = roomTaskOptions{}, nil
					}
					if err != nil {
						s.viewsSetNotice(err.Error())
					}
					s.invalidate()
				}
				if s.team.inline || !team {
					finish()
				} else {
					s.onMain(finish)
				}
			}
			if s.team.inline || !team {
				work()
			} else {
				go work()
			}
		}

		ui.Row().Key("cp-room-composer").Style(
			style.Width(style.Fill), style.Padding(10, 14), style.Gap(8), style.Align(style.Center),
			style.Background(theme.Surface), style.NoShrink(true),
		).Children(func() {
			s.consoleQuietBtn("cp-rm-ins-agent", "@agent", func() {
				cur := s.strSig(draftKey, &curDraft).Peek()
				if cur != "" && !strings.HasSuffix(cur, " ") {
					cur += " "
				}
				next := cur + "@agent "
				rt.roomDrafts[p.ID] = next
				s.setStr(draftKey, &curDraft, next)
				s.invalidate()
			})
			s.bindInput(draftKey, &curDraft, func(v string) { rt.roomDrafts[p.ID] = v }).
				Placeholder(s.tr("发给项目成员，或 @agent 交代任务…", "Message members, or @agent to start a task…")).
				OnSubmit(submitMsg).Key("in-cp-room-msg-"+p.ID).
				Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
			if cache.posting {
				ui.Text(s.tr("发送中…", "Sending…")).Style(style.TextColor(theme.Ink2), style.FontSize(12))
			} else {
				s.consolePrimaryBtn("btn-cp-room-send", s.tr("发送", "Send"), submitMsg)
			}
		})
	})
}

func (s *Shell) renderInlineTaskRunCard(projID string, tr project.TaskRun) {
	lbl, bg, fg := taskRunStatusPill(s, tr.Status)
	linkedSess := s.linkedThreadForTaskRun(tr.ID)
	if linkedSess != "" && (s.sessionByID(linkedSess) == nil || s.projectIDForSession(linkedSess) != projID) {
		linkedSess = ""
	}
	ui.Column().Key("cp-tr-card-"+tr.ID).Style(
		style.Width(style.Fill), style.Padding(9, 11), style.Radius(10), style.Gap(5),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			s.consolePill(lbl, bg, fg)
			ui.Text(tr.Title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			if tr.AssigneeHandle != "" {
				ui.Text(s.tr("负责人 · @", "Assignee · @")+strings.TrimPrefix(tr.AssigneeHandle, "@")).Style(style.FontSize(11), style.TextColor(theme.Ink2))
			}
			if tr.RunnerNode != "" {
				ui.Text(tr.RunnerNode).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
			}
		})
		if len(tr.OverlapWarnings) > 0 {
			ui.Box().Style(style.Padding(4, 8), style.Radius(6), style.Background(theme.WaitBg)).Children(func() {
				ui.Text("⚠ "+strings.Join(tr.OverlapWarnings, " · ")).
					Style(style.FontSize(11), style.TextColor(theme.WaitFg))
			})
		}
		if tr.Summary != "" {
			ui.Text(tr.Summary).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
		}

		if project.TeamProjectID(projID) || tr.Status == project.TaskRunQueued || linkedSess != "" {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				if project.TeamProjectID(projID) {
					s.consolePrimaryBtn("cp-tr-session-"+tr.ID, s.tr("进入协作会话", "Open shared session"), func() {
						s.openTaskSession(projID, tr.ID)
					})
				}
				// Remote member or browser guest @agent tasks require 1-click confirmation before running locally
				if tr.Status == project.TaskRunQueued {
					s.consoleTintedBtn("cp-tr-start-"+tr.ID, s.tr("开始执行", "Start Task"), func() {
						runStart := func() error {
							ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
							defer cancel()
							return s.startRoomTaskRunOnThisMac(ctx, projID, tr)
						}
						if s.team.inline || !project.TeamProjectID(projID) {
							if err := runStart(); err != nil {
								s.viewsSetNotice(err.Error())
							}
							s.invalidate()
							return
						}
						go func() {
							err := runStart()
							s.onMain(func() {
								if err != nil {
									s.viewsSetNotice(err.Error())
								}
								s.invalidate()
							})
						}()
					})
				}
				if linkedSess != "" {
					s.consoleQuietBtn("cp-tr-open-"+tr.ID, s.tr("查看任务 →", "View Task →"), func() {
						st := cpUI(s)
						st.rightTab = "tasks"
						st.openThreadID = linkedSess
						s.projectTabSetter(projID)("tasks")
						s.invalidate()
					})
				}
			})
		}
	})
}

func (s *Shell) linkRoomTaskRunThread(projID, taskRunID, sessionID string) {
	if s == nil || strings.TrimSpace(taskRunID) == "" || strings.TrimSpace(sessionID) == "" {
		return
	}
	rt := lanCollab(s)
	rt.mu.Lock()
	if rt.taskRunByThread == nil {
		rt.taskRunByThread = map[string]string{}
	}
	if rt.threadByTaskRun == nil {
		rt.threadByTaskRun = map[string]string{}
	}
	rt.taskRunByThread[strings.TrimSpace(sessionID)] = strings.TrimSpace(projID) + "\x00" + strings.TrimSpace(taskRunID)
	rt.threadByTaskRun[strings.TrimSpace(taskRunID)] = strings.TrimSpace(sessionID)
	rt.mu.Unlock()
}

func (s *Shell) completeLinkedRoomTaskRunAsync(projID, sessionID string, aborted, failed, waiting bool, summary string) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	rt := lanCollab(s)
	rt.mu.Lock()
	raw, ok := rt.taskRunByThread[strings.TrimSpace(sessionID)]
	if ok && !waiting {
		delete(rt.taskRunByThread, strings.TrimSpace(sessionID))
	}
	rt.mu.Unlock()
	if !ok || raw == "" {
		return
	}
	pid, runID, found := strings.Cut(raw, "\x00")
	if !found || runID == "" {
		return
	}
	if pid == "" {
		pid = projID
	}
	next := project.TaskRunLanded
	switch {
	case aborted || failed:
		next = project.TaskRunFailed
	case waiting:
		next = project.TaskRunNeedsDecision
	}
	note := strings.TrimSpace(summary)
	if project.TeamProjectID(pid) {
		note = s.tr("执行详情请进入协作会话查看", "See the shared session for details")
	}
	if note == "" {
		note = s.tr("任务已完成", "Task completed")
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = s.TransitionProjectTaskRun(ctx, pid, runID, next, note)
		s.onMain(func() { s.invalidate() })
	}()
}
