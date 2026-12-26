package shell

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/imbridge"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// ==================== UNIFIED EXTENSIONS HUB (QODER + DS-BOT STYLE) ====================
//
// Consolidates every extensibility mechanism into one predictable left-nav Hub:
//   - Plugins    : Open Agent Plugin standard bundles (skills + hooks + MCP)
//   - Skills     : Reusable workflow skills
//   - Connectors : DS-Bot-style Recommended Connectors (GitHub + Email) + MCP servers
//   - Hooks      : Local lifecycle shell hooks
//   - Agent      : Built-in & delegated agent profiles
//   - IM         : Messaging channels (Telegram, Feishu/Lark, WeChat, DingTalk, Discord, email)
//   - App        : Built-in & custom Agent Lite mini-apps
//   - Modules    : Hidden developer Harness modules (projects layout + dedicated pages)

type extensionsUIState struct {
	tab            string // "plugins" | "skills" | "connectors" | "hooks" | "agent" | "im" | "apps" | "modules"
	showModulesNav bool   // hidden developer unlock inside Extensions

	// Focused secondary pages inside IM & Connectors
	imPage   string // "" | an imbridge platform
	connPage string // "" | "github" | "email"

	// Telegram draft state
	tgEnabled       bool
	tgToken         string
	tgShowToken     bool
	tgAllowedChats  string
	tgAllowedUsers  string
	tgStreaming     bool
	tgDeleteWebhook bool
	tgPollInterval  string
	tgBaseURL       string
	tgTesting       bool
	tgBotName       string
	tgNotice        string
	tgError         string

	// Feishu / Lark draft state
	fsEnabled        bool
	fsDomain         string // "feishu" | "lark"
	fsTransport      string // "ws" | "webhook"
	fsStreaming      bool
	fsAllowedOpenIDs string
	fsAppID          string
	fsAppSecret      string
	fsShowSecret     bool
	fsDefaultChatID  string
	fsVerifyToken    string
	fsEncryptKey     string
	fsWebhookURL     string
	fsListenAddr     string
	fsAPIBase        string
	fsTesting        bool
	fsNotice         string
	fsError          string

	// WeChat draft state
	wxEnabled      bool
	wxTesting      bool
	wxShow         bool
	wxAllowedUsers string
	wxNotice       string
	wxError        string

	// DingTalk draft state
	dtEnabled      bool
	dtTesting      bool
	dtShow         bool
	dtClientID     string
	dtClientSecret string
	dtAllowedUsers string
	dtAllowedChats string
	dtNotice       string
	dtError        string

	// Discord draft state
	dcEnabled         bool
	dcTesting         bool
	dcShow            bool
	dcToken           string
	dcAllowedUsers    string
	dcAllowedGuilds   string
	dcAllowedChannels string
	dcNotice          string
	dcError           string

	// Email channel draft state (em* below is the email connector)
	mlEnabled        bool
	mlTesting        bool
	mlShow           bool
	mlEmail          string
	mlPassword       string
	mlDisplayName    string
	mlIMAPHost       string
	mlIMAPPort       string
	mlSMTPHost       string
	mlSMTPPort       string
	mlAllowedSenders string
	mlAutoReply      bool
	mlNotice         string
	mlError          string

	chBase map[string]Settings // by platform: the settings its drafts started from
	qr     map[string]*qrLogin // by platform: a setup by scanning

	// GitHub Connector draft state
	ghEnabled      bool
	ghToken        string
	ghShowToken    bool
	ghDefaultOwner string
	ghBaseURL      string
	ghReadOnly     bool
	ghTesting      bool
	ghAccount      string
	ghNotice       string
	ghError        string

	// Email Connector draft state
	emEnabled     bool
	emPreset      string // "gmail" | "outlook" | "qq" | "163" | "feishu" | "custom"
	emEmail       string
	emPassword    string
	emShowPass    bool
	emDisplayName string
	emIMAPHost    string
	emIMAPPort    string
	emSMTPHost    string
	emSMTPPort    string
	emReadOnly    bool
	emTesting     bool
	emNotice      string
	emError       string

	// Optional connection test overrides for deterministic headless UI testing
	testTelegramFn   func(ctx context.Context, cfg imbridge.TelegramConfig) (imbridge.TelegramBotInfo, error)
	testFeishuFn     func(ctx context.Context, cfg imbridge.FeishuConfig) (imbridge.FeishuTestResult, error)
	testChannelFn    func(ctx context.Context, platform string, cfg Settings) (detail string, err error)
	feishuRegisterFn func(ctx context.Context, onQR func(imbridge.FeishuQR)) (imbridge.FeishuApp, error)
	testGitHubFn     func(ctx context.Context, cfg sysmgr.GitHubConnectorConfig) (sysmgr.GitHubUser, error)
	testEmailFn      func(ctx context.Context, cfg sysmgr.EmailConnectorConfig) (sysmgr.EmailTestResult, error)
}

var (
	extUIMu sync.Mutex
	extUIs  = map[*Shell]*extensionsUIState{}
)

func extUI(s *Shell) *extensionsUIState {
	extUIMu.Lock()
	st, ok := extUIs[s]
	extUIMu.Unlock()
	if ok {
		return st
	}
	extUIMu.Lock()
	defer extUIMu.Unlock()
	if st, ok = extUIs[s]; ok {
		return st
	}
	st = &extensionsUIState{
		tab:         "plugins",
		fsDomain:    "feishu",
		fsTransport: "ws",
		ghReadOnly:  true,
		emPreset:    "gmail",
		emReadOnly:  true,
	}
	extUIs[s] = st
	return st
}

// openExtensionsTab opens what used to be a tab of the separate 扩展 view.
// That view is retired: every tab has a Settings page, and this redirects
// to it (plugins→插件, skills→技能, connectors→连接器, im→消息渠道,
// agent→子代理, hooks→Hooks, apps→应用, modules→开发者).
func (s *Shell) openExtensionsTab(tab string) {
	st := extUI(s)
	if tab != "" {
		st.tab = tab
	}
	s.NavigateToConsoleSetting(extensionsTabToSettings(st.tab), "", "")
}

func isTelegramConnected(cfg imbridge.TelegramConfig) bool {
	return cfg.Enabled && strings.TrimSpace(cfg.BotToken) != ""
}

func isFeishuConnected(cfg imbridge.FeishuConfig) bool {
	if !cfg.Enabled {
		return false
	}
	hasApp := strings.TrimSpace(cfg.AppID) != "" && strings.TrimSpace(cfg.AppSecret) != ""
	hasWebhook := strings.TrimSpace(cfg.WebhookURL) != ""
	return hasApp || hasWebhook
}

func isGitHubConnected(cfg sysmgr.GitHubConnectorConfig) bool {
	return cfg.Enabled && strings.TrimSpace(cfg.Token) != ""
}

func isEmailConnected(cfg sysmgr.EmailConnectorConfig) bool {
	return cfg.Enabled && strings.TrimSpace(cfg.Email) != "" && strings.TrimSpace(cfg.Password) != ""
}

// ==================== SHARED DS-BOT-STYLE CARD PRIMITIVES ====================

func (s *Shell) renderExtBrandTile(monoText string, bg style.Color, fg style.Color) {
	ui.Row().Style(
		style.Width(38), style.Height(38), style.Radius(11),
		style.Align(style.Center), style.Justify(style.Center),
		style.Background(bg), style.NoShrink(true),
	).Children(func() {
		ui.Text(monoText).Style(style.Font(theme.Display), style.FontSize(14), style.FontWeight(700), style.TextColor(fg), style.SingleLine(true))
	})
}

func (s *Shell) renderExtFormField(label string, body func()) {
	ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(5)).Children(func() {
		ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
		body()
	})
}

func (s *Shell) renderExtSecretInput(key, sigKey string, dst *string, show *bool, placeholder, ariaLabel string, onChange func(string)) {
	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		s.bindInput(sigKey, dst, onChange).Password(!*show).Placeholder(placeholder).
			Key(key).Label(ariaLabel).
			Style(style.Grow(1), s.consoleInputStyle())
		eyeLbl := s.tr("显示", "Show")
		if *show {
			eyeLbl = s.tr("隐藏", "Hide")
		}
		s.consoleQuietBtn(key+"-eye", eyeLbl, func() {
			*show = !*show
			s.invalidate()
		})
	})
}

func parseCSVList(raw string) []string {
	raw = strings.ReplaceAll(raw, "，", ",")
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ==================== IM TAB (SIX CHANNELS) ====================

// channelSpec is how a platform looks in the gallery and on its page.
type channelSpec struct {
	platform, key, mono, color string
	title, short, intro, guide string
	enable, enableNote         string
}

func (s *Shell) channelSpecs() []channelSpec {
	return []channelSpec{
		{
			platform: imbridge.PlatformTelegram, key: "tg", mono: "TG", color: "#229ED9", title: "Telegram",
			short:      s.tr("Bot API 长轮询收发消息，@BotFather 1 分钟接入", "Bot API long polling via @BotFather"),
			intro:      s.tr("通过 Telegram Bot API 长轮询直接连接你的专属 Bot，无需公网地址。", "Connect your bot through the Telegram Bot API. Long polling, no public address."),
			guide:      s.tr("1. 在 Telegram 打开 @BotFather 发送 /newbot  ·  2. 设置机器人名称  ·  3. 复制 Bot Token 粘贴到下方", "1. Open @BotFather and send /newbot  ·  2. Name your bot  ·  3. Paste the token below."),
			enable:     s.tr("启用 Telegram", "Enable Telegram"),
			enableNote: s.tr("开启后通过 Bot Token 收发 Telegram 消息。", "Sends and receives Telegram messages with your bot token."),
		},
		{
			platform: imbridge.PlatformFeishu, key: "fs", mono: "飞", color: "#3370FF", title: s.tr("飞书 / Lark", "Feishu / Lark"),
			short:      s.tr("扫码创建机器人，长连接收发与流式卡片", "Scan to create a bot. Long connection & streaming cards"),
			intro:      s.tr("扫码一键创建机器人，或填入自建应用凭证。默认使用 WebSocket 长连接，无需公网地址。", "Scan to create a bot, or enter a custom app's credentials. Uses a WebSocket long connection by default, no public address."),
			guide:      s.tr("推荐扫码创建；也可在开放平台创建企业自建应用、开启机器人能力后，粘贴 App ID 与 App Secret。", "Scanning is easiest. Or create a custom app in the developer console, enable the bot, and paste its App ID and App Secret."),
			enable:     s.tr("启用飞书桥接", "Enable Feishu"),
			enableNote: s.tr("保存后立即应用到飞书 / Lark 消息桥接。", "Saving applies to the Feishu / Lark bridge at once."),
		},
		{
			platform: imbridge.PlatformWeChat, key: "wx", mono: "微", color: "#07C160", title: s.tr("微信", "WeChat"),
			short:      s.tr("官方 iLink 机器人，微信扫码登录", "Official iLink bot. Log in by scanning"),
			intro:      s.tr("通过微信官方 iLink 机器人接口连接，用微信扫码即可登录。", "Connects through WeChat's official iLink bot API. Log in by scanning with WeChat."),
			guide:      s.tr("扫码的微信号会自动成为机主并加入允许名单；登录凭证仅以 0600 权限保存在本机。", "Whoever scans becomes the owner and joins the allowlist. The login stays on this computer, readable only by you."),
			enable:     s.tr("启用微信", "Enable WeChat"),
			enableNote: s.tr("扫码成功后会自动启用。", "Turns on by itself after a scan."),
		},
		{
			platform: imbridge.PlatformDingTalk, key: "dt", mono: "钉", color: "#0089FF", title: s.tr("钉钉", "DingTalk"),
			short:      s.tr("Stream 模式机器人，无需公网 Webhook", "Stream Mode bot, no public webhook"),
			intro:      s.tr("钉钉 Stream 模式（WebSocket）机器人，无需公网 Webhook。", "A DingTalk Stream Mode (WebSocket) bot. No public webhook needed."),
			guide:      s.tr("在钉钉开放平台创建企业内部应用，添加机器人并选择 Stream 模式，复制 Client ID 与 Client Secret。", "Create an internal app in the DingTalk console, add a bot in Stream Mode, and copy the Client ID and Client Secret."),
			enable:     s.tr("启用钉钉", "Enable DingTalk"),
			enableNote: s.tr("开启后通过 Stream 长连接收发消息。", "Sends and receives messages over the stream connection."),
		},
		{
			platform: imbridge.PlatformDiscord, key: "dc", mono: "DC", color: "#5865F2", title: "Discord",
			short:      s.tr("Gateway 机器人，支持私信、频道与子区", "Gateway bot for DMs, channels & threads"),
			intro:      s.tr("通过 Discord Gateway v10（WebSocket）连接机器人，支持私信、服务器频道与子区。", "Connects a bot through Discord Gateway v10 (WebSocket): direct messages, server channels and threads."),
			guide:      s.tr("在 Discord Developer Portal 创建应用与 Bot，开启 Message Content Intent，把 Bot 邀请进服务器后粘贴 Token。", "Create an app and bot in the Discord Developer Portal, enable the Message Content Intent, invite the bot, and paste its token."),
			enable:     s.tr("启用 Discord", "Enable Discord"),
			enableNote: s.tr("频道里需要 @ 机器人才会响应。", "In channels, mention the bot to get an answer."),
		},
		{
			platform: imbridge.PlatformEmail, key: "ml", mono: "邮", color: "#EA580C", title: s.tr("邮件", "Email Channel"),
			short:      s.tr("IMAP 收信分诊，SMTP 回复", "IMAP inbox triage & SMTP replies"),
			intro:      s.tr("把一个邮箱当作消息渠道：指定发件人的来信交给助理处理。", "Uses a mailbox as a channel: mail from the senders you list goes to the assistant."),
			guide:      s.tr("请使用服务商提供的「应用专用密码」或「授权码」，不要填登录密码。", "Use an app password or authorization code from your provider, not your login password."),
			enable:     s.tr("启用邮件渠道", "Enable Email Channel"),
			enableNote: s.tr("与「连接器」里的邮箱工具相互独立。", "Independent of the email tool under Connectors."),
		},
	}
}

// channelConnected reports whether a platform is on and has what it needs.
func channelConnected(st Settings, platform string) bool {
	has := func(vs ...string) bool {
		for _, v := range vs {
			if strings.TrimSpace(v) == "" {
				return false
			}
		}
		return true
	}
	switch platform {
	case imbridge.PlatformTelegram:
		return isTelegramConnected(st.Telegram)
	case imbridge.PlatformFeishu:
		return isFeishuConnected(st.Feishu)
	case imbridge.PlatformWeChat:
		return st.WeChat.Enabled
	case imbridge.PlatformDingTalk:
		return st.DingTalk.Enabled && has(st.DingTalk.ClientID, st.DingTalk.ClientSecret)
	case imbridge.PlatformDiscord:
		return st.Discord.Enabled && has(st.Discord.BotToken)
	case imbridge.PlatformEmail:
		return st.EmailChannel.Enabled && has(st.EmailChannel.Email, st.EmailChannel.Password)
	}
	return false
}

// ---------- Drafts ----------

// channelField is one text setting of a platform: its draft on the page and
// its place in the settings.
type channelField struct {
	key string // of the signal
	ptr *string
	get func(x *Settings) string
	set func(x *Settings, v string)
}

type channelToggle struct {
	ptr *bool
	get func(x *Settings) bool
	set func(x *Settings, on bool)
}

// channelForm is the state of a platform's page.
type channelForm struct {
	enabled, testing, show *bool
	notice, err            *string
	fields                 []channelField
	toggles                []channelToggle
}

func textField(key string, ptr *string, of func(x *Settings) *string) channelField {
	return channelField{key, ptr,
		func(x *Settings) string { return strings.TrimSpace(*of(x)) },
		func(x *Settings, v string) { *of(x) = v }}
}

func listField(key string, ptr *string, of func(x *Settings) *[]string) channelField {
	return channelField{key, ptr,
		func(x *Settings) string { return strings.Join(*of(x), ", ") },
		func(x *Settings, v string) { *of(x) = parseCSVList(v) }}
}

func numberField(key string, ptr *string, of func(x *Settings) *int) channelField {
	return channelField{key, ptr,
		func(x *Settings) string {
			if *of(x) <= 0 {
				return ""
			}
			return strconv.Itoa(*of(x))
		},
		func(x *Settings, v string) {
			n, err := strconv.Atoi(v)
			if v == "" || err == nil && n > 0 && n < 65536 {
				*of(x) = n
			}
		}}
}

// choiceField is one of two values; anything else counts as def.
func choiceField(key string, ptr *string, def, other string, of func(x *Settings) *string) channelField {
	f := textField(key, ptr, of)
	f.get = func(x *Settings) string {
		if strings.EqualFold(strings.TrimSpace(*of(x)), other) {
			return other
		}
		return def
	}
	return f
}

func boolToggle(ptr *bool, of func(x *Settings) *bool) channelToggle {
	return channelToggle{ptr, func(x *Settings) bool { return *of(x) }, func(x *Settings, on bool) { *of(x) = on }}
}

// optToggle is on unless the settings say otherwise.
func optToggle(ptr *bool, of func(x *Settings) **bool) channelToggle {
	return channelToggle{ptr,
		func(x *Settings) bool { return *of(x) == nil || **of(x) },
		func(x *Settings, on bool) { *of(x) = &on }}
}

func (st *extensionsUIState) channelForm(platform string) *channelForm {
	switch platform {
	case imbridge.PlatformTelegram:
		return &channelForm{&st.tgEnabled, &st.tgTesting, &st.tgShowToken, &st.tgNotice, &st.tgError,
			[]channelField{
				textField("ext:tg:token", &st.tgToken, func(x *Settings) *string { return &x.Telegram.BotToken }),
				listField("ext:tg:chats", &st.tgAllowedChats, func(x *Settings) *[]string { return &x.Telegram.AllowedChatIDs }),
				listField("ext:tg:users", &st.tgAllowedUsers, func(x *Settings) *[]string { return &x.Telegram.AllowedUserIDs }),
				numberField("ext:tg:poll", &st.tgPollInterval, func(x *Settings) *int { return &x.Telegram.PollIntervalSec }),
				textField("ext:tg:base", &st.tgBaseURL, func(x *Settings) *string { return &x.Telegram.BaseURL }),
			},
			[]channelToggle{
				boolToggle(&st.tgEnabled, func(x *Settings) *bool { return &x.Telegram.Enabled }),
				optToggle(&st.tgStreaming, func(x *Settings) **bool { return &x.Telegram.StreamingDrafts }),
				boolToggle(&st.tgDeleteWebhook, func(x *Settings) *bool { return &x.Telegram.DeleteWebhook }),
			}}
	case imbridge.PlatformFeishu:
		return &channelForm{&st.fsEnabled, &st.fsTesting, &st.fsShowSecret, &st.fsNotice, &st.fsError,
			[]channelField{
				choiceField("ext:fs:domain", &st.fsDomain, "feishu", "lark", func(x *Settings) *string { return &x.Feishu.Domain }),
				choiceField("ext:fs:transport", &st.fsTransport, "ws", "webhook", func(x *Settings) *string { return &x.Feishu.TransportMode }),
				textField("ext:fs:appid", &st.fsAppID, func(x *Settings) *string { return &x.Feishu.AppID }),
				textField("ext:fs:secret", &st.fsAppSecret, func(x *Settings) *string { return &x.Feishu.AppSecret }),
				textField("ext:fs:chatid", &st.fsDefaultChatID, func(x *Settings) *string { return &x.Feishu.DefaultChatID }),
				textField("ext:fs:vtok", &st.fsVerifyToken, func(x *Settings) *string { return &x.Feishu.VerificationToken }),
				textField("ext:fs:ekey", &st.fsEncryptKey, func(x *Settings) *string { return &x.Feishu.EncryptKey }),
				textField("ext:fs:webhook", &st.fsWebhookURL, func(x *Settings) *string { return &x.Feishu.WebhookURL }),
				textField("ext:fs:listen", &st.fsListenAddr, func(x *Settings) *string { return &x.Feishu.ListenAddr }),
				textField("ext:fs:apibase", &st.fsAPIBase, func(x *Settings) *string { return &x.Feishu.APIBase }),
				listField("ext:fs:openids", &st.fsAllowedOpenIDs, func(x *Settings) *[]string { return &x.Feishu.AllowedOpenIDs }),
			},
			[]channelToggle{
				boolToggle(&st.fsEnabled, func(x *Settings) *bool { return &x.Feishu.Enabled }),
				optToggle(&st.fsStreaming, func(x *Settings) **bool { return &x.Feishu.StreamingCards }),
			}}
	case imbridge.PlatformWeChat:
		return &channelForm{&st.wxEnabled, &st.wxTesting, &st.wxShow, &st.wxNotice, &st.wxError,
			[]channelField{
				listField("ext:wx:users", &st.wxAllowedUsers, func(x *Settings) *[]string { return &x.WeChat.AllowedUserIDs }),
			},
			[]channelToggle{boolToggle(&st.wxEnabled, func(x *Settings) *bool { return &x.WeChat.Enabled })}}
	case imbridge.PlatformDingTalk:
		return &channelForm{&st.dtEnabled, &st.dtTesting, &st.dtShow, &st.dtNotice, &st.dtError,
			[]channelField{
				textField("ext:dt:clientid", &st.dtClientID, func(x *Settings) *string { return &x.DingTalk.ClientID }),
				textField("ext:dt:secret", &st.dtClientSecret, func(x *Settings) *string { return &x.DingTalk.ClientSecret }),
				listField("ext:dt:users", &st.dtAllowedUsers, func(x *Settings) *[]string { return &x.DingTalk.AllowedUserIDs }),
				listField("ext:dt:chats", &st.dtAllowedChats, func(x *Settings) *[]string { return &x.DingTalk.AllowedChatIDs }),
			},
			[]channelToggle{boolToggle(&st.dtEnabled, func(x *Settings) *bool { return &x.DingTalk.Enabled })}}
	case imbridge.PlatformDiscord:
		return &channelForm{&st.dcEnabled, &st.dcTesting, &st.dcShow, &st.dcNotice, &st.dcError,
			[]channelField{
				textField("ext:dc:token", &st.dcToken, func(x *Settings) *string { return &x.Discord.BotToken }),
				listField("ext:dc:users", &st.dcAllowedUsers, func(x *Settings) *[]string { return &x.Discord.AllowedUserIDs }),
				listField("ext:dc:guilds", &st.dcAllowedGuilds, func(x *Settings) *[]string { return &x.Discord.AllowedGuildIDs }),
				listField("ext:dc:channels", &st.dcAllowedChannels, func(x *Settings) *[]string { return &x.Discord.AllowedChannelIDs }),
			},
			[]channelToggle{boolToggle(&st.dcEnabled, func(x *Settings) *bool { return &x.Discord.Enabled })}}
	}
	return &channelForm{&st.mlEnabled, &st.mlTesting, &st.mlShow, &st.mlNotice, &st.mlError,
		[]channelField{
			textField("ext:ml:email", &st.mlEmail, func(x *Settings) *string { return &x.EmailChannel.Email }),
			textField("ext:ml:pass", &st.mlPassword, func(x *Settings) *string { return &x.EmailChannel.Password }),
			textField("ext:ml:name", &st.mlDisplayName, func(x *Settings) *string { return &x.EmailChannel.DisplayName }),
			textField("ext:ml:imaphost", &st.mlIMAPHost, func(x *Settings) *string { return &x.EmailChannel.IMAPHost }),
			numberField("ext:ml:imapport", &st.mlIMAPPort, func(x *Settings) *int { return &x.EmailChannel.IMAPPort }),
			textField("ext:ml:smtphost", &st.mlSMTPHost, func(x *Settings) *string { return &x.EmailChannel.SMTPHost }),
			numberField("ext:ml:smtpport", &st.mlSMTPPort, func(x *Settings) *int { return &x.EmailChannel.SMTPPort }),
			listField("ext:ml:senders", &st.mlAllowedSenders, func(x *Settings) *[]string { return &x.EmailChannel.AllowedSenders }),
		},
		[]channelToggle{
			boolToggle(&st.mlEnabled, func(x *Settings) *bool { return &x.EmailChannel.Enabled }),
			boolToggle(&st.mlAutoReply, func(x *Settings) *bool { return &x.EmailChannel.AutoReply }),
		}}
}

// loadChannelForm fills a page's drafts from cur and remembers what they
// started from.
func (s *Shell) loadChannelForm(platform string, cur Settings) {
	st := extUI(s)
	f := st.channelForm(platform)
	for _, fd := range f.fields {
		s.setStr(fd.key, fd.ptr, fd.get(&cur))
	}
	for _, tg := range f.toggles {
		*tg.ptr = tg.get(&cur)
	}
	if st.chBase == nil {
		st.chBase = map[string]Settings{}
	}
	st.chBase[platform] = cur
}

// applyChannelDraft writes what the user changed on the page into x and
// leaves everything else as stored: settings the page does not show, and
// those saved elsewhere while it was open.
func (s *Shell) applyChannelDraft(platform string, x *Settings) {
	st := extUI(s)
	base, loaded := st.chBase[platform]
	f := st.channelForm(platform)
	for _, fd := range f.fields {
		if v := strings.TrimSpace(s.strSig(fd.key, fd.ptr).Peek()); v != fd.get(&base) {
			fd.set(x, v)
		}
	}
	for _, tg := range f.toggles {
		if loaded && *tg.ptr != tg.get(&base) {
			tg.set(x, *tg.ptr)
		}
	}
}

// channelDraft is the stored settings with platform's page applied.
func (s *Shell) channelDraft(platform string) Settings {
	x := Settings{}
	if s.settings != nil {
		x = s.settings.get()
	}
	s.applyChannelDraft(platform, &x)
	return x
}

func (s *Shell) buildFeishuDraftConfig(*extensionsUIState) imbridge.FeishuConfig {
	return s.channelDraft(imbridge.PlatformFeishu).Feishu
}

// addAllowDraft shows a sender admitted by a click in the page's lists too,
// next to edits not saved yet.
func (s *Shell) addAllowDraft(platform, user, chat string) {
	st := extUI(s)
	base, loaded := st.chBase[platform]
	if !loaded {
		return
	}
	for _, fd := range st.channelForm(platform).fields {
		users, chats, _ := channelAllowLists(&base, platform)
		add := func(list *[]string, id string) {
			if list == nil || id == "" {
				return
			}
			was := fd.get(&base)
			old := *list
			if *list = withID(old, id); fd.get(&base) == was {
				*list = old // another field
				return
			}
			s.setStr(fd.key, fd.ptr, strings.Join(withID(parseCSVList(s.strSig(fd.key, fd.ptr).Peek()), id), ", "))
		}
		add(users, user)
		add(chats, chat)
	}
	st.chBase[platform] = base
}

func (s *Shell) openChannelPage(platform string, cur Settings) {
	st := extUI(s)
	st.imPage = platform
	s.loadChannelForm(platform, cur)
	f := st.channelForm(platform)
	*f.testing, *f.show, *f.notice, *f.err = false, false, "", ""
	s.invalidate()
}

// channelSummary names the account behind a connected platform.
func (s *Shell) channelSummary(platform string, cur Settings, st *extensionsUIState) string {
	switch platform {
	case imbridge.PlatformTelegram:
		if st.tgBotName != "" {
			return "@" + strings.TrimPrefix(st.tgBotName, "@")
		}
		return maskAPIKey(cur.Telegram.BotToken)
	case imbridge.PlatformFeishu:
		dom := s.tr("飞书", "Feishu")
		if strings.EqualFold(cur.Feishu.Domain, "lark") {
			dom = "Lark"
		}
		if hasFeishuApp(cur.Feishu) {
			return dom + " · App " + strings.TrimSpace(cur.Feishu.AppID)
		}
		return dom + " · Webhook"
	case imbridge.PlatformWeChat:
		return s.tr("iLink 机器人", "iLink bot")
	case imbridge.PlatformDingTalk:
		return "Stream · " + strings.TrimSpace(cur.DingTalk.ClientID)
	case imbridge.PlatformDiscord:
		return "Gateway · " + maskAPIKey(cur.Discord.BotToken)
	}
	return strings.TrimSpace(cur.EmailChannel.Email)
}

// ---------- Channel form pieces (the page is renderChannelCards) ----------

func (s *Shell) renderChannelSwitch(key, label, note string, f *channelForm, on *bool) {
	ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Width(style.Fill)).Children(func() {
		sw(key, label, *on, func(next bool) {
			*on, *f.err = next, ""
			s.invalidate()
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
			ui.Text(label).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(note).Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3))
		})
	})
}

func (f *channelForm) field(key string) channelField {
	for _, fd := range f.fields {
		if fd.key == key {
			return fd
		}
	}
	panic("no channel field " + key)
}

func (s *Shell) renderChannelInput(f *channelForm, key, label, placeholder string) {
	fd := f.field(key)
	s.renderExtFormField(label, func() {
		s.bindInput(key, fd.ptr, func(string) { *f.err = "" }).Placeholder(placeholder).Key(strings.ReplaceAll(key, ":", "-")+"-in").
			Label(label).Style(style.Width(style.Fill), s.consoleInputStyle())
	})
}

func (s *Shell) renderChannelSecret(f *channelForm, key, label, placeholder, saved string) {
	fd := f.field(key)
	caption := label
	if m := maskAPIKey(saved); m != "" {
		caption += fmt.Sprintf(s.tr("（已保存：%s）", " (saved: %s)"), m)
	}
	s.renderExtFormField(caption, func() {
		s.renderExtSecretInput(strings.ReplaceAll(key, ":", "-")+"-in", key, fd.ptr, f.show, placeholder, label, func(string) { *f.err = "" })
	})
}

func (s *Shell) channelFieldRow(body func()) {
	ui.Row().Style(style.Gap(12), style.Width(style.Fill)).Children(body)
}

// renderChannelChoice is a row of pills for one of a few values.
func (s *Shell) renderChannelChoice(key, label, cur string, opts [][2]string, pick func(id string)) {
	ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
		ui.Text(label).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
		for _, o := range opts {
			bg, fg, fw := theme.SurfaceContainer, theme.Ink2, style.Weight(500)
			h, r := float32(28), float32(999)
			if o[0] == cur {
				bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
			}
			if inSettingsKit() { // Alma: radius 6, the picked one in the foreground ink
				h, r = mgBtnSmH, mgBtnRadius
				if o[0] == cur {
					bg, fg, fw = theme.Ink, theme.SurfaceLowest, style.Weight(500)
				}
			}
			ui.Row().Key(key+"-"+o[0]).Style(
				style.Height(h), style.Padding(0, 12), style.Radius(r), style.Align(style.Center),
				style.Background(bg), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(o[1]).Children(func() {
				ui.Text(o[1]).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
			}).OnClick(func() {
				pick(o[0])
				s.invalidate()
			})
		}
	})
}

func (s *Shell) renderFailClosedNote(text string) {
	ui.Text("🔒 "+s.tr("默认拒绝：", "Closed by default: ")+text).Style(style.FontSize(11.5), style.LineHeight(1.5), style.TextColor(theme.Ink3))
}

func (s *Shell) renderTelegramFields(cur Settings, st *extensionsUIState, f *channelForm) {
	s.renderChannelSecret(f, "ext:tg:token", "Bot Token", "123456789:AAH…", cur.Telegram.BotToken)
	s.channelFieldRow(func() {
		s.renderChannelInput(f, "ext:tg:users", s.tr("允许的用户 ID（逗号分隔）", "Allowed user IDs (comma-separated)"), "12345678")
		s.renderChannelInput(f, "ext:tg:chats", s.tr("允许的 Chat ID（逗号分隔）", "Allowed chat IDs (comma-separated)"), "12345678, -100987654321")
	})
	s.renderFailClosedNote(s.tr("两个名单都为空时，机器人不回应任何人。请用下方的机主配对码，或填写 ID。只填群 Chat ID 时，群内任何人都能使用。", "With both lists empty the bot answers nobody. Use the owner pairing code below, or list IDs. If you list only a group chat ID, anybody in that group can use the bot."))
	s.renderChannelSwitch("ext-tg-stream-sw", s.tr("流式草稿", "Streaming Drafts"), s.tr("回复生成时逐步更新同一条消息。", "Updates one message while the reply is being written."), f, &st.tgStreaming)
	s.renderChannelSwitch("ext-tg-delwh-sw", s.tr("连接时删除已有 Webhook", "Delete Existing Webhook"), s.tr("此 Bot 曾设置过 Webhook 时，长轮询收不到消息；开启后会移除它，原先使用该 Webhook 的服务将不再收到消息。", "Long polling gets nothing while the bot has a webhook. This removes it, and whatever used that webhook stops receiving messages."), f, &st.tgDeleteWebhook)
	s.channelFieldRow(func() {
		ui.Box().Style(style.Width(200)).Children(func() {
			s.renderChannelInput(f, "ext:tg:poll", s.tr("轮询间隔（秒）", "Poll interval (sec)"), "2")
		})
	})
}

func (s *Shell) renderFeishuQRCard(cur Settings, st *extensionsUIState) {
	s.renderQRLoginCard(imbridge.PlatformFeishu, qrCardText{
		title:     s.tr("扫码一键创建机器人（免填密钥）", "Create a Bot by Scanning (No Secrets to Copy)"),
		body:      s.tr("用飞书 / Lark 手机端扫码确认，即可自动创建机器人、填好 App ID 与 App Secret、启用长连接，并把你加入允许名单。请先在下方选好服务区域。首次使用可能需要下载飞书官方命令行工具 lark-cli。", "Confirm in the Feishu / Lark mobile app. This creates the bot, fills in its credentials, turns on the long connection and adds you to the allowlist. Pick the region below first. The first run may download lark-cli, Feishu's official command-line tool."),
		start:     s.tr("生成飞书二维码", "Show Feishu QR Code"),
		again:     s.tr("重新扫码创建", "Create Another by Scanning"),
		waiting:   s.tr("等待扫码…", "Waiting for scan…"),
		confirmed: s.tr("已确认，机器人已创建", "Confirmed. The bot is ready"),
	}, hasFeishuApp(cur.Feishu), func() { s.startFeishuQR(st.fsDomain) })
}

func (s *Shell) renderWeixinQRCard() {
	owner, in := s.weixinLoggedIn()
	body := s.tr("点击后用手机微信扫描二维码并确认，即可登录机器人。", "Show the code, scan it with WeChat on your phone and confirm to log the bot in.")
	if in {
		body = s.tr("已登录，机主：", "Logged in. Owner: ") + owner
	}
	s.renderQRLoginCard(imbridge.PlatformWeChat, qrCardText{
		title:     s.tr("微信扫码登录", "Log In with WeChat"),
		body:      body,
		start:     s.tr("使用微信扫码", "Scan QR with WeChat"),
		again:     s.tr("重新扫码", "Re-scan"),
		waiting:   s.tr("等待扫码…", "Waiting for scan…"),
		confirmed: s.tr("已确认，登录成功", "Confirmed. Logged in"),
	}, in, s.startWeixinQR)
}

func (s *Shell) renderFeishuFields(cur Settings, st *extensionsUIState, f *channelForm) {
	s.renderChannelChoice("ext-fs-dom", s.tr("服务区域：", "Region:"), st.fsDomain, [][2]string{
		{"feishu", s.tr("飞书 (open.feishu.cn)", "Feishu (open.feishu.cn)")},
		{"lark", s.tr("Lark 国际版 (open.larksuite.com)", "Lark (open.larksuite.com)")},
	}, func(id string) { s.setStr("ext:fs:domain", &st.fsDomain, id) })
	s.renderChannelChoice("ext-fs-tm", s.tr("接收方式：", "Transport:"), st.fsTransport, [][2]string{
		{"ws", s.tr("长连接（推荐，无需公网）", "Long connection (no public address)")},
		{"webhook", s.tr("事件回调 Webhook", "Event webhook")},
	}, func(id string) { s.setStr("ext:fs:transport", &st.fsTransport, id) })
	s.channelFieldRow(func() {
		s.renderChannelInput(f, "ext:fs:appid", "App ID", "cli_a1b2c3d4e5f6…")
		s.renderChannelSecret(f, "ext:fs:secret", "App Secret", "App Secret…", cur.Feishu.AppSecret)
	})
	s.channelFieldRow(func() {
		s.renderChannelInput(f, "ext:fs:openids", s.tr("允许的 Open ID（逗号分隔）", "Allowed open IDs (comma-separated)"), "ou_…")
		s.renderChannelInput(f, "ext:fs:chatid", s.tr("默认会话 Chat ID（选填）", "Default chat ID (optional)"), "oc_…")
	})
	s.renderFailClosedNote(s.tr("名单为空时机器人不回应任何人。扫码创建会自动加入你的 Open ID，也可以用下方的机主配对码。", "With an empty list the bot answers nobody. Scanning adds your open ID by itself; the owner pairing code below works too."))
	s.renderChannelSwitch("ext-fs-stream-sw", s.tr("流式卡片", "Streaming Cards"), s.tr("用消息卡片实时显示正在生成的回复。", "Shows the reply in a card while it is being written."), f, &st.fsStreaming)
	if st.fsTransport == "webhook" {
		s.channelFieldRow(func() {
			s.renderChannelInput(f, "ext:fs:vtok", "Verification Token", "vtok_…")
			s.renderChannelInput(f, "ext:fs:ekey", "Encrypt Key", "encrypt_key…")
		})
		s.renderChannelInput(f, "ext:fs:listen", s.tr("回调监听地址", "Listen address"), imbridge.DefaultListenAddr)
	}
	s.renderChannelInput(f, "ext:fs:webhook", s.tr("自定义机器人 Webhook URL（仅用于发送测试与提醒，选填）", "Custom bot webhook URL (for tests and alerts only, optional)"), "https://open.feishu.cn/open-apis/bot/v2/hook/…")
}

func (s *Shell) renderDingTalkFields(cur Settings, f *channelForm) {
	s.channelFieldRow(func() {
		s.renderChannelInput(f, "ext:dt:clientid", "Client ID", "dingxxxxxxxx")
		s.renderChannelSecret(f, "ext:dt:secret", "Client Secret", "Client Secret…", cur.DingTalk.ClientSecret)
	})
	s.channelFieldRow(func() {
		s.renderChannelInput(f, "ext:dt:users", s.tr("允许的用户 ID（逗号分隔）", "Allowed user IDs (comma-separated)"), "manager1234")
		s.renderChannelInput(f, "ext:dt:chats", s.tr("允许的会话 ID（逗号分隔）", "Allowed chat IDs (comma-separated)"), "cid…")
	})
	s.renderFailClosedNote(s.tr("两个名单都为空时，机器人不回应任何人。请用下方的机主配对码，或填写 ID。", "With both lists empty the bot answers nobody. Use the owner pairing code below, or list IDs."))
}

func (s *Shell) renderDiscordFields(cur Settings, f *channelForm) {
	s.renderChannelSecret(f, "ext:dc:token", "Bot Token", "MTIz…", cur.Discord.BotToken)
	s.renderChannelInput(f, "ext:dc:users", s.tr("允许的用户 ID（逗号分隔）", "Allowed user IDs (comma-separated)"), "80351110224678912")
	s.channelFieldRow(func() {
		s.renderChannelInput(f, "ext:dc:guilds", s.tr("允许的服务器 ID（逗号分隔）", "Allowed server IDs (comma-separated)"), "197038439483310086")
		s.renderChannelInput(f, "ext:dc:channels", s.tr("允许的频道 ID（逗号分隔）", "Allowed channel IDs (comma-separated)"), "41771983423143937")
	})
	s.renderFailClosedNote(s.tr("名单全部为空时，机器人不回应任何人。只填服务器或频道时，其中任何人都能使用；同时填写用户 ID 可以限定到人。", "With all lists empty the bot answers nobody. If you list only servers or channels, anybody in them can use the bot; add user IDs to limit it to those people."))
}

func (s *Shell) renderEmailChannelFields(cur Settings, st *extensionsUIState, f *channelForm) {
	opts := [][2]string{}
	active := "custom"
	for _, p := range sysmgr.EmailPresets() {
		opts = append(opts, [2]string{p.ID, s.tr(p.NameZH, p.Name)})
		if p.ID != "custom" && strings.TrimSpace(s.strSig("ext:ml:imaphost", &st.mlIMAPHost).Peek()) == p.IMAPHost {
			active = p.ID
		}
	}
	s.renderChannelChoice("ext-ml-preset", s.tr("服务商：", "Provider:"), active, opts, func(id string) {
		p, _ := sysmgr.EmailPresetByID(id)
		if id == "custom" && active == "custom" {
			return // keeps what was typed
		}
		s.setStr("ext:ml:imaphost", &st.mlIMAPHost, p.IMAPHost)
		s.setStr("ext:ml:imapport", &st.mlIMAPPort, strconv.Itoa(p.IMAPPort))
		s.setStr("ext:ml:smtphost", &st.mlSMTPHost, p.SMTPHost)
		s.setStr("ext:ml:smtpport", &st.mlSMTPPort, strconv.Itoa(p.SMTPPort))
	})
	s.channelFieldRow(func() {
		s.renderChannelInput(f, "ext:ml:email", s.tr("邮箱地址", "Email address"), "you@example.com")
		s.renderChannelSecret(f, "ext:ml:pass", s.tr("应用专用密码 / 授权码", "App password"), "••••••••", cur.EmailChannel.Password)
	})
	s.renderChannelInput(f, "ext:ml:name", s.tr("发件人名称（选填）", "Display name (optional)"), "Agent Lite")
	s.channelFieldRow(func() {
		s.renderChannelInput(f, "ext:ml:imaphost", s.tr("IMAP 服务器", "IMAP host"), "imap.example.com")
		s.renderChannelInput(f, "ext:ml:imapport", s.tr("IMAP 端口", "IMAP port"), "993")
	})
	s.channelFieldRow(func() {
		s.renderChannelInput(f, "ext:ml:smtphost", s.tr("SMTP 服务器", "SMTP host"), "smtp.example.com")
		s.renderChannelInput(f, "ext:ml:smtpport", s.tr("SMTP 端口", "SMTP port"), "465")
	})
	s.renderChannelInput(f, "ext:ml:senders", s.tr("允许的发件人（必填，逗号分隔）", "Allowed senders (required, comma-separated)"), "me@example.com, @mycompany.com")
	s.renderFailClosedNote(s.tr("只处理名单内发件人的来信，其他邮件会被忽略。", "Only mail from the listed senders is handled. All other mail is ignored."))
	note := s.tr("关闭（推荐）：来信进入收件箱分诊，项目的回复先存为草稿，由你确认后才发出。", "Off (recommended): mail goes to the inbox for triage, and a project's reply waits as a draft until you confirm it.")
	if st.mlAutoReply {
		note = s.tr("开启：项目的回复会直接通过 SMTP 发出。自动回复、群发与退信不会被回复，以防止邮件循环。", "On: a project's reply is sent over SMTP at once. Automatic mail, bulk mail and bounces are never answered, to prevent loops.")
	}
	s.renderChannelSwitch("ext-ml-auto-sw", s.tr("自动回复", "Automatic Replies"), note, f, &st.mlAutoReply)
}

// renderEmailDraftsCard lists the replies that wait for a yes.
func (s *Shell) renderEmailDraftsCard() {
	hub := s.runningHub()
	if hub == nil {
		return
	}
	bridge, ok := hub.Channel(imbridge.PlatformEmail).(*imbridge.EmailBridge)
	if !ok {
		return
	}
	drafts := bridge.PendingReplies()
	if len(drafts) == 0 {
		return
	}
	s.consoleCard("ext-ml-drafts", func() {
		ui.Text(s.tr("待确认的回复", "Replies Awaiting Confirmation")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		for _, d := range drafts {
			ui.Column().Key("ext-ml-draft-"+d.ID).Style(style.Gap(6), style.Width(style.Fill)).Children(func() {
				ui.Text(d.To+" · "+oneLine(d.Subject, 100)).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
				ui.Text(d.Text).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink)).Selectable()
				ui.Row().Style(style.Gap(8)).Children(func() {
					s.consoleTintedBtn("ext-ml-send-"+d.ID, s.tr("确认发送", "Send"), func() {
						go func() {
							ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
							defer cancel()
							res := bridge.ConfirmReply(ctx, d.ID, d.Text)
							s.onMain(func() {
								if res.Err != nil {
									s.consoleToast(s.tr("发送失败：", "Send failed: ") + res.Err.Error())
								} else {
									s.consoleToast(s.tr("已发送给 ", "Sent to ") + d.To)
								}
							})
						}()
					})
					s.consoleMutedGhostBtn("ext-ml-drop-"+d.ID, s.tr("丢弃", "Discard"), true, func() {
						bridge.DiscardReply(d.ID)
						s.invalidate()
					})
				})
			})
		}
	})
}

// ---------- Test, save, disconnect ----------

// channelMissing says what platform still needs before it can run.
func (s *Shell) channelMissing(platform string, x Settings) string {
	switch platform {
	case imbridge.PlatformTelegram:
		if x.Telegram.BotToken == "" {
			return s.tr("请先填写 Bot Token", "Enter a bot token first")
		}
	case imbridge.PlatformFeishu:
		c := x.Feishu
		if !hasFeishuApp(c) && c.WebhookURL == "" {
			return s.tr("请先扫码，或填写 App ID + App Secret", "Scan first, or enter an App ID and App Secret")
		}
		if hasFeishuApp(c) && !feishuUsesWS(c) && c.VerificationToken == "" && c.EncryptKey == "" {
			return s.tr("事件回调方式需要 Verification Token 或 Encrypt Key", "The event webhook needs a Verification Token or an Encrypt Key")
		}
	case imbridge.PlatformWeChat:
		if _, in := s.weixinLoggedIn(); !in {
			return s.tr("请先用微信扫码登录", "Log in by scanning with WeChat first")
		}
	case imbridge.PlatformDingTalk:
		if x.DingTalk.ClientID == "" || x.DingTalk.ClientSecret == "" {
			return s.tr("请先填写 Client ID 与 Client Secret", "Enter the Client ID and Client Secret first")
		}
	case imbridge.PlatformDiscord:
		if x.Discord.BotToken == "" {
			return s.tr("请先填写 Bot Token", "Enter a bot token first")
		}
	case imbridge.PlatformEmail:
		if c := x.EmailChannel; c.Email == "" || c.Password == "" || c.IMAPHost == "" || c.SMTPHost == "" {
			return s.tr("请先填写邮箱、授权码与 IMAP / SMTP 服务器", "Enter the address, app password and IMAP / SMTP hosts first")
		}
	}
	return ""
}

// testChannel tries x's credentials for platform.
func (s *Shell) testChannel(ctx context.Context, st *extensionsUIState, platform string, x Settings) (detail string, err error) {
	if st.testChannelFn != nil {
		return st.testChannelFn(ctx, platform, x)
	}
	switch platform {
	case imbridge.PlatformTelegram:
		test := imbridge.NewTelegramBridge(x.Telegram).TestConnection
		if st.testTelegramFn != nil {
			test = func(ctx context.Context) (imbridge.TelegramBotInfo, error) { return st.testTelegramFn(ctx, x.Telegram) }
		}
		info, err := test(ctx)
		if err != nil {
			return "", err
		}
		s.onMain(func() { st.tgBotName = info.Username })
		return fmt.Sprintf(s.tr("@%s（%s）", "@%s (%s)"), info.Username, info.FirstName), nil
	case imbridge.PlatformFeishu:
		test := imbridge.NewFeishuBridge(x.Feishu).TestConnection
		if st.testFeishuFn != nil {
			test = func(ctx context.Context) (imbridge.FeishuTestResult, error) { return st.testFeishuFn(ctx, x.Feishu) }
		}
		res, err := test(ctx)
		return res.Detail, err
	case imbridge.PlatformDingTalk:
		return x.DingTalk.ClientID, imbridge.NewDingTalkBridge(x.DingTalk).TestConnection(ctx)
	case imbridge.PlatformDiscord:
		return imbridge.NewDiscordBridge(x.Discord).TestConnection(ctx)
	case imbridge.PlatformEmail:
		return x.EmailChannel.Email, imbridge.NewEmailBridge(x.EmailChannel).TestConnection(ctx)
	}
	return "", nil
}

func (s *Shell) renderChannelActions(sp channelSpec, cur Settings, st *extensionsUIState, f *channelForm) {
	kp := "ext-" + sp.key
	say := func(notice, trouble string) {
		*f.notice, *f.err = notice, trouble
		s.invalidate()
	}
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		if sp.platform != imbridge.PlatformWeChat {
			label := s.tr("测试连接", "Test Connection")
			if *f.testing {
				label = s.tr("测试中…", "Testing…")
			}
			s.consoleQuietBtn(kp+"-test", label, func() {
				if *f.testing {
					return
				}
				x := s.channelDraft(sp.platform)
				if missing := s.channelMissing(sp.platform, x); missing != "" {
					say("", missing)
					return
				}
				*f.testing = true
				say("", "")
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					detail, err := s.testChannel(ctx, st, sp.platform, x)
					s.onMain(func() {
						*f.testing = false
						if err != nil {
							say("", s.tr("连接失败：", "Connection failed: ")+err.Error())
						} else {
							say(s.tr("连接成功：", "Connected: ")+detail, "")
						}
					})
				}()
			})
		}

		s.consolePrimaryBtn(kp+"-save", s.tr("保存", "Save"), func() {
			x := s.channelDraft(sp.platform)
			if *f.enabled {
				missing := s.channelMissing(sp.platform, x)
				if missing == "" && sp.platform == imbridge.PlatformEmail && len(x.EmailChannel.AllowedSenders) == 0 {
					missing = s.tr("请至少填写一个允许的发件人", "List at least one allowed sender")
				}
				if missing != "" {
					say("", missing)
					return
				}
			}
			var err error
			if sp.platform == imbridge.PlatformFeishu {
				err = s.applyFeishuConfig(x.Feishu, true)
			} else {
				err = s.saveChannel(sp.platform, func(x *Settings) { s.applyChannelDraft(sp.platform, x) })
			}
			if s.settings != nil {
				s.loadChannelForm(sp.platform, s.settings.get())
			}
			if err != nil {
				say("", s.tr("已保存，但启动失败：", "Saved, but it could not start: ")+err.Error())
				return
			}
			say(s.tr("已保存 ", "Saved ")+sp.title+s.tr(" 配置", " settings"), "")
			s.consoleToast(*f.notice)
		})

		loggedIn := false
		if sp.platform == imbridge.PlatformWeChat {
			_, loggedIn = s.weixinLoggedIn()
		}
		if loggedIn || channelConnected(cur, sp.platform) || s.channelMissing(sp.platform, cur) == "" {
			s.consoleGhostBtn(kp+"-disconnect", s.tr("断开连接", "Disconnect"), func() {
				err := s.disconnectChannel(sp.platform)
				if err != nil {
					say("", err.Error())
					return
				}
				say(fmt.Sprintf(s.tr("已断开并清除%s凭证与机主配对", "Disconnected %s and cleared its credentials and paired owners"), " "+sp.title+" "), "")
			})
		}
	})
	if *f.notice != "" {
		ui.Text(*f.notice).Key(kp+"-notice").Style(style.FontSize(12), style.TextColor(theme.OkFg))
	}
	if *f.err != "" {
		ui.Text(*f.err).Key(kp+"-error").Style(style.FontSize(12), style.TextColor(theme.ErrFg))
	}
}

// disconnectChannel forgets a platform: its login, its lists and its paired
// owners.
func (s *Shell) disconnectChannel(platform string) error {
	s.cancelQRLogin(platform)
	*s.qrLoginFor(platform) = qrLogin{gen: s.qrLoginFor(platform).gen}
	for _, id := range s.channelOwners(platform) {
		if err := s.removeChannelOwner(platform, id); err != nil {
			return err
		}
	}
	var wx imbridge.WeChatConfig
	if s.settings != nil {
		wx = s.weixinLoginConfig(s.settings.get().WeChat)
	}
	err := s.saveChannel(platform, func(x *Settings) {
		switch platform {
		case imbridge.PlatformTelegram:
			x.Telegram = imbridge.TelegramConfig{}
		case imbridge.PlatformFeishu:
			x.Feishu = imbridge.FeishuConfig{}
		case imbridge.PlatformWeChat:
			x.WeChat = imbridge.WeChatConfig{}
		case imbridge.PlatformDingTalk:
			x.DingTalk = imbridge.DingTalkConfig{}
		case imbridge.PlatformDiscord:
			x.Discord = imbridge.DiscordConfig{}
		case imbridge.PlatformEmail:
			x.EmailChannel = imbridge.EmailChannelConfig{}
		}
	})
	if platform == imbridge.PlatformWeChat {
		if lerr := imbridge.NewWeixinBridge(wx).Logout(); lerr != nil {
			err = lerr
		}
	}
	if platform == imbridge.PlatformTelegram {
		extUI(s).tgBotName = ""
	}
	if s.settings != nil {
		s.loadChannelForm(platform, s.settings.get())
	}
	return err
}

// ==================== CONNECTORS TAB (DS-BOT STYLE: GITHUB + EMAIL + MCP) ====================

func (s *Shell) openGitHubConfigPage(cur Settings, st *extensionsUIState) {
	st.connPage = "github"
	st.ghEnabled = cur.GitHub.Enabled
	// Default ReadOnly to true when configuring fresh (no token saved yet).
	if strings.TrimSpace(cur.GitHub.Token) == "" && !cur.GitHub.Enabled {
		st.ghReadOnly = true
	} else {
		st.ghReadOnly = cur.GitHub.ReadOnly
	}
	st.ghShowToken = false
	st.ghNotice = ""
	st.ghError = ""
	st.ghTesting = false
	s.setStr("ext:gh:token", &st.ghToken, cur.GitHub.Token)
	s.setStr("ext:gh:owner", &st.ghDefaultOwner, cur.GitHub.DefaultOwner)
	s.setStr("ext:gh:base", &st.ghBaseURL, cur.GitHub.BaseURL)
	s.invalidate()
}

func (s *Shell) openEmailConfigPage(cur Settings, st *extensionsUIState) {
	st.connPage = "email"
	resolved := sysmgr.ResolveEmailConfig(cur.Email)
	st.emEnabled = cur.Email.Enabled
	if strings.TrimSpace(cur.Email.Email) == "" && !cur.Email.Enabled {
		st.emReadOnly = true
		st.emPreset = "gmail"
		p, _ := sysmgr.EmailPresetByID("gmail")
		resolved.IMAPHost = p.IMAPHost
		resolved.IMAPPort = p.IMAPPort
		resolved.SMTPHost = p.SMTPHost
		resolved.SMTPPort = p.SMTPPort
	} else {
		st.emReadOnly = cur.Email.ReadOnly
		st.emPreset = resolved.Preset
	}
	st.emShowPass = false
	st.emNotice = ""
	st.emError = ""
	st.emTesting = false
	s.setStr("ext:em:email", &st.emEmail, resolved.Email)
	s.setStr("ext:em:pass", &st.emPassword, resolved.Password)
	s.setStr("ext:em:name", &st.emDisplayName, resolved.DisplayName)
	s.setStr("ext:em:imaphost", &st.emIMAPHost, resolved.IMAPHost)
	s.setStr("ext:em:imapport", &st.emIMAPPort, strconv.Itoa(resolved.IMAPPort))
	s.setStr("ext:em:smtphost", &st.emSMTPHost, resolved.SMTPHost)
	s.setStr("ext:em:smtpport", &st.emSMTPPort, strconv.Itoa(resolved.SMTPPort))
	s.invalidate()
}

func (s *Shell) applyEmailPresetToDraft(st *extensionsUIState, presetID string) {
	cfg := sysmgr.EmailConnectorConfig{}
	sysmgr.ApplyEmailPreset(&cfg, presetID)
	st.emPreset = cfg.Preset
	if cfg.Preset != "custom" {
		s.setStr("ext:em:imaphost", &st.emIMAPHost, cfg.IMAPHost)
		s.setStr("ext:em:imapport", &st.emIMAPPort, strconv.Itoa(cfg.IMAPPort))
		s.setStr("ext:em:smtphost", &st.emSMTPHost, cfg.SMTPHost)
		s.setStr("ext:em:smtpport", &st.emSMTPPort, strconv.Itoa(cfg.SMTPPort))
	}
	st.emError = ""
	s.invalidate()
}

// connectorConfigInline holds a connector's credential form where its row
// opens on 设置 → 连接器.
func (s *Shell) connectorConfigInline(key string, body func()) {
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(sgStackY)).Children(body)
}

func (s *Shell) buildGitHubDraftConfig(st *extensionsUIState) sysmgr.GitHubConnectorConfig {
	return sysmgr.GitHubConnectorConfig{
		Enabled:      st.ghEnabled,
		Token:        strings.TrimSpace(s.strSig("ext:gh:token", &st.ghToken).Peek()),
		DefaultOwner: strings.TrimSpace(s.strSig("ext:gh:owner", &st.ghDefaultOwner).Peek()),
		BaseURL:      strings.TrimSpace(s.strSig("ext:gh:base", &st.ghBaseURL).Peek()),
		ReadOnly:     st.ghReadOnly,
	}
}

func (s *Shell) renderGitHubConfigPage(cur Settings, st *extensionsUIState) {
	connected := isGitHubConnected(cur.GitHub)
	badgeText, badgeBg, badgeFg := s.tr("未连接", "Not connected"), theme.SurfaceContainer, theme.Ink3
	if connected {
		badgeText, badgeBg, badgeFg = s.tr("已连接", "Connected"), theme.OkBg, theme.OkFg
	}

	s.connectorConfigInline("c-ext-conn-gh", func() {
			s.consoleCard("ext-gh-header", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					s.renderExtBrandTile("GH", style.Hex("#24292F"), style.Hex("#FFFFFF"))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Text("GitHub Connector").Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
							s.consolePill(badgeText, badgeBg, badgeFg)
							if st.ghAccount != "" {
								s.consolePill("@"+st.ghAccount, theme.SurfaceLowest, theme.Ink2)
							}
						})
						ui.Text(s.tr("在 GitHub Settings → Developer settings → Personal access tokens 生成 Fine-grained 或 Classic PAT。", "Create a Fine-grained or Classic PAT in GitHub Settings → Developer settings → Personal access tokens.")).
							Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
				})
			})

			s.consoleCard("ext-gh-form", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					sw("ext-gh-enable-sw", s.tr("启用 GitHub", "Enable GitHub"), st.ghEnabled, func(next bool) {
						st.ghEnabled = next
						st.ghError = ""
						s.invalidate()
					})
					ui.Column().Style(style.Grow(1), style.Gap(1)).Children(func() {
						ui.Text(s.tr("启用 GitHub 连接器", "Enable GitHub Connector")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("开启后 Agent Lite 可通过 github_connector 工具查询仓库、Issues、PR 与代码。", "Allows Agent Lite to query repos, issues, PRs, and code via github_connector.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
				})

				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					sw("ext-gh-ro-sw", s.tr("GitHub 只读模式", "GitHub Read-Only"), st.ghReadOnly, func(next bool) {
						st.ghReadOnly = next
						s.invalidate()
					})
					ui.Column().Style(style.Grow(1), style.Gap(1)).Children(func() {
						ui.Text(s.tr("只读安全模式（Read-Only）", "Read-Only Safety Mode")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("开启后禁止创建 Issue 等任何写入操作；关闭后写入仍需弹窗确认。", "Blocks write actions like CreateIssue; even when disabled, writes require confirmation.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
				})

				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

				patLbl := "Personal Access Token (PAT)"
				if m := maskAPIKey(cur.GitHub.Token); m != "" {
					patLbl += fmt.Sprintf(s.tr("（已保存：%s）", " (saved: %s)"), m)
				}
				s.renderExtFormField(patLbl, func() {
					s.renderExtSecretInput("ext-gh-token-in", "ext:gh:token", &st.ghToken, &st.ghShowToken,
						"ghp_… / github_pat_…", "GitHub Personal Access Token", func(string) { st.ghError = "" })
				})

				ui.Row().Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
					s.renderExtFormField(s.tr("默认 Owner / 组织（选填）", "Default Owner / Org (optional)"), func() {
						s.bindInput("ext:gh:owner", &st.ghDefaultOwner, nil).
							Placeholder("octocat").Key("ext-gh-owner-in").
							Label("GitHub Default Owner").Style(style.Width(style.Fill), s.consoleInputStyle())
					})
					s.renderExtFormField(s.tr("API Base URL（选填，企业版可改）", "API Base URL (optional)"), func() {
						s.bindInput("ext:gh:base", &st.ghBaseURL, nil).
							Placeholder(sysmgr.DefaultGitHubBaseURL).Key("ext-gh-base-in").
							Label("GitHub Base URL").Style(style.Width(style.Fill), s.consoleInputStyle())
					})
				})

				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					testLbl := s.tr("测试连接", "Test Connection")
					if st.ghTesting {
						testLbl = s.tr("测试中…", "Testing…")
					}
					s.consoleQuietBtn("ext-gh-test", testLbl, func() {
						if st.ghTesting {
							return
						}
						cfg := s.buildGitHubDraftConfig(st)
						if cfg.Token == "" {
							st.ghError = s.tr("请先填写 GitHub Personal Access Token", "Please enter a GitHub Personal Access Token first")
							st.ghNotice = ""
							s.invalidate()
							return
						}
						st.ghTesting = true
						st.ghError = ""
						st.ghNotice = ""
						s.invalidate()
						go func() {
							ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
							defer cancel()
							var user sysmgr.GitHubUser
							var err error
							if st.testGitHubFn != nil {
								user, err = st.testGitHubFn(ctx, cfg)
							} else {
								user, err = sysmgr.NewGitHubClient(cfg).TestConnection(ctx)
							}
							s.onMain(func() {
								st.ghTesting = false
								if err != nil {
									st.ghError = s.tr("连接失败：", "Connection failed: ") + err.Error()
									st.ghNotice = ""
								} else {
									st.ghAccount = user.Login
									label := "@" + user.Login
									if strings.TrimSpace(user.Name) != "" {
										label += " (" + user.Name + ")"
									}
									st.ghNotice = s.tr("连接成功：", "Connected as ") + label
									st.ghError = ""
								}
							})
						}()
					})

					s.consolePrimaryBtn("ext-gh-save", s.tr("保存", "Save"), func() {
						cfg := s.buildGitHubDraftConfig(st)
						if cfg.Enabled && cfg.Token == "" {
							st.ghError = s.tr("启用前请填写 Personal Access Token", "Personal Access Token is required when enabled")
							st.ghNotice = ""
							s.invalidate()
							return
						}
						if s.settings != nil {
							s.settings.update(func(x *Settings) {
								x.GitHub = cfg
							})
						}
						st.ghError = ""
						st.ghNotice = s.tr("已保存 GitHub 配置至 ~/.agent_lite/setting.json", "Saved GitHub config to ~/.agent_lite/setting.json")
						s.consoleToast(s.tr("已保存 GitHub 连接器配置", "GitHub connector saved"))
						s.invalidate()
					})

					if connected || strings.TrimSpace(cur.GitHub.Token) != "" {
						s.consoleGhostBtn("ext-gh-disconnect", s.tr("断开连接", "Disconnect"), func() {
							st.ghEnabled = false
							st.ghReadOnly = true
							st.ghAccount = ""
							s.setStr("ext:gh:token", &st.ghToken, "")
							s.setStr("ext:gh:owner", &st.ghDefaultOwner, "")
							s.setStr("ext:gh:base", &st.ghBaseURL, "")
							if s.settings != nil {
								s.settings.update(func(x *Settings) {
									x.GitHub = sysmgr.GitHubConnectorConfig{}
								})
							}
							st.ghError = ""
							st.ghNotice = s.tr("已断开并清除 GitHub 凭证", "Disconnected and cleared GitHub credentials")
							s.invalidate()
						})
					}
				})

				if st.ghNotice != "" {
					ui.Text(st.ghNotice).Key("ext-gh-notice").Style(style.FontSize(12), style.TextColor(theme.OkFg))
				}
				if st.ghError != "" {
					ui.Text(st.ghError).Key("ext-gh-error").Style(style.FontSize(12), style.TextColor(theme.ErrFg))
				}
			})
	})
}

func (s *Shell) buildEmailDraftConfig(st *extensionsUIState) sysmgr.EmailConnectorConfig {
	imapPort, _ := strconv.Atoi(strings.TrimSpace(s.strSig("ext:em:imapport", &st.emIMAPPort).Peek()))
	smtpPort, _ := strconv.Atoi(strings.TrimSpace(s.strSig("ext:em:smtpport", &st.emSMTPPort).Peek()))
	return sysmgr.ResolveEmailConfig(sysmgr.EmailConnectorConfig{
		Enabled:     st.emEnabled,
		Preset:      st.emPreset,
		Email:       strings.TrimSpace(s.strSig("ext:em:email", &st.emEmail).Peek()),
		Password:    strings.TrimSpace(s.strSig("ext:em:pass", &st.emPassword).Peek()),
		DisplayName: strings.TrimSpace(s.strSig("ext:em:name", &st.emDisplayName).Peek()),
		IMAPHost:    strings.TrimSpace(s.strSig("ext:em:imaphost", &st.emIMAPHost).Peek()),
		IMAPPort:    imapPort,
		SMTPHost:    strings.TrimSpace(s.strSig("ext:em:smtphost", &st.emSMTPHost).Peek()),
		SMTPPort:    smtpPort,
		ReadOnly:    st.emReadOnly,
	})
}

func (s *Shell) renderEmailConfigPage(cur Settings, st *extensionsUIState) {
	connected := isEmailConnected(cur.Email)
	badgeText, badgeBg, badgeFg := s.tr("未连接", "Not connected"), theme.SurfaceContainer, theme.Ink3
	if connected {
		badgeText, badgeBg, badgeFg = s.tr("已连接", "Connected"), theme.OkBg, theme.OkFg
	}

	s.connectorConfigInline("c-ext-conn-email", func() {
			s.consoleCard("ext-em-header", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					s.renderExtBrandTile("@", style.Hex("#2563EB"), style.Hex("#FFFFFF"))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Text(s.tr("邮箱连接器（IMAP / SMTP）", "Email Connector (IMAP / SMTP)")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
							s.consolePill(badgeText, badgeBg, badgeFg)
						})
						ui.Text(s.tr("建议使用邮箱服务商提供的「应用专用密码」或「IMAP/SMTP 授权码」，支持自动填充主机与 TLS 端口。", "Use an App Password or IMAP/SMTP authorization code from your mail provider. Selecting a preset auto-fills hosts & TLS ports.")).
							Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
				})
			})

			s.consoleCard("ext-em-form", func() {
				// DS-Bot-style provider preset pills
				ui.Column().Style(style.Gap(6)).Children(func() {
					ui.Text(s.tr("邮箱服务商预设", "Mail Provider Preset")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
					ui.Row().Key("ext-em-presets").Style(style.Gap(6), style.Wrap(true)).Children(func() {
						for _, p := range sysmgr.EmailPresets() {
							p := p
							active := strings.EqualFold(st.emPreset, p.ID)
							bg, fg, fw := theme.SurfaceContainer, theme.Ink2, style.Weight(500)
							if active {
								bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
							}
							lbl := s.tr(p.NameZH, p.Name)
							ui.Row().Key("ext-em-preset-"+p.ID).Style(
								style.Height(28), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
								style.Background(bg), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(lbl).Children(func() {
								ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
							}).OnClick(func() {
								s.applyEmailPresetToDraft(st, p.ID)
							})
						}
					})
				})

				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					sw("ext-em-enable-sw", s.tr("启用邮箱", "Enable Email"), st.emEnabled, func(next bool) {
						st.emEnabled = next
						st.emError = ""
						s.invalidate()
					})
					ui.Column().Style(style.Grow(1), style.Gap(1)).Children(func() {
						ui.Text(s.tr("启用邮箱连接器", "Enable Email Connector")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("开启后 Agent Lite 可通过 email_connector 读取收件箱、检索和发送邮件。", "Allows Agent Lite to list inbox, search, read, and send email via email_connector.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
				})

				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					sw("ext-em-ro-sw", s.tr("邮箱只读模式", "Email Read-Only"), st.emReadOnly, func(next bool) {
						st.emReadOnly = next
						s.invalidate()
					})
					ui.Column().Style(style.Grow(1), style.Gap(1)).Children(func() {
						ui.Text(s.tr("只读安全模式（Read-Only）", "Read-Only Safety Mode")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("开启后仅允许读信和检索，严格阻止发送邮件；关闭后发信仍需弹窗确认。", "Allows reading & searching only and blocks SendMail; even when off, sending requires confirmation.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
				})

				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

				ui.Row().Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
					s.renderExtFormField(s.tr("邮箱地址", "Email Address"), func() {
						s.bindInput("ext:em:email", &st.emEmail, func(v string) {
							st.emError = ""
							if p, ok := sysmgr.DetectEmailPreset(v); ok && st.emPreset != "custom" && p.ID != st.emPreset {
								s.applyEmailPresetToDraft(st, p.ID)
							}
						}).Placeholder("you@example.com").Key("ext-em-email-in").
							Label(s.tr("邮箱地址", "Email Address")).Style(style.Width(style.Fill), s.consoleInputStyle())
					})
					s.renderExtFormField(s.tr("发件人显示名（选填）", "Display Name (optional)"), func() {
						s.bindInput("ext:em:name", &st.emDisplayName, nil).
							Placeholder(s.tr("例如：张三", "e.g. Alex")).Key("ext-em-name-in").
							Label(s.tr("发件人显示名", "Display Name")).Style(style.Width(style.Fill), s.consoleInputStyle())
					})
				})

				passLbl := s.tr("应用专用密码 / 授权码", "App Password / Authorization Code")
				if m := maskAPIKey(cur.Email.Password); m != "" {
					passLbl += fmt.Sprintf(s.tr("（已保存：%s）", " (saved: %s)"), m)
				}
				s.renderExtFormField(passLbl, func() {
					s.renderExtSecretInput("ext-em-pass-in", "ext:em:pass", &st.emPassword, &st.emShowPass,
						"••••••••••••", s.tr("邮箱密码或授权码", "Email App Password"), func(string) { st.emError = "" })
				})

				ui.Row().Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
					s.renderExtFormField(s.tr("IMAP 服务器", "IMAP Host"), func() {
						s.bindInput("ext:em:imaphost", &st.emIMAPHost, nil).
							Placeholder("imap.gmail.com").Key("ext-em-imaphost-in").
							Label("IMAP Host").Style(style.Width(style.Fill), s.consoleInputStyle())
					})
					ui.Column().Style(style.Width(110), style.Gap(5), style.NoShrink(true)).Children(func() {
						ui.Text(s.tr("IMAP 端口", "IMAP Port")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
						s.bindInput("ext:em:imapport", &st.emIMAPPort, nil).
							Placeholder("993").Key("ext-em-imapport-in").
							Label("IMAP Port").Style(style.Width(style.Fill), s.consoleInputStyle())
					})
					s.renderExtFormField(s.tr("SMTP 服务器", "SMTP Host"), func() {
						s.bindInput("ext:em:smtphost", &st.emSMTPHost, nil).
							Placeholder("smtp.gmail.com").Key("ext-em-smtphost-in").
							Label("SMTP Host").Style(style.Width(style.Fill), s.consoleInputStyle())
					})
					ui.Column().Style(style.Width(110), style.Gap(5), style.NoShrink(true)).Children(func() {
						ui.Text(s.tr("SMTP 端口", "SMTP Port")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
						s.bindInput("ext:em:smtpport", &st.emSMTPPort, nil).
							Placeholder("465").Key("ext-em-smtpport-in").
							Label("SMTP Port").Style(style.Width(style.Fill), s.consoleInputStyle())
					})
				})

				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					testLbl := s.tr("测试连接", "Test Connection")
					if st.emTesting {
						testLbl = s.tr("测试中…", "Testing…")
					}
					s.consoleQuietBtn("ext-em-test", testLbl, func() {
						if st.emTesting {
							return
						}
						cfg := s.buildEmailDraftConfig(st)
						if cfg.Email == "" || cfg.Password == "" {
							st.emError = s.tr("请先填写邮箱地址与授权码/密码", "Please enter email address and password first")
							st.emNotice = ""
							s.invalidate()
							return
						}
						st.emTesting = true
						st.emError = ""
						st.emNotice = ""
						s.invalidate()
						go func() {
							ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
							defer cancel()
							var res sysmgr.EmailTestResult
							var err error
							if st.testEmailFn != nil {
								res, err = st.testEmailFn(ctx, cfg)
							} else {
								res, err = sysmgr.NewEmailClient(cfg).TestConnection(ctx)
							}
							s.onMain(func() {
								st.emTesting = false
								if err != nil {
									st.emError = s.tr("连接失败：", "Connection failed: ") + err.Error()
									st.emNotice = ""
								} else {
									st.emNotice = s.tr("连接成功：", "Connected: ") + res.Detail
									st.emError = ""
								}
							})
						}()
					})

					s.consolePrimaryBtn("ext-em-save", s.tr("保存", "Save"), func() {
						cfg := s.buildEmailDraftConfig(st)
						if cfg.Enabled && (cfg.Email == "" || cfg.Password == "" || cfg.IMAPHost == "" || cfg.SMTPHost == "") {
							st.emError = s.tr("启用前请填写完整邮箱地址、授权码与 IMAP/SMTP 主机", "Email, password, IMAP host, and SMTP host are required when enabled")
							st.emNotice = ""
							s.invalidate()
							return
						}
						if s.settings != nil {
							s.settings.update(func(x *Settings) {
								x.Email = cfg
							})
						}
						st.emError = ""
						st.emNotice = s.tr("已保存邮箱配置至 ~/.agent_lite/setting.json", "Saved Email config to ~/.agent_lite/setting.json")
						s.consoleToast(s.tr("已保存邮箱连接器配置", "Email connector saved"))
						s.invalidate()
					})

					if connected || strings.TrimSpace(cur.Email.Email) != "" {
						s.consoleGhostBtn("ext-em-disconnect", s.tr("断开连接", "Disconnect"), func() {
							st.emEnabled = false
							st.emReadOnly = true
							s.setStr("ext:em:email", &st.emEmail, "")
							s.setStr("ext:em:pass", &st.emPassword, "")
							s.setStr("ext:em:name", &st.emDisplayName, "")
							if s.settings != nil {
								s.settings.update(func(x *Settings) {
									x.Email = sysmgr.EmailConnectorConfig{}
								})
							}
							st.emError = ""
							st.emNotice = s.tr("已断开并清除邮箱凭证", "Disconnected and cleared Email credentials")
							s.invalidate()
						})
					}
				})

				if st.emNotice != "" {
					ui.Text(st.emNotice).Key("ext-em-notice").Style(style.FontSize(12), style.TextColor(theme.OkFg))
				}
				if st.emError != "" {
					ui.Text(st.emError).Key("ext-em-error").Style(style.FontSize(12), style.TextColor(theme.ErrFg))
				}
			})
	})
}

// ==================== PLUGINS / AGENT / APPS / MODULES TABS ====================

type standardAgentPlugin struct {
	ID      string
	Name    string
	Version string
	Path    string
}

func (s *Shell) scanStandardAgentPlugins() []standardAgentPlugin {
	if s.mem == nil || strings.TrimSpace(s.mem.Root()) == "" {
		return nil
	}
	dir := filepath.Join(s.mem.Root(), "agent_plugins")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []standardAgentPlugin
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		out = append(out, standardAgentPlugin{
			ID:      e.Name(),
			Name:    e.Name(),
			Version: "1.0",
			Path:    p,
		})
	}
	return out
}

func (s *Shell) consoleExtensionsPluginsTab(bundles []standardAgentPlugin) {
	pluginDir := ""
	if s.mem != nil {
		pluginDir = filepath.Join(s.mem.Root(), "agent_plugins")
	}
	s.consolePage("c-ext-plugins", "Plugins",
		s.tr("兼容通用 Agent Plugins 标准包（打包 Skills、Hooks、Commands 与 MCP）。", "Standard Agent Plugin bundles packaging skills, hooks, commands, and MCP."),
		nil,
		func() {
			s.consoleCard("ext-plg-list", func() {
				if len(bundles) == 0 {
					ui.Text(s.tr("暂未安装标准 Agent Plugin", "No Agent Plugins installed yet")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("将遵循 Agent Plugins 标准的插件包放入以下目录即可自动加载：", "Drop standard Agent Plugin packages into this directory to load:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
					if pluginDir != "" {
						ui.Text(pluginDir).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3))
					}
					return
				}
				s.consoleList("ext-plg-rows", len(bundles), func(i int) {
					b := bundles[i]
					s.consoleRow("ext-plg-"+b.ID, nil, func() {
						ui.Icon(lucide.Puzzle()).Style(style.FontSize(15), style.TextColor(curLook().Accent.Primary))
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(b.Name).Style(style.FontSize(curLook().Type.Body), style.FontWeight(600), style.TextColor(theme.Ink))
							ui.Text(b.Path).Style(style.Font(mono), style.FontSize(curLook().Type.Caption), style.TextColor(theme.Ink3), style.SingleLine(true))
						})
						s.consolePill("v"+b.Version, curLook().TonalBg, curLook().TonalFg)
					})
				})
			})
		},
	)
}

func (s *Shell) subagentProfiles() []agent.SubagentProfileInfo {
	if sp, ok := s.backend.(agent.SubagentProvider); ok && sp != nil {
		if list := sp.SubagentProfiles(); len(list) > 0 {
			return list
		}
	}
	// Headless / test fallback mirroring pi-go v1.9.1 built-in ext/subagent profiles.
	return []agent.SubagentProfileInfo{
		{Name: "scout", Aliases: []string{"explore", "explorer"}, Description: "快速只读代码库侦察，输出结构化上下文摘要", Source: "builtin", DefaultContext: "fresh", Tools: []string{"read", "grep", "find", "ls"}, ReadOnly: true},
		{Name: "reviewer", Aliases: []string{"review"}, Description: "基于证据的只读 diff / 代码 / 方案评审（P0/P1/P2）", Source: "builtin", DefaultContext: "fresh", Tools: []string{"read", "grep", "find", "ls"}, ReadOnly: true},
		{Name: "oracle", Aliases: []string{"advisor"}, Description: "高上下文架构与决策一致性顾问（默认 fork 共享父前缀 KV-Cache）", Source: "builtin", DefaultContext: "fork", Tools: []string{"read", "grep", "find", "ls"}, ReadOnly: true},
		{Name: "planner", Aliases: []string{"plan", "architect"}, Description: "只读架构设计与分步实施规划专家", Source: "builtin", DefaultContext: "fresh", Tools: []string{"read", "grep", "find", "ls"}, ReadOnly: true},
		{Name: "worker", Aliases: []string{"coder", "developer"}, Description: "专注代码实现与自测验证的执行专家", Source: "builtin", DefaultContext: "fresh", Tools: []string{"read", "bash", "edit", "write"}, ReadOnly: false},
		{Name: "delegate", Description: "轻量通用委派子代理，继承默认编码工具", Source: "builtin", DefaultContext: "fresh", Tools: []string{"read", "bash", "edit", "write"}, ReadOnly: false},
	}
}

func (s *Shell) consoleExtensionsAgentTab() {
	accent := s.consoleAccent()
	agents := []struct {
		id, name, badge, desc string
	}{
		{"main", s.tr("个人助理（Main Agent）", "Personal Assistant"), s.tr("默认", "Default"), s.tr("负责主聊天与普通对话，处理日常待办、日程、检索、卡片交付与后台派发。", "Handles Main Chat & regular threads, daily tools, cards, and background workers.")},
		{"workbench", s.tr("工作台执行专家（Workspace Agent）", "Workspace Engineer"), s.tr("工作台", "Workspace"), s.tr("面向代码仓库与深度项目任务，支持终端、代码变更审查与独立父子线程协作。", "Handles deep repo/workspace tasks with terminal, diff review, and parent-child threads.")},
		{"bg-worker", s.tr("后台专员（bgworker）", "Background Worker"), s.tr("后台任务卡片", "BG Cards"), s.tr("通过 bg_task_dispatch 在隔离上下文执行长耗时异步任务，完成后生成后台任务卡片并自动汇报。", "Runs non-blocking Personal Agent tasks via bg_task_dispatch and delivers Background Task cards.")},
		{"ideas-scanner", s.tr("主动洞察分析员（Ideas Analyzer）", "Ideas Analyzer"), s.tr("只读", "Read-only"), s.tr("周期性只读扫描工作区，仅在发现高价值遗漏时沉淀建议到「点子」。", "Periodic read-only workspace scanner that emits high-signal ideas only.")},
	}
	subProfiles := s.subagentProfiles()
	activeSubRuns := 0
	if sp, ok := s.backend.(agent.SubagentProvider); ok && sp != nil {
		activeSubRuns = sp.ActiveSubagentRuns()
	}
	s.consolePage("c-ext-agent", "Agent",
		s.tr("查看内置角色、后台专员（bgworker）与内置多专家子代理（subagent built-in）。", "Inspect core roles, bgworker background tasks, and built-in multi-specialist subagents."),
		nil,
		func() {
			lk := curLook()
			s.consoleCard("ext-agent-list", func() {
				s.consoleSectionHeader(s.tr("核心角色与后台任务（bgworker）", "Core Roles & Background Worker"), len(agents), nil)
				s.consoleList("ext-ag-rows", len(agents), func(i int) {
					ag := agents[i]
					s.consoleRow("ext-ag-"+ag.id, nil, func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
								ui.Icon(lucide.Bot()).Style(style.FontSize(14), style.TextColor(lk.Accent.Primary))
								ui.Text(ag.name).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink))
								s.consolePill(ag.badge, lk.TonalBg, lk.TonalFg)
							})
							ui.Text(ag.desc).Style(style.FontSize(lk.Type.Meta), style.LineHeight(1.5), style.TextColor(theme.Ink2))
						})
					})
				})
			})

			s.consoleCard("ext-subagent-list", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("内置多专家子代理 · subagent Built-in (%d)", "Built-in Specialist Subagents (%d)"), len(subProfiles))).Style(style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink))
					s.consolePill("pi-go 1.9.1", theme.OkBg, theme.OkFg)
					if activeSubRuns > 0 {
						s.consolePill(fmt.Sprintf(s.tr("运行中 %d", "%d running"), activeSubRuns), lk.TonalBg, lk.TonalFg)
					}
				})
				ui.Text(s.tr(
					"多专家调研/编码/评审直接走内置 subagent 工具：context=\"fresh\" 启动全新隔离上下文，context=\"fork\" 临时镜像父对话前缀实现首轮 KV-Cache 复用（与 pi-go 对话树 Fork 新建永久分支会话不同，也不占用后台任务卡片 bgworker）。",
					"Multi-specialist recon/coding/review uses built-in subagent: context=\"fresh\" starts a clean child, while context=\"fork\" ephemerally shares the parent KV-Cache prefix (distinct from pi-go permanent session-tree Fork and bgworker cards).",
				)).Style(style.FontSize(lk.Type.Meta), style.LineHeight(1.5), style.TextColor(theme.Ink3))

				s.consoleList("ext-sub-rows", len(subProfiles), func(i int) {
					sp := subProfiles[i]
					ctxLabel := "context: fresh"
					ctxBg, ctxFg := lk.TonalBg, theme.Ink2
					if strings.EqualFold(sp.DefaultContext, "fork") {
						ctxLabel = "context: fork (KV-Cache)"
						ctxBg, ctxFg = lk.Accent.Container, lk.Accent.OnContainer
					}
					s.consoleRow("ext-sub-"+sp.Name, nil, func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
								ui.Icon(lucide.Cpu()).Style(style.FontSize(14), style.TextColor(lk.Accent.Primary))
								ui.Text(sp.Name).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink))
								s.consolePill(ctxLabel, ctxBg, ctxFg)
								if sp.ReadOnly {
									s.consolePill(s.tr("只读", "Read-only"), theme.OkBg, theme.OkFg)
								} else {
									s.consolePill(s.tr("可读写", "Read/Write"), lk.TonalBg, theme.Ink2)
								}
								if sp.Source != "" && sp.Source != "builtin" {
									s.consolePill(sp.Source, lk.TonalBg, theme.Ink3)
								}
							})
							if strings.TrimSpace(sp.Description) != "" {
								ui.Text(sp.Description).Style(style.FontSize(lk.Type.Meta), style.LineHeight(1.5), style.TextColor(theme.Ink2))
							}
						})
					})
				})
			})
			_ = accent
		},
	)
}

func (s *Shell) consoleExtensionsAppsTab() {
	accent := s.consoleAccent()
	s.consolePage("c-ext-apps", "App",
		s.tr("Agent Lite 自带小工具与由对话定制生成的专属 App（可随时打开或卸载自定义 App）。", "Built-in Agent Lite mini-apps and custom apps created in conversation."),
		nil,
		func() {
			if s.plugins == nil {
				return
			}
			var builtins, customs []struct{ id, name, desc, view string }
			for _, p := range s.plugins.All() {
				name, desc := s.appDisplay(p)
				item := struct{ id, name, desc, view string }{p.Manifest.ID, name, desc, p.Manifest.PrimaryView}
				if p.Builtin {
					builtins = append(builtins, item)
				} else {
					customs = append(customs, item)
				}
			}
			s.consoleCard("ext-apps-custom", func() {
				ui.Text(fmt.Sprintf(s.tr("自定义 App（%d）", "Custom Apps (%d)"), len(customs))).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
				if len(customs) == 0 {
					ui.Text(s.tr("暂无自定义 App，你可以在对话里让助理为你定制专属小工具。", "No custom apps yet. Ask the assistant to build one for you.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				}
				if len(customs) > 0 {
					s.consoleList("ext-capp-rows", len(customs), func(i int) {
						a := customs[i]
						s.consoleRow("ext-capp-"+a.id, nil, func() {
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								ui.Text(a.name).Style(style.FontSize(curLook().Type.Body), style.FontWeight(600), style.TextColor(theme.Ink))
								if a.desc != "" {
									ui.Text(oneLine(a.desc, 100)).Style(style.FontSize(curLook().Type.Meta), style.TextColor(theme.Ink3))
								}
							})
							s.consoleTintedBtn("ext-capp-open-"+a.id, s.tr("打开", "Open"), func() {
								s.openAppManual(a.id, "user")
							})
						})
					})
				}
			})
			s.consoleCard("ext-apps-builtin", func() {
				s.consoleSectionHeader(s.tr("自带小工具", "Built-in Mini-Apps"), len(builtins), nil)
				s.consoleList("ext-bapp-rows", len(builtins), func(i int) {
					a := builtins[i]
					s.consoleRow("ext-bapp-"+a.id, nil, func() {
						ui.Icon(s.appIcon(a.view)).Style(style.FontSize(15), style.TextColor(curLook().Accent.Primary), style.NoShrink(true))
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(a.name).Style(style.FontSize(curLook().Type.Body), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
							if a.desc != "" {
								ui.Text(oneLine(a.desc, 90)).Style(style.FontSize(curLook().Type.Meta), style.TextColor(theme.Ink3), style.SingleLine(true))
							}
						})
						s.consoleTintedBtn("ext-bapp-open-"+a.id, s.tr("打开", "Open"), func() {
							if sid, ok := s.builtinFragmentToSurface(a.view); ok {
								_ = s.DockSurfaceToBoard(sid)
							} else {
								s.openAppManual(a.id, "user")
							}
						})
					})
				})
				_ = accent
			})
		},
	)
}

