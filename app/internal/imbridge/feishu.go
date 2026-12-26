// Package imbridge implements pure-Go messaging platform bridges for Agent Lite.
package imbridge

import (
	"bytes"
	"cmp"
	"container/list"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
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
	maxAPIResponseBytes  = 4 << 20
	// feishuPartBytes keeps a post or card under Feishu's 30 KB, JSON escapes
	// included.
	feishuPartBytes = 20_000
	// feishuSignatureWindow bounds how old a signed callback may be. Feishu
	// repeats a failed callback for hours, each time freshly signed.
	feishuSignatureWindow = time.Hour
)

var (
	reMentionPlaceholder = regexp.MustCompile(`@_user_\d+`)
	reInlineSpaces       = regexp.MustCompile(`[ \t]{2,}`)
)

// FeishuConfig configures a FeishuBridge instance (supports native Go WebSocket long connection,
// lark-cli QR onboarding, App ID/Secret OpenAPI, and backwards-compatible Custom Bot Webhook).
type FeishuConfig struct {
	Enabled           bool     `json:"enabled"`
	Domain            string   `json:"domain,omitempty"`         // "feishu" (default) or "lark"
	TransportMode     string   `json:"transport_mode,omitempty"` // "ws" (default long connection) or "webhook"
	StreamingCards    *bool    `json:"streaming_cards,omitempty"`
	AppID             string   `json:"app_id,omitempty"`
	AppSecret         string   `json:"app_secret,omitempty"`
	EncryptKey        string   `json:"encrypt_key,omitempty"`
	VerificationToken string   `json:"verification_token,omitempty"`
	DefaultChatID     string   `json:"default_chat_id,omitempty"`
	WebhookURL        string   `json:"webhook_url,omitempty"`
	ListenAddr        string   `json:"listen_addr,omitempty"`
	AllowedOpenIDs    []string `json:"allowed_open_ids,omitempty"`
	APIBase           string   `json:"api_base,omitempty"`
	StatePath         string   `json:"state_path,omitempty"`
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
	EventID      string       `json:"event_id"`
	MessageID    string       `json:"message_id"`
	ChatID       string       `json:"chat_id"`
	ThreadID     string       `json:"thread_id,omitempty"`
	SenderOpenID string       `json:"sender_open_id"`
	ChatType     string       `json:"chat_type"`
	Text         string       `json:"text"`
	QuoteText    string       `json:"quote_text,omitempty"`
	Attachments  []Attachment `json:"attachments,omitempty"`
	ReceivedAt   time.Time    `json:"received_at"`
}

// Context returns a context tagged with remote origin "feishu" so tools invoked
// on behalf of this inbound IM message cannot bypass desktop-only Confirm gates.
func (m InboundMessage) Context(parent context.Context) context.Context {
	return WithRemoteOrigin(parent, PlatformFeishu)
}

// GuardScheduleCommand rejects remote Feishu commands attempting to create, edit,
// or dry-run a check_script without desktop confirmation.
func (m InboundMessage) GuardScheduleCommand() error {
	return ValidateRemoteScheduleCommand(PlatformFeishu, m.Text)
}

// BridgeStatus summarizes the runtime state and counters of a FeishuBridge.
type BridgeStatus struct {
	Running       bool   `json:"running"`
	ListenAddr    string `json:"listen_addr"`
	InboundCount  int64  `json:"inbound_count"`
	OutboundCount int64  `json:"outbound_count"`
	LastError     string `json:"last_error,omitempty"`
}

// FeishuBridge provides pure-Go messaging for Feishu/Lark bots: outbound over
// the OpenAPI or a Custom Bot Webhook, inbound over the WebSocket long
// connection (feishu_ws.go) or, on request, HTTP event callbacks.
type FeishuBridge struct {
	cfg         FeishuConfig
	policy      AccessPolicy
	httpClient  *http.Client
	now         func() time.Time
	backoffMin  time.Duration
	backoffMax  time.Duration
	draftEvery  time.Duration
	healthEvery time.Duration

	tokenMu        sync.Mutex
	cachedToken    string
	tokenExpiresAt time.Time

	dedup  *eventDeduper
	legacy *laneSet

	mu            sync.RWMutex
	gen           int
	running       bool
	connected     bool
	listenAddr    string
	botOpenID     string
	inboundCount  int64
	outboundCount int64
	lastErr       string
	notice        string // why messages are being refused
	cancel        context.CancelFunc
	doneCh        chan struct{}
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

	cfg.TransportMode = strings.ToLower(strings.TrimSpace(cfg.TransportMode))
	return &FeishuBridge{
		cfg:         cfg,
		policy:      AccessPolicy{Users: cleanIDs(cfg.AllowedOpenIDs)},
		httpClient:  &http.Client{Timeout: 10 * time.Second},
		now:         time.Now,
		backoffMin:  5 * time.Second,
		backoffMax:  60 * time.Second,
		draftEvery:  600 * time.Millisecond,
		healthEvery: feishuHealthEvery,
		dedup:       newEventDeduper(defaultDedupCapacity),
		legacy:      newLaneSet(),
		listenAddr:  cfg.ListenAddr,
	}
}

// Platform implements Channel.
func (b *FeishuBridge) Platform() string { return PlatformFeishu }

// Account implements Channel.
func (b *FeishuBridge) Account() string { return b.cfg.AppID }

// ChannelStatus implements Channel.
func (b *FeishuBridge) ChannelStatus() ChannelStatus {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ChannelStatus{Platform: PlatformFeishu, Account: b.cfg.AppID, Running: b.running,
		Connected: b.running && b.connected, LastError: cmp.Or(b.lastErr, b.notice)}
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
		LastError:     cmp.Or(b.lastErr, b.notice),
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
		// The hook's address is its secret; keep it out of the error.
		err = fmt.Errorf("post feishu webhook: %w", stripURL(err))
		b.recordError(err)
		return err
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
	t, text, err := feishuTargetOf(receiveIDType, receiveID, text)
	if err != nil {
		b.recordError(err)
		return err
	}
	_, err = b.send(ctx, t, "text", map[string]string{"text": text})
	return err
}

// SendMarkdown sends text as rich posts, split where it is too long, with the
// three-state outcome.
func (b *FeishuBridge) SendMarkdown(ctx context.Context, receiveIDType, receiveID, text string) SendResult {
	t, text, err := feishuTargetOf(receiveIDType, receiveID, text)
	if err != nil {
		b.recordError(err)
		return failedResult(notSent(err))
	}
	return b.sendMarkdown(ctx, t, text)
}

func feishuTargetOf(idType, id, text string) (feishuTarget, string, error) {
	t := feishuTarget{idType: cmp.Or(strings.TrimSpace(idType), "open_id"), id: strings.TrimSpace(id)}
	text = strings.TrimSpace(text)
	switch {
	case t.id == "":
		return t, "", errors.New("feishu receive_id is required")
	case text == "":
		return t, "", errors.New("feishu message text is required")
	}
	return t, text, nil
}

// feishuTarget is where a message goes: a receiver, or below a message.
type feishuTarget struct {
	idType, id string
	replyTo    string
	inThread   bool
}

func feishuReplyTarget(env InboundEnvelope) feishuTarget {
	t := feishuTarget{idType: "chat_id", id: env.ChatID}
	if env.IsGroup || env.ThreadID != "" {
		t.replyTo = env.MessageID
		t.inThread = strings.HasPrefix(env.ThreadID, "omt_")
	}
	return t
}

func (b *FeishuBridge) sendMarkdown(ctx context.Context, t feishuTarget, text string) SendResult {
	return sendParts(splitMarkdown(text, feishuPartBytes, byteWidth), func(_ int, part string) (string, error) {
		id, err := b.send(ctx, t, "post", map[string]any{"zh_cn": map[string]any{
			"content": [][]map[string]string{{{"tag": "md", "text": feishuMarkdown(part)}}},
		}})
		if isRefused(err) {
			// Refused, so nothing was sent: the plain text may pass.
			return b.send(ctx, t, "text", map[string]string{"text": part})
		}
		return id, err
	})
}

// isRefused reports an answer that turned the content down, which another
// form of it may not get.
func isRefused(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status < 500 && ae.Status != http.StatusTooManyRequests && !isTokenInvalid(err)
}

// feishuMarkdown turns headings, which Feishu's Markdown lacks, into bold.
func feishuMarkdown(s string) string {
	lines := strings.Split(s, "\n")
	fence := ""
	for i, l := range lines {
		if m := fenceLineRE.FindStringSubmatch(l); m != nil {
			switch {
			case fence == "":
				fence = m[1]
			case m[1][0] == fence[0] && len(m[1]) >= len(fence) && strings.TrimSpace(m[2]) == "":
				fence = ""
			}
			continue
		}
		if fence != "" {
			continue
		}
		if m := reHeading.FindStringSubmatch(l); m != nil {
			lines[i] = "**" + strings.Trim(m[1], "*") + "**"
		}
	}
	return strings.Join(lines, "\n")
}

// send posts one message. It carries a uuid by which Feishu drops repeats for
// an hour, so a send that got no answer is safely tried once more.
func (b *FeishuBridge) send(ctx context.Context, t feishuTarget, msgType string, content any) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	raw, err := marshalPlain(content)
	if err != nil {
		return "", notSent(err)
	}
	body := map[string]any{"msg_type": msgType, "content": string(raw), "uuid": uuid.NewString()}
	path := "/open-apis/im/v1/messages/" + url.PathEscape(t.replyTo) + "/reply"
	if t.replyTo == "" {
		path = "/open-apis/im/v1/messages?receive_id_type=" + url.QueryEscape(t.idType)
		body["receive_id"] = t.id
	} else if t.inThread {
		body["reply_in_thread"] = true
	}
	var resp struct {
		Data struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
	}
	err = b.call(ctx, http.MethodPost, path, body, &resp)
	if outcomeOf(err) == SendOutcomeUnknown && sleepContext(ctx, 300*time.Millisecond) {
		err = b.call(ctx, http.MethodPost, path, body, &resp)
	}
	var ae *apiError
	if t.replyTo != "" && t.id != "" && errors.As(err, &ae) && (ae.Code == "230011" || ae.Code == "230110") {
		// The message answered was recalled or deleted: answer in the chat.
		return b.send(ctx, feishuTarget{idType: t.idType, id: t.id}, msgType, content)
	}
	if err != nil {
		b.recordError(err)
		return "", err
	}
	b.recordOutboundSuccess()
	return resp.Data.MessageID, nil
}

// marshalPlain is json.Marshal without the \u003c escapes, which would eat
// into size limits.
func marshalPlain(v any) ([]byte, error) {
	var buf bytes.Buffer
	e := json.NewEncoder(&buf)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return bytes.TrimSpace(buf.Bytes()), err
}

// SendReply implements Channel.
func (b *FeishuBridge) SendReply(ctx context.Context, env InboundEnvelope, text string) SendResult {
	return b.sendMarkdown(ctx, feishuReplyTarget(env), text)
}

// BeginWorking implements WorkingChannel with a "typing" reaction on the
// message.
func (b *FeishuBridge) BeginWorking(ctx context.Context, env InboundEnvelope) func() {
	added := make(chan string, 1)
	path := "/open-apis/im/v1/messages/" + url.PathEscape(env.MessageID) + "/reactions"
	go func() {
		var resp struct {
			Data struct {
				ReactionID string `json:"reaction_id"`
			} `json:"data"`
		}
		body := map[string]any{"reaction_type": map[string]string{"emoji_type": "Typing"}}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = b.call(ctx, http.MethodPost, path, body, &resp)
		added <- resp.Data.ReactionID
	}()
	return func() {
		go func() {
			if id := <-added; id != "" {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = b.call(ctx, http.MethodDelete, path+"/"+url.PathEscape(id), nil, nil)
			}
		}()
	}
}

// call makes an OpenAPI request as the app, once more with a fresh token when
// the cached one is refused. dst gets the whole answer.
func (b *FeishuBridge) call(ctx context.Context, method, path string, body, dst any) error {
	tok, err := b.getTenantAccessToken(ctx, false)
	if err != nil {
		return notSent(err)
	}
	err = b.callWith(ctx, tok, method, path, body, dst)
	if isTokenInvalid(err) {
		if tok, err = b.getTenantAccessToken(ctx, true); err != nil {
			return notSent(err)
		}
		err = b.callWith(ctx, tok, method, path, body, dst)
	}
	return err
}

func (b *FeishuBridge) callWith(ctx context.Context, token, method, path string, body, dst any) error {
	op, _, _ := strings.Cut(strings.TrimPrefix(path, "/open-apis/"), "?")
	var rd io.Reader
	if body != nil {
		raw, err := marshalPlain(body)
		if err != nil {
			return notSent(fmt.Errorf("marshal feishu %s: %w", op, err))
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.cfg.APIBase+path, rd)
	if err != nil {
		return notSent(fmt.Errorf("build feishu %s: %w", op, stripURL(err)))
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("feishu %s: %w", op, stripURL(err))
	}
	defer resp.Body.Close()
	raw, err := readLimited(resp.Body, maxAPIResponseBytes)
	if err != nil {
		return fmt.Errorf("feishu %s: %w", op, err)
	}
	var res struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	jsonErr := json.Unmarshal(raw, &res)
	if resp.StatusCode/100 != 2 || res.Code != 0 {
		ae := &apiError{Platform: "feishu", Op: op, Status: resp.StatusCode, Msg: res.Msg,
			RetryAfter: parseRetryAfter(resp.Header.Get("X-Ogw-Ratelimit-Reset"))}
		if jsonErr != nil {
			ae.Msg = cutRunes(string(raw), 300)
		}
		if res.Code != 0 {
			ae.Code = strconv.Itoa(res.Code)
		}
		if ae.Status/100 == 2 {
			ae.Status = http.StatusBadRequest
		}
		if res.Code == 99991400 || res.Code == 230020 {
			ae.Status = http.StatusTooManyRequests
		}
		return ae
	}
	if jsonErr != nil {
		return fmt.Errorf("decode feishu %s answer: %w", op, jsonErr)
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			return fmt.Errorf("decode feishu %s answer: %w", op, err)
		}
	}
	return nil
}

func isTokenInvalid(err error) bool {
	var ae *apiError
	if !errors.As(err, &ae) {
		return false
	}
	return ae.Status == http.StatusUnauthorized || ae.Code == "99991663" || ae.Code == "99991661" || ae.Code == "99991664"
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
		return "", fmt.Errorf("fetch tenant_access_token: %w", stripURL(err))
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

// checkHealth asks who the bot is, which also proves the credentials work.
func (b *FeishuBridge) checkHealth(ctx context.Context) error {
	var resp struct {
		Bot struct {
			OpenID string `json:"open_id"`
		} `json:"bot"`
	}
	if err := b.call(ctx, http.MethodGet, "/open-apis/bot/v3/info", nil, &resp); err != nil {
		return err
	}
	b.mu.Lock()
	b.botOpenID = cmp.Or(resp.Bot.OpenID, b.botOpenID)
	b.mu.Unlock()
	return nil
}

func (b *FeishuBridge) identity(ctx context.Context) string {
	b.mu.RLock()
	id := b.botOpenID
	b.mu.RUnlock()
	if id != "" || b.cfg.AppID == "" || b.cfg.AppSecret == "" {
		return id
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = b.checkHealth(ctx)
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.botOpenID
}

// ---------- Receiving ----------

// feishuRoute is where accepted events go: a callback (Start, Handler) or the
// pipeline (StartChannel).
type feishuRoute struct {
	allowed func(env InboundEnvelope) bool
	refused func(env InboundEnvelope)
	seen    func(id string) bool
	deliver func(d Delivery)
	approve func(cb ApprovalCallback) (string, error)
	// loose takes any mention for one of the bot when the bot's own id is not
	// known (a callback without app credentials).
	loose bool
}

// openByDesign is the one setup without an allowlist that still delivers: a
// listener on this computer only, with no app behind it to be reached
// through. Its messages go to the desktop inbox.
func (b *FeishuBridge) openByDesign() bool {
	if b.cfg.AppID != "" || b.cfg.AppSecret != "" || b.cfg.VerificationToken != "" || b.cfg.EncryptKey != "" {
		return false
	}
	host, _, err := net.SplitHostPort(b.cfg.ListenAddr)
	ip := net.ParseIP(host)
	return err == nil && (host == "localhost" || ip != nil && ip.IsLoopback())
}

func (b *FeishuBridge) legacyRoute(st *StateStore, onMsg func(InboundMessage)) feishuRoute {
	return feishuRoute{
		loose: true,
		allowed: func(env InboundEnvelope) bool {
			if b.policy.allows(env, st.IsOwner(env.SenderID)) {
				return true
			}
			if len(b.policy.Users) > 0 {
				return false
			}
			if b.openByDesign() {
				return true
			}
			b.mu.Lock()
			b.notice = "refused a message from " + env.SenderID + ": the allowlist is empty; add this open_id to answer it"
			b.mu.Unlock()
			return false
		},
		seen: func(id string) bool { return b.dedup.Seen(id) || st.Seen(id) },
		deliver: func(d Delivery) {
			b.legacy.submit("", 0, func() {
				env := d.Envelope
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				d.Resolve(ctx, &env)
				if onMsg != nil {
					onMsg(InboundMessage{EventID: env.RawMeta["event_id"], MessageID: env.MessageID, ChatID: env.ChatID,
						ThreadID: env.ThreadID, SenderOpenID: env.SenderID, ChatType: env.RawMeta["chat_type"],
						Text: cmp.Or(env.Text, attachmentNote(env.Attachments)), QuoteText: env.QuoteText,
						Attachments: env.Attachments, ReceivedAt: env.ReceivedAt})
				}
				_ = st.MarkSeen(env.RawMeta["event_id"])
			})
		},
		approve: func(ApprovalCallback) (string, error) { return "", ErrApprovalUnknown },
	}
}

// Handler returns an http.Handler that processes Feishu URL verification challenges
// and v2 im.message.receive_v1 event callbacks, decrypted and with their
// signature checked when EncryptKey is set.
func (b *FeishuBridge) Handler(onMsg func(InboundMessage)) http.Handler {
	st, _ := OpenStateStore("")
	return b.handler(b.legacyRoute(st, onMsg))
}

func (b *FeishuBridge) handler(route feishuRoute) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := readLimited(r.Body, maxWebhookBodyBytes)
		if err != nil {
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		raw := body
		if b.cfg.EncryptKey != "" {
			if raw, err = decryptFeishu(b.cfg.EncryptKey, body); err != nil {
				http.Error(w, "invalid encrypted payload", http.StatusForbidden)
				return
			}
		}
		var env feishuEventEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			http.Error(w, "invalid JSON payload", http.StatusBadRequest)
			return
		}
		if !b.verifyToken(cmp.Or(env.Header.Token, env.Token)) {
			http.Error(w, "invalid verification token", http.StatusForbidden)
			return
		}
		if env.Type == "url_verification" {
			writeJSON(w, http.StatusOK, map[string]string{"challenge": env.Challenge})
			return
		}
		if b.cfg.EncryptKey != "" && !b.verifySignature(r.Header, body) {
			http.Error(w, "invalid signature", http.StatusForbidden)
			return
		}
		note, answer := b.handleEvent(r.Context(), env, route)
		if answer != nil {
			writeJSON(w, http.StatusOK, answer)
			return
		}
		res := map[string]any{"ok": true}
		if note != "" {
			res[note] = true
		}
		writeJSON(w, http.StatusOK, res)
	})
}

// decryptFeishu opens {"encrypt": …}: AES-256-CBC under SHA-256 of the key,
// the IV in front.
func decryptFeishu(key string, body []byte) ([]byte, error) {
	var in struct {
		Encrypt string `json:"encrypt"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(in.Encrypt)
	if err != nil {
		return nil, err
	}
	if len(data) < 2*aes.BlockSize || len(data)%aes.BlockSize != 0 {
		return nil, errors.New("bad ciphertext length")
	}
	k := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	iv, data := data[:aes.BlockSize], data[aes.BlockSize:]
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(data, data)
	return unpadPKCS7(data)
}

func unpadPKCS7(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("empty plaintext")
	}
	n := int(data[len(data)-1])
	if n == 0 || n > aes.BlockSize || n > len(data) {
		return nil, errors.New("bad padding")
	}
	for _, c := range data[len(data)-n:] {
		if int(c) != n {
			return nil, errors.New("bad padding")
		}
	}
	return data[:len(data)-n], nil
}

func (b *FeishuBridge) verifySignature(h http.Header, body []byte) bool {
	ts := h.Get("X-Lark-Request-Timestamp")
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || b.now().Sub(time.Unix(sec, 0)).Abs() > feishuSignatureWindow {
		return false
	}
	sum := sha256.New()
	_, _ = io.WriteString(sum, ts+h.Get("X-Lark-Request-Nonce")+b.cfg.EncryptKey)
	sum.Write(body)
	want := hex.EncodeToString(sum.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(want), []byte(strings.ToLower(h.Get("X-Lark-Signature")))) == 1
}

// handleEvent takes one event of either transport. note says why nothing came
// of it; answer, when set, is the reply a card action expects.
func (b *FeishuBridge) handleEvent(ctx context.Context, ev feishuEventEnvelope, route feishuRoute) (note string, answer any) {
	switch ev.Header.EventType {
	case "card.action.trigger":
		return "", b.cardAction(ev, route)
	case "im.message.receive_v1":
	default:
		return "ignored", nil // answered with 200, so Feishu does not repeat it
	}
	msg, sender := ev.Event.Message, ev.Event.Sender
	from := strings.TrimSpace(sender.SenderID.OpenID)
	if sender.SenderType != "" && sender.SenderType != "user" {
		return "filtered", nil // a bot, perhaps this one
	}
	eventID := strings.TrimSpace(ev.Header.EventID)
	if id := cmp.Or(eventID, msg.MessageID); route.seen != nil && route.seen(id) {
		return "duplicate", nil
	}
	env := InboundEnvelope{
		Platform: PlatformFeishu, AccountID: b.cfg.AppID,
		ChatID: strings.TrimSpace(msg.ChatID), MessageID: strings.TrimSpace(msg.MessageID),
		SenderID: from, IsGroup: msg.ChatType != "" && msg.ChatType != "p2p", ReceivedAt: b.now(),
		RawMeta: map[string]string{"event_id": eventID, "chat_type": strings.TrimSpace(msg.ChatType)},
	}
	env.ThreadID = msg.ThreadID
	if env.IsGroup {
		env.ThreadID = cmp.Or(msg.ThreadID, msg.RootID)
	}
	self := ""
	if env.IsGroup {
		self = b.identity(ctx)
	}
	text, files := parseFeishuContent(msg.MessageType, msg.Content, msg.Mentions, self)
	env.Text = text
	if !route.allowed(env) {
		if route.refused != nil {
			route.refused(env)
		}
		return "filtered", nil
	}
	if env.IsGroup {
		env.IsMention = slices.ContainsFunc(msg.Mentions, func(m feishuMention) bool {
			if self == "" {
				return route.loose
			}
			return m.ID.OpenID == self
		})
		if !env.IsMention {
			return "filtered", nil
		}
	}
	b.recordInboundSuccess()
	route.deliver(Delivery{Envelope: env, Resolve: func(ctx context.Context, env *InboundEnvelope) {
		b.resolve(ctx, env, msg, files)
	}})
	return "", nil
}

// resolve fetches the files of a message and the message it quotes.
func (b *FeishuBridge) resolve(ctx context.Context, env *InboundEnvelope, msg feishuMessage, files []feishuFileRef) {
	for _, f := range files {
		env.Attachments = append(env.Attachments, b.download(ctx, env.MessageID, f))
	}
	if b.cfg.AppID == "" || b.cfg.AppSecret == "" {
		return
	}
	if len(msg.Mentions) == 0 && reMentionPlaceholder.MatchString(msg.Content) {
		// The event left out who was mentioned; the message itself says.
		if full, err := b.fetchMessage(ctx, env.MessageID); err == nil && len(full.Mentions) > 0 {
			if t, _ := parseFeishuContent(full.MsgType, full.Body.Content, full.mentions(), b.identity(ctx)); t != "" {
				env.Text = t
			}
		}
	}
	if msg.ParentID == "" {
		return
	}
	quoted, err := b.fetchMessage(ctx, msg.ParentID)
	if err != nil {
		return
	}
	text, refs := parseFeishuContent(quoted.MsgType, quoted.Body.Content, quoted.mentions(), "")
	env.QuoteText = cutRunes(text, 2000)
	for _, f := range refs {
		env.Attachments = append(env.Attachments, b.download(ctx, msg.ParentID, f))
	}
}

type feishuFetched struct {
	MsgType string `json:"msg_type"`
	Body    struct {
		Content string `json:"content"`
	} `json:"body"`
	Mentions []struct {
		Key  string `json:"key"`
		ID   string `json:"id"` // a plain open_id here, unlike in events
		Name string `json:"name"`
	} `json:"mentions"`
}

func (f feishuFetched) mentions() []feishuMention {
	out := make([]feishuMention, len(f.Mentions))
	for i, m := range f.Mentions {
		out[i].Key, out[i].Name, out[i].ID.OpenID = m.Key, m.Name, m.ID
	}
	return out
}

func (b *FeishuBridge) fetchMessage(ctx context.Context, id string) (feishuFetched, error) {
	var resp struct {
		Data struct {
			Items []feishuFetched `json:"items"`
		} `json:"data"`
	}
	if err := b.call(ctx, http.MethodGet, "/open-apis/im/v1/messages/"+url.PathEscape(id), nil, &resp); err != nil {
		return feishuFetched{}, err
	}
	if len(resp.Data.Items) == 0 {
		return feishuFetched{}, errors.New("feishu message not found")
	}
	return resp.Data.Items[0], nil
}

// feishuFileRef is a file inside a message.
type feishuFileRef struct {
	key, typ string // typ: "image" or "file", "" when it cannot be fetched
	att      Attachment
}

func (b *FeishuBridge) download(ctx context.Context, messageID string, f feishuFileRef) Attachment {
	att := f.att
	if f.typ == "" {
		att.Error = "Feishu does not hand out this kind of file"
		return att
	}
	data, h, err := func() ([]byte, http.Header, error) {
		tok, err := b.getTenantAccessToken(ctx, false)
		if err != nil {
			return nil, nil, err
		}
		req, err := http.NewRequest(http.MethodGet, b.cfg.APIBase+"/open-apis/im/v1/messages/"+url.PathEscape(messageID)+
			"/resources/"+url.PathEscape(f.key)+"?type="+f.typ, nil)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		return fetchMedia(ctx, &http.Client{Transport: b.httpClient.Transport}, req)
	}()
	if err != nil {
		att.Error = redactString(err.Error(), b.cfg.AppSecret)
		return att
	}
	att.Data = data
	if ct, _, _ := strings.Cut(h.Get("Content-Type"), ";"); att.MimeType == "" && ct != "" {
		att.MimeType = ct
	}
	return att
}

// ---------- Start and stop ----------

// feishuWSAddr is what Status shows as the address of a long connection.
const feishuWSAddr = "WebSocket"

func (b *FeishuBridge) usesWS() bool {
	return b.cfg.TransportMode != "webhook" && b.cfg.AppID != "" && b.cfg.AppSecret != ""
}

// Start receives events until Close is called or ctx is cancelled: over the
// long connection when App ID and Secret are set (unless TransportMode is
// "webhook"), otherwise as callbacks on cfg.ListenAddr. onMsg gets messages
// one at a time.
func (b *FeishuBridge) Start(ctx context.Context, onMsg func(InboundMessage)) error {
	st, err := OpenStateStore(b.cfg.StatePath)
	if err != nil {
		b.recordError(err)
		return err
	}
	return b.start(ctx, b.legacyRoute(st, onMsg))
}

// StartChannel implements Channel.
func (b *FeishuBridge) StartChannel(ctx context.Context, sink Sink) error {
	if b.cfg.AppID == "" || b.cfg.AppSecret == "" {
		return errors.New("feishu app_id and app_secret are required")
	}
	if !b.usesWS() && b.cfg.VerificationToken == "" && b.cfg.EncryptKey == "" {
		return errors.New("feishu webhook mode needs a verification token or an encrypt key: without one anybody could send events")
	}
	return b.start(ctx, feishuRoute{
		allowed: sink.Allowed,
		refused: func(env InboundEnvelope) { sink.Deliver(Delivery{Envelope: env}) },
		deliver: sink.Deliver,
		approve: sink.Approve,
	})
}

func (b *FeishuBridge) start(ctx context.Context, route feishuRoute) error {
	if ctx == nil {
		ctx = context.Background()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running {
		return nil
	}
	var ln net.Listener
	if !b.usesWS() {
		var err error
		if ln, err = net.Listen("tcp", b.cfg.ListenAddr); err != nil {
			b.lastErr = err.Error()
			return err
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	b.gen++
	gen := b.gen
	b.running, b.connected = true, ln != nil
	b.cancel, b.doneCh = cancel, done
	b.lastErr, b.notice = "", ""
	b.listenAddr = feishuWSAddr
	if ln != nil {
		b.listenAddr = ln.Addr().String()
	}
	go func() {
		defer func() {
			cancel()
			b.mu.Lock()
			if b.gen == gen {
				b.running, b.connected = false, false
			}
			b.mu.Unlock()
			close(done)
		}()
		if ln != nil {
			b.serveCallbacks(runCtx, ln, route)
		} else {
			b.wsLoop(runCtx, route)
		}
	}()
	return nil
}

func (b *FeishuBridge) serveCallbacks(ctx context.Context, ln net.Listener, route feishuRoute) {
	srv := &http.Server{Handler: b.handler(route), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second}
	down := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(down)
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	})
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		b.recordError(err)
	}
	if !stop() {
		<-down
	}
}

// Close stops receiving and waits for it. It is safe to call multiple times.
func (b *FeishuBridge) Close() error {
	b.mu.Lock()
	cancel, done := b.cancel, b.doneCh
	b.running, b.connected = false, false
	b.cancel, b.doneCh = nil, nil
	b.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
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
	b.lastErr = redactString(err.Error(), b.cfg.AppSecret, b.cfg.EncryptKey)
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
			SenderID   feishuUserID `json:"sender_id"`
			SenderType string       `json:"sender_type"`
		} `json:"sender"`
		Message feishuMessage `json:"message"`

		// card.action.trigger
		Operator feishuUserID `json:"operator"`
		Action   struct {
			Value json.RawMessage `json:"value"`
		} `json:"action"`
		Context struct {
			OpenMessageID string `json:"open_message_id"`
			OpenChatID    string `json:"open_chat_id"`
		} `json:"context"`
	} `json:"event"`
}

type feishuUserID struct {
	OpenID  string `json:"open_id"`
	UserID  string `json:"user_id"`
	UnionID string `json:"union_id"`
}

type feishuMessage struct {
	MessageID   string          `json:"message_id"`
	RootID      string          `json:"root_id"`
	ParentID    string          `json:"parent_id"`
	ThreadID    string          `json:"thread_id"`
	ChatID      string          `json:"chat_id"`
	ChatType    string          `json:"chat_type"`
	MessageType string          `json:"message_type"`
	Content     string          `json:"content"`
	Mentions    []feishuMention `json:"mentions"`
}

type feishuMention struct {
	Key  string       `json:"key"`
	Name string       `json:"name"`
	ID   feishuUserID `json:"id"`
}

// parseFeishuContent reads a message's content by its type: what it says, and
// the files in it. Content it cannot read becomes a short note, never the raw
// JSON. self is the bot's open_id.
func parseFeishuContent(msgType, content string, mentions []feishuMention, self string) (string, []feishuFileRef) {
	var c struct {
		Text     string `json:"text"`
		ImageKey string `json:"image_key"`
		FileKey  string `json:"file_key"`
		FileName string `json:"file_name"`
	}
	raw := []byte(strings.TrimSpace(content))
	if err := json.Unmarshal(raw, &c); err != nil && msgType != "" {
		return "", nil
	}
	file := func(key, typ string, kind AttachmentKind, name, mime string) (string, []feishuFileRef) {
		if key == "" {
			return "", nil
		}
		return "", []feishuFileRef{{key: key, typ: typ, att: Attachment{Kind: kind, Name: safeFileName(name), MimeType: mime}}}
	}
	switch msgType {
	case "text", "":
		return feishuMentions(c.Text, mentions, self), nil
	case "post":
		text, files := parseFeishuPost(raw)
		return feishuMentions(text, mentions, self), files
	case "image":
		return file(c.ImageKey, "image", AttachmentImage, "image.png", "")
	case "file":
		return file(c.FileKey, "file", AttachmentFile, cmp.Or(c.FileName, "file"), "")
	case "audio":
		return file(c.FileKey, "file", AttachmentAudio, "voice.opus", "audio/ogg")
	case "media":
		return file(c.FileKey, "file", AttachmentVideo, cmp.Or(c.FileName, "video.mp4"), "video/mp4")
	case "sticker":
		return file(c.FileKey, "", AttachmentSticker, "sticker", "")
	case "interactive":
		var card any
		_ = json.Unmarshal(raw, &card)
		var parts []string
		collectCardText(card, &parts, 0)
		return feishuMentions(strings.Join(parts, "\n"), mentions, self), nil
	}
	return "[" + msgType + " message]", nil
}

// feishuPostNode is an element of a rich post.
type feishuPostNode struct {
	Tag      string `json:"tag"`
	Text     string `json:"text"`
	Href     string `json:"href"`
	UserID   string `json:"user_id"`
	UserName string `json:"user_name"`
	ImageKey string `json:"image_key"`
	FileKey  string `json:"file_key"`
	Emoji    string `json:"emoji_type"`
	Language string `json:"language"`
}

type feishuPost struct {
	Title   string             `json:"title"`
	Content [][]feishuPostNode `json:"content"`
}

func parseFeishuPost(raw []byte) (string, []feishuFileRef) {
	var p feishuPost
	if json.Unmarshal(raw, &p) != nil || (p.Title == "" && len(p.Content) == 0) {
		var byLocale map[string]feishuPost
		if json.Unmarshal(raw, &byLocale) != nil {
			return "", nil
		}
		for _, l := range []string{"zh_cn", "en_us", "ja_jp"} {
			if v, ok := byLocale[l]; ok {
				p = v
				break
			}
		}
	}
	var files []feishuFileRef
	lines := []string{}
	if p.Title != "" {
		lines = append(lines, p.Title)
	}
	for _, para := range p.Content {
		var b strings.Builder
		for _, n := range para {
			switch n.Tag {
			case "a":
				b.WriteString("[" + n.Text + "](" + n.Href + ")")
			case "at":
				b.WriteString(cmp.Or(n.UserID, "@"+n.UserName) + " ")
			case "img":
				files = append(files, feishuFileRef{key: n.ImageKey, typ: "image", att: Attachment{Kind: AttachmentImage, Name: "image.png"}})
			case "media":
				files = append(files, feishuFileRef{key: n.FileKey, typ: "file", att: Attachment{Kind: AttachmentVideo, Name: "video.mp4", MimeType: "video/mp4"}})
			case "emotion":
				b.WriteString(":" + n.Emoji + ":")
			case "code_block":
				b.WriteString("```" + strings.ToLower(n.Language) + "\n" + strings.TrimRight(n.Text, "\n") + "\n```")
			case "hr":
				b.WriteString("---")
			default:
				b.WriteString(n.Text)
			}
		}
		if s := b.String(); strings.TrimSpace(s) != "" {
			lines = append(lines, s)
		}
	}
	return strings.Join(lines, "\n"), files
}

// collectCardText gathers what a card says, for quoting it.
func collectCardText(v any, out *[]string, depth int) {
	if depth > 12 {
		return
	}
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			collectCardText(e, out, depth+1)
		}
	case map[string]any:
		tag, _ := x["tag"].(string)
		if tag == "button" || tag == "action" {
			return
		}
		for _, k := range []string{"title", "text", "content", "header", "elements", "body", "fields", "columns", "card"} {
			if s, ok := x[k].(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					*out = append(*out, s)
				}
			} else if x[k] != nil {
				collectCardText(x[k], out, depth+1)
			}
		}
	}
}

// feishuMentions replaces the @_user_N placeholders: the bot's and unknown
// ones go, other people keep their names.
func feishuMentions(text string, mentions []feishuMention, self string) string {
	// Longest first: "@_user_1" is the start of "@_user_10".
	ms := slices.Clone(mentions)
	slices.SortFunc(ms, func(a, b feishuMention) int { return len(b.Key) - len(a.Key) })
	for _, m := range ms {
		if k := strings.TrimSpace(m.Key); k != "" {
			name := ""
			if self != "" && m.ID.OpenID != "" && m.ID.OpenID != self && m.Name != "" {
				name = "@" + m.Name
			}
			text = strings.ReplaceAll(text, k, name)
		}
	}
	text = reMentionPlaceholder.ReplaceAllString(text, "")

	// Indentation matters inside code; elsewhere the gaps are tidied.
	lines := strings.Split(text, "\n")
	fenced := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
		} else if !fenced {
			lines[i] = strings.TrimSpace(reInlineSpaces.ReplaceAllString(line, " "))
		}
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
