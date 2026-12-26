package shell

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/capability"
	"agentlite/internal/mcpserver"
	"agentlite/pkg/appkit"
)

func TestArtifactBuilderShellIntegration_WorkbenchFocus_And_AlmodV3Promotion(t *testing.T) {
	e := newEnv(t)
	t.Cleanup(func() { e.s.CloseModules() })

	mcpSrv := mcpserver.New(e.data, capability.New(), nil)
	t.Cleanup(func() { _ = mcpSrv.Close() })
	mcpSrv.SetModuleController(e.s)
	mcpSrv.SetSkillRuntime(e.s.agentDir, "", nil, nil)
	mcpSrv.SetArtifactStudio(e.s.ArtifactStudioServer(), e.s.OnStudioArtifactOpened)
	mcpSrv.SetStrictOfficeProvider(e.s.StrictOfficeServer, e.s.OnStrictOfficeOpened)
	mcpSrv.SetArtifactBuilderProvider(e.s.ArtifactBuilderServer, e.s.OnBuilderAppOpened)

	// 1. Built-in module & skill are registered and enabled out of the box
	if !e.s.IsArtifactBuilderEnabled() {
		t.Fatal("expected artifacts-builder built-in module to be enabled by default")
	}
	if skID, skBody, ok := e.s.ReadModuleSkill("artifacts-builder"); !ok || skID != "artifacts-builder" || !strings.Contains(skBody, "@builder/sdk") {
		t.Fatalf("expected artifacts-builder SKILL.md via ReadModuleSkill, ok=%v id=%q", ok, skID)
	}

	wsDir := filepath.Join(t.TempDir(), "builder-ws")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessID := e.s.activeSessID()
	mcpSrv.SetAllowedRootsResolver(func(string) []string { return []string{wsDir} })
	_, studioSrv, _ := mcpSrv.SessionServersForKind(sessID, "workbench", wsDir)

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := studioSrv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect StudioMCP: %v", err)
	}
	cli := mcp.NewClient(&mcp.Implementation{Name: "builder-shell-e2e", Version: "1.0"}, nil)
	cs, err := cli.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	defer cs.Close()

	// 2. Agent creates a full-stack React 18 TSX micro-app in Workbench session
	resCreate, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "artifact_builder",
		Arguments: map[string]any{
			"action": "create",
			"title":  "律所工时计费助手",
			"app_id": "legal-billing-helper",
			"code": `
import React, { useEffect, useState } from "react";
import { db } from "@builder/sdk";
export default function App() {
  const [rows, setRows] = useState<any[]>([]);
  useEffect(() => db.collection("entries").onSnapshot((s) => setRows(s.docs)), []);
  return <div className="p-4">总记录：{rows.length}</div>;
}`,
		},
	})
	if err != nil || resCreate.IsError {
		t.Fatalf("artifact_builder(create) failed: err=%v res=%+v", err, resCreate)
	}
	var created map[string]any
	rawCreated, _ := json.Marshal(resCreate.StructuredContent)
	_ = json.Unmarshal(rawCreated, &created)
	artID, _ := created["artifact_id"].(string)
	if artID == "" {
		t.Fatalf("missing artifact_id in %s", string(rawCreated))
	}

	// Verify Workbench right split-pane automatically selected & focused the Builder app
	activeApp, allOpen, ok := e.s.activeBuilderAppForWorkbench()
	if !ok || activeApp.ArtifactID != artID || len(allOpen) != 1 {
		t.Fatalf("expected Workbench preview focused on %s, got ok=%v app=%+v count=%d", artID, ok, activeApp, len(allOpen))
	}

	// 3. Agent seeds SQLite business rows into the micro-app's DataSpace
	resSeed, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "artifact_builder",
		Arguments: map[string]any{
			"action":      "db_write",
			"artifact_id": artID,
			"writes": []map[string]any{
				{"op": "set", "collection": "entries", "id": "e1", "data": map[string]any{"lawyer": "张律师", "hours": 3.5}},
				{"op": "kv_set", "key": "summary_kpi", "value": "3.5 小时"},
			},
		},
	})
	if err != nil || resSeed.IsError {
		t.Fatalf("artifact_builder(db_write) failed: err=%v res=%+v", err, resSeed)
	}

	// 4. Promote micro-app to installed .almod v3 desktop module -> verify live installation & SQLite migration!
	resProm, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "artifact_builder",
		Arguments: map[string]any{
			"action":      "promote_module",
			"artifact_id": artID,
		},
	})
	if err != nil || resProm.IsError {
		t.Fatalf("artifact_builder(promote_module) failed: err=%v res=%+v", err, resProm)
	}
	var promoted map[string]any
	rawProm, _ := json.Marshal(resProm.StructuredContent)
	_ = json.Unmarshal(rawProm, &promoted)
	modID, _ := promoted["module_id"].(string)
	if modID != "legal-billing-helper" {
		t.Fatalf("expected module_id='legal-billing-helper', got %q (%s)", modID, string(rawProm))
	}

	installedMod, found := e.s.moduleRegistry().Lookup(modID)
	if !found || !installedMod.Enabled {
		t.Fatalf("expected promoted .almod v3 module %q to be installed & enabled in Shell registry, found=%v", modID, found)
	}

	// Verify the promoted module's AppKit storage namespace inherited the micro-app's SQLite rows!
	pb := e.s.sharedPBHost()
	if pb == nil {
		t.Fatal("expected sharedPBHost on Shell")
	}
	modStorage := appkit.NewAppStorage(pb, modID)
	rows, err := modStorage.List(ctx, "entries")
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected 1 migrated SQLite record in promoted module storage, err=%v len=%d", err, len(rows))
	}
}
