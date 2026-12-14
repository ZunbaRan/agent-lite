package shell

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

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
	if err := ct.Click("测试连接"); err != nil {
		t.Fatalf("click 测试连接: %v", err)
	}
	settle(ct)
	if !strings.Contains(collectText(ct), "118ms") {
		t.Fatalf("expected connection latency 118ms in banner, got:\n%s", collectText(ct))
	}
	if err := ct.Click("拉取远程模型"); err != nil {
		t.Fatalf("click 拉取远程模型: %v", err)
	}
	settle(ct)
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
	settle(ct)
	oaTxt := collectText(ct)
	for _, want := range []string{"Alice", "alice@example.com", "已连接", "gpt-5.4"} {
		if !strings.Contains(oaTxt, want) {
			t.Fatalf("expected %q in connected OpenAI Auth view, got:\n%s", want, oaTxt)
		}
	}
	if err := ct.Click("刷新模型"); err != nil {
		t.Fatalf("click refresh OpenAI models: %v", err)
	}
	settle(ct)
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
	settle(ct)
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
	settle(ct)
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
