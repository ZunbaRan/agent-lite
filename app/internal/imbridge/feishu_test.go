package imbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewFeishuBridgeDefaults(t *testing.T) {
	b := NewFeishuBridge(FeishuConfig{Enabled: true})
	st := b.Status()
	if st.ListenAddr != DefaultListenAddr {
		t.Fatalf("expected default ListenAddr %q, got %q", DefaultListenAddr, st.ListenAddr)
	}
	if b.cfg.APIBase != DefaultFeishuAPIBase {
		t.Fatalf("expected default APIBase %q, got %q", DefaultFeishuAPIBase, b.cfg.APIBase)
	}
	if st.Running {
		t.Fatalf("expected bridge to start stopped")
	}
}

func TestFeishuBridgeSendTextTokenCacheAndRefresh(t *testing.T) {
	var tokenCalls atomic.Int32
	var sendCalls atomic.Int32
	var mu sync.Mutex
	var gotAuths []string
	var gotReceiveTypes []string
	var gotBodies []map[string]string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			n := tokenCalls.Add(1)
			var req struct {
				AppID     string `json:"app_id"`
				AppSecret string `json:"app_secret"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if req.AppID != "cli_test" || req.AppSecret != "sec_test" {
				http.Error(w, "bad creds", http.StatusUnauthorized)
				return
			}
			tok := "t-token-1"
			if n >= 2 {
				tok = "t-token-2"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":                0,
				"msg":                 "ok",
				"tenant_access_token": tok,
				"expire":              120, // refreshAhead=60s -> cached for 60s
			})
		case "/open-apis/im/v1/messages":
			sendCalls.Add(1)
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			gotAuths = append(gotAuths, r.Header.Get("Authorization"))
			gotReceiveTypes = append(gotReceiveTypes, r.URL.Query().Get("receive_id_type"))
			gotBodies = append(gotBodies, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curTime := baseTime

	b := NewFeishuBridge(FeishuConfig{
		Enabled:   true,
		AppID:     "cli_test",
		AppSecret: "sec_test",
		APIBase:   srv.URL,
	})
	b.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	ctx := context.Background()
	// First send fetches t-token-1.
	if err := b.SendText(ctx, "open_id", "ou_123", "hello 1"); err != nil {
		t.Fatalf("SendText #1: %v", err)
	}
	// Second send 30s later reuses cached t-token-1.
	clockMu.Lock()
	curTime = baseTime.Add(30 * time.Second)
	clockMu.Unlock()
	if err := b.SendText(ctx, "chat_id", "oc_456", "hello 2"); err != nil {
		t.Fatalf("SendText #2: %v", err)
	}
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("expected cached token (1 fetch), got %d fetches", got)
	}

	// Third send 65s after start triggers automatic expiry refresh -> t-token-2.
	clockMu.Lock()
	curTime = baseTime.Add(65 * time.Second)
	clockMu.Unlock()
	if err := b.SendText(ctx, "", "ou_789", "hello 3"); err != nil {
		t.Fatalf("SendText #3: %v", err)
	}
	if got := tokenCalls.Load(); got != 2 {
		t.Fatalf("expected refreshed token (2 fetches), got %d fetches", got)
	}
	if got := sendCalls.Load(); got != 3 {
		t.Fatalf("expected 3 message sends, got %d", got)
	}

	mu.Lock()
	defer mu.Unlock()
	wantAuths := []string{"Bearer t-token-1", "Bearer t-token-1", "Bearer t-token-2"}
	wantTypes := []string{"open_id", "chat_id", "open_id"}
	for i := range wantAuths {
		if gotAuths[i] != wantAuths[i] {
			t.Errorf("call %d auth = %q, want %q", i, gotAuths[i], wantAuths[i])
		}
		if gotReceiveTypes[i] != wantTypes[i] {
			t.Errorf("call %d receive_id_type = %q, want %q", i, gotReceiveTypes[i], wantTypes[i])
		}
	}
	if gotBodies[0]["receive_id"] != "ou_123" || gotBodies[0]["msg_type"] != "text" {
		t.Errorf("unexpected body[0]: %+v", gotBodies[0])
	}
	var content map[string]string
	if err := json.Unmarshal([]byte(gotBodies[0]["content"]), &content); err != nil || content["text"] != "hello 1" {
		t.Errorf("unexpected content[0]: %q (err=%v)", gotBodies[0]["content"], err)
	}

	st := b.Status()
	if st.OutboundCount != 3 || st.LastError != "" {
		t.Fatalf("unexpected status after sends: %+v", st)
	}
}

func TestFeishuBridgeSendTextRetriesInvalidToken(t *testing.T) {
	var tokenCalls atomic.Int32
	var sendCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			n := tokenCalls.Add(1)
			tok := "stale-tok"
			if n > 1 {
				tok = "fresh-tok"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":                0,
				"tenant_access_token": tok,
				"expire":              7200,
			})
		case "/open-apis/im/v1/messages":
			sendCalls.Add(1)
			if r.Header.Get("Authorization") == "Bearer stale-tok" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 99991663,
					"msg":  "invalid tenant_access_token",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
		}
	}))
	defer srv.Close()

	b := NewFeishuBridge(FeishuConfig{
		AppID:     "cli_a",
		AppSecret: "sec_a",
		APIBase:   srv.URL,
	})
	if err := b.SendText(context.Background(), "open_id", "ou_1", "retry me"); err != nil {
		t.Fatalf("SendText retry failed: %v", err)
	}
	if tokenCalls.Load() != 2 || sendCalls.Load() != 2 {
		t.Fatalf("expected 2 token calls and 2 send calls, got token=%d send=%d", tokenCalls.Load(), sendCalls.Load())
	}
}

func TestFeishuBridgeSendWebhookText(t *testing.T) {
	var payloads []map[string]any
	var mu sync.Mutex
	var failNext atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		payloads = append(payloads, p)
		mu.Unlock()
		if failNext.Load() {
			_ = json.NewEncoder(w).Encode(map[string]any{"StatusCode": 19021, "StatusMessage": "sign match fail"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"StatusCode": 0, "StatusMessage": "success"})
	}))
	defer srv.Close()

	b := NewFeishuBridge(FeishuConfig{WebhookURL: srv.URL})

	// Plain text webhook.
	if err := b.SendWebhookText(context.Background(), "", "build succeeded"); err != nil {
		t.Fatalf("SendWebhookText plain: %v", err)
	}
	// Post webhook with title.
	if err := b.SendWebhookText(context.Background(), "Daily Digest", "All checks green"); err != nil {
		t.Fatalf("SendWebhookText post: %v", err)
	}

	mu.Lock()
	if len(payloads) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 webhook calls, got %d", len(payloads))
	}
	if payloads[0]["msg_type"] != "text" {
		t.Errorf("payload[0] msg_type = %v, want text", payloads[0]["msg_type"])
	}
	if payloads[1]["msg_type"] != "post" {
		t.Errorf("payload[1] msg_type = %v, want post", payloads[1]["msg_type"])
	}
	mu.Unlock()

	if st := b.Status(); st.OutboundCount != 2 {
		t.Fatalf("expected OutboundCount=2, got %d", st.OutboundCount)
	}

	// Error status code from Feishu webhook records LastError.
	failNext.Store(true)
	if err := b.SendWebhookText(context.Background(), "", "will fail"); err == nil {
		t.Fatalf("expected error on non-zero StatusCode")
	}
	if st := b.Status(); st.LastError == "" || !strings.Contains(st.LastError, "19021") {
		t.Fatalf("expected LastError containing 19021, got %q", st.LastError)
	}
}

func TestFeishuHandlerURLVerificationAndTokenMismatch(t *testing.T) {
	b := NewFeishuBridge(FeishuConfig{
		VerificationToken: "secret-verify-tok",
	})
	h := b.Handler(nil)

	// Valid challenge.
	req := httptest.NewRequest(http.MethodPost, "/feishu/events", strings.NewReader(`{"type":"url_verification","challenge":"ch_abc123","token":"secret-verify-tok"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid challenge status = %d, want 200", rec.Code)
	}
	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp["challenge"] != "ch_abc123" {
		t.Fatalf("unexpected challenge response: %s (err=%v)", rec.Body.String(), err)
	}

	// Token mismatch -> 403 Forbidden.
	reqBad := httptest.NewRequest(http.MethodPost, "/feishu/events", strings.NewReader(`{"type":"url_verification","challenge":"ch_abc123","token":"wrong-token"}`))
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusForbidden {
		t.Fatalf("mismatch token status = %d, want 403", recBad.Code)
	}

	// GET method -> 405 Method Not Allowed.
	reqGet := httptest.NewRequest(http.MethodGet, "/feishu/events", nil)
	recGet := httptest.NewRecorder()
	h.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", recGet.Code)
	}
}

func TestFeishuHandlerInboundParseDedupAndAllowlist(t *testing.T) {
	b := NewFeishuBridge(FeishuConfig{
		VerificationToken: "vtok-99",
		AllowedOpenIDs:    []string{"ou_allowed_1", "ou_allowed_2"},
	})
	// Use small LRU capacity so we can test bounded eviction too.
	b.dedup = newEventDeduper(2)

	got := make(chan InboundMessage, 8)
	h := b.Handler(func(m InboundMessage) {
		got <- m
	})

	makeEvent := func(eventID, msgID, openID, token, text string) string {
		contentBytes, _ := json.Marshal(map[string]string{"text": text})
		payload := map[string]any{
			"schema": "2.0",
			"header": map[string]any{
				"event_id":   eventID,
				"event_type": "im.message.receive_v1",
				"token":      token,
			},
			"event": map[string]any{
				"sender": map[string]any{
					"sender_id": map[string]any{
						"open_id": openID,
					},
				},
				"message": map[string]any{
					"message_id":   msgID,
					"chat_id":      "oc_chat_1",
					"chat_type":    "group",
					"message_type": "text",
					"content":      string(contentBytes),
					"mentions": []map[string]string{
						{"key": "@_user_1", "name": "Agent Lite"},
					},
				},
			},
		}
		raw, _ := json.Marshal(payload)
		return string(raw)
	}

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Bad token on v2 event -> 403.
	if rec := post(makeEvent("ev_badtok", "om_0", "ou_allowed_1", "wrong", "hi")); rec.Code != http.StatusForbidden {
		t.Fatalf("bad event token status = %d, want 403", rec.Code)
	}

	// 2. Disallowed sender -> 200 filtered, no callback.
	if rec := post(makeEvent("ev_denied", "om_1", "ou_stranger", "vtok-99", "intruder")); rec.Code != http.StatusOK {
		t.Fatalf("filtered event status = %d, want 200", rec.Code)
	}

	// 3. Allowed sender with @_user_1 and @_user_2 placeholders -> parsed & stripped cleanly!
	if rec := post(makeEvent("ev_1", "om_2", "ou_allowed_1", "vtok-99", "@_user_1  帮我总结  @_user_2 今天的会议\n第二行 @_user_3 ")); rec.Code != http.StatusOK {
		t.Fatalf("valid event status = %d, want 200", rec.Code)
	}
	select {
	case m := <-got:
		if m.EventID != "ev_1" || m.MessageID != "om_2" || m.ChatID != "oc_chat_1" || m.SenderOpenID != "ou_allowed_1" || m.ChatType != "group" {
			t.Fatalf("unexpected inbound metadata: %+v", m)
		}
		wantText := "帮我总结 今天的会议\n第二行"
		if m.Text != wantText {
			t.Fatalf("Text = %q, want %q", m.Text, wantText)
		}
		if m.ReceivedAt.IsZero() {
			t.Fatalf("expected non-zero ReceivedAt")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for inbound message")
	}

	// 4. Duplicate event_id "ev_1" -> 200 duplicate, no callback!
	if rec := post(makeEvent("ev_1", "om_2", "ou_allowed_1", "vtok-99", "duplicate")); rec.Code != http.StatusOK {
		t.Fatalf("duplicate event status = %d, want 200", rec.Code)
	}

	// 5. Fill LRU (cap=2): ev_2 and ev_3 evict ev_1.
	if rec := post(makeEvent("ev_2", "om_3", "ou_allowed_2", "vtok-99", "msg two")); rec.Code != http.StatusOK {
		t.Fatalf("ev_2 status = %d", rec.Code)
	}
	if rec := post(makeEvent("ev_3", "om_4", "ou_allowed_2", "vtok-99", "msg three")); rec.Code != http.StatusOK {
		t.Fatalf("ev_3 status = %d", rec.Code)
	}

	received := make([]string, 0, 2)
	for i := 0; i < 2; i++ {
		select {
		case m := <-got:
			received = append(received, m.EventID+":"+m.Text)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for msg %d", i+2)
		}
	}
	// Ensure no stray callbacks from denied or duplicate events.
	select {
	case extra := <-got:
		t.Fatalf("unexpected extra callback: %+v", extra)
	case <-time.After(50 * time.Millisecond):
	}

	if st := b.Status(); st.InboundCount != 3 {
		t.Fatalf("expected InboundCount=3, got %d (received=%v)", st.InboundCount, received)
	}

	// Since LRU cap=2 now holds [ev_3, ev_2], ev_1 was evicted and would be accepted again if resent.
	if b.dedup.Seen("ev_2") != true || b.dedup.Seen("ev_3") != true {
		t.Fatalf("expected ev_2 and ev_3 to remain in LRU cache")
	}
}

func TestFeishuBridgeStartAndClose(t *testing.T) {
	b := NewFeishuBridge(FeishuConfig{
		Enabled:    true,
		ListenAddr: "127.0.0.1:0",
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	got := make(chan InboundMessage, 1)
	if err := b.Start(ctx, func(m InboundMessage) { got <- m }); err != nil {
		t.Fatalf("Start: %v", err)
	}
	st := b.Status()
	if !st.Running || st.ListenAddr == "" || st.ListenAddr == "127.0.0.1:0" {
		t.Fatalf("unexpected running status: %+v", st)
	}

	body := `{"schema":"2.0","header":{"event_id":"ev_live","event_type":"im.message.receive_v1"},"event":{"sender":{"sender_id":{"open_id":"ou_live"}},"message":{"message_id":"om_live","chat_id":"oc_live","chat_type":"p2p","message_type":"text","content":"{\"text\":\"@_user_1 ping\"}"}}}`
	resp, err := http.Post("http://"+st.ListenAddr+"/feishu/events", "application/json", bytes.NewBufferString(body))
	if err != nil {
		t.Fatalf("POST live bridge: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("live POST status = %d, want 200", resp.StatusCode)
	}

	select {
	case m := <-got:
		if m.Text != "ping" || m.SenderOpenID != "ou_live" {
			t.Fatalf("unexpected live message: %+v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for live bridge message")
	}

	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Second Close is idempotent.
	if err := b.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if st := b.Status(); st.Running {
		t.Fatalf("expected Running=false after Close")
	}
}
