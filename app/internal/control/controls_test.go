package control

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"agentlite/internal/modules"
	"agentlite/pkg/appkit"
)

func TestHeadlessAndUnixSocketControlsFullParityAndUndo(t *testing.T) {
	dataDir := t.TempDir()
	wsDir := filepath.Join(dataDir, "workspace")

	// Install a .almod v3 module on disk BEFORE starting Headless so we verify zero-GUI
	// v3 discovery, BindCountQuery snapshot evaluation, action dispatch, pin/unpin, and Undo!
	modSrc := t.TempDir()
	v3Manifest := `{
  "schema_version": 3,
  "id": "invoice-pilot",
  "name": "票据管家",
  "version": "1.0.0",
  "seed": "moss",
  "icon": "wallet",
  "collections": [
    {
      "name": "invoices",
      "fields": [
        { "name": "title", "type": "text" },
        { "name": "amount", "type": "number" },
        { "name": "approved", "type": "bool" }
      ]
    }
  ],
  "actions": [
    {
      "name": "approve_next",
      "description": "审批通过下一张待处理票据",
      "handler": "storage",
      "risk": "write",
      "expose_to_agent": true
    }
  ],
  "controls": [
    {
      "id": "quick-approve-btn",
      "kind": "button",
      "label": "一键批下一张",
      "bind_count_query": "invoices?approved=false",
      "action": "approve_next",
      "detachable": true,
      "compact_size": [220, 72]
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(modSrc, "module.json"), []byte(v3Manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	modDir := filepath.Join(wsDir, "modules")
	st := modules.NewStateStore(modDir)
	inst := modules.NewInstaller(modDir, filepath.Join(wsDir, "modules_data"), AppVersion, nil, st)
	if _, err := inst.InstallFromDir(modSrc, modules.InstallOptions{SourceKind: modules.SourceLocalDir}); err != nil {
		t.Fatalf("install v3 module: %v", err)
	}

	h, err := NewHeadless(HeadlessOptions{DataDir: dataDir, WorkspaceDir: wsDir, Isolated: true, FakeAgent: true})
	if err != nil {
		t.Fatalf("NewHeadless: %v", err)
	}
	defer h.Close()

	// Seed 2 pending invoices into invoice-pilot's namespaced SQLite collection.
	ctx := context.Background()
	invStore := h.AppContainer().Storage("invoice-pilot")
	_, _ = invStore.Create(ctx, "invoices", map[string]any{"title": "IDC Bandwidth", "amount": 2400, "approved": false})
	_, _ = invStore.Create(ctx, "invoices", map[string]any{"title": "TLS Cert", "amount": 300, "approved": false})

	// Expose over a real Unix control.sock to prove both Live Socket IPC and Headless engine parity!
	sockPath := DefaultSocketPath(dataDir)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	srv, err := StartServer(sockPath, h)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()

	cli, err := NewUnixClient(sockPath)
	if err != nil {
		t.Fatalf("NewUnixClient: %v", err)
	}
	defer cli.Close()

	// 1. Enumerate all ControlSnapshots across built-in timers, todos, and v3 invoice-pilot.
	var listRes ControlsListResponse
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/controls", nil, &listRes); err != nil {
		t.Fatalf("GET /v1/controls: %v", err)
	}
	if listRes.Count < 10 {
		t.Fatalf("expected >= 10 controls (timers + todos + invoice-pilot), got %d", listRes.Count)
	}

	// 2. Inspect v3 control: BindCountQuery ("invoices?approved=false") must report Value == 2.
	var v3Snap appkit.ControlSnapshot
	if _, err := cli.Do(ctx, http.MethodGet, PathWithQuery("/v1/controls/inspect", map[string]string{
		"uri": "surface:control:invoice-pilot:quick-approve-btn",
	}), nil, &v3Snap); err != nil {
		t.Fatalf("inspect v3 control: %v", err)
	}
	if v3Snap.Value != float64(2) && v3Snap.Value != 2 {
		t.Fatalf("expected BindCountQuery value=2, got %#v", v3Snap.Value)
	}

	// 3. Invoke v3 approve_next -> pending count drops 2 -> 1; Undo -> pending count restores 1 -> 2!
	var actRes appkit.ActionResult
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/controls/invoke", ControlInvokeRequest{
		ControlURI: "surface:control:invoice-pilot:quick-approve-btn",
		Args:       map[string]any{"op": "approve_next"},
	}, &actRes); err != nil {
		t.Fatalf("invoke v3 approve_next: %v", err)
	}
	if !actRes.OK || !actRes.CanUndo {
		t.Fatalf("expected reversible OK ActionResult, got %+v", actRes)
	}
	if _, err := cli.Do(ctx, http.MethodGet, PathWithQuery("/v1/controls/inspect", map[string]string{
		"uri": "surface:control:invoice-pilot:quick-approve-btn",
	}), nil, &v3Snap); err != nil {
		t.Fatal(err)
	}
	if v3Snap.Value != float64(1) && v3Snap.Value != 1 {
		t.Fatalf("expected BindCountQuery value=1 after approve_next, got %#v", v3Snap.Value)
	}

	var undone appkit.LedgerEntry
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/controls/undo", ControlUndoRequest{LedgerID: actRes.LedgerID}, &undone); err != nil {
		t.Fatalf("POST /v1/controls/undo: %v", err)
	}
	if !undone.Undone {
		t.Fatalf("expected Undone=true, got %+v", undone)
	}
	if _, err := cli.Do(ctx, http.MethodGet, PathWithQuery("/v1/controls/inspect", map[string]string{
		"uri": "surface:control:invoice-pilot:quick-approve-btn",
	}), nil, &v3Snap); err != nil {
		t.Fatal(err)
	}
	if v3Snap.Value != float64(2) && v3Snap.Value != 2 {
		t.Fatalf("expected BindCountQuery restored to 2 after Undo, got %#v", v3Snap.Value)
	}

	// 4. Pin & Unpin controls over control.sock.
	var pinnedSnap appkit.ControlSnapshot
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/controls/pin", ControlPinRequest{
		ControlURI: "surface:control:timers:focus-25",
	}, &pinnedSnap); err != nil || !pinnedSnap.Pinned {
		t.Fatalf("pin focus-25: %+v, %v", pinnedSnap, err)
	}
	var unpinRes ControlUnpinResponse
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/controls/unpin", ControlPinRequest{
		ControlURI: "surface:control:timers:focus-25",
	}, &unpinRes); err != nil || len(unpinRes.Pinned) != 0 {
		t.Fatalf("unpin focus-25: %+v, %v", unpinRes, err)
	}
}
