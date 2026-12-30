package shell

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/macos"
	"agentlite/internal/theme"
)

// Settings -> Team: Connect to Team Server (client-only).
//
// Agent Lite client connects to an independent Agent Lite Server
// (`agent-lite serve`); it never turns the desktop client into a server.
//
// Rendering never talks to the network. The card draws a cached snapshot
// (teamUIState); every button runs its work on a goroutine (teamAct) and a
// refresh fetches the next snapshot the same way (teamRefreshAsync), each
// handing its result back through onMain. An unreachable server costs a
// spinner, not a stalled frame.

const (
	teamStaleAfter = 10 * time.Second

	teamKeyConnURL     = "team:conn:url"
	teamKeyConnAltURLs = "team:conn:alt_urls"
	teamKeyConnCode    = "team:conn:code"
	teamKeyConnName    = "team:conn:display"
	teamKeyConnHandle  = "team:conn:handle"
	teamKeyConnPass    = "team:conn:password"
)

// teamUIState is what the card draws. Only the UI thread touches it.
type teamUIState struct {
	loaded       bool
	loadedAt     time.Time
	refreshing   bool
	fastProbing  bool
	fastProbedAt time.Time
	epoch        uint64 // bumps with every action; a refresh older than it is dropped
	busy         string // the action in flight, or ""
	err          string // what the last action failed with
	errCard      string // "client"

	conn        control.ServerStatusResponse
	connChecked bool // conn.Reachable comes from a live check
	deviceID    string
	deviceName  string
	connUsers   []control.ServerUser
	connDevices []control.ServerDevice
	connErr     string

	inviteRole     string // "member" | "admin"
	urlDraft       string
	altURLsDraft   string
	altURLsSynced  string
	codeDraft      string
	displayDraft   string
	handleDraft    string
	connInvite     *control.ServerInvite
	connInviteKind string // "device" | "member"
	connLogin      bool   // the form signs in to an account instead of using a code
	passDraft      string

	accounts teamAccountsUI
}

// teamSnapshot is one reading of the client's team connection, taken off the UI thread.
type teamSnapshot struct {
	remote      bool // the connected server was asked, not only the stored config
	conn        control.ServerStatusResponse
	deviceID    string
	deviceName  string
	connUsers   []control.ServerUser
	connDevices []control.ServerDevice
	connErr     string
}

// teamGather reads the team client state. It touches no UI state, so any
// goroutine may call it. With remote == false it stays on this machine (the
// stored connection only).
func (s *Shell) teamGather(ctx context.Context, remote bool) teamSnapshot {
	dev, dir := s.teamCore()
	snap := teamSnapshot{remote: remote}
	cfg := control.LoadServerClient(dir)
	snap.deviceID, snap.deviceName = cfg.DeviceID, cfg.DeviceName
	if !cfg.Connected() {
		snap.conn = control.ServerStatusResponse{
			LocalTailscaleIPs: dev.ProbeReachability(ctx).LocalTailscaleIPs,
			AlternateURLs:     cfg.AlternateURLs,
		}
		return snap
	}
	snap.conn = control.ServerStatusResponse{
		Connected:     true,
		URL:           cfg.URL,
		ActiveURL:     cfg.URL,
		AlternateURLs: cfg.AlternateURLs,
		ServerID:      cfg.ServerID,
		ServerName:    cfg.ServerName,
		UID:           cfg.UID,
		Handle:        cfg.Handle,
		DisplayName:   cfg.DisplayName,
		Role:          cfg.Role,
		DeviceID:      cfg.DeviceID,
	}
	if !remote {
		return snap
	}
	if st, err := dev.ServerStatus(ctx); err == nil {
		snap.conn = st
	}
	if !snap.conn.Connected {
		return snap
	}
	if !snap.conn.Reachable {
		snap.connErr = snap.conn.Error
		return snap
	}
	users, err := dev.ServerListUsers(ctx)
	if err != nil {
		snap.connErr = err.Error()
		return snap
	}
	snap.connUsers = users
	if devs, derr := dev.ServerListDevices(ctx); derr == nil {
		snap.connDevices = devs
	}
	return snap
}

// teamApply makes snap what the card draws. UI thread.
func (s *Shell) teamApply(snap teamSnapshot) {
	u := &s.team.ui
	if !snap.remote && u.connChecked && snap.conn.Connected &&
		u.conn.ServerID == snap.conn.ServerID && u.conn.URL == snap.conn.URL {
		// A local-only reading must not forget what the last live check found.
		snap.conn.Reachable, snap.conn.Error = u.conn.Reachable, u.conn.Error
		snap.connUsers, snap.connDevices, snap.connErr, snap.remote = u.connUsers, u.connDevices, u.connErr, true
	}
	u.conn = snap.conn
	u.connChecked = snap.remote || !snap.conn.Connected
	if snap.remote {
		u.fastProbedAt = time.Now()
	}
	u.deviceID, u.deviceName = snap.deviceID, snap.deviceName
	u.connUsers, u.connDevices, u.connErr = snap.connUsers, snap.connDevices, snap.connErr
	u.loaded, u.loadedAt = true, time.Now()
	joinedAlts := strings.Join(u.conn.AlternateURLs, ", ")
	if u.altURLsSynced != joinedAlts {
		u.altURLsSynced = joinedAlts
		s.setStr(teamKeyConnAltURLs, &u.altURLsDraft, joinedAlts)
	}
	if !u.conn.Connected {
		u.connInvite = nil
		u.accounts.forget("client")
	}
	if u.inviteRole == "" {
		u.inviteRole = "member"
	}
}

// teamEnsureLoaded is called at the top of every render of the card. It
// starts a refresh when the snapshot is missing or stale and returns at
// once. Only a disconnected state (one small local file, zero network) is
// read in place.
func (s *Shell) teamEnsureLoaded() {
	u := &s.team.ui
	if u.busy != "" || u.refreshing {
		return
	}
	if u.loaded && time.Since(u.loadedAt) < teamStaleAfter {
		return
	}
	_, dir := s.teamCore()
	heavy := control.LoadServerClient(dir).Connected()
	if !heavy || s.team.inline {
		s.teamApply(s.teamGather(context.Background(), true))
		return
	}
	if !u.loaded {
		// Show what this machine knows now; the live check follows.
		s.teamApply(s.teamGather(context.Background(), false))
	}
	s.teamRefreshAsync()
}

// teamRefreshAsync fetches a fresh snapshot on a goroutine and applies it on
// the UI thread, unless an action finished in the meantime.
func (s *Shell) teamRefreshAsync() {
	u := &s.team.ui
	if u.refreshing {
		return
	}
	u.refreshing = true
	epoch := u.epoch
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		snap := s.teamGather(ctx, true)
		s.onMain(func() {
			u.refreshing = false
			if u.epoch != epoch || u.busy != "" {
				return
			}
			s.teamApply(snap)
		})
	}()
}

// teamAct runs one button's work off the UI thread. work must not touch UI
// state; what it wants to change there goes into the func it returns, which
// runs on the UI thread after the fresh snapshot was applied. One action
// runs at a time.
func (s *Shell) teamAct(kind, card string, work func(ctx context.Context) (func(), error)) {
	u := &s.team.ui
	if u.busy != "" {
		return
	}
	u.busy, u.err, u.errCard = kind, "", card
	u.epoch++
	run := func() (teamSnapshot, func(), error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		done, err := work(ctx)
		return s.teamGather(ctx, true), done, err
	}
	finish := func(snap teamSnapshot, done func(), err error) {
		u.busy = ""
		u.epoch++
		s.teamApply(snap)
		if err != nil {
			u.err = err.Error()
		} else if done != nil {
			done()
		}
		s.invalidate()
	}
	if s.team.inline {
		finish(run())
		return
	}
	s.invalidate()
	go func() {
		snap, done, err := run()
		s.onMain(func() { finish(snap, done, err) })
	}()
}

func (s *Shell) teamFail(card, msg string) {
	u := &s.team.ui
	u.err, u.errCard = msg, card
	s.invalidate()
}

func (s *Shell) teamDraft(key string, ptr *string) string {
	return strings.TrimSpace(s.strSig(key, ptr).Peek())
}

func (s *Shell) teamOpenURL(u string) {
	if u == "" || s.panel == nil {
		return
	}
	if err := exec.Command("open", u).Start(); err != nil {
		s.viewsSetNotice(err.Error())
	}
}

// ---------- Actions ----------

func (s *Shell) teamActConnect() {
	u := &s.team.ui
	rawAlts := s.teamDraft(teamKeyConnAltURLs, &u.altURLsDraft)
	var altList []string
	if rawAlts != "" {
		altList = []string{rawAlts}
	}
	req := control.ServerJoinRequest{
		URL:           s.teamDraft(teamKeyConnURL, &u.urlDraft),
		AlternateURLs: altList,
		Code:          s.teamDraft(teamKeyConnCode, &u.codeDraft),
		DisplayName:   s.teamDraft(teamKeyConnName, &u.displayDraft),
		Handle:        strings.TrimPrefix(s.teamDraft(teamKeyConnHandle, &u.handleDraft), "@"),
		Password:      s.strSig(teamKeyConnPass, &u.passDraft).Peek(),
	}
	if u.connLogin {
		req.Code, req.DisplayName = "", ""
		if req.URL == "" || req.Handle == "" || req.Password == "" {
			s.teamFail("client", s.tr("请填写服务器地址、@handle 和密码", "Enter the server address, your @handle and the password"))
			return
		}
	} else {
		if req.URL == "" || req.Code == "" {
			s.teamFail("client", s.tr("请填写服务器地址和邀请码", "Enter the server address and the invite code"))
			return
		}
		if msg := s.teamPasswordProblem(req.Password); req.Password != "" && msg != "" {
			s.teamFail("client", msg)
			return
		}
	}
	s.teamAct("connect", "client", func(ctx context.Context) (func(), error) {
		dev, _ := s.teamCore()
		st, err := dev.ServerJoin(ctx, req)
		if err != nil {
			return nil, err
		}
		return func() {
			s.setStr(teamKeyConnCode, &u.codeDraft, "")
			s.setStr(teamKeyConnPass, &u.passDraft, "")
			s.viewsSetNotice(s.tr("已加入团队服务端：", "Joined team server: ") + st.ServerName)
		}, nil
	})
}

func (s *Shell) teamActSaveAlternateURLs() {
	u := &s.team.ui
	raw := s.teamDraft(teamKeyConnAltURLs, &u.altURLsDraft)
	var list []string
	if raw != "" {
		list = []string{raw}
	}
	s.teamAct("save-alts", "client", func(ctx context.Context) (func(), error) {
		dev, _ := s.teamCore()
		if _, err := dev.SetAlternateURLs(list); err != nil {
			return nil, err
		}
		return func() {
			s.viewsSetNotice(s.tr("已保存备用 / Tailscale 地址并完成连通性检测", "Saved backup / Tailscale URLs and probed reachability"))
		}, nil
	})
}

func (s *Shell) renderTeamTailscaleStatusRow(conn control.ServerStatusResponse) {
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
		ui.Text("Tailscale").Style(style.Width(92), style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.NoShrink(true))
		if len(conn.LocalTailscaleIPs) > 0 {
			s.consolePill(
				s.tr("本机已就绪 · ", "Local ready · ")+strings.Join(conn.LocalTailscaleIPs, ", "),
				theme.OkBg, theme.OkFg,
			)
		} else {
			s.consolePill(s.tr("未检测到本机 Tailscale 网卡", "No local Tailscale tunnel detected"), theme.Paper3, theme.Ink3)
		}
		ui.Text(s.tr("支持配置 Tailscale 100.x.y.z 或 MagicDNS (*.ts.net)，主地址不可达时自动秒级切换。",
			"Supports Tailscale 100.x.y.z and MagicDNS (*.ts.net) with automatic failover.")).
			Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
	})
}

func (s *Shell) teamActDisconnect() {
	s.teamAct("disconnect", "client", func(ctx context.Context) (func(), error) {
		dev, _ := s.teamCore()
		if _, err := dev.ServerLeave(ctx, false); err != nil {
			return nil, err
		}
		return func() {
			s.viewsSetNotice(s.tr("已断开与团队服务端的连接", "Disconnected from the team server"))
		}, nil
	})
}

// teamActClientInvite mints a "device" invite (another device of this user)
// or a "member" invite (a new teammate; admins only) on the connected server.
func (s *Shell) teamActClientInvite(kind string) {
	role := s.team.ui.inviteRole
	if role == "" {
		role = "member"
	}
	s.teamAct("invite-"+kind, "client", func(ctx context.Context) (func(), error) {
		dev, dir := s.teamCore()
		var inv control.ServerInvite
		var err error
		if kind == "device" {
			inv, err = dev.ServerCreateDeviceInvite(ctx)
		} else {
			inv, err = dev.ServerCreateInvite(ctx, control.ServerInviteRequest{Role: role})
		}
		if err != nil {
			return nil, err
		}
		cfg := control.LoadServerClient(dir)
		inv.JoinCommand = teamJoinCommand(cfg.URL, inv.Code)
		return func() {
			s.team.ui.connInvite, s.team.ui.connInviteKind = &inv, kind
		}, nil
	})
}

func (s *Shell) teamActClientRevoke(deviceID string) {
	s.teamAct("revoke:"+deviceID, "client", func(ctx context.Context) (func(), error) {
		dev, _ := s.teamCore()
		if _, err := dev.ServerRevokeDevice(ctx, deviceID); err != nil {
			return nil, err
		}
		return func() {
			s.viewsSetNotice(s.tr("已吊销该设备的访问令牌", "Device access revoked"))
		}, nil
	})
}

// ---------- Rendering ----------

// renderTeamServerCards renders the Team Server client connection card at the
// top of Settings -> Team.
func (s *Shell) renderTeamServerCards(host SurfaceHost) {
	s.teamEnsureLoaded()
	s.renderTeamPassportCard()
	s.renderTeamClientCard(host)
	s.renderTeamLANPeerConnectionsCard(host)
	s.renderLANGatewayCard(host)
}

func (s *Shell) teamBusyLabel(kind, label string) string {
	if s.team.ui.busy == kind {
		return s.tr("处理中…", "Working…")
	}
	return label
}

func (s *Shell) teamCardHeader(title, subtitle string, pill func()) {
	ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
		ui.Text(title).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
		if pill != nil {
			pill()
		}
	})
	ui.Text(subtitle).Style(style.FontSize(12), style.TextColor(theme.Ink3))
}

func (s *Shell) teamErrorLine(card string) {
	u := &s.team.ui
	if u.err == "" || u.errCard != card {
		return
	}
	ui.Text(u.err).Style(style.FontSize(12), style.TextColor(theme.ErrFg))
	if runtime.GOOS == "darwin" && (strings.Contains(strings.ToLower(u.err), "no route to host") || strings.Contains(u.err, "本地网络")) {
		ui.Row().Style(style.Padding(2, 0, 0, 0)).Children(func() {
			s.consoleCardQuietBtn("team-open-local-net-"+card, s.tr("打开「本地网络」权限设置", "Open Local Network Privacy Settings"), func() {
				macos.OpenPrivacyPane("local_network")
			})
		})
	}
}

func (s *Shell) teamFieldRow(key, label, placeholder string, ptr *string, submit func()) {
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(label).Style(style.Width(92), style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.NoShrink(true))
		s.bindInput(key, ptr, nil).
			Placeholder(placeholder).
			OnSubmit(submit).Key("in-" + key).Label(label).
			Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
	})
}

func (s *Shell) teamInfoRow(label, value string, monoValue bool) {
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(label).Style(style.Width(92), style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.NoShrink(true))
		val := ui.Text(value)
		if monoValue {
			val.Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0))
		} else {
			val.Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0))
		}
	})
}

// teamCopyRow shows one copyable value with its Copy button.
func (s *Shell) teamCopyRow(key, text string) {
	ui.Row().Key(key).Style(
		style.Padding(8, 12), style.Radius(10), style.Gap(10), style.Align(style.Center),
		style.Background(theme.Paper2),
	).Children(func() {
		ui.Text(text).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0))
		s.consoleCardQuietBtn(key+"-copy", s.tr("复制", "Copy"), func() {
			s.copyText(text)
			s.viewsSetNotice(s.tr("已复制到剪贴板", "Copied to clipboard"))
		})
	})
}

func (s *Shell) teamRolePill(role string) {
	lk := curLook()
	if role == "admin" {
		s.consolePill("admin", lk.TonalBg, lk.Accent.Primary)
		return
	}
	if role == "" {
		role = "member"
	}
	s.consolePill(role, theme.Paper3, theme.Ink3)
}

func (s *Shell) teamInviteBox(key, title string, inv *control.ServerInvite) {
	if inv == nil || inv.Code == "" {
		return
	}
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
		if !inv.ExpiresAt.IsZero() {
			title = fmt.Sprintf(s.tr("%s · %s 前有效，仅可使用一次", "%s · single use, valid until %s"), title, inv.ExpiresAt.Local().Format("01-02 15:04"))
		}
		ui.Text(title).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
		s.teamCopyRow(key+"-code", inv.Code)
		s.teamCopyRow(key+"-cmd", inv.JoinCommand)
	})
}

// teamUserRow shows one user. With a non-empty card ("client") the reader is
// an admin on the connected server and gets a button that opens the account's
// controls.
func (s *Shell) teamUserRow(key string, usr control.ServerUser, self bool, card string) {
	ui.Row().Key(key).Style(style.Gap(8), style.Align(style.Center), style.Padding(2, 0)).Children(func() {
		dot := theme.Ink3
		if usr.Online {
			dot = theme.OkFg
		}
		ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(dot), style.NoShrink(true))
		ui.Text(usr.DisplayName).Style(style.FontSize(13), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
		ui.Text("@" + usr.Handle).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
		s.teamRolePill(usr.Role)
		if self {
			s.consolePill(s.tr("我", "You"), theme.Paper3, theme.Ink2)
		}
		if usr.Status != "" && usr.Status != "active" {
			s.consolePill(s.tr("已停用", "Disabled"), theme.ErrBg, theme.ErrFg)
		}
		ui.Spacer()
		state := s.tr("离线", "Offline")
		if usr.Online {
			state = s.tr("在线", "Online")
		}
		ui.Text(state).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.NoShrink(true))
		if card != "" {
			s.consoleCardGhostBtn(key+"-manage", s.tr("管理", "Manage"), func() { s.teamToggleManage(card, usr.UID) }).
				Label(s.tr("管理 @", "Manage @") + usr.Handle)
		}
	})
	if card != "" && s.team.ui.accounts.manage == card+"|"+usr.UID {
		s.renderTeamAccountPanel(key+"-panel", card, usr, self)
	}
}

// renderTeamClientCard renders this device as a client of an Agent Lite Server.
func (s *Shell) renderTeamClientCard(host SurfaceHost) {
	u := &s.team.ui
	conn := u.conn
	s.renderSettingCardChrome("", "c-set-team-client", host, func() {
		s.teamCardHeader(
			s.tr("连接到团队服务端", "Connect to Team Server"),
			s.tr("用账号密码或邀请码接入独立部署的 Agent Lite Server，跨设备同步会话并与同事共享项目。", "Connect this client to an Agent Lite Server with your account or an invite code to sync sessions and share team projects."),
			func() {
				switch {
				case !conn.Connected:
					s.consolePill(s.tr("未连接", "Not connected"), theme.Paper3, theme.Ink3)
				case !u.connChecked:
					s.consolePill(s.tr("检查中…", "Checking…"), theme.WaitBg, theme.WaitFg)
				case conn.Reachable:
					s.consolePill(s.tr("已连接", "Connected"), theme.OkBg, theme.OkFg)
				default:
					s.consolePill(s.tr("无法连接", "Unreachable"), theme.ErrBg, theme.ErrFg)
				}
			})
		s.teamErrorLine("client")

		if !conn.Connected {
			mode := 1
			if u.connLogin {
				mode = 0
			}
			s.consoleSegmentedLabeled("team-conn-mode",
				[]string{s.tr("账号登录 (@handle + 密码)", "Sign in (@handle + password)"), s.tr("邀请码加入", "Join with a code")},
				nil, mode, func(i int) {
					u.connLogin = i == 0
					u.err = ""
					s.invalidate()
				})
			s.teamFieldRow(teamKeyConnURL, s.tr("服务器地址", "Server address"), "http://10.10.10.44:19880", &u.urlDraft, s.teamActConnect)
			s.teamFieldRow(teamKeyConnAltURLs, s.tr("备用 / Tailscale", "Backup / Tailscale"), s.tr("可选，如 http://100.88.1.2:19880（多个用逗号分隔）", "Optional, e.g. http://100.88.1.2:19880 (comma-separated)"), &u.altURLsDraft, s.teamActConnect)
			s.renderTeamTailscaleStatusRow(conn)
			if u.connLogin {
				s.teamFieldRow(teamKeyConnHandle, "@handle", s.tr("你的团队账号", "Your team account"), &u.handleDraft, s.teamActConnect)
				s.teamPasswordRow(teamKeyConnPass, s.tr("密码", "Password"), "", &u.passDraft, s.teamActConnect)
				s.teamPlainHTTPNote(s.strSig(teamKeyConnURL, &u.urlDraft).Get())
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
					s.consolePrimaryBtn("team-conn-login", s.teamBusyLabel("connect", s.tr("登录并连接", "Sign In & Connect")), s.teamActConnect)
					ui.Text(s.tr("忘记密码时，请管理员重置。", "Forgot it? Ask an admin to reset it.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				return
			}
			s.teamFieldRow(teamKeyConnCode, s.tr("邀请码", "Invite code"), "AL-XXXX-XXXX-XXXX", &u.codeDraft, s.teamActConnect)
			s.teamFieldRow(teamKeyConnName, s.tr("显示昵称", "Display name"), s.tr("留空使用系统用户名", "Empty: your system user name"), &u.displayDraft, s.teamActConnect)
			s.teamFieldRow(teamKeyConnHandle, "@handle", s.tr("留空按昵称生成（小写字母、数字、下划线）", "Empty: derived from the name (a-z, 0-9, _)"), &u.handleDraft, s.teamActConnect)
			s.teamPasswordRow(teamKeyConnPass, s.tr("登录密码", "Password"), s.tr("可选，至少 8 位；用于在其他设备登录", "Optional, 8+ characters; signs in your other devices"), &u.passDraft, s.teamActConnect)
			if s.strSig(teamKeyConnPass, &u.passDraft).Get() != "" {
				s.teamPlainHTTPNote(s.strSig(teamKeyConnURL, &u.urlDraft).Get())
			}
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				s.consolePrimaryBtn("team-conn-join", s.teamBusyLabel("connect", s.tr("连接并加入", "Connect & Join")), s.teamActConnect)
			})
			return
		}

		admin := conn.Role == "admin"

		name := conn.ServerName
		if name == "" {
			name = conn.URL
		}
		s.teamInfoRow(s.tr("服务器", "Server"), name, false)
		addrDisplay := conn.URL
		if conn.ActiveURL != "" && conn.ActiveURL != conn.URL {
			addrDisplay = fmt.Sprintf(s.tr("%s（当前生效：%s）", "%s (active: %s)"), conn.URL, conn.ActiveURL)
		}
		s.teamInfoRow(s.tr("主地址", "Primary URL"), addrDisplay, true)
		s.renderTeamTailscaleStatusRow(conn)
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("备用 / Tailscale", "Backup / Tailscale")).Style(style.Width(92), style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.NoShrink(true))
			s.bindInput(teamKeyConnAltURLs, &u.altURLsDraft, nil).
				Placeholder(s.tr("如 http://100.88.1.2:19880, https://team.tailnet.ts.net", "e.g. http://100.88.1.2:19880, https://team.tailnet.ts.net")).
				OnSubmit(s.teamActSaveAlternateURLs).Key("in-" + teamKeyConnAltURLs).Label(s.tr("备用 / Tailscale 地址", "Backup / Tailscale URLs")).
				Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
			s.consoleCardQuietBtn("team-save-alts", s.teamBusyLabel("save-alts", s.tr("保存并测速", "Save & Probe")), s.teamActSaveAlternateURLs)
		})
		if len(conn.Endpoints) > 0 {
			ui.Column().Key("team-ep-probes").Style(style.Width(style.Fill), style.Gap(4), style.Padding(2, 0, 2, 100)).Children(func() {
				for idx, ep := range conn.Endpoints {
					ep := ep
					ui.Row().Key(fmt.Sprintf("team-ep-%d", idx)).Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
						clsLbl := strings.ToUpper(ep.Class)
						if ep.Class == "tailscale" {
							clsLbl = "Tailscale"
						}
						s.consolePill(clsLbl, theme.Paper2, theme.Ink2)
						ui.Text(ep.URL).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink))
						switch {
						case ep.Active && ep.Reachable:
							s.consolePill(fmt.Sprintf(s.tr("当前生效 · %dms", "Active · %dms"), ep.LatencyMs), theme.OkBg, theme.OkFg)
						case ep.Reachable:
							s.consolePill(fmt.Sprintf(s.tr("备用可达 · %dms", "Standby OK · %dms"), ep.LatencyMs), theme.OkBg, theme.OkFg)
						default:
							s.consolePill(s.tr("不可达", "Unreachable"), theme.ErrBg, theme.ErrFg)
						}
					})
				}
			})
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("我的身份", "Signed in as")).Style(style.Width(92), style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.NoShrink(true))
			if conn.DisplayName != "" {
				ui.Text(conn.DisplayName).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.SingleLine(true))
			}
			ui.Text("@" + conn.Handle).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink), style.SingleLine(true))
			s.teamRolePill(conn.Role)
		})
		device := u.deviceName
		if device == "" {
			device = conn.DeviceID
		}
		s.teamInfoRow(s.tr("本设备", "This device"), device, false)
		if u.connChecked && !conn.Reachable && u.connErr != "" {
			ui.Text(u.connErr).Style(style.FontSize(12), style.TextColor(theme.ErrFg))
		}

		// Members & Devices
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(curLook().Divider))
		online := 0
		for _, usr := range u.connUsers {
			if usr.Online {
				online++
			}
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("团队成员 %d · 在线 %d", "Team members %d · Online %d"), len(u.connUsers), online)).Style(style.FontSize(13), style.FontWeight(500), style.TextColor(theme.Ink))
			ui.Spacer()
			refresh := s.tr("刷新", "Refresh")
			if u.refreshing {
				refresh = s.tr("刷新中…", "Refreshing…")
			}
			s.consoleCardGhostBtn("team-conn-refresh", refresh, func() {
				u.loaded = false
				s.invalidate()
			})
		})
		card := ""
		if admin {
			card = "client"
			s.renderTeamNewUser(card)
		}
		var mine control.ServerUser
		for _, usr := range u.connUsers {
			usr := usr
			if usr.UID == conn.UID {
				mine = usr
			}
			s.teamUserRow("team-cu-"+usr.UID, usr, usr.UID == conn.UID, card)
			for _, d := range u.connDevices {
				d := d
				if d.UID != usr.UID {
					continue
				}
				ui.Row().Key("team-cd-"+d.DeviceID).Style(
					style.Padding(6, 12), style.Radius(10), style.Gap(8), style.Align(style.Center),
					style.Background(theme.Paper2),
				).Children(func() {
					dName := d.Name
					if dName == "" {
						dName = d.DeviceID
					}
					ui.Text(dName).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.SingleLine(true))
					ui.Text(d.Platform).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
					ui.Spacer()
					switch {
					case d.Revoked:
						s.consolePill(s.tr("已吊销", "Revoked"), theme.Paper3, theme.Ink3)
					case d.DeviceID == u.deviceID || d.DeviceID == conn.DeviceID:
						s.consolePill(s.tr("本机", "This Mac"), theme.Paper3, theme.Ink2)
					default:
						s.consoleCardMutedGhostBtn("team-cd-rv-"+d.DeviceID, s.tr("吊销", "Revoke"), true, func() {
							s.teamActClientRevoke(d.DeviceID)
						})
					}
				})
			}
		}
		if mine.UID != "" && conn.Reachable {
			s.renderTeamOwnPassword(mine.HasPassword)
		}

		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			s.consoleQuietBtn("team-conn-device", s.teamBusyLabel("invite-device", s.tr("添加我的另一台设备", "Add My Other Device")), func() {
				s.teamActClientInvite("device")
			})
			if admin {
				s.consoleQuietBtn("team-conn-invite", s.teamBusyLabel("invite-member", s.tr("邀请新成员", "Invite Teammate")), func() {
					s.teamActClientInvite("member")
				})
			}
			if conn.URL != "" {
				s.consoleQuietBtn("team-conn-web", s.tr("打开 Web 管理台", "Open Web Console"), func() {
					s.teamOpenURL(conn.URL)
				})
			}
			s.consoleQuietBtn("team-conn-leave", s.teamBusyLabel("disconnect", s.tr("断开连接", "Disconnect")), s.teamActDisconnect)
		})
		if u.connInvite != nil {
			title := s.tr("新成员邀请码", "Teammate invite code")
			if u.connInviteKind == "device" {
				title = s.tr("设备接入码（在另一台设备上使用）", "Device code (use it on your other device)")
			}
			s.teamInviteBox("team-conn-inv", title, u.connInvite)
		}
	})
}
