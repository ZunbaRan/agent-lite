package shell

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/store"
)

type reloadTrackingBackend struct {
	*agent.Fake
	reloadCount int
	setModels   []string
}

func (b *reloadTrackingBackend) ReloadAuth() error {
	b.reloadCount++
	return nil
}

func (b *reloadTrackingBackend) SetModel(model, thinking string) error {
	b.setModels = append(b.setModels, model)
	return b.Fake.SetModel(model, thinking)
}

func newFreshSetupShell(t *testing.T, lang string, onKey func(string) error, onReady func(model, thinking string) error) (*Shell, *reloadTrackingBackend) {
	t.Helper()
	t.Setenv("DEEPSEEK_API_KEY", "")
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	fake := &reloadTrackingBackend{Fake: agent.NewFake()}
	s, err := New(Options{
		Data:            data,
		Registry:        capability.New(),
		Bus:             bus.New(),
		Backend:         fake,
		Dir:             dir,
		UIChinese:       lang == LangZH,
		HasKey:          false,
		PiOK:            true,
		OnKey:           onKey,
		OnProviderReady: onReady,
	})
	if err != nil {
		t.Fatalf("shell.New: %v", err)
	}
	if lang != "" {
		s.settings.update(func(x *Settings) { x.Language = lang })
		s.uiChinese = lang == LangZH
	}
	return s, fake
}

func TestHasReadyProviderAndResolveReadyModel(t *testing.T) {
	empty := defaultSettings()
	if HasReadyProvider(empty, "") {
		t.Fatal("empty settings with no env key should not be ready")
	}

	// DeepSeek via settings
	dsCfg := defaultSettings()
	dsCfg.DeepSeekAPIKey = "sk-deepseek-test-1234567890"
	if !HasReadyProvider(dsCfg, "") {
		t.Fatal("DeepSeek settings key should be ready")
	}
	if got := ResolveReadyModel(dsCfg, "", ""); got != "deepseek-v4-flash" {
		t.Fatalf("DeepSeek ResolveReadyModel = %q, want deepseek-v4-flash", got)
	}

	// DeepSeek via env
	if !HasReadyProvider(empty, "sk-env-deepseek-1234567890") {
		t.Fatal("DeepSeek env key should be ready")
	}

	// Disabled Custom API should NOT be ready
	disabledCustom := defaultSettings()
	disabledCustom.CustomProviders = []CustomProviderConfig{
		{
			ID:       "corp-gw",
			Protocol: "openai-completions",
			BaseURL:  "https://gw.example.com/v1",
			Enabled:  false,
			Models:   []CustomProviderModel{{ID: "gpt-4.1"}},
		},
	}
	if HasReadyProvider(disabledCustom, "") {
		t.Fatal("disabled custom provider should not be ready")
	}

	// Enabled Custom API with default unconfigured deepseek model -> resolves to custom model
	enabledCustom := disabledCustom
	enabledCustom.CustomProviders[0].Enabled = true
	if !HasReadyProvider(enabledCustom, "") {
		t.Fatal("enabled custom provider should be ready")
	}
	if got := ResolveReadyModel(enabledCustom, "", ""); got != "corp-gw/gpt-4.1" {
		t.Fatalf("Custom ResolveReadyModel = %q, want corp-gw/gpt-4.1", got)
	}

	// Connected OpenAI Auth (no DeepSeek key)
	oaCfg := defaultSettings()
	oaCfg.OpenAIAuth = ProviderOAuthState{
		State:  "connected",
		Models: []string{"openai-codex/gpt-5.4", "openai-codex/gpt-5.3-codex"},
	}
	if !HasReadyProvider(oaCfg, "") {
		t.Fatal("connected OpenAI Auth should be ready")
	}
	if got := ResolveReadyModel(oaCfg, "", ""); got != "openai-codex/gpt-5.4" {
		t.Fatalf("OpenAI ResolveReadyModel = %q, want openai-codex/gpt-5.4", got)
	}
	// Existing valid OpenAI model is preserved on relaunch
	oaCfg.Model = "openai-codex/gpt-5.3-codex"
	if got := ResolveReadyModel(oaCfg, "", ""); got != "openai-codex/gpt-5.3-codex" {
		t.Fatalf("OpenAI preserved model = %q, want openai-codex/gpt-5.3-codex", got)
	}

	// Connected Antigravity ACP (no DeepSeek key)
	acpCfg := defaultSettings()
	acpCfg.AntigravityACP.Accounts = []AntigravityACPAccount{
		{
			ID:       "global",
			State:    "connected",
			Models:   []string{"antigravity/gemini-3.8-pro"},
			IsGlobal: true,
		},
	}
	if !HasReadyProvider(acpCfg, "") {
		t.Fatal("connected Antigravity ACP should be ready")
	}
	if got := ResolveReadyModel(acpCfg, "", ""); got != "antigravity/gemini-3.8-pro" {
		t.Fatalf("Antigravity ResolveReadyModel = %q, want antigravity/gemini-3.8-pro", got)
	}
}

func TestSetupCardInvalidDeepSeekKeyRetainsInput(t *testing.T) {
	s, _ := newFreshSetupShell(t, LangEN, func(k string) error {
		if !strings.HasPrefix(k, "sk-") || len(k) < 20 {
			return errors.New("That doesn't look like a DeepSeek key (they start with sk-).")
		}
		sKey := strings.TrimSpace(k)
		_ = sKey
		return nil
	}, nil)

	tt := ui.NewTester(s.PanelView, panelW, panelH)
	if !tt.HasText("Connect DeepSeek") {
		t.Fatalf("expected default DeepSeek setup card, got %q", tt.Texts())
	}

	// Check provider-neutral setup-gate copy in chat send notice
	s.send("hello before setup", "typed")
	if !s.needsSetup() {
		t.Fatal("expected needsSetup() to remain true")
	}
	tt.Frame()
	if tt.HasText("Connect DeepSeek first") {
		t.Fatal("panel composer placeholder should not hardcode DeepSeek")
	}
	for _, m := range s.chat.msgs {
		if m.role == roleNotice && strings.Contains(strings.ToLower(m.text), "deepseek") {
			t.Fatalf("setup-gate notice should be provider-neutral, got %q", m.text)
		}
	}

	// Enter an invalid key and submit
	if err := tt.Click("DeepSeek API key"); err != nil {
		t.Fatalf("click api key input: %v", err)
	}
	tt.Type("bad-key-typo")
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click Save: %v", err)
	}
	tt.Frame()

	if !s.needsSetup() {
		t.Fatal("invalid key should not clear setup gate")
	}
	if !strings.Contains(s.chat.keyError, "sk-") {
		t.Fatalf("expected validation error, got %q", s.chat.keyError)
	}
	if s.chat.keyInput != "bad-key-typo" {
		t.Fatalf("expected chat.keyInput preserved as %q, got %q", "bad-key-typo", s.chat.keyInput)
	}
	if got := s.strSig("chat:keyInput", &s.chat.keyInput).Peek(); got != "bad-key-typo" {
		t.Fatalf("expected chat:keyInput signal preserved as %q, got %q", "bad-key-typo", got)
	}

	// Fix the key and save successfully
	s.setStr("chat:keyInput", &s.chat.keyInput, "sk-valid-deepseek-key-0123456789")
	s.invalidate()
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click Save with valid key: %v", err)
	}
	tt.Frame()

	if s.needsSetup() || !s.hasKey {
		t.Fatal("valid key should clear setup gate")
	}
	if s.chat.keyInput != "" || s.strSig("chat:keyInput", &s.chat.keyInput).Peek() != "" {
		t.Fatalf("expected chat:keyInput cleared after successful save, got %q", s.chat.keyInput)
	}
}

func TestSetupCardMultiProviderOpenAIAuth(t *testing.T) {
	var readyModel string
	readyCalls := 0
	s, fake := newFreshSetupShell(t, LangEN, nil, func(model, thinking string) error {
		readyCalls++
		readyModel = model
		return nil
	})
	s.SetProviderAuthBridge(&mockProviderAuthBridge{
		oaSignInState: ProviderOAuthState{
			State:        "connected",
			AccountName:  "ChatGPT Plus",
			AccountEmail: "user@example.com",
			PlanUsage:    true,
			Models:       []string{"openai-codex/gpt-5.4", "openai-codex/gpt-5.3-codex"},
		},
	})

	tt := ui.NewTester(s.PanelView, panelW, panelH)
	if !tt.HasText("OpenAI Auth") || !tt.HasText("Antigravity ACP") || !tt.HasText("Custom API") {
		t.Fatalf("expected 4-provider selector on setup card, got %q", tt.Texts())
	}

	if err := tt.Click("OpenAI Auth"); err != nil {
		t.Fatalf("click OpenAI Auth tab: %v", err)
	}
	tt.Frame()

	if err := tt.Click("Sign in with OpenAI"); err != nil {
		t.Fatalf("click Sign in with OpenAI: %v", err)
	}
	waitForCondition(t, tt, 2*time.Second, func() bool {
		return !s.needsSetup() && readyCalls > 0
	})

	if s.needsSetup() || !s.hasKey {
		t.Fatal("OpenAI Auth sign-in should unlock setup gate")
	}
	if readyCalls != 1 || readyModel != "openai-codex/gpt-5.4" {
		t.Fatalf("OnProviderReady = (%d, %q), want (1, openai-codex/gpt-5.4)", readyCalls, readyModel)
	}
	if got := s.Settings().Model; got != "openai-codex/gpt-5.4" {
		t.Fatalf("Settings().Model = %q, want openai-codex/gpt-5.4", got)
	}
	if fake.reloadCount == 0 {
		t.Fatal("expected ReloadAuth to be called on backend")
	}

	s.send("hello from openai", "typed")
	waitForPrompt(t, fake.Fake, "hello from openai")
}

func waitForPrompt(t *testing.T, fake *agent.Fake, substr string) {
	t.Helper()
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		for _, p := range fake.PromptsCopy() {
			if strings.Contains(p, substr) {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("expected prompt containing %q, got %v", substr, fake.PromptsCopy())
}

func TestSetupCardMultiProviderAntigravityACP(t *testing.T) {
	var readyModel string
	readyCalls := 0
	s, fake := newFreshSetupShell(t, LangEN, nil, func(model, thinking string) error {
		readyCalls++
		readyModel = model
		return nil
	})
	s.SetProviderAuthBridge(&mockProviderAuthBridge{
		acpSignInAcc: AntigravityACPAccount{
			ID:       "global",
			Label:    "Global account",
			Email:    "dev@gmail.com",
			State:    "connected",
			Models:   []string{"antigravity/gemini-3.8-pro"},
			IsGlobal: true,
		},
	})

	tt := ui.NewTester(s.PanelView, panelW, panelH)
	if err := tt.Click("Antigravity ACP"); err != nil {
		t.Fatalf("click Antigravity ACP tab: %v", err)
	}
	tt.Frame()

	if err := tt.Click("Sign in with Google"); err != nil {
		t.Fatalf("click Sign in with Google: %v", err)
	}
	waitForCondition(t, tt, 2*time.Second, func() bool {
		return !s.needsSetup() && readyCalls > 0
	})

	if s.needsSetup() || !s.hasKey {
		t.Fatal("Antigravity ACP sign-in should unlock setup gate")
	}
	if readyCalls != 1 || readyModel != "antigravity/gemini-3.8-pro" {
		t.Fatalf("OnProviderReady = (%d, %q), want (1, antigravity/gemini-3.8-pro)", readyCalls, readyModel)
	}
	if got := s.Settings().Model; got != "antigravity/gemini-3.8-pro" {
		t.Fatalf("Settings().Model = %q, want antigravity/gemini-3.8-pro", got)
	}

	s.send("hello from antigravity", "typed")
	waitForPrompt(t, fake.Fake, "hello from antigravity")
}

func TestSetupCardMultiProviderCustomAPI(t *testing.T) {
	var readyModel string
	readyCalls := 0
	s, fake := newFreshSetupShell(t, LangEN, nil, func(model, thinking string) error {
		readyCalls++
		readyModel = model
		return nil
	})
	s.SetProviderAuthBridge(&mockProviderAuthBridge{
		probeRes: ProviderProbeResult{OK: true, LatencyMs: 42},
	})

	tt := ui.NewTester(s.PanelView, panelW, 1200)
	if err := tt.Click("Custom API"); err != nil {
		t.Fatalf("click Custom API tab: %v", err)
	}
	tt.Frame()

	p := providerUI(s)
	s.setStr("prov:custom:id", &p.draftID, "corp-gw")
	s.setStr("prov:custom:name", &p.draftDisplayName, "Corp Gateway")
	s.setStr("prov:custom:url", &p.draftBaseURL, "https://gateway.example.com/v1")
	s.setStr("prov:custom:key", &p.draftAPIKey, "sk-custom-test-key")
	p.draftProtocol = "anthropic-messages"
	p.draftModels = []CustomProviderModel{{ID: "claude-sonnet-4-5", ContextWindow: 200000, Reasoning: true}}
	s.invalidate()
	tt.Frame()

	if err := tt.Click("Save provider"); err != nil {
		t.Fatalf("click Save provider: %v", err)
	}
	tt.Frame()

	if s.needsSetup() || !s.hasKey {
		t.Fatal("Custom API save should unlock setup gate")
	}
	if readyCalls != 1 || readyModel != "corp-gw/claude-sonnet-4-5" {
		t.Fatalf("OnProviderReady = (%d, %q), want (1, corp-gw/claude-sonnet-4-5)", readyCalls, readyModel)
	}
	if got := s.Settings().Model; got != "corp-gw/claude-sonnet-4-5" {
		t.Fatalf("Settings().Model = %q, want corp-gw/claude-sonnet-4-5", got)
	}

	s.send("hello from custom api", "typed")
	waitForPrompt(t, fake.Fake, "hello from custom api")
}

func TestAsyncOAuthCallbacksDismissSetupCard(t *testing.T) {
	t.Run("OpenAIAuthFinished", func(t *testing.T) {
		readyCalls := 0
		s, fake := newFreshSetupShell(t, LangEN, nil, func(model, thinking string) error {
			readyCalls++
			return nil
		})
		s.handleOpenAIAuthFinished(ProviderOAuthState{
			State:        "connected",
			AccountName:  "ChatGPT Pro",
			AccountEmail: "pro@example.com",
			PlanUsage:    true,
			Models:       []string{"openai-codex/gpt-5.4"},
		}, nil)
		for s.runQueued() > 0 {
		}
		if s.needsSetup() || !s.hasKey {
			t.Fatal("handleOpenAIAuthFinished(connected) should clear setup gate")
		}
		if readyCalls != 1 {
			t.Fatalf("OnProviderReady calls = %d, want 1", readyCalls)
		}
		if got := s.Settings().Model; got != "openai-codex/gpt-5.4" {
			t.Fatalf("Model = %q, want openai-codex/gpt-5.4", got)
		}
		if fake.reloadCount == 0 {
			t.Fatal("expected ReloadAuth called")
		}
		for _, m := range s.chat.msgs {
			if m.setup == "key" {
				t.Fatal("setup card should be dismissed after OpenAI OAuth completion")
			}
		}
	})

	t.Run("AntigravityAuthFinished", func(t *testing.T) {
		readyCalls := 0
		s, fake := newFreshSetupShell(t, LangEN, nil, func(model, thinking string) error {
			readyCalls++
			return nil
		})
		s.handleAntigravityAuthFinished(AntigravityACPAccount{
			ID:       "global",
			Email:    "user@gmail.com",
			State:    "connected",
			Models:   []string{"antigravity/gemini-3.8-pro"},
			IsGlobal: true,
		}, nil)
		for s.runQueued() > 0 {
		}
		if s.needsSetup() || !s.hasKey {
			t.Fatal("handleAntigravityAuthFinished(connected) should clear setup gate")
		}
		if readyCalls != 1 {
			t.Fatalf("OnProviderReady calls = %d, want 1", readyCalls)
		}
		if got := s.Settings().Model; got != "antigravity/gemini-3.8-pro" {
			t.Fatalf("Model = %q, want antigravity/gemini-3.8-pro", got)
		}
		if fake.reloadCount == 0 {
			t.Fatal("expected ReloadAuth called")
		}
		for _, m := range s.chat.msgs {
			if m.setup == "key" {
				t.Fatal("setup card should be dismissed after Antigravity OAuth completion")
			}
		}
	})
}
