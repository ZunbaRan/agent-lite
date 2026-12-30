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
	"pi-go/pkg/ai/builtins"
	"pi-go/pkg/ai/modelcaps"
	"pi-go/pkg/ai/oauth"
	piopenai "pi-go/pkg/ai/openai"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/sandbox"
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

	// acpCancels holds one handle per account. The sequence number tells a sign-in that is
	// finishing apart from the one that replaced it, so it never removes the newer handle.
	acpCancels        map[string]acpCancelHandle
	acpQuotaSummaries map[string]string
	acpSeq            uint64

	claudeCancel        context.CancelFunc
	claudeManualCh      chan string
	claudeExpectedState string
	claudeSeq           uint64

	copilotCancel context.CancelFunc
	copilotSeq    uint64

	// modelsMu serializes read-merge-write cycles on models.json.
	modelsMu sync.Mutex

	// Injectable hooks & options (overridden in unit tests; safe defaults in production).
	OpenBrowser              func(rawURL string) error
	HTTPClient               *http.Client
	OpenAICodexOpts          oauth.OpenAICodexOptions
	OpenAIChatGPTOpts        oauth.OpenAIChatGPTOptions
	ClaudeOpts               oauth.ClaudeSubscriptionOptions
	CopilotOpts              oauth.GitHubCopilotOptions
	CopilotAPIBaseURL        string // empty means copilot.DefaultBaseURL
	OpenRouterBaseURL        string // empty means openrouter.DefaultBaseURL
	OnOpenAIStateChange      func(state ProviderOAuthState, err error)
	OnOpenAIProgress         func(message string)
	OnClaudeStateChange      func(state ProviderOAuthState, err error)
	OnClaudeProgress         func(message string)
	OnCopilotStateChange     func(state ProviderOAuthState, err error)
	OnCopilotProgress        func(message string)
	OnAntigravityStateChange func(acc AntigravityACPAccount, err error)
	OnAuthMutated            func()
	ACPBinaryPath            func() string
	ACPArgs                  func() []string
	// ACPAccountConfigDir returns the isolated config folder of an Antigravity account, or
	// "" for the global account.
	ACPAccountConfigDir func(accountID string) string

	// The Antigravity CLI and the Codex catalog, replaceable in tests.
	acpLogin     func(ctx context.Context, opts acp.AuthOptions) error
	acpLogout    func(ctx context.Context, opts acp.AuthOptions) error
	acpProbe     func(opts acp.AuthOptions) acp.SignInStatus
	acpQuota     func(ctx context.Context, opts acp.AuthOptions) (acp.QuotaSnapshot, error)
	acpDiscover  func(ctx context.Context, opts acp.DiscoverOptions) ([]ai.Model, error)
	codexCatalog func() ([]modelcaps.CodexModel, error)
}

type acpCancelHandle struct {
	seq    uint64
	cancel context.CancelFunc
}

// providerHTTPTimeout bounds one probe, discovery, profile or quota request.
const providerHTTPTimeout = 15 * time.Second

// newProviderHTTPClient returns a client that follows the network proxy setting
// (ai.SetProxyConfig) and connects directly to loopback and private-LAN hosts.
func newProviderHTTPClient() *http.Client {
	c := ai.NewHTTPClient()
	c.Timeout = providerHTTPTimeout
	return c
}

// NewPiGoProviderBridge creates a live pi-go v1.9.2 ProviderAuthBridge bound to agentDir.
func NewPiGoProviderBridge(agentDir string) *PiGoProviderBridge {
	oauth.RegisterRefreshers()
	return &PiGoProviderBridge{
		agentDir:          strings.TrimSpace(agentDir),
		openAIMode:        openAIAuthModeCodex,
		acpCancels:        make(map[string]acpCancelHandle),
		acpQuotaSummaries: make(map[string]string),
		HTTPClient:        newProviderHTTPClient(),

		acpLogin:  acp.Login,
		acpLogout: acp.Logout,
		acpProbe:  acp.ProbeSignIn,
		acpQuota:  acp.QueryQuota,
		acpDiscover: func(ctx context.Context, opts acp.DiscoverOptions) ([]ai.Model, error) {
			return acp.DiscoverModels(ctx, opts)
		},
		codexCatalog: modelcaps.LoadCodexCatalog,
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
	b.OnClaudeStateChange = func(state ProviderOAuthState, err error) {
		s.handleClaudeAuthFinished(state, err)
	}
	b.OnClaudeProgress = func(message string) {
		s.handleClaudeAuthProgress(message)
	}
	b.OnCopilotStateChange = func(state ProviderOAuthState, err error) {
		s.handleCopilotAuthFinished(state, err)
	}
	b.OnCopilotProgress = func(message string) {
		s.handleCopilotAuthProgress(message)
	}
	b.OnAntigravityStateChange = func(acc AntigravityACPAccount, err error) {
		s.handleAntigravityAuthFinished(acc, err)
	}
	b.ACPAccountConfigDir = func(accountID string) string {
		if s.settings == nil {
			return ""
		}
		for _, acc := range s.settings.get().AntigravityACP.Accounts {
			if acc.ID == accountID {
				return strings.TrimSpace(acc.ConfigDir)
			}
		}
		return ""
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
	b.ACPArgs = func() []string {
		if s.settings == nil {
			return nil
		}
		return parseACPArgs(s.settings.get().AntigravityACP.Args)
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
	return newProviderHTTPClient()
}

// usableOAuth returns providerID's stored OAuth sign-in when it can still authenticate:
// the access token has not expired, or a refresh token can renew it. An API key stored
// under the same provider does not count.
func usableOAuth(store *ai.AuthStorage, providerID string) (ai.Credential, bool) {
	if store == nil {
		return ai.Credential{}, false
	}
	cred, ok := store.ReadType(providerID, ai.CredentialOAuth)
	if !ok || strings.TrimSpace(cred.Access) == "" {
		return ai.Credential{}, false
	}
	if cred.Expires > 0 && ai.NowMillis() >= cred.Expires && strings.TrimSpace(cred.Refresh) == "" {
		return ai.Credential{}, false
	}
	return cred, true
}

// reconcileOAuthState brings a persisted "connected" or "signing-in" state in line with
// what auth.json holds, without any network call. It reports whether current changed.
// present says whether auth.json could be read and has a usable sign-in.
func reconcileOAuthState(current ProviderOAuthState, readable, present bool) (ProviderOAuthState, bool) {
	next := current
	switch {
	case current.State == "signing-in":
		// No sign-in survives a restart.
		next.State = "signed-out"
		if present {
			next.State = "connected"
		}
	case readable && !present && (current.State == "connected" || current.State == "plan-usage-off"):
		next = ProviderOAuthState{State: "signed-out"}
	case present && (current.State == "" || current.State == "signed-out"):
		next.State = "connected"
	default:
		return current, false
	}
	return next, true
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
			if _, ok := usableOAuth(store, pid); ok {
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
	readable := err == nil && store != nil
	if readable {
		for _, pid := range []string{openAIAuthModeCodex, openAIAuthModeChatGPT} {
			if cred, ok := usableOAuth(store, pid); ok {
				b.OpenAISetAuthMode(pid)
				hydrated := buildOpenAIStateFromCredential(pid, cred)
				hydrated.Models = b.openAIModels(pid)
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
	// No usable sign-in: a state saved as connected is stale (the token was revoked, the
	// file was replaced, or another app signed out).
	return reconcileOAuthState(current, readable, false)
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

		// A sign-in that was cancelled or replaced while its token exchange was in flight
		// must not store anything: the user asked for it to stop.
		if !isCurrent {
			return
		}
		store, loadErr := ai.LoadAuthStorage(b.authPath())
		if loadErr != nil {
			if b.OnOpenAIStateChange != nil {
				b.OnOpenAIStateChange(ProviderOAuthState{State: "signed-out"}, fmt.Errorf("failed to open auth storage: %w", loadErr))
			}
			return
		}
		if setErr := store.Set(mode, cred); setErr != nil {
			if b.OnOpenAIStateChange != nil {
				b.OnOpenAIStateChange(ProviderOAuthState{State: "signed-out"}, fmt.Errorf("failed to persist OpenAI OAuth credential: %w", setErr))
			}
			return
		}
		if b.OnAuthMutated != nil {
			b.OnAuthMutated()
		}

		nextState := buildOpenAIStateFromCredential(mode, cred)
		nextState.Models = b.openAIModels(mode)
		if consentPlanUsage {
			nextState.PlanUsage = true
		}
		if b.OnOpenAIStateChange != nil {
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
	// Only the OAuth sign-in goes. An API key the user stored for "openai" stays, and
	// becomes the active credential again.
	for _, pid := range []string{openAIAuthModeCodex, openAIAuthModeChatGPT} {
		if delErr := store.RemoveOAuth(pid); delErr != nil {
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
	cred, ok := store.ReadType(pid, ai.CredentialOAuth)
	if !ok {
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
	return b.openAIModels(pid), nil
}

// maxCodexCatalogModels caps the models taken from the Codex catalog.
const maxCodexCatalogModels = 24

// openAIModels lists the models of an OpenAI sign-in. For the ChatGPT Plan (Codex) it asks
// the catalog the Codex CLI keeps on this machine first, which names what the account can
// really use, and falls back to pi-go's built-in list.
func (b *PiGoProviderBridge) openAIModels(providerID string) []string {
	if providerID != openAIAuthModeChatGPT && b.codexCatalog != nil {
		if catalog, err := b.codexCatalog(); err == nil {
			var out []string
			seen := map[string]bool{}
			for _, m := range catalog {
				slug := strings.TrimSpace(m.Slug)
				if slug == "" || m.Hidden || seen[slug] {
					continue
				}
				seen[slug] = true
				out = append(out, openAIAuthModeCodex+"/"+slug)
				if len(out) == maxCodexCatalogModels {
					break
				}
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	return openAIModelsForProvider(providerID)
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
	apiKey := strings.Join(ai.SplitAPIKeys(cfg.APIKey), ",")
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
	case "azure-openai", "azure-openai-responses":
		if apiKey != "" {
			req.Header.Set("api-key", apiKey)
		}
	default:
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}

	// DoWithKeys tries each key of a multi-key field in turn.
	resp, err := ai.DoWithKeys(b.httpClient(), req)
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

// discoveredModel describes a model a provider listed. A context window the provider did
// not state comes from what is known about the model ID.
func discoveredModel(id, name string, contextWindow int) CustomProviderModel {
	known := ai.DescribeModel(id, name)
	if contextWindow <= 0 {
		contextWindow = known.ContextWindow
	}
	return CustomProviderModel{
		ID:            id,
		Name:          strings.TrimSpace(name),
		ContextWindow: contextWindow,
		Reasoning:     modelReasons(id),
	}
}

// modelReasons reports whether the model with this ID is known to reason, from pi-go's
// model table rather than from fragments of its name.
func modelReasons(id string) bool {
	caps, ok := modelcaps.Lookup(id)
	return ok && caps.Reasoning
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
		out = append(out, discoveredModel(id, item.DisplayName, item.ContextWindow))
	}
	if proto == "google-generative-ai" || len(out) == 0 {
		for _, item := range parsed.Models {
			id := strings.TrimPrefix(strings.TrimSpace(item.Name), "models/")
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, discoveredModel(id, item.DisplayName, item.InputTokenLimit))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// modelsManagedKey names the top-level models.json key that lists the provider IDs Settings
// wrote. pi-go ignores it. A provider that is not listed belongs to the user and is never
// removed here.
const modelsManagedKey = "agentLiteManaged"

// readModelsDoc reads models.json as a generic document, so that fields this app does not
// know survive a rewrite. A missing file is an empty document; one that does not parse is
// an error, and is left untouched.
func readModelsDoc(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(raw)) == "" {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(strings.NewReader(string(ai.StripJSONComments(raw))))
	dec.UseNumber() // keep the user's numbers exactly as written
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("models.json 无法解析，已保留原文件未改动：%w", err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil
}

// writeModelsDocAtomic replaces models.json through a temporary file in the same folder,
// readable by the user only, so a crash never leaves a half-written file.
func writeModelsDocAtomic(path string, doc map[string]any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".models-*.json.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func docObject(parent map[string]any, key string) map[string]any {
	if m, ok := parent[key].(map[string]any); ok {
		return m
	}
	return nil
}

func docString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

// mergeModelEntry returns the models.json entry for one model: the user's own entry, if
// there is one, with the fields Settings edits replaced, and what is known about the model
// ID filled in where the entry says nothing.
func mergeModelEntry(existing map[string]any, m CustomProviderModel) map[string]any {
	entry := map[string]any{}
	for k, v := range existing {
		entry[k] = v
	}
	id := strings.TrimSpace(m.ID)
	name := strings.TrimSpace(m.Name)
	known := ai.DescribeModel(id, name)

	entry["id"] = id
	if name != "" {
		entry["name"] = name
	}
	entry["reasoning"] = m.Reasoning
	contextWindow := m.ContextWindow
	if contextWindow <= 0 {
		contextWindow = known.ContextWindow
	}
	entry["contextWindow"] = contextWindow

	if _, ok := entry["input"]; !ok {
		entry["input"] = known.Input // ["text", "image"] for a vision model
	}
	if _, ok := entry["maxTokens"]; !ok && known.MaxTokens > 0 {
		entry["maxTokens"] = min(known.MaxTokens, contextWindow)
	}
	if _, ok := entry["cost"]; !ok {
		if c := known.Cost; c.Input != 0 || c.Output != 0 || c.CacheRead != 0 || c.CacheWrite != 0 || len(c.Tiers) > 0 {
			entry["cost"] = c
		}
	}
	return entry
}

// SyncCustomProviders writes the Custom API providers of Settings into
// <agentDir>/models.json in pi-go's schema, and tells live runtimes to reload.
//
// The file is merged, not replaced: providers the user wrote by hand stay, and so does any
// field of a synced provider or model that Settings does not edit. A provider is removed
// only if an earlier sync wrote it. Built-in provider IDs are refused.
func (b *PiGoProviderBridge) SyncCustomProviders(configs []CustomProviderConfig) error {
	b.modelsMu.Lock()
	defer b.modelsMu.Unlock()

	path := b.modelsPath()
	doc, err := readModelsDoc(path)
	if err != nil {
		return err
	}
	_, hadFile := doc["providers"]
	providers := docObject(doc, "providers")
	if providers == nil {
		providers = map[string]any{}
	}

	managedBefore := map[string]bool{}
	if list, ok := doc[modelsManagedKey].([]any); ok {
		for _, v := range list {
			if id, ok := v.(string); ok {
				managedBefore[id] = true
			}
		}
	}

	var reserved []string
	managedNow := map[string]bool{}
	for _, cfg := range configs {
		id := strings.TrimSpace(cfg.ID)
		if id == "" || !cfg.Enabled {
			continue
		}
		if ai.IsReservedProviderID(id) {
			reserved = append(reserved, id)
			continue
		}
		managedNow[id] = true

		entry := docObject(providers, id)
		if entry == nil {
			entry = map[string]any{}
		}
		api := strings.TrimSpace(cfg.Protocol)
		if api == "" {
			api = "openai-completions"
		}
		if name := strings.TrimSpace(cfg.DisplayName); name != "" {
			entry["name"] = name
		}
		entry["baseUrl"] = strings.TrimSpace(cfg.BaseURL)
		entry["api"] = api
		// Several keys, separated by commas or new lines, are stored comma-separated; pi-go
		// rotates between them and fails over when one is rejected or rate limited.
		if key := strings.Join(ai.SplitAPIKeys(cfg.APIKey), ","); key != "" {
			hadKey := docString(entry, "apiKey") != ""
			entry["apiKey"] = key
			if off, ok := entry["authHeader"].(bool); ok && !off && !hadKey {
				delete(entry, "authHeader") // set by an earlier sync, when there was no key
			}
		} else {
			delete(entry, "apiKey")
			entry["authHeader"] = false
		}

		existingModels := map[string]map[string]any{}
		if list, ok := entry["models"].([]any); ok {
			for _, v := range list {
				if m, ok := v.(map[string]any); ok {
					existingModels[docString(m, "id")] = m
				}
			}
		}
		models := make([]any, 0, len(cfg.Models))
		seen := map[string]bool{}
		for _, m := range cfg.Models {
			mid := strings.TrimSpace(m.ID)
			if mid == "" || seen[mid] {
				continue
			}
			seen[mid] = true
			models = append(models, mergeModelEntry(existingModels[mid], m))
		}
		entry["models"] = models
		providers[id] = entry
	}

	for id := range managedBefore {
		if !managedNow[id] {
			delete(providers, id)
		}
	}

	if hadFile || len(providers) > 0 {
		doc["providers"] = providers
		ids := make([]string, 0, len(managedNow))
		for id := range managedNow {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		if len(ids) > 0 {
			doc[modelsManagedKey] = ids
		} else {
			delete(doc, modelsManagedKey)
		}
		if err := writeModelsDocAtomic(path, doc); err != nil {
			return err
		}
	}
	if b.OnAuthMutated != nil {
		b.OnAuthMutated()
	}
	if len(reserved) > 0 {
		sort.Strings(reserved)
		return fmt.Errorf("%w: %s", ai.ErrReservedProvider, strings.Join(reserved, ", "))
	}
	return nil
}

// PinBuiltinProviderModel adds a model to a built-in provider in models.json, so that every
// runtime can resolve a model the provider's short built-in list does not have (one picked
// from the OpenRouter catalog, for example). The provider's endpoint and key are untouched.
func (b *PiGoProviderBridge) PinBuiltinProviderModel(providerID, modelID, name string) error {
	providerID, modelID = strings.TrimSpace(providerID), strings.TrimSpace(modelID)
	if providerID == "" || modelID == "" {
		return errors.New("provider and model are required")
	}
	b.modelsMu.Lock()
	defer b.modelsMu.Unlock()

	path := b.modelsPath()
	doc, err := readModelsDoc(path)
	if err != nil {
		return err
	}
	providers := docObject(doc, "providers")
	if providers == nil {
		providers = map[string]any{}
	}
	entry := docObject(providers, providerID)
	if entry == nil {
		entry = map[string]any{}
	}
	list, _ := entry["models"].([]any)
	for _, v := range list {
		if m, ok := v.(map[string]any); ok && docString(m, "id") == modelID {
			return nil
		}
	}
	entry["models"] = append(list, mergeModelEntry(nil, CustomProviderModel{
		ID: modelID, Name: name, Reasoning: modelReasons(modelID),
	}))
	providers[providerID] = entry
	doc["providers"] = providers
	if err := writeModelsDocAtomic(path, doc); err != nil {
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

// acpAccountConfigDir returns the config folder saved for accountID, as the user typed it.
func (b *PiGoProviderBridge) acpAccountConfigDir(accountID string) string {
	if b.ACPAccountConfigDir == nil {
		return ""
	}
	return strings.TrimSpace(b.ACPAccountConfigDir(accountID))
}

// acpAuthOptions addresses the Antigravity CLI at one account's profile.
func (b *PiGoProviderBridge) acpAuthOptions(configDir string) acp.AuthOptions {
	return acp.AuthOptions{
		BinaryPath: b.resolveACPBinary(),
		ProfileDir: expandHomeDir(strings.TrimSpace(configDir)),
	}
}

// errACPNotSignedIn reports a login command that ended without a Google sign-in.
var errACPNotSignedIn = errors.New("登录流程已结束，但未检测到有效的 Google 登录，请重试")

func (b *PiGoProviderBridge) AntigravitySignIn(accountID, configDir string) (AntigravityACPAccount, AuthChallenge, error) {
	_ = b.AntigravityCancelSignIn(accountID)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	b.mu.Lock()
	b.acpSeq++
	seq := b.acpSeq
	b.acpCancels[accountID] = acpCancelHandle{seq: seq, cancel: cancel}
	b.mu.Unlock()

	account := func(state string) AntigravityACPAccount {
		return AntigravityACPAccount{
			ID:        accountID,
			ConfigDir: configDir,
			State:     state,
			IsGlobal:  accountID == "global",
		}
	}

	type loginResult struct {
		acc AntigravityACPAccount
		err error
	}
	urlCh := make(chan string, 1)
	resCh := make(chan loginResult, 1)

	opts := b.acpAuthOptions(configDir)
	opts.OnAuthURL = func(u string) {
		select {
		case urlCh <- u:
		default:
		}
	}

	go func() {
		err := b.acpLogin(ctx, opts)
		cancelled := errors.Is(ctx.Err(), context.Canceled)

		// Remove the handle only if it is still this sign-in's: a restarted sign-in has
		// already put its own handle under the same account.
		b.mu.Lock()
		isCurrent := b.acpCancels[accountID].seq == seq
		if isCurrent {
			delete(b.acpCancels, accountID)
		}
		b.mu.Unlock()
		cancel()

		var res loginResult
		switch {
		case err != nil:
			res = loginResult{acc: account("failed"), err: err}
		default:
			// Exit status 0 alone does not prove a sign-in: the CLI also exits cleanly when
			// the browser window is closed.
			st := b.acpProbe(opts)
			if !st.SignedIn {
				res = loginResult{acc: account("signed-out"), err: errACPNotSignedIn}
			} else {
				acc := account("connected")
				acc.Email = st.AccountHint
				acc.Models, acc.ModelNames, acc.ModelEfforts = b.discoverAntigravityAccountModels(opts)
				if quota, summary, qerr := b.antigravityQuotaSnapshot(opts); qerr == nil {
					b.setACPQuotaSummary(accountID, summary)
					acc.Quota = quota
					acc.QuotaPct = lowestRemainingPct(quota)
				} else {
					b.setACPQuotaSummary(accountID, "")
				}
				res = loginResult{acc: acc}
			}
		}
		resCh <- res

		if !isCurrent || cancelled {
			return
		}
		if res.err == nil && b.OnAuthMutated != nil {
			b.OnAuthMutated()
		}
		if b.OnAntigravityStateChange != nil {
			b.OnAntigravityStateChange(res.acc, res.err)
		}
	}()

	waiting := func(authURL, message string) (AntigravityACPAccount, AuthChallenge, error) {
		return account("waiting"), AuthChallenge{
			State:     "waiting",
			AuthURL:   authURL,
			ExpiresAt: time.Now().Add(5 * time.Minute),
			Message:   message,
		}, nil
	}

	select {
	case u := <-urlCh:
		safeURL := safeProviderAuthURL(u)
		if safeURL != "" && b.OpenBrowser != nil {
			_ = b.OpenBrowser(safeURL)
		}
		return waiting(safeURL, "已在浏览器中打开 Google 授权页面，完成登录后将自动同步 Antigravity ACP 账号。")

	case res := <-resCh:
		if res.err != nil {
			return account("signed-out"), AuthChallenge{}, res.err
		}
		return res.acc, AuthChallenge{State: "done"}, nil

	case <-time.After(3 * time.Second):
		return waiting("", "已启动 `agy acp --login`，请在浏览器中完成 Google 账号授权。")
	}
}

func (b *PiGoProviderBridge) AntigravityCancelSignIn(accountID string) error {
	b.mu.Lock()
	h := b.acpCancels[accountID]
	delete(b.acpCancels, accountID)
	b.mu.Unlock()
	if h.cancel != nil {
		h.cancel()
	}
	return nil
}

// AntigravitySignOut signs accountID out of its own profile. A failed `agy logout` is
// reported, and the account stays connected, instead of showing a sign-out that did not
// happen.
func (b *PiGoProviderBridge) AntigravitySignOut(accountID string) (AntigravityACPAccount, error) {
	_ = b.AntigravityCancelSignIn(accountID)
	configDir := b.acpAccountConfigDir(accountID)
	acc := AntigravityACPAccount{
		ID:        accountID,
		ConfigDir: configDir,
		State:     "signed-out",
		IsGlobal:  accountID == "global",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := b.acpLogout(ctx, b.acpAuthOptions(configDir)); err != nil {
		acc.State = "connected"
		return acc, fmt.Errorf("退出 Antigravity 登录失败：%w", err)
	}
	if b.OnAuthMutated != nil {
		b.OnAuthMutated()
	}
	return acc, nil
}

// AntigravityRefresh re-reads accountID's sign-in from its own profile and, when signed
// in, its per-model-group 5-hour and weekly quota via `agy usage` (or ACP `/usage` for
// isolated profiles). An account without consumer percentage buckets stays connected with
// empty Quota so stale cached bars are cleared.
func (b *PiGoProviderBridge) AntigravityRefresh(accountID string) (AntigravityACPAccount, error) {
	configDir := b.acpAccountConfigDir(accountID)
	opts := b.acpAuthOptions(configDir)
	acc := AntigravityACPAccount{
		ID:        accountID,
		ConfigDir: configDir,
		State:     "signed-out",
		IsGlobal:  accountID == "global",
	}
	st := b.acpProbe(opts)
	if !st.BinaryFound {
		return AntigravityACPAccount{}, errors.New("未找到 Antigravity CLI (`agy`)，请先安装或配置路径")
	}
	if !st.SignedIn {
		b.setACPQuotaSummary(accountID, "")
		return acc, nil
	}
	acc.State = "connected"
	acc.Email = st.AccountHint
	acc.Models, acc.ModelNames, acc.ModelEfforts = b.discoverAntigravityAccountModels(opts)
	if quota, summary, err := b.antigravityQuotaSnapshot(opts); err == nil {
		b.setACPQuotaSummary(accountID, summary)
		acc.Quota = quota
		acc.QuotaPct = lowestRemainingPct(quota)
	} else {
		b.setACPQuotaSummary(accountID, "")
	}
	return acc, nil
}

func parseACPArgs(raw string) []string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return nil
	}
	return fields
}

// discoverAntigravityAccountModels runs a short-lived `agy acp` `session/new`
// discovery (plus per-model `thought_level` capability probing) for opts,
// falling back to pi-go's built-in Antigravity catalog when live discovery is
// unavailable (e.g. headless unit tests with fake `acpProbe` hooks).
func (b *PiGoProviderBridge) discoverAntigravityAccountModels(opts acp.AuthOptions) (ids []string, names map[string]string, efforts map[string][]string) {
	var models []ai.Model
	if b.acpDiscover != nil {
		var args []string
		if b.ACPArgs != nil {
			args = b.ACPArgs()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		discovered, err := b.acpDiscover(ctx, acp.DiscoverOptions{
			BinaryPath: opts.BinaryPath,
			Args:       args,
			ProfileDir: opts.ProfileDir,
			Env:        opts.Env,
			ExtraEnv:   opts.ExtraEnv,
		})
		cancel()
		if err == nil && len(discovered) > 0 {
			models = discovered
		}
	}
	if len(models) == 0 {
		models = acp.BuiltinModels()
	}
	return extractACPModelCatalogMeta(models)
}

func extractACPModelCatalogMeta(models []ai.Model) (ids []string, names map[string]string, efforts map[string][]string) {
	names = make(map[string]string, len(models))
	efforts = make(map[string][]string, len(models))
	seen := make(map[string]bool, len(models))
	for _, m := range models {
		rawID := strings.TrimSpace(m.ID)
		if rawID == "" || rawID == "default" {
			continue
		}
		qual := acp.ProviderID + "/" + rawID
		if seen[qual] {
			continue
		}
		seen[qual] = true
		ids = append(ids, qual)
		if nm := strings.TrimSpace(m.Name); nm != "" && nm != rawID {
			names[qual] = nm
		}
		efforts[qual] = uiThinkingLevelsForAIModel(m)
	}
	if len(names) == 0 {
		names = nil
	}
	if len(efforts) == 0 {
		efforts = nil
	}
	return ids, names, efforts
}

func (b *PiGoProviderBridge) setACPQuotaSummary(accountID, summary string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.acpQuotaSummaries == nil {
		b.acpQuotaSummaries = make(map[string]string)
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		delete(b.acpQuotaSummaries, accountID)
		return
	}
	b.acpQuotaSummaries[accountID] = summary
}

// AntigravityQuotaSummary returns any non-percentage plan/quota summary reported by
// `agy usage` (e.g. Google Workspace "Gemini Teams Quota" / "Workspace AI Credits").
func (b *PiGoProviderBridge) AntigravityQuotaSummary(accountID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.acpQuotaSummaries[accountID]
}

// AntigravityQuota runs `agy usage` (or ACP `/usage` for isolated profiles) for accountID.
func (b *PiGoProviderBridge) AntigravityQuota(accountID string) ([]ProviderQuotaBucket, error) {
	buckets, summary, err := b.antigravityQuotaSnapshot(b.acpAuthOptions(b.acpAccountConfigDir(accountID)))
	if err == nil {
		b.setACPQuotaSummary(accountID, summary)
	}
	return buckets, err
}

func acpBucketStorageLabel(qb acp.QuotaBucket) string {
	win := strings.TrimSpace(qb.Window)
	switch win {
	case acp.QuotaWindowFiveHour, "5h":
		win = quotaLabelFiveHour
	case acp.QuotaWindowWeekly:
		win = quotaLabelAgyWeekly
	case "":
		win = strings.TrimSpace(qb.Label)
	}
	grp := strings.TrimSpace(qb.Group)
	switch {
	case grp != "" && win != "":
		return grp + " · " + win
	case grp != "":
		return grp
	default:
		return win
	}
}

func (b *PiGoProviderBridge) antigravityQuota(opts acp.AuthOptions) ([]ProviderQuotaBucket, error) {
	buckets, _, err := b.antigravityQuotaSnapshot(opts)
	return buckets, err
}

func (b *PiGoProviderBridge) antigravityQuotaSnapshot(opts acp.AuthOptions) ([]ProviderQuotaBucket, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	snap, err := b.acpQuota(ctx, opts)
	if err != nil {
		return nil, "", err
	}
	src := snap.Buckets
	if len(src) == 0 {
		// Compatibility fallback for synthetic unit-test snapshots that only set FiveHour/Weekly.
		if snap.FiveHour != nil {
			fh := *snap.FiveHour
			if fh.Window == "" {
				fh.Window = acp.QuotaWindowFiveHour
			}
			src = append(src, fh)
		}
		if snap.Weekly != nil {
			wk := *snap.Weekly
			if wk.Window == "" {
				wk.Window = acp.QuotaWindowWeekly
			}
			src = append(src, wk)
		}
	}
	now := time.Now()
	var out []ProviderQuotaBucket
	for _, qb := range src {
		resetsAt := ""
		if qb.ResetsAt != nil && qb.ResetsAt.UTC().Year() > 1971 {
			if !qb.ResetsAt.After(now) {
				continue // skip already-expired bucket
			}
			resetsAt = qb.ResetsAt.UTC().Format(time.RFC3339)
		}
		lbl := acpBucketStorageLabel(qb)
		if lbl == "" {
			continue
		}
		out = append(out, quotaBucket(lbl, qb.UsedPercent, resetsAt))
	}
	return out, strings.TrimSpace(snap.Summary), nil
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
		"gpt-6.3-astra",
		"gpt-6.1-sol",
		"gpt-6-astra",
		"gpt-6-sol",
		"gpt-6-luna",
		"gpt-5.6-sol",
		"gpt-5.6-terra",
		"gpt-5.6-luna",
		"gpt-5.5",
		"gpt-5.4",
		"gpt-5.3-codex",
		"gpt-5.2-codex",
		"gpt-5.3-codex-spark",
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
	if len(out) > 32 {
		out = out[:32]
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

// modelCatalogMeta holds UI display and per-model thinking capability metadata
// synchronized from pi-go's built-in registries, Codex catalog, live Antigravity
// ACP session discovery, and user-configured Custom API providers.
type modelCatalogMeta struct {
	ProviderID  string
	DisplayName string
	Reasoning   bool
	Levels      []string
}

var (
	modelCatalogMu   sync.RWMutex
	modelCatalogInfo = map[string]modelCatalogMeta{}
)

var builtinStaticModelMeta = sync.OnceValue(func() map[string]modelCatalogMeta {
	reg := ai.NewRegistry()
	builtins.RegisterCore(reg)
	acp.Register(reg)
	builtins.RegisterExtended(reg)
	out := make(map[string]modelCatalogMeta, 64)
	for _, m := range reg.AllModels() {
		lvls := uiThinkingLevelsForAIModel(m)
		meta := modelCatalogMeta{
			ProviderID:  m.Provider,
			DisplayName: strings.TrimSpace(m.Name),
			Reasoning:   m.Reasoning,
			Levels:      lvls,
		}
		out[m.Provider+"/"+m.ID] = meta
		if m.Provider == ai.ProviderDeepSeek {
			out[m.ID] = meta
		}
	}
	return out
})

func uiThinkingLevelsForAIModel(m ai.Model) []string {
	if m.Provider == ai.ProviderDeepSeek {
		low := strings.ToLower(strings.TrimSpace(m.ID))
		if strings.Contains(low, "pro") || strings.Contains(low, "reasoner") {
			return []string{"off", "high", "max"}
		}
		return []string{"off", "low", "high", "max"}
	}
	if !m.Reasoning {
		return []string{"off"}
	}
	avail := ai.AvailableThinkingLevels(m)
	if len(avail) == 0 {
		return []string{"off"}
	}
	hasLow := slices.Contains(avail, ai.ThinkingLow)
	out := make([]string, 0, len(avail))
	for _, lvl := range avail {
		// Hide "minimal" in UI pills when it merely aliases "low" in ThinkingLevelMap
		// and "low" is already offered, preventing duplicate low-effort pills.
		if lvl == ai.ThinkingMinimal && hasLow {
			if mapped, ok := m.ThinkingLevelMap["minimal"].(string); !ok || mapped == "low" {
				continue
			}
		}
		out = append(out, string(lvl))
	}
	if len(out) == 0 {
		return []string{"off"}
	}
	return out
}

func lookupModelCatalogMeta(modelSpec string) (modelCatalogMeta, bool) {
	key := strings.TrimSpace(modelSpec)
	if key == "" {
		return modelCatalogMeta{}, false
	}
	modelCatalogMu.RLock()
	meta, ok := modelCatalogInfo[key]
	modelCatalogMu.RUnlock()
	if ok && len(meta.Levels) > 0 {
		return meta, true
	}
	if stMeta, ok := builtinStaticModelMeta()[key]; ok && len(stMeta.Levels) > 0 {
		return stMeta, true
	}
	return modelCatalogMeta{}, false
}

// catalogSupportedThinkingLevels returns the exact thinking effort levels
// supported by modelSpec across DeepSeek, OpenAI OAuth / Codex, Antigravity ACP,
// Claude Subscription, Gemini, Copilot, and Custom API providers.
func catalogSupportedThinkingLevels(modelSpec string) []string {
	if meta, ok := lookupModelCatalogMeta(modelSpec); ok && len(meta.Levels) > 0 {
		return append([]string(nil), meta.Levels...)
	}
	m := strings.ToLower(strings.TrimSpace(modelSpec))
	if strings.HasPrefix(m, acp.ProviderID+"/") {
		return []string{"low", "medium", "high"}
	}
	if strings.HasPrefix(m, openAIAuthModeCodex+"/") || strings.HasPrefix(m, openAIAuthModeChatGPT+"/") {
		return []string{"off", "low", "medium", "high", "xhigh"}
	}
	if strings.Contains(m, "pro") || strings.Contains(m, "reasoner") {
		return []string{"off", "high", "max"}
	}
	return []string{"off", "low", "high", "max"}
}

// catalogClampThinking normalizes a requested thinking level to one supported
// by modelSpec without silently flattening non-DeepSeek "medium" or "xhigh" tiers.
func catalogClampThinking(modelSpec, thinking string) string {
	levels := catalogSupportedThinkingLevels(modelSpec)
	if len(levels) == 0 {
		return "off"
	}
	lvl := strings.ToLower(strings.TrimSpace(thinking))
	if lvl != "" && slices.Contains(levels, lvl) {
		return lvl
	}
	switch lvl {
	case "minimal":
		if slices.Contains(levels, "low") {
			return "low"
		}
	case "max":
		for _, cand := range []string{"xhigh", "high"} {
			if slices.Contains(levels, cand) {
				return cand
			}
		}
	case "xhigh":
		for _, cand := range []string{"max", "high"} {
			if slices.Contains(levels, cand) {
				return cand
			}
		}
	case "medium":
		lowSpec := strings.ToLower(strings.TrimSpace(modelSpec))
		isDeepSeekPro := (!strings.Contains(lowSpec, "/") || strings.HasPrefix(lowSpec, "deepseek/")) &&
			(strings.Contains(lowSpec, "pro") || strings.Contains(lowSpec, "reasoner"))
		if isDeepSeekPro && slices.Contains(levels, "high") {
			return "high"
		}
		for _, cand := range []string{"low", "high"} {
			if slices.Contains(levels, cand) {
				return cand
			}
		}
	case "off":
		for _, cand := range []string{"low", "medium", "high"} {
			if slices.Contains(levels, cand) {
				return cand
			}
		}
		return levels[0]
	}

	lowSpec := strings.ToLower(strings.TrimSpace(modelSpec))
	isDeepSeekPro := (!strings.Contains(lowSpec, "/") || strings.HasPrefix(lowSpec, "deepseek/")) &&
		(strings.Contains(lowSpec, "pro") || strings.Contains(lowSpec, "reasoner"))
	if isDeepSeekPro && slices.Contains(levels, "high") {
		return "high"
	}
	for _, cand := range []string{"low", "medium", "high", "off"} {
		if slices.Contains(levels, cand) {
			return cand
		}
	}
	return levels[0]
}

// catalogModelDisplayMeta returns human-friendly provider group and display name
// for model switchers across Overview, Chat, Panel, Workbench, and Settings.
func catalogModelDisplayMeta(modelSpec string) (providerID, displayName string) {
	spec := strings.TrimSpace(modelSpec)
	prov := ai.ProviderDeepSeek
	shortID := spec
	if slash := strings.IndexByte(spec, '/'); slash > 0 {
		prov = spec[:slash]
		shortID = spec[slash+1:]
	}
	if meta, ok := lookupModelCatalogMeta(spec); ok && meta.DisplayName != "" {
		return prov, meta.DisplayName
	}
	return prov, shortID
}

// EffectiveActiveACPAccount returns the active connected Antigravity ACP account
// (matching st.AntigravityACP.ActiveAccountID when connected, else the first
// connected account).
func EffectiveActiveACPAccount(st Settings) (AntigravityACPAccount, bool) {
	want := strings.TrimSpace(st.AntigravityACP.ActiveAccountID)
	if want != "" {
		for _, acc := range st.AntigravityACP.Accounts {
			if acc.ID == want && acc.State == "connected" {
				return acc, true
			}
		}
	}
	for _, acc := range st.AntigravityACP.Accounts {
		if acc.State == "connected" {
			return acc, true
		}
	}
	return AntigravityACPAccount{}, false
}

// syncProviderModelsToGlobalCatalog updates package-level Models and per-model
// capability metadata so model switchers across Overview / Settings / Chat /
// Workbench expose the user's FULL unlocked OpenAI OAuth, Antigravity ACP, and
// enabled Custom API models with accurate per-model thinking effort levels.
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

	nextMeta := make(map[string]modelCatalogMeta, 64)
	for k, v := range builtinStaticModelMeta() {
		nextMeta[k] = v
	}
	// Overlay live local Codex CLI catalog ($CODEX_HOME/models_cache.json) when present.
	for _, cm := range piopenai.OpenAICodexModels() {
		qual := openAIAuthModeCodex + "/" + cm.ID
		nextMeta[qual] = modelCatalogMeta{
			ProviderID:  openAIAuthModeCodex,
			DisplayName: strings.TrimSpace(cm.Name),
			Reasoning:   cm.Reasoning,
			Levels:      uiThinkingLevelsForAIModel(cm),
		}
	}

	if effectiveOpenAIState(st).State == "connected" {
		for _, m := range st.OpenAIAuth.Models {
			add(m)
		}
	}

	// Anthropic, Google Gemini and OpenRouter: built-in models once a key is set.
	for _, spec := range builtinKeySpecs {
		if normalizeAPIKeys(spec.get(st)) == "" {
			continue
		}
		models := builtinProviderModelIDs(spec.providerID)
		for _, m := range models[:min(6, len(models))] {
			add(m)
		}
	}

	for _, cp := range st.CustomProviders {
		pid := strings.TrimSpace(cp.ID)
		if !cp.Enabled || pid == "" || ai.IsReservedProviderID(pid) {
			continue
		}
		for _, m := range cp.Models {
			mid := strings.TrimSpace(m.ID)
			if mid == "" {
				continue
			}
			qual := pid + "/" + mid
			add(qual)
			lvls := []string{"off"}
			if m.Reasoning {
				lvls = []string{"off", "low", "medium", "high"}
			}
			nextMeta[qual] = modelCatalogMeta{
				ProviderID:  pid,
				DisplayName: strings.TrimSpace(m.Name),
				Reasoning:   m.Reasoning,
				Levels:      lvls,
			}
		}
	}

	// Antigravity ACP: expose all models of the active connected account first,
	// then any extra models from secondary connected profiles, overlaying live
	// discovered names and thought_level tiers.
	recordACPAccount := func(acc AntigravityACPAccount) {
		for _, m := range acc.Models {
			m = strings.TrimSpace(m)
			if m == "" {
				continue
			}
			add(m)
			meta := nextMeta[m]
			meta.ProviderID = acp.ProviderID
			if nm := strings.TrimSpace(acc.ModelNames[m]); nm != "" {
				meta.DisplayName = nm
			}
			if eff, hasEff := acc.ModelEfforts[m]; hasEff && len(eff) > 0 {
				meta.Levels = append([]string(nil), eff...)
				meta.Reasoning = !(len(eff) == 1 && eff[0] == "off")
			} else if len(meta.Levels) == 0 {
				meta.Levels = []string{"low", "medium", "high"}
				meta.Reasoning = true
			}
			nextMeta[m] = meta
		}
	}
	if activeAcc, ok := EffectiveActiveACPAccount(st); ok {
		recordACPAccount(activeAcc)
	}
	for _, acc := range st.AntigravityACP.Accounts {
		if acc.State == "connected" {
			recordACPAccount(acc)
		}
	}

	if cur := strings.TrimSpace(st.Model); cur != "" && !seen[cur] {
		if strings.Contains(cur, "/") &&
			!strings.HasPrefix(cur, providerClaudeSub+"/") &&
			!strings.HasPrefix(cur, providerCopilot+"/") {
			add(cur)
		}
	}

	modelCatalogMu.Lock()
	modelCatalogInfo = nextMeta
	modelCatalogMu.Unlock()

	if !slices.Equal(Models, out) {
		Models = out
	}
}

// HasConfiguredModelAuth reports whether the user has at least one usable model
// provider configured (DeepSeek API key, OpenAI OAuth, Antigravity ACP Google
// sign-in, built-in provider API key, or enabled Custom API provider) so
// keyless OAuth / ACP users are never blocked on the DeepSeek API key
// onboarding screen.
func HasConfiguredModelAuth(st Settings, agentDir string) bool {
	if strings.TrimSpace(st.DeepSeekAPIKey) != "" || strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY")) != "" {
		return true
	}
	if effectiveOpenAIState(st).State == "connected" {
		return true
	}
	if _, ok := EffectiveActiveACPAccount(st); ok {
		return true
	}
	for _, spec := range builtinKeySpecs {
		if normalizeAPIKeys(spec.get(st)) != "" {
			return true
		}
	}
	for _, cp := range st.CustomProviders {
		if cp.Enabled && strings.TrimSpace(cp.ID) != "" && !ai.IsReservedProviderID(strings.TrimSpace(cp.ID)) && len(cp.Models) > 0 {
			return true
		}
	}
	if strings.TrimSpace(agentDir) != "" {
		if store, err := ai.LoadAuthStorage(filepath.Join(agentDir, "auth.json")); err == nil && store != nil {
			for _, pid := range []string{openAIAuthModeCodex, openAIAuthModeChatGPT} {
				if _, ok := usableOAuth(store, pid); ok {
					return true
				}
			}
		}
	}
	return false
}

// ResolveAuthenticatedDefaultModel returns st.Model when its provider is
// authenticated; otherwise, when DeepSeek has no API key, it selects the top
// model of the first authenticated OAuth / ACP / API-key / Custom provider.
func ResolveAuthenticatedDefaultModel(st Settings, agentDir string) string {
	cur := strings.TrimSpace(st.Model)
	if strings.HasPrefix(cur, providerClaudeSub+"/") || strings.HasPrefix(cur, providerCopilot+"/") {
		cur = ""
	}
	hasDS := strings.TrimSpace(st.DeepSeekAPIKey) != "" || strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY")) != ""
	if cur != "" {
		if strings.Contains(cur, "/") {
			return cur
		}
		if hasDS {
			return cur
		}
	}
	if effectiveOpenAIState(st).State == "connected" && len(st.OpenAIAuth.Models) > 0 {
		return st.OpenAIAuth.Models[0]
	}
	if strings.TrimSpace(agentDir) != "" {
		if store, err := ai.LoadAuthStorage(filepath.Join(agentDir, "auth.json")); err == nil && store != nil {
			for _, pid := range []string{openAIAuthModeCodex, openAIAuthModeChatGPT} {
				if _, ok := usableOAuth(store, pid); ok {
					if list := openAIModelsForProvider(pid); len(list) > 0 {
						return list[0]
					}
				}
			}
		}
	}
	if acc, ok := EffectiveActiveACPAccount(st); ok {
		if len(acc.Models) > 0 {
			return acc.Models[0]
		}
		if list := antigravityModelIDs(); len(list) > 0 {
			return list[0]
		}
	}
	for _, spec := range builtinKeySpecs {
		if normalizeAPIKeys(spec.get(st)) != "" {
			if list := builtinProviderModelIDs(spec.providerID); len(list) > 0 {
				return list[0]
			}
		}
	}
	for _, cp := range st.CustomProviders {
		pid := strings.TrimSpace(cp.ID)
		if cp.Enabled && pid != "" && !ai.IsReservedProviderID(pid) && len(cp.Models) > 0 {
			if mid := strings.TrimSpace(cp.Models[0].ID); mid != "" {
				return pid + "/" + mid
			}
		}
	}
	if cur != "" {
		return cur
	}
	return "deepseek-v4-flash"
}

// BuildInitialACPRuntimeConfig builds a pigo.ACPRuntimeConfig from Settings for
// the active Antigravity Google profile and CLI command/arguments.
func BuildInitialACPRuntimeConfig(
	st Settings,
	permHandler func(ctx context.Context, req acp.PermissionRequest) (string, error),
	onDiscovered func(models []ai.Model),
) pigo.ACPRuntimeConfig {
	var profileDir string
	var discovered []ai.Model
	if acc, ok := EffectiveActiveACPAccount(st); ok {
		profileDir = expandHomeDir(strings.TrimSpace(acc.ConfigDir))
		discovered = reconstructDiscoveredACPModels(acc)
	}
	return pigo.ACPRuntimeConfig{
		Command:            strings.TrimSpace(st.AntigravityACP.Command),
		Args:               parseACPArgs(st.AntigravityACP.Args),
		ProfileDir:         profileDir,
		Mode:               acp.DefaultMode,
		DiscoveredModels:   discovered,
		PermissionHandler:  permHandler,
		OnModelsDiscovered: onDiscovered,
	}
}

func reconstructDiscoveredACPModels(acc AntigravityACPAccount) []ai.Model {
	if len(acc.Models) == 0 {
		return nil
	}
	builtinByID := make(map[string]ai.Model)
	for _, bm := range acp.BuiltinModels() {
		builtinByID[bm.ID] = bm
	}
	out := make([]ai.Model, 0, len(acc.Models))
	for _, qual := range acc.Models {
		rawID := strings.TrimPrefix(strings.TrimSpace(qual), acp.ProviderID+"/")
		if rawID == "" {
			continue
		}
		m, ok := builtinByID[rawID]
		if !ok {
			ctxWin, maxTok := 1_048_576, 65_536
			if strings.HasPrefix(rawID, "claude-") {
				ctxWin, maxTok = 200_000, 64_000
			}
			m = ai.Model{
				ID:            rawID,
				Name:          rawID,
				API:           acp.DriverName,
				Provider:      acp.ProviderID,
				BaseURL:       acp.DefaultBaseURL,
				Reasoning:     true,
				Input:         []string{"text", "image"},
				ContextWindow: ctxWin,
				MaxTokens:     maxTok,
			}
		}
		if nm := strings.TrimSpace(acc.ModelNames[qual]); nm != "" {
			m.Name = nm
		}
		if eff, hasEff := acc.ModelEfforts[qual]; hasEff && len(eff) > 0 {
			if len(eff) == 1 && eff[0] == "off" {
				m.Reasoning = false
				m.ThinkingLevelMap = nil
			} else {
				m.Reasoning = true
				tMap := map[string]any{"off": nil}
				for _, lvl := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
					if slices.Contains(eff, lvl) {
						tMap[lvl] = lvl
					} else if lvl == "minimal" && slices.Contains(eff, "low") {
						tMap[lvl] = "low"
					} else {
						tMap[lvl] = nil
					}
				}
				m.ThinkingLevelMap = tMap
			}
		}
		out = append(out, m)
	}
	return out
}

// BuildSessionACPRuntimeConfig builds a session-aware pigo.ACPRuntimeConfig
// mapping the session's sandbox mode (`full` -> ACP `"auto"`, `ask`/`auto-safe`
// -> `"default"` gated by PermissionHandler).
func (s *Shell) BuildSessionACPRuntimeConfig(
	sessionID string,
	permHandler func(ctx context.Context, req acp.PermissionRequest) (string, error),
) pigo.ACPRuntimeConfig {
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	cfg := BuildInitialACPRuntimeConfig(st, permHandler, s.OnLiveACPModelsDiscovered)
	mode, _ := s.SessionSandboxPolicy(sessionID)
	if mode == sandbox.ModeFull {
		cfg.Mode = acp.ModeAuto
	} else {
		cfg.Mode = acp.DefaultMode
	}
	return cfg
}

type acpConfigurableBackend interface {
	SetACPConfig(cfg pigo.ACPRuntimeConfig)
}

// SyncBackendsACPConfig hot-pushes the current Antigravity ACP CLI binary/args,
// active Google profile directory, session permission mode, and discovered model
// catalog into every active in-process backend.
func (s *Shell) SyncBackendsACPConfig() {
	type target struct {
		sid string
		b   acpConfigurableBackend
	}
	var targets []target
	seen := map[any]bool{}
	if s.backend != nil {
		if cb, ok := s.backend.(acpConfigurableBackend); ok {
			seen[s.backend] = true
			targets = append(targets, target{sid: mainSessionID, b: cb})
		}
	}
	s.sessRT.mu.Lock()
	for sid, b := range s.sessRT.backends {
		if b == nil || seen[b] {
			continue
		}
		if cb, ok := b.(acpConfigurableBackend); ok {
			seen[b] = true
			targets = append(targets, target{sid: sid, b: cb})
		}
	}
	s.sessRT.mu.Unlock()

	for _, t := range targets {
		cfg := s.BuildSessionACPRuntimeConfig(t.sid, nil)
		t.b.SetACPConfig(cfg)
	}
}

// OnLiveACPModelsDiscovered folds models reported by a live `agy acp` session
// back into the active Antigravity account in Settings and the global switcher.
func (s *Shell) OnLiveACPModelsDiscovered(models []ai.Model) {
	if len(models) == 0 {
		return
	}
	ids, names, efforts := extractACPModelCatalogMeta(models)
	if len(ids) == 0 {
		return
	}
	s.onMain(func() {
		if s.settings == nil {
			return
		}
		st := s.settings.get()
		active, ok := EffectiveActiveACPAccount(st)
		if !ok {
			return
		}
		if slices.Equal(active.Models, ids) && mapsEqualStr(active.ModelNames, names) && mapsEqualSlice(active.ModelEfforts, efforts) {
			return
		}
		active.Models = ids
		active.ModelNames = names
		active.ModelEfforts = efforts
		s.mergeACPAccount(active)
	})
}

func mapsEqualStr(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func mapsEqualSlice(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.Equal(b[k], v) {
			return false
		}
	}
	return true
}

func hasDeepSeekAuth(st Settings) bool {
	return strings.TrimSpace(st.DeepSeekAPIKey) != "" || strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY")) != ""
}

func isUnqualifiedOrDeepSeekModel(model string) bool {
	cur := strings.TrimSpace(model)
	return cur == "" || !strings.Contains(cur, "/") || strings.HasPrefix(strings.ToLower(cur), "deepseek/")
}

// refreshSetupAuthState clears the first-run DeepSeek setup lock as soon as ANY
// OAuth, Antigravity ACP, built-in API key, or Custom provider is connected,
// switches away from an unauthenticated `deepseek-*` default model, and wakes
// the main backend if the app booted while no provider was configured.
func (s *Shell) refreshSetupAuthState() {
	if s.settings == nil {
		return
	}
	st := s.settings.get()
	if !HasConfiguredModelAuth(st, s.agentDir) {
		return
	}
	if !s.hasKey {
		s.markSetupDoneMain(true, false)
	}
	s.SyncBackendsACPConfig()
	s.reloadBackendsAuth()

	hasDS := hasDeepSeekAuth(st)
	cur := strings.TrimSpace(st.Model)
	if !hasDS && isUnqualifiedOrDeepSeekModel(cur) {
		nextModel := ResolveAuthenticatedDefaultModel(st, s.agentDir)
		if nextModel != "" && nextModel != cur {
			s.applyDefaultModelThinking(nextModel, st.Thinking)
		}
	}
	if !hasDS {
		if mainRec := s.mainSession(); mainRec != nil && strings.TrimSpace(mainRec.Model) != "" && isUnqualifiedOrDeepSeekModel(mainRec.Model) {
			mainRec.Model = ""
			s.saveSessions()
		}
	}
	s.ensureMainBackendOnline()
}

// ensureMainBackendOnline starts/restarts s.backend when it was left Offline at
// boot because no provider was configured yet, then syncs ACP/auth, model, and
// persisted Main Chat history.
func (s *Shell) ensureMainBackendOnline() {
	b := s.backend
	if b == nil || !s.piOK || b.Status() != agent.Offline {
		return
	}
	if !s.mainBackendWaking.CompareAndSwap(false, true) {
		return
	}
	wake := func() {
		defer s.mainBackendWaking.Store(false)
		if b.Status() != agent.Offline {
			return
		}
		if err := b.Restart(); err != nil {
			return
		}
		s.onMain(func() {
			s.SyncBackendsACPConfig()
			s.reloadBackendsAuth()
			effModel, effThink := s.EffectiveSessionModelThinking(mainSessionID)
			if effModel != "" {
				go func(m, t string) { _ = b.SetModel(m, t) }(effModel, effThink)
			}
			s.RestoreMainSession()
			s.invalidate()
		})
	}
	if s.panel == nil {
		wake()
	} else {
		go wake()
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
		}
		// No sign-in survives a restart: an account left "waiting" is signed out.
		waiting := false
		for _, acc := range st.AntigravityACP.Accounts {
			waiting = waiting || acc.State == "waiting"
		}
		if waiting {
			s.settings.update(func(x *Settings) {
				for i := range x.AntigravityACP.Accounts {
					if x.AntigravityACP.Accounts[i].State == "waiting" {
						x.AntigravityACP.Accounts[i].State = "signed-out"
					}
				}
			})
		}
		// The proxy first, so that everything after it already goes through it.
		s.initProviderExtras(b)
		st = s.settings.get()
		if len(st.CustomProviders) > 0 && strings.TrimSpace(s.agentDir) != "" {
			if err := b.SyncCustomProviders(st.CustomProviders); err != nil {
				p.draftError = err.Error()
			}
		}
		syncProviderModelsToGlobalCatalog(st)
		s.SyncBackendsACPConfig()
		s.refreshSetupAuthState()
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
		s.refreshSetupAuthState()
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
		s.mergeACPAccount(acc)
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

// syncCustomProvidersToBackend writes the Custom API providers of Settings to models.json
// and reloads live runtimes, off the main thread. The goroutine reads Settings itself, so
// whichever of two quick saves runs last writes the newest state.
func (s *Shell) syncCustomProvidersToBackend() {
	if s.settings == nil {
		return
	}
	syncProviderModelsToGlobalCatalog(s.settings.get())
	s.refreshSetupAuthState()
	syncer, ok := s.ensureProviderBridge().(customProviderSyncBridge)
	if !ok {
		return
	}
	go func() {
		if err := syncer.SyncCustomProviders(s.settings.get().CustomProviders); err != nil {
			s.onMain(func() { providerUI(s).draftError = err.Error() })
		}
	}()
}
