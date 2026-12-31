package serve

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/mcpserver"
)

func TestServerTenantProjectThreadControllerEndToEnd(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Options{
		DataDir:   dir,
		Listen:    "127.0.0.1:0",
		Name:      "Hybrid Team Server",
		FakeAgent: true,
		Logf:      func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()

	boot, err := srv.EnsureSuperAdmin("")
	if err != nil {
		t.Fatalf("EnsureSuperAdmin: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	base := srv.LocalURL()
	pubCli, err := control.NewHTTPClientWithToken(base, "")
	if err != nil {
		t.Fatal(err)
	}
	defer pubCli.Close()

	var adminLogin control.ServerRedeemResponse
	if _, err := pubCli.Do(context.Background(), http.MethodPost, "/v2/auth/login", control.ServerLoginRequest{
		Handle:     "admin",
		Password:   boot.Password,
		DeviceID:   "d-admin-test01",
		DeviceName: "Admin Test",
		Platform:   "darwin",
	}, &adminLogin); err != nil {
		t.Fatalf("admin login: %v", err)
	}
	cli, err := control.NewHTTPClientWithToken(base, adminLogin.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	var createdProj map[string]any
	if _, err := cli.Do(context.Background(), http.MethodPost, "/v2/projects", map[string]any{
		"title":       "Hybrid Cloud Project",
		"kind":        "product-dev",
		"description": "Cloud + Local hybrid team project",
	}, &createdProj); err != nil {
		t.Fatalf("create project: %v", err)
	}
	projID, _ := createdProj["id"].(string)
	if projID == "" {
		t.Fatalf("missing project id: %+v", createdProj)
	}

	ten, release, err := srv.tenants.acquire(adminLogin.UID)
	if err != nil {
		t.Fatalf("acquire tenant: %v", err)
	}
	defer release()

	ctrl := srv.newTenantProjectThreadController(adminLogin.UID, ten.Dir)
	ctx := context.Background()

	// 1. Claim, list, and release shared work items from server-side controller.
	claim, err := ctrl.ClaimProjectWork(ctx, mcpserver.ProjectWorkRequest{
		ProjectID: projID,
		Title:     "Draft cloud architecture doc",
		Touches:   []string{"deliverables/arch.md"},
	})
	if err != nil || claim.Conflict || claim.Item.ID == "" {
		t.Fatalf("ClaimProjectWork: claim=%+v err=%v", claim, err)
	}
	wl, err := ctrl.ListProjectWork(ctx, "", projID)
	if err != nil || len(wl.Items) != 1 || wl.Items[0].ID != claim.Item.ID {
		t.Fatalf("ListProjectWork: %+v err=%v", wl, err)
	}

	// 2. Append project MEMORY.md note directly on Team Server.
	if _, err := ctrl.AppendProjectMemoryNote(ctx, "", projID, "[PIN] Keep cloud + local thread boundaries explicit"); err != nil {
		t.Fatalf("AppendProjectMemoryNote: %v", err)
	}

	// 3. Spawn a cloud project sub-thread on the server and wait for FakeAgent turn completion.
	spawned, err := ctrl.SpawnProjectThread(ctx, mcpserver.ProjectThreadSpawnRequest{
		ProjectID: projID,
		Title:     "Cloud worker 1",
		Prompt:    "Summarize shared project architecture",
		Target:    "cloud",
	})
	if err != nil {
		t.Fatalf("SpawnProjectThread(cloud): %v", err)
	}
	if spawned.Target != "cloud" || spawned.SessionID == "" {
		t.Fatalf("unexpected spawned item: %+v", spawned)
	}

	deadline := time.Now().Add(5 * time.Second)
	var readRes mcpserver.ChatSessionReadResult
	for time.Now().Before(deadline) {
		readRes, err = ctrl.ReadProjectThread(ctx, "", spawned.SessionID, 10)
		if err == nil && readRes.State == "ready" && len(readRes.Messages) > 0 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if err != nil || len(readRes.Messages) == 0 {
		t.Fatalf("ReadProjectThread after spawn: res=%+v err=%v", readRes, err)
	}

	// 4. Local target without an online WebSocket device returns a clear actionable error.
	if _, err := ctrl.SpawnProjectThread(ctx, mcpserver.ProjectThreadSpawnRequest{
		ProjectID: projID,
		Title:     "Local worker offline",
		Prompt:    "Read ~/Downloads",
		Target:    "local",
	}); err == nil || !strings.Contains(err.Error(), "no online personal device") {
		t.Fatalf("expected offline device error for target=local, got: %v", err)
	}

	// 5. Status transition & list bucketing.
	if _, err := ctrl.SetProjectThreadStatus(ctx, mcpserver.ProjectThreadStatusRequest{
		ProjectID:  projID,
		SessionID:  spawned.SessionID,
		Status:     "waiting",
		WaitReason: "Approve architecture draft",
	}); err != nil {
		t.Fatalf("SetProjectThreadStatus: %v", err)
	}
	listed, err := ctrl.ListProjectThreads(ctx, "", projID, false)
	if err != nil || len(listed.Waiting) != 1 || listed.Waiting[0].SessionID != spawned.SessionID {
		t.Fatalf("ListProjectThreads waiting bucket mismatch: %+v err=%v", listed, err)
	}

	if _, err := ctrl.ReleaseProjectWork(ctx, mcpserver.ProjectWorkRequest{
		ProjectID:  projID,
		ItemID:     claim.Item.ID,
		NextStatus: "done",
	}); err != nil {
		t.Fatalf("ReleaseProjectWork: %v", err)
	}
}
