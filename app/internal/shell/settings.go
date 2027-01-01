package shell

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/imbridge"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// Settings are the user's choices, kept in plaintext ~/.agent_lite/setting.json
// (Claude Code style, zero macOS Keychain prompts across in-place upgrades).
type Settings struct {
	ConsoleLeftWidth  float32 `json:"console_left_width,omitempty"`
	ConsoleRightWidth float32 `json:"console_right_width,omitempty"`
	SettingsMoreOpen  bool    `json:"settings_more_open,omitempty"` // Settings sidebar: the 更多 fold is open

	DeepSeekAPIKey     string                 `json:"deepseek_api_key,omitempty"`
	AnthropicAPIKey    string                 `json:"anthropic_api_key,omitempty"`
	GoogleAPIKey       string                 `json:"google_api_key,omitempty"`
	OpenRouterAPIKey   string                 `json:"openrouter_api_key,omitempty"`
	ActiveProvider     string                 `json:"active_provider,omitempty"`     // "deepseek" | "openai-auth" | "claude-subscription" | "github-copilot" | "antigravity-acp" | "anthropic" | "google" | "openrouter" | custom provider ID
	CustomProviders    []CustomProviderConfig `json:"custom_providers,omitempty"`    // user-defined custom API providers (DS-Bot style)
	OpenAIAuth         ProviderOAuthState     `json:"openai_auth,omitempty"`         // OpenAI / ChatGPT OAuth session metadata (no raw tokens)
	ClaudeSubscription ProviderOAuthState     `json:"claude_subscription,omitempty"` // Claude Pro/Max OAuth session metadata
	GitHubCopilot      ProviderOAuthState     `json:"github_copilot,omitempty"`      // GitHub Copilot device OAuth session metadata
	AntigravityACP     AntigravityACPConfig   `json:"antigravity_acp,omitempty"`     // Antigravity ACP + Google Auth account profiles
	NetworkProxy       NetworkProxySettings   `json:"network_proxy,omitempty"`       // HTTP/HTTPS/SOCKS5/system proxy with private-LAN bypass
	SpeechASR          SpeechASRSettings      `json:"speech_asr,omitempty"`          // Cloud Speech Recognition & Streaming ASR models
	AgentName            string            `json:"agent_name,omitempty"`             // customizable display name for this Agent (default "Agent Lite")
	AgentID              string            `json:"agent_id,omitempty"`               // stable local node ID for LAN A2A discovery
	A2AEnabled           *bool             `json:"a2a_enabled,omitempty"`            // nil = disabled by default (LAN A2A is opt-in)
	A2AAutoHandle        *bool             `json:"a2a_auto_handle,omitempty"`        // nil = enabled by default (autonomously wake agent to read Inbox & reply)
	A2APort              int                   `json:"a2a_port,omitempty"`               // default 19820
	A2APairingToken      string                `json:"a2a_pairing_token,omitempty"`      // optional shared secret for LAN A2A endpoints
	Feishu               imbridge.FeishuConfig         `json:"feishu,omitempty"`                 // optional Feishu/Lark Bot long-connection & OpenAPI bridge
	Telegram             imbridge.TelegramConfig       `json:"telegram,omitempty"`               // optional Telegram Bot API bridge
	WeChat               imbridge.WeChatConfig         `json:"wechat,omitempty"`                 // optional WeChat official iLink QR Bot bridge
	DingTalk             imbridge.DingTalkConfig       `json:"dingtalk,omitempty"`               // optional DingTalk Stream WebSocket bridge
	Discord              imbridge.DiscordConfig        `json:"discord,omitempty"`                // optional Discord Gateway v10 WebSocket bridge
	EmailChannel         imbridge.EmailChannelConfig   `json:"email_channel,omitempty"`          // optional IMAP IDLE + SMTP conversational email channel
	GitHub               sysmgr.GitHubConnectorConfig  `json:"github,omitempty"`                 // optional GitHub REST API v3 connector
	Email                sysmgr.EmailConnectorConfig   `json:"email,omitempty"`                  // optional IMAP/SMTP Email connector
	UpdateAlerts         *bool             `json:"update_alerts,omitempty"`          // nil = enabled by default (auto-pop upgrade card on new version)
	SkippedUpdateVersion string            `json:"skipped_update_version,omitempty"` // version the user chose to skip reminding about
	Model          string            `json:"model"`
	Thinking       string            `json:"thinking"`
	Language       string            `json:"language,omitempty"` // "zh" (default) or "en"
	Theme          string            `json:"theme,omitempty"`    // "paper", "softdark", "dark", or "glass"
	Shortcut       string            `json:"shortcut"`
	DoubleTapCmdShot *bool           `json:"double_tap_cmd_shot,omitempty"` // nil = enabled: double-tap ⌘ captures foreground window screenshot + browser AX context into composer
	AuxModel         string          `json:"aux_model,omitempty"`           // optional fast auxiliary model slot (1s session auto-title, triage)
	VisionModel      string          `json:"vision_model,omitempty"`        // optional vision fallback/QA model slot
	Ball           bool              `json:"ball"`
	DockIcon       *bool             `json:"dock_icon,omitempty"`   // nil = enabled by default (show icon in macOS Dock & Cmd+Tab)
	BallPos        *Point            `json:"ball_pos,omitempty"`    // top-left; nil = the bottom-right corner
	DockPos        *Point            `json:"dock_pos,omitempty"`    // dock dot top-left; nil = bottom-right beside ball
	Mode           string            `json:"mode"`                  // what the ball and tray open: "panel" or "lite"
	Arrange        string            `json:"arrange"`               // cards: "tidy", "stack", "group" or "free"
	CardGroups     map[string]string `json:"card_groups,omitempty"` // card ID → group the user moved it to
	CardSizes      map[string][2]int `json:"card_sizes,omitempty"`  // card ID → user-dragged [width, height]
	HiddenGroups   []string          `json:"hidden_groups,omitempty"`
	Groups         []GroupDef        `json:"groups,omitempty"` // the groups, renamed or added in Manage
	AutoPiled      bool              `json:"auto_piled"`       // switched to By group once, at 8 cards
	LiteHinted     bool              `json:"lite_hinted"`      // the Lite hint showed once
	CardsLayer     string            `json:"cards_layer"`      // "bottom" (under your apps) or "floating"
	CardMotion     string            `json:"card_motion,omitempty"` // "hinge", "fold", "fade", "pop", or "glide"
	MakeRoom       bool              `json:"make_room"`        // cards move out of your apps' way
	ClipPaused     bool              `json:"clip_paused"`
	ClipResume     time.Time         `json:"clip_resume,omitzero"` // paused until then; zero = until resumed
	ClipExclude    []string          `json:"clip_exclude"`
	TodayBrief     bool              `json:"today_brief"`
	TodayReview    bool              `json:"today_review"`
	BriefShown     string            `json:"brief_shown,omitempty"` // the day the brief last showed, 2006-01-02
	DisabledSkills []string          `json:"disabled_skills,omitempty"`
	DisabledApps   []string          `json:"disabled_apps,omitempty"`
	SmartSuggest     *bool             `json:"smart_suggest,omitempty"`    // nil = enabled (Layer 1 & Layer 2 LLM suggestions)
	AutoApproveLocal *bool             `json:"auto_approve_local,omitempty"` // nil = enabled (skip local bash/read popups; still confirm A2A/outbound/catastrophic)
	InlineHTMLWidgets *bool            `json:"inline_html_widgets,omitempty"` // nil = enabled: allow trusted send_widget(display:"inline") interactive WebViews in Workbench & Board Chat
	DeveloperMode    bool              `json:"developer_mode,omitempty"`     // show cache %, event dots, GPU/architecture diagnostics
	NestedDelegation bool              `json:"nested_delegation,omitempty"`  // allow delegated child sessions to create further child sessions (default false)
	UnattendedDailySpendCapUSD float64 `json:"unattended_daily_spend_cap_usd,omitempty"` // daily budget for cron/background turns: 0 = default ($5.00), negative = no cap (see spend_cap.go)
	ProjectPrefixLayout *bool          `json:"project_prefix_layout,omitempty"` // nil = enabled: new project threads use the 4-layer prompt layout (p2/p2v); false restores v0.10.1 behaviour
	WorkSource     string            `json:"work_source,omitempty"`      // user's daily work inbox: "feishu", "wechat", "other"
	PermPromptSeen bool              `json:"perm_prompt_seen,omitempty"` // permission onboarding card shown
	RecentPrompts  []string          `json:"recent_prompts,omitempty"`
	TourSeen       bool              `json:"tour_seen,omitempty"` // proactive first-run guided demo dismissed/completed
	Onboarded      bool              `json:"onboarded"`
	// Usage counts, for the ranker's recent and discovery slots.
	Used       map[string]int `json:"used"`
	Recent     []string       `json:"recent"`
	RecentApps []string       `json:"recent_apps,omitempty"` // MRU opened desktop apps/features for floating-ball petals
	PinnedApps []string       `json:"pinned_apps,omitempty"` // user-pinned apps anchored on floating-ball petals (max 3)
}

// Point is a screen position.
type Point struct{ X, Y int }

// GroupDef is a group of cards: a name and a tone.
type GroupDef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Tone string `json:"tone"` // "tomato", "mint", …
}

// CustomProviderModel describes a single model exposed by a Custom API provider.
type CustomProviderModel struct {
	ID            string `json:"id"`
	Name          string `json:"name,omitempty"`
	ContextWindow int    `json:"context_window,omitempty"` // in tokens, e.g. 128000
	Reasoning     bool   `json:"reasoning,omitempty"`
}

// CustomProviderConfig persists a user-configured Custom API endpoint (ready to
// sync into pi-go models.json once pi-go custom API wiring is enabled).
type CustomProviderConfig struct {
	ID          string                `json:"id"`                     // slug, e.g. "my-gateway"
	DisplayName string                `json:"display_name,omitempty"` // friendly label
	Protocol    string                `json:"protocol"`               // "openai-completions" | "openai-responses" | "anthropic-messages" | "google-generative-ai"
	BaseURL     string                `json:"base_url"`               // e.g. "https://api.openai.com/v1"
	APIKey      string                `json:"api_key,omitempty"`      // stored in setting.json, masked in UI
	Models      []CustomProviderModel `json:"models,omitempty"`
	Enabled     bool                  `json:"enabled"`
}

// NetworkProxySettings configures HTTP/HTTPS/SOCKS5/system proxy routing with automatic private-LAN bypass.
type NetworkProxySettings struct {
	Mode   string `json:"mode,omitempty"`   // "" / "system" (default), "custom", or "direct"
	URL    string `json:"url,omitempty"`    // e.g. "http://127.0.0.1:7890" or "socks5://127.0.0.1:7891"
	Bypass string `json:"bypass,omitempty"` // optional comma-separated host/CIDR bypass list (private LAN is always bypassed)
}

// SpeechASRSettings persists cloud Speech Recognition & Streaming ASR model settings.
type SpeechASRSettings struct {
	Provider         string `json:"provider,omitempty"`
	CustomProviderID string `json:"custom_provider_id,omitempty"`
	BaseURL          string `json:"base_url,omitempty"`
	APIKey           string `json:"api_key,omitempty"`
	AppID            string `json:"app_id,omitempty"`
	Model            string `json:"model,omitempty"`
	StreamingModel   string `json:"streaming_model,omitempty"`
	StreamingURL     string `json:"streaming_url,omitempty"`
	Language         string `json:"language,omitempty"`
}

// ProviderQuotaBucket holds remaining/used percentages and reset time for a 5h or weekly quota window.
type ProviderQuotaBucket struct {
	Label        string `json:"label"`
	RemainingPct int    `json:"remaining_pct"`
	UsedPct      int    `json:"used_pct"`
	ResetsAt     string `json:"resets_at,omitempty"`
}

// ProviderOAuthState persists non-secret UI status for OAuth providers (e.g.
// OpenAI Auth / ChatGPT Plan, Claude Subscription, GitHub Copilot). Raw OAuth tokens stay strictly in pi-go's auth store.
type ProviderOAuthState struct {
	State         string                `json:"state,omitempty"` // "signed-out" | "signing-in" | "connected" | "plan-usage-off" | "needs-sign-in" | "temporarily-unavailable"
	AccountName   string                `json:"account_name,omitempty"`
	AccountEmail  string                `json:"account_email,omitempty"`
	PlanUsage     bool                  `json:"plan_usage,omitempty"`
	Models        []string              `json:"models,omitempty"`
	Quota         []ProviderQuotaBucket `json:"quota,omitempty"`
	LastCheckedAt string                `json:"last_checked_at,omitempty"`
}

// AntigravityACPAccount persists a Global or named Google account profile for
// Antigravity ACP (mirrors DS-Bot's local-agent account profile UX).
type AntigravityACPAccount struct {
	ID           string                `json:"id"`                     // "global" or named slug e.g. "work"
	Label        string                `json:"label"`                  // e.g. "全局账号", "Work"
	Email        string                `json:"email,omitempty"`        // signed-in Google email
	ConfigDir    string                `json:"config_dir,omitempty"`   // optional isolated config folder
	State        string                `json:"state,omitempty"`        // "signed-out" | "waiting" | "connected" | "expired" | "failed"
	Plan         string                `json:"plan,omitempty"`         // e.g. "Google AI Pro"
	QuotaPct     int                   `json:"quota_pct,omitempty"`    // 0-100 remaining quota indicator
	Quota        []ProviderQuotaBucket `json:"quota,omitempty"`        // detailed 5h / weekly quota buckets from `agy usage`
	Models       []string              `json:"models,omitempty"`       // qualified IDs ("antigravity/<id>")
	ModelNames   map[string]string     `json:"model_names,omitempty"`  // qualified ID -> display name from live `agy acp` discovery
	ModelEfforts map[string][]string   `json:"model_efforts,omitempty"` // qualified ID -> supported thinking effort levels
	IsGlobal     bool                  `json:"is_global,omitempty"`
}

// AntigravityACPConfig holds Antigravity ACP CLI settings and Google Auth accounts.
type AntigravityACPConfig struct {
	Command         string                  `json:"command,omitempty"`           // default "agy"
	Args            string                  `json:"args,omitempty"`              // default "acp"
	ActiveAccountID string                  `json:"active_account_id,omitempty"` // active Google profile ("global" or named account ID)
	Accounts        []AntigravityACPAccount `json:"accounts,omitempty"`
}

// defaultGroups are the groups before the user changes them.
var defaultGroups = []GroupDef{
	{"personal", "Personal", "tomato"},
	{"tools", "Tools", "mint"},
	{"agent", "Agent internals", "graph"},
}

// Modes, languages, and arrangements.
const (
	ModePanel   = "panel"
	ModeLite    = "lite"
	ModeConsole = "console"
	LangZH      = "zh"
	LangEN      = "en"

	MotionHinge = "hinge" // 3D side flip (classic)
	MotionFold  = "fold"  // 3D top-edge paper unfold (反折展开)
	MotionFade  = "fade"  // subtle Apple-style fade + gentle float
	MotionPop   = "pop"   // springy scale pop
	MotionGlide = "glide" // smooth horizontal slide from panel side
)

var (
	Arranges    = []string{"tidy", "stack", "group", "free"}
	Languages   = []string{LangZH, LangEN}
	CardMotions = []string{MotionHinge, MotionFold, MotionFade, MotionPop, MotionGlide}
)

// Model choices.
var (
	Models    = []string{"deepseek-v4-flash", "deepseek-v4-pro"}
	Thinkings = []string{"off", "low", "medium", "high", "max"}
)

// DefaultShortcut is Option-Shift-Space (plan §1.2); it opens the panel.
// LiteShortcut, Option-Space, opens Lite mode (PROTOTYPE_V3_DESIGN §3).
const (
	DefaultShortcut = "Alt+Shift+Space"
	LiteShortcut    = "Alt+Space"
)

// defaultExclude lists apps whose copies are never kept: password managers
// and Keychain Access. They also mark items concealed, which is checked
// first; this list covers those that do not.
var defaultExclude = []string{
	"com.apple.keychainaccess",
	"com.apple.Passwords",
	"com.1password.1password",
	"com.agilebits.onepassword7",
	"com.bitwarden.desktop",
	"com.lastpass.LastPass",
	"com.dashlane.dashlanephonefinal",
	"in.sinew.Enpass-Desktop",
	"org.keepassxc.keepassxc",
}

func defaultSettings() Settings {
	return Settings{
		Model: Models[0], Thinking: "low", Language: LangZH, Theme: theme.SkinPaper, Shortcut: DefaultShortcut, Ball: true, Mode: ModeLite, Arrange: "tidy", CardsLayer: "floating", CardMotion: MotionHinge, MakeRoom: true,
		ClipExclude: slices.Clone(defaultExclude), TodayBrief: true, TodayReview: true,
		Used: map[string]int{},
	}
}

// DefaultSettingPath returns ~/.agent_lite/setting.json (or AGENT_LITE_CONFIG).
func DefaultSettingPath() string {
	if p := strings.TrimSpace(os.Getenv("AGENT_LITE_CONFIG")); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".agent_lite/setting.json"
	}
	return filepath.Join(home, ".agent_lite", "setting.json")
}

// LoadSettingsFile reads settings from path (falling back to legacyDir/settings.json
// when path does not exist yet). Safe for startup use before Shell is created.
func LoadSettingsFile(path string, legacyDir *store.Dir) Settings {
	s := defaultSettings()
	if path != "" {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			_ = json.Unmarshal(b, &s)
			normalizeSettings(&s)
			return s
		}
	}
	if legacyDir != nil {
		_ = legacyDir.Load("settings.json", &s)
	}
	normalizeSettings(&s)
	return s
}

// EffectiveAgentName returns the user-configured agent display name,
// falling back to the local machine host name (ResolveMachineAgentName) when unset.
func (s Settings) EffectiveAgentName() string {
	if n := strings.TrimSpace(s.AgentName); n != "" {
		return n
	}
	return ResolveMachineAgentName()
}

// EffectiveProjectPrefixLayout reports the `project-prefix-layout` setting
// (default on): new threads created for a project freeze the project block
// into their system prompt. Off keeps every new thread on the v1 layout.
func (s Settings) EffectiveProjectPrefixLayout() bool {
	if s.ProjectPrefixLayout == nil {
		return true
	}
	return *s.ProjectPrefixLayout
}

// EffectiveA2AEnabled reports whether LAN A2A should start automatically.
// Defaults to false when unset (nil): the LAN listener is opt-in, so a fresh
// install exposes nothing on the network until the owner turns it on.
func (s Settings) EffectiveA2AEnabled() bool {
	if s.A2AEnabled == nil {
		return false
	}
	return *s.A2AEnabled
}

// EffectiveA2AAutoHandle reports whether incoming LAN A2A messages automatically
// wake the agent to fetch from Inbox, decide how to reply, and push responses
// back (gating local private data behind an owner confirm card). Defaults to true.
func (s Settings) EffectiveA2AAutoHandle() bool {
	if s.A2AAutoHandle == nil {
		return true
	}
	return *s.A2AAutoHandle
}

// EffectiveUpdateAlerts reports whether new-version upgrade popup cards are
// enabled (defaults to true when unset).
func (s Settings) EffectiveUpdateAlerts() bool {
	if s.UpdateAlerts == nil {
		return true
	}
	return *s.UpdateAlerts
}

// EffectiveDockIcon reports whether Agent Lite should display an icon in the
// macOS Dock and Cmd+Tab switcher (defaults to true when unset).
func (s Settings) EffectiveDockIcon() bool {
	if s.DockIcon == nil {
		return true
	}
	return *s.DockIcon
}

// EffectiveAutoApproveLocal reports whether routine local file reads & bash
// commands run without technical confirmation popups (default true).
// Outbound sharing (A2A, email/IM sends) and catastrophic system commands
// always remain protected regardless of this setting.
func (s Settings) EffectiveAutoApproveLocal() bool {
	if s.AutoApproveLocal == nil {
		return true
	}
	return *s.AutoApproveLocal
}

// EffectiveA2APort returns the configured LAN A2A HTTP port (default 19820).
func (s Settings) EffectiveA2APort() int {
	if s.A2APort >= 1024 && s.A2APort <= 65535 {
		return s.A2APort
	}
	return 19820
}

func newAgentNodeID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "ag-" + hex.EncodeToString(b[:])
}

func normalizeSettings(s *Settings) {
	if strings.TrimSpace(s.AgentID) == "" {
		s.AgentID = newAgentNodeID()
	}
	if s.A2APort < 1024 || s.A2APort > 65535 {
		s.A2APort = 19820
	}
	if s.Used == nil {
		s.Used = map[string]int{}
	}
	if !slices.Contains(CardMotions, s.CardMotion) {
		s.CardMotion = MotionHinge
	}
	syncProviderModelsToGlobalCatalog(*s)
	if !slices.Contains(Models, s.Model) {
		s.Model = Models[0]
	}
	if !slices.Contains(Thinkings, s.Thinking) {
		s.Thinking = "low"
	}
	if !slices.Contains(Languages, s.Language) {
		s.Language = LangZH
	}
	if !slices.Contains(theme.Skins, s.Theme) {
		s.Theme = theme.SkinPaper
	}
	if s.Mode != ModeLite && s.Mode != ModePanel && s.Mode != ModeConsole {
		s.Mode = ModeLite
	}
	if s.CardsLayer != "floating" && s.CardsLayer != "bottom" {
		s.CardsLayer = "floating"
	}
	if !slices.Contains(Arranges, s.Arrange) {
		s.Arrange = "tidy"
	}
}

func saveSettingsAtomic(path string, s Settings) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	f, err := os.CreateTemp(dir, ".settings-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

type settingsStore struct {
	dir  *store.Dir
	path string
	mu   sync.Mutex
	s    Settings
}

func loadSettings(dir *store.Dir, settingPath string) (*settingsStore, error) {
	p := settingPath
	if p == "" && dir != nil {
		p = filepath.Join(dir.Path(), "setting.json")
	}
	st := &settingsStore{dir: dir, path: p, s: defaultSettings()}
	loaded := false
	if p != "" {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			if err := json.Unmarshal(b, &st.s); err != nil {
				return nil, err
			}
			loaded = true
		}
	}
	if !loaded && dir != nil {
		if err := dir.Load("settings.json", &st.s); err != nil {
			return nil, err
		}
		// Migrate legacy settings.json into the new plaintext setting.json once.
		normalizeSettings(&st.s)
		if p != "" {
			_ = saveSettingsAtomic(p, st.s)
		}
	} else {
		normalizeSettings(&st.s)
	}
	return st, nil
}

func cloneSettings(src Settings) Settings {
	s := src
	if src.Used != nil {
		s.Used = make(map[string]int, len(src.Used))
		for k, v := range src.Used {
			s.Used[k] = v
		}
	} else {
		s.Used = map[string]int{}
	}
	if src.CardGroups != nil {
		s.CardGroups = make(map[string]string, len(src.CardGroups))
		for k, v := range src.CardGroups {
			s.CardGroups[k] = v
		}
	}
	if src.CardSizes != nil {
		s.CardSizes = make(map[string][2]int, len(src.CardSizes))
		for k, v := range src.CardSizes {
			s.CardSizes[k] = v
		}
	}
	s.Recent = slices.Clone(src.Recent)
	s.RecentApps = slices.Clone(src.RecentApps)
	s.PinnedApps = slices.Clone(src.PinnedApps)
	s.ClipExclude = slices.Clone(src.ClipExclude)
	s.HiddenGroups = slices.Clone(src.HiddenGroups)
	s.DisabledSkills = slices.Clone(src.DisabledSkills)
	s.DisabledApps = slices.Clone(src.DisabledApps)
	s.RecentPrompts = slices.Clone(src.RecentPrompts)
	s.Groups = slices.Clone(src.Groups)
	s.Feishu.AllowedOpenIDs = slices.Clone(src.Feishu.AllowedOpenIDs)
	s.Telegram.AllowedChatIDs = slices.Clone(src.Telegram.AllowedChatIDs)
	if src.SmartSuggest != nil {
		v := *src.SmartSuggest
		s.SmartSuggest = &v
	}
	if src.AutoApproveLocal != nil {
		v := *src.AutoApproveLocal
		s.AutoApproveLocal = &v
	}
	if src.A2AEnabled != nil {
		v := *src.A2AEnabled
		s.A2AEnabled = &v
	}
	if src.A2AAutoHandle != nil {
		v := *src.A2AAutoHandle
		s.A2AAutoHandle = &v
	}
	if src.UpdateAlerts != nil {
		v := *src.UpdateAlerts
		s.UpdateAlerts = &v
	}
	if src.DockIcon != nil {
		v := *src.DockIcon
		s.DockIcon = &v
	}
	if src.BallPos != nil {
		p := *src.BallPos
		s.BallPos = &p
	}
	if src.DockPos != nil {
		p := *src.DockPos
		s.DockPos = &p
	}
	return s
}

func (st *settingsStore) get() Settings {
	st.mu.Lock()
	s := cloneSettings(st.s)
	st.mu.Unlock()
	if s.CardGroups == nil {
		s.CardGroups = map[string]string{}
	}
	if s.CardSizes == nil {
		s.CardSizes = map[string][2]int{}
	}
	if len(s.Groups) == 0 {
		s.Groups = slices.Clone(defaultGroups)
	}
	return s
}

func (s Settings) smartSuggestEnabled() bool {
	if s.SmartSuggest == nil {
		return true
	}
	return *s.SmartSuggest
}

func (st *settingsStore) recordPrompt(text string) {
	p := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if p == "" || len([]rune(p)) > 120 {
		return
	}
	st.update(func(s *Settings) {
		s.RecentPrompts = slices.DeleteFunc(s.RecentPrompts, func(v string) bool {
			return strings.EqualFold(v, p)
		})
		s.RecentPrompts = append([]string{p}, s.RecentPrompts...)
		if len(s.RecentPrompts) > 30 {
			s.RecentPrompts = s.RecentPrompts[:30]
		}
	})
}

func (st *settingsStore) update(fn func(s *Settings)) {
	st.mu.Lock()
	if st.s.Used == nil {
		st.s.Used = map[string]int{}
	}
	fn(&st.s)
	s := cloneSettings(st.s)
	st.mu.Unlock()
	if st.path != "" {
		_ = saveSettingsAtomic(st.path, s)
	} else if st.dir != nil {
		_ = st.dir.Save("settings.json", s)
	}
}

// used records a capability use.
func (st *settingsStore) used(id string) {
	st.update(func(s *Settings) {
		s.Used[id]++
		s.Recent = append([]string{id}, slices.DeleteFunc(s.Recent, func(x string) bool { return x == id })...)
		if len(s.Recent) > 8 {
			s.Recent = s.Recent[:8]
		}
	})
}

// usedApp records a desktop app/feature launch in MRU order (persisted for
// dynamic floating-ball hover petals).
func (st *settingsStore) usedApp(appID string) {
	if appID == "" {
		return
	}
	st.update(func(s *Settings) {
		if len(s.RecentApps) > 0 && s.RecentApps[0] == appID {
			return
		}
		s.RecentApps = append([]string{appID}, slices.DeleteFunc(s.RecentApps, func(x string) bool { return x == appID })...)
		if len(s.RecentApps) > 12 {
			s.RecentApps = s.RecentApps[:12]
		}
	})
}

// togglePinnedApp pins or unpins appID on the floating-ball petals (up to 3).
// Returns true if appID is pinned after toggling.
func (st *settingsStore) togglePinnedApp(appID string) bool {
	if appID == "" {
		return false
	}
	pinned := false
	st.update(func(s *Settings) {
		if slices.Contains(s.PinnedApps, appID) {
			s.PinnedApps = slices.DeleteFunc(s.PinnedApps, func(x string) bool { return x == appID })
			pinned = false
			return
		}
		s.PinnedApps = append([]string{appID}, s.PinnedApps...)
		if len(s.PinnedApps) > 3 {
			s.PinnedApps = s.PinnedApps[:3]
		}
		pinned = true
	})
	return pinned
}

func (st *settingsStore) isAppPinned(appID string) bool {
	if st == nil || appID == "" {
		return false
	}
	return slices.Contains(st.get().PinnedApps, appID)
}

// clipPaused reports whether the history is paused now.
func (s Settings) clipPaused(now time.Time) bool {
	if !s.ClipPaused {
		return false
	}
	return s.ClipResume.IsZero() || now.Before(s.ClipResume)
}

// usageLog writes content-free usage events (plan §11.1) as JSON lines.
type usageLog struct {
	mu   sync.Mutex
	path string
}

func newUsageLog(dir *store.Dir) *usageLog {
	return &usageLog{path: filepath.Join(dir.Path(), "usage.jsonl")}
}

// log appends an event. Fields must never hold user content.
func (u *usageLog) log(event string, fields map[string]any) {
	if u == nil {
		return
	}
	m := map[string]any{"t": time.Now().UTC().Format(time.RFC3339), "event": event}
	for k, v := range fields {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	f, err := os.OpenFile(u.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	f.Write(append(b, '\n'))
	f.Close()
}
