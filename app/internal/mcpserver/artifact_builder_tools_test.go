package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/artifact"
	"agentlite/internal/capability"
	"agentlite/internal/modules"
	"agentlite/internal/modules/appbuilder"
	"agentlite/internal/pbhost"
	"agentlite/internal/store"
	"agentlite/pkg/appkit"
)

func TestArtifactBuilderMCPEndToEndLifecycle(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	dir, err := store.Open(filepath.Join(tmpDir, "store"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	artSvc, err := artifact.Open(filepath.Join(tmpDir, "artifacts"))
	if err != nil {
		t.Fatalf("artifact.Open: %v", err)
	}
	t.Cleanup(func() { _ = artSvc.Close() })

	pb := pbhost.NewHost(filepath.Join(tmpDir, "pb_data"))
	pb.DisableSubprocess()

	srv := New(data, capability.New(), nil)
	t.Cleanup(func() { _ = srv.Close() })
	srv.SetArtifactService(artSvc)
	srv.SetPluginRuntime(filepath.Join(tmpDir, "plugins"), pb, nil)

	var deliveries []artifact.DeliveryRecord
	srv.SetDeliveryHandler(func(rec artifact.DeliveryRecord) {
		deliveries = append(deliveries, rec)
	})

	invCtx := WithInvocation(ctx, Invocation{
		SessionID:  "sess-builder-e2e",
		TurnID:     "turn-1",
		ToolCallID: "tc-1",
		WorkDir:    tmpDir,
	})

	callBuilder := func(in artifactBuilderInput, wantErr bool) map[string]any {
		t.Helper()
		rawArgs, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		clientT, serverT := mcp.NewInMemoryTransports()
		serverSess, err := srv.MCP().Connect(invCtx, serverT, nil)
		if err != nil {
			t.Fatalf("server connect: %v", err)
		}
		defer serverSess.Close()

		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
		clientSess, err := client.Connect(invCtx, clientT, nil)
		if err != nil {
			t.Fatalf("client connect: %v", err)
		}
		defer clientSess.Close()

		var argsMap map[string]any
		_ = json.Unmarshal(rawArgs, &argsMap)
		res, err := clientSess.CallTool(invCtx, &mcp.CallToolParams{
			Name:      "artifact_builder",
			Arguments: argsMap,
		})
		if err != nil {
			t.Fatalf("CallTool transport err: %v", err)
		}
		var txt string
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				txt += tc.Text
			}
		}
		if res.IsError != wantErr {
			t.Fatalf("action=%s isError=%v wantErr=%v payload=%s", in.Action, res.IsError, wantErr, txt)
		}
		var out map[string]any
		_ = json.Unmarshal([]byte(txt), &out)
		return out
	}

	// 1. Compile failure returns exact file/line diagnostics without creating broken artifact
	badOut := callBuilder(artifactBuilderInput{
		Action: "create",
		Title:  "Broken App",
		Code:   "import React from 'react';\nexport default function App() { return <div><span>broken</div>; }",
	}, true)
	if badOut["summary"] == nil || !strings.Contains(badOut["summary"].(string), "App.tsx:2:") {
		t.Fatalf("expected actionable line-2 diagnostic, got %+v", badOut)
	}

	// 2. Create multi-file full-stack micro-app with data provenance
	v1Out := callBuilder(artifactBuilderInput{
		Action: "create",
		Title:  "项目成本看板",
		AppID:  "project-cost-board",
		Entry:  "App.tsx",
		Files: map[string]string{
			"App.tsx": `
import React, { useEffect, useState } from "react";
import { db } from "@builder/sdk";
import { SummaryHeader } from "./components/SummaryHeader";

export default function App() {
  const [items, setItems] = useState<any[]>([]);
  useEffect(() => db.collection("costs").onSnapshot((s) => setItems(s.docs)), []);
  return <div className="p-6"><SummaryHeader total={items.length} /></div>;
}`,
			"components/SummaryHeader.tsx": `
import React from "react";
export function SummaryHeader({ total }: { total: number }) {
  return <header className="font-bold">共 {total} 条成本项</header>;
}`,
		},
		Provenance: []appbuilder.ProvenanceSource{{
			Label: "Q4成本明细.xlsx",
			Range: "Sheet1!A2:E20",
			Note:  "导入初始预算项",
		}},
	}, false)

	artID, _ := v1Out["artifact_id"].(string)
	revV1, _ := v1Out["revision_id"].(string)
	dsID, _ := v1Out["data_space_id"].(string)
	if artID == "" || revV1 == "" || dsID == "" {
		t.Fatalf("unexpected create output: %+v", v1Out)
	}
	if len(deliveries) != 1 || deliveries[0].ArtifactID != artID {
		t.Fatalf("expected 1 artifact delivery, got %+v", deliveries)
	}

	// 3. Seed SQLite records & KV via db_write, then query back via db_read & db_inspect
	callBuilder(artifactBuilderInput{
		Action:     "db_write",
		ArtifactID: artID,
		Writes: []appbuilder.WriteOp{
			{Op: "set", Collection: "costs", ID: "c1", Data: map[string]any{"name": "云服务器", "amount": float64(3200)}},
			{Op: "set", Collection: "costs", ID: "c2", Data: map[string]any{"name": "安全审计", "amount": float64(8500)}},
			{Op: "kv_set", Key: "summary_kpi", Value: "¥11,700"},
		},
	}, false)

	readOut := callBuilder(artifactBuilderInput{
		Action:     "db_read",
		ArtifactID: artID,
		Collection: "costs",
		Where:      []appbuilder.WhereClause{{Field: "amount", Op: ">", Value: float64(5000)}},
	}, false)
	if int(readOut["count"].(float64)) != 1 {
		t.Fatalf("expected 1 filtered record > 5000, got %+v", readOut)
	}

	// 4. Update v2 UI code -> verify DataSpaceID & SQLite records survive unchanged, and diff works
	v2Out := callBuilder(artifactBuilderInput{
		Action:     "update",
		ArtifactID: artID,
		Files: map[string]string{
			"components/SummaryHeader.tsx": `
import React from "react";
export function SummaryHeader({ total }: { total: number }) {
  return <header className="text-lg font-semibold">实时统计：{total} 项</header>;
}`,
		},
		Note: "升级标题样式",
	}, false)
	if v2Out["data_space_id"] != dsID || int(v2Out["revision_number"].(float64)) != 2 {
		t.Fatalf("expected v2 with preserved data_space_id=%s, got %+v", dsID, v2Out)
	}

	diffOut := callBuilder(artifactBuilderInput{
		Action:     "diff",
		ArtifactID: artID,
	}, false)
	if !strings.Contains(diffOut["diff"].(string), "实时统计") {
		t.Fatalf("expected unified diff containing v2 change, got %+v", diffOut)
	}

	// 5. Restore v1 -> creates v3 forward revision while keeping both SQLite rows intact!
	restoredOut := callBuilder(artifactBuilderInput{
		Action:     "restore",
		ArtifactID: artID,
		RevisionID: revV1,
	}, false)
	if int(restoredOut["revision_number"].(float64)) != 3 {
		t.Fatalf("expected forward revision 3 after restore, got %+v", restoredOut)
	}
	inspectOut := callBuilder(artifactBuilderInput{
		Action:     "db_inspect",
		ArtifactID: artID,
	}, false)
	cols := inspectOut["collections"].([]any)
	if len(cols) != 1 || int(cols[0].(map[string]any)["count"].(float64)) != 2 {
		t.Fatalf("expected 2 preserved SQLite rows after revision restore, got %+v", inspectOut)
	}

	// 6. Trace & LAN share & 1-click promote_module (verifying SQLite rows migrate into AppKit namespace!)
	traceOut := callBuilder(artifactBuilderInput{
		Action:     "trace",
		ArtifactID: artID,
	}, false)
	if len(traceOut["provenance"].([]any)) != 1 {
		t.Fatalf("expected data provenance in trace, got %+v", traceOut)
	}

	shareOut := callBuilder(artifactBuilderInput{
		Action:     "share_lan",
		ArtifactID: artID,
		Role:       "commenter",
	}, false)
	if !strings.Contains(shareOut["lan_url"].(string), "/s/") {
		t.Fatalf("expected LAN share /s/ URL, got %+v", shareOut)
	}

	promOut := callBuilder(artifactBuilderInput{
		Action:     "promote_module",
		ArtifactID: artID,
	}, false)
	modID := promOut["module_id"].(string)
	modDir := promOut["dir"].(string)
	rawManifest, err := os.ReadFile(filepath.Join(modDir, "module.json"))
	if err != nil {
		t.Fatalf("read promoted module.json: %v", err)
	}
	mf, err := modules.ParseManifest(rawManifest)
	if err != nil || mf.SchemaVersion != 3 {
		t.Fatalf("expected valid .almod v3 manifest, err=%v mf=%+v", err, mf)
	}

	// Verify promoted module's AppKit storage received the 2 SQLite rows & summary_kpi KV!
	promotedStorage := appkit.NewAppStorage(pb, modID)
	migratedRows, err := promotedStorage.List(ctx, "costs")
	if err != nil || len(migratedRows) != 2 {
		t.Fatalf("expected 2 migrated rows in promoted module AppStorage, err=%v count=%d", err, len(migratedRows))
	}
	var kpi string
	if ok, err := promotedStorage.KVGetValue(ctx, "summary_kpi", &kpi); err != nil || !ok || kpi != "¥11,700" {
		t.Fatalf("expected migrated summary_kpi='¥11,700', ok=%v err=%v val=%q", ok, err, kpi)
	}
}
