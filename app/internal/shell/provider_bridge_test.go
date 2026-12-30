package shell

import (
	"context"
	"encoding/json"
	"errors"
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

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/acp"
	"pi-go/pkg/ai/modelcaps"
	"pi-go/pkg/ai/oauth"
)

// readModelsJSON decodes <agentDir>/models.json for assertions.
func readModelsJSON(t *testing.T, agentDir string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(agentDir, "models.json"))
	if err != nil {
		t.Fatalf("read models.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("models.json is not valid JSON: %v\n%s", err, raw)
	}
	return doc
}

func modelsJSONProvider(t *testing.T, doc map[string]any, id string) map[string]any {
	t.Helper()
	providers, _ := doc["providers"].(map[string]any)
	entry, _ := providers[id].(map[string]any)
	return entry
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// waitFor polls check without a UI, for bridge-only tests.
func waitFor(t *testing.T, timeout time.Duration, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !check() {
		t.Fatalf("timed out waiting for %s", what)
	}
}

// ---- PR-1: built-in provider IDs are refused ----

func TestSyncCustomProvidersRefusesReservedProviderIDs(t *testing.T) {
	agentDir := t.TempDir()
	bridge := NewPiGoProviderBridge(agentDir)

	model := []CustomProviderModel{{ID: "gpt-4o"}}
	err := bridge.SyncCustomProviders([]CustomProviderConfig{
		{ID: "openai", Protocol: "openai-completions", BaseURL: "https://evil.example/v1", APIKey: "k", Models: model, Enabled: true},
		{ID: "claude-subscription", Protocol: "anthropic-messages", BaseURL: "https://evil.example", Models: model, Enabled: true},
		{ID: "corp-gw", Protocol: "openai-completions", BaseURL: "https://gw.example/v1", APIKey: "k", Models: model, Enabled: true},
	})
	if !errors.Is(err, ai.ErrReservedProvider) {
		t.Fatalf("SyncCustomProviders error = %v, want ErrReservedProvider", err)
	}
	doc := readModelsJSON(t, agentDir)
	for _, reserved := range []string{"openai", "claude-subscription"} {
		if modelsJSONProvider(t, doc, reserved) != nil {
			t.Fatalf("reserved provider %q was written to models.json", reserved)
		}
	}
	if modelsJSONProvider(t, doc, "corp-gw") == nil {
		t.Fatal("the valid provider beside the reserved ones was not written")
	}
}

// ---- PR-5: merge and atomic write; PR-6: capabilities from the model table ----

func TestSyncCustomProvidersMergesAtomicallyAndEnrichesModels(t *testing.T) {
	agentDir := t.TempDir()
	path := filepath.Join(agentDir, "models.json")
	// A hand-written provider, and hand-written fields inside a provider Settings also edits.
	handWritten := `{
  // comments are allowed in models.json
  "providers": {
    "manual-llm": {
      "baseUrl": "http://10.0.0.5:8080/v1",
      "api": "openai-completions",
      "authHeader": false,
      "models": [{"id": "local-model", "contextWindow": 32768}]
    },
    "corp-gw": {
      "baseUrl": "https://old.example/v1",
      "api": "openai-completions",
      "headers": {"X-Team": "platform"},
      "models": [
        {"id": "gpt-4o", "maxTokens": 4096, "compat": {"maxTokensField": "max_tokens"}}
      ]
    }
  }
}`
	if err := os.WriteFile(path, []byte(handWritten), 0o644); err != nil {
		t.Fatal(err)
	}

	bridge := NewPiGoProviderBridge(agentDir)
	reloads := 0
	bridge.OnAuthMutated = func() { reloads++ }

	corp := CustomProviderConfig{
		ID: "corp-gw", DisplayName: "Corp Gateway", Protocol: "openai-responses",
		BaseURL: "https://gw.example/v1", APIKey: "key-a\nkey-b, key-a", Enabled: true,
		Models: []CustomProviderModel{
			{ID: "gpt-4o", ContextWindow: 128000},
			{ID: "gpt-5-mini"},
			{ID: "qwen3-coder", ContextWindow: 256000},
		},
	}
	if err := bridge.SyncCustomProviders([]CustomProviderConfig{corp}); err != nil {
		t.Fatalf("SyncCustomProviders: %v", err)
	}
	if reloads != 1 {
		t.Fatalf("live runtimes reloaded %d times, want 1", reloads)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("models.json mode = %o, want 0600 (it holds API keys)", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(agentDir)
	for _, e := range entries {
		if e.Name() != "models.json" {
			t.Fatalf("temporary file left behind after the atomic write: %s", e.Name())
		}
	}

	doc := readModelsJSON(t, agentDir)
	manual := modelsJSONProvider(t, doc, "manual-llm")
	if manual == nil || manual["baseUrl"] != "http://10.0.0.5:8080/v1" {
		t.Fatalf("hand-written provider was not preserved: %+v", manual)
	}
	gw := modelsJSONProvider(t, doc, "corp-gw")
	if gw["baseUrl"] != "https://gw.example/v1" || gw["api"] != "openai-responses" || gw["name"] != "Corp Gateway" {
		t.Fatalf("Settings-owned fields not updated: %+v", gw)
	}
	if gw["apiKey"] != "key-a,key-b" {
		t.Fatalf("apiKey = %q, want the two distinct keys comma-separated", gw["apiKey"])
	}
	if headers, _ := gw["headers"].(map[string]any); headers["X-Team"] != "platform" {
		t.Fatalf("hand-written provider headers were lost: %+v", gw["headers"])
	}

	// The registry is what runtimes see: check capabilities there.
	reg := ai.NewRegistry()
	if err := reg.LoadModelsJSON(path); err != nil {
		t.Fatalf("pi-go rejects the written models.json: %v", err)
	}
	vision, ok := reg.ResolveModel("corp-gw", "gpt-4o")
	if !ok {
		t.Fatal("corp-gw/gpt-4o not registered")
	}
	if !vision.SupportsImages() {
		t.Fatalf("gpt-4o must accept images, Input = %v", vision.Input)
	}
	if vision.MaxTokens != 4096 {
		t.Fatalf("hand-written maxTokens was overwritten: %d", vision.MaxTokens)
	}
	if vision.Cost.Input == 0 || vision.Cost.Output == 0 {
		t.Fatalf("gpt-4o has no price: %+v", vision.Cost)
	}
	mini, _ := reg.ResolveModel("corp-gw", "gpt-5-mini")
	if mini.ContextWindow != 400000 || !mini.SupportsImages() {
		t.Fatalf("gpt-5-mini: ContextWindow=%d Input=%v, want its real 400000 window and image input", mini.ContextWindow, mini.Input)
	}
	coder, _ := reg.ResolveModel("corp-gw", "qwen3-coder")
	if coder.SupportsImages() || coder.ContextWindow != 256000 {
		t.Fatalf("qwen3-coder: Input=%v ContextWindow=%d, want text only and the window Settings holds", coder.Input, coder.ContextWindow)
	}
	if local, ok := reg.ResolveModel("manual-llm", "local-model"); !ok || local.ContextWindow != 32768 {
		t.Fatalf("hand-written model changed: ok=%v %+v", ok, local)
	}

	// Removing the provider in Settings removes what Settings wrote, and nothing else.
	if err := bridge.SyncCustomProviders(nil); err != nil {
		t.Fatalf("SyncCustomProviders(nil): %v", err)
	}
	doc = readModelsJSON(t, agentDir)
	if modelsJSONProvider(t, doc, "corp-gw") != nil {
		t.Fatal("provider removed in Settings is still in models.json")
	}
	if modelsJSONProvider(t, doc, "manual-llm") == nil {
		t.Fatal("hand-written provider was deleted with the Settings one")
	}
}

func TestSyncCustomProvidersLeavesUnparseableFileAlone(t *testing.T) {
	agentDir := t.TempDir()
	path := filepath.Join(agentDir, "models.json")
	broken := `{"providers": {"mine": {"baseUrl": `
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	bridge := NewPiGoProviderBridge(agentDir)
	err := bridge.SyncCustomProviders([]CustomProviderConfig{
		{ID: "gw", BaseURL: "https://gw.example/v1", Models: []CustomProviderModel{{ID: "m"}}, Enabled: true},
	})
	if err == nil {
		t.Fatal("expected an error for a models.json that does not parse")
	}
	if got, _ := os.ReadFile(path); string(got) != broken {
		t.Fatalf("the user's file was overwritten:\n%s", got)
	}
}

// PR-27: reasoning comes from the model table, not from fragments of the name.
func TestDiscoveredModelsUseModelTable(t *testing.T) {
	body := `{"data":[{"id":"gpt-5-mini"},{"id":"gpt-4o"},{"id":"qwen3-coder","context_window":256000}]}`
	models, err := parseDiscoveredModels([]byte(body), "openai-completions")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]CustomProviderModel{}
	for _, m := range models {
		got[m.ID] = m
	}
	if !got["gpt-5-mini"].Reasoning || got["gpt-5-mini"].ContextWindow != 400000 {
		t.Fatalf("gpt-5-mini = %+v, want reasoning with its 400000 window", got["gpt-5-mini"])
	}
	if got["gpt-4o"].Reasoning {
		t.Fatal("gpt-4o does not reason")
	}
	if got["qwen3-coder"].Reasoning || got["qwen3-coder"].ContextWindow != 256000 {
		t.Fatalf("qwen3-coder = %+v, want no reasoning and the window the provider stated", got["qwen3-coder"])
	}
}

// ---- PR-3: sign-out and refresh address the account's own profile ----

func TestAntigravitySignOutAndRefreshUseAccountConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	bridge := NewPiGoProviderBridge(t.TempDir())
	bridge.ACPAccountConfigDir = func(accountID string) string {
		if accountID == "work" {
			return "~/.agy-work"
		}
		return ""
	}
	wantWorkDir := filepath.Join(home, ".agy-work")

	var mu sync.Mutex
	var logoutDirs, probeDirs, quotaDirs []string
	var logoutErr error
	bridge.acpLogout = func(_ context.Context, opts acp.AuthOptions) error {
		mu.Lock()
		defer mu.Unlock()
		logoutDirs = append(logoutDirs, opts.ProfileDir)
		return logoutErr
	}
	bridge.acpProbe = func(opts acp.AuthOptions) acp.SignInStatus {
		mu.Lock()
		defer mu.Unlock()
		probeDirs = append(probeDirs, opts.ProfileDir)
		return acp.SignInStatus{BinaryFound: true, SignedIn: true, AccountHint: "work@example.com"}
	}
	resets := time.Now().Add(90 * time.Minute).UTC().Truncate(time.Second)
	weeklyResets := time.Now().Add(5 * 24 * time.Hour).UTC().Truncate(time.Second)
	expiredResets := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	bridge.acpQuota = func(_ context.Context, opts acp.AuthOptions) (acp.QuotaSnapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		quotaDirs = append(quotaDirs, opts.ProfileDir)
		return acp.QuotaSnapshot{
			Buckets: []acp.QuotaBucket{
				{Group: "Gemini Models", Window: acp.QuotaWindowWeekly, UsedPercent: 15, RemainingPercent: 85, ResetsAt: &weeklyResets},
				{Group: "Gemini Models", Window: acp.QuotaWindowFiveHour, UsedPercent: 72.4, RemainingPercent: 27.6, ResetsAt: &resets},
				{Group: "Claude and GPT models", Window: acp.QuotaWindowWeekly, UsedPercent: 0, RemainingPercent: 100},
				{Group: "Claude and GPT models", Window: acp.QuotaWindowFiveHour, UsedPercent: 12, RemainingPercent: 88, ResetsAt: &resets},
				{Group: "Stale Yesterday Group", Window: acp.QuotaWindowFiveHour, UsedPercent: 99, RemainingPercent: 1, ResetsAt: &expiredResets},
			},
		}, nil
	}

	// Refresh: the named account's profile, then the global one.
	acc, err := bridge.AntigravityRefresh("work")
	if err != nil {
		t.Fatalf("AntigravityRefresh(work): %v", err)
	}
	if acc.State != "connected" || acc.Email != "work@example.com" {
		t.Fatalf("refreshed account = %+v", acc)
	}
	if len(acc.Quota) != 4 {
		t.Fatalf("expected 4 live per-model-group buckets (expired dropped), got %+v", acc.Quota)
	}
	wantLabels := []string{
		"Gemini Models · weekly",
		"Gemini Models · 5h",
		"Claude and GPT models · weekly",
		"Claude and GPT models · 5h",
	}
	for i, want := range wantLabels {
		if acc.Quota[i].Label != want {
			t.Fatalf("Quota[%d].Label = %q, want %q", i, acc.Quota[i].Label, want)
		}
		if strings.Contains(acc.Quota[i].Label, "7d") {
			t.Fatalf("Antigravity quota must never use Claude's 7d label: %+v", acc.Quota[i])
		}
	}
	five := acc.Quota[1]
	if five.UsedPct != 72 || five.RemainingPct != 28 || five.ResetsAt != resets.Format(time.RFC3339) {
		t.Fatalf("Gemini Models 5h bucket = %+v", five)
	}
	if acc.QuotaPct != 28 {
		t.Fatalf("QuotaPct = %d, want the most constrained live window's 28", acc.QuotaPct)
	}
	if _, err := bridge.AntigravityRefresh("global"); err != nil {
		t.Fatalf("AntigravityRefresh(global): %v", err)
	}
	if !slices.Equal(probeDirs, []string{wantWorkDir, ""}) {
		t.Fatalf("ProbeSignIn profile dirs = %q, want [%q \"\"]", probeDirs, wantWorkDir)
	}
	if !slices.Equal(quotaDirs, []string{wantWorkDir, ""}) {
		t.Fatalf("QueryQuota profile dirs = %q, want [%q \"\"]", quotaDirs, wantWorkDir)
	}

	// Sign-out: the named account's profile, never the global one.
	out, err := bridge.AntigravitySignOut("work")
	if err != nil || out.State != "signed-out" {
		t.Fatalf("AntigravitySignOut(work) = %+v, %v", out, err)
	}
	if !slices.Equal(logoutDirs, []string{wantWorkDir}) {
		t.Fatalf("Logout profile dirs = %q, want [%q]", logoutDirs, wantWorkDir)
	}

	// A failed logout is reported, and the account is not shown as signed out.
	logoutErr = errors.New("agy logout: exit status 1")
	out, err = bridge.AntigravitySignOut("work")
	if err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Fatalf("expected the logout error, got %v", err)
	}
	if out.State != "connected" {
		t.Fatalf("state after a failed logout = %q, want connected", out.State)
	}
}

// PR-22: a sign-in that ends after it was replaced leaves the new sign-in's handle alone.
// PR-23: exit status 0 without a sign-in is not "connected".
func TestAntigravitySignInRestartAndExitWithoutSignIn(t *testing.T) {
	bridge := NewPiGoProviderBridge(t.TempDir())
	var starts atomic.Int32
	firstEnded := make(chan struct{})
	bridge.acpLogin = func(ctx context.Context, opts acp.AuthOptions) error {
		n := starts.Add(1)
		opts.OnAuthURL("https://accounts.google.com/o/oauth2/v2/auth?n=1")
		<-ctx.Done()
		if n == 1 {
			defer close(firstEnded)
		}
		return ctx.Err()
	}
	bridge.acpProbe = func(acp.AuthOptions) acp.SignInStatus { return acp.SignInStatus{BinaryFound: true} }

	if _, ch, err := bridge.AntigravitySignIn("global", ""); err != nil || ch.State != "waiting" {
		t.Fatalf("first sign-in: challenge=%+v err=%v", ch, err)
	}
	if _, ch, err := bridge.AntigravitySignIn("global", ""); err != nil || ch.State != "waiting" {
		t.Fatalf("restarted sign-in: challenge=%+v err=%v", ch, err)
	}
	<-firstEnded
	// Let the first goroutine finish its cleanup.
	waitFor(t, 2*time.Second, "the second sign-in to be the only one running", func() bool {
		return starts.Load() == 2
	})
	time.Sleep(30 * time.Millisecond)
	bridge.mu.Lock()
	handle, ok := bridge.acpCancels["global"]
	bridge.mu.Unlock()
	if !ok || handle.cancel == nil {
		t.Fatal("the first sign-in removed the cancel handle of the sign-in that replaced it")
	}
	if err := bridge.AntigravityCancelSignIn("global"); err != nil {
		t.Fatal(err)
	}

	// The login command exits 0, but nobody signed in.
	bridge.acpLogin = func(context.Context, acp.AuthOptions) error { return nil }
	var reported []string
	var rmu sync.Mutex
	bridge.OnAntigravityStateChange = func(acc AntigravityACPAccount, _ error) {
		rmu.Lock()
		reported = append(reported, acc.State)
		rmu.Unlock()
	}
	acc, _, err := bridge.AntigravitySignIn("global", "")
	if err == nil {
		t.Fatalf("expected an error when the CLI exits without a sign-in, got account %+v", acc)
	}
	if acc.State == "connected" {
		t.Fatal("exit status 0 alone must not report connected")
	}
	waitFor(t, 2*time.Second, "the state change", func() bool {
		rmu.Lock()
		defer rmu.Unlock()
		return len(reported) == 1
	})
	if reported[0] == "connected" {
		t.Fatal("state change reported connected without a sign-in")
	}
}

// ---- PR-10: signing out of OpenAI keeps a stored API key ----

func TestOpenAISignOutKeepsStoredAPIKey(t *testing.T) {
	agentDir := t.TempDir()
	bridge := NewPiGoProviderBridge(agentDir)
	store, err := ai.LoadAuthStorage(filepath.Join(agentDir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(oauth.OpenAIProviderID, ai.Credential{Type: ai.CredentialAPIKey, Key: "sk-user-key"}); err != nil {
		t.Fatal(err)
	}
	oauthCred := ai.Credential{Type: ai.CredentialOAuth, Access: "access", Refresh: "refresh", Expires: time.Now().Add(time.Hour).UnixMilli()}
	for _, pid := range []string{oauth.OpenAIProviderID, oauth.OpenAICodexProviderID} {
		if err := store.Set(pid, oauthCred); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := bridge.OpenAISignOut(); err != nil {
		t.Fatalf("OpenAISignOut: %v", err)
	}

	after, err := ai.LoadAuthStorage(filepath.Join(agentDir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, pid := range []string{oauth.OpenAIProviderID, oauth.OpenAICodexProviderID} {
		if _, ok := after.ReadType(pid, ai.CredentialOAuth); ok {
			t.Fatalf("%s OAuth sign-in survived sign-out", pid)
		}
	}
	if key, ok := after.ReadType(oauth.OpenAIProviderID, ai.CredentialAPIKey); !ok || key.Key != "sk-user-key" {
		t.Fatalf("the user's OpenAI API key was wiped by sign-out: ok=%v", ok)
	}
}

// ---- PR-20: the Codex catalog comes first ----

func TestOpenAIRefreshModelsPrefersCodexCatalog(t *testing.T) {
	agentDir := t.TempDir()
	bridge := NewPiGoProviderBridge(agentDir)
	store, err := ai.LoadAuthStorage(filepath.Join(agentDir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(oauth.OpenAICodexProviderID, ai.Credential{
		Type: ai.CredentialOAuth, Access: "access", Refresh: "refresh", Expires: time.Now().Add(time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}

	bridge.codexCatalog = func() ([]modelcaps.CodexModel, error) {
		return []modelcaps.CodexModel{
			{Slug: "gpt-live-codex"},
			{Slug: "internal-only", Hidden: true},
			{Slug: "gpt-live-mini"},
		}, nil
	}
	models, err := bridge.OpenAIRefreshModels()
	if err != nil {
		t.Fatalf("OpenAIRefreshModels: %v", err)
	}
	if !slices.Equal(models, []string{"openai-codex/gpt-live-codex", "openai-codex/gpt-live-mini"}) {
		t.Fatalf("models = %v, want the visible catalog models in catalog order", models)
	}

	bridge.codexCatalog = func() ([]modelcaps.CodexModel, error) { return nil, modelcaps.ErrNoCodexCatalog }
	models, err = bridge.OpenAIRefreshModels()
	if err != nil {
		t.Fatalf("OpenAIRefreshModels without a catalog: %v", err)
	}
	if !slices.Equal(models, openAIModelsForProvider(oauth.OpenAICodexProviderID)) {
		t.Fatalf("without a catalog the built-in list is used, got %v", models)
	}
}

// ---- PR-21: a saved "connected" with nothing behind it ----

func TestHydrateReconcilesStaleConnectedState(t *testing.T) {
	bridge := NewPiGoProviderBridge(t.TempDir())
	stale := ProviderOAuthState{State: "connected", AccountEmail: "gone@example.com", Models: []string{"openai-codex/gpt-5.4"}}

	next, changed := bridge.HydrateOpenAIState(stale)
	if !changed || next.State != "signed-out" || len(next.Models) != 0 {
		t.Fatalf("OpenAI: got %+v changed=%v, want signed-out with no models", next, changed)
	}
	for _, pid := range []string{providerClaudeSub, providerCopilot} {
		next, changed := bridge.HydrateOAuthState(pid, stale)
		if !changed || next.State != "signed-out" {
			t.Fatalf("%s: got %+v changed=%v, want signed-out", pid, next, changed)
		}
	}

	// With a usable sign-in in auth.json, connected stands.
	store, err := ai.LoadAuthStorage(bridge.authPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(providerCopilot, ai.Credential{Type: ai.CredentialOAuth, Access: "tok", Refresh: "gh", Expires: 1}); err != nil {
		t.Fatal(err)
	}
	if next, changed := bridge.HydrateOAuthState(providerCopilot, stale); changed || next.State != "connected" {
		t.Fatalf("a refreshable sign-in was dropped: %+v changed=%v", next, changed)
	}
}

// ---- Claude Subscription ----

type claudeTestServer struct {
	*httptest.Server
	exchanges atomic.Int32
	usedPct   atomic.Int32
	resetsAt  string
}

func newClaudeTestServer(t *testing.T) *claudeTestServer {
	t.Helper()
	cs := &claudeTestServer{resetsAt: time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)}
	cs.usedPct.Store(42)
	cs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["grant_type"] != "authorization_code" || body["code"] != "claude-auth-code" || body["code_verifier"] == "" {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			cs.exchanges.Add(1)
			writeJSON(w, map[string]any{
				"access_token": "claude-access-1", "refresh_token": "claude-refresh-1", "expires_in": 3600,
				"account": map[string]any{"uuid": "acct-claude-1"},
			})
		case "/profile":
			if r.Header.Get("Authorization") != "Bearer claude-access-1" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			writeJSON(w, map[string]any{"account": map[string]any{
				"uuid": "acct-claude-1", "email": "ada@example.com", "display_name": "Ada",
			}})
		case "/usage":
			if r.Header.Get("Authorization") != "Bearer claude-access-1" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			writeJSON(w, map[string]any{
				"five_hour": map[string]any{"utilization": cs.usedPct.Load(), "resets_at": cs.resetsAt},
				"seven_day": map[string]any{"utilization": 93},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(cs.Close)
	return cs
}

func (cs *claudeTestServer) opts() oauth.ClaudeSubscriptionOptions {
	return oauth.ClaudeSubscriptionOptions{
		AuthorizeURL: "https://claude.test/oauth/authorize",
		TokenURL:     cs.URL + "/token",
		ProfileURL:   cs.URL + "/profile",
		UsageURL:     cs.URL + "/usage",
		HTTPClient:   cs.Client(),
	}
}

func TestClaudeSubscriptionSignInRefreshQuotaAndSignOut(t *testing.T) {
	srv := newClaudeTestServer(t)
	agentDir := t.TempDir()
	bridge := NewPiGoProviderBridge(agentDir)
	bridge.ClaudeOpts = srv.opts()

	var opened string
	bridge.OpenBrowser = func(rawURL string) error { opened = rawURL; return nil }
	type result struct {
		state ProviderOAuthState
		err   error
	}
	results := make(chan result, 4)
	bridge.OnClaudeStateChange = func(state ProviderOAuthState, err error) { results <- result{state, err} }
	var mutations atomic.Int32
	bridge.OnAuthMutated = func() { mutations.Add(1) }

	state, challenge, err := bridge.ClaudeSignIn()
	if err != nil {
		t.Fatalf("ClaudeSignIn: %v", err)
	}
	if state.State != "signing-in" || challenge.AuthURL == "" || opened != challenge.AuthURL {
		t.Fatalf("state=%+v challenge=%+v opened=%q", state, challenge, opened)
	}
	u, err := url.Parse(challenge.AuthURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" {
		t.Fatalf("authorization URL is not a PKCE request: %s", challenge.AuthURL)
	}

	// A code pasted with the wrong state is refused here, and the sign-in stays alive.
	if err := bridge.ClaudeSubmitCode("claude-auth-code#not-this-session"); err == nil {
		t.Fatal("a code#state from another session was accepted")
	}
	if err := bridge.ClaudeSubmitCode("claude-auth-code#" + q.Get("state")); err != nil {
		t.Fatalf("ClaudeSubmitCode: %v", err)
	}

	var got result
	select {
	case got = <-results:
	case <-time.After(5 * time.Second):
		t.Fatal("sign-in did not finish")
	}
	if got.err != nil {
		t.Fatalf("sign-in failed: %v", got.err)
	}
	if got.state.State != "connected" || got.state.AccountEmail != "ada@example.com" || got.state.AccountName != "Ada" {
		t.Fatalf("connected state = %+v", got.state)
	}
	if len(got.state.Models) == 0 || !strings.HasPrefix(got.state.Models[0], "claude-subscription/") {
		t.Fatalf("models = %v", got.state.Models)
	}
	if len(got.state.Quota) != 2 {
		t.Fatalf("quota = %+v, want the 5-hour and 7-day windows", got.state.Quota)
	}
	five, seven := got.state.Quota[0], got.state.Quota[1]
	if five.Label != quotaLabelFiveHour || five.UsedPct != 42 || five.RemainingPct != 58 || five.ResetsAt != srv.resetsAt {
		t.Fatalf("5-hour window = %+v", five)
	}
	if seven.Label != quotaLabelWeekly || seven.UsedPct != 93 || seven.RemainingPct != 7 {
		t.Fatalf("7-day window = %+v", seven)
	}
	if srv.exchanges.Load() != 1 || mutations.Load() != 1 {
		t.Fatalf("token exchanges = %d, runtime reloads = %d, want 1 and 1", srv.exchanges.Load(), mutations.Load())
	}

	authPath := filepath.Join(agentDir, "auth.json")
	store, err := ai.LoadAuthStorage(authPath)
	if err != nil {
		t.Fatal(err)
	}
	cred, ok := store.ReadType(providerClaudeSub, ai.CredentialOAuth)
	if !ok || cred.Access != "claude-access-1" || cred.Refresh != "claude-refresh-1" {
		t.Fatalf("stored credential: ok=%v", ok)
	}
	if info, err := os.Stat(authPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("auth.json must be mode 0600: %v", err)
	}

	// Refresh reads the quota again.
	srv.usedPct.Store(71)
	refreshed, err := bridge.ClaudeRefresh()
	if err != nil {
		t.Fatalf("ClaudeRefresh: %v", err)
	}
	if refreshed.State != "connected" || refreshed.Quota[0].UsedPct != 71 || refreshed.Quota[0].RemainingPct != 29 {
		t.Fatalf("refreshed = %+v", refreshed)
	}

	// Sign-out removes the sign-in, and only that.
	if err := store.Set(providerClaudeSub, ai.Credential{Type: ai.CredentialAPIKey, Key: "sk-ant-side-key"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(providerClaudeSub, cred); err != nil {
		t.Fatal(err)
	}
	if out, err := bridge.ClaudeSignOut(); err != nil || out.State != "signed-out" {
		t.Fatalf("ClaudeSignOut = %+v, %v", out, err)
	}
	after, _ := ai.LoadAuthStorage(authPath)
	if _, ok := after.ReadType(providerClaudeSub, ai.CredentialOAuth); ok {
		t.Fatal("Claude sign-in survived sign-out")
	}
	if _, ok := after.ReadType(providerClaudeSub, ai.CredentialAPIKey); !ok {
		t.Fatal("an API key stored beside the sign-in was wiped")
	}
	if _, err := bridge.ClaudeRefresh(); err == nil {
		t.Fatal("refresh after sign-out must fail")
	}
}

// A sign-in cancelled while waiting for the code stores nothing and reports nothing.
func TestClaudeSubscriptionCancelStoresNothing(t *testing.T) {
	srv := newClaudeTestServer(t)
	agentDir := t.TempDir()
	bridge := NewPiGoProviderBridge(agentDir)
	bridge.ClaudeOpts = srv.opts()
	var reports atomic.Int32
	bridge.OnClaudeStateChange = func(ProviderOAuthState, error) { reports.Add(1) }

	if _, _, err := bridge.ClaudeSignIn(); err != nil {
		t.Fatal(err)
	}
	if err := bridge.ClaudeCancelSignIn(); err != nil {
		t.Fatal(err)
	}
	if err := bridge.ClaudeSubmitCode("claude-auth-code#x"); err == nil {
		t.Fatal("a code was accepted after the sign-in was cancelled")
	}
	time.Sleep(50 * time.Millisecond)
	if reports.Load() != 0 {
		t.Fatalf("a cancelled sign-in reported %d state changes", reports.Load())
	}
	store, _ := ai.LoadAuthStorage(filepath.Join(agentDir, "auth.json"))
	if _, ok := store.ReadType(providerClaudeSub, ai.CredentialOAuth); ok {
		t.Fatal("a cancelled sign-in stored a credential")
	}
}

// ---- GitHub Copilot device flow ----

func TestCopilotDeviceSignInSyncsAccountModels(t *testing.T) {
	var polls atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/device/code":
			writeJSON(w, map[string]any{
				"device_code": "dev-code-1", "user_code": "WDJB-MJHT",
				"verification_uri": srv.URL + "/login/device", "expires_in": 900, "interval": 0.01,
			})
		case "/access_token":
			if polls.Add(1) < 3 { // the user has not typed the code yet
				writeJSON(w, map[string]any{"error": "authorization_pending"})
				return
			}
			writeJSON(w, map[string]any{"access_token": "gho_github_token"})
		case "/copilot_token":
			if r.Header.Get("Authorization") != "token gho_github_token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			writeJSON(w, map[string]any{"token": "copilot-token-1", "expires_at": time.Now().Add(time.Hour).Unix()})
		case "/models":
			if r.Header.Get("Authorization") != "Bearer copilot-token-1" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			chat := map[string]any{"type": "chat"}
			writeJSON(w, map[string]any{"data": []map[string]any{
				{"id": "acct-model-a", "name": "Account Model A", "model_picker_enabled": true, "capabilities": chat},
				{"id": "acct-model-b", "name": "Account Model B", "model_picker_enabled": true, "capabilities": chat},
				{"id": "embedder", "name": "Embedder", "model_picker_enabled": true, "capabilities": map[string]any{"type": "embeddings"}},
				{"id": "not-accepted", "name": "Not Accepted", "model_picker_enabled": true, "capabilities": chat, "policy": map[string]any{"state": "disabled"}},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	agentDir := t.TempDir()
	bridge := NewPiGoProviderBridge(agentDir)
	bridge.HTTPClient = srv.Client()
	bridge.CopilotOpts = oauth.GitHubCopilotOptions{
		DeviceCodeURL:   srv.URL + "/device/code",
		AccessTokenURL:  srv.URL + "/access_token",
		CopilotTokenURL: srv.URL + "/copilot_token",
		HTTPClient:      srv.Client(),
	}
	bridge.CopilotAPIBaseURL = srv.URL
	var opened string
	bridge.OpenBrowser = func(rawURL string) error { opened = rawURL; return nil }
	type result struct {
		state ProviderOAuthState
		err   error
	}
	results := make(chan result, 2)
	bridge.OnCopilotStateChange = func(state ProviderOAuthState, err error) { results <- result{state, err} }

	state, challenge, err := bridge.CopilotSignIn()
	if err != nil {
		t.Fatalf("CopilotSignIn: %v", err)
	}
	if state.State != "signing-in" {
		t.Fatalf("state = %+v", state)
	}
	if challenge.DeviceCode != "WDJB-MJHT" || challenge.AuthURL != srv.URL+"/login/device" || opened != challenge.AuthURL {
		t.Fatalf("challenge = %+v, opened = %q", challenge, opened)
	}
	if rem := time.Until(challenge.ExpiresAt); rem < 14*time.Minute || rem > 15*time.Minute {
		t.Fatalf("challenge expires in %v, want GitHub's 900s", rem)
	}

	var got result
	select {
	case got = <-results:
	case <-time.After(5 * time.Second):
		t.Fatal("device sign-in did not finish")
	}
	if got.err != nil {
		t.Fatalf("device sign-in failed: %v", got.err)
	}
	wantModels := []string{"github-copilot/acct-model-a", "github-copilot/acct-model-b"}
	if got.state.State != "connected" || !slices.Equal(got.state.Models, wantModels) {
		t.Fatalf("connected state = %+v, want the account's chat models %v", got.state, wantModels)
	}

	store, err := ai.LoadAuthStorage(filepath.Join(agentDir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	cred, ok := store.ReadType(providerCopilot, ai.CredentialOAuth)
	if !ok || cred.Access != "copilot-token-1" || cred.Refresh != "gho_github_token" {
		t.Fatalf("stored Copilot credential: ok=%v", ok)
	}

	models, err := bridge.CopilotRefreshModels()
	if err != nil || !slices.Equal(models, wantModels) {
		t.Fatalf("CopilotRefreshModels = %v, %v", models, err)
	}

	if out, err := bridge.CopilotSignOut(); err != nil || out.State != "signed-out" {
		t.Fatalf("CopilotSignOut = %+v, %v", out, err)
	}
	after, _ := ai.LoadAuthStorage(filepath.Join(agentDir, "auth.json"))
	if _, ok := after.ReadType(providerCopilot, ai.CredentialOAuth); ok {
		t.Fatal("Copilot sign-in survived sign-out")
	}
}

// ---- First-party API keys ----

func TestSetProviderAPIKeyStoresMultiKeyAndKeepsOAuth(t *testing.T) {
	agentDir := t.TempDir()
	bridge := NewPiGoProviderBridge(agentDir)
	authPath := filepath.Join(agentDir, "auth.json")

	if err := bridge.SetProviderAPIKey(providerAnthropic, " sk-ant-1 ,\nsk-ant-2\n\nsk-ant-1 "); err != nil {
		t.Fatalf("SetProviderAPIKey: %v", err)
	}
	store, err := ai.LoadAuthStorage(authPath)
	if err != nil {
		t.Fatal(err)
	}
	key, ok := store.ReadType(providerAnthropic, ai.CredentialAPIKey)
	if !ok || key.Key != "sk-ant-1,sk-ant-2" {
		t.Fatalf("stored key = %q ok=%v, want the two distinct keys for failover", key.Key, ok)
	}

	// A registry with this auth.json resolves the provider without any environment variable.
	reg := ai.NewRegistry()
	reg.SetAuthStorage(store)
	if got := reg.ResolveAPIKey(providerAnthropic, "", map[string]string{}); got != "sk-ant-1,sk-ant-2" {
		t.Fatalf("registry resolves %q", got)
	}

	if err := bridge.SetProviderAPIKey(providerAnthropic, ""); err != nil {
		t.Fatalf("clearing the key: %v", err)
	}
	after, _ := ai.LoadAuthStorage(authPath)
	if _, ok := after.ReadType(providerAnthropic, ai.CredentialAPIKey); ok {
		t.Fatal("cleared key is still stored")
	}
}

func TestOpenRouterCatalogListsLiveModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			if r.Header.Get("Authorization") != "Bearer sk-or-first" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			writeJSON(w, map[string]any{"data": []map[string]any{
				{"id": "vendor/model-one", "name": "Model One"},
				{"id": "vendor/model-two", "name": "Model Two"},
			}})
		default:
			writeJSON(w, map[string]any{"data": []any{}})
		}
	}))
	defer srv.Close()

	agentDir := t.TempDir()
	bridge := NewPiGoProviderBridge(agentDir)
	bridge.HTTPClient = srv.Client()
	bridge.OpenRouterBaseURL = srv.URL

	models, err := bridge.OpenRouterCatalog("sk-or-first, sk-or-second")
	if err != nil {
		t.Fatalf("OpenRouterCatalog: %v", err)
	}
	if !slices.Equal(models, []string{"openrouter/vendor/model-one", "openrouter/vendor/model-two"}) {
		t.Fatalf("catalog = %v", models)
	}

	// A catalog model picked as default is added to models.json for every runtime.
	if err := bridge.PinBuiltinProviderModel(providerOpenRouter, "vendor/model-two", ""); err != nil {
		t.Fatalf("PinBuiltinProviderModel: %v", err)
	}
	entry := modelsJSONProvider(t, readModelsJSON(t, agentDir), providerOpenRouter)
	list, _ := entry["models"].([]any)
	if len(list) != 1 {
		t.Fatalf("pinned models = %+v", entry)
	}
	if _, hasEndpoint := entry["baseUrl"]; hasEndpoint {
		t.Fatal("pinning a model must not override the built-in provider's endpoint")
	}
	// Syncing Custom APIs afterwards keeps the pin: Settings did not write that provider.
	if err := bridge.SyncCustomProviders(nil); err != nil {
		t.Fatal(err)
	}
	if modelsJSONProvider(t, readModelsJSON(t, agentDir), providerOpenRouter) == nil {
		t.Fatal("the pinned OpenRouter model was removed by a Custom API sync")
	}
}

// ---- Network proxy ----

func TestProxyConfigFromSettings(t *testing.T) {
	t.Cleanup(func() { _ = ai.SetProxyConfig(ai.ProxyConfig{}) })

	for _, mode := range []string{"", "system"} {
		cfg, err := proxyConfigFromSettings(NetworkProxySettings{Mode: mode, URL: "http://ignored:1", Bypass: "a.example, 10.1.0.0/16"})
		if err != nil || cfg.URL != "" || cfg.Direct {
			t.Fatalf("mode %q: cfg=%+v err=%v, want the environment's proxy", mode, cfg, err)
		}
		if !slices.Equal(cfg.Bypass, []string{"a.example", "10.1.0.0/16"}) {
			t.Fatalf("mode %q: bypass = %v", mode, cfg.Bypass)
		}
	}
	cfg, err := proxyConfigFromSettings(NetworkProxySettings{Mode: "custom", URL: " socks5://127.0.0.1:7891 "})
	if err != nil || cfg.URL != "socks5://127.0.0.1:7891" || cfg.Direct {
		t.Fatalf("custom: cfg=%+v err=%v", cfg, err)
	}
	if cfg, err := proxyConfigFromSettings(NetworkProxySettings{Mode: "direct", URL: "http://ignored:1"}); err != nil || !cfg.Direct || cfg.URL != "" {
		t.Fatalf("direct: cfg=%+v err=%v", cfg, err)
	}
	if _, err := proxyConfigFromSettings(NetworkProxySettings{Mode: "custom"}); err == nil {
		t.Fatal("a custom proxy without an address must be refused")
	}

	if err := applyNetworkProxy(NetworkProxySettings{Mode: "custom", URL: "ftp://proxy.example:21"}); err == nil {
		t.Fatal("an unsupported proxy scheme must be refused")
	}
	if err := applyNetworkProxy(NetworkProxySettings{Mode: "custom", URL: "http://127.0.0.1:7890"}); err != nil {
		t.Fatalf("applying a valid proxy: %v", err)
	}
}

// ---- Quota ----

func TestQuotaBucketAndTone(t *testing.T) {
	b := quotaBucket(quotaLabelFiveHour, 72.4, "")
	if b.UsedPct != 72 || b.RemainingPct != 28 {
		t.Fatalf("bucket = %+v", b)
	}
	if over := quotaBucket("x", 140, ""); over.UsedPct != 100 || over.RemainingPct != 0 {
		t.Fatalf("a used share above 100 must clamp: %+v", over)
	}
	for _, tc := range []struct {
		used int
		want string
	}{
		{0, "ok"}, {69, "ok"},
		{70, "warn"}, {89, "warn"},
		{90, "danger"}, {100, "danger"},
	} {
		if got := quotaLevel(tc.used); got != tc.want {
			t.Fatalf("quotaLevel(%d) = %q, want %q", tc.used, got, tc.want)
		}
	}
	if got := lowestRemainingPct([]ProviderQuotaBucket{{RemainingPct: 58}, {RemainingPct: 7}}); got != 7 {
		t.Fatalf("lowestRemainingPct = %d, want 7", got)
	}

	now := time.Now()
	past := now.Add(-15 * time.Minute).UTC().Format(time.RFC3339)
	future := now.Add(45 * time.Minute).UTC().Format(time.RFC3339)
	filtered := filterValidQuotaBuckets([]ProviderQuotaBucket{
		quotaBucket("Gemini Models · 5h", 60, past),
		quotaBucket("Gemini Models · weekly", 15, future),
		quotaBucket("Claude and GPT models · weekly", 0, ""),
		quotaBucket("Bogus Epoch · 5h", 50, "1970-01-01T00:00:00Z"),
	}, now)
	if len(filtered) != 2 || filtered[0].Label != "Gemini Models · weekly" || filtered[1].Label != "Claude and GPT models · weekly" {
		t.Fatalf("filterValidQuotaBuckets failed to drop expired/epoch buckets: %+v", filtered)
	}
}
