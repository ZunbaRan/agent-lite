package main

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/serve"
)

// startServeCommand runs `agent-lite serve` on a free loopback port and
// returns the running server. The command stops with the test.
func startServeCommand(t *testing.T, dataDir string, extra ...string) *serve.Server {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan *serve.Server, 1)
	done := make(chan int, 1)
	args := append([]string{"--listen", "127.0.0.1:0", "--name", "CLI Team"}, extra...)
	go func() {
		done <- runServe(ctx, globalOpts{DataDir: dataDir}, args, io.Discard, io.Discard, func(s *serve.Server) { ready <- s })
	}()
	var srv *serve.Server
	select {
	case srv = <-ready:
	case code := <-done:
		cancel()
		t.Fatalf("serve exited early with code %d", code)
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatalf("serve did not start")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case code := <-done:
			if code != 0 {
				t.Errorf("serve exited with code %d", code)
			}
		case <-time.After(30 * time.Second):
			t.Errorf("serve did not stop")
		}
	})
	return srv
}

func TestCLIServeAndServerCommands(t *testing.T) {
	t.Setenv("AGENT_LITE_FAKE", "1")
	adminDir, mateDir := t.TempDir(), t.TempDir()
	t.Setenv("AGENT_LITE_DATA", adminDir)

	srv := startServeCommand(t, t.TempDir())
	url := srv.LocalURL()
	if srv.Meta().Name != "CLI Team" || srv.BootstrapCode() == "" {
		t.Fatalf("serve did not open a fresh server: %+v", srv.Meta())
	}

	// Not connected yet.
	out, errOut, code := runCLI(t, "--headless", "--json", "server", "status")
	if code != 0 {
		t.Fatalf("server status failed (%d): %s %s", code, out, errOut)
	}
	var st control.ServerStatusResponse
	if err := json.Unmarshal([]byte(out), &st); err != nil || st.Connected {
		t.Fatalf("expected a disconnected status: %v %s", err, out)
	}
	if _, _, code = runCLI(t, "--headless", "server", "users"); code == 0 {
		t.Fatalf("server users must fail with no server connected")
	}
	if _, _, code = runCLI(t, "--headless", "server", "join", url); code == 0 {
		t.Fatalf("server join without --code must fail")
	}

	// The first join, with the bootstrap code, makes the admin.
	out, errOut, code = runCLI(t, "--headless", "--json", "server", "join", url, "--code", srv.BootstrapCode(), "--name", "Ada Admin", "--handle", "ada")
	if code != 0 {
		t.Fatalf("server join failed (%d): %s %s", code, out, errOut)
	}
	st = control.ServerStatusResponse{}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("decode join: %v\n%s", err, out)
	}
	if !st.Connected || st.Role != "admin" || st.Handle != "ada" || st.URL != url || st.ServerName != "CLI Team" || st.DeviceID == "" {
		t.Fatalf("unexpected join result: %+v", st)
	}
	if strings.Contains(out, control.LoadServerClient(adminDir).Token) {
		t.Fatalf("the CLI must not print the device token")
	}
	out, _, code = runCLI(t, "--headless", "server", "status")
	if code != 0 || !strings.Contains(out, `Team server "CLI Team"`) || !strings.Contains(out, "@ada, admin") || !strings.Contains(out, "state:   connected") {
		t.Fatalf("server status text: %d %s", code, out)
	}

	// Invite a teammate, who joins from another device (another data directory).
	out, errOut, code = runCLI(t, "--headless", "--json", "server", "invite", "--role", "member", "--ttl", "24h")
	if code != 0 {
		t.Fatalf("server invite failed (%d): %s %s", code, out, errOut)
	}
	var inv control.ServerInvite
	if err := json.Unmarshal([]byte(out), &inv); err != nil || inv.Code == "" || inv.Role != "member" {
		t.Fatalf("decode invite: %v\n%s", err, out)
	}
	if want := "agent-lite server join " + url + " --code " + inv.Code; inv.JoinCommand != want {
		t.Fatalf("join command = %q, want %q", inv.JoinCommand, want)
	}
	if _, _, code = runCLI(t, "--headless", "server", "invite", "--ttl", "soon"); code == 0 {
		t.Fatalf("an invalid --ttl must fail")
	}
	out, errOut, code = runCLI(t, "--headless", "--data", mateDir, "server", "join", url, "--code", inv.Code, "--name", "Bob")
	if code != 0 || !strings.Contains(out, `Joined "CLI Team" as @bob (member).`) {
		t.Fatalf("teammate join failed (%d): %s %s", code, out, errOut)
	}
	mate := control.LoadServerClient(mateDir)
	if !mate.Connected() || mate.Handle != "bob" || mate.Role != "member" {
		t.Fatalf("unexpected teammate config: %+v", mate)
	}

	// The teammate's token reaches their own server-side workspace through the
	// unchanged /v1 contract.
	mateCli, err := control.NewHTTPClientWithToken(mate.URL, mate.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer mateCli.Close()
	var status control.StatusResponse
	if _, err := mateCli.Do(context.Background(), "GET", "/v1/status", nil, &status); err != nil || status.DataDir != srv.TenantDir(mate.UID) {
		t.Fatalf("teammate /v1/status: %v %+v", err, status)
	}

	// Directory and devices, as tables and as JSON.
	out, _, code = runCLI(t, "--headless", "server", "users")
	if code != 0 || !strings.Contains(out, "HANDLE") || !strings.Contains(out, "@ada") || !strings.Contains(out, "@bob") || !strings.Contains(out, "Ada Admin") {
		t.Fatalf("server users: %d %s", code, out)
	}
	out, _, code = runCLI(t, "--headless", "--json", "server", "devices")
	var devices []control.ServerDevice
	if code != 0 || json.Unmarshal([]byte(out), &devices) != nil || len(devices) != 2 {
		t.Fatalf("server devices: %d %s", code, out)
	}
	out, _, code = runCLI(t, "--headless", "--data", mateDir, "server", "devices")
	if code != 0 || !strings.Contains(out, mate.DeviceID) || !strings.Contains(out, "(this device)") || strings.Contains(out, st.DeviceID) {
		t.Fatalf("a member lists only their own devices: %d %s", code, out)
	}

	// A member cannot invite or revoke others; the admin revokes the teammate.
	if _, _, code = runCLI(t, "--headless", "--data", mateDir, "server", "invite"); code == 0 {
		t.Fatalf("a member must not create invites")
	}
	if _, _, code = runCLI(t, "--headless", "--data", mateDir, "server", "revoke", st.DeviceID); code == 0 {
		t.Fatalf("a member must not revoke the admin's device")
	}
	out, errOut, code = runCLI(t, "--headless", "server", "revoke", mate.DeviceID)
	if code != 0 || !strings.Contains(out, "Revoked "+mate.DeviceID) {
		t.Fatalf("server revoke failed (%d): %s %s", code, out, errOut)
	}
	out, _, code = runCLI(t, "--headless", "--json", "--data", mateDir, "server", "status")
	var revoked control.ServerStatusResponse
	if code != 0 || json.Unmarshal([]byte(out), &revoked) != nil || !revoked.Connected || revoked.Reachable || revoked.Error == "" {
		t.Fatalf("a revoked device must see the server as unreachable: %d %s", code, out)
	}

	// A CLI process cannot host a server; it says so.
	out, _, code = runCLI(t, "--headless", "server", "host")
	if code != 0 || !strings.Contains(out, "agent-lite serve") {
		t.Fatalf("server host status: %d %s", code, out)
	}
	if _, _, code = runCLI(t, "--headless", "server", "host", "start"); code == 0 {
		t.Fatalf("server host start must be unsupported in a CLI process")
	}

	// Leave.
	out, _, code = runCLI(t, "--headless", "server", "leave")
	if code != 0 || !strings.Contains(out, "Left the team server") {
		t.Fatalf("server leave: %d %s", code, out)
	}
	if left := control.LoadServerClient(adminDir); left.Connected() || left.DeviceID != st.DeviceID {
		t.Fatalf("leave must forget the connection and keep the device id: %+v", left)
	}
	if _, _, code = runCLI(t, "--headless", "server", "leave"); code == 0 {
		t.Fatalf("leaving twice must fail")
	}
	if _, _, code = runCLI(t, "--headless", "server", "nonsense"); code == 0 {
		t.Fatalf("an unknown subcommand must fail")
	}
}

func TestCLIServeRejectsBadFlags(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"serve", "--data", dir, "--server-shell", "maybe"},
		{"serve", "--data", dir, "--idle-unload", "soon"},
		{"serve", "--data", dir, "extra"},
		{"serve", "--data", dir, "--no-such-flag"},
	} {
		out, errOut, code := runCLI(t, args...)
		if code != 2 {
			t.Fatalf("%v: exit code %d, want 2 (%s %s)", args, code, out, errOut)
		}
	}
	out, _, code := runCLI(t, "--help")
	if code != 0 || !strings.Contains(out, "serve     [--listen :19880]") || !strings.Contains(out, "server    join <url> --code <code>") {
		t.Fatalf("usage must document the team commands: %d", code)
	}
}

func TestCLIServeOptions(t *testing.T) {
	t.Setenv("AGENT_LITE_FAKE", "1")
	srv := startServeCommand(t, t.TempDir(), "--server-shell", "on", "--idle-unload", "never")
	st := srv.StatusSnapshot()
	if !st.Running || !st.ServerShell || st.IdleUnload != "never" || st.Name != "CLI Team" {
		t.Fatalf("serve flags were not applied: %+v", st)
	}
}

func TestCLIServerAccounts(t *testing.T) {
	t.Setenv("AGENT_LITE_FAKE", "1")
	adminDir, mateDir := t.TempDir(), t.TempDir()
	t.Setenv("AGENT_LITE_DATA", adminDir)
	defer func(in io.Reader, prompt func(string) (string, error)) { passwordStdin, promptPassword = in, prompt }(passwordStdin, promptPassword)
	var typed []string // what the user types at the hidden prompt
	promptPassword = func(string) (string, error) {
		if len(typed) == 0 {
			return "", errNoTerminal
		}
		pw := typed[0]
		typed = typed[1:]
		return pw, nil
	}

	srv := startServeCommand(t, t.TempDir())
	url := srv.LocalURL()
	all := ""
	cli := func(wantOK bool, args ...string) string {
		t.Helper()
		out, errOut, code := runCLI(t, append([]string{"--headless"}, args...)...)
		all += out + errOut
		if (code == 0) != wantOK {
			t.Fatalf("%v: code %d\n%s%s", args, code, out, errOut)
		}
		return out + errOut
	}

	cli(true, "server", "join", url, "--code", srv.BootstrapCode(), "--handle", "ada")
	if out := cli(false, "server", "password"); !strings.Contains(out, "--password-stdin") {
		t.Fatalf("without a terminal the command must name the other ways: %s", out)
	}
	typed = []string{"ada-password", "ada-passwort"}
	cli(false, "server", "password") // the two entries differ
	typed = []string{"ada-password", "ada-password"}
	cli(true, "server", "password")
	passwordStdin = strings.NewReader("ada-password\nada-password-2\n")
	cli(true, "server", "password", "--password-stdin")

	// Create accounts: by environment, and with a code.
	t.Setenv("AGENT_LITE_PASSWORD", "bob-password")
	if out := cli(true, "server", "user", "create", "bob", "--name", "Bob"); !strings.Contains(out, "Created @bob (member).") {
		t.Fatalf("create: %s", out)
	}
	t.Setenv("AGENT_LITE_PASSWORD", "")
	if out := cli(true, "server", "user", "create", "cid", "--code"); !strings.Contains(out, "agent-lite server join "+url+" --code AL-") {
		t.Fatalf("create with a code: %s", out)
	}
	cli(false, "server", "user", "create", "dan", "--code", "--password", "dan-password")

	// Sign in on another device.
	cli(false, "--data", mateDir, "server", "login", url, "--handle", "bob", "--password", "not-the-password")
	passwordStdin = strings.NewReader("bob-password\r\n")
	if out := cli(true, "--data", mateDir, "server", "login", url, "--handle", "@bob", "--password-stdin"); !strings.Contains(out, `Signed in to "CLI Team" as @bob (member).`) {
		t.Fatalf("login: %s", out)
	}
	cli(false, "--data", mateDir, "server", "user", "role", "bob", "admin")

	if out := cli(true, "server", "user", "role", "bob", "admin"); !strings.Contains(out, "@bob: admin, active") {
		t.Fatalf("role: %s", out)
	}
	cli(true, "server", "user", "reset-password", "@bob", "--password", "bob-password-2")
	if out := cli(true, "--data", mateDir, "server", "status"); !strings.Contains(out, "unreachable") {
		t.Fatalf("a reset must sign the device out: %s", out)
	}
	if out := cli(true, "server", "user", "disable", "bob"); !strings.Contains(out, "disabled") {
		t.Fatalf("disable: %s", out)
	}
	cli(true, "server", "user", "enable", "bob")
	cli(true, "server", "user", "role", "bob", "member")
	cli(false, "server", "user", "disable", "ada") // the last admin
	if strings.Contains(all, "-password-2") || strings.Contains(all, "bob-password") || strings.Contains(all, "ada-password") {
		t.Fatalf("a password was printed:\n%s", all)
	}
}

func TestCLIServeSuperAdminAndResetAdmin(t *testing.T) {
	t.Setenv("AGENT_LITE_FAKE", "1")
	srvDir := t.TempDir()
	clientDir := t.TempDir()
	t.Setenv("AGENT_LITE_DATA", clientDir)

	srv := startServeCommand(t, srvDir, "--admin-password", "super-admin-pass-88")
	url := srv.LocalURL()

	// Sign in directly to @admin via `server login` without any bootstrap invite code.
	out, errOut, code := runCLI(t, "--headless", "server", "login", url, "--handle", "@admin", "--password", "super-admin-pass-88")
	if code != 0 || !strings.Contains(out, `Signed in to "CLI Team" as @admin (admin).`) {
		t.Fatalf("@admin login failed (%d): out=%s err=%s", code, out, errOut)
	}

	// Reset @admin password via `serve reset-admin` while server DB is accessible.
	out, errOut, code = runCLI(t, "--headless", "--data", srvDir, "serve", "reset-admin", "--password", "super-admin-pass-99")
	if code != 0 || !strings.Contains(out, "Super Admin @admin password updated.") {
		t.Fatalf("serve reset-admin failed (%d): out=%s err=%s", code, out, errOut)
	}
}
