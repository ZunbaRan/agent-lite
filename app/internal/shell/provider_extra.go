package shell

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/anthropic"
	"pi-go/pkg/ai/claudesub"
	"pi-go/pkg/ai/copilot"
	"pi-go/pkg/ai/google"
	"pi-go/pkg/ai/oauth"
	"pi-go/pkg/ai/openrouter"

	"agentlite/internal/theme"
)

// Wave 2A providers: Claude Subscription, GitHub Copilot, the first-party API keys
// (Anthropic, Google Gemini, OpenRouter), the network proxy, and the quota bars.
//
// The bridge half talks to pi-go and never touches Shell state. The Shell half runs every
// bridge call off the main thread (providerAsync) and applies the result on it.

const (
	providerClaudeSub  = oauth.ClaudeSubscriptionProviderID // "claude-subscription"
	providerCopilot    = copilot.ProviderID                 // "github-copilot"
	providerAnthropic  = ai.ProviderAnthropic
	providerGoogle     = ai.ProviderGoogle
	providerOpenRouter = ai.ProviderOpenRouter
)

// Optional bridge extensions. PiGoProviderBridge implements all of them; a bridge that
// lacks one simply hides the matching controls.
type claudeSubscriptionBridge interface {
	ClaudeSignIn() (ProviderOAuthState, AuthChallenge, error)
	ClaudeSubmitCode(rawInput string) error
	ClaudeCancelSignIn() error
	ClaudeSignOut() (ProviderOAuthState, error)
	// ClaudeRefresh returns the account's profile, models and quota. A non-nil error with
	// a connected state means part of it could not be read.
	ClaudeRefresh() (ProviderOAuthState, error)
}

type copilotBridge interface {
	CopilotSignIn() (ProviderOAuthState, AuthChallenge, error)
	CopilotCancelSignIn() error
	CopilotSignOut() (ProviderOAuthState, error)
	CopilotRefreshModels() ([]string, error)
}

type providerAPIKeyBridge interface {
	SetProviderAPIKey(providerID, key string) error
	OpenRouterCatalog(apiKey string) ([]string, error)
	PinBuiltinProviderModel(providerID, modelID, name string) error
}

type oauthHydrationBridge interface {
	HydrateOAuthState(providerID string, current ProviderOAuthState) (ProviderOAuthState, bool)
}

// ==================== QUOTA ====================

// Quota window labels as stored. The view translates them.
const (
	quotaLabelFiveHour  = "5h"
	quotaLabelWeekly    = "7d"     // Claude Subscription's 7-day rolling limit
	quotaLabelAgyWeekly = "weekly" // Antigravity ACP's weekly rolling limit (never "7d")
	quotaLabelOpus      = "7d-opus"
	quotaLabelSonnet    = "7d-sonnet"

	acpQuotaAutoRefreshTTL = 2 * time.Minute
)

// quotaBucket builds a bucket from a used percentage, so that used and remaining always
// sum to 100.
func quotaBucket(label string, usedPct float64, resetsAt string) ProviderQuotaBucket {
	used := int(math.Round(usedPct))
	used = max(0, min(100, used))
	return ProviderQuotaBucket{
		Label:        label,
		UsedPct:      used,
		RemainingPct: 100 - used,
		ResetsAt:     strings.TrimSpace(resetsAt),
	}
}

// lowestRemainingPct is the remaining share of the most constrained window, or 0 when
// there is none.
func lowestRemainingPct(buckets []ProviderQuotaBucket) int {
	if len(buckets) == 0 {
		return 0
	}
	lowest := 100
	for _, b := range buckets {
		lowest = min(lowest, b.RemainingPct)
	}
	return lowest
}

// quotaLevel grades a used percentage: "ok" below 70, "warn" from 70, "danger" from 90.
func quotaLevel(usedPct int) string {
	switch {
	case usedPct >= 90:
		return "danger"
	case usedPct >= 70:
		return "warn"
	default:
		return "ok"
	}
}

// quotaTone is the bar color of a used percentage: emerald, amber, or red.
func quotaTone(usedPct int) style.Color {
	switch quotaLevel(usedPct) {
	case "danger":
		return theme.ErrFg
	case "warn":
		return theme.WaitFg
	default:
		return theme.OkFg
	}
}

// quotaBucketLabel localizes a stored quota bucket label, supporting both per-model-group
// Antigravity labels ("Gemini Models · 5h", "Claude and GPT models · weekly") and
// standalone Claude window labels ("5h", "7d", "7d-opus", "7d-sonnet").
func (s *Shell) quotaBucketLabel(label string) string {
	trimmed := strings.TrimSpace(label)
	switch trimmed {
	case quotaLabelFiveHour, "fiveHour":
		return s.tr("5 小时", "5-hour")
	case quotaLabelAgyWeekly:
		return s.tr("每周", "weekly")
	case quotaLabelWeekly:
		return s.tr("7 天", "7-day")
	case quotaLabelOpus:
		return s.tr("7 天 · Opus", "7-day · Opus")
	case quotaLabelSonnet:
		return s.tr("7 天 · Sonnet", "7-day · Sonnet")
	}
	if grp, win, ok := strings.Cut(trimmed, " · "); ok && grp != "" && grp != "7d" {
		wTrim := strings.TrimSpace(win)
		switch {
		case wTrim == quotaLabelFiveHour || wTrim == "fiveHour" || strings.EqualFold(wTrim, "Five Hour Limit Remaining"):
			return grp + " · " + s.tr("5 小时", "5h")
		case strings.EqualFold(wTrim, quotaLabelAgyWeekly) || strings.EqualFold(wTrim, "Weekly Limit Remaining"):
			return grp + " · " + s.tr("每周", "weekly")
		}
	}
	return trimmed
}

func (s *Shell) quotaWindowLabel(label string) string {
	return s.quotaBucketLabel(label)
}

func parseProviderQuotaReset(resetsAt string) (time.Time, bool) {
	s := strings.TrimSpace(resetsAt)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// filterValidQuotaBuckets drops stale cached buckets whose reset timestamp is <= now
// (or an invalid <= 1971 epoch placeholder). Buckets without a reset timestamp stay valid.
func filterValidQuotaBuckets(buckets []ProviderQuotaBucket, now time.Time) []ProviderQuotaBucket {
	if len(buckets) == 0 {
		return nil
	}
	out := make([]ProviderQuotaBucket, 0, len(buckets))
	for _, b := range buckets {
		if strings.TrimSpace(b.ResetsAt) != "" {
			if t, ok := parseProviderQuotaReset(b.ResetsAt); ok {
				if t.UTC().Year() <= 1971 || !t.After(now) {
					continue
				}
			}
		}
		out = append(out, b)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// quotaResetLabel says when a window resets, relative to now. It is empty when the time
// is unknown or already past.
func (s *Shell) quotaResetLabel(resetsAt string, now time.Time) string {
	t, ok := parseProviderQuotaReset(resetsAt)
	if !ok || t.UTC().Year() <= 1971 {
		return ""
	}
	d := t.Sub(now)
	if d <= 0 {
		return ""
	}
	mins := int(d.Round(time.Minute) / time.Minute)
	switch {
	case mins >= 48*60:
		return fmt.Sprintf(s.tr("%d 天后重置", "resets in %dd"), mins/(24*60))
	case mins >= 60:
		return fmt.Sprintf(s.tr("%d 小时 %d 分后重置", "resets in %dh %dm"), mins/60, mins%60)
	default:
		return fmt.Sprintf(s.tr("%d 分钟后重置", "resets in %dm"), max(1, mins))
	}
}

// renderQuotaBars draws one 2-line Alma-style fill-to-remaining bar per live bucket:
// top row has `Group · Window` unclipped on the left and `剩余 88% · 2 小时 21 分后重置`
// on the right; bottom row is a full-width 6px progress bar. Expired buckets are skipped.
func (s *Shell) renderQuotaBars(key string, buckets []ProviderQuotaBucket) {
	now := time.Now()
	valid := filterValidQuotaBuckets(buckets, now)
	if len(valid) == 0 {
		return
	}
	ui.Column().Key(key).Style(style.Gap(8), style.Width(style.Fill)).Children(func() {
		for _, b := range valid {
			used := max(0, min(100, b.UsedPct))
			remaining := 100 - used
			tone := quotaTone(used)
			rightColor := theme.Ink2
			if used >= 70 {
				rightColor = tone
			}
			rightText := fmt.Sprintf(s.tr("剩余 %d%%", "%d%% left"), remaining)
			if reset := s.quotaResetLabel(b.ResetsAt, now); reset != "" {
				rightText += " · " + reset
			}
			ui.Column().Style(style.Gap(4), style.Width(style.Fill)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Width(style.Fill)).Children(func() {
					ui.Text(s.quotaBucketLabel(b.Label)).Style(
						style.Grow(1), style.MinWidth(0), style.FontSize(11.5), style.FontWeight(500),
						style.TextColor(theme.Ink2), style.SingleLine(true),
					)
					ui.Text(rightText).Style(
						style.NoShrink(true), style.FontSize(11), style.FontWeight(600), style.FontFeatures("tnum"),
						style.TextColor(rightColor), style.SingleLine(true),
					)
				})
				ui.Box().Style(
					style.Width(style.Fill), style.Height(6), style.Radius(999),
					style.Background(theme.SurfaceContainer), style.Overflow(style.Clip),
				).Children(func() {
					if remaining > 0 {
						ui.Box().Style(
							style.Width(style.Percent(float32(remaining))), style.Height(style.Fill),
							style.Radius(999), style.Background(tone),
						)
					}
				})
			})
		}
	})
}

// ==================== BRIDGE: SHARED ====================

// HydrateOAuthState reconciles a persisted Claude Subscription or GitHub Copilot state with
// auth.json, without any network call.
func (b *PiGoProviderBridge) HydrateOAuthState(providerID string, current ProviderOAuthState) (ProviderOAuthState, bool) {
	if strings.TrimSpace(b.agentDir) == "" {
		return reconcileOAuthState(current, false, false)
	}
	store, err := ai.LoadAuthStorage(b.authPath())
	readable := err == nil && store != nil
	_, present := usableOAuth(store, providerID)
	next, changed := reconcileOAuthState(current, readable, readable && present)
	if changed && next.State == "connected" && len(next.Models) == 0 {
		next.PlanUsage = true
		switch providerID {
		case providerClaudeSub:
			next.Models = claudeSubscriptionModelIDs()
		case providerCopilot:
			next.Models = copilotDefaultModelIDs()
		}
	}
	return next, changed
}

// oauthAccessToken returns a valid access token for providerID, renewing an expired one.
func (b *PiGoProviderBridge) oauthAccessToken(ctx context.Context, providerID string, refresher ai.OAuthRefresher) (string, error) {
	store, err := ai.LoadAuthStorage(b.authPath())
	if err != nil {
		return "", err
	}
	cred, ok := store.ReadType(providerID, ai.CredentialOAuth)
	if !ok {
		return "", errors.New("未找到已保存的登录凭证，请重新登录")
	}
	expired := cred.Expires > 0 && ai.NowMillis() >= cred.Expires
	if !expired {
		return cred.Access, nil
	}
	if refresher != nil {
		store.SetRefresher(providerID, refresher)
	}
	token, _, err := store.ResolveOrRefreshKey(ctx, providerID, nil)
	if err != nil {
		return "", fmt.Errorf("刷新登录令牌失败：%w", err)
	}
	if token == "" {
		return "", errors.New("登录已过期，请重新登录")
	}
	if b.OnAuthMutated != nil {
		b.OnAuthMutated()
	}
	return token, nil
}

func qualifiedModelIDs(providerID string, models []ai.Model) []string {
	out := make([]string, 0, len(models))
	seen := map[string]bool{}
	for _, m := range models {
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out = append(out, providerID+"/"+m.ID)
	}
	return out
}

// ==================== BRIDGE: CLAUDE SUBSCRIPTION ====================

func claudeSubscriptionModelIDs() []string {
	return qualifiedModelIDs(providerClaudeSub, anthropic.ClaudeSubscriptionProvider().Models)
}

func (b *PiGoProviderBridge) claudeOpts() oauth.ClaudeSubscriptionOptions {
	opts := b.ClaudeOpts
	if opts.HTTPClient == nil {
		opts.HTTPClient = b.httpClient()
	}
	return opts
}

// ClaudeSignIn starts the Claude Pro/Max PKCE sign-in: it opens the authorization page and
// waits for the code#state the page shows, which the user pastes into ClaudeSubmitCode.
func (b *PiGoProviderBridge) ClaudeSignIn() (ProviderOAuthState, AuthChallenge, error) {
	_ = b.ClaudeCancelSignIn()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	manualCh := make(chan string, 1)

	b.mu.Lock()
	b.claudeSeq++
	seq := b.claudeSeq
	b.claudeCancel = cancel
	b.claudeManualCh = manualCh
	b.claudeExpectedState = ""
	b.mu.Unlock()

	type authURLNotice struct{ url, instructions string }
	authURLCh := make(chan authURLNotice, 1)
	earlyErrCh := make(chan error, 1)
	signedOut := ProviderOAuthState{State: "signed-out"}

	interaction := oauth.Interaction{
		OnAuthURL: func(rawURL, instructions string) {
			if u, err := url.Parse(rawURL); err == nil {
				b.mu.Lock()
				if b.claudeSeq == seq {
					b.claudeExpectedState = u.Query().Get("state")
				}
				b.mu.Unlock()
			}
			select {
			case authURLCh <- authURLNotice{url: rawURL, instructions: instructions}:
			default:
			}
		},
		OnProgress: func(msg string) {
			if b.OnClaudeProgress != nil {
				b.OnClaudeProgress(msg)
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
		cred, err := oauth.LoginClaudeSubscription(ctx, interaction, b.claudeOpts())
		cancelled := errors.Is(ctx.Err(), context.Canceled)

		b.mu.Lock()
		isCurrent := b.claudeSeq == seq
		if isCurrent {
			b.claudeCancel = nil
			b.claudeManualCh = nil
			b.claudeExpectedState = ""
		}
		b.mu.Unlock()

		notify := func(state ProviderOAuthState, err error) {
			if b.OnClaudeStateChange != nil {
				b.OnClaudeStateChange(state, err)
			}
		}
		if err != nil {
			select {
			case earlyErrCh <- err:
			default:
			}
			if isCurrent && !cancelled {
				notify(signedOut, err)
			}
			return
		}
		// Cancelled or replaced while the code was being exchanged: store nothing.
		if !isCurrent {
			return
		}
		store, err := ai.LoadAuthStorage(b.authPath())
		if err != nil {
			notify(signedOut, fmt.Errorf("failed to open auth storage: %w", err))
			return
		}
		if err := store.Set(providerClaudeSub, cred); err != nil {
			notify(signedOut, fmt.Errorf("failed to persist Claude subscription credential: %w", err))
			return
		}
		if b.OnAuthMutated != nil {
			b.OnAuthMutated()
		}
		// The sign-in stands even if the profile or quota cannot be read right now.
		state, _ := b.claudeAccountState(cred.Access)
		notify(state, nil)
	}()

	select {
	case notice := <-authURLCh:
		safeURL := safeProviderAuthURL(notice.url)
		if safeURL == "" {
			_ = b.ClaudeCancelSignIn()
			return signedOut, AuthChallenge{}, errors.New("pi-go generated an invalid Claude authorization URL")
		}
		if b.OpenBrowser != nil {
			_ = b.OpenBrowser(safeURL)
		}
		return ProviderOAuthState{State: "signing-in", PlanUsage: true}, AuthChallenge{
			State:     "waiting",
			AuthURL:   safeURL,
			ExpiresAt: time.Now().Add(10 * time.Minute),
			Message:   "请在浏览器中完成 Claude 授权，然后把页面显示的授权码（code#state）粘贴到下方。",
		}, nil

	case err := <-earlyErrCh:
		return signedOut, AuthChallenge{}, err

	case <-time.After(5 * time.Second):
		_ = b.ClaudeCancelSignIn()
		return signedOut, AuthChallenge{}, errors.New("timed out starting the Claude sign-in")
	}
}

// ClaudeSubmitCode hands the pasted code#state (or redirect URL) to the sign-in in
// progress. It is checked here first, so that a typo does not end the sign-in.
func (b *PiGoProviderBridge) ClaudeSubmitCode(rawInput string) error {
	trimmed := strings.TrimSpace(rawInput)
	if trimmed == "" {
		return errors.New("请粘贴 Claude 页面显示的授权码（code#state）")
	}
	b.mu.Lock()
	ch := b.claudeManualCh
	expectedState := b.claudeExpectedState
	b.mu.Unlock()
	if ch == nil {
		return errors.New("当前没有进行中的 Claude 授权会话，请先点击「使用 Claude 登录」")
	}
	if _, _, err := claudesub.ParseManualCode(trimmed, expectedState); err != nil {
		return fmt.Errorf("授权码无效：%w", err)
	}
	select {
	case ch <- trimmed:
		return nil
	default:
		return errors.New("授权码已提交，正在交换令牌…")
	}
}

func (b *PiGoProviderBridge) ClaudeCancelSignIn() error {
	b.mu.Lock()
	cancel := b.claudeCancel
	b.claudeCancel = nil
	b.claudeManualCh = nil
	b.claudeExpectedState = ""
	b.claudeSeq++
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (b *PiGoProviderBridge) ClaudeSignOut() (ProviderOAuthState, error) {
	_ = b.ClaudeCancelSignIn()
	return b.removeOAuth(providerClaudeSub)
}

// removeOAuth signs providerID out of OAuth and keeps any API key stored beside it.
func (b *PiGoProviderBridge) removeOAuth(providerID string) (ProviderOAuthState, error) {
	signedOut := ProviderOAuthState{State: "signed-out"}
	store, err := ai.LoadAuthStorage(b.authPath())
	if err != nil {
		return signedOut, err
	}
	if err := store.RemoveOAuth(providerID); err != nil {
		return signedOut, err
	}
	if b.OnAuthMutated != nil {
		b.OnAuthMutated()
	}
	return signedOut, nil
}

// ClaudeRefresh re-reads the signed-in account's profile and its 5-hour and 7-day quota.
func (b *PiGoProviderBridge) ClaudeRefresh() (ProviderOAuthState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var refresher ai.OAuthRefresher
	if b.ClaudeOpts.TokenURL != "" { // an endpoint override, as in tests
		opts := b.claudeOpts()
		refresher = func(ctx context.Context, c ai.Credential) (ai.Credential, error) {
			return oauth.RefreshClaudeSubscriptionToken(ctx, c, opts)
		}
	}
	token, err := b.oauthAccessToken(ctx, providerClaudeSub, refresher)
	if err != nil {
		return ProviderOAuthState{}, err
	}
	return b.claudeAccountState(token)
}

// claudeAccountState builds the connected state from the profile and usage endpoints.
// Either may fail on its own; the error then names what is missing and the state still
// holds the rest.
func (b *PiGoProviderBridge) claudeAccountState(accessToken string) (ProviderOAuthState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	opts := b.claudeOpts()
	state := ProviderOAuthState{
		State:         "connected",
		PlanUsage:     true,
		Models:        claudeSubscriptionModelIDs(),
		LastCheckedAt: time.Now().Format("15:04:05"),
	}
	var problems []error
	if prof, err := claudesub.FetchProfile(ctx, opts.HTTPClient, opts.ProfileURL, accessToken); err != nil {
		problems = append(problems, fmt.Errorf("读取 Claude 账号信息失败：%w", err))
	} else if prof != nil {
		state.AccountName = prof.Name
		state.AccountEmail = prof.Email
	}
	if snap, err := claudesub.FetchQuota(ctx, opts.HTTPClient, opts.UsageURL, accessToken); err != nil {
		problems = append(problems, fmt.Errorf("读取 Claude 额度失败：%w", err))
	} else {
		state.Quota = claudeQuotaBuckets(snap)
	}
	return state, errors.Join(problems...)
}

func claudeQuotaBuckets(snap *claudesub.QuotaSnapshot) []ProviderQuotaBucket {
	if snap == nil {
		return nil
	}
	var out []ProviderQuotaBucket
	for _, w := range []struct {
		label  string
		window *claudesub.QuotaWindow
	}{
		{quotaLabelFiveHour, snap.FiveHour},
		{quotaLabelWeekly, snap.SevenDay},
		{quotaLabelOpus, snap.SevenDayOpus},
		{quotaLabelSonnet, snap.SevenDaySonnet},
	} {
		if w.window != nil {
			out = append(out, quotaBucket(w.label, float64(w.window.Utilization), w.window.ResetsAt))
		}
	}
	return out
}

// ==================== BRIDGE: GITHUB COPILOT ====================

func copilotDefaultModelIDs() []string {
	return qualifiedModelIDs(providerCopilot, copilot.Provider().Models)
}

// copilotOptsOverridden reports whether a test pointed the device flow at its own server.
func (b *PiGoProviderBridge) copilotOptsOverridden() bool {
	o := b.CopilotOpts
	return o.DeviceCodeURL != "" || o.AccessTokenURL != "" || o.CopilotTokenURL != "" || o.HTTPClient != nil
}

// CopilotSignIn starts GitHub's device flow. It returns once GitHub has issued the user
// code, which the user types at the verification page; the sign-in then completes in the
// background and is reported through OnCopilotStateChange.
func (b *PiGoProviderBridge) CopilotSignIn() (ProviderOAuthState, AuthChallenge, error) {
	_ = b.CopilotCancelSignIn()

	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Minute)
	b.mu.Lock()
	b.copilotSeq++
	seq := b.copilotSeq
	b.copilotCancel = cancel
	b.mu.Unlock()

	codeCh := make(chan oauth.DeviceCodePrompt, 1)
	earlyErrCh := make(chan error, 1)
	signedOut := ProviderOAuthState{State: "signed-out"}

	interaction := oauth.Interaction{
		OnDeviceCode: func(prompt oauth.DeviceCodePrompt) {
			select {
			case codeCh <- prompt:
			default:
			}
		},
		OnProgress: func(msg string) {
			if b.OnCopilotProgress != nil {
				b.OnCopilotProgress(msg)
			}
		},
	}

	go func() {
		defer cancel()
		var cred ai.Credential
		var err error
		if b.copilotOptsOverridden() {
			cred, err = oauth.LoginGitHubCopilotDevice(ctx, interaction, b.CopilotOpts)
		} else {
			cred, err = copilot.LoginGitHubCopilotDevice(ctx, interaction)
		}
		cancelled := errors.Is(ctx.Err(), context.Canceled)

		b.mu.Lock()
		isCurrent := b.copilotSeq == seq
		if isCurrent {
			b.copilotCancel = nil
		}
		b.mu.Unlock()

		notify := func(state ProviderOAuthState, err error) {
			if b.OnCopilotStateChange != nil {
				b.OnCopilotStateChange(state, err)
			}
		}
		if err != nil {
			select {
			case earlyErrCh <- err:
			default:
			}
			if isCurrent && !cancelled {
				notify(signedOut, err)
			}
			return
		}
		if !isCurrent {
			return
		}
		store, err := ai.LoadAuthStorage(b.authPath())
		if err != nil {
			notify(signedOut, fmt.Errorf("failed to open auth storage: %w", err))
			return
		}
		if err := store.Set(providerCopilot, cred); err != nil {
			notify(signedOut, fmt.Errorf("failed to persist GitHub Copilot credential: %w", err))
			return
		}
		if b.OnAuthMutated != nil {
			b.OnAuthMutated()
		}
		state := ProviderOAuthState{
			State:         "connected",
			AccountName:   "GitHub Copilot",
			PlanUsage:     true,
			LastCheckedAt: time.Now().Format("15:04:05"),
		}
		// The account's own model list; the stock list stands in if GitHub is unreachable.
		if models, mErr := b.copilotModels(cred.Access); mErr == nil && len(models) > 0 {
			state.Models = models
		} else {
			state.Models = copilotDefaultModelIDs()
		}
		notify(state, nil)
	}()

	select {
	case prompt := <-codeCh:
		safeURL := safeProviderAuthURL(prompt.VerificationURI)
		if safeURL == "" {
			_ = b.CopilotCancelSignIn()
			return signedOut, AuthChallenge{}, errors.New("GitHub returned an unsafe verification URL")
		}
		if b.OpenBrowser != nil {
			_ = b.OpenBrowser(safeURL)
		}
		expires := time.Duration(prompt.ExpiresInSeconds) * time.Second
		if expires <= 0 {
			expires = 15 * time.Minute
		}
		return ProviderOAuthState{State: "signing-in", PlanUsage: true}, AuthChallenge{
			State:      "waiting",
			AuthURL:    safeURL,
			DeviceCode: strings.TrimSpace(prompt.UserCode),
			ExpiresAt:  time.Now().Add(expires),
			Message:    "在浏览器打开 GitHub 设备验证页面，输入下方验证码并授权，登录将自动完成。",
		}, nil

	case err := <-earlyErrCh:
		return signedOut, AuthChallenge{}, err

	case <-time.After(20 * time.Second):
		_ = b.CopilotCancelSignIn()
		return signedOut, AuthChallenge{}, errors.New("timed out requesting a GitHub device code")
	}
}

func (b *PiGoProviderBridge) CopilotCancelSignIn() error {
	b.mu.Lock()
	cancel := b.copilotCancel
	b.copilotCancel = nil
	b.copilotSeq++
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (b *PiGoProviderBridge) CopilotSignOut() (ProviderOAuthState, error) {
	_ = b.CopilotCancelSignIn()
	return b.removeOAuth(providerCopilot)
}

// copilotModels lists the chat models the account behind copilotToken may use.
func (b *PiGoProviderBridge) copilotModels(copilotToken string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	models, err := copilot.FetchModels(ctx, b.httpClient(), b.CopilotAPIBaseURL, copilotToken)
	if err != nil {
		return nil, err
	}
	return qualifiedModelIDs(providerCopilot, models), nil
}

// CopilotRefreshModels renews the Copilot token if needed and re-reads the account's models.
func (b *PiGoProviderBridge) CopilotRefreshModels() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var refresher ai.OAuthRefresher
	if b.copilotOptsOverridden() {
		opts := b.CopilotOpts
		refresher = func(ctx context.Context, c ai.Credential) (ai.Credential, error) {
			return oauth.RefreshGitHubCopilotToken(ctx, c, opts)
		}
	}
	token, err := b.oauthAccessToken(ctx, providerCopilot, refresher)
	if err != nil {
		return nil, err
	}
	models, err := b.copilotModels(token)
	if err != nil {
		return nil, fmt.Errorf("同步 GitHub Copilot 模型失败：%w", err)
	}
	if len(models) == 0 {
		return nil, errors.New("GitHub Copilot 未返回该账号可用的模型")
	}
	return models, nil
}

// ==================== BRIDGE: FIRST-PARTY API KEYS ====================

// normalizeAPIKeys turns a key field holding several keys, separated by commas or new
// lines, into pi-go's comma-separated form, dropping blanks and repeats.
func normalizeAPIKeys(raw string) string {
	return strings.Join(ai.SplitAPIKeys(raw), ",")
}

// SetProviderAPIKey stores, or with an empty key removes, a built-in provider's API key in
// auth.json, where every runtime reads it. An OAuth sign-in of the same provider is kept.
func (b *PiGoProviderBridge) SetProviderAPIKey(providerID, key string) error {
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		return errors.New("provider is required")
	}
	store, err := ai.LoadAuthStorage(b.authPath())
	if err != nil {
		return err
	}
	key = normalizeAPIKeys(key)
	stored, has := store.ReadType(providerID, ai.CredentialAPIKey)
	switch {
	case key == "" && !has:
		return nil
	case key == "":
		err = store.RemoveAPIKey(providerID)
	case has && stored.Key == key:
		return nil
	default:
		err = store.Set(providerID, ai.Credential{Type: ai.CredentialAPIKey, Key: key})
	}
	if err != nil {
		return err
	}
	if b.OnAuthMutated != nil {
		b.OnAuthMutated()
	}
	return nil
}

// OpenRouterCatalog lists OpenRouter's live model catalog. The key is optional.
func (b *PiGoProviderBridge) OpenRouterCatalog(apiKey string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	models, err := openrouter.FetchCatalog(ctx, b.httpClient(), b.OpenRouterBaseURL, ai.PrimaryAPIKey(normalizeAPIKeys(apiKey)))
	if err != nil {
		return nil, fmt.Errorf("同步 OpenRouter 模型目录失败：%w", err)
	}
	if len(models) == 0 {
		return nil, errors.New("OpenRouter 返回了空的模型目录")
	}
	return qualifiedModelIDs(providerOpenRouter, models), nil
}

func builtinProviderModelIDs(providerID string) []string {
	switch providerID {
	case providerAnthropic:
		return qualifiedModelIDs(providerID, anthropic.Provider().Models)
	case providerGoogle:
		return qualifiedModelIDs(providerID, google.Provider().Models)
	case providerOpenRouter:
		return qualifiedModelIDs(providerID, openrouter.Provider().Models)
	}
	return nil
}

// ==================== NETWORK PROXY ====================

// proxyConfigFromSettings maps the proxy setting onto pi-go's ProxyConfig. Whatever the
// mode, pi-go connects directly to loopback, private-LAN (10.x, 172.16-31.x, 192.168.x),
// link-local, .local and .internal hosts.
func proxyConfigFromSettings(np NetworkProxySettings) (ai.ProxyConfig, error) {
	cfg := ai.ProxyConfig{
		Bypass: strings.FieldsFunc(np.Bypass, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n' || r == '\r' || r == ' ' || r == '\t'
		}),
	}
	switch strings.ToLower(strings.TrimSpace(np.Mode)) {
	case "", "system":
	case "direct":
		cfg.Direct = true
	case "custom":
		cfg.URL = strings.TrimSpace(np.URL)
		if cfg.URL == "" {
			return ai.ProxyConfig{}, errors.New("请填写代理地址，例如 http://127.0.0.1:7890 或 socks5://127.0.0.1:7891")
		}
	default:
		return ai.ProxyConfig{}, fmt.Errorf("未知的代理模式：%q", np.Mode)
	}
	return cfg, nil
}

// applyNetworkProxy makes every pi-go HTTP client in the process, existing ones included,
// follow the proxy setting. An invalid setting changes nothing.
func applyNetworkProxy(np NetworkProxySettings) error {
	cfg, err := proxyConfigFromSettings(np)
	if err != nil {
		return err
	}
	return ai.SetProxyConfig(cfg)
}

// ==================== SHELL: RUNNING BRIDGE CALLS OFF THE MAIN THREAD ====================

// providerAsync runs work, which may block on the network or on a subprocess, on its own
// goroutine, and then runs the function it returns on the main thread, followed by a
// redraw. While work runs, key is busy: a second click on the same control does nothing,
// and the view can show progress. It is called on the main thread.
func (s *Shell) providerAsync(key string, work func() (apply func())) {
	p := providerUI(s)
	if p.busy[key] {
		return
	}
	p.busy[key] = true
	s.invalidate()
	go func() {
		apply := work()
		s.onMain(func() {
			delete(p.busy, key)
			if apply != nil {
				apply()
			}
		})
	}()
}

// busyLabel is label, or busy while key's call is in flight.
func (p *providerUIState) busyLabel(key, label, busy string) string {
	if p.busy[key] {
		return busy
	}
	return label
}

func (s *Shell) currentModelBroker() interface{ SetProviderKey(providerID, key string) } {
	s.modRTMu.Lock()
	defer s.modRTMu.Unlock()
	if s.modelBroker == nil {
		return nil
	}
	return s.modelBroker
}

// initProviderExtras runs once at startup: it applies the saved proxy, migrates any
// retired OAuth default model, and makes sure the first-party API keys of Settings
// are in auth.json, where every runtime and the model broker read them.
func (s *Shell) initProviderExtras(b *PiGoProviderBridge) {
	if s.settings == nil {
		return
	}
	st := s.settings.get()
	if err := applyNetworkProxy(st.NetworkProxy); err != nil {
		providerUI(s).proxyError = err.Error()
	}
	s.leaveProviderModels(providerClaudeSub, providerCopilot)
	if strings.TrimSpace(s.agentDir) == "" {
		return
	}
	s.modRTMu.Lock()
	broker := s.modelBroker
	s.modRTMu.Unlock()
	if broker != nil {
		broker.SetAuthPath(b.authPath())
	}
	for _, spec := range builtinKeySpecs {
		if key := normalizeAPIKeys(spec.get(st)); key != "" {
			_ = b.SetProviderAPIKey(spec.providerID, key)
		}
	}
}

// ==================== SHELL: SIGN-IN RESULTS ====================

func (s *Shell) handleClaudeAuthProgress(message string) {
	if msg := strings.TrimSpace(message); msg != "" {
		s.onMain(func() { providerUI(s).claudeNotice = msg })
	}
}

func (s *Shell) handleClaudeAuthFinished(state ProviderOAuthState, err error) {
	s.onMain(func() {
		p := providerUI(s)
		p.claudeChallenge = nil
		s.setStr("prov:claude:code", &p.claudeCodeDraft, "")
		if err != nil {
			p.claudeNotice = ""
			p.claudeError = err.Error()
			s.setOAuthSignedOutIfSigningIn(providerClaudeSub)
			return
		}
		p.claudeError = ""
		p.claudeNotice = s.tr("已完成 Claude 订阅授权。", "Claude Subscription connected.")
		s.saveOAuthState(providerClaudeSub, state)
		s.consoleToast(s.tr("Claude 订阅已连接", "Claude Subscription connected"))
	})
}

func (s *Shell) handleCopilotAuthProgress(message string) {
	if msg := strings.TrimSpace(message); msg != "" {
		s.onMain(func() { providerUI(s).copilotNotice = msg })
	}
}

func (s *Shell) handleCopilotAuthFinished(state ProviderOAuthState, err error) {
	s.onMain(func() {
		p := providerUI(s)
		p.copilotChallenge = nil
		if err != nil {
			p.copilotNotice = ""
			p.copilotError = err.Error()
			s.setOAuthSignedOutIfSigningIn(providerCopilot)
			return
		}
		p.copilotError = ""
		p.copilotNotice = fmt.Sprintf(
			s.tr("已完成 GitHub Copilot 授权，已同步 %d 个模型。", "GitHub Copilot connected — synced %d models."),
			len(state.Models),
		)
		s.saveOAuthState(providerCopilot, state)
		s.consoleToast(s.tr("GitHub Copilot 已连接", "GitHub Copilot connected"))
	})
}

// oauthStateField returns the Settings field that holds providerID's OAuth state.
func oauthStateField(x *Settings, providerID string) *ProviderOAuthState {
	switch providerID {
	case providerClaudeSub:
		return &x.ClaudeSubscription
	case providerCopilot:
		return &x.GitHubCopilot
	default:
		return &x.OpenAIAuth
	}
}

func (s *Shell) saveOAuthState(providerID string, next ProviderOAuthState) {
	if s.settings != nil {
		s.settings.update(func(x *Settings) { *oauthStateField(x, providerID) = next })
		syncProviderModelsToGlobalCatalog(s.settings.get())
	}
	s.refreshSetupAuthState()
	s.recordSettingTouch("providers")
}

func (s *Shell) setOAuthSignedOutIfSigningIn(providerID string) {
	if s.settings == nil {
		return
	}
	s.settings.update(func(x *Settings) {
		if f := oauthStateField(x, providerID); f.State == "signing-in" {
			f.State = "signed-out"
		}
	})
	syncProviderModelsToGlobalCatalog(s.settings.get())
}

// leaveProviderModels moves the default model to another authenticated provider
// (or back to DeepSeek) when its provider was just signed out.
func (s *Shell) leaveProviderModels(prefixes ...string) {
	if s.settings == nil {
		return
	}
	st := s.settings.get()
	for _, prefix := range prefixes {
		if prefix == "antigravity" {
			if _, stillConnected := EffectiveActiveACPAccount(st); stillConnected {
				continue
			}
		}
		if strings.HasPrefix(st.Model, prefix+"/") {
			next := ResolveAuthenticatedDefaultModel(st, s.agentDir)
			if strings.HasPrefix(next, prefix+"/") || next == "" {
				next = deepSeekBuiltinModels[0]
			}
			s.applyDefaultModelThinking(next, st.Thinking)
			return
		}
	}
}

// ==================== SHELL: ANTIGRAVITY ACCOUNTS ====================

// mergeACPAccount saves what a bridge call reported about one account, keeping what only
// Settings knows (its label, its config folder, its plan). Stale cached quota is never
// carried over when a refresh returns empty/nil Quota, and expired buckets are stripped.
func (s *Shell) mergeACPAccount(next AntigravityACPAccount) {
	if s.settings == nil {
		return
	}
	hadBuckets := len(next.Quota) > 0
	next.Quota = filterValidQuotaBuckets(next.Quota, time.Now())
	switch {
	case len(next.Quota) > 0:
		next.QuotaPct = lowestRemainingPct(next.Quota)
	case hadBuckets || next.State != "connected":
		next.QuotaPct = 0
	}

	accs := effectiveACPAccounts(s.settings.get(), s)
	found := false
	for i := range accs {
		if accs[i].ID != next.ID {
			continue
		}
		if next.Label == "" {
			next.Label = accs[i].Label
		}
		if next.ConfigDir == "" {
			next.ConfigDir = accs[i].ConfigDir
		}
		if next.State == "connected" {
			// A refresh that could not read identity/catalog keeps what was known,
			// but NEVER carries over stale Quota from yesterday's setting.json.
			if next.Plan == "" {
				next.Plan = accs[i].Plan
			}
			if next.Email == "" {
				next.Email = accs[i].Email
			}
			if len(next.ModelNames) == 0 && len(accs[i].ModelNames) > 0 {
				next.ModelNames = accs[i].ModelNames
			}
			if len(next.ModelEfforts) == 0 && len(accs[i].ModelEfforts) > 0 {
				next.ModelEfforts = accs[i].ModelEfforts
			}
		}
		next.IsGlobal = accs[i].IsGlobal
		accs[i] = next
		found = true
		break
	}
	if !found {
		accs = append(accs, next)
	}
	s.settings.update(func(x *Settings) {
		x.AntigravityACP.Accounts = accs
		if next.State == "connected" && strings.TrimSpace(x.AntigravityACP.ActiveAccountID) == "" {
			x.AntigravityACP.ActiveAccountID = next.ID
		} else if next.State != "connected" && x.AntigravityACP.ActiveAccountID == next.ID {
			x.AntigravityACP.ActiveAccountID = ""
			for _, cand := range accs {
				if cand.State == "connected" {
					x.AntigravityACP.ActiveAccountID = cand.ID
					break
				}
			}
		}
	})
	syncProviderModelsToGlobalCatalog(s.settings.get())
	s.SyncBackendsACPConfig()
	s.refreshSetupAuthState()
	s.recordSettingTouch("providers")
}

// acpAccountState returns the saved state of an Antigravity account.
func (s *Shell) acpAccountState(accountID string) string {
	if s.settings == nil {
		return ""
	}
	for _, acc := range s.settings.get().AntigravityACP.Accounts {
		if acc.ID == accountID {
			return acc.State
		}
	}
	return ""
}

// refreshAntigravityAccount re-reads one account's sign-in and quota in the background.
// A quiet refresh, as when the page opens, reports nothing unless the account changed.
func (s *Shell) refreshAntigravityAccount(accountID string, quiet bool) {
	s.startAntigravityAccountRefresh(accountID, quiet, false)
}

func (s *Shell) startAntigravityAccountRefresh(accountID string, quiet, inRender bool) {
	p := providerUI(s)
	key := "acp-refresh:" + accountID
	if p.busy[key] {
		return
	}
	p.acpRefreshedAt[accountID] = time.Now()
	if !quiet {
		p.acpError = ""
	}
	p.busy[key] = true
	if !inRender {
		s.invalidate()
	}
	bridge := s.ensureProviderBridge()
	go func() {
		next, err := bridge.AntigravityRefresh(accountID)
		s.onMain(func() {
			delete(p.busy, key)
			if err != nil {
				if !quiet {
					p.acpError = err.Error()
				}
				return
			}
			if next.ID == "" {
				next.ID = accountID
			}
			if sb, ok := bridge.(antigravityQuotaSummaryBridge); ok {
				if sum := strings.TrimSpace(sb.AntigravityQuotaSummary(accountID)); sum != "" {
					p.acpQuotaSummary[accountID] = sum
				} else {
					delete(p.acpQuotaSummary, accountID)
				}
			} else {
				delete(p.acpQuotaSummary, accountID)
			}
			s.mergeACPAccount(next)
			if !quiet {
				p.acpNotice = s.tr("已刷新模型与配额状态", "Refreshed models & quota")
			}
		})
	}()
}

// ensureAntigravityQuotasFresh triggers a quiet background refresh for any connected
// account whose quota has not been refreshed in this process session or within the last
// 2 minutes. When inRender is true, it avoids mutating reactive invalidation signals
// synchronously during the render pass.
func (s *Shell) ensureAntigravityQuotasFresh(accs []AntigravityACPAccount, inRender bool) {
	p := providerUI(s)
	now := time.Now()
	for _, acc := range accs {
		if acc.State == "connected" || (s.panel != nil && acc.IsGlobal && acc.State == "signed-out") {
			last := p.acpRefreshedAt[acc.ID]
			if !last.IsZero() && now.Sub(last) < acpQuotaAutoRefreshTTL {
				continue
			}
			s.startAntigravityAccountRefresh(acc.ID, true, inRender)
		}
	}
}

// refreshAntigravityQuotas refreshes every connected account, as the page opens.
// In the real desktop app (s.panel != nil), it also probes the default global
// profile when signed out so an existing local `agy login` is picked up automatically.
func (s *Shell) refreshAntigravityQuotas() {
	if s.settings == nil {
		return
	}
	st := s.settings.get()
	accs := st.AntigravityACP.Accounts
	if s.panel != nil {
		accs = effectiveACPAccounts(st, s)
	}
	s.ensureAntigravityQuotasFresh(accs, false)
}

// startAutoDetectLocalACP checks non-destructively at desktop startup whether
// the user's machine already has `agy` signed in with Google; if so, it hydrates
// the global Antigravity ACP account's live models and quota in the background.
func (s *Shell) startAutoDetectLocalACP() {
	if s.panel == nil || s.settings == nil {
		return
	}
	st := s.settings.get()
	if _, alreadyConnected := EffectiveActiveACPAccount(st); alreadyConnected {
		return
	}
	pb, ok := s.ensureProviderBridge().(*PiGoProviderBridge)
	if !ok || pb == nil || pb.acpProbe == nil {
		return
	}
	go func() {
		probe := pb.acpProbe(pb.acpAuthOptions(""))
		if !probe.BinaryFound || !probe.SignedIn {
			return
		}
		s.onMain(func() {
			if _, ok := EffectiveActiveACPAccount(s.settings.get()); !ok {
				s.refreshAntigravityAccount("global", true)
			}
		})
	}()
}

// ==================== SHELL: OVERVIEW ROWS ====================

// provRowSpec is one row of the providers overview.
type provRowSpec struct {
	key, monogram, title, subtitle, badgeText string
	badgeBg, badgeFg                          style.Color
	extraMeta                                 string
	onClick                                   func()
}

// builtinKeySpec describes a first-party provider that is configured with an API key.
type builtinKeySpec struct {
	providerID  string
	monogram    string
	title       string
	endpoint    string
	keyURL      string
	placeholder string
	get         func(Settings) string
	set         func(*Settings, string)
	draft       func(*providerUIState) *string
}

func (k builtinKeySpec) page() string     { return "apikey:" + k.providerID }
func (k builtinKeySpec) inputKey() string { return "prov:ak:" + k.providerID }

var builtinKeySpecs = []builtinKeySpec{
	{
		providerID: providerAnthropic, monogram: "AN", title: "Anthropic API",
		endpoint: "api.anthropic.com · Anthropic Messages", keyURL: "https://console.anthropic.com/settings/keys",
		placeholder: "sk-ant-…",
		get:         func(st Settings) string { return st.AnthropicAPIKey },
		set:         func(x *Settings, v string) { x.AnthropicAPIKey = v },
		draft:       func(p *providerUIState) *string { return &p.akDraftAnthropic },
	},
	{
		providerID: providerGoogle, monogram: "GG", title: "Google Gemini API",
		endpoint: "generativelanguage.googleapis.com · Google Gemini", keyURL: "https://aistudio.google.com/apikey",
		placeholder: "AIza…",
		get:         func(st Settings) string { return st.GoogleAPIKey },
		set:         func(x *Settings, v string) { x.GoogleAPIKey = v },
		draft:       func(p *providerUIState) *string { return &p.akDraftGoogle },
	},
	{
		providerID: providerOpenRouter, monogram: "OR", title: "OpenRouter",
		endpoint: "openrouter.ai/api/v1 · OpenRouter", keyURL: "https://openrouter.ai/keys",
		placeholder: "sk-or-…",
		get:         func(st Settings) string { return st.OpenRouterAPIKey },
		set:         func(x *Settings, v string) { x.OpenRouterAPIKey = v },
		draft:       func(p *providerUIState) *string { return &p.akDraftOpenRouter },
	},
}

// maskAPIKeys masks a key field that may hold several keys: the first key, masked, and
// how many more there are.
func maskAPIKeys(raw string) string {
	keys := ai.SplitAPIKeys(raw)
	if len(keys) == 0 {
		return ""
	}
	masked := maskAPIKey(keys[0])
	if len(keys) > 1 {
		masked += fmt.Sprintf(" +%d", len(keys)-1)
	}
	return masked
}

func (s *Shell) proxySummary(np NetworkProxySettings) string {
	switch strings.ToLower(strings.TrimSpace(np.Mode)) {
	case "direct":
		return s.tr("直连 · 不使用任何代理", "Direct · no proxy")
	case "custom":
		shown := strings.TrimSpace(np.URL)
		if u, err := url.Parse(shown); err == nil && u.User != nil {
			shown = u.Redacted() // never show a proxy password
		}
		return s.tr("自定义 · ", "Custom · ") + shown
	default:
		return s.tr("跟随系统 / 环境变量 · 局域网地址自动直连", "System / environment · LAN hosts connect directly")
	}
}

// providerExtraRows are the overview rows of the built-in API-key providers, Speech ASR, and the network proxy.
func (s *Shell) providerExtraRows(st Settings, p *providerUIState) []provRowSpec {
	modelsMeta := func(n int) string {
		if n == 0 {
			return ""
		}
		return fmt.Sprintf(s.tr("%d 模型", "%d models"), n)
	}

	rows := make([]provRowSpec, 0, len(builtinKeySpecs)+2)

	for _, spec := range builtinKeySpecs {
		spec := spec
		badge, bg, fg := s.tr("未配置", "Needs key"), theme.SurfaceContainer, theme.Ink2
		sub := spec.endpoint
		if m := maskAPIKeys(spec.get(st)); m != "" {
			badge, bg, fg = s.tr("已配置", "Configured"), theme.OkBg, theme.OkFg
			sub = m + " · " + spec.endpoint
		}
		rows = append(rows, provRowSpec{
			key: "prov-row-" + spec.providerID, monogram: spec.monogram, title: spec.title,
			subtitle: sub, badgeText: badge, badgeBg: bg, badgeFg: fg,
			extraMeta: modelsMeta(len(builtinProviderModelIDs(spec.providerID))),
			onClick: func() {
				p.page = spec.page()
				delete(p.akNotice, spec.providerID)
				delete(p.akError, spec.providerID)
				delete(p.akShow, spec.providerID)
				s.setStr(spec.inputKey(), spec.draft(p), "")
				s.invalidate()
			},
		})
	}

	rows = append(rows, s.speechASRProviderRow(st, p))

	proxyBadge, proxyBg, proxyFg := s.tr("系统", "System"), theme.SurfaceContainer, theme.Ink2
	switch strings.ToLower(strings.TrimSpace(st.NetworkProxy.Mode)) {
	case "custom":
		proxyBadge, proxyBg, proxyFg = s.tr("自定义", "Custom"), theme.OkBg, theme.OkFg
	case "direct":
		proxyBadge = s.tr("直连", "Direct")
	}
	rows = append(rows, provRowSpec{
		key: "prov-row-network-proxy", monogram: "PX", title: s.tr("网络代理", "Network Proxy"),
		subtitle: s.proxySummary(st.NetworkProxy), badgeText: proxyBadge, badgeBg: proxyBg, badgeFg: proxyFg,
		onClick: func() {
			mode := strings.ToLower(strings.TrimSpace(st.NetworkProxy.Mode))
			if mode != "custom" && mode != "direct" {
				mode = "system"
			}
			p.page = "network-proxy"
			p.proxyMode = mode
			p.proxyNotice, p.proxyError = "", ""
			s.setStr("prov:proxy:url", &p.proxyURLDraft, st.NetworkProxy.URL)
			s.setStr("prov:proxy:bypass", &p.proxyBypassDraft, st.NetworkProxy.Bypass)
			s.invalidate()
		},
	})
	return rows
}

// renderProviderExtraPage draws the built-in API-key, ASR, or network-proxy page p.page names.
// It reports false for a page it does not own.
func (s *Shell) renderProviderExtraPage(st Settings, p *providerUIState) bool {
	switch p.page {
	case "speech-asr":
		s.renderSpeechASRProviderView(st, p)
		return true
	case "network-proxy":
		s.renderNetworkProxyView(st, p)
		return true
	}
	for _, spec := range builtinKeySpecs {
		if p.page == spec.page() {
			s.renderBuiltinKeyView(st, p, spec)
			return true
		}
	}
	return false
}

// ==================== SHELL: SHARED PAGE PARTS ====================

func (s *Shell) providerPageHeader(backKey, title string, p *providerUIState) {
	ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
		s.consoleGhostBtn(backKey, s.tr("← 返回服务商", "← Providers"), func() {
			p.page = ""
			s.invalidate()
		})
		ui.Spacer()
		ui.Text(title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
	})
	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
}

// renderConfirmDanger draws the second step of a two-step destructive action.
func (s *Shell) renderConfirmDanger(key, label string, onConfirm func()) {
	ui.Row().Key(key).Style(
		style.Height(30), style.Padding(0, 11), style.Radius(999), style.Align(style.Center),
		style.Background(theme.ErrBg), style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.ErrFg))
	}).OnClick(onConfirm)
}

// renderModelChips draws model IDs as chips. A click makes the model the default.
func (s *Shell) renderModelChips(keyPrefix, heading string, models []string, current string, onPick func(model string)) {
	if len(models) == 0 {
		return
	}
	accent := s.consoleAccent()
	ui.Column().Style(style.Gap(5)).Children(func() {
		ui.Text(heading).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
		ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
			for _, m := range models {
				m := m
				bg, fg := theme.SurfaceLowest, theme.Ink2
				if current == m {
					bg, fg = accent.Container, accent.OnContainer
				}
				ui.Row().Key(keyPrefix+m).Style(
					style.Height(24), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
					style.Background(bg), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(m).Children(func() {
					ui.Text(m).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
				}).OnClick(func() { onPick(m) })
			}
		})
	})
}

func (s *Shell) pickDefaultModel(model string) {
	thinking := ""
	if s.settings != nil {
		thinking = s.settings.get().Thinking
	}
	s.applyDefaultModelThinking(model, thinking)
	s.consoleToast(s.tr("已切换默认模型：", "Model switched: ") + model)
}

func (s *Shell) renderNoticeAndError(notice, errText string) {
	if notice != "" {
		ui.Text(notice).Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink2))
	}
	if errText != "" {
		ui.Text(errText).Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.ErrFg))
	}
}

// ==================== SHELL: FIRST-PARTY API KEY PAGES ====================

// maxCatalogChips caps how many catalog models a page lists.
const maxCatalogChips = 60

// saveBuiltinProviderKey saves, or with an empty key clears, a first-party API key: in
// Settings at once, then in auth.json off the main thread.
func (s *Shell) saveBuiltinProviderKey(spec builtinKeySpec, key string) {
	p := providerUI(s)
	id := spec.providerID
	key = normalizeAPIKeys(key)
	if s.settings != nil {
		s.settings.update(func(x *Settings) { spec.set(x, key) })
		syncProviderModelsToGlobalCatalog(s.settings.get())
	}
	s.setStr(spec.inputKey(), spec.draft(p), "")
	s.recordSettingTouch("providers")
	if broker := s.currentModelBroker(); broker != nil {
		broker.SetProviderKey(id, key)
	}
	delete(p.akError, id)

	done := func() {
		n := len(ai.SplitAPIKeys(key))
		switch {
		case n == 0:
			p.akNotice[id] = s.tr("已清除密钥。", "Key removed.")
			s.leaveProviderModels(id)
		case n == 1:
			p.akNotice[id] = s.tr("已保存密钥。", "Key saved.")
		default:
			p.akNotice[id] = fmt.Sprintf(s.tr("已保存 %d 个密钥，遇到限流或失效时自动切换。", "Saved %d keys; they fail over automatically."), n)
		}
		s.consoleToast(spec.title + s.tr(" 密钥已更新", " key updated"))
	}
	kb, ok := s.ensureProviderBridge().(providerAPIKeyBridge)
	if !ok {
		done()
		s.invalidate()
		return
	}
	s.providerAsync("apikey:"+id, func() func() {
		err := kb.SetProviderAPIKey(id, key)
		return func() {
			if err != nil {
				p.akError[id] = err.Error()
				return
			}
			done()
		}
	})
}

// pickCatalogModel makes a catalog model the default. A model outside the provider's
// built-in list is first added to models.json, so that every runtime can resolve it.
func (s *Shell) pickCatalogModel(providerID, model string) {
	p := providerUI(s)
	kb, ok := s.ensureProviderBridge().(providerAPIKeyBridge)
	builtin := false
	for _, m := range builtinProviderModelIDs(providerID) {
		if m == model {
			builtin = true
			break
		}
	}
	if builtin || !ok {
		s.pickDefaultModel(model)
		return
	}
	s.providerAsync("pin:"+model, func() func() {
		err := kb.PinBuiltinProviderModel(providerID, strings.TrimPrefix(model, providerID+"/"), "")
		return func() {
			if err != nil {
				p.akError[providerID] = err.Error()
				return
			}
			s.pickDefaultModel(model)
		}
	})
}

func (s *Shell) renderBuiltinKeyView(st Settings, p *providerUIState, spec builtinKeySpec) {
	id := spec.providerID
	saved := spec.get(st)
	configured := normalizeAPIKeys(saved) != ""
	badgeText, badgeBg, badgeFg := s.tr("未配置", "Needs key"), theme.SurfaceLowest, theme.Ink3
	if configured {
		badgeText, badgeBg, badgeFg = s.tr("已配置", "Configured"), theme.OkBg, theme.OkFg
	}
	s.providerPageHeader("prov-ak-back-"+id, spec.title, p)

	draft := spec.draft(p)
	saveKey := func() {
		v := normalizeAPIKeys(s.strSig(spec.inputKey(), draft).Peek())
		if v == "" {
			p.akError[id] = s.tr("请输入 API 密钥", "Please enter an API key")
			s.invalidate()
			return
		}
		s.saveBuiltinProviderKey(spec, v)
	}

	ui.Column().Style(
		style.Padding(13, 15), style.Radius(14), style.Gap(10),
		style.Background(theme.Paper2),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Text(s.tr("接口地址（Endpoint）", "Endpoint")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
					s.consolePill(badgeText, badgeBg, badgeFg)
				})
				ui.Text(spec.endpoint).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			})
			ui.Link(s.tr("获取密钥 ↗", "Get a key ↗"), spec.keyURL).Style(style.FontSize(11.5), style.FontWeight(500))
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		keyLabel := s.tr("API 密钥", "API Key")
		if m := maskAPIKeys(saved); m != "" {
			keyLabel = s.tr("API 密钥（当前：", "API Key (current: ") + m + s.tr("）", ")")
		}
		ui.Column().Style(style.Gap(5)).Children(func() {
			ui.Text(keyLabel).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				s.bindInput(spec.inputKey(), draft, func(string) {
					delete(p.akError, id)
				}).Password(!p.akShow[id]).Placeholder(spec.placeholder).OnSubmit(saveKey).
					Key("prov-ak-in-"+id).Label(spec.title+s.tr(" 密钥", " key")).
					Style(style.Grow(1), s.consoleInputStyle())
				eyeLbl := s.tr("显示", "Show")
				if p.akShow[id] {
					eyeLbl = s.tr("隐藏", "Hide")
				}
				s.consoleQuietBtn("prov-ak-eye-"+id, eyeLbl, func() {
					p.akShow[id] = !p.akShow[id]
					s.invalidate()
				})
				s.consolePrimaryBtn("prov-ak-save-"+id,
					p.busyLabel("apikey:"+id, s.tr("保存密钥", "Save key"), s.tr("保存中…", "Saving…")), saveKey)
				if configured {
					s.consoleGhostBtn("prov-ak-clear-"+id, s.tr("清除密钥", "Remove key"), func() {
						s.saveBuiltinProviderKey(spec, "")
					})
				}
			})
			ui.Text(s.tr("支持多个密钥：用逗号或换行分隔；某个密钥被限流或失效时自动切换到下一个。", "Several keys are supported: separate them with commas or new lines; a rate-limited or rejected key fails over to the next.")).
				Style(style.FontSize(11), style.LineHeight(1.45), style.TextColor(theme.Ink3))
		})

		current := strings.TrimSpace(st.Model)
		pick := func(m string) { s.pickCatalogModel(id, m) }
		builtins := builtinProviderModelIDs(id)
		s.renderModelChips("prov-ak-mdl-"+id+"-",
			fmt.Sprintf(s.tr("内置模型 (%d) · 点击切换默认模型", "Built-in Models (%d) · Click to select"), len(builtins)),
			builtins, current, pick)

		if id == providerOpenRouter {
			if kb, ok := s.ensureProviderBridge().(providerAPIKeyBridge); ok {
				ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
					s.consoleQuietBtn("prov-or-catalog",
						p.busyLabel("or-catalog", s.tr("同步模型目录", "Sync model catalog"), s.tr("同步中…", "Syncing…")),
						func() {
							delete(p.akError, id)
							s.providerAsync("or-catalog", func() func() {
								models, err := kb.OpenRouterCatalog(saved)
								return func() {
									if err != nil {
										p.akError[id] = err.Error()
										return
									}
									p.orCatalog = models
									p.akNotice[id] = fmt.Sprintf(s.tr("已同步 OpenRouter 目录：%d 个模型", "Synced the OpenRouter catalog: %d models"), len(models))
								}
							})
						})
					if n := len(p.orCatalog); n > maxCatalogChips {
						ui.Text(fmt.Sprintf(s.tr("目录共 %d 个模型，显示前 %d 个", "%d models in the catalog, showing the first %d"), n, maxCatalogChips)).
							Style(style.FontSize(11), style.FontFeatures("tnum"), style.TextColor(theme.Ink3))
					}
				})
				shown := p.orCatalog
				if len(shown) > maxCatalogChips {
					shown = shown[:maxCatalogChips]
				}
				s.renderModelChips("prov-or-cat-",
					fmt.Sprintf(s.tr("OpenRouter 目录 (%d) · 点击切换默认模型", "OpenRouter Catalog (%d) · Click to select"), len(p.orCatalog)),
					shown, current, pick)
			}
		}

		notice := p.akNotice[id]
		if notice != "" {
			ui.Text(notice).Style(style.FontSize(11.5), style.TextColor(theme.OkFg))
		}
		s.renderNoticeAndError("", p.akError[id])
	})
}

// ==================== SHELL: NETWORK PROXY PAGE ====================

func (s *Shell) renderNetworkProxyView(st Settings, p *providerUIState) {
	s.providerPageHeader("prov-proxy-back", s.tr("网络代理", "Network Proxy"), p)

	save := func() {
		np := NetworkProxySettings{
			Mode:   p.proxyMode,
			URL:    strings.TrimSpace(s.strSig("prov:proxy:url", &p.proxyURLDraft).Peek()),
			Bypass: strings.TrimSpace(s.strSig("prov:proxy:bypass", &p.proxyBypassDraft).Peek()),
		}
		if np.Mode != "custom" {
			np.URL = st.NetworkProxy.URL // keep the address for the next switch to Custom
		}
		// SetProxyConfig only swaps an in-memory setting; nothing here touches the network.
		if err := applyNetworkProxy(np); err != nil {
			p.proxyNotice = ""
			p.proxyError = err.Error()
			s.invalidate()
			return
		}
		if s.settings != nil {
			s.settings.update(func(x *Settings) { x.NetworkProxy = np })
		}
		p.proxyError = ""
		p.proxyNotice = s.tr("已应用，对后续所有模型请求立即生效。", "Applied. Every model request from now on uses it.")
		s.recordSettingTouch("providers")
		s.consoleToast(s.tr("网络代理已更新", "Network proxy updated"))
		s.invalidate()
	}

	ui.Column().Style(
		style.Padding(13, 15), style.Radius(14), style.Gap(10),
		style.Background(theme.Paper2),
	).Children(func() {
		ui.Text(s.tr("模型服务商请求的出网方式", "How provider requests reach the network")).
			Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
		ui.Row().Style(style.Padding(3), style.Gap(3), style.Radius(12), style.Background(theme.SurfaceContainer), style.Wrap(true)).Children(func() {
			for _, opt := range []struct{ id, label string }{
				{"system", s.tr("跟随系统", "System")},
				{"custom", s.tr("自定义代理", "Custom proxy")},
				{"direct", s.tr("直连", "Direct")},
			} {
				opt := opt
				bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
				if p.proxyMode == opt.id {
					bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
				}
				ui.Row().Key("prov-proxy-mode-"+opt.id).Style(
					style.Height(26), style.Padding(0, 10), style.Radius(9), style.Align(style.Center),
					style.Background(bg), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(opt.label).Children(func() {
					ui.Text(opt.label).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
				}).OnClick(func() {
					p.proxyMode = opt.id
					p.proxyError, p.proxyNotice = "", ""
					s.invalidate()
				})
			}
		})

		switch p.proxyMode {
		case "custom":
			ui.Column().Style(style.Gap(4)).Children(func() {
				ui.Text(s.tr("代理地址（HTTP / HTTPS / SOCKS5）", "Proxy URL (HTTP / HTTPS / SOCKS5)")).
					Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				s.bindInput("prov:proxy:url", &p.proxyURLDraft, func(string) {
					p.proxyError = ""
				}).Placeholder("http://127.0.0.1:7890  ·  socks5://127.0.0.1:7891").OnSubmit(save).
					Key("prov-proxy-in-url").Label(s.tr("代理地址", "Proxy URL")).
					Style(style.Width(style.Fill), s.consoleInputStyle())
			})
		case "direct":
			ui.Text(s.tr("所有请求直接连接，忽略系统与环境变量中的代理。", "Every request connects directly; system and environment proxies are ignored.")).
				Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3))
		default:
			ui.Text(s.tr("使用 HTTP_PROXY / HTTPS_PROXY / ALL_PROXY / NO_PROXY 环境变量中的代理。", "Uses the proxy from HTTP_PROXY / HTTPS_PROXY / ALL_PROXY / NO_PROXY.")).
				Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3))
		}

		if p.proxyMode != "direct" {
			ui.Column().Style(style.Gap(4)).Children(func() {
				ui.Text(s.tr("额外直连名单（可选，逗号分隔）", "Extra bypass list (optional, comma-separated)")).
					Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				s.bindInput("prov:proxy:bypass", &p.proxyBypassDraft, nil).
					Placeholder("example.com, *.corp.internal, 172.20.0.0/16").OnSubmit(save).
					Key("prov-proxy-in-bypass").Label(s.tr("直连名单", "Bypass list")).
					Style(style.Width(style.Fill), s.consoleInputStyle())
			})
		}

		ui.Row().Key("prov-proxy-lan-note").Style(
			style.Padding(8, 11), style.Radius(10), style.Background(theme.SurfaceLowest),
			style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Text(s.tr("本机与局域网地址（localhost、127.x、10.x、172.16–31.x、192.168.x、*.local）始终自动直连，不经过代理，无需加入名单。", "Loopback and private-LAN hosts (localhost, 127.x, 10.x, 172.16–31.x, 192.168.x, *.local) always connect directly and never go through the proxy.")).
				Style(style.Grow(1), style.FontSize(11), style.LineHeight(1.45), style.TextColor(theme.Ink3))
		})

		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Spacer()
			s.consolePrimaryBtn("prov-proxy-save", s.tr("应用代理设置", "Apply proxy"), save)
		})

		if p.proxyNotice != "" {
			ui.Text(p.proxyNotice).Style(style.FontSize(11.5), style.TextColor(theme.OkFg))
		}
		s.renderNoticeAndError("", p.proxyError)
	})
}
