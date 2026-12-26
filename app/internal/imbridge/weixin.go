package imbridge

import (
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// The WeChat iLink bot: a QR login, a long poll, sends and CDN media. Adapted
// from Alma (server-go/internal/weixin and weixinbot). MIT License, Copyright
// (c) 2025-2026 yetone. Unlike there, the cursor is saved only after the
// messages before it were handled, senders pass an allowlist, nothing a user
// wrote is logged or put on disk, and a file is sent only when the caller
// hands over its bytes.

const (
	DefaultWeixinBaseURL = "https://ilinkai.weixin.qq.com"
	weixinCDNBase        = "https://novac2c.cdn.weixin.qq.com/c2c"
	weixinAccount        = "wechat" // one login at a time

	weixinTextUnits   = 2000
	weixinStaleCode   = -14
	weixinMaxResponse = 8 << 20
	weixinQuoteKeep   = 500
)

// Item types of iLink messages.
const (
	wxText  = 1
	wxImage = 2
	wxVoice = 3
	wxFile  = 4
	wxVideo = 5
)

var (
	// ErrWeixinNotLoggedIn: scan the QR code first.
	ErrWeixinNotLoggedIn = errors.New("WeChat is not logged in: scan the QR code first")
	// ErrWeixinQRExpired: ask for a new QR code.
	ErrWeixinQRExpired = errors.New("the WeChat QR code expired")

	errWeixinSession = errors.New("the WeChat session expired; scan the QR code again (paused for an hour)")
)

// WeixinCredentials is a finished login.
type WeixinCredentials struct {
	BotToken string `json:"bot_token"`
	BaseURL  string `json:"base_url"`
	BotID    string `json:"bot_id"`
	UserID   string `json:"user_id"` // who scanned: the owner
}

// WeixinQR is a login to scan. Content is what the QR code encodes.
type WeixinQR struct {
	Content string `json:"content"`
	token   string
}

// WeixinQRStatus is how far a scan has come.
type WeixinQRStatus string

const (
	WeixinQRWait      WeixinQRStatus = "wait"
	WeixinQRConfirmed WeixinQRStatus = "confirmed"
	WeixinQRExpired   WeixinQRStatus = "expired"
)

// WeixinBridge is the WeChat channel.
type WeixinBridge struct {
	cfg        WeChatConfig
	httpClient *http.Client // no overall timeout: every call sets its own
	cdnBase    string
	debounce   time.Duration
	mediaWait  time.Duration
	backoffMin time.Duration
	backoffMax time.Duration
	stalePause time.Duration
	qrEvery    time.Duration

	mu        sync.Mutex
	creds     *WeixinCredentials
	state     *StateStore // of the running channel
	gen       int
	running   bool
	connected bool
	lastErr   string
	cancel    context.CancelFunc
	doneCh    chan struct{}
	wake      chan struct{} // a new login ends the pause
	quotes    quoteMemory
}

// NewWeixinBridge returns the channel, logged in when CredentialsPath holds a
// login.
func NewWeixinBridge(cfg WeChatConfig) *WeixinBridge {
	cfg.BaseURL = cmp.Or(strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"), DefaultWeixinBaseURL)
	cfg.CredentialsPath = strings.TrimSpace(cfg.CredentialsPath)
	b := &WeixinBridge{
		cfg: cfg, httpClient: &http.Client{}, cdnBase: weixinCDNBase,
		debounce: 1500 * time.Millisecond, mediaWait: 15 * time.Second,
		backoffMin: 2 * time.Second, backoffMax: 60 * time.Second, stalePause: time.Hour,
		qrEvery: 2 * time.Second, wake: make(chan struct{}, 1),
	}
	if raw, err := os.ReadFile(cfg.CredentialsPath); err == nil {
		var c WeixinCredentials
		if json.Unmarshal(raw, &c) == nil && c.BotToken != "" && b.trusted(c.BaseURL) {
			b.creds = &c
		}
	}
	return b
}

func (b *WeixinBridge) trusted(raw string) bool {
	return trustedHost(raw, b.cfg.BaseURL, "weixin.qq.com")
}

// LoggedIn reports whether there is a login, and whose.
func (b *WeixinBridge) LoggedIn() (ownerID string, ok bool) {
	c := b.credentials()
	if c == nil {
		return "", false
	}
	return c.UserID, true
}

func (b *WeixinBridge) credentials() *WeixinCredentials {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.creds
}

// Logout forgets the login, on disk too.
func (b *WeixinBridge) Logout() error {
	_ = b.Close()
	b.mu.Lock()
	b.creds = nil
	b.mu.Unlock()
	if b.cfg.CredentialsPath == "" {
		return nil
	}
	if err := os.Remove(b.cfg.CredentialsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// ---------- QR login ----------

// StartQRLogin asks for a QR code.
func (b *WeixinBridge) StartQRLogin(ctx context.Context) (WeixinQR, error) {
	var r struct {
		Ret     int    `json:"ret"`
		QRCode  string `json:"qrcode"`
		Content string `json:"qrcode_img_content"`
	}
	if err := b.get(ctx, "/ilink/bot/get_bot_qrcode?bot_type=3", 15*time.Second, nil, &r); err != nil {
		return WeixinQR{}, err
	}
	if r.Ret != 0 || r.QRCode == "" || r.Content == "" {
		return WeixinQR{}, fmt.Errorf("WeChat gave no QR code (ret %d)", r.Ret)
	}
	return WeixinQR{Content: r.Content, token: r.QRCode}, nil
}

// PollQRStatus waits, for up to 45 seconds, for news of a scan. A confirmed
// one is saved (mode 0600) and used from then on.
func (b *WeixinBridge) PollQRStatus(ctx context.Context, qr WeixinQR) (WeixinQRStatus, error) {
	if qr.token == "" {
		return "", errors.New("no QR login was started")
	}
	var r struct {
		Status   string `json:"status"`
		BotToken string `json:"bot_token"`
		BaseURL  string `json:"baseurl"`
		BotID    flexID `json:"ilink_bot_id"`
		UserID   flexID `json:"ilink_user_id"`
	}
	err := b.get(ctx, "/ilink/bot/get_qrcode_status?qrcode="+url.QueryEscape(qr.token), 45*time.Second,
		http.Header{"iLink-App-ClientVersion": {"1"}}, &r)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return WeixinQRWait, nil // nothing yet
	}
	if err != nil {
		return "", err
	}
	switch r.Status {
	case "expired":
		return WeixinQRExpired, nil
	case "confirmed":
	default:
		return WeixinQRWait, nil // "wait", "scaned"
	}
	c := WeixinCredentials{BotToken: r.BotToken, BaseURL: strings.TrimRight(cmp.Or(r.BaseURL, b.cfg.BaseURL), "/"),
		BotID: string(r.BotID), UserID: string(r.UserID)}
	if c.BotToken == "" {
		return "", errors.New("WeChat confirmed the login without a token")
	}
	if !b.trusted(c.BaseURL) {
		return "", errors.New("WeChat login: unexpected server address")
	}
	if b.cfg.CredentialsPath != "" {
		raw, _ := json.MarshalIndent(c, "", "  ")
		if err := writeFileAtomic(b.cfg.CredentialsPath, raw); err != nil {
			return "", fmt.Errorf("save WeChat login: %w", err)
		}
	}
	b.mu.Lock()
	b.creds, b.lastErr = &c, ""
	st := b.state
	b.mu.Unlock()
	if st != nil {
		if err := adoptWeixinLogin(st, c); err != nil {
			return "", err
		}
	}
	select {
	case b.wake <- struct{}{}:
	default:
	}
	return WeixinQRConfirmed, nil
}

// Login shows QR codes through onQR, a new one when one expires (three in
// all), until one is scanned. Whoever scans becomes the owner.
func (b *WeixinBridge) Login(ctx context.Context, onQR func(WeixinQR)) error {
	for range 3 {
		qr, err := b.StartQRLogin(ctx)
		if err != nil {
			return err
		}
		onQR(qr)
		for failures := 0; ; {
			st, err := b.PollQRStatus(ctx, qr)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				if failures++; failures >= 3 {
					return err
				}
			} else if failures = 0; st == WeixinQRConfirmed {
				return nil
			} else if st == WeixinQRExpired {
				break
			}
			if !sleepContext(ctx, b.qrEvery) {
				return ctx.Err()
			}
		}
	}
	return ErrWeixinQRExpired
}

// adoptWeixinLogin puts the store under c: another bot's cursor and owners
// are dropped, and whoever scanned is admitted.
func adoptWeixinLogin(st *StateStore, c WeixinCredentials) error {
	if st.Meta("bot_id") != c.BotID {
		if err := st.reset(); err != nil {
			return err
		}
		if err := st.SetMeta("bot_id", c.BotID); err != nil {
			return err
		}
	}
	if old := st.Meta("qr_owner"); old != c.UserID {
		if old != "" {
			if err := st.RemoveOwner(old); err != nil {
				return err
			}
		}
		if err := st.SetMeta("qr_owner", c.UserID); err != nil {
			return err
		}
	}
	if c.UserID == "" || st.IsOwner(c.UserID) {
		return nil
	}
	return st.AddOwner(c.UserID)
}

// ---------- API ----------

func weixinUIN() string {
	var x [4]byte
	_, _ = rand.Read(x[:])
	return base64.StdEncoding.EncodeToString([]byte(strconv.FormatUint(uint64(binary.LittleEndian.Uint32(x[:])), 10)))
}

func (b *WeixinBridge) get(ctx context.Context, path string, timeout time.Duration, h http.Header, dst any) error {
	req, err := http.NewRequest(http.MethodGet, b.cfg.BaseURL+path, nil)
	if err != nil {
		return stripURL(err)
	}
	for k, v := range h {
		req.Header[k] = v
	}
	return b.do(ctx, req, "login", timeout, dst)
}

func (b *WeixinBridge) post(ctx context.Context, c *WeixinCredentials, endpoint string, timeout time.Duration, body map[string]any, dst any) error {
	body["base_info"] = map[string]string{"channel_version": "0.1.0"}
	raw, err := marshalPlain(body)
	if err != nil {
		return notSent(err)
	}
	req, err := http.NewRequest(http.MethodPost, c.BaseURL+"/ilink/bot/"+endpoint, bytes.NewReader(raw))
	if err != nil {
		return notSent(stripURL(err))
	}
	req.Header.Set("Authorization", "Bearer "+c.BotToken)
	req.Header.Set("AuthorizationType", "ilink_bot_token")
	req.Header.Set("Content-Type", "application/json")
	return redactError(b.do(ctx, req, endpoint, timeout, dst), c.BotToken)
}

func (b *WeixinBridge) do(ctx context.Context, req *http.Request, op string, timeout time.Duration, dst any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req.Header["X-WECHAT-UIN"] = []string{weixinUIN()}
	resp, err := b.httpClient.Do(req.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("wechat %s: %w", op, stripURL(err))
	}
	defer resp.Body.Close()
	raw, err := readLimited(resp.Body, weixinMaxResponse)
	if err != nil {
		return fmt.Errorf("wechat %s: %w", op, err)
	}
	if resp.StatusCode/100 != 2 {
		return &apiError{Platform: "wechat", Op: op, Status: resp.StatusCode, Msg: cutRunes(string(raw), 200),
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("wechat %s: unreadable answer", op)
	}
	return nil
}

// flexID is an id that comes as a string or as a number up to uint64; it is
// kept digit for digit.
type flexID string

func (f *flexID) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		*f = ""
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		s = strings.TrimSpace(v)
	}
	if s == "0" {
		s = ""
	}
	*f = flexID(s)
	return nil
}

// wxIDs are the fields a message id may be in.
type wxIDs struct {
	SvrID     flexID `json:"svrid"`
	SvrID2    flexID `json:"svr_id"`
	ServerID  flexID `json:"server_id"`
	MsgID     flexID `json:"msg_id"`
	MsgID2    flexID `json:"msgid"`
	MessageID flexID `json:"message_id"`
	NewMsgID  flexID `json:"new_msg_id"`
	ClientID  flexID `json:"client_id"`
}

func (w wxIDs) all() []string {
	return cleanIDs([]string{string(w.MessageID), string(w.SvrID), string(w.SvrID2), string(w.ServerID),
		string(w.MsgID), string(w.MsgID2), string(w.NewMsgID), string(w.ClientID)})
}

type wxMedia struct {
	Param   string `json:"encrypt_query_param"`
	FullURL string `json:"full_url"`
	AESKey  string `json:"aes_key"`
}

type wxItem struct {
	wxIDs
	Type int `json:"type"`
	Text struct {
		Text string `json:"text"`
	} `json:"text_item"`
	Voice struct {
		Text  string  `json:"text"`
		Media wxMedia `json:"media"`
	} `json:"voice_item"`
	Image struct {
		AESKey string  `json:"aeskey"`
		Media  wxMedia `json:"media"`
	} `json:"image_item"`
	Video struct {
		Media wxMedia `json:"media"`
	} `json:"video_item"`
	File struct {
		Name  string  `json:"file_name"`
		Media wxMedia `json:"media"`
	} `json:"file_item"`
	Ref *wxRef `json:"ref_msg"`
}

type wxRef struct {
	wxIDs
	Title string  `json:"title"`
	Item  *wxItem `json:"message_item"`
}

type wxMessage struct {
	wxIDs
	From         string   `json:"from_user_id"`
	GroupID      string   `json:"group_id"`
	Type         int      `json:"message_type"`
	ContextToken string   `json:"context_token"`
	Items        []wxItem `json:"item_list"`
}

// said is the message's own words, a voice's transcript included.
func (m wxMessage) said() string {
	var parts []string
	for _, it := range m.Items {
		if t := strings.TrimSpace(cmp.Or(it.Text.Text, it.Voice.Text)); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}

// media reports the item's file, nil when it has none to fetch.
func (it *wxItem) media() (*wxMedia, Attachment) {
	var m *wxMedia
	var a Attachment
	switch it.Type {
	case wxImage:
		m, a = &it.Image.Media, Attachment{Kind: AttachmentImage, Name: "image.jpg", MimeType: "image/jpeg"}
	case wxVideo:
		m, a = &it.Video.Media, Attachment{Kind: AttachmentVideo, Name: "video.mp4", MimeType: "video/mp4"}
	case wxFile:
		name := safeFileName(it.File.Name)
		m, a = &it.File.Media, Attachment{Kind: AttachmentFile, Name: name, MimeType: mimeOf(name)}
	case wxVoice:
		if it.Voice.Text != "" {
			return nil, Attachment{} // WeChat wrote it down already
		}
		m, a = &it.Voice.Media, Attachment{Kind: AttachmentAudio, Name: "voice.silk", MimeType: "audio/silk"}
	}
	if m == nil || m.Param == "" && m.FullURL == "" {
		return nil, a
	}
	return m, a
}

func mimeOf(name string) string {
	t, _, _ := strings.Cut(mime.TypeByExtension(strings.ToLower(filepath.Ext(name))), ";")
	return cmp.Or(t, "application/octet-stream")
}

// quoteMemory remembers what recent messages said, so a quote that carries
// only an id can be restored. In memory only.
type quoteMemory struct {
	mu    sync.Mutex
	order []string
	texts map[string]string
}

func (q *quoteMemory) remember(ids []string, text string) {
	if text = cutRunes(strings.TrimSpace(text), 1000); text == "" {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.texts == nil {
		q.texts = map[string]string{}
	}
	for _, id := range ids {
		if _, ok := q.texts[id]; !ok {
			q.order = append(q.order, id)
		}
		q.texts[id] = text
	}
	for len(q.order) > weixinQuoteKeep {
		delete(q.texts, q.order[0])
		q.order = q.order[1:]
	}
}

func (q *quoteMemory) lookup(ids []string) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, id := range ids {
		if t := q.texts[id]; t != "" {
			return t
		}
	}
	return ""
}

func (b *WeixinBridge) quoteOf(ref *wxRef) string {
	if ref == nil {
		return ""
	}
	ids, body := ref.all(), ""
	if ref.Item != nil {
		ids = append(ids, ref.Item.all()...)
		body = strings.TrimSpace(cmp.Or(ref.Item.Text.Text, ref.Item.Voice.Text))
	}
	body = cutRunes(cmp.Or(body, b.quotes.lookup(ids)), 1000)
	title := strings.TrimSpace(ref.Title)
	switch {
	case title != "" && body != "" && title != body:
		return title + "\n" + body
	case title != "" || body != "":
		return cmp.Or(body, title)
	case ref.Item != nil && ref.Item.Type != wxText && ref.Item.Type != 0:
		return "" // a file: it is attached instead
	}
	return "[a message whose text is not available / 无法还原被引用的消息]"
}

// ---------- Receiving ----------

// Platform implements Channel.
func (b *WeixinBridge) Platform() string { return PlatformWeChat }

// Account implements Channel.
func (b *WeixinBridge) Account() string { return weixinAccount }

// ChannelStatus implements Channel.
func (b *WeixinBridge) ChannelStatus() ChannelStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := ChannelStatus{Platform: PlatformWeChat, Running: b.running, Connected: b.running && b.connected, LastError: b.lastErr}
	if b.creds != nil {
		s.Account = b.creds.BotID
	}
	return s
}

func (b *WeixinBridge) setConn(ok bool, err error) {
	b.mu.Lock()
	b.connected, b.lastErr = ok, ""
	if err != nil {
		b.lastErr = err.Error()
	}
	b.mu.Unlock()
}

// StartChannel implements Channel.
func (b *WeixinBridge) StartChannel(ctx context.Context, sink Sink) error {
	c := b.credentials()
	if c == nil {
		return ErrWeixinNotLoggedIn
	}
	st := sink.State(PlatformWeChat, weixinAccount)
	if err := adoptWeixinLogin(st, *c); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	b.gen++
	gen := b.gen
	b.running, b.connected, b.lastErr = true, false, ""
	b.cancel, b.doneCh, b.state = cancel, done, st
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
		b.pollLoop(ctx, st, sink)
	}()
	return nil
}

// Close implements Channel.
func (b *WeixinBridge) Close() error {
	b.mu.Lock()
	cancel, done := b.cancel, b.doneCh
	b.running, b.connected = false, false
	b.cancel, b.doneCh, b.state = nil, nil, nil
	b.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	return nil
}

func (b *WeixinBridge) pollLoop(ctx context.Context, st *StateStore, sink Sink) {
	// buf is where the next poll goes on. The saved one follows only once
	// every message before it was handled: after a crash the rest comes again.
	buf := st.Cursor("updates")
	newCommits := func() *orderedCommitter {
		return &orderedCommitter{commit: func(v string) {
			if err := st.SetCursor("updates", v); err != nil {
				b.setConn(true, fmt.Errorf("save WeChat cursor: %w", err))
			}
		}}
	}
	commits, bot := newCommits(), st.Meta("bot_id")
	m := &weixinMerger{b: b, ctx: ctx, sink: sink, open: map[string]*weixinPending{}, taken: map[string]bool{}}
	failures := 0
	for ctx.Err() == nil {
		c := b.credentials()
		if c == nil {
			return
		}
		if c.BotID != bot { // somebody logged in with another bot
			commits.Retire()
			commits, bot, buf = newCommits(), c.BotID, ""
			if err := st.SetCursor("updates", ""); err != nil {
				b.setConn(false, err)
			}
		}
		started := time.Now()
		var r struct {
			Ret     int         `json:"ret"`
			ErrCode int         `json:"errcode"`
			ErrMsg  string      `json:"errmsg"`
			Buf     string      `json:"get_updates_buf"`
			Msgs    []wxMessage `json:"msgs"`
		}
		err := b.post(ctx, c, "getupdates", 60*time.Second, map[string]any{"get_updates_buf": buf}, &r)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			b.setConn(true, nil) // a quiet long poll
			continue
		}
		if r.Ret == weixinStaleCode || r.ErrCode == weixinStaleCode {
			b.setConn(false, errWeixinSession)
			b.pause(ctx, c)
			continue
		}
		if err == nil && (r.Ret != 0 || r.ErrCode != 0) {
			err = fmt.Errorf("wechat getupdates refused: ret=%d errcode=%d %s", r.Ret, r.ErrCode, cutRunes(r.ErrMsg, 200))
		}
		if err != nil {
			failures++
			b.setConn(false, err)
			sleepContext(ctx, expBackoff(failures, b.backoffMin, b.backoffMax))
			continue
		}
		failures = 0
		b.setConn(true, nil)
		for _, msg := range r.Msgs {
			m.add(msg, st, commits.Begin(""))
		}
		if r.Buf != "" && r.Buf != buf {
			buf = r.Buf
			commits.Begin(buf)(true)
		}
		if len(r.Msgs) == 0 && time.Since(started) < time.Second {
			sleepContext(ctx, time.Second) // the server does not hold the poll
		}
	}
}

// pause waits out an expired session, or until somebody scans again.
func (b *WeixinBridge) pause(ctx context.Context, was *WeixinCredentials) {
	t := time.NewTimer(b.stalePause)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			return
		case <-b.wake:
			if c := b.credentials(); c == nil || c.BotToken != was.BotToken {
				return
			}
		}
	}
}

// weixinMerger joins what a user sends in one go: WeChat sends a picture and
// its text as two messages.
type weixinMerger struct {
	b    *WeixinBridge
	ctx  context.Context
	sink Sink

	mu    sync.Mutex
	open  map[string]*weixinPending
	taken map[string]bool // waiting here, not yet with the pipeline
}

type weixinPending struct {
	msgs     []wxMessage
	ids      []string
	dones    []func(bool)
	timer    *time.Timer
	hasText  bool
	hasMedia bool
}

func (m *weixinMerger) add(msg wxMessage, st *StateStore, done func(bool)) {
	ids := msg.all()
	if msg.Type != 1 || msg.From == "" || len(msg.Items) == 0 || msg.GroupID != "" {
		done(true) // our own, or nothing in it
		return
	}
	id := ""
	if len(ids) > 0 {
		id = msg.From + ":" + ids[0]
	}
	text := msg.said()
	env := InboundEnvelope{Platform: PlatformWeChat, AccountID: weixinAccount, ChatID: msg.From, SenderID: msg.From, Text: text}
	if !m.sink.Allowed(env) {
		m.sink.Deliver(Delivery{Envelope: env, Done: done}) // refused there, and listed
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if id != "" && (m.taken[id] || st.Seen(id)) {
		done(true)
		return
	}
	for _, it := range msg.Items {
		ids = append(ids, it.all()...)
	}
	m.b.quotes.remember(ids, text)
	if t := msg.ContextToken; t != "" && st.Meta("ctx:"+msg.From) != t {
		_ = st.SetMeta("ctx:"+msg.From, t)
	}
	p := m.open[msg.From]
	if p == nil || !p.timer.Stop() {
		p = &weixinPending{}
		m.open[msg.From] = p
	}
	p.msgs = append(p.msgs, msg)
	p.dones = append(p.dones, done)
	if id != "" {
		p.ids = append(p.ids, id)
		m.taken[id] = true
	}
	p.hasText = p.hasText || text != ""
	for i := range msg.Items {
		if f, _ := msg.Items[i].media(); f != nil {
			p.hasMedia = true
		}
	}
	wait := m.b.debounce
	switch {
	case p.hasMedia && p.hasText:
		wait = 0
	case p.hasMedia:
		wait = m.b.mediaWait // the question about a picture takes a while to type
	}
	p.timer = time.AfterFunc(wait, func() { m.flush(msg.From, p) })
}

func (m *weixinMerger) flush(user string, p *weixinPending) {
	m.mu.Lock()
	if m.open[user] == p {
		delete(m.open, user)
	}
	m.mu.Unlock()
	if m.ctx.Err() != nil {
		return // not confirmed, so it comes again
	}
	env := InboundEnvelope{Platform: PlatformWeChat, AccountID: weixinAccount, ChatID: user, SenderID: user}
	if len(p.ids) > 0 {
		env.MessageID = p.ids[len(p.ids)-1]
	}
	var texts, quotes []string
	var files []*wxItem
	for i := range p.msgs {
		msg := &p.msgs[i]
		if t := msg.said(); t != "" {
			texts = append(texts, t)
		}
		for j := range msg.Items {
			it := &msg.Items[j]
			if it.Type == wxVoice && it.Voice.Text != "" {
				env.Attachments = append(env.Attachments, Attachment{Kind: AttachmentAudio, Name: "voice.silk",
					MimeType: "audio/silk", Transcript: it.Voice.Text})
			}
			if f, _ := it.media(); f != nil {
				files = append(files, it)
			}
			if it.Ref != nil {
				if q := m.b.quoteOf(it.Ref); q != "" {
					quotes = append(quotes, q)
				}
				if it.Ref.Item != nil {
					if f, _ := it.Ref.Item.media(); f != nil {
						files = append(files, it.Ref.Item)
					}
				}
			}
		}
	}
	env.Text, env.QuoteText = strings.Join(texts, "\n"), strings.Join(quotes, "\n")
	m.sink.Deliver(Delivery{Envelope: env, IDs: p.ids,
		Resolve: func(ctx context.Context, env *InboundEnvelope) {
			for _, it := range files {
				env.Attachments = append(env.Attachments, m.b.download(ctx, it))
			}
		},
		Done: func(handled bool) {
			m.mu.Lock()
			for _, id := range p.ids {
				delete(m.taken, id)
			}
			m.mu.Unlock()
			for _, d := range p.dones {
				d(handled)
			}
		}})
}

func (b *WeixinBridge) download(ctx context.Context, it *wxItem) Attachment {
	media, att := it.media()
	data, err := func() ([]byte, error) {
		addr := media.FullURL
		if addr == "" {
			addr = b.cdnBase + "/download?encrypted_query_param=" + url.QueryEscape(media.Param)
		}
		if !trustedHost(addr, b.cdnBase, "weixin.qq.com") {
			return nil, errors.New("unexpected media address")
		}
		req, err := http.NewRequest(http.MethodGet, addr, nil)
		if err != nil {
			return nil, errors.New("unusable media address")
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		data, _, err := fetchMedia(ctx, b.httpClient, req)
		if err != nil {
			return nil, err
		}
		key := media.AESKey
		if it.Type == wxImage && it.Image.AESKey != "" {
			key = it.Image.AESKey
		}
		if key == "" {
			return data, nil
		}
		k, err := parseWeixinAESKey(key)
		if err != nil {
			return nil, err
		}
		return decryptAESECB(data, k)
	}()
	att.Data = data
	if err != nil {
		att.Error = err.Error()
	}
	return att
}

// ---------- Sending ----------

// SendReply implements Channel. WeChat shows no Markdown: it is taken out,
// and long replies are split.
func (b *WeixinBridge) SendReply(ctx context.Context, env InboundEnvelope, text string) SendResult {
	return b.SendText(ctx, env.ChatID, text)
}

// SendText writes to a user.
func (b *WeixinBridge) SendText(ctx context.Context, userID, text string) SendResult {
	plain := markdownToPlain(text)
	if plain == "" {
		return failedResult(notSent(errors.New("the message is empty")))
	}
	return sendParts(splitMarkdown(plain, weixinTextUnits, utf16Width), func(_ int, part string) (string, error) {
		return b.sendItem(ctx, userID, map[string]any{"type": wxText, "text_item": map[string]string{"text": part}}, part)
	})
}

func (b *WeixinBridge) contextToken(user string) string {
	b.mu.Lock()
	st := b.state
	b.mu.Unlock()
	if st == nil {
		return ""
	}
	return st.Meta("ctx:" + user)
}

func (b *WeixinBridge) sendItem(ctx context.Context, user string, item map[string]any, text string) (string, error) {
	c := b.credentials()
	if c == nil {
		return "", notSent(ErrWeixinNotLoggedIn)
	}
	token := b.contextToken(user)
	for {
		clientID := uuid.NewString()
		var r struct {
			wxIDs
			Ret     int    `json:"ret"`
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
			Msg     wxIDs  `json:"msg"`
		}
		err := b.post(ctx, c, "sendmessage", 30*time.Second, map[string]any{"msg": map[string]any{
			"to_user_id": user, "from_user_id": "", "client_id": clientID, "message_type": 2, "message_state": 2,
			"context_token": token, "item_list": []any{item},
		}}, &r)
		if err != nil {
			return "", err
		}
		if r.Ret == 0 && r.ErrCode == 0 {
			b.quotes.remember(append(append([]string{clientID}, r.all()...), r.Msg.all()...), text)
			return clientID, nil
		}
		stale := r.Ret == -2 || r.Ret == weixinStaleCode || r.ErrCode == weixinStaleCode
		if stale && token != "" {
			// Refused because the token of the user's last message ran out.
			// WeChat takes a message without one, so once more like that.
			token = ""
			continue
		}
		msg := fmt.Sprintf("ret=%d errcode=%d %s", r.Ret, r.ErrCode, cutRunes(r.ErrMsg, 200))
		if stale {
			msg += " (WeChat needs a new message from this user before the bot can write to them / 请先给机器人发一条消息)"
		}
		return "", &apiError{Platform: "wechat", Op: "sendmessage", Status: http.StatusBadRequest, Msg: msg}
	}
}

// SendMedia uploads att's bytes, encrypted, and sends them. It takes nothing
// from LocalPath: reading a file is the caller's decision.
func (b *WeixinBridge) SendMedia(ctx context.Context, userID string, att Attachment) SendResult {
	item, err := b.upload(ctx, userID, att)
	if err != nil {
		return failedResult(notSent(err)) // no message was sent yet
	}
	return resultOf(b.sendItem(ctx, userID, item, ""))
}

func (b *WeixinBridge) upload(ctx context.Context, user string, att Attachment) (map[string]any, error) {
	c := b.credentials()
	switch {
	case c == nil:
		return nil, ErrWeixinNotLoggedIn
	case len(att.Data) == 0:
		return nil, errors.New("the attachment has no content")
	case len(att.Data) > maxMediaBytes:
		return nil, errTooLarge
	}
	kind := 3
	switch att.Kind {
	case AttachmentImage:
		kind = 1
	case AttachmentVideo:
		kind = 2
	}
	var fk, key [16]byte
	_, _ = rand.Read(fk[:])
	_, _ = rand.Read(key[:])
	filekey, hexKey := hex.EncodeToString(fk[:]), hex.EncodeToString(key[:])
	ct, err := encryptAESECB(att.Data, key[:])
	if err != nil {
		return nil, err
	}
	sum := md5.Sum(att.Data)
	var r struct {
		Ret     int    `json:"ret"`
		ErrCode int    `json:"errcode"`
		FullURL string `json:"upload_full_url"`
		Param   string `json:"upload_param"`
	}
	if err := b.post(ctx, c, "getuploadurl", 30*time.Second, map[string]any{
		"filekey": filekey, "media_type": kind, "to_user_id": user, "rawsize": len(att.Data),
		"rawfilemd5": hex.EncodeToString(sum[:]), "filesize": len(ct), "no_need_thumb": true, "aeskey": hexKey,
	}, &r); err != nil {
		return nil, err
	}
	addr := strings.TrimSpace(r.FullURL)
	if addr == "" {
		if r.Param == "" {
			return nil, fmt.Errorf("WeChat gave no upload address (ret %d, errcode %d)", r.Ret, r.ErrCode)
		}
		addr = b.cdnBase + "/upload?encrypted_query_param=" + url.QueryEscape(r.Param) + "&filekey=" + filekey
	}
	if !trustedHost(addr, b.cdnBase, "weixin.qq.com") {
		return nil, errors.New("WeChat upload: unexpected server address")
	}
	param, err := b.putCDN(ctx, addr, ct)
	if err != nil {
		return nil, err
	}
	media := map[string]any{"encrypt_query_param": param, "aes_key": base64.StdEncoding.EncodeToString([]byte(hexKey)), "encrypt_type": 1}
	switch kind {
	case 1:
		return map[string]any{"type": wxImage, "image_item": map[string]any{"media": media, "mid_size": len(ct)}}, nil
	case 2:
		return map[string]any{"type": wxVideo, "video_item": map[string]any{"media": media, "video_size": len(ct)}}, nil
	}
	return map[string]any{"type": wxFile, "file_item": map[string]any{"media": media, "file_name": safeFileName(att.Name),
		"len": strconv.Itoa(len(att.Data))}}, nil
}

func (b *WeixinBridge) putCDN(ctx context.Context, addr string, ct []byte) (param string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for attempt := 1; attempt <= 3; attempt++ {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, addr, bytes.NewReader(ct))
		if rerr != nil {
			return "", errors.New("WeChat upload: unusable address")
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, derr := b.httpClient.Do(req)
		if derr != nil {
			err = fmt.Errorf("WeChat upload: %w", stripURL(derr))
		} else {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				if param = resp.Header.Get("X-Encrypted-Param"); param != "" {
					return param, nil
				}
				return "", errors.New("WeChat upload: the answer names no file")
			}
			err = fmt.Errorf("WeChat upload: HTTP %d %s", resp.StatusCode, cutRunes(resp.Header.Get("X-Error-Message"), 200))
			if resp.StatusCode/100 == 4 {
				return "", err
			}
		}
		if !sleepContext(ctx, time.Duration(attempt)*300*time.Millisecond) {
			break
		}
	}
	return "", err
}

// BeginWorking implements WorkingChannel with the typing indicator.
func (b *WeixinBridge) BeginWorking(ctx context.Context, env InboundEnvelope) func() {
	return repeatUntilStopped(ctx, 10*time.Second, 10*time.Minute, func(ctx context.Context) {
		c, token := b.credentials(), b.contextToken(env.ChatID)
		if c == nil || token == "" {
			return
		}
		var r struct {
			Ticket string `json:"typing_ticket"`
		}
		if err := b.post(ctx, c, "getconfig", 10*time.Second, map[string]any{"ilink_user_id": env.ChatID, "context_token": token}, &r); err != nil || r.Ticket == "" {
			return
		}
		var ignored struct{}
		_ = b.post(ctx, c, "sendtyping", 10*time.Second, map[string]any{"ilink_user_id": env.ChatID, "typing_ticket": r.Ticket, "status": 1}, &ignored)
	})
}

var (
	reHTMLLink = regexp.MustCompile(`<a href="([^"]*)">(.*?)</a>`)
	reHTMLTag  = regexp.MustCompile(`<[^<>]*>`)
	reBlank3   = regexp.MustCompile(`\n{3,}`)
)

// markdownToPlain takes the Markdown out of text. Code keeps every character.
func markdownToPlain(md string) string {
	var out []string
	fence := ""
	for _, l := range strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n") {
		if m := fenceLineRE.FindStringSubmatch(l); m != nil {
			if fence == "" {
				fence = m[1]
				continue
			}
			if m[1][0] == fence[0] && len(m[1]) >= len(fence) && strings.TrimSpace(m[2]) == "" {
				fence = ""
				continue
			}
		}
		if fence != "" {
			out = append(out, l)
			continue
		}
		if m := reHeading.FindStringSubmatch(l); m != nil {
			l = m[1]
		}
		indent := ""
		if m := reBullet.FindStringSubmatch(l); m != nil {
			indent, l = m[1]+"• ", m[2]
		}
		t, _ := inlineHTML(strings.ReplaceAll(l, "![", "["), 0)
		t = reHTMLLink.ReplaceAllString(t, "$2 ($1)")
		out = append(out, indent+html.UnescapeString(reHTMLTag.ReplaceAllString(t, "")))
	}
	return strings.TrimSpace(reBlank3.ReplaceAllString(strings.Join(out, "\n"), "\n\n"))
}
