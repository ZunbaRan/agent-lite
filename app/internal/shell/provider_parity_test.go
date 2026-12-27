package shell

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/acp"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/store"
	"agentlite/internal/theme"
)

type recordingACPBackend struct {
	*agent.Fake
	mu      sync.Mutex
	acpCfgs []pigo.ACPRuntimeConfig
	model   string
	think   string
}

func (r *recordingACPBackend) SetACPConfig(cfg pigo.ACPRuntimeConfig) {
	r.mu.Lock()
	r.acpCfgs = append(r.acpCfgs, cfg)
	r.mu.Unlock()
}

func (r *recordingACPBackend) SetModel(model, thinking string) error {
	r.mu.Lock()
	r.model = model
	r.think = thinking
	r.mu.Unlock()
	return r.Fake.SetModel(model, thinking)
}

func (r *recordingACPBackend) lastACPConfig() (pigo.ACPRuntimeConfig, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.acpCfgs) == 0 {
		return pigo.ACPRuntimeConfig{}, false
	}
	return r.acpCfgs[len(r.acpCfgs)-1], true
}

func TestKeylessSetupUnblocksOnOpenAIOAuthAndAntigravityACP(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	defer func() { Models = []string{"deepseek-v4-flash", "deepseek-v4-pro"} }()

	root := t.TempDir()
	dir, err := store.Open(root + "/data")
	if err != nil {
		t.Fatal(err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	recBackend := &recordingACPBackend{Fake: agent.NewFake()}
	s, err := New(Options{
		Data:         data,
		Registry:     capability.New(),
		Bus:          bus.New(),
		Backend:      recBackend,
		Dir:          dir,
		SettingsPath: root + "/setting.json",
		AgentDir:     root + "/pi-agent",
		HasKey:       false, // zero DeepSeek API key!
		PiOK:         true,
		UIChinese:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !s.needsSetup() {
		t.Fatal("expected needsSetup() == true before any provider is configured")
	}

	// Simulate Antigravity ACP Google sign-in finishing with live discovered models & effort tiers.
	bridge := s.providerBridge.(*PiGoProviderBridge)
	bridge.acpProbe = func(acp.AuthOptions) acp.SignInStatus {
		return acp.SignInStatus{BinaryFound: true, SignedIn: true, AccountHint: "leo@google.com"}
	}
	bridge.acpQuota = func(context.Context, acp.AuthOptions) (acp.QuotaSnapshot, error) {
		return acp.QuotaSnapshot{
			FiveHour: &acp.QuotaBucket{UsedPercent: 12},
			Weekly:   &acp.QuotaBucket{UsedPercent: 25},
		}, nil
	}
	bridge.acpDiscover = func(context.Context, acp.DiscoverOptions) ([]ai.Model, error) {
		return []ai.Model{
			{
				ID:               "gemini-4-neon",
				Name:             "Gemini 4 Neon",
				API:              acp.DriverName,
				Provider:         acp.ProviderID,
				Reasoning:        true,
				ThinkingLevelMap: map[string]any{"off": nil, "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh"},
			},
			{
				ID:               "gemini-4-carbon",
				Name:             "Gemini 4 Carbon",
				API:              acp.DriverName,
				Provider:         acp.ProviderID,
				Reasoning:        true,
				ThinkingLevelMap: map[string]any{"off": nil, "low": "low", "medium": "medium", "high": "high"},
			},
			{
				ID:               "claude-opus-5-5",
				Name:             "Claude Opus 5.5",
				API:              acp.DriverName,
				Provider:         acp.ProviderID,
				Reasoning:        true,
				ThinkingLevelMap: map[string]any{"off": nil, "low": "low", "medium": "medium", "high": "high"},
			},
			{
				ID:        "gemini-pro-orchestrator",
				Name:      "Orchestrator (Carbon)",
				API:       acp.DriverName,
				Provider:  acp.ProviderID,
				Reasoning: false,
			},
			{
				ID:               "gemini-3.8-flash",
				Name:             "Gemini 3.8 Flash",
				API:              acp.DriverName,
				Provider:         acp.ProviderID,
				Reasoning:        true,
				ThinkingLevelMap: map[string]any{"off": nil, "low": "low", "medium": "medium", "high": "high"},
			},
		}, nil
	}

	acc, err := bridge.AntigravityRefresh("global")
	if err != nil {
		t.Fatalf("AntigravityRefresh: %v", err)
	}
	s.mergeACPAccount(acc)

	// 1. Keyless user must immediately clear needsSetup() and auto-switch off unauthenticated deepseek-v4-flash!
	if s.needsSetup() {
		t.Fatal("needsSetup() remained true after Antigravity ACP sign-in without a DeepSeek key")
	}
	st := s.settings.get()
	if st.Model != "antigravity/gemini-4-neon" {
		t.Fatalf("default model = %q, want auto-selected antigravity/gemini-4-neon", st.Model)
	}

	// 2. All 5 discovered ACP models must be exposed in global Models (no truncation to 3!).
	for _, want := range []string{
		"antigravity/gemini-4-neon",
		"antigravity/gemini-4-carbon",
		"antigravity/claude-opus-5-5",
		"antigravity/gemini-pro-orchestrator",
		"antigravity/gemini-3.8-flash",
	} {
		if !slices.Contains(Models, want) {
			t.Fatalf("global Models %v missing discovered ACP model %q", Models, want)
		}
	}

	// 3. Per-model thinking levels & clamping must reflect live discovery (medium & xhigh preserved; off for Orchestrator).
	if got := wbSupportedThinkingLevels("antigravity/gemini-4-neon"); !slices.Equal(got, []string{"low", "medium", "high", "xhigh"}) {
		t.Fatalf("gemini-4-neon levels = %v, want [low medium high xhigh]", got)
	}
	if got := wbClampThinkingForModel("antigravity/gemini-4-neon", "xhigh"); got != "xhigh" {
		t.Fatalf("gemini-4-neon clamp(xhigh) = %q, want xhigh", got)
	}
	if got := wbClampThinkingForModel("antigravity/gemini-4-carbon", "medium"); got != "medium" {
		t.Fatalf("gemini-4-carbon clamp(medium) = %q, want medium", got)
	}
	if got := wbSupportedThinkingLevels("antigravity/gemini-pro-orchestrator"); !slices.Equal(got, []string{"off"}) {
		t.Fatalf("gemini-pro-orchestrator levels = %v, want [off]", got)
	}

	// 4. OpenAI Codex levels must also preserve medium & xhigh and expose > 4 models without truncation.
	oaModels := openAIModelsForProvider(openAIAuthModeCodex)
	if len(oaModels) <= 4 {
		t.Fatalf("expected > 4 OpenAI Codex models, got %v", oaModels)
	}
	s.saveOAuthState("", ProviderOAuthState{
		State:       "connected",
		AccountName: "ChatGPT Plus",
		PlanUsage:   true,
		Models:      oaModels,
	})
	for _, m := range oaModels {
		if !slices.Contains(Models, m) {
			t.Fatalf("global Models truncated OpenAI model %q (Models=%v)", m, Models)
		}
	}
	if got := wbClampThinkingForModel("openai-codex/gpt-5.4", "xhigh"); got != "xhigh" {
		t.Fatalf("openai-codex/gpt-5.4 clamp(xhigh) = %q, want xhigh", got)
	}
	if got := wbClampThinkingForModel("openai-codex/gpt-5.4", "medium"); got != "medium" {
		t.Fatalf("openai-codex/gpt-5.4 clamp(medium) = %q, want medium", got)
	}

	// 5. Multi-account Antigravity ACP profile switch + CLI args hot-push to backend.
	workDir := root + "/agy-work-profile"
	s.mergeACPAccount(AntigravityACPAccount{
		ID:        "work",
		Label:     "Work",
		Email:     "work@company.com",
		ConfigDir: workDir,
		State:     "connected",
		Models:    []string{"antigravity/gemini-4-carbon"},
	})

	ct := ui.NewTester(s.ConsoleView, consoleDefaultW, 1280)
	settle(ct)
	viewsExt(s).settingsTab = "models"
	s.consoleSwitchView(cViewSettings)
	settle(ct)

	// Verify grouped multi-provider default-model card renders cleanly with 15+ models & exact effort pills.
	modelsTabTxt := collectText(ct)
	for _, want := range []string{"OpenAI · ChatGPT Plan", "Google Antigravity · ACP", "Gemini 4 Neon", "超高"} {
		if !strings.Contains(modelsTabTxt, want) {
			t.Fatalf("Settings -> Models grouped picker missing %q, got:\n%s", want, modelsTabTxt)
		}
	}

	if err := ct.Click("Antigravity ACP（Google Auth）"); err != nil {
		t.Fatalf("open Antigravity ACP subpage: %v", err)
	}
	settle(ct)

	if err := ct.Click("设为当前"); err != nil {
		t.Fatalf("click 设为当前 on Work account: %v", err)
	}
	settle(ct)

	if got := s.settings.get().AntigravityACP.ActiveAccountID; got != "work" {
		t.Fatalf("ActiveAccountID = %q, want work", got)
	}
	lastACP, ok := recBackend.lastACPConfig()
	if !ok || lastACP.ProfileDir != workDir {
		t.Fatalf("backend did not receive hot-updated ProfileDir=%q: ok=%v cfg=%+v", workDir, ok, lastACP)
	}

	// Wait briefly for any async SetModel goroutine before assertions complete.
	time.Sleep(20 * time.Millisecond)
}
