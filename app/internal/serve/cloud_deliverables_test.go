package serve

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentlite/internal/control"
	"agentlite/internal/thread"
)

func TestCloudThreadDeliverableWriteHarvestAndSharedSearch(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Options{
		DataDir:     dir,
		Listen:      "127.0.0.1:0",
		Name:        "Cloud Deliverable HQ",
		ServerShell: true,
		FakeAgent:   true,
		Logf:        func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()

	boot, err := srv.EnsureSuperAdmin("")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	base := srv.LocalURL()
	pubCli, err := control.NewHTTPClientWithToken(base, "")
	if err != nil {
		t.Fatal(err)
	}
	defer pubCli.Close()

	var login control.ServerRedeemResponse
	if _, err := pubCli.Do(context.Background(), http.MethodPost, "/v2/auth/login", control.ServerLoginRequest{
		Handle:     "admin",
		Password:   boot.Password,
		DeviceID:   "d-admin-deliv01",
		DeviceName: "Admin Mac",
		Platform:   "darwin",
	}, &login); err != nil {
		t.Fatal(err)
	}
	cli, err := control.NewHTTPClientWithToken(base, login.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	var createdProj map[string]any
	if _, err := cli.Do(context.Background(), http.MethodPost, "/v2/projects", map[string]any{
		"title": "Cloud Deliverable Test",
		"kind":  "product-dev",
	}, &createdProj); err != nil {
		t.Fatal(err)
	}
	projID := createdProj["id"].(string)

	id, err := srv.userIdentity(login.UID)
	if err != nil {
		t.Fatal(err)
	}
	actor := actorOf(id)

	// 1. Verify mayReadShared allows grep/ls/find/glob/read on shared project dir, but NEVER _meta!
	pDir, _, err := srv.shared.ProjectDir(actor, projID)
	if err != nil {
		t.Fatal(err)
	}
	for _, toolName := range []string{"read", "read_file", "grep", "ls", "find", "list_dir", "glob", "search"} {
		if !srv.mayReadShared(login.UID, pDir, toolName, map[string]any{"path": pDir}) {
			t.Errorf("expected mayReadShared(%s) == true on shared project root", toolName)
		}
		if srv.mayReadShared(login.UID, pDir, toolName, map[string]any{"path": filepath.Join(pDir, "_meta", "project.json")}) {
			t.Errorf("mayReadShared(%s) must block _meta/", toolName)
		}
	}
	if srv.mayReadShared(login.UID, pDir, "write", map[string]any{"path": filepath.Join(pDir, "OVERVIEW.md")}) {
		t.Error("mayReadShared must block raw write tool")
	}

	// 2. Verify WriteProjectDeliverable / ReadProjectDeliverable / ListProjectDeliverables / RemoveProjectDeliverable via tenant MemberOverlay!
	ten, release, err := srv.tenants.acquire(login.UID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	mem := ten.h.MemoryStore()
	rel, hash, err := mem.WriteProjectDeliverable(projID, "stage3_cloud_report.md", []byte("# Cloud Synthesis\nVerified.\n"), "")
	if err != nil {
		t.Fatalf("WriteProjectDeliverable through MemberOverlay: %v", err)
	}
	if rel != "deliverables/stage3_cloud_report.md" || hash == "" {
		t.Fatalf("unexpected rel=%q hash=%q", rel, hash)
	}
	rawShared, _, err := srv.shared.ReadFile(actor, projID, "deliverables/stage3_cloud_report.md")
	if err != nil || !strings.Contains(string(rawShared), "Cloud Synthesis") {
		t.Fatalf("shared store did not receive deliverable: err=%v body=%q", err, string(rawShared))
	}
	listed, err := mem.ListProjectDeliverables(projID)
	if err != nil || !slices.Contains(listed, "deliverables/stage3_cloud_report.md") {
		t.Fatalf("ListProjectDeliverables: %v err=%v", listed, err)
	}

	// 3. Verify sandbox scratch <envWork>/deliverables/** turn-end auto-harvesting!
	if srv.sandbox != nil {
		envWork, _, err := srv.sandbox.EnsureDir(login.UID, "project:"+projID)
		if err != nil {
			t.Fatal(err)
		}
		scratchDeliv := filepath.Join(envWork, "deliverables", "from_sandbox_cwd.md")
		if err := os.MkdirAll(filepath.Dir(scratchDeliv), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(scratchDeliv, []byte("# Written via sandbox cwd\nAuto-harvested!\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		srv.onServerThreadTurnEnd(thread.Thread{
			ID:            "T-HARVEST-TEST",
			UID:           login.UID,
			SyncMode:      control.SyncModeServer,
			AnchorProject: projID,
		})
		harvested, _, err := srv.shared.ReadFile(actor, projID, "deliverables/from_sandbox_cwd.md")
		if err != nil || !strings.Contains(string(harvested), "Auto-harvested!") {
			t.Fatalf("expected sandbox deliverables/ auto-harvest, got err=%v body=%q", err, string(harvested))
		}
	}
}
