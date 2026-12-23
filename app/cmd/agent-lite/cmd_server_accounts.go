package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"agentlite/internal/control"
)

// Accounts of the connected team server: sign-in with a password, one's own
// password, and what an admin does with accounts.

// serverJoin connects this device with a code or a password.
func (a *cliApp) serverJoin(req control.ServerJoinRequest, verb string) error {
	if req.Password != "" && control.PlainRemoteURL(req.URL) {
		fmt.Fprintln(a.errOut, "warning: this address uses plain http; the password crosses the network unencrypted")
	}
	var res control.ServerStatusResponse
	if err := a.teamDo(http.MethodPost, "/v1/server/join", req, &res, func(t *control.TeamDevice) (any, error) {
		return t.ServerJoin(a.ctx, req)
	}); err != nil {
		return err
	}
	if a.opts.JSON {
		a.emitJSON(res)
		return nil
	}
	fmt.Fprintf(a.out, "%s %q as @%s (%s).\n", verb, res.ServerName, res.Handle, res.Role)
	fmt.Fprintf(a.out, "  server: %s\n  device: %s\n", res.URL, res.DeviceID)
	return nil
}

func (a *cliApp) cmdServerLogin(args []string) error {
	fs := newFlagSet("server login")
	handle := fs.String("handle", "", "your handle")
	device := fs.String("device-name", "", "name of this device")
	password := fs.String("password", "", "your password (visible in the shell history)")
	passwordStdin := fs.Bool("password-stdin", false, "read the password from standard input")
	if err := parseFlags(fs, args); err != nil {
		return control.ErrInvalidArg(err.Error())
	}
	if fs.NArg() != 1 || strings.TrimSpace(*handle) == "" {
		return control.ErrInvalidArg("usage: agent-lite server login <url> --handle <handle> [--password-stdin]")
	}
	pw, err := newPasswordReader(*passwordStdin).read(*password, envPassword, "Password for @"+strings.TrimPrefix(strings.TrimSpace(*handle), "@"), false)
	if err != nil {
		return err
	}
	return a.serverJoin(control.ServerJoinRequest{URL: fs.Arg(0), Handle: *handle, Password: pw, DeviceName: *device}, "Signed in to")
}

func (a *cliApp) serverUsers() ([]control.ServerUser, error) {
	users := []control.ServerUser{}
	err := a.teamDo(http.MethodGet, "/v1/server/users", nil, &users, func(t *control.TeamDevice) (any, error) {
		return t.ServerListUsers(a.ctx)
	})
	return users, err
}

func (a *cliApp) setServerPassword(req control.ServerPasswordRequest, done string) error {
	var res control.ServerUser
	if err := a.teamDo(http.MethodPost, "/v1/server/password", req, &res, func(t *control.TeamDevice) (any, error) {
		return t.ServerSetPassword(a.ctx, req)
	}); err != nil {
		return err
	}
	if a.opts.JSON {
		a.emitJSON(res)
		return nil
	}
	fmt.Fprintf(a.out, done+"\n", res.Handle)
	return nil
}

// cmdServerPassword sets or changes the password of the signed-in user. With
// --password-stdin the current password, if there is one, is the first line
// and the new one the second.
func (a *cliApp) cmdServerPassword(args []string) error {
	fs := newFlagSet("server password")
	current := fs.String("current-password", "", "your current password (visible in the shell history)")
	password := fs.String("password", "", "the new password (visible in the shell history)")
	passwordStdin := fs.Bool("password-stdin", false, "read the current and the new password from standard input, one per line")
	if err := parseFlags(fs, args); err != nil {
		return control.ErrInvalidArg(err.Error())
	}
	if fs.NArg() != 0 {
		return control.ErrInvalidArg("usage: agent-lite server password [--password-stdin]   (another user: agent-lite server user reset-password <handle>)")
	}
	var st control.ServerStatusResponse
	if err := a.teamDo(http.MethodGet, "/v1/server/status", nil, &st, func(t *control.TeamDevice) (any, error) {
		return t.ServerStatus(a.ctx)
	}); err != nil {
		return err
	}
	users, err := a.serverUsers()
	if err != nil {
		return err
	}
	hasPassword := false
	for _, u := range users {
		if u.UID == st.UID {
			hasPassword = u.HasPassword
		}
	}
	in := newPasswordReader(*passwordStdin)
	var req control.ServerPasswordRequest
	if hasPassword {
		if req.Current, err = in.read(*current, envCurrentPassword, "Current password", false); err != nil {
			return err
		}
	}
	if req.New, err = in.read(*password, envPassword, "New password", true); err != nil {
		return err
	}
	return a.setServerPassword(req, "Password of @%s saved.")
}

// atHandle makes a handle out of a name typed with or without its @. A uid
// ("u-...") stays as it is: a handle has no dash.
func atHandle(user string) string {
	user = strings.TrimSpace(user)
	if user == "" || strings.HasPrefix(user, "@") || strings.HasPrefix(user, "u-") {
		return user
	}
	return "@" + user
}

func (a *cliApp) cmdServerUser(args []string) error {
	const usage = "usage: agent-lite server user create|role|reset-password|enable|disable <handle> ..."
	if len(args) == 0 {
		return control.ErrInvalidArg(usage)
	}
	sub, rest := strings.ToLower(args[0]), args[1:]
	switch sub {
	case "list":
		return a.cmdServer([]string{"users"})

	case "create":
		fs := newFlagSet("server user create")
		name := fs.String("name", "", "display name")
		role := fs.String("role", "member", "member|admin")
		code := fs.Bool("code", false, "make a single-use sign-in code instead of a password")
		password := fs.String("password", "", "initial password (visible in the shell history)")
		passwordStdin := fs.Bool("password-stdin", false, "read the password from standard input")
		if err := parseFlags(fs, rest); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() != 1 {
			return control.ErrInvalidArg("usage: agent-lite server user create <handle> [--name <display>] [--role member|admin] [--password-stdin | --code]")
		}
		if *code && (*password != "" || *passwordStdin) {
			return control.ErrInvalidArg("--code and a password exclude each other")
		}
		req := control.ServerUserCreateRequest{Handle: fs.Arg(0), DisplayName: *name, Role: *role}
		if !*code {
			pw, err := newPasswordReader(*passwordStdin).read(*password, envPassword, "Initial password for "+atHandle(fs.Arg(0)), true)
			if err != nil {
				return err
			}
			req.Password = pw
		}
		var res control.ServerUserCreateResponse
		if err := a.teamDo(http.MethodPost, "/v1/server/users", req, &res, func(t *control.TeamDevice) (any, error) {
			return t.ServerCreateUser(a.ctx, req)
		}); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "Created @%s (%s).\n", res.User.Handle, res.User.Role)
		if res.Invite != nil {
			fmt.Fprintf(a.out, "They sign in once with this code (valid until %s):\n\n  %s\n", res.Invite.ExpiresAt.Local().Format("2006-01-02 15:04"), res.Invite.JoinCommand)
		}
		return nil

	case "reset-password":
		fs := newFlagSet("server user reset-password")
		password := fs.String("password", "", "the new password (visible in the shell history)")
		passwordStdin := fs.Bool("password-stdin", false, "read the password from standard input")
		if err := parseFlags(fs, rest); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() != 1 {
			return control.ErrInvalidArg("usage: agent-lite server user reset-password <handle> [--password-stdin]")
		}
		user := atHandle(fs.Arg(0))
		pw, err := newPasswordReader(*passwordStdin).read(*password, envPassword, "New password for "+user, true)
		if err != nil {
			return err
		}
		return a.setServerPassword(control.ServerPasswordRequest{User: user, New: pw}, "Password of @%s reset. Their devices have to sign in again.")

	case "role":
		if len(rest) != 2 {
			return control.ErrInvalidArg("usage: agent-lite server user role <handle> member|admin")
		}
		return a.updateServerUser(rest[0], control.ServerUserPatch{Role: &rest[1]})

	case "enable", "disable":
		if len(rest) != 1 {
			return control.ErrInvalidArg("usage: agent-lite server user " + sub + " <handle>")
		}
		status := "active"
		if sub == "disable" {
			status = "disabled"
		}
		return a.updateServerUser(rest[0], control.ServerUserPatch{Status: &status})
	}
	return control.ErrInvalidArg(usage)
}

func (a *cliApp) updateServerUser(user string, patch control.ServerUserPatch) error {
	user = atHandle(user)
	var res control.ServerUser
	if err := a.teamDo(http.MethodPatch, "/v1/server/users/"+url.PathEscape(user), patch, &res, func(t *control.TeamDevice) (any, error) {
		return t.ServerUpdateUser(a.ctx, user, patch)
	}); err != nil {
		return err
	}
	if a.opts.JSON {
		a.emitJSON(res)
		return nil
	}
	fmt.Fprintf(a.out, "@%s: %s, %s\n", res.Handle, res.Role, res.Status)
	return nil
}
