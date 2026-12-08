package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/pbhost"
	"agentlite/internal/plugin"
	"agentlite/internal/store"
)

func setupPluginServer(t *testing.T) (*mcp.ClientSession, *fakeUI, string, *pbhost.Host, *int) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	d, err := apps.Open(st, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	reg := capability.New()
	ui := &fakeUI{}
	srv := New(d, reg, ui)
	pluginsDir := filepath.Join(dir, "plugins")
	pb := pbhost.NewHost(filepath.Join(dir, "pb_data"))
	reloads := 0
	pReg := plugin.NewRegistry(pluginsDir, reg)
	srv.SetPluginRuntime(pluginsDir, pb, func() {
		reloads++
		pReg.Reload()
	})
	t1, t2 := mcp.NewInMemoryTransports()
	if _, err := srv.srv.Connect(context.Background(), t1, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), t2, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close(); _ = pb.Close() })
	return cs, ui, pluginsDir, pb, &reloads
}

func TestPluginUninstall_RejectsBuiltinsAndRequiresConfirm(t *testing.T) {
	cs, ui, pluginsDir, pb, reloads := setupPluginServer(t)
	ctx := context.Background()

	// 1. Built-in first-party apps MUST be strictly rejected before any confirm dialog.
	for _, builtinID := range []string{"todo", "todo:list", "note", "mac-pulse", "disk:analyzer", "builtin:settings", "plugin:timer"} {
		txt, isErr := call(t, cs, "plugin_uninstall", map[string]any{"id": builtinID})
		if !isErr || !strings.Contains(txt, "built-in") {
			t.Errorf("builtin %q should be rejected, got isErr=%v txt=%q", builtinID, isErr, txt)
		}
	}
	if len(ui.asked) != 0 {
		t.Fatalf("built-in uninstall attempts must not even prompt confirm, asked=%+v", ui.asked)
	}

	// 2. Install a user-created custom app ("ledger" golden template) with seed records.
	txt, isErr := call(t, cs, "plugin_create", map[string]any{"template": "ledger", "open": false})
	if isErr {
		t.Fatalf("plugin_create failed: %s", txt)
	}
	if _, err := os.Stat(filepath.Join(pluginsDir, "ledger", "manifest.json")); err != nil {
		t.Fatalf("expected ledger installed on disk: %v", err)
	}
	recs, err := pb.List(ctx, "ledger_entries")
	if err != nil || len(recs) == 0 {
		t.Fatalf("expected seeded ledger_entries collection, got recs=%d err=%v", len(recs), err)
	}

	// 3. Path traversal is safely rejected.
	txt, isErr = call(t, cs, "plugin_uninstall", map[string]any{"id": "../plugins"})
	if !isErr {
		t.Fatalf("expected path traversal rejected, got %q", txt)
	}

	// 4. User clicks Cancel on Confirm Card -> nothing deleted.
	ui.answer = func(r ConfirmRequest) bool { return false }
	txt, isErr = call(t, cs, "plugin_uninstall", map[string]any{"id": "ledger"})
	if isErr || !strings.Contains(txt, "rejected by user") {
		t.Fatalf("expected rejected by user, got isErr=%v txt=%q", isErr, txt)
	}
	if _, err := os.Stat(filepath.Join(pluginsDir, "ledger", "manifest.json")); err != nil {
		t.Fatalf("ledger should still exist after user rejection: %v", err)
	}

	// 5. User approves with delete_data=false -> removes plugin files, keeps data collection.
	ui.answer = func(r ConfirmRequest) bool { return true }
	beforeReloads := *reloads
	txt, isErr = call(t, cs, "plugin_uninstall", map[string]any{"id": "plugin:ledger", "delete_data": false})
	if isErr || !strings.Contains(txt, "uninstalled custom app") || !strings.Contains(txt, "kept on disk") {
		t.Fatalf("expected clean uninstall keeping data, got isErr=%v txt=%q", isErr, txt)
	}
	if _, err := os.Stat(filepath.Join(pluginsDir, "ledger")); !os.IsNotExist(err) {
		t.Fatalf("expected ledger plugin dir removed, err=%v", err)
	}
	if *reloads != beforeReloads+1 {
		t.Fatalf("expected onPluginReload called once, got %d -> %d", beforeReloads, *reloads)
	}
	if recsAfter, _ := pb.List(ctx, "ledger_entries"); len(recsAfter) == 0 {
		t.Fatalf("expected ledger_entries data preserved when delete_data=false")
	}

	// 6. Re-install and uninstall with default delete_data=true -> deletes plugin AND exclusive collection!
	txt, isErr = call(t, cs, "plugin_create", map[string]any{"template": "ledger", "open": false})
	if isErr {
		t.Fatalf("re-install failed: %s", txt)
	}
	txt, isErr = call(t, cs, "plugin_uninstall", map[string]any{"id": "ledger"})
	if isErr || !strings.Contains(txt, "deleted collections: ledger_entries") {
		t.Fatalf("expected full uninstall with collection cleanup, got isErr=%v txt=%q", isErr, txt)
	}
	if _, err := os.Stat(filepath.Join(pluginsDir, "ledger")); !os.IsNotExist(err) {
		t.Fatalf("expected ledger plugin dir removed")
	}
	if recsFinal, _ := pb.List(ctx, "ledger_entries"); len(recsFinal) != 0 {
		t.Fatalf("expected ledger_entries collection deleted, still has %d records", len(recsFinal))
	}
}
