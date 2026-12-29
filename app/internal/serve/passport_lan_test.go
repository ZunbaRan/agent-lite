package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/passport"
	"agentlite/internal/project"
)

// call sends one request to the server and returns the HTTP status. On 200 it
// decodes the envelope's data into out (when out is not nil).
func call(t *testing.T, cli *http.Client, method, url, token string, body, out any) int {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	} else {
		rd = bytes.NewReader(nil)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cli == nil {
		cli = http.DefaultClient
	}
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	var env control.Envelope
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("%s %s: status %d, unreadable body: %v", method, url, resp.StatusCode, err)
	}
	if resp.StatusCode == http.StatusOK && out != nil {
		if err := json.Unmarshal(env.Data, out); err != nil {
			t.Fatalf("%s %s: decode data: %v", method, url, err)
		}
	}
	return resp.StatusCode
}

func newPassport(t *testing.T) *passport.Passport {
	t.Helper()
	pp, err := passport.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatalf("passport.LoadOrCreate: %v", err)
	}
	return pp
}

// signed fills the passport fields of a redeem request: a fresh challenge of
// srv, signed by pp's device.
func signed(t *testing.T, srv *Server, pp *passport.Passport, req control.ServerRedeemRequest) control.ServerRedeemRequest {
	t.Helper()
	req.PersonID, req.DevicePubKey, req.DeviceCert, req.DeviceID = pp.PersonID, pp.DevicePub, pp.DeviceCert, pp.DeviceID
	req.ChallengeNonce = srv.ChallengeNonce()
	sig, err := pp.SignChallenge(req.ChallengeNonce, srv.Meta().ServerID, srv.TLSFingerprint(), passport.PurposeRedeem)
	if err != nil {
		t.Fatalf("SignChallenge: %v", err)
	}
	req.ChallengeSig = sig
	return req
}

func mustInvite(t *testing.T, srv *Server, req InviteRequest) string {
	t.Helper()
	inv, err := srv.CreateInvite(req)
	if err != nil {
		t.Fatalf("CreateInvite(%+v): %v", req, err)
	}
	return inv.Code
}

func mustProject(t *testing.T, srv *Server, owner control.ServerRedeemResponse, title string) string {
	t.Helper()
	info, err := srv.shared.Create(project.Actor{UID: owner.UID, Handle: owner.Handle, DisplayName: owner.DisplayName}, project.CreateInput{Title: title})
	if err != nil {
		t.Fatalf("create project %q: %v", title, err)
	}
	return info.ID
}

func countRows(t *testing.T, srv *Server, query string, args ...any) int {
	t.Helper()
	var n int
	if err := srv.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func memberRole(t *testing.T, srv *Server, pid, uid string) string {
	t.Helper()
	var role string
	_ = srv.db.QueryRow(`SELECT role FROM project_members WHERE project_id = ? AND uid = ?`, pid, uid).Scan(&role)
	return role
}

func wantStatus(t *testing.T, err error, status int, what string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected HTTP %d, got no error", what, status)
	}
	if ae := apiErr(t, err); ae.Status != status {
		t.Fatalf("%s: expected HTTP %d, got %d (%s)", what, status, ae.Status, ae.Message)
	}
}

func TestTLSAndPlainHTTPShareThePort(t *testing.T) {
	dataDir := t.TempDir()
	srv := newTestServer(t, dataDir)

	fp := srv.TLSFingerprint()
	if _, ok := passport.NormalizeFingerprint(fp); !ok {
		t.Fatalf("TLSFingerprint = %q, want sha256:<hex>", fp)
	}
	for _, name := range []string{tlsCertFile, tlsKeyFile} {
		st, err := os.Stat(filepath.Join(dataDir, name))
		if err != nil {
			t.Fatalf("%s missing: %v", name, err)
		}
		if runtime.GOOS != "windows" && name == tlsKeyFile && st.Mode().Perm() != 0o600 {
			t.Fatalf("%s has mode %v, want 0600", name, st.Mode().Perm())
		}
	}
	// The plain address is what it always was; the secure one is beside it.
	if !strings.HasPrefix(srv.LocalURL(), "http://127.0.0.1:") {
		t.Fatalf("LocalURL = %q", srv.LocalURL())
	}
	secure := srv.SecureLocalURL()
	if secure != "https://"+strings.TrimPrefix(srv.LocalURL(), "http://") {
		t.Fatalf("SecureLocalURL = %q", secure)
	}
	if urls := srv.SecureLANURLs(); len(urls) != len(srv.LANURLs()) {
		t.Fatalf("SecureLANURLs = %v for LANURLs %v", urls, srv.LANURLs())
	}

	// Plain HTTP: the info tells the fingerprint and a fresh challenge.
	var info, info2 control.ServerInfo
	if st := call(t, nil, http.MethodGet, srv.LocalURL()+"/v2/info", "", nil, &info); st != 200 {
		t.Fatalf("GET /v2/info over http = %d", st)
	}
	if info.TLSFingerprint != fp || info.ChallengeNonce == "" || info.LANOnly {
		t.Fatalf("unexpected info: %+v", info)
	}

	// TLS on the same port, pinned.
	pinned := &http.Client{Transport: &http.Transport{TLSClientConfig: passport.PinnedTLSConfig(fp)}}
	defer pinned.CloseIdleConnections()
	if st := call(t, pinned, http.MethodGet, secure+"/v2/info", "", nil, &info2); st != 200 {
		t.Fatalf("GET /v2/info over https = %d", st)
	}
	if info2.ServerID != info.ServerID || info2.ChallengeNonce == info.ChallengeNonce {
		t.Fatalf("https info: %+v (each request gets its own challenge)", info2)
	}
	wrong := &http.Client{Transport: &http.Transport{TLSClientConfig: passport.PinnedTLSConfig("sha256:" + strings.Repeat("ab", 32))}}
	defer wrong.CloseIdleConnections()
	if resp, err := wrong.Get(secure + "/healthz"); err == nil {
		resp.Body.Close()
		t.Fatalf("a wrong pin must refuse the server")
	}
	if resp, err := http.Get(secure + "/healthz"); err == nil {
		resp.Body.Close()
		t.Fatalf("a self-signed certificate must not pass without a pin")
	}

	// The whole API works over TLS, tokens included.
	code := srv.BootstrapCode()
	var res control.ServerRedeemResponse
	if st := call(t, pinned, http.MethodPost, secure+"/v2/auth/redeem", "", control.ServerRedeemRequest{Code: code, DisplayName: "Leo"}, &res); st != 200 {
		t.Fatalf("redeem over https = %d", st)
	}
	if res.TLSFingerprint != fp || res.Handle != "leo" {
		t.Fatalf("redeem response: %+v", res)
	}
	var me control.ServerWhoAmI
	if st := call(t, pinned, http.MethodGet, secure+"/v2/auth/whoami", res.Token, nil, &me); st != 200 || me.UID != res.UID {
		t.Fatalf("whoami over https = %d %+v", st, me)
	}

	// The certificate, and so the pin, survives a restart.
	_ = srv.Stop()
	again, err := New(Options{DataDir: dataDir, Listen: "127.0.0.1:0", Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatalf("New again: %v", err)
	}
	defer again.Stop()
	if again.TLSFingerprint() != fp {
		t.Fatalf("the fingerprint changed over a restart: %q != %q", again.TLSFingerprint(), fp)
	}
	if st := again.StatusSnapshot(); st.TLSFingerprint != fp || st.LANOnly {
		t.Fatalf("status: %+v", st)
	}
}

func TestChallengeNonces(t *testing.T) {
	c, err := newChallenger()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	n := c.issue(now)
	if n == "" || n == c.issue(now) {
		t.Fatalf("nonces must be fresh")
	}
	if !c.valid(n, now) || !c.valid(n, now.Add(challengeTTL-time.Second)) {
		t.Fatalf("a nonce is good for its TTL")
	}
	if c.valid(n, now.Add(challengeTTL)) || c.consume(n, now.Add(challengeTTL+time.Second)) {
		t.Fatalf("a nonce expires")
	}
	for _, bad := range []string{"", "x", n[:len(n)-2] + "AA", "A" + n[1:], strings.Repeat("A", len(n))} {
		if bad != n && (c.valid(bad, now) || c.consume(bad, now)) {
			t.Fatalf("forged nonce %q accepted", bad)
		}
	}
	other, _ := newChallenger()
	if other.valid(n, now) {
		t.Fatalf("another server's nonce must not be accepted")
	}
	if !c.consume(n, now) || c.consume(n, now) || c.valid(n, now) {
		t.Fatalf("a nonce is used once")
	}
}

func TestRedeemWithPassportAndSecondProjectInvite(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	leo := redeem(t, srv, control.ServerRedeemRequest{Code: srv.BootstrapCode(), DisplayName: "Leo", Handle: "leo", DeviceName: "Leo-Mac"})
	p1, p2, p3 := mustProject(t, srv, leo, "One"), mustProject(t, srv, leo, "Two"), mustProject(t, srv, leo, "Three")
	invite := func(pid, role string) string {
		return mustInvite(t, srv, InviteRequest{ProjectID: pid, ProjectRole: role, CreatedBy: leo.UID})
	}
	mia := newPassport(t)

	// A signature for another server, or for another purpose, proves nothing here.
	code1 := invite(p1, "editor")
	bad := signed(t, srv, mia, control.ServerRedeemRequest{Code: code1, DisplayName: "Mia"})
	bad.ChallengeSig, _ = mia.SignChallenge(bad.ChallengeNonce, "another-server", srv.TLSFingerprint(), passport.PurposeRedeem)
	_, err := srv.Redeem(bad)
	wantStatus(t, err, http.StatusUnauthorized, "signature for another server")
	bad.ChallengeSig, _ = mia.SignChallenge(bad.ChallengeNonce, srv.Meta().ServerID, srv.TLSFingerprint(), passport.PurposeKnock)
	_, err = srv.Redeem(bad)
	wantStatus(t, err, http.StatusUnauthorized, "signature for another purpose")
	// A nonce the server did not issue.
	forged := signed(t, srv, mia, control.ServerRedeemRequest{Code: code1, DisplayName: "Mia"})
	forged.ChallengeNonce = "bm90LWEtbm9uY2U"
	forged.ChallengeSig, _ = mia.SignChallenge(forged.ChallengeNonce, srv.Meta().ServerID, srv.TLSFingerprint(), passport.PurposeRedeem)
	_, err = srv.Redeem(forged)
	wantStatus(t, err, http.StatusUnauthorized, "forged nonce")
	// Proof fields without the rest.
	half := control.ServerRedeemRequest{Code: code1, DisplayName: "Mia", PersonID: mia.PersonID, ChallengeSig: "AAAA"}
	_, err = srv.Redeem(half)
	wantStatus(t, err, http.StatusBadRequest, "half a proof")
	if n := countRows(t, srv, `SELECT COUNT(*) FROM users`); n != 1 {
		t.Fatalf("refused redeems created users: %d", n)
	}

	// First join, with the passport: a new account bound to the person.
	first := signed(t, srv, mia, control.ServerRedeemRequest{Code: code1, DisplayName: "Mia", DeviceName: "Mia-Air"})
	one, err := srv.Redeem(first)
	if err != nil {
		t.Fatalf("first redeem: %v", err)
	}
	if one.PersonID != mia.PersonID || one.Handle != "mia" || one.DeviceID != mia.DeviceID || one.Role != "member" || one.TLSFingerprint != srv.TLSFingerprint() {
		t.Fatalf("first redeem: %+v", one)
	}
	if n := countRows(t, srv, `SELECT COUNT(*) FROM users WHERE uid = ? AND person_id = ?`, one.UID, mia.PersonID); n != 1 {
		t.Fatalf("users.person_id was not stored")
	}
	if n := countRows(t, srv, `SELECT COUNT(*) FROM devices WHERE device_id = ? AND pubkey = ?`, mia.DeviceID, mia.DevicePub); n != 1 {
		t.Fatalf("devices.pubkey was not stored")
	}
	if memberRole(t, srv, p1, one.UID) != "editor" {
		t.Fatalf("the invite's project was not joined")
	}
	// The same signed request again: the nonce is spent.
	replay := first
	replay.Code = invite(p2, "editor")
	_, err = srv.Redeem(replay)
	wantStatus(t, err, http.StatusUnauthorized, "replayed challenge")

	// The invite to a second project: the same account, whatever name the
	// request carries, and no second user.
	second := signed(t, srv, mia, control.ServerRedeemRequest{Code: replay.Code, DisplayName: "Somebody Else", Handle: "mia_two", DeviceName: "Mia-Air"})
	two, err := srv.Redeem(second)
	if err != nil {
		t.Fatalf("second redeem: %v", err)
	}
	if two.UID != one.UID || two.Handle != "mia" || two.PersonID != mia.PersonID || two.Token == "" || two.Token == one.Token {
		t.Fatalf("second redeem must return the same account with a fresh token: %+v", two)
	}
	if n := countRows(t, srv, `SELECT COUNT(*) FROM users`); n != 2 {
		t.Fatalf("the second invite created another user: %d users", n)
	}
	if memberRole(t, srv, p2, one.UID) != "editor" {
		t.Fatalf("the second project was not joined")
	}

	// Naming the person without proving it gets nobody into the account.
	code3 := invite(p3, "viewer")
	_, err = srv.Redeem(control.ServerRedeemRequest{Code: code3, DisplayName: "Mallory", PersonID: mia.PersonID, DeviceName: "Evil"})
	wantStatus(t, err, http.StatusUnauthorized, "claimed person_id")
	if n := countRows(t, srv, `SELECT COUNT(*) FROM users`); n != 2 || memberRole(t, srv, p3, one.UID) != "" {
		t.Fatalf("a claimed person_id changed something")
	}
	// Nor does it let anyone register Mia's device again and cut her off.
	devCode := mustInvite(t, srv, InviteRequest{Kind: kindDevice, UID: one.UID, CreatedBy: one.UID})
	_, err = srv.Redeem(control.ServerRedeemRequest{Code: devCode, DeviceID: mia.DeviceID, DeviceName: "Evil"})
	wantStatus(t, err, http.StatusUnauthorized, "device with a registered key, no proof")
	var me control.ServerWhoAmI
	if st := call(t, nil, http.MethodGet, srv.LocalURL()+"/v2/auth/whoami", two.Token, nil, &me); st != 200 || me.UID != one.UID {
		t.Fatalf("Mia's token must still work: %d", st)
	}

	// A token of this server is proof as well: the device stays signed in
	// with the token it has, and joins the project.
	var three control.ServerRedeemResponse
	if st := call(t, nil, http.MethodPost, srv.LocalURL()+"/v2/auth/redeem", two.Token, control.ServerRedeemRequest{Code: code3, DisplayName: "Ignored"}, &three); st != 200 {
		t.Fatalf("redeem with a token = %d", st)
	}
	if three.UID != one.UID || three.Token != two.Token || three.DeviceID != mia.DeviceID || three.PersonID != mia.PersonID {
		t.Fatalf("redeem with a token: %+v", three)
	}
	if memberRole(t, srv, p3, one.UID) != "viewer" || countRows(t, srv, `SELECT COUNT(*) FROM users`) != 2 {
		t.Fatalf("the third project was not joined by the same account")
	}
	// A lower role never takes a higher one away; a higher one is given.
	if _, err := srv.Redeem(signed(t, srv, mia, control.ServerRedeemRequest{Code: invite(p1, "viewer")})); err != nil || memberRole(t, srv, p1, one.UID) != "editor" {
		t.Fatalf("a viewer invite must leave an editor an editor: %v %q", err, memberRole(t, srv, p1, one.UID))
	}
	if _, err := srv.Redeem(signed(t, srv, mia, control.ServerRedeemRequest{Code: invite(p3, "editor")})); err != nil || memberRole(t, srv, p3, one.UID) != "editor" {
		t.Fatalf("an editor invite must raise a viewer: %v %q", err, memberRole(t, srv, p3, one.UID))
	}

	// A passport cannot take over an account that has another one.
	eve := newPassport(t)
	eveCode := mustInvite(t, srv, InviteRequest{Kind: kindDevice, UID: one.UID, CreatedBy: one.UID})
	_, err = srv.Redeem(signed(t, srv, eve, control.ServerRedeemRequest{Code: eveCode}))
	wantStatus(t, err, http.StatusForbidden, "device invite with another person's passport")

	// Someone without a passport joins as before.
	plain := redeem(t, srv, control.ServerRedeemRequest{Code: invite(p1, "viewer"), DisplayName: "Ben", DeviceName: "Ben-PC"})
	if plain.PersonID != "" || plain.Handle != "ben" || plain.UID == one.UID {
		t.Fatalf("a join without a passport: %+v", plain)
	}
	// A person_id nobody proved is not stored for a newcomer.
	stranger := newPassport(t)
	claim, err := srv.Redeem(control.ServerRedeemRequest{Code: invite(p1, "viewer"), DisplayName: "Cy", PersonID: stranger.PersonID})
	if err != nil || claim.PersonID != "" {
		t.Fatalf("an unproven person_id of a newcomer is ignored: %v %+v", err, claim)
	}
	if n := countRows(t, srv, `SELECT COUNT(*) FROM users WHERE person_id = ?`, stranger.PersonID); n != 0 {
		t.Fatalf("an unproven person_id was stored")
	}
}

func TestOldDatabaseGetsPassportColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	// What a file of an older version looks like: no passport columns.
	for _, stmt := range []string{
		`DROP INDEX idx_users_person`,
		`ALTER TABLE users DROP COLUMN person_id`,
		`ALTER TABLE devices DROP COLUMN pubkey`,
		`INSERT INTO users (uid, handle, display_name, role, status, created_at) VALUES ('u-old', 'old', 'Old', 'admin', 'active', 1)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = db.Close()

	for round := 0; round < 2; round++ { // the migration runs at every start
		db, err = openDB(path)
		if err != nil {
			t.Fatalf("openDB of an old file (round %d): %v", round, err)
		}
		var person, pub string
		if err := db.QueryRow(`SELECT person_id FROM users WHERE uid = 'u-old'`).Scan(&person); err != nil || person != "" {
			t.Fatalf("users.person_id after migration: %v %q", err, person)
		}
		if _, err := db.Exec(`INSERT OR REPLACE INTO devices (device_id, uid, name, platform, app_version, created_at) VALUES ('d-old', 'u-old', 'n', 'p', 'v', 1)`); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT pubkey FROM devices WHERE device_id = 'd-old'`).Scan(&pub); err != nil || pub != "" {
			t.Fatalf("devices.pubkey after migration: %v %q", err, pub)
		}
		_ = db.Close()
	}

	db, err = openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Many users without a passport; one account per person.
	for _, stmt := range []string{
		`INSERT INTO users (uid, handle, display_name, role, status, created_at) VALUES ('u-a', 'a_a', 'A', 'member', 'active', 1)`,
		`UPDATE users SET person_id = 'p-aaaaaaaaaaaaaaaa' WHERE uid = 'u-a'`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := db.Exec(`UPDATE users SET person_id = 'p-aaaaaaaaaaaaaaaa' WHERE uid = 'u-old'`); err == nil {
		t.Fatalf("two accounts must not share a person_id")
	}
}

func TestLocalAdminJoinDoesNotTakeOverAMember(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	ann := redeem(t, srv, control.ServerRedeemRequest{Code: srv.BootstrapCode(), DisplayName: "Ann", Handle: "ann", DeviceName: "Ann-Mac"})
	member := redeem(t, srv, control.ServerRedeemRequest{Code: mustInvite(t, srv, InviteRequest{CreatedBy: ann.UID}), DisplayName: "Leo", Handle: "leo", DeviceName: "Leo-PC"})
	if member.Role != "member" || member.Handle != "leo" {
		t.Fatalf("member: %+v", member)
	}

	// The host's owner is called Leo too. A handle is no proof: the member
	// keeps their account and their role.
	host, err := srv.EnsureLocalAdminDevice("Leo", "leo", "d-host-1", "Host", control.AppVersion)
	if err != nil {
		t.Fatalf("EnsureLocalAdminDevice: %v", err)
	}
	if host.UID == member.UID || host.Role != "admin" || host.Handle != "leo2" {
		t.Fatalf("the host must get its own admin account: %+v (member %s)", host, member.UID)
	}
	if n := countRows(t, srv, `SELECT COUNT(*) FROM users WHERE uid = ? AND role = 'member'`, member.UID); n != 1 {
		t.Fatalf("the member was promoted")
	}
	var me control.ServerWhoAmI
	if st := call(t, nil, http.MethodGet, srv.LocalURL()+"/v2/auth/whoami", member.Token, nil, &me); st != 200 || me.Role != "member" {
		t.Fatalf("the member's token: %d %+v", st, me)
	}

	// The same device comes back to the same account.
	again, err := srv.EnsureLocalAdminDevice("Leo", "leo", "d-host-1", "Host", control.AppVersion)
	if err != nil || again.UID != host.UID || again.Token == host.Token {
		t.Fatalf("the same device: %v %+v", err, again)
	}

	// With a passport the account follows the person to a new device,
	// whatever handle is asked for.
	pp := newPassport(t)
	srv.SetLocalIdentity(pp.PersonID, pp.DevicePub)
	bound, err := srv.EnsureLocalAdminDevice("Leo", "leo", "d-host-1", "Host", control.AppVersion)
	if err != nil || bound.UID != host.UID || bound.PersonID != pp.PersonID {
		t.Fatalf("binding the passport: %v %+v", err, bound)
	}
	if n := countRows(t, srv, `SELECT COUNT(*) FROM devices WHERE device_id = 'd-host-1' AND pubkey = ?`, pp.DevicePub); n != 1 {
		t.Fatalf("the host's device key was not stored")
	}
	moved, err := srv.EnsureLocalAdminDevice("Leo", "somebody", "d-host-2", "Host 2", control.AppVersion)
	if err != nil || moved.UID != host.UID || moved.DeviceID != "d-host-2" {
		t.Fatalf("the person on a new device: %v %+v", err, moved)
	}

	// An admin is still found by handle (a host that lost its device ID),
	// unless that admin is another person.
	srv.SetLocalIdentity("", "")
	byHandle, err := srv.EnsureLocalAdminDevice("Ann", "ann", "d-ann-2", "Ann 2", control.AppVersion)
	if err != nil || byHandle.UID != ann.UID {
		t.Fatalf("an admin by handle: %v %+v", err, byHandle)
	}
	other := newPassport(t)
	srv.SetLocalIdentity(other.PersonID, other.DevicePub)
	fresh, err := srv.EnsureLocalAdminDevice("Leo", "leo2", "d-host-3", "Host 3", control.AppVersion)
	if err != nil || fresh.UID == host.UID || fresh.Handle != "leo22" || fresh.PersonID != other.PersonID {
		t.Fatalf("another person asking for a bound admin's handle gets a new account: %v %+v", err, fresh)
	}
	if n := countRows(t, srv, `SELECT COUNT(*) FROM users`); n != 4 {
		t.Fatalf("users = %d, want ann, leo, leo2, leo22", n)
	}
}

func TestLANOnlyHostSharesProjectsAndNothingElse(t *testing.T) {
	srv, err := New(Options{
		DataDir: t.TempDir(), Listen: "127.0.0.1:0", Name: "LAN", FakeAgent: true,
		LANOnly: true, ServerShell: true, Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	base := srv.LocalURL()
	host, err := srv.EnsureLocalAdminDevice("Leo", "leo", "d-host", "Host", control.AppVersion)
	if err != nil {
		t.Fatal(err)
	}
	pa, pb := mustProject(t, srv, host, "Alpha"), mustProject(t, srv, host, "Beta")
	mia := redeem(t, srv, control.ServerRedeemRequest{Code: mustInvite(t, srv, InviteRequest{ProjectID: pa, CreatedBy: host.UID}), DisplayName: "Mia"})
	var joined control.ServerRedeemResponse
	if st := call(t, nil, http.MethodPost, base+"/v2/auth/redeem", mia.Token, control.ServerRedeemRequest{Code: mustInvite(t, srv, InviteRequest{ProjectID: pb, CreatedBy: host.UID})}, &joined); st != 200 || joined.UID != mia.UID {
		t.Fatalf("second project: %d %+v", st, joined)
	}

	var info control.ServerInfo
	if st := call(t, nil, http.MethodGet, base+"/v2/info", "", nil, &info); st != 200 || !info.LANOnly {
		t.Fatalf("info of a LAN host: %d %+v", st, info)
	}
	if st := srv.StatusSnapshot(); !st.LANOnly || st.ServerShell || len(st.AllowedProjects) != 0 {
		t.Fatalf("status of a LAN host: %+v", st)
	}
	// No workspace, thread or environment for a guest, with or without a token.
	for _, path := range []string{"/v1/health", "/v1/sessions", "/v2/threads", "/v2/threads/x", "/v2/envs"} {
		for _, token := range []string{mia.Token, host.Token, ""} {
			if st := call(t, nil, http.MethodGet, base+path, token, nil, nil); st != http.StatusNotFound {
				t.Fatalf("GET %s on a LAN host = %d, want 404", path, st)
			}
		}
	}
	if st := call(t, nil, http.MethodGet, base+"/v2/projects/"+pa+"/automations", host.Token, nil, nil); st != http.StatusNotFound {
		t.Fatalf("automations on a LAN host = %d, want 404", st)
	}
	if n := len(srv.tenants.loaded()); n != 0 {
		t.Fatalf("a LAN host loaded %d tenant(s)", n)
	}

	list := func(token string) []string {
		t.Helper()
		var out struct {
			Projects []project.Info `json:"projects"`
		}
		if st := call(t, nil, http.MethodGet, base+"/v2/projects", token, nil, &out); st != 200 {
			t.Fatalf("GET /v2/projects = %d", st)
		}
		ids := []string{}
		for _, p := range out.Projects {
			ids = append(ids, p.ID)
		}
		return ids
	}
	if got := list(mia.Token); len(got) != 2 {
		t.Fatalf("without a limit Mia sees both projects: %v", got)
	}

	// ---- The claim board and the memory log, without a workspace ----
	claims := base + "/v2/projects/" + pa + "/claims"
	var claimed project.ClaimResult
	if st := call(t, nil, http.MethodPost, claims, mia.Token, project.WorkClaimRequest{WorkItemInput: project.WorkItemInput{Title: "Write the intro"}, ThreadID: "th-1"}, &claimed); st != 200 {
		t.Fatalf("POST claims = %d", st)
	}
	if claimed.Conflict || claimed.Item.ID == "" || claimed.Item.ClaimedBy != "@mia" || claimed.Item.Status != project.WorkClaimed {
		t.Fatalf("claim: %+v", claimed)
	}
	var clash project.ClaimResult
	if st := call(t, nil, http.MethodPost, claims, host.Token, project.WorkClaimRequest{WorkItemInput: project.WorkItemInput{ID: claimed.Item.ID}}, &clash); st != 200 || !clash.Conflict || clash.Holder != "@mia" {
		t.Fatalf("a held item answers 200 with the holder: %d %+v", st, clash)
	}
	var board project.WorkItemsResponse
	if st := call(t, nil, http.MethodGet, claims, host.Token, nil, &board); st != 200 || len(board.Items) != 1 || board.Items[0].ID != claimed.Item.ID {
		t.Fatalf("GET claims: %d %+v", st, board)
	}
	var released project.WorkItem
	if st := call(t, nil, http.MethodPost, claims+"/"+claimed.Item.ID+"/release", mia.Token, project.WorkReleaseRequest{ThreadID: "th-1", NextStatus: "done"}, &released); st != 200 || released.Status != "done" {
		t.Fatalf("release: %d %+v", st, released)
	}
	if st := call(t, nil, http.MethodDelete, claims, mia.Token, nil, nil); st != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE claims = %d, want 405", st)
	}
	if st := call(t, nil, http.MethodGet, claims+"/x/y/z", mia.Token, nil, nil); st != http.StatusNotFound {
		t.Fatalf("an unknown claims route = %d, want 404", st)
	}

	memURL := base + "/v2/projects/" + pa + "/memory"
	var entry project.MemoryEntry
	if st := call(t, nil, http.MethodPost, memURL, mia.Token, project.MemoryEntryInput{Text: "The client prefers short sentences."}, &entry); st != 200 || entry.Seq == 0 || entry.Author != "@mia" {
		t.Fatalf("POST memory: %d %+v", st, entry)
	}
	var log project.MemoryLogResponse
	if st := call(t, nil, http.MethodGet, memURL, host.Token, nil, &log); st != 200 || len(log.Entries) != 1 || log.Entries[0].Text != entry.Text {
		t.Fatalf("GET memory: %d %+v", st, log)
	}
	if st := call(t, nil, http.MethodGet, memURL+"?after="+"999", host.Token, nil, &log); st != 200 || len(log.Entries) != 0 {
		t.Fatalf("GET memory after the end: %d %+v", st, log)
	}
	if st := call(t, nil, http.MethodGet, memURL+"?after=abc", host.Token, nil, nil); st != http.StatusBadRequest {
		t.Fatalf("GET memory with a bad cursor = %d, want 400", st)
	}
	// Somebody who is no member of the project gets nothing.
	ben := redeem(t, srv, control.ServerRedeemRequest{Code: mustInvite(t, srv, InviteRequest{CreatedBy: host.UID}), DisplayName: "Ben"})
	for _, u := range []string{claims, memURL} {
		if st := call(t, nil, http.MethodGet, u, ben.Token, nil, nil); st != http.StatusForbidden && st != http.StatusNotFound {
			t.Fatalf("GET %s by a non-member = %d", u, st)
		}
		if st := call(t, nil, http.MethodGet, u, "", nil, nil); st != http.StatusUnauthorized {
			t.Fatalf("GET %s without a token = %d", u, st)
		}
	}

	// ---- Limited to chosen projects ----
	srv.SetAllowedProjects([]string{pa})
	if got := list(mia.Token); len(got) != 1 || got[0] != pa {
		t.Fatalf("a limited host lists only what it shares: %v", got)
	}
	if st := call(t, nil, http.MethodGet, base+"/v2/projects/"+pb, mia.Token, nil, nil); st != http.StatusNotFound {
		t.Fatalf("a project outside the list = %d, want 404", st)
	}
	if st := call(t, nil, http.MethodGet, base+"/v2/projects/"+pb+"/claims", host.Token, nil, nil); st != http.StatusNotFound {
		t.Fatalf("the claims of a project outside the list = %d, want 404", st)
	}
	if st := call(t, nil, http.MethodGet, base+"/v2/projects/"+pa, mia.Token, nil, nil); st != 200 {
		t.Fatalf("a shared project = %d", st)
	}
	if _, err := srv.CreateInvite(InviteRequest{ProjectID: pb, CreatedBy: host.UID}); err == nil {
		t.Fatalf("an invite to a project outside the list must be refused")
	}
	if st := call(t, nil, http.MethodPost, base+"/v2/projects", mia.Token, project.CreateInput{Title: "Mine"}, nil); st != http.StatusForbidden {
		t.Fatalf("a member publishing on a limited host = %d, want 403", st)
	}
	var made project.Info
	if st := call(t, nil, http.MethodPost, base+"/v2/projects", host.Token, project.CreateInput{Title: "Gamma"}, &made); st != 200 || made.ID == "" {
		t.Fatalf("the owner publishing on a limited host = %d", st)
	}
	if got := srv.AllowedProjects(); len(got) != 2 || !srv.projectAllowed(made.ID) {
		t.Fatalf("what the owner publishes joins the list: %v", got)
	}
	srv.SetAllowedProjects(nil)
	if got := list(mia.Token); len(got) != 2 {
		t.Fatalf("lifting the limit shows Mia's projects again: %v", got)
	}
}

func TestHostStartsALANHost(t *testing.T) {
	h := NewHost(Options{FakeAgent: true, Logf: func(string, ...any) {}})
	t.Cleanup(func() { _, _ = h.HostStop() })
	if _, err := h.HostAllowProjects([]string{"t-aaaaaaaaaa"}); err == nil {
		t.Fatalf("HostAllowProjects needs a running server")
	}
	pp := newPassport(t)
	h.SetLocalIdentity(pp.PersonID, pp.DevicePub)

	shell := true
	req := control.HostServerStartRequest{
		Listen: "127.0.0.1:0", DataDir: t.TempDir(), Name: "LAN",
		ServerShell: &shell, LANOnly: true, AllowedProjects: []string{"t-aaaaaaaaaa"},
	}
	st, err := h.HostStart(req)
	if err != nil {
		t.Fatalf("HostStart: %v", err)
	}
	if !st.Running || !st.LANOnly || st.ServerShell || st.TLSFingerprint == "" || len(st.AllowedProjects) != 1 || st.AllowedProjects[0] != "t-aaaaaaaaaa" {
		t.Fatalf("status of a LAN host: %+v", st)
	}
	// Starting again with the same settings changes what it shares.
	req.AllowedProjects = []string{"t-bbbbbbbbbb", "t-aaaaaaaaaa"}
	if st, err = h.HostStart(req); err != nil || len(st.AllowedProjects) != 2 || st.AllowedProjects[0] != "t-aaaaaaaaaa" {
		t.Fatalf("HostStart again: %v %+v", err, st)
	}
	req.AllowedProjects = nil
	if st, err = h.HostStart(req); err != nil || len(st.AllowedProjects) != 2 {
		t.Fatalf("a start request that names no project leaves the list: %v %+v", err, st)
	}
	if st, err = h.HostAllowProjects(nil); err != nil || len(st.AllowedProjects) != 0 {
		t.Fatalf("HostAllowProjects(nil): %v %+v", err, st)
	}
	// A team server is another thing: stop this one first.
	req.LANOnly = false
	if _, err := h.HostStart(req); err == nil {
		t.Fatalf("switching a running LAN host to a team server must be refused")
	}

	// The passport given to the host reaches the admin account.
	res, err := h.HostJoinLocal("Leo", "leo", "d-host", "Host", control.AppVersion)
	if err != nil || res.PersonID != pp.PersonID || res.Role != "admin" || res.TLSFingerprint != st.TLSFingerprint {
		t.Fatalf("HostJoinLocal: %v %+v", err, res)
	}
}
