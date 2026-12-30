package shell

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"pi-go/pkg/ai"

	"agentlite/internal/theme"
)

// ==================== DS-BOT-STYLE PROVIDERS & AUTH FRONTEND ====================
//
// Unified frontend interaction layer for Settings -> 模型与密钥 -> 服务商与认证:
//   1. Custom API (自定义 API): Provider ID, Display Name, 4-protocol picker,
//      Endpoint BaseURL, masked/revealable API Key, Test Connection & Model
//      Discovery, inline ModelsEditor (ID, context window, reasoning toggle),
//      inline 2-step removal, and live-validated SaveBar.
//   2. OpenAI Auth (ChatGPT Plan OAuth): 6-state auth machine (signed-out,
//      signing-in, connected, plan-usage-off, needs-sign-in, temporarily-unavailable)
//      with browser sign-in challenge, cancel, refresh models, and sign-out.
//   3. Antigravity ACP Google Auth: Global + named Google account profiles,
//      guided Google OAuth challenge (safe URL + device code + expiry), quota
//      progress bar, model tags, and collapsible ACP CLI command/args config.
//
// Backend parameter wiring is decoupled behind ProviderAuthBridge so pi-go's
// custom API / OpenAI OAuth / Antigravity ACP implementation can drop straight
// in via s.SetProviderAuthBridge(bridge) with zero UI rewrite.

// ProviderProbeResult carries the outcome of a Custom API connection or model test.
type ProviderProbeResult struct {
	OK        bool
	LatencyMs int
	Models    []CustomProviderModel
	Error     string
	Pending   bool // true while backend bridge is not yet attached (preview mode)
}

// AuthChallenge models a safe guided browser/device OAuth challenge returned by
// pi-go (never carries raw tokens or secrets).
type AuthChallenge struct {
	State      string // "starting" | "waiting" | "done" | "cancelled" | "expired" | "failed"
	AuthURL    string
	DeviceCode string
	ExpiresAt  time.Time
	Message    string
}

// ProviderAuthBridge is the pluggable backend interface that pi-go implements
// once custom API, OpenAI OAuth, and Antigravity ACP Google Auth are wired.
type ProviderAuthBridge interface {
	TestCustomProvider(cfg CustomProviderConfig, modelID string) ProviderProbeResult
	DiscoverCustomModels(cfg CustomProviderConfig) ([]CustomProviderModel, error)

	OpenAISignIn(consentPlanUsage bool) (ProviderOAuthState, AuthChallenge, error)
	OpenAICancelSignIn() error
	OpenAISignOut() (ProviderOAuthState, error)
	OpenAIRefreshModels() ([]string, error)

	AntigravitySignIn(accountID, configDir string) (AntigravityACPAccount, AuthChallenge, error)
	AntigravityCancelSignIn(accountID string) error
	AntigravitySignOut(accountID string) (AntigravityACPAccount, error)
	AntigravityRefresh(accountID string) (AntigravityACPAccount, error)
}

// antigravityQuotaSummaryBridge is an optional extension implemented by PiGoProviderBridge
// to surface non-percentage quota summaries (e.g. Google Workspace Gemini Teams Quota).
type antigravityQuotaSummaryBridge interface {
	AntigravityQuotaSummary(accountID string) string
}

type providerProtocolOption struct {
	ID         string
	ShortLabel string
	FullLabel  string
	EndpointPh string
}

var providerProtocolOptions = []providerProtocolOption{
	{ID: "openai-completions", ShortLabel: "OpenAI Chat", FullLabel: "OpenAI Chat Completions", EndpointPh: "https://api.openai.com/v1"},
	{ID: "openai-responses", ShortLabel: "OpenAI Responses", FullLabel: "OpenAI Responses", EndpointPh: "https://api.openai.com/v1"},
	{ID: "anthropic-messages", ShortLabel: "Anthropic", FullLabel: "Anthropic Messages", EndpointPh: "https://api.anthropic.com"},
	{ID: "google-generative-ai", ShortLabel: "Google Gemini", FullLabel: "Google Gemini", EndpointPh: "https://generativelanguage.googleapis.com/v1beta"},
	{ID: "openrouter", ShortLabel: "OpenRouter", FullLabel: "OpenRouter", EndpointPh: "https://openrouter.ai/api/v1"},
	{ID: "azure-openai", ShortLabel: "Azure Chat", FullLabel: "Azure OpenAI Chat Completions", EndpointPh: "https://<resource>.openai.azure.com"},
	{ID: "azure-openai-responses", ShortLabel: "Azure Responses", FullLabel: "Azure OpenAI Responses", EndpointPh: "https://<resource>.openai.azure.com"},
}

var deepSeekBuiltinModels = []string{"deepseek-v4-flash", "deepseek-v4-pro"}

var providerRouteIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

type providerUIState struct {
	// Navigation inside the Providers card:
	//   ""                 -> overview list
	//   "deepseek"         -> DeepSeek API secondary page
	//   "custom:new"       -> create Custom API
	//   "custom:<id>"      -> edit existing Custom API
	//   "openai-auth"      -> OpenAI / ChatGPT OAuth page
	//   "antigravity-acp"  -> Antigravity ACP Google Auth page
	//   "apikey:<id>"      -> Anthropic / Google Gemini / OpenRouter API key page
	//   "network-proxy"    -> network proxy page
	page string

	// busy holds the keys of the bridge calls in flight (see providerAsync). Like the rest
	// of this struct it is touched on the main thread only.
	busy map[string]bool

	// DeepSeek secondary page transient state
	dsKeyDraft string
	dsShowKey  bool
	dsNotice   string
	dsError    string

	// Custom API form draft state
	draftEditingID   string // "" when creating new
	draftID          string
	draftDisplayName string
	draftProtocol    string
	draftBaseURL     string
	draftAPIKey      string
	draftKeyCleared  bool
	draftShowKey     bool
	draftModels      []CustomProviderModel
	draftNewModelID  string
	draftNewModelCtx string
	draftNewModelRsn bool
	draftConfirmDel  bool
	draftNotice      string
	draftError       string
	probeResult      *ProviderProbeResult

	// OpenAI Auth transient UI state
	openAIChallenge     *AuthChallenge
	openAICallbackDraft string
	openAINotice        string
	openAIError         string
	openAIConfirmOut    bool
	lastOpenedAuthURL   string

	// Antigravity ACP transient UI state
	acpChallenges     map[string]*AuthChallenge // accountID -> active challenge
	acpRefreshedAt    map[string]time.Time      // accountID -> last in-session live quota check
	acpQuotaSummary   map[string]string         // accountID -> Workspace / non-percentage summary
	acpNotice         string
	acpError          string
	acpConfirmOutID   string
	acpConfirmDelID   string
	acpAddingProfile  bool
	acpNewLabel       string
	acpNewConfigDir   string
	acpAdvancedOpen   bool
	acpCmdDraft       string
	acpArgsDraft      string
	acpAdvancedSynced bool

	// Claude Subscription transient UI state
	claudeChallenge  *AuthChallenge
	claudeCodeDraft  string
	claudeNotice     string
	claudeError      string
	claudeConfirmOut bool

	// GitHub Copilot transient UI state
	copilotChallenge  *AuthChallenge
	copilotNotice     string
	copilotError      string
	copilotConfirmOut bool

	// First-party API key pages, by provider ID
	akDraftAnthropic  string
	akDraftGoogle     string
	akDraftOpenRouter string
	akShow            map[string]bool
	akNotice          map[string]string
	akError           map[string]string
	orCatalog         []string // the OpenRouter catalog, once synced

	// Network proxy page
	proxyMode        string // "system" | "custom" | "direct"
	proxyURLDraft    string
	proxyBypassDraft string
	proxyNotice      string
	proxyError       string

	bridge ProviderAuthBridge
}

var (
	providerUIMu  sync.Mutex
	providerUIMap = map[*Shell]*providerUIState{}
)

func providerUI(s *Shell) *providerUIState {
	providerUIMu.Lock()
	defer providerUIMu.Unlock()
	st, ok := providerUIMap[s]
	if !ok {
		st = &providerUIState{
			draftProtocol:   "openai-completions",
			acpChallenges:   map[string]*AuthChallenge{},
			acpRefreshedAt:  map[string]time.Time{},
			acpQuotaSummary: map[string]string{},
			busy:            map[string]bool{},
			akShow:          map[string]bool{},
			akNotice:        map[string]string{},
			akError:         map[string]string{},
			proxyMode:       "system",
		}
		providerUIMap[s] = st
	}
	return st
}

// SetProviderAuthBridge attaches the live pi-go backend implementation for
// Custom API testing, OpenAI OAuth, and Antigravity ACP Google Auth.
func (s *Shell) SetProviderAuthBridge(bridge ProviderAuthBridge) {
	s.providerBridge = bridge
	p := providerUI(s)
	p.bridge = bridge
	s.invalidate()
}

func providerProtocolMeta(proto string) providerProtocolOption {
	for _, opt := range providerProtocolOptions {
		if opt.ID == proto {
			return opt
		}
	}
	return providerProtocolOptions[0]
}

// safeProviderAuthURL mirrors DS-Bot's safeAuthUrl guard: only allows https://
// or loopback http:// (localhost / 127.0.0.1 / [::1]) without embedded creds.
func safeProviderAuthURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return u.String()
	case "http":
		host := strings.ToLower(u.Hostname())
		if host == "localhost" || host == "127.0.0.1" || host == "::1" {
			return u.String()
		}
	}
	return ""
}

func effectiveOpenAIState(st Settings) ProviderOAuthState {
	oa := st.OpenAIAuth
	if strings.TrimSpace(oa.State) == "" {
		oa.State = "signed-out"
	}
	return oa
}

func effectiveACPAccounts(st Settings, s *Shell) []AntigravityACPAccount {
	now := time.Now()
	accs := append([]AntigravityACPAccount(nil), st.AntigravityACP.Accounts...)
	hasGlobal := false
	for i := range accs {
		if len(accs[i].Quota) > 0 {
			valid := filterValidQuotaBuckets(accs[i].Quota, now)
			accs[i].Quota = valid
			if len(valid) > 0 {
				accs[i].QuotaPct = lowestRemainingPct(valid)
			} else {
				accs[i].QuotaPct = 0
			}
		}
		if accs[i].IsGlobal || accs[i].ID == "global" {
			accs[i].IsGlobal = true
			if accs[i].ID == "" {
				accs[i].ID = "global"
			}
			if accs[i].Label == "" {
				accs[i].Label = s.tr("默认全局账号", "Global account")
			}
			if accs[i].State == "" {
				accs[i].State = "signed-out"
			}
			hasGlobal = true
		} else if accs[i].State == "" {
			accs[i].State = "signed-out"
		}
	}
	if !hasGlobal {
		global := AntigravityACPAccount{
			ID:       "global",
			Label:    s.tr("默认全局账号", "Global account"),
			State:    "signed-out",
			IsGlobal: true,
		}
		accs = append([]AntigravityACPAccount{global}, accs...)
	}
	return accs
}

func (s *Shell) openCustomProviderDraft(existing *CustomProviderConfig) {
	p := providerUI(s)
	p.probeResult = nil
	p.draftConfirmDel = false
	p.draftNotice = ""
	p.draftError = ""
	p.draftShowKey = false
	p.draftKeyCleared = false
	p.draftNewModelRsn = false
	s.setStr("prov:custom:newmodel", &p.draftNewModelID, "")
	s.setStr("prov:custom:newctx", &p.draftNewModelCtx, "")

	if existing == nil {
		p.page = "custom:new"
		p.draftEditingID = ""
		p.draftProtocol = "openai-completions"
		p.draftModels = nil
		s.setStr("prov:custom:id", &p.draftID, "")
		s.setStr("prov:custom:name", &p.draftDisplayName, "")
		s.setStr("prov:custom:url", &p.draftBaseURL, "")
		s.setStr("prov:custom:key", &p.draftAPIKey, "")
	} else {
		p.page = "custom:" + existing.ID
		p.draftEditingID = existing.ID
		proto := existing.Protocol
		if proto == "" {
			proto = "openai-completions"
		}
		p.draftProtocol = proto
		p.draftModels = append([]CustomProviderModel(nil), existing.Models...)
		s.setStr("prov:custom:id", &p.draftID, existing.ID)
		s.setStr("prov:custom:name", &p.draftDisplayName, existing.DisplayName)
		s.setStr("prov:custom:url", &p.draftBaseURL, existing.BaseURL)
		s.setStr("prov:custom:key", &p.draftAPIKey, "")
	}
	s.invalidate()
}

func (s *Shell) providersSummarySubtitle(st Settings) string {
	connected := 0
	if s.hasDeepSeekConfigured(st) {
		connected++
	}
	if effectiveOpenAIState(st).State == "connected" {
		connected++
	}
	for _, a := range st.AntigravityACP.Accounts {
		if a.State == "connected" {
			connected++
			break
		}
	}
	for _, spec := range builtinKeySpecs {
		if normalizeAPIKeys(spec.get(st)) != "" {
			connected++
		}
	}
	customN := len(st.CustomProviders)
	return fmt.Sprintf(
		s.tr("%d 个已就绪 · %d 个自定义 API（OpenAI / Antigravity / API Key）", "%d connected · %d custom APIs (OpenAI / Antigravity / API keys)"),
		connected+customN, customN,
	)
}

// renderProvidersSettingCard is the Setting Item "providers" entry point used in
// both Board Settings -> Models and floating tear-out cards.
func (s *Shell) renderProvidersSettingCard(host SurfaceHost) {
	p := providerUI(s)
	if p.page == providerClaudeSub || p.page == providerCopilot {
		p.page = ""
	}
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}

	detail := func() {
		switch {
		case p.page == "deepseek":
			s.renderDeepSeekProviderView(st, p)
		case p.page == "custom:new" || strings.HasPrefix(p.page, "custom:"):
			s.renderCustomProviderEditor(st, p)
		case p.page == "openai-auth":
			s.renderOpenAIAuthView(st, p)
		case p.page == "antigravity-acp":
			s.renderAntigravityACPView(st, p)
		default:
			if !s.renderProviderExtraPage(st, p) {
				s.renderProvidersOverview(st, p, host)
			}
		}
	}
	if !inSettingsKit() || host != HostBoard {
		s.renderSettingCardChrome("providers", "c-set-providers", host, detail)
		return
	}
	// Settings → 模型: Alma's split. A 208px list card of every provider
	// beside the selected provider's detail card; with none selected the
	// detail card says what the list is for.
	ui.Row().Key("c-set-providers").Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(sgCardGap)).Children(func() {
		ui.Column().Key("prov-split-list").Style(
			sgCardBoxStyle(false), style.Width(sgProvListW), style.NoShrink(true), style.Padding(6), style.Gap(1),
		).Children(func() {
			provListCompact = true
			defer func() { provListCompact = false }()
			withContainerDepth(1, func() { s.renderProvidersOverview(st, p, host) })
		})
		ui.Column().Key("prov-split-detail").Style(
			sgCardBoxStyle(s.isSettingHighlighted("providers") || s.isSettingHighlighted("api-key")),
			style.Grow(1), style.MinWidth(0), style.Padding(sgCardPadY, sgCardPadX), style.Gap(sgStackY),
		).Children(func() {
			withContainerDepth(1, func() {
				if p.page != "" {
					detail()
					return
				}
				ui.Row().Style(style.Align(style.Center), style.Gap(sgRowGapX)).Children(func() {
					sgRowText(s.tr("模型服务商与认证", "Model Providers & Auth"),
						s.tr("管理 API 密钥、订阅登录（OpenAI / Antigravity）、自定义 API 与网络代理。", "Manage API keys, subscription sign-ins (OpenAI / Antigravity), Custom APIs and the network proxy."))
					s.consolePrimaryBtn("prov-add-custom", s.tr("+ 自定义 API", "+ Custom API"), func() {
						s.openCustomProviderDraft(nil)
					})
				})
				sgRuleLine()
				ui.Text(s.tr("从左侧选择一个服务商，查看或修改它的密钥、登录状态与模型。", "Pick a provider on the left to see or change its key, sign-in and models.")).
					Style(style.FontSize(sgTextDesc), style.LineHeight(1.45), style.TextColor(theme.Ink3))
			})
		})
	})
}

// sgProvListW is the provider list card's width in the 模型 page's split.
const sgProvListW = 244

// provListCompact is on while renderProvidersOverview draws the split's
// narrow list card: rows are one line (monogram, name, a status dot) and
// the overview's own heading is left to the detail card.
var provListCompact bool

// ==================== 1. PROVIDERS OVERVIEW LIST ====================

func (s *Shell) renderProvidersOverview(st Settings, p *providerUIState, host SurfaceHost) {
	lk := curLook()
	compact := provListCompact

	if !compact {
		s.renderProvidersOverviewHead(host)
	}

	renderProvRow := func(r provRowSpec) {
		if compact {
			s.renderProviderCompactRow(r, p)
			return
		}
		s.consoleRow(r.key, r.onClick, func() {
			ui.Box().Style(
				style.Width(32), style.Height(32), style.Radius(lk.RInner),
				style.Background(lk.TonalBg), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
			).Children(func() {
				ui.Text(r.monogram).Style(style.FontSize(12.5), style.FontWeight(700), style.TextColor(lk.TonalFg), style.SingleLine(true))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Text(r.title).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					s.consolePill(r.badgeText, r.badgeBg, r.badgeFg)
				})
				ui.Text(r.subtitle).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3), style.SingleLine(true))
			})
			if r.extraMeta != "" && host == HostBoard {
				ui.Text(r.extraMeta).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.NoShrink(true))
			}
			ui.Icon(lucide.ChevronRight()).Style(style.FontSize(15), style.TextColor(theme.Ink3), style.NoShrink(true))
		}).Role(ui.RoleButton).Label(r.title)
	}

	// Row 1: DeepSeek API (built-in)
	dsBadge, dsBg, dsFg := s.tr("未配置", "Needs key"), theme.SurfaceContainer, theme.Ink2
	dsSub := "api.deepseek.com · OpenAI Chat Completions"
	if s.hasDeepSeekConfigured(st) {
		dsBadge, dsBg, dsFg = s.tr("已配置", "Configured"), theme.OkBg, theme.OkFg
		if m := maskAPIKey(st.DeepSeekAPIKey); m != "" {
			dsSub = m + " · api.deepseek.com"
		}
	}

	// Row 2: OpenAI Auth (ChatGPT Plan OAuth)
	oa := effectiveOpenAIState(st)
	oaBadge, oaBg, oaFg := openAIStatePill(s, oa.State)
	oaSub := s.tr("ChatGPT Plan OAuth · 浏览器一键授权", "ChatGPT Plan OAuth · Sign in via browser")
	if oa.AccountEmail != "" {
		oaSub = oa.AccountEmail
		if oa.AccountName != "" {
			oaSub = oa.AccountName + " · " + oa.AccountEmail
		}
	}
	oaMeta := ""
	if len(oa.Models) > 0 {
		oaMeta = fmt.Sprintf(s.tr("%d 模型", "%d models"), len(oa.Models))
	}

	// Row 3: Antigravity ACP (Google Auth)
	accs := effectiveACPAccounts(st, s)
	acpConnected := 0
	var firstEmail string
	acpModelCount := 0
	for _, a := range accs {
		if a.State == "connected" {
			acpConnected++
			if firstEmail == "" {
				firstEmail = a.Email
			}
			acpModelCount += len(a.Models)
		}
	}
	acpBadge, acpBg, acpFg := s.tr("未登录", "Signed out"), theme.SurfaceContainer, theme.Ink2
	acpSub := s.tr("Google 账号 OAuth 认证 · 支持全局与多命名账号", "Google account OAuth · Global & named accounts")
	if acpConnected > 0 {
		acpBadge = fmt.Sprintf(s.tr("已连接 %d 账号", "%d connected"), acpConnected)
		acpBg, acpFg = theme.OkBg, theme.OkFg
		if firstEmail != "" {
			acpSub = firstEmail + fmt.Sprintf(s.tr(" · 共 %d 个账号配置", " · %d account(s)"), len(accs))
		}
	} else if len(p.acpChallenges) > 0 {
		acpBadge, acpBg, acpFg = s.tr("授权中…", "Signing in…"), lk.Accent.Container, lk.Accent.OnContainer
	}
	acpMeta := ""
	if acpModelCount > 0 {
		acpMeta = fmt.Sprintf(s.tr("%d 模型", "%d models"), acpModelCount)
	}

	rows := []provRowSpec{
		{
			key: "prov-row-deepseek", monogram: "DS", title: "DeepSeek API",
			subtitle: dsSub, badgeText: dsBadge, badgeBg: dsBg, badgeFg: dsFg,
			extraMeta: fmt.Sprintf(s.tr("%d 模型", "%d models"), len(deepSeekBuiltinModels)),
			onClick: func() {
				p.page = "deepseek"
				p.dsNotice = ""
				p.dsError = ""
				p.dsShowKey = false
				s.setStr("prov:ds:key", &p.dsKeyDraft, "")
				s.invalidate()
			},
		},
		{
			key: "prov-row-openai-auth", monogram: "OA",
			title:    s.tr("OpenAI Auth（ChatGPT Plan）", "OpenAI Auth (ChatGPT Plan)"),
			subtitle: oaSub, badgeText: oaBadge, badgeBg: oaBg, badgeFg: oaFg, extraMeta: oaMeta,
			onClick: func() {
				p.page = "openai-auth"
				p.openAINotice = ""
				p.openAIError = ""
				p.openAIConfirmOut = false
				s.invalidate()
			},
		},
		{
			key: "prov-row-antigravity-acp", monogram: "AG",
			title:    s.tr("Antigravity ACP（Google Auth）", "Antigravity ACP (Google Auth)"),
			subtitle: acpSub, badgeText: acpBadge, badgeBg: acpBg, badgeFg: acpFg, extraMeta: acpMeta,
			onClick: func() {
				p.page = "antigravity-acp"
				p.acpNotice = ""
				p.acpError = ""
				p.acpConfirmOutID = ""
				p.acpConfirmDelID = ""
				p.acpAddingProfile = false
				cmd := strings.TrimSpace(st.AntigravityACP.Command)
				if cmd == "" {
					cmd = "agy"
				}
				args := strings.TrimSpace(st.AntigravityACP.Args)
				if args == "" {
					args = "acp"
				}
				s.setStr("prov:acp:cmd", &p.acpCmdDraft, cmd)
				s.setStr("prov:acp:args", &p.acpArgsDraft, args)
				p.acpAdvancedSynced = true
				s.invalidate()
				// Quota comes from `agy usage`, a subprocess: read it in the background.
				s.refreshAntigravityQuotas()
			},
		},
	}
	rows = append(rows, s.providerExtraRows(st, p)...)

	s.consoleList("prov-builtin-list", len(rows), func(i int) {
		renderProvRow(rows[i])
	})

	// Custom API providers section
	if len(st.CustomProviders) > 0 {
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(lk.Divider), style.Margin(2, 0))
		ui.Text(fmt.Sprintf(s.tr("已添加的自定义 API (%d)", "Custom API Providers (%d)"), len(st.CustomProviders))).
			Style(style.FontSize(lk.Type.Caption), style.FontWeight(600), style.TextColor(theme.Ink3))
		s.consoleList("prov-custom-list", len(st.CustomProviders), func(i int) {
			cp := st.CustomProviders[i]
			title := strings.TrimSpace(cp.DisplayName)
			if title == "" {
				title = cp.ID
			}
			protoMeta := providerProtocolMeta(cp.Protocol)
			badge := protoMeta.ShortLabel
			sub := cp.BaseURL
			if m := maskAPIKey(cp.APIKey); m != "" {
				sub = m + " · " + cp.BaseURL
			}
			mono := strings.ToUpper(cp.ID)
			if rs := []rune(mono); len(rs) > 2 {
				mono = string(rs[:2])
			}
			renderProvRow(provRowSpec{
				key: "prov-row-custom-" + cp.ID, monogram: mono, title: title, subtitle: sub,
				badgeText: badge, badgeBg: lk.TonalBg, badgeFg: theme.Ink2,
				extraMeta: fmt.Sprintf(s.tr("%d 模型", "%d models"), len(cp.Models)),
				onClick: func() {
					copyCP := cp
					s.openCustomProviderDraft(&copyCP)
				},
			})
		})
	}
}

// renderProvidersOverviewHead is the overview's heading and "+ 自定义 API".
func (s *Shell) renderProvidersOverviewHead(host SurfaceHost) {
	lk := curLook()
	ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			if host != HostFloatingCard {
				ui.Text(s.tr("模型服务商与认证", "Model Providers & Auth")).Style(style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink))
			}
			ui.Text(s.tr("管理 API 密钥、订阅登录（OpenAI / Antigravity）、自定义 API 与网络代理。", "Manage API keys, subscription sign-ins (OpenAI / Antigravity), Custom APIs and the network proxy.")).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))
		})
		s.consolePrimaryBtn("prov-add-custom", s.tr("+ 自定义 API", "+ Custom API"), func() {
			s.openCustomProviderDraft(nil)
		})
	})
}

// renderProviderCompactRow is one provider in the split's 208px list card:
// rendered with Quiet-M3E MD3 SecContainer capsule indicator when active.
func (s *Shell) renderProviderCompactRow(r provRowSpec, p *providerUIState) {
	lk := curLook()
	id := strings.TrimPrefix(r.key, "prov-row-")
	active := p.page != "" && (p.page == id || "custom-"+strings.TrimPrefix(p.page, "custom:") == id)
	bg, hover := style.Transparent, theme.SurfaceHigh
	fg, fw := theme.Ink2, style.Weight(500)
	monoBg, monoFg := lk.TonalBg, lk.TonalFg
	if active {
		bg, hover = theme.SecContainer, theme.SecContainer
		fg, fw = theme.OnSecContainer, style.Weight(600)
		monoBg, monoFg = theme.SurfaceLowest.Alpha(0.82), theme.OnSecContainer
	}
	row := ui.Row().Key(r.key).Style(
		style.Width(style.Fill), style.Height(sgNavRowH), style.Padding(0, 10), style.Radius(999), style.Gap(8),
		style.Align(style.Center), style.Background(bg), style.Hover(style.Background(hover)), style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(r.title).Tooltip(r.badgeText + " · " + r.subtitle).Children(func() {
		ui.Box().Style(
			style.Width(22), style.Height(22), style.Radius(7), style.Background(monoBg),
			style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		).Children(func() {
			ui.Text(r.monogram).Style(style.FontSize(9.5), style.FontWeight(700), style.TextColor(monoFg), style.SingleLine(true))
		})
		ui.Text(r.title).Style(
			style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg),
			style.Grow(1), style.MinWidth(0), style.SingleLine(true),
		)
		if r.badgeBg == theme.OkBg {
			sgDot(theme.OkFg, 6)
		}
	})
	if r.onClick != nil {
		row.OnClick(r.onClick)
	}
}

// ==================== 1B. DEEPSEEK API SECONDARY PAGE ====================

func (s *Shell) renderDeepSeekProviderView(st Settings, p *providerUIState) {
	configured := s.hasDeepSeekConfigured(st)
	badgeText, badgeBg, badgeFg := s.tr("未配置", "Needs key"), theme.SurfaceLowest, theme.Ink3
	if configured {
		badgeText, badgeBg, badgeFg = s.tr("已配置", "Configured"), theme.OkBg, theme.OkFg
	}

	ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
		s.consoleGhostBtn("prov-ds-back", s.tr("← 返回服务商", "← Providers"), func() {
			p.page = ""
			p.dsNotice = ""
			p.dsError = ""
			s.invalidate()
		})
		ui.Spacer()
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Text("DeepSeek API").Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
			s.consolePill(badgeText, badgeBg, badgeFg)
		})
	})

	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

	keySig := s.strSig("prov:ds:key", &p.dsKeyDraft)
	saveKey := func() {
		v := strings.TrimSpace(keySig.Peek())
		if v == "" {
			p.dsError = s.tr("请输入新的 DeepSeek API 密钥", "Please enter a DeepSeek API key")
			s.invalidate()
			return
		}
		p.dsError = ""
		s.SaveAPIKey(v)
		if s.onKey != nil {
			if err := s.onKey(v); err != nil {
				p.dsError = err.Error()
				s.invalidate()
				return
			}
			s.completeProviderSetup("deepseek", true)
		}
		p.dsNotice = s.tr("已保存至 ~/.agent_lite/setting.json", "Saved to ~/.agent_lite/setting.json")
		s.setStr("prov:ds:key", &p.dsKeyDraft, "")
		s.recordSettingTouch("api-key")
		s.consoleToast(s.tr("已更新 DeepSeek API 密钥", "DeepSeek API key updated"))
		s.invalidate()
	}

	ui.Column().Style(
		style.Padding(13, 15), style.Radius(14), style.Gap(10),
		style.Background(theme.Paper2),
	).Children(func() {
		// Endpoint & Protocol info
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(s.tr("接口地址（Endpoint）", "Endpoint")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				ui.Text("https://api.deepseek.com · OpenAI Chat Completions").Style(style.FontSize(12), style.TextColor(theme.Ink3))
			})
			ui.Link(s.tr("获取密钥 ↗", "Get a key ↗"), "https://platform.deepseek.com/api_keys").Style(style.FontSize(11.5), style.FontWeight(500))
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		// API Key input with show/hide + save
		keyLabel := s.tr("API 密钥（明文保存于 ~/.agent_lite/setting.json）", "API Key (stored in ~/.agent_lite/setting.json)")
		if m := maskAPIKey(st.DeepSeekAPIKey); m != "" {
			keyLabel = s.tr("API 密钥（当前：", "API Key (current: ") + m + s.tr("）", ")")
		}
		ui.Column().Style(style.Gap(5)).Children(func() {
			ui.Text(keyLabel).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				s.bindInput("prov:ds:key", &p.dsKeyDraft, func(string) {
					p.dsError = ""
				}).Password(!p.dsShowKey).Placeholder("sk-…").OnSubmit(saveKey).
					Key("prov-ds-key-in").Label(s.tr("DeepSeek API 密钥", "DeepSeek API key")).
					Style(style.Grow(1), s.consoleInputStyle())
				eyeLbl := s.tr("显示", "Show")
				if p.dsShowKey {
					eyeLbl = s.tr("隐藏", "Hide")
				}
				s.consoleQuietBtn("prov-ds-key-eye", eyeLbl, func() {
					p.dsShowKey = !p.dsShowKey
					s.invalidate()
				})
				s.consolePrimaryBtn("prov-ds-key-save", s.tr("保存", "Save"), saveKey)
			})
		})

		// Built-in DeepSeek models list
		ui.Column().Style(style.Gap(5)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("内置模型 (%d)", "Built-in Models (%d)"), len(deepSeekBuiltinModels))).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, m := range deepSeekBuiltinModels {
					s.consolePill(m, theme.SurfaceLowest, theme.Ink2)
				}
			})
		})

		if p.dsNotice != "" {
			ui.Text(p.dsNotice).Style(style.FontSize(11.5), style.TextColor(theme.OkFg))
		}
		if p.dsError != "" {
			ui.Text(p.dsError).Style(style.FontSize(11.5), style.TextColor(theme.ErrFg))
		}
	})
}

// ==================== 2. CUSTOM API EDITOR (DS-BOT PARITY) ====================

func (s *Shell) renderCustomProviderEditor(st Settings, p *providerUIState) {
	s.renderCustomProviderEditorBody(st, p, true)
}

func (s *Shell) renderCustomProviderEditorBody(st Settings, p *providerUIState, showHeader bool) {
	accent := s.consoleAccent()
	creating := p.draftEditingID == ""
	var existing *CustomProviderConfig
	if !creating {
		for i := range st.CustomProviders {
			if st.CustomProviders[i].ID == p.draftEditingID {
				cp := st.CustomProviders[i]
				existing = &cp
				break
			}
		}
	}

	protoMeta := providerProtocolMeta(p.draftProtocol)

	if showHeader {
		// Top breadcrumb bar
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			s.consoleGhostBtn("prov-custom-back", s.tr("← 返回服务商", "← Providers"), func() {
				p.page = ""
				p.draftError = ""
				p.draftNotice = ""
				p.probeResult = nil
				s.invalidate()
			})
			ui.Spacer()
			title := s.tr("新建自定义 API", "Add Custom API")
			if !creating {
				title = s.tr("编辑自定义 API · ", "Edit Custom API · ") + p.draftEditingID
			}
			ui.Text(title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
	}

	// Provider ID + Display Name row
	idVal := strings.TrimSpace(s.strSig("prov:custom:id", &p.draftID).Peek())
	badID := creating && idVal != "" && !providerRouteIDRe.MatchString(idVal)
	// A built-in provider ID ("openai", "anthropic", "openrouter", …) would shadow pi-go's
	// own provider and its sign-in.
	reservedID := creating && idVal != "" && ai.IsReservedProviderID(idVal)
	dupID := false
	if creating && idVal != "" {
		for _, cp := range st.CustomProviders {
			if cp.ID == idVal {
				dupID = true
				break
			}
		}
	}

	ui.Row().Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Text(s.tr("服务商 ID *", "Provider ID *")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
			if creating {
				s.bindInput("prov:custom:id", &p.draftID, func(string) {
					p.draftError = ""
					s.invalidate()
				}).Placeholder("my-gateway").Key("prov-in-id").Label(s.tr("服务商 ID", "Provider ID")).
					Style(style.Width(style.Fill), s.consoleInputStyle())
			} else {
				ui.Box().Style(style.Width(style.Fill), style.Padding(7, 10), style.Radius(10), style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
					ui.Text(p.draftEditingID).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
				})
			}
			if badID {
				ui.Text(s.tr("仅支持小写字母、数字、- 和 _，且以字母或数字开头", "Use lowercase letters, digits, - or _")).Style(style.FontSize(10.5), style.TextColor(theme.ErrFg))
			} else if reservedID {
				ui.Text(s.tr("该 ID 是内置服务商的保留名称，请换一个（如 my-", "This ID is reserved for a built-in provider; pick another (e.g. my-")+idVal+s.tr("）", ")")).Style(style.FontSize(10.5), style.TextColor(theme.ErrFg))
			} else if dupID {
				ui.Text(s.tr("该服务商 ID 已存在", "Provider ID already exists")).Style(style.FontSize(10.5), style.TextColor(theme.ErrFg))
			}
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Text(s.tr("显示名称（可选）", "Display Name (optional)")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
			s.bindInput("prov:custom:name", &p.draftDisplayName, nil).
				Placeholder(s.tr("如：公司内网网关 / OpenRouter", "e.g. Company Gateway")).
				Key("prov-in-name").Label(s.tr("显示名称", "Display Name")).
				Style(style.Width(style.Fill), s.consoleInputStyle())
		})
	})

	// Protocol 4-way segmented selector (DS-Bot PROTOCOL_NAMES)
	ui.Column().Style(style.Gap(5)).Children(func() {
		ui.Text(s.tr("协议类型（Protocol）", "Protocol")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
		ui.Row().Style(style.Padding(3), style.Gap(3), style.Radius(12), style.Background(theme.SurfaceContainer), style.Wrap(true)).Children(func() {
			for _, opt := range providerProtocolOptions {
				opt := opt
				active := p.draftProtocol == opt.ID
				bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
				if active {
					bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
				}
				ui.Row().Key("prov-proto-"+opt.ID).Style(
					style.Height(26), style.Padding(0, 10), style.Radius(9), style.Align(style.Center),
					style.Background(bg), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(opt.FullLabel).Children(func() {
					ui.Text(opt.ShortLabel).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
				}).OnClick(func() {
					p.draftProtocol = opt.ID
					p.probeResult = nil
					s.invalidate()
				})
			}
		})
	})

	// Endpoint BaseURL
	ui.Column().Style(style.Gap(4)).Children(func() {
		ui.Text(s.tr("接口地址（Endpoint / BaseURL）*", "Endpoint (BaseURL) *")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
		s.bindInput("prov:custom:url", &p.draftBaseURL, func(string) {
			p.draftError = ""
			s.invalidate()
		}).Placeholder(protoMeta.EndpointPh).Key("prov-in-url").Label(s.tr("接口地址", "Endpoint")).
			Style(style.Width(style.Fill), s.consoleInputStyle())
	})

	// API Key with show/hide eye toggle + masked preview + clear
	ui.Column().Style(style.Gap(4)).Children(func() {
		keyLabel := s.tr("API 密钥（可选，部分本地网关免密钥；多个密钥用逗号分隔，自动故障转移）", "API Key (optional for local gateways; separate several keys with commas for failover)")
		if existing != nil && strings.TrimSpace(existing.APIKey) != "" && !p.draftKeyCleared {
			keyLabel = s.tr("API 密钥（已保存：", "API Key (saved: ") + maskAPIKeys(existing.APIKey) + s.tr("，留空保持不变）", ", leave blank to keep)")
		}
		ui.Text(keyLabel).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			s.bindInput("prov:custom:key", &p.draftAPIKey, func(v string) {
				if strings.TrimSpace(v) != "" {
					p.draftKeyCleared = false
				}
			}).Password(!p.draftShowKey).Placeholder("sk-…").Key("prov-in-key").Label("API Key").
				Style(style.Grow(1), s.consoleInputStyle())
			eyeLbl := s.tr("显示", "Show")
			if p.draftShowKey {
				eyeLbl = s.tr("隐藏", "Hide")
			}
			s.consoleQuietBtn("prov-key-eye", eyeLbl, func() {
				p.draftShowKey = !p.draftShowKey
				s.invalidate()
			})
			if existing != nil && strings.TrimSpace(existing.APIKey) != "" && !p.draftKeyCleared {
				s.consoleGhostBtn("prov-key-clear", s.tr("清除", "Clear"), func() {
					p.draftKeyCleared = true
					s.setStr("prov:custom:key", &p.draftAPIKey, "")
					s.invalidate()
				})
			}
		})
	})

	// Test Connection & Discover Models bar
	buildDraftConfig := func() CustomProviderConfig {
		effID := idVal
		if !creating {
			effID = p.draftEditingID
		}
		effKey := normalizeAPIKeys(s.strSig("prov:custom:key", &p.draftAPIKey).Peek())
		if effKey == "" && existing != nil && !p.draftKeyCleared {
			effKey = existing.APIKey
		}
		return CustomProviderConfig{
			ID:          effID,
			DisplayName: strings.TrimSpace(s.strSig("prov:custom:name", &p.draftDisplayName).Peek()),
			Protocol:    p.draftProtocol,
			BaseURL:     strings.TrimSpace(s.strSig("prov:custom:url", &p.draftBaseURL).Peek()),
			APIKey:      effKey,
			Models:      append([]CustomProviderModel(nil), p.draftModels...),
			Enabled:     true,
		}
	}

	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
		// Both buttons reach the provider over the network, so they run off the main thread
		// and the window stays responsive however slow the endpoint is.
		s.consoleQuietBtn("prov-test-conn", p.busyLabel("custom-test", s.tr("测试连接", "Test connection"), s.tr("测试中…", "Testing…")), func() {
			cfg := buildDraftConfig()
			if cfg.BaseURL == "" {
				p.probeResult = &ProviderProbeResult{OK: false, Error: s.tr("请先填写接口地址（Endpoint）", "Enter the endpoint first")}
				s.invalidate()
				return
			}
			bridge := s.ensureProviderBridge()
			firstModel := ""
			if len(cfg.Models) > 0 {
				firstModel = cfg.Models[0].ID
			}
			s.providerAsync("custom-test", func() func() {
				res := bridge.TestCustomProvider(cfg, firstModel)
				return func() { p.probeResult = &res }
			})
		})
		s.consoleQuietBtn("prov-discover-models", p.busyLabel("custom-discover", s.tr("拉取远程模型", "Fetch models"), s.tr("拉取中…", "Fetching…")), func() {
			cfg := buildDraftConfig()
			if cfg.BaseURL == "" {
				p.probeResult = &ProviderProbeResult{OK: false, Error: s.tr("请先填写接口地址（Endpoint）", "Enter the endpoint first")}
				s.invalidate()
				return
			}
			bridge := s.ensureProviderBridge()
			editing := p.page
			s.providerAsync("custom-discover", func() func() {
				list, err := bridge.DiscoverCustomModels(cfg)
				return func() {
					if p.page != editing {
						return // the editor was closed or reopened for another provider
					}
					if err != nil {
						p.probeResult = &ProviderProbeResult{OK: false, Error: err.Error()}
						return
					}
					added := 0
					seen := map[string]bool{}
					for _, m := range p.draftModels {
						seen[m.ID] = true
					}
					for _, m := range list {
						if !seen[m.ID] {
							p.draftModels = append(p.draftModels, m)
							seen[m.ID] = true
							added++
						}
					}
					p.probeResult = &ProviderProbeResult{OK: true, Models: list, Error: fmt.Sprintf(s.tr("已发现 %d 个模型，新增 %d 个", "Found %d models, added %d"), len(list), added)}
				}
			})
		})
	})

	if p.probeResult != nil {
		bg, fg := theme.OkBg, theme.OkFg
		msg := p.probeResult.Error
		if !p.probeResult.OK {
			bg, fg = theme.ErrBg, theme.ErrFg
		} else if p.probeResult.Pending {
			bg, fg = accent.Container, accent.OnContainer
		} else if msg == "" {
			msg = fmt.Sprintf(s.tr("连接正常 · %dms", "Connected · %dms"), p.probeResult.LatencyMs)
		}
		ui.Row().Key("prov-probe-banner").Style(
			style.Padding(8, 11), style.Radius(10), style.Gap(8), style.Align(style.Center), style.Background(bg),
		).Children(func() {
			ui.Text(msg).Style(style.Grow(1), style.FontSize(11.5), style.TextColor(fg), style.LineHeight(1.4))
			s.consoleGhostBtn("prov-probe-dismiss", "×", func() {
				p.probeResult = nil
				s.invalidate()
			})
		})
	}

	// ModelsEditor (DS-Bot parity)
	ui.Column().Style(
		style.Padding(11, 13), style.Radius(12), style.Gap(8),
		style.Background(theme.Paper2),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("模型列表 (%d) *", "Models (%d) *"), len(p.draftModels))).
				Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			ui.Text(s.tr("输入模型 ID 回车添加", "Enter model ID to add")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		})

		addModelFn := func() {
			mid := strings.TrimSpace(s.strSig("prov:custom:newmodel", &p.draftNewModelID).Peek())
			if mid == "" {
				return
			}
			for _, m := range p.draftModels {
				if m.ID == mid {
					p.draftError = s.tr("模型已存在：", "Model already listed: ") + mid
					s.invalidate()
					return
				}
			}
			// A blank context field takes the window known for the model ID, and a model
			// known to reason starts with reasoning on; both stay editable in the list.
			ctxWin := 0
			if ctxK, _ := strconv.Atoi(strings.TrimSpace(s.strSig("prov:custom:newctx", &p.draftNewModelCtx).Peek())); ctxK > 0 {
				ctxWin = ctxK * 1000
			}
			added := discoveredModel(mid, "", ctxWin)
			added.Reasoning = added.Reasoning || p.draftNewModelRsn
			p.draftModels = append(p.draftModels, added)
			p.draftError = ""
			s.setStr("prov:custom:newmodel", &p.draftNewModelID, "")
			s.invalidate()
		}

		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			s.bindInput("prov:custom:newmodel", &p.draftNewModelID, nil).
				Placeholder(s.tr("模型 ID，如 gpt-4.1 / claude-sonnet-4-5 / qwen3-coder", "Model ID, e.g. gpt-4.1")).
				OnSubmit(addModelFn).
				Key("prov-in-model-id").Label(s.tr("新模型 ID", "New model ID")).
				Style(style.Grow(1), s.consoleInputStyle())
			s.bindInput("prov:custom:newctx", &p.draftNewModelCtx, nil).
				Placeholder(s.tr("自动", "auto")).Key("prov-in-model-ctx").Label(s.tr("上下文(K)", "Context (K)")).
				Style(style.Width(58), s.consoleInputStyle())
			rsnBg, rsnFg := theme.SurfaceLowest, theme.Ink2
			if p.draftNewModelRsn {
				rsnBg, rsnFg = accent.Container, accent.OnContainer
			}
			ui.Row().Key("prov-in-model-rsn").Style(
				style.Height(30), style.Padding(0, 9), style.Radius(9), style.Align(style.Center),
				style.Background(rsnBg), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("支持思考", "Reasoning")).Children(func() {
				ui.Text(s.tr("思考", "Think")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(rsnFg))
			}).OnClick(func() {
				p.draftNewModelRsn = !p.draftNewModelRsn
				s.invalidate()
			})
			s.consoleQuietBtn("prov-add-model-btn", s.tr("+ 添加", "+ Add"), addModelFn)
		})

		if len(p.draftModels) == 0 {
			ui.Text(s.tr("尚未添加模型，请至少添加 1 个模型 ID 后保存。", "Add at least one model ID before saving.")).
				Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		} else {
			for idx, m := range p.draftModels {
				idx, m := idx, m
				ui.Row().Key("prov-mrow-"+m.ID).Style(
					style.Padding(7, 10), style.Radius(9), style.Gap(8), style.Align(style.Center),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					ui.Text(m.ID).Style(style.Grow(1), style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
					if m.ContextWindow > 0 {
						s.consolePill(fmt.Sprintf("%dK", m.ContextWindow/1000), theme.Paper2, theme.Ink3)
					}
					tBg, tFg := theme.Paper2, theme.Ink3
					if m.Reasoning {
						tBg, tFg = accent.Container, accent.OnContainer
					}
					ui.Row().Key("prov-mrsn-"+m.ID).Style(
						style.Height(22), style.Padding(0, 8), style.Radius(999), style.Align(style.Center),
						style.Background(tBg), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("切换思考", "Toggle reasoning")).Children(func() {
						ui.Text(s.tr("思考", "Reasoning")).Style(style.FontSize(10.5), style.TextColor(tFg))
					}).OnClick(func() {
						p.draftModels[idx].Reasoning = !p.draftModels[idx].Reasoning
						s.invalidate()
					})
					s.consoleGhostBtn("prov-mdel-"+m.ID, "×", func() {
						p.draftModels = append(p.draftModels[:idx], p.draftModels[idx+1:]...)
						s.invalidate()
					})
				})
			}
		}
	})

	// Validation summary & DS-Bot SaveBar
	urlVal := strings.TrimSpace(s.strSig("prov:custom:url", &p.draftBaseURL).Peek())
	var missing []string
	if creating && idVal == "" {
		missing = append(missing, s.tr("服务商 ID", "Provider ID"))
	}
	if urlVal == "" {
		missing = append(missing, s.tr("接口地址", "Endpoint"))
	}
	if len(p.draftModels) == 0 {
		missing = append(missing, s.tr("至少 1 个模型", "At least 1 model"))
	}
	canSave := len(missing) == 0 && !badID && !dupID && !reservedID

	if p.draftError != "" {
		ui.Text(p.draftError).Style(style.FontSize(11.5), style.TextColor(theme.ErrFg))
	}
	if p.draftNotice != "" {
		ui.Text(p.draftNotice).Style(style.FontSize(11.5), style.TextColor(theme.OkFg))
	}

	ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Padding(4, 0, 0, 0)).Children(func() {
		if !creating {
			if p.draftConfirmDel {
				ui.Text(s.tr("确认移除？", "Remove?")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.ErrFg))
				s.consoleQuietBtn("prov-del-keep", s.tr("保留", "Keep"), func() {
					p.draftConfirmDel = false
					s.invalidate()
				})
				ui.Row().Key("prov-del-confirm").Style(
					style.Height(30), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
					style.Background(theme.ErrBg), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("确认移除", "Confirm remove")).Children(func() {
					ui.Text(s.tr("确认移除", "Remove")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.ErrFg))
				}).OnClick(func() {
					target := p.draftEditingID
					if s.settings != nil {
						s.settings.update(func(x *Settings) {
							out := make([]CustomProviderConfig, 0, len(x.CustomProviders))
							for _, item := range x.CustomProviders {
								if item.ID != target {
									out = append(out, item)
								}
							}
							x.CustomProviders = out
						})
					}
					s.syncCustomProvidersToBackend()
					p.page = ""
					p.draftConfirmDel = false
					s.consoleToast(s.tr("已移除自定义服务商：", "Removed custom provider: ") + target)
					s.invalidate()
				})
			} else {
				s.consoleGhostBtn("prov-del-arm", s.tr("移除服务商", "Remove provider"), func() {
					p.draftConfirmDel = true
					s.invalidate()
				})
			}
		} else if len(missing) > 0 {
			ui.Text(s.tr("缺少：", "Missing: ")+strings.Join(missing, "、")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		}
		ui.Spacer()
		s.consoleQuietBtn("prov-save-discard", s.tr("放弃", "Discard"), func() {
			if showHeader {
				p.page = ""
			} else {
				s.openCustomProviderDraft(nil)
			}
			p.draftError = ""
			p.probeResult = nil
			s.invalidate()
		})
		s.consolePrimaryBtn("prov-save-commit", s.tr("保存服务商", "Save provider"), func() {
			if reservedID {
				p.draftError = s.tr("服务商 ID 与内置服务商冲突：", "Provider ID is reserved for a built-in provider: ") + idVal
				s.invalidate()
				return
			}
			if !canSave {
				p.draftError = s.tr("请补全必填项：", "Please fill required fields: ") + strings.Join(missing, "、")
				s.invalidate()
				return
			}
			cfg := buildDraftConfig()
			if s.settings != nil {
				s.settings.update(func(x *Settings) {
					replaced := false
					for i := range x.CustomProviders {
						if x.CustomProviders[i].ID == cfg.ID {
							x.CustomProviders[i] = cfg
							replaced = true
							break
						}
					}
					if !replaced {
						x.CustomProviders = append(x.CustomProviders, cfg)
					}
				})
			}
			s.syncCustomProvidersToBackend()
			s.completeProviderSetup(cfg.ID, false)
			s.recordSettingTouch("providers")
			p.page = ""
			p.draftError = ""
			p.probeResult = nil
			s.consoleToast(s.tr("已保存自定义服务商：", "Saved custom provider: ") + cfg.ID)
			s.invalidate()
		})
	})
}

// ==================== 3. OPENAI AUTH (CHATGPT PLAN OAUTH, DS-BOT PARITY) ====================

func openAIStatePill(s *Shell, state string) (string, style.Color, style.Color) {
	accent := s.consoleAccent()
	switch state {
	case "connected":
		return s.tr("已连接", "Connected"), theme.OkBg, theme.OkFg
	case "signing-in":
		return s.tr("浏览器授权中…", "Signing in…"), accent.Container, accent.OnContainer
	case "plan-usage-off":
		return s.tr("未开启额度", "Plan usage off"), theme.SurfaceContainer, theme.Ink2
	case "needs-sign-in":
		return s.tr("需重新登录", "Needs sign-in"), theme.ErrBg, theme.ErrFg
	case "temporarily-unavailable":
		return s.tr("暂不可用", "Unavailable"), theme.ErrBg, theme.ErrFg
	default:
		return s.tr("未登录", "Signed out"), theme.SurfaceContainer, theme.Ink2
	}
}

func openAIStateHint(s *Shell, state string) string {
	switch state {
	case "signing-in":
		return s.tr("请在浏览器中完成 OpenAI / ChatGPT OAuth 授权登录…", "Complete OpenAI / ChatGPT sign-in in your browser…")
	case "connected":
		return s.tr("已通过 OpenAI Auth 连接，可使用订阅额度内的模型。", "Connected via OpenAI Auth. Subscription models are ready.")
	case "plan-usage-off":
		return s.tr("请开启 Plan 额度使用权限以加载可用模型。", "Enable plan usage to load your OpenAI models.")
	case "needs-sign-in":
		return s.tr("登录会话已过期或被撤销，请重新登录。", "Your session expired or was revoked. Sign in again.")
	case "temporarily-unavailable":
		return s.tr("OpenAI 认证服务暂时不可用，可直接重试而无需退出登录。", "Temporarily unavailable. Retry without signing out.")
	default:
		return s.tr("登录你的 OpenAI / ChatGPT 账号，无需手动管理 API Key。", "Sign in with your OpenAI / ChatGPT account — no manual API key required.")
	}
}

func (s *Shell) renderOpenAIAuthView(st Settings, p *providerUIState) {
	s.renderOpenAIAuthBody(st, p, true)
}

func (s *Shell) renderOpenAIAuthBody(st Settings, p *providerUIState, showHeader bool) {
	accent := s.consoleAccent()
	oa := effectiveOpenAIState(st)
	// Recover cleanly from a stale "signing-in" state if no live challenge exists.
	if oa.State == "signing-in" && p.openAIChallenge == nil && !p.busy["oa-signin"] {
		oa.State = "signed-out"
	}
	badgeText, badgeBg, badgeFg := openAIStatePill(s, oa.State)
	bridge := s.ensureProviderBridge()
	manualBridge, hasManualBridge := bridge.(openAIManualCallbackBridge)

	if showHeader {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			s.consoleGhostBtn("prov-oa-back", s.tr("← 返回服务商", "← Providers"), func() {
				p.page = ""
				p.openAIConfirmOut = false
				s.invalidate()
			})
			ui.Spacer()
			ui.Text(s.tr("OpenAI Auth · ChatGPT Plan", "OpenAI Auth · ChatGPT Plan")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
	}

	updateOA := func(next ProviderOAuthState) {
		if s.settings != nil {
			s.settings.update(func(x *Settings) { x.OpenAIAuth = next })
			syncProviderModelsToGlobalCatalog(s.settings.get())
		}
		s.refreshSetupAuthState()
		s.recordSettingTouch("providers")
		s.invalidate()
	}

	startSignIn := func(consent bool) {
		p.openAIError = ""
		p.openAINotice = ""
		p.openAIConfirmOut = false
		s.setStr("prov:oa:callback", &p.openAICallbackDraft, "")
		// Starting the sign-in binds a loopback listener and can wait seconds for it: off
		// the main thread.
		s.providerAsync("oa-signin", func() func() {
			next, ch, err := bridge.OpenAISignIn(consent)
			return func() {
				if err != nil {
					p.openAIChallenge = nil
					p.openAIError = err.Error()
					return
				}
				if next.State != "connected" && s.settings != nil && s.settings.get().OpenAIAuth.State == "connected" {
					return // the browser callback already completed the sign-in
				}
				if next.State == "connected" {
					p.openAIChallenge = nil
				} else if ch.State != "" {
					chCopy := ch
					p.openAIChallenge = &chCopy
				}
				updateOA(next)
				if next.State == "connected" {
					s.completeProviderSetup("openai-auth", false)
				}
			}
		})
	}

	// Account status card (DS-Bot ChatGPTControls parity)
	ui.Column().Style(
		style.Padding(13, 15), style.Radius(14), style.Gap(10),
		style.Background(theme.Paper2),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
				title := s.tr("OpenAI / ChatGPT 账号", "OpenAI / ChatGPT Account")
				if oa.AccountName != "" {
					title = oa.AccountName
				}
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
					s.consolePill(badgeText, badgeBg, badgeFg)
				})
				if oa.AccountEmail != "" {
					ui.Text(oa.AccountEmail).Style(style.FontSize(12), style.TextColor(theme.Ink2))
				}
				ui.Text(openAIStateHint(s, oa.State)).Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3))
				if oa.State == "connected" || oa.State == "plan-usage-off" {
					usageTxt := s.tr("Plan 额度使用：已开启", "Plan usage: enabled")
					if !oa.PlanUsage {
						usageTxt = s.tr("Plan 额度使用：未开启", "Plan usage: disabled")
					}
					if oa.LastCheckedAt != "" {
						usageTxt += " · " + oa.LastCheckedAt
					}
					ui.Text(usageTxt).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				}
			})

			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				switch oa.State {
				case "signed-out", "needs-sign-in":
					lbl := s.tr("使用 OpenAI 登录", "Sign in with OpenAI")
					if oa.State == "needs-sign-in" {
						lbl = s.tr("重新登录", "Sign in again")
					}
					s.consolePrimaryBtn("prov-oa-signin", p.busyLabel("oa-signin", lbl, s.tr("正在打开浏览器…", "Opening browser…")), func() { startSignIn(false) })
				case "signing-in":
					s.consoleQuietBtn("prov-oa-cancel", s.tr("取消", "Cancel"), func() {
						_ = bridge.OpenAICancelSignIn()
						p.openAIChallenge = nil
						s.setStr("prov:oa:callback", &p.openAICallbackDraft, "")
						next := oa
						next.State = "signed-out"
						updateOA(next)
					})
				case "plan-usage-off":
					s.consolePrimaryBtn("prov-oa-enable-plan", s.tr("启用 Plan 额度", "Enable plan usage"), func() { startSignIn(true) })
				case "temporarily-unavailable":
					s.consoleQuietBtn("prov-oa-retry", s.tr("重试", "Retry"), func() { startSignIn(oa.PlanUsage) })
				case "connected":
					s.consoleQuietBtn("prov-oa-refresh", p.busyLabel("oa-refresh", s.tr("刷新模型", "Refresh models"), s.tr("刷新中…", "Refreshing…")), func() {
						p.openAIError = ""
						s.providerAsync("oa-refresh", func() func() {
							models, err := bridge.OpenAIRefreshModels()
							return func() {
								if err != nil {
									p.openAIError = err.Error()
									return
								}
								next := oa
								if s.settings != nil {
									next = effectiveOpenAIState(s.settings.get())
								}
								if next.State != "connected" {
									return // signed out while the refresh was in flight
								}
								next.Models = models
								next.LastCheckedAt = time.Now().Format("15:04:05")
								p.openAINotice = fmt.Sprintf(s.tr("已同步 %d 个可用模型", "Synced %d available models"), len(models))
								updateOA(next)
							}
						})
					})
				}

				if oa.State != "signed-out" && oa.State != "signing-in" {
					if p.openAIConfirmOut {
						s.consoleQuietBtn("prov-oa-signout-keep", s.tr("取消", "Keep"), func() {
							p.openAIConfirmOut = false
							s.invalidate()
						})
						ui.Row().Key("prov-oa-signout-yes").Style(
							style.Height(30), style.Padding(0, 11), style.Radius(999), style.Align(style.Center),
							style.Background(theme.ErrBg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(s.tr("确认退出", "Confirm sign out")).Children(func() {
							ui.Text(s.tr("确认退出", "Sign out")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.ErrFg))
						}).OnClick(func() {
							p.openAIConfirmOut = false
							p.openAIChallenge = nil
							s.setStr("prov:oa:callback", &p.openAICallbackDraft, "")
							s.providerAsync("oa-signout", func() func() {
								next, err := bridge.OpenAISignOut()
								return func() {
									if err != nil {
										p.openAIError = err.Error()
										return
									}
									p.openAINotice = ""
									p.openAIError = ""
									s.leaveProviderModels(openAIAuthModeChatGPT, openAIAuthModeCodex)
									updateOA(next)
								}
							})
						})
					} else {
						s.consoleGhostBtn("prov-oa-signout", s.tr("退出登录", "Sign out"), func() {
							p.openAIConfirmOut = true
							s.invalidate()
						})
					}
				}
			})
		})

		// Official OAuth mode selector (Codex ChatGPT Plan vs ChatGPT Direct API) when signed out
		if hasManualBridge && (oa.State == "signed-out" || oa.State == "needs-sign-in") {
			curMode := manualBridge.OpenAIAuthMode()
			type modeOpt struct {
				id, label string
			}
			opts := []modeOpt{
				{openAIAuthModeCodex, s.tr("ChatGPT Plan（Codex OAuth）", "ChatGPT Plan (Codex)")},
				{openAIAuthModeChatGPT, s.tr("ChatGPT Direct API（动态 OAuth）", "ChatGPT Direct API")},
			}
			ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Text(s.tr("授权方式", "OAuth flow")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
				ui.Row().Style(style.Padding(3), style.Gap(3), style.Radius(10), style.Background(theme.SurfaceContainer)).Children(func() {
					for _, opt := range opts {
						opt := opt
						act := curMode == opt.id
						bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
						if act {
							bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
						}
						ui.Row().Key("prov-oa-mode-"+opt.id).Style(
							style.Height(24), style.Padding(0, 9), style.Radius(8), style.Align(style.Center),
							style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(opt.label).Children(func() {
							ui.Text(opt.label).Style(style.FontSize(11), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
						}).OnClick(func() {
							manualBridge.OpenAISetAuthMode(opt.id)
							p.openAIError = ""
							s.invalidate()
						})
					}
				})
			})
		}

		// Alma RemoteSignInDialog modal card: opens over the Settings page without
		// pushing the account card down, and supports both browser redirect and
		// manual callback URL / authorization code paste.
		if oa.State == "signing-in" && p.openAIChallenge != nil {
			chSnap := *p.openAIChallenge
			cancelOASignIn := func() {
				_ = bridge.OpenAICancelSignIn()
				p.openAIChallenge = nil
				s.setStr("prov:oa:callback", &p.openAICallbackDraft, "")
				next := oa
				next.State = "signed-out"
				updateOA(next)
			}
			var submitManualCallback func()
			if hasManualBridge {
				submitManualCallback = func() {
					raw := strings.TrimSpace(s.strSig("prov:oa:callback", &p.openAICallbackDraft).Peek())
					if err := manualBridge.OpenAISubmitCallback(raw); err != nil {
						p.openAIError = err.Error()
						s.invalidate()
						return
					}
					p.openAIError = ""
					p.openAINotice = s.tr("正在校验并交换 OpenAI 授权令牌…", "Exchanging OpenAI authorization code…")
					s.invalidate()
				}
			}
			s.consoleModalDialog(
				"prov-oa-signin-modal",
				s.tr("登录 OpenAI / ChatGPT", "Sign in to OpenAI / ChatGPT"),
				s.tr("在浏览器中完成官方 PKCE 授权；若浏览器未自动跳回本机，可在下方粘贴回调链接。", "Complete PKCE authorization in your browser, or paste the redirect URL below if localhost did not auto-return."),
				440,
				cancelOASignIn,
				func() {
					if hasManualBridge {
						ui.Text(s.tr("1. 在浏览器中打开授权页面并登录", "1. Open the authorization page in your browser")).
							Style(style.FontSize(sgTextTitle), style.FontWeight(500), style.TextColor(theme.Ink))
					}
					s.renderAuthChallengeBox("prov-oa-ch", &chSnap)

					if hasManualBridge {
						ui.Column().Key("prov-oa-cb-fallback").Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
							ui.Text(s.tr("2. 浏览器未自动跳回？粘贴回调链接或授权码：", "2. Browser didn't redirect? Paste the callback URL or code:")).
								Style(style.FontSize(sgTextTitle), style.FontWeight(500), style.TextColor(theme.Ink))
							s.bindInput("prov:oa:callback", &p.openAICallbackDraft, func(string) {
								p.openAIError = ""
							}).Placeholder("http://localhost:1455/auth/callback?code=...&state=...").
								OnSubmit(submitManualCallback).
								Key("prov-oa-cb-in").Label(s.tr("回调链接或授权码", "Callback URL or code")).
								Style(style.Width(style.Fill), s.consoleInputStyle())
							if p.openAIError != "" {
								ui.Text(p.openAIError).Style(style.FontSize(sgTextDesc), style.TextColor(theme.ErrFg))
							}
							if p.openAINotice != "" {
								ui.Text(p.openAINotice).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink2))
							}
						})
					}
					modalFooter(func() {
						s.consoleQuietBtn("prov-oa-modal-cancel", s.tr("取消", "Cancel"), cancelOASignIn)
						if submitManualCallback != nil {
							s.consolePrimaryBtn("prov-oa-cb-submit", s.tr("完成授权", "Complete"), submitManualCallback)
						}
					})
				},
			)
		}

		// Connected models chips (clickable to switch active default model immediately)
		if len(oa.Models) > 0 {
			curModel := strings.TrimSpace(st.Model)
			ui.Column().Style(style.Gap(5)).Children(func() {
				ui.Text(fmt.Sprintf(s.tr("可用模型 (%d) · 点击切换默认模型", "Available Models (%d) · Click to select"), len(oa.Models))).
					Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for _, m := range oa.Models {
						m := m
						active := curModel == m
						bg, fg := theme.SurfaceLowest, theme.Ink2
						if active {
							bg, fg = accent.Container, accent.OnContainer
						}
						ui.Row().Key("prov-oa-mdl-"+m).Style(
							style.Height(24), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
							style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(m).Children(func() {
							ui.Text(m).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
						}).OnClick(func() {
							s.applyDefaultModelThinking(m, st.Thinking)
							s.consoleToast(s.tr("已切换默认模型：", "Model switched: ") + m)
						})
					}
				})
			})
		}

		if p.openAINotice != "" {
			ui.Text(p.openAINotice).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
		}
		if p.openAIError != "" {
			ui.Text(p.openAIError).Style(style.FontSize(11.5), style.TextColor(theme.ErrFg))
		}
	})
}

// ==================== 4. ANTIGRAVITY ACP GOOGLE AUTH (DS-BOT PARITY) ====================

func (s *Shell) renderAntigravityACPView(st Settings, p *providerUIState) {
	s.renderAntigravityACPBody(st, p, true)
}

func (s *Shell) renderAntigravityACPBody(st Settings, p *providerUIState, showHeader bool) {
	accent := s.consoleAccent()
	accs := effectiveACPAccounts(st, s)

	if showHeader {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			s.consoleGhostBtn("prov-acp-back", s.tr("← 返回服务商", "← Providers"), func() {
				p.page = ""
				p.acpAddingProfile = false
				p.acpConfirmOutID = ""
				p.acpConfirmDelID = ""
				s.invalidate()
			})
			ui.Spacer()
			ui.Text(s.tr("Antigravity ACP · Google Auth", "Antigravity ACP · Google Auth")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
	}

	saveAccounts := func(updated []AntigravityACPAccount) {
		if s.settings != nil {
			s.settings.update(func(x *Settings) {
				x.AntigravityACP.Accounts = updated
			})
			syncProviderModelsToGlobalCatalog(s.settings.get())
		}
		s.SyncBackendsACPConfig()
		s.refreshSetupAuthState()
		s.recordSettingTouch("providers")
		s.invalidate()
	}

	activeAcc, hasActiveAcc := EffectiveActiveACPAccount(st)
	// Ensure live `agy usage` quota is refreshed automatically whenever this card is opened
	// if it has not been refreshed in the current process session or within 2 minutes.
	s.ensureAntigravityQuotasFresh(accs, true)

	upsertAccount := func(acc AntigravityACPAccount) {
		next := append([]AntigravityACPAccount(nil), accs...)
		found := false
		for i := range next {
			if next[i].ID == acc.ID {
				next[i] = acc
				found = true
				break
			}
		}
		if !found {
			next = append(next, acc)
		}
		saveAccounts(next)
	}

	// Header row for accounts list + Add named Google account (DS-Bot ProfileForm parity)
	ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("Google 认证账号 (%d)", "Google Auth Accounts (%d)"), len(accs))).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(s.tr(
				"通过 Antigravity ACP 走 Google OAuth 登录（支持全局账号与多个隔离命名账号）。ACP 协议本身仅回传单轮 Token / 上下文用量，账号配额通过本机 `agy usage` 按模型组实时读取。",
				"Sign in to Antigravity ACP via Google OAuth (Global + isolated named profiles). ACP itself reports per-turn tokens/context only; account quota is read live via local `agy usage` per model group.",
			)).Style(style.FontSize(11), style.LineHeight(1.45), style.TextColor(theme.Ink3))
		})
		s.consoleQuietBtn("prov-acp-add-acc", s.tr("+ 添加账号", "+ Add account"), func() {
			p.acpAddingProfile = true
			p.acpError = ""
			s.setStr("prov:acp:newlabel", &p.acpNewLabel, "")
			s.setStr("prov:acp:newdir", &p.acpNewConfigDir, "")
			s.invalidate()
		})
	})

	// Add Named Account dialog (DS-Bot ProfileForm): over the page, the
	// account rows do not move.
	if p.acpAddingProfile {
		closeProfile := func() {
			p.acpAddingProfile = false
			p.acpError = ""
			s.invalidate()
		}
		s.consoleModalDialog("prov-acp-profile-form", s.tr("新建命名 Google 账号配置", "New Named Google Account"), "", 480, closeProfile, func() {
			if p.acpError != "" {
				ui.Text(p.acpError).Key("prov-acp-form-err").Style(style.FontSize(sgTextDesc), style.TextColor(theme.TomatoD))
			}
			ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(s.tr("账号名称 *", "Account name *")).Style(style.FontSize(11), style.TextColor(theme.Ink2))
					s.bindInput("prov:acp:newlabel", &p.acpNewLabel, nil).
						Placeholder(s.tr("如：Work / Personal", "e.g. Work")).
						Key("prov-acp-in-label").Label(s.tr("账号名称", "Account name")).
						Style(style.Width(style.Fill), s.consoleInputStyle())
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(s.tr("独立配置目录（可选）", "Config folder (optional)")).Style(style.FontSize(11), style.TextColor(theme.Ink2))
					s.bindInput("prov:acp:newdir", &p.acpNewConfigDir, nil).
						Placeholder("~/.antigravity-work").
						Key("prov-acp-in-dir").Label(s.tr("配置目录", "Config folder")).
						Style(style.Width(style.Fill), s.consoleInputStyle())
				})
			})
			modalFooter(func() {
				s.consoleQuietBtn("prov-acp-prof-cancel", s.tr("取消", "Cancel"), closeProfile)
				s.consolePrimaryBtn("prov-acp-prof-save", s.tr("创建配置", "Create"), func() {
					lbl := strings.TrimSpace(s.strSig("prov:acp:newlabel", &p.acpNewLabel).Peek())
					if lbl == "" {
						p.acpError = s.tr("请填写账号名称", "Account name is required")
						s.invalidate()
						return
					}
					slug := slugifyACPAccountID(lbl)
					for _, a := range accs {
						if a.ID == slug {
							slug = fmt.Sprintf("%s-%d", slug, len(accs)+1)
							break
						}
					}
					upsertAccount(AntigravityACPAccount{
						ID:        slug,
						Label:     lbl,
						ConfigDir: strings.TrimSpace(s.strSig("prov:acp:newdir", &p.acpNewConfigDir).Peek()),
						State:     "signed-out",
						IsGlobal:  false,
					})
					p.acpAddingProfile = false
					p.acpError = ""
					p.acpNotice = s.tr("已添加账号配置：", "Added account profile: ") + lbl
					s.invalidate()
				})
			})
		})
	}

	// Render each Google Account Row
	for _, acc := range accs {
		acc := acc
		ch := p.acpChallenges[acc.ID]
		stBadge, stBg, stFg := s.tr("未登录", "Signed out"), theme.SurfaceContainer, theme.Ink2
		switch acc.State {
		case "connected":
			stBadge, stBg, stFg = s.tr("已连接", "Connected"), theme.OkBg, theme.OkFg
		case "waiting":
			stBadge, stBg, stFg = s.tr("等待 Google 授权…", "Waiting for Google…"), accent.Container, accent.OnContainer
		case "expired", "failed":
			stBadge, stBg, stFg = s.tr("需重新登录", "Needs sign-in"), theme.ErrBg, theme.ErrFg
		}

		ui.Column().Key("prov-acp-acc-"+acc.ID).Style(
			style.Padding(12, 14), style.Radius(12), style.Gap(8),
			style.Background(theme.Paper2),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
						ui.Text(acc.Label).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						if acc.IsGlobal {
							s.consolePill(s.tr("全局", "Global"), theme.SurfaceLowest, theme.Ink3)
						}
						s.consolePill(stBadge, stBg, stFg)
						if hasActiveAcc && activeAcc.ID == acc.ID && acc.State == "connected" {
							s.consolePill(s.tr("当前使用", "Active"), accent.Container, accent.OnContainer)
						}
						if acc.Plan != "" && acc.State == "connected" {
							s.consolePill(acc.Plan, accent.Container, accent.OnContainer)
						}
					})
					meta := s.tr("点击右侧按钮通过 Google 账号完成 Antigravity ACP 认证", "Click sign-in to authorize Antigravity ACP with your Google account")
					if acc.Email != "" {
						meta = acc.Email
					}
					if acc.ConfigDir != "" {
						meta += " · " + acc.ConfigDir
					}
					ui.Text(meta).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				})

				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					switch acc.State {
					case "waiting":
						s.consoleQuietBtn("prov-acp-cancel-"+acc.ID, s.tr("取消", "Cancel"), func() {
							_ = s.ensureProviderBridge().AntigravityCancelSignIn(acc.ID)
							delete(p.acpChallenges, acc.ID)
							next := acc
							next.State = "signed-out"
							upsertAccount(next)
						})
					case "connected":
						if !hasActiveAcc || activeAcc.ID != acc.ID {
							s.consoleQuietBtn("prov-acp-use-"+acc.ID, s.tr("设为当前", "Set active"), func() {
								if s.settings != nil {
									s.settings.update(func(x *Settings) {
										x.AntigravityACP.ActiveAccountID = acc.ID
									})
									syncProviderModelsToGlobalCatalog(s.settings.get())
								}
								s.SyncBackendsACPConfig()
								s.consoleToast(s.tr("已切换 Antigravity 账号：", "Active Google account: ") + acc.Label)
								s.invalidate()
							})
						}
						s.consoleQuietBtn("prov-acp-ref-"+acc.ID, p.busyLabel("acp-refresh:"+acc.ID, s.tr("刷新", "Refresh"), s.tr("刷新中…", "Refreshing…")), func() {
							s.refreshAntigravityAccount(acc.ID, false)
						})
						if p.acpConfirmOutID == acc.ID {
							s.consoleQuietBtn("prov-acp-out-keep-"+acc.ID, s.tr("保留", "Keep"), func() {
								p.acpConfirmOutID = ""
								s.invalidate()
							})
							ui.Row().Key("prov-acp-out-yes-"+acc.ID).Style(
								style.Height(28), style.Padding(0, 10), style.Radius(999), style.Align(style.Center),
								style.Background(theme.ErrBg), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(s.tr("确认退出", "Confirm sign out")).Children(func() {
								ui.Text(s.tr("确认退出", "Sign out")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.ErrFg))
							}).OnClick(func() {
								p.acpConfirmOutID = ""
								delete(p.acpChallenges, acc.ID)
								p.acpError = ""
								bridge := s.ensureProviderBridge()
								// `agy logout` is a subprocess: off the main thread.
								s.providerAsync("acp-signout:"+acc.ID, func() func() {
									next, err := bridge.AntigravitySignOut(acc.ID)
									return func() {
										if err != nil {
											p.acpError = err.Error() // the account stays connected
											return
										}
										if next.ID == "" {
											next.ID = acc.ID
										}
										s.leaveProviderModels("antigravity")
										s.mergeACPAccount(next)
									}
								})
							})
						} else {
							s.consoleGhostBtn("prov-acp-out-"+acc.ID, s.tr("退出", "Sign out"), func() {
								p.acpConfirmOutID = acc.ID
								s.invalidate()
							})
						}
					default:
						s.consolePrimaryBtn("prov-acp-login-"+acc.ID, p.busyLabel("acp-signin:"+acc.ID, s.tr("Google 登录", "Sign in with Google"), s.tr("正在启动…", "Starting…")), func() {
							p.acpError = ""
							p.acpNotice = ""
							bridge := s.ensureProviderBridge()
							// Starting `agy acp --login` waits up to seconds for its sign-in URL.
							s.providerAsync("acp-signin:"+acc.ID, func() func() {
								next, challenge, err := bridge.AntigravitySignIn(acc.ID, acc.ConfigDir)
								return func() {
									if err != nil {
										p.acpError = err.Error()
										return
									}
									if next.ID == "" {
										next.ID = acc.ID
									}
									if next.Label == "" {
										next.Label = acc.Label
									}
									if next.State != "connected" && s.acpAccountState(acc.ID) == "connected" {
										return // the sign-in already finished
									}
									if next.State == "connected" {
										delete(p.acpChallenges, acc.ID)
									} else if challenge.State != "" {
										cCopy := challenge
										p.acpChallenges[acc.ID] = &cCopy
									}
									s.mergeACPAccount(next)
									if next.State == "connected" {
										s.completeProviderSetup("antigravity-acp", false)
									}
								}
							})
						})
					}

					if !acc.IsGlobal {
						if p.acpConfirmDelID == acc.ID {
							s.consoleGhostBtn("prov-acp-del-yes-"+acc.ID, s.tr("确认删除", "Confirm"), func() {
								p.acpConfirmDelID = ""
								delete(p.acpChallenges, acc.ID)
								out := make([]AntigravityACPAccount, 0, len(accs))
								for _, item := range accs {
									if item.ID != acc.ID {
										out = append(out, item)
									}
								}
								saveAccounts(out)
							})
						} else {
							s.consoleGhostBtn("prov-acp-del-"+acc.ID, "×", func() {
								p.acpConfirmDelID = acc.ID
								s.invalidate()
							})
						}
					}
				})
			})

			// Alma RemoteSignInDialog modal card when waiting for Google OAuth
			if acc.State == "waiting" && ch != nil {
				chSnap := *ch
				cancelACPSignIn := func() {
					_ = s.ensureProviderBridge().AntigravityCancelSignIn(acc.ID)
					delete(p.acpChallenges, acc.ID)
					next := acc
					next.State = "signed-out"
					upsertAccount(next)
				}
				s.consoleModalDialog(
					"prov-acp-signin-modal-"+acc.ID,
					s.tr("Google 账号授权 · Antigravity ACP", "Google Sign-In · Antigravity ACP"),
					acc.Label,
					430,
					cancelACPSignIn,
					func() {
						s.renderAuthChallengeBox("prov-acp-ch-"+acc.ID, &chSnap)
						modalFooter(func() {
							s.consoleQuietBtn("prov-acp-modal-cancel-"+acc.ID, s.tr("取消", "Cancel"), cancelACPSignIn)
						})
					},
				)
			}

			// Quota strip + clickable live-discovered model tags when connected
			if acc.State == "connected" {
				validQuota := filterValidQuotaBuckets(acc.Quota, time.Now())
				if len(validQuota) == 0 && len(acc.Quota) == 0 && acc.QuotaPct > 0 {
					validQuota = []ProviderQuotaBucket{
						quotaBucket(s.tr("额度余量", "Quota"), float64(100-min(100, acc.QuotaPct)), ""),
					}
				}
				switch {
				case len(validQuota) > 0:
					s.renderQuotaBars("prov-acp-quota-"+acc.ID, validQuota)
				case p.busy["acp-refresh:"+acc.ID]:
					ui.Text(s.tr("正在通过 agy usage 读取模型组配额…", "Reading per-model-group quota via agy usage…")).
						Style(style.FontSize(11), style.TextColor(theme.Ink3))
				default:
					note := s.tr(
						"未检测到个人 5 小时 / 每周百分比配额窗口：该账号可能采用 Google Workspace Team / AI Credits / PAYG / API Key 计费，或请在完成 `agy` 登录后点击「刷新」。",
						"No personal 5-hour / weekly percentage quota window reported — this account may use Google Workspace Team / AI Credits / PAYG / API Key billing, or click Refresh after signing in to `agy`.",
					)
					if sum := strings.TrimSpace(p.acpQuotaSummary[acc.ID]); sum != "" {
						note = sum + " — " + note
					}
					ui.Text(note).Style(style.FontSize(11), style.LineHeight(1.45), style.TextColor(theme.Ink3))
				}
				if len(acc.Models) > 0 {
					curModel := strings.TrimSpace(st.Model)
					ui.Column().Style(style.Gap(5)).Children(func() {
						ui.Text(fmt.Sprintf(s.tr("已解锁模型 (%d) · 点击切换默认模型", "Unlocked Models (%d) · Click to select"), len(acc.Models))).
							Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
						ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
							for _, m := range acc.Models {
								m := m
								targetSpec := m
								if !strings.Contains(targetSpec, "/") {
									targetSpec = "antigravity/" + targetSpec
								}
								isCur := curModel == m || curModel == targetSpec
								bg, fg := theme.SurfaceLowest, theme.Ink2
								if isCur && (!hasActiveAcc || activeAcc.ID == acc.ID) {
									bg, fg = accent.Container, accent.OnContainer
								}
								tip := m
								if nm := strings.TrimSpace(acc.ModelNames[targetSpec]); nm != "" {
									tip = nm + " (" + targetSpec + ")"
								}
								if eff := acc.ModelEfforts[targetSpec]; len(eff) > 0 {
									tip += " · " + strings.Join(eff, "/")
								}
								ui.Row().Key("prov-acp-mdl-"+acc.ID+"-"+m).Style(
									style.Height(24), style.Padding(0, 9), style.Radius(mgBtnRadius), style.Align(style.Center),
									style.Background(bg), style.BorderWidth(1), style.BorderColor(theme.Line),
									style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(m).Tooltip(tip).Children(func() {
									ui.Text(m).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
								}).OnClick(func() {
									if s.settings != nil && s.settings.get().AntigravityACP.ActiveAccountID != acc.ID {
										s.settings.update(func(x *Settings) {
											x.AntigravityACP.ActiveAccountID = acc.ID
										})
										syncProviderModelsToGlobalCatalog(s.settings.get())
										s.SyncBackendsACPConfig()
									}
									s.applyDefaultModelThinking(targetSpec, st.Thinking)
									s.consoleToast(s.tr("已切换默认模型：", "Model switched: ") + targetSpec)
								})
							}
						})
					})
				}
			}
		})
	}

	// Collapsible ACP CLI Command/Args config (DS-Bot AgentForm parity)
	ui.Column().Style(
		style.Padding(10, 13), style.Radius(12), style.Gap(8),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Key("prov-acp-adv-toggle").Style(style.Align(style.Center), style.Gap(6), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(s.tr("ACP 启动参数", "ACP CLI Settings")).Children(func() {
			ui.Text(s.tr("高级：Antigravity ACP 启动参数", "Advanced: Antigravity ACP CLI")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
			ui.Spacer()
			toggleLbl := s.tr("展开", "Show")
			if p.acpAdvancedOpen {
				toggleLbl = s.tr("收起", "Hide")
			}
			ui.Text(toggleLbl).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		}).OnClick(func() {
			p.acpAdvancedOpen = !p.acpAdvancedOpen
			s.invalidate()
		})

		if p.acpAdvancedOpen {
			ui.Row().Style(style.Gap(8)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(s.tr("命令（Command）", "Command")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					s.bindInput("prov:acp:cmd", &p.acpCmdDraft, nil).
						Placeholder("agy").Key("prov-acp-in-cmd").Label("Command").
						Style(style.Width(style.Fill), s.consoleInputStyle())
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(s.tr("参数（Arguments）", "Arguments")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					s.bindInput("prov:acp:args", &p.acpArgsDraft, nil).
						Placeholder("acp").Key("prov-acp-in-args").Label("Arguments").
						Style(style.Width(style.Fill), s.consoleInputStyle())
				})
			})
			ui.Row().Style(style.Justify(style.End)).Children(func() {
				s.consoleQuietBtn("prov-acp-cli-save", s.tr("保存启动参数", "Save CLI config"), func() {
					cmd := strings.TrimSpace(s.strSig("prov:acp:cmd", &p.acpCmdDraft).Peek())
					args := strings.TrimSpace(s.strSig("prov:acp:args", &p.acpArgsDraft).Peek())
					if s.settings != nil {
						s.settings.update(func(x *Settings) {
							x.AntigravityACP.Command = cmd
							x.AntigravityACP.Args = args
						})
					}
					s.SyncBackendsACPConfig()
					p.acpNotice = s.tr("已保存 Antigravity ACP 启动参数。", "Saved Antigravity ACP CLI settings.")
					s.invalidate()
				})
			})
		}
	})

	if p.acpNotice != "" {
		ui.Text(p.acpNotice).Style(style.FontSize(11.5), style.TextColor(theme.OkFg))
	}
	if p.acpError != "" {
		ui.Text(p.acpError).Style(style.FontSize(11.5), style.TextColor(theme.ErrFg))
	}
}

// renderAuthChallengeBox renders the safe OAuth link + device code + expiry
// guidance strip shared by OpenAI Auth and Antigravity ACP Google Auth.
func (s *Shell) renderAuthChallengeBox(key string, ch *AuthChallenge) {
	if ch == nil {
		return
	}
	safeURL := safeProviderAuthURL(ch.AuthURL)
	ui.Column().Key(key).Style(
		style.Padding(10, 12), style.Radius(10), style.Gap(6),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		if ch.Message != "" {
			ui.Text(ch.Message).Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink2))
		}
		if safeURL != "" {
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Link(s.tr("在浏览器中打开授权页面 ↗", "Open sign-in page in browser ↗"), safeURL).Style(style.FontSize(12), style.FontWeight(600))
				ui.Spacer()
				s.consoleQuietBtn(key+"-copy-url", s.tr("复制链接", "Copy URL"), func() {
					s.copyText(safeURL)
					s.consoleToast(s.tr("已复制授权链接", "Sign-in URL copied"))
				})
			})
		}
		if strings.TrimSpace(ch.DeviceCode) != "" {
			code := strings.TrimSpace(ch.DeviceCode)
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Text(s.tr("验证码：", "Code: ")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
				s.consolePill(code, theme.Paper2, theme.Ink)
				s.consoleGhostBtn(key+"-copy-code", s.tr("复制", "Copy"), func() {
					s.copyText(code)
					s.consoleToast(s.tr("已复制验证码：", "Copied code: ") + code)
				})
			})
		}
		if !ch.ExpiresAt.IsZero() {
			rem := time.Until(ch.ExpiresAt)
			if rem > 0 {
				sec := int(rem.Seconds())
				ui.Text(fmt.Sprintf(s.tr("授权有效期剩余 %d:%02d", "Expires in %d:%02d"), sec/60, sec%60)).
					Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
			}
		}
	})
}

func slugifyACPAccountID(label string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(label)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if r == ' ' || r == '-' || r == '_' {
			if b.Len() > 0 {
				b.WriteByte('-')
			}
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		res = "account"
	}
	return res
}
