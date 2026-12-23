package shell

import (
	"context"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/theme"
)

func TestSettingsTeamAccounts(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, 1180, 3600)
	dataDir := useTestTeamServer(t, e.s)
	e.s.team.inline = true
	ctx := context.Background()
	u := &e.s.team.ui
	a := &u.accounts

	click := func(label string) {
		t.Helper()
		settle(ct)
		if err := ct.Click(label); err != nil {
			t.Fatalf("click %s: %v; texts: %s", label, err, teamTexts(ct))
		}
		settle(ct)
	}
	ok := func(when string) {
		t.Helper()
		if u.err != "" {
			t.Fatalf("%s: %s", when, u.err)
		}
	}
	user := func(handle string) control.ServerUser {
		t.Helper()
		for _, usr := range u.hostUsers {
			if usr.Handle == handle {
				return usr
			}
		}
		t.Fatalf("no user @%s in %+v", handle, u.hostUsers)
		return control.ServerUser{}
	}

	if _, err := e.s.HostTeamServerAsAdmin(ctx, control.HostServerStartRequest{Listen: "127.0.0.1:0", DataDir: t.TempDir(), DisplayName: "Leo", Handle: "leo"}); err != nil {
		t.Fatal(err)
	}
	e.s.NavigateToConsoleSetting("team", "", cViewChat)
	settle(ct)

	// ---- Create an account with a password ----
	click("新建账号")
	d := e.s.teamNewUserDraft("host")
	e.s.setStr("team:new:host:handle", &d.handle, "mia")
	e.s.setStr("team:new:host:password", &d.password, "short")
	click("创建账号")
	if !strings.Contains(u.err, "8") || !d.open {
		t.Fatalf("a short password: err=%q open=%v", u.err, d.open)
	}
	e.s.setStr("team:new:host:password", &d.password, "mia-password")
	click("创建账号")
	ok("create @mia")
	if usr := user("mia"); !usr.HasPassword || usr.Role != "member" || d.open || d.password != "" {
		t.Fatalf("after create: %+v draft %+v", usr, d)
	}

	// ---- And one with a sign-in code ----
	click("新建账号")
	e.s.setStr("team:new:host:handle", &d.handle, "bob")
	click("创建账号")
	ok("create @bob")
	if d.invite == nil || !strings.Contains(teamTexts(ct), d.invite.Code) {
		t.Fatalf("no sign-in code on screen: %+v", d.invite)
	}

	mate := control.NewTeamDevice(t.TempDir(), nil)
	if st, err := mate.ServerJoin(ctx, control.ServerJoinRequest{URL: u.host.LocalURL, Handle: "@mia", Password: "mia-password"}); err != nil || st.Handle != "mia" {
		t.Fatalf("mia signs in: %v %+v", err, st)
	}

	// ---- Role, reset, disable ----
	click("管理 @mia")
	click("角色：管理员")
	ok("role")
	if user("mia").Role != "admin" {
		t.Fatal("the role did not change")
	}
	e.s.setStr(teamKeyResetPass, &a.resetDraft, "mia-password-2")
	click("重置密码")
	ok("reset")
	if st, _ := mate.ServerStatus(ctx); st.Reachable || a.resetDraft != "" || a.manage != "" {
		t.Fatalf("after reset: %+v, draft %q", st, a.resetDraft)
	}
	click("管理 @mia")
	click("停用账号")
	ok("disable")
	if user("mia").Status != "disabled" {
		t.Fatal("the account is not disabled")
	}
	click("启用账号")
	ok("enable")
	click("管理 @leo")
	if txt := teamTexts(ct); strings.Contains(txt, "停用账号") {
		t.Fatalf("an admin can disable themselves: %s", txt)
	}
	click("管理 @leo")

	// ---- My own password, then sign in with it ----
	click("设置登录密码")
	e.s.setStr(teamKeyOwnNew, &a.ownNew, "leo-password")
	click("保存密码")
	ok("own password")
	if !user("leo").HasPassword || a.ownNew != "" || !strings.Contains(teamTexts(ct), "修改登录密码") {
		t.Fatalf("own password: %+v", user("leo"))
	}
	url := u.conn.URL
	click("断开连接")
	click("账号登录 (@handle + 密码)")
	click("登录并连接")
	if !strings.Contains(u.err, "@handle") {
		t.Fatalf("an empty login form: %q", u.err)
	}
	e.s.setStr(teamKeyConnURL, &u.urlDraft, url)
	e.s.setStr(teamKeyConnHandle, &u.handleDraft, "@leo")
	e.s.setStr(teamKeyConnPass, &u.passDraft, "leo-password")
	click("登录并连接")
	ok("login")
	if !u.conn.Connected || u.conn.Handle != "leo" || u.passDraft != "" || !control.LoadServerClient(dataDir).Connected() {
		t.Fatalf("after login: %+v", u.conn)
	}
	if strings.Contains(teamTexts(ct), "leo-password") {
		t.Fatal("a password is on screen")
	}
}
