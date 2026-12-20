package oabridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/lanhub"
)

func TestStudioMultiplayerCursorsAndAgentTrajectories(t *testing.T) {
	tmpDir := t.TempDir()
	designDir := filepath.Join(tmpDir, "collab-design")

	srv := NewServer(nil, filepath.Join(tmpDir, "downloads"), nil)
	defer srv.Close()

	opened, err := srv.Open(OpenRequest{
		Root:   designDir,
		Type:   TypeDesign,
		Title:  "局域网多人彩标与 Agent 轨迹测试",
		Create: true,
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// Verify editor index.html injects collab bootstrapper and /_lan/collab-overlay.js is served.
	resp, err := http.Get(opened.ViewURL)
	if err != nil {
		t.Fatalf("GET ViewURL failed: %v", err)
	}
	var pageBuf bytes.Buffer
	_, _ = pageBuf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(pageBuf.String(), "__agentlite_collab_boot__") {
		t.Fatalf("expected __agentlite_collab_boot__ in Studio index.html")
	}

	sdkResp, err := http.Get(srv.BaseURL() + "/_lan/collab-overlay.js")
	if err != nil {
		t.Fatalf("GET /_lan/collab-overlay.js failed: %v", err)
	}
	var sdkBuf bytes.Buffer
	_, _ = sdkBuf.ReadFrom(sdkResp.Body)
	_ = sdkResp.Body.Close()
	if sdkResp.StatusCode != http.StatusOK || !strings.Contains(sdkBuf.String(), "mountCollabOverlay") {
		t.Fatalf("unexpected /_lan/collab-overlay.js response: status=%d len=%d", sdkResp.StatusCode, sdkBuf.Len())
	}

	// Enable LAN share so a colleague ("设计-小林") and their personal Agent can join.
	shareInfo, err := srv.SetLANShare(designDir, true, RoleCommenter, false)
	if err != nil {
		t.Fatalf("SetLANShare failed: %v", err)
	}
	if !shareInfo.Enabled || shareInfo.Port <= 0 || shareInfo.Token == "" {
		t.Fatalf("unexpected LANShareInfo: %+v", shareInfo)
	}

	// Simulate LAN colleague "设计-小林" signing in via /s/<shareToken>.
	noRedirClient := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	lanBase := "http://127.0.0.1:" + strings.Split(strings.TrimPrefix(shareInfo.URL, "http://"), "/")[0][strings.Index(strings.Split(strings.TrimPrefix(shareInfo.URL, "http://"), "/")[0], ":")+1:]
	inviteResp, err := noRedirClient.Post(
		lanBase+"/s/"+shareInfo.Token,
		"application/x-www-form-urlencoded",
		strings.NewReader("name=%E8%AE%BE%E8%AE%A1-%E5%B0%8F%E6%9E%97"),
	)
	if err != nil {
		t.Fatalf("POST /s/<token> failed: %v", err)
	}
	_ = inviteResp.Body.Close()
	var guestCookie *http.Cookie
	for _, ck := range inviteResp.Cookies() {
		if strings.HasPrefix(ck.Name, "oa_guest_") {
			guestCookie = ck
			break
		}
	}
	if guestCookie == nil {
		t.Fatalf("expected oa_guest_* cookie after LAN invite submit")
	}

	// Connect Owner WS (loopback) and Colleague "设计-小林" WS (LAN listener with guest cookie).
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	ownerWSURL := strings.Replace(srv.BaseURL(), "http://", "ws://", 1) + "/design/" + opened.Token + "/_api/collab/ws?tab=owner1"
	ownerWS, err := lanhub.DialWS(ctx, ownerWSURL, nil)
	if err != nil {
		t.Fatalf("DialWS owner failed: %v", err)
	}
	defer ownerWS.Close()

	guestHdr := map[string]string{
		"Cookie": guestCookie.Name + "=" + guestCookie.Value,
	}
	guestWSURL := strings.Replace(lanBase, "http://", "ws://", 1) + "/design/" + opened.Token + "/_api/collab/ws?tab=lin1"
	guestWS, err := lanhub.DialWS(ctx, guestWSURL, guestHdr)
	if err != nil {
		t.Fatalf("DialWS guest failed: %v", err)
	}
	defer guestWS.Close()

	var (
		mu              sync.Mutex
		ownerCursors    = map[string]lanhub.CursorState{}
		guestActivities []lanhub.AgentTrajectoryEvent
	)
	readLoop := func(ws *lanhub.WSConn, onMsg func(map[string]any)) {
		for {
			raw, rerr := ws.ReadMessage()
			if rerr != nil {
				return
			}
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil {
				onMsg(m)
			}
		}
	}
	go readLoop(ownerWS, func(m map[string]any) {
		if m["type"] == "cursor" {
			b, _ := json.Marshal(m["cursor"])
			var c lanhub.CursorState
			if json.Unmarshal(b, &c) == nil {
				mu.Lock()
				ownerCursors[c.Name] = c
				mu.Unlock()
			}
		}
	})
	go readLoop(guestWS, func(m map[string]any) {
		if m["type"] == "agent_act" {
			b, _ := json.Marshal(m["activity"])
			var a lanhub.AgentTrajectoryEvent
			if json.Unmarshal(b, &a) == nil {
				mu.Lock()
				guestActivities = append(guestActivities, a)
				mu.Unlock()
			}
		}
	})

	time.Sleep(60 * time.Millisecond)

	// 1. Colleague "设计-小林" moves their mouse on the artboard -> Owner receives colored named cursor!
	_ = guestWS.SendReliable(map[string]any{
		"type": "cursor",
		"cursor": map[string]any{
			"nx":         0.42,
			"ny":         0.37,
			"target_key": "board:Main.dc.html",
			"rx":         0.5,
			"ry":         0.4,
			"has_rel":    true,
			"visible":    true,
		},
	})

	// 2. Host Agent Lite updates an artboard via WriteProjectFiles -> Colleague sees Agent Lite trajectory!
	boardContent := "<!doctype html><html><head><script src=\"./support.js\"></script></head><body><x-dc><div>Hello Collab</div></x-dc><script type=\"text/x-dc\" data-dc-script>class C extends DCLogic{renderVals(){return {};}}</script></body></html>"
	if _, err := srv.WriteProjectFiles(designDir, map[string]*string{"project/Main.dc.html": &boardContent}); err != nil {
		t.Fatalf("WriteProjectFiles failed: %v", err)
	}

	// 3. Colleague's personal Agent ("✦ 设计-小林 的 Agent") creates a comment over LAN using X-AgentLite-Share-Token!
	commentBody, _ := json.Marshal(map[string]any{
		"input": map[string]any{
			"anchor": "Main.dc.html#0",
			"label":  "首屏主按钮",
			"text":   "建议把这里的对比度再提高一些",
		},
	})
	peerReq, _ := http.NewRequest(http.MethodPost, lanBase+"/design/"+opened.Token+"/_api/comments/create", bytes.NewReader(commentBody))
	peerReq.Header.Set("Content-Type", "application/json")
	peerReq.Header.Set("X-AgentLite-Share-Token", shareInfo.Token)
	peerReq.Header.Set("X-AgentLite-Actor-Kind", "agent")
	peerReq.Header.Set("X-AgentLite-Actor-Name", "设计-小林 的 Agent")
	peerResp, err := http.DefaultClient.Do(peerReq)
	if err != nil {
		t.Fatalf("peer Agent comment create failed: %v", err)
	}
	var created struct {
		Thread CommentThread `json:"thread"`
	}
	_ = json.NewDecoder(peerResp.Body).Decode(&created)
	_ = peerResp.Body.Close()
	if peerResp.StatusCode != http.StatusOK || created.Thread.ID == "" {
		t.Fatalf("unexpected peer Agent comment response: status=%d thread=%+v", peerResp.StatusCode, created.Thread)
	}

	// 4. Host Agent Lite replies & resolves the comment -> Colleague sees "回复并解决了批注 #1"!
	if _, err := srv.AgentCommentsReply(designDir, created.Thread.ID, "已提高主按钮对比度至 AAA 标准。", true); err != nil {
		t.Fatalf("AgentCommentsReply failed: %v", err)
	}

	// 5. Direct external disk edit (simulating Agent write/edit tool) -> rescan emits file_edit trajectory!
	time.Sleep(900 * time.Millisecond)
	directHTML := strings.Replace(boardContent, "Hello Collab", "Hello Rescan Trajectory", 1)
	if err := os.WriteFile(filepath.Join(designDir, "project", "Main.dc.html"), []byte(directHTML), 0o644); err != nil {
		t.Fatalf("direct WriteFile failed: %v", err)
	}
	srv.NotifyExternalChange(designDir)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		_, hasLinCursor := ownerCursors["设计-小林"]
		actCount := len(guestActivities)
		mu.Unlock()
		if hasLinCursor && actCount >= 4 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	linCur, ok := ownerCursors["设计-小林"]
	if !ok {
		t.Fatalf("Owner did not receive colleague '设计-小林' cursor; got cursors=%+v", ownerCursors)
	}
	if linCur.Color == "" || linCur.TargetKey != "board:Main.dc.html" {
		t.Fatalf("unexpected colleague cursor payload: %+v", linCur)
	}

	var sawHostWrite, sawPeerAgentComment, sawHostReply, sawDirectRescan bool
	for _, a := range guestActivities {
		switch {
		case a.ActionKind == "write_files" && strings.Contains(a.ActorName, "Agent Lite"):
			sawHostWrite = true
		case a.ActionKind == "comment_create" && strings.Contains(a.ActorName, "设计-小林 的 Agent"):
			sawPeerAgentComment = true
		case a.ActionKind == "comment_reply" && strings.Contains(a.Summary, "回复并解决了批注"):
			sawHostReply = true
		case a.ActionKind == "file_edit" && strings.Contains(a.Summary, "Main.dc.html"):
			sawDirectRescan = true
		}
	}
	if !sawHostWrite || !sawPeerAgentComment || !sawHostReply || !sawDirectRescan {
		t.Fatalf("missing expected Agent trajectories (hostWrite=%v peerComment=%v hostReply=%v directRescan=%v): %+v",
			sawHostWrite, sawPeerAgentComment, sawHostReply, sawDirectRescan, guestActivities)
	}
}
