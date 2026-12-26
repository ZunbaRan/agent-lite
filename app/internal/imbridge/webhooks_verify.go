package imbridge

// Ported from Alma (server-go/internal/webhooks/verify.go), with the header
// names of this app added.
// MIT License, Copyright (c) 2025-2026 yetone.

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"hash"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Verify kinds: how a sender proves a delivery is theirs.
const (
	WebhookHMAC     = "hmac"     // X-Agent-Lite-Signature, X-Alma-Signature (or X-Hub-Signature-256, X-Signature-256): sha256=<hex HMAC of the body>
	WebhookGitHub   = "github"   // X-Hub-Signature-256
	WebhookStripe   = "stripe"   // Stripe-Signature: t=…,v1=…
	WebhookSlack    = "slack"    // X-Slack-Signature + X-Slack-Request-Timestamp
	WebhookStandard = "standard" // Standard Webhooks / Svix: webhook-id, webhook-timestamp, webhook-signature
	WebhookToken    = "token"    // the secret itself: Authorization: Bearer, X-Agent-Lite-Token, X-Alma-Token, X-Gitlab-Token or ?token=
)

// WebhookKinds lists the verify kinds, the default first.
var WebhookKinds = []string{WebhookHMAC, WebhookGitHub, WebhookStripe, WebhookSlack, WebhookStandard, WebhookToken}

// WebhookTolerance is how far a signed timestamp may be from now (Stripe's,
// Slack's and Standard Webhooks' own default): an old delivery replayed
// later is refused.
const WebhookTolerance = 5 * time.Minute

var (
	ErrWebhookNoSignature  = errors.New("missing signature")
	ErrWebhookBadSignature = errors.New("signature does not match")
	ErrWebhookStale        = errors.New("timestamp outside the 5-minute window")
)

func webhookMAC(h func() hash.Hash, key []byte, parts ...string) []byte {
	m := hmac.New(h, key)
	for _, p := range parts {
		m.Write([]byte(p))
	}
	return m.Sum(nil)
}

// sameWebhookSig compares a hex (or base64) signature with sum in constant time.
func sameWebhookSig(sig string, sum []byte) bool {
	sig = strings.TrimSpace(sig)
	if b, err := hex.DecodeString(sig); err == nil && len(b) == len(sum) {
		return hmac.Equal(b, sum)
	}
	if b, err := base64.StdEncoding.DecodeString(sig); err == nil && len(b) == len(sum) {
		return hmac.Equal(b, sum)
	}
	return false
}

func freshWebhook(ts string, now time.Time) error {
	n, err := strconv.ParseInt(strings.TrimSpace(ts), 10, 64)
	if err != nil {
		return ErrWebhookNoSignature
	}
	d := now.Sub(time.Unix(n, 0))
	if d < -WebhookTolerance || d > WebhookTolerance {
		return ErrWebhookStale
	}
	return nil
}

// VerifyWebhook checks a delivery against the trigger's secret.
func VerifyWebhook(kind, secret string, h http.Header, q url.Values, body []byte, now time.Time) error {
	if secret == "" {
		return errors.New("trigger has no secret")
	}
	key := []byte(secret)
	switch kind {
	case WebhookGitHub, WebhookHMAC, "":
		names := []string{"X-Hub-Signature-256"}
		if kind != WebhookGitHub {
			names = []string{"X-Agent-Lite-Signature", "X-Alma-Signature", "X-Hub-Signature-256", "X-Signature-256", "X-Signature"}
		}
		for _, n := range names {
			v := h.Get(n)
			if v == "" {
				continue
			}
			if rest, ok := strings.CutPrefix(v, "sha1="); ok && kind != WebhookGitHub {
				if sameWebhookSig(rest, webhookMAC(sha1.New, key, string(body))) {
					return nil
				}
				return ErrWebhookBadSignature
			}
			v = strings.TrimPrefix(v, "sha256=")
			if sameWebhookSig(v, webhookMAC(sha256.New, key, string(body))) {
				return nil
			}
			return ErrWebhookBadSignature
		}
		return ErrWebhookNoSignature
	case WebhookStripe:
		v := h.Get("Stripe-Signature")
		if v == "" {
			return ErrWebhookNoSignature
		}
		var ts string
		var sigs []string
		for _, f := range strings.Split(v, ",") {
			k, val, _ := strings.Cut(strings.TrimSpace(f), "=")
			switch k {
			case "t":
				ts = val
			case "v1":
				sigs = append(sigs, val)
			}
		}
		if ts == "" || len(sigs) == 0 {
			return ErrWebhookNoSignature
		}
		sum := webhookMAC(sha256.New, key, ts, ".", string(body))
		for _, s := range sigs {
			if sameWebhookSig(s, sum) {
				return freshWebhook(ts, now)
			}
		}
		return ErrWebhookBadSignature
	case WebhookSlack:
		ts, sig := h.Get("X-Slack-Request-Timestamp"), h.Get("X-Slack-Signature")
		if ts == "" || sig == "" {
			return ErrWebhookNoSignature
		}
		if !sameWebhookSig(strings.TrimPrefix(sig, "v0="), webhookMAC(sha256.New, key, "v0:", ts, ":", string(body))) {
			return ErrWebhookBadSignature
		}
		return freshWebhook(ts, now)
	case WebhookStandard:
		get := func(n string) string {
			if v := h.Get("Webhook-" + n); v != "" {
				return v
			}
			return h.Get("Svix-" + n)
		}
		id, ts, sig := get("Id"), get("Timestamp"), get("Signature")
		if id == "" || ts == "" || sig == "" {
			return ErrWebhookNoSignature
		}
		k := key
		if b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_")); err == nil && strings.HasPrefix(secret, "whsec_") {
			k = b
		}
		sum := webhookMAC(sha256.New, k, id, ".", ts, ".", string(body))
		for _, s := range strings.Fields(sig) {
			if v, ok := strings.CutPrefix(s, "v1,"); ok && sameWebhookSig(v, sum) {
				return freshWebhook(ts, now)
			}
		}
		return ErrWebhookBadSignature
	case WebhookToken:
		got := ""
		if a := h.Get("Authorization"); a != "" {
			got = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(a, "Bearer "), "bearer "))
		}
		for _, n := range []string{"X-Agent-Lite-Token", "X-Alma-Token", "X-Gitlab-Token", "X-Webhook-Token"} {
			if got == "" {
				got = h.Get(n)
			}
		}
		if got == "" {
			got = q.Get("token")
		}
		if got == "" {
			return ErrWebhookNoSignature
		}
		if subtle.ConstantTimeCompare([]byte(got), key) == 1 {
			return nil
		}
		return ErrWebhookBadSignature
	}
	return errors.New("unknown verify kind " + kind)
}

// SignWebhook is what a sender of the default kind puts in X-Agent-Lite-Signature.
func SignWebhook(secret string, body []byte) string {
	return "sha256=" + hex.EncodeToString(webhookMAC(sha256.New, []byte(secret), string(body)))
}
