package imbridge

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPBFrameWireFormat(t *testing.T) {
	// Bytes worked out by hand from the schema, not by our own encoder.
	want := []byte{
		0x08, 0x01, // SeqID 1
		0x10, 0xac, 0x02, // LogID 300
		0x18, 0x07, // service 7
		0x20, 0x01, // method 1
		0x2a, 0x0d, 0x0a, 0x04, 't', 'y', 'p', 'e', 0x12, 0x05, 'e', 'v', 'e', 'n', 't',
		0x32, 0x01, 'e', 0x3a, 0x01, 't', 0x42, 0x02, '{', '}', 0x4a, 0x01, 'n',
	}
	f := pbFrame{SeqID: 1, LogID: 300, Service: 7, Method: 1, Headers: []pbHeader{{"type", "event"}},
		PayloadEncoding: "e", PayloadType: "t", Payload: []byte("{}"), LogIDNew: "n"}
	if got := f.marshal(); !bytes.Equal(got, want) {
		t.Fatalf("marshal\n got % x\nwant % x", got, want)
	}
	var back pbFrame
	// An unknown field of every wire type is skipped.
	extra := append([]byte{0x78, 0x05, 0x79, 1, 2, 3, 4, 5, 6, 7, 8, 0x7d, 1, 2, 3, 4, 0x7a, 1, 'x'}, want...)
	if err := back.unmarshal(extra); err != nil || !reflect.DeepEqual(back, f) {
		t.Fatalf("unmarshal %+v %v", back, err)
	}
	for i := range want { // cut anywhere: an error or a shorter frame, no panic
		_ = back.unmarshal(want[:i])
	}
	for _, bad := range [][]byte{{0x42, 0xff, 0xff, 0xff, 0xff, 0x0f}, {0x00}, {0x0b}, {0x80}} {
		if back.unmarshal(bad) == nil {
			t.Errorf("% x was accepted", bad)
		}
	}
}

func TestFrameParts(t *testing.T) {
	var p frameParts
	now := time.Now()
	if p.add("a", 3, 2, []byte("C"), now) != nil || p.add("b", 2, 0, []byte("x"), now) != nil ||
		p.add("a", 3, 0, []byte("A"), now) != nil || p.add("a", 3, 0, []byte("again"), now) != nil {
		t.Fatal("complete too early")
	}
	if got := p.add("a", 3, 1, []byte("B"), now); string(got) != "ABC" {
		t.Fatalf("got %q", got)
	}
	if p.add("b", 2, 1, []byte("y"), now.Add(2*partsKeep)) != nil {
		t.Fatal("a part outlived its time")
	}
	for _, c := range [][2]int{{2, -1}, {2, 2}, {1 << 30, 0}} {
		if p.add("c", c[0], c[1], nil, now) != nil {
			t.Fatal("nonsense accepted")
		}
	}
	for i := range 100 {
		p.add(strconv.Itoa(i), 2, 0, []byte("z"), now)
	}
	if len(p.open) > maxPendingParts {
		t.Fatalf("%d half messages kept", len(p.open))
	}
}

// fakeFeishu is the OpenAPI with a long connection.
type fakeFeishu struct {
	*fakeAPI
	conns chan *wsConn
}

func newFakeFeishu(t *testing.T) *fakeFeishu {
	f := &fakeFeishu{newFakeAPI(t), make(chan *wsConn, 4)}
	over := make(chan struct{})
	t.Cleanup(func() { close(over) })
	f.json("/tenant_access_token/internal", tgm{"code": 0, "tenant_access_token": "tat", "expire": 7200})
	f.json("/bot/v3/info", tgm{"code": 0, "bot": tgm{"open_id": "ou_bot", "app_name": "Lite"}})
	f.json("/reactions", tgm{"code": 0, "data": tgm{"reaction_id": "r1"}})
	f.json("/r1", tgm{"code": 0})
	f.json("/messages", tgm{"code": 0, "data": tgm{"message_id": "om_out"}})
	f.json("/reply", tgm{"code": 0, "data": tgm{"message_id": "om_out"}})
	f.json("PATCH /om_out", tgm{"code": 0})
	f.json("/callback/ws/endpoint", tgm{"code": 0, "data": tgm{"URL": f.wsURL("/ws?service_id=33&ticket=s3cret"),
		"ClientConfig": tgm{"PingInterval": 100, "ReconnectCount": -1, "ReconnectInterval": 1, "ReconnectNonce": 0}}})
	f.ws("/ws", func(c *wsConn, _ apiCall) {
		f.conns <- c
		<-over // the test owns the connection
	})
	return f
}

func (f *fakeFeishu) bridge(cfg FeishuConfig) *FeishuBridge {
	cfg.AppID, cfg.AppSecret, cfg.APIBase = "cli_1", "topsecret", f.URL
	b := NewFeishuBridge(cfg)
	b.backoffMin, b.backoffMax, b.draftEvery = time.Millisecond, 5*time.Millisecond, time.Millisecond
	return b
}

func feishuEvent(id, sender, chatType, msgType string, content any, more tgm) []byte {
	raw, _ := json.Marshal(content)
	m := tgm{"message_id": "om_" + id, "chat_id": "oc_1", "chat_type": chatType, "message_type": msgType, "content": string(raw)}
	for k, v := range more {
		m[k] = v
	}
	out, _ := json.Marshal(tgm{"schema": "2.0", "header": tgm{"event_id": "ev_" + id, "event_type": "im.message.receive_v1"},
		"event": tgm{"sender": tgm{"sender_type": "user", "sender_id": tgm{"open_id": sender}}, "message": m}})
	return out
}

func sendFrames(c *wsConn, kind, id string, payload []byte, parts int) {
	size := (len(payload) + parts - 1) / parts
	for i := range parts {
		p := payload[i*size : min((i+1)*size, len(payload))]
		f := pbFrame{SeqID: uint64(i + 1), Service: 33, Method: pbData, Payload: p, Headers: []pbHeader{{"type", kind},
			{"message_id", id}, {"sum", strconv.Itoa(parts)}, {"seq", strconv.Itoa(i)}}}
		_ = c.Write(wsBinary, f.marshal())
	}
}

// nextFrame reads the client's next frame that is no ping.
func nextFrame(t *testing.T, c *wsConn) pbFrame {
	t.Helper()
	_ = c.rwc.(interface{ SetReadDeadline(time.Time) error }).SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, raw, err := c.Read()
		if err != nil {
			t.Fatalf("reading the client: %v", err)
		}
		var f pbFrame
		if err := f.unmarshal(raw); err != nil {
			t.Fatal(err)
		}
		if f.Method == pbData {
			return f
		}
		if f.header("type") != "ping" || f.Service != 33 {
			t.Fatalf("control frame %+v", f)
		}
	}
}

func TestFeishuLongConnection(t *testing.T) {
	f := newFakeFeishu(t)
	b := f.bridge(FeishuConfig{})
	got := make(chan InboundEnvelope, 8)
	hold := make(chan struct{})
	startOn(t, b, AccessPolicy{Users: []string{"ou_me"}}, func(ctx context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		got <- env
		if env.Text == "first" {
			<-hold
		}
		return "# Done", nil
	})
	c := recv(t, f.conns, "the connection")
	req := f.got("/callback/ws/endpoint")[0].Body
	if req["AppID"] != "cli_1" || req["AppSecret"] != "topsecret" {
		t.Fatalf("endpoint request %v", req)
	}
	// Answered while the turn is still running.
	sendFrames(c, "event", "m1", feishuEvent("1", "ou_me", "p2p", "text", tgm{"text": "first"}, nil), 3)
	recv(t, got, "the message")
	ack := nextFrame(t, c)
	var resp struct {
		Code int `json:"code"`
	}
	if json.Unmarshal(ack.Payload, &resp) != nil || resp.Code != 200 || ack.header("message_id") != "m1" || ack.header("biz_rt") == "" {
		t.Fatalf("answer %+v %s", ack, ack.Payload)
	}
	close(hold)
	eventually(t, "the answer", func() bool { return len(f.got("POST /messages")) == 1 })
	out := f.got("POST /messages")[0]
	if out.Body["receive_id"] != "oc_1" || out.Body["msg_type"] != "post" || !strings.Contains(out.Body["content"].(string), "**Done**") || out.Body["uuid"] == "" {
		t.Fatalf("sent %v", out.Body)
	}
	eventually(t, "the working mark to come and go", func() bool {
		return len(f.got("POST /om_1/reactions")) == 1 && len(f.got("DELETE /om_1/reactions/r1")) == 1
	})

	// The same event again, a stranger, and a group message to someone else:
	// all are acknowledged, none is answered.
	other := tgm{"mentions": []tgm{{"key": "@_user_1", "name": "Ann", "id": tgm{"open_id": "ou_ann"}}}}
	for i, ev := range [][]byte{
		feishuEvent("1", "ou_me", "p2p", "text", tgm{"text": "first"}, nil),
		feishuEvent("2", "ou_x", "p2p", "text", tgm{"text": "let me in"}, nil),
		feishuEvent("3", "ou_me", "group", "text", tgm{"text": "@_user_1 hi"}, other),
	} {
		sendFrames(c, "event", "n"+strconv.Itoa(i), ev, 1)
		nextFrame(t, c)
	}
	never(t, got, "message that should be dropped")

	// A lost line is picked up again.
	c.rwc.Close()
	c = recv(t, f.conns, "a new connection")
	toBot := tgm{"root_id": "om_root", "mentions": []tgm{{"key": "@_user_1", "name": "Lite", "id": tgm{"open_id": "ou_bot"}}}}
	sendFrames(c, "event", "m4", feishuEvent("4", "ou_me", "group", "text", tgm{"text": "@_user_1 status?"}, toBot), 1)
	if e := recv(t, got, "the group message"); e.Text != "status?" || e.ThreadID != "om_root" || !e.IsMention {
		t.Fatalf("%+v", e)
	}
	eventually(t, "the reply in place", func() bool { return len(f.got("POST /om_4/reply")) == 1 })
	if s := b.Status(); strings.Contains(s.LastError, "s3cret") {
		t.Fatal("the ticket is in the status")
	}
}

func TestFeishuWrongCredentialsStop(t *testing.T) {
	f := newFakeFeishu(t)
	f.json("/callback/ws/endpoint", tgm{"code": 514, "msg": "auth failed"})
	b := f.bridge(FeishuConfig{})
	startOn(t, b, AccessPolicy{}, nil)
	eventually(t, "the loop to give up", func() bool { return !b.ChannelStatus().Running })
	if n := len(f.got("/callback/ws/endpoint")); n != 1 || !strings.Contains(b.ChannelStatus().LastError, "App Secret") {
		t.Fatalf("%d tries, %+v", n, b.ChannelStatus())
	}
	// An address elsewhere is not followed.
	f.json("/callback/ws/endpoint", tgm{"code": 0, "data": tgm{"URL": "wss://evil.example/ws"}})
	if _, _, err := b.wsEndpoint(context.Background()); err == nil {
		t.Fatal("followed a foreign address")
	}
}

func TestFeishuFilesQuotesAndFormats(t *testing.T) {
	f := newFakeFeishu(t)
	f.on("/resources/img_1", func(w http.ResponseWriter, _ apiCall) { _, _ = w.Write([]byte("PNG")) })
	f.json("GET /om_parent", tgm{"code": 0, "data": tgm{"items": []tgm{{"message_id": "om_parent", "msg_type": "text",
		"body": tgm{"content": `{"text":"the question"}`}}}}})
	got := make(chan InboundEnvelope, 8)
	startOn(t, f.bridge(FeishuConfig{}), AccessPolicy{Users: []string{"ou_me"}}, collect(got))
	c := recv(t, f.conns, "the connection")
	go c.drain()

	sendFrames(c, "event", "1", feishuEvent("1", "ou_me", "p2p", "image", tgm{"image_key": "img_1"}, nil), 1)
	e := recv(t, got, "the picture")
	if strings.Contains(e.Text, "image_key") || len(e.Attachments) != 1 || string(e.Attachments[0].Data) != "PNG" || e.Attachments[0].Kind != AttachmentImage {
		t.Fatalf("picture %+v", e)
	}
	if q := f.got("/resources/img_1")[0].Query["type"]; len(q) != 1 || q[0] != "image" {
		t.Fatalf("resource type %q", q)
	}
	post := tgm{"title": "Plan", "content": [][]tgm{{{"tag": "text", "text": "see "}, {"tag": "a", "text": "docs", "href": "https://e.com"}}, {{"tag": "img", "image_key": "img_1"}}}}
	sendFrames(c, "event", "2", feishuEvent("2", "ou_me", "p2p", "post", post, tgm{"parent_id": "om_parent"}), 1)
	e = recv(t, got, "the post")
	if !strings.Contains(e.Text, "Plan") || !strings.Contains(e.Text, "https://e.com") || e.QuoteText != "the question" || len(e.Attachments) != 1 {
		t.Fatalf("post %+v", e)
	}
	for _, kind := range []string{"image", "file", "audio", "media", "sticker", "share_chat", "location"} {
		if s, _ := parseFeishuContent(kind, `{"image_key":"k","file_key":"k","chat_id":"x"}`, nil, ""); strings.ContainsAny(s, "{}\"") {
			t.Errorf("%s shows raw JSON: %q", kind, s)
		}
	}
}

func TestFeishuStreamingCard(t *testing.T) {
	f := newFakeFeishu(t)
	b := f.bridge(FeishuConfig{})
	d := b.StreamCard("chat_id", "oc_1")
	d.Update("Think")
	eventually(t, "the card", func() bool { return len(f.got("POST /messages")) == 1 })
	d.Update("Thinking more")
	eventually(t, "a patch", func() bool { return len(f.got("PATCH /om_out")) >= 1 })
	if r := d.Finish(context.Background(), "All <done>"); r.Outcome != SendOutcomeSent || r.MessageID != "om_out" {
		t.Fatalf("%+v", r)
	}
	first := f.got("POST /messages")[0].Body
	card := first["content"].(string)
	if first["msg_type"] != "interactive" || !strings.Contains(card, `"update_multi":true`) || !strings.Contains(card, "Working") {
		t.Fatalf("card %v", first)
	}
	ps := f.got("PATCH /om_out")
	last := ps[len(ps)-1].Body["content"].(string)
	if !strings.Contains(last, "All <done>") || strings.Contains(last, "Working") {
		t.Fatalf("final card %s", last)
	}
	if len(f.got("POST /messages")) != 1 {
		t.Fatal("the answer was sent twice")
	}
	off := false
	if f.bridge(FeishuConfig{StreamingCards: &off}).OpenDraft(InboundEnvelope{}) != nil {
		t.Fatal("cards are switched off")
	}
}

func TestFeishuSendOutcomes(t *testing.T) {
	f := newFakeFeishu(t)
	b := f.bridge(FeishuConfig{})
	f.on("POST /messages", func(w http.ResponseWriter, _ apiCall) { w.WriteHeader(502) })
	r := b.SendCard(context.Background(), "chat_id", "oc_1", tgm{})
	calls := f.got("POST /messages")
	if r.Outcome != SendOutcomeUnknown || len(calls) != 2 || calls[0].Body["uuid"] != calls[1].Body["uuid"] {
		t.Fatalf("%+v after %d tries; a repeat must carry the same uuid", r, len(calls))
	}
	f.on("POST /messages", func(w http.ResponseWriter, _ apiCall) {
		writeJSON(w, 400, tgm{"code": 230002, "msg": "Bot is not in the chat"})
	})
	if r := b.SendCard(context.Background(), "chat_id", "oc_1", tgm{}); r.Outcome != SendOutcomeFailed {
		t.Fatalf("%+v", r)
	}
	gone := NewFeishuBridge(FeishuConfig{AppID: "a", AppSecret: "topsecret", APIBase: "http://127.0.0.1:1"})
	if r := gone.SendMarkdown(context.Background(), "chat_id", "oc_1", "x"); r.Outcome != SendOutcomeFailed || strings.Contains(r.Err.Error(), "topsecret") {
		t.Fatalf("no connection: %+v", r)
	}
}

func TestFeishuApprovalCard(t *testing.T) {
	f := newFakeFeishu(t)
	decided := make(chan ApprovalDecision, 1)
	startOn(t, f.bridge(FeishuConfig{}), AccessPolicy{Users: []string{"ou_me"}}, func(ctx context.Context, _ InboundEnvelope, turn *Turn) (string, error) {
		d, err := turn.Approve(ctx, ApprovalPrompt{Title: "Deploy?"})
		decided <- d
		return "", err
	})
	c := recv(t, f.conns, "the connection")
	sendFrames(c, "event", "1", feishuEvent("1", "ou_me", "p2p", "text", tgm{"text": "deploy"}, nil), 1)
	nextFrame(t, c)
	eventually(t, "the card", func() bool { return len(f.got("POST /messages")) == 1 })
	var card struct {
		Elements []struct {
			Actions []struct {
				Value json.RawMessage `json:"value"`
			} `json:"actions"`
		} `json:"elements"`
	}
	_ = json.Unmarshal([]byte(f.got("POST /messages")[0].Body["content"].(string)), &card)
	press := func(id, who string) string {
		ev, _ := json.Marshal(tgm{"schema": "2.0", "header": tgm{"event_id": id, "event_type": "card.action.trigger"},
			"event": tgm{"operator": tgm{"open_id": who}, "action": tgm{"value": card.Elements[1].Actions[1].Value},
				"context": tgm{"open_message_id": "om_out", "open_chat_id": "oc_1"}}})
		sendFrames(c, "card", id, ev, 1)
		var r struct {
			Data []byte `json:"data"`
		}
		_ = json.Unmarshal(nextFrame(t, c).Payload, &r)
		return string(r.Data)
	}
	if s := press("c1", "ou_x"); !strings.Contains(s, `"error"`) {
		t.Fatalf("a stranger's press: %s", s)
	}
	never(t, decided, "decision by a stranger")
	if s := press("c2", "ou_me"); !strings.Contains(s, `"success"`) {
		t.Fatalf("the owner's press: %s", s)
	}
	if d := recv(t, decided, "the decision"); d != ApprovalDenied {
		t.Fatal(d)
	}
	eventually(t, "the card to settle", func() bool { return len(f.got("PATCH /om_out")) == 1 })
}

func TestFeishuEncryptedWebhook(t *testing.T) {
	const key = "encrypt-key"
	now := time.Unix(1_790_000_000, 0)
	b := NewFeishuBridge(FeishuConfig{EncryptKey: key, AllowedOpenIDs: []string{"ou_me"}})
	b.now = func() time.Time { return now }
	got := make(chan InboundMessage, 4)
	h := b.Handler(func(m InboundMessage) { got <- m })
	seal := func(plain []byte) []byte {
		k := sha256.Sum256([]byte(key))
		block, _ := aes.NewCipher(k[:])
		pad := 16 - len(plain)%16
		plain = append(bytes.Clone(plain), bytes.Repeat([]byte{byte(pad)}, pad)...)
		iv := []byte("0123456789abcdef")
		ct := make([]byte, len(plain))
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, plain)
		raw, _ := json.Marshal(map[string]string{"encrypt": base64.StdEncoding.EncodeToString(append(iv, ct...))})
		return raw
	}
	post := func(body []byte, at time.Time, sign bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		ts := strconv.FormatInt(at.Unix(), 10)
		r.Header.Set("X-Lark-Request-Timestamp", ts)
		r.Header.Set("X-Lark-Request-Nonce", "n")
		if sign {
			sum := sha256.Sum256(append([]byte(ts+"n"+key), body...))
			r.Header.Set("X-Lark-Signature", hex.EncodeToString(sum[:]))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := post(seal([]byte(`{"type":"url_verification","challenge":"abc"}`)), now, false); !strings.Contains(w.Body.String(), "abc") {
		t.Fatalf("challenge: %d %s", w.Code, w.Body)
	}
	ev := feishuEvent("1", "ou_me", "p2p", "text", tgm{"text": "sealed"}, nil)
	for name, w := range map[string]*httptest.ResponseRecorder{
		"unsigned":    post(seal(ev), now, false),
		"old":         post(seal(ev), now.Add(-24*time.Hour), true),
		"unencrypted": post(ev, now, true),
		"garbled":     post([]byte(`{"encrypt":"AAAA"}`), now, true),
	} {
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	never(t, got, "forged event")
	if w := post(seal(ev), now, true); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if m := recv(t, got, "the event"); m.Text != "sealed" {
		t.Fatalf("%+v", m)
	}
}

func TestFeishuQRRegistration(t *testing.T) {
	f := newFakeAPI(t)
	polls := 0
	f.on("/oauth/v1/app/registration", func(w http.ResponseWriter, c apiCall) {
		s := string(c.Raw)
		switch {
		case strings.Contains(s, "action=begin"):
			writeJSON(w, 200, tgm{"device_code": "dc", "user_code": "UC-1", "expires_in": 60, "interval": 1})
		case !strings.Contains(s, "device_code=dc"):
			w.WriteHeader(400)
		default:
			if polls++; polls < 3 {
				writeJSON(w, 400, tgm{"error": "authorization_pending"})
				return
			}
			writeJSON(w, 200, tgm{"client_id": "cli_new", "client_secret": "sec", "user_info": tgm{"open_id": "ou_me", "tenant_brand": "feishu"}})
		}
	})
	o := &FeishuOnboarding{accounts: map[string]string{"feishu": f.URL}, pollEvery: time.Millisecond}
	var qr FeishuQR
	app, err := o.Register(context.Background(), func(q FeishuQR) { qr = q })
	if err != nil || app.AppID != "cli_new" || app.AppSecret != "sec" || app.OwnerOpenID != "ou_me" || !strings.Contains(qr.URL, "user_code=UC-1") {
		t.Fatalf("%+v %v %+v", app, err, qr)
	}
	cfg := app.Config()
	if cfg.AppID != "cli_new" || cfg.AppSecret != "sec" || !NewFeishuBridge(cfg).usesWS() {
		t.Fatalf("config %+v", cfg)
	}
	f.on("/oauth/v1/app/registration", func(w http.ResponseWriter, c apiCall) {
		if strings.Contains(string(c.Raw), "action=begin") {
			writeJSON(w, 200, tgm{"device_code": "dc", "user_code": "UC"})
			return
		}
		writeJSON(w, 400, tgm{"error": "access_denied"})
	})
	if _, err := o.Register(context.Background(), func(FeishuQR) {}); !errors.Is(err, ErrFeishuQRDenied) {
		t.Fatal(err)
	}
}

func TestLarkCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script")
	}
	script := func(secret string) string {
		return `#!/bin/sh
[ "$1 $2 $3" = "config init --new" ] || exit 9
echo "Scan: https://open.feishu.cn/page/cli?user_code=ABCD&from=cli"
printf '{"apps":[{"appId":"cli_x","appSecret":` + secret + `,"brand":"feishu"}]}' > "$LARKSUITE_CLI_CONFIG_DIR/config.json"
`
	}
	dir := t.TempDir()
	cli := filepath.Join(dir, "fake-cli")
	run := func(body string) (FeishuApp, string, error) {
		if err := os.WriteFile(cli, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		url := ""
		o := &FeishuOnboarding{CLIDir: dir, cliPath: cli}
		app, err := o.RegisterWithCLI(context.Background(), func(q FeishuQR) { url = q.URL })
		return app, url, err
	}
	app, u, err := run(script(`"plain"`))
	if err != nil || app.AppID != "cli_x" || app.AppSecret != "plain" || !strings.Contains(u, "user_code=ABCD") {
		t.Fatalf("%+v %q %v", app, u, err)
	}
	if app, _, err = run(script(`{"source":"keychain","id":"x"}`)); !errors.Is(err, ErrFeishuSecretInKeychain) || app.AppID != "cli_x" {
		t.Fatalf("%+v %v", app, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "lark-config-*")); len(left) != 0 {
		t.Fatalf("secrets left on disk: %q", left)
	}

	// The download is pinned by its hash.
	t.Setenv("PATH", t.TempDir())
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "x/lark-cli", Mode: 0o755, Size: 3, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("bin"))
	tw.Close()
	gz.Close()
	f := newFakeAPI(t)
	f.on("-t.tar.gz", func(w http.ResponseWriter, _ apiCall) { _, _ = w.Write(buf.Bytes()) })
	o := &FeishuOnboarding{CLIDir: t.TempDir(), releaseBase: f.URL, releaseAsset: "t.tar.gz", releaseHash: strings.Repeat("0", 64)}
	if _, err := o.EnsureCLI(context.Background()); !errors.Is(err, ErrLarkCLIMissing) {
		t.Fatalf("without consent: %v", err)
	}
	o.Download = true
	if _, err := o.EnsureCLI(context.Background()); err == nil {
		t.Fatal("a file with another hash was installed")
	}
	if left, _ := filepath.Glob(filepath.Join(o.CLIDir, "*")); len(left) != 0 {
		t.Fatalf("left behind: %q", left)
	}
	sum := sha256.Sum256(buf.Bytes())
	o.releaseHash = hex.EncodeToString(sum[:])
	p, err := o.EnsureCLI(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "bin" {
		t.Fatalf("installed %q", b)
	}
}

func TestFeishuHealthCheckEndsADeadSession(t *testing.T) {
	f := newFakeFeishu(t)
	b := f.bridge(FeishuConfig{})
	b.healthEvery = 20 * time.Millisecond
	startOn(t, b, AccessPolicy{}, nil)
	recv(t, f.conns, "the connection")
	never(t, f.conns, "reconnect of a healthy session")
	f.json("/bot/v3/info", tgm{"code": 99991672, "msg": "app disabled"})
	recv(t, f.conns, "a reconnect")
}
