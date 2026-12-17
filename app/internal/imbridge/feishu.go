// Package imbridge implements pure-Go messaging platform bridges for Agent Lite.
package imbridge

import (
	"bytes"
	"container/list"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultListenAddr is the default local address for the Feishu event webhook server.
	DefaultListenAddr = "127.0.0.1:19822"
	// DefaultFeishuAPIBase is the default Feishu OpenAPI base URL.
	DefaultFeishuAPIBase = "https://open.feishu.cn"
	// DefaultLarkAPIBase is the default international Lark OpenAPI base URL.
	DefaultLarkAPIBase = "https://open.larksuite.com"

	defaultDedupCapacity = 1024
	maxWebhookBodyBytes  = 1 << 20 // 1 MiB
	maxAPIResponseBytes  = 256 << 10
)

var (
	reMentionPlaceholder = regexp.MustCompile(`@_user_\d+`)
	reInlineSpaces       = regexp.MustCompile(`[ \t]{2,}`)
)

// FeishuConfig configures a FeishuBridge instance (supports both App ID/Secret OpenAPI
// and backwards-compatible Custom Bot Webhook).
type FeishuConfig struct {
	Enabled           bool     `json:"enabled"`
	Domain            string   `json:"domain,omitempty"` // "feishu" (default) or "lark"
	AppID             string   `json:"app_id,omitempty"`
	AppSecret         string   `json:"app_secret,omitempty"`
	EncryptKey        string   `json:"encrypt_key,omitempty"`
	VerificationToken string   `json:"verification_token,omitempty"`
	DefaultChatID     string   `json:"default_chat_id,omitempty"`
	WebhookURL        string   `json:"webhook_url,omitempty"`
	ListenAddr        string   `json:"listen_addr,omitempty"`
	AllowedOpenIDs    []string `json:"allowed_open_ids,omitempty"`
	APIBase           string   `json:"api_base,omitempty"`
}

// FeishuTestResult summarizes a Feishu/Lark connection verification check.
type FeishuTestResult struct {
	Mode   string `json:"mode"`   // "openapi" | "webhook"
	Domain string `json:"domain"` // "feishu" | "lark"
	AppID  string `json:"app_id,omitempty"`
	Detail string `json:"detail"`
}

// InboundMessage represents a normalized incoming Feishu IM message.
type InboundMessage struct {
	EventID      string    `json:"event_id"`
	MessageID    string    `json:"message_id"`
	ChatID       string    `json:"chat_id"`
	SenderOpenID string    `json:"sender_open_id"`
	ChatType     string    `json:"chat_type"`
	Text         string    `json:"text"`
	ReceivedAt   time.Time `json:"received_at"`
}

// Context returns a context tagged with remote origin "feishu" so tools invoked
// on behalf of this inbound IM message cannot bypass desktop-only Confirm gates.
func (m InboundMessage) Context(parent context.Context) context.Context {
	return WithRemoteOrigin(parent, "feishu")
}

// GuardScheduleCommand rejects remote Feishu commands attempting to create, edit,
// or dry-run a check_script without desktop confirmation.
func (m InboundMessage) GuardScheduleCommand() error {
	return ValidateRemoteScheduleCommand("feishu", m.Text)
}

// BridgeStatus summarizes the runtime state and counters of a FeishuBridge.
type BridgeStatus struct {
	Running       bool   `json:"running"`
	ListenAddr    string `json:"listen_addr"`
	InboundCount  int64  `json:"inbound_count"`
	OutboundCount int64  `json:"outbound_count"`
	LastError     string `json:"last_error,omitempty"`
}

// FeishuBridge provides pure-Go outbound messaging (Custom Bot Webhook & OpenAPI)
// and inbound event callback handling for Feishu/Lark bots.
type FeishuBridge struct {
	cfg        FeishuConfig
	allowedIDs map[string]struct{}
	httpClient *http.Client
	now        func() time.Time

	tokenMu        sync.Mutex
	cachedToken    string
	tokenExpiresAt time.Time

	dedup *eventDeduper

	mu            sync.RWMutex
	running       bool
	listenAddr    string
	inboundCount  int64
	outboundCount int64
	lastErr       string
	httpSrv       *http.Server
	httpLn        net.Listener
	stopCh        chan struct{}
}

// NewFeishuBridge constructs a FeishuBridge with sensible defaults applied.
func NewFeishuBridge(cfg FeishuConfig) *FeishuBridge {
	cfg.ListenAddr = strings.TrimSpace(cfg.ListenAddr)
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = DefaultListenAddr
	}
	cfg.Domain = strings.ToLower(strings.TrimSpace(cfg.Domain))
	if cfg.Domain != "lark" {
		cfg.Domain = "feishu"
	}
	cfg.APIBase = strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if cfg.APIBase == "" {
		if cfg.Domain == "lark" {
			cfg.APIBase = DefaultLarkAPIBase
		} else {
			cfg.APIBase = DefaultFeishuAPIBase
		}
	}
	cfg.AppID = strings.TrimSpace(cfg.AppID)
	cfg.AppSecret = strings.TrimSpace(cfg.AppSecret)
	cfg.EncryptKey = strings.TrimSpace(cfg.EncryptKey)
	cfg.VerificationToken = strings.TrimSpace(cfg.VerificationToken)
	cfg.DefaultChatID = strings.TrimSpace(cfg.DefaultChatID)
	cfg.WebhookURL = strings.TrimSpace(cfg.WebhookURL)

	allowed := make(map[string]struct{}, len(cfg.AllowedOpenIDs))
	for _, id := range cfg.AllowedOpenIDs {
		id = strings.TrimSpace(id)
		if id != "" {
			allowed[id] = struct{}{}
		}
	}

	return &FeishuBridge{
		cfg:        cfg,
		allowedIDs: allowed,
		httpClient: &http.Client{Timeout: 10 * time.Second},
		now:        time.Now,
		dedup:      newEventDeduper(defaultDedupCapacity),
		listenAddr: cfg.ListenAddr,
	}
}

// Status returns a thread-safe snapshot of the bridge's current status.
func (b *FeishuBridge) Status() BridgeStatus {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return BridgeStatus{
		Running:       b.running,
		ListenAddr:    b.listenAddr,
		InboundCount:  b.inboundCount,
		OutboundCount: b.outboundCount,
		LastError:     b.lastErr,
	}
}

// TestConnection verifies Feishu/Lark credentials.
// When AppID and AppSecret are configured, it performs a live tenant_access_token
// handshake against the configured Feishu/Lark OpenAPI endpoint.
// When only WebhookURL is configured, it validates the webhook URL structure.
func (b *FeishuBridge) TestConnection(ctx context.Context) (FeishuTestResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if b.cfg.AppID != "" || b.cfg.AppSecret != "" {
		if b.cfg.AppID == "" || b.cfg.AppSecret == "" {
			err := errors.New("both feishu app_id and app_secret are required")
			b.recordError(err)
			return FeishuTestResult{}, err
		}
		if _, err := b.getTenantAccessToken(ctx, true); err != nil {
			b.recordError(err)
			return FeishuTestResult{}, err
		}
		b.mu.Lock()
		b.lastErr = ""
		b.mu.Unlock()
		return FeishuTestResult{
			Mode:   "openapi",
			Domain: b.cfg.Domain,
			AppID:  b.cfg.AppID,
			Detail: fmt.Sprintf("tenant_access_token verified (%s · %s)", b.cfg.Domain, b.cfg.AppID),
		}, nil
	}
	if b.cfg.WebhookURL != "" {
		u, err := url.Parse(b.cfg.WebhookURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || strings.TrimSpace(u.Host) == "" {
			err = errors.New("invalid feishu webhook URL (expected https://...)")
			b.recordError(err)
			return FeishuTestResult{}, err
		}
		return FeishuTestResult{
			Mode:   "webhook",
			Domain: b.cfg.Domain,
			Detail: fmt.Sprintf("webhook URL configured (%s)", u.Host),
		}, nil
	}
	err := errors.New("configure Feishu App ID + App Secret or a Webhook URL first")
	b.recordError(err)
	return FeishuTestResult{}, err
}

// SendDefaultText sends a text message via OpenAPI to DefaultChatID when configured,
// falling back to WebhookURL when present.
func (b *FeishuBridge) SendDefaultText(ctx context.Context, text string) error {
	if b.cfg.AppID != "" && b.cfg.AppSecret != "" && b.cfg.DefaultChatID != "" {
		return b.SendText(ctx, "chat_id", b.cfg.DefaultChatID, text)
	}
	if b.cfg.WebhookURL != "" {
		return b.SendWebhookText(ctx, "", text)
	}
	err := errors.New("feishu default_chat_id (with app credentials) or webhook_url is required")
	b.recordError(err)
	return err
}

// SendWebhookText sends a message via a Feishu Custom Bot Webhook.
// When title is empty it sends msg_type "text"; otherwise it sends a rich "post".
func (b *FeishuBridge) SendWebhookText(ctx context.Context, title, text string) error {
	if b.cfg.WebhookURL == "" {
		err := errors.New("feishu webhook URL is not configured")
		b.recordError(err)
		return err
	}
	title = strings.TrimSpace(title)
	text = strings.TrimSpace(text)
	if title == "" && text == "" {
		err := errors.New("feishu webhook message text is required")
		b.recordError(err)
		return err
	}

	var payload any
	if title == "" {
		payload = map[string]any{
			"msg_type": "text",
			"content": map[string]string{
				"text": text,
			},
		}
	} else {
		payload = map[string]any{
			"msg_type": "post",
			"content": map[string]any{
				"post": map[string]any{
					"zh_cn": map[string]any{
						"title": title,
						"content": [][]map[string]string{
							{
								{
									"tag":  "text",
									"text": text,
								},
							},
						},
					},
				},
			},
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		b.recordError(err)
		return fmt.Errorf("marshal feishu webhook payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg.WebhookURL, bytes.NewReader(body))
	if err != nil {
		b.recordError(err)
		return fmt.Errorf("build feishu webhook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.httpClient.Do(req)
	if err != nil {
		b.recordError(err)
		return fmt.Errorf("post feishu webhook: %w", err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err = fmt.Errorf("feishu webhook HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		b.recordError(err)
		return err
	}

	var whResp struct {
		Code          int    `json:"code"`
		Msg           string `json:"msg"`
		StatusCode    int    `json:"StatusCode"`
		StatusMessage string `json:"StatusMessage"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &whResp); err == nil {
			if whResp.Code != 0 {
				err = fmt.Errorf("feishu webhook error code=%d: %s", whResp.Code, whResp.Msg)
				b.recordError(err)
				return err
			}
			if whResp.StatusCode != 0 {
				err = fmt.Errorf("feishu webhook error status=%d: %s", whResp.StatusCode, whResp.StatusMessage)
				b.recordError(err)
				return err
			}
		}
	}

	b.recordOutboundSuccess()
	return nil
}

// SendText sends a text message using Feishu OpenAPI /open-apis/im/v1/messages,
// automatically fetching and caching tenant_access_token with expiry refresh.
func (b *FeishuBridge) SendText(ctx context.Context, receiveIDType, receiveID, text string) error {
	receiveIDType = strings.TrimSpace(receiveIDType)
	if receiveIDType == "" {
		receiveIDType = "open_id"
	}
	receiveID = strings.TrimSpace(receiveID)
	text = strings.TrimSpace(text)
	if receiveID == "" {
		err := errors.New("feishu receive_id is required")
		b.recordError(err)
		return err
	}
	if text == "" {
		err := errors.New("feishu message text is required")
		b.recordError(err)
		return err
	}

	tok, err := b.getTenantAccessToken(ctx, false)
	if err != nil {
		b.recordError(err)
		return err
	}

	code, err := b.sendTextWithToken(ctx, tok, receiveIDType, receiveID, text)
	if err != nil && isTokenInvalidError(code) {
		// Retry once with a freshly fetched tenant_access_token.
		tok, refreshErr := b.getTenantAccessToken(ctx, true)
		if refreshErr != nil {
			b.recordError(refreshErr)
			return refreshErr
		}
		_, err = b.sendTextWithToken(ctx, tok, receiveIDType, receiveID, text)
	}
	if err != nil {
		b.recordError(err)
		return err
	}

	b.recordOutboundSuccess()
	return nil
}

func (b *FeishuBridge) sendTextWithToken(ctx context.Context, token, receiveIDType, receiveID, text string) (int, error) {
	contentJSON, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return 0, fmt.Errorf("marshal feishu text content: %w", err)
	}
	reqPayload := map[string]string{
		"receive_id": receiveID,
		"msg_type":   "text",
		"content":    string(contentJSON),
	}
	body, err := json.Marshal(reqPayload)
	if err != nil {
		return 0, fmt.Errorf("marshal feishu im request: %w", err)
	}

	endpoint := fmt.Sprintf("%s/open-apis/im/v1/messages?receive_id_type=%s", b.cfg.APIBase, url.QueryEscape(receiveIDType))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("build feishu im request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("call feishu im/v1/messages: %w", err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	var apiResp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	_ = json.Unmarshal(raw, &apiResp)

	if resp.StatusCode == http.StatusUnauthorized {
		return 99991663, fmt.Errorf("feishu im/v1/messages HTTP 401: %s", strings.TrimSpace(string(raw)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return apiResp.Code, fmt.Errorf("feishu im/v1/messages HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if apiResp.Code != 0 {
		return apiResp.Code, fmt.Errorf("feishu im/v1/messages error code=%d: %s", apiResp.Code, apiResp.Msg)
	}
	return 0, nil
}

func isTokenInvalidError(code int) bool {
	return code == 99991663 || code == 99991661 || code == 99991664
}

func (b *FeishuBridge) getTenantAccessToken(ctx context.Context, forceRefresh bool) (string, error) {
	if b.cfg.AppID == "" || b.cfg.AppSecret == "" {
		return "", errors.New("feishu app_id and app_secret are required")
	}

	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()

	now := b.now()
	if !forceRefresh && b.cachedToken != "" && now.Before(b.tokenExpiresAt) {
		return b.cachedToken, nil
	}

	reqBody, err := json.Marshal(map[string]string{
		"app_id":     b.cfg.AppID,
		"app_secret": b.cfg.AppSecret,
	})
	if err != nil {
		return "", fmt.Errorf("marshal token request: %w", err)
	}

	endpoint := b.cfg.APIBase + "/open-apis/auth/v3/tenant_access_token/internal"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return "", fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch tenant_access_token: %w", err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("tenant_access_token HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var tokResp struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := json.Unmarshal(raw, &tokResp); err != nil {
		return "", fmt.Errorf("decode tenant_access_token response: %w", err)
	}
	if tokResp.Code != 0 {
		return "", fmt.Errorf("tenant_access_token error code=%d: %s", tokResp.Code, tokResp.Msg)
	}
	if strings.TrimSpace(tokResp.TenantAccessToken) == "" {
		return "", errors.New("tenant_access_token response missing token")
	}

	ttl := time.Duration(tokResp.Expire) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}
	refreshAhead := 60 * time.Second
	if ttl <= 2*refreshAhead {
		refreshAhead = ttl / 2
	}
	b.cachedToken = tokResp.TenantAccessToken
	b.tokenExpiresAt = b.now().Add(ttl - refreshAhead)
	return b.cachedToken, nil
}

// Handler returns an http.Handler that processes Feishu URL verification challenges
// and v2 im.message.receive_v1 event callbacks.
func (b *FeishuBridge) Handler(onMsg func(InboundMessage)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBodyBytes))
		if err != nil {
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}

		var env feishuEventEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			http.Error(w, "invalid JSON payload", http.StatusBadRequest)
			return
		}

		// 1. URL verification handshake.
		if env.Type == "url_verification" {
			if !b.verifyToken(env.Token) {
				http.Error(w, "invalid verification token", http.StatusForbidden)
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{
				"challenge": env.Challenge,
			})
			return
		}

		// 2. Event callback token check.
		token := env.Header.Token
		if token == "" {
			token = env.Token
		}
		if !b.verifyToken(token) {
			http.Error(w, "invalid verification token", http.StatusForbidden)
			return
		}

		// 3. Only handle im.message.receive_v1 events; ack others with 200 so Feishu does not retry.
		if env.Header.EventType != "im.message.receive_v1" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ignored": true})
			return
		}

		// 4. Deduplicate by header.event_id via bounded LRU.
		eventID := strings.TrimSpace(env.Header.EventID)
		if eventID != "" && b.dedup.Seen(eventID) {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "duplicate": true})
			return
		}

		// 5. Enforce AllowedOpenIDs allowlist when configured.
		senderOpenID := strings.TrimSpace(env.Event.Sender.SenderID.OpenID)
		if len(b.allowedIDs) > 0 {
			if _, ok := b.allowedIDs[senderOpenID]; !ok {
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "filtered": true})
				return
			}
		}

		// 6. Parse message content and strip mention placeholders.
		text := parseFeishuMessageText(env.Event.Message.Content, env.Event.Message.Mentions)
		msg := InboundMessage{
			EventID:      eventID,
			MessageID:    strings.TrimSpace(env.Event.Message.MessageID),
			ChatID:       strings.TrimSpace(env.Event.Message.ChatID),
			SenderOpenID: senderOpenID,
			ChatType:     strings.TrimSpace(env.Event.Message.ChatType),
			Text:         text,
			ReceivedAt:   b.now(),
		}

		b.recordInboundSuccess()
		if onMsg != nil {
			go onMsg(msg)
		}

		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
}

// Start binds the HTTP listener on cfg.ListenAddr and serves inbound Feishu events
// until Close is called or ctx is cancelled.
func (b *FeishuBridge) Start(ctx context.Context, onMsg func(InboundMessage)) error {
	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return nil
	}
	ln, err := net.Listen("tcp", b.cfg.ListenAddr)
	if err != nil {
		b.lastErr = err.Error()
		b.mu.Unlock()
		return err
	}
	srv := &http.Server{
		Handler:           b.Handler(onMsg),
		ReadHeaderTimeout: 5 * time.Second,
	}
	stopCh := make(chan struct{})
	b.httpLn = ln
	b.httpSrv = srv
	b.stopCh = stopCh
	b.running = true
	b.listenAddr = ln.Addr().String()
	b.lastErr = ""
	b.mu.Unlock()

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			b.recordError(err)
		}
	}()

	if ctx != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = b.Close()
			case <-stopCh:
			}
		}()
	}

	return nil
}

// Close gracefully shuts down the FeishuBridge HTTP server. It is safe to call multiple times.
func (b *FeishuBridge) Close() error {
	b.mu.Lock()
	if !b.running {
		b.mu.Unlock()
		return nil
	}
	srv := b.httpSrv
	stopCh := b.stopCh
	b.running = false
	b.httpSrv = nil
	b.httpLn = nil
	b.stopCh = nil
	b.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if srv != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
	return nil
}

func (b *FeishuBridge) verifyToken(got string) bool {
	want := b.cfg.VerificationToken
	if want == "" {
		return true
	}
	got = strings.TrimSpace(got)
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (b *FeishuBridge) recordError(err error) {
	if err == nil {
		return
	}
	b.mu.Lock()
	b.lastErr = err.Error()
	b.mu.Unlock()
}

func (b *FeishuBridge) recordOutboundSuccess() {
	b.mu.Lock()
	b.outboundCount++
	b.lastErr = ""
	b.mu.Unlock()
}

func (b *FeishuBridge) recordInboundSuccess() {
	b.mu.Lock()
	b.inboundCount++
	b.mu.Unlock()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ---------- Feishu Payload Types & Text Normalization ----------

type feishuEventEnvelope struct {
	Schema    string `json:"schema"`
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Token     string `json:"token"`
	Header    struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		Token     string `json:"token"`
	} `json:"header"`
	Event struct {
		Sender struct {
			SenderID struct {
				OpenID  string `json:"open_id"`
				UserID  string `json:"user_id"`
				UnionID string `json:"union_id"`
			} `json:"sender_id"`
		} `json:"sender"`
		Message struct {
			MessageID   string          `json:"message_id"`
			ChatID      string          `json:"chat_id"`
			ChatType    string          `json:"chat_type"`
			MessageType string          `json:"message_type"`
			Content     string          `json:"content"`
			Mentions    []feishuMention `json:"mentions"`
		} `json:"message"`
	} `json:"event"`
}

type feishuMention struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

func parseFeishuMessageText(rawContent string, mentions []feishuMention) string {
	rawContent = strings.TrimSpace(rawContent)
	if rawContent == "" {
		return ""
	}
	text := rawContent
	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(rawContent), &parsed); err == nil && parsed.Text != "" {
		text = parsed.Text
	} else if err == nil && strings.Contains(rawContent, `"text"`) {
		text = parsed.Text
	}
	return stripMentionPlaceholders(text, mentions)
}

func stripMentionPlaceholders(text string, mentions []feishuMention) string {
	for _, m := range mentions {
		if k := strings.TrimSpace(m.Key); k != "" {
			text = strings.ReplaceAll(text, k, "")
		}
	}
	text = reMentionPlaceholder.ReplaceAllString(text, "")

	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = reInlineSpaces.ReplaceAllString(line, " ")
		lines[i] = strings.TrimSpace(line)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// ---------- Bounded LRU Event Deduplicator ----------

type eventDeduper struct {
	mu    sync.Mutex
	cap   int
	order *list.List
	items map[string]*list.Element
}

func newEventDeduper(capacity int) *eventDeduper {
	if capacity <= 0 {
		capacity = defaultDedupCapacity
	}
	return &eventDeduper{
		cap:   capacity,
		order: list.New(),
		items: make(map[string]*list.Element, capacity),
	}
}

// Seen records eventID and returns true if it was already present in the LRU cache.
func (d *eventDeduper) Seen(eventID string) bool {
	if eventID == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	if elem, ok := d.items[eventID]; ok {
		d.order.MoveToFront(elem)
		return true
	}
	elem := d.order.PushFront(eventID)
	d.items[eventID] = elem
	if d.order.Len() > d.cap {
		oldest := d.order.Back()
		if oldest != nil {
			d.order.Remove(oldest)
			delete(d.items, oldest.Value.(string))
		}
	}
	return false
}
