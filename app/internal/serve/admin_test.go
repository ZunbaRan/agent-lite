package serve

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"agentlite/internal/control"
)

func TestSuperAdminBootstrapAndGlobalOverview(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Options{
		DataDir:   dir,
		Listen:    "127.0.0.1:0",
		Name:      "Super Admin HQ",
		FakeAgent: true,
		Logf:      func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()

	// 1. Auto-provision @admin with initial-admin-password while preserving BootstrapCode for first desktop join!
	boot, err := srv.EnsureSuperAdmin("")
	if err != nil {
		t.Fatalf("EnsureSuperAdmin: %v", err)
	}
	if !boot.Created || boot.Handle != "admin" || boot.Password == "" || !boot.HasInitialFile {
		t.Fatalf("unexpected bootstrap result: %+v", boot)
	}
	if _, err := os.Stat(filepath.Join(dir, InitialAdminPasswordFile)); err != nil {
		t.Fatalf("expected initial-admin-password file on disk: %v", err)
	}
	if srv.BootstrapCode() == "" {
		t.Fatal("BootstrapCode must remain available for the first desktop client join alongside @admin")
	}

	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	base := srv.LocalURL()
	info := srv.Info()
	if !info.HasPasswordAuth || !info.NeedsBootstrap {
		t.Fatalf("expected HasPasswordAuth=true and NeedsBootstrap=true, got %+v", info)
	}

	// 2. @admin can sign in immediately via POST /v2/auth/login without any invite code.
	pubCli, err := control.NewHTTPClientWithToken(base, "")
	if err != nil {
		t.Fatal(err)
	}
	defer pubCli.Close()

	var adminLogin control.ServerRedeemResponse
	if _, err := pubCli.Do(context.Background(), http.MethodPost, "/v2/auth/login", control.ServerLoginRequest{
		Handle:     "@admin",
		Password:   boot.Password,
		DeviceID:   "d-web-superadmin01",
		DeviceName: "Admin Browser",
		Platform:   "web",
	}, &adminLogin); err != nil {
		t.Fatalf("@admin login failed: %v", err)
	}
	if adminLogin.Role != "admin" || adminLogin.Handle != "admin" || adminLogin.Token == "" {
		t.Fatalf("unexpected @admin login response: %+v", adminLogin)
	}

	// 3. First personal desktop user can STILL redeem BootstrapCode to become admin (@lu),
	// and a regular member (@bob) can join and publish/create a Team Project that @admin did NOT join.
	var luJoin control.ServerRedeemResponse
	if _, err := pubCli.Do(context.Background(), http.MethodPost, "/v2/auth/redeem", control.ServerRedeemRequest{
		Code:        srv.BootstrapCode(),
		Handle:      "lu",
		DisplayName: "Lu",
		DeviceID:    "d-macbook-lu01",
		DeviceName:  "Lu MacBook",
		Platform:    "darwin",
	}, &luJoin); err != nil {
		t.Fatalf("desktop bootstrap join failed: %v", err)
	}
	if luJoin.Role != "admin" || luJoin.Handle != "lu" {
		t.Fatalf("expected @lu admin, got %+v", luJoin)
	}

	bobCreated, err := srv.CreateUser(control.ServerUserCreateRequest{
		Handle:      "bob",
		DisplayName: "Bob Member",
		Role:        "member",
		Password:    "bob-secret-123",
	})
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	_ = bobCreated
	var bobLogin control.ServerRedeemResponse
	if _, err := pubCli.Do(context.Background(), http.MethodPost, "/v2/auth/login", control.ServerLoginRequest{
		Handle:     "bob",
		Password:   "bob-secret-123",
		DeviceID:   "d-bob-dev01",
		DeviceName: "Bob Mac",
		Platform:   "darwin",
	}, &bobLogin); err != nil {
		t.Fatalf("bob login: %v", err)
	}

	bobCli, err := control.NewHTTPClientWithToken(base, bobLogin.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer bobCli.Close()

	// Member cannot access /v2/admin/overview (403 Forbidden).
	var denied AdminOverviewResponse
	if _, err := bobCli.Do(context.Background(), http.MethodGet, "/v2/admin/overview", nil, &denied); err == nil {
		t.Fatal("expected 403 Forbidden for non-admin calling /v2/admin/overview")
	}

	// Bob creates a Team Project and a synced cloud thread anchored to it.
	var bobProj map[string]any
	if _, err := bobCli.Do(context.Background(), http.MethodPost, "/v2/projects", map[string]any{
		"title":       "跨端核心开发",
		"kind":        "software",
		"description": "Bob's team project",
	}, &bobProj); err != nil {
		t.Fatalf("bob create project: %v", err)
	}
	projID, _ := bobProj["id"].(string)
	if projID == "" {
		t.Fatalf("missing project id in %+v", bobProj)
	}

	var bobThread map[string]any
	if _, err := bobCli.Do(context.Background(), http.MethodPost, "/v2/threads", control.CreateThreadRequest{
		Kind:          "workbench",
		Title:         "跨端核心开发 · Coordinator",
		SyncMode:      control.SyncModeServer,
		AnchorProject: projID,
	}, &bobThread); err != nil {
		t.Fatalf("bob create thread: %v", err)
	}
	bobThreadID, _ := bobThread["id"].(string)

	// 4. Super Admin (@admin) sees Bob's project, thread metadata, users, devices, and audit trail in /v2/admin/overview!
	adminCli, err := control.NewHTTPClientWithToken(base, adminLogin.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer adminCli.Close()

	var ov AdminOverviewResponse
	if _, err := adminCli.Do(context.Background(), http.MethodGet, "/v2/admin/overview", nil, &ov); err != nil {
		t.Fatalf("admin overview failed: %v", err)
	}
	if !ov.Summary.InitialPasswordActive {
		t.Fatal("expected InitialPasswordActive=true before @admin changes password")
	}
	if ov.Summary.UsersTotal != 3 || ov.Summary.ProjectsTotal != 1 || ov.Summary.ThreadsTotal != 1 {
		t.Fatalf("unexpected overview summary counts: %+v", ov.Summary)
	}
	if len(ov.Projects) != 1 || ov.Projects[0].ID != projID || ov.Projects[0].Title != "跨端核心开发" || ov.Projects[0].CreatedByHandle != "bob" || ov.Projects[0].CallerRole != "" {
		t.Fatalf("unexpected admin projects view: %+v", ov.Projects)
	}
	if len(ov.Threads) != 1 || ov.Threads[0].ID != bobThreadID || ov.Threads[0].OwnerHandle != "bob" || ov.Threads[0].ProjectTitle != "跨端核心开发" {
		t.Fatalf("unexpected admin threads view: %+v", ov.Threads)
	}
	if len(ov.Audit) == 0 {
		t.Fatal("expected non-empty audit log")
	}

	// 5. Super Admin can explicitly join Bob's project via POST /v2/admin/projects/<id>/join (audited).
	var joined map[string]any
	if _, err := adminCli.Do(context.Background(), http.MethodPost, "/v2/admin/projects/"+projID+"/join", map[string]any{}, &joined); err != nil {
		t.Fatalf("admin join project: %v", err)
	}
	if _, err := adminCli.Do(context.Background(), http.MethodGet, "/v2/admin/overview", nil, &ov); err != nil {
		t.Fatal(err)
	}
	if ov.Projects[0].CallerRole != "owner" {
		t.Fatalf("expected CallerRole=owner after admin join, got %+v", ov.Projects[0])
	}

	// 6. Changing @admin's own password while initial-admin-password is active accepts simple passwords (e.g. "123456")
	// directly without re-typing Current, deletes initial-admin-password from disk, and requires Current thereafter.
	var updatedUser control.ServerUser
	if _, err := adminCli.Do(context.Background(), http.MethodPost, "/v2/auth/password", control.ServerPasswordRequest{
		New: "123456",
	}, &updatedUser); err != nil {
		t.Fatalf("change @admin initial password to 123456: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, InitialAdminPasswordFile)); !os.IsNotExist(err) {
		t.Fatalf("expected initial-admin-password removed after custom password save, stat err=%v", err)
	}
	var adminRelogin control.ServerRedeemResponse
	if _, err := pubCli.Do(context.Background(), http.MethodPost, "/v2/auth/login", control.ServerLoginRequest{
		Handle:     "@admin",
		Password:   "123456",
		DeviceID:   "d-web-superadmin02",
		DeviceName: "Admin Browser 2",
		Platform:   "web",
	}, &adminRelogin); err != nil {
		t.Fatalf("@admin login with 123456 failed: %v", err)
	}
	// Once initial-admin-password is gone, changing password without Current is rejected (403).
	if _, err := adminCli.Do(context.Background(), http.MethodPost, "/v2/auth/password", control.ServerPasswordRequest{
		New: "654321",
	}, &updatedUser); err == nil {
		t.Fatal("expected 403 when changing custom @admin password without Current")
	}
	if _, err := adminCli.Do(context.Background(), http.MethodPost, "/v2/auth/password", control.ServerPasswordRequest{
		Current: "123456",
		New:     "654321",
	}, &updatedUser); err != nil {
		t.Fatalf("change @admin custom password with Current: %v", err)
	}
}
