package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentlite/internal/lanhub"
)

type extMockHost struct {
	mockHost
	blobs map[string][]byte
	wakes []AgentWakeRequest
	toast string
	clip  string
}

func (h *extMockHost) BlobPut(mod string, data []byte, ct string) (BlobDescriptor, error) {
	if h.blobs == nil {
		h.blobs = map[string][]byte{}
	}
	id := "0123456789abcdef0123456789abcdef"
	h.blobs[mod+"/"+id] = append([]byte(nil), data...)
	return BlobDescriptor{ID: id, ContentType: ct, SizeBytes: int64(len(data))}, nil
}

func (h *extMockHost) BlobGet(mod, id string) (BlobDescriptor, []byte, bool, error) {
	raw, ok := h.blobs[mod+"/"+id]
	if !ok {
		return BlobDescriptor{}, nil, false, nil
	}
	return BlobDescriptor{ID: id, ContentType: "image/png", SizeBytes: int64(len(raw))}, raw, true, nil
}

func (h *extMockHost) BlobList(mod string) ([]BlobDescriptor, error) {
	var out []BlobDescriptor
	for k, v := range h.blobs {
		if strings.HasPrefix(k, mod+"/") {
			out = append(out, BlobDescriptor{ID: strings.TrimPrefix(k, mod+"/"), ContentType: "image/png", SizeBytes: int64(len(v))})
		}
	}
	return out, nil
}

func (h *extMockHost) BlobDelete(mod, id string) error {
	delete(h.blobs, mod+"/"+id)
	return nil
}

func (h *extMockHost) WakeAgentSession(_ string, req AgentWakeRequest) error {
	h.wakes = append(h.wakes, req)
	return nil
}

func (h *extMockHost) ShowToast(_, msg string) error {
	h.toast = msg
	return nil
}

func (h *extMockHost) CopyClipboard(_, txt string) error {
	h.clip = txt
	return nil
}

func (h *extMockHost) OpenExternalURL(_, raw string) error {
	if !strings.HasPrefix(raw, "https://") {
		return net.InvalidAddrError("https only in test")
	}
	return nil
}

func (h *extMockHost) HostActorIdentity(_ string) (string, string) {
	return "actor-host", "阿泽"
}

func (h *extMockHost) LANPeersSnapshot(_ string) []map[string]any {
	return []map[string]any{{"agent_name": "同事小林", "addr": "192.168.1.22:19820"}}
}

func TestExtendedModuleSPIsBlobsAgentUIAndLANCollab(t *testing.T) {
	host := &extMockHost{mockHost: mockHost{dir: t.TempDir(), kv: map[string]json.RawMessage{}}}
	tm := NewTokenManager()
	hub := lanhub.NewHub()
	defer hub.Close()

	gw := New(host, &fakeBroker{}, tm)
	gw.SetLANHub(hub)
	if err := gw.Start(); err != nil {
		t.Fatalf("gw.Start: %v", err)
	}
	defer gw.Close()

	tok, err := tm.Issue(SessionGrant{
		ModuleID:   "demo",
		Generation: 7,
		CallerKind: "webview",
		InstanceID: "inst-1",
		Permissions: map[string]bool{
			"storage": true,
			"lan":     true,
			"llm":     true,
		},
	})
	if err != nil {
		t.Fatalf("Issue token: %v", err)
	}

	baseURL := gw.BaseURL()
	client := &http.Client{Timeout: 3 * time.Second}
	doAuth := func(method, path string, body any) (*http.Response, []byte) {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, baseURL+path, rdr)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("Do(%s %s): %v", method, path, err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp, buf.Bytes()
	}

	// 1. Test Blobs SPI + same-origin /m-blob/<mod>/<id> serving
	pngBytes := []byte{0x89, 'P', 'N', 'G', 1, 2, 3, 4}
	resp, raw := doAuth(http.MethodPost, "/v1/storage/blobs", map[string]any{
		"data_base64":  base64.StdEncoding.EncodeToString(pngBytes),
		"content_type": "image/png",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/storage/blobs status=%d body=%s", resp.StatusCode, string(raw))
	}
	var desc BlobDescriptor
	_ = json.Unmarshal(raw, &desc)
	if desc.ID == "" || !strings.HasPrefix(desc.URL, "/m-blob/demo/") {
		t.Fatalf("unexpected BlobDescriptor: %+v", desc)
	}

	pubResp, err := client.Get(baseURL + desc.URL)
	if err != nil || pubResp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s failed: err=%v status=%v", desc.URL, err, pubResp)
	}
	_ = pubResp.Body.Close()

	// 2. Test Agent Session Wakeup SPI
	resp, raw = doAuth(http.MethodPost, "/v1/agent/wake", map[string]any{
		"title":    "看板评审",
		"prompt":   "请优化第三列布局",
		"deliver":  "send",
		"blob_ids": []string{desc.ID},
	})
	if resp.StatusCode != http.StatusOK || len(host.wakes) != 1 || host.wakes[0].Prompt != "请优化第三列布局" {
		t.Fatalf("POST /v1/agent/wake status=%d body=%s wakes=%+v", resp.StatusCode, string(raw), host.wakes)
	}

	// 3. Test Desktop UI Toast & Clipboard SPIs
	resp, _ = doAuth(http.MethodPost, "/v1/ui/toast", map[string]any{"message": "已保存"})
	if resp.StatusCode != http.StatusOK || host.toast != "已保存" {
		t.Fatalf("toast SPI failed: status=%d toast=%q", resp.StatusCode, host.toast)
	}
	resp, _ = doAuth(http.MethodPost, "/v1/ui/clipboard", map[string]any{"text": "copied-link"})
	if resp.StatusCode != http.StatusOK || host.clip != "copied-link" {
		t.Fatalf("clipboard SPI failed: status=%d clip=%q", resp.StatusCode, host.clip)
	}

	// 4. Test LAN Info, Room Open, Same-Origin WebSocket Ticket & Agent Activity Broadcast!
	resp, raw = doAuth(http.MethodGet, "/v1/lan/info", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "同事小林") {
		t.Fatalf("GET /v1/lan/info status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, raw = doAuth(http.MethodPost, "/v1/lan/rooms/open", map[string]any{
		"room_id": "collab-1",
		"name":    "协同白板房间",
		"kind":    "collab",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/lan/rooms/open status=%d body=%s", resp.StatusCode, string(raw))
	}
	var openAns struct {
		Room       lanhub.RoomSummary `json:"room"`
		LocalWSURL string             `json:"local_ws_url"`
	}
	_ = json.Unmarshal(raw, &openAns)
	if openAns.LocalWSURL == "" {
		t.Fatalf("missing local_ws_url in %s", string(raw))
	}

	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + openAns.LocalWSURL
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, err := lanhub.DialWS(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("DialWS same-origin gateway LAN room: %v", err)
	}
	defer ws.Close()
	wsDeadline := time.AfterFunc(5*time.Second, func() { _ = ws.Close() })
	defer wsDeadline.Stop()

	// Wait for the server's initial "hello" frame first so the peer is
	// guaranteed registered in room.peers before we broadcast agent_act.
	gotHello := false
	for i := 0; i < 4; i++ {
		helloRaw, rerr := ws.ReadMessage()
		if rerr != nil {
			t.Fatalf("ws.ReadMessage(hello): %v", rerr)
		}
		if strings.Contains(string(helloRaw), `"type":"hello"`) {
			gotHello = true
			break
		}
	}
	if !gotHello {
		t.Fatal("expected initial hello frame over Gateway same-origin WebSocket")
	}

	// Broadcast Agent activity via /v1/agent/activity and verify WS receives it!
	resp, raw = doAuth(http.MethodPost, "/v1/agent/activity", map[string]any{
		"room_id": "collab-1",
		"activity": map[string]any{
			"actor_name": "✦ 阿泽的 Agent",
			"phase":      "act",
			"summary":    "新增了 3 张任务卡片",
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/agent/activity status=%d body=%s", resp.StatusCode, string(raw))
	}

	gotAgentAct := false
	for i := 0; i < 6; i++ {
		msgRaw, rerr := ws.ReadMessage()
		if rerr != nil {
			t.Fatalf("ws.ReadMessage: %v", rerr)
		}
		if strings.Contains(string(msgRaw), `"agent_act"`) && strings.Contains(string(msgRaw), "新增了 3 张任务卡片") {
			gotAgentAct = true
			break
		}
	}
	if !gotAgentAct {
		t.Fatal("expected agent_act trajectory over Gateway same-origin WebSocket")
	}

	// 5. Verify /_sdk/agentlite-collab.js is served cleanly
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8888/_sdk/agentlite-collab.js", nil)
	req.Host = "127.0.0.1:8888"
	gw.Handler(8888).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "AgentLiteCollab") {
		t.Fatalf("expected agentlite-collab.js 200 OK, got %d", rec.Code)
	}
}
