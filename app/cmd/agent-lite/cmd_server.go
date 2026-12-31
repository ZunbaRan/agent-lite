package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/sandboxrun"
	"agentlite/internal/serve"
)

const envAdminPassword = "AGENT_LITE_ADMIN_PASSWORD"

func runServeResetAdmin(opts globalOpts, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("serve reset-admin")
	password := fs.String("password", "", "new @admin password (empty generates a fresh initial-admin-password)")
	passwordStdin := fs.Bool("password-stdin", false, "read the new @admin password from standard input")
	if err := parseFlags(fs, args); err != nil {
		writeErrOut(stdout, stderr, opts.JSON, control.ErrInvalidArg(err.Error()))
		return 2
	}
	if fs.NArg() > 0 {
		writeErrOut(stdout, stderr, opts.JSON, control.ErrInvalidArg("serve reset-admin takes no positional argument: "+fs.Arg(0)))
		return 2
	}
	pw := strings.TrimSpace(*password)
	if *passwordStdin {
		var rerr error
		pw, rerr = newPasswordReader(true).read("", "", "", false)
		if rerr != nil {
			writeErrOut(stdout, stderr, opts.JSON, rerr)
			return 2
		}
	} else if pw == "" {
		pw = strings.TrimSpace(os.Getenv(envAdminPassword))
	}
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = filepath.Join(control.DefaultDataDir(), "team-server")
	}
	srv, err := serve.New(serve.Options{DataDir: dataDir, Listen: "127.0.0.1:0", Logf: func(string, ...any) {}})
	if err != nil {
		writeErrOut(stdout, stderr, opts.JSON, err)
		return 1
	}
	defer srv.Stop()

	// If pw is empty, force regenerating a new random password into initial-admin-password.
	if pw == "" {
		// Clear password_hash first so EnsureSuperAdmin mints a fresh initial password.
		boot, berr := srv.EnsureSuperAdmin("")
		if berr != nil {
			writeErrOut(stdout, stderr, opts.JSON, berr)
			return 1
		}
		if !boot.Created && !boot.Updated {
			// Generate a fresh random password via SetPassword + re-ensure file, or pass generated directly.
			if gen, gerr := srv.RegenerateSuperAdminPassword(); gerr == nil {
				boot = gen
			} else {
				writeErrOut(stdout, stderr, opts.JSON, gerr)
				return 1
			}
		}
		if opts.JSON {
			writeJSON(stdout, map[string]any{"ok": true, "super_admin": boot})
		} else {
			fmt.Fprintf(stdout, "Super Admin @%s password reset.\n", boot.Handle)
			if boot.Password != "" {
				fmt.Fprintf(stdout, "  password:      %s\n", boot.Password)
			}
			if boot.PasswordFile != "" {
				fmt.Fprintf(stdout, "  password file: %s\n", boot.PasswordFile)
			}
		}
		return 0
	}

	boot, berr := srv.EnsureSuperAdmin(pw)
	if berr != nil {
		writeErrOut(stdout, stderr, opts.JSON, berr)
		return 1
	}
	if opts.JSON {
		boot.Password = ""
		writeJSON(stdout, map[string]any{"ok": true, "super_admin": boot})
	} else {
		fmt.Fprintf(stdout, "Super Admin @%s password updated.\n", boot.Handle)
	}
	return 0
}

// runServe implements `agent-lite serve`: it runs a team server in the
// foreground until ctx is cancelled (SIGINT / SIGTERM from the shell). It
// opens no control client: the server's data directory is not a device's.
// onReady, when set, is called once the listener is up (tests).
func runServe(ctx context.Context, opts globalOpts, args []string, stdout, stderr io.Writer, onReady func(*serve.Server)) int {
	if len(args) > 0 && args[0] == "reset-admin" {
		return runServeResetAdmin(opts, args[1:], stdout, stderr)
	}
	fs := newFlagSet("serve")
	listen := fs.String("listen", control.DefaultServerListen, "TCP address to listen on")
	name := fs.String("name", "", "server display name")
	shell := fs.String("server-shell", "off", "allow the sandboxed shell tool for server-side agents: on|off")
	sandboxDriver := fs.String("sandbox-driver", "", "OS sandbox driver: auto (Linux: srt->bwrap, macOS: seatbelt), srt (hybrid Node @anthropic-ai/sandbox-runtime), bwrap, or seatbelt")
	installSandbox := fs.Bool("install-sandbox", false, "install/verify @anthropic-ai/sandbox-runtime in <data-dir>/sandbox-runtime, run OS sandbox self-test, and exit")
	idle := fs.String("idle-unload", control.DefaultServerIdleUnload, "unload a user's idle workspace after this long (or \"never\")")
	adminPassword := fs.String("admin-password", "", "set/update the built-in @admin Super Admin password for the Web Console")
	adminPasswordStdin := fs.Bool("admin-password-stdin", false, "read the @admin Super Admin password from standard input")
	if err := parseFlags(fs, args); err != nil {
		writeErrOut(stdout, stderr, opts.JSON, control.ErrInvalidArg(err.Error()))
		return 2
	}
	if fs.NArg() > 0 {
		writeErrOut(stdout, stderr, opts.JSON, control.ErrInvalidArg("serve takes no positional argument: "+fs.Arg(0)))
		return 2
	}
	serverShell, err := parseOnOff(*shell)
	if err != nil {
		writeErrOut(stdout, stderr, opts.JSON, control.ErrInvalidArg("--server-shell must be on or off"))
		return 2
	}
	idleUnload, err := parseIdleUnload(*idle)
	if err != nil {
		writeErrOut(stdout, stderr, opts.JSON, control.ErrInvalidArg("--idle-unload must be a duration such as 30m, or never"))
		return 2
	}
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = filepath.Join(control.DefaultDataDir(), "team-server")
	}

	logf := func(format string, a ...any) {
		if !opts.JSON {
			fmt.Fprintf(stdout, "%s  %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
		}
	}
	if *installSandbox {
		st, ierr := sandboxrun.InstallSRTRuntime(ctx, dataDir, "", logf)
		if ierr != nil {
			if opts.JSON {
				writeJSON(stdout, map[string]any{"ok": false, "status": st, "error": ierr.Error()})
			} else {
				writeErrOut(stdout, stderr, false, ierr)
			}
			return 1
		}
		if opts.JSON {
			writeJSON(stdout, map[string]any{"ok": true, "status": st})
		} else {
			fmt.Fprintf(stdout, "Hybrid server sandbox ready (%s, driver=%s)\n", st.Platform, st.ActiveDriver)
			fmt.Fprintf(stdout, "  runtime dir: %s\n", st.RuntimeDir)
			fmt.Fprintf(stdout, "  srt module:  %s\n", st.SRTModulePath)
			for _, w := range st.Warnings {
				fmt.Fprintf(stdout, "  warning:     %s\n", w)
			}
		}
		return 0
	}
	drvPref := strings.TrimSpace(*sandboxDriver)
	if strings.EqualFold(drvPref, "auto") {
		drvPref = ""
	}
	adminPw := strings.TrimSpace(*adminPassword)
	if *adminPasswordStdin {
		var rerr error
		adminPw, rerr = newPasswordReader(true).read("", "", "", false)
		if rerr != nil {
			writeErrOut(stdout, stderr, opts.JSON, rerr)
			return 2
		}
	} else if adminPw == "" {
		adminPw = strings.TrimSpace(os.Getenv(envAdminPassword))
	}

	srv, err := serve.New(serve.Options{
		DataDir:       dataDir,
		Listen:        *listen,
		Name:          *name,
		ServerShell:   serverShell,
		SandboxDriver: drvPref,
		IdleUnload:    idleUnload,
		Logf:          logf,
	})
	if err != nil {
		writeErrOut(stdout, stderr, opts.JSON, err)
		return 1
	}
	adminBoot, err := srv.EnsureSuperAdmin(adminPw)
	if err != nil {
		_ = srv.Stop()
		writeErrOut(stdout, stderr, opts.JSON, err)
		return 1
	}
	if err := srv.Start(); err != nil {
		_ = srv.Stop()
		writeErrOut(stdout, stderr, opts.JSON, err)
		return 1
	}

	st := srv.StatusSnapshot()
	joinCmd := ""
	if st.BootstrapCode != "" {
		joinCmd = "agent-lite server join " + srv.PrimaryURL() + " --code " + st.BootstrapCode
	}
	if opts.JSON {
		jsonBoot := adminBoot
		if adminPw != "" {
			jsonBoot.Password = ""
		}
		writeJSON(stdout, map[string]any{"ok": true, "server": st, "bootstrap_join_command": joinCmd, "super_admin": jsonBoot})
	} else {
		fmt.Fprintf(stdout, "Agent Lite team server %q (id %s)\n", st.Name, st.ServerID)
		fmt.Fprintf(stdout, "  listening:    %s\n", st.Addr)
		fmt.Fprintf(stdout, "  local:        %s\n", st.LocalURL)
		if len(st.LANURLs) == 0 {
			fmt.Fprintf(stdout, "  network:      (not reachable from other machines; listen on :PORT to share)\n")
		}
		for _, u := range st.LANURLs {
			fmt.Fprintf(stdout, "  network:      %s\n", u)
		}
		for _, u := range st.TailscaleURLs {
			fmt.Fprintf(stdout, "  tailscale:    %s\n", u)
		}
		fmt.Fprintf(stdout, "  data:         %s\n", st.DataDir)
		sbx := "off"
		if st.SandboxActive {
			sbx = st.SandboxDriver
		}
		fmt.Fprintf(stdout, "  server shell: %s (sandbox: %s)   idle unload: %s\n", onOff(st.ServerShell), sbx, st.IdleUnload)
		fmt.Fprintf(stdout, "  users:        %d\n", st.Users)
		if adminBoot.Handle != "" {
			switch {
			case adminBoot.HasInitialFile && adminBoot.Password != "":
				fmt.Fprintf(stdout, "  super admin:  @%s   initial password: %s   (file: %s)\n", adminBoot.Handle, adminBoot.Password, adminBoot.PasswordFile)
			case adminBoot.PasswordFile != "":
				fmt.Fprintf(stdout, "  super admin:  @%s   initial password file: %s\n", adminBoot.Handle, adminBoot.PasswordFile)
			default:
				fmt.Fprintf(stdout, "  super admin:  @%s   (password configured)\n", adminBoot.Handle)
			}
		}
		if joinCmd != "" {
			fmt.Fprintf(stdout, "\nDesktop client quick-join (single use, valid 24 hours):\n\n  %s\n\n", joinCmd)
		}
		fmt.Fprintf(stdout, "Web console: %s/   (Ctrl+C to stop)\n", srv.PrimaryURL())
	}
	if onReady != nil {
		onReady(srv)
	}

	<-ctx.Done()
	if !opts.JSON {
		fmt.Fprintln(stdout, "stopping…")
	}
	if err := srv.Stop(); err != nil {
		writeErrOut(stdout, stderr, opts.JSON, err)
		return 1
	}
	return 0
}

// serveContext is cancelled by the signals that stop a foreground server.
func serveContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func parseOnOff(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on", "true", "1", "yes":
		return true, nil
	case "off", "false", "0", "no", "":
		return false, nil
	}
	return false, errors.New("expected on or off")
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

func parseIdleUnload(raw string) (time.Duration, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "":
		return 0, nil
	case "never", "off":
		return -1, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, errors.New("invalid duration")
	}
	return d, nil
}

// teamDo calls a /v1/server/* route. A desktop app that predates the team
// routes answers "unknown endpoint"; the command then acts on the device's
// data directory itself, which is where the app will read the connection.
func (a *cliApp) teamDo(method, path string, body any, out any, direct func(t *control.TeamDevice) (any, error)) error {
	_, err := a.client.Do(a.ctx, method, path, body, out)
	if err == nil {
		return nil
	}
	var ae *control.APIError
	if a.client.Transport() != control.TransportLive || !errors.As(err, &ae) ||
		ae.Code != control.CodeNotFound || !strings.HasPrefix(ae.Message, "unknown endpoint") {
		return err
	}
	dataDir := strings.TrimSpace(a.opts.DataDir)
	if dataDir == "" {
		dataDir = control.DefaultDataDir()
	}
	res, derr := direct(control.NewTeamDevice(dataDir, nil))
	if derr != nil {
		return derr
	}
	return reencode(res, out)
}

// reencode copies src into dst through JSON, as the HTTP path would.
func reencode(src, dst any) error {
	if dst == nil {
		return nil
	}
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func (a *cliApp) cmdServer(args []string) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	sub := strings.ToLower(args[0])
	rest := args[1:]
	switch sub {
	case "status":
		var res control.ServerStatusResponse
		if err := a.teamDo(http.MethodGet, "/v1/server/status", nil, &res, func(t *control.TeamDevice) (any, error) {
			return t.ServerStatus(a.ctx)
		}); err != nil {
			return err
		}
		return a.printServerStatus(res)

	case "join", "join-link":
		fs := newFlagSet("server join")
		code := fs.String("code", "", "invite code")
		altURLs := fs.String("alt-url", "", "optional comma-separated backup / Tailscale server URLs")
		name := fs.String("name", "", "your display name")
		handle := fs.String("handle", "", "your handle (a-z, 0-9, _)")
		device := fs.String("device-name", "", "name of this device")
		password := fs.String("password", "", "password of the new account")
		passwordStdin := fs.Bool("password-stdin", false, "read the password from standard input")
		if err := parseFlags(fs, rest); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() != 1 {
			return control.ErrInvalidArg("usage: agent-lite server join (<url> --code <code> | <agentlite://join?...>) [--name <display>] [--handle <handle>]")
		}
		target := strings.TrimSpace(fs.Arg(0))
		if strings.HasPrefix(strings.ToLower(target), "agentlite://join") {
			var res control.ServerJoinLinkResponse
			if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/server/join-link", control.ServerJoinLinkRequest{
				InviteLink:  target,
				DisplayName: *name,
				Handle:      *handle,
			}, &res); err != nil {
				return err
			}
			if a.opts.JSON {
				a.emitJSON(res)
				return nil
			}
			fmt.Fprintf(a.out, "Joined LAN peer host %s", res.PeerURL)
			if res.ProjectID != "" {
				fmt.Fprintf(a.out, " (project %s mounted)", res.ProjectID)
			}
			fmt.Fprintln(a.out)
			return nil
		}
		if strings.TrimSpace(*code) == "" {
			return control.ErrInvalidArg("--code is required")
		}
		var alts []string
		if strings.TrimSpace(*altURLs) != "" {
			alts = []string{*altURLs}
		}
		req := control.ServerJoinRequest{URL: target, AlternateURLs: alts, Code: *code, DisplayName: *name, Handle: *handle, DeviceName: *device}
		// A password is optional here, so it is never asked for.
		if *password != "" || *passwordStdin {
			pw, err := newPasswordReader(*passwordStdin).read(*password, envPassword, "Password", false)
			if err != nil {
				return err
			}
			req.Password = pw
		}
		return a.serverJoin(req, "Joined")

	case "login":
		return a.cmdServerLogin(rest)

	case "password":
		return a.cmdServerPassword(rest)

	case "user":
		return a.cmdServerUser(rest)

	case "leave":
		fs := newFlagSet("server leave")
		del := fs.Bool("delete-replicas", false, "also delete local copies of team projects")
		if err := parseFlags(fs, rest); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		req := control.ServerLeaveRequest{DeleteReplicas: *del}
		var res control.ServerStatusResponse
		if err := a.teamDo(http.MethodPost, "/v1/server/leave", req, &res, func(t *control.TeamDevice) (any, error) {
			return t.ServerLeave(a.ctx, req.DeleteReplicas)
		}); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintln(a.out, "Left the team server. This device's token was revoked.")
		return nil

	case "invite":
		fs := newFlagSet("server invite")
		role := fs.String("role", "member", "member|admin")
		ttl := fs.String("ttl", "72h", "how long the code is valid")
		project := fs.String("project", "", "also add the new user to this team project")
		projectRole := fs.String("project-role", "", "owner|editor|viewer")
		maxUses := fs.Int("max-uses", 1, "how many people may use the code")
		if err := parseFlags(fs, rest); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if _, err := time.ParseDuration(strings.TrimSpace(*ttl)); err != nil {
			return control.ErrInvalidArg("--ttl must be a duration such as 72h")
		}
		req := control.ServerInviteRequest{Role: *role, TTL: strings.TrimSpace(*ttl), ProjectID: *project, ProjectRole: *projectRole, MaxUses: *maxUses}
		var inv control.ServerInvite
		if err := a.teamDo(http.MethodPost, "/v1/server/invites", req, &inv, func(t *control.TeamDevice) (any, error) {
			return t.ServerCreateInvite(a.ctx, req)
		}); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(inv)
			return nil
		}
		fmt.Fprintf(a.out, "Invite code (%s, valid until %s, %d use(s)):\n\n  %s\n\n", inv.Role, inv.ExpiresAt.Local().Format("2006-01-02 15:04"), inv.MaxUses, inv.Code)
		if inv.JoinCommand != "" {
			fmt.Fprintf(a.out, "Your teammate runs:\n\n  %s\n", inv.JoinCommand)
		}
		return nil

	case "users":
		users := []control.ServerUser{}
		if err := a.teamDo(http.MethodGet, "/v1/server/users", nil, &users, func(t *control.TeamDevice) (any, error) {
			return t.ServerListUsers(a.ctx)
		}); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(users)
			return nil
		}
		fmt.Fprintf(a.out, "%-14s %-20s %-8s %-9s %-7s %s\n", "UID", "HANDLE", "ROLE", "STATUS", "ONLINE", "NAME")
		for _, u := range users {
			online := "-"
			if u.Online {
				online = "online"
			}
			fmt.Fprintf(a.out, "%-14s %-20s %-8s %-9s %-7s %s\n", u.UID, "@"+u.Handle, u.Role, u.Status, online, u.DisplayName)
		}
		return nil

	case "devices":
		devices := []control.ServerDevice{}
		if err := a.teamDo(http.MethodGet, "/v1/server/devices", nil, &devices, func(t *control.TeamDevice) (any, error) {
			return t.ServerListDevices(a.ctx)
		}); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(devices)
			return nil
		}
		fmt.Fprintf(a.out, "%-30s %-16s %-9s %-8s %-17s %s\n", "DEVICE", "USER", "PLATFORM", "STATE", "LAST SEEN", "NAME")
		for _, d := range devices {
			state := "active"
			if d.Revoked {
				state = "revoked"
			}
			seen := "never"
			if !d.LastSeenAt.IsZero() {
				seen = d.LastSeenAt.Local().Format("2006-01-02 15:04")
			}
			mark := ""
			if d.Current {
				mark = "  (this device)"
			}
			fmt.Fprintf(a.out, "%-30s %-16s %-9s %-8s %-17s %s%s\n", d.DeviceID, "@"+d.Handle, d.Platform, state, seen, d.Name, mark)
		}
		return nil

	case "revoke":
		if len(rest) != 1 || strings.HasPrefix(rest[0], "-") {
			return control.ErrInvalidArg("usage: agent-lite server revoke <device_id>")
		}
		id := rest[0]
		var res control.DeleteResponse
		if err := a.teamDo(http.MethodDelete, "/v1/server/devices/"+url.PathEscape(id), nil, &res, func(t *control.TeamDevice) (any, error) {
			return t.ServerRevokeDevice(a.ctx, id)
		}); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "Revoked %s.\n", res.ID)
		return nil

	case "host":
		return a.cmdServerHost(rest)

	default:
		return control.ErrInvalidArg("unknown server subcommand: " + sub + " (use login|join|status|leave|password|invite|users|user|devices|revoke|host)")
	}
}

func (a *cliApp) printServerStatus(res control.ServerStatusResponse) error {
	if a.opts.JSON {
		a.emitJSON(res)
		return nil
	}
	if !res.Connected {
		fmt.Fprintln(a.out, "Not connected to a team server.")
		fmt.Fprintln(a.out, "  join one:  agent-lite server join <url> --code <code>")
		fmt.Fprintln(a.out, "  sign in:   agent-lite server login <url> --handle <handle>")
		return nil
	}
	fmt.Fprintf(a.out, "Team server %q\n", res.ServerName)
	fmt.Fprintf(a.out, "  url:     %s\n", res.URL)
	fmt.Fprintf(a.out, "  you:     %s (@%s, %s)\n", res.DisplayName, res.Handle, res.Role)
	fmt.Fprintf(a.out, "  device:  %s\n", res.DeviceID)
	if res.Reachable {
		fmt.Fprintln(a.out, "  state:   connected")
	} else {
		fmt.Fprintf(a.out, "  state:   unreachable (%s)\n", res.Error)
	}
	return nil
}

// cmdServerHost drives the team server the desktop app hosts. A short-lived
// CLI process cannot host one itself: `agent-lite serve` is that command.
func (a *cliApp) cmdServerHost(args []string) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	var res control.HostServerStatusResponse
	switch strings.ToLower(args[0]) {
	case "status":
		if err := a.teamDo(http.MethodGet, "/v1/server/host", nil, &res, func(t *control.TeamDevice) (any, error) {
			return t.HostServerStatus(a.ctx)
		}); err != nil {
			return err
		}
	case "start":
		fs := newFlagSet("server host start")
		listen := fs.String("listen", "", "TCP address to listen on")
		name := fs.String("name", "", "server display name")
		join := fs.Bool("join", false, "also connect this device as the server's admin")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		req := control.HostServerStartRequest{Listen: *listen, Name: *name, JoinAsAdmin: *join}
		if err := a.teamDo(http.MethodPost, "/v1/server/host/start", req, &res, func(t *control.TeamDevice) (any, error) {
			return t.HostServerStart(a.ctx, req)
		}); err != nil {
			return err
		}
	case "stop":
		if err := a.teamDo(http.MethodPost, "/v1/server/host/stop", nil, &res, func(t *control.TeamDevice) (any, error) {
			return t.HostServerStop(a.ctx)
		}); err != nil {
			return err
		}
	default:
		return control.ErrInvalidArg("unknown server host subcommand: " + args[0] + " (use status|start|stop)")
	}
	if a.opts.JSON {
		a.emitJSON(res)
		return nil
	}
	switch {
	case res.Running:
		fmt.Fprintf(a.out, "Hosting team server %q on %s\n", res.Name, res.Addr)
		for _, u := range res.LANURLs {
			fmt.Fprintf(a.out, "  network: %s\n", u)
		}
		fmt.Fprintf(a.out, "  users: %d (%d online)\n", res.Users, res.OnlineUsers)
	case !res.Supported:
		fmt.Fprintln(a.out, "No team server is hosted here. Start one with `agent-lite serve`, or from the desktop app.")
	default:
		fmt.Fprintln(a.out, "The hosted team server is stopped.")
	}
	return nil
}
