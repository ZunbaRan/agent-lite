package shell

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/macos"
	"agentlite/internal/serve"
	"agentlite/internal/theme"
)

// Settings -> Team: the two team server cards.
//
//   - Card A, "Host Team Server": start, stop and manage the team server
//     embedded in this app.
//   - Card B, "Connect to Team Server": this device as a client of a team
//     server, the hosted one or a remote one.
//
// Rendering never talks to the network. The cards draw a cached snapshot
// (teamUIState); every button runs its work on a goroutine (teamAct) and a
// refresh fetches the next snapshot the same way (teamRefreshAsync), each
// handing its result back through onMain. An unreachable server costs a
// spinner, not a stalled frame.

const (
	teamStaleAfter = 10 * time.Second

	teamKeyHostName   = "team:host:name"
	teamKeyHostListen = "team:host:listen"
	teamKeyHostDir    = "team:host:dir"
	teamKeyConnURL    = "team:conn:url"
	teamKeyConnCode   = "team:conn:code"
	teamKeyConnName   = "team:conn:display"
	teamKeyConnHandle = "team:conn:handle"
	teamKeyConnPass   = "team:conn:password"
)

// teamUIState is what the cards draw. Only the UI thread touches it.
type teamUIState struct {
	loaded     bool
	loadedAt   time.Time
	refreshing bool
	epoch      uint64 // bumps with every action; a refresh older than it is dropped
	busy       string // the action in flight, or ""
	err        string // what the last action failed with
	errCard    string // "host" | "client": where err is shown

	host        control.HostServerStatusResponse
	conn        control.ServerStatusResponse
	connChecked bool // conn.Reachable comes from a live check
	deviceID    string
	deviceName  string
	hostUsers   []control.ServerUser
	hostDevices []control.ServerDevice
	connUsers   []control.ServerUser
	connErr     string

	// Card A drafts
	draftsInit  bool
	nameDraft   string
	listenDraft string
	dirDraft    string
	shellDraft  bool
	inviteRole  string // "member" | "admin"
	hostInvite  *control.ServerInvite

	// Card B drafts
	urlDraft       string
	codeDraft      string
	displayDraft   string
	handleDraft    string
	connInvite     *control.ServerInvite
	connInviteKind string // "device" | "member"
	connLogin      bool   // the form signs in to an account instead of using a code
	passDraft      string

	accounts teamAccountsUI
}

// teamSnapshot is one reading of the team state, taken off the UI thread.
type teamSnapshot struct {
	remote      bool // the connected server was asked, not only the stored config
	host        control.HostServerStatusResponse
	conn        control.ServerStatusResponse
	deviceID    string
	deviceName  string
	hostUsers   []control.ServerUser
	hostDevices []control.ServerDevice
	connUsers   []control.ServerUser
	connErr     string
}

// teamGather reads the team state. It touches no UI state, so any goroutine
// may call it. With remote == false it stays on this machine: the stored
// connection and the embedded server.
func (s *Shell) teamGather(ctx context.Context, remote bool) teamSnapshot {
	dev, host, dir := s.teamCore()
	snap := teamSnapshot{remote: remote}
	snap.host, _ = dev.HostServerStatus(ctx)
	cfg := control.LoadServerClient(dir)
	snap.deviceID, snap.deviceName = cfg.DeviceID, cfg.DeviceName
	if snap.host.Running {
		if srv := host.Server(); srv != nil {
			snap.hostUsers, _ = srv.ListUsers()
			snap.hostDevices, _ = srv.ListDevices()
		}
	}
	if !cfg.Connected() {
		return snap
	}
	snap.conn = control.ServerStatusResponse{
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
	return snap
}

// teamApply makes snap what the cards draw. UI thread.
func (s *Shell) teamApply(snap teamSnapshot) {
	u := &s.team.ui
	if !snap.remote && u.connChecked && snap.conn.Connected &&
		u.conn.ServerID == snap.conn.ServerID && u.conn.URL == snap.conn.URL {
		// A local-only reading must not forget what the last live check found.
		snap.conn.Reachable, snap.conn.Error = u.conn.Reachable, u.conn.Error
		snap.connUsers, snap.connErr, snap.remote = u.connUsers, u.connErr, true
	}
	wasRunning := u.host.Running
	u.host, u.conn = snap.host, snap.conn
	u.connChecked = snap.remote || !snap.conn.Connected
	u.deviceID, u.deviceName = snap.deviceID, snap.deviceName
	u.hostUsers, u.hostDevices = snap.hostUsers, snap.hostDevices
	u.connUsers, u.connErr = snap.connUsers, snap.connErr
	u.loaded, u.loadedAt = true, time.Now()
	if !u.conn.Connected {
		u.connInvite = nil
		u.accounts.forget("client")
	}
	if !u.host.Running {
		u.hostInvite = nil
		u.accounts.forget("host")
	}
	if u.inviteRole == "" {
		u.inviteRole = "member"
	}
	if !u.draftsInit || (wasRunning && !u.host.Running) {
		u.draftsInit = true
		s.setStr(teamKeyHostName, &u.nameDraft, u.host.Name)
		s.setStr(teamKeyHostListen, &u.listenDraft, u.host.Listen)
		s.setStr(teamKeyHostDir, &u.dirDraft, u.host.DataDir)
		u.shellDraft = u.host.ServerShell
	}
}

// teamEnsureLoaded is called at the top of every render of the cards. It
// starts a refresh when the snapshot is missing or stale and returns at
// once. Only a state that needs no network and no running server (nothing
// hosted, nothing joined: one small file) is read in place.
func (s *Shell) teamEnsureLoaded() {
	u := &s.team.ui
	if u.busy != "" || u.refreshing {
		return
	}
	if u.loaded && time.Since(u.loadedAt) < teamStaleAfter {
		return
	}
	_, host, dir := s.teamCore()
	heavy := host.Server() != nil || control.LoadServerClient(dir).Connected()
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

func (s *Shell) teamHostStartReq() control.HostServerStartRequest {
	u := &s.team.ui
	shell := u.shellDraft
	return control.HostServerStartRequest{
		Name:        s.teamDraft(teamKeyHostName, &u.nameDraft),
		Listen:      s.teamDraft(teamKeyHostListen, &u.listenDraft),
		DataDir:     s.teamDraft(teamKeyHostDir, &u.dirDraft),
		ServerShell: &shell,
	}
}

func (s *Shell) teamActStart(join bool) {
	req := s.teamHostStartReq()
	kind := "start"
	if join {
		kind = "start-join"
	}
	s.teamAct(kind, "host", func(ctx context.Context) (func(), error) {
		var err error
		if join {
			_, err = s.teamHostAndJoin(ctx, req)
		} else {
			dev, _, _ := s.teamCore()
			_, err = dev.HostServerStart(ctx, req)
		}
		if err != nil {
			return nil, err
		}
		return func() {
			if join {
				s.viewsSetNotice(s.tr("团队服务端已启动，本机已作为管理员接入", "Team server started; this Mac joined as admin"))
			} else {
				s.viewsSetNotice(s.tr("团队服务端已启动", "Team server started"))
			}
		}, nil
	})
}

func (s *Shell) teamActJoinLocal() {
	s.teamAct("join-local", "host", func(ctx context.Context) (func(), error) {
		// An empty request keeps the running server's settings and only joins.
		if _, err := s.teamHostAndJoin(ctx, control.HostServerStartRequest{}); err != nil {
			return nil, err
		}
		return func() {
			s.viewsSetNotice(s.tr("本机已作为管理员接入", "This Mac joined as admin"))
		}, nil
	})
}

func (s *Shell) teamActStop() {
	s.teamAct("stop", "host", func(ctx context.Context) (func(), error) {
		dev, _, _ := s.teamCore()
		if _, err := dev.HostServerStop(ctx); err != nil {
			return nil, err
		}
		return func() {
			s.viewsSetNotice(s.tr("团队服务端已停止", "Team server stopped"))
		}, nil
	})
}

func (s *Shell) teamActHostInvite() {
	role := s.team.ui.inviteRole
	s.teamAct("host-invite", "host", func(ctx context.Context) (func(), error) {
		_, host, _ := s.teamCore()
		srv := host.Server()
		if srv == nil {
			return nil, errors.New(s.tr("团队服务端未运行", "The team server is not running"))
		}
		inv, err := srv.CreateInvite(serve.InviteRequest{Role: role})
		if err != nil {
			return nil, err
		}
		inv.JoinCommand = teamJoinCommand(srv.PrimaryURL(), inv.Code)
		return func() { s.team.ui.hostInvite = &inv }, nil
	})
}

func (s *Shell) teamActHostRevoke(deviceID string) {
	s.teamAct("revoke:"+deviceID, "host", func(ctx context.Context) (func(), error) {
		_, host, _ := s.teamCore()
		srv := host.Server()
		if srv == nil {
			return nil, errors.New(s.tr("团队服务端未运行", "The team server is not running"))
		}
		if err := srv.RevokeDevice(deviceID); err != nil {
			return nil, err
		}
		return func() {
			s.viewsSetNotice(s.tr("已吊销该设备的访问令牌", "Device access revoked"))
		}, nil
	})
}

func (s *Shell) teamActConnect() {
	u := &s.team.ui
	req := control.ServerJoinRequest{
		URL:         s.teamDraft(teamKeyConnURL, &u.urlDraft),
		Code:        s.teamDraft(teamKeyConnCode, &u.codeDraft),
		DisplayName: s.teamDraft(teamKeyConnName, &u.displayDraft),
		Handle:      strings.TrimPrefix(s.teamDraft(teamKeyConnHandle, &u.handleDraft), "@"),
		Password:    s.strSig(teamKeyConnPass, &u.passDraft).Peek(),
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
		dev, _, _ := s.teamCore()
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

func (s *Shell) teamActDisconnect() {
	s.teamAct("disconnect", "client", func(ctx context.Context) (func(), error) {
		dev, _, _ := s.teamCore()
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
	s.teamAct("invite-"+kind, "client", func(ctx context.Context) (func(), error) {
		dev, _, dir := s.teamCore()
		var inv control.ServerInvite
		var err error
		if kind == "device" {
			inv, err = dev.ServerCreateDeviceInvite(ctx)
		} else {
			inv, err = dev.ServerCreateInvite(ctx, control.ServerInviteRequest{Role: "member"})
		}
		if err != nil {
			return nil, err
		}
		cfg := control.LoadServerClient(dir)
		inv.JoinCommand = teamJoinCommand(s.teamShareURL(cfg.URL, cfg.ServerID), inv.Code)
		return func() {
			s.team.ui.connInvite, s.team.ui.connInviteKind = &inv, kind
		}, nil
	})
}

// ---------- Rendering ----------

// renderTeamServerCards renders Card A and Card B at the top of Settings -> Team.
func (s *Shell) renderTeamServerCards(host SurfaceHost) {
	s.teamEnsureLoaded()
	s.renderTeamHostCard(host)
	s.renderTeamClientCard(host)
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

// teamUserRow shows one user. With a card ("host" or "client") the reader is
// an admin there and gets a button that opens the account's controls.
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

// renderTeamHostCard renders Card A: the team server hosted by this app.
func (s *Shell) renderTeamHostCard(host SurfaceHost) {
	u := &s.team.ui
	hs := u.host
	s.renderSettingCardChrome("", "c-set-team-host", host, func() {
		s.teamCardHeader(
			s.tr("本机托管团队服务端", "Host Team Server"),
			s.tr("在这台 Mac 上运行团队服务端，局域网内的同事凭邀请码加入。", "Run the team server on this Mac; teammates on the LAN join with an invite code."),
			func() {
				if hs.Running {
					s.consolePill(s.tr("运行中", "Running"), theme.OkBg, theme.OkFg)
				} else {
					s.consolePill(s.tr("已停止", "Stopped"), theme.Paper3, theme.Ink3)
				}
			})
		s.teamErrorLine("host")

		if !hs.Running {
			start := func() { s.teamActStart(false) }
			s.teamFieldRow(teamKeyHostName, s.tr("服务名称", "Server name"), control.DefaultServerName, &u.nameDraft, start)
			s.teamFieldRow(teamKeyHostListen, s.tr("监听地址", "Listen address"), control.DefaultServerListen, &u.listenDraft, start)
			s.teamFieldRow(teamKeyHostDir, s.tr("数据目录", "Data directory"), hs.DataDir, &u.dirDraft, start)
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("允许服务端 Shell (--server-shell)", "Allow server shell (--server-shell)")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
					ui.Text(s.tr("默认关闭：所有成员的服务端 Agent 共用本机同一个系统账户。", "Off by default: every member's server-side agent runs as this Mac's one OS user.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("team-host-shell", s.tr("允许服务端 Shell", "Allow server shell"), u.shellDraft, func() {
					u.shellDraft = !u.shellDraft
					s.invalidate()
				})
			})
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				s.consolePrimaryBtn("team-host-start", s.teamBusyLabel("start", s.tr("启动团队服务端", "Start Server")), start)
				s.consoleQuietBtn("team-host-start-join", s.teamBusyLabel("start-join", s.tr("启动并以管理员接入", "Start & Join as Admin")), func() { s.teamActStart(true) })
			})
			return
		}

		joined := u.conn.Connected && u.conn.ServerID != "" && u.conn.ServerID == hs.ServerID

		s.teamInfoRow(s.tr("服务名称", "Server name"), hs.Name, false)
		s.teamInfoRow(s.tr("监听地址", "Listen address"), hs.Addr, true)
		s.teamInfoRow(s.tr("数据目录", "Data directory"), hs.DataDir, true)
		shellState := s.tr("已关闭", "Off")
		if hs.ServerShell {
			shellState = s.tr("已允许", "Allowed")
		}
		s.teamInfoRow(s.tr("服务端 Shell", "Server shell"), shellState, false)

		if len(hs.LANURLs) > 0 {
			ui.Text(s.tr("局域网访问地址", "LAN addresses")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
			for i, lan := range hs.LANURLs {
				s.teamCopyRow(fmt.Sprintf("team-host-url-%d", i), lan)
			}
		} else {
			ui.Text(s.tr("仅本机可访问（监听的是回环地址，局域网内的同事无法连接）", "Reachable from this Mac only (bound to loopback; teammates on the LAN cannot connect)")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
			if hs.LocalURL != "" {
				s.teamCopyRow("team-host-url-local", hs.LocalURL)
			}
		}

		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			if !joined {
				s.consolePrimaryBtn("team-host-join", s.teamBusyLabel("join-local", s.tr("一键以管理员接入本机", "Join This Server as Admin")), s.teamActJoinLocal)
			}
			s.consoleQuietBtn("team-host-web", s.tr("打开 Web 管理台", "Open Web Console"), func() {
				s.teamOpenURL(teamPrimaryURL(hs))
			})
			s.consoleQuietBtn("team-host-stop", s.teamBusyLabel("stop", s.tr("停止服务端", "Stop Server")), s.teamActStop)
		})

		// Invites
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(curLook().Divider))
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("邀请同事加入", "Invite a teammate")).Style(style.FontSize(13), style.FontWeight(500), style.TextColor(theme.Ink))
			ui.Spacer()
			roles := []string{"member", "admin"}
			active := 0
			if u.inviteRole == "admin" {
				active = 1
			}
			s.consoleSegmentedLabeled("team-host-inv-role", roles,
				[]string{s.tr("邀请为成员", "Invite as member"), s.tr("邀请为管理员", "Invite as admin")},
				active, func(i int) {
					u.inviteRole = roles[i]
					s.invalidate()
				})
			s.consoleQuietBtn("team-host-invite", s.teamBusyLabel("host-invite", s.tr("生成邀请码", "Generate Invite")), s.teamActHostInvite)
		})
		if u.hostInvite != nil {
			s.teamInviteBox("team-host-inv", s.tr("邀请码", "Invite code")+" · "+u.hostInvite.Role, u.hostInvite)
		}

		// Users and devices
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(curLook().Divider))
		ui.Text(fmt.Sprintf(s.tr("成员 %d · 设备 %d · 在线 %d", "Users %d · Devices %d · Online %d"), hs.Users, hs.Devices, hs.OnlineUsers)).Style(style.FontSize(13), style.FontWeight(500), style.TextColor(theme.Ink))
		if len(u.hostUsers) == 0 {
			ui.Text(s.tr("还没有成员。用上方按钮以管理员身份接入，或把邀请码发给同事。", "No users yet. Join as admin above, or send a teammate an invite code.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}
		s.renderTeamNewUser("host")
		for _, usr := range u.hostUsers {
			usr := usr
			s.teamUserRow("team-hu-"+usr.UID, usr, joined && usr.UID == u.conn.UID, "host")
			for _, d := range u.hostDevices {
				d := d
				if d.UID != usr.UID {
					continue
				}
				ui.Row().Key("team-hd-"+d.DeviceID).Style(
					style.Padding(6, 12), style.Radius(10), style.Gap(8), style.Align(style.Center),
					style.Background(theme.Paper2),
				).Children(func() {
					name := d.Name
					if name == "" {
						name = d.DeviceID
					}
					ui.Text(name).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.SingleLine(true))
					ui.Text(d.Platform).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
					ui.Spacer()
					switch {
					case d.Revoked:
						s.consolePill(s.tr("已吊销", "Revoked"), theme.Paper3, theme.Ink3)
					case d.DeviceID == u.deviceID:
						// Card B's Disconnect is how this Mac leaves.
						s.consolePill(s.tr("本机", "This Mac"), theme.Paper3, theme.Ink2)
					default:
						s.consoleCardMutedGhostBtn("team-hd-rv-"+d.DeviceID, s.tr("吊销", "Revoke"), true, func() {
							s.teamActHostRevoke(d.DeviceID)
						})
					}
				})
			}
		}
	})
}

// renderTeamClientCard renders Card B: this device as a client of a team server.
func (s *Shell) renderTeamClientCard(host SurfaceHost) {
	u := &s.team.ui
	conn := u.conn
	s.renderSettingCardChrome("", "c-set-team-client", host, func() {
		s.teamCardHeader(
			s.tr("连接到团队服务端", "Connect to Team Server"),
			s.tr("用账号密码或邀请码把这台设备接入团队服务端，与同事共享项目。", "Connect this device with your account or an invite code to share projects with teammates."),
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
			s.teamFieldRow(teamKeyConnURL, s.tr("服务器地址", "Server address"), "http://192.168.x.x:19880", &u.urlDraft, s.teamActConnect)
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
				if u.host.Running {
					ui.Text(s.tr("本机正在托管服务端：用上方卡片的管理员接入按钮即可，无需邀请码。", "This Mac hosts a server: use the admin join button in the card above, no code needed.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				}
			})
			return
		}

		hosted := u.host.Running && conn.ServerID != "" && conn.ServerID == u.host.ServerID
		admin := conn.Role == "admin"

		name := conn.ServerName
		if name == "" {
			name = conn.URL
		}
		s.teamInfoRow(s.tr("服务器", "Server"), name, false)
		s.teamInfoRow(s.tr("地址", "Address"), conn.URL, true)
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

		// Members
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
		if admin && !hosted { // the accounts of a server hosted here are managed in Card A
			card = "client"
			s.renderTeamNewUser(card)
		}
		var mine control.ServerUser
		for _, usr := range u.connUsers {
			if usr.UID == conn.UID {
				mine = usr
			}
			s.teamUserRow("team-cu-"+usr.UID, usr, usr.UID == conn.UID, card)
		}
		if mine.UID != "" && conn.Reachable {
			s.renderTeamOwnPassword(mine.HasPassword)
		}

		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			s.consoleQuietBtn("team-conn-device", s.teamBusyLabel("invite-device", s.tr("添加我的另一台设备", "Add My Other Device")), func() {
				s.teamActClientInvite("device")
			})
			if admin && !hosted {
				s.consoleQuietBtn("team-conn-invite", s.teamBusyLabel("invite-member", s.tr("邀请新成员", "Invite Teammate")), func() {
					s.teamActClientInvite("member")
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
