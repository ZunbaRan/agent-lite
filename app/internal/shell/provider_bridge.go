package shell

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/acp"
	"pi-go/pkg/ai/oauth"
	piopenai "pi-go/pkg/ai/openai"
)

const (
	openAIAuthModeCodex   = oauth.OpenAICodexProviderID // "openai-codex" (ChatGPT Plan / Codex PKCE)
	openAIAuthModeChatGPT = oauth.OpenAIProviderID      // "openai" (Sign in with ChatGPT Direct API)
)

// openAIManualCallbackBridge is an optional extension implemented by PiGoProviderBridge
// so users can paste a localhost callback URL or authorization code if their browser
// does not automatically redirect back to the local loopback listener.
type openAIManualCallbackBridge interface {
	OpenAISubmitCallback(rawInput string) error
	OpenAIAuthMode() string
	OpenAISetAuthMode(mode string)
	OpenAIActiveProviderID() string
}

// customProviderSyncBridge is an optional extension implemented by PiGoProviderBridge
// to persist Custom API providers into <agentDir>/models.json and reload live runtimes.
type customProviderSyncBridge interface {
	SyncCustomProviders(configs []CustomProviderConfig) error
}

// PiGoProviderBridge implements ProviderAuthBridge backed directly by pi-go v1.9.2:
//   - Official OpenAI OAuth 2.0 PKCE flows (oauth.LoginOpenAICodexBrowser & oauth.LoginOpenAIChatGPT)
//     with local loopback callback server, manual callback fallback, token storage in
//     <agentDir>/auth.json (mode 0600), and singleflight token refresh.
//   - Official Google Antigravity ACP auth delegation (acp.Login / acp.Logout / acp.ProbeSignIn).
//   - Custom API endpoint probing, remote /models discovery, and <agentDir>/models.json sync.
type PiGoProviderBridge struct {
	agentDir string

	mu                  sync.Mutex
	openAIMode          string // openAIAuthModeCodex (default) or openAIAuthModeChatGPT
	openAICancel        context.CancelFunc
	openAIManualCh      chan string
	openAIRedirectURI   string
	openAIExpectedState string
	openAIInFlightMode  string
	openAISeq           uint64

	acpCancels map[string]context.CancelFunc

	// Injectable hooks & options (overridden in unit tests; safe defaults in production).
	OpenBrowser              func(rawURL string) error
	HTTPClient               *http.Client
	OpenAICodexOpts          oauth.OpenAICodexOptions
	OpenAIChatGPTOpts        oauth.OpenAIChatGPTOptions
	OnOpenAIStateChange      func(state ProviderOAuthState, err error)
	OnOpenAIProgress         func(message string)
	OnAntigravityStateChange func(acc AntigravityACPAccount, err error)
	OnAuthMutated            func()
	ACPBinaryPath            func() string
}

// NewPiGoProviderBridge creates a live pi-go v1.9.2 ProviderAuthBridge bound to agentDir.
func NewPiGoProviderBridge(agentDir string) *PiGoProviderBridge {
	oauth.RegisterRefreshers()
	return &PiGoProviderBridge{
		agentDir:   strings.TrimSpace(agentDir),
		openAIMode: openAIAuthModeCodex,
		acpCancels: make(map[string]context.CancelFunc),
		HTTPClient: &http.Client{Timeout: 15 * time.Second},
	}
}

func newShellPiGoProviderBridge(s *Shell) *PiGoProviderBridge {
	b := NewPiGoProviderBridge(s.agentDir)
	b.OpenBrowser = func(rawURL string) error {
		return s.openProviderAuthURL(rawURL)
	}
	b.OnOpenAIStateChange = func(state ProviderOAuthState, err error) {
		s.handleOpenAIAuthFinished(state, err)
	}
	b.OnOpenAIProgress = func(message string) {
		s.handleOpenAIAuthProgress(message)
	}
	b.OnAntigravityStateChange = func(acc AntigravityACPAccount, err error) {
		s.handleAntigravityAuthFinished(acc, err)
	}
	b.OnAuthMutated = func() {
		s.reloadBackendsAuth()
	}
	b.ACPBinaryPath = func() string {
		if s.settings == nil {
			return ""
		}
		return strings.TrimSpace(s.settings.get().AntigravityACP.Command)
	}
	return b
}

func (b *PiGoProviderBridge) authPath() string {
	dir := strings.TrimSpace(b.agentDir)
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".agent_lite")
	}
	return filepath.Join(dir, "auth.json")
}

func (b *PiGoProviderBridge) modelsPath() string {
	dir := strings.TrimSpace(b.agentDir)
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".agent_lite")
	}
	return filepath.Join(dir, "models.json")
}

func (b *PiGoProviderBridge) httpClient() *http.Client {
	if b.HTTPClient != nil {
		return b.HTTPClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func (b *PiGoProviderBridge) OpenAIAuthMode() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.openAIMode == openAIAuthModeChatGPT {
		return openAIAuthModeChatGPT
	}
	return openAIAuthModeCodex
}

func (b *PiGoProviderBridge) OpenAISetAuthMode(mode string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case openAIAuthModeChatGPT, "chatgpt":
		b.openAIMode = openAIAuthModeChatGPT
	default:
		b.openAIMode = openAIAuthModeCodex
	}
}

// OpenAIActiveProviderID returns the provider ID that currently holds a usable
// OAuth credential in auth.json ("openai-codex" or "openai"), falling back to
// the selected mode.
func (b *PiGoProviderBridge) OpenAIActiveProviderID() string {
	store, err := ai.LoadAuthStorage(b.authPath())
	if err == nil && store != nil {
		mode := b.OpenAIAuthMode()
		order := []string{openAIAuthModeCodex, openAIAuthModeChatGPT}
		if mode == openAIAuthModeChatGPT {
			order = []string{openAIAuthModeChatGPT, openAIAuthModeCodex}
		}
		for _, pid := range order {
			if cred, ok := store.Read(pid, nil); ok && cred.Type == ai.CredentialOAuth && store.HasUsableCredential(pid, nil) {
				return pid
			}
		}
	}
	return b.OpenAIAuthMode()
}

// HydrateOpenAIState inspects <agentDir>/auth.json locally (zero network calls)
// to reconcile persisted UI metadata on startup and clear stale "signing-in" states.
func (b *PiGoProviderBridge) HydrateOpenAIState(current ProviderOAuthState) (ProviderOAuthState, bool) {
	if strings.TrimSpace(b.agentDir) == "" {
		if current.State == "signing-in" {
			next := current
			next.State = "signed-out"
			return next, true
		}
		return current, false
	}
	store, err := ai.LoadAuthStorage(b.authPath())
	if err == nil && store != nil {
		for _, pid := range []string{openAIAuthModeCodex, openAIAuthModeChatGPT} {
			if cred, ok := store.Read(pid, nil); ok && cred.Type == ai.CredentialOAuth && store.HasUsableCredential(pid, nil) {
				b.OpenAISetAuthMode(pid)
				hydrated := buildOpenAIStateFromCredential(pid, cred)
				if current.State != "connected" ||
					len(current.Models) == 0 ||
					(current.AccountEmail == "" && hydrated.AccountEmail != "") ||
					(current.AccountName == "" && hydrated.AccountName != "") {
					if current.AccountName != "" && hydrated.AccountName == "" {
						hydrated.AccountName = current.AccountName
					}
					if current.AccountEmail != "" && hydrated.AccountEmail == "" {
						hydrated.AccountEmail = current.AccountEmail
					}
					return hydrated, true
				}
				return current, false
			}
		}
	}
	if current.State == "signing-in" {
		next := current
		next.State = "signed-out"
		return next, true
	}
	return current, false
}

// OpenAISignIn starts pi-go's official OpenAI OAuth 2.0 PKCE flow with a local
// loopback callback listener, immediately opens the full parameterized AuthURL
// in the system browser, and completes token exchange asynchronously on callback
// or manual callback URL submission.
func (b *PiGoProviderBridge) OpenAISignIn(consentPlanUsage bool) (ProviderOAuthState, AuthChallenge, error) {
	_ = b.OpenAICancelSignIn()

	mode := b.OpenAIAuthMode()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	manualCh := make(chan string, 1)

	b.mu.Lock()
	b.openAISeq++
	seq := b.openAISeq
	b.openAICancel = cancel
	b.openAIManualCh = manualCh
	b.openAIInFlightMode = mode
	b.openAIRedirectURI = ""
	b.openAIExpectedState = ""
	b.mu.Unlock()

	type authURLNotice struct {
		url          string
		instructions string
	}
	authURLCh := make(chan authURLNotice, 1)
	earlyErrCh := make(chan error, 1)

	interaction := oauth.Interaction{
		OnAuthURL: func(rawURL, instructions string) {
			if u, err := url.Parse(rawURL); err == nil {
				q := u.Query()
				b.mu.Lock()
				if b.openAISeq == seq {
					b.openAIRedirectURI = q.Get("redirect_uri")
					b.openAIExpectedState = q.Get("state")
				}
				b.mu.Unlock()
			}
			select {
			case authURLCh <- authURLNotice{url: rawURL, instructions: instructions}:
			default:
			}
		},
		OnProgress: func(msg string) {
			if b.OnOpenAIProgress != nil {
				b.OnOpenAIProgress(msg)
			}
		},
		PromptManualInput: func(pCtx context.Context, _, _ string) (string, error) {
			select {
			case <-pCtx.Done():
				return "", pCtx.Err()
			case raw := <-manualCh:
				return raw, nil
			}
		},
	}

	go func() {
		defer cancel()
		var cred ai.Credential
		var err error
		if mode == openAIAuthModeChatGPT {
			opts := b.OpenAIChatGPTOpts
			if opts.AgentDir == "" {
				opts.AgentDir = b.agentDir
			}
			if opts.AgentName == "" {
				opts.AgentName = "Lawrence"
			}
			if opts.HTTPClient == nil {
				opts.HTTPClient = b.httpClient()
			}
			cred, err = oauth.LoginOpenAIChatGPT(ctx, interaction, opts)
		} else {
			opts := b.OpenAICodexOpts
			if opts.HTTPClient == nil {
				opts.HTTPClient = b.httpClient()
			}
			cred, err = oauth.LoginOpenAICodexBrowser(ctx, interaction, opts)
		}

		// Clean up in-flight handle if still current.
		b.mu.Lock()
		isCurrent := b.openAISeq == seq
		if isCurrent {
			b.openAICancel = nil
			b.openAIManualCh = nil
			b.openAIRedirectURI = ""
			b.openAIExpectedState = ""
		}
		b.mu.Unlock()

		if err != nil {
			// If we failed before OnAuthURL was emitted, surface synchronously.
			select {
			case earlyErrCh <- err:
			default:
			}
			if !isCurrent || errors.Is(ctx.Err(), context.Canceled) {
				return
			}
			if b.OnOpenAIStateChange != nil {
				b.OnOpenAIStateChange(ProviderOAuthState{State: "signed-out"}, err)
			}
			return
		}

		store, loadErr := ai.LoadAuthStorage(b.authPath())
		if loadErr != nil {
			if isCurrent && b.OnOpenAIStateChange != nil {
				b.OnOpenAIStateChange(ProviderOAuthState{State: "signed-out"}, fmt.Errorf("failed to open auth storage: %w", loadErr))
			}
			return
		}
		if setErr := store.Set(mode, cred); setErr != nil {
			if isCurrent && b.OnOpenAIStateChange != nil {
				b.OnOpenAIStateChange(ProviderOAuthState{State: "signed-out"}, fmt.Errorf("failed to persist OpenAI OAuth credential: %w", setErr))
			}
			return
		}
		if b.OnAuthMutated != nil {
			b.OnAuthMutated()
		}

		nextState := buildOpenAIStateFromCredential(mode, cred)
		if consentPlanUsage {
			nextState.PlanUsage = true
		}
		if isCurrent && b.OnOpenAIStateChange != nil {
			b.OnOpenAIStateChange(nextState, nil)
		}
	}()

	select {
	case notice := <-authURLCh:
		safeURL := safeProviderAuthURL(notice.url)
		if safeURL == "" {
			cancel()
			return ProviderOAuthState{State: "signed-out"}, AuthChallenge{}, errors.New("pi-go generated an invalid OpenAI OAuth URL")
		}
		if err := validateOpenAIAuthURLParams(safeURL); err != nil {
			cancel()
			return ProviderOAuthState{State: "signed-out"}, AuthChallenge{}, err
		}
		if b.OpenBrowser != nil {
			_ = b.OpenBrowser(safeURL)
		}
		msg := notice.instructions
		if strings.TrimSpace(msg) == "" {
			msg = "请在浏览器中完成 OpenAI 登录授权；完成后将自动回传并同步订阅模型。"
		}
		return ProviderOAuthState{
				State:     "signing-in",
				PlanUsage: true,
			}, AuthChallenge{
				State:     "waiting",
				AuthURL:   safeURL,
				ExpiresAt: time.Now().Add(10 * time.Minute),
				Message:   msg,
			}, nil

	case err := <-earlyErrCh:
		return ProviderOAuthState{State: "signed-out"}, AuthChallenge{}, err

	case <-time.After(5 * time.Second):
		cancel()
		return ProviderOAuthState{State: "signed-out"}, AuthChallenge{}, errors.New("timed out starting local OpenAI OAuth callback listener")
	}
}

// OpenAISubmitCallback feeds a manually pasted callback URL or authorization code
// into the active OpenAI OAuth login session.
func (b *PiGoProviderBridge) OpenAISubmitCallback(rawInput string) error {
	trimmed := strings.TrimSpace(rawInput)
	if trimmed == "" {
		return errors.New("请粘贴浏览器回调链接或授权码")
	}

	b.mu.Lock()
	ch := b.openAIManualCh
	mode := b.openAIInFlightMode
	redirectURI := b.openAIRedirectURI
	expectedState := b.openAIExpectedState
	b.mu.Unlock()

	if ch == nil {
		return errors.New("当前没有进行中的 OpenAI 授权会话，请先点击「使用 OpenAI 登录」")
	}

	// Pre-validate locally before delivering to pi-go so typos do not abort the
	// live loopback callback listener.
	if mode == openAIAuthModeChatGPT {
		if _, err := oauth.ParseOpenAIChatGPTManualCallback(trimmed, redirectURI, expectedState); err != nil {
			return err
		}
	} else {
		code, state := oauth.ParseCodexAuthorizationInput(trimmed)
		if code == "" {
			return errors.New("未能从输入中解析出授权码，请粘贴完整的 http://localhost:1455/auth/callback?... 链接")
		}
		if state != "" && expectedState != "" && state != expectedState {
			return errors.New("回调链接中的 state 与本次授权会话不匹配，请重新复制最新回调链接")
		}
	}

	select {
	case ch <- trimmed:
		return nil
	default:
		return errors.New("已提交回调信息，正在交换令牌…")
	}
}

func (b *PiGoProviderBridge) OpenAICancelSignIn() error {
	b.mu.Lock()
	cancel := b.openAICancel
	b.openAICancel = nil
	b.openAIManualCh = nil
	b.openAIRedirectURI = ""
	b.openAIExpectedState = ""
	b.openAISeq++
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (b *PiGoProviderBridge) OpenAISignOut() (ProviderOAuthState, error) {
	_ = b.OpenAICancelSignIn()
	store, err := ai.LoadAuthStorage(b.authPath())
	if err != nil {
		return ProviderOAuthState{State: "signed-out"}, err
	}
	for _, pid := range []string{openAIAuthModeCodex, openAIAuthModeChatGPT} {
		if delErr := store.Delete(pid); delErr != nil {
			return ProviderOAuthState{State: "signed-out"}, delErr
		}
	}
	if b.OnAuthMutated != nil {
		b.OnAuthMutated()
	}
	return ProviderOAuthState{State: "signed-out"}, nil
}

func (b *PiGoProviderBridge) OpenAIRefreshModels() ([]string, error) {
	store, err := ai.LoadAuthStorage(b.authPath())
	if err != nil {
		return nil, err
	}
	pid := b.OpenAIActiveProviderID()
	cred, ok := store.Read(pid, nil)
	if !ok || cred.Type != ai.CredentialOAuth {
		return nil, errors.New("未找到已保存的 OpenAI OAuth 凭证，请重新登录")
	}
	// If token is expired, refresh via pi-go's registered OAuth refresher (singleflight).
	if cred.Expires > 0 && ai.NowMillis() >= cred.Expires {
		if b.OpenAICodexOpts.TokenURL != "" {
			opts := b.OpenAICodexOpts
			if opts.HTTPClient == nil {
				opts.HTTPClient = b.httpClient()
			}
			store.SetRefresher(openAIAuthModeCodex, func(ctx context.Context, c ai.Credential) (ai.Credential, error) {
				return oauth.RefreshOpenAICodexToken(ctx, c, opts)
			})
		}
		if b.OpenAIChatGPTOpts.TokenURL != "" {
			opts := b.OpenAIChatGPTOpts
			if opts.HTTPClient == nil {
				opts.HTTPClient = b.httpClient()
			}
			store.SetRefresher(openAIAuthModeChatGPT, func(ctx context.Context, c ai.Credential) (ai.Credential, error) {
				return oauth.RefreshOpenAIChatGPTToken(ctx, c, opts)
			})
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, _, refErr := store.ResolveOrRefreshKey(ctx, pid, nil); refErr != nil {
			return nil, fmt.Errorf("刷新 OpenAI 令牌失败：%w", refErr)
		}
		if b.OnAuthMutated != nil {
			b.OnAuthMutated()
		}
	}
	return openAIModelsForProvider(pid), nil
}

// ==================== CUSTOM API PROBE, DISCOVERY & SYNC ====================

func (b *PiGoProviderBridge) TestCustomProvider(cfg CustomProviderConfig, modelID string) ProviderProbeResult {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ProviderProbeResult{OK: false, Error: "接口地址格式无效，请以 http:// 或 https:// 开头"}
	}

	start := time.Now()
	models, err := b.DiscoverCustomModels(cfg)
	latency := int(time.Since(start).Milliseconds())
	if err == nil {
		if len(models) > 0 {
			return ProviderProbeResult{
				OK:        true,
				LatencyMs: latency,
				Models:    models,
			}
		}
		return ProviderProbeResult{
			OK:        true,
			LatencyMs: latency,
		}
	}
	_ = modelID
	return ProviderProbeResult{
		OK:        false,
		LatencyMs: latency,
		Error:     err.Error(),
	}
}

func (b *PiGoProviderBridge) DiscoverCustomModels(cfg CustomProviderConfig) ([]CustomProviderModel, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("接口地址格式无效，请以 http:// 或 https:// 开头")
	}

	proto := strings.TrimSpace(cfg.Protocol)
	if proto == "" {
		proto = "openai-completions"
	}

	endpoint := baseURL + "/models"
	if proto == "anthropic-messages" && !strings.HasSuffix(baseURL, "/v1") {
		endpoint = baseURL + "/v1/models"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	apiKey := strings.TrimSpace(cfg.APIKey)
	switch proto {
	case "anthropic-messages":
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
		req.Header.Set("anthropic-version", "2023-06-01")
	case "google-generative-ai":
		if apiKey != "" {
			req.Header.Set("x-goog-api-key", apiKey)
		}
	default:
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}

	resp, err := b.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接服务商端点：%w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("服务商返回 HTTP %d", resp.StatusCode)
	}

	return parseDiscoveredModels(body, proto)
}

func parseDiscoveredModels(body []byte, proto string) ([]CustomProviderModel, error) {
	var parsed struct {
		Data []struct {
			ID            string `json:"id"`
			DisplayName   string `json:"display_name"`
			ContextWindow int    `json:"context_window"`
		} `json:"data"`
		Models []struct {
			Name            string `json:"name"`
			DisplayName     string `json:"displayName"`
			InputTokenLimit int    `json:"inputTokenLimit"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析模型列表 JSON 失败：%w", err)
	}
	seen := map[string]bool{}
	var out []CustomProviderModel
	for _, item := range parsed.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ctxWin := item.ContextWindow
		if ctxWin <= 0 {
			ctxWin = 128_000
		}
		out = append(out, CustomProviderModel{
			ID:            id,
			Name:          strings.TrimSpace(item.DisplayName),
			ContextWindow: ctxWin,
			Reasoning:     looksLikeReasoningModel(id),
		})
	}
	if proto == "google-generative-ai" || len(out) == 0 {
		for _, item := range parsed.Models {
			id := strings.TrimPrefix(strings.TrimSpace(item.Name), "models/")
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			ctxWin := item.InputTokenLimit
			if ctxWin <= 0 {
				ctxWin = 128_000
			}
			out = append(out, CustomProviderModel{
				ID:            id,
				Name:          strings.TrimSpace(item.DisplayName),
				ContextWindow: ctxWin,
				Reasoning:     looksLikeReasoningModel(id),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// SyncCustomProviders persists user-configured Custom API providers into
// <agentDir>/models.json using pi-go's native schema and notifies live runtimes.
func (b *PiGoProviderBridge) SyncCustomProviders(configs []CustomProviderConfig) error {
	path := b.modelsPath()
	type modelEntry struct {
		ID            string `json:"id"`
		Name          string `json:"name,omitempty"`
		Reasoning     bool   `json:"reasoning,omitempty"`
		ContextWindow int    `json:"contextWindow,omitempty"`
	}
	type providerEntry struct {
		Name       string       `json:"name,omitempty"`
		BaseURL    string       `json:"baseUrl"`
		API        string       `json:"api"`
		APIKey     string       `json:"apiKey,omitempty"`
		AuthHeader *bool        `json:"authHeader,omitempty"`
		Models     []modelEntry `json:"models"`
	}
	doc := struct {
		Providers map[string]providerEntry `json:"providers"`
	}{
		Providers: make(map[string]providerEntry, len(configs)),
	}

	for _, cfg := range configs {
		id := strings.TrimSpace(cfg.ID)
		if id == "" || !cfg.Enabled {
			continue
		}
		api := strings.TrimSpace(cfg.Protocol)
		if api == "" {
			api = "openai-completions"
		}
		var authHdr *bool
		if strings.TrimSpace(cfg.APIKey) == "" {
			f := false
			authHdr = &f
		}
		models := make([]modelEntry, 0, len(cfg.Models))
		for _, m := range cfg.Models {
			mid := strings.TrimSpace(m.ID)
			if mid == "" {
				continue
			}
			ctxWin := m.ContextWindow
			if ctxWin <= 0 {
				ctxWin = 128_000
			}
			models = append(models, modelEntry{
				ID:            mid,
				Name:          strings.TrimSpace(m.Name),
				Reasoning:     m.Reasoning,
				ContextWindow: ctxWin,
			})
		}
		doc.Providers[id] = providerEntry{
			Name:       strings.TrimSpace(cfg.DisplayName),
			BaseURL:    strings.TrimSpace(cfg.BaseURL),
			API:        api,
			APIKey:     strings.TrimSpace(cfg.APIKey),
			AuthHeader: authHdr,
			Models:     models,
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if b.OnAuthMutated != nil {
		b.OnAuthMutated()
	}
	return nil
}

// ==================== ANTIGRAVITY ACP GOOGLE AUTH ====================

func (b *PiGoProviderBridge) resolveACPBinary() string {
	if b.ACPBinaryPath != nil {
		return strings.TrimSpace(b.ACPBinaryPath())
	}
	return ""
}

func (b *PiGoProviderBridge) AntigravitySignIn(accountID, configDir string) (AntigravityACPAccount, AuthChallenge, error) {
	_ = b.AntigravityCancelSignIn(accountID)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	b.mu.Lock()
	b.acpCancels[accountID] = cancel
	b.mu.Unlock()

	urlCh := make(chan string, 1)
	errCh := make(chan error, 1)
	doneCh := make(chan struct{})

	opts := acp.AuthOptions{
		BinaryPath: b.resolveACPBinary(),
		ProfileDir: expandHomeDir(strings.TrimSpace(configDir)),
		OnAuthURL: func(u string) {
			select {
			case urlCh <- u:
			default:
			}
		},
	}

	go func() {
		defer close(doneCh)
		defer func() {
			b.mu.Lock()
			delete(b.acpCancels, accountID)
			b.mu.Unlock()
			cancel()
		}()
		err := acp.Login(ctx, opts)
		if err != nil {
			select {
			case errCh <- err:
			default:
			}
			if errors.Is(ctx.Err(), context.Canceled) {
				return
			}
			if b.OnAntigravityStateChange != nil {
				b.OnAntigravityStateChange(AntigravityACPAccount{
					ID:        accountID,
					ConfigDir: configDir,
					State:     "failed",
					IsGlobal:  accountID == "global",
				}, err)
			}
			return
		}
		st := acp.ProbeSignIn(opts)
		acc := AntigravityACPAccount{
			ID:        accountID,
			Email:     st.AccountHint,
			ConfigDir: configDir,
			State:     "connected",
			Models:    antigravityModelIDs(),
			IsGlobal:  accountID == "global",
		}
		if b.OnAuthMutated != nil {
			b.OnAuthMutated()
		}
		if b.OnAntigravityStateChange != nil {
			b.OnAntigravityStateChange(acc, nil)
		}
	}()

	select {
	case u := <-urlCh:
		safeURL := safeProviderAuthURL(u)
		if safeURL != "" && b.OpenBrowser != nil {
			_ = b.OpenBrowser(safeURL)
		}
		return AntigravityACPAccount{
				ID:        accountID,
				ConfigDir: configDir,
				State:     "waiting",
				IsGlobal:  accountID == "global",
			}, AuthChallenge{
				State:     "waiting",
				AuthURL:   safeURL,
				ExpiresAt: time.Now().Add(5 * time.Minute),
				Message:   "已在浏览器中打开 Google 授权页面，完成登录后将自动同步 Antigravity ACP 账号。",
			}, nil

	case err := <-errCh:
		return AntigravityACPAccount{
			ID:        accountID,
			ConfigDir: configDir,
			State:     "signed-out",
			IsGlobal:  accountID == "global",
		}, AuthChallenge{}, err

	case <-doneCh:
		st := acp.ProbeSignIn(opts)
		return AntigravityACPAccount{
			ID:        accountID,
			Email:     st.AccountHint,
			ConfigDir: configDir,
			State:     "connected",
			Models:    antigravityModelIDs(),
			IsGlobal:  accountID == "global",
		}, AuthChallenge{State: "done"}, nil

	case <-time.After(3 * time.Second):
		return AntigravityACPAccount{
				ID:        accountID,
				ConfigDir: configDir,
				State:     "waiting",
				IsGlobal:  accountID == "global",
			}, AuthChallenge{
				State:     "waiting",
				ExpiresAt: time.Now().Add(5 * time.Minute),
				Message:   "已启动 `agy acp --login`，请在浏览器中完成 Google 账号授权。",
			}, nil
	}
}

func (b *PiGoProviderBridge) AntigravityCancelSignIn(accountID string) error {
	b.mu.Lock()
	cancel := b.acpCancels[accountID]
	delete(b.acpCancels, accountID)
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (b *PiGoProviderBridge) AntigravitySignOut(accountID string) (AntigravityACPAccount, error) {
	_ = b.AntigravityCancelSignIn(accountID)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = acp.Logout(ctx, acp.AuthOptions{
		BinaryPath: b.resolveACPBinary(),
	})
	if b.OnAuthMutated != nil {
		b.OnAuthMutated()
	}
	return AntigravityACPAccount{
		ID:       accountID,
		State:    "signed-out",
		IsGlobal: accountID == "global",
	}, nil
}

func (b *PiGoProviderBridge) AntigravityRefresh(accountID string) (AntigravityACPAccount, error) {
	st := acp.ProbeSignIn(acp.AuthOptions{
		BinaryPath: b.resolveACPBinary(),
	})
	if !st.BinaryFound {
		return AntigravityACPAccount{}, errors.New("未找到 Antigravity CLI (`agy`)，请先安装或配置路径")
	}
	if !st.SignedIn {
		return AntigravityACPAccount{
			ID:       accountID,
			State:    "signed-out",
			IsGlobal: accountID == "global",
		}, nil
	}
	return AntigravityACPAccount{
		ID:       accountID,
		Email:    st.AccountHint,
		State:    "connected",
		Models:   antigravityModelIDs(),
		IsGlobal: accountID == "global",
	}, nil
}

// ==================== HELPERS (SAFE METADATA & URL VALIDATION) ====================

// validateOpenAIAuthURLParams guarantees the generated OpenAI OAuth authorize URL
// carries every mandatory PKCE parameter so OpenAI never rejects it with
// `error_code: missing_required_parameter`.
func validateOpenAIAuthURLParams(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid OpenAI authorize URL: %w", err)
	}
	q := u.Query()
	required := []string{"client_id", "redirect_uri", "response_type", "code_challenge", "code_challenge_method", "state", "scope"}
	var missing []string
	for _, k := range required {
		if strings.TrimSpace(q.Get(k)) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("OpenAI OAuth URL missing required parameters: %s", strings.Join(missing, ", "))
	}
	if q.Get("response_type") != "code" {
		return fmt.Errorf("OpenAI OAuth URL invalid response_type: %q", q.Get("response_type"))
	}
	if q.Get("code_challenge_method") != "S256" {
		return fmt.Errorf("OpenAI OAuth URL invalid code_challenge_method: %q", q.Get("code_challenge_method"))
	}
	return nil
}

// extractOpenAIAccountMeta extracts non-secret display metadata (name, email, plan)
// from an OAuth JWT access token payload. Raw tokens and signatures are never stored
// or returned.
func extractOpenAIAccountMeta(cred ai.Credential) (name, email, plan string) {
	parts := strings.Split(strings.TrimSpace(cred.Access), ".")
	if len(parts) == 3 {
		payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			payloadBytes, err = base64.URLEncoding.DecodeString(parts[1])
		}
		if err == nil {
			var claims map[string]any
			if json.Unmarshal(payloadBytes, &claims) == nil {
				if prof, ok := claims["https://api.openai.com/profile"].(map[string]any); ok {
					if e, ok := prof["email"].(string); ok && strings.TrimSpace(e) != "" {
						email = strings.TrimSpace(e)
					}
					if n, ok := prof["name"].(string); ok && strings.TrimSpace(n) != "" {
						name = strings.TrimSpace(n)
					}
				}
				if email == "" {
					if e, ok := claims["email"].(string); ok {
						email = strings.TrimSpace(e)
					}
				}
				if name == "" {
					if n, ok := claims["name"].(string); ok {
						name = strings.TrimSpace(n)
					}
				}
				if authObj, ok := claims[oauth.OpenAIJWTAuthClaim].(map[string]any); ok {
					if p, ok := authObj["chatgpt_plan_type"].(string); ok && strings.TrimSpace(p) != "" {
						plan = formatChatGPTPlan(p)
					}
				}
			}
		}
	}
	if name == "" {
		if plan != "" {
			name = plan
		} else {
			name = "ChatGPT Plan"
		}
	}
	return name, email, plan
}

func formatChatGPTPlan(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	switch low {
	case "plus":
		return "ChatGPT Plus"
	case "pro":
		return "ChatGPT Pro"
	case "team":
		return "ChatGPT Team"
	case "enterprise":
		return "ChatGPT Enterprise"
	case "edu":
		return "ChatGPT Edu"
	case "free":
		return "ChatGPT Free"
	case "":
		return ""
	default:
		return "ChatGPT " + strings.ToUpper(low[:1]) + low[1:]
	}
}

func buildOpenAIStateFromCredential(providerID string, cred ai.Credential) ProviderOAuthState {
	name, email, plan := extractOpenAIAccountMeta(cred)
	if plan != "" && name != plan && !strings.Contains(strings.ToLower(name), "chatgpt") {
		name = name + " (" + plan + ")"
	}
	return ProviderOAuthState{
		State:         "connected",
		AccountName:   name,
		AccountEmail:  email,
		PlanUsage:     true,
		Models:        openAIModelsForProvider(providerID),
		LastCheckedAt: time.Now().Format("15:04:05"),
	}
}

var datedSnapshotSuffixRe = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}$|-\d{8}$`)

// openAIModelsForProvider returns the qualified model list ("<provider>/<id>")
// exposed by pi-go v1.9.2 for the authenticated OpenAI provider, prioritizing
// flagship non-dated models first.
func openAIModelsForProvider(providerID string) []string {
	var raw []ai.Model
	if providerID == openAIAuthModeChatGPT {
		raw = piopenai.OpenAIBuiltinModels()
	} else {
		providerID = openAIAuthModeCodex
		raw = piopenai.OpenAICodexBuiltinModels()
	}

	preferred := []string{
		"gpt-5.4",
		"gpt-5.3-codex",
		"gpt-5.2-codex",
		"gpt-5.3-codex-spark",
		"gpt-5.5",
		"gpt-5",
		"gpt-5-mini",
		"o3",
		"o4-mini",
		"gpt-4.1",
		"gpt-4o",
	}
	byID := make(map[string]ai.Model, len(raw))
	for _, m := range raw {
		if m.ID != "" {
			byID[m.ID] = m
		}
	}

	var out []string
	seen := map[string]bool{}
	add := func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		out = append(out, providerID+"/"+id)
	}
	for _, id := range preferred {
		if _, ok := byID[id]; ok {
			add(id)
		}
	}
	var rest []string
	for _, m := range raw {
		if seen[m.ID] || datedSnapshotSuffixRe.MatchString(m.ID) {
			continue
		}
		rest = append(rest, m.ID)
	}
	sort.Strings(rest)
	for _, id := range rest {
		add(id)
	}
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

func antigravityModelIDs() []string {
	raw := acp.BuiltinModels()
	out := make([]string, 0, len(raw))
	for _, m := range raw {
		if m.ID == "" || m.ID == "default" {
			continue
		}
		out = append(out, acp.ProviderID+"/"+m.ID)
	}
	return out
}

func looksLikeReasoningModel(id string) bool {
	low := strings.ToLower(id)
	return strings.Contains(low, "o1") ||
		strings.Contains(low, "o3") ||
		strings.Contains(low, "o4") ||
		strings.Contains(low, "reason") ||
		strings.Contains(low, "thinking") ||
		strings.Contains(low, "gpt-5") ||
		strings.Contains(low, "claude-3-7") ||
		strings.Contains(low, "claude-sonnet-4") ||
		strings.Contains(low, "claude-opus-4") ||
		strings.Contains(low, "deepseek-r1")
}

func expandHomeDir(p string) string {
	if p == "" || !strings.HasPrefix(p, "~") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

func openSafeExternalURL(raw string) error {
	safe := safeProviderAuthURL(raw)
	if safe == "" {
		return errors.New("refusing to open unsafe URL")
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", safe)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", safe)
	default:
		cmd = exec.Command("xdg-open", safe)
	}
	return cmd.Start()
}

// syncProviderModelsToGlobalCatalog updates package-level Models so the model
// switcher across Overview / Settings / Chat seamlessly exposes connected
// OpenAI OAuth, Antigravity ACP, and enabled Custom API models while keeping
// DeepSeek's built-in defaults anchored at indices 0..1.
func syncProviderModelsToGlobalCatalog(st Settings) {
	base := []string{"deepseek-v4-flash", "deepseek-v4-pro"}
	seen := map[string]bool{
		"deepseek-v4-flash": true,
		"deepseek-v4-pro":   true,
	}
	out := append([]string(nil), base...)
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}

	if effectiveOpenAIState(st).State == "connected" {
		// Expose the top OpenAI subscription models directly in the model switcher.
		limit := 4
		if len(st.OpenAIAuth.Models) < limit {
			limit = len(st.OpenAIAuth.Models)
		}
		for _, m := range st.OpenAIAuth.Models[:limit] {
			add(m)
		}
	}

	for _, cp := range st.CustomProviders {
		if !cp.Enabled || strings.TrimSpace(cp.ID) == "" {
			continue
		}
		for _, m := range cp.Models {
			if strings.TrimSpace(m.ID) != "" {
				add(cp.ID + "/" + strings.TrimSpace(m.ID))
			}
		}
	}

	for _, acc := range st.AntigravityACP.Accounts {
		if acc.State != "connected" {
			continue
		}
		limit := 3
		if len(acc.Models) < limit {
			limit = len(acc.Models)
		}
		for _, m := range acc.Models[:limit] {
			add(m)
		}
	}

	if cur := strings.TrimSpace(st.Model); cur != "" && !seen[cur] {
		// Keep currently active model selectable if it's from an authenticated provider.
		if strings.Contains(cur, "/") {
			add(cur)
		}
	}

	if !slices.Equal(Models, out) {
		Models = out
	}
}

// ==================== SHELL PROVIDER BRIDGE WIRING ====================

type authReloadableBackend interface {
	ReloadAuth() error
}

func (s *Shell) initProviderAuthBridge() {
	b := newShellPiGoProviderBridge(s)
	s.providerBridge = b
	p := providerUI(s)
	p.bridge = b

	if s.settings != nil {
		st := s.settings.get()
		if hydrated, changed := b.HydrateOpenAIState(st.OpenAIAuth); changed {
			s.settings.update(func(x *Settings) {
				x.OpenAIAuth = hydrated
			})
			st = s.settings.get()
		}
		if len(st.CustomProviders) > 0 && strings.TrimSpace(s.agentDir) != "" {
			_ = b.SyncCustomProviders(st.CustomProviders)
		}
		syncProviderModelsToGlobalCatalog(st)
	}
}

func (s *Shell) ensureProviderBridge() ProviderAuthBridge {
	p := providerUI(s)
	if p.bridge != nil {
		return p.bridge
	}
	if s.providerBridge != nil {
		p.bridge = s.providerBridge
		return p.bridge
	}
	b := newShellPiGoProviderBridge(s)
	s.providerBridge = b
	p.bridge = b
	return b
}

func (s *Shell) openProviderAuthURL(rawURL string) error {
	safe := safeProviderAuthURL(rawURL)
	if safe == "" {
		return errors.New("refusing to open unsafe OAuth URL")
	}
	p := providerUI(s)
	p.lastOpenedAuthURL = safe
	if s.panel == nil {
		// Headless / test mode: record URL without spawning OS browser windows.
		return nil
	}
	return openSafeExternalURL(safe)
}

func (s *Shell) handleOpenAIAuthProgress(message string) {
	msg := strings.TrimSpace(message)
	if msg == "" {
		return
	}
	s.onMain(func() {
		p := providerUI(s)
		p.openAINotice = msg
	})
}

func (s *Shell) handleOpenAIAuthFinished(state ProviderOAuthState, err error) {
	s.onMain(func() {
		p := providerUI(s)
		p.openAIChallenge = nil
		s.setStr("prov:oa:callback", &p.openAICallbackDraft, "")
		if err != nil {
			p.openAINotice = ""
			p.openAIError = err.Error()
			if s.settings != nil {
				s.settings.update(func(x *Settings) {
					if x.OpenAIAuth.State == "signing-in" {
						x.OpenAIAuth.State = "signed-out"
					}
				})
				syncProviderModelsToGlobalCatalog(s.settings.get())
			}
			return
		}
		p.openAIError = ""
		p.openAINotice = fmt.Sprintf(
			s.tr("已完成 OpenAI 授权，已同步 %d 个订阅模型。", "OpenAI connected — synced %d models."),
			len(state.Models),
		)
		if s.settings != nil {
			s.settings.update(func(x *Settings) {
				x.OpenAIAuth = state
			})
			syncProviderModelsToGlobalCatalog(s.settings.get())
		}
		s.recordSettingTouch("providers")
		s.consoleToast(s.tr("OpenAI Auth 已连接", "OpenAI Auth connected"))
		if state.State == "connected" {
			s.completeProviderSetup("openai-auth", false)
		}
	})
}

func (s *Shell) handleAntigravityAuthFinished(acc AntigravityACPAccount, err error) {
	s.onMain(func() {
		p := providerUI(s)
		delete(p.acpChallenges, acc.ID)
		if err != nil {
			p.acpError = err.Error()
		} else {
			p.acpError = ""
			p.acpNotice = s.tr("已完成 Antigravity ACP Google 授权。", "Antigravity ACP Google Auth connected.")
		}
		if s.settings != nil {
			st := s.settings.get()
			accs := effectiveACPAccounts(st, s)
			found := false
			for i := range accs {
				if accs[i].ID == acc.ID {
					if acc.Label == "" {
						acc.Label = accs[i].Label
					}
					accs[i] = acc
					found = true
					break
				}
			}
			if !found {
				accs = append(accs, acc)
			}
			s.settings.update(func(x *Settings) {
				x.AntigravityACP.Accounts = accs
			})
			syncProviderModelsToGlobalCatalog(s.settings.get())
		}
		s.recordSettingTouch("providers")
		if err == nil && acc.State == "connected" {
			s.completeProviderSetup("antigravity-acp", false)
		}
	})
}

func (s *Shell) reloadBackendsAuth() {
	var targets []authReloadableBackend
	seen := map[any]bool{}
	if s.backend != nil {
		if r, ok := s.backend.(authReloadableBackend); ok {
			seen[s.backend] = true
			targets = append(targets, r)
		}
	}
	s.sessRT.mu.Lock()
	for _, b := range s.sessRT.backends {
		if b == nil || seen[b] {
			continue
		}
		if r, ok := b.(authReloadableBackend); ok {
			seen[b] = true
			targets = append(targets, r)
		}
	}
	s.sessRT.mu.Unlock()
	for _, r := range targets {
		_ = r.ReloadAuth()
	}
}

func (s *Shell) syncCustomProvidersToBackend() {
	if s.settings == nil {
		return
	}
	st := s.settings.get()
	syncProviderModelsToGlobalCatalog(st)
	if syncer, ok := s.ensureProviderBridge().(customProviderSyncBridge); ok {
		_ = syncer.SyncCustomProviders(st.CustomProviders)
	}
}

