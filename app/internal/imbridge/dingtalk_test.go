package imbridge

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fakeDing struct {
	*fakeAPI
	conns chan *wsConn
}

func newFakeDing(t *testing.T) *fakeDing {
	f := &fakeDing{newFakeAPI(t), make(chan *wsConn, 4)}
	over := make(chan struct{})
	t.Cleanup(func() { close(over) })
	f.json("/gateway/connections/open", tgm{"endpoint": f.wsURL("/stream"), "ticket": "t/1"})
	f.ws("/stream", func(c *wsConn, r apiCall) {
		if r.Query["ticket"][0] != "t/1" {
			t.Errorf("ticket %q", r.Query["ticket"])
		}
		f.conns <- c
		<-over
	})
	f.json("/oauth2/accessToken", tgm{"accessToken": "at", "expireIn": 7200})
	f.json("/groupMessages/send", tgm{"processQueryKey": "k"})
	f.json("/oToMessages/batchSend", tgm{"processQueryKey": "k"})
	f.json("/hook", tgm{"errcode": 0, "errmsg": "ok"})
	return f
}

func (f *fakeDing) bridge() *DingTalkBridge {
	b := NewDingTalkBridge(DingTalkConfig{ClientID: "ding1", ClientSecret: "dingsecret", APIBase: f.URL})
	b.backoffMin, b.backoffMax = time.Millisecond, 5*time.Millisecond
	return b
}

func dingCallback(id string, more tgm) tgm {
	m := tgm{"msgId": id, "msgtype": "text", "conversationId": "cid", "conversationType": "1", "senderId": "$u", "senderStaffId": "staff1", "robotCode": "ding1"}
	for k, v := range more {
		m[k] = v
	}
	raw, _ := json.Marshal(m)
	return tgm{"type": "CALLBACK", "headers": tgm{"topic": dingTopicMessage, "messageId": "f" + id}, "data": string(raw)}
}

func readDing(t *testing.T, c *wsConn) (f struct {
	Code    int               `json:"code"`
	Headers map[string]string `json:"headers"`
	Data    string            `json:"data"`
}) {
	t.Helper()
	_ = c.rwc.(interface{ SetReadDeadline(time.Time) error }).SetReadDeadline(time.Now().Add(5 * time.Second))
	_, raw, err := c.Read()
	if err != nil || json.Unmarshal(raw, &f) != nil {
		t.Fatalf("%s %v", raw, err)
	}
	return f
}

func TestDingTalkStream(t *testing.T) {
	f := newFakeDing(t)
	got := make(chan InboundEnvelope, 8)
	startOn(t, f.bridge(), AccessPolicy{Users: []string{"staff1"}}, func(_ context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		got <- env
		if env.Text == "quiet" {
			return "NO_REPLY", nil
		}
		return "## Hello\nthere", nil
	})
	c := recv(t, f.conns, "the stream")
	if o := f.got("/connections/open")[0].Body; o["clientId"] != "ding1" || !strings.Contains(string(f.got("/connections/open")[0].Raw), dingTopicMessage) {
		t.Fatalf("open %v", o)
	}
	c.sendJSON(tgm{"type": "SYSTEM", "headers": tgm{"topic": "ping", "messageId": "p"}, "data": `{"opaque":"xyz"}`})
	if r := readDing(t, c); r.Code != 200 || r.Data != `{"opaque":"xyz"}` {
		t.Fatalf("pong %+v", r)
	}
	hook := tgm{"text": tgm{"content": " hi "}, "sessionWebhook": f.URL + "/hook", "sessionWebhookExpiredTime": time.Now().Add(time.Hour).UnixMilli()}
	c.sendJSON(dingCallback("1", hook))
	if r := readDing(t, c); r.Code != 200 || r.Headers["messageId"] != "f1" {
		t.Fatalf("answer %+v", r)
	}
	if e := recv(t, got, "the message"); e.Text != "hi" || e.IsGroup || e.ChatID != "staff1" {
		t.Fatalf("%+v", e)
	}
	eventually(t, "the reply", func() bool { return len(f.got("/hook")) == 1 })
	md := f.got("/hook")[0].Body["markdown"].(tgm)
	if md["title"] != "Hello" || md["text"] != "## Hello\nthere" {
		t.Fatalf("%v", md)
	}
	if len(f.got("/batchSend")) != 0 {
		t.Fatal("answered twice")
	}
	// Repeated, from a stranger, silent.
	c.sendJSON(dingCallback("1", hook))
	c.sendJSON(dingCallback("2", tgm{"senderStaffId": "other", "text": tgm{"content": "hi"}, "sessionWebhook": f.URL + "/hook"}))
	c.sendJSON(dingCallback("3", tgm{"text": tgm{"content": "quiet"}, "sessionWebhook": f.URL + "/hook"}))
	if e := recv(t, got, "the third message"); e.MessageID != "3" {
		t.Fatalf("%+v", e)
	}
	// A voice message in a group, long after its webhook died.
	c.sendJSON(dingCallback("4", tgm{"msgtype": "audio", "conversationType": "2", "content": tgm{"recognition": "spoken words", "downloadCode": "d"},
		"sessionWebhook": f.URL + "/hook", "sessionWebhookExpiredTime": 1000}))
	if e := recv(t, got, "the voice message"); e.Text != "spoken words" || e.Attachments[0].Transcript != "spoken words" || !e.IsGroup || e.ChatID != "cid" {
		t.Fatalf("%+v", e)
	}
	eventually(t, "the reply by the robot API", func() bool { return len(f.got("/groupMessages/send")) == 1 })
	r := f.got("/groupMessages/send")[0]
	if r.Body["openConversationId"] != "cid" || r.Header.Get("X-Acs-Dingtalk-Access-Token") != "at" {
		t.Fatalf("%v", r.Body)
	}
	if n := len(f.got("/hook")); n != 1 {
		t.Fatalf("%d posts to the webhook; silence or a dead hook was used", n)
	}
	// Told to go, it comes back.
	c.sendJSON(tgm{"type": "SYSTEM", "headers": tgm{"topic": "disconnect"}})
	recv(t, f.conns, "a new stream")
}

func TestDingTalkSending(t *testing.T) {
	f := newFakeDing(t)
	b := f.bridge()
	env := InboundEnvelope{ChatID: "staff1", RawMeta: map[string]string{"session_webhook": f.URL + "/hook"}}
	long := "```py\n" + strings.Repeat("print('你好')\n", 700) + "```"
	if r := b.SendReply(context.Background(), env, long); r.Outcome != SendOutcomeSent {
		t.Fatalf("%+v", r)
	}
	for i, c := range f.got("/hook") {
		s := c.Body["markdown"].(tgm)["text"].(string)
		if m, _ := openFence(s); len(s) > dingPartBytes || m != "" {
			t.Fatalf("part %d: %d bytes, open fence %q", i, len(s), m)
		}
	}
	// The webhook refuses: the robot API delivers. It breaks off: nothing is
	// sent twice.
	f.json("/hook", tgm{"errcode": 300001, "errmsg": "expired"})
	if r := b.SendReply(context.Background(), env, "x"); r.Outcome != SendOutcomeSent || len(f.got("/batchSend")) != 1 {
		t.Fatalf("%+v", r)
	}
	f.on("/hook", func(w http.ResponseWriter, _ apiCall) { w.WriteHeader(504) })
	if r := b.SendReply(context.Background(), env, "x"); r.Outcome != SendOutcomeUnknown || len(f.got("/batchSend")) != 1 {
		t.Fatalf("%+v", r)
	}
	// A webhook somewhere else is not used.
	env.RawMeta["session_webhook"] = "https://evil.example/hook"
	if r := b.SendReply(context.Background(), env, "x"); r.Outcome != SendOutcomeSent || len(f.got("/batchSend")) != 2 {
		t.Fatalf("%+v", r)
	}
	// An expired token is renewed.
	f.on("/oToMessages/batchSend", func(w http.ResponseWriter, _ apiCall) {
		f.json("/oToMessages/batchSend", tgm{})
		writeJSON(w, 401, tgm{"code": "InvalidAuthentication", "message": "dingsecret"})
	})
	if r := b.SendReply(context.Background(), env, "x"); r.Outcome != SendOutcomeSent || len(f.got("/accessToken")) != 2 {
		t.Fatalf("%+v after %s tokens", r, strconv.Itoa(len(f.got("/accessToken"))))
	}
}

func TestDingTalkDownloadsPictures(t *testing.T) {
	f := newFakeDing(t)
	f.json("/messageFiles/download", tgm{"downloadUrl": f.URL + "/pic"})
	f.on("/pic", func(w http.ResponseWriter, c apiCall) {
		if c.Header.Get("X-Acs-Dingtalk-Access-Token") != "" {
			t.Error("the token went to the file host")
		}
		_, _ = w.Write([]byte("PNG"))
	})
	got := make(chan InboundEnvelope, 1)
	startOn(t, f.bridge(), AccessPolicy{Users: []string{"staff1"}}, collect(got))
	c := recv(t, f.conns, "the stream")
	c.sendJSON(dingCallback("1", tgm{"msgtype": "richText", "content": tgm{"richText": []tgm{{"text": "look"}, {"type": "picture", "downloadCode": "dc"}}}}))
	if e := recv(t, got, "the picture"); e.Text != "look" || len(e.Attachments) != 1 || string(e.Attachments[0].Data) != "PNG" {
		t.Fatalf("%+v", e)
	}
	if b := f.got("/messageFiles/download")[0].Body; b["downloadCode"] != "dc" || b["robotCode"] != "ding1" {
		t.Fatalf("%v", b)
	}
}
