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

func TestOfflineEmbeddedLucideAndRechartsWithoutDistDir(t *testing.T) {
	// Simulate a completely fresh machine with zero ~/.agent_lite/builder-dist (distDir == "").
	avail := RuntimeAvailability("")
	for _, mustPkg := range []string{"react", "react/jsx-runtime", "react-dom", "react-dom/client", "twind", "lucide-react", "lucide", "recharts", "@builder/sdk"} {
		if !avail[mustPkg] {
			t.Fatalf("expected %q to be available 100%% offline without external builder-dist, got availability=%v", mustPkg, avail)
		}
	}

	bundle := SourceBundle{
		AppID: "fresh-host-bi-dashboard",
		Title: "Fresh Host Offline BI Dashboard",
		Entry: "App.tsx",
		Files: map[string]string{
			"App.tsx": `
import React from "react";
import { Sparkles, TrendingUp } from "lucide-react";
import { ResponsiveContainer, AreaChart, Area, XAxis, YAxis, Tooltip } from "recharts";

const data = [{ day: "Mon", kpi: 42 }, { day: "Tue", kpi: 68 }];

export default function App() {
  return (
    <div className="p-4">
      <h1><Sparkles /> <TrendingUp /> Revenue</h1>
      <ResponsiveContainer width="100%" height={240}>
        <AreaChart data={data}>
          <XAxis dataKey="day" />
          <YAxis />
          <Tooltip />
          <Area type="monotone" dataKey="kpi" stroke="#3b82f6" fill="#93c5fd" />
        </AreaChart>
      </ResponsiveContainer>
    </div>
  );
}
`,
		},
	}

	comp := CompileBundle(bundle, "")
	if !comp.OK {
		t.Fatalf("expected zero-distDir compile of lucide-react + recharts to succeed, got: %s", comp.FormatErrors())
	}

	// Verify .almod promotion also unpacks decompressed lucide-react.mjs and recharts.mjs with distDir == "".
	tmp := t.TempDir()
	outDir := filepath.Join(tmp, "mod_out")
	archivePath := filepath.Join(tmp, "fresh-host-bi-dashboard.almod")
	exp, err := ExportBundleToModuleDirVersioned(bundle, "", outDir, archivePath, "1.0.0")
	if err != nil {
		t.Fatalf("ExportBundleToModuleDirVersioned without distDir failed: %v", err)
	}
	for _, rtFile := range []string{"react.mjs", "react-dom.mjs", "twind.mjs", "lucide-react.mjs", "recharts.mjs"} {
		st, err := os.Stat(filepath.Join(exp.Dir, "web", "runtime", rtFile))
		if err != nil || st.Size() < 1024 {
			t.Fatalf("expected decompressed %s in exported .almod runtime, err=%v", rtFile, err)
		}
	}
	inst := modules.NewInstaller(filepath.Join(tmp, "installed_mods"), filepath.Join(tmp, "mod_data"), "0.13.0", nil, nil)
	rec, err := inst.InstallFromArchive(archivePath, modules.InstallOptions{SourceKind: modules.SourceLocalZip})
	if err != nil || rec.Version != "1.0.0" {
		t.Fatalf("InstallFromArchive of offline-exported .almod failed: rec=%+v err=%v", rec, err)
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
	if cResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for @Agent comment, got %d", cResp.StatusCode)
	}
	for i := 0; i < 40 && woken.Load() < 1; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if woken.Load() != 1 {
		t.Fatalf("expected @Agent comment wakeup, woken=%d", woken.Load())
	}
	if ev := lastPrompt.Load().(AgentRequestEvent); ev.Deliver != "send" {
		t.Fatalf("LAN @Agent comment must wake Agent directly (aligned with Artifacts Studio), got %q", ev.Deliver)
	}

	// Programmatic ui.requestAgent() (/agent/request) from a guest token must still cap Deliver at "draft"!
	arReq, _ := http.NewRequest(http.MethodPost, srv.Origin()+"/_api/apps/"+shareTok+"/agent/request", strings.NewReader(`{"prompt":"silent trigger","deliver":"send"}`))
	arReq.Header.Set("X-Builder-Token", shareTok)
	arReq.Header.Set("Content-Type", "application/json")
	arResp, _ := client.Do(arReq)
	arResp.Body.Close()
	if arResp.StatusCode != http.StatusOK || lastPrompt.Load().(AgentRequestEvent).Deliver != "draft" {
		t.Fatalf("expected programmatic guest /agent/request to downgrade deliver to draft")
	}

	// 8. Server-minted multi-level loop-free sub-Artifact embed.render():
	//    - Bare unauthenticated GET /embed/<artifactID> must be rejected (401)
	//    - Direct self-cycle (A -> A) must be rejected (409 EMBED_CYCLE)
	//    - 4-level non-cyclic DAG (A -> B -> C -> D) and diamond (B->D, C->D) must succeed
	//    - Indirect multi-hop cycle (A -> B -> C -> A) must be rejected (409 EMBED_CYCLE)
	//    - LAN commenter/viewer parent cannot escalate to editor on embedded child!
	unauthEmb, err := client.Get(srv.Origin() + "/embed/" + openV1.ArtifactID)
	if err != nil {
		t.Fatalf("unauth embed probe: %v", err)
	}
	unauthEmb.Body.Close()
	if unauthEmb.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated bare /embed/<id>, got %d", unauthEmb.StatusCode)
	}

	selfCycle := doAPI(http.MethodPost, "/embed", map[string]any{"artifact_id": openV1.ArtifactID}, http.StatusConflict)
	if selfCycle["code"] != "EMBED_CYCLE" {
		t.Fatalf("expected EMBED_CYCLE for A -> A, got %+v", selfCycle)
	}

	mkChild := func(title string) OpenAppResult {
		res, _, cerr := srv.CreateOrUpdate(ctx, CreateOrUpdateInput{
			Bundle: SourceBundle{
				Title: title,
				Entry: "App.tsx",
				Files: map[string]string{"App.tsx": `import React from "react"; export default function App(){ return <div>` + title + `</div>; }`},
			},
		})
		if cerr != nil {
			t.Fatalf("create child %s: %v", title, cerr)
		}
		return res
	}
	appB := mkChild("Level1-B")
	appC := mkChild("Level2-C")
	appD := mkChild("Level3-D")

	mintWithToken := func(pTok, targetID string, wantStatus int) map[string]any {
		raw, _ := json.Marshal(map[string]any{"artifact_id": targetID, "root_session": "test-root-sess"})
		req, _ := http.NewRequest(http.MethodPost, srv.Origin()+"/_api/apps/"+pTok+"/embed", bytes.NewReader(raw))
		req.Header.Set("X-Builder-Token", pTok)
		req.Header.Set("Content-Type", "application/json")
		resp, derr := client.Do(req)
		if derr != nil {
			t.Fatalf("mint embed %s -> %s: %v", pTok, targetID, derr)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != wantStatus {
			t.Fatalf("mint %s -> %s: status=%d want=%d body=%+v", pTok, targetID, resp.StatusCode, wantStatus, out)
		}
		return out
	}

	// 4-level chain: A (openV1) -> B (depth 1) -> C (depth 2) -> D (depth 3)
	tB := mintWithToken(tok, appB.ArtifactID, http.StatusOK)
	embTokB := tB["embed_token"].(string)
	embResp, err := client.Get(srv.Origin() + tB["frame_url"].(string))
	if err != nil || embResp.StatusCode != http.StatusOK {
		t.Fatalf("GET minted /embed/<tok> failed: %v status=%v", err, embResp)
	}
	embResp.Body.Close()

	tC := mintWithToken(embTokB, appC.ArtifactID, http.StatusOK)
	embTokC := tC["embed_token"].(string)
	if int(tC["depth"].(float64)) != 2 {
		t.Fatalf("expected depth=2 on C, got %v", tC["depth"])
	}

	tD := mintWithToken(embTokC, appD.ArtifactID, http.StatusOK)
	if int(tD["depth"].(float64)) != 3 {
		t.Fatalf("expected depth=3 on D (multi-level >2 supported!), got %v", tD["depth"])
	}

	// Diamond DAG: B also embeds D directly -> allowed (no cycle!)
	_ = mintWithToken(embTokB, appD.ArtifactID, http.StatusOK)

	// Multi-hop cycle: C tries to embed A (A -> B -> C -> A) or B (A -> B -> C -> B) -> 409 EMBED_CYCLE!
	cycCA := mintWithToken(embTokC, openV1.ArtifactID, http.StatusConflict)
	if cycCA["code"] != "EMBED_CYCLE" {
		t.Fatalf("expected EMBED_CYCLE on A->B->C->A, got %+v", cycCA)
	}
	cycCB := mintWithToken(embTokC, appB.ArtifactID, http.StatusConflict)
	if cycCB["code"] != "EMBED_CYCLE" {
		t.Fatalf("expected EMBED_CYCLE on A->B->C->B, got %+v", cycCB)
	}

	// Role ceiling: LAN guest commenter shareTok minting child B MUST be capped at "viewer" (cannot write child DB!)
	guestEmbedB := mintWithToken(shareTok, appB.ArtifactID, http.StatusOK)
	if guestEmbedB["role"] != "viewer" {
		t.Fatalf("expected LAN commenter embed role capped at viewer, got %v", guestEmbedB["role"])
	}
	guestEmbTok := guestEmbedB["embed_token"].(string)
	gwReq, _ := http.NewRequest(http.MethodPost, srv.Origin()+"/_api/apps/"+guestEmbTok+"/db/write", strings.NewReader(`{"ops":[]}`))
	gwReq.Header.Set("X-Builder-Token", guestEmbTok)
	gwReq.Header.Set("Content-Type", "application/json")
	gwResp, _ := client.Do(gwReq)
	gwResp.Body.Close()
	if gwResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on LAN guest embedded child db/write, got %d", gwResp.StatusCode)
	}

	// Numeric-string query fidelity: "007" must NOT match "7" or "7.0"!
	doAPI(http.MethodPost, "/db/write", map[string]any{
		"ops": []map[string]any{
			{"op": "create", "collection": "codes", "id": "c1", "data": map[string]any{"code": "007"}},
			{"op": "create", "collection": "codes", "id": "c2", "data": map[string]any{"code": "7"}},
		},
	}, http.StatusOK)
	codeQ := doAPI(http.MethodPost, "/db/query", map[string]any{
		"collection": "codes",
		"where":      []map[string]any{{"field": "code", "op": "==", "value": "007"}},
	}, http.StatusOK)
	if gotCodes := codeQ["records"].([]any); len(gotCodes) != 1 {
		t.Fatalf("numeric string coercion bug: expected only '007' to match, got %+v", gotCodes)
	}

	// Getter recompile guard: GetLANShare / Comments / TraceEvents on mounted app must NOT trigger extra compiles!
	evsBefore, _, _ := srv.TraceEvents(openV1.ArtifactID)
	compCountBefore := 0
	for _, ev := range evsBefore {
		if ev.Kind == "compile" {
			compCountBefore++
		}
	}
	_, _ = srv.GetLANShare(openV1.ArtifactID)
	_, _ = srv.Comments(openV1.ArtifactID)
	evsAfter, _, _ := srv.TraceEvents(openV1.ArtifactID)
	compCountAfter := 0
	for _, ev := range evsAfter {
		if ev.Kind == "compile" {
			compCountAfter++
		}
	}
	if compCountAfter != compCountBefore {
		t.Fatalf("read-only getters triggered spurious esbuild recompiles: %d -> %d", compCountBefore, compCountAfter)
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
	if err := modules.ValidateManifest(parsedManifest, map[string]bool{BuiltinModuleID: true}); err != nil {
		t.Fatalf("promoted .almod v3 manifest failed ValidateManifest: %v", err)
	}
	if gotID := sanitizePromotedModuleID("2026_Budget_Workbench", "app"); strings.Contains(gotID, "_") || gotID != "2026-budget-workbench" {
		t.Fatalf("sanitizePromotedModuleID kept underscore: %q", gotID)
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

func TestStudioAlignedAnchoredCommentsAndRedPenWakeup(t *testing.T) {
	ctx := context.Background()
	var wakeEvents []AgentRequestEvent
	var wakeCh = make(chan AgentRequestEvent, 8)
	srv, _ := newTestBuilderServer(t, func(ev AgentRequestEvent) {
		wakeEvents = append(wakeEvents, ev)
		wakeCh <- ev
	})

	appRes, _, err := srv.CreateOrUpdate(ctx, CreateOrUpdateInput{
		SessionID: "sess-anchored",
		Bundle: SourceBundle{
			AppID: "anchored-review-demo",
			Title: "营收预测仪表盘",
			Files: map[string]string{
				"App.tsx": `import React from "react"; export default function App() { return <button id="export-csv">导出报表</button>; }`,
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateOrUpdate: %v", err)
	}
	ownerTok := strings.TrimPrefix(appRes.ViewURL, srv.Origin()+"/app/")
	if strings.ContainsAny(ownerTok, "_-") {
		t.Fatalf("owner token must be pure alphanumeric so Markdown auto-linkers never truncate trailing underscores, got %q", ownerTok)
	}
	lanShareDefault, err := srv.EnableLANShare(appRes.ArtifactID, true, "", false)
	if err != nil {
		t.Fatalf("EnableLANShare default role: %v", err)
	}
	if shareStatus, _ := srv.GetLANShare(appRes.ArtifactID); shareStatus.Role != "editor" || strings.ContainsAny(strings.TrimPrefix(lanShareDefault, "http://"), "_-") {
		t.Fatalf("expected default interactive share role='editor' and punctuation-free share URL, got status=%+v url=%s", shareStatus, lanShareDefault)
	}
	apiBase := srv.Origin() + "/_api/apps/" + ownerTok
	client := &http.Client{Timeout: 5 * time.Second}

	// 1. Shared Studio lo-comments assets & viewer shell markup must be served cleanly
	for _, path := range []string{"/_lan/lo-comments.js", "/_lan/lo-comments.css", "/app/" + ownerTok} {
		resp, gerr := client.Get(srv.Origin() + path)
		if gerr != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s failed: err=%v status=%v", path, gerr, resp)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if path == "/app/"+ownerTok && !strings.Contains(string(body), "data-rmode=\"inspect\"") {
			t.Fatalf("viewer shell missing Studio-aligned inspect mode switcher")
		}
	}

	doJSON := func(method, path string, payload any) map[string]any {
		t.Helper()
		var body io.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			body = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, apiBase+path, body)
		req.Header.Set("X-Builder-Token", ownerTok)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, rerr := client.Do(req)
		if rerr != nil {
			t.Fatalf("%s %s: %v", method, path, rerr)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s %s status=%d body=%s", method, path, resp.StatusCode, string(raw))
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}

	// 2. Create anchored red-pen + nested element comment with @Agent -> extracts PNG & attaches ImagePaths + DOM selector
	const tinyPNG = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
	created := doJSON(http.MethodPost, "/comments/create", map[string]any{
		"author": "林总监",
		"input": map[string]any{
			"anchor": "子应用:KPI微件 · button#export-csv",
			"label":  "子应用 · button#export-csv",
			"detail": "导出报表",
			"location": map[string]any{
				"selector":        "#export-csv",
				"embedArtifactId": "art_child_kpi",
				"embedTitle":      "KPI微件",
				"rect":            map[string]any{"x": 120, "y": 48, "w": 96, "h": 34},
				"htmlSnippet":     `<button id="export-csv">导出报表</button>`,
			},
			"text": "@Agent 请把这个导出按钮改成主色并支持导出 XLSX",
			"annotation": map[string]any{
				"version": 1,
				"picture": map[string]any{
					"png":    tinyPNG,
					"width":  240,
					"height": 140,
				},
			},
		},
	})
	thMap := created["thread"].(map[string]any)
	tid := thMap["id"].(string)
	msgs := thMap["messages"].([]any)
	mid := msgs[0].(map[string]any)["id"].(string)

	var wake1 AgentRequestEvent
	select {
	case wake1 = <-wakeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for anchored @Agent wake event")
	}
	if wake1.Deliver != "send" || wake1.ThreadID != tid || len(wake1.ImagePaths) != 1 {
		t.Fatalf("unexpected wake1 event: %+v", wake1)
	}
	for _, want := range []string{"#export-csv", "art_child_kpi", "导出报表", "comments_reply", tid} {
		if !strings.Contains(wake1.Prompt, want) {
			t.Fatalf("wake1.Prompt missing %q:\n%s", want, wake1.Prompt)
		}
	}

	// Verify GET /_api/comments/asset serves the extracted marked.png cleanly using ?token=
	assetURL := apiBase + "/_api/comments/asset?thread=" + tid + "&message=" + mid + "&file=marked.png&token=" + ownerTok
	aResp, err := client.Get(assetURL)
	if err != nil || aResp.StatusCode != http.StatusOK {
		t.Fatalf("GET comment asset failed: err=%v status=%v", err, aResp)
	}
	aBytes, _ := io.ReadAll(aResp.Body)
	aResp.Body.Close()
	if len(aBytes) < 20 || aResp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("unexpected PNG asset: len=%d ct=%s", len(aBytes), aResp.Header.Get("Content-Type"))
	}

	// 3. Agent replies & resolves thread via ReplyCommentThread -> status becomes resolved & agent.status == replied
	resTrue := true
	repliedTh, err := srv.ReplyCommentThread(appRes.ArtifactID, tid, "Agent", "已将按钮改为品牌主色并新增 XLSX 导出。", &resTrue)
	if err != nil {
		t.Fatalf("ReplyCommentThread: %v", err)
	}
	if repliedTh.Status != "resolved" || len(repliedTh.Messages) != 2 || repliedTh.Agent == nil || repliedTh.Agent.Status != "replied" {
		t.Fatalf("unexpected replied thread state: %+v", repliedTh)
	}

	// 4. Follow-up human reply mentioning @Agent reopens resolved thread and carries full conversation history
	_ = doJSON(http.MethodPost, "/comments/reply", map[string]any{
		"threadId": tid,
		"author":   "林总监",
		"text":     "@Agent 再加一个快捷键 Cmd+E",
	})
	var wake2 AgentRequestEvent
	select {
	case wake2 = <-wakeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for follow-up thread reply wake event")
	}
	if !strings.Contains(wake2.Prompt, "已将按钮改为品牌主色") || !strings.Contains(wake2.Prompt, "Cmd+E") {
		t.Fatalf("wake2.Prompt missing full thread history:\n%s", wake2.Prompt)
	}
	openThreads, err := srv.CommentThreads(appRes.ArtifactID, false)
	if err != nil || len(openThreads) != 1 || openThreads[0].Status != "open" {
		t.Fatalf("expected follow-up @Agent reply to reopen thread, got %+v err=%v", openThreads, err)
	}
}

