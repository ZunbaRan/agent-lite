package oabridge

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestLANShareDirectEntryAndInPageRename(t *testing.T) {
	root := filepath.Join(t.TempDir(), "wb-direct")
	srv := NewServer(nil, "", nil)
	openRes, err := srv.Open(OpenRequest{
		Root:      root,
		Type:      TypeWhiteboard,
		Title:     "直进免拦截白板",
		SessionID: "test",
		Create:    true,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	shareInfo, err := srv.SetLANShare(root, true, RoleEditor, false)
	if err != nil {
		t.Fatalf("SetLANShare: %v", err)
	}

	h := srv.LANHandler(7890)

	// 1. First GET /s/<shareToken> must redirect directly into the editor (no interstitial nickname form)
	req := httptest.NewRequest(http.MethodGet, "http://192.168.31.146:7890/s/"+shareInfo.Token, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 direct redirect on GET /s/<token>, got %d: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/whiteboard/"+openRes.Token+"/") {
		t.Fatalf("unexpected redirect location: %q", loc)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected auto-issued guest cookie on direct GET /s/<token>")
	}

	// 2. Session endpoint works immediately with auto-generated guest name
	sessReq := httptest.NewRequest(http.MethodGet, "http://192.168.31.146:7890/whiteboard/"+openRes.Token+"/_api/session", nil)
	for _, c := range cookies {
		sessReq.AddCookie(c)
	}
	sessRec := httptest.NewRecorder()
	h.ServeHTTP(sessRec, sessReq)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("session failed (%d): %s", sessRec.Code, sessRec.Body.String())
	}
	var sess struct {
		Viewer Viewer `json:"viewer"`
	}
	if err := json.Unmarshal(sessRec.Body.Bytes(), &sess); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if !strings.HasPrefix(sess.Viewer.Name, "局域网成员-") {
		t.Fatalf("expected auto guest name prefix, got %q", sess.Viewer.Name)
	}

	// 3. In-page rename updates persisted guest name and sets shared display-name cookie
	renBody := bytes.NewBufferString(`{"name":"陈律师"}`)
	renReq := httptest.NewRequest(http.MethodPost, "http://192.168.31.146:7890/whiteboard/"+openRes.Token+"/_api/viewer/rename", renBody)
	renReq.Header.Set("Content-Type", "application/json")
	renReq.Header.Set("Origin", "http://192.168.31.146:7890")
	for _, c := range cookies {
		renReq.AddCookie(c)
	}
	renRec := httptest.NewRecorder()
	h.ServeHTTP(renRec, renReq)
	if renRec.Code != http.StatusOK {
		t.Fatalf("rename failed (%d): %s", renRec.Code, renRec.Body.String())
	}

	// Verify session now reports "陈律师"
	sessReq2 := httptest.NewRequest(http.MethodGet, "http://192.168.31.146:7890/whiteboard/"+openRes.Token+"/_api/session", nil)
	for _, c := range cookies {
		sessReq2.AddCookie(c)
	}
	sessRec2 := httptest.NewRecorder()
	h.ServeHTTP(sessRec2, sessReq2)
	var sess2 struct {
		Viewer Viewer `json:"viewer"`
	}
	_ = json.Unmarshal(sessRec2.Body.Bytes(), &sess2)
	if sess2.Viewer.Name != "陈律师" {
		t.Fatalf("expected renamed viewer '陈律师', got %q", sess2.Viewer.Name)
	}
}

func TestLANShareZeroCookieWebViewDirectURLAndTokenPersistence(t *testing.T) {
	root := filepath.Join(t.TempDir(), "design-lan-nocookie")
	srv := NewServer(nil, "", nil)
	srv.SetDefaultLANShare(true, RoleEditor)
	srv.SetExternalLANPort(7890)
	defer srv.Close()

	openRes, err := srv.Open(OpenRequest{
		Root:      root,
		Type:      TypeDesign,
		Title:     "跨境并购 · 申报辖区图谱",
		SessionID: "test-lan",
		Create:    true,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !openRes.LAN.Enabled || openRes.LAN.Role != RoleEditor || openRes.LAN.Port != 7890 || openRes.LAN.Token == "" {
		t.Fatalf("expected auto-enabled LAN share on port 7890, got %+v", openRes.LAN)
	}

	h := srv.LANHandler(7890)

	// 1. Simulate Feishu WebView / strict browser opening /s/<shareToken> and DROPPING all Set-Cookie headers!
	invReq := httptest.NewRequest(http.MethodGet, "http://10.10.10.22:7890/s/"+openRes.LAN.Token, nil)
	invReq.RemoteAddr = "10.10.10.66:54321"
	invRec := httptest.NewRecorder()
	h.ServeHTTP(invRec, invReq)
	if invRec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on /s/<token>, got %d", invRec.Code)
	}
	loc := invRec.Header().Get("Location")

	// Follow redirect with ZERO cookies and Accept: text/html -> MUST return 200 editor HTML (NEVER 403 无访问权限)
	pageReq := httptest.NewRequest(http.MethodGet, "http://10.10.10.22:7890"+loc, nil)
	pageReq.RemoteAddr = "10.10.10.66:54321"
	pageReq.Header.Set("Accept", "text/html,application/xhtml+xml")
	pageRec := httptest.NewRecorder()
	h.ServeHTTP(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on zero-cookie LAN page load, got %d: %s", pageRec.Code, pageRec.Body.String())
	}
	if strings.Contains(pageRec.Body.String(), "无访问权限") {
		t.Fatalf("zero-cookie LAN page rendered 无访问权限 error card!")
	}
	if !strings.Contains(pageRec.Body.String(), "__agentlite_viewer_shim__") {
		t.Fatalf("expected injected __agentlite_viewer_shim__ in LAN editor HTML")
	}

	// 2. Zero-cookie _api/session + cookie-less in-page rename via X-AgentLite-Viewer-ID + comment creation
	sessReq := httptest.NewRequest(http.MethodGet, "http://10.10.10.22:7890/design/"+openRes.Token+"/_api/session", nil)
	sessReq.RemoteAddr = "10.10.10.66:54321"
	sessReq.Header.Set("X-AgentLite-Viewer-ID", "feishu778899")
	sessRec := httptest.NewRecorder()
	h.ServeHTTP(sessRec, sessReq)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("zero-cookie _api/session failed (%d): %s", sessRec.Code, sessRec.Body.String())
	}

	renReq := httptest.NewRequest(http.MethodPost, "http://10.10.10.22:7890/design/"+openRes.Token+"/_api/viewer/rename", bytes.NewBufferString(`{"name":"周律师"}`))
	renReq.RemoteAddr = "10.10.10.66:54321"
	renReq.Header.Set("Content-Type", "application/json")
	renReq.Header.Set("Origin", "http://10.10.10.22:7890")
	renReq.Header.Set("X-AgentLite-Viewer-ID", "feishu778899")
	renRec := httptest.NewRecorder()
	h.ServeHTTP(renRec, renReq)
	if renRec.Code != http.StatusOK {
		t.Fatalf("cookie-less rename failed (%d): %s", renRec.Code, renRec.Body.String())
	}

	cmtReq := httptest.NewRequest(http.MethodPost, "http://10.10.10.22:7890/design/"+openRes.Token+"/_api/comments/create",
		bytes.NewBufferString(`{"input":{"anchor":"Main.html#1:0","label":"申报节点","text":"此处补充欧盟 FSR 申报条件"}}`))
	cmtReq.RemoteAddr = "10.10.10.66:54321"
	cmtReq.Header.Set("Content-Type", "application/json")
	cmtReq.Header.Set("Origin", "http://10.10.10.22:7890")
	cmtReq.Header.Set("X-AgentLite-Viewer-ID", "feishu778899") // still ZERO cookies!
	cmtRec := httptest.NewRecorder()
	h.ServeHTTP(cmtRec, cmtReq)
	if cmtRec.Code != http.StatusOK {
		t.Fatalf("cookie-less comment create failed (%d): %s", cmtRec.Code, cmtRec.Body.String())
	}
	var cmtOut struct {
		Thread CommentThread `json:"thread"`
	}
	_ = json.Unmarshal(cmtRec.Body.Bytes(), &cmtOut)
	if len(cmtOut.Thread.Messages) == 0 || cmtOut.Thread.Messages[0].Author.Name != "周律师" {
		t.Fatalf("expected comment author '周律师', got %+v", cmtOut.Thread.Messages)
	}

	// 3. Second colleague directly opens copied /design/<token>/ URL without EVER touching /s/<shareToken>
	directReq := httptest.NewRequest(http.MethodGet, "http://10.10.10.22:7890/design/"+openRes.Token+"/_api/session", nil)
	directReq.RemoteAddr = "10.10.10.88:60123"
	directRec := httptest.NewRecorder()
	h.ServeHTTP(directRec, directReq)
	if directRec.Code != http.StatusOK {
		t.Fatalf("direct copied URL _api/session failed (%d): %s", directRec.Code, directRec.Body.String())
	}
	var directSess struct {
		Viewer Viewer `json:"viewer"`
	}
	_ = json.Unmarshal(directRec.Body.Bytes(), &directSess)
	if directSess.Viewer.Role != RoleEditor || !strings.HasPrefix(directSess.Viewer.Name, "局域网成员-") {
		t.Fatalf("unexpected direct colleague viewer: %+v", directSess.Viewer)
	}

	// 4. Restart server: both art.Token and share token must persist across daemon restarts
	_ = srv.Close()
	srv2 := NewServer(nil, "", nil)
	srv2.SetDefaultLANShare(true, RoleEditor)
	srv2.SetExternalLANPort(7890)
	defer srv2.Close()
	openRes2, err := srv2.Open(OpenRequest{
		Root:   root,
		Type:   TypeDesign,
		Create: false,
	})
	if err != nil {
		t.Fatalf("reopen after restart: %v", err)
	}
	if openRes2.Token != openRes.Token {
		t.Fatalf("expected persisted artifact token %q across restart, got %q", openRes.Token, openRes2.Token)
	}
	if openRes2.LAN.Token != openRes.LAN.Token {
		t.Fatalf("expected persisted share token %q across restart, got %q", openRes.LAN.Token, openRes2.LAN.Token)
	}
}
