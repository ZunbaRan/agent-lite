package serve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/control"
)

var bootstrapCodeRE = regexp.MustCompile(`^AL-[A-HJ-NP-Z2-9]{4}-[A-HJ-NP-Z2-9]{4}-[A-HJ-NP-Z2-9]{4}$`)

func newTestServer(t *testing.T, dataDir string) *Server {
	t.Helper()
	srv, err := New(Options{
		DataDir:   dataDir,
		Listen:    "127.0.0.1:0",
		Name:      "Test Team",
		FakeAgent: true,
		Logf:      func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return srv
}

func clientFor(t *testing.T, srv *Server, token string) *control.Client {
	t.Helper()
	cli, err := control.NewHTTPClientWithToken(srv.LocalURL(), token)
	if err != nil {
		t.Fatalf("NewHTTPClientWithToken: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

// apiErr returns err as a control.APIError, failing the test when it is not one.
func apiErr(t *testing.T, err error) *control.APIError {
	t.Helper()
	var ae *control.APIError
	if !errors.As(err, &ae) {
		t.Fatalf("expected an API error, got %v", err)
	}
	return ae
}

func redeem(t *testing.T, srv *Server, req control.ServerRedeemRequest) control.ServerRedeemResponse {
	t.Helper()
	var res control.ServerRedeemResponse
	if _, err := clientFor(t, srv, "").Do(context.Background(), http.MethodPost, "/v2/auth/redeem", req, &res); err != nil {
		t.Fatalf("redeem %q: %v", req.DisplayName, err)
	}
	return res
}

func TestServeEndToEnd(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	srv := newTestServer(t, dataDir)

	// ---- Storage and first boot ----
	for _, name := range []string{"server.json", "server.db"} {
		if _, err := os.Stat(filepath.Join(dataDir, name)); err != nil {
			t.Fatalf("%s missing: %v", name, err)
		}
	}
	meta := srv.Meta()
	if len(meta.ServerID) != 26 || meta.Name != "Test Team" || meta.SchemaVersion != SchemaVersion || meta.CreatedAt.IsZero() {
		t.Fatalf("unexpected server.json: %+v", meta)
	}
	bootstrap := srv.BootstrapCode()
	if !bootstrapCodeRE.MatchString(bootstrap) {
		t.Fatalf("bootstrap code %q does not look like AL-XXXX-XXXX-XXXX", bootstrap)
	}
	if !srv.Running() || srv.Addr() == "" || !strings.HasPrefix(srv.LocalURL(), "http://127.0.0.1:") {
		t.Fatalf("server not listening: addr=%q url=%q", srv.Addr(), srv.LocalURL())
	}
	if urls := srv.LANURLs(); len(urls) != 0 {
		t.Fatalf("a loopback listener has no LAN URL, got %v", urls)
	}

	anon := clientFor(t, srv, "")
	var info control.ServerInfo
	if _, err := anon.Do(ctx, http.MethodGet, "/v2/info", nil, &info); err != nil {
		t.Fatalf("GET /v2/info: %v", err)
	}
	if !info.NeedsBootstrap || info.ServerID != meta.ServerID || info.Name != "Test Team" {
		t.Fatalf("unexpected info: %+v", info)
	}

	// ---- Web console ----
	resp, err := http.Get(srv.LocalURL() + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("GET / = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(page), "<title>Agent Lite Team Server</title>") || !strings.Contains(string(page), `src="/assets/app.js"`) {
		t.Fatalf("GET / did not serve the console page")
	}
	if strings.Contains(string(page), "http://") || strings.Contains(string(page), "https://") {
		t.Fatalf("the console page must not reference anything outside the server")
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("missing content security policy: %q", csp)
	}
	for path, ctype := range map[string]string{"/assets/app.js": "text/javascript", "/assets/app.css": "text/css"} {
		r, err := http.Get(srv.LocalURL() + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK || !strings.HasPrefix(r.Header.Get("Content-Type"), ctype) || len(body) == 0 {
			t.Fatalf("GET %s = %d %q (%d bytes)", path, r.StatusCode, r.Header.Get("Content-Type"), len(body))
		}
	}

	// ---- No token, no tenant ----
	_, err = anon.Do(ctx, http.MethodGet, "/v1/status", nil, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusUnauthorized || ae.Code != control.CodeUnauthorized {
		t.Fatalf("unauthenticated /v1/status = %+v, want 401 unauthorized", ae)
	}
	_, err = clientFor(t, srv, "not-a-token").Do(ctx, http.MethodGet, "/v2/auth/whoami", nil, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusUnauthorized {
		t.Fatalf("bad token = %+v, want 401", ae)
	}

	// ---- Bootstrap: the first user is the admin ----
	admin := redeem(t, srv, control.ServerRedeemRequest{
		Code: strings.ToLower(bootstrap), DisplayName: "Ada Admin", Handle: "ada",
		DeviceID: "d-test-ada", DeviceName: "Ada-MBP", Platform: "darwin", AppVersion: control.AppVersion,
	})
	if admin.Role != "admin" || admin.Handle != "ada" || admin.DisplayName != "Ada Admin" || admin.DeviceID != "d-test-ada" ||
		!strings.HasPrefix(admin.UID, "u-") || len(admin.UID) != 12 || len(admin.Token) != 43 ||
		admin.ServerID != meta.ServerID || admin.ServerName != "Test Team" {
		t.Fatalf("unexpected bootstrap redeem: %+v", admin)
	}
	if srv.BootstrapCode() != "" {
		t.Fatalf("the bootstrap code must be single use")
	}
	_, err = anon.Do(ctx, http.MethodPost, "/v2/auth/redeem", control.ServerRedeemRequest{Code: bootstrap, DisplayName: "Mallory"}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusGone || ae.Code != control.CodeGone {
		t.Fatalf("second bootstrap redeem = %+v, want 410 gone", ae)
	}
	adminCli := clientFor(t, srv, admin.Token)

	// ---- Admin invites two teammates ----
	newInvite := func() control.ServerInvite {
		t.Helper()
		var inv control.ServerInvite
		if _, err := adminCli.Do(ctx, http.MethodPost, "/v2/auth/invites", control.ServerInviteRequest{Role: "member", TTL: "72h"}, &inv); err != nil {
			t.Fatalf("create invite: %v", err)
		}
		if !bootstrapCodeRE.MatchString(inv.Code) || inv.Kind != "user" || inv.Role != "member" || inv.MaxUses != 1 ||
			!strings.Contains(inv.JoinCommand, inv.Code) || len(inv.ID) != 16 {
			t.Fatalf("unexpected invite: %+v", inv)
		}
		return inv
	}
	invBob, invCy := newInvite(), newInvite()
	bob := redeem(t, srv, control.ServerRedeemRequest{Code: invBob.Code, DisplayName: "Bob Builder", DeviceID: "d-test-bob", DeviceName: "Bob-PC", Platform: "windows"})
	cy := redeem(t, srv, control.ServerRedeemRequest{Code: invCy.Code, DisplayName: "Cy", Handle: "@Cy_01", DeviceID: "d-test-cy", DeviceName: "Cy-Linux", Platform: "linux"})
	if bob.Role != "member" || bob.Handle != "bob_builder" || cy.Role != "member" || cy.Handle != "cy_01" {
		t.Fatalf("unexpected teammates: bob=%+v cy=%+v", bob, cy)
	}
	_, err = anon.Do(ctx, http.MethodPost, "/v2/auth/redeem", control.ServerRedeemRequest{Code: invBob.Code, DisplayName: "Eve"}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusGone {
		t.Fatalf("a used invite must be gone, got %+v", ae)
	}
	bobCli, cyCli := clientFor(t, srv, bob.Token), clientFor(t, srv, cy.Token)

	// A member cannot mint invites.
	_, err = bobCli.Do(ctx, http.MethodPost, "/v2/auth/invites", control.ServerInviteRequest{}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusForbidden || ae.Code != control.CodeForbidden {
		t.Fatalf("member invite = %+v, want 403 forbidden", ae)
	}
	var who control.ServerWhoAmI
	if _, err := bobCli.Do(ctx, http.MethodGet, "/v2/auth/whoami", nil, &who); err != nil {
		t.Fatalf("whoami: %v", err)
	}
	if who.UID != bob.UID || who.Handle != "bob_builder" || who.DeviceID != "d-test-bob" || who.ServerID != meta.ServerID {
		t.Fatalf("unexpected whoami: %+v", who)
	}

	// ---- Three users at once, each in their own tenant ----
	type member struct {
		name string
		uid  string
		cli  *control.Client
	}
	members := []member{{"ada", admin.UID, adminCli}, {"bob", bob.UID, bobCli}, {"cy", cy.UID, cyCli}}
	const perUser = 5
	var wg sync.WaitGroup
	for _, m := range members {
		wg.Add(1)
		go func(m member) {
			defer wg.Done()
			for i := 0; i < perUser; i++ {
				var td apps.Todo
				if _, err := m.cli.Do(ctx, http.MethodPost, "/v1/apps/todos", control.CreateTodoRequest{Title: fmt.Sprintf("%s-todo-%d", m.name, i)}, &td); err != nil {
					t.Errorf("%s: create todo: %v", m.name, err)
					return
				}
				var st control.StatusResponse
				env, err := m.cli.Do(ctx, http.MethodGet, "/v1/status", nil, &st)
				if err != nil {
					t.Errorf("%s: status: %v", m.name, err)
					return
				}
				if env.Transport != control.TransportServer || st.DataDir != srv.TenantDir(m.uid) || st.Version != control.AppVersion {
					t.Errorf("%s: status from the wrong tenant: transport=%q data_dir=%q", m.name, env.Transport, st.DataDir)
					return
				}
			}
		}(m)
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
	checkTodos := func(m member) {
		t.Helper()
		var todos []apps.Todo
		if _, err := m.cli.Do(ctx, http.MethodGet, "/v1/apps/todos?filter=all", nil, &todos); err != nil {
			t.Fatalf("%s: list todos: %v", m.name, err)
		}
		if len(todos) != perUser {
			t.Fatalf("%s sees %d todos, want %d: %+v", m.name, len(todos), perUser, todos)
		}
		for _, td := range todos {
			if !strings.HasPrefix(td.Title, m.name+"-todo-") {
				t.Fatalf("cross-tenant bleed: %s sees %q", m.name, td.Title)
			}
		}
	}
	for _, m := range members {
		checkTodos(m)
		if fi, err := os.Stat(filepath.Join(dataDir, "users", m.uid, "workspace")); err != nil || !fi.IsDir() {
			t.Fatalf("%s: tenant workspace missing: %v", m.name, err)
		}
	}
	if got := srv.LoadedTenants(); len(got) != 3 {
		t.Fatalf("expected 3 loaded tenants, got %v", got)
	}

	// A tenant is confined to its own directory and is not a device.
	_, err = bobCli.Do(ctx, http.MethodPost, "/v1/sessions/new", control.NewSessionRequest{Title: "escape", WorkDir: os.TempDir()}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusForbidden {
		t.Fatalf("a session outside the tenant must be refused, got %+v", ae)
	}
	var sess control.SessionSummary
	inside := filepath.Join(srv.TenantDir(bob.UID), "workspace", "scratch")
	if _, err := bobCli.Do(ctx, http.MethodPost, "/v1/sessions/new", control.NewSessionRequest{Title: "inside", WorkDir: inside}, &sess); err != nil || sess.ID == "" {
		t.Fatalf("a session inside the tenant must work: %v (%+v)", err, sess)
	}
	_, err = bobCli.Do(ctx, http.MethodGet, "/v1/server/status", nil, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusNotFound {
		t.Fatalf("/v1/server/* must not be served for a tenant, got %+v", ae)
	}

	// ---- Directory and devices ----
	var users []control.ServerUser
	if _, err := cyCli.Do(ctx, http.MethodGet, "/v2/users", nil, &users); err != nil {
		t.Fatalf("GET /v2/users: %v", err)
	}
	if len(users) != 3 {
		t.Fatalf("expected 3 users, got %+v", users)
	}
	for _, u := range users {
		if !u.Online || u.Status != "active" {
			t.Fatalf("user should be online and active: %+v", u)
		}
	}
	// Each list is decoded into a fresh slice: encoding/json reuses the
	// elements of an existing one without clearing omitted fields.
	var allDevices []control.ServerDevice
	if _, err := adminCli.Do(ctx, http.MethodGet, "/v2/devices?all=1", nil, &allDevices); err != nil || len(allDevices) != 3 {
		t.Fatalf("admin devices: %v %+v", err, allDevices)
	}
	var bobDevices []control.ServerDevice
	if _, err := bobCli.Do(ctx, http.MethodGet, "/v2/devices?all=1", nil, &bobDevices); err != nil {
		t.Fatalf("bob devices: %v", err)
	}
	if len(bobDevices) != 1 || bobDevices[0].DeviceID != "d-test-bob" || !bobDevices[0].Current || bobDevices[0].Revoked || bobDevices[0].Platform != "windows" {
		t.Fatalf("a member sees only their own devices: %+v", bobDevices)
	}

	// ---- Revocation takes effect on the next request ----
	_, err = bobCli.Do(ctx, http.MethodDelete, "/v2/auth/devices/d-test-cy", nil, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusForbidden {
		t.Fatalf("a member must not revoke someone else's device, got %+v", ae)
	}
	var del control.DeleteResponse
	if _, err := adminCli.Do(ctx, http.MethodDelete, "/v2/auth/devices/d-test-bob", nil, &del); err != nil || !del.Deleted {
		t.Fatalf("admin revoke: %v %+v", err, del)
	}
	for _, path := range []string{"/v1/status", "/v1/apps/todos", "/v2/auth/whoami"} {
		_, err = bobCli.Do(ctx, http.MethodGet, path, nil, nil)
		if ae := apiErr(t, err); ae.Status != http.StatusUnauthorized || ae.Code != control.CodeUnauthorized {
			t.Fatalf("revoked token on %s = %+v, want 401", path, ae)
		}
	}
	checkTodos(members[2]) // cy is unaffected
	var afterRevoke []control.ServerDevice
	if _, err := adminCli.Do(ctx, http.MethodGet, "/v2/devices?all=1", nil, &afterRevoke); err != nil || len(afterRevoke) != 3 {
		t.Fatalf("admin devices: %v %+v", err, afterRevoke)
	}
	for _, d := range afterRevoke {
		if d.Revoked != (d.DeviceID == "d-test-bob") {
			t.Fatalf("unexpected revoked flag: %+v", d)
		}
	}

	// ---- Idle tenants unload; the next request reloads from disk ----
	if n := srv.UnloadIdleTenants(); n != 0 {
		t.Fatalf("no tenant is idle yet, unloaded %d", n)
	}
	srv.setClock(func() time.Time { return time.Now().Add(DefaultIdleUnload + time.Minute) })
	if n := srv.UnloadIdleTenants(); n != 3 {
		t.Fatalf("expected 3 idle tenants unloaded, got %d (still loaded: %v)", n, srv.LoadedTenants())
	}
	if got := srv.LoadedTenants(); len(got) != 0 {
		t.Fatalf("tenants still loaded: %v", got)
	}
	checkTodos(members[2])
	checkTodos(members[0])
	if got := srv.LoadedTenants(); len(got) != 2 {
		t.Fatalf("expected ada and cy reloaded, got %v", got)
	}
	st := srv.StatusSnapshot()
	if !st.Running || st.Users != 3 || st.Devices != 2 || st.LoadedTenants != 2 || st.BootstrapCode != "" || st.ServerID != meta.ServerID {
		t.Fatalf("unexpected status snapshot: %+v", st)
	}

	// ---- Stop; a user's directory is a standalone data directory ----
	if err := srv.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if srv.Running() || len(srv.LoadedTenants()) != 0 {
		t.Fatalf("server still running after Stop")
	}
	if err := srv.Stop(); err != nil {
		t.Fatalf("second Stop must be a no-op: %v", err)
	}
	if err := srv.Start(); err == nil {
		t.Fatalf("a stopped server must not start again")
	}
	h, err := control.NewHeadless(control.HeadlessOptions{DataDir: srv.TenantDir(cy.UID), Isolated: true, FakeAgent: true})
	if err != nil {
		t.Fatalf("open the tenant directory standalone: %v", err)
	}
	todos, err := h.ListTodos(ctx, "all")
	if err != nil || len(todos) != perUser {
		t.Fatalf("standalone todos: %v %+v", err, todos)
	}
	for _, td := range todos {
		if !strings.HasPrefix(td.Title, "cy-todo-") {
			t.Fatalf("unexpected todo in cy's directory: %q", td.Title)
		}
	}
	standalone, err := h.Status(ctx)
	if err != nil || standalone.DataDir != srv.TenantDir(cy.UID) || standalone.WorkspaceDir != filepath.Join(srv.TenantDir(cy.UID), "workspace") {
		t.Fatalf("standalone status: %v %+v", err, standalone)
	}
	if _, err := h.CreateTodo(ctx, control.CreateTodoRequest{Title: "cy-todo-offline"}); err != nil {
		t.Fatalf("standalone write: %v", err)
	}
	_ = h.Close()

	// ---- Restart on the same directory keeps identity and users ----
	again := newTestServer(t, dataDir)
	if again.Meta().ServerID != meta.ServerID {
		t.Fatalf("server id changed across restarts")
	}
	if code := again.BootstrapCode(); code != "" {
		t.Fatalf("a server with users must not print a bootstrap code, got %q", code)
	}
	var todosAfter []apps.Todo
	if _, err := clientFor(t, again, cy.Token).Do(ctx, http.MethodGet, "/v1/apps/todos?filter=all", nil, &todosAfter); err != nil {
		t.Fatalf("cy's token must survive a restart: %v", err)
	}
	if len(todosAfter) != perUser+1 {
		t.Fatalf("expected %d todos after restart, got %d", perUser+1, len(todosAfter))
	}
	_, err = clientFor(t, again, bob.Token).Do(ctx, http.MethodGet, "/v1/status", nil, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusUnauthorized {
		t.Fatalf("a revoked token must stay revoked across restarts, got %+v", ae)
	}
}

func TestInvitesDevicesAndAdminRules(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t, t.TempDir())
	admin := redeem(t, srv, control.ServerRedeemRequest{Code: srv.BootstrapCode(), DisplayName: "Ada", DeviceID: "d-ada-1"})
	adminCli := clientFor(t, srv, admin.Token)
	anon := clientFor(t, srv, "")

	// Handles: explicit ones are validated and unique, derived ones get a suffix.
	inv, err := srv.CreateInvite(InviteRequest{MaxUses: 3, CreatedBy: admin.UID})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	_, err = anon.Do(ctx, http.MethodPost, "/v2/auth/redeem", control.ServerRedeemRequest{Code: inv.Code, DisplayName: "X", Handle: "Not Valid!"}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusBadRequest {
		t.Fatalf("invalid handle = %+v, want 400", ae)
	}
	_, err = anon.Do(ctx, http.MethodPost, "/v2/auth/redeem", control.ServerRedeemRequest{Code: inv.Code, DisplayName: "X", Handle: "ada"}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusBadRequest || !strings.Contains(ae.Message, "taken") {
		t.Fatalf("taken handle = %+v, want 400", ae)
	}
	second := redeem(t, srv, control.ServerRedeemRequest{Code: inv.Code, DisplayName: "Ada"})
	third := redeem(t, srv, control.ServerRedeemRequest{Code: inv.Code, DisplayName: "张伟"})
	if second.Handle != "ada2" || third.Handle != "zhangwei" || third.DisplayName != "张伟" || !strings.HasPrefix(third.DeviceID, "d-") {
		t.Fatalf("derived handles: %+v %+v", second, third)
	}
	// A refused redeem does not use the code up: two failures, two successes, one left.
	fourth := redeem(t, srv, control.ServerRedeemRequest{Code: inv.Code, DisplayName: "Dee"})
	if fourth.Handle != "dee" {
		t.Fatalf("third use of a 3-use invite: %+v", fourth)
	}
	_, err = anon.Do(ctx, http.MethodPost, "/v2/auth/redeem", control.ServerRedeemRequest{Code: inv.Code, DisplayName: "Late"}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusGone {
		t.Fatalf("exhausted invite = %+v, want 410", ae)
	}

	// Another device for the same user.
	var devInv control.ServerInvite
	if _, err := adminCli.Do(ctx, http.MethodPost, "/v2/auth/device-invites", nil, &devInv); err != nil || devInv.Kind != "device" || devInv.UID != admin.UID {
		t.Fatalf("device invite: %v %+v", err, devInv)
	}
	laptop := redeem(t, srv, control.ServerRedeemRequest{Code: devInv.Code, DisplayName: "ignored", Handle: "ignored", DeviceID: "d-ada-2", DeviceName: "Laptop"})
	if laptop.UID != admin.UID || laptop.Handle != admin.Handle || laptop.Role != "admin" || laptop.DeviceID != "d-ada-2" || laptop.Token == admin.Token {
		t.Fatalf("device invite must add a device to the same user: %+v", laptop)
	}
	// A device that belongs to someone else cannot be claimed.
	inv2, _ := srv.CreateInvite(InviteRequest{})
	_, err = anon.Do(ctx, http.MethodPost, "/v2/auth/redeem", control.ServerRedeemRequest{Code: inv2.Code, DisplayName: "Thief", DeviceID: "d-ada-1"}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusBadRequest {
		t.Fatalf("claiming another user's device = %+v, want 400", ae)
	}

	// Invite list, withdrawal and expiry.
	var invites []control.ServerInvite
	if _, err := adminCli.Do(ctx, http.MethodGet, "/v2/auth/invites", nil, &invites); err != nil {
		t.Fatalf("list invites: %v", err)
	}
	found := false
	for _, i := range invites {
		if i.Code != "" {
			t.Fatalf("a listed invite must not carry its code: %+v", i)
		}
		found = found || i.ID == inv2.ID
	}
	if !found {
		t.Fatalf("invite %s not listed: %+v", inv2.ID, invites)
	}
	if _, err := adminCli.Do(ctx, http.MethodDelete, "/v2/auth/invites/"+inv2.ID, nil, nil); err != nil {
		t.Fatalf("delete invite: %v", err)
	}
	_, err = anon.Do(ctx, http.MethodPost, "/v2/auth/redeem", control.ServerRedeemRequest{Code: inv2.Code, DisplayName: "Late"}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusNotFound {
		t.Fatalf("withdrawn invite = %+v, want 404", ae)
	}
	short, err := srv.CreateInvite(InviteRequest{TTL: time.Hour})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	srv.setClock(func() time.Time { return time.Now().Add(2 * time.Hour) })
	_, err = anon.Do(ctx, http.MethodPost, "/v2/auth/redeem", control.ServerRedeemRequest{Code: short.Code, DisplayName: "Late"}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusGone {
		t.Fatalf("expired invite = %+v, want 410", ae)
	}
	srv.setClock(time.Now)

	// Users: rename self, admin-only fields, last admin, disable.
	memberCli := clientFor(t, srv, fourth.Token)
	newName := "Dee Dee"
	var patched control.ServerUser
	if _, err := memberCli.Do(ctx, http.MethodPatch, "/v2/users/me", control.ServerUserPatch{DisplayName: &newName}, &patched); err != nil || patched.DisplayName != "Dee Dee" || patched.Handle != "dee" {
		t.Fatalf("rename self: %v %+v", err, patched)
	}
	adminRole := "admin"
	_, err = memberCli.Do(ctx, http.MethodPatch, "/v2/users/"+fourth.UID, control.ServerUserPatch{Role: &adminRole}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusForbidden {
		t.Fatalf("self-promotion = %+v, want 403", ae)
	}
	memberRole, disabled := "member", "disabled"
	_, err = adminCli.Do(ctx, http.MethodPatch, "/v2/users/"+admin.UID, control.ServerUserPatch{Role: &memberRole}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusBadRequest {
		t.Fatalf("demoting the last admin = %+v, want 400", ae)
	}
	if _, err := memberCli.Do(ctx, http.MethodGet, "/v1/status", nil, nil); err != nil {
		t.Fatalf("member status: %v", err)
	}
	if _, err := adminCli.Do(ctx, http.MethodPatch, "/v2/users/"+fourth.UID, control.ServerUserPatch{Status: &disabled}, &patched); err != nil || patched.Status != "disabled" {
		t.Fatalf("disable: %v %+v", err, patched)
	}
	_, err = memberCli.Do(ctx, http.MethodGet, "/v1/status", nil, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusUnauthorized {
		t.Fatalf("disabled user = %+v, want 401", ae)
	}
	for _, uid := range srv.LoadedTenants() {
		if uid == fourth.UID {
			t.Fatalf("a disabled user's tenant must be unloaded")
		}
	}

	// Wrong codes are throttled per client address. Start from a clean
	// slate: the refusals above already counted.
	srv.mu.Lock()
	srv.redeemFails = map[string][]time.Time{}
	srv.mu.Unlock()
	for i := 0; i < redeemFailureLimit; i++ {
		_, err = anon.Do(ctx, http.MethodPost, "/v2/auth/redeem", control.ServerRedeemRequest{Code: fmt.Sprintf("AL-AAAA-AAAA-AA%02d", i)}, nil)
		if ae := apiErr(t, err); ae.Status != http.StatusNotFound {
			t.Fatalf("wrong code %d = %+v, want 404", i, ae)
		}
	}
	_, err = anon.Do(ctx, http.MethodPost, "/v2/auth/redeem", control.ServerRedeemRequest{Code: "AL-AAAA-AAAA-AAAA"}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusTooManyRequests {
		t.Fatalf("after %d wrong codes = %+v, want 429", redeemFailureLimit, ae)
	}
}

// TestHostAndLocalAdmin covers the embeddable path the desktop app uses: a
// Host starts the server in process and the hosting device joins as admin
// without typing a bootstrap code.
func TestHostAndLocalAdmin(t *testing.T) {
	ctx := context.Background()
	host := NewHost(Options{FakeAgent: true, Logf: func(string, ...any) {}})
	t.Cleanup(func() { _, _ = host.HostStop() })

	deviceDir, serverDir := t.TempDir(), t.TempDir()
	dev := control.NewTeamDevice(deviceDir, host)

	st, err := dev.HostServerStatus(ctx)
	if err != nil || !st.Supported || st.Running || st.Listen != control.DefaultServerListen || st.DataDir != filepath.Join(deviceDir, "team-server") {
		t.Fatalf("initial host status: %v %+v", err, st)
	}
	if conn, _ := dev.ServerStatus(ctx); conn.Connected {
		t.Fatalf("a fresh device is not connected: %+v", conn)
	}
	if _, err := dev.ServerListUsers(ctx); err == nil {
		t.Fatalf("listing users with no server must fail")
	}

	st, err = dev.HostServerStart(ctx, control.HostServerStartRequest{
		Listen: "127.0.0.1:0", DataDir: serverDir, Name: "Studio", JoinAsAdmin: true, DisplayName: "Leo", Handle: "leo",
	})
	if err != nil {
		t.Fatalf("HostServerStart: %v", err)
	}
	if !st.Running || !st.Enabled || st.Name != "Studio" || st.Users != 1 || st.BootstrapCode != "" || st.LocalURL == "" {
		t.Fatalf("unexpected host status: %+v", st)
	}
	conn, err := dev.ServerStatus(ctx)
	if err != nil || !conn.Connected || !conn.Reachable || conn.Role != "admin" || conn.Handle != "leo" || conn.URL != st.LocalURL || conn.ServerName != "Studio" {
		t.Fatalf("the hosting device must be connected as admin: %v %+v", err, conn)
	}
	cfgPath := filepath.Join(deviceDir, control.ServerClientFile)
	fi, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("%s missing: %v", control.ServerClientFile, err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("%s holds a token and must be 0600, got %04o", control.ServerClientFile, fi.Mode().Perm())
	}
	cfg := control.LoadServerClient(deviceDir)
	if cfg.Token == "" || cfg.UID == "" || !strings.HasPrefix(cfg.DeviceID, "d-") || !cfg.Host.Enabled || cfg.Host.DataDir != serverDir {
		t.Fatalf("unexpected stored config: %+v", cfg)
	}

	// The admin invites a teammate, who joins from another device.
	inv, err := dev.ServerCreateInvite(ctx, control.ServerInviteRequest{Role: "member"})
	if err != nil || inv.Code == "" || !strings.Contains(inv.JoinCommand, st.LocalURL) {
		t.Fatalf("ServerCreateInvite: %v %+v", err, inv)
	}
	mate := control.NewTeamDevice(t.TempDir(), nil)
	joined, err := mate.ServerJoin(ctx, control.ServerJoinRequest{URL: st.LocalURL, Code: inv.Code, DisplayName: "Mia", DeviceName: "Mia-Air"})
	if err != nil || !joined.Connected || joined.Role != "member" || joined.Handle != "mia" {
		t.Fatalf("ServerJoin: %v %+v", err, joined)
	}
	if _, err := mate.ServerJoin(ctx, control.ServerJoinRequest{URL: st.LocalURL, Code: inv.Code}); err == nil {
		t.Fatalf("joining twice must be refused")
	}
	if _, err := mate.ServerCreateInvite(ctx, control.ServerInviteRequest{}); err == nil {
		t.Fatalf("a member must not create invites")
	}
	if hs, err := mate.HostServerStart(ctx, control.HostServerStartRequest{}); err == nil {
		t.Fatalf("a device with no host cannot start a server: %+v", hs)
	}
	users, err := dev.ServerListUsers(ctx)
	if err != nil || len(users) != 2 {
		t.Fatalf("ServerListUsers: %v %+v", err, users)
	}
	devices, err := dev.ServerListDevices(ctx)
	if err != nil || len(devices) != 2 {
		t.Fatalf("ServerListDevices: %v %+v", err, devices)
	}
	mine, err := mate.ServerListDevices(ctx)
	if err != nil || len(mine) != 1 || !mine[0].Current || mine[0].Name != "Mia-Air" {
		t.Fatalf("member devices: %v %+v", err, mine)
	}

	if empty := control.LoadServerClient(t.TempDir()); empty.Connected() || empty.DeviceID != "" {
		t.Fatalf("a directory with no %s is an empty configuration: %+v", control.ServerClientFile, empty)
	}

	// Revoke the teammate; their status turns unreachable.
	if _, err := dev.ServerRevokeDevice(ctx, mine[0].DeviceID); err != nil {
		t.Fatalf("ServerRevokeDevice: %v", err)
	}
	after, err := mate.ServerStatus(ctx)
	if err != nil || !after.Connected || after.Reachable || after.Error == "" {
		t.Fatalf("a revoked device must report an unreachable server: %v %+v", err, after)
	}

	// Joining again from the hosting device keeps the same user.
	srv := host.Server()
	if srv == nil {
		t.Fatalf("host has no server")
	}
	again, err := srv.EnsureLocalAdminDevice("Leo", "leo", cfg.DeviceID, "Leo-MBP", control.AppVersion)
	if err != nil || again.UID != cfg.UID || again.Role != "admin" || again.Token == cfg.Token {
		t.Fatalf("EnsureLocalAdminDevice must return the same admin with a fresh token: %v %+v", err, again)
	}
	// The earlier token of that device was replaced.
	if stale, _ := dev.ServerStatus(ctx); stale.Reachable {
		t.Fatalf("the replaced token must no longer work: %+v", stale)
	}

	// Leave and stop.
	if left, err := dev.ServerLeave(ctx, false); err != nil || left.Connected {
		t.Fatalf("ServerLeave: %v %+v", err, left)
	}
	if kept := control.LoadServerClient(deviceDir); kept.Token != "" || kept.URL != "" || kept.DeviceID != cfg.DeviceID || !kept.Host.Enabled {
		t.Fatalf("leave must forget the connection and keep the device id and host prefs: %+v", kept)
	}
	stopped, err := dev.HostServerStop(ctx)
	if err != nil || stopped.Running || stopped.Enabled || stopped.DataDir != serverDir {
		t.Fatalf("HostServerStop: %v %+v", err, stopped)
	}
	if host.Server() != nil {
		t.Fatalf("host still holds a server")
	}
}

func TestTenantToolGuard(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "users", "u-aaaaaaaaaa", "workspace")
	session := filepath.Join(workspace, "sessions", "side-1")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(filepath.Dir(workspace)), "u-bbbbbbbbbb", "workspace")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	guard := tenantToolGuard(workspace, false)

	cases := []struct {
		name  string
		cwd   string
		tool  string
		input map[string]any
		block bool
	}{
		{"shell is off by default", session, "bash", map[string]any{"command": "ls"}, true},
		{"relative path in the session", session, "read", map[string]any{"path": "notes.md"}, false},
		{"absolute path in the workspace", session, "write", map[string]any{"path": filepath.Join(workspace, "USER.md")}, false},
		{"no path means cwd", session, "ls", map[string]any{}, false},
		{"another user's workspace", session, "read", map[string]any{"path": filepath.Join(other, "USER.md")}, true},
		{"relative escape", session, "read", map[string]any{"path": "../../../../u-bbbbbbbbbb/workspace/USER.md"}, true},
		{"system file", session, "read", map[string]any{"path": "/etc/passwd"}, true},
		{"home expansion", session, "read", map[string]any{"path": "~/.ssh/id_rsa"}, true},
		{"at-prefixed escape", session, "grep", map[string]any{"pattern": "x", "path": "@" + other}, true},
		{"cwd outside the workspace", other, "find", map[string]any{"pattern": "*"}, true},
		{"tenant settings are outside the workspace", session, "edit", map[string]any{"path": filepath.Join(filepath.Dir(workspace), "pi-agent", "mcp.json")}, true},
		{"tools without a path are not judged here", session, "mcp__agent-lite__todo", map[string]any{"action": "list"}, false},
	}
	for _, tc := range cases {
		block, reason := guard("side-1", tc.cwd, tc.tool, tc.input)
		if block != tc.block {
			t.Errorf("%s: block=%v (%s), want %v", tc.name, block, reason, tc.block)
		}
	}
	if block, reason := guard("side-1", session, "bash", nil); !block || reason != `{"error":"shell_disabled_on_server"}` {
		t.Fatalf("shell refusal must be the deterministic error, got %v %q", block, reason)
	}
	if block, _ := tenantToolGuard(workspace, true)("side-1", session, "bash", map[string]any{"command": "ls"}); block {
		t.Fatalf("--server-shell on must allow the shell")
	}

	// A symlink out of the workspace does not get around the guard.
	if runtime.GOOS != "windows" {
		link := filepath.Join(workspace, "peek")
		if err := os.Symlink(other, link); err != nil {
			t.Fatal(err)
		}
		if block, _ := guard("side-1", session, "read", map[string]any{"path": filepath.Join(link, "USER.md")}); !block {
			t.Fatalf("a symlink into another user's workspace must be refused")
		}
	}
}

func TestListenAddressDescriptions(t *testing.T) {
	srv, err := New(Options{DataDir: t.TempDir(), Listen: ":19880", Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Stop()
	if srv.Running() || srv.Addr() != "" {
		t.Fatalf("New must not listen")
	}
	if got := srv.LocalURL(); got != "http://127.0.0.1:19880" {
		t.Fatalf("LocalURL = %q", got)
	}
	for _, u := range srv.LANURLs() {
		if !strings.HasPrefix(u, "http://") || !strings.HasSuffix(u, ":19880") || strings.Contains(u, "127.0.0.1") {
			t.Fatalf("unexpected LAN URL %q", u)
		}
	}
	if srv.Meta().Name != control.DefaultServerName {
		t.Fatalf("default name = %q", srv.Meta().Name)
	}
	st := srv.StatusSnapshot()
	if st.Running || st.BootstrapCode == "" || st.IdleUnload != "30m0s" || st.ServerShell {
		t.Fatalf("unexpected snapshot before Start: %+v", st)
	}
	if _, err := New(Options{}); err == nil {
		t.Fatalf("New without a data directory must fail")
	}
}
