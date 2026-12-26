package imbridge

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The DingTalk robot in Stream mode: the app opens a WebSocket to the
// gateway, so no public address is needed. Adapted from Alma (server-go/
// internal/dingtalk). MIT License, Copyright (c) 2025-2026 yetone.

const (
	DefaultDingTalkAPIBase = "https://api.dingtalk.com"
	dingTopicMessage       = "/v1.0/im/bot/messages/get"
	dingPartBytes          = 5000
)

// DingTalkBridge is the DingTalk channel.
type DingTalkBridge struct {
	cfg        DingTalkConfig
	httpClient *http.Client
	now        func() time.Time
	backoffMin time.Duration
	backoffMax time.Duration
	keepalive  time.Duration
	run        runner

	tokenMu sync.Mutex
	token   string
	expires time.Time
}

// NewDingTalkBridge returns the channel, not yet connected.
func NewDingTalkBridge(cfg DingTalkConfig) *DingTalkBridge {
	cfg.ClientID, cfg.ClientSecret = strings.TrimSpace(cfg.ClientID), strings.TrimSpace(cfg.ClientSecret)
	cfg.APIBase = cmp.Or(strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/"), DefaultDingTalkAPIBase)
	return &DingTalkBridge{cfg: cfg, httpClient: &http.Client{Timeout: 20 * time.Second}, now: time.Now,
		backoffMin: 2 * time.Second, backoffMax: 60 * time.Second, keepalive: 30 * time.Second}
}

// Platform implements Channel.
func (b *DingTalkBridge) Platform() string { return PlatformDingTalk }

// Account implements Channel.
func (b *DingTalkBridge) Account() string { return b.cfg.ClientID }

// ChannelStatus implements Channel.
func (b *DingTalkBridge) ChannelStatus() ChannelStatus {
	return b.run.status(PlatformDingTalk, b.cfg.ClientID)
}

// TestConnection asks the gateway for an endpoint, which it gives only to a
// robot whose Stream mode is set up.
func (b *DingTalkBridge) TestConnection(ctx context.Context) error {
	_, err := b.openStream(ctx)
	return err
}

// StartChannel implements Channel.
func (b *DingTalkBridge) StartChannel(ctx context.Context, sink Sink) error {
	if b.cfg.ClientID == "" || b.cfg.ClientSecret == "" {
		return errors.New("DingTalk Client ID and Client Secret are required")
	}
	b.run.start(ctx, func(ctx context.Context) { b.loop(ctx, sink) })
	return nil
}

// Close implements Channel.
func (b *DingTalkBridge) Close() error {
	b.run.stop()
	return nil
}

// ---------- API ----------

func (b *DingTalkBridge) call(ctx context.Context, op, addr, token string, body, dst any) error {
	raw, err := marshalPlain(body)
	if err != nil {
		return notSent(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, addr, bytes.NewReader(raw))
	if err != nil {
		return notSent(errors.New("dingtalk " + op + ": unusable address"))
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("x-acs-dingtalk-access-token", token)
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return redactError(fmt.Errorf("dingtalk %s: %w", op, stripURL(err)), b.cfg.ClientSecret, token)
	}
	defer resp.Body.Close()
	raw, err = readLimited(resp.Body, 4<<20)
	if err != nil {
		return fmt.Errorf("dingtalk %s: %w", op, err)
	}
	// The OpenAPI answers an error with a status and {code, message}; a
	// session webhook with 200 and {errcode, errmsg}.
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	_ = json.Unmarshal(raw, &e)
	if resp.StatusCode/100 != 2 || e.ErrCode != 0 {
		ae := &apiError{Platform: "dingtalk", Op: op, Status: resp.StatusCode, Code: e.Code,
			Msg:        redactString(cmp.Or(e.Message, e.ErrMsg), b.cfg.ClientSecret),
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
		if ae.Status/100 == 2 {
			ae.Status, ae.Code = http.StatusBadRequest, strconv.Itoa(e.ErrCode)
		}
		if e.ErrCode == 130101 || strings.Contains(e.Code, "QpsLimit") {
			ae.Status = http.StatusTooManyRequests
		}
		return ae
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			return fmt.Errorf("dingtalk %s: unreadable answer", op)
		}
	}
	return nil
}

func (b *DingTalkBridge) accessToken(ctx context.Context) (string, error) {
	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()
	if b.token != "" && b.now().Before(b.expires) {
		return b.token, nil
	}
	var out struct {
		AccessToken string `json:"accessToken"`
		ExpireIn    int64  `json:"expireIn"`
	}
	if err := b.call(ctx, "accessToken", b.cfg.APIBase+"/v1.0/oauth2/accessToken", "",
		map[string]string{"appKey": b.cfg.ClientID, "appSecret": b.cfg.ClientSecret}, &out); err != nil {
		return "", err
	}
	if out.AccessToken == "" {
		return "", errors.New("dingtalk accessToken: the answer has no token")
	}
	life := time.Duration(cmp.Or(out.ExpireIn, 7200)) * time.Second
	b.token, b.expires = out.AccessToken, b.now().Add(life-min(5*time.Minute, life/2))
	return b.token, nil
}

// robotCall calls the robot API, once more with a fresh token when the
// cached one is refused.
func (b *DingTalkBridge) robotCall(ctx context.Context, path string, body, dst any) error {
	for attempt := 0; ; attempt++ {
		tok, err := b.accessToken(ctx)
		if err != nil {
			return notSent(err)
		}
		err = b.call(ctx, path, b.cfg.APIBase+"/v1.0/robot/"+path, tok, body, dst)
		var ae *apiError
		if attempt == 0 && errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
			b.tokenMu.Lock()
			b.token = ""
			b.tokenMu.Unlock()
			continue
		}
		return err
	}
}

// SendReply implements Channel: through the message's session webhook while
// it lives, else as the robot.
func (b *DingTalkBridge) SendReply(ctx context.Context, env InboundEnvelope, text string) SendResult {
	return sendParts(splitMarkdown(text, dingPartBytes, byteWidth), func(_ int, part string) (string, error) {
		return "", b.sendPart(ctx, env, dingTitle(part), part)
	})
}

func (b *DingTalkBridge) sendPart(ctx context.Context, env InboundEnvelope, title, text string) error {
	hook := env.RawMeta["session_webhook"]
	exp, _ := strconv.ParseInt(env.RawMeta["session_webhook_expires"], 10, 64)
	live := hook != "" && (exp == 0 || b.now().Add(time.Minute).Before(time.UnixMilli(exp)))
	if live && trustedHost(hook, b.cfg.APIBase, "dingtalk.com") {
		err := b.call(ctx, "session webhook", hook, "", map[string]any{"msgtype": "markdown",
			"markdown": map[string]string{"title": title, "text": text}}, nil)
		if outcomeOf(err) != SendOutcomeFailed {
			return err // sent, or perhaps sent: not again by the other way
		}
	}
	param, _ := marshalPlain(map[string]string{"title": title, "text": text})
	body := map[string]any{"robotCode": b.robotCode(env), "msgKey": "sampleMarkdown", "msgParam": string(param)}
	if env.IsGroup {
		body["openConversationId"] = env.ChatID
		return b.robotCall(ctx, "groupMessages/send", body, nil)
	}
	body["userIds"] = []string{env.ChatID}
	return b.robotCall(ctx, "oToMessages/batchSend", body, nil)
}

func (b *DingTalkBridge) robotCode(env InboundEnvelope) string {
	return cmp.Or(env.RawMeta["robot_code"], b.cfg.ClientID)
}

// dingTitle is what a notification shows: the text's first line.
func dingTitle(text string) string {
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "#>*-` ")); line != "" {
			return cutRunes(line, 40)
		}
	}
	return "Agent Lite"
}

// ---------- Stream ----------

func (b *DingTalkBridge) openStream(ctx context.Context) (string, error) {
	var out struct {
		Endpoint string `json:"endpoint"`
		Ticket   string `json:"ticket"`
	}
	if err := b.call(ctx, "connections/open", b.cfg.APIBase+"/v1.0/gateway/connections/open", "", map[string]any{
		"clientId": b.cfg.ClientID, "clientSecret": b.cfg.ClientSecret, "ua": "agent-lite/1.0",
		"subscriptions": []map[string]string{{"type": "CALLBACK", "topic": dingTopicMessage}},
	}, &out); err != nil {
		return "", err
	}
	if out.Endpoint == "" || out.Ticket == "" {
		return "", errors.New("DingTalk gave no stream endpoint")
	}
	if !trustedHost(strings.Replace(out.Endpoint, "ws", "http", 1), b.cfg.APIBase, "dingtalk.com") {
		return "", errors.New("DingTalk stream: unexpected server address")
	}
	sep := "?"
	if strings.Contains(out.Endpoint, "?") {
		sep = "&"
	}
	return out.Endpoint + sep + "ticket=" + url.QueryEscape(out.Ticket), nil
}

func (b *DingTalkBridge) loop(ctx context.Context, sink Sink) {
	failures := 0
	for {
		up, err := b.session(ctx, sink)
		if ctx.Err() != nil {
			return
		}
		b.run.set(false, err)
		if up {
			failures = 0
		}
		failures++
		if !sleepContext(ctx, expBackoff(failures, b.backoffMin, b.backoffMax)) {
			return
		}
	}
}

type dingFrame struct {
	Type    string            `json:"type"`
	Headers map[string]string `json:"headers"`
	Data    string            `json:"data"`
}

// session is one connection; up says it opened.
func (b *DingTalkBridge) session(ctx context.Context, sink Sink) (up bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	addr, err := b.openStream(ctx)
	if err != nil {
		return false, err
	}
	conn, err := wsDial(ctx, wsTransport(), addr, nil)
	if err != nil {
		return false, fmt.Errorf("DingTalk stream: %w", err)
	}
	defer conn.Close(1000)
	// The gateway may say nothing for minutes; answered pings tell a quiet
	// link from a dead one.
	conn.idle = 3 * b.keepalive
	b.run.set(true, nil)
	go func() {
		for sleepContext(ctx, b.keepalive) && conn.Write(wsPing, nil) == nil {
		}
	}()
	for {
		_, raw, err := conn.Read()
		if err != nil {
			return true, fmt.Errorf("DingTalk stream: %w", err)
		}
		var f dingFrame
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		ack := func(headers map[string]string, data string) {
			raw, _ := json.Marshal(map[string]any{"code": 200, "headers": headers, "message": "OK", "data": data})
			_ = conn.Write(wsText, raw)
		}
		own := map[string]string{"contentType": "application/json", "messageId": f.Headers["messageId"]}
		switch f.Type {
		case "SYSTEM":
			switch f.Headers["topic"] {
			case "ping":
				ack(f.Headers, f.Data)
			case "disconnect":
				return true, errors.New("DingTalk asked to reconnect")
			}
		case "EVENT":
			ack(own, `{"status":"SUCCESS","message":"success"}`)
		case "CALLBACK":
			// Answered at once: the gateway repeats a callback that waits.
			ack(own, `{"response":null}`)
			if f.Headers["topic"] == dingTopicMessage {
				var m dingMessage
				if json.Unmarshal([]byte(f.Data), &m) == nil {
					b.receive(m, sink)
				}
			}
		}
	}
}

type dingMessage struct {
	MsgID            string `json:"msgId"`
	MsgType          string `json:"msgtype"`
	ConversationID   string `json:"conversationId"`
	ConversationType string `json:"conversationType"` // "1" one-to-one, "2" group
	ConversationName string `json:"conversationTitle"`
	SenderID         string `json:"senderId"`
	SenderStaffID    string `json:"senderStaffId"`
	SenderNick       string `json:"senderNick"`
	RobotCode        string `json:"robotCode"`
	ChatbotUserID    string `json:"chatbotUserId"`
	SessionWebhook   string `json:"sessionWebhook"`
	WebhookExpires   int64  `json:"sessionWebhookExpiredTime"`
	CreateAt         int64  `json:"createAt"`
	Text             struct {
		Content string `json:"content"`
		Replied *struct {
			Content json.RawMessage `json:"content"`
		} `json:"repliedMsg"`
	} `json:"text"`
	Content json.RawMessage `json:"content"`
}

type dingFile struct {
	code string
	att  Attachment
}

// body reads the message: its text, files to fetch, and a voice's words as
// DingTalk recognized them.
func (m dingMessage) body() (text string, files []dingFile, voice []Attachment) {
	var c struct {
		DownloadCode string `json:"downloadCode"`
		PictureCode  string `json:"pictureDownloadCode"`
		FileName     string `json:"fileName"`
		Recognition  string `json:"recognition"`
		RichText     []struct {
			Text         string `json:"text"`
			Type         string `json:"type"`
			DownloadCode string `json:"downloadCode"`
			PictureCode  string `json:"pictureDownloadCode"`
		} `json:"richText"`
	}
	_ = json.Unmarshal(m.Content, &c)
	add := func(code string, kind AttachmentKind, name, mime string) {
		if code != "" {
			name = safeFileName(name)
			files = append(files, dingFile{code, Attachment{Kind: kind, Name: name, MimeType: cmp.Or(mime, mimeOf(name))}})
		}
	}
	code := cmp.Or(c.DownloadCode, c.PictureCode)
	switch m.MsgType {
	case "richText":
		var sb strings.Builder
		for _, r := range c.RichText {
			sb.WriteString(r.Text)
			if r.Type == "" || r.Type == "picture" {
				add(cmp.Or(r.DownloadCode, r.PictureCode), AttachmentImage, "image.png", "")
			}
		}
		text = sb.String()
	case "picture":
		add(code, AttachmentImage, "image.png", "")
	case "file":
		add(code, AttachmentFile, cmp.Or(c.FileName, "file"), "")
	case "video":
		add(code, AttachmentVideo, cmp.Or(c.FileName, "video.mp4"), "video/mp4")
	case "audio":
		if text = c.Recognition; text != "" {
			voice = []Attachment{{Kind: AttachmentAudio, Name: "voice.amr", MimeType: "audio/amr", Transcript: text}}
		} else {
			add(code, AttachmentAudio, "voice.amr", "audio/amr")
		}
	default:
		text = m.Text.Content
	}
	return strings.TrimSpace(text), files, voice
}

func (m dingMessage) quote() string {
	if m.Text.Replied == nil {
		return ""
	}
	var c struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(m.Text.Replied.Content, &c)
	return cutRunes(strings.TrimSpace(c.Text), 1000)
}

func (b *DingTalkBridge) receive(m dingMessage, sink Sink) {
	from := cmp.Or(m.SenderStaffID, m.SenderID)
	if from == "" || m.ChatbotUserID != "" && m.SenderID == m.ChatbotUserID {
		return
	}
	text, files, voice := m.body()
	if text == "" && len(files) == 0 {
		return
	}
	env := InboundEnvelope{
		Platform: PlatformDingTalk, AccountID: b.cfg.ClientID, ChatID: from, MessageID: m.MsgID,
		SenderID: from, SenderName: m.SenderNick, Text: text, QuoteText: m.quote(), Attachments: voice, ReceivedAt: b.now(),
		RawMeta: map[string]string{"session_webhook": m.SessionWebhook, "robot_code": m.RobotCode,
			"session_webhook_expires": idString(m.WebhookExpires)},
	}
	if m.ConversationType == "2" {
		// DingTalk hands a robot only the group messages that mention it.
		env.ChatID, env.IsGroup, env.IsMention = m.ConversationID, true, true
		env.RawMeta["chat_title"] = m.ConversationName
	}
	if m.CreateAt > 0 {
		env.ReceivedAt = time.UnixMilli(m.CreateAt)
	}
	sink.Deliver(Delivery{Envelope: env, Resolve: func(ctx context.Context, env *InboundEnvelope) {
		for _, f := range files {
			att := f.att
			data, err := b.download(ctx, f.code, b.robotCode(*env))
			if att.Data = data; err != nil {
				att.Error = err.Error()
			}
			env.Attachments = append(env.Attachments, att)
		}
	}})
}

func (b *DingTalkBridge) download(ctx context.Context, code, robot string) ([]byte, error) {
	var out struct {
		DownloadURL string `json:"downloadUrl"`
	}
	if err := b.robotCall(ctx, "messageFiles/download", map[string]string{"downloadCode": code, "robotCode": robot}, &out); err != nil {
		return nil, err
	}
	u, err := url.Parse(out.DownloadURL)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("DingTalk gave no download address")
	}
	req, err := http.NewRequest(http.MethodGet, out.DownloadURL, nil)
	if err != nil {
		return nil, errors.New("DingTalk gave an unusable download address")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	data, _, err := fetchMedia(ctx, &http.Client{Transport: b.httpClient.Transport}, req)
	return data, err
}
