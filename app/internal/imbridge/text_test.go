package imbridge

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestIsSilentReply(t *testing.T) {
	for _, s := range []string{"NO_REPLY", " silent_reply\n", "**NO_REPLY**", "`NO_REPLY`.", "（NO_REPLY）。"} {
		if !IsSilentReply(s) {
			t.Errorf("%q should be silent", s)
		}
	}
	for _, s := range []string{"", "NO_REPLY needed here", "I'd say NO_REPLY", "no reply"} {
		if IsSilentReply(s) {
			t.Errorf("%q should not be silent", s)
		}
	}
	for s, want := range map[string]bool{"": true, "NO": true, "**SILENT_": true, "NO_REPLY": true, "No, because": false, "Hi": false} {
		if maybeSilentPrefix(s) != want {
			t.Errorf("maybeSilentPrefix(%q) != %v", s, want)
		}
	}
}

func TestSplitMarkdown(t *testing.T) {
	code := "Intro\n```go\n" + strings.Repeat("x := \"😀\" // line\n", 300) + "```\nEnd"
	for name, width := range map[string]func(rune) int{"utf16": utf16Width, "bytes": byteWidth} {
		parts := splitMarkdown(code, 1000, width)
		if len(parts) < 5 {
			t.Fatalf("%s: %d parts", name, len(parts))
		}
		joined := 0
		for i, p := range parts {
			if w := textWidth(p, width); w > 1000 {
				t.Errorf("%s: part %d is %d units", name, i, w)
			}
			if m, _ := openFence(p); m != "" {
				t.Errorf("%s: part %d leaves its code block open", name, i)
			}
			if i > 0 && !strings.HasPrefix(p, "```go\n") {
				t.Errorf("%s: part %d does not reopen the block: %.20q", name, i, p)
			}
			joined += strings.Count(p, "x := ")
		}
		if joined != 300 {
			t.Errorf("%s: %d of 300 lines arrived", name, joined)
		}
	}
	// No place to cut, and no rune to break.
	for _, p := range splitMarkdown(strings.Repeat("😀", 1000), 101, utf16Width) {
		if strings.ContainsRune(p, '\uFFFD') || textWidth(p, utf16Width) > 101 {
			t.Fatalf("bad part %q", p)
		}
	}
	if len(splitMarkdown(" \n", 10, utf16Width)) != 0 {
		t.Fatal("blank text makes no message")
	}
}

func TestRedactError(t *testing.T) {
	tok := "123:AAsecret"
	err := fmt.Errorf("telegram getMe: %w", &url.Error{Op: "Post", URL: "https://api.telegram.org/bot" + tok + "/getMe", Err: errors.New("no route to " + tok)})
	got := redactError(err, tok)
	if strings.Contains(got.Error(), "secret") || strings.Contains(got.Error(), "https://") {
		t.Fatalf("leaked: %v", got)
	}
	var ue *url.Error
	if errors.As(got, &ue) {
		t.Fatal("the URL is still reachable by unwrapping")
	}
}

func TestTrustedHost(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://api.dingtalk.com/x":            true,
		"https://dingtalk.com":                  true,
		"http://api.dingtalk.com":               false,
		"https://evildingtalk.com":              false,
		"https://api.dingtalk.com.evil.example": false,
		"https://dingtalk.com@evil.example/":    false,
		"http://127.0.0.1:9/hook":               true, // the configured base
		"http://127.0.0.1:10/hook":              false,
		"":                                      false,
	} {
		if got := trustedHost(raw, "http://127.0.0.1:9", "dingtalk.com"); got != want {
			t.Errorf("%q: %v", raw, got)
		}
	}
}

func TestVerifyWebhook(t *testing.T) {
	now := time.Unix(1_790_000_000, 0)
	ts := strconv.FormatInt(now.Unix(), 10)
	body := `{"a":1}`
	sum := func(key, msg string) []byte {
		m := hmac.New(sha256.New, []byte(key))
		m.Write([]byte(msg))
		return m.Sum(nil)
	}
	const plain = "0123456789abcdef"
	svix := "whsec_" + base64.StdEncoding.EncodeToString([]byte(plain))
	for kind, c := range map[string]struct {
		secret, other string
		h             map[string]string
		timed         bool
	}{
		WebhookHMAC:   {plain, "x", map[string]string{"X-Agent-Lite-Signature": SignWebhook(plain, []byte(body))}, false},
		WebhookGitHub: {plain, "x", map[string]string{"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(sum(plain, body))}, false},
		WebhookStripe: {plain, "x", map[string]string{"Stripe-Signature": "t=" + ts + ",v1=" + hex.EncodeToString(sum(plain, ts+"."+body))}, true},
		WebhookSlack: {plain, "x", map[string]string{"X-Slack-Request-Timestamp": ts,
			"X-Slack-Signature": "v0=" + hex.EncodeToString(sum(plain, "v0:"+ts+":"+body))}, true},
		WebhookStandard: {svix, "whsec_b3RoZXI=", map[string]string{"Webhook-Id": "m1", "Webhook-Timestamp": ts,
			"Webhook-Signature": "v1," + base64.StdEncoding.EncodeToString(sum(plain, "m1."+ts+"."+body))}, true},
		WebhookToken: {plain, "x", map[string]string{"Authorization": "Bearer " + plain}, false},
	} {
		h := http.Header{}
		for k, v := range c.h {
			h.Set(k, v)
		}
		verify := func(secret string, h http.Header, body string, at time.Time) error {
			return VerifyWebhook(kind, secret, h, url.Values{}, []byte(body), at)
		}
		if err := verify(c.secret, h, body, now); err != nil {
			t.Errorf("%s: a good delivery was refused: %v", kind, err)
		}
		if verify(c.other, h, body, now) == nil {
			t.Errorf("%s: another secret passed", kind)
		}
		if verify("", h, body, now) == nil || verify("", http.Header{}, body, now) == nil {
			t.Errorf("%s: passed without a secret", kind)
		}
		if verify(c.secret, http.Header{}, body, now) == nil {
			t.Errorf("%s: passed without a signature", kind)
		}
		if kind != WebhookToken && verify(c.secret, h, body+" ", now) == nil {
			t.Errorf("%s: a changed body passed", kind)
		}
		if err := verify(c.secret, h, body, now.Add(time.Hour)); c.timed && !errors.Is(err, ErrWebhookStale) {
			t.Errorf("%s: a replay an hour later: %v", kind, err)
		}
	}
	if VerifyWebhook("made-up", "s", http.Header{}, url.Values{}, []byte(body), now) == nil {
		t.Error("an unknown kind passed")
	}
}
