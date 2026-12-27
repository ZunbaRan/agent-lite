package appbuilder

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentlite/internal/artifact"
	"agentlite/internal/modules"
	"agentlite/internal/pbhost"
	"agentlite/pkg/appkit"
)

func newTestBuilderServer(t *testing.T, onReq func(AgentRequestEvent)) (*Server, *artifact.Service) {
	t.Helper()
	root := t.TempDir()
	artSvc, err := artifact.Open(filepath.Join(root, "artifacts"))
	if err != nil {
		t.Fatalf("artifact.Open: %v", err)
	}
	t.Cleanup(func() { _ = artSvc.Close() })

	pb := pbhost.NewHost(filepath.Join(root, "pb_data"))
	pb.DisableSubprocess()

	srv, err := NewServer(ServerConfig{
		ArtifactService: artSvc,
		PBHost:          pb,
		DataDir:         filepath.Join(root, "builder_data"),
		OnAgentRequest:  onReq,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return srv, artSvc
}

func TestCompileMultiFileTSXOfflinePackagesAndSecurityGates(t *testing.T) {
	dist := ResolveBuilderDist()

	// 1. Valid multi-file React 18 TSX + Recharts + Three.js + D3 + Twind + CSS + @builder/sdk
	bundle := SourceBundle{
		Title: "Orbital Telemetry 3D Dashboard",
		Entry: "App.tsx",
		Files: map[string]string{
			"App.tsx": `
import React, { useState, useEffect } from "react";
import { db, FieldValue } from "@builder/sdk";
import { MetricCard } from "./components/MetricCard";
import "./styles.css";

export default function App() {
  const [rows, setRows] = useState<any[]>([]);
  useEffect(() => db.onSnapshot("telemetry", { orderBy: "-ts", limit: 20 }, setRows), []);
  return (
    <div className="p-6 space-y-4">
      <MetricCard label="Active Satellites" value={rows.length} onBump={() => db.update("counters", "main", { hits: FieldValue.increment(1) })} />
    </div>
  );
}
`,
			"components/MetricCard.tsx": `
import React from "react";
export function MetricCard({ label, value, onBump }: { label: string; value: number; onBump: () => void }) {
  return <button onClick={onBump} className="rounded-xl border px-4 py-3">{label}: {value}</button>;
}
`,
			"styles.css": `.custom-grid { display: grid; gap: 12px; }`,
		},
	}

	res := CompileBundle(bundle, dist)
	if !res.OK {
		t.Fatalf("CompileBundle unexpected failure: %s", res.FormatErrors())
	}
	if !strings.Contains(res.JS, "MetricCard") || !strings.Contains(res.CSS, ".custom-grid") {
		t.Fatalf("expected bundled component and CSS, got jsLen=%d cssLen=%d", len(res.JS), len(res.CSS))
	}

	// If builder-dist is installed on this host, verify Three.js + Recharts + D3 + Mermaid + Lucide imports compile too!
	if dist != "" {
		fullStack := SourceBundle{
			Title: "Full 32-Cap Offline Suite",
			Entry: "App.tsx",
			Files: map[string]string{
				"App.tsx": `
import React from "react";
import * as THREE from "three";
import { LineChart, Line, XAxis, YAxis, Tooltip } from "recharts";
import * as d3 from "d3";
import mermaid from "mermaid";
import { Activity } from "lucide-react";

export default function App() {
  const scene = new THREE.Scene();
  const scale = d3.scaleLinear().domain([0, 10]).range([0, 100]);
  return <div><Activity />{String(Boolean(scene && scale && LineChart && Line && XAxis && YAxis && Tooltip && mermaid))}</div>;
}
`,
			},
		}
		fres := CompileBundle(fullStack, dist)
		if !fres.OK {
			t.Fatalf("full offline vendor suite compile failed: %s", fres.FormatErrors())
		}
	}

	// 2. Remote CDN import MUST be rejected with offline hint
	cdnBundle := SourceBundle{
		Title: "Bad CDN",
		Entry: "App.tsx",
		Files: map[string]string{
			"App.tsx": `import confetti from "https://esm.sh/canvas-confetti"; export default function App(){ return <div/>; }`,
		},
	}
	cdnRes := CompileBundle(cdnBundle, dist)
	if cdnRes.OK || !strings.Contains(cdnRes.FormatErrors(), "forbidden in offline Builder sandbox") {
		t.Fatalf("expected remote CDN import rejection, got ok=%v err=%s", cdnRes.OK, cdnRes.FormatErrors())
	}

	// 3. Syntax error MUST return exact file & line diagnostic for LLM self-repair
	broken := SourceBundle{
		Title: "Syntax Error",
		Entry: "App.tsx",
		Files: map[string]string{
			"App.tsx": "import React from 'react';\nexport default function App() {\n  return <div><span>unclosed</div>;\n}\n",
		},
	}
	bRes := CompileBundle(broken, dist)
	if bRes.OK || len(bRes.Errors) == 0 || bRes.Errors[0].Line == 0 {
		t.Fatalf("expected line-accurate syntax diagnostic, got %+v", bRes)
	}
}

func TestReactiveSQLiteOptimisticTransactionsOnSnapshotAndRevisionRollback(t *testing.T) {
	var woken atomic.Int32
	var lastPrompt atomic.Value
	srv, _ := newTestBuilderServer(t, func(ev AgentRequestEvent) {
		woken.Add(1)
		lastPrompt.Store(ev)
	})
	ctx := context.Background()

	// 1. Create v1 micro-app with data lineage provenance
	openV1, _, err := srv.CreateOrUpdate(ctx, CreateOrUpdateInput{
		SessionID: "sess-alpha",
		Bundle: SourceBundle{
			AppID: "case-budget-tracker",
			Title: "案件预算追踪器 v1",
			Entry: "App.tsx",
			Files: map[string]string{
				"App.tsx": `import React from "react"; export default function App(){ return <h1>Budget v1</h1>; }`,
			},
			Provenance: []ProvenanceSource{{
				Label: "案件费用台账.xlsx",
				Range: "Sheet1!A2:F48",
				Note:  "初始导入 46 条费用记录",
			}},
		},
	})
	if err != nil {
		t.Fatalf("CreateOrUpdate v1: %v", err)
	}

	tok := strings.TrimPrefix(openV1.ViewURL, srv.Origin()+"/app/")
	apiBase := srv.Origin() + "/_api/apps/" + tok
	client := &http.Client{Timeout: 5 * time.Second}

	doAPI := func(method, path string, body any, wantStatus int) map[string]any {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, apiBase+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Builder-Token", tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != wantStatus {
			t.Fatalf("%s %s status=%d want=%d body=%s", method, path, resp.StatusCode, wantStatus, string(raw))
		}
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return out
	}

	// 2. Subscribe to SSE onSnapshot stream BEFORE writing data
	sseCtx, cancelSSE := context.WithCancel(ctx)
	defer cancelSSE()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, apiBase+"/db/stream?token="+tok, nil)
	sseResp, err := client.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE connect: %v", err)
	}
	defer sseResp.Body.Close()
	sseEvents := make(chan DBChangeEvent, 8)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data: ") {
				var ev DBChangeEvent
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil {
					sseEvents <- ev
				}
			}
		}
	}()

	// 3. Atomic writeBatch + FieldValue operators (increment, arrayUnion, serverTimestamp)
	doAPI(http.MethodPost, "/db/write", map[string]any{
		"ops": []map[string]any{
			{"op": "set", "collection": "budgets", "id": "b1", "data": map[string]any{"category": "诉讼费", "amount": 1000, "tags": []string{"core"}}},
			{"op": "set", "collection": "budgets", "id": "b2", "data": map[string]any{"category": "鉴定费", "amount": 450, "tags": []string{"expert"}}},
			{"op": "update", "collection": "budgets", "id": "b1", "data": map[string]any{
				"amount": map[string]any{"$op": "increment", "by": 250},
				"tags":   map[string]any{"$op": "arrayUnion", "values": []string{"verified", "core"}},
				"ts":     map[string]any{"$op": "serverTimestamp"},
			}},
		},
	}, http.StatusOK)

	select {
	case ev := <-sseEvents:
		if len(ev.Collections) == 0 || ev.Collections[0] != "budgets" {
			t.Fatalf("unexpected SSE event: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE onSnapshot event")
	}

	// Verify FieldValue.increment (1000 + 250 = 1250) and structured query filtering
	gotB1 := doAPI(http.MethodGet, "/db/get?collection=budgets&id=b1", nil, http.StatusOK)
	recB1 := gotB1["record"].(map[string]any)
	etagB1 := gotB1["etag"].(string)
	if recB1["amount"].(float64) != 1250 {
		t.Fatalf("expected amount=1250 after increment, got %v", recB1["amount"])
	}

	// 4. Optimistic runTransaction: succeed with current etag, fail 409 Conflict with stale etag!
	doAPI(http.MethodPost, "/db/tx", map[string]any{
		"read_set": []map[string]any{{"kind": "record", "collection": "budgets", "id": "b1", "etag": etagB1}},
		"ops":      []map[string]any{{"op": "update", "collection": "budgets", "id": "b1", "data": map[string]any{"amount": 1500}}},
	}, http.StatusOK)

	// Re-using old etagB1 must now return 409 TX_CONFLICT and roll back all writes!
	conflictOut := doAPI(http.MethodPost, "/db/tx", map[string]any{
		"read_set": []map[string]any{{"kind": "record", "collection": "budgets", "id": "b1", "etag": etagB1}},
		"ops":      []map[string]any{{"op": "update", "collection": "budgets", "id": "b1", "data": map[string]any{"amount": 99999}}},
	}, http.StatusConflict)
	if conflictOut["code"] != "TX_CONFLICT" {
		t.Fatalf("expected TX_CONFLICT, got %+v", conflictOut)
	}

	// 5. Update UI to v2, then restore v1 -> verify all SQLite records remain 100% intact!
	openV2, _, err := srv.CreateOrUpdate(ctx, CreateOrUpdateInput{
		ArtifactID: openV1.ArtifactID,
		Bundle: SourceBundle{
			Title: "案件预算追踪器 v2",
			Entry: "App.tsx",
			Files: map[string]string{
				"App.tsx": `import React from "react"; export default function App(){ return <h1>Budget v2 Chart</h1>; }`,
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateOrUpdate v2: %v", err)
	}
	if openV2.DataSpaceID != openV1.DataSpaceID || openV2.RevisionNumber != 2 {
		t.Fatalf("DataSpaceID drifted across update: v1=%s v2=%s rev=%d", openV1.DataSpaceID, openV2.DataSpaceID, openV2.RevisionNumber)
	}

	diffRes := doAPI(http.MethodGet, "/diff?from="+openV1.RevisionID+"&to="+openV2.RevisionID, nil, http.StatusOK)
	if !strings.Contains(diffRes["diff"].(string), "-import React from \"react\"; export default function App(){ return <h1>Budget v1</h1>; }") {
		t.Fatalf("unexpected revision diff: %s", diffRes["diff"])
	}

	// Restore back to v1 via Viewer Shell API
	doAPI(http.MethodPost, "/restore", map[string]any{"revision_id": openV1.RevisionID}, http.StatusOK)

	// Query SQLite records after source rollback -> b1=1500 and b2=450 MUST still be there!
	qOut := doAPI(http.MethodPost, "/db/query", map[string]any{
		"collection": "budgets",
		"where":      []map[string]any{{"field": "amount", "op": ">=", "value": 400}},
		"orderBy":    "-amount",
	}, http.StatusOK)
	rows := qOut["records"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["amount"].(float64) != 1500 {
		t.Fatalf("SQLite records lost or misordered after source rollback: %+v", rows)
	}

	// 6. FormData binary blob upload & readback
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, _ := mw.CreateFormFile("file", "exhibit.txt")
	_, _ = fw.Write([]byte("confidential exhibit payload"))
	_ = mw.Close()
	bReq, _ := http.NewRequest(http.MethodPost, apiBase+"/blobs", &mpBuf)
	bReq.Header.Set("X-Builder-Token", tok)
	bReq.Header.Set("Content-Type", mw.FormDataContentType())
	bResp, err := client.Do(bReq)
	if err != nil || bResp.StatusCode != http.StatusOK {
		t.Fatalf("blob upload failed: %v status=%v", err, bResp)
	}
	var blobMeta map[string]any
	_ = json.NewDecoder(bResp.Body).Decode(&blobMeta)
	bResp.Body.Close()

	dlResp, err := client.Get(srv.Origin() + blobMeta["url"].(string))
	if err != nil || dlResp.StatusCode != http.StatusOK {
		t.Fatalf("blob download failed: %v", err)
	}
	dlBytes, _ := io.ReadAll(dlResp.Body)
	dlResp.Body.Close()
	if string(dlBytes) != "confidential exhibit payload" {
		t.Fatalf("blob payload mismatch: %q", string(dlBytes))
	}

	// 7. LAN Share /s/<token> role enforcement + @Agent wakeup + .almod v3 promotion
	shareOut := doAPI(http.MethodPost, "/share", map[string]any{"enabled": true, "role": "commenter"}, http.StatusOK)
	localShareURL := shareOut["local_url"].(string)
	shareTok := strings.TrimPrefix(localShareURL, srv.Origin()+"/s/")

	// Guest commenter cannot write SQLite records (403), CAN post @Agent comment (delivers as safe draft!)
	gReq, _ := http.NewRequest(http.MethodPost, srv.Origin()+"/_api/apps/"+shareTok+"/db/write", strings.NewReader(`{"ops":[]}`))
	gReq.Header.Set("X-Builder-Token", shareTok)
	gReq.Header.Set("Content-Type", "application/json")
	gResp, _ := client.Do(gReq)
	gResp.Body.Close()
	if gResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for commenter db/write, got %d", gResp.StatusCode)
	}

	cReq, _ := http.NewRequest(http.MethodPost, srv.Origin()+"/_api/apps/"+shareTok+"/comments", strings.NewReader(`{"author":"李律师","text":"@Agent 请增加按月汇总柱状图"}`))
	cReq.Header.Set("X-Builder-Token", shareTok)
	cReq.Header.Set("Content-Type", "application/json")
	cResp, _ := client.Do(cReq)
	cResp.Body.Close()
	if cResp.StatusCode != http.StatusOK || woken.Load() != 1 {
		t.Fatalf("expected @Agent comment wakeup, status=%d woken=%d", cResp.StatusCode, woken.Load())
	}
	if ev := lastPrompt.Load().(AgentRequestEvent); ev.Deliver != "draft" {
		t.Fatalf("guest @Agent comment must deliver as draft, got %q", ev.Deliver)
	}

	// 8. Controlled sub-Artifact embed.render() endpoint & max depth limit
	embResp, err := client.Get(srv.Origin() + "/embed/" + openV1.ArtifactID + "?depth=1")
	if err != nil || embResp.StatusCode != http.StatusOK {
		t.Fatalf("embed endpoint failed: %v", err)
	}
	embResp.Body.Close()
	deepResp, _ := client.Get(srv.Origin() + "/embed/" + openV1.ArtifactID + "?depth=3")
	deepResp.Body.Close()
	if deepResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected depth=3 rejection, got %d", deepResp.StatusCode)
	}

	// 9. 1-Click Promotion to .almod v3 Dynamic Module -> verify modules.ParseManifest!
	promOut := doAPI(http.MethodPost, "/promote", map[string]any{}, http.StatusOK)
	modDir := promOut["dir"].(string)
	rawManifest, err := os.ReadFile(filepath.Join(modDir, "module.json"))
	if err != nil {
		t.Fatalf("read promoted module.json: %v", err)
	}
	parsedManifest, err := modules.ParseManifest(rawManifest)
	if err != nil {
		t.Fatalf("promoted .almod v3 manifest invalid: %v", err)
	}
	if parsedManifest.SchemaVersion != 3 || len(parsedManifest.Controls) == 0 {
		t.Fatalf("expected schema_version=3 with detachable KPI control, got %+v", parsedManifest)
	}

	// Verify promoted .almod v3 module migrated collection rows into BOTH pbhost collection table AND KV "col:budgets" for WebView adapter!
	promotedStore := appkit.NewAppStorage(srv.pb, promOut["module_id"].(string))
	var migratedColRows []map[string]any
	foundKVCol, err := promotedStore.KVGetValue(ctx, "col:budgets", &migratedColRows)
	if err != nil || !foundKVCol || len(migratedColRows) != 2 {
		t.Fatalf("expected 2 migrated rows in promoted KV col:budgets, found=%v len=%d err=%v", foundKVCol, len(migratedColRows), err)
	}
}

func TestOfflineRuntimeESMStaticImportsAndSDKCollectionAPI(t *testing.T) {
	dist := ResolveBuilderDist()
	for spec, file := range KnownOfflinePackages {
		raw, ok := ReadRuntimeAsset(dist, file)
		if !ok {
			if dist == "" && (spec == "recharts" || spec == "three" || spec == "d3" || spec == "mermaid" || spec == "lucide-react" || spec == "lucide") {
				continue
			}
			t.Fatalf("missing runtime asset for %s (%s)", spec, file)
		}
		src := string(raw)
		if strings.Contains(src, "Dynamic require of") && !strings.Contains(src, "const __cjs_ext_map__=") {
			t.Fatalf("runtime asset %s (%s) contains unbridged CommonJS dynamic require shim that will crash in browser ESM", spec, file)
		}
	}

	sdkRaw, ok := ReadRuntimeAsset(dist, "builder-sdk.mjs")
	if !ok {
		t.Fatal("missing builder-sdk.mjs")
	}
	sdkStr := string(sdkRaw)
	for _, needle := range []string{"collection(name)", "createCollectionRef(", "docs: { value: rows", "typeof specOrId === \"string\""} {
		if !strings.Contains(sdkStr, needle) {
			t.Fatalf("builder-sdk.mjs missing expected SDK capability %q", needle)
		}
	}
}
