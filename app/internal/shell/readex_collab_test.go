package shell

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	"agentlite/internal/control"
	"agentlite/internal/mcpserver"
	"agentlite/internal/modules/appbuilder"
	"agentlite/internal/project"
	"agentlite/internal/serve"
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

func TestShellWave2LANProjectShareInviteGatewayAndRoom(t *testing.T) {
	// Host Shell (@xiaolin) shares a local project on LAN + opens Magpie LAN Model Gateway
	hostEnv, _, _, _ := openReadexUXWorkspace(t)
	hostEnv.s.SetTeamDataDir(t.TempDir())
	hostEnv.s.team.inline = true
	defer hostEnv.s.Close()
	_, _ = hostEnv.s.SaveLocalPassportProfile("小林", "xiaolin", "#3FA796")

	vaultProj, err := hostEnv.s.projectStore().Create(t.Context(), project.CreateInput{
		Title: "保密保险箱项目",
		Scope: project.ScopeIsolated,
	})
	if err != nil {
		t.Fatalf("Create vault project: %v", err)
	}
	if _, verr := hostEnv.s.ShareProjectOnLAN(t.Context(), vaultProj.ID, "editor"); verr == nil {
		t.Fatal("expected isolated vault project to be refused by ShareProjectOnLAN")
	}

	locProj, err := hostEnv.s.projectStore().Create(t.Context(), project.CreateInput{
		Title: "多端局域网共创大盘",
		Scope: project.ScopePersonal,
	})
	if err != nil {
		t.Fatalf("Create local project: %v", err)
	}

	shareSt, err := hostEnv.s.ShareProjectOnLAN(t.Context(), locProj.ID, "editor")
	if err != nil {
		t.Fatalf("ShareProjectOnLAN: %v", err)
	}
	if !shareSt.Active || !project.TeamProjectID(shareSt.ProjectID) || !strings.HasPrefix(shareSt.InviteLink, "agentlite://join?") || shareSt.WebCollabURL == "" || shareSt.TLSFingerprint == "" {
		t.Fatalf("unexpected ShareProjectOnLAN result: %+v", shareSt)
	}

	// Verify zero-install Web Guest Portal HTML loads cleanly over plain HTTP
	webResp, err := http.Get(shareSt.WebCollabURL)
	if err != nil {
		t.Fatalf("GET zero-install WebCollabURL: %v", err)
	}
	webHTML, _ := io.ReadAll(webResp.Body)
	_ = webResp.Body.Close()
	if webResp.StatusCode != http.StatusOK || !strings.Contains(string(webHTML), "协作空间") {
		t.Fatalf("expected zero-install collab portal HTML, got status=%d", webResp.StatusCode)
	}

	// Second Shell (@bob) joins via Pinned-TLS `agentlite://join?...` deep link as a Peer!
	mateEnv, _, _, _ := openReadexUXWorkspace(t)
	mateEnv.s.SetTeamDataDir(t.TempDir())
	mateEnv.s.team.inline = true
	defer mateEnv.s.Close()
	_, _ = mateEnv.s.SaveLocalPassportProfile("大周", "dazhou", "#E07A5F")

	mateDev, _ := mateEnv.s.teamCore()
	_, parsed, err := mateDev.JoinInviteURL(t.Context(), shareSt.InviteLink, "", "")
	if err != nil {
		t.Fatalf("mate JoinInviteURL: %v", err)
	}
	mateEnv.s.syncTeamPeerLinksAndProjects()
	joinedInf, err := mateEnv.s.joinProjectOnSpecificOrAnyHost(t.Context(), parsed.ServerID, parsed.ProjectID)
	if err != nil || joinedInf.ID != shareSt.ProjectID {
		t.Fatalf("mate JoinOnHost: inf=%+v err=%v", joinedInf, err)
	}

	// Teammate @dazhou posts an @agent task in the Project Co-Creation Room!
	postRes, err := mateEnv.s.PostProjectRoomMessage(
		t.Context(),
		shareSt.ProjectID,
		"@agent 请整理 @thing:OVERVIEW.md 的局域网并发方案",
		[]string{"OVERVIEW.md"},
	)
	if err != nil || postRes.TaskRun == nil || postRes.TaskRun.Status != project.TaskRunQueued {
		t.Fatalf("mate PostProjectRoomMessage: res=%+v err=%v", postRes, err)
	}

	// Host @xiaolin sees @dazhou's room message & parallel TaskRun card immediately!
	msgs, runs, err := hostEnv.s.ListProjectRoomState(t.Context(), shareSt.ProjectID)
	if err != nil || len(msgs) != 1 || len(runs) != 1 || runs[0].ID != postRes.TaskRun.ID {
		t.Fatalf("host ListProjectRoomState mismatch: msgs=%+v runs=%+v err=%v", msgs, runs, err)
	}

	// Host transitions TaskRun -> landed, releasing the WorkItem lease!
	landed, err := hostEnv.s.TransitionProjectTaskRun(t.Context(), shareSt.ProjectID, postRes.TaskRun.ID, project.TaskRunLanded, "已完成并发架构整理并合入")
	if err != nil || landed.Status != project.TaskRunLanded {
		t.Fatalf("TransitionProjectTaskRun: landed=%+v err=%v", landed, err)
	}

	// Host enables Magpie-style LAN Model API Gateway & mints a `sk-al-lan-...` key for @dazhou
	hostEnv.s.settings.update(func(x *Settings) {
		x.CustomProviders = append(x.CustomProviders, CustomProviderConfig{
			ID:          "host-ds",
			DisplayName: "Host DeepSeek",
			Protocol:    "openai-completions",
			BaseURL:     "http://127.0.0.1:59999/v1",
			APIKey:      "sk-real-host-api-key",
			Models:      []CustomProviderModel{{ID: "deepseek-chat"}, {ID: "deepseek-reasoner"}},
			Enabled:     true,
		})
	})
	gwSt, err := hostEnv.s.StartShellLANGateway("127.0.0.1:0")
	if err != nil || !gwSt.Running {
		t.Fatalf("StartShellLANGateway: st=%+v err=%v", gwSt, err)
	}
	hostDev, _ := hostEnv.s.teamCore()
	_, gwSecret, err := hostDev.CreateLANGatewayKey("大周的笔记本", []string{"deepseek-chat"}, 100000)
	if err != nil {
		t.Fatalf("CreateLANGatewayKey: %v", err)
	}

	// @dazhou mounts @xiaolin's LAN Model Gateway in 1 click -> auto-discovers ONLY allowed models (`deepseek-chat`)!
	mountedCfg, err := mateEnv.s.AddRemoteLANGatewayProvider(t.Context(), "小林的模型网关", gwSt.LocalBaseURL, gwSecret)
	if err != nil {
		t.Fatalf("AddRemoteLANGatewayProvider: %v", err)
	}
	if len(mountedCfg.Models) != 1 || mountedCfg.Models[0].ID != "deepseek-chat" {
		t.Fatalf("expected auto-discovered filtered model [deepseek-chat], got %+v", mountedCfg.Models)
	}
}

func TestLANPeerProjectCoordinatorRunsLocallyAlongsidePrimaryTeamServer(t *testing.T) {
	// 1. Spin up a real primary Team Server that BOTH hostEnv and mateEnv join.
	srv, err := serve.New(serve.Options{
		DataDir: t.TempDir(),
		Listen:  "127.0.0.1:0",
		Name:    "Primary Home Server",
	})
	if err != nil {
		t.Fatalf("serve.New: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	hostEnv, _, _, _ := openReadexUXWorkspace(t)
	hostEnv.s.SetTeamDataDir(t.TempDir())
	hostEnv.s.team.inline = true
	defer hostEnv.s.Close()
	_, _ = hostEnv.s.SaveLocalPassportProfile("Mac mini", "macmini", "#3FA796")

	hostDev, _ := hostEnv.s.teamCore()
	if _, err := hostDev.ServerJoin(t.Context(), control.ServerJoinRequest{
		URL:         srv.LocalURL(),
		Code:        srv.BootstrapCode(),
		DisplayName: "Mac mini",
		Handle:      "macmini",
		DeviceName:  "Home-Mac-mini",
	}); err != nil {
		t.Fatalf("host join primary server: %v", err)
	}
	inv, err := hostDev.ServerCreateInvite(t.Context(), control.ServerInviteRequest{Role: "admin"})
	if err != nil {
		t.Fatalf("ServerCreateInvite: %v", err)
	}

	mateEnv, _, _, _ := openReadexUXWorkspace(t)
	mateEnv.s.SetTeamDataDir(t.TempDir())
	mateEnv.s.team.inline = true
	defer mateEnv.s.Close()
	_, _ = mateEnv.s.SaveLocalPassportProfile("Lu", "lu", "#E07A5F")

	mateDev, _ := mateEnv.s.teamCore()
	if _, err := mateDev.ServerJoin(t.Context(), control.ServerJoinRequest{
		URL:         srv.LocalURL(),
		Code:        inv.Code,
		DisplayName: "Lu",
		Handle:      "lu",
		DeviceName:  "Lu-MacBook-Pro",
	}); err != nil {
		t.Fatalf("mate join primary server: %v", err)
	}

	// 2. Host creates a local project and shares it via Client LAN Sharing (:19882 / fallback).
	locProj, err := hostEnv.s.projectStore().Create(t.Context(), project.CreateInput{
		Title: "Mac mini 局域网共创空间",
		Scope: project.ScopePersonal,
	})
	if err != nil {
		t.Fatalf("Create local project: %v", err)
	}
	shareSt, err := hostEnv.s.ShareProjectOnLAN(t.Context(), locProj.ID, "editor")
	if err != nil {
		t.Fatalf("ShareProjectOnLAN: %v", err)
	}

	// 3. Mate joins the Client LAN invite link while staying connected to primary Team Server.
	_, parsed, err := mateDev.JoinInviteURL(t.Context(), shareSt.InviteLink, "", "")
	if err != nil {
		t.Fatalf("mate JoinInviteURL: %v", err)
	}
	mateEnv.s.syncTeamPeerLinksAndProjects()
	if _, err := mateEnv.s.joinProjectOnSpecificOrAnyHost(t.Context(), parsed.ServerID, parsed.ProjectID); err != nil {
		t.Fatalf("mate joinProjectOnSpecificOrAnyHost: %v", err)
	}

	// 4. Verify NEITHER host NOR mate misclassifies the LAN-peer project as a primary-server Cloud project!
	for _, tc := range []struct {
		name string
		sh   *Shell
	}{
		{"host", hostEnv.s},
		{"mate", mateEnv.s},
	} {
		if tc.sh.isPrimaryServerTeamProject(shareSt.ProjectID) {
			t.Fatalf("%s: LAN-peer project %s misclassified as primary-server Team Project", tc.name, shareSt.ProjectID)
		}
		coord := tc.sh.EnsureProjectCoordinatorSession(shareSt.ProjectID)
		if coord == nil {
			t.Fatalf("%s: EnsureProjectCoordinatorSession returned nil", tc.name)
		}
		if isSyncedRec(coord) || tc.sh.isCloudSession(coord) {
			t.Fatalf("%s: LAN-peer coordinator must run locally, got Home=%q SyncMode=%q isCloud=%v",
				tc.name, coord.Home, coord.SyncMode, tc.sh.isCloudSession(coord))
		}
		target, terr := tc.sh.resolveProjectThreadTarget(shareSt.ProjectID, tc.sh.GetClaudeProjectConfig(shareSt.ProjectID), mcpserver.ProjectThreadSpawnRequest{})
		if terr != nil || target != ProjTargetLocal {
			t.Fatalf("%s: resolveProjectThreadTarget = (%q, %v), want (%q, nil)", tc.name, target, terr, ProjTargetLocal)
		}

		// Simulate previously poisoned coordinator record and verify self-healing.
		coord.Home = control.HomeServer
		coord.SyncMode = control.SyncModeServer
		healed := tc.sh.EnsureProjectCoordinatorSession(shareSt.ProjectID)
		if isSyncedRec(healed) || tc.sh.isCloudSession(healed) {
			t.Fatalf("%s: failed to heal poisoned LAN-peer coordinator: Home=%q SyncMode=%q", tc.name, healed.Home, healed.SyncMode)
		}
	}
}
