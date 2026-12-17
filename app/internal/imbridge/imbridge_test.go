package imbridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFeishuDomainDefaultsAndTestConnection(t *testing.T) {
	// Default Feishu domain -> open.feishu.cn
	bf := NewFeishuBridge(FeishuConfig{})
	if bf.cfg.APIBase != DefaultFeishuAPIBase || bf.cfg.Domain != "feishu" {
		t.Fatalf("expected feishu default APIBase=%q, got domain=%q base=%q", DefaultFeishuAPIBase, bf.cfg.Domain, bf.cfg.APIBase)
	}

	// Lark domain -> open.larksuite.com
	bl := NewFeishuBridge(FeishuConfig{Domain: "lark"})
	if bl.cfg.APIBase != DefaultLarkAPIBase || bl.cfg.Domain != "lark" {
		t.Fatalf("expected lark APIBase=%q, got domain=%q base=%q", DefaultLarkAPIBase, bl.cfg.Domain, bl.cfg.APIBase)
	}

	// Live tenant_access_token TestConnection + SendDefaultText
	var gotReceiveID, gotText string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			var req struct {
				AppID     string `json:"app_id"`
				AppSecret string `json:"app_secret"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.AppID != "cli_good" || req.AppSecret != "sec_good" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 10003, "msg": "invalid app_secret"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":                0,
				"msg":                 "ok",
				"tenant_access_token": "t-live-token",
				"expire":              7200,
			})
		case "/open-apis/im/v1/messages":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotReceiveID = body["receive_id"]
			var content map[string]string
			_ = json.Unmarshal([]byte(body["content"]), &content)
			gotText = content["text"]
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	okBridge := NewFeishuBridge(FeishuConfig{
		Enabled:       true,
		Domain:        "lark",
		AppID:         "cli_good",
		AppSecret:     "sec_good",
		EncryptKey:    "enc_123",
		DefaultChatID: "oc_default_99",
		APIBase:       srv.URL,
	})
	res, err := okBridge.TestConnection(context.Background())
	if err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}
	if res.Mode != "openapi" || res.Domain != "lark" || res.AppID != "cli_good" {
		t.Fatalf("unexpected FeishuTestResult: %+v", res)
	}

	if err := okBridge.SendDefaultText(context.Background(), "hello lark default chat"); err != nil {
		t.Fatalf("SendDefaultText failed: %v", err)
	}
	if gotReceiveID != "oc_default_99" || gotText != "hello lark default chat" {
		t.Fatalf("unexpected default send: receive_id=%q text=%q", gotReceiveID, gotText)
	}

	// Bad credentials fail cleanly
	badBridge := NewFeishuBridge(FeishuConfig{
		AppID:     "cli_good",
		AppSecret: "wrong",
		APIBase:   srv.URL,
	})
	if _, err := badBridge.TestConnection(context.Background()); err == nil || !strings.Contains(err.Error(), "10003") {
		t.Fatalf("expected error code 10003, got %v", err)
	}

	// Webhook-only TestConnection validates URL cleanly
	whBridge := NewFeishuBridge(FeishuConfig{WebhookURL: "https://open.feishu.cn/open-apis/bot/v2/hook/abc"})
	whRes, err := whBridge.TestConnection(context.Background())
	if err != nil || whRes.Mode != "webhook" {
		t.Fatalf("expected webhook test ok, got res=%+v err=%v", whRes, err)
	}

	// Empty config errors cleanly
	if _, err := NewFeishuBridge(FeishuConfig{}).TestConnection(context.Background()); err == nil {
		t.Fatalf("expected error for empty FeishuConfig")
	}
}

func TestTelegramTestConnectionAndSendMessage(t *testing.T) {
	var mu sync.Mutex
	var sentTexts []string
	var sentChatID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot12345:GOOD_TOKEN/getMe":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": map[string]any{
					"id":         12345,
					"is_bot":     true,
					"first_name": "Agent Lite Bot",
					"username":   "agent_lite_bot",
				},
			})
		case "/bot12345:GOOD_TOKEN/sendMessage":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sentChatID, _ = body["chat_id"].(string)
			txt, _ := body["text"].(string)
			sentTexts = append(sentTexts, txt)
			msgID := len(sentTexts) + 100
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"result": map[string]any{"message_id": msgID},
			})
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":          false,
				"error_code":  401,
				"description": "Unauthorized",
			})
		}
	}))
	defer srv.Close()

	tb := NewTelegramBridge(TelegramConfig{
		Enabled:  true,
		BotToken: "12345:GOOD_TOKEN",
		BaseURL:  srv.URL,
	})

	info, err := tb.TestConnection(context.Background())
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if info.ID != 12345 || info.Username != "agent_lite_bot" || info.FirstName != "Agent Lite Bot" {
		t.Fatalf("unexpected bot info: %+v", info)
	}
	if st := tb.Status(); st.BotUsername != "agent_lite_bot" || st.LastError != "" {
		t.Fatalf("unexpected status: %+v", st)
	}

	// Send short message
	msgID, err := tb.SendMessage(context.Background(), "998877", "Hello from Agent Lite")
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if msgID != 101 || sentChatID != "998877" {
		t.Fatalf("unexpected send result: msgID=%d chatID=%q", msgID, sentChatID)
	}

	// Send long message (> 4096 runes) splits cleanly into chunks
	longMsg := strings.Repeat("a", 5000)
	msgID2, err := tb.SendMessage(context.Background(), "998877", longMsg)
	if err != nil {
		t.Fatalf("SendMessage long: %v", err)
	}
	mu.Lock()
	chunkCount := len(sentTexts)
	mu.Unlock()
	if chunkCount != 3 || msgID2 != 103 {
		t.Fatalf("expected 3 total sent chunks and msgID=103, got chunks=%d msgID=%d", chunkCount, msgID2)
	}
	if st := tb.Status(); st.OutboundCount != 2 {
		t.Fatalf("expected OutboundCount=2, got %d", st.OutboundCount)
	}

	// Invalid token fails cleanly
	badTB := NewTelegramBridge(TelegramConfig{BotToken: "bad:token", BaseURL: srv.URL})
	if _, err := badTB.TestConnection(context.Background()); err == nil || !strings.Contains(err.Error(), "Unauthorized") {
		t.Fatalf("expected Unauthorized error, got %v", err)
	}
}

func TestTelegramGetUpdatesAllowlistAndPollingLifecycle(t *testing.T) {
	var pollCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot999:POLL_TOK/getUpdates" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Offset int64 `json:"offset"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		callNum := pollCalls.Add(1)
		if callNum == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": []map[string]any{
					{
						"update_id": 10,
						"message": map[string]any{
							"message_id": 1,
							"date":       1765680000,
							"text":       "from stranger",
							"from":       map[string]any{"id": 500, "first_name": "Stranger"},
							"chat":       map[string]any{"id": 500, "type": "private"},
						},
					},
					{
						"update_id": 11,
						"message": map[string]any{
							"message_id": 2,
							"date":       1765680005,
							"text":       "summarize today's inbox",
							"from":       map[string]any{"id": 42, "first_name": "Alice", "last_name": "Wu", "username": "alicewu"},
							"chat":       map[string]any{"id": 42, "type": "private"},
						},
					},
					{
						"update_id": 12,
						"message": map[string]any{
							"message_id": 3,
							"date":       1765680010,
							"caption":    "photo caption",
							"from":       map[string]any{"id": 42, "first_name": "Alice"},
							"chat":       map[string]any{"id": 42, "type": "private"},
						},
					},
				},
			})
			return
		}
		// Subsequent calls should advance offset to 13
		if req.Offset != 13 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Block until client context cancels (simulating long poll)
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": []any{}})
		}
	}))
	defer srv.Close()

	tb := NewTelegramBridge(TelegramConfig{
		Enabled:         true,
		BotToken:        "999:POLL_TOK",
		AllowedChatIDs:  []string{"42"},
		PollIntervalSec: 1,
		BaseURL:         srv.URL,
	})
	tb.pollTimeoutSec = 1

	got := make(chan TelegramInboundMessage, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := tb.Start(ctx, func(m TelegramInboundMessage) {
		got <- m
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	var received []TelegramInboundMessage
	for i := 0; i < 2; i++ {
		select {
		case m := <-got:
			received = append(received, m)
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for telegram message #%d", i+1)
		}
	}

	if received[0].UpdateID != 11 || received[0].Text != "summarize today's inbox" || received[0].SenderUsername != "alicewu" || received[0].SenderName != "Alice Wu" {
		t.Fatalf("unexpected msg[0]: %+v", received[0])
	}
	if received[1].UpdateID != 12 || received[1].Text != "photo caption" {
		t.Fatalf("unexpected msg[1]: %+v", received[1])
	}

	// Clean Close cancels in-flight long poll promptly
	closeDone := make(chan error, 1)
	go func() { closeDone <- tb.Close() }()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("TelegramBridge.Close() did not cancel in-flight long poll promptly")
	}

	// Idempotent second Close
	if err := tb.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	st := tb.Status()
	if st.Running || st.InboundCount != 2 {
		t.Fatalf("unexpected final status: %+v", st)
	}
}

func TestRemoteIMGuardBlocksCheckScriptCommandsAndContext(t *testing.T) {
	fsMsg := InboundMessage{
		EventID: "ev-1",
		ChatID:  "oc_1",
		Text:    "/schedule add --mode check_script --script 'return {wake:true, prompt:\"hi\"}'",
	}
	if err := fsMsg.GuardScheduleCommand(); !errors.Is(err, ErrRemoteCheckScriptBlocked) {
		t.Fatalf("expected Feishu check_script command blocked, got %v", err)
	}
	fsCtx := fsMsg.Context(context.Background())
	if origin, ok := RemoteOrigin(fsCtx); !ok || origin != "feishu" {
		t.Fatalf("expected feishu remote origin, got %q %v", origin, ok)
	}
	if err := GuardCheckScriptContext(fsCtx); !errors.Is(err, ErrRemoteCheckScriptBlocked) {
		t.Fatalf("expected GuardCheckScriptContext to block feishu context, got %v", err)
	}

	tgMsg := TelegramInboundMessage{
		UpdateID: 1,
		ChatID:   42,
		Text:     "schedule_manage test_script check_script",
	}
	if err := tgMsg.GuardScheduleCommand(); !errors.Is(err, ErrRemoteCheckScriptBlocked) {
		t.Fatalf("expected Telegram test_script command blocked, got %v", err)
	}
	tgCtx := tgMsg.Context(context.Background())
	if origin, ok := RemoteOrigin(tgCtx); !ok || origin != "telegram" {
		t.Fatalf("expected telegram remote origin, got %q %v", origin, ok)
	}
	if err := GuardCheckScriptContext(tgCtx); !errors.Is(err, ErrRemoteCheckScriptBlocked) {
		t.Fatalf("expected GuardCheckScriptContext to block telegram context, got %v", err)
	}

	// Normal chat message passes command filter cleanly.
	normal := InboundMessage{Text: "What's on my schedule today?"}
	if err := normal.GuardScheduleCommand(); err != nil {
		t.Fatalf("normal schedule question should not be blocked: %v", err)
	}
}
