package strictoffice

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentlite/internal/lanhub"
	"agentlite/internal/modules/oabridge"
)

func TestBlankOfficeTemplatesAndStoreLifecycle(t *testing.T) {
	hub := lanhub.NewHub()
	defer hub.Close()

	ws := t.TempDir()
	store, err := NewStore(ws, hub, "TestHost")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	for _, tc := range []struct {
		kind Kind
		zip  bool
	}{
		{KindDocs, true},
		{KindSlides, true},
		{KindSheets, true},
		{KindPDF, false},
	} {
		rec, err := store.CreateNew(tc.kind, "测试文档-"+string(tc.kind), "Alice")
		if err != nil {
			t.Fatalf("CreateNew(%s): %v", tc.kind, err)
		}
		raw, _, err := store.ReadBytes(rec.ID)
		if err != nil {
			t.Fatalf("ReadBytes(%s): %v", tc.kind, err)
		}
		if tc.zip {
			if _, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw))); err != nil {
				t.Fatalf("%s is not a valid zip OOXML archive: %v", tc.kind, err)
			}
		} else if !bytes.HasPrefix(raw, []byte("%PDF-1.4")) {
			t.Fatalf("pdf missing %%PDF-1.4 header")
		}
		if hub.GetRoom(rec.RoomID) == nil {
			t.Fatalf("expected lanhub room %s to exist", rec.RoomID)
		}
	}

	files := store.List()
	if len(files) != 4 {
		t.Fatalf("expected 4 files, got %d", len(files))
	}

	// Test SaveBytes creates history snapshot and bumps version
	target := files[0]
	updated, err := store.SaveBytes(target.ID, []byte("%PDF-1.4\n%%EOF\n"), "Bob")
	if err != nil {
		t.Fatalf("SaveBytes: %v", err)
	}
	if updated.Version != target.Version+1 {
		t.Fatalf("version = %d, want %d", updated.Version, target.Version+1)
	}
	if updated.UpdatedBy != "Bob" {
		t.Fatalf("updated_by = %q, want Bob", updated.UpdatedBy)
	}

	// Test In-Place Mount + External Disk Change Detection
	extDir := t.TempDir()
	extDoc, err := NewBlankDOCX("原地挂载测试")
	if err != nil {
		t.Fatal(err)
	}
	extPath := filepath.Join(extDir, "case_contract.docx")
	if err := os.WriteFile(extPath, extDoc, 0o644); err != nil {
		t.Fatal(err)
	}
	mounted, err := store.MountLocalPath(extPath, extDir, "ses_case_001", "Agent")
	if err != nil {
		t.Fatalf("MountLocalPath: %v", err)
	}
	if !mounted.InPlace || mounted.Path != extPath || mounted.WorkDir != extDir {
		t.Fatalf("unexpected mounted record: %+v", mounted)
	}
	// Simulate Agent Lite modifying the file externally on disk
	extDoc2, _ := NewBlankDOCX("原地挂载测试-修订后")
	if err := os.WriteFile(extPath, extDoc2, 0o644); err != nil {
		t.Fatal(err)
	}
	updatedMount, changed := store.CheckDiskChange(mounted.ID, "✦ Agent")
	if !changed || updatedMount.Version != mounted.Version+1 {
		t.Fatalf("expected CheckDiskChange to detect external edit, changed=%v ver=%d", changed, updatedMount.Version)
	}

	// Test Comments & nested ("楼中楼") replies
	c, err := store.AddComment(target.ID, "Bob", "human", "", "请核对第三条金额")
	if err != nil {
		t.Fatalf("AddComment: %v", err)
	}
	if c.Author != "Bob" || len(store.ListComments(target.ID)) != 1 {
		t.Fatalf("unexpected comments state")
	}
	r1, _, err := store.AddCommentReply(target.ID, c.ID, "Carol", "human", "第三条金额写的是 285 万美元", false, 0)
	if err != nil {
		t.Fatalf("AddCommentReply r1: %v", err)
	}
	r2, updatedThread, err := store.AddCommentReply(target.ID, c.ID, "Bob", "human", "@Agent 请核实是否含税", false, 0, ReplyTarget{ReplyToID: r1.ID})
	if err != nil {
		t.Fatalf("AddCommentReply r2: %v", err)
	}
	if r2.ReplyToAuthor != "Carol" || !strings.Contains(r2.ReplyToExcerpt, "285") || len(updatedThread.Replies) != 2 {
		t.Fatalf("expected auto-resolved nested reply target, got %+v", r2)
	}
}

func TestHTTPBridgeInjection(t *testing.T) {
	hub := lanhub.NewHub()
	defer hub.Close()
	ws := t.TempDir()
	store, err := NewStore(ws, hub, "Host")
	if err != nil {
		t.Fatal(err)
	}
	dist := t.TempDir()
	docsDir := filepath.Join(dist, "docs")
	_ = os.MkdirAll(docsDir, 0o755)
	_ = os.WriteFile(filepath.Join(docsDir, "index.html"), []byte(`<!doctype html><html><head><meta http-equiv="Content-Security-Policy" content="default-src 'self'"></head><body><div id="root"></div></body></html>`), 0o644)

	svc := NewService(store, dist, "")
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/office/docs/?doc=abc", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /office/docs/ = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "Content-Security-Policy") {
		t.Fatalf("expected restrictive Electron CSP meta tag to be stripped")
	}
	for _, want := range []string{`/_lan/collab-overlay.js`, `/_lan/lo-comments.css`, `/_lan/lo-comments.js`, `/office/bridge/docs-bridge.js`, `/office/bridge/lan-collab.js`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing injected script %q", want)
		}
	}
}

func TestAgentBridgePerTargetSerialQueue(t *testing.T) {
	hub := lanhub.NewHub()
	defer hub.Close()
	store, err := NewStore(t.TempDir(), hub, "Host")
	if err != nil {
		t.Fatal(err)
	}
	bridge := NewAgentBridge(AgentConfig{Adapter: "none"}, store)

	var activeSame int32
	var maxOverlapSame int32
	var waitNotified int32
	var order []int
	var orderMu sync.Mutex

	firstHeld := make(chan struct{})
	releaseFirst := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		rel := bridge.acquireTargetLock("office:doc_1", func(ahead int) {
			atomic.AddInt32(&waitNotified, int32(ahead))
		})
		defer rel()
		cur := atomic.AddInt32(&activeSame, 1)
		if cur > 1 {
			atomic.StoreInt32(&maxOverlapSame, cur)
		}
		orderMu.Lock()
		order = append(order, 1)
		orderMu.Unlock()
		close(firstHeld)
		<-releaseFirst
		atomic.AddInt32(&activeSame, -1)
	}()

	<-firstHeld
	secondQueued := make(chan struct{})
	go func() {
		defer wg.Done()
		rel := bridge.acquireTargetLock("office:doc_1", func(ahead int) {
			atomic.AddInt32(&waitNotified, int32(ahead))
			close(secondQueued)
		})
		defer rel()
		cur := atomic.AddInt32(&activeSame, 1)
		if cur > 1 {
			atomic.StoreInt32(&maxOverlapSame, cur)
		}
		orderMu.Lock()
		order = append(order, 2)
		orderMu.Unlock()
		atomic.AddInt32(&activeSame, -1)
	}()

	<-secondQueued
	// Meanwhile, a different document ("office:doc_2") must NOT be blocked by doc_1!
	otherDone := make(chan struct{})
	go func() {
		rel := bridge.acquireTargetLock("office:doc_2", nil)
		rel()
		close(otherDone)
	}()
	select {
	case <-otherDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("independent file office:doc_2 was unexpectedly blocked by office:doc_1")
	}

	close(releaseFirst)
	wg.Wait()

	if maxOverlapSame != 0 {
		t.Fatalf("expected zero concurrent overlap on same file, got %d", maxOverlapSame)
	}
	if atomic.LoadInt32(&waitNotified) != 1 {
		t.Fatalf("expected queued turn to observe 1 turn ahead, got %d", waitNotified)
	}
	if len(order) != 2 || order[0] != 1 || order[1] != 2 {
		t.Fatalf("expected strict FIFO execution [1, 2], got %v", order)
	}
}

func TestStrictOfficeServer_AnnotateDocx_CommentWakeup_And_AgentLiteBranding(t *testing.T) {
	// 1. Verify zero legacy branding leaks in embedded JS bridges.
	entries, err := embeddedBridgesFS.ReadDir("bridges")
	if err != nil || len(entries) == 0 {
		t.Fatalf("ReadDir(bridges): %v", err)
	}
	for _, ent := range entries {
		raw, rErr := embeddedBridgesFS.ReadFile("bridges/" + ent.Name())
		if rErr != nil {
			t.Fatal(rErr)
		}
		if strings.Contains(strings.ToLower(string(raw)), "lawrence") {
			t.Fatalf("bridge %s still contains legacy 'lawrence' reference", ent.Name())
		}
	}

	// 2. Boot in-process Server and verify OpenFile + AgentAnnotateDocx + @Agent WakeEvent + AgentReplyComment.
	wsDir := t.TempDir()
	distDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(distDir, "docs"), 0o755)
	_ = os.WriteFile(filepath.Join(distDir, "docs", "index.html"), []byte(`<!doctype html><html><head></head><body><div id="root"></div></body></html>`), 0o644)

	wakeCh := make(chan oabridge.WakeEvent, 4)
	srv, err := NewServer(wsDir, distDir, func(ev oabridge.WakeEvent) {
		wakeCh <- ev
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	docPath := filepath.Join(wsDir, "跨境供应协议.docx")
	opened, err := srv.OpenFile(OpenFileRequest{
		Path:      docPath,
		Kind:      KindDocs,
		Title:     "跨境供应协议",
		WorkDir:   wsDir,
		SessionID: "sess-legal-01",
		Create:    true,
	})
	if err != nil {
		t.Fatalf("OpenFile(create): %v", err)
	}
	if opened.ID == "" || !strings.Contains(opened.ViewURL, "/office/docs/?doc="+opened.ID) {
		t.Fatalf("unexpected OpenFile result: %+v", opened)
	}

	// Add native Word paper-margin contextual balloon comment via AgentAnnotateDocx.
	updatedRec, addedIDs, err := srv.AgentAnnotateDocx(opened.ID, []DocxAnnotationInput{
		{
			AnchorQuote: "跨境供应协议",
			Author:      "Agent Lite (法务审阅)",
			Text:        "建议补充新加坡国际仲裁中心（SIAC）管辖条款。",
		},
	})
	if err != nil {
		t.Fatalf("AgentAnnotateDocx: %v", err)
	}
	if len(addedIDs) != 1 || updatedRec.Version != opened.Version+1 {
		t.Fatalf("expected 1 added docx comment & version bump, got ids=%v ver=%d", addedIDs, updatedRec.Version)
	}
	inspected, err := InspectFile(srv.Store(), opened.ID, "", 0, 0, true, false)
	if err != nil {
		t.Fatalf("InspectFile: %v", err)
	}
	if len(inspected.DocxComments) != 1 || !strings.Contains(inspected.DocxComments[0].Text, "SIAC") {
		t.Fatalf("expected native word/comments.xml entry parsed back, got %+v", inspected.DocxComments)
	}

	// Post a LAN comment mentioning @Agent over HTTP and verify WakeEvent fires with session_id="sess-legal-01".
	cmtBody := `{"author":"法务-小林","author_kind":"human","locator":{"surface":"docs","quote":"跨境供应协议"},"body":"@Agent 请检查管辖权与争议解决条款"}`
	resp, err := http.Post(
		strings.Split(opened.ViewURL, "/office/")[0]+"/api/office/files/"+opened.ID+"/comments",
		"application/json",
		strings.NewReader(cmtBody),
	)
	if err != nil {
		t.Fatalf("POST comment: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST comment status = %d", resp.StatusCode)
	}

	var wake oabridge.WakeEvent
	select {
	case wake = <-wakeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for @Agent WakeEvent")
	}
	if wake.SessionID != "sess-legal-01" || wake.ThreadID == "" || !strings.Contains(wake.Prompt, "管辖权与争议解决条款") {
		t.Fatalf("unexpected WakeEvent: %+v", wake)
	}

	// Closed-loop Agent reply clears ai_status="running" -> "done".
	threadAfter, err := srv.AgentReplyComment(opened.ID, wake.ThreadID, "已在第 1 段添加 SIAC 仲裁管辖批注气泡，请审阅。", "", false)
	if err != nil {
		t.Fatalf("AgentReplyComment: %v", err)
	}
	if threadAfter.AIStatus != "done" || len(threadAfter.Replies) != 1 || !threadAfter.Replies[0].DocUpdated {
		t.Fatalf("unexpected thread after AgentReplyComment: %+v", threadAfter)
	}
}

func TestServerListenersRejectRebindingAndCrossOrigin(t *testing.T) {
	srv, err := NewServer(t.TempDir(), "", nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	base, err := srv.ensureLoopbackListener()
	if err != nil {
		t.Fatalf("ensureLoopbackListener: %v", err)
	}

	do := func(method, path, host string, hdr map[string]string) int {
		req, err := http.NewRequest(method, base+path, strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			req.Host = host
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	self := strings.TrimPrefix(base, "http://")

	// Legit: non-browser client and the SPA's own origin pass the shield.
	if code := do(http.MethodGet, "/api/office/files", "", nil); code == http.StatusForbidden {
		t.Fatalf("plain local client was rejected")
	}
	if code := do(http.MethodGet, "/api/office/files", "", map[string]string{"Origin": base, "Sec-Fetch-Site": "same-origin"}); code == http.StatusForbidden {
		t.Fatalf("same-origin SPA request was rejected")
	}
	// DNS rebinding: attacker domain resolving to 127.0.0.1.
	if code := do(http.MethodGet, "/api/office/files", "office.attacker.example:"+strings.Split(self, ":")[1], nil); code != http.StatusForbidden {
		t.Fatalf("rebinding Host status = %d, want 403", code)
	}
	// Drive-by CSRF from a foreign page.
	if code := do(http.MethodPost, "/api/office/files/create", "", map[string]string{"Origin": "https://attacker.example", "Content-Type": "text/plain"}); code != http.StatusForbidden {
		t.Fatalf("cross-origin create status = %d, want 403", code)
	}
	if code := do(http.MethodPost, "/api/v1/agent/reset", "", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "empty"}); code != http.StatusForbidden {
		t.Fatalf("no-cors cross-site agent reset status = %d, want 403", code)
	}
	// Foreign WebSocket into a collaboration room.
	if code := do(http.MethodGet, "/rooms/any/ws", "", map[string]string{
		"Origin": "https://attacker.example", "Upgrade": "websocket", "Connection": "Upgrade",
		"Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==",
	}); code != http.StatusForbidden {
		t.Fatalf("foreign websocket status = %d, want 403", code)
	}
}
