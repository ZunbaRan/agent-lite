package imbridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWeixinAES(t *testing.T) {
	// FIPS-197, appendix C.1, and a whole block of padding after it.
	key, _ := hex.DecodeString("000102030405060708090a0b0c0d0e0f")
	plain, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	ct, err := encryptAESECB(plain, key)
	if err != nil || len(ct) != 32 || hex.EncodeToString(ct[:16]) != "69c4e0d86a7b0430d8cdb78070b4c55a" {
		t.Fatalf("% x %v", ct, err)
	}
	for _, n := range []int{0, 1, 15, 16, 17, 1000} {
		want := bytes.Repeat([]byte{7}, n)
		ct, _ := encryptAESECB(want, key)
		if got, err := decryptAESECB(ct, key); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%d bytes: %v", n, err)
		}
	}
	if _, err := decryptAESECB(ct[:20], key); err == nil {
		t.Fatal("a cut-off file was accepted")
	}
	if _, err := decryptAESECB(ct, plain); err == nil {
		t.Fatal("the wrong key was accepted")
	}
	h := hex.EncodeToString(key)
	for _, s := range []string{h, base64.StdEncoding.EncodeToString(key), base64.StdEncoding.EncodeToString([]byte(h)), base64.RawURLEncoding.EncodeToString(key)} {
		if got, err := parseWeixinAESKey(s); err != nil || !bytes.Equal(got, key) {
			t.Errorf("%q: % x %v", s, got, err)
		}
	}
	if _, err := parseWeixinAESKey("c2hvcnQ="); err == nil || strings.Contains(err.Error(), "c2hv") {
		t.Errorf("short key: %v", err)
	}
}

// fakeWeixin holds scripted answers to getupdates.
type fakeWeixin struct {
	*fakeAPI
	mu    sync.Mutex
	queue []any
	bufs  []string
}

func newFakeWeixin(t *testing.T) *fakeWeixin {
	f := &fakeWeixin{fakeAPI: newFakeAPI(t)}
	f.on("/getupdates", func(w http.ResponseWriter, c apiCall) {
		f.mu.Lock()
		s, _ := c.Body["get_updates_buf"].(string)
		f.bufs = append(f.bufs, s)
		var out any = tgm{"ret": 0, "msgs": []any{}}
		if len(f.queue) > 0 {
			out, f.queue = f.queue[0], f.queue[1:]
		}
		f.mu.Unlock()
		writeJSON(w, 200, out)
	})
	f.json("/sendmessage", tgm{"ret": 0})
	f.json("/getconfig", tgm{"ret": 0, "typing_ticket": "tt"})
	f.json("/sendtyping", tgm{"ret": 0})
	return f
}

func (f *fakeWeixin) push(v ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, v...)
}

func (f *fakeWeixin) firstBuf(t *testing.T) string {
	t.Helper()
	eventually(t, "a poll", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.bufs) > 0
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bufs[0]
}

// bridge is logged in as the bot "bot1", scanned by "owner".
func (f *fakeWeixin) bridge(t *testing.T, cfg WeChatConfig) *WeixinBridge {
	t.Helper()
	if cfg.CredentialsPath == "" {
		cfg.CredentialsPath = filepath.Join(t.TempDir(), "wx.json")
		raw, _ := json.Marshal(WeixinCredentials{BotToken: "wxtoken", BaseURL: f.URL, BotID: "bot1", UserID: "owner"})
		if err := os.WriteFile(cfg.CredentialsPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg.BaseURL = f.URL
	b := NewWeixinBridge(cfg)
	b.cdnBase = f.URL + "/c2c"
	b.debounce, b.mediaWait = 40*time.Millisecond, 100*time.Millisecond
	b.backoffMin, b.backoffMax, b.qrEvery = time.Millisecond, 5*time.Millisecond, time.Millisecond
	return b
}

func wxMsg(id any, from string, items ...tgm) tgm {
	return tgm{"message_id": id, "from_user_id": from, "message_type": 1, "context_token": "ctx-" + from, "item_list": items}
}

func wxSay(s string) tgm { return tgm{"type": 1, "text_item": tgm{"text": s}} }

func TestWeixinQRLogin(t *testing.T) {
	f := newFakeWeixin(t)
	f.json("/get_bot_qrcode", tgm{"ret": 0, "qrcode": "q1", "qrcode_img_content": "https://weixin.example/scan"})
	states := []any{tgm{"status": "wait"}, tgm{"status": "expired"}, tgm{"status": "scaned"},
		tgm{"status": "confirmed", "bot_token": "newtoken", "baseurl": f.URL, "ilink_bot_id": "bot9", "ilink_user_id": "scanner"}}
	f.on("/get_qrcode_status", func(w http.ResponseWriter, _ apiCall) {
		writeJSON(w, 200, states[0])
		states = states[1:]
	})
	path := filepath.Join(t.TempDir(), "sub", "wx.json")
	b := f.bridge(t, WeChatConfig{CredentialsPath: path})
	if err := b.StartChannel(context.Background(), nil); !errors.Is(err, ErrWeixinNotLoggedIn) {
		t.Fatal(err)
	}
	shown := 0
	if err := b.Login(context.Background(), func(q WeixinQR) {
		if shown++; q.Content != "https://weixin.example/scan" {
			t.Errorf("QR %+v", q)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if shown != 2 {
		t.Fatalf("%d codes shown; the expired one should be replaced", shown)
	}
	if q := f.got("/get_bot_qrcode")[0].Query["bot_type"]; len(q) != 1 || q[0] != "3" {
		t.Fatalf("bot_type %q", q)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file %v %v", fi, err)
	}
	// Whoever scanned may talk to the bot, with no allowlist; others not.
	got := make(chan InboundEnvelope, 4)
	f.push(tgm{"ret": 0, "msgs": []tgm{wxMsg(1, "stranger", wxSay("hi")), wxMsg(2, "scanner", wxSay("mine"))}, "get_updates_buf": "b1"})
	startOn(t, f.bridge(t, WeChatConfig{CredentialsPath: path}), AccessPolicy{}, collect(got))
	if e := recv(t, got, "the owner's message"); e.SenderID != "scanner" {
		t.Fatalf("%+v", e)
	}
	never(t, got, "stranger's message")

	// A login that points elsewhere would hand the token over.
	states = []any{tgm{"status": "confirmed", "bot_token": "x", "baseurl": "https://evil.example"}}
	if _, err := b.PollQRStatus(context.Background(), WeixinQR{token: "q"}); err == nil {
		t.Fatal("accepted a foreign server")
	}
}

func TestWeixinCursorFollowsHandling(t *testing.T) {
	f := newFakeWeixin(t)
	f.push(tgm{"ret": 0, "msgs": []tgm{wxMsg(json.Number("18446744073709551615"), "owner", wxSay("work"))}, "get_updates_buf": "after"})
	dir := t.TempDir()
	started := make(chan string, 4)
	newP := func(h Handler) *Pipeline {
		return NewPipeline(PipelineConfig{Handler: h, StateDir: dir, StopGrace: 20 * time.Millisecond, Logf: func(string, ...any) {}})
	}
	// The app stops in the middle of the turn.
	p := newP(func(ctx context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		started <- env.MessageID
		<-ctx.Done()
		return "", ctx.Err()
	})
	b := f.bridge(t, WeChatConfig{})
	p.AddChannel(b, AccessPolicy{}, "")
	if err := b.StartChannel(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if id := recv(t, started, "the turn"); id != "owner:18446744073709551615" {
		t.Fatalf("message id %s lost digits", id)
	}
	if c := p.State(PlatformWeChat, weixinAccount).Cursor("updates"); c != "" {
		t.Fatalf("cursor %q saved during the turn", c)
	}
	_ = b.Close()
	p.Close()

	// It comes again, and then the cursor moves.
	f.mu.Lock()
	f.bufs = nil
	f.mu.Unlock()
	f.push(tgm{"ret": 0, "msgs": []tgm{wxMsg(json.Number("18446744073709551615"), "owner", wxSay("work"))}, "get_updates_buf": "after"})
	p2 := newP(func(_ context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		started <- env.Text
		return "", nil
	})
	b2 := f.bridge(t, WeChatConfig{})
	p2.AddChannel(b2, AccessPolicy{}, "")
	_ = b2.StartChannel(context.Background(), p2)
	defer func() { _ = b2.Close(); p2.Close() }()
	if s := f.firstBuf(t); s != "" {
		t.Fatalf("restarted from %q", s)
	}
	recv(t, started, "the message again")
	eventually(t, "the cursor", func() bool { return p2.State(PlatformWeChat, weixinAccount).Cursor("updates") == "after" })

	// No words of a conversation on disk.
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, _ error) error {
		if raw, _ := os.ReadFile(path); !d.IsDir() && bytes.Contains(raw, []byte("work")) {
			t.Errorf("%s holds message text", path)
		}
		return nil
	})
}

func TestWeixinMergesMediaVoiceAndQuotes(t *testing.T) {
	f := newFakeWeixin(t)
	key := []byte("0123456789abcdef")
	ct, _ := encryptAESECB([]byte("JPEG"), key)
	f.on("/c2c/download", func(w http.ResponseWriter, _ apiCall) { _, _ = w.Write(ct) })
	pic := tgm{"type": 2, "image_item": tgm{"aeskey": hex.EncodeToString(key), "media": tgm{"encrypt_query_param": "p"}}}
	f.push(
		tgm{"ret": 0, "msgs": []tgm{wxMsg(1, "owner", pic)}, "get_updates_buf": "1"},
		tgm{"ret": 0, "msgs": []tgm{wxMsg(2, "owner", wxSay("what is this?"))}, "get_updates_buf": "2"},
	)
	got := make(chan InboundEnvelope, 4)
	b := f.bridge(t, WeChatConfig{})
	b.mediaWait = 3 * time.Second
	startOn(t, b, AccessPolicy{}, collect(got))
	e := recv(t, got, "the merged message")
	if e.Text != "what is this?" || len(e.Attachments) != 1 || string(e.Attachments[0].Data) != "JPEG" {
		t.Fatalf("%+v", e)
	}
	// A quote by id alone is restored from what was seen; a voice comes with
	// WeChat's own transcript.
	f.push(tgm{"ret": 0, "msgs": []tgm{wxMsg(3, "owner",
		tgm{"type": 3, "voice_item": tgm{"text": "tell me more"}, "ref_msg": tgm{"message_item": tgm{"type": 1, "msg_id": 2}}})}, "get_updates_buf": "3"})
	e = recv(t, got, "the voice message")
	if e.Text != "tell me more" || e.QuoteText != "what is this?" || e.Attachments[0].Transcript != "tell me more" {
		t.Fatalf("%+v", e)
	}
	never(t, got, "extra message")
}

func TestWeixinSending(t *testing.T) {
	f := newFakeWeixin(t)
	b := f.bridge(t, WeChatConfig{})
	secret := filepath.Join(t.TempDir(), "secret.png")
	_ = os.WriteFile(secret, []byte("private"), 0o600)
	got := make(chan InboundEnvelope, 1)
	f.push(tgm{"ret": 0, "msgs": []tgm{wxMsg(1, "owner", wxSay("hi"))}, "get_updates_buf": "1"})
	startOn(t, b, AccessPolicy{}, func(_ context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		got <- env
		return "**See** " + secret + " and ![x](" + secret + ")\n" + strings.Repeat("long text ", 300), nil
	})
	recv(t, got, "the message")
	eventually(t, "both parts", func() bool { return len(f.got("/sendmessage")) == 2 })
	time.Sleep(20 * time.Millisecond)
	if len(f.got("/getuploadurl")) != 0 {
		t.Fatal("a path in the answer was uploaded")
	}
	msg := f.got("/sendmessage")[0].Body["msg"].(tgm)
	text := msg["item_list"].([]any)[0].(tgm)["text_item"].(tgm)["text"].(string)
	if msg["context_token"] != "ctx-owner" || strings.Contains(text, "**") {
		t.Fatalf("%v %q", msg["context_token"], text)
	}
	if h := f.got("/sendmessage")[0].Header.Get("Authorization"); h != "Bearer wxtoken" {
		t.Fatalf("Authorization %q", h)
	}

	// A file the caller hands over goes up encrypted.
	var up []byte
	var hexKey string
	f.on("/getuploadurl", func(w http.ResponseWriter, c apiCall) {
		hexKey = c.Body["aeskey"].(string)
		writeJSON(w, 200, tgm{"ret": 0, "upload_param": "up"})
	})
	f.on("/c2c/upload", func(w http.ResponseWriter, c apiCall) {
		up = c.Raw
		w.Header().Set("X-Encrypted-Param", "stored")
	})
	r := b.SendMedia(context.Background(), "owner", Attachment{Kind: AttachmentImage, Name: "a.png", Data: []byte("PNGDATA")})
	key, _ := hex.DecodeString(hexKey)
	plain, err := decryptAESECB(up, key)
	if r.Outcome != SendOutcomeSent || err != nil || string(plain) != "PNGDATA" {
		t.Fatalf("%+v %q %v", r, plain, err)
	}
	if r := b.SendMedia(context.Background(), "owner", Attachment{LocalPath: secret}); r.Outcome != SendOutcomeFailed {
		t.Fatal("a path alone was enough to send a file")
	}
	// An old context token is dropped once.
	n := len(f.got("/sendmessage"))
	f.on("/sendmessage", func(w http.ResponseWriter, c apiCall) {
		ret := 0
		if c.Body["msg"].(tgm)["context_token"] != "" {
			ret = -2
		}
		writeJSON(w, 200, tgm{"ret": ret})
	})
	if r := b.SendText(context.Background(), "owner", "x"); r.Outcome != SendOutcomeSent || len(f.got("/sendmessage")) != n+2 {
		t.Fatalf("%+v", r)
	}
}

func TestWeixinExpiredSessionPauses(t *testing.T) {
	f := newFakeWeixin(t)
	f.push(tgm{"ret": -14, "errmsg": "session timeout"})
	b := f.bridge(t, WeChatConfig{})
	startOn(t, b, AccessPolicy{}, nil)
	eventually(t, "the notice", func() bool { return b.ChannelStatus().LastError != "" })
	time.Sleep(50 * time.Millisecond)
	if n := len(f.got("/getupdates")); n != 1 || b.ChannelStatus().Connected {
		t.Fatalf("%d polls with a dead session", n)
	}
	// Scanning again ends the pause.
	f.json("/get_qrcode_status", tgm{"status": "confirmed", "bot_token": "fresh", "baseurl": f.URL, "ilink_bot_id": "bot1", "ilink_user_id": "owner"})
	if _, err := b.PollQRStatus(context.Background(), WeixinQR{token: "q"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "polling with the new login", func() bool {
		c := f.got("/getupdates")
		return c[len(c)-1].Header.Get("Authorization") == "Bearer fresh"
	})
}

func TestWeixinLoginWithAnotherBotStartsOver(t *testing.T) {
	f := newFakeWeixin(t)
	f.push(tgm{"ret": 0, "msgs": []tgm{wxMsg(1, "owner", wxSay("slow"))}, "get_updates_buf": "old-bot"})
	started, release := make(chan struct{}), make(chan struct{})
	b := f.bridge(t, WeChatConfig{})
	p := startOn(t, b, AccessPolicy{}, func(context.Context, InboundEnvelope, *Turn) (string, error) {
		close(started)
		<-release
		return "", nil
	})
	recv(t, started, "the turn")
	f.json("/get_qrcode_status", tgm{"status": "confirmed", "bot_token": "t2", "baseurl": f.URL, "ilink_bot_id": "bot2", "ilink_user_id": "second"})
	if _, err := b.PollQRStatus(context.Background(), WeixinQR{token: "q"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the new bot's first poll", func() bool {
		c := f.got("/getupdates")
		last := c[len(c)-1]
		return last.Header.Get("Authorization") == "Bearer t2" && last.Body["get_updates_buf"] == ""
	})
	close(release)
	time.Sleep(30 * time.Millisecond)
	st := p.State(PlatformWeChat, weixinAccount)
	if c := st.Cursor("updates"); c != "" || st.IsOwner("owner") || !st.IsOwner("second") {
		t.Fatalf("cursor %q, old owner %v, new owner %v", c, st.IsOwner("owner"), st.IsOwner("second"))
	}
}
