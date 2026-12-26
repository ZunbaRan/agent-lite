package shell

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/oauth"

	"agentlite/internal/theme"
)

func collectText(ct *ui.Tester) string {
	return strings.Join(ct.Texts(), " | ")
}

type mockProviderAuthBridge struct {
	probeRes       ProviderProbeResult
	discoverModels []CustomProviderModel
	oaSignInState  ProviderOAuthState
	oaChallenge    AuthChallenge
	oaRefresh      []string
	acpSignInAcc   AntigravityACPAccount
	acpChallenge   AuthChallenge
	acpRefreshAcc  AntigravityACPAccount
}

func (m *mockProviderAuthBridge) TestCustomProvider(_ CustomProviderConfig, _ string) ProviderProbeResult {
	return m.probeRes
}

func (m *mockProviderAuthBridge) DiscoverCustomModels(_ CustomProviderConfig) ([]CustomProviderModel, error) {
	return m.discoverModels, nil
}

func (m *mockProviderAuthBridge) OpenAISignIn(_ bool) (ProviderOAuthState, AuthChallenge, error) {
	return m.oaSignInState, m.oaChallenge, nil
}

func (m *mockProviderAuthBridge) OpenAICancelSignIn() error { return nil }

func (m *mockProviderAuthBridge) OpenAISignOut() (ProviderOAuthState, error) {
	return ProviderOAuthState{State: "signed-out"}, nil
}

func (m *mockProviderAuthBridge) OpenAIRefreshModels() ([]string, error) {
	return m.oaRefresh, nil
}

func (m *mockProviderAuthBridge) AntigravitySignIn(accountID, configDir string) (AntigravityACPAccount, AuthChallenge, error) {
	acc := m.acpSignInAcc
	if acc.ID == "" {
		acc.ID = accountID
	}
	if acc.ConfigDir == "" {
		acc.ConfigDir = configDir
	}
	return acc, m.acpChallenge, nil
}

func (m *mockProviderAuthBridge) AntigravityCancelSignIn(_ string) error { return nil }

func (m *mockProviderAuthBridge) AntigravitySignOut(accountID string) (AntigravityACPAccount, error) {
	return AntigravityACPAccount{ID: accountID, Label: "默认全局账号", State: "signed-out", IsGlobal: accountID == "global"}, nil
}

func (m *mockProviderAuthBridge) AntigravityRefresh(accountID string) (AntigravityACPAccount, error) {
	acc := m.acpRefreshAcc
	if acc.ID == "" {
		acc.ID = accountID
	}
	return acc, nil
}

func TestSafeProviderAuthURL(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"https://auth.openai.com/oauth/authorize", true},
		{"http://localhost:1455/callback", true},
		{"http://127.0.0.1:8787/auth", true},
		{"http://[::1]:8787/auth", true},
		{"http://evil.example.com/phish", false},
		{"javascript:alert(1)", false},
		{"https://user:pass@auth.openai.com/", false},
		{"", false},
	}
	for _, tc := range cases {
		got := safeProviderAuthURL(tc.in)
		if (got != "") != tc.want {
			t.Errorf("safeProviderAuthURL(%q) = %q, want valid=%v", tc.in, got, tc.want)
		}
	}
}

func TestProviderSettingsCustomAPIAndAuthFlows(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1280)
	settle(ct)

	bridge := &mockProviderAuthBridge{
		probeRes: ProviderProbeResult{OK: true, LatencyMs: 118},
		discoverModels: []CustomProviderModel{
			{ID: "claude-sonnet-4-5", ContextWindow: 200000, Reasoning: true},
		},
		oaSignInState: ProviderOAuthState{
			State:        "connected",
			AccountName:  "Alice",
			AccountEmail: "alice@example.com",
			PlanUsage:    true,
			Models:       []string{"gpt-5.4", "o3"},
		},
		oaRefresh: []string{"gpt-5.4", "o3", "gpt-5-codex"},
		acpSignInAcc: AntigravityACPAccount{
			ID:       "global",
			Label:    "默认全局账号",
			Email:    "alice.google@gmail.com",
			State:    "waiting",
			IsGlobal: true,
		},
		acpChallenge: AuthChallenge{
			State:      "waiting",
			AuthURL:    "https://accounts.google.com/o/oauth2/v2/auth",
			DeviceCode: "AGY-9921",
			ExpiresAt:  time.Now().Add(4 * time.Minute),
			Message:    "请在浏览器完成 Google 授权",
		},
		acpRefreshAcc: AntigravityACPAccount{
			ID:       "global",
			Label:    "默认全局账号",
			Email:    "alice.google@gmail.com",
			State:    "connected",
			Plan:     "Google AI Pro",
			QuotaPct: 86,
			Models:   []string{"gemini-3.8-pro", "gemini-3.8-flash"},
			IsGlobal: true,
		},
	}
	e.s.SetProviderAuthBridge(bridge)

	// Open Settings -> Models
	viewsExt(e.s).settingsTab = "models"
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)
	txt := collectText(ct)
	for _, want := range []string{"模型服务商与认证", "DeepSeek API", "OpenAI Auth（ChatGPT Plan）", "Antigravity ACP（Google Auth）", "+ 自定义 API"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected %q on Settings -> Models overview, got:\n%s", want, txt)
		}
	}

	// ---- 0. DeepSeek API secondary page flow ----
	if err := ct.Click("DeepSeek API"); err != nil {
		t.Fatalf("open DeepSeek API secondary page: %v", err)
	}
	settle(ct)
	dsTxt := collectText(ct)
	for _, want := range []string{"← 返回服务商", "https://api.deepseek.com", "deepseek-v4-flash"} {
		if !strings.Contains(dsTxt, want) {
			t.Fatalf("expected %q on DeepSeek API secondary page, got:\n%s", want, dsTxt)
		}
	}
	pDS := providerUI(e.s)
	e.s.setStr("prov:ds:key", &pDS.dsKeyDraft, "sk-deepseek-updated-9999")
	e.s.invalidate()
	settle(ct)
	if err := ct.Click("保存"); err != nil {
		t.Fatalf("save DeepSeek API key: %v", err)
	}
	settle(ct)
	if got := e.s.settings.get().DeepSeekAPIKey; got != "sk-deepseek-updated-9999" {
		t.Fatalf("expected saved DeepSeekAPIKey, got %q", got)
	}
	if err := ct.Click("← 返回服务商"); err != nil {
		t.Fatalf("back from DeepSeek API: %v", err)
	}
	settle(ct)

	// ---- 1. Custom API flow ----
	if err := ct.Click("+ 自定义 API"); err != nil {
		t.Fatalf("click + 自定义 API: %v", err)
	}
	settle(ct)
	p := providerUI(e.s)
	e.s.setStr("prov:custom:id", &p.draftID, "my-gateway")
	e.s.setStr("prov:custom:name", &p.draftDisplayName, "内网网关")
	e.s.setStr("prov:custom:url", &p.draftBaseURL, "https://gateway.example.com/v1")
	e.s.setStr("prov:custom:key", &p.draftAPIKey, "sk-custom-1234567890")
	e.s.invalidate()
	settle(ct)

	// Switch protocol to Anthropic Messages
	if err := ct.Click("Anthropic"); err != nil {
		t.Fatalf("click Anthropic protocol: %v", err)
	}
	settle(ct)
	if p.draftProtocol != "anthropic-messages" {
		t.Fatalf("expected draftProtocol=anthropic-messages, got %q", p.draftProtocol)
	}

	// Test connection & discover models via mock bridge
	// Probes run off the main thread; their result lands on a later frame.
	if err := ct.Click("测试连接"); err != nil {
		t.Fatalf("click 测试连接: %v", err)
	}
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return strings.Contains(collectText(ct), "118ms")
	})
	if err := ct.Click("拉取远程模型"); err != nil {
		t.Fatalf("click 拉取远程模型: %v", err)
	}
	waitForCondition(t, ct, 5*time.Second, func() bool { return len(p.draftModels) == 1 })
	if len(p.draftModels) != 1 || p.draftModels[0].ID != "claude-sonnet-4-5" {
		t.Fatalf("expected discovered model claude-sonnet-4-5, got %+v", p.draftModels)
	}

	// Save Custom API
	if err := ct.Click("保存服务商"); err != nil {
		t.Fatalf("click 保存服务商: %v", err)
	}
	settle(ct)
	st := e.s.settings.get()
	if len(st.CustomProviders) != 1 || st.CustomProviders[0].ID != "my-gateway" || st.CustomProviders[0].Protocol != "anthropic-messages" {
		t.Fatalf("expected persisted custom provider my-gateway, got %+v", st.CustomProviders)
	}
	if !strings.Contains(collectText(ct), "内网网关") {
		t.Fatalf("expected saved custom provider 内网网关 in overview list")
	}

	// Edit & 2-step delete Custom API
	if err := ct.Click("内网网关"); err != nil {
		t.Fatalf("open custom provider detail: %v", err)
	}
	settle(ct)
	if err := ct.Click("移除服务商"); err != nil {
		t.Fatalf("arm remove provider: %v", err)
	}
	settle(ct)
	if err := ct.Click("确认移除"); err != nil {
		t.Fatalf("confirm remove provider: %v", err)
	}
	settle(ct)
	if len(e.s.settings.get().CustomProviders) != 0 {
		t.Fatalf("expected custom provider removed, got %+v", e.s.settings.get().CustomProviders)
	}

	// ---- 2. OpenAI Auth flow ----
	if err := ct.Click("OpenAI Auth（ChatGPT Plan）"); err != nil {
		t.Fatalf("open OpenAI Auth: %v", err)
	}
	settle(ct)
	if err := ct.Click("使用 OpenAI 登录"); err != nil {
		t.Fatalf("click OpenAI sign in: %v", err)
	}
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return e.s.settings.get().OpenAIAuth.State == "connected"
	})
	oaTxt := collectText(ct)
	for _, want := range []string{"Alice", "alice@example.com", "已连接", "gpt-5.4"} {
		if !strings.Contains(oaTxt, want) {
			t.Fatalf("expected %q in connected OpenAI Auth view, got:\n%s", want, oaTxt)
		}
	}
	if err := ct.Click("刷新模型"); err != nil {
		t.Fatalf("click refresh OpenAI models: %v", err)
	}
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return strings.Contains(collectText(ct), "gpt-5-codex")
	})
	if !strings.Contains(collectText(ct), "gpt-5-codex") {
		t.Fatalf("expected refreshed model gpt-5-codex")
	}
	if err := ct.Click("退出登录"); err != nil {
		t.Fatalf("arm OpenAI sign out: %v", err)
	}
	settle(ct)
	if err := ct.Click("确认退出"); err != nil {
		t.Fatalf("confirm OpenAI sign out: %v", err)
	}
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return e.s.settings.get().OpenAIAuth.State == "signed-out"
	})
	if e.s.settings.get().OpenAIAuth.State != "signed-out" {
		t.Fatalf("expected signed-out OpenAI state, got %q", e.s.settings.get().OpenAIAuth.State)
	}
	if err := ct.Click("← 返回服务商"); err != nil {
		t.Fatalf("back from OpenAI Auth: %v", err)
	}
	settle(ct)

	// ---- 3. Antigravity ACP Google Auth flow ----
	if err := ct.Click("Antigravity ACP（Google Auth）"); err != nil {
		t.Fatalf("open Antigravity ACP: %v", err)
	}
	settle(ct)
	if err := ct.Click("Google 登录"); err != nil {
		t.Fatalf("click Google 登录: %v", err)
	}
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return strings.Contains(collectText(ct), "AGY-9921")
	})
	acpTxt := collectText(ct)
	for _, want := range []string{"等待 Google 授权…", "AGY-9921", "在浏览器中打开授权页面 ↗"} {
		if !strings.Contains(acpTxt, want) {
			t.Fatalf("expected %q in Antigravity OAuth challenge UI, got:\n%s", want, acpTxt)
		}
	}

	// Simulate connected state & verify quota + model pills
	e.s.settings.update(func(x *Settings) {
		x.AntigravityACP.Accounts = []AntigravityACPAccount{bridge.acpRefreshAcc}
	})
	delete(p.acpChallenges, "global")
	e.s.invalidate()
	settle(ct)
	acpConnectedTxt := collectText(ct)
	for _, want := range []string{"alice.google@gmail.com", "Google AI Pro", "86%", "gemini-3.8-pro"} {
		if !strings.Contains(acpConnectedTxt, want) {
			t.Fatalf("expected %q in connected Antigravity ACP view, got:\n%s", want, acpConnectedTxt)
		}
	}

	// Add named Google account ("Work")
	if err := ct.Click("+ 添加账号"); err != nil {
		t.Fatalf("click + 添加账号: %v", err)
	}
	settle(ct)
	e.s.setStr("prov:acp:newlabel", &p.acpNewLabel, "Work")
	e.s.setStr("prov:acp:newdir", &p.acpNewConfigDir, "~/.antigravity-work")
	e.s.invalidate()
	settle(ct)
	if err := ct.Click("创建配置"); err != nil {
		t.Fatalf("click 创建配置: %v", err)
	}
	settle(ct)
	if len(e.s.settings.get().AntigravityACP.Accounts) != 2 {
		t.Fatalf("expected 2 ACP accounts (global + work), got %+v", e.s.settings.get().AntigravityACP.Accounts)
	}

	// Expand & save Advanced ACP CLI command/args
	if err := ct.Click("ACP 启动参数"); err != nil {
		t.Fatalf("expand ACP CLI settings: %v", err)
	}
	settle(ct)
	e.s.setStr("prov:acp:cmd", &p.acpCmdDraft, "agy")
	e.s.setStr("prov:acp:args", &p.acpArgsDraft, "acp --profile work")
	e.s.invalidate()
	settle(ct)
	if err := ct.Click("保存启动参数"); err != nil {
		t.Fatalf("save ACP CLI settings: %v", err)
	}
	settle(ct)
	if got := e.s.settings.get().AntigravityACP.Args; got != "acp --profile work" {
		t.Fatalf("expected saved ACP args, got %q", got)
	}
}

func makeTestOpenAIJWT(accountID, email, name, plan string) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payloadBytes, _ := json.Marshal(map[string]any{
		"sub":   "user_test_42",
		"email": email,
		"name":  name,
		"https://api.openai.com/profile": map[string]any{
			"email": email,
			"name":  name,
		},
		oauth.OpenAIJWTAuthClaim: map[string]any{
			"chatgpt_account_id": accountID,
			"chatgpt_plan_type":  plan,
		},
	})
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	sig := base64.RawURLEncoding.EncodeToString([]byte("test-sig"))
	return hdr + "." + payload + "." + sig
}

func assertValidOpenAIPKCEAuthURL(t *testing.T, rawURL string) *url.URL {
	t.Helper()
	if rawURL == "" {
		t.Fatal("expected non-empty OpenAI OAuth AuthURL")
	}
	if rawURL == "https://auth.openai.com/oauth/authorize" {
		t.Fatalf("AuthURL must never be a bare authorize URL without PKCE query params: %q", rawURL)
	}
	if err := validateOpenAIAuthURLParams(rawURL); err != nil {
		t.Fatalf("validateOpenAIAuthURLParams(%q) failed: %v", rawURL, err)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse AuthURL: %v", err)
	}
	q := u.Query()
	for _, k := range []string{"client_id", "redirect_uri", "response_type", "code_challenge", "code_challenge_method", "state", "scope"} {
		if strings.TrimSpace(q.Get(k)) == "" {
			t.Fatalf("AuthURL missing required parameter %q: %s", k, rawURL)
		}
	}
	if q.Get("response_type") != "code" {
		t.Fatalf("response_type = %q, want code", q.Get("response_type"))
	}
	if q.Get("code_challenge_method") != "S256" {
		t.Fatalf("code_challenge_method = %q, want S256", q.Get("code_challenge_method"))
	}
	if len(q.Get("code_challenge")) < 40 {
		t.Fatalf("code_challenge looks too short: %q", q.Get("code_challenge"))
	}
	return u
}

func waitForCondition(t *testing.T, ct *ui.Tester, timeout time.Duration, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		settle(ct)
		if check() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	settle(ct)
	if !check() {
		t.Fatalf("condition not satisfied within %v", timeout)
	}
}

func TestValidateOpenAIAuthURLRejectsBareURL(t *testing.T) {
	err := validateOpenAIAuthURLParams("https://auth.openai.com/oauth/authorize")
	if err == nil {
		t.Fatal("expected bare authorize URL to be rejected")
	}
	for _, want := range []string{"client_id", "redirect_uri", "response_type", "code_challenge", "code_challenge_method", "state", "scope"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("expected error %q to report missing parameter %q", err.Error(), want)
		}
	}
}

func TestOpenAIOAuthCodexPKCEAutoCallbackRefreshAndSignOut(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	defer func() { Models = []string{"deepseek-v4-flash", "deepseek-v4-pro"} }()

	t.Setenv("CODEX_HOME", t.TempDir()) // no Codex catalog of the machine running the test

	e, _ := newConsoleViewsTestEnv(t)
	bridge, ok := e.s.providerBridge.(*PiGoProviderBridge)
	if !ok || bridge == nil {
		t.Fatalf("expected shell.New to attach *PiGoProviderBridge by default, got %T", e.s.providerBridge)
	}

	var mu sync.Mutex
	var seenChallenge string
	var openedURL string
	var tokenExchanges atomic.Int32
	var refreshCalls atomic.Int32

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch r.FormValue("grant_type") {
		case "authorization_code":
			tokenExchanges.Add(1)
			if r.FormValue("client_id") != oauth.OpenAICodexClientID {
				http.Error(w, "bad client_id", http.StatusBadRequest)
				return
			}
			if r.FormValue("code") != "codex_auth_code_99" {
				http.Error(w, "bad code", http.StatusBadRequest)
				return
			}
			mu.Lock()
			wantChallenge := seenChallenge
			mu.Unlock()
			if oauth.ComputePKCEChallenge(r.FormValue("code_verifier")) != wantChallenge {
				http.Error(w, "PKCE S256 verification failed", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  makeTestOpenAIJWT("acct_codex_01", "dev@example.com", "Dev User", "plus"),
				"refresh_token": "test_codex_refresh_tok_1",
				"expires_in":    3600,
			})
		case "refresh_token":
			refreshCalls.Add(1)
			if r.FormValue("refresh_token") != "test_codex_refresh_tok_1" {
				http.Error(w, "bad refresh_token", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  makeTestOpenAIJWT("acct_codex_01", "dev@example.com", "Dev User", "plus"),
				"refresh_token": "test_codex_refresh_tok_2",
				"expires_in":    7200,
			})
		default:
			http.Error(w, "unexpected grant_type", http.StatusBadRequest)
		}
	}))
	defer tokenSrv.Close()

	bridge.OpenAICodexOpts = oauth.OpenAICodexOptions{
		CallbackPort: -1, // bind ephemeral loopback port in tests
		TokenURL:     tokenSrv.URL,
		HTTPClient:   tokenSrv.Client(),
	}
	bridge.OpenBrowser = func(rawURL string) error {
		mu.Lock()
		openedURL = rawURL
		mu.Unlock()
		return nil
	}

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1280)
	settle(ct)

	// Navigate to Settings -> Models -> OpenAI Auth (ChatGPT Plan)
	viewsExt(e.s).settingsTab = "models"
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)
	if err := ct.Click("OpenAI Auth（ChatGPT Plan）"); err != nil {
		t.Fatalf("open OpenAI Auth page: %v", err)
	}
	settle(ct)

	// Click Sign in with OpenAI -> starts loopback server and opens full PKCE URL.
	if err := ct.Click("使用 OpenAI 登录"); err != nil {
		t.Fatalf("click 使用 OpenAI 登录: %v", err)
	}

	p := providerUI(e.s)
	waitForCondition(t, ct, 10*time.Second, func() bool {
		return p.openAIChallenge != nil || p.openAIError != ""
	})
	if p.openAIChallenge == nil {
		t.Fatalf("expected active OAuth challenge after clicking sign in, openAIError=%q", p.openAIError)
	}
	mu.Lock()
	gotOpened := openedURL
	mu.Unlock()
	if gotOpened == "" || gotOpened != p.openAIChallenge.AuthURL {
		t.Fatalf("expected OpenBrowser to receive challenge AuthURL, opened=%q challenge=%q", gotOpened, p.openAIChallenge.AuthURL)
	}

	u := assertValidOpenAIPKCEAuthURL(t, p.openAIChallenge.AuthURL)
	q := u.Query()
	if q.Get("client_id") != oauth.OpenAICodexClientID {
		t.Fatalf("client_id = %q, want %q", q.Get("client_id"), oauth.OpenAICodexClientID)
	}
	if !strings.HasPrefix(q.Get("redirect_uri"), "http://localhost:") || !strings.HasSuffix(q.Get("redirect_uri"), "/auth/callback") {
		t.Fatalf("unexpected redirect_uri: %q", q.Get("redirect_uri"))
	}
	mu.Lock()
	seenChallenge = q.Get("code_challenge")
	mu.Unlock()

	// Verify signing-in UI exposes both browser link and manual callback fallback.
	signingTxt := collectText(ct)
	if !strings.Contains(signingTxt, "在浏览器中打开授权页面 ↗") || !strings.Contains(signingTxt, "完成授权") {
		t.Fatalf("expected signing-in challenge & manual fallback UI, got:\n%s", signingTxt)
	}

	// Simulate browser hitting the live local loopback callback listener.
	cbURL, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		t.Fatalf("parse redirect_uri: %v", err)
	}
	cbURL.Host = strings.Replace(cbURL.Host, "localhost", "127.0.0.1", 1)
	cbQ := cbURL.Query()
	cbQ.Set("code", "codex_auth_code_99")
	cbQ.Set("state", q.Get("state"))
	cbURL.RawQuery = cbQ.Encode()

	resp, err := http.Get(cbURL.String())
	if err != nil {
		t.Fatalf("GET loopback callback: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("callback HTTP status = %d, want 200", resp.StatusCode)
	}

	// Wait for async token exchange + UI update on main loop.
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return e.s.settings.get().OpenAIAuth.State == "connected"
	})

	oa := e.s.settings.get().OpenAIAuth
	if oa.AccountEmail != "dev@example.com" {
		t.Fatalf("AccountEmail = %q, want dev@example.com", oa.AccountEmail)
	}
	if !strings.Contains(oa.AccountName, "Dev User") || !strings.Contains(oa.AccountName, "ChatGPT Plus") {
		t.Fatalf("AccountName = %q, want Dev User (ChatGPT Plus)", oa.AccountName)
	}
	if !oa.PlanUsage || !slices.Contains(oa.Models, "openai-codex/gpt-5.4") {
		t.Fatalf("expected connected PlanUsage and openai-codex/gpt-5.4 model, got %+v", oa)
	}
	if !slices.Contains(Models, "openai-codex/gpt-5.4") {
		t.Fatalf("expected global Models catalog to include openai-codex/gpt-5.4, got %v", Models)
	}
	if tokenExchanges.Load() != 1 {
		t.Fatalf("expected 1 token exchange call, got %d", tokenExchanges.Load())
	}

	// Verify credentials are stored in auth.json (mode 0600) and NEVER leaked to setting.json.
	authPath := filepath.Join(e.s.agentDir, "auth.json")
	info, err := os.Stat(authPath)
	if err != nil {
		t.Fatalf("expected auth.json at %s: %v", authPath, err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("auth.json mode = %o, want 0600", info.Mode().Perm())
	}
	store, err := ai.LoadAuthStorage(authPath)
	if err != nil {
		t.Fatalf("LoadAuthStorage: %v", err)
	}
	cred, ok := store.Read(oauth.OpenAICodexProviderID, nil)
	if !ok || cred.Type != ai.CredentialOAuth || cred.AccountID != "acct_codex_01" {
		t.Fatalf("unexpected stored oauth credential: ok=%v type=%q accountId=%q", ok, cred.Type, cred.AccountID)
	}
	settingRaw, _ := os.ReadFile(e.s.SettingsPath())
	if strings.Contains(string(settingRaw), "test_codex_refresh_tok_1") || strings.Contains(string(settingRaw), cred.Access) {
		t.Fatal("raw OAuth token must NEVER be persisted in setting.json")
	}

	// Force token expiry and click "刷新模型" -> triggers pi-go token refresh.
	cred.Expires = 1
	if err := store.Set(oauth.OpenAICodexProviderID, cred); err != nil {
		t.Fatalf("expire cred: %v", err)
	}
	if err := ct.Click("刷新模型"); err != nil {
		t.Fatalf("click 刷新模型: %v", err)
	}
	waitForCondition(t, ct, 10*time.Second, func() bool {
		return !p.busy["oa-refresh"] && (p.openAINotice != "" || p.openAIError != "")
	})
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected 1 OAuth refresh call, got %d (openAIError=%q)", refreshCalls.Load(), p.openAIError)
	}

	// Click an OpenAI model pill to switch default model, then sign out and verify cleanup.
	if err := ct.Click("openai-codex/gpt-5.4"); err != nil {
		t.Fatalf("click model pill openai-codex/gpt-5.4: %v", err)
	}
	settle(ct)
	if got := e.s.settings.get().Model; got != "openai-codex/gpt-5.4" {
		t.Fatalf("expected active model openai-codex/gpt-5.4, got %q", got)
	}

	if err := ct.Click("退出登录"); err != nil {
		t.Fatalf("arm sign out: %v", err)
	}
	settle(ct)
	if err := ct.Click("确认退出"); err != nil {
		t.Fatalf("confirm sign out: %v", err)
	}
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return e.s.settings.get().OpenAIAuth.State == "signed-out"
	})

	if st := e.s.settings.get().OpenAIAuth.State; st != "signed-out" {
		t.Fatalf("expected signed-out after sign out, got %q", st)
	}
	if got := e.s.settings.get().Model; got != "deepseek-v4-flash" {
		t.Fatalf("expected default model fallback to deepseek-v4-flash on sign out, got %q", got)
	}
	_ = store.Reload()
	if _, stillExists := store.Read(oauth.OpenAICodexProviderID, nil); stillExists {
		t.Fatal("expected openai-codex credential to be removed from auth.json on sign out")
	}
	if slices.Contains(Models, "openai-codex/gpt-5.4") {
		t.Fatalf("expected openai-codex/gpt-5.4 removed from global Models after sign out, got %v", Models)
	}
}

func TestOpenAIOAuthChatGPTDirectAndManualCallbackFallback(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	defer func() { Models = []string{"deepseek-v4-flash", "deepseek-v4-pro"} }()

	t.Setenv("CODEX_HOME", t.TempDir())

	e, _ := newConsoleViewsTestEnv(t)
	bridge := e.s.providerBridge.(*PiGoProviderBridge)

	var mu sync.Mutex
	var seenChallenge string

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.FormValue("client_id") != "dyn_issued_client_77" {
			http.Error(w, "wrong issued client_id", http.StatusBadRequest)
			return
		}
		if r.FormValue("code") != "manual_code_55" {
			http.Error(w, "wrong code", http.StatusBadRequest)
			return
		}
		mu.Lock()
		wantCh := seenChallenge
		mu.Unlock()
		if oauth.ComputePKCEChallenge(r.FormValue("code_verifier")) != wantCh {
			http.Error(w, "PKCE mismatch", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  makeTestOpenAIJWT("acct_direct_02", "pro@example.com", "Pro User", "pro"),
			"refresh_token": "test_direct_refresh_1",
			"id_token":      "eyJ.fake.idtoken",
			"scope":         oauth.OpenAIChatGPTScope,
			"expires_in":    3600,
		})
	}))
	defer tokenSrv.Close()

	bridge.OpenAIChatGPTOpts = oauth.OpenAIChatGPTOptions{
		AgentDir:     e.s.agentDir,
		CallbackPort: -1,
		TokenURL:     tokenSrv.URL,
		HTTPClient:   tokenSrv.Client(),
	}
	bridge.OpenBrowser = func(string) error { return nil }

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1280)
	settle(ct)

	viewsExt(e.s).settingsTab = "models"
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)
	if err := ct.Click("OpenAI Auth（ChatGPT Plan）"); err != nil {
		t.Fatalf("open OpenAI Auth: %v", err)
	}
	settle(ct)

	// Switch to ChatGPT Direct API dynamic-client OAuth flow.
	if err := ct.Click("ChatGPT Direct API（动态 OAuth）"); err != nil {
		t.Fatalf("switch to ChatGPT Direct API flow: %v", err)
	}
	settle(ct)
	if bridge.OpenAIAuthMode() != oauth.OpenAIProviderID {
		t.Fatalf("OpenAIAuthMode = %q, want %q", bridge.OpenAIAuthMode(), oauth.OpenAIProviderID)
	}

	if err := ct.Click("使用 OpenAI 登录"); err != nil {
		t.Fatalf("click 使用 OpenAI 登录: %v", err)
	}

	p := providerUI(e.s)
	waitForCondition(t, ct, 10*time.Second, func() bool {
		return p.openAIChallenge != nil || p.openAIError != ""
	})
	if p.openAIChallenge == nil {
		t.Fatalf("expected challenge, err=%q", p.openAIError)
	}
	u := assertValidOpenAIPKCEAuthURL(t, p.openAIChallenge.AuthURL)
	q := u.Query()
	if q.Get("client_id") != oauth.DynamicAgentClientID {
		t.Fatalf("client_id = %q, want %q", q.Get("client_id"), oauth.DynamicAgentClientID)
	}
	if !strings.Contains(q.Get("scope"), oauth.DirectTokenScope) {
		t.Fatalf("scope %q missing %q", q.Get("scope"), oauth.DirectTokenScope)
	}
	if !strings.HasPrefix(q.Get("ext_agent_host_id"), "urn:uuid:") {
		t.Fatalf("ext_agent_host_id = %q, want urn:uuid:*", q.Get("ext_agent_host_id"))
	}
	mu.Lock()
	seenChallenge = q.Get("code_challenge")
	mu.Unlock()

	// Paste full redirect URL into manual fallback input (without touching loopback HTTP).
	manualURL := q.Get("redirect_uri") + "?code=manual_code_55&state=" + url.QueryEscape(q.Get("state")) + "&client_id=dyn_issued_client_77"
	e.s.setStr("prov:oa:callback", &p.openAICallbackDraft, manualURL)
	e.s.invalidate()
	settle(ct)

	if err := ct.Click("完成授权"); err != nil {
		t.Fatalf("click 完成授权: %v", err)
	}

	waitForCondition(t, ct, 5*time.Second, func() bool {
		return e.s.settings.get().OpenAIAuth.State == "connected"
	})

	oa := e.s.settings.get().OpenAIAuth
	if oa.AccountEmail != "pro@example.com" || !slices.Contains(oa.Models, "openai/gpt-5.4") {
		t.Fatalf("unexpected connected direct OpenAI state: %+v", oa)
	}

	store, err := ai.LoadAuthStorage(filepath.Join(e.s.agentDir, "auth.json"))
	if err != nil {
		t.Fatalf("LoadAuthStorage: %v", err)
	}
	cred, ok := store.Read(oauth.OpenAIProviderID, nil)
	if !ok || cred.ClientID != "dyn_issued_client_77" {
		t.Fatalf("expected stored openai credential with ClientID=dyn_issued_client_77, got ok=%v clientId=%q", ok, cred.ClientID)
	}

	// Clean sign out removes stored direct OAuth credential.
	if _, err := bridge.OpenAISignOut(); err != nil {
		t.Fatalf("OpenAISignOut: %v", err)
	}
	_ = store.Reload()
	if _, exists := store.Read(oauth.OpenAIProviderID, nil); exists {
		t.Fatal("expected openai credential removed on sign out")
	}
}

func TestCustomProviderLiveProbeDiscoveryAndModelsJSONSync(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-gw-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"qwen3-coder","context_window":256000},{"id":"gpt-5-mini"}]}`))
	}))
	defer srv.Close()

	agentDir := t.TempDir()
	bridge := NewPiGoProviderBridge(agentDir)
	bridge.HTTPClient = srv.Client()

	cfg := CustomProviderConfig{
		ID:          "corp-gw",
		DisplayName: "Corp Gateway",
		Protocol:    "openai-responses",
		BaseURL:     srv.URL + "/v1",
		APIKey:      "test-gw-key",
		Enabled:     true,
	}

	probe := bridge.TestCustomProvider(cfg, "")
	if !probe.OK || len(probe.Models) != 2 {
		t.Fatalf("expected successful probe with 2 models, got %+v", probe)
	}

	cfg.Models = probe.Models
	if err := bridge.SyncCustomProviders([]CustomProviderConfig{cfg}); err != nil {
		t.Fatalf("SyncCustomProviders: %v", err)
	}

	reg := ai.NewRegistry()
	if err := reg.LoadModelsJSON(filepath.Join(agentDir, "models.json")); err != nil {
		t.Fatalf("LoadModelsJSON: %v", err)
	}
	m, ok := reg.ResolveModel("corp-gw", "qwen3-coder")
	if !ok || m.API != "openai-responses" || m.ContextWindow != 256000 {
		t.Fatalf("expected synced custom model corp-gw/qwen3-coder, got ok=%v model=%+v", ok, m)
	}
}

// extraMockBridge adds the Wave 2A bridge extensions to the mock.
type extraMockBridge struct {
	mockProviderAuthBridge

	mu            sync.Mutex
	claudeCode    string
	claudeRefresh ProviderOAuthState
	keys          map[string]string
	pinned        []string
}

func (m *extraMockBridge) ClaudeSignIn() (ProviderOAuthState, AuthChallenge, error) {
	return ProviderOAuthState{State: "signing-in"}, AuthChallenge{
		State:   "waiting",
		AuthURL: "https://claude.ai/oauth/authorize?state=s1",
		Message: "请在浏览器中完成 Claude 授权",
	}, nil
}

func (m *extraMockBridge) ClaudeSubmitCode(raw string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.claudeCode = raw
	return nil
}

func (m *extraMockBridge) ClaudeCancelSignIn() error { return nil }

func (m *extraMockBridge) ClaudeSignOut() (ProviderOAuthState, error) {
	return ProviderOAuthState{State: "signed-out"}, nil
}

func (m *extraMockBridge) ClaudeRefresh() (ProviderOAuthState, error) {
	return m.claudeRefresh, nil
}

func (m *extraMockBridge) CopilotSignIn() (ProviderOAuthState, AuthChallenge, error) {
	return ProviderOAuthState{State: "signing-in"}, AuthChallenge{
		State:      "waiting",
		AuthURL:    "https://github.com/login/device",
		DeviceCode: "WDJB-MJHT",
		ExpiresAt:  time.Now().Add(15 * time.Minute),
	}, nil
}

func (m *extraMockBridge) CopilotCancelSignIn() error { return nil }

func (m *extraMockBridge) CopilotSignOut() (ProviderOAuthState, error) {
	return ProviderOAuthState{State: "signed-out"}, nil
}

func (m *extraMockBridge) CopilotRefreshModels() ([]string, error) {
	return []string{"github-copilot/acct-model-a", "github-copilot/acct-model-c"}, nil
}

func (m *extraMockBridge) SetProviderAPIKey(providerID, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.keys == nil {
		m.keys = map[string]string{}
	}
	m.keys[providerID] = key
	return nil
}

func (m *extraMockBridge) OpenRouterCatalog(string) ([]string, error) {
	return []string{"openrouter/vendor/model-one"}, nil
}

func (m *extraMockBridge) PinBuiltinProviderModel(providerID, modelID, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pinned = append(m.pinned, providerID+"/"+modelID)
	return nil
}

func (m *extraMockBridge) storedKey(providerID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.keys[providerID]
}

func openProvidersSettings(t *testing.T, e *env) *ui.Tester {
	t.Helper()
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1280)
	settle(ct)
	viewsExt(e.s).settingsTab = "models"
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)
	return ct
}

func waitForText(t *testing.T, ct *ui.Tester, wants ...string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		settle(ct)
		txt := collectText(ct)
		missing := ""
		for _, w := range wants {
			if !strings.Contains(txt, w) {
				missing = w
				break
			}
		}
		if missing == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %q on screen, got:\n%s", missing, txt)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// PR-1 in the editor: a built-in provider ID cannot be saved as a Custom API.
func TestCustomProviderEditorRejectsReservedProviderID(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	e.s.SetProviderAuthBridge(&extraMockBridge{})
	ct := openProvidersSettings(t, e)

	mustClick(t, ct, "+ 自定义 API")
	settle(ct)
	p := providerUI(e.s)
	e.s.setStr("prov:custom:id", &p.draftID, "openrouter")
	e.s.setStr("prov:custom:url", &p.draftBaseURL, "https://gateway.example.com/v1")
	p.draftModels = []CustomProviderModel{{ID: "gpt-4o", ContextWindow: 128000}}
	e.s.invalidate()
	waitForText(t, ct, "保留名称")

	mustClick(t, ct, "保存服务商")
	settle(ct)
	if got := e.s.settings.get().CustomProviders; len(got) != 0 {
		t.Fatalf("a Custom API with a reserved ID was saved: %+v", got)
	}
	if p.draftError == "" {
		t.Fatal("expected an error explaining why the provider was not saved")
	}

	// The same form saves once the ID is the user's own.
	e.s.setStr("prov:custom:id", &p.draftID, "my-openrouter")
	e.s.invalidate()
	settle(ct)
	mustClick(t, ct, "保存服务商")
	settle(ct)
	if got := e.s.settings.get().CustomProviders; len(got) != 1 || got[0].ID != "my-openrouter" {
		t.Fatalf("expected my-openrouter to be saved, got %+v", got)
	}
}

func TestClaudeSubscriptionAndCopilotPages(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	defer func() { Models = []string{"deepseek-v4-flash", "deepseek-v4-pro"} }()
	e, _ := newConsoleViewsTestEnv(t)
	resets := time.Now().Add(3 * time.Hour).UTC().Format(time.RFC3339)
	bridge := &extraMockBridge{
		claudeRefresh: ProviderOAuthState{
			State: "connected", AccountName: "Ada", AccountEmail: "ada@example.com",
			Models: []string{"claude-subscription/claude-sonnet-5-6"},
			Quota:  []ProviderQuotaBucket{quotaBucket(quotaLabelFiveHour, 71, resets), quotaBucket(quotaLabelWeekly, 93, "")},
		},
	}
	e.s.SetProviderAuthBridge(bridge)
	ct := openProvidersSettings(t, e)
	waitForText(t, ct, "Claude 订阅（Pro / Max）", "GitHub Copilot", "Anthropic API", "Google Gemini API", "OpenRouter", "网络代理")
	p := providerUI(e.s)

	// ---- Claude Subscription: browser sign-in, pasted code, quota bars ----
	mustClick(t, ct, "Claude 订阅（Pro / Max）")
	settle(ct)
	mustClick(t, ct, "使用 Claude 登录")
	waitForCondition(t, ct, 5*time.Second, func() bool { return p.claudeChallenge != nil })
	waitForText(t, ct, "在浏览器中打开授权页面 ↗", "提交授权码")
	if st := e.s.settings.get().ClaudeSubscription.State; st != "signing-in" {
		t.Fatalf("Claude state = %q, want signing-in", st)
	}

	e.s.setStr("prov:claude:code", &p.claudeCodeDraft, "the-code#s1")
	e.s.invalidate()
	settle(ct)
	mustClick(t, ct, "提交授权码")
	settle(ct)
	bridge.mu.Lock()
	submitted := bridge.claudeCode
	bridge.mu.Unlock()
	if submitted != "the-code#s1" {
		t.Fatalf("submitted code = %q", submitted)
	}

	// The bridge reports the finished sign-in from its own goroutine.
	go e.s.handleClaudeAuthFinished(ProviderOAuthState{
		State: "connected", AccountName: "Ada", AccountEmail: "ada@example.com", PlanUsage: true,
		Models: []string{"claude-subscription/claude-sonnet-5-6"},
		Quota:  []ProviderQuotaBucket{quotaBucket(quotaLabelFiveHour, 42, resets), quotaBucket(quotaLabelWeekly, 93, "")},
	}, nil)
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return e.s.settings.get().ClaudeSubscription.State == "connected"
	})
	// Fill-to-remaining: 42% used shows 58% left, 93% used shows 7% left.
	waitForText(t, ct, "ada@example.com", "5 小时", "剩余 58%", "7 天", "剩余 7%", "后重置", "claude-subscription/claude-sonnet-5-6")
	if p.claudeChallenge != nil {
		t.Fatal("the challenge must be gone once connected")
	}
	if !slices.Contains(Models, "claude-subscription/claude-sonnet-5-6") {
		t.Fatalf("model switcher lacks the Claude subscription model: %v", Models)
	}

	mustClick(t, ct, "刷新额度")
	waitForText(t, ct, "剩余 29%")

	mustClick(t, ct, "退出 Claude 登录")
	settle(ct)
	mustClick(t, ct, "确认退出 Claude")
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return e.s.settings.get().ClaudeSubscription.State == "signed-out"
	})
	if slices.Contains(Models, "claude-subscription/claude-sonnet-5-6") {
		t.Fatalf("model switcher still lists a signed-out provider's model: %v", Models)
	}
	mustClick(t, ct, "← 返回服务商")
	settle(ct)

	// ---- GitHub Copilot: device code, per-account models ----
	mustClick(t, ct, "GitHub Copilot")
	settle(ct)
	mustClick(t, ct, "使用 GitHub 登录")
	waitForCondition(t, ct, 5*time.Second, func() bool { return p.copilotChallenge != nil })
	waitForText(t, ct, "WDJB-MJHT", "打开 GitHub 设备验证页面 ↗", "https://github.com/login/device")

	go e.s.handleCopilotAuthFinished(ProviderOAuthState{
		State: "connected", AccountName: "GitHub Copilot", PlanUsage: true,
		Models: []string{"github-copilot/acct-model-a", "github-copilot/acct-model-b"},
	}, nil)
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return e.s.settings.get().GitHubCopilot.State == "connected"
	})
	waitForText(t, ct, "github-copilot/acct-model-a", "github-copilot/acct-model-b")
	if strings.Contains(collectText(ct), "WDJB-MJHT") {
		t.Fatal("the device code must be gone once connected")
	}

	mustClick(t, ct, "同步模型")
	waitForText(t, ct, "github-copilot/acct-model-c")
	if got := e.s.settings.get().GitHubCopilot.Models; !slices.Equal(got, []string{"github-copilot/acct-model-a", "github-copilot/acct-model-c"}) {
		t.Fatalf("synced Copilot models = %v", got)
	}
}

func TestBuiltinAPIKeyAndNetworkProxyPages(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	defer func() { Models = []string{"deepseek-v4-flash", "deepseek-v4-pro"} }()
	t.Cleanup(func() { _ = ai.SetProxyConfig(ai.ProxyConfig{}) })
	e, _ := newConsoleViewsTestEnv(t)
	bridge := &extraMockBridge{}
	e.s.SetProviderAuthBridge(bridge)
	ct := openProvidersSettings(t, e)
	p := providerUI(e.s)

	// ---- Anthropic API: several keys in one field ----
	mustClick(t, ct, "Anthropic API")
	settle(ct)
	e.s.setStr("prov:ak:anthropic", &p.akDraftAnthropic, "sk-ant-key-000001,\nsk-ant-key-000002")
	e.s.invalidate()
	settle(ct)
	mustClick(t, ct, "保存密钥")
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return bridge.storedKey("anthropic") == "sk-ant-key-000001,sk-ant-key-000002"
	})
	if got := e.s.settings.get().AnthropicAPIKey; got != "sk-ant-key-000001,sk-ant-key-000002" {
		t.Fatalf("AnthropicAPIKey = %q", got)
	}
	waitForText(t, ct, "已保存 2 个密钥", "已配置")
	if strings.Contains(collectText(ct), "sk-ant-key-000001") {
		t.Fatal("a saved key must never be shown in full")
	}

	mustClick(t, ct, "清除密钥")
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return e.s.settings.get().AnthropicAPIKey == "" && bridge.storedKey("anthropic") == ""
	})
	mustClick(t, ct, "← 返回服务商")
	settle(ct)

	// ---- OpenRouter: live catalog, and a catalog model as default ----
	mustClick(t, ct, "OpenRouter")
	settle(ct)
	mustClick(t, ct, "同步模型目录")
	waitForText(t, ct, "openrouter/vendor/model-one")
	mustClick(t, ct, "openrouter/vendor/model-one")
	waitForCondition(t, ct, 5*time.Second, func() bool {
		return e.s.settings.get().Model == "openrouter/vendor/model-one"
	})
	bridge.mu.Lock()
	pinned := slices.Clone(bridge.pinned)
	bridge.mu.Unlock()
	if !slices.Equal(pinned, []string{"openrouter/vendor/model-one"}) {
		t.Fatalf("a catalog model must be added to models.json before it becomes the default, pinned = %v", pinned)
	}
	mustClick(t, ct, "← 返回服务商")
	settle(ct)

	// ---- Network proxy ----
	mustClick(t, ct, "网络代理")
	waitForText(t, ct, "192.168.x", "localhost")
	mustClick(t, ct, "自定义代理")
	settle(ct)

	// A custom proxy without an address is refused, and nothing is saved.
	mustClick(t, ct, "应用代理设置")
	settle(ct)
	if p.proxyError == "" {
		t.Fatal("expected an error for a custom proxy without an address")
	}
	if got := e.s.settings.get().NetworkProxy; got.Mode != "" {
		t.Fatalf("an invalid proxy was saved: %+v", got)
	}

	e.s.setStr("prov:proxy:url", &p.proxyURLDraft, "socks5://127.0.0.1:7891")
	e.s.setStr("prov:proxy:bypass", &p.proxyBypassDraft, "corp.example, 172.20.0.0/16")
	e.s.invalidate()
	settle(ct)
	mustClick(t, ct, "应用代理设置")
	settle(ct)
	want := NetworkProxySettings{Mode: "custom", URL: "socks5://127.0.0.1:7891", Bypass: "corp.example, 172.20.0.0/16"}
	if got := e.s.settings.get().NetworkProxy; got != want {
		t.Fatalf("NetworkProxy = %+v, want %+v (proxyError=%q)", got, want, p.proxyError)
	}

	mustClick(t, ct, "直连")
	settle(ct)
	mustClick(t, ct, "应用代理设置")
	settle(ct)
	if got := e.s.settings.get().NetworkProxy; got.Mode != "direct" || got.URL != want.URL {
		t.Fatalf("NetworkProxy = %+v, want direct with the address kept for later", got)
	}
}

// Quota of a connected Antigravity account is read in the background when the page opens,
// and drawn as fill-to-remaining bars.
func TestAntigravityQuotaBarsLoadWhenPageOpens(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	defer func() { Models = []string{"deepseek-v4-flash", "deepseek-v4-pro"} }()
	e, _ := newConsoleViewsTestEnv(t)
	resets := time.Now().Add(100 * time.Minute).UTC().Format(time.RFC3339)
	bridge := &extraMockBridge{}
	bridge.acpRefreshAcc = AntigravityACPAccount{
		ID: "global", Email: "alice.google@gmail.com", State: "connected", IsGlobal: true,
		Models: []string{"antigravity/gemini-3.8-pro"},
		Quota:  []ProviderQuotaBucket{quotaBucket(quotaLabelFiveHour, 72, resets), quotaBucket(quotaLabelWeekly, 95, "")},
	}
	e.s.SetProviderAuthBridge(bridge)
	e.s.settings.update(func(x *Settings) {
		x.AntigravityACP.Accounts = []AntigravityACPAccount{
			{ID: "global", Label: "默认全局账号", Email: "alice.google@gmail.com", State: "connected", IsGlobal: true},
		}
	})
	ct := openProvidersSettings(t, e)

	mustClick(t, ct, "Antigravity ACP（Google Auth）")
	waitForText(t, ct, "5 小时", "剩余 28%", "7 天", "剩余 5%", "后重置")
	acc := e.s.settings.get().AntigravityACP.Accounts[0]
	if acc.Label != "默认全局账号" || len(acc.Quota) != 2 {
		t.Fatalf("saved account = %+v, want its label kept and both quota windows", acc)
	}
}
