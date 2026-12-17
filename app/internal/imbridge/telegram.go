package imbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultTelegramBaseURL is the official Telegram Bot API endpoint.
	DefaultTelegramBaseURL = "https://api.telegram.org"
	// DefaultTelegramPollIntervalSec is the default delay between polling cycles or retries.
	DefaultTelegramPollIntervalSec = 2

	telegramMaxMessageRunes = 4096
	telegramLongPollSec     = 25
	telegramMaxRespBytes    = 2 << 20 // 2 MiB
)

// TelegramConfig configures a pure-Go Telegram Bot API bridge.
type TelegramConfig struct {
	Enabled         bool     `json:"enabled"`
	BotToken        string   `json:"bot_token,omitempty"`
	AllowedChatIDs  []string `json:"allowed_chat_ids,omitempty"`
	PollIntervalSec int      `json:"poll_interval_sec,omitempty"`
	BaseURL         string   `json:"base_url,omitempty"`
}

// TelegramBotInfo holds identity metadata returned by Telegram's getMe API.
type TelegramBotInfo struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
}

// TelegramInboundMessage represents a normalized incoming Telegram message.
type TelegramInboundMessage struct {
	UpdateID       int64     `json:"update_id"`
	MessageID      int64     `json:"message_id"`
	ChatID         int64     `json:"chat_id"`
	ChatType       string    `json:"chat_type"`
	ChatTitle      string    `json:"chat_title,omitempty"`
	SenderID       int64     `json:"sender_id"`
	SenderUsername string    `json:"sender_username,omitempty"`
	SenderName     string    `json:"sender_name,omitempty"`
	Text           string    `json:"text"`
	ReceivedAt     time.Time `json:"received_at"`
}

// Context returns a context tagged with remote origin "telegram" so tools invoked
// on behalf of this inbound IM message cannot bypass desktop-only Confirm gates.
func (m TelegramInboundMessage) Context(parent context.Context) context.Context {
	return WithRemoteOrigin(parent, "telegram")
}

// GuardScheduleCommand rejects remote Telegram commands attempting to create, edit,
// or dry-run a check_script without desktop confirmation.
func (m TelegramInboundMessage) GuardScheduleCommand() error {
	return ValidateRemoteScheduleCommand("telegram", m.Text)
}

// TelegramStatus summarizes runtime state and counters of a TelegramBridge.
type TelegramStatus struct {
	Running       bool   `json:"running"`
	BotUsername   string `json:"bot_username,omitempty"`
	InboundCount  int64  `json:"inbound_count"`
	OutboundCount int64  `json:"outbound_count"`
	LastError     string `json:"last_error,omitempty"`
}

// TelegramBridge provides a pure-Go Telegram Bot API client supporting getMe
// connection checks, sendMessage outbound delivery, and getUpdates long polling.
type TelegramBridge struct {
	cfg            TelegramConfig
	allowedChatIDs map[string]struct{}
	httpClient     *http.Client
	pollTimeoutSec int
	now            func() time.Time

	mu            sync.RWMutex
	running       bool
	botUsername   string
	inboundCount  int64
	outboundCount int64
	lastErr       string
	cancel        context.CancelFunc
	doneCh        chan struct{}
}

// NewTelegramBridge constructs a TelegramBridge with defaults applied.
func NewTelegramBridge(cfg TelegramConfig) *TelegramBridge {
	cfg.BotToken = strings.TrimSpace(cfg.BotToken)
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultTelegramBaseURL
	}
	if cfg.PollIntervalSec <= 0 {
		cfg.PollIntervalSec = DefaultTelegramPollIntervalSec
	}

	allowed := make(map[string]struct{}, len(cfg.AllowedChatIDs))
	for _, id := range cfg.AllowedChatIDs {
		id = strings.TrimSpace(id)
		if id != "" {
			allowed[id] = struct{}{}
		}
	}

	return &TelegramBridge{
		cfg:            cfg,
		allowedChatIDs: allowed,
		httpClient:     &http.Client{Timeout: 40 * time.Second},
		pollTimeoutSec: telegramLongPollSec,
		now:            time.Now,
	}
}

// Status returns a thread-safe snapshot of the Telegram bridge status.
func (b *TelegramBridge) Status() TelegramStatus {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return TelegramStatus{
		Running:       b.running,
		BotUsername:   b.botUsername,
		InboundCount:  b.inboundCount,
		OutboundCount: b.outboundCount,
		LastError:     b.lastErr,
	}
}

// TestConnection calls Telegram Bot API getMe and returns the authenticated bot identity.
func (b *TelegramBridge) TestConnection(ctx context.Context) (TelegramBotInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var info TelegramBotInfo
	if err := b.callAPI(ctx, "getMe", map[string]any{}, &info); err != nil {
		b.recordError(err)
		return TelegramBotInfo{}, err
	}
	if info.ID == 0 || strings.TrimSpace(info.Username) == "" {
		err := errors.New("telegram getMe returned incomplete bot identity")
		b.recordError(err)
		return TelegramBotInfo{}, err
	}
	b.mu.Lock()
	b.botUsername = info.Username
	b.lastErr = ""
	b.mu.Unlock()
	return info, nil
}

// SendMessage sends a text message to chatID via Telegram Bot API sendMessage.
// Messages exceeding Telegram's 4096-character limit are cleanly split into chunks.
func (b *TelegramBridge) SendMessage(ctx context.Context, chatID, text string) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	chatID = strings.TrimSpace(chatID)
	text = strings.TrimSpace(text)
	if chatID == "" {
		err := errors.New("telegram chat_id is required")
		b.recordError(err)
		return 0, err
	}
	if text == "" {
		err := errors.New("telegram message text is required")
		b.recordError(err)
		return 0, err
	}

	chunks := splitTelegramText(text, telegramMaxMessageRunes)
	var lastMsgID int64
	for _, chunk := range chunks {
		var sent struct {
			MessageID int64 `json:"message_id"`
		}
		payload := map[string]any{
			"chat_id": chatID,
			"text":    chunk,
		}
		if err := b.callAPI(ctx, "sendMessage", payload, &sent); err != nil {
			b.recordError(err)
			return lastMsgID, err
		}
		lastMsgID = sent.MessageID
	}

	b.mu.Lock()
	b.outboundCount++
	b.lastErr = ""
	b.mu.Unlock()
	return lastMsgID, nil
}

// GetUpdates performs a single getUpdates call starting at offset and returns
// allowed inbound messages along with the next offset (highest update_id + 1).
func (b *TelegramBridge) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]TelegramInboundMessage, int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeoutSec < 0 {
		timeoutSec = 0
	}
	params := map[string]any{
		"timeout":         timeoutSec,
		"allowed_updates": []string{"message"},
	}
	if offset > 0 {
		params["offset"] = offset
	}

	var updates []telegramUpdate
	if err := b.callAPI(ctx, "getUpdates", params, &updates); err != nil {
		return nil, offset, err
	}

	nextOffset := offset
	out := make([]TelegramInboundMessage, 0, len(updates))
	for _, u := range updates {
		if u.UpdateID >= nextOffset {
			nextOffset = u.UpdateID + 1
		}
		if u.Message == nil {
			continue
		}
		msg := u.Message
		text := strings.TrimSpace(msg.Text)
		if text == "" {
			text = strings.TrimSpace(msg.Caption)
		}
		if text == "" {
			continue
		}
		if !b.chatAllowed(msg.Chat.ID) {
			continue
		}
		recvAt := b.now()
		if msg.Date > 0 {
			recvAt = time.Unix(msg.Date, 0)
		}
		inbound := TelegramInboundMessage{
			UpdateID:   u.UpdateID,
			MessageID:  msg.MessageID,
			ChatID:     msg.Chat.ID,
			ChatType:   strings.TrimSpace(msg.Chat.Type),
			ChatTitle:  strings.TrimSpace(msg.Chat.Title),
			Text:       text,
			ReceivedAt: recvAt,
		}
		if msg.From != nil {
			inbound.SenderID = msg.From.ID
			inbound.SenderUsername = strings.TrimSpace(msg.From.Username)
			inbound.SenderName = strings.TrimSpace(strings.TrimSpace(msg.From.FirstName) + " " + strings.TrimSpace(msg.From.LastName))
		}
		out = append(out, inbound)
	}
	return out, nextOffset, nil
}

// Start begins long-polling Telegram getUpdates in a background goroutine until
// Close is called or ctx is cancelled.
func (b *TelegramBridge) Start(ctx context.Context, onMsg func(TelegramInboundMessage)) error {
	if b.cfg.BotToken == "" {
		err := errors.New("telegram bot_token is required")
		b.recordError(err)
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	doneCh := make(chan struct{})
	b.running = true
	b.cancel = cancel
	b.doneCh = doneCh
	b.lastErr = ""
	b.mu.Unlock()

	go b.pollLoop(runCtx, doneCh, onMsg)
	return nil
}

// Close cancels the long-polling loop and waits for it to exit cleanly.
// Safe to call multiple times.
func (b *TelegramBridge) Close() error {
	b.mu.Lock()
	cancel := b.cancel
	doneCh := b.doneCh
	b.running = false
	b.cancel = nil
	b.doneCh = nil
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if doneCh != nil {
		<-doneCh
	}
	return nil
}

func (b *TelegramBridge) pollLoop(ctx context.Context, doneCh chan struct{}, onMsg func(TelegramInboundMessage)) {
	defer func() {
		b.mu.Lock()
		b.running = false
		b.mu.Unlock()
		close(doneCh)
	}()

	var offset int64
	pollDelay := time.Duration(b.cfg.PollIntervalSec) * time.Second
	if pollDelay <= 0 {
		pollDelay = DefaultTelegramPollIntervalSec * time.Second
	}

	for {
		if ctx.Err() != nil {
			return
		}
		msgs, nextOffset, err := b.GetUpdates(ctx, offset, b.pollTimeoutSec)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			b.recordError(err)
			if !sleepContext(ctx, pollDelay) {
				return
			}
			continue
		}
		offset = nextOffset
		b.mu.Lock()
		b.lastErr = ""
		b.mu.Unlock()

		for _, m := range msgs {
			b.mu.Lock()
			b.inboundCount++
			b.mu.Unlock()
			if onMsg != nil {
				onMsg(m)
			}
		}

		// Yield briefly between empty polls when pollTimeoutSec is 0 (e.g. tests).
		if len(msgs) == 0 && b.pollTimeoutSec == 0 {
			if !sleepContext(ctx, pollDelay) {
				return
			}
		}
	}
}

func (b *TelegramBridge) chatAllowed(chatID int64) bool {
	if len(b.allowedChatIDs) == 0 {
		return true
	}
	_, ok := b.allowedChatIDs[strconv.FormatInt(chatID, 10)]
	return ok
}

func (b *TelegramBridge) callAPI(ctx context.Context, method string, params any, dst any) error {
	if b.cfg.BotToken == "" {
		return errors.New("telegram bot_token is required")
	}
	body, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("marshal telegram %s request: %w", method, err)
	}
	endpoint := fmt.Sprintf("%s/bot%s/%s", b.cfg.BaseURL, b.cfg.BotToken, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build telegram %s request: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, telegramMaxRespBytes))
	if err != nil {
		return fmt.Errorf("read telegram %s response: %w", method, err)
	}

	var envelope struct {
		OK          bool            `json:"ok"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("telegram %s HTTP %d: %s", method, resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		return fmt.Errorf("decode telegram %s response: %w", method, err)
	}
	if !envelope.OK {
		desc := strings.TrimSpace(envelope.Description)
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		code := envelope.ErrorCode
		if code == 0 {
			code = resp.StatusCode
		}
		return fmt.Errorf("telegram %s error (%d): %s", method, code, desc)
	}
	if dst != nil && len(envelope.Result) > 0 {
		if err := json.Unmarshal(envelope.Result, dst); err != nil {
			return fmt.Errorf("decode telegram %s result: %w", method, err)
		}
	}
	return nil
}

func (b *TelegramBridge) recordError(err error) {
	if err == nil {
		return
	}
	b.mu.Lock()
	b.lastErr = err.Error()
	b.mu.Unlock()
}

func splitTelegramText(text string, limit int) []string {
	runes := []rune(text)
	if limit <= 0 || len(runes) <= limit {
		return []string{text}
	}
	var out []string
	for len(runes) > limit {
		cut := limit
		for i := limit; i > limit/2; i-- {
			if runes[i-1] == '\n' {
				cut = i
				break
			}
		}
		out = append(out, strings.TrimSpace(string(runes[:cut])))
		runes = runes[cut:]
	}
	if rem := strings.TrimSpace(string(runes)); rem != "" {
		out = append(out, rem)
	}
	return out
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

type telegramUpdate struct {
	UpdateID int64            `json:"update_id"`
	Message  *telegramMessage `json:"message"`
}

type telegramMessage struct {
	MessageID int64         `json:"message_id"`
	Date      int64         `json:"date"`
	Text      string        `json:"text"`
	Caption   string        `json:"caption"`
	From      *telegramUser `json:"from"`
	Chat      telegramChat  `json:"chat"`
}

type telegramUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

type telegramChat struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"`
	Title string `json:"title"`
}
