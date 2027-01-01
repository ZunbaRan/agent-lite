package imbridge

// The poll loop's backoff, the album debounce and the group rules follows deterministic delivery rules
// (server-go/internal/telegram/poll.go, telegrambridge/media.go, group.go).
// MIT License, Copyright (c) 2025-2026 yetone.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultTelegramBaseURL is the official Telegram Bot API endpoint.
	DefaultTelegramBaseURL = "https://api.telegram.org"
	// DefaultTelegramPollIntervalSec is the default delay between polling cycles or retries.
	DefaultTelegramPollIntervalSec = 2

	telegramLongPollSec  = 25
	telegramMaxRespBytes = 8 << 20
	telegramAlbumWait    = 800 * time.Millisecond
	telegramQuoteRunes   = 1000
)

// TelegramConfig configures a pure-Go Telegram Bot API bridge.
type TelegramConfig struct {
	Enabled         bool     `json:"enabled"`
	BotToken        string   `json:"bot_token,omitempty"`
	AllowedChatIDs  []string `json:"allowed_chat_ids,omitempty"`
	AllowedUserIDs  []string `json:"allowed_user_ids,omitempty"`
	PollIntervalSec int      `json:"poll_interval_sec,omitempty"`
	BaseURL         string   `json:"base_url,omitempty"`
	StreamingDrafts *bool    `json:"streaming_drafts,omitempty"` // nil = enabled by default
	DeleteWebhook   bool     `json:"delete_webhook,omitempty"`
	StatePath       string   `json:"state_path,omitempty"`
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
	UpdateID       int64        `json:"update_id"`
	MessageID      int64        `json:"message_id"`
	ChatID         int64        `json:"chat_id"`
	ChatType       string       `json:"chat_type"`
	ChatTitle      string       `json:"chat_title,omitempty"`
	ThreadID       int64        `json:"thread_id,omitempty"` // forum topic
	SenderID       int64        `json:"sender_id"`
	SenderUsername string       `json:"sender_username,omitempty"`
	SenderName     string       `json:"sender_name,omitempty"`
	Text           string       `json:"text"`
	QuoteText      string       `json:"quote_text,omitempty"`
	IsMention      bool         `json:"is_mention,omitempty"`
	Attachments    []Attachment `json:"attachments,omitempty"`
	ReceivedAt     time.Time    `json:"received_at"`

	album string
	files []telegramFileRef
}

// telegramFileRef is a file to download once the sender was admitted.
type telegramFileRef struct {
	id   string
	size int64
	att  Attachment
}

// Context returns a context tagged with remote origin "telegram" so tools invoked
// on behalf of this inbound IM message cannot bypass desktop-only Confirm gates.
func (m TelegramInboundMessage) Context(parent context.Context) context.Context {
	return WithRemoteOrigin(parent, PlatformTelegram)
}

// GuardScheduleCommand rejects remote Telegram commands attempting to create, edit,
// or dry-run a check_script without desktop confirmation.
func (m TelegramInboundMessage) GuardScheduleCommand() error {
	return ValidateRemoteScheduleCommand(PlatformTelegram, m.Text)
}

// IsGroup reports whether the message came from a group.
func (m TelegramInboundMessage) IsGroup() bool {
	return m.ChatType == "group" || m.ChatType == "supergroup"
}

func (m TelegramInboundMessage) envelope(account string) InboundEnvelope {
	chat := strconv.FormatInt(m.ChatID, 10)
	env := InboundEnvelope{
		Platform: PlatformTelegram, AccountID: account, ChatID: chat, ThreadID: idString(m.ThreadID),
		MessageID: chat + ":" + strconv.FormatInt(m.MessageID, 10), // ids count per chat
		SenderID:  idString(m.SenderID), SenderName: cmp.Or(m.SenderName, m.SenderUsername),
		IsGroup: m.IsGroup(), IsMention: m.IsMention,
		QuoteText: m.QuoteText, Text: m.Text, Attachments: m.Attachments, ReceivedAt: m.ReceivedAt,
		RawMeta: map[string]string{"message_id": strconv.FormatInt(m.MessageID, 10)},
	}
	if m.SenderUsername != "" {
		env.RawMeta["username"] = m.SenderUsername
	}
	if m.ChatTitle != "" {
		env.RawMeta["chat_title"] = m.ChatTitle
	}
	return env
}

// idString is n in decimal, "" for 0.
func idString(n int64) string {
	if n == 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

// TelegramStatus summarizes runtime state and counters of a TelegramBridge.
type TelegramStatus struct {
	Running       bool   `json:"running"`
	BotUsername   string `json:"bot_username,omitempty"`
	InboundCount  int64  `json:"inbound_count"`
	OutboundCount int64  `json:"outbound_count"`
	LastError     string `json:"last_error,omitempty"`
}

// TelegramReaction is an emoji reaction somebody put on a message.
type TelegramReaction struct {
	ChatID    int64
	MessageID int64
	SenderID  int64
	Emojis    []string // what is there now
}

// TelegramBridge provides a pure-Go Telegram Bot API client: getMe checks,
// rich and streamed sends, and getUpdates long polling.
type TelegramBridge struct {
	cfg            TelegramConfig
	policy         AccessPolicy
	httpClient     *http.Client
	pollTimeoutSec int
	now            func() time.Time
	backoffMin     time.Duration
	backoffMax     time.Duration
	albumWait      time.Duration
	draftEvery     time.Duration // 0: by chat type

	// OnReaction, when set before Start, gets reactions of admitted users.
	OnReaction func(TelegramReaction)

	mu            sync.RWMutex
	gen           int // of the poll loop: an old one must not touch the new one's state
	running       bool
	connected     bool
	self          TelegramBotInfo
	botUsername   string
	inboundCount  int64
	outboundCount int64
	lastErr       string
	notice        string // why messages are being refused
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
	return &TelegramBridge{
		cfg:            cfg,
		policy:         AccessPolicy{Users: cleanIDs(cfg.AllowedUserIDs), Chats: cleanIDs(cfg.AllowedChatIDs)},
		httpClient:     &http.Client{Timeout: 40 * time.Second},
		pollTimeoutSec: telegramLongPollSec,
		now:            time.Now,
		backoffMin:     5 * time.Second,
		backoffMax:     60 * time.Second,
		albumWait:      telegramAlbumWait,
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
		LastError:     cmp.Or(b.lastErr, b.notice),
	}
}

// Platform implements Channel.
func (b *TelegramBridge) Platform() string { return PlatformTelegram }

// Account implements Channel: the bot's id, the public half of its token.
func (b *TelegramBridge) Account() string {
	id, _, _ := strings.Cut(b.cfg.BotToken, ":")
	return id
}

// ChannelStatus implements Channel.
func (b *TelegramBridge) ChannelStatus() ChannelStatus {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ChannelStatus{Platform: PlatformTelegram, Account: b.botUsername, Running: b.running,
		Connected: b.running && b.connected, LastError: cmp.Or(b.lastErr, b.notice)}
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
	b.self = info
	b.botUsername = info.Username
	b.lastErr = ""
	b.mu.Unlock()
	return info, nil
}

// identity is who the bot is, asked once.
func (b *TelegramBridge) identity(ctx context.Context) TelegramBotInfo {
	b.mu.RLock()
	self := b.self
	b.mu.RUnlock()
	if self.ID != 0 {
		return self
	}
	var info TelegramBotInfo
	if err := b.callAPI(ctx, "getMe", map[string]any{}, &info); err != nil || info.ID == 0 {
		return TelegramBotInfo{}
	}
	b.mu.Lock()
	b.self, b.botUsername = info, info.Username
	b.mu.Unlock()
	return info
}

// TelegramSendOptions places a message.
type TelegramSendOptions struct {
	ThreadID int64 // forum topic
	ReplyTo  int64
}

// SendMessage sends a text message to chatID via Telegram Bot API sendMessage.
// Markdown is shown formatted; long messages are split at 4096 UTF-16 units
// without breaking code blocks.
func (b *TelegramBridge) SendMessage(ctx context.Context, chatID, text string) (int64, error) {
	r := b.SendMessageWith(ctx, chatID, text, TelegramSendOptions{})
	id, _ := strconv.ParseInt(r.MessageID, 10, 64)
	return id, r.Err
}

// SendMessageWith is SendMessage into a topic or as a reply, with the
// three-state outcome.
func (b *TelegramBridge) SendMessageWith(ctx context.Context, chatID, text string, o TelegramSendOptions) SendResult {
	if ctx == nil {
		ctx = context.Background()
	}
	chatID = strings.TrimSpace(chatID)
	text = strings.TrimSpace(text)
	var err error
	switch {
	case chatID == "":
		err = errors.New("telegram chat_id is required")
	case text == "":
		err = errors.New("telegram message text is required")
	}
	if err != nil {
		b.recordError(err)
		return failedResult(notSent(err))
	}
	r := sendParts(splitTelegramText(text), func(i int, part string) (string, error) {
		if i > 0 {
			o.ReplyTo = 0
		}
		return b.sendOne(ctx, chatID, part, o, nil)
	})
	b.recordSend(r.Err)
	return r
}

func (b *TelegramBridge) recordSend(err error) {
	if err != nil {
		b.recordError(err)
		return
	}
	b.mu.Lock()
	b.outboundCount++
	b.lastErr = ""
	b.mu.Unlock()
}

func (b *TelegramBridge) sendOne(ctx context.Context, chatID, text string, o TelegramSendOptions, markup any) (string, error) {
	payload := map[string]any{"chat_id": chatID}
	if o.ThreadID != 0 {
		payload["message_thread_id"] = o.ThreadID
	}
	if o.ReplyTo != 0 {
		payload["reply_parameters"] = map[string]any{"message_id": o.ReplyTo, "allow_sending_without_reply": true}
	}
	if markup != nil {
		payload["reply_markup"] = markup
	}
	var sent struct {
		MessageID int64 `json:"message_id"`
	}
	if err := b.callRich(ctx, "sendMessage", payload, text, &sent); err != nil {
		return "", err
	}
	return idString(sent.MessageID), nil
}

// callRich calls method with text formatted, and again with the plain text
// when Telegram cannot read the formatting (it refused, so nothing was sent).
func (b *TelegramBridge) callRich(ctx context.Context, method string, payload map[string]any, text string, dst any) error {
	if formatted, rich := telegramHTML(text); rich {
		payload["text"], payload["parse_mode"] = formatted, "HTML"
		err := b.callAPI(ctx, method, payload, dst)
		var ae *apiError
		if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest || !strings.Contains(strings.ToLower(ae.Msg), "parse entities") {
			return err
		}
		delete(payload, "parse_mode")
	}
	payload["text"] = text
	return b.callAPI(ctx, method, payload, dst)
}

// EditMessageText replaces a sent message's text.
func (b *TelegramBridge) EditMessageText(ctx context.Context, chatID string, messageID int64, text string) error {
	return b.editText(ctx, chatID, messageID, text, true)
}

func (b *TelegramBridge) editText(ctx context.Context, chatID string, messageID int64, text string, rich bool) error {
	payload := map[string]any{"chat_id": chatID, "message_id": messageID}
	var err error
	if rich {
		err = b.callRich(ctx, "editMessageText", payload, text, nil)
	} else {
		payload["text"] = text
		err = b.callAPI(ctx, "editMessageText", payload, nil)
	}
	var ae *apiError
	if errors.As(err, &ae) && strings.Contains(ae.Msg, "message is not modified") {
		return nil
	}
	return err
}

// StreamMessage opens a live draft: Update shows the text so far with
// throttled edits, Finish settles it.
func (b *TelegramBridge) StreamMessage(chatID string, o TelegramSendOptions) *Draft {
	every := b.draftEvery
	if every == 0 {
		every = time.Second
		if strings.HasPrefix(chatID, "-") {
			every = 3 * time.Second // a group takes 20 messages a minute
		}
	}
	return newDraft(draftOps{
		create: func(ctx context.Context, text string, _ bool) (string, error) {
			id, err := b.sendOne(ctx, chatID, text, o, nil)
			b.recordSend(err)
			return id, err
		},
		edit: func(ctx context.Context, id, text string, final bool) error {
			n, _ := strconv.ParseInt(id, 10, 64)
			return b.editText(ctx, chatID, n, text, final)
		},
		remove: func(ctx context.Context, id string) error {
			n, _ := strconv.ParseInt(id, 10, 64)
			return b.callAPI(ctx, "deleteMessage", map[string]any{"chat_id": chatID, "message_id": n}, nil)
		},
		split: splitTelegramText,
		every: every,
	})
}

func (b *TelegramBridge) sendOptions(env InboundEnvelope) TelegramSendOptions {
	var o TelegramSendOptions
	o.ThreadID, _ = strconv.ParseInt(env.ThreadID, 10, 64)
	if env.IsGroup {
		o.ReplyTo, _ = strconv.ParseInt(env.RawMeta["message_id"], 10, 64)
	}
	return o
}

// SendReply implements Channel.
func (b *TelegramBridge) SendReply(ctx context.Context, env InboundEnvelope, text string) SendResult {
	return b.SendMessageWith(ctx, env.ChatID, text, b.sendOptions(env))
}

// OpenDraft implements DraftChannel.
func (b *TelegramBridge) OpenDraft(env InboundEnvelope) *Draft {
	if b.cfg.StreamingDrafts != nil && !*b.cfg.StreamingDrafts {
		return nil
	}
	return b.StreamMessage(env.ChatID, b.sendOptions(env))
}

// BeginWorking implements WorkingChannel with the typing indicator, which
// Telegram shows for five seconds at a time.
func (b *TelegramBridge) BeginWorking(ctx context.Context, env InboundEnvelope) func() {
	return repeatUntilStopped(ctx, 4500*time.Millisecond, 15*time.Minute, func(ctx context.Context) {
		p := map[string]any{"chat_id": env.ChatID, "action": "typing"}
		if n := b.sendOptions(env).ThreadID; n != 0 {
			p["message_thread_id"] = n
		}
		_ = b.callAPI(ctx, "sendChatAction", p, nil)
	})
}

// repeatUntilStopped calls f now and every interval, for at most limit.
func repeatUntilStopped(ctx context.Context, every, limit time.Duration, f func(context.Context)) (stop func()) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	go func() {
		for {
			f(ctx)
			if !sleepContext(ctx, every) {
				return
			}
		}
	}()
	return cancel
}

// SendApproval implements ApprovalChannel with inline buttons.
func (b *TelegramBridge) SendApproval(ctx context.Context, env InboundEnvelope, p ApprovalPrompt) SendResult {
	markup := map[string]any{"inline_keyboard": [][]map[string]string{{
		{"text": "✅ Approve", "callback_data": approvalData(p.ID, ApprovalApproved)},
		{"text": "🚫 Deny", "callback_data": approvalData(p.ID, ApprovalDenied)},
	}}}
	id, err := b.sendOne(ctx, env.ChatID, approvalBody(p), b.sendOptions(env), markup)
	b.recordSend(err)
	return resultOf(id, err)
}

// SettleApproval implements ApprovalChannel; an edit without a keyboard
// removes the buttons.
func (b *TelegramBridge) SettleApproval(ctx context.Context, env InboundEnvelope, messageID string, p ApprovalPrompt, d ApprovalDecision) {
	n, _ := strconv.ParseInt(messageID, 10, 64)
	_ = b.editText(ctx, env.ChatID, n, approvalBody(p)+"\n\n"+decisionLabel(d), true)
}

// approvalBody is a prompt in Markdown. The detail goes in a code block that
// it cannot close, so it cannot pass itself off as part of the prompt.
func approvalBody(p ApprovalPrompt) string {
	title := strings.Join(strings.Fields(strings.ReplaceAll(cutRunes(p.Title, 200), "*", "")), " ")
	s := "🔐 **" + title + "**"
	if p.Detail != "" {
		s += "\n```\n" + strings.ReplaceAll(cutRunes(p.Detail, 1500), "`", "'") + "\n```"
	}
	return s
}

// ---------- Receiving ----------

func (b *TelegramBridge) fetchUpdates(ctx context.Context, offset int64, timeoutSec int) ([]telegramUpdate, error) {
	params := map[string]any{
		"timeout":         max(timeoutSec, 0),
		"allowed_updates": []string{"message", "callback_query", "message_reaction"},
	}
	if offset > 0 {
		params["offset"] = offset
	}
	var updates []telegramUpdate
	err := b.callAPI(ctx, "getUpdates", params, &updates)
	return updates, err
}

// GetUpdates performs a single getUpdates call starting at offset and returns
// allowed inbound messages, files downloaded, along with the next offset
// (highest update_id + 1). Without an allowlist nothing is allowed.
func (b *TelegramBridge) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]TelegramInboundMessage, int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	updates, err := b.fetchUpdates(ctx, offset, timeoutSec)
	if err != nil {
		return nil, offset, err
	}
	st, _ := OpenStateStore("")
	route := b.legacyRoute(st, nil)
	next := offset
	out := make([]TelegramInboundMessage, 0, len(updates))
	for _, u := range updates {
		next = max(next, u.UpdateID+1)
		m, ok := b.accept(ctx, u, route)
		if !ok {
			continue
		}
		if n := len(out); m.album != "" && n > 0 && out[n-1].album == m.album {
			out[n-1] = mergeAlbum(out[n-1], m)
			continue
		}
		out = append(out, m)
	}
	for i := range out {
		b.resolveFiles(ctx, &out[i])
	}
	return out, next, nil
}

// tgRoute is where accepted messages go: a callback (Start) or the pipeline
// (StartChannel).
type tgRoute struct {
	state   *StateStore
	allowed func(env InboundEnvelope) bool
	// refused, when set, hears of a sender who was not admitted.
	refused func(env InboundEnvelope)
	// userAllowed asks about a person on their own (a group's inviter).
	userAllowed func(id string) bool
	deliver     func(ctx context.Context, m TelegramInboundMessage, done func(bool))
	approve     func(cb ApprovalCallback) (string, error)
}

func (b *TelegramBridge) legacyRoute(st *StateStore, onMsg func(TelegramInboundMessage)) tgRoute {
	var mu sync.Mutex // the callback is never called twice at once
	return tgRoute{
		state: st,
		allowed: func(env InboundEnvelope) bool {
			if b.policy.allows(env, st.IsOwner(env.SenderID)) {
				return true
			}
			if len(b.policy.Users)+len(b.policy.Chats) == 0 {
				b.mu.Lock()
				b.notice = "refused a message from chat " + env.ChatID + ": the allowlist is empty; add this chat ID to answer it"
				b.mu.Unlock()
			}
			return false
		},
		userAllowed: func(id string) bool { return slices.Contains(b.policy.Users, id) || st.IsOwner(id) },
		deliver: func(ctx context.Context, m TelegramInboundMessage, done func(bool)) {
			b.resolveFiles(ctx, &m)
			mu.Lock()
			defer mu.Unlock()
			if ctx.Err() != nil {
				return
			}
			if m.Text == "" { // callers of Start look at the text alone
				m.Text = attachmentNote(m.Attachments)
			}
			if onMsg != nil {
				onMsg(m)
			}
			done(true)
		},
		approve: func(ApprovalCallback) (string, error) { return "", ErrApprovalUnknown },
	}
}

// Start begins long-polling Telegram getUpdates in a background goroutine until
// Close is called or ctx is cancelled. onMsg gets the messages of allowed
// chats, one at a time; an update is confirmed once onMsg has returned.
func (b *TelegramBridge) Start(ctx context.Context, onMsg func(TelegramInboundMessage)) error {
	st, err := OpenStateStore(b.cfg.StatePath)
	if err != nil {
		b.recordError(err)
		return err
	}
	return b.start(ctx, b.legacyRoute(st, onMsg))
}

// StartChannel implements Channel.
func (b *TelegramBridge) StartChannel(ctx context.Context, sink Sink) error {
	account := b.Account()
	return b.start(ctx, tgRoute{
		state:   sink.State(PlatformTelegram, account),
		allowed: sink.Allowed,
		refused: func(env InboundEnvelope) { sink.Deliver(Delivery{Envelope: env}) }, // refused there too, and listed
		userAllowed: func(id string) bool {
			return sink.Allowed(InboundEnvelope{Platform: PlatformTelegram, AccountID: account, SenderID: id, ChatID: id})
		},
		approve: sink.Approve,
		deliver: func(_ context.Context, m TelegramInboundMessage, done func(bool)) {
			sink.Deliver(Delivery{Envelope: m.envelope(account), Done: done,
				Resolve: func(ctx context.Context, env *InboundEnvelope) {
					b.resolveFiles(ctx, &m)
					env.Attachments = m.Attachments
				}})
		},
	})
}

func (b *TelegramBridge) start(ctx context.Context, route tgRoute) error {
	if b.cfg.BotToken == "" {
		err := errors.New("telegram bot_token is required")
		b.recordError(err)
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running {
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	doneCh := make(chan struct{})
	b.gen++
	b.running, b.connected = true, false
	b.cancel, b.doneCh = cancel, doneCh
	b.lastErr, b.notice = "", ""
	go b.pollLoop(runCtx, cancel, b.gen, doneCh, route)
	return nil
}

// Close cancels the long-polling loop and waits for it to exit cleanly.
// Safe to call multiple times.
func (b *TelegramBridge) Close() error {
	b.mu.Lock()
	cancel := b.cancel
	doneCh := b.doneCh
	b.running, b.connected = false, false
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

func (b *TelegramBridge) pollLoop(ctx context.Context, cancel context.CancelFunc, gen int, doneCh chan struct{}, route tgRoute) {
	defer func() {
		cancel()
		b.mu.Lock()
		if b.gen == gen {
			b.running, b.connected = false, false
		}
		b.mu.Unlock()
		close(doneCh)
	}()

	b.identity(ctx)
	if b.cfg.DeleteWebhook {
		if err := b.callAPI(ctx, "deleteWebhook", map[string]any{"drop_pending_updates": false}, nil); err != nil && ctx.Err() == nil {
			b.recordError(err)
		}
	}

	// The offset sent to Telegram confirms, and so discards, every update
	// below it: it moves only past updates that were handled. While a turn
	// runs the loop goes on from the same offset, skipping what it has taken,
	// so an approval pressed during the turn still arrives.
	cursor := "offset:" + b.Account()
	var offset atomic.Int64
	if n, err := strconv.ParseInt(route.state.Cursor(cursor), 10, 64); err == nil {
		offset.Store(n)
	}
	wake := make(chan struct{}, 1)
	commits := &orderedCommitter{commit: func(v string) {
		if err := route.state.SetCursor(cursor, v); err != nil {
			b.recordError(fmt.Errorf("save telegram offset: %w", err))
		}
		n, _ := strconv.ParseInt(v, 10, 64)
		offset.Store(n)
		select {
		case wake <- struct{}{}:
		default:
		}
	}}
	albums := &telegramAlbums{wait: b.albumWait, flush: func(m TelegramInboundMessage, done func(bool)) {
		route.deliver(ctx, m, done)
	}}
	taken := map[int64]bool{}
	pollDelay := time.Duration(b.cfg.PollIntervalSec) * time.Second
	failures := 0

	for ctx.Err() == nil {
		from := offset.Load()
		for id := range taken {
			if id < from {
				delete(taken, id)
			}
		}
		timeout := b.pollTimeoutSec
		if commits.Pending() > 0 {
			timeout = 0
		}
		updates, err := b.fetchUpdates(ctx, from, timeout)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failures++
			wait := expBackoff(failures, b.backoffMin, b.backoffMax)
			var ae *apiError
			if errors.As(err, &ae) {
				switch ae.Status {
				case http.StatusUnauthorized:
					b.recordError(fmt.Errorf("telegram rejected the bot token; polling stopped: %w", err))
					return
				case http.StatusConflict:
					err = fmt.Errorf("another program is already receiving this bot's updates, or a webhook is set (turn on delete_webhook to remove it): %w", err)
				}
				if ae.RetryAfter > 0 {
					wait = ae.RetryAfter
				}
			}
			b.setConnected(false)
			b.recordError(err)
			if !sleepContext(ctx, wait) {
				return
			}
			continue
		}
		failures = 0
		b.setConnected(true)

		fresh := 0
		for _, u := range updates {
			if taken[u.UpdateID] || u.UpdateID < from {
				continue
			}
			taken[u.UpdateID] = true
			fresh++
			b.dispatch(ctx, u, route, albums, commits.Begin(strconv.FormatInt(u.UpdateID+1, 10)))
		}
		switch {
		case commits.Pending() > 0:
			t := time.NewTimer(min(pollDelay, time.Second))
			select {
			case <-wake:
			case <-t.C:
			case <-ctx.Done():
			}
			t.Stop()
		case fresh == 0 && timeout == 0:
			sleepContext(ctx, pollDelay)
		}
	}
}

func (b *TelegramBridge) setConnected(ok bool) {
	b.mu.Lock()
	b.connected = ok
	if ok {
		b.lastErr = ""
	}
	b.mu.Unlock()
}

// dispatch handles one update; done confirms it.
func (b *TelegramBridge) dispatch(ctx context.Context, u telegramUpdate, route tgRoute, albums *telegramAlbums, done func(bool)) {
	switch {
	case u.CallbackQuery != nil:
		go b.answerCallback(ctx, *u.CallbackQuery, route)
	case u.MessageReaction != nil:
		b.reaction(*u.MessageReaction, route)
	default:
		m, ok := b.accept(ctx, u, route)
		if !ok {
			break
		}
		b.mu.Lock()
		b.inboundCount++
		b.mu.Unlock()
		if m.album != "" {
			albums.add(m, done)
		} else {
			route.deliver(ctx, m, done)
		}
		return
	}
	done(true)
}

// accept normalizes an update's message, and applies the bot, group and
// allowlist rules.
func (b *TelegramBridge) accept(ctx context.Context, u telegramUpdate, route tgRoute) (TelegramInboundMessage, bool) {
	msg := u.Message
	if msg == nil {
		return TelegramInboundMessage{}, false
	}
	group := msg.Chat.isGroup()
	var self TelegramBotInfo
	if group {
		self = b.identity(ctx)
		if noteGroupMembership(route.state, msg, self) {
			return TelegramInboundMessage{}, false
		}
	}
	if msg.From != nil && msg.From.IsBot {
		return TelegramInboundMessage{}, false
	}
	m := b.normalize(u.UpdateID, msg, self)
	if m.Text == "" && len(m.files) == 0 {
		return m, false
	}
	env := m.envelope(b.Account())
	if !route.allowed(env) {
		if route.refused != nil {
			route.refused(env)
		}
		return m, false
	}
	if group && !b.groupGate(route, m) {
		return m, false
	}
	return m, true
}

func (b *TelegramBridge) normalize(updateID int64, msg *telegramMessage, self TelegramBotInfo) TelegramInboundMessage {
	m := TelegramInboundMessage{
		UpdateID:   updateID,
		MessageID:  msg.MessageID,
		ChatID:     msg.Chat.ID,
		ChatType:   strings.TrimSpace(msg.Chat.Type),
		ChatTitle:  strings.TrimSpace(msg.Chat.Title),
		Text:       strings.TrimSpace(cmp.Or(msg.Text, msg.Caption)),
		ReceivedAt: b.now(),
		files:      msg.fileRefs(),
	}
	if msg.Date > 0 {
		m.ReceivedAt = time.Unix(msg.Date, 0)
	}
	// Outside a topic the thread id only marks a chain of replies, and a send
	// to it is refused. Topic 1 is "General", which is addressed without one.
	if msg.IsTopicMessage && msg.MessageThreadID != 1 {
		m.ThreadID = msg.MessageThreadID
	}
	if msg.MediaGroupID != "" {
		m.album = strconv.FormatInt(msg.Chat.ID, 10) + ":" + msg.MediaGroupID
	}
	if msg.From != nil {
		m.SenderID = msg.From.ID
		m.SenderUsername = strings.TrimSpace(msg.From.Username)
		m.SenderName = strings.TrimSpace(strings.TrimSpace(msg.From.FirstName) + " " + strings.TrimSpace(msg.From.LastName))
	}
	if r := msg.realReply(); r != nil {
		m.QuoteText = strings.TrimSpace(cmp.Or(r.Text, r.Caption))
		if msg.Quote != nil && msg.Quote.Text != "" {
			m.QuoteText = msg.Quote.Text
		}
		m.QuoteText = cutRunes(m.QuoteText, telegramQuoteRunes)
	}
	if msg.Chat.isGroup() {
		m.IsMention = addressesBot(msg, self)
		m.Text = stripBotName(m.Text, self.Username)
	}
	return m
}

func (b *TelegramBridge) reaction(r telegramReaction, route tgRoute) {
	if b.OnReaction == nil || r.User == nil || r.User.IsBot {
		return
	}
	env := InboundEnvelope{Platform: PlatformTelegram, AccountID: b.Account(), IsGroup: r.Chat.isGroup(),
		ChatID: strconv.FormatInt(r.Chat.ID, 10), SenderID: idString(r.User.ID)}
	if !route.allowed(env) {
		return
	}
	out := TelegramReaction{ChatID: r.Chat.ID, MessageID: r.MessageID, SenderID: r.User.ID}
	for _, e := range r.New {
		if e.Emoji != "" {
			out.Emojis = append(out.Emojis, e.Emoji)
		}
	}
	b.OnReaction(out)
}

func (b *TelegramBridge) answerCallback(ctx context.Context, q telegramCallback, route tgRoute) {
	note := ""
	if id, d, ok := parseApprovalData(q.Data); ok && q.Message != nil {
		var err error
		note, err = route.approve(ApprovalCallback{Platform: PlatformTelegram, AccountID: b.Account(),
			ChatID: strconv.FormatInt(q.Message.Chat.ID, 10), MessageID: idString(q.Message.MessageID),
			SenderID: idString(q.From.ID), PromptID: id, Decision: d})
		if err != nil {
			note = err.Error()
		}
	}
	// Unanswered, the button would spin.
	_ = b.callAPI(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": q.ID, "text": cutRunes(note, 180)}, nil)
}

// resolveFiles downloads what m refers to. A file that cannot be had stays in
// the list with the reason.
func (b *TelegramBridge) resolveFiles(ctx context.Context, m *TelegramInboundMessage) {
	for _, f := range m.files {
		att := f.att
		data, err := b.download(ctx, f)
		if err != nil {
			att.Error = err.Error()
		}
		att.Data = data
		m.Attachments = append(m.Attachments, att)
	}
	m.files = nil
}

func (b *TelegramBridge) download(ctx context.Context, f telegramFileRef) ([]byte, error) {
	if f.size > maxMediaBytes {
		return nil, errTooLarge
	}
	var file struct {
		FilePath string `json:"file_path"`
	}
	if err := b.callAPI(ctx, "getFile", map[string]any{"file_id": f.id}, &file); err != nil {
		return nil, err
	}
	if file.FilePath == "" {
		return nil, errors.New("telegram gave no file path")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequest(http.MethodGet, b.cfg.BaseURL+"/file/bot"+b.cfg.BotToken+"/"+file.FilePath, nil)
	if err != nil {
		return nil, errors.New("telegram gave an unusable file path")
	}
	data, _, err := fetchMedia(ctx, &http.Client{Transport: b.httpClient.Transport}, req)
	return data, b.redact(err)
}

// telegramAlbums collects the messages of a media group, which arrive one by
// one, into one message.
type telegramAlbums struct {
	wait  time.Duration
	flush func(m TelegramInboundMessage, done func(bool))

	mu   sync.Mutex
	open map[string]*telegramAlbum
}

type telegramAlbum struct {
	m     TelegramInboundMessage
	dones []func(bool)
	timer *time.Timer
}

func (a *telegramAlbums) add(m TelegramInboundMessage, done func(bool)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if al := a.open[m.album]; al != nil && al.timer.Stop() {
		al.m = mergeAlbum(al.m, m)
		al.dones = append(al.dones, done)
		al.timer.Reset(a.wait)
		return
	}
	al := &telegramAlbum{m: m, dones: []func(bool){done}}
	al.timer = time.AfterFunc(a.wait, func() {
		a.mu.Lock()
		if a.open[m.album] == al {
			delete(a.open, m.album)
		}
		a.mu.Unlock()
		a.flush(al.m, func(handled bool) {
			for _, d := range al.dones {
				d(handled)
			}
		})
	})
	if a.open == nil {
		a.open = map[string]*telegramAlbum{}
	}
	a.open[m.album] = al
}

func mergeAlbum(a, m TelegramInboundMessage) TelegramInboundMessage {
	a.files = append(a.files, m.files...)
	a.Text = cmp.Or(a.Text, m.Text)
	a.QuoteText = cmp.Or(a.QuoteText, m.QuoteText)
	a.IsMention = a.IsMention || m.IsMention
	return a
}

// ---------- Bot API ----------

func (b *TelegramBridge) redact(err error) error { return redactError(err, b.cfg.BotToken) }

// callAPI calls a Bot API method. Its errors never hold the token, which is
// part of every request URL.
func (b *TelegramBridge) callAPI(ctx context.Context, method string, params any, dst any) error {
	return b.redact(b.rawCall(ctx, method, params, dst))
}

func (b *TelegramBridge) rawCall(ctx context.Context, method string, params any, dst any) error {
	if b.cfg.BotToken == "" {
		return notSent(errors.New("telegram bot_token is required"))
	}
	body, err := json.Marshal(params)
	if err != nil {
		return notSent(fmt.Errorf("marshal telegram %s request: %w", method, err))
	}
	endpoint := fmt.Sprintf("%s/bot%s/%s", b.cfg.BaseURL, b.cfg.BotToken, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return notSent(fmt.Errorf("build telegram %s request: %w", method, err))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	defer resp.Body.Close()

	raw, err := readLimited(resp.Body, telegramMaxRespBytes)
	if err != nil {
		return fmt.Errorf("read telegram %s response: %w", method, err)
	}

	var envelope struct {
		OK          bool            `json:"ok"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		if resp.StatusCode/100 != 2 {
			return &apiError{Platform: "telegram", Op: method, Status: resp.StatusCode, Msg: cutRunes(string(raw), 300)}
		}
		return fmt.Errorf("decode telegram %s response: %w", method, err)
	}
	if !envelope.OK {
		code := cmp.Or(envelope.ErrorCode, resp.StatusCode)
		return &apiError{Platform: "telegram", Op: method, Status: code, Code: strconv.Itoa(code), Msg: envelope.Description,
			RetryAfter: time.Duration(envelope.Parameters.RetryAfter) * time.Second}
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
	b.lastErr = redactString(err.Error(), b.cfg.BotToken)
	b.mu.Unlock()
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
	UpdateID        int64             `json:"update_id"`
	Message         *telegramMessage  `json:"message"`
	CallbackQuery   *telegramCallback `json:"callback_query"`
	MessageReaction *telegramReaction `json:"message_reaction"`
}

type telegramCallback struct {
	ID      string           `json:"id"`
	From    telegramUser     `json:"from"`
	Message *telegramMessage `json:"message"`
	Data    string           `json:"data"`
}

type telegramReaction struct {
	Chat      telegramChat  `json:"chat"`
	MessageID int64         `json:"message_id"`
	User      *telegramUser `json:"user"`
	New       []struct {
		Emoji string `json:"emoji"`
	} `json:"new_reaction"`
}

type telegramMessage struct {
	MessageID         int64            `json:"message_id"`
	MessageThreadID   int64            `json:"message_thread_id"`
	IsTopicMessage    bool             `json:"is_topic_message"`
	Date              int64            `json:"date"`
	Text              string           `json:"text"`
	Caption           string           `json:"caption"`
	Entities          []telegramEntity `json:"entities"`
	CaptionEntities   []telegramEntity `json:"caption_entities"`
	MediaGroupID      string           `json:"media_group_id"`
	From              *telegramUser    `json:"from"`
	Chat              telegramChat     `json:"chat"`
	ReplyTo           *telegramMessage `json:"reply_to_message"`
	ForumTopicCreated json.RawMessage  `json:"forum_topic_created"`
	Quote             *struct {
		Text string `json:"text"`
	} `json:"quote"`
	NewMembers []telegramUser `json:"new_chat_members"`
	LeftMember *telegramUser  `json:"left_chat_member"`

	Photo     []telegramFile   `json:"photo"`
	Document  *telegramFile    `json:"document"`
	Voice     *telegramFile    `json:"voice"`
	Audio     *telegramFile    `json:"audio"`
	Video     *telegramFile    `json:"video"`
	VideoNote *telegramFile    `json:"video_note"`
	Sticker   *telegramSticker `json:"sticker"`
}

// realReply is the message replied to. In a forum every message "replies" to
// the one that opened the topic; that is no reply.
func (m *telegramMessage) realReply() *telegramMessage {
	if m.ReplyTo == nil || len(m.ReplyTo.ForumTopicCreated) > 0 {
		return nil
	}
	return m.ReplyTo
}

type telegramFile struct {
	FileID   string `json:"file_id"`
	FileSize int64  `json:"file_size"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
}

type telegramSticker struct {
	telegramFile
	Emoji      string `json:"emoji"`
	IsAnimated bool   `json:"is_animated"`
	IsVideo    bool   `json:"is_video"`
}

func (m *telegramMessage) fileRefs() []telegramFileRef {
	var out []telegramFileRef
	add := func(f *telegramFile, kind AttachmentKind, name, mime string) {
		if f == nil || f.FileID == "" {
			return
		}
		out = append(out, telegramFileRef{id: f.FileID, size: f.FileSize,
			att: Attachment{Kind: kind, Name: safeFileName(cmp.Or(f.FileName, name)), MimeType: cmp.Or(f.MimeType, mime)}})
	}
	// Photo sizes come smallest first; take the largest that is not too large.
	for i := len(m.Photo) - 1; i >= 0; i-- {
		if m.Photo[i].FileSize <= maxMediaBytes || i == 0 {
			add(&m.Photo[i], AttachmentImage, "photo.jpg", "image/jpeg")
			break
		}
	}
	if d := m.Document; d != nil {
		kind := AttachmentFile
		if strings.HasPrefix(d.MimeType, "image/") {
			kind = AttachmentImage
		}
		add(d, kind, "file", "application/octet-stream")
	}
	add(m.Voice, AttachmentAudio, "voice.ogg", "audio/ogg")
	add(m.Audio, AttachmentAudio, "audio.mp3", "audio/mpeg")
	add(m.Video, AttachmentVideo, "video.mp4", "video/mp4")
	add(m.VideoNote, AttachmentVideo, "video.mp4", "video/mp4")
	if s := m.Sticker; s != nil {
		name, mime := "sticker.webp", "image/webp"
		switch {
		case s.IsAnimated:
			name, mime = "sticker.tgs", "application/x-tgsticker"
		case s.IsVideo:
			name, mime = "sticker.webm", "video/webm"
		}
		add(&s.telegramFile, AttachmentSticker, strings.TrimSpace(s.Emoji+" "+name), mime)
	}
	return out
}

// safeFileName keeps a sender's file name from being a path.
func safeFileName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(s))
	s = strings.TrimLeft(s, ".")
	if r := []rune(s); len(r) > 120 {
		s = string(r[len(r)-120:]) // keep the extension
	}
	return cmp.Or(s, "file")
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

func (c telegramChat) isGroup() bool { return c.Type == "group" || c.Type == "supergroup" }
