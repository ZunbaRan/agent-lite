package shell

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/serve"
	"agentlite/internal/theme"
)

// useTestTeamServer points the Shell's team state at a private data
// directory and gives the embedded server the fake agent. It must run before
// anything touched the team state.
func useTestTeamServer(t *testing.T, s *Shell) string {
	t.Helper()
	if s.team.host != nil || s.team.dev != nil {
		t.Fatalf("the team state was created before the test configured it")
	}
	dataDir := t.TempDir()
	s.team.dataDir = dataDir
	s.team.hostOpts = serve.Options{FakeAgent: true, Logf: func(string, ...any) {}}
	t.Cleanup(s.Close)
	return dataDir
}

// TestControlBridgeTeamBackendEndToEnd drives the team routes of the live
// bridge the way `agent-lite server ...` does over control.sock, next to the
// one-click local admin join the desktop app offers.
func TestControlBridgeTeamBackendEndToEnd(t *testing.T) {
	e := newEnv(t)
	dataDir := useTestTeamServer(t, e.s)
	serverDir := t.TempDir()
	ctx := context.Background()

	bridge := NewControlBridge(e.s, dataDir, "")
	var tb control.TeamBackend = bridge
	// The mux finds the team routes by type assertion on the Backend.
	cli := control.NewInProcessClient(bridge, control.TransportLive, nil)
	defer cli.Close()

	var host control.HostServerStatusResponse
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/server/host", nil, &host); err != nil {
		t.Fatalf("host status: %v", err)
	}
	if !host.Supported || host.Running || host.Name != control.DefaultServerName || host.Listen != control.DefaultServerListen {
		t.Fatalf("initial host status: %+v", host)
	}
	var conn control.ServerStatusResponse
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/server/status", nil, &conn); err != nil || conn.Connected {
		t.Fatalf("a fresh device is not connected: %v %+v", err, conn)
	}
	if _, err := os.Stat(filepath.Join(dataDir, control.ServerClientFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reading the team state must not create %s (err=%v)", control.ServerClientFile, err)
	}

	// One click: host on this machine and join as its admin, no code typed.
	st, err := e.s.HostTeamServerAsAdmin(ctx, control.HostServerStartRequest{
		Listen: "127.0.0.1:0", DataDir: serverDir, Name: "Studio", DisplayName: "Leo", Handle: "leo",
	})
	if err != nil {
		t.Fatalf("HostTeamServerAsAdmin: %v", err)
	}
	if !st.Running || !st.Enabled || st.Name != "Studio" || st.Users != 1 || st.BootstrapCode != "" || st.LocalURL == "" {
		t.Fatalf("unexpected host status after the one-click join: %+v", st)
	}
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/server/status", nil, &conn); err != nil {
		t.Fatalf("server status: %v", err)
	}
	if !conn.Connected || !conn.Reachable || conn.Role != "admin" || conn.Handle != "leo" || conn.URL != st.LocalURL || conn.ServerName != "Studio" {
		t.Fatalf("the hosting device must be a connected admin: %+v", conn)
	}

	// The stored state is the one a headless process on this data directory uses.
	cfg := control.LoadServerClient(dataDir)
	if !cfg.Connected() || cfg.UID != conn.UID || !cfg.Host.Enabled || cfg.Host.DataDir != serverDir {
		t.Fatalf("unexpected %s: %+v", control.ServerClientFile, cfg)
	}
	sameDevice := control.NewTeamDevice(dataDir, nil)
	if seen, err := sameDevice.ServerStatus(ctx); err != nil || !seen.Connected || !seen.Reachable || seen.UID != conn.UID {
		t.Fatalf("a headless process must see the same connection: %v %+v", err, seen)
	}

	// Asking again changes nothing: same server, same user.
	again, err := e.s.HostTeamServerAsAdmin(ctx, control.HostServerStartRequest{})
	if err != nil || !again.Running || again.ServerID != st.ServerID || again.Users != 1 {
		t.Fatalf("repeated one-click join: %v %+v", err, again)
	}

	// The admin invites a teammate through the bridge; a second, headless
	// device redeems the code and sees the directory.
	var inv control.ServerInvite
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/server/invites", control.ServerInviteRequest{Role: "member"}, &inv); err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if !strings.HasPrefix(inv.Code, "AL-") || !strings.Contains(inv.JoinCommand, "agent-lite server join "+st.LocalURL+" --code "+inv.Code) {
		t.Fatalf("unexpected invite: %+v", inv)
	}
	mate := control.NewTeamDevice(t.TempDir(), nil)
	joined, err := mate.ServerJoin(ctx, control.ServerJoinRequest{URL: st.LocalURL, Code: inv.Code, DisplayName: "Mia", DeviceName: "Mia-Air"})
	if err != nil || !joined.Connected || joined.Role != "member" || joined.Handle != "mia" {
		t.Fatalf("teammate join: %v %+v", err, joined)
	}
	mateUsers, err := mate.ServerListUsers(ctx)
	if err != nil || len(mateUsers) != 2 {
		t.Fatalf("teammate user list: %v %+v", err, mateUsers)
	}
	var users []control.ServerUser
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/server/users", nil, &users); err != nil || len(users) != 2 {
		t.Fatalf("bridge user list: %v %+v", err, users)
	}
	var devices []control.ServerDevice
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/server/devices", nil, &devices); err != nil || len(devices) != 2 {
		t.Fatalf("bridge device list: %v %+v", err, devices)
	}
	mateDevice := ""
	for _, d := range devices {
		if d.Name == "Mia-Air" {
			mateDevice = d.DeviceID
		}
	}
	if mateDevice == "" {
		t.Fatalf("the teammate's device is missing: %+v", devices)
	}

	// Revoke the teammate's device.
	var del control.DeleteResponse
	if _, err := cli.Do(ctx, http.MethodDelete, "/v1/server/devices/"+mateDevice, nil, &del); err != nil || !del.Deleted {
		t.Fatalf("revoke device: %v %+v", err, del)
	}
	if after, err := mate.ServerStatus(ctx); err != nil || !after.Connected || after.Reachable || after.Error == "" {
		t.Fatalf("a revoked device must lose the server: %v %+v", err, after)
	}

	// Close stops the server and keeps the "hosted here" preference, so the
	// next launch brings it back.
	e.s.Close()
	if hs, err := tb.HostServerStatus(ctx); err != nil || hs.Running || !hs.Enabled {
		t.Fatalf("after Close: %v %+v", err, hs)
	}
	e.s.StartHostedTeamServerIfEnabled()
	deadline := time.Now().Add(10 * time.Second)
	for {
		hs, _ := tb.HostServerStatus(ctx)
		if hs.Running {
			if hs.ServerID != st.ServerID || hs.Users != 2 {
				t.Fatalf("the restarted server must be the same one: %+v", hs)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hosted server did not come back: %+v", hs)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Stop through the bridge: stopped, and not hosted at the next launch.
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/server/host/stop", nil, &host); err != nil {
		t.Fatalf("host stop: %v", err)
	}
	if host.Running || host.Enabled {
		t.Fatalf("after stop: %+v", host)
	}
	if control.LoadServerClient(dataDir).Host.Enabled {
		t.Fatalf("stopping must clear the hosted-here preference")
	}
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/server/leave", nil, nil); err != nil {
		t.Fatalf("leave: %v", err)
	}
	if left := control.LoadServerClient(dataDir); left.Connected() || left.DeviceID == "" {
		t.Fatalf("leaving forgets the connection and keeps the device id: %+v", left)
	}
}

func teamTexts(ct *ui.Tester) string {
	return strings.Join(ct.Texts(), " | ")
}

func TestSettingsTeamServerCardsDisconnected(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		t.Run("skin="+skin, func(t *testing.T) {
			e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, 1180, 1800)
			dataDir := useTestTeamServer(t, e.s)
			theme.SetSkin(skin)

			e.s.NavigateToConsoleSetting("team", "", cViewChat)
			settle(ct)

			txt := teamTexts(ct)
			for _, want := range []string{
				"本机托管团队服务端", "已停止", "服务名称", "监听地址", "数据目录",
				"允许服务端 Shell (--server-shell)", "启动团队服务端", "启动并以管理员接入",
				"连接到团队服务端", "未连接", "服务器地址", "邀请码", "显示昵称", "@handle", "连接并加入",
				// the cards sit above what the tab showed before
				"局域网 A2A 协同节点", "扫描发现同伴",
			} {
				if !strings.Contains(txt, want) {
					t.Fatalf("[%s] team tab missing %q; got: %s", skin, want, txt)
				}
			}
			for _, not := range []string{"停止服务端", "断开连接", "生成邀请码", "一键以管理员接入本机"} {
				if strings.Contains(txt, not) {
					t.Fatalf("[%s] a stopped, disconnected team tab must not show %q; got: %s", skin, not, txt)
				}
			}

			u := &e.s.team.ui
			if u.nameDraft != control.DefaultServerName || u.listenDraft != control.DefaultServerListen || u.dirDraft != filepath.Join(dataDir, "team-server") || u.shellDraft {
				t.Fatalf("[%s] unexpected default drafts: name=%q listen=%q dir=%q shell=%v", skin, u.nameDraft, u.listenDraft, u.dirDraft, u.shellDraft)
			}

			// Connecting with nothing typed is refused in place, with no request sent.
			if err := ct.Click("连接并加入"); err != nil {
				t.Fatalf("[%s] click 连接并加入: %v", skin, err)
			}
			settle(ct)
			if u.busy != "" || u.errCard != "client" || !strings.Contains(teamTexts(ct), "请填写服务器地址和邀请码") {
				t.Fatalf("[%s] expected an inline validation error, got busy=%q err=%q", skin, u.busy, u.err)
			}
			if _, err := os.Stat(filepath.Join(dataDir, control.ServerClientFile)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("[%s] rendering must not create %s (err=%v)", skin, control.ServerClientFile, err)
			}
		})
	}
}

func TestSettingsTeamServerCardsHostedAndConnected(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, 1180, 1800)
	dataDir := useTestTeamServer(t, e.s)
	e.s.team.inline = true // actions finish inside the click
	serverDir := t.TempDir()
	ctx := context.Background()
	u := &e.s.team.ui

	click := func(label string) {
		t.Helper()
		if err := ct.Click(label); err != nil {
			t.Fatalf("click %s: %v; texts: %s", label, err, teamTexts(ct))
		}
		settle(ct)
		if u.err != "" {
			t.Fatalf("after %s: %s", label, u.err)
		}
	}
	mustShow := func(when string, wants ...string) {
		t.Helper()
		txt := teamTexts(ct)
		for _, want := range wants {
			if !strings.Contains(txt, want) {
				t.Fatalf("%s: missing %q; got: %s", when, want, txt)
			}
		}
	}
	mustHide := func(when string, nots ...string) {
		t.Helper()
		txt := teamTexts(ct)
		for _, not := range nots {
			if strings.Contains(txt, not) {
				t.Fatalf("%s: must not show %q; got: %s", when, not, txt)
			}
		}
	}

	e.s.NavigateToConsoleSetting("team", "", cViewChat)
	settle(ct)
	mustShow("stopped", "启动并以管理员接入", "连接并加入")

	// Card A: configure, then start and join as admin in one click.
	e.s.setStr(teamKeyHostName, &u.nameDraft, "Studio")
	e.s.setStr(teamKeyHostListen, &u.listenDraft, "127.0.0.1:0")
	e.s.setStr(teamKeyHostDir, &u.dirDraft, serverDir)
	click("启动并以管理员接入")

	if !u.host.Running || u.host.Name != "Studio" || u.host.Users != 1 || len(u.hostUsers) != 1 || len(u.hostDevices) != 1 {
		t.Fatalf("hosted state: %+v users=%+v devices=%+v", u.host, u.hostUsers, u.hostDevices)
	}
	if !u.conn.Connected || !u.conn.Reachable || u.conn.Role != "admin" || u.conn.ServerID != u.host.ServerID || len(u.connUsers) != 1 {
		t.Fatalf("connected state: %+v users=%+v", u.conn, u.connUsers)
	}
	adminUID := u.conn.UID
	mustShow("hosted + connected",
		"运行中", "Studio", u.host.LocalURL, "停止服务端", "打开 Web 管理台", "生成邀请码",
		"成员 1 · 设备 1", "本机",
		"已连接", "admin", "团队成员 1", "添加我的另一台设备", "断开连接")
	// Already this server's admin: no join button, and Card A is where its invites are made.
	mustHide("hosted + connected", "一键以管理员接入本机", "邀请新成员", "连接并加入", "启动团队服务端")
	if cfg := control.LoadServerClient(dataDir); !cfg.Connected() || !cfg.Host.Enabled || cfg.Host.DataDir != serverDir {
		t.Fatalf("unexpected %s: %+v", control.ServerClientFile, cfg)
	}

	// Card A: an invite with its join command, which a second device redeems.
	click("生成邀请码")
	if u.hostInvite == nil || !strings.HasPrefix(u.hostInvite.Code, "AL-") || u.hostInvite.Role != "member" {
		t.Fatalf("host invite: %+v", u.hostInvite)
	}
	mustShow("invite", u.hostInvite.Code, "agent-lite server join "+u.host.LocalURL+" --code "+u.hostInvite.Code)

	mate := control.NewTeamDevice(t.TempDir(), nil)
	if joined, err := mate.ServerJoin(ctx, control.ServerJoinRequest{URL: u.host.LocalURL, Code: u.hostInvite.Code, DisplayName: "Mia", DeviceName: "Mia-Air"}); err != nil || joined.Role != "member" {
		t.Fatalf("teammate join: %v %+v", err, joined)
	}
	u.loaded = false // what the Refresh button does
	e.s.invalidate()
	settle(ct)
	mustShow("teammate joined", "成员 2 · 设备 2", "团队成员 2", "Mia", "@mia", "Mia-Air", "吊销")

	// Card A: revoke the teammate's device. This Mac's own device has no Revoke.
	click("吊销")
	if after, err := mate.ServerStatus(ctx); err != nil || after.Reachable {
		t.Fatalf("the revoked teammate must lose the server: %v %+v", err, after)
	}
	mustShow("revoked", "已吊销")

	// Card B: a code for another device of the same user.
	click("添加我的另一台设备")
	if u.connInvite == nil || u.connInviteKind != "device" || u.connInvite.Kind != "device" || u.connInvite.UID != adminUID {
		t.Fatalf("device invite: %+v (%s)", u.connInvite, u.connInviteKind)
	}
	mustShow("device invite", u.connInvite.Code, "设备接入码")

	// Card B: disconnect, then come back through Card A's one-click join.
	click("断开连接")
	if u.conn.Connected || u.connInvite != nil || control.LoadServerClient(dataDir).Connected() {
		t.Fatalf("after disconnect: %+v", u.conn)
	}
	mustShow("disconnected, still hosting", "运行中", "未连接", "连接并加入", "一键以管理员接入本机")

	click("一键以管理员接入本机")
	if !u.conn.Connected || !u.conn.Reachable || u.conn.Role != "admin" || u.conn.UID != adminUID {
		t.Fatalf("rejoined state: %+v (admin was %s)", u.conn, adminUID)
	}
	mustHide("rejoined", "一键以管理员接入本机")

	// Card A: stop. The connection stays stored and reads as unreachable.
	click("停止服务端")
	if u.host.Running || !u.conn.Connected || u.conn.Reachable {
		t.Fatalf("after stop: host=%+v conn=%+v", u.host, u.conn)
	}
	mustShow("stopped again", "已停止", "启动团队服务端", "无法连接", "断开连接")
	mustHide("stopped again", "停止服务端", "生成邀请码")
	if u.listenDraft != "127.0.0.1:0" || u.dirDraft != serverDir || u.nameDraft != "Studio" {
		t.Fatalf("the form must come back with the stored settings: name=%q listen=%q dir=%q", u.nameDraft, u.listenDraft, u.dirDraft)
	}
}
