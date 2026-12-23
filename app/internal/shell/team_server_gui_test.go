package shell

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/serve"
	"agentlite/internal/theme"
)

// useTestTeamServer points the Shell's team client state at a private data
// directory. It must run before anything touched the team state.
func useTestTeamServer(t *testing.T, s *Shell) string {
	t.Helper()
	if s.team.dev != nil {
		t.Fatalf("the team state was created before the test configured it")
	}
	dataDir := t.TempDir()
	s.team.dataDir = dataDir
	t.Cleanup(s.Close)
	return dataDir
}

// startStandaloneTestServer starts an independent Agent Lite Server instance
// (separate from the desktop client) and returns it along with a bootstrap
// admin invite code.
func startStandaloneTestServer(t *testing.T, name string) (*serve.Server, string) {
	t.Helper()
	if name == "" {
		name = "Studio"
	}
	srv, err := serve.New(serve.Options{
		Listen:    "127.0.0.1:0",
		DataDir:   t.TempDir(),
		Name:      name,
		FakeAgent: true,
		Logf:      func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("serve.New: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	code := srv.BootstrapCode()
	if code == "" {
		inv, ierr := srv.CreateInvite(serve.InviteRequest{Role: "admin"})
		if ierr != nil {
			t.Fatalf("CreateInvite: %v", ierr)
		}
		code = inv.Code
	}
	return srv, code
}

// joinTestServerAsAdmin connects Shell s as an admin client to an independent
// Agent Lite Server instance.
func joinTestServerAsAdmin(t *testing.T, s *Shell, name, display, handle string) *serve.Server {
	t.Helper()
	srv, code := startStandaloneTestServer(t, name)
	dev, _ := s.teamCore()
	if _, err := dev.ServerJoin(context.Background(), control.ServerJoinRequest{
		URL:         srv.LocalURL(),
		Code:        code,
		DisplayName: display,
		Handle:      handle,
	}); err != nil {
		t.Fatalf("ServerJoin admin: %v", err)
	}
	s.teamChanged()
	return srv
}

// TestControlBridgeTeamBackendEndToEnd verifies that the desktop client acts
// strictly as a client of an independent Team Server (never hosting a server
// itself) and drives all client & admin account/device operations over
// control.sock.
func TestControlBridgeTeamBackendEndToEnd(t *testing.T) {
	e := newEnv(t)
	dataDir := useTestTeamServer(t, e.s)
	ctx := context.Background()

	bridge := NewControlBridge(e.s, dataDir, "")
	cli := control.NewInProcessClient(bridge, control.TransportLive, nil)
	defer cli.Close()

	// The desktop client never hosts a server itself.
	var host control.HostServerStatusResponse
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/server/host", nil, &host); err != nil {
		t.Fatalf("host status: %v", err)
	}
	if host.Supported || host.Running {
		t.Fatalf("desktop client must not support hosting a server: %+v", host)
	}
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/server/host/start", control.HostServerStartRequest{}, &host); err == nil {
		t.Fatalf("desktop client must refuse HostServerStart")
	}

	var conn control.ServerStatusResponse
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/server/status", nil, &conn); err != nil || conn.Connected {
		t.Fatalf("a fresh device is not connected: %v %+v", err, conn)
	}
	if _, err := os.Stat(filepath.Join(dataDir, control.ServerClientFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reading the team state must not create %s (err=%v)", control.ServerClientFile, err)
	}

	// Join an independent Agent Lite Server as admin.
	srv, bootCode := startStandaloneTestServer(t, "Studio")
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/server/join", control.ServerJoinRequest{
		URL: srv.LocalURL(), Code: bootCode, DisplayName: "Leo", Handle: "leo",
	}, &conn); err != nil {
		t.Fatalf("join standalone server: %v", err)
	}
	if !conn.Connected || !conn.Reachable || conn.Role != "admin" || conn.Handle != "leo" || conn.URL != srv.LocalURL() || conn.ServerName != "Studio" {
		t.Fatalf("connected admin status: %+v", conn)
	}

	cfg := control.LoadServerClient(dataDir)
	if !cfg.Connected() || cfg.UID != conn.UID || cfg.Host.Enabled {
		t.Fatalf("unexpected %s: %+v", control.ServerClientFile, cfg)
	}
	sameDevice := control.NewTeamDevice(dataDir, nil)
	if seen, err := sameDevice.ServerStatus(ctx); err != nil || !seen.Connected || !seen.Reachable || seen.UID != conn.UID {
		t.Fatalf("a headless process must see the same connection: %v %+v", err, seen)
	}

	// The admin invites a teammate through the bridge; a second device redeems the code.
	var inv control.ServerInvite
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/server/invites", control.ServerInviteRequest{Role: "member"}, &inv); err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if !strings.HasPrefix(inv.Code, "AL-") || !strings.Contains(inv.JoinCommand, "agent-lite server join "+srv.LocalURL()+" --code "+inv.Code) {
		t.Fatalf("unexpected invite: %+v", inv)
	}
	mate := control.NewTeamDevice(t.TempDir(), nil)
	joined, err := mate.ServerJoin(ctx, control.ServerJoinRequest{URL: srv.LocalURL(), Code: inv.Code, DisplayName: "Mia", DeviceName: "Mia-Air"})
	if err != nil || !joined.Connected || joined.Role != "member" || joined.Handle != "mia" {
		t.Fatalf("teammate join: %v %+v", err, joined)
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
				"连接到团队服务端", "未连接", "服务器地址", "邀请码", "显示昵称", "@handle", "连接并加入",
				"局域网 A2A 协同节点", "扫描发现同伴",
			} {
				if !strings.Contains(txt, want) {
					t.Fatalf("[%s] team tab missing %q; got: %s", skin, want, txt)
				}
			}
			// Client UI must NEVER offer turning the client into a host server.
			for _, not := range []string{
				"本机托管团队服务端", "启动团队服务端", "启动并以管理员接入",
				"停止服务端", "断开连接", "一键以管理员接入本机",
			} {
				if strings.Contains(txt, not) {
					t.Fatalf("[%s] client team tab must not show %q; got: %s", skin, not, txt)
				}
			}

			u := &e.s.team.ui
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

func TestSettingsTeamServerClientConnected(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, 1180, 2400)
	dataDir := useTestTeamServer(t, e.s)
	e.s.team.inline = true // actions finish inside the click
	ctx := context.Background()
	u := &e.s.team.ui

	srv, bootCode := startStandaloneTestServer(t, "Studio")

	click := func(label string) {
		t.Helper()
		settle(ct)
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
	mustShow("disconnected", "连接到团队服务端", "连接并加入")
	mustHide("disconnected", "本机托管团队服务端", "启动并以管理员接入")

	// Join the standalone server via invite code.
	e.s.setStr(teamKeyConnURL, &u.urlDraft, srv.LocalURL())
	e.s.setStr(teamKeyConnCode, &u.codeDraft, bootCode)
	e.s.setStr(teamKeyConnName, &u.displayDraft, "Leo")
	e.s.setStr(teamKeyConnHandle, &u.handleDraft, "leo")
	click("连接并加入")

	if !u.conn.Connected || !u.conn.Reachable || u.conn.Role != "admin" || len(u.connUsers) != 1 {
		t.Fatalf("connected state: %+v users=%+v", u.conn, u.connUsers)
	}
	adminUID := u.conn.UID
	mustShow("connected",
		"已连接", "Studio", srv.LocalURL(), "admin", "团队成员 1",
		"新建账号", "添加我的另一台设备", "邀请新成员", "打开 Web 管理台", "断开连接", "本机")
	if cfg := control.LoadServerClient(dataDir); !cfg.Connected() || cfg.Host.Enabled {
		t.Fatalf("unexpected %s: %+v", control.ServerClientFile, cfg)
	}

	// Mint a teammate invite from the client card; a second device redeems it.
	click("邀请新成员")
	if u.connInvite == nil || !strings.HasPrefix(u.connInvite.Code, "AL-") {
		t.Fatalf("client invite: %+v", u.connInvite)
	}
	mustShow("invite", u.connInvite.Code, "agent-lite server join "+srv.LocalURL()+" --code "+u.connInvite.Code)

	mate := control.NewTeamDevice(t.TempDir(), nil)
	if joined, err := mate.ServerJoin(ctx, control.ServerJoinRequest{URL: srv.LocalURL(), Code: u.connInvite.Code, DisplayName: "Mia", DeviceName: "Mia-Air"}); err != nil || joined.Role != "member" {
		t.Fatalf("teammate join: %v %+v", err, joined)
	}
	u.loaded = false
	e.s.invalidate()
	settle(ct)
	mustShow("teammate joined", "团队成员 2", "Mia", "@mia", "Mia-Air", "吊销")

	// Revoke the teammate's device from the client card.
	click("吊销")
	if after, err := mate.ServerStatus(ctx); err != nil || after.Reachable {
		t.Fatalf("the revoked teammate must lose the server: %v %+v", err, after)
	}
	mustShow("revoked", "已吊销")

	// Mint a device code for another device of the same user.
	click("添加我的另一台设备")
	if u.connInvite == nil || u.connInviteKind != "device" || u.connInvite.Kind != "device" || u.connInvite.UID != adminUID {
		t.Fatalf("device invite: %+v (%s)", u.connInvite, u.connInviteKind)
	}
	mustShow("device invite", u.connInvite.Code, "设备接入码")

	// Disconnect.
	click("断开连接")
	if u.conn.Connected || u.connInvite != nil || control.LoadServerClient(dataDir).Connected() {
		t.Fatalf("after disconnect: %+v", u.conn)
	}
	mustShow("disconnected again", "未连接", "连接并加入")
}
