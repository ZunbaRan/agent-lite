package shell

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/a2a"
	"agentlite/internal/botroster"
	"agentlite/internal/control"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/im"
	"agentlite/internal/mcpserver"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/serve"
)

// imShellRuntime holds the per-Shell unified AI-Native IM client replica,
// adaptive dual-transport host wiring (Team Server :19880 + LAN Direct :19882),
// debounced Whisper Secretary triage timers, Liaison owner-consult waiters,
// and UI state for the native Console IM & Contacts views.
type imShellRuntime struct {
	mu          sync.Mutex
	svc         *im.Service
	svcDir      string
	syncing     bool
	syncDirty   bool
	triageTimer map[string]*time.Timer
	busyReplied map[string]time.Time // convID -> last busy auto-reply timestamp
	waiters     map[string]chan string

	// UI state (mutated on UI thread)
	subrailTab        string // "chats" | "im" | "contacts"
	imFilter          string // "all" | "people" | "bots" | "groups"
	activeConvID      string
	activeContactKey  string
	activeExchangeID  string
	composerDrafts    map[string]string
	secretaryExpanded bool
	newGroupOpen      bool
	newGroupTitle     string
	newGroupMembers   map[string]bool
	newGroupBots      map[string]bool // "<ownerUID>/<botID>"
	addPeerURLDraft   string
	addPeerNoteDraft  string
	collabPickerOpen  bool
	liaisonQuickOpen  bool
	liaisonGoalDraft  string
	consultDrafts     map[string]string
	scrolls           map[string]*ui.ScrollState
}

var (
	imRTMu  sync.Mutex
	imRTMap = map[*Shell]*imShellRuntime{}
)

func imRT(s *Shell) *imShellRuntime {
	imRTMu.Lock()
	defer imRTMu.Unlock()
	rt := imRTMap[s]
	if rt == nil {
		rt = &imShellRuntime{
			triageTimer:     map[string]*time.Timer{},
			busyReplied:     map[string]time.Time{},
			waiters:         map[string]chan string{},
			subrailTab:      "chats",
			imFilter:        "all",
			composerDrafts:  map[string]string{},
			newGroupMembers: map[string]bool{},
			newGroupBots:    map[string]bool{},
			consultDrafts:   map[string]string{},
			scrolls:         map[string]*ui.ScrollState{},
		}
		imRTMap[s] = rt
	}
	return rt
}

func (s *Shell) imScrollFor(key string) *ui.ScrollState {
	rt := imRT(s)
	if sc := rt.scrolls[key]; sc != nil {
		return sc
	}
	sc := ui.NewScrollState()
	rt.scrolls[key] = sc
	return sc
}

// existingIMService returns the already-opened *im.Service without eagerly
// creating teamCore() during unrelated initial ConsoleView renders.
func (s *Shell) existingIMService() *im.Service {
	if s == nil {
		return nil
	}
	rt := imRT(s)
	rt.mu.Lock()
	svc := rt.svc
	rt.mu.Unlock()
	return svc
}

// IMService returns (and lazily initializes) the Shell's unified *im.Service.
func (s *Shell) IMService() *im.Service {
	if s == nil {
		return nil
	}
	dev, dir := s.teamCore()
	rt := imRT(s)
	rt.mu.Lock()
	if rt.svc != nil && rt.svcDir == dir {
		svc := rt.svc
		rt.mu.Unlock()
		return svc
	}
	old := rt.svc
	svc, err := im.NewService(dir)
	if err != nil {
		rt.mu.Unlock()
		return nil
	}
	rt.svc = svc
	rt.svcDir = dir
	rt.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}

	svc.SetTriageDraftFunc(s.runWhisperTriageLLM)
	svc.SetOnChange(func() {
		s.onMain(func() {
			s.invalidate()
			s.invalidateRight()
		})
	})
	svc.SetOnIncomingMessages(s.onIMIncomingMessages)
	if dev != nil {
		dev.SetOnIMChanged(func(serverID, kind, id string, _ uint64) {
			s.handleWireIMChanged(serverID, kind, id)
		})
	}
	s.SyncIMRuntimeHosts()
	return svc
}

func (s *Shell) closeIMRuntime() {
	if s == nil {
		return
	}
	imRTMu.Lock()
	rt := imRTMap[s]
	delete(imRTMap, s)
	imRTMu.Unlock()
	if rt == nil {
		return
	}
	rt.mu.Lock()
	svc := rt.svc
	rt.svc = nil
	for _, tm := range rt.triageTimer {
		if tm != nil {
			tm.Stop()
		}
	}
	rt.triageTimer = map[string]*time.Timer{}
	for k, ch := range rt.waiters {
		close(ch)
		delete(rt.waiters, k)
	}
	rt.mu.Unlock()
	if svc != nil {
		_ = svc.Close()
	}
}

// EnsureLANIMHost starts this device's restricted LANOnly embedded host on
// :19882 (reusing lanCollab(s).lanHost without opening a second port or
// exposing any unshared projects) so nearby LAN contacts can knock and chat
// directly without a Dedicated Team Server.
func (s *Shell) EnsureLANIMHost() (control.HostServerStatusResponse, error) {
	if s == nil {
		return control.HostServerStatusResponse{}, errors.New("shell unavailable")
	}
	_, dir := s.teamCore()
	pp := s.LocalPassport()
	lrt := lanCollab(s)
	lrt.mu.Lock()
	host := lrt.lanHost
	if host == nil {
		host = serve.NewHost(serve.Options{Listen: "0.0.0.0:19882", LANOnly: true})
		lrt.lanHost = host
	}
	allowed := s.allowedSharedProjectIDsLocked(lrt)
	lrt.mu.Unlock()

	if pp != nil {
		host.SetLocalIdentity(pp.PersonID, pp.DevicePub)
	}
	if st := host.HostStatus(); st.Running && st.ServerID != "" {
		return st, nil
	}

	hostDataDir := filepath.Join(dir, "lan_host")
	me := s.shellLocalMember()
	hostName := strings.TrimSpace(me.DisplayName)
	if hostName == "" {
		hostName = strings.TrimSpace(me.Handle)
	}
	if hostName == "" {
		hostName = "Agent Lite"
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
		st, err = host.HostStart(control.HostServerStartRequest{
			Listen:          "0.0.0.0:0",
			DataDir:         hostDataDir,
			Name:            hostTitle,
			ServerShell:     &shellOff,
			LANOnly:         true,
			AllowedProjects: allowed,
		})
		if err != nil {
			return control.HostServerStatusResponse{}, err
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
	joinRes, err := host.HostJoinLocal(me.DisplayName, me.Handle, devID, devName, control.AppVersion)
	if err != nil {
		return st, err
	}
	cfg.DeviceID = joinRes.DeviceID
	cfg.DeviceName = devName
	cfg.UpsertPeer(control.PeerHostConn{
		ServerID:       st.ServerID,
		ServerName:     hostTitle,
		URL:            st.LocalURL,
		LastGoodURL:    st.LocalURL,
		TLSFingerprint: st.TLSFingerprint,
		Token:          joinRes.Token,
		UID:            joinRes.UID,
		PersonID:       joinRes.PersonID,
		Handle:         joinRes.Handle,
		DisplayName:    joinRes.DisplayName,
		Role:           joinRes.Role,
		LANOnly:        true,
	})
	_ = control.SaveServerClient(dir, cfg)
	lrt.mu.Lock()
	lrt.lanServerID = st.ServerID
	lrt.mu.Unlock()
	s.syncTeamPeerLinksAndProjects()
	s.SyncIMRuntimeHosts()
	return st, nil
}

func (s *Shell) localLANHostCallbackURL() (callbackURL, tlsFP string) {
	lrt := lanCollab(s)
	lrt.mu.Lock()
	host := lrt.lanHost
	lrt.mu.Unlock()
	if host == nil {
		return "", ""
	}
	st := host.HostStatus()
	if !st.Running {
		return "", ""
	}
	for _, u := range st.LANURLs {
		if strings.TrimSpace(u) != "" {
			return strings.TrimRight(strings.TrimSpace(u), "/"), st.TLSFingerprint
		}
	}
	return strings.TrimRight(strings.TrimSpace(st.LocalURL), "/"), st.TLSFingerprint
}

// SyncIMRuntimeHosts pushes the latest primary Team Server (:19880), paired LAN
// Peers[] (:19882), local ExposedBotCards, and UDP-discovered LAN peers into
// im.Service, then triggers a background incremental sync.
func (s *Shell) SyncIMRuntimeHosts() {
	if s == nil {
		return
	}
	rt := imRT(s)
	rt.mu.Lock()
	svc := rt.svc
	rt.mu.Unlock()
	if svc == nil {
		return
	}

	_, dir := s.teamCore()
	cfg := control.LoadServerClient(dir)
	var personID, avatarColor string
	if pp := s.LocalPassport(); pp != nil {
		personID = strings.TrimSpace(pp.PersonID)
		avatarColor = strings.TrimSpace(pp.AvatarColor)
	}
	me := s.shellLocalMember()
	svc.SetLocalPassport(personID, me.Handle, me.DisplayName, avatarColor)

	var primary *im.HostConn
	if cfg.Connected() {
		baseURL := strings.TrimSpace(cfg.LastGoodURL)
		if baseURL == "" {
			baseURL = strings.TrimSpace(cfg.URL)
		}
		primary = &im.HostConn{
			ServerID:       cfg.ServerID,
			ServerName:     cfg.ServerName,
			BaseURL:        baseURL,
			Token:          cfg.Token,
			UID:            cfg.UID,
			Handle:         cfg.Handle,
			DisplayName:    cfg.DisplayName,
			PersonID:       personID,
			TLSFingerprint: cfg.TLSFingerprint,
			Primary:        true,
		}
	}

	var peers []im.HostConn
	for _, p := range cfg.Peers {
		if strings.TrimSpace(p.ServerID) == "" || strings.TrimSpace(p.Token) == "" || strings.TrimSpace(p.URL) == "" {
			continue
		}
		if primary != nil && p.ServerID == primary.ServerID {
			continue
		}
		baseURL := strings.TrimSpace(p.LastGoodURL)
		if baseURL == "" {
			baseURL = strings.TrimSpace(p.URL)
		}
		peers = append(peers, im.HostConn{
			ServerID:       p.ServerID,
			ServerName:     p.ServerName,
			BaseURL:        baseURL,
			Token:          p.Token,
			UID:            p.UID,
			Handle:         p.Handle,
			DisplayName:    p.DisplayName,
			PersonID:       personID,
			TLSFingerprint: p.TLSFingerprint,
			LANOnly:        p.LANOnly,
		})
	}
	svc.SetHosts(primary, peers)

	// Publish only safe ExposedBotCard business cards (never prompts/workdirs/keys).
	var exposed []im.ExposedBotCard
	if s.botSvc != nil && s.botSvc.Roster != nil {
		for _, bp := range s.botSvc.Roster.List(false) {
			if !bp.IsExposedToContacts() {
				continue
			}
			exposed = append(exposed, im.ExposedBotCard{
				OwnerPersonID: personID,
				OwnerHandle:   me.Handle,
				OwnerName:     me.DisplayName,
				BotID:         bp.ID,
				Name:          bp.Name,
				Handle:        bp.Handle,
				Role:          bp.Role,
				Mascot:        bp.Mascot,
				AvatarSeed:    bp.AvatarSeed,
			})
		}
	}
	svc.SetExposedBots(exposed)

	// Bridge nearby UDP :19821 A2A peer announcements into IM LAN discovery.
	s.syncDiscoveredLANPeersIntoIM(svc)

	if s.team.inline {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = svc.SyncAll(ctx)
		s.reconcileApprovedOutboundKnocks(ctx, svc)
		return
	}
	s.triggerIMSyncAsync("", "")
}

func (s *Shell) syncDiscoveredLANPeersIntoIM(svc *im.Service) {
	if s == nil || svc == nil || s.a2aNode == nil {
		return
	}
	var selfPersonID string
	if pp := s.LocalPassport(); pp != nil {
		selfPersonID = strings.TrimSpace(pp.PersonID)
	}
	for _, p := range s.a2aNode.Peers() {
		pid := strings.TrimSpace(p.AgentID)
		if pid != "" && pid == selfPersonID {
			continue
		}
		hostIP := strings.TrimSpace(p.Addr)
		if h, _, err := net.SplitHostPort(hostIP); err == nil && h != "" {
			hostIP = h
		}
		if hostIP == "" {
			continue
		}
		lanURL := "https://" + net.JoinHostPort(hostIP, "19882")
		peerPersonID := ""
		if strings.HasPrefix(pid, "p-") {
			peerPersonID = pid
		}
		svc.UpsertDiscoveredLANPeer(peerPersonID, "", strings.TrimSpace(p.AgentName), lanURL, "", "")
	}
}

func (s *Shell) handleWireIMChanged(serverID, kind, id string) {
	if s == nil {
		return
	}
	if s.team.inline {
		if svc := s.IMService(); svc != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if serverID != "" {
				_ = svc.SyncHost(ctx, serverID, id)
			} else {
				_ = svc.SyncAll(ctx)
			}
			if kind == wire.KindIMKnocks || kind == "" {
				s.reconcileApprovedOutboundKnocks(ctx, svc)
			}
		}
		return
	}
	s.triggerIMSyncAsync(serverID, id)
}

func (s *Shell) triggerIMSyncAsync(serverID, hintConvID string) {
	rt := imRT(s)
	rt.mu.Lock()
	svc := rt.svc
	if svc == nil {
		rt.mu.Unlock()
		return
	}
	if rt.syncing {
		rt.syncDirty = true
		rt.mu.Unlock()
		return
	}
	rt.syncing = true
	rt.mu.Unlock()

	go func(sid, cid string) {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			if sid != "" {
				_ = svc.SyncHost(ctx, sid, cid)
			} else {
				_ = svc.SyncAll(ctx)
			}
			s.reconcileApprovedOutboundKnocks(ctx, svc)
			cancel()

			rt.mu.Lock()
			if !rt.syncDirty {
				rt.syncing = false
				rt.mu.Unlock()
				return
			}
			rt.syncDirty = false
			sid, cid = "", ""
			rt.mu.Unlock()
		}
	}(strings.TrimSpace(serverID), strings.TrimSpace(hintConvID))
}

func (s *Shell) reconcileApprovedOutboundKnocks(ctx context.Context, svc *im.Service) {
	if s == nil || svc == nil {
		return
	}
	approved, err := svc.PollOutboundKnocks(ctx)
	if err != nil || len(approved) == 0 {
		return
	}
	_, dir := s.teamCore()
	cfg := control.LoadServerClient(dir)
	changed := false
	for _, ap := range approved {
		if strings.TrimSpace(ap.ServerID) == "" || strings.TrimSpace(ap.Token) == "" {
			continue
		}
		cfg.UpsertPeer(control.PeerHostConn{
			ServerID:       ap.ServerID,
			ServerName:     ap.ServerName,
			URL:            ap.BaseURL,
			LastGoodURL:    ap.BaseURL,
			TLSFingerprint: ap.TLSFingerprint,
			Token:          ap.Token,
			UID:            ap.UID,
			PersonID:       ap.PersonID,
			Handle:         ap.Handle,
			DisplayName:    ap.DisplayName,
			Role:           "member",
			LANOnly:        true,
		})
		changed = true
	}
	if changed {
		_ = control.SaveServerClient(dir, cfg)
		s.syncTeamPeerLinksAndProjects()
		s.SyncIMRuntimeHosts()
	}
}

func (s *Shell) selfIdentityOnHost(serverID string) (uid, personID, handle, displayName string) {
	_, dir := s.teamCore()
	cfg := control.LoadServerClient(dir)
	if pp := s.LocalPassport(); pp != nil {
		personID = strings.TrimSpace(pp.PersonID)
	}
	me := s.shellLocalMember()
	handle = strings.TrimSpace(me.Handle)
	displayName = strings.TrimSpace(me.DisplayName)
	if cfg.Connected() && (serverID == "" || cfg.ServerID == serverID) {
		uid = strings.TrimSpace(cfg.UID)
		if cfg.Handle != "" {
			handle = cfg.Handle
		}
		if cfg.DisplayName != "" {
			displayName = cfg.DisplayName
		}
		return
	}
	if p, ok := cfg.PeerByServerID(strings.TrimSpace(serverID)); ok {
		uid = strings.TrimSpace(p.UID)
		if p.Handle != "" {
			handle = p.Handle
		}
		if p.DisplayName != "" {
			displayName = p.DisplayName
		}
	}
	return
}

func (s *Shell) isSelfMessage(conv im.Conversation, m im.Message) bool {
	selfUID, selfPID, _, _ := s.selfIdentityOnHost(conv.HomeServerID)
	if selfUID != "" && m.SenderUID == selfUID {
		return true
	}
	if selfPID != "" && m.SenderPersonID != "" && m.SenderPersonID == selfPID {
		return true
	}
	return false
}

// onIMIncomingMessages dispatches newly arrived IM messages across the three lanes:
//  1. LaneExchange -> Agent-to-Agent Diplomatic Liaison handler
//  2. Addressed local Exposed Bot (1:1 Bot DM or @bot_handle in group) -> privacy-gated Bot wakeup
//  3. Human DM / @me mention -> debounced local Whisper Secretary triage & optional Busy Auto-Reception
func (s *Shell) onIMIncomingMessages(conv im.Conversation, msgs []im.Message) {
	if s == nil || len(msgs) == 0 {
		return
	}
	selfUID, selfPID, selfHandle, selfName := s.selfIdentityOnHost(conv.HomeServerID)
	rt := imRT(s)
	rt.mu.Lock()
	focusedConv := ""
	if s.IsConsoleVisible() && rt.subrailTab == "im" {
		focusedConv = rt.activeConvID
	}
	rt.mu.Unlock()

	needsTriage := false
	for _, m := range msgs {
		if s.isSelfMessage(conv, m) {
			continue
		}
		if m.Lane == im.LaneExchange {
			msgCopy := m
			if s.team.inline {
				s.handleIncomingLiaisonMessage(conv, msgCopy)
			} else {
				go s.handleIncomingLiaisonMessage(conv, msgCopy)
			}
			continue
		}
		if m.Lane != im.LaneChat {
			continue
		}

		// Check if any local exposed specialist Bot is addressed by this message.
		if m.Hop < im.MaxAutoReplyHop && m.Kind != im.MsgSystem && m.Kind != im.MsgExchangeSummary {
			for _, bp := range s.addressedLocalExposedBots(conv, m, selfUID, selfPID) {
				botCopy := bp
				msgCopy := m
				go s.handleIncomingExposedBotWakeup(conv, msgCopy, botCopy)
			}
		}

		// Local Whisper Secretary L0 filter (never advances read_seq).
		if im.ShouldFlagMessageL0(conv, m, selfUID, selfPID, selfHandle, focusedConv) {
			needsTriage = true
		}

		// Optional explicit Busy Auto-Reception (human 1:1 DM only, Hop == 0).
		if conv.Kind == im.ConvDM && m.SenderKind == im.SenderPerson && m.Hop == 0 && !s.isBotDM(conv) {
			s.maybeSendBusyAutoReception(conv, m, selfName)
		}
	}

	if needsTriage {
		s.scheduleDebouncedWhisperTriage(conv.ID)
	}
}

func (s *Shell) isBotDM(conv im.Conversation) bool {
	for _, mem := range conv.Members {
		if mem.Kind == "bot" && mem.BotID != "" {
			return true
		}
	}
	return false
}

func (s *Shell) addressedLocalExposedBots(conv im.Conversation, m im.Message, selfUID, selfPID string) []botroster.BotProfile {
	if s == nil || s.botSvc == nil || s.botSvc.Roster == nil {
		return nil
	}
	var out []botroster.BotProfile
	seen := map[string]bool{}
	bodyLower := strings.ToLower(m.Body)

	for _, bp := range s.botSvc.Roster.List(false) {
		if !bp.IsExposedToContacts() {
			continue
		}
		// Never wake a Bot in response to itself.
		if m.SenderKind == im.SenderBot && m.SenderBotID == bp.ID && s.isSelfMessage(conv, m) {
			continue
		}
		inConv := false
		for _, mem := range conv.Members {
			if mem.Kind == "bot" && mem.BotID == bp.ID &&
				((selfUID != "" && mem.UID == selfUID) || (selfPID != "" && mem.PersonID == selfPID)) {
				inConv = true
				break
			}
		}
		if !inConv {
			continue
		}
		// 1:1 DM directly with this exposed Bot wakes automatically; Group requires explicit @mention.
		addressed := conv.Kind == im.ConvDM
		if !addressed {
			h := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(bp.Handle), "@"))
			if h != "" {
				if strings.Contains(bodyLower, "@"+h) {
					addressed = true
				}
				for _, men := range m.Mentions {
					clean := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(men), "@"))
					if clean == h || clean == strings.ToLower(bp.ID) {
						addressed = true
						break
					}
				}
				for _, wt := range m.WakeTargets {
					if strings.HasSuffix(strings.ToLower(wt), ":"+strings.ToLower(bp.ID)) || strings.EqualFold(wt, bp.Handle) {
						addressed = true
						break
					}
				}
			}
		}
		if addressed && !seen[bp.ID] {
			seen[bp.ID] = true
			out = append(out, bp)
		}
	}
	return out
}

func (s *Shell) handleIncomingExposedBotWakeup(conv im.Conversation, m im.Message, bp botroster.BotProfile) {
	svc := s.IMService()
	if svc == nil {
		return
	}
	sessID := "im-bot-" + bp.ID + "-" + conv.ID
	unlock := botUIExt(s).lockCoordSession(sessID)
	defer unlock()

	endForeign := s.BeginIMForeignTurn(IMForeignTurnScope{
		SessionID:     sessID,
		FromName:      m.SenderName,
		FromHandle:    m.SenderHandle,
		FromUID:       m.SenderUID,
		FromPersonID:  m.SenderPersonID,
		ConvID:        conv.ID,
		ConvTitle:     conv.Title,
		BackingProjID: conv.BackingProjID,
		Hop:           m.Hop,
	})
	defer endForeign()

	b := s.roomBackendForGroupMember(sessID)
	if b == nil {
		return
	}
	recent, _ := svc.ListMessages(conv.ID, im.LaneChat, "", 10)
	var ctxLines []string
	for _, rm := range recent {
		if rm.Kind == im.MsgExchangeSummary {
			continue
		}
		tag := rm.SenderName
		if rm.SenderKind == im.SenderBot {
			tag += " [Bot]"
		} else if rm.SenderKind == im.SenderAssistant {
			tag += " [助理]"
		}
		ctxLines = append(ctxLines, fmt.Sprintf("- %s: %s", tag, strings.TrimSpace(rm.Body)))
	}
	prompt := fmt.Sprintf(
		"[IM Specialist Bot Wakeup]\n"+
			"你是专职 Bot「%s」(@%s，职责：%s)。\n"+
			"外部联系人「%s」在会话「%s」(conv_id: %s) 中向你发来消息：\n"+
			"%s\n\n"+
			"最近上下文：\n%s\n\n"+
			"安全边界：本次请求来自其他用户，你处于跨用户隐私隔离模式。未经本机主人明确弹窗授权，禁止读取本机私有文件、执行命令或透露主人的私人对话记忆。请直接给出清晰、有帮助的回复正文（若无需回复请只输出 [PASS]）。",
		bp.Name, bp.Handle, bp.Role,
		m.SenderName, conv.Title, conv.ID,
		m.Body,
		strings.Join(ctxLines, "\n"),
	)
	reply := strings.TrimSpace(s.runIsolatedTurn(b, prompt, 60*time.Second, nil))
	if reply == "" || strings.EqualFold(reply, "[PASS]") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, _ = svc.SendMessage(ctx, conv.ID, im.SendMessageRequest{
		Lane:        im.LaneChat,
		Kind:        im.MsgText,
		SenderKind:  im.SenderBot,
		SenderBotID: bp.ID,
		SenderName:  bp.Name,
		Body:        reply,
		ReplyTo:     m.MsgID,
		Hop:         m.Hop + 1,
	})
}

func (s *Shell) scheduleDebouncedWhisperTriage(convID string) {
	svc := s.IMService()
	if svc == nil || strings.TrimSpace(convID) == "" {
		return
	}
	if s.team.inline {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = svc.RunTriage(ctx, convID)
		return
	}
	rt := imRT(s)
	rt.mu.Lock()
	if old := rt.triageTimer[convID]; old != nil {
		old.Stop()
	}
	rt.triageTimer[convID] = time.AfterFunc(1200*time.Millisecond, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = svc.RunTriage(ctx, convID)
	})
	rt.mu.Unlock()
}

func (s *Shell) maybeSendBusyAutoReception(conv im.Conversation, m im.Message, selfName string) {
	svc := s.IMService()
	if svc == nil {
		return
	}
	cfg := svc.GetBusyConfig()
	if !cfg.Enabled {
		return
	}
	if !cfg.Until.IsZero() && time.Now().After(cfg.Until) {
		return
	}
	rt := imRT(s)
	rt.mu.Lock()
	last := rt.busyReplied[conv.ID]
	if time.Since(last) < 10*time.Minute {
		rt.mu.Unlock()
		return
	}
	rt.busyReplied[conv.ID] = time.Now()
	rt.mu.Unlock()

	owner := strings.TrimSpace(selfName)
	if owner == "" {
		owner = "主人"
	}
	note := strings.TrimSpace(cfg.StatusNote)
	if note == "" {
		note = "正在专注处理事务，稍后查看"
	}
	body := fmt.Sprintf("你好，%s当前%s。我已帮你把这条消息整理进重点摘要，急事也可以直接发清楚诉求，我会先帮他预拟处理。", owner, note)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = svc.SendMessage(ctx, conv.ID, im.SendMessageRequest{
			Lane:       im.LaneChat,
			Kind:       im.MsgText,
			SenderKind: im.SenderAssistant,
			SenderName: "✦ " + owner + " 的助理",
			Body:       body,
			ReplyTo:    m.MsgID,
			Hop:        1,
		})
	}()
}

// OpenIMCollabCard opens a live LanOffice / Artifacts Studio / Project / Readex
// collaboration card directly inside Agent Lite.
func (s *Shell) OpenIMCollabCard(card *im.CollabCard) error {
	if s == nil || card == nil {
		return errors.New("empty collaboration card")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. Shared Team / LAN Project space: ensure joined locally and switch to it.
	if pid := strings.TrimSpace(card.ProjectID); pid != "" && card.ArtifactKind == "project" {
		_, _ = s.joinProjectOnSpecificOrAnyHost(ctx, "", pid)
		s.onMain(func() {
			s.console.activeProjectID = pid
			s.consoleSwitchView(cViewProjectDetail)
		})
		return nil
	}

	// 2. Live Artifacts Studio / LanOffice workspace root.
	if root := strings.TrimSpace(card.StudioRoot); root != "" && s.isArtifactStudioEnabled() {
		typ := oabridge.TypeDocs
		switch strings.ToLower(strings.TrimSpace(card.ArtifactKind)) {
		case "sheet", "sheets":
			typ = oabridge.TypeSheets
		case "slides", "ppt":
			typ = oabridge.TypeSlides
		case "canvas":
			typ = oabridge.TypeCanvas
		case "whiteboard":
			typ = oabridge.TypeWhiteboard
		case "design":
			typ = oabridge.TypeDesign
		}
		res, err := s.ArtifactStudioServer().Open(oabridge.OpenRequest{
			Root:      root,
			Type:      typ,
			Title:     card.Title,
			SessionID: s.activeSessID(),
			Create:    true,
		})
		if err != nil {
			return err
		}
		s.OnStudioArtifactOpened(s.activeSessID(), res)
		s.onMain(func() {
			s.openModuleBoardPage(artifactStudioModuleID, artifactStudioPageID)
		})
		return nil
	}

	// 3. Project-backed deliverable / file inside a shared project.
	if pid := strings.TrimSpace(card.ProjectID); pid != "" {
		_, _ = s.joinProjectOnSpecificOrAnyHost(ctx, "", pid)
		s.onMain(func() {
			s.console.activeProjectID = pid
			if card.ArtifactID != "" {
				s.console.projectDetailTab = "files"
			}
			s.consoleSwitchView(cViewProjectDetail)
		})
		return nil
	}

	if card.ArtifactKind == "readex" {
		s.onMain(func() {
			s.openModuleBoardPage(readexModuleID, readexPageID)
		})
		return nil
	}
	return nil
}

// ---------- mcpserver.IMController Implementation on *Shell ----------

var _ mcpserver.IMController = (*Shell)(nil)

func (s *Shell) IMListContacts(ctx context.Context) ([]im.Contact, error) {
	svc := s.IMService()
	if svc == nil {
		return nil, errors.New("IM service unavailable")
	}
	s.SyncIMRuntimeHosts()
	_ = svc.SyncAll(ctx)
	return svc.ListContacts()
}

func (s *Shell) IMListConversations(ctx context.Context, filter string) ([]im.Conversation, error) {
	svc := s.IMService()
	if svc == nil {
		return nil, errors.New("IM service unavailable")
	}
	_ = svc.SyncAll(ctx)
	return svc.ListConversations(filter)
}

func (s *Shell) IMOpenDM(ctx context.Context, target, peerBotID string) (im.Conversation, error) {
	svc := s.IMService()
	if svc == nil {
		return im.Conversation{}, errors.New("IM service unavailable")
	}
	_ = svc.SyncAll(ctx)
	c, ok, err := svc.ResolveContact(target)
	key := strings.TrimSpace(target)
	if err == nil && ok {
		key = c.Key
	}
	return svc.OpenOrCreateDM(ctx, key, strings.TrimSpace(peerBotID))
}

func (s *Shell) IMCreateGroup(ctx context.Context, title string, members []string) (im.Conversation, error) {
	svc := s.IMService()
	if svc == nil {
		return im.Conversation{}, errors.New("IM service unavailable")
	}
	_ = svc.SyncAll(ctx)
	var keys []string
	for _, raw := range members {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if c, ok, err := svc.ResolveContact(raw); err == nil && ok {
			keys = append(keys, c.Key)
		} else {
			keys = append(keys, raw)
		}
	}
	homeID := ""
	_, dir := s.teamCore()
	if cfg := control.LoadServerClient(dir); !cfg.Connected() {
		if st, err := s.EnsureLANIMHost(); err == nil {
			homeID = st.ServerID
		}
	}
	return svc.CreateGroup(ctx, title, homeID, keys, nil)
}

func (s *Shell) IMReadMessages(ctx context.Context, convID, lane, exchangeID string, limit int) ([]im.Message, error) {
	svc := s.IMService()
	if svc == nil {
		return nil, errors.New("IM service unavailable")
	}
	if conv, ok, _ := svc.GetConversation(convID); ok && conv.HomeServerID != "" {
		_ = svc.SyncHost(ctx, conv.HomeServerID, convID)
	}
	return svc.ListMessages(convID, lane, exchangeID, limit)
}

func (s *Shell) IMSendMessage(ctx context.Context, sessionID, convID string, req im.SendMessageRequest) (im.Message, error) {
	svc := s.IMService()
	if svc == nil {
		return im.Message{}, errors.New("IM service unavailable")
	}
	// Agent/MCP calls NEVER impersonate a human clicking Send.
	sid := strings.TrimSpace(sessionID)
	if strings.HasPrefix(sid, "bot-sess-") || strings.HasPrefix(sid, "im-bot-") {
		botID := strings.TrimPrefix(sid, "bot-sess-")
		if strings.HasPrefix(sid, "im-bot-") {
			rest := strings.TrimPrefix(sid, "im-bot-")
			if idx := strings.Index(rest, "-dm-"); idx > 0 {
				botID = rest[:idx]
			} else if idx := strings.Index(rest, "-imgrp-"); idx > 0 {
				botID = rest[:idx]
			}
		}
		req.SenderKind = im.SenderBot
		req.SenderBotID = botID
		if s.botSvc != nil && s.botSvc.Roster != nil {
			if bp, ok := s.botSvc.Roster.Get(botID, true); ok {
				req.SenderName = bp.Name
			}
		}
	} else if req.SenderKind == "" || req.SenderKind == im.SenderPerson {
		me := s.shellLocalMember()
		owner := strings.TrimSpace(me.DisplayName)
		if owner == "" {
			owner = strings.TrimSpace(me.Handle)
		}
		req.SenderKind = im.SenderAssistant
		req.SenderName = "✦ " + owner + " 的助理"
	}
	if sc, ok := s.IMForeignTurnForSession(sid); ok && req.Hop <= sc.Hop {
		req.Hop = sc.Hop + 1
	} else if req.Hop == 0 {
		req.Hop = 1
	}
	return svc.SendMessage(ctx, convID, req)
}

func (s *Shell) IMShareCollab(ctx context.Context, sessionID, convID string, card im.CollabCard, body string) (im.Message, error) {
	req := im.SendMessageRequest{
		Lane:   im.LaneChat,
		Kind:   im.MsgCollabCard,
		Body:   strings.TrimSpace(body),
		Collab: &card,
	}
	if strings.TrimSpace(sessionID) == "" {
		svc := s.IMService()
		if svc == nil {
			return im.Message{}, errors.New("IM service unavailable")
		}
		req.SenderKind = im.SenderPerson
		return svc.SendMessage(ctx, convID, req)
	}
	return s.IMSendMessage(ctx, sessionID, convID, req)
}

func (s *Shell) IMSecretaryStatus(_ context.Context) (im.SecretarySnapshot, error) {
	svc := s.IMService()
	if svc == nil {
		return im.SecretarySnapshot{}, errors.New("IM service unavailable")
	}
	return svc.GetSecretarySnapshot()
}

// ---------- control.IMBackend Implementation on *ControlBridge ----------

var _ control.IMBackend = (*ControlBridge)(nil)

func (b *ControlBridge) IMContacts(ctx context.Context) ([]im.Contact, error) {
	return b.s.IMListContacts(ctx)
}

func (b *ControlBridge) IMDiscover(ctx context.Context) ([]im.Contact, error) {
	if b.s.a2aNode != nil {
		dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_ = b.s.a2aNode.Discover(dctx, a2a.DefaultHTTPPort)
		cancel()
	}
	_, _ = b.s.EnsureLANIMHost()
	return b.s.IMListContacts(ctx)
}

func (b *ControlBridge) IMKnock(ctx context.Context, req control.IMKnockClientRequest) (im.ContactKnockRecord, error) {
	svc := b.s.IMService()
	if svc == nil {
		return im.ContactKnockRecord{}, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	pp := b.s.LocalPassport()
	if pp == nil {
		return im.ContactKnockRecord{}, control.ErrInvalidArg("local passport unavailable")
	}
	_, _ = b.s.EnsureLANIMHost()
	cbURL, cbFP := b.s.localLANHostCallbackURL()
	targetURL := strings.TrimSpace(req.URL)
	if !strings.Contains(targetURL, "://") {
		targetURL = "https://" + targetURL
	}
	if u, err := url.Parse(targetURL); err == nil && u.Port() == "" {
		u.Host = net.JoinHostPort(u.Hostname(), "19882")
		targetURL = u.String()
	}
	rec, err := svc.KnockLANContact(ctx, targetURL, strings.TrimSpace(req.TLSFingerprint), pp, strings.TrimSpace(req.Note), cbURL, cbFP)
	if err != nil {
		return im.ContactKnockRecord{}, control.ErrInvalidArg(err.Error())
	}
	b.refreshUI()
	return rec, nil
}

func (b *ControlBridge) IMListKnocks(ctx context.Context) ([]im.ContactKnockRecord, error) {
	st, err := b.s.EnsureLANIMHost()
	if err != nil {
		return nil, control.ErrUnsupportedHeadless(err.Error())
	}
	svc := b.s.IMService()
	if svc == nil {
		return nil, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	return svc.ListHostKnocks(ctx, st.ServerID)
}

func (b *ControlBridge) IMDecideKnock(ctx context.Context, knockID string, approve bool) (im.ContactKnockRecord, error) {
	st, err := b.s.EnsureLANIMHost()
	if err != nil {
		return im.ContactKnockRecord{}, control.ErrUnsupportedHeadless(err.Error())
	}
	svc := b.s.IMService()
	if svc == nil {
		return im.ContactKnockRecord{}, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	rec, err := svc.DecideHostKnock(ctx, st.ServerID, knockID, approve)
	if err != nil {
		return im.ContactKnockRecord{}, control.ErrInvalidArg(err.Error())
	}
	// Reciprocal pairing: when approving a peer who included their CallbackURL,
	// automatically knock back if we aren't already paired with their LAN host!
	if approve && strings.TrimSpace(rec.CallbackURL) != "" {
		if pp := b.s.LocalPassport(); pp != nil {
			_, dir := b.s.teamCore()
			cfg := control.LoadServerClient(dir)
			already := slices.ContainsFunc(cfg.Peers, func(p control.PeerHostConn) bool {
				return strings.EqualFold(strings.TrimRight(p.URL, "/"), strings.TrimRight(rec.CallbackURL, "/")) ||
					(rec.PersonID != "" && p.PersonID == rec.PersonID)
			})
			if !already {
				cbURL, cbFP := b.s.localLANHostCallbackURL()
				_, _ = svc.KnockLANContact(ctx, rec.CallbackURL, rec.CallbackTLSFP, pp, "已通过好友申请（双向互联）", cbURL, cbFP)
			}
		}
	}
	b.s.SyncIMRuntimeHosts()
	b.refreshUI()
	return rec, nil
}

func (b *ControlBridge) IMConversations(ctx context.Context, filter string) ([]im.Conversation, error) {
	return b.s.IMListConversations(ctx, filter)
}

func (b *ControlBridge) IMCreateConversation(ctx context.Context, req im.CreateConversationRequest) (im.Conversation, error) {
	svc := b.s.IMService()
	if svc == nil {
		return im.Conversation{}, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	_ = svc.SyncAll(ctx)
	if strings.ToLower(strings.TrimSpace(req.Kind)) == im.ConvGroup {
		homeID := strings.TrimSpace(req.HomeServerID)
		if homeID == "" {
			_, dir := b.s.teamCore()
			if cfg := control.LoadServerClient(dir); !cfg.Connected() {
				if st, err := b.s.EnsureLANIMHost(); err == nil {
					homeID = st.ServerID
				}
			}
		}
		var keys []string
		for _, u := range req.MemberUIDs {
			if c, ok, err := svc.ResolveContact(u); err == nil && ok {
				keys = append(keys, c.Key)
			} else {
				keys = append(keys, u)
			}
		}
		conv, err := svc.CreateGroup(ctx, req.Title, homeID, keys, req.BotSeats)
		b.refreshUI()
		return conv, err
	}
	target := strings.TrimSpace(req.PeerPersonID)
	if target == "" {
		target = strings.TrimSpace(req.PeerUID)
	}
	conv, err := b.s.IMOpenDM(ctx, target, req.PeerBotID)
	b.refreshUI()
	return conv, err
}

func (b *ControlBridge) IMUpdateMembers(ctx context.Context, convID string, req im.UpdateMembersRequest) (im.Conversation, error) {
	svc := b.s.IMService()
	if svc == nil {
		return im.Conversation{}, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	conv, err := svc.UpdateGroupMembers(ctx, convID, req)
	b.refreshUI()
	return conv, err
}

func (b *ControlBridge) IMMessages(ctx context.Context, convID, lane, exchangeID string, limit int) ([]im.Message, error) {
	return b.s.IMReadMessages(ctx, convID, lane, exchangeID, limit)
}

func (b *ControlBridge) IMSend(ctx context.Context, convID string, req im.SendMessageRequest) (im.Message, error) {
	svc := b.s.IMService()
	if svc == nil {
		return im.Message{}, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	if req.SenderKind == "" {
		req.SenderKind = im.SenderPerson
	}
	msg, err := svc.SendMessage(ctx, convID, req)
	if err == nil && req.SenderKind == im.SenderPerson {
		b.s.maybeWakeOwnBotsOnHumanSend(convID, msg)
	}
	b.refreshUI()
	return msg, err
}

func (s *Shell) maybeWakeOwnBotsOnHumanSend(convID string, msg im.Message) {
	svc := s.IMService()
	if svc == nil || msg.Hop >= im.MaxAutoReplyHop {
		return
	}
	conv, ok, err := svc.GetConversation(convID)
	if err != nil || !ok {
		return
	}
	selfUID, selfPID, _, _ := s.selfIdentityOnHost(conv.HomeServerID)
	for _, bp := range s.addressedLocalExposedBots(conv, msg, selfUID, selfPID) {
		botCopy := bp
		msgCopy := msg
		go s.handleIncomingExposedBotWakeup(conv, msgCopy, botCopy)
	}
}

func (b *ControlBridge) IMMarkRead(ctx context.Context, convID string, readSeq int64) (map[string]any, error) {
	svc := b.s.IMService()
	if svc == nil {
		return nil, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	if readSeq <= 0 {
		if conv, ok, _ := svc.GetConversation(convID); ok {
			readSeq = conv.LastSeq
		}
	}
	if err := svc.MarkRead(ctx, convID, readSeq); err != nil {
		return nil, err
	}
	b.refreshUI()
	return map[string]any{"conv_id": convID, "read_seq": readSeq}, nil
}

func (b *ControlBridge) IMShareCollab(ctx context.Context, convID string, req control.IMShareCollabRequest) (im.Message, error) {
	msg, err := b.s.IMShareCollab(ctx, "", convID, req.Card, req.Body)
	b.refreshUI()
	return msg, err
}

func (b *ControlBridge) IMSecretary(ctx context.Context) (im.SecretarySnapshot, error) {
	return b.s.IMSecretaryStatus(ctx)
}

func (b *ControlBridge) IMRunTriage(ctx context.Context, convID string) (im.SecretarySnapshot, error) {
	svc := b.s.IMService()
	if svc == nil {
		return im.SecretarySnapshot{}, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	snap, err := svc.RunTriage(ctx, strings.TrimSpace(convID))
	b.refreshUI()
	return snap, err
}

func (b *ControlBridge) IMSendDraft(ctx context.Context, req control.IMDraftActionRequest) (im.Message, error) {
	svc := b.s.IMService()
	if svc == nil {
		return im.Message{}, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	draft, ok, err := svc.GetWhisperDraft(req.ConvID)
	if err != nil || !ok {
		return im.Message{}, control.ErrNotFound("no whisper draft for conversation " + req.ConvID)
	}
	if draft.Outdated && strings.TrimSpace(req.Body) == "" {
		return im.Message{}, control.ErrInvalidArg("whisper draft is outdated because new messages arrived; regenerate or edit explicitly")
	}
	body := strings.TrimSpace(req.Body)
	if body == "" {
		body = strings.TrimSpace(draft.DraftReply)
	}
	if body == "" {
		return im.Message{}, control.ErrInvalidArg("draft reply is empty")
	}
	msg, err := svc.SendMessage(ctx, req.ConvID, im.SendMessageRequest{
		Lane:       im.LaneChat,
		Kind:       im.MsgText,
		SenderKind: im.SenderPerson,
		Body:       body,
	})
	if err != nil {
		return im.Message{}, err
	}
	_ = svc.DismissWhisperDraft(req.ConvID)
	_ = svc.MarkRead(ctx, req.ConvID, msg.Seq)
	b.refreshUI()
	return msg, nil
}

func (b *ControlBridge) IMDismissDraft(_ context.Context, convID string) (map[string]any, error) {
	svc := b.s.IMService()
	if svc == nil {
		return nil, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	if err := svc.DismissWhisperDraft(convID); err != nil {
		return nil, err
	}
	b.refreshUI()
	return map[string]any{"conv_id": convID, "dismissed": true}, nil
}

func (b *ControlBridge) IMSetBusy(_ context.Context, cfg im.BusyAutoReplyConfig) (im.BusyAutoReplyConfig, error) {
	svc := b.s.IMService()
	if svc == nil {
		return im.BusyAutoReplyConfig{}, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	if err := svc.SetBusyConfig(cfg); err != nil {
		return im.BusyAutoReplyConfig{}, err
	}
	b.refreshUI()
	return svc.GetBusyConfig(), nil
}

func (b *ControlBridge) IMLiaisonAsk(ctx context.Context, req im.LiaisonAskRequest) (im.Message, error) {
	msg, err := b.s.IMLiaisonAsk(ctx, mainSessionID, req)
	b.refreshUI()
	return msg, err
}

func (b *ControlBridge) IMLiaisonConsults(_ context.Context) ([]im.LiaisonConsultPrompt, error) {
	svc := b.s.IMService()
	if svc == nil {
		return nil, control.ErrUnsupportedHeadless("IM service unavailable")
	}
	return svc.ListLiaisonConsults()
}

func (b *ControlBridge) IMAnswerLiaisonConsult(ctx context.Context, exchangeID string, answer string) (map[string]any, error) {
	if err := b.s.AnswerLiaisonConsult(ctx, exchangeID, answer); err != nil {
		return nil, control.ErrInvalidArg(err.Error())
	}
	b.refreshUI()
	return map[string]any{"exchange_id": exchangeID, "answered": true}, nil
}
