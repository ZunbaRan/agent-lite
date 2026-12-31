package appbuilder

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestCompileBundleMultiFileConcurrentDeterminism(t *testing.T) {
	dist := ResolveBuilderDist()

	files := map[string]string{
		"styles.css": `.auto-root { box-sizing: border-box; }`,
		"css/z.css":  `.z-cls { color: #111; }`,
		"css/a.css":  `.a-cls { color: #222; }`,
		"css/m.css":  `.m-cls { color: #333; }`,
		"css/b.css":  `.b-cls { color: #444; }`,
	}

	var appImports strings.Builder
	appImports.WriteString(`import React from "react";` + "\n")
	appImports.WriteString(`import { db } from "@builder/sdk";` + "\n")
	appImports.WriteString(`import "./css/z.css";` + "\n")
	appImports.WriteString(`import "./css/a.css";` + "\n")

	var bodyEls strings.Builder
	const numMods = 12
	for i := 0; i < numMods; i++ {
		modName := fmt.Sprintf("Comp%02d", i)
		modFile := fmt.Sprintf("parts/%s.tsx", modName)
		cssImport := `./../css/m.css`
		if i%2 == 1 {
			cssImport = `./../css/b.css`
		}
		extraImport := ""
		if dist != "" {
			switch i % 3 {
			case 0:
				extraImport = `import * as d3 from "d3"; void d3;`
			case 1:
				extraImport = `import { Activity } from "lucide-react"; void Activity;`
			case 2:
				extraImport = `import { LineChart } from "recharts"; void LineChart;`
			}
		}
		files[modFile] = fmt.Sprintf(`
import React from "react";
import { ui } from "@builder/sdk";
import %q;
%s
export function %s() {
  void ui;
  return <span data-mod=%q>%s</span>;
}
`, cssImport, extraImport, modName, modName, modName)

		fmt.Fprintf(&appImports, "import { %s } from %q;\n", modName, "./"+strings.TrimSuffix(modFile, ".tsx"))
		fmt.Fprintf(&bodyEls, "<%s />", modName)
	}

	files["App.tsx"] = appImports.String() + fmt.Sprintf(`
export default function App() {
  void db;
  return <div className="a-cls b-cls m-cls z-cls">%s</div>;
}
`, bodyEls.String())

	bundle := SourceBundle{
		Title: "Concurrent Deterministic VFS Bundle",
		Entry: "App.tsx",
		Files: files,
	}

	baseline := CompileBundle(bundle, dist)
	if !baseline.OK {
		t.Fatalf("baseline CompileBundle failed: %s", baseline.FormatErrors())
	}

	// Verify CSS chunks are sorted deterministically by virtual path, followed by un-imported auto styles.css.
	idxA := strings.Index(baseline.CSS, "/* css/a.css */")
	idxB := strings.Index(baseline.CSS, "/* css/b.css */")
	idxM := strings.Index(baseline.CSS, "/* css/m.css */")
	idxZ := strings.Index(baseline.CSS, "/* css/z.css */")
	idxAuto := strings.Index(baseline.CSS, "/* styles.css */")
	if !(idxA >= 0 && idxA < idxB && idxB < idxM && idxM < idxZ && idxZ < idxAuto) {
		t.Fatalf("unexpected non-deterministic CSS ordering:\n%s", baseline.CSS)
	}

	const workers = 8
	const iters = 4
	var wg sync.WaitGroup
	errs := make(chan string, workers*iters)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				got := CompileBundle(bundle, dist)
				if !got.OK {
					errs <- "compile failed: " + got.FormatErrors()
					return
				}
				if got.CSS != baseline.CSS {
					errs <- fmt.Sprintf("non-deterministic CSS output:\ngot:\n%s\nwant:\n%s", got.CSS, baseline.CSS)
					return
				}
				if !slices.Equal(got.Imports, baseline.Imports) {
					errs <- fmt.Sprintf("non-deterministic Imports: got %v want %v", got.Imports, baseline.Imports)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
}

func TestServerHotReloadLockOrderAndEmbedSnapshotRace(t *testing.T) {
	srv, _ := newTestBuilderServer(t, func(AgentRequestEvent) {})
	ctx := context.Background()

	parentRes, _, err := srv.CreateOrUpdate(ctx, CreateOrUpdateInput{
		SessionID: "sess-p1",
		ProjectID: "proj-p1",
		Bundle: SourceBundle{
			Title: "Parent Shell",
			Entry: "App.tsx",
			Files: map[string]string{"App.tsx": `import React from "react"; export default function App(){ return <div>Parent</div>; }`},
		},
	})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	childRes, _, err := srv.CreateOrUpdate(ctx, CreateOrUpdateInput{
		SessionID: "sess-c1",
		ProjectID: "proj-c1",
		Bundle: SourceBundle{
			Title: "Child Widget v1",
			Entry: "App.tsx",
			Files: map[string]string{
				"App.tsx":    `import React from "react"; export default function App(){ return <div>Child v1</div>; }`,
				"styles.css": `.child { color: blue; }`,
			},
		},
	})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}

	parentTok := strings.TrimPrefix(parentRes.ViewURL, srv.Origin()+"/app/")
	childTok := strings.TrimPrefix(childRes.ViewURL, srv.Origin()+"/app/")

	// Mint embed grant from parent -> child.
	mintBody, _ := json.Marshal(map[string]any{
		"artifact_id":  childRes.ArtifactID,
		"root_session": "race-root-sess",
	})
	mintReq := httptest.NewRequest(http.MethodPost, "/_api/apps/"+parentTok+"/embed", bytes.NewReader(mintBody))
	mintReq.Header.Set("X-Builder-Token", parentTok)
	mintReq.Header.Set("Content-Type", "application/json")
	mintRec := httptest.NewRecorder()
	srv.ServeHTTP(mintRec, mintReq)
	if mintRec.Code != http.StatusOK {
		t.Fatalf("mint embed status=%d body=%s", mintRec.Code, mintRec.Body.String())
	}
	var mintOut map[string]any
	_ = json.Unmarshal(mintRec.Body.Bytes(), &mintOut)
	embedFramePath := mintOut["frame_url"].(string)

	var wg sync.WaitGroup

	// Writer 1: hot-reload child revisions (mutating sessionID, projectID, updatedAt, bundle, embedGrant snapshot).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 2; i <= 14; i++ {
			_, _, uerr := srv.CreateOrUpdate(ctx, CreateOrUpdateInput{
				ArtifactID: childRes.ArtifactID,
				SessionID:  fmt.Sprintf("sess-c%d", i),
				ProjectID:  fmt.Sprintf("proj-c%d", i),
				Bundle: SourceBundle{
					Title: fmt.Sprintf("Child Widget v%d", i),
					Entry: "App.tsx",
					Files: map[string]string{
						"App.tsx":    fmt.Sprintf(`import React from "react"; export default function App(){ return <div>Child v%d</div>; }`, i),
						"styles.css": fmt.Sprintf(`.child { padding: %dpx; }`, i),
					},
				},
			})
			if uerr != nil {
				t.Errorf("hot-reload v%d: %v", i, uerr)
				return
			}
		}
	}()

	// Writer 2: toggle LAN share & rotate share token concurrently (exercises s.mu -> m.mu lock order).
	wg.Add(1)
	go func() {
		defer wg.Done()
		roles := []string{"viewer", "commenter", "editor"}
		for i := 0; i < 20; i++ {
			_, serr := srv.EnableLANShare(childRes.ArtifactID, i%3 != 0, roles[i%len(roles)], i%4 == 0)
			if serr != nil {
				t.Errorf("EnableLANShare iter %d: %v", i, serr)
				return
			}
		}
	}()

	// Reader 1: hammer GET /embed/<token> concurrently while embedGrant snapshots are swapped.
	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				req := httptest.NewRequest(http.MethodGet, embedFramePath, nil)
				rec := httptest.NewRecorder()
				srv.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("GET %s status=%d", embedFramePath, rec.Code)
					return
				}
				if !strings.Contains(rec.Body.String(), "Child Widget v") {
					t.Errorf("unexpected embed HTML: %s", rec.Body.String())
					return
				}
			}
		}()
	}

	// Reader 2: hammer GetOpen / ListOpen / GetLANShare / /meta / /agent/request concurrently.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			_, _ = srv.GetOpen(childRes.ArtifactID)
			_ = srv.ListOpen()
			_, _ = srv.GetLANShare(childRes.ArtifactID)

			metaReq := httptest.NewRequest(http.MethodGet, "/_api/apps/"+childTok+"/meta", nil)
			metaReq.Header.Set("X-Builder-Token", childTok)
			metaRec := httptest.NewRecorder()
			srv.ServeHTTP(metaRec, metaReq)
			if metaRec.Code != http.StatusOK {
				t.Errorf("GET /meta status=%d", metaRec.Code)
				return
			}

			agReq := httptest.NewRequest(http.MethodPost, "/_api/apps/"+childTok+"/agent/request", strings.NewReader(`{"prompt":"ping","deliver":"draft"}`))
			agReq.Header.Set("X-Builder-Token", childTok)
			agRec := httptest.NewRecorder()
			srv.ServeHTTP(agRec, agReq)
			if agRec.Code != http.StatusOK {
				t.Errorf("POST /agent/request status=%d", agRec.Code)
				return
			}
		}
	}()

	wg.Wait()
}

func TestNestedEmbedTreeRootSessionBudgetAndBoundedEviction(t *testing.T) {
	srv, _ := newTestBuilderServer(t, nil)
	ctx := context.Background()

	mkApp := func(name string) (string, string) {
		t.Helper()
		res, _, err := srv.CreateOrUpdate(ctx, CreateOrUpdateInput{
			Bundle: SourceBundle{
				Title: name,
				Entry: "App.tsx",
				Files: map[string]string{"App.tsx": `import React from "react"; export default function App(){ return <div>` + name + `</div>; }`},
			},
		})
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		tok := strings.TrimPrefix(res.ViewURL, srv.Origin()+"/app/")
		return res.ArtifactID, tok
	}

	_, tokA := mkApp("Root-A")
	idB, _ := mkApp("Mid-B")
	idC, _ := mkApp("Mid-C")
	idD, _ := mkApp("Leaf-D")
	idE, _ := mkApp("Leaf-E")

	mint := func(callerTok, targetID, rootSess string) (int, map[string]any) {
		t.Helper()
		payload := map[string]any{"artifact_id": targetID}
		if rootSess != "" {
			payload["root_session"] = rootSess
		}
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/_api/apps/"+callerTok+"/embed", bytes.NewReader(raw))
		req.Header.Set("X-Builder-Token", callerTok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// 1. Multi-parent nested embed tree shares MaxEmbedFramesPerRoot (16) across the single root_session.
	const sharedRoot = "root-tree-alpha"
	code, outB := mint(tokA, idB, sharedRoot) // #1 (minted by A)
	if code != http.StatusOK {
		t.Fatalf("mint A->B failed: %d %+v", code, outB)
	}
	embTokB := outB["embed_token"].(string)

	code, outC := mint(embTokB, idC, "attempt-spoof-root") // #2 (minted by B; must inherit sharedRoot!)
	if code != http.StatusOK {
		t.Fatalf("mint B->C failed: %d %+v", code, outC)
	}
	embTokC := outC["embed_token"].(string)

	// Mint 7 more from B (B->D) and 7 more from C (C->D), reaching 2 + 7 + 7 = 16 total frames in sharedRoot.
	for i := 0; i < 7; i++ {
		if c, o := mint(embTokB, idD, ""); c != http.StatusOK {
			t.Fatalf("mint B->D #%d failed: %d %+v", i, c, o)
		}
		if c, o := mint(embTokC, idD, ""); c != http.StatusOK {
			t.Fatalf("mint C->D #%d failed: %d %+v", i, c, o)
		}
	}

	// Frame #17 anywhere in sharedRoot (even from C->E or A->E) MUST be rejected with 429 EMBED_BUDGET_EXCEEDED!
	code17Child, out17Child := mint(embTokC, idE, "another-spoof")
	if code17Child != http.StatusTooManyRequests || out17Child["code"] != "EMBED_BUDGET_EXCEEDED" {
		t.Fatalf("expected 429 EMBED_BUDGET_EXCEEDED on 17th nested frame in tree, got code=%d body=%+v", code17Child, out17Child)
	}
	code17Root, out17Root := mint(tokA, idE, sharedRoot)
	if code17Root != http.StatusTooManyRequests || out17Root["code"] != "EMBED_BUDGET_EXCEEDED" {
		t.Fatalf("expected 429 EMBED_BUDGET_EXCEEDED on 17th root frame in tree, got code=%d body=%+v", code17Root, out17Root)
	}

	// A brand-new root page session still gets its own fresh budget.
	if c, o := mint(tokA, idB, "root-tree-beta"); c != http.StatusOK {
		t.Fatalf("expected fresh root_session to succeed, got %d %+v", c, o)
	}

	// 2. Bounded growth of embedsByToken (<= MaxCachedEmbedGrants) and rootSessionCounts (<= MaxCachedRootSessions).
	var firstEvictedTok, latestTok string
	totalSessions := MaxCachedRootSessions + 40 // 168 root sessions * 4 grants each = 672 grants (> 512)
	for sIdx := 0; sIdx < totalSessions; sIdx++ {
		sess := fmt.Sprintf("bulk-root-%04d", sIdx)
		for gIdx := 0; gIdx < 4; gIdx++ {
			c, o := mint(tokA, idB, sess)
			if c != http.StatusOK {
				t.Fatalf("bulk mint sess=%s g=%d failed: %d %+v", sess, gIdx, c, o)
			}
			tok := o["embed_token"].(string)
			if firstEvictedTok == "" {
				firstEvictedTok = tok
			}
			latestTok = tok
		}
	}

	srv.mu.Lock()
	numGrants := len(srv.embedsByToken)
	numSessions := len(srv.rootSessionCounts)
	srv.mu.Unlock()

	if numGrants > MaxCachedEmbedGrants {
		t.Fatalf("embedsByToken exceeded cap: got %d > %d", numGrants, MaxCachedEmbedGrants)
	}
	if numSessions > MaxCachedRootSessions {
		t.Fatalf("rootSessionCounts exceeded cap: got %d > %d", numSessions, MaxCachedRootSessions)
	}

	// Oldest grant must have been evicted (401), while latest grant remains live (200).
	oldRec := httptest.NewRecorder()
	srv.ServeHTTP(oldRec, httptest.NewRequest(http.MethodGet, "/embed/"+firstEvictedTok, nil))
	if oldRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected evicted oldest embed token to return 401, got %d", oldRec.Code)
	}

	newRec := httptest.NewRecorder()
	srv.ServeHTTP(newRec, httptest.NewRequest(http.MethodGet, "/embed/"+latestTok, nil))
	if newRec.Code != http.StatusOK {
		t.Fatalf("expected newest embed token to return 200, got %d", newRec.Code)
	}
}
