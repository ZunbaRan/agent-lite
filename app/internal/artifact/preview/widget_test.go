package preview

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

var grantTokenPattern = regexp.MustCompile(`__grantToken="([A-Za-z0-9_-]{32})"`)

func extractPromptToken(t *testing.T, htmlBody string) string {
	t.Helper()
	m := grantTokenPattern.FindStringSubmatch(htmlBody)
	if len(m) != 2 {
		t.Fatalf("expected 32-char cryptographic __grantToken in widget HTML, got:\n%s", htmlBody)
	}
	return m[1]
}

func (s *testServer) postWidgetPrompt(t *testing.T, token, origin, host, rawBody string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.Origin()+widgetPromptPath, strings.NewReader(rawBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(widgetGrantHeader, token)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if host != "" {
		req.Host = host
	}
	res, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b), res.Header
}

func TestWidgetGrantCSPAndBootstrapInjection(t *testing.T) {
	s := server(t)

	// 1. Without SetPromptHandler, GrantInteractiveHTML stays strictly on playgroundCSP (connect-src 'none').
	plainURL, err := s.GrantInteractiveHTML("<div>plain</div>", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	plainBody, plainHdr := s.request(t, http.MethodGet, plainURL, "", http.StatusOK)
	if !strings.Contains(plainHdr.Get("Content-Security-Policy"), "connect-src 'none'") {
		t.Fatalf("expected connect-src 'none' without prompt handler, got %q", plainHdr.Get("Content-Security-Policy"))
	}
	if strings.Contains(plainBody, "window.sendPrompt") {
		t.Fatalf("did not expect window.sendPrompt without prompt handler")
	}

	// 2. With SetPromptHandler configured, GrantInteractiveHTML upgrades to widgetCSP + per-grant bootstrap.
	var received []string
	s.SetPromptHandler(func(p string) error {
		received = append(received, p)
		return nil
	})

	userHTML := "<!DOCTYPE html><html><body><button onclick=\"window.sendPrompt('hello')\">Ask</button></body></html>"
	widgetURL, err := s.GrantInteractiveHTML(userHTML, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	body, hdr := s.request(t, http.MethodGet, widgetURL, "", http.StatusOK)

	gotCSP := hdr.Get("Content-Security-Policy")
	wantCSP := strings.Replace(playgroundCSP, "connect-src 'none'", "connect-src 'self'", 1)
	if gotCSP != wantCSP {
		t.Fatalf("widgetCSP mismatch:\n got: %s\nwant: %s", gotCSP, wantCSP)
	}
	for _, rule := range []string{"default-src 'none'", "connect-src 'self'", "object-src 'none'", "frame-src about:", "sandbox allow-scripts"} {
		if !strings.Contains(gotCSP, rule) {
			t.Fatalf("widgetCSP missing required directive %q: %s", rule, gotCSP)
		}
	}

	// Bootstrap must keep <!DOCTYPE html> first and inject <script> strictly before user content.
	if !strings.HasPrefix(body, "<!DOCTYPE html>") {
		t.Fatalf("expected <!DOCTYPE html> preserved at start, got: %.80s", body)
	}
	scriptIdx := strings.Index(body, "window.sendPrompt = async function(text)")
	userIdx := strings.Index(body, "<button onclick=")
	if scriptIdx < 0 || userIdx < 0 || scriptIdx >= userIdx {
		t.Fatalf("expected bootstrap <script> before user HTML (scriptIdx=%d userIdx=%d)", scriptIdx, userIdx)
	}
	for _, snippet := range []string{
		"typeof text !== 'string'",
		"text.trim()",
		"4000",
		"!(navigator.userActivation && navigator.userActivation.isActive)",
		"__alAwaitHostEvents",
		"1200",
		`fetch("/__agentlite/widget-prompt"`,
		`"X-AgentLite-Grant"`,
		"ResizeObserver",
		"document.documentElement.scrollHeight",
		"window.__agentLiteContentHeight",
	} {
		if !strings.Contains(body, snippet) {
			t.Fatalf("bootstrap script missing %q", snippet)
		}
	}
	if strings.Contains(body, "__agentLiteTestBypassActivation") {
		t.Fatalf("production bootstrap must never include __agentLiteTestBypassActivation bypass backdoor")
	}

	tok := extractPromptToken(t, body)
	urlToken := strings.TrimPrefix(widgetURL, s.Origin()+"/r/")
	if tok == urlToken {
		t.Fatalf("promptToken must be distinct from URL resource token")
	}

	status, resp, _ := s.postWidgetPrompt(t, tok, "null", "", `{"prompt":"  explain Q4 margin  "}`)
	if status != http.StatusOK || len(received) != 1 || received[0] != "explain Q4 margin" {
		t.Fatalf("expected 200 and trimmed prompt, got status=%d resp=%q received=%v", status, resp, received)
	}
}

func TestWidgetPromptNonceSecurityExpiryAndRateLimit(t *testing.T) {
	s := server(t)
	other := server(t)

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	s.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var mu sync.Mutex
	var prompts []string
	var callbackErr error
	s.SetPromptHandler(func(p string) error {
		mu.Lock()
		defer mu.Unlock()
		if callbackErr != nil {
			return callbackErr
		}
		prompts = append(prompts, p)
		return nil
	})
	other.SetPromptHandler(func(string) error { return nil })

	// Unique nonces across 32 grants.
	seenTokens := map[string]bool{}
	var activeToken, urlResourceToken string
	for i := range 32 {
		u, err := s.GrantInteractiveHTML("<div>w</div>", 2*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := s.request(t, http.MethodGet, u, "", http.StatusOK)
		pt := extractPromptToken(t, b)
		if seenTokens[pt] {
			t.Fatalf("duplicate promptToken generated at %d: %s", i, pt)
		}
		seenTokens[pt] = true
		activeToken = pt
		urlResourceToken = strings.TrimPrefix(u, s.Origin()+"/r/")
	}

	// 1. CORS preflight: opaque sandbox Origin "null" succeeds; external Origin is rejected 403.
	optReq, _ := http.NewRequest(http.MethodOptions, s.Origin()+widgetPromptPath, nil)
	optReq.Header.Set("Origin", "null")
	optRes, err := s.client.Do(optReq)
	if err != nil {
		t.Fatal(err)
	}
	optRes.Body.Close()
	if optRes.StatusCode != http.StatusNoContent || optRes.Header.Get("Access-Control-Allow-Origin") != "null" {
		t.Fatalf("expected 204 CORS preflight for Origin: null, got %d %v", optRes.StatusCode, optRes.Header)
	}

	evilOpt, _ := http.NewRequest(http.MethodOptions, s.Origin()+widgetPromptPath, nil)
	evilOpt.Header.Set("Origin", "https://evil.invalid")
	evilRes, err := s.client.Do(evilOpt)
	if err != nil {
		t.Fatal(err)
	}
	evilRes.Body.Close()
	if evilRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for external CORS preflight, got %d", evilRes.StatusCode)
	}

	// 2. Method, Host, Origin, missing/wrong/cross-server/URL-token guards.
	s.request(t, http.MethodGet, s.Origin()+widgetPromptPath, "", http.StatusMethodNotAllowed)
	if code, _, _ := s.postWidgetPrompt(t, activeToken, "", "evil.invalid", `{"prompt":"hi"}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 on spoofed Host, got %d", code)
	}
	if code, _, _ := s.postWidgetPrompt(t, activeToken, "https://evil.invalid", "", `{"prompt":"hi"}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 on external Origin, got %d", code)
	}
	if code, _, _ := s.postWidgetPrompt(t, "", "", "", `{"prompt":"hi"}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 on missing grant header, got %d", code)
	}
	if code, _, _ := s.postWidgetPrompt(t, urlResourceToken, "", "", `{"prompt":"hi"}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 when URL token is misused as X-AgentLite-Grant, got %d", code)
	}
	if code, _, _ := other.postWidgetPrompt(t, activeToken, "", "", `{"prompt":"hi"}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 when token is replayed against another PreviewServer, got %d", code)
	}

	// 3. Payload validation: invalid JSON, empty/whitespace, > 4000 runes (400 Bad Request, must NOT consume rate-limit slot).
	for _, badBody := range []string{
		`not-json`,
		`{}`,
		`{"prompt":"   \t\n  "}`,
	} {
		if code, _, _ := s.postWidgetPrompt(t, activeToken, "", "", badBody); code != http.StatusBadRequest {
			t.Fatalf("expected 400 for body %q, got %d", badBody, code)
		}
	}
	tooLong, _ := json.Marshal(map[string]string{"prompt": strings.Repeat("字", 4001)})
	if code, _, _ := s.postWidgetPrompt(t, activeToken, "", "", string(tooLong)); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 4001-rune prompt, got %d", code)
	}

	// Exactly 4000 CJK runes succeeds immediately (proving invalid 400 requests did not burn rate limit).
	maxValidPrompt := strings.Repeat("字", 4000)
	validBody, _ := json.Marshal(map[string]string{"prompt": maxValidPrompt})
	if code, _, _ := s.postWidgetPrompt(t, activeToken, "null", "", string(validBody)); code != http.StatusOK {
		t.Fatalf("expected 200 for 4000-rune prompt, got %d", code)
	}

	// 4. Server-side 1200ms rate limit across grants on the same PreviewServer.
	advance(500 * time.Millisecond)
	if code, _, _ := s.postWidgetPrompt(t, activeToken, "null", "", `{"prompt":"too fast"}`); code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 at +500ms, got %d", code)
	}
	advance(700 * time.Millisecond) // total +1200ms
	if code, _, _ := s.postWidgetPrompt(t, activeToken, "null", "", `{"prompt":"after 1200ms"}`); code != http.StatusOK {
		t.Fatalf("expected 200 at +1200ms, got %d", code)
	}

	// 5. GrantInteractiveWidget custom per-grant callback & error propagation.
	var customGot string
	customURL, err := s.GrantInteractiveWidget("<p>custom</p>", 30*time.Second, func(p string) error {
		customGot = p
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	customHTML, _ := s.request(t, http.MethodGet, customURL, "", http.StatusOK)
	customTok := extractPromptToken(t, customHTML)
	advance(1300 * time.Millisecond)
	if code, _, _ := s.postWidgetPrompt(t, customTok, "null", "", `{"prompt":"per-widget"}`); code != http.StatusOK || customGot != "per-widget" {
		t.Fatalf("expected per-widget callback to receive prompt, got code=%d customGot=%q", code, customGot)
	}

	// Handler error returns 500.
	mu.Lock()
	callbackErr = errors.New("agent busy")
	mu.Unlock()
	advance(1300 * time.Millisecond)
	if code, _, _ := s.postWidgetPrompt(t, activeToken, "null", "", `{"prompt":"fail me"}`); code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when onPrompt errors, got %d", code)
	}
	mu.Lock()
	callbackErr = nil
	mu.Unlock()

	// 6. Expired grant token is rejected 403.
	advance(3 * time.Minute)
	if code, _, _ := s.postWidgetPrompt(t, activeToken, "null", "", string(bytes.TrimSpace([]byte(`{"prompt":"expired"}`)))); code != http.StatusForbidden {
		t.Fatalf("expected 403 after grant TTL expiry, got %d", code)
	}

	if len(prompts) != 2 || prompts[0] != maxValidPrompt || prompts[1] != "after 1200ms" {
		t.Fatalf("unexpected accepted prompts count=%d", len(prompts))
	}
}
