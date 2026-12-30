package pigo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/oauth"
)

func TestPigoOpenAIOAuthRuntimeReloadAndModelSwitch(t *testing.T) {
	if !strings.Contains(Version, "1.12.0") {
		t.Fatalf("expected pigo.Version to report 1.12.0, got %q", Version)
	}

	agentDir := t.TempDir()
	cwd := t.TempDir()

	b := New(Config{
		AgentDir:          agentDir,
		Cwd:               cwd,
		NoSession:         true,
		Provider:          "deepseek",
		Model:             "deepseek-v4-flash",
		Thinking:          "low",
		DisableSubagents:  true,
		Env:               map[string]string{"DEEPSEEK_API_KEY": "test-ds-key"},
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	// Write a fresh OpenAI Codex OAuth credential into <agentDir>/auth.json AFTER startup.
	store, err := ai.LoadAuthStorage(filepath.Join(agentDir, "auth.json"))
	if err != nil {
		t.Fatalf("LoadAuthStorage: %v", err)
	}
	if err := store.Set(oauth.OpenAICodexProviderID, ai.Credential{
		Type:      ai.CredentialOAuth,
		Access:    "test_oauth_access_token",
		Refresh:   "test_oauth_refresh_token",
		Expires:   ai.NowMillis() + 3600*1000,
		ClientID:  oauth.OpenAICodexClientID,
		AccountID: "acct_test_1",
	}); err != nil {
		t.Fatalf("store.Set: %v", err)
	}

	// Write a Custom API provider into <agentDir>/models.json AFTER startup.
	modelsJSON := `{
  "providers": {
    "corp-gw": {
      "name": "Corp Gateway",
      "baseUrl": "https://gateway.example.com/v1",
      "api": "openai-responses",
      "apiKey": "test-gw-key",
      "models": [
        { "id": "qwen3-coder", "contextWindow": 256000, "reasoning": true }
      ]
    }
  }
}`
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(modelsJSON), 0o600); err != nil {
		t.Fatalf("write models.json: %v", err)
	}

	// ReloadAuth should make both openai-codex and corp-gw immediately available.
	if err := b.ReloadAuth(); err != nil {
		t.Fatalf("ReloadAuth: %v", err)
	}
	avail := b.AvailableModels()
	hasCodex := false
	hasCustom := false
	for _, m := range avail {
		if m.Provider == oauth.OpenAICodexProviderID && m.ID == "gpt-5.4" {
			hasCodex = true
		}
		if m.Provider == "corp-gw" && m.ID == "qwen3-coder" {
			hasCustom = true
		}
	}
	if !hasCodex {
		t.Fatalf("expected AvailableModels to include openai-codex/gpt-5.4 after OAuth login")
	}
	if !hasCustom {
		t.Fatalf("expected AvailableModels to include corp-gw/qwen3-coder after models.json sync")
	}

	// Switch to openai-codex/gpt-5.4
	if err := b.SetModel("openai-codex/gpt-5.4", "high"); err != nil {
		t.Fatalf("SetModel(openai-codex/gpt-5.4): %v", err)
	}
	prov, mod, _ := b.CurrentProviderModelThinking()
	if prov != oauth.OpenAICodexProviderID || mod != "gpt-5.4" {
		t.Fatalf("got (%q, %q), want (%q, %q)", prov, mod, oauth.OpenAICodexProviderID, "gpt-5.4")
	}

	// Switch to openai/gpt-5.4 (same model ID, different provider!) must NOT be skipped as no-op.
	if err := b.SetModel("openai/gpt-5.4", "high"); err != nil {
		t.Fatalf("SetModel(openai/gpt-5.4): %v", err)
	}
	prov, mod, _ = b.CurrentProviderModelThinking()
	if prov != oauth.OpenAIProviderID || mod != "gpt-5.4" {
		t.Fatalf("got (%q, %q), want (%q, %q)", prov, mod, oauth.OpenAIProviderID, "gpt-5.4")
	}

	// Switch via unqualified model ID ("gpt-5.3-codex") resolves to authenticated openai-codex provider.
	if err := b.SetModel("gpt-5.3-codex", "low"); err != nil {
		t.Fatalf("SetModel(gpt-5.3-codex): %v", err)
	}
	prov, mod, _ = b.CurrentProviderModelThinking()
	if prov != oauth.OpenAICodexProviderID || mod != "gpt-5.3-codex" {
		t.Fatalf("got (%q, %q), want (%q, %q)", prov, mod, oauth.OpenAICodexProviderID, "gpt-5.3-codex")
	}

	// Switch to custom provider model
	if err := b.SetModel("corp-gw/qwen3-coder", "low"); err != nil {
		t.Fatalf("SetModel(corp-gw/qwen3-coder): %v", err)
	}
	prov, mod, _ = b.CurrentProviderModelThinking()
	if prov != "corp-gw" || mod != "qwen3-coder" {
		t.Fatalf("got (%q, %q), want (corp-gw, qwen3-coder)", prov, mod)
	}

	// Remove corp-gw from models.json and verify ReloadAuth unregisters it.
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(`{"providers":{}}`), 0o600); err != nil {
		t.Fatalf("clear models.json: %v", err)
	}
	if err := b.ReloadAuth(); err != nil {
		t.Fatalf("ReloadAuth after delete: %v", err)
	}
	if _, stillHas := b.Runtime().Registry().Provider("corp-gw"); stillHas {
		t.Fatal("expected corp-gw custom provider to be unregistered after removal from models.json")
	}

	// Restart / fresh startup with Provider="deepseek" + Model="openai-codex/gpt-5.4"
	// (matching main.go loading a saved OpenAI default model from setting.json).
	b2 := New(Config{
		AgentDir:         agentDir,
		Cwd:              cwd,
		NoSession:        true,
		Provider:         "deepseek",
		Model:            "openai-codex/gpt-5.4",
		Thinking:         "high",
		DisableSubagents: true,
	})
	if err := b2.Start(); err != nil {
		t.Fatalf("b2.Start with saved openai-codex/gpt-5.4: %v", err)
	}
	defer b2.Close()
	prov2, mod2, _ := b2.CurrentProviderModelThinking()
	if prov2 != oauth.OpenAICodexProviderID || mod2 != "gpt-5.4" {
		t.Fatalf("b2 startup model = (%q, %q), want (%q, %q)", prov2, mod2, oauth.OpenAICodexProviderID, "gpt-5.4")
	}
}
