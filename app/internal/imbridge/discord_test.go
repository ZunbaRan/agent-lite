package imbridge

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

type fakeDiscord struct {
	*fakeAPI
	conns chan *wsConn
	over  chan struct{}
}

func newFakeDiscord(t *testing.T) *fakeDiscord {
	f := &fakeDiscord{newFakeAPI(t), make(chan *wsConn, 8), make(chan struct{})}
	t.Cleanup(func() { close(f.over) })
	f.ws("/", func(c *wsConn, r apiCall) {
		if r.Query["v"][0] != "10" {
			t.Errorf("gateway version %q", r.Query["v"])
		}
		f.conns <- c
		<-f.over
	})
	f.on("/messages", func(w http.ResponseWriter, _ apiCall) { writeJSON(w, 200, tgm{"id": "900001"}) })
	f.json("/messages/900001", tgm{"id": "900001"})
	f.json("/typing", tgm{})
	f.json("/callback", tgm{})
	f.json("GET /channels/70000", tgm{"id": "70000", "type": 11, "parent_id": "60000"})
	f.json("GET /channels/60000", tgm{"id": "60000", "type": 0})
	return f
}

func (f *fakeDiscord) bridge() *DiscordBridge {
	b := NewDiscordBridge(DiscordConfig{BotToken: "Bot 123.dctoken", APIBase: f.URL, GatewayURL: f.wsURL("")})
	b.backoffMin, b.backoffMax, b.draftEvery = time.Millisecond, 5*time.Millisecond, time.Millisecond
	b.cdnBase = f.URL
	return b
}

type dcFrame struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d"`
}

func readDC(t *testing.T, c *wsConn, op int) dcFrame {
	t.Helper()
	_ = c.rwc.(interface{ SetReadDeadline(time.Time) error }).SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, raw, err := c.Read()
		if err != nil {
			t.Fatalf("waiting for op %d: %v", op, err)
		}
		var f dcFrame
		_ = json.Unmarshal(raw, &f)
		if f.Op == op {
			return f
		}
	}
}

func dispatch(c *wsConn, seq int, typ string, d any) {
	c.sendJSON(tgm{"op": 0, "s": seq, "t": typ, "d": d})
}

func (f *fakeDiscord) hello(t *testing.T, every int) *wsConn {
	t.Helper()
	c := recv(t, f.conns, "a gateway connection")
	c.sendJSON(tgm{"op": 10, "d": tgm{"heartbeat_interval": every}})
	return c
}

func (f *fakeDiscord) ready(t *testing.T) *wsConn {
	t.Helper()
	c := f.hello(t, 60_000)
	readDC(t, c, dcIdentify)
	dispatch(c, 1, "READY", tgm{"user": tgm{"id": "99", "username": "lite", "bot": true}, "session_id": "sess", "resume_gateway_url": f.wsURL("")})
	return c
}

func dcMsg(id, channel, guild, author, text string, more tgm) tgm {
	m := tgm{"id": id, "type": 0, "channel_id": channel, "author": tgm{"id": author, "username": "u" + author}, "content": text, "timestamp": "2026-01-02T03:04:05Z"}
	if guild != "" {
		m["guild_id"] = guild
	}
	for k, v := range more {
		m[k] = v
	}
	return m
}

func TestDiscordGateway(t *testing.T) {
	f := newFakeDiscord(t)
	b := f.bridge()
	b.jitter = func() float64 { return 0 }
	got := make(chan InboundEnvelope, 8)
	startOn(t, b, AccessPolicy{Users: []string{"5"}}, func(_ context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		got <- env
		return "sure @everyone", nil
	})
	c := f.hello(t, 60_000)
	var id struct {
		Token   string `json:"token"`
		Intents int    `json:"intents"`
	}
	_ = json.Unmarshal(readDC(t, c, dcIdentify).D, &id)
	if id.Token != "123.dctoken" || id.Intents != 38401 {
		t.Fatalf("identify %+v", id)
	}
	readDC(t, c, dcHeartbeat)
	dispatch(c, 1, "READY", tgm{"user": tgm{"id": "99", "username": "lite"}, "session_id": "sess", "resume_gateway_url": f.wsURL("")})

	dispatch(c, 2, "MESSAGE_CREATE", dcMsg("11111", "50000", "", "5", "hello", nil))
	if e := recv(t, got, "the direct message"); e.IsGroup || e.ChatID != "50000" || e.Text != "hello" {
		t.Fatalf("%+v", e)
	}
	eventually(t, "the answer", func() bool { return len(f.got("/50000/messages")) == 1 })
	sent := f.got("/50000/messages")[0]
	if p := sent.Body["allowed_mentions"].(tgm)["parse"].([]any); len(p) != 0 || sent.Header.Get("Authorization") != "Bot 123.dctoken" || sent.Body["enforce_nonce"] != true {
		t.Fatalf("%v", sent.Body)
	}
	bot := []tgm{{"id": "99", "username": "lite"}}
	dispatch(c, 3, "MESSAGE_CREATE", dcMsg("2", "60000", "7", "5", "no mention", nil))
	dispatch(c, 4, "MESSAGE_CREATE", dcMsg("3", "60000", "7", "6", "<@99> stranger", tgm{"mentions": bot}))
	dispatch(c, 5, "MESSAGE_CREATE", dcMsg("4", "60000", "7", "8", "<@99> robot", tgm{"mentions": bot, "author": tgm{"id": "5", "bot": true}}))
	dispatch(c, 6, "MESSAGE_CREATE", dcMsg("5", "70000", "7", "5", "<@99> in a thread", tgm{"mentions": bot}))
	if e := recv(t, got, "the mention"); e.ChatID != "60000" || e.ThreadID != "70000" || e.Text != "in a thread" || !e.IsMention {
		t.Fatalf("%+v", e)
	}
	dispatch(c, 7, "MESSAGE_CREATE", dcMsg("6", "60000", "7", "5", "and this?", tgm{"type": 19,
		"referenced_message": dcMsg("1", "60000", "7", "99", "my answer", nil)}))
	if e := recv(t, got, "the reply"); e.QuoteText != "my answer" || e.ThreadID != "" {
		t.Fatalf("%+v", e)
	}
	never(t, got, "message not for the bot")
}

func TestDiscordResumesAndNoticesDeadLines(t *testing.T) {
	f := newFakeDiscord(t)
	b := f.bridge()
	b.jitter = func() float64 { return 0 }
	got := make(chan InboundEnvelope, 8)
	p := startOn(t, b, AccessPolicy{Users: []string{"5"}}, collect(got))
	c := f.ready(t)
	dispatch(c, 8, "MESSAGE_CREATE", dcMsg("1", "50000", "", "5", "one", nil))
	recv(t, got, "a message")
	st := p.State(PlatformDiscord, "123")
	eventually(t, "the position to be saved", func() bool { return st.Cursor("seq") == "8" })
	c.sendJSON(tgm{"op": 7})
	resumed := func(c *wsConn) {
		t.Helper()
		var r struct {
			SessionID string `json:"session_id"`
			Seq       int    `json:"seq"`
		}
		_ = json.Unmarshal(readDC(t, c, dcResume).D, &r)
		if r.SessionID != "sess" || r.Seq != 8 {
			t.Fatalf("resume %+v", r)
		}
	}
	// This line answers no heartbeat: it is given up and resumed.
	c = f.hello(t, 20)
	resumed(c)
	c = f.hello(t, 60_000)
	resumed(c)
	dispatch(c, 9, "RESUMED", tgm{})
	// The session is over: a new one starts.
	c.sendJSON(tgm{"op": 9, "d": false})
	f.ready(t)
}

func TestDiscordFatalClose(t *testing.T) {
	f := newFakeDiscord(t)
	b := f.bridge()
	startOn(t, b, AccessPolicy{}, nil)
	c := f.hello(t, 60_000)
	readDC(t, c, dcIdentify)
	_ = c.Write(wsClose, []byte{4014 >> 8, 4014 & 0xff})
	eventually(t, "the bot to stop", func() bool { return !b.ChannelStatus().Running })
	if s := b.ChannelStatus().LastError; !strings.Contains(s, "Message Content Intent") {
		t.Fatal(s)
	}
	for code, want := range map[int]bool{1000: false, 1006: true, 4000: true, 4007: false, 4009: true} {
		if resume, fatal := discordClose(code); resume != want || fatal != "" {
			t.Errorf("%d: resume %v, fatal %q", code, resume, fatal)
		}
	}
}

func TestDiscordRESTLimitsAndOutcomes(t *testing.T) {
	f := newFakeDiscord(t)
	b := f.bridge()
	n := 0
	f.on("/messages", func(w http.ResponseWriter, _ apiCall) {
		if n++; n == 1 {
			w.Header().Set("Retry-After", "0.02")
			writeJSON(w, 429, tgm{"message": "slow down", "retry_after": 0.02})
			return
		}
		w.Header().Set("X-RateLimit-Bucket", "bk")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset-After", "0.15")
		writeJSON(w, 200, tgm{"id": "900001"})
	})
	env := InboundEnvelope{ChatID: "50000"}
	if r := b.SendReply(context.Background(), env, "a"); r.Outcome != SendOutcomeSent || n != 2 {
		t.Fatalf("%+v after %d tries", r, n)
	}
	start := time.Now()
	b.SendReply(context.Background(), InboundEnvelope{ChatID: "50001"}, "another channel")
	other := time.Since(start)
	b.SendReply(context.Background(), env, "b")
	if d := time.Since(start); d < 100*time.Millisecond || other > 100*time.Millisecond {
		t.Fatalf("empty bucket waited %v, another channel %v", d, other)
	}
	for _, p := range splitDiscordText("```js\n" + strings.Repeat("let emoji = '😀';\n", 400) + "```") {
		if m, _ := openFence(p); textWidth(p, utf16Width) > 2000 || m != "" {
			t.Fatalf("bad part of %d", textWidth(p, utf16Width))
		}
	}
	calls := 0
	f.on("/messages", func(w http.ResponseWriter, _ apiCall) { calls++; w.WriteHeader(500) })
	if r := f.bridge().SendReply(context.Background(), env, "x"); r.Outcome != SendOutcomeUnknown || calls != 2 {
		t.Fatalf("%+v after %d", r, calls)
	}
	c := f.got("/50000/messages")
	if c[len(c)-1].Body["nonce"] != c[len(c)-2].Body["nonce"] {
		t.Fatal("a repeat with another nonce would be posted twice")
	}
}

func TestDiscordApprovalButtons(t *testing.T) {
	f := newFakeDiscord(t)
	decided := make(chan ApprovalDecision, 1)
	startOn(t, f.bridge(), AccessPolicy{Users: []string{"5"}}, func(ctx context.Context, _ InboundEnvelope, turn *Turn) (string, error) {
		d, err := turn.Approve(ctx, ApprovalPrompt{Title: "OK?"})
		decided <- d
		return "", err
	})
	c := f.ready(t)
	dispatch(c, 2, "MESSAGE_CREATE", dcMsg("1", "50000", "", "5", "go", nil))
	eventually(t, "the buttons", func() bool { return len(f.got("/50000/messages")) == 1 })
	rows := f.got("/50000/messages")[0].Body["components"].([]any)
	id := rows[0].(tgm)["components"].([]any)[0].(tgm)["custom_id"]
	press := func(who string) tgm {
		return tgm{"id": "81111", "token": "itoken", "type": 3, "channel_id": "50000", "data": tgm{"custom_id": id}, "user": tgm{"id": who}}
	}
	dispatch(c, 3, "INTERACTION_CREATE", press("6"))
	eventually(t, "an answer to the stranger", func() bool { return len(f.got("/callback")) == 1 })
	never(t, decided, "decision by a stranger")
	dispatch(c, 4, "INTERACTION_CREATE", press("5"))
	if d := recv(t, decided, "the decision"); d != ApprovalApproved {
		t.Fatal(d)
	}
}

func TestDiscordFilesAndLiveDraft(t *testing.T) {
	f := newFakeDiscord(t)
	f.on("/files/a.png", func(w http.ResponseWriter, _ apiCall) { _, _ = w.Write([]byte("PNG")) })
	got := make(chan InboundEnvelope, 2)
	startOn(t, f.bridge(), AccessPolicy{Users: []string{"5"}}, func(_ context.Context, env InboundEnvelope, turn *Turn) (string, error) {
		got <- env
		turn.Stream("Looking")
		eventually(t, "the draft", func() bool { return len(f.got("POST /50000/messages")) == 1 })
		return "A cat.", nil
	})
	c := f.ready(t)
	dispatch(c, 2, "MESSAGE_CREATE", dcMsg("1", "50000", "", "5", "", tgm{"attachments": []tgm{
		{"filename": "a.png", "content_type": "image/png", "url": f.URL + "/files/a.png"},
		{"filename": "b.bin", "size": 99 << 20, "url": f.URL + "/files/b.bin"},
		{"filename": "c.txt", "url": "https://evil.example/c.txt"}}}))
	e := recv(t, got, "the files")
	if len(e.Attachments) != 3 || string(e.Attachments[0].Data) != "PNG" || e.Attachments[0].Kind != AttachmentImage ||
		e.Attachments[1].Error == "" || e.Attachments[2].Error == "" {
		t.Fatalf("%+v", e.Attachments)
	}
	eventually(t, "the final edit", func() bool {
		p := f.got("PATCH /messages/900001")
		return len(p) > 0 && p[len(p)-1].Body["content"] == "A cat."
	})
	if len(f.got("POST /50000/messages")) != 1 {
		t.Fatal("the answer was posted beside its draft")
	}
}
