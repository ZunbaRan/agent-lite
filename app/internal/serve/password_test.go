package serve

import (
	"context"
	"database/sql"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/control"
)

func (s *Server) forgetFailures() {
	s.mu.Lock()
	s.redeemFails = map[string][]time.Time{}
	s.mu.Unlock()
}

func TestPasswordHash(t *testing.T) {
	a, err := hashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := hashPassword("correct horse")
	if a == b || !strings.HasPrefix(a, "scrypt$15$8$1$") || strings.Contains(a, "correct") {
		t.Fatalf("hashes: %q %q", a, b)
	}
	if !verifyPassword("correct horse", a) || !verifyPassword("correct horse", b) {
		t.Fatal("the right password is refused")
	}
	for _, stored := range []string{a, "", "scrypt$x", "scrypt$99$8$1$AAAA$AAAA", "scrypt$15$8$1$$"} {
		if verifyPassword("correct horsf", stored) {
			t.Fatalf("a wrong password matches %q", stored)
		}
	}
	if verifyPassword("", "scrypt$15$8$1$$") {
		t.Fatal("an empty key matches")
	}
}

// A server.db written before passwords existed gains the column.
func TestOpenDBAddsPasswordColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`CREATE TABLE users (uid TEXT PRIMARY KEY, handle TEXT NOT NULL UNIQUE, display_name TEXT NOT NULL,
		role TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'active', created_at INTEGER NOT NULL);
		INSERT INTO users VALUES ('u-1', 'ada', 'Ada', 'admin', 'active', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // opening it again changes nothing
		db, err := openDB(path)
		if err != nil {
			t.Fatal(err)
		}
		var handle, hash string
		if err := db.QueryRow(`SELECT handle, password_hash FROM users`).Scan(&handle, &hash); err != nil || handle != "ada" || hash != "" {
			t.Fatalf("after open %d: %q %q %v", i+1, handle, hash, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAccountsAndPasswords(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t, t.TempDir())
	var logMu sync.Mutex
	var logged strings.Builder
	srv.opts.Logf = func(format string, a ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		logged.WriteString(format)
		for _, v := range a {
			if s, ok := v.(string); ok {
				logged.WriteString(" " + s)
			}
		}
	}
	anon := clientFor(t, srv, "")
	post := func(cli *control.Client, path string, body, out any) error {
		_, err := cli.Do(ctx, http.MethodPost, path, body, out)
		return err
	}
	status := func(err error) int {
		t.Helper()
		if err == nil {
			return http.StatusOK
		}
		return apiErr(t, err).Status
	}
	login := func(handle, pw, device string) (control.ServerRedeemResponse, error) {
		var res control.ServerRedeemResponse
		err := post(anon, "/v2/auth/login", control.ServerLoginRequest{Handle: handle, Password: pw, DeviceID: device, DeviceName: device, Platform: "test"}, &res)
		return res, err
	}

	// ---- The bootstrap code can set the first admin's password (including simple passwords like 123456) ----
	code := srv.BootstrapCode()
	err := post(anon, "/v2/auth/redeem", control.ServerRedeemRequest{Code: code, Handle: "ada", Password: strings.Repeat("x", maxPasswordBytes+1)}, nil)
	if status(err) != http.StatusBadRequest {
		t.Fatalf("an oversized password = %v, want 400", err)
	}
	admin := redeem(t, srv, control.ServerRedeemRequest{Code: code, DisplayName: "Ada", Handle: "ada", DeviceID: "d-ada-1", Password: "123456"})
	second, err := login("@Ada", "123456", "d-ada-2")
	if err != nil || second.UID != admin.UID || second.Role != "admin" || second.DeviceID != "d-ada-2" || second.Token == admin.Token {
		t.Fatalf("a second device: %v %+v", err, second)
	}
	adminCli := clientFor(t, srv, admin.Token)
	if err := post(adminCli, "/v2/auth/password", control.ServerPasswordRequest{Current: "nope-nope", New: "ada-password-2"}, nil); status(err) != http.StatusForbidden {
		t.Fatalf("wrong current password = %v, want 403", err)
	}
	if err := post(adminCli, "/v2/auth/password", control.ServerPasswordRequest{Current: "123456", New: "ada-password-2"}, nil); err != nil {
		t.Fatalf("change own password: %v", err)
	}
	if _, err := clientFor(t, srv, second.Token).Do(ctx, http.MethodGet, "/v2/auth/whoami", nil, nil); err != nil {
		t.Fatalf("changing the password signed another device out: %v", err)
	}
	if _, err := login("ada", "123456", "d-x"); status(err) != http.StatusUnauthorized {
		t.Fatalf("the old password = %v, want 401", err)
	}

	// ---- The admin creates accounts ----
	var bob control.ServerUserCreateResponse
	if err := post(adminCli, "/v2/users", control.ServerUserCreateRequest{Handle: "@Bob", Password: "bob-password"}, &bob); err != nil {
		t.Fatalf("create bob: %v", err)
	}
	if bob.User.Handle != "bob" || bob.User.Role != "member" || !bob.User.HasPassword || bob.Invite != nil {
		t.Fatalf("bob: %+v", bob)
	}
	var cid control.ServerUserCreateResponse
	if err := post(adminCli, "/v2/users", control.ServerUserCreateRequest{Handle: "cid", DisplayName: "Cid"}, &cid); err != nil || cid.Invite == nil || cid.Invite.Code == "" || cid.User.HasPassword {
		t.Fatalf("an account without a password gets a code: %v %+v", err, cid)
	}
	for name, req := range map[string]control.ServerUserCreateRequest{
		"taken handle":       {Handle: "bob", Password: "bob-password"},
		"no handle":          {Password: "bob-password"},
		"unknown role":       {Handle: "dan", Role: "owner"},
		"oversized password": {Handle: "dan", Password: strings.Repeat("x", maxPasswordBytes+1)},
	} {
		if err := post(adminCli, "/v2/users", req, nil); status(err) != http.StatusBadRequest {
			t.Errorf("%s = %v, want 400", name, err)
		}
	}
	bobOne, err := login("bob", "bob-password", "d-bob-1")
	if err != nil {
		t.Fatalf("bob signs in: %v", err)
	}
	bobCli := clientFor(t, srv, bobOne.Token)

	// The code creates no new account; a password given with it sticks once.
	cidOne := redeem(t, srv, control.ServerRedeemRequest{Code: cid.Invite.Code, DeviceID: "d-cid-1", Password: "cid-password"})
	if cidOne.UID != cid.User.UID {
		t.Fatalf("the code signed in %+v, want cid", cidOne)
	}
	var again control.ServerInvite
	if err := post(clientFor(t, srv, cidOne.Token), "/v2/auth/device-invites", nil, &again); err != nil {
		t.Fatal(err)
	}
	if err := post(anon, "/v2/auth/redeem", control.ServerRedeemRequest{Code: again.Code, DeviceID: "d-cid-2", Password: "other-password"}, nil); status(err) != http.StatusBadRequest {
		t.Fatalf("a device code must not replace a password: %v", err)
	}
	if _, err := login("cid", "cid-password", "d-cid-2"); err != nil {
		t.Fatalf("cid signs in: %v", err)
	}

	// ---- What a member may not do ----
	role, disabled, active := "admin", "disabled", "active"
	if err := post(bobCli, "/v2/users", control.ServerUserCreateRequest{Handle: "eve"}, nil); status(err) != http.StatusForbidden {
		t.Fatalf("a member creates accounts: %v", err)
	}
	if err := post(bobCli, "/v2/auth/password", control.ServerPasswordRequest{User: "@cid", New: "bobs-now-123"}, nil); status(err) != http.StatusForbidden {
		t.Fatalf("a member resets passwords: %v", err)
	}
	var seen []control.ServerUser
	if _, err := bobCli.Do(ctx, http.MethodGet, "/v2/users", nil, &seen); err != nil || len(seen) != 3 {
		t.Fatalf("users: %v %+v", err, seen)
	}
	for _, u := range seen {
		if u.HasPassword != (u.UID == bobOne.UID) {
			t.Errorf("a member is told whether @%s has a password: %v", u.Handle, u.HasPassword)
		}
	}
	if _, err := login("bob", "bob-password", "d-ada-1"); status(err) != http.StatusBadRequest {
		t.Fatalf("a device of another user = %v, want 400", err)
	}

	// ---- An admin's reset signs the user out everywhere ----
	if err := post(adminCli, "/v2/auth/password", control.ServerPasswordRequest{User: "@bob", New: "bob-password-2"}, nil); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if _, err := bobCli.Do(ctx, http.MethodGet, "/v2/auth/whoami", nil, nil); status(err) != http.StatusUnauthorized {
		t.Fatalf("after a reset the old token = %v, want 401", err)
	}
	if _, err := login("bob", "bob-password-2", "d-bob-1"); err != nil {
		t.Fatalf("the new password: %v", err)
	}

	// ---- Role and status, by handle ----
	var u control.ServerUser
	if _, err := adminCli.Do(ctx, http.MethodPatch, "/v2/users/@bob", control.ServerUserPatch{Role: &role}, &u); err != nil || u.Role != "admin" || !u.HasPassword {
		t.Fatalf("promote: %v %+v", err, u)
	}
	if _, err := adminCli.Do(ctx, http.MethodPatch, "/v2/users/@bob", control.ServerUserPatch{Status: &disabled}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := login("bob", "bob-password-2", "d-bob-1"); status(err) != http.StatusForbidden {
		t.Fatalf("a disabled account = %v, want 403", err)
	}
	if _, err := adminCli.Do(ctx, http.MethodPatch, "/v2/users/@bob", control.ServerUserPatch{Status: &active}, nil); err != nil {
		t.Fatal(err)
	}

	// ---- One answer for every wrong login, then a lock-out ----
	srv.forgetFailures()
	want := ""
	for i := 0; i < redeemFailureLimit; i++ {
		handle := []string{"ada", "nobody", "not a handle"}[i%3]
		_, err := login(handle, "wrong-password", "d-x")
		ae := apiErr(t, err)
		if want == "" {
			want = ae.Message
		}
		if ae.Status != http.StatusUnauthorized || ae.Message != want {
			t.Fatalf("wrong login %d (%s) = %+v", i, handle, ae)
		}
	}
	if _, err := login("ada", "ada-password-2", "d-x"); status(err) != http.StatusTooManyRequests {
		t.Fatalf("after %d wrong logins = %v, want 429", redeemFailureLimit, err)
	}
	srv.forgetFailures()
	for i := 0; i < 2; i++ {
		if _, err := login("ada", "ada-password-2", "d-ada-2"); err != nil {
			t.Fatalf("login: %v", err)
		}
	}
	srv.mu.Lock()
	left := 0
	for _, fails := range srv.redeemFails {
		left += len(fails)
	}
	srv.mu.Unlock()
	if left != 0 {
		t.Fatalf("right passwords count as %d failures", left)
	}

	// ---- No trace of a password ----
	rows, err := srv.db.Query(`SELECT action || ' ' || target || ' ' || detail FROM audit`)
	if err != nil {
		t.Fatal(err)
	}
	var trail strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		trail.WriteString(line + "\n")
	}
	_ = rows.Close()
	logMu.Lock()
	all := trail.String() + logged.String()
	logMu.Unlock()
	if !strings.Contains(all, "user.password_reset") || strings.Contains(all, "-password") {
		t.Fatalf("audit and log:\n%s", all)
	}
}

// The host creates accounts in process, before anybody has joined.
func TestHostManagesAccounts(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	if _, err := srv.CreateUser(control.ServerUserCreateRequest{Handle: "mia", Password: "mia-password"}); err == nil {
		t.Fatal("a first account that is no admin leaves the server without one")
	}
	if _, err := srv.CreateUser(control.ServerUserCreateRequest{Handle: "leo", Role: "admin", Password: "leo-password"}); err != nil {
		t.Fatal(err)
	}
	if srv.BootstrapCode() != "" {
		t.Fatal("the bootstrap code outlives the first admin")
	}
	var tokens []string
	for _, device := range []string{"d-mac", "d-web"} {
		res, err := srv.login(control.ServerLoginRequest{Handle: "leo", Password: "leo-password", DeviceID: device}, "test")
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, res.Token)
	}
	if _, err := srv.SetPassword("@leo", "leo-password-2", "d-mac"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := clientFor(t, srv, tokens[0]).Do(ctx, http.MethodGet, "/v2/auth/whoami", nil, nil); err != nil {
		t.Fatalf("the host's own device was signed out: %v", err)
	}
	if _, err := clientFor(t, srv, tokens[1]).Do(ctx, http.MethodGet, "/v2/auth/whoami", nil, nil); err == nil {
		t.Fatal("the other device is still signed in")
	}
	member := "member"
	if _, err := srv.UpdateUser("@leo", control.ServerUserPatch{Role: &member}); err == nil {
		t.Fatal("the last admin was demoted")
	}
}
