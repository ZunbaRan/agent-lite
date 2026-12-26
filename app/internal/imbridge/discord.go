package imbridge

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// The Discord bot: Gateway v10 and REST. The close-code table, heartbeat and
// resume rules follow Alma (server-go/internal/discord/gateway.go, rest.go).
// MIT License, Copyright (c) 2025-2026 yetone.

const (
	DefaultDiscordAPIBase    = "https://discord.com/api/v10"
	DefaultDiscordGatewayURL = "wss://gateway.discord.gg"

	// GUILDS | GUILD_MESSAGES | GUILD_MESSAGE_REACTIONS | DIRECT_MESSAGES |
	// MESSAGE_CONTENT
	discordIntents = 1 | 1<<9 | 1<<10 | 1<<12 | 1<<15

	discordPartUnits = 2000 - 4 // less the draft mark

	// discordKeepSession closes a connection without ending its session, so
	// it can be resumed. (1000 and 1001 would end it.)
	discordKeepSession = 4200
)

const (
	dcDispatch       = 0
	dcHeartbeat      = 1
	dcIdentify       = 2
	dcResume         = 6
	dcReconnect      = 7
	dcInvalidSession = 9
	dcHello          = 10
	dcHeartbeatAck   = 11
)

// DiscordBridge is the Discord channel.
type DiscordBridge struct {
	cfg        DiscordConfig
	httpClient *http.Client
	now        func() time.Time
	backoffMin time.Duration
	backoffMax time.Duration
	draftEvery time.Duration
	jitter     func() float64
	cdnBase    string
	run        runner
	limits     discordLimits

	track atomic.Pointer[discordTrack] // of the current session

	mu      sync.Mutex
	self    string
	selfTag string
	parents map[string]string // channel → parent ("" when it is no thread)
}

// NewDiscordBridge returns the channel, not yet connected.
func NewDiscordBridge(cfg DiscordConfig) *DiscordBridge {
	cfg.BotToken = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(cfg.BotToken), "Bot "))
	cfg.APIBase = cmp.Or(strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/"), DefaultDiscordAPIBase)
	cfg.GatewayURL = cmp.Or(strings.TrimRight(strings.TrimSpace(cfg.GatewayURL), "/"), DefaultDiscordGatewayURL)
	return &DiscordBridge{cfg: cfg, httpClient: &http.Client{Timeout: 20 * time.Second}, now: time.Now,
		backoffMin: 5 * time.Second, backoffMax: 60 * time.Second, draftEvery: 1500 * time.Millisecond,
		jitter: rand.Float64, cdnBase: "https://media.discordapp.net", parents: map[string]string{}}
}

// Platform implements Channel.
func (b *DiscordBridge) Platform() string { return PlatformDiscord }

// Account implements Channel. A bot token's first part is the bot's id,
// which is public.
func (b *DiscordBridge) Account() string {
	id, _, _ := strings.Cut(b.cfg.BotToken, ".")
	return id
}

// ChannelStatus implements Channel.
func (b *DiscordBridge) ChannelStatus() ChannelStatus {
	b.mu.Lock()
	tag := b.selfTag
	b.mu.Unlock()
	return b.run.status(PlatformDiscord, tag)
}

// TestConnection checks the token and returns the bot's name.
func (b *DiscordBridge) TestConnection(ctx context.Context) (string, error) {
	var me discordUser
	if err := b.rest(ctx, http.MethodGet, "/users/@me", nil, &me); err != nil {
		return "", err
	}
	return me.Username, nil
}

// StartChannel implements Channel.
func (b *DiscordBridge) StartChannel(ctx context.Context, sink Sink) error {
	if b.cfg.BotToken == "" {
		return errors.New("a Discord bot token is required")
	}
	st := sink.State(PlatformDiscord, b.Account())
	b.run.start(ctx, func(ctx context.Context) { b.loop(ctx, sink, st) })
	return nil
}

// Close implements Channel.
func (b *DiscordBridge) Close() error {
	b.run.stop()
	return nil
}

// ---------- Gateway ----------

// discordSession is what a resume needs.
type discordSession struct {
	id        string
	resumeURL string
	seq       int64 // last received
}

// discordTrack follows how far a session's events were handled, which is
// where a restarted app resumes. It lives as long as the session, over
// several connections.
type discordTrack struct {
	commits   orderedCommitter
	committed atomic.Int64
}

func newDiscordTrack(seq int64) *discordTrack {
	t := &discordTrack{}
	t.committed.Store(seq)
	t.commits.commit = func(v string) {
		n, _ := strconv.ParseInt(v, 10, 64)
		t.committed.Store(n)
	}
	return t
}

// saveSeq writes t's position, unless another session has begun.
func (b *DiscordBridge) saveSeq(st *StateStore, t *discordTrack) {
	if b.track.Load() == t {
		_ = st.SetCursor("seq", strconv.FormatInt(t.committed.Load(), 10))
	}
}

type discordPayload struct {
	Op int             `json:"op"`
	T  string          `json:"t"`
	S  *int64          `json:"s"`
	D  json.RawMessage `json:"d"`
}

// errDiscordFatal stops the bot: reconnecting would fail the same way.
type errDiscordFatal struct{ msg string }

func (e errDiscordFatal) Error() string { return e.msg }

// discordClose sorts a close code: whether the session may be resumed, and
// what is wrong when nothing but a change of settings helps.
func discordClose(code int) (resume bool, fatal string) {
	switch code {
	case 4004:
		return false, "Discord rejected the bot token"
	case 4010, 4011:
		return false, "Discord refused the shard setup (this bot is in too many servers)"
	case 4012:
		return false, "Discord no longer supports this gateway version"
	case 4013, 4014:
		return false, "Discord refused the intents: turn on Message Content Intent in the developer portal, under Bot"
	case 1000, 1001, 4003, 4005, 4007, 4008:
		return false, ""
	}
	return true, "" // 4000, 4001, 4002, 4009, a lost line, anything unknown
}

func (b *DiscordBridge) loop(ctx context.Context, sink Sink, st *StateStore) {
	sess := discordSession{id: st.Meta("session_id"), resumeURL: st.Meta("resume_url")}
	sess.seq, _ = strconv.ParseInt(st.Cursor("seq"), 10, 64)
	b.track.Store(newDiscordTrack(sess.seq))
	failures := 0
	for {
		up, err := b.session(ctx, sink, st, &sess)
		if ctx.Err() != nil {
			return
		}
		var fatal errDiscordFatal
		var closed *wsCloseError
		if errors.As(err, &closed) {
			resume, msg := discordClose(closed.Code)
			if msg != "" {
				fatal.msg = msg
			}
			if !resume {
				sess = discordSession{}
			}
		}
		if sess.id == "" {
			_ = st.SetMeta("session_id", "")
		}
		if fatal.msg != "" {
			b.run.set(false, fatal)
			return
		}
		b.run.set(false, err)
		wait := time.Second // a resume should lose no time
		if failures++; up {
			failures = 0
		}
		if sess.id == "" || failures > 0 {
			wait = expBackoff(max(failures, 1), b.backoffMin, b.backoffMax)
		}
		if !sleepContext(ctx, min(wait, b.backoffMax)) {
			return
		}
	}
}

// session is one connection; up says the bot got ready on it.
func (b *DiscordBridge) session(ctx context.Context, sink Sink, st *StateStore, sess *discordSession) (up bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	addr := b.cfg.GatewayURL
	if sess.id != "" && trustedHost(strings.Replace(sess.resumeURL, "ws", "http", 1),
		strings.Replace(b.cfg.GatewayURL, "ws", "http", 1), "discord.gg") {
		addr = strings.TrimRight(sess.resumeURL, "/")
	}
	// The dial's context outlives ours by a moment, for the goodbye.
	dialCtx, drop := context.WithCancel(context.WithoutCancel(ctx))
	defer drop()
	stopDial := context.AfterFunc(ctx, func() { time.AfterFunc(2*time.Second, drop) })
	defer stopDial()
	conn, err := wsDial(dialCtx, wsTransport(), addr+"/?v=10&encoding=json", nil)
	if err != nil {
		return false, fmt.Errorf("Discord gateway: %w", err)
	}
	defer conn.Close(discordKeepSession)
	defer context.AfterFunc(ctx, func() { conn.Close(discordKeepSession) })()

	// seq to resume from here; the saved one follows handled messages only.
	var seq atomic.Int64
	seq.Store(sess.seq)
	defer func() {
		if sess.id != "" {
			sess.seq = seq.Load()
		}
	}()
	defer func() { b.saveSeq(st, b.track.Load()) }()

	send := func(op int, d any) error {
		raw, err := json.Marshal(map[string]any{"op": op, "d": d})
		if err != nil {
			return err
		}
		return conn.Write(wsText, raw)
	}
	beat := func() error {
		if n := seq.Load(); n > 0 {
			return send(dcHeartbeat, n)
		}
		return send(dcHeartbeat, nil)
	}
	var acked, zombie atomic.Bool
	acked.Store(true)

	conn.idle = time.Minute // for the hello
	hello := false
	for {
		_, raw, err := conn.Read()
		if zombie.Load() {
			return up, errors.New("Discord gateway stopped answering")
		}
		if err != nil {
			return up, fmt.Errorf("Discord gateway: %w", err)
		}
		var p discordPayload
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		switch p.Op {
		case dcHello:
			var d struct {
				Interval int64 `json:"heartbeat_interval"`
			}
			if json.Unmarshal(p.D, &d) != nil || d.Interval <= 0 || hello {
				continue
			}
			hello = true
			every := time.Duration(d.Interval) * time.Millisecond
			conn.idle = 2*every + 10*time.Second
			if sess.id != "" {
				err = send(dcResume, map[string]any{"token": b.cfg.BotToken, "session_id": sess.id, "seq": sess.seq})
			} else {
				seq.Store(0)
				err = send(dcIdentify, map[string]any{"token": b.cfg.BotToken, "intents": discordIntents,
					"properties": map[string]string{"os": "desktop", "browser": "agent-lite", "device": "agent-lite"}})
			}
			if err != nil {
				return up, fmt.Errorf("Discord gateway: %w", err)
			}
			go func() {
				wait := time.Duration(float64(every) * b.jitter())
				for sleepContext(ctx, wait) {
					if !acked.Swap(false) {
						zombie.Store(true)
						conn.Close(discordKeepSession)
						return
					}
					if beat() != nil {
						return
					}
					wait = every
				}
			}()
		case dcHeartbeat:
			_ = beat()
		case dcHeartbeatAck:
			acked.Store(true)
		case dcReconnect:
			return true, errors.New("Discord asked to reconnect")
		case dcInvalidSession:
			if string(bytes.TrimSpace(p.D)) != "true" {
				*sess = discordSession{}
			}
			return false, errors.New("Discord ended the session")
		case dcDispatch:
			if p.T == "READY" {
				b.track.Store(newDiscordTrack(0))
			}
			track := b.track.Load()
			done := func(bool) {}
			if p.S != nil {
				seq.Store(*p.S)
				done = track.commits.Begin(strconv.FormatInt(*p.S, 10))
			}
			switch p.T {
			case "READY":
				var d struct {
					User      discordUser `json:"user"`
					SessionID string      `json:"session_id"`
					ResumeURL string      `json:"resume_gateway_url"`
				}
				_ = json.Unmarshal(p.D, &d)
				sess.id, sess.resumeURL = d.SessionID, d.ResumeURL
				b.mu.Lock()
				b.self, b.selfTag = d.User.ID, d.User.Username
				b.mu.Unlock()
				_ = st.SetMeta("resume_url", d.ResumeURL)
				_ = st.SetMeta("session_id", d.SessionID)
				_ = st.SetMeta("self", d.User.ID)
				up = true
				b.run.set(true, nil)
			case "RESUMED":
				b.mu.Lock()
				b.self = cmp.Or(b.self, st.Meta("self"))
				b.mu.Unlock()
				up = true
				b.run.set(true, nil)
			case "MESSAGE_CREATE":
				if b.self == "" { // replayed before RESUMED, after a restart
					b.mu.Lock()
					b.self = st.Meta("self")
					b.mu.Unlock()
				}
				var m discordMessage
				if json.Unmarshal(p.D, &m) == nil {
					b.receive(ctx, m, sink, func(handled bool) {
						done(handled)
						if handled {
							b.saveSeq(st, track)
						}
					})
					continue // receive confirms it
				}
			case "INTERACTION_CREATE":
				var i discordInteraction
				if json.Unmarshal(p.D, &i) == nil {
					go b.interaction(ctx, i, sink)
				}
			case "GUILD_CREATE", "THREAD_LIST_SYNC":
				var g struct {
					Threads []discordChannel `json:"threads"`
				}
				_ = json.Unmarshal(p.D, &g)
				for _, c := range g.Threads {
					b.noteChannel(c)
				}
			case "THREAD_CREATE":
				var c discordChannel
				_ = json.Unmarshal(p.D, &c)
				b.noteChannel(c)
			}
			done(true)
		}
	}
}

// ---------- Messages ----------

type discordUser struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	GlobalName string `json:"global_name"`
	Bot        bool   `json:"bot"`
}

type discordChannel struct {
	ID       string `json:"id"`
	Type     int    `json:"type"`
	ParentID string `json:"parent_id"`
}

type discordAttachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	URL         string `json:"url"`
}

type discordMessage struct {
	ID          string              `json:"id"`
	Type        int                 `json:"type"`
	ChannelID   string              `json:"channel_id"`
	GuildID     string              `json:"guild_id"`
	WebhookID   string              `json:"webhook_id"`
	Author      discordUser         `json:"author"`
	Content     string              `json:"content"`
	Timestamp   time.Time           `json:"timestamp"`
	Mentions    []discordUser       `json:"mentions"`
	Attachments []discordAttachment `json:"attachments"`
	Stickers    []struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Format int    `json:"format_type"`
	} `json:"sticker_items"`
	Referenced *discordMessage `json:"referenced_message"`
	Snapshots  []struct {
		Message *discordMessage `json:"message"`
	} `json:"message_snapshots"` // forwarded messages
}

// text is what m says, its mentions readable and the bot's own taken out.
func (m *discordMessage) text(self string) string {
	s := m.Content
	for _, u := range m.Mentions {
		name := "@" + cmp.Or(u.GlobalName, u.Username)
		if u.ID == self {
			name = ""
		}
		s = strings.NewReplacer("<@"+u.ID+">", name, "<@!"+u.ID+">", name).Replace(s)
	}
	for _, f := range m.Snapshots {
		if f.Message != nil && f.Message.Content != "" {
			s += "\n[forwarded]\n" + f.Message.Content
		}
	}
	return strings.TrimSpace(s)
}

type discordFile struct {
	url  string
	size int64
	att  Attachment
}

func (b *DiscordBridge) files(m *discordMessage) []discordFile {
	var out []discordFile
	for _, a := range m.Attachments {
		mime, _, _ := strings.Cut(a.ContentType, ";")
		kind := AttachmentFile
		for _, k := range []AttachmentKind{AttachmentImage, AttachmentAudio, AttachmentVideo} {
			if strings.HasPrefix(mime, string(k)+"/") {
				kind = k
			}
		}
		name := safeFileName(a.Filename)
		out = append(out, discordFile{a.URL, a.Size, Attachment{Kind: kind, Name: name, MimeType: cmp.Or(mime, mimeOf(name))}})
	}
	for _, s := range m.Stickers {
		ext, mime := ".png", "image/png"
		switch s.Format {
		case 3:
			ext, mime = ".json", "application/json"
		case 4:
			ext, mime = ".gif", "image/gif"
		}
		out = append(out, discordFile{b.cdnBase + "/stickers/" + url.PathEscape(s.ID) + ext, 0,
			Attachment{Kind: AttachmentSticker, Name: safeFileName(s.Name + ext), MimeType: mime}})
	}
	for _, f := range m.Snapshots {
		if f.Message != nil {
			out = append(out, b.files(f.Message)...)
		}
	}
	return out
}

func (b *DiscordBridge) noteChannel(c discordChannel) {
	if c.ID == "" {
		return
	}
	parent := ""
	if c.Type >= 10 && c.Type <= 12 { // the kinds of threads
		parent = c.ParentID
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.parents) > 5000 {
		clear(b.parents)
	}
	b.parents[c.ID] = parent
}

// place says which channel, and which thread in it, id is.
func (b *DiscordBridge) place(ctx context.Context, id string) (chat, thread string) {
	b.mu.Lock()
	parent, known := b.parents[id]
	b.mu.Unlock()
	if !known {
		var c discordChannel
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := b.rest(ctx, http.MethodGet, "/channels/"+url.PathEscape(id), nil, &c); err == nil {
			b.noteChannel(c)
			b.mu.Lock()
			parent = b.parents[id]
			b.mu.Unlock()
		}
	}
	if parent != "" {
		return parent, id
	}
	return id, ""
}

func (b *DiscordBridge) receive(ctx context.Context, m discordMessage, sink Sink, done func(bool)) {
	b.mu.Lock()
	self := b.self
	b.mu.Unlock()
	// 0 is a message, 19 a reply; the rest is Discord talking (joins, pins).
	if m.Author.ID == "" || m.Author.Bot || m.WebhookID != "" || m.Author.ID == self || m.Type != 0 && m.Type != 19 {
		done(true)
		return
	}
	env := InboundEnvelope{
		Platform: PlatformDiscord, AccountID: b.Account(), ChatID: m.ChannelID, MessageID: m.ID,
		SenderID: m.Author.ID, SenderName: cmp.Or(m.Author.GlobalName, m.Author.Username),
		IsGroup: m.GuildID != "", Text: m.text(self), ReceivedAt: m.Timestamp, RawMeta: map[string]string{},
	}
	files := b.files(&m)
	if env.IsGroup {
		env.IsMention = self != "" && (slices.ContainsFunc(m.Mentions, func(u discordUser) bool { return u.ID == self }) ||
			m.Referenced != nil && m.Referenced.Author.ID == self)
		if !env.IsMention {
			done(true)
			return
		}
		env.RawMeta[metaGuildID] = m.GuildID
		env.ChatID, env.ThreadID = b.place(ctx, m.ChannelID)
	}
	if env.Text == "" && len(files) == 0 && m.Referenced == nil {
		done(true)
		return
	}
	if r := m.Referenced; r != nil {
		env.QuoteText = cutRunes(r.text(""), 1000)
		files = append(files, b.files(r)...)
	}
	sink.Deliver(Delivery{Envelope: env, Done: done, Resolve: func(ctx context.Context, env *InboundEnvelope) {
		for _, f := range files {
			att := f.att
			data, err := b.download(ctx, f)
			if att.Data = data; err != nil {
				att.Error = err.Error()
			}
			env.Attachments = append(env.Attachments, att)
		}
	}})
}

func (b *DiscordBridge) download(ctx context.Context, f discordFile) ([]byte, error) {
	if f.size > maxMediaBytes {
		return nil, errTooLarge
	}
	if !trustedHost(f.url, b.cdnBase, "discordapp.com", "discordapp.net", "discord.com") {
		return nil, errors.New("unexpected file address")
	}
	req, err := http.NewRequest(http.MethodGet, f.url, nil)
	if err != nil {
		return nil, errors.New("unusable file address")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	data, _, err := fetchMedia(ctx, &http.Client{Transport: b.httpClient.Transport}, req)
	return data, err
}

type discordInteraction struct {
	ID        string `json:"id"`
	Token     string `json:"token"`
	Type      int    `json:"type"`
	ChannelID string `json:"channel_id"`
	Data      struct {
		CustomID string `json:"custom_id"`
	} `json:"data"`
	User   *discordUser `json:"user"` // in a direct chat
	Member *struct {
		User discordUser `json:"user"`
	} `json:"member"` // in a server
	Message *discordMessage `json:"message"`
}

func (b *DiscordBridge) interaction(ctx context.Context, i discordInteraction, sink Sink) {
	id, d, ok := parseApprovalData(i.Data.CustomID)
	if i.Type != 3 || !ok {
		return
	}
	cb := ApprovalCallback{Platform: PlatformDiscord, AccountID: b.Account(), ChatID: i.ChannelID, PromptID: id, Decision: d}
	if i.Member != nil {
		cb.SenderID = i.Member.User.ID
		cb.ChatID, _ = b.place(ctx, i.ChannelID)
	} else if i.User != nil {
		cb.SenderID = i.User.ID
	}
	if i.Message != nil {
		cb.MessageID = i.Message.ID
	}
	note, err := sink.Approve(cb)
	if err != nil {
		note = err.Error()
	}
	_ = b.rest(ctx, http.MethodPost, "/interactions/"+url.PathEscape(i.ID)+"/"+url.PathEscape(i.Token)+"/callback",
		map[string]any{"type": 4, "data": map[string]any{"content": note, "flags": 64}}, nil) // seen by them alone
}

// ---------- Sending ----------

func splitDiscordText(text string) []string {
	return splitMarkdown(text, discordPartUnits, utf16Width)
}

type discordTarget struct{ channel, replyTo string }

func discordTargetOf(env InboundEnvelope) discordTarget {
	t := discordTarget{channel: cmp.Or(env.ThreadID, env.ChatID)}
	if env.IsGroup {
		t.replyTo = env.MessageID
	}
	return t
}

func (b *DiscordBridge) send(ctx context.Context, t discordTarget, text string, components []any) (string, error) {
	body := map[string]any{"content": text, "allowed_mentions": map[string]any{"parse": []string{}},
		// Discord drops a second message with the same nonce, so a send
		// without an answer is safely tried once more.
		"nonce": strings.ReplaceAll(uuid.NewString(), "-", "")[:25], "enforce_nonce": true}
	if t.replyTo != "" {
		body["message_reference"] = map[string]any{"message_id": t.replyTo, "fail_if_not_exists": false}
	}
	if components != nil {
		body["components"] = components
	}
	path := "/channels/" + url.PathEscape(t.channel) + "/messages"
	var sent struct {
		ID string `json:"id"`
	}
	err := b.rest(ctx, http.MethodPost, path, body, &sent)
	if outcomeOf(err) == SendOutcomeUnknown && sleepContext(ctx, 500*time.Millisecond) {
		err = b.rest(ctx, http.MethodPost, path, body, &sent)
	}
	return sent.ID, err
}

// SendReply implements Channel.
func (b *DiscordBridge) SendReply(ctx context.Context, env InboundEnvelope, text string) SendResult {
	t := discordTargetOf(env)
	return sendParts(splitDiscordText(text), func(i int, part string) (string, error) {
		if i > 0 {
			t.replyTo = ""
		}
		return b.send(ctx, t, part, nil)
	})
}

func (b *DiscordBridge) edit(ctx context.Context, channel, id string, body map[string]any) error {
	body["allowed_mentions"] = map[string]any{"parse": []string{}}
	return b.rest(ctx, http.MethodPatch, "/channels/"+url.PathEscape(channel)+"/messages/"+url.PathEscape(id), body, nil)
}

// OpenDraft implements DraftChannel.
func (b *DiscordBridge) OpenDraft(env InboundEnvelope) *Draft {
	t := discordTargetOf(env)
	return newDraft(draftOps{
		create: func(ctx context.Context, text string, _ bool) (string, error) { return b.send(ctx, t, text, nil) },
		edit: func(ctx context.Context, id, text string, _ bool) error {
			return b.edit(ctx, t.channel, id, map[string]any{"content": text})
		},
		remove: func(ctx context.Context, id string) error {
			return b.rest(ctx, http.MethodDelete, "/channels/"+url.PathEscape(t.channel)+"/messages/"+url.PathEscape(id), nil, nil)
		},
		split: splitDiscordText,
		every: b.draftEvery,
	})
}

// BeginWorking implements WorkingChannel; Discord shows typing for ten
// seconds at a time.
func (b *DiscordBridge) BeginWorking(ctx context.Context, env InboundEnvelope) func() {
	path := "/channels/" + url.PathEscape(discordTargetOf(env).channel) + "/typing"
	return repeatUntilStopped(ctx, 8*time.Second, 15*time.Minute, func(ctx context.Context) {
		_ = b.rest(ctx, http.MethodPost, path, nil, nil)
	})
}

// SendApproval implements ApprovalChannel with buttons.
func (b *DiscordBridge) SendApproval(ctx context.Context, env InboundEnvelope, p ApprovalPrompt) SendResult {
	button := func(label string, style int, d ApprovalDecision) any {
		return map[string]any{"type": 2, "style": style, "label": label, "custom_id": approvalData(p.ID, d)}
	}
	return resultOf(b.send(ctx, discordTargetOf(env), approvalBody(p), []any{map[string]any{"type": 1, "components": []any{
		button("Approve", 3, ApprovalApproved), button("Deny", 4, ApprovalDenied)}}}))
}

// SettleApproval implements ApprovalChannel.
func (b *DiscordBridge) SettleApproval(ctx context.Context, env InboundEnvelope, messageID string, p ApprovalPrompt, d ApprovalDecision) {
	_ = b.edit(ctx, discordTargetOf(env).channel, messageID,
		map[string]any{"content": approvalBody(p) + "\n\n" + decisionLabel(d), "components": []any{}})
}

// ---------- REST ----------

// discordLimits keeps requests inside Discord's per-bucket and global rate
// limits, which its answers describe.
type discordLimits struct {
	mu      sync.Mutex
	bucket  map[string]string // route → bucket id
	free    map[string]discordBucket
	blocked time.Time // the global limit
}

type discordBucket struct {
	remaining int
	reset     time.Time
}

// take reserves a request on route: 0 when it may go now, else how long to
// wait before asking again.
func (l *discordLimits) take(route string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := l.blocked.Sub(now); d > 0 {
		return d
	}
	id := l.bucket[route]
	b, ok := l.free[id]
	if !ok || !now.Before(b.reset) {
		return 0
	}
	if b.remaining <= 0 {
		return b.reset.Sub(now)
	}
	b.remaining--
	l.free[id] = b
	return 0
}

// learn reads an answer's headers. major keeps channels apart: they share a
// bucket id but not its budget.
func (l *discordLimits) learn(route, major string, h http.Header, status int, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.bucket == nil || len(l.bucket) > 5000 {
		l.bucket, l.free = map[string]string{}, map[string]discordBucket{}
	}
	retry := parseRetryAfter(h.Get("Retry-After"))
	if status == http.StatusTooManyRequests && (h.Get("X-RateLimit-Global") != "" || h.Get("X-RateLimit-Scope") == "global") {
		l.blocked = now.Add(retry)
		return
	}
	id := h.Get("X-RateLimit-Bucket")
	if id == "" {
		return
	}
	id += "\x00" + major
	left, err := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	if err != nil {
		return
	}
	l.bucket[route] = id
	l.free[id] = discordBucket{left, now.Add(max(parseRetryAfter(h.Get("X-RateLimit-Reset-After")), retry))}
}

var (
	reSnowflake       = regexp.MustCompile(`/\d{5,}`)
	reDiscordMajor    = regexp.MustCompile(`^/(?:channels|guilds)/([^/]+)`)
	reDiscordCallback = regexp.MustCompile(`^/interactions/.*`)
)

// discordRoute is a path with its ids blanked, except the leading one, which
// has limits of its own.
func discordRoute(method, path string) (route, major string) {
	if reDiscordCallback.MatchString(path) {
		return method + " /interactions", ""
	}
	if m := reDiscordMajor.FindStringSubmatch(path); m != nil {
		major = m[1]
	}
	return method + " " + major + " " + reSnowflake.ReplaceAllString(path, "/:id"), major
}

// rest makes a REST request. It waits for the rate limit and, as a request
// refused for it was not carried out, sends it again.
func (b *DiscordBridge) rest(ctx context.Context, method, path string, body, dst any) error {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = marshalPlain(body); err != nil {
			return notSent(err)
		}
	}
	route, major := discordRoute(method, path)
	op := method + " " + reSnowflake.ReplaceAllString(path, "/:id")
	if strings.HasPrefix(path, "/interactions/") {
		op = "interaction callback" // its path holds a token
	}
	for attempt := 1; ; attempt++ {
		for {
			wait := b.limits.take(route, b.now())
			if wait <= 0 {
				break
			}
			if !sleepContext(ctx, wait) {
				return notSent(ctx.Err())
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, b.cfg.APIBase+path, bytes.NewReader(raw))
		if err != nil {
			return notSent(errors.New("discord: unusable address"))
		}
		req.Header.Set("Authorization", "Bot "+b.cfg.BotToken)
		req.Header.Set("User-Agent", "DiscordBot (https://localhost, 1.0)")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := b.httpClient.Do(req)
		if err != nil {
			return redactError(fmt.Errorf("discord %s: %w", op, stripURL(err)), b.cfg.BotToken)
		}
		data, err := readLimited(resp.Body, 8<<20)
		resp.Body.Close()
		b.limits.learn(route, major, resp.Header, resp.StatusCode, b.now())
		if err != nil {
			return fmt.Errorf("discord %s: %w", op, err)
		}
		if resp.StatusCode/100 == 2 {
			if dst != nil && json.Unmarshal(data, dst) != nil {
				return fmt.Errorf("discord %s: unreadable answer", op)
			}
			return nil
		}
		var e struct {
			Code       int     `json:"code"`
			Message    string  `json:"message"`
			RetryAfter float64 `json:"retry_after"`
		}
		_ = json.Unmarshal(data, &e)
		ae := &apiError{Platform: "discord", Op: op, Status: resp.StatusCode, Msg: e.Message}
		if e.Code != 0 {
			ae.Code = strconv.Itoa(e.Code)
		}
		if ae.Status != http.StatusTooManyRequests {
			return ae
		}
		ae.RetryAfter = max(parseRetryAfter(resp.Header.Get("Retry-After")), parseRetryAfter(strconv.FormatFloat(e.RetryAfter, 'f', -1, 64)))
		if attempt >= 4 || ae.RetryAfter > time.Minute {
			return ae
		}
		if !sleepContext(ctx, max(ae.RetryAfter, 50*time.Millisecond)) {
			return ae
		}
	}
}
