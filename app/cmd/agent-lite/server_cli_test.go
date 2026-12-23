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
