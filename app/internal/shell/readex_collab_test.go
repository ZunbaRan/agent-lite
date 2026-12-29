package shell

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	"agentlite/internal/modules/appbuilder"
	"agentlite/internal/project"
)

func TestReadexMultiplayerFollowVsExploreAloneAndLocalPassport(t *testing.T) {
	e, ct, ws, tab := openReadexUXWorkspace(t)

	// 1. Local Passport SaveProfile sets real authorship (@xiaolin / 小林) on local projects!
	pp, err := e.s.SaveLocalPassportProfile("小林", "", "#3FA796")
	if err != nil || pp == nil || !pp.Onboarded || pp.PreferredHandle != "xiaolin" {
		t.Fatalf("SaveLocalPassportProfile failed: pp=%+v err=%v", pp, err)
	}
	me := e.s.shellLocalMember()
	if me.Handle != "xiaolin" || me.DisplayName != "小林" || me.UID != pp.PersonID {
		t.Fatalf("expected shellLocalMember to reflect onboarded passport, got %+v", me)
	}

	// 2. Start LAN Co-Reading on the Readex workspace & verify zero-install Web portal!
	sess, webURL, err := e.s.StartReadexLANShare(ws)
	if err != nil || sess == nil || webURL == "" {
		t.Fatalf("StartReadexLANShare: sess=%+v url=%q err=%v", sess, webURL, err)
	}
	defer e.s.StopReadexLANShare(ws.ID)
	settle(ct)

	if !ct.HasText("跟随讲解") {
		t.Fatalf("expected Follow pill in Readex top bar when co-reading is active")
	}

	// Unauthorized request without token fails closed (401)
	rawNoTok := strings.Split(webURL, "?")[0]
	unauthResp, err := http.Get(rawNoTok)
	if err != nil {
		t.Fatalf("GET unauthorized web collab: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without share token, got %d", unauthResp.StatusCode)
	}

	// Authorized zero-install Web Guest URL renders live HTML portal
	okResp, err := http.Get(webURL)
	if err != nil {
		t.Fatalf("GET authorized web collab: %v", err)
	}
	htmlBytes, _ := io.ReadAll(okResp.Body)
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK || !strings.Contains(string(htmlBytes), "Intelligent UI 免安装共读") {
		t.Fatalf("expected zero-install web collab HTML, status=%d", okResp.StatusCode)
	}

	// 3. Follow Mode ON: remote slider update from teammate @bob updates local <Lab> live!
	inst := e.s.readexLabInstance(ws.ID, tab)
	if !e.s.ApplyRemoteReadexLabValues(ws.ID, tab.ID, "bob", map[string]any{"g": 1.3}) {
		t.Fatal("expected remote lab values to apply in Follow mode")
	}
	settle(ct)
	if gv, _ := inst.GetValue("g"); math.Abs(gv.AsFloat()-1.3) > 1e-9 {
		t.Fatalf("expected g=1.3 in Follow mode, got %v", gv.AsFloat())
	}

	// 4. Click "跟随讲解" -> switches to "独立试玩" (Explore Alone)!
	//    Remote slider broadcasts NO LONGER hijack local slider positions!
	mustClick(t, ct, "跟随讲解")
	if !ct.HasText("独立试玩") || e.s.ReadexFollowMode(ws.ID) {
		t.Fatal("expected Explore Alone mode after clicking Follow pill")
	}
	setReadexLabValue(e, ws, tab, "g", 0.4)
	if e.s.ApplyRemoteReadexLabValues(ws.ID, tab.ID, "bob", map[string]any{"g": 1.9}) {
		t.Fatal("remote lab values must NOT override local slider while in Explore Alone mode")
	}
	if gv, _ := inst.GetValue("g"); math.Abs(gv.AsFloat()-0.4) > 1e-9 {
		t.Fatalf("local slider was hijacked in Explore Alone mode: got %v, want 0.4", gv.AsFloat())
	}
}

func TestShellBuilderProjectBridgeLiveTodosAndWorkItems(t *testing.T) {
	e, _, _, _ := openReadexUXWorkspace(t)
	_, _ = e.s.SaveLocalPassportProfile("小林", "", "#3FA796")

	projInf, err := e.s.projectStore().Create(t.Context(), project.CreateInput{
		Title: "Q3 协作冲刺",
	})
	if err != nil {
		t.Fatalf("projectStore.Create: %v", err)
	}
	projID := projInf.ID

	bSrv := e.s.ArtifactBuilderServer()
	if bSrv == nil {
		t.Fatal("ArtifactBuilderServer() returned nil")
	}
	opened, _, err := bSrv.CreateOrUpdate(t.Context(), appbuilder.CreateOrUpdateInput{
		ProjectID: projID,
		Bundle: appbuilder.SourceBundle{
			AppID: "sprint-kanban",
			Title: "Sprint 协作看板",
			Entry: "App.tsx",
			Files: map[string]string{
				"App.tsx": "export default function App() { return <div>Kanban</div>; }",
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateOrUpdate micro-app: %v", err)
	}
	parts := strings.Split(strings.TrimRight(opened.ViewURL, "/"), "/")
	ownerTok := parts[len(parts)-1]
	baseURL := strings.TrimSuffix(opened.ViewURL, "/app/"+ownerTok)

	postBridge := func(tok, path string, body map[string]any) int {
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/_api/apps/"+tok+path, bytes.NewReader(raw))
		req.Header.Set("X-Builder-Token", tok)
		req.Header.Set("X-Builder-Actor", "xiaolin")
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}

	// 1. Mutate Todo via Builder Project Bridge REST API -> reflects in Shell projectStore().Todos!
	addPayload := map[string]any{
		"op": "add",
		"item": map[string]any{
			"title":    "接入 Pinned TLS 证书指纹",
			"priority": "high",
			"assignee": "@xiaolin",
		},
	}
	if code := postBridge(ownerTok, "/project/todos", addPayload); code != http.StatusOK {
		t.Fatalf("expected 200 on owner POST /project/todos, got %d", code)
	}
	todos, err := e.s.projectStore().Todos(t.Context(), projID)
	if err != nil || len(todos) != 1 || todos[0].Title != "接入 Pinned TLS 证书指纹" {
		t.Fatalf("expected Todo persisted in Shell projectStore, got todos=%+v err=%v", todos, err)
	}

	// 2. Claim a WorkItem via Builder Project Bridge -> reflects on Shell claim board!
	claimPayload := map[string]any{
		"op": "claim",
		"item": map[string]any{
			"id":      "wi-tls",
			"title":   "TLS 指纹校验",
			"touches": []string{"internal/passport/tls.go"},
		},
	}
	if code := postBridge(ownerTok, "/project/work-items", claimPayload); code != http.StatusOK {
		t.Fatalf("expected 200 on owner POST /project/work-items, got %d", code)
	}
	wl, err := e.s.ListProjectWork(t.Context(), "", projID)
	if err != nil || len(wl.Items) != 1 || wl.Items[0].ID != "wi-tls" {
		t.Fatalf("expected WorkItem claimed on Shell board, got %+v err=%v", wl, err)
	}

	// 3. Share as read-only "viewer" on LAN -> viewer gets clean consumer shell & 403 on write!
	lanURL, err := bSrv.EnableLANShare(opened.ArtifactID, true, "viewer", false)
	if err != nil {
		t.Fatalf("EnableLANShare(viewer): %v", err)
	}
	shareParts := strings.Split(strings.TrimRight(lanURL, "/"), "/")
	shareTok := shareParts[len(shareParts)-1]
	if code := postBridge(shareTok, "/project/todos", addPayload); code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for viewer write on Project Bridge, got %d", code)
	}
}
