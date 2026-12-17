package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"agentlite/internal/artifact"
)

func TestDeliveryDedicatedRuntimeScope(t *testing.T) {
	s := artifactServer(t)
	if err := os.WriteFile(filepath.Join(s.memStore.Root(), "draft.csv"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	s.SetInvocationResolver(func(context.Context) Invocation { return Invocation{SessionID: "main"} })
	events := make(chan artifact.DeliveryRecord, 2)
	s.SetDeliveryHandler(func(d artifact.DeliveryRecord) { events <- d })
	for _, id := range []string{"side", "workbench"} {
		studio, _ := s.SessionServers(id)
		client := scopedClient(t, studio, Invocation{})
		toolResult(t, client, "send_file", map[string]any{"path": "draft.csv", "session_id": "main"})
		if rec := <-events; rec.SessionID != id {
			t.Fatalf("runtime %q delivered to %q", id, rec.SessionID)
		}
	}
}

func TestDeliveryFixedMainAndExternalWorkspace(t *testing.T) {
	s := artifactServer(t)
	mainDir, wbDir := t.TempDir(), t.TempDir()
	for dir, value := range map[string]string{s.memStore.Root(): "global", mainDir: "main", wbDir: "workbench"} {
		if err := os.WriteFile(filepath.Join(dir, "draft.csv"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	main, _ := s.SessionServers("main", mainDir)
	wb, _ := s.SessionServers("B", wbDir)
	s.SetInvocationResolver(func(context.Context) Invocation { return Invocation{SessionID: "B", WorkDir: wbDir} })
	mc, wc := connectInMemMCP(t, main), connectInMemMCP(t, wb)
	toolResult(t, mc, "send_media", map[string]any{"path": "draft.csv", "work_dir": wbDir, "session_id": "B"})
	created := artifactCall(t, mc, "artifact_manage", map[string]any{"action": "create", "kind": "markdown", "title": "Main", "content": "# Main"})
	a, err := s.artifactSvc.Get(created["artifact_id"].(string))
	if err != nil || a.SessionID != "main" {
		t.Fatal(a, err)
	}
	for _, path := range []string{"draft.csv", filepath.Join(wbDir, "draft.csv")} {
		toolResult(t, wc, "send_file", map[string]any{"path": path, "work_dir": s.memStore.Root()})
	}
	if err := os.Remove(filepath.Join(wbDir, "draft.csv")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(mainDir, "draft.csv"), filepath.Join(wbDir, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"draft.csv", "escape", "../draft.csv", filepath.Join(mainDir, "draft.csv")} {
		if _, bad := call(t, wc, "send_file", map[string]any{"path": path}); !bad {
			t.Fatalf("imported %q", path)
		}
	}
	for _, tc := range []struct {
		sid, value string
		n          int
	}{{"main", "main", 1}, {"B", "workbench", 2}} {
		ds, err := s.artifactSvc.ListDeliveries(tc.sid)
		if err != nil || len(ds) != tc.n {
			t.Fatal(tc.sid, ds, err)
		}
		for _, d := range ds {
			if d.Role != "assistant" || d.AssetID != artifact.Hash([]byte(tc.value)) || d.MIME != "text/csv; charset=utf-8" {
				t.Fatal(d)
			}
		}
	}
}
