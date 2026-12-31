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
	loaded   bool
	loadedAt time.Time
	busy     bool
	err      string
	messages []project.RoomMessage
	taskRuns []project.TaskRun
}

type shellLANCollabRuntime struct {
	mu           sync.Mutex
	lanHost         *serve.Host
	lanServerID     string
	sharedByProj    map[string]LANProjectShareStatus
	taskRunByThread map[string]string // sessionID -> taskRunID

	// UI state (touched on UI thread)
	modalProjID  string
	shareRole    string // "editor" | "viewer"
	shareBusy    bool
	shareErr     string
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
		s.consolePill(s.tr("🔒 仅本机隔离", "🔒 Local Vault"), theme.WaitBg, theme.WaitFg)
		return
	}
	if share, ok := s.LANProjectShareInfo(p.ID); ok && share.Active {
		s.consolePill(s.tr("📡 本机局域网共享中", "📡 Sharing on LAN"), theme.OkBg, theme.OkFg)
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
			s.consolePill(s.tr("📡 局域网同伴 · ", "📡 LAN Peer · ")+hostLbl, theme.SecContainer, theme.OnSecContainer)
			return
		}
		s.consolePill(s.tr("☁️ 团队项目 · 云端与本机协同", "☁️ Team Project · Cloud & Local"), accent.Container, accent.OnContainer)
		s.renderCloudRunnerBadge("cp-top-cloud-" + p.ID)
	}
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
	lbl := s.tr("📡 局域网共享", "📡 LAN Share")
	if active {
		lbl = s.tr("📡 共享设置", "📡 Sharing")
	}
	s.consoleQuietBtn("cp-lan-share-btn-"+p.ID, lbl, func() {
		rt.modalProjID = p.ID
		rt.shareErr = ""
		s.invalidate()
	})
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
	share, active := s.LANProjectShareInfo(p.ID)

	s.consoleModalDialog(
		"cp-lan-share-modal",
		s.tr("📡 局域网项目共创与免安装分享", "📡 Ad-Hoc LAN Project Sharing"),
		s.tr("无需独立部署服务器，直接将当前项目以受限安全沙箱共享给同局域网同伴（仅同步项目文件、共创房间与产物，绝不开放本机终端执行权限）。", "Share this project directly over LAN in restricted project-only mode (no remote shell or guest agent execution on your Mac)."),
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
						ui.Text(s.tr("2. 免安装浏览器访客入口（零证书报错，打开即共创）：", "2. Zero-Install Browser Guest Portal:")).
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
	body = strings.TrimSpace(body)
	if body == "" {
		return project.RoomPostResult{}, errors.New("message body is empty")
	}
	mentions := project.ParseRoomMentions(body)
	wantsAgent := false
	for _, m := range mentions {
		if m.Kind == "agent" {
			wantsAgent = true
			break
		}
	}

	if project.TeamProjectID(projectID) {
		if t := s.teamProjects(); t != nil && t.AnyConnected() {
			res, err := t.PostRoomMessage(ctx, projectID, project.RoomMessageInput{
				RoomID:       project.DefaultRoomID,
				Body:         body,
				SpawnTaskRun: wantsAgent,
				Touches:      touches,
			})
			if err == nil {
				s.markProjectRoomStale(projectID)
			}
			return res, err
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
				Status:     nextStatus,
				RunnerNode: runner,
				Summary:    summary,
			})
			if err == nil {
				s.markProjectRoomStale(projectID)
			}
			return tr, err
		}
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
	needLoad := !c.busy && (!c.loaded || time.Since(c.loadedAt) > 6*time.Second)
	if needLoad && !s.team.inline && project.TeamProjectID(projID) {
		c.busy = true
	}
	rt.mu.Unlock()

	if !needLoad {
		return c
	}
	if s.team.inline || !project.TeamProjectID(projID) {
		msgs, runs, err := s.ListProjectRoomState(context.Background(), projID)
		rt.mu.Lock()
		c.messages, c.taskRuns = msgs, runs
		if err != nil {
			c.err = err.Error()
		} else {
			c.err = ""
		}
		c.loaded, c.loadedAt = true, time.Now()
		rt.mu.Unlock()
		return c
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		msgs, runs, err := s.ListProjectRoomState(ctx, projID)
		s.onMain(func() {
			rt.mu.Lock()
			c.busy = false
			c.messages, c.taskRuns = msgs, runs
			if err != nil {
				c.err = err.Error()
			} else {
				c.err = ""
			}
			c.loaded, c.loadedAt = true, time.Now()
			rt.mu.Unlock()
			s.invalidate()
		})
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

func taskRunStatusPill(s *Shell, status string) (string, style.Color, style.Color) {
	switch status {
	case project.TaskRunQueued:
		return s.tr("排队中", "Queued"), theme.Paper3, theme.Ink2
	case project.TaskRunRunning:
		return s.tr("并行执行中", "Running"), theme.RunBg, theme.RunFg
	case project.TaskRunReady, project.TaskRunLanding:
		return s.tr("待合入", "Ready"), theme.SecContainer, theme.OnSecContainer
	case project.TaskRunLanded:
		return s.tr("已合入", "Landed"), theme.OkBg, theme.OkFg
	case project.TaskRunNeedsRebase:
		return s.tr("需变基 / 提案", "Needs Rebase"), theme.WaitBg, theme.WaitFg
	case project.TaskRunNeedsDecision:
		return s.tr("待拍板", "Needs Decision"), theme.WaitBg, theme.WaitFg
	case project.TaskRunFailed:
		return s.tr("失败", "Failed"), theme.ErrBg, theme.ErrFg
	default:
		return status, theme.Paper3, theme.Ink3
	}
}

func (s *Shell) renderClaudeProjectRoomTab(p memory.ProjectMeta, _ ClaudeProjectConfig) {
	accent := s.consoleAccent()
	rt := lanCollab(s)
	cache := s.ensureProjectRoomLoaded(p.ID)
	rt.mu.Lock()
	msgs := append([]project.RoomMessage(nil), cache.messages...)
	runs := append([]project.TaskRun(nil), cache.taskRuns...)
	roomErr := cache.err
	rt.mu.Unlock()

	runByID := map[string]project.TaskRun{}
	for _, tr := range runs {
		runByID[tr.ID] = tr
	}

	ui.Column().Key("cp-room-tab-"+p.ID).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	).Children(func() {
		// Top strip: room summary + refresh + quick LAN share trigger
		ui.Row().Style(
			style.Padding(8, 14), style.Align(style.Center), style.Gap(8),
			style.Background(theme.Surface), style.NoShrink(true),
		).Children(func() {
			ui.Text(s.tr("多人共创房间 · @Agent 自动拆分为并行任务卡", "Multiplayer Room · @Agent spawns parallel Task Runs")).
				Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1))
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

		// Messages + Inline TaskRun cards feed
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
						ui.Text(s.tr("欢迎来到多人项目共创房间", "Welcome to the Project Co-Creation Room")).
							Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("• 多位成员可同时发言讨论、@成员 或引用 @thing:产物ID；\n• 输入 @agent 交代修改任务时，系统会自动签发 30 分钟文件租约并生成并行「Task Run 状态卡」，互不阻塞。", "• Chat live with teammates and reference @thing:<id>;\n• Mention @agent to spawn non-blocking parallel Task Run cards with 30-min file leases.")).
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
								s.consolePill("✦ Agent", accent.Container, accent.OnContainer)
							}
							ui.Spacer()
							if !m.CreatedAt.IsZero() {
								ui.Text(m.CreatedAt.Local().Format("15:04:05")).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
							}
						})
						ui.Text(m.Body).Style(style.FontSize(12.5), style.LineHeight(1.48), style.TextColor(theme.Ink))

						if len(m.Mentions) > 0 {
							ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
								for idx, men := range m.Mentions {
									men := men
									pBg, pFg := theme.SurfaceLow, theme.Ink2
									if men.Kind == "agent" {
										pBg, pFg = accent.Container, accent.OnContainer
									} else if men.Kind == "thing" {
										pBg, pFg = theme.SecContainer, theme.OnSecContainer
									}
									ui.Box().Key(fmt.Sprintf("men-%s-%d", m.ID, idx)).Style(
										style.Padding(2, 8), style.Radius(999), style.Background(pBg),
									).Children(func() {
										ui.Text(men.Raw).Style(style.Font(mono), style.FontSize(10.5), style.FontWeight(600), style.TextColor(pFg))
									})
								}
							})
						}

						if m.TaskRunID != "" {
							if tr, ok := runByID[m.TaskRunID]; ok {
								s.renderInlineTaskRunCard(p.ID, tr)
							}
						}
					})
				}
			})
		})

		// Composer at bottom of Co-Creation Room
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
		draftKey := "cp:room:in:" + p.ID
		touchKey := "cp:room:touches:" + p.ID
		curDraft := rt.roomDrafts[p.ID]
		curTouches := rt.touchesDraft[p.ID]

		submitMsg := func() {
			txt := strings.TrimSpace(s.strSig(draftKey, &curDraft).Peek())
			if txt == "" {
				return
			}
			rawT := strings.TrimSpace(s.strSig(touchKey, &curTouches).Peek())
			var touches []string
			for _, part := range strings.Split(rawT, ",") {
				if clean := strings.TrimSpace(part); clean != "" {
					touches = append(touches, clean)
				}
			}
			s.setStr(draftKey, &curDraft, "")
			rt.roomDrafts[p.ID] = ""
			s.setStr(touchKey, &curTouches, "")
			rt.touchesDraft[p.ID] = ""

			runPost := func() error {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := s.PostProjectRoomMessage(ctx, p.ID, txt, touches)
				return err
			}
			if s.team.inline || !project.TeamProjectID(p.ID) {
				if err := runPost(); err != nil {
					s.viewsSetNotice(err.Error())
				}
				s.invalidate()
				return
			}
			go func() {
				err := runPost()
				s.onMain(func() {
					if err != nil {
						s.viewsSetNotice(err.Error())
					}
					s.invalidate()
				})
			}()
		}

		ui.Column().Key("cp-room-composer").Style(
			style.Width(style.Fill), style.Padding(10, 14), style.Gap(6),
			style.Background(theme.Surface), style.NoShrink(true),
		).Children(func() {
			// Quick mention chips (@agent, @thing) + optional touched file globs
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				insertToken := func(tok string) {
					cur := s.strSig(draftKey, &curDraft).Peek()
					if cur != "" && !strings.HasSuffix(cur, " ") {
						cur += " "
					}
					next := cur + tok + " "
					rt.roomDrafts[p.ID] = next
					s.setStr(draftKey, &curDraft, next)
					s.invalidate()
				}
				s.consoleQuietBtn("cp-rm-ins-agent", "+ @agent 派单", func() { insertToken("@agent") })
				s.consoleQuietBtn("cp-rm-ins-thing", "+ @thing 引用产物", func() { insertToken("@thing:OVERVIEW.md") })
				s.bindInput(touchKey, &curTouches, func(v string) { rt.touchesDraft[p.ID] = v }).
					Placeholder(s.tr("涉及路径租约（可选，如 docs/spec.md）", "Touched paths (optional, e.g. docs/spec.md)")).
					Key("in-cp-room-touches-"+p.ID).Style(style.Grow(1), style.MinWidth(140), s.consoleInputStyle())
			})
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				s.bindInput(draftKey, &curDraft, func(v string) { rt.roomDrafts[p.ID] = v }).
					Placeholder(s.tr("在共创房间发言，输入 @agent 自动创建并行任务卡…", "Message the room or @agent to launch a parallel Task Run…")).
					OnSubmit(submitMsg).Key("in-cp-room-msg-"+p.ID).
					Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
				s.consolePrimaryBtn("btn-cp-room-send", s.tr("发送", "Send"), submitMsg)
			})
		})
	})
}

func (s *Shell) renderInlineTaskRunCard(projID string, tr project.TaskRun) {
	lbl, bg, fg := taskRunStatusPill(s, tr.Status)
	ui.Column().Key("cp-tr-card-"+tr.ID).Style(
		style.Width(style.Fill), style.Padding(9, 11), style.Radius(10), style.Gap(5),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			s.consolePill("⚡ Task Run", theme.SecContainer, theme.OnSecContainer)
			s.consolePill(lbl, bg, fg)
			ui.Text(tr.Title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
			if tr.RunnerNode != "" {
				ui.Text(tr.RunnerNode).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
			}
		})
		if len(tr.Touches) > 0 {
			ui.Text(s.tr("租约路径：", "Lease touches: ") + strings.Join(tr.Touches, ", ")).
				Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
		}
		if len(tr.OverlapWarnings) > 0 {
			ui.Box().Style(style.Padding(4, 8), style.Radius(6), style.Background(theme.WaitBg)).Children(func() {
				ui.Text("⚠ " + strings.Join(tr.OverlapWarnings, " · ")).
					Style(style.FontSize(11), style.TextColor(theme.WaitFg))
			})
		}
		if tr.Summary != "" {
			ui.Text(tr.Summary).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
		}

		// Quick lifecycle actions for queued / running / ready runs
		if tr.Status == project.TaskRunQueued || tr.Status == project.TaskRunRunning || tr.Status == project.TaskRunReady {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				if tr.Status == project.TaskRunQueued {
					s.consoleQuietBtn("cp-tr-start-"+tr.ID, s.tr("转入子线程并行执行", "Run in Sub-Thread"), func() {
						go func() {
							ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
							defer cancel()
							if _, err := s.TransitionProjectTaskRun(ctx, projID, tr.ID, project.TaskRunRunning, s.tr("已派发并行子线程执行", "Dispatched to parallel sub-thread")); err != nil {
								s.onMain(func() { s.viewsSetNotice(err.Error()) })
								return
							}
							it, err := s.SpawnProjectThread(ctx, mcpserver.ProjectThreadSpawnRequest{
								ProjectID: projID,
								Title:     tr.Title,
								Prompt:    tr.Prompt,
								Target:    ProjTargetAuto,
							})
							if err != nil {
								_, _ = s.TransitionProjectTaskRun(ctx, projID, tr.ID, project.TaskRunFailed, err.Error())
								s.onMain(func() { s.viewsSetNotice(err.Error()) })
								return
							}
							s.linkRoomTaskRunThread(projID, tr.ID, it.SessionID)
							s.onMain(func() { s.invalidate() })
						}()
					})
				}
				s.consoleQuietBtn("cp-tr-land-"+tr.ID, s.tr("✓ 校验租约并合入", "✓ Verify Lease & Land"), func() {
					runLand := func() {
						ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
						defer cancel()
						_, err := s.TransitionProjectTaskRun(ctx, projID, tr.ID, project.TaskRunLanded, s.tr("已通过租约校验并合入项目", "Verified claim epoch & landed"))
						if err != nil {
							s.onMain(func() { s.viewsSetNotice(err.Error()) })
						}
					}
					if s.team.inline || !project.TeamProjectID(projID) {
						runLand()
						s.invalidate()
						return
					}
					go func() {
						runLand()
						s.onMain(func() { s.invalidate() })
					}()
				})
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
	rt.taskRunByThread[strings.TrimSpace(sessionID)] = strings.TrimSpace(projID) + "\x00" + strings.TrimSpace(taskRunID)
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
	next := project.TaskRunReady
	switch {
	case aborted || failed:
		next = project.TaskRunFailed
	case waiting:
		next = project.TaskRunNeedsDecision
	}
	note := strings.TrimSpace(summary)
	if note == "" {
		note = s.tr("子线程已完成执行，待校验合入", "Sub-thread finished; ready to land")
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = s.TransitionProjectTaskRun(ctx, pid, runID, next, note)
		s.onMain(func() { s.invalidate() })
	}()
}
