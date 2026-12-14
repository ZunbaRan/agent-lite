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
//   - IM         : DS-Bot-style IM Platforms (Telegram + Feishu/Lark + coming soon)
//   - App        : Built-in & custom Agent Lite mini-apps
//   - Modules    : Hidden developer Harness modules (projects layout + dedicated pages)

type extensionsUIState struct {
	tab            string // "plugins" | "skills" | "connectors" | "hooks" | "agent" | "im" | "apps" | "modules"
	showModulesNav bool   // hidden developer unlock inside Extensions

	// Focused secondary pages inside IM & Connectors
	imPage   string // "" | "telegram" | "feishu"
	connPage string // "" | "github" | "email"

	// Telegram draft state
	tgEnabled      bool
	tgToken        string
	tgShowToken    bool
	tgAllowedChats string
	tgPollInterval string
	tgBaseURL      string
	tgTesting      bool
	tgBotName      string
	tgNotice       string
	tgError        string

	// Feishu / Lark draft state
	fsEnabled       bool
	fsDomain        string // "feishu" | "lark"
	fsAppID         string
	fsAppSecret     string
	fsShowSecret    bool
	fsDefaultChatID string
	fsVerifyToken   string
	fsEncryptKey    string
	fsWebhookURL    string
	fsListenAddr    string
	fsAPIBase       string
	fsTesting       bool
	fsNotice        string
	fsError         string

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
	testTelegramFn func(ctx context.Context, cfg imbridge.TelegramConfig) (imbridge.TelegramBotInfo, error)
	testFeishuFn   func(ctx context.Context, cfg imbridge.FeishuConfig) (imbridge.FeishuTestResult, error)
	testGitHubFn   func(ctx context.Context, cfg sysmgr.GitHubConnectorConfig) (sysmgr.GitHubUser, error)
	testEmailFn    func(ctx context.Context, cfg sysmgr.EmailConnectorConfig) (sysmgr.EmailTestResult, error)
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
		tab:        "plugins",
		fsDomain:   "feishu",
		ghReadOnly: true,
		emPreset:   "gmail",
		emReadOnly: true,
	}
	extUIs[s] = st
	return st
}

func (s *Shell) openExtensionsTab(tab string) {
	st := extUI(s)
	if tab != "" {
		st.tab = tab
	}
	s.consoleSwitchView(cViewExtensions)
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

func (s *Shell) consoleExtensionsView() {
	st := extUI(s)
	if st.tab == "" {
		st.tab = "plugins"
	}

	curSettings := Settings{}
	if s.settings != nil {
		curSettings = s.settings.get()
	}

	// Counts for Qoder-style right-aligned numbers in the left sidebar
	skillCount := 0
	if s.skStore != nil {
		if list, err := s.skStore.List(); err == nil {
			skillCount = len(list)
		}
	}
	connCount := 0
	if isGitHubConnected(curSettings.GitHub) {
		connCount++
	}
	if isEmailConnected(curSettings.Email) {
		connCount++
	}
	if s.mcpStore != nil {
		if list, err := s.mcpStore.List(); err == nil {
			connCount += len(list)
		}
	}
	imCount := 0
	if isTelegramConnected(curSettings.Telegram) {
		imCount++
	}
	if isFeishuConnected(curSettings.Feishu) {
		imCount++
	}
	hookCount := 0
	if cfg, err := s.loadHooksConfig(); err == nil {
		hookCount = len(cfg.Hooks)
	}
	appCount := 0
	if s.plugins != nil {
		appCount = len(s.plugins.All())
	}
	pluginBundles := s.scanStandardAgentPlugins()
	modReg := s.moduleRegistry()
	mods := modReg.All()
	devMode := curSettings.DeveloperMode
	showModules := devMode || st.showModulesNav || len(mods) > 0

	lk := curLook()
	ui.Row().Key("c-ext-split").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(lk.Canvas)).Children(func() {
		// Left sidebar (Qoder Extensions style)
		ui.Column().Key("c-ext-nav").Style(
			style.Width(216), style.Height(style.Fill), style.Padding(20, 12, 16, 12), style.Gap(4),
			style.Background(theme.Surface), style.NoShrink(true),
		).Children(func() {
			ui.Text(s.tr("扩展", "Extensions")).Style(
				style.Font(theme.Display), style.FontSize(18), style.FontWeight(600),
				style.TextColor(theme.Ink), style.Padding(0, 10, 10, 10),
			)

			navRow := func(id, lbl string, ico *ui.SVG, count string) {
				active := st.tab == id
				bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
				if active {
					bg, fg, fw = lk.SelBg, lk.SelFg, style.Weight(600)
				}
				hoverBg := lk.RowHover
				if active {
					hoverBg = bg
				}
				rowSt := style.Of(
					style.Height(36), style.Padding(0, 11), style.Radius(999), style.Gap(9), style.Align(style.Center),
					style.Background(bg), style.Hover(style.Background(hoverBg)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				)
				if active && lk.E < 0.5 {
					rowSt = style.Of(rowSt, style.Shadow(style.BoxShadow{X: 0, Y: 1, Blur: 3, Color: theme.Ink.Alpha(0.08)}))
				}
				ui.Row().Key("exttab-"+id).Style(rowSt).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Icon(ico).Style(style.FontSize(14.5), style.TextColor(fg), style.NoShrink(true))
					ui.Text(lbl).Style(style.FontSize(lk.Type.Body), style.FontWeight(fw), style.TextColor(fg), style.Grow(1), style.SingleLine(true))
					if count != "" {
						ui.Text(count).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.NoShrink(true))
					}
				}).OnClick(func() {
					st.tab = id
					if id == "im" {
						st.imPage = ""
					}
					if id == "connectors" {
						st.connPage = ""
					}
					s.invalidate()
				})
			}

			subProfiles := s.subagentProfiles()
			navRow("plugins", "Plugins", lucide.Puzzle(), fmt.Sprint(len(pluginBundles)))
			navRow("skills", "Skills", lucide.Sparkles(), fmt.Sprint(skillCount))
			navRow("connectors", "Connectors", lucide.Plug(), fmt.Sprint(connCount))
			navRow("im", "IM", lucide.MessageCircle(), fmt.Sprint(imCount))
			navRow("agent", "Agent", lucide.Bot(), fmt.Sprint(4+len(subProfiles)))
			navRow("hooks", "Hooks", lucide.Zap(), fmt.Sprint(hookCount))
			navRow("apps", "App", lucide.LayoutGrid(), fmt.Sprint(appCount))

			if showModules {
				ui.Box().Style(style.Height(1), style.Margin(6, 10), style.Background(theme.Line))
				navRow("modules", s.tr("Modules", "Modules"), lucide.Blocks(), fmt.Sprint(len(mods)))
			}

			ui.Spacer()
			// Subtle hidden developer unlock for Agent Lite Module Harness
			if !showModules {
				ui.Box().Key("ext-unlock-mod").Style(
					style.Padding(5, 10), style.Radius(8), style.Cursor(style.CursorPointer),
					style.Hover(style.Background(theme.SurfaceHigh)),
				).Role(ui.RoleButton).Label(s.tr("开发者模块接口", "Developer Modules")).Children(func() {
					ui.Text(s.tr("Agent Lite Module ···", "Agent Lite Module ···")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				}).OnClick(func() {
					st.showModulesNav = true
					st.tab = "modules"
					s.invalidate()
				})
			}
		})

		// Right content pane
		ui.Box().Key("c-ext-body").Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(lk.Canvas)).Children(func() {
			switch st.tab {
			case "skills":
				s.consoleSkillsView()
			case "hooks":
				s.consoleHooksView()
			case "connectors":
				s.consoleExtensionsConnectorsTab(curSettings, st)
			case "im":
				s.consoleExtensionsIMTab(curSettings, st)
			case "agent":
				s.consoleExtensionsAgentTab()
			case "apps":
				s.consoleExtensionsAppsTab()
			case "modules":
				s.consoleExtensionsModulesTab()
			default:
				s.consoleExtensionsPluginsTab(pluginBundles)
			}
		})
	})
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

func (s *Shell) renderExtPlatformCard(key, monoText string, tileBg, tileFg style.Color, title, subtitle string, connected bool, comingSoon bool, onClick func()) {
	lk := curLook()
	statusLabel := s.tr("连接", "Connect")
	pillBg, pillFg := lk.TonalBg, lk.TonalFg
	if comingSoon {
		statusLabel = s.tr("即将支持", "Soon")
		pillBg, pillFg = style.Transparent, theme.Ink3
	} else if connected {
		statusLabel = s.tr("已连接", "Connected")
		pillBg, pillFg = theme.OkBg, theme.OkFg
	}

	// Flat adaptive item inside parent card (no nested gray filled box).
	card := ui.Row().Key(key).Style(
		style.Grow(1), style.Basis(0), style.MinWidth(0), style.Padding(10, 8), style.Radius(lk.RInner), style.Gap(12), style.Align(style.Center),
		style.Background(style.Transparent),
	)
	if !comingSoon && onClick != nil {
		card = card.Style(
			style.Cursor(style.CursorPointer),
			style.Hover(style.Background(lk.RowHover)),
		).Role(ui.RoleButton).Label(title).OnClick(onClick)
	}
	card.Children(func() {
		s.renderExtBrandTile(monoText, tileBg, tileFg)
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
			ui.Text(title).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(func() style.Color {
				if comingSoon {
					return theme.Ink2
				}
				return theme.Ink
			}()), style.SingleLine(true))
			if subtitle != "" {
				ui.Text(subtitle).Style(style.FontSize(lk.Type.Meta), style.LineHeight(1.4), style.TextColor(theme.Ink3), style.SingleLine(true))
			}
		})
		ui.Row().Style(
			style.Height(28), style.Padding(0, 12), style.Radius(999), style.Gap(4), style.Align(style.Center),
			style.Background(pillBg), style.NoShrink(true),
		).Children(func() {
			if connected && !comingSoon {
				ui.Icon(lucide.Check()).Style(style.FontSize(11.5), style.TextColor(pillFg))
			}
			ui.Text(statusLabel).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(pillFg), style.SingleLine(true))
		})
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

// ==================== IM TAB (DS-BOT STYLE: TELEGRAM + FEISHU/LARK) ====================

func (s *Shell) openTelegramConfigPage(cur Settings, st *extensionsUIState) {
	st.imPage = "telegram"
	st.tgEnabled = cur.Telegram.Enabled
	st.tgShowToken = false
	st.tgNotice = ""
	st.tgError = ""
	st.tgTesting = false
	s.setStr("ext:tg:token", &st.tgToken, cur.Telegram.BotToken)
	s.setStr("ext:tg:chats", &st.tgAllowedChats, strings.Join(cur.Telegram.AllowedChatIDs, ", "))
	pollStr := ""
	if cur.Telegram.PollIntervalSec > 0 {
		pollStr = strconv.Itoa(cur.Telegram.PollIntervalSec)
	}
	s.setStr("ext:tg:poll", &st.tgPollInterval, pollStr)
	s.setStr("ext:tg:base", &st.tgBaseURL, cur.Telegram.BaseURL)
	s.invalidate()
}

func (s *Shell) openFeishuConfigPage(cur Settings, st *extensionsUIState) {
	st.imPage = "feishu"
	st.fsEnabled = cur.Feishu.Enabled
	st.fsDomain = strings.ToLower(strings.TrimSpace(cur.Feishu.Domain))
	if st.fsDomain != "lark" {
		st.fsDomain = "feishu"
	}
	st.fsShowSecret = false
	st.fsNotice = ""
	st.fsError = ""
	st.fsTesting = false
	s.setStr("ext:fs:appid", &st.fsAppID, cur.Feishu.AppID)
	s.setStr("ext:fs:secret", &st.fsAppSecret, cur.Feishu.AppSecret)
	s.setStr("ext:fs:chatid", &st.fsDefaultChatID, cur.Feishu.DefaultChatID)
	s.setStr("ext:fs:vtok", &st.fsVerifyToken, cur.Feishu.VerificationToken)
	s.setStr("ext:fs:ekey", &st.fsEncryptKey, cur.Feishu.EncryptKey)
	s.setStr("ext:fs:webhook", &st.fsWebhookURL, cur.Feishu.WebhookURL)
	s.setStr("ext:fs:listen", &st.fsListenAddr, cur.Feishu.ListenAddr)
	s.setStr("ext:fs:apibase", &st.fsAPIBase, cur.Feishu.APIBase)
	s.invalidate()
}

func (s *Shell) consoleExtensionsIMTab(cur Settings, st *extensionsUIState) {
	switch st.imPage {
	case "telegram":
		s.renderTelegramConfigPage(cur, st)
		return
	case "feishu":
		s.renderFeishuConfigPage(cur, st)
		return
	}

	tgConn := isTelegramConnected(cur.Telegram)
	fsConn := isFeishuConnected(cur.Feishu)

	s.consolePage("c-ext-im", "IM",
		s.tr("将 Agent Lite 接入即时通讯平台，随时在手机或群聊里与助理协同。", "Connect Agent Lite to messaging platforms to collaborate from mobile or team chats."),
		nil,
		func() {
			// Connected platforms section (DS-Bot style)
			if tgConn || fsConn {
				s.consoleCard("ext-im-connected", func() {
					ui.Text(s.tr("已连接平台", "Connected Platforms")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					if tgConn {
						sub := s.tr("Bot API 已启用", "Bot API enabled")
						if st.tgBotName != "" {
							sub = "@" + strings.TrimPrefix(st.tgBotName, "@") + " · " + sub
						} else if m := maskAPIKey(cur.Telegram.BotToken); m != "" {
							sub = m + " · " + sub
						}
						s.renderExtPlatformCard("ext-im-active-tg", "TG", style.Hex("#229ED9"), style.Hex("#FFFFFF"),
							"Telegram", sub, true, false, func() { s.openTelegramConfigPage(cur, st) })
					}
					if fsConn {
						dom := "飞书"
						if strings.EqualFold(cur.Feishu.Domain, "lark") {
							dom = "Lark"
						}
						sub := dom
						if strings.TrimSpace(cur.Feishu.AppID) != "" {
							sub += " · App " + strings.TrimSpace(cur.Feishu.AppID)
						} else if strings.TrimSpace(cur.Feishu.WebhookURL) != "" {
							sub += " · Webhook"
						}
						s.renderExtPlatformCard("ext-im-active-fs", "飞", style.Hex("#3370FF"), style.Hex("#FFFFFF"),
							s.tr("飞书 / Lark", "Feishu / Lark"), sub, true, false, func() { s.openFeishuConfigPage(cur, st) })
					}
				})
			}

			// Choose Platform 2-column grid (DS-Bot style)
			s.consoleCard("ext-im-platforms", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(s.tr("选择平台", "Choose a Platform")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
					s.consolePill(s.tr("支持 Telegram 与飞书 / Lark", "Telegram & Feishu / Lark ready"), theme.OkBg, theme.OkFg)
				})
				ui.Text(s.tr("点击平台卡片填入凭证并测试连接，配置自动保存至 ~/.agent_lite/setting.json。", "Pick a platform to configure credentials and run a live connection test. Saved to ~/.agent_lite/setting.json.")).
					Style(style.FontSize(12), style.TextColor(theme.Ink2))

				// Primary Row: Telegram + Feishu/Lark
				ui.Row().Key("ext-im-row-primary").Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
					s.renderExtPlatformCard("ext-im-card-telegram", "TG", style.Hex("#229ED9"), style.Hex("#FFFFFF"),
						"Telegram",
						s.tr("Bot API 长轮询收发消息，@BotFather 1 分钟接入", "Bot API long polling & sendMessage via @BotFather"),
						tgConn, false, func() {
							s.openTelegramConfigPage(cur, st)
						})
					s.renderExtPlatformCard("ext-im-card-feishu", "飞", style.Hex("#3370FF"), style.Hex("#FFFFFF"),
						s.tr("飞书 / Lark", "Feishu / Lark"),
						s.tr("支持自建应用 App ID/Secret 双向消息与自定义 Webhook", "App ID/Secret OpenAPI messaging & Custom Bot Webhook"),
						fsConn, false, func() {
							s.openFeishuConfigPage(cur, st)
						})
				})

				// Subtle Coming Soon rows (matching DS-Bot platform gallery)
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.Margin(4, 0))
				ui.Text(s.tr("更多平台（规划中）", "More Platforms (Planned)")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink3))

				ui.Row().Key("ext-im-row-soon-1").Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
					s.renderExtPlatformCard("ext-im-soon-wecom", "企", style.Hex("#2B7DE9"), style.Hex("#FFFFFF"),
						s.tr("企业微信", "WeCom"), s.tr("API 智能机器人长连接", "API bot long connection"), false, true, nil)
					s.renderExtPlatformCard("ext-im-soon-dingtalk", "钉", style.Hex("#0089FF"), style.Hex("#FFFFFF"),
						s.tr("钉钉", "DingTalk"), s.tr("Stream 模式机器人接入", "Stream mode bot bridge"), false, true, nil)
				})
				ui.Row().Key("ext-im-row-soon-2").Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
					s.renderExtPlatformCard("ext-im-soon-slack", "SL", style.Hex("#4A154B"), style.Hex("#FFFFFF"),
						"Slack", s.tr("Socket Mode 团队频道协同", "Socket Mode workspace bot"), false, true, nil)
					s.renderExtPlatformCard("ext-im-soon-discord", "DC", style.Hex("#5865F2"), style.Hex("#FFFFFF"),
						"Discord", s.tr("Gateway 机器人与服务器频道", "Gateway server bot"), false, true, nil)
				})
			})
		},
	)
}

func (s *Shell) buildTelegramDraftConfig(st *extensionsUIState) imbridge.TelegramConfig {
	pollSec := imbridge.DefaultTelegramPollIntervalSec
	if raw := strings.TrimSpace(s.strSig("ext:tg:poll", &st.tgPollInterval).Peek()); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			pollSec = n
		}
	}
	return imbridge.TelegramConfig{
		Enabled:         st.tgEnabled,
		BotToken:        strings.TrimSpace(s.strSig("ext:tg:token", &st.tgToken).Peek()),
		AllowedChatIDs:  parseCSVList(s.strSig("ext:tg:chats", &st.tgAllowedChats).Peek()),
		PollIntervalSec: pollSec,
		BaseURL:         strings.TrimSpace(s.strSig("ext:tg:base", &st.tgBaseURL).Peek()),
	}
}

func (s *Shell) renderTelegramConfigPage(cur Settings, st *extensionsUIState) {
	connected := isTelegramConnected(cur.Telegram)
	badgeText, badgeBg, badgeFg := s.tr("未连接", "Not connected"), theme.SurfaceContainer, theme.Ink3
	if connected {
		badgeText, badgeBg, badgeFg = s.tr("已连接", "Connected"), theme.OkBg, theme.OkFg
	}

	s.consolePage("c-ext-im-tg", "Telegram",
		s.tr("通过 Telegram Bot API（getMe / sendMessage / getUpdates 长轮询）直接连接你的专属 Bot。", "Connect your Telegram bot directly via pure-Go Bot API (getMe / sendMessage / getUpdates)."),
		func() {
			s.consoleGhostBtn("ext-tg-back", s.tr("← 返回 IM 平台", "← IM Platforms"), func() {
				st.imPage = ""
				st.tgNotice = ""
				st.tgError = ""
				s.invalidate()
			})
		},
		func() {
			// Setup guide card (DS-Bot style)
			s.consoleCard("ext-tg-guide", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					s.renderExtBrandTile("TG", style.Hex("#229ED9"), style.Hex("#FFFFFF"))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Text("Telegram Bot").Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
							s.consolePill(badgeText, badgeBg, badgeFg)
							if st.tgBotName != "" {
								s.consolePill("@"+strings.TrimPrefix(st.tgBotName, "@"), theme.SurfaceLowest, theme.Ink2)
							}
						})
						ui.Text(s.tr("1. 在 Telegram 打开 @BotFather 发送 /newbot  ·  2. 设置机器人名称  ·  3. 复制 Bot Token 粘贴到下方", "1. Open @BotFather and send /newbot  ·  2. Name your bot  ·  3. Paste the token below.")).
							Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3))
					})
				})
			})

			// Credentials & controls card
			s.consoleCard("ext-tg-form", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					sw("ext-tg-enable-sw", s.tr("启用 Telegram", "Enable Telegram"), st.tgEnabled, func(next bool) {
						st.tgEnabled = next
						st.tgError = ""
						s.invalidate()
					})
					ui.Column().Style(style.Grow(1), style.Gap(1)).Children(func() {
						ui.Text(s.tr("启用 Telegram 桥接", "Enable Telegram Bridge")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("开启后允许通过 Bot Token 收发 Telegram 消息。", "Allows sending and receiving Telegram messages using your Bot Token.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
				})

				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

				tokLbl := s.tr("Bot Token", "Bot Token")
				if m := maskAPIKey(cur.Telegram.BotToken); m != "" {
					tokLbl += fmt.Sprintf(s.tr("（已保存：%s）", " (saved: %s)"), m)
				}
				s.renderExtFormField(tokLbl, func() {
					s.renderExtSecretInput("ext-tg-token-in", "ext:tg:token", &st.tgToken, &st.tgShowToken,
						"123456789:AAH…", s.tr("Telegram Bot Token", "Telegram Bot Token"),
						func(string) { st.tgError = "" })
				})

				ui.Row().Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
					s.renderExtFormField(s.tr("允许的 Chat ID（选填，逗号分隔）", "Allowed Chat IDs (optional, comma-separated)"), func() {
						s.bindInput("ext:tg:chats", &st.tgAllowedChats, nil).
							Placeholder("12345678, -100987654321").Key("ext-tg-chats-in").
							Label(s.tr("允许的 Chat ID", "Allowed Chat IDs")).Style(style.Width(style.Fill), s.consoleInputStyle())
					})
					ui.Column().Style(style.Width(160), style.Gap(5), style.NoShrink(true)).Children(func() {
						ui.Text(s.tr("轮询间隔（秒）", "Poll Interval (sec)")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
						s.bindInput("ext:tg:poll", &st.tgPollInterval, nil).
							Placeholder("2").Key("ext-tg-poll-in").
							Label(s.tr("轮询间隔", "Poll Interval")).Style(style.Width(style.Fill), s.consoleInputStyle())
					})
				})

				// Actions
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					testLbl := s.tr("测试连接", "Test Connection")
					if st.tgTesting {
						testLbl = s.tr("测试中…", "Testing…")
					}
					s.consoleQuietBtn("ext-tg-test", testLbl, func() {
						if st.tgTesting {
							return
						}
						cfg := s.buildTelegramDraftConfig(st)
						if cfg.BotToken == "" {
							st.tgError = s.tr("请先填写 Bot Token", "Please enter a Bot Token first")
							st.tgNotice = ""
							s.invalidate()
							return
						}
						st.tgTesting = true
						st.tgError = ""
						st.tgNotice = ""
						s.invalidate()
						go func() {
							ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
							defer cancel()
							var info imbridge.TelegramBotInfo
							var err error
							if st.testTelegramFn != nil {
								info, err = st.testTelegramFn(ctx, cfg)
							} else {
								info, err = imbridge.NewTelegramBridge(cfg).TestConnection(ctx)
							}
							s.onMain(func() {
								st.tgTesting = false
								if err != nil {
									st.tgError = s.tr("连接失败：", "Connection failed: ") + err.Error()
									st.tgNotice = ""
								} else {
									st.tgBotName = info.Username
									st.tgNotice = fmt.Sprintf(s.tr("连接成功：@%s（%s）", "Connected as @%s (%s)"), info.Username, info.FirstName)
									st.tgError = ""
								}
							})
						}()
					})

					s.consolePrimaryBtn("ext-tg-save", s.tr("保存", "Save"), func() {
						cfg := s.buildTelegramDraftConfig(st)
						if cfg.Enabled && cfg.BotToken == "" {
							st.tgError = s.tr("启用前请填写 Bot Token", "Bot Token is required when enabled")
							st.tgNotice = ""
							s.invalidate()
							return
						}
						if s.settings != nil {
							s.settings.update(func(x *Settings) {
								x.Telegram = cfg
							})
						}
						st.tgError = ""
						st.tgNotice = s.tr("已保存 Telegram 配置至 ~/.agent_lite/setting.json", "Saved Telegram config to ~/.agent_lite/setting.json")
						s.consoleToast(s.tr("已保存 Telegram 配置", "Telegram config saved"))
						s.invalidate()
					})

					if connected || strings.TrimSpace(cur.Telegram.BotToken) != "" {
						s.consoleGhostBtn("ext-tg-disconnect", s.tr("断开连接", "Disconnect"), func() {
							st.tgEnabled = false
							st.tgBotName = ""
							s.setStr("ext:tg:token", &st.tgToken, "")
							s.setStr("ext:tg:chats", &st.tgAllowedChats, "")
							if s.settings != nil {
								s.settings.update(func(x *Settings) {
									x.Telegram = imbridge.TelegramConfig{}
								})
							}
							st.tgError = ""
							st.tgNotice = s.tr("已断开并清除 Telegram 凭证", "Disconnected and cleared Telegram credentials")
							s.invalidate()
						})
					}
				})

				if st.tgNotice != "" {
					ui.Text(st.tgNotice).Key("ext-tg-notice").Style(style.FontSize(12), style.TextColor(theme.OkFg))
				}
				if st.tgError != "" {
					ui.Text(st.tgError).Key("ext-tg-error").Style(style.FontSize(12), style.TextColor(theme.ErrFg))
				}
			})
		},
	)
}

func (s *Shell) buildFeishuDraftConfig(st *extensionsUIState) imbridge.FeishuConfig {
	dom := st.fsDomain
	if dom != "lark" {
		dom = "feishu"
	}
	return imbridge.FeishuConfig{
		Enabled:           st.fsEnabled,
		Domain:            dom,
		AppID:             strings.TrimSpace(s.strSig("ext:fs:appid", &st.fsAppID).Peek()),
		AppSecret:         strings.TrimSpace(s.strSig("ext:fs:secret", &st.fsAppSecret).Peek()),
		DefaultChatID:     strings.TrimSpace(s.strSig("ext:fs:chatid", &st.fsDefaultChatID).Peek()),
		VerificationToken: strings.TrimSpace(s.strSig("ext:fs:vtok", &st.fsVerifyToken).Peek()),
		EncryptKey:        strings.TrimSpace(s.strSig("ext:fs:ekey", &st.fsEncryptKey).Peek()),
		WebhookURL:        strings.TrimSpace(s.strSig("ext:fs:webhook", &st.fsWebhookURL).Peek()),
		ListenAddr:        strings.TrimSpace(s.strSig("ext:fs:listen", &st.fsListenAddr).Peek()),
		APIBase:           strings.TrimSpace(s.strSig("ext:fs:apibase", &st.fsAPIBase).Peek()),
	}
}

func (s *Shell) renderFeishuConfigPage(cur Settings, st *extensionsUIState) {
	connected := isFeishuConnected(cur.Feishu)
	badgeText, badgeBg, badgeFg := s.tr("未连接", "Not connected"), theme.SurfaceContainer, theme.Ink3
	if connected {
		badgeText, badgeBg, badgeFg = s.tr("已连接", "Connected"), theme.OkBg, theme.OkFg
	}

	s.consolePage("c-ext-im-fs", s.tr("飞书 / Lark", "Feishu / Lark"),
		s.tr("支持飞书开放平台自建应用（App ID + App Secret 校验 tenant_access_token 并通过 OpenAPI 发消息），同时完全兼容自定义机器人 Webhook。", "Supports Feishu/Lark Custom App (App ID + App Secret OpenAPI messaging & tenant_access_token verification) as well as Custom Bot Webhooks."),
		func() {
			s.consoleGhostBtn("ext-fs-back", s.tr("← 返回 IM 平台", "← IM Platforms"), func() {
				st.imPage = ""
				st.fsNotice = ""
				st.fsError = ""
				s.invalidate()
			})
		},
		func() {
			s.consoleCard("ext-fs-guide", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					s.renderExtBrandTile("飞", style.Hex("#3370FF"), style.Hex("#FFFFFF"))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Text(s.tr("飞书 / Lark 应用机器人", "Feishu / Lark Bot")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
							s.consolePill(badgeText, badgeBg, badgeFg)
						})
						ui.Text(s.tr("在飞书开放平台创建企业自建应用并开启机器人能力，粘贴 App ID 与 App Secret 即可验证并收发消息。", "Create a custom app in Feishu/Lark Developer Console, enable Bot capability, and paste App ID + App Secret below.")).
							Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3))
					})
				})
			})

			s.consoleCard("ext-fs-form", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					sw("ext-fs-enable-sw", s.tr("启用飞书桥接", "Enable Feishu"), st.fsEnabled, func(next bool) {
						st.fsEnabled = next
						st.fsError = ""
						s.invalidate()
					})
					ui.Column().Style(style.Grow(1), style.Gap(1)).Children(func() {
						ui.Text(s.tr("启用飞书 / Lark 桥接", "Enable Feishu / Lark Bridge")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("启用后保存配置将自动应用到飞书消息桥接。", "Saving applies your credentials immediately to the Feishu/Lark bridge.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
				})

				// Domain selector pills: Feishu vs Lark
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(s.tr("服务区域：", "Region:")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
					for _, opt := range []struct{ id, lbl string }{
						{"feishu", s.tr("飞书 (open.feishu.cn)", "Feishu (open.feishu.cn)")},
						{"lark", s.tr("Lark 国际版 (open.larksuite.com)", "Lark (open.larksuite.com)")},
					} {
						opt := opt
						active := st.fsDomain == opt.id
						bg, fg, fw := theme.SurfaceContainer, theme.Ink2, style.Weight(500)
						if active {
							bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
						}
						ui.Row().Key("ext-fs-dom-"+opt.id).Style(
							style.Height(28), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
							style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(opt.lbl).Children(func() {
							ui.Text(opt.lbl).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
						}).OnClick(func() {
							st.fsDomain = opt.id
							s.invalidate()
						})
					}
				})

				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

				ui.Row().Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
					s.renderExtFormField("App ID", func() {
						s.bindInput("ext:fs:appid", &st.fsAppID, func(string) { st.fsError = "" }).
							Placeholder("cli_a1b2c3d4e5f6…").Key("ext-fs-appid-in").
							Label("Feishu App ID").Style(style.Width(style.Fill), s.consoleInputStyle())
					})
					secLbl := "App Secret"
					if m := maskAPIKey(cur.Feishu.AppSecret); m != "" {
						secLbl += fmt.Sprintf(s.tr("（已保存：%s）", " (saved: %s)"), m)
					}
					s.renderExtFormField(secLbl, func() {
						s.renderExtSecretInput("ext-fs-secret-in", "ext:fs:secret", &st.fsAppSecret, &st.fsShowSecret,
							"App Secret…", "Feishu App Secret", func(string) { st.fsError = "" })
					})
				})

				ui.Row().Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
					s.renderExtFormField(s.tr("默认会话 Chat ID（选填）", "Default Chat ID (optional)"), func() {
						s.bindInput("ext:fs:chatid", &st.fsDefaultChatID, nil).
							Placeholder("oc_…").Key("ext-fs-chatid-in").
							Label("Feishu Default Chat ID").Style(style.Width(style.Fill), s.consoleInputStyle())
					})
					s.renderExtFormField(s.tr("Verification Token（选填）", "Verification Token (optional)"), func() {
						s.bindInput("ext:fs:vtok", &st.fsVerifyToken, nil).
							Placeholder("vtok_…").Key("ext-fs-vtok-in").
							Label("Feishu Verification Token").Style(style.Width(style.Fill), s.consoleInputStyle())
					})
				})

				ui.Row().Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
					s.renderExtFormField(s.tr("Encrypt Key（选填）", "Encrypt Key (optional)"), func() {
						s.bindInput("ext:fs:ekey", &st.fsEncryptKey, nil).
							Placeholder("encrypt_key…").Key("ext-fs-ekey-in").
							Label("Feishu Encrypt Key").Style(style.Width(style.Fill), s.consoleInputStyle())
					})
					s.renderExtFormField(s.tr("自定义机器人 Webhook URL（兼容旧版，选填）", "Custom Bot Webhook URL (optional)"), func() {
						s.bindInput("ext:fs:webhook", &st.fsWebhookURL, nil).
							Placeholder("https://open.feishu.cn/open-apis/bot/v2/hook/…").Key("ext-fs-webhook-in").
							Label("Feishu Webhook URL").Style(style.Width(style.Fill), s.consoleInputStyle())
					})
				})

				// Actions
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					testLbl := s.tr("测试连接", "Test Connection")
					if st.fsTesting {
						testLbl = s.tr("测试中…", "Testing…")
					}
					s.consoleQuietBtn("ext-fs-test", testLbl, func() {
						if st.fsTesting {
							return
						}
						cfg := s.buildFeishuDraftConfig(st)
						st.fsTesting = true
						st.fsError = ""
						st.fsNotice = ""
						s.invalidate()
						go func() {
							ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
							defer cancel()
							var res imbridge.FeishuTestResult
							var err error
							if st.testFeishuFn != nil {
								res, err = st.testFeishuFn(ctx, cfg)
							} else {
								res, err = imbridge.NewFeishuBridge(cfg).TestConnection(ctx)
							}
							s.onMain(func() {
								st.fsTesting = false
								if err != nil {
									st.fsError = s.tr("连接失败：", "Connection failed: ") + err.Error()
									st.fsNotice = ""
								} else {
									st.fsNotice = s.tr("连接成功：", "Connected: ") + res.Detail
									st.fsError = ""
								}
							})
						}()
					})

					s.consolePrimaryBtn("ext-fs-save", s.tr("保存", "Save"), func() {
						cfg := s.buildFeishuDraftConfig(st)
						if cfg.Enabled && (cfg.AppID == "" || cfg.AppSecret == "") && cfg.WebhookURL == "" {
							st.fsError = s.tr("启用前请填写 App ID + App Secret 或 Webhook URL", "App ID + App Secret or Webhook URL is required when enabled")
							st.fsNotice = ""
							s.invalidate()
							return
						}
						if err := s.applyFeishuConfig(cfg, true); err != nil {
							st.fsError = s.tr("保存成功但启动监听失败：", "Saved, listener error: ") + err.Error()
							st.fsNotice = ""
							s.invalidate()
							return
						}
						st.fsError = ""
						st.fsNotice = s.tr("已保存飞书 / Lark 配置至 ~/.agent_lite/setting.json", "Saved Feishu / Lark config to ~/.agent_lite/setting.json")
						s.consoleToast(s.tr("已保存飞书 / Lark 配置", "Feishu / Lark config saved"))
						s.invalidate()
					})

					if connected || strings.TrimSpace(cur.Feishu.AppID) != "" || strings.TrimSpace(cur.Feishu.WebhookURL) != "" {
						s.consoleGhostBtn("ext-fs-disconnect", s.tr("断开连接", "Disconnect"), func() {
							st.fsEnabled = false
							s.setStr("ext:fs:appid", &st.fsAppID, "")
							s.setStr("ext:fs:secret", &st.fsAppSecret, "")
							s.setStr("ext:fs:chatid", &st.fsDefaultChatID, "")
							s.setStr("ext:fs:vtok", &st.fsVerifyToken, "")
							s.setStr("ext:fs:ekey", &st.fsEncryptKey, "")
							s.setStr("ext:fs:webhook", &st.fsWebhookURL, "")
							_ = s.applyFeishuConfig(imbridge.FeishuConfig{}, true)
							st.fsError = ""
							st.fsNotice = s.tr("已断开并清除飞书 / Lark 凭证", "Disconnected and cleared Feishu / Lark credentials")
							s.invalidate()
						})
					}
				})

				if st.fsNotice != "" {
					ui.Text(st.fsNotice).Key("ext-fs-notice").Style(style.FontSize(12), style.TextColor(theme.OkFg))
				}
				if st.fsError != "" {
					ui.Text(st.fsError).Key("ext-fs-error").Style(style.FontSize(12), style.TextColor(theme.ErrFg))
				}
			})
		},
	)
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

func (s *Shell) consoleExtensionsConnectorsTab(cur Settings, st *extensionsUIState) {
	switch st.connPage {
	case "github":
		s.renderGitHubConfigPage(cur, st)
		return
	case "email":
		s.renderEmailConfigPage(cur, st)
		return
	}

	ghConn := isGitHubConnected(cur.GitHub)
	emConn := isEmailConnected(cur.Email)

	lk := curLook()
	ui.ScrollView().Key("c-ext-conn-scroll").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(lk.Canvas)).Children(func() {
		ui.Column().Style(style.MaxWidth(920), style.Width(style.Fill), style.Margin(0, style.AutoMargin), style.Padding(lk.PadPageV, lk.PadPageH, lk.PadPageV+8, lk.PadPageH), style.Gap(lk.Gap)).Children(func() {
			ui.Row().Style(style.Gap(9), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Width(7), style.Height(7), style.Radius(3.5), style.Background(lk.Identity.Primary), style.NoShrink(true))
				ui.Text("Connectors").Style(style.Font(theme.Display), style.FontSize(lk.Type.Display), style.FontWeight(600), style.LetterSpacing(-0.4), style.TextColor(theme.Ink))
			})
			ui.Text(s.tr("统一管理直连服务（GitHub、邮箱）与外部 MCP 工具服务。", "Manage direct built-in connectors (GitHub, Email) and external MCP tool servers in one place.")).
				Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))

			// DS-Bot-style prominent "推荐 / Recommended" section at top
			s.consoleCard("ext-conn-recommended", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(s.tr("推荐", "Recommended")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
					s.consolePill(s.tr("纯 Go 原生直连 · 即配即用", "Pure-Go native · Ready now"), theme.OkBg, theme.OkFg)
				})
				ui.Text(s.tr("填入凭证并启用后，Agent Lite 可在对话中直接查询 GitHub 仓库/Issues/PR 或收发邮件（默认开启只读保护）。", "Once configured, Agent Lite can immediately query GitHub repos/issues/PRs and read/search/send email (read-only protected by default).")).
					Style(style.FontSize(12), style.TextColor(theme.Ink2))

				ghSub := s.tr("仓库、Issues、PR 与代码检索", "Repos, Issues, PRs & code search")
				if ghConn {
					mode := s.tr("可读写", "Read/Write")
					if cur.GitHub.ReadOnly {
						mode = s.tr("仅只读", "Read-only")
					}
					if st.ghAccount != "" {
						ghSub = "@" + st.ghAccount + " · " + mode
					} else if cur.GitHub.DefaultOwner != "" {
						ghSub = cur.GitHub.DefaultOwner + " · " + mode
					} else {
						ghSub = s.tr("已配置 PAT · ", "PAT configured · ") + mode
					}
				}

				emSub := s.tr("IMAP 收信检索与 SMTP 发信，内置多邮箱预设", "IMAP inbox/search & SMTP send with presets")
				if emConn {
					mode := s.tr("可发信", "Read/Write")
					if cur.Email.ReadOnly {
						mode = s.tr("仅只读", "Read-only")
					}
					emSub = cur.Email.Email + " · " + mode
				}

				ui.Row().Key("ext-conn-rec-row").Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
					s.renderExtPlatformCard("ext-conn-card-github", "GH", style.Hex("#24292F"), style.Hex("#FFFFFF"),
						"GitHub", ghSub, ghConn, false, func() {
							s.openGitHubConfigPage(cur, st)
						})
					s.renderExtPlatformCard("ext-conn-card-email", "@", style.Hex("#2563EB"), style.Hex("#FFFFFF"),
						s.tr("邮箱", "Email"), emSub, emConn, false, func() {
							s.openEmailConfigPage(cur, st)
						})
				})
			})

			// Existing external connectors & MCP servers cleanly underneath
			s.consoleSettingsConnectorsTab()
		})
	})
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

	s.consolePage("c-ext-conn-gh", "GitHub",
		s.tr("使用 Personal Access Token 连接 GitHub REST API v3，支持仓库、Issues、PR 与代码检索。", "Connect GitHub REST API v3 via Personal Access Token for repos, issues, pull requests, and code search."),
		func() {
			s.consoleGhostBtn("ext-gh-back", s.tr("← 返回连接器", "← Connectors"), func() {
				st.connPage = ""
				st.ghNotice = ""
				st.ghError = ""
				s.invalidate()
			})
		},
		func() {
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
		},
	)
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

	s.consolePage("c-ext-conn-email", s.tr("邮箱", "Email"),
		s.tr("纯 Go 原生 IMAP + SMTP 连接器，支持 Gmail / Outlook / QQ / 163 / 飞书邮箱预设与自定义服务器。", "Pure-Go IMAP + SMTP connector with presets for Gmail, Outlook, QQ, 163, Feishu Mail, or custom servers."),
		func() {
			s.consoleGhostBtn("ext-em-back", s.tr("← 返回连接器", "← Connectors"), func() {
				st.connPage = ""
				st.emNotice = ""
				st.emError = ""
				s.invalidate()
			})
		},
		func() {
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
		},
	)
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

func (s *Shell) consoleExtensionsModulesTab() {
	accent := s.consoleAccent()
	reg := s.moduleRegistry()
	mods := reg.All()
	modDir := s.modulesDir()

	s.consolePage("c-ext-modules", "Agent Lite Modules",
		s.tr("面向开发者的可插拔业务模块接口（Harness）：扩展「项目卡片分类」「模块专属页面」与「内置 SKILL + 原生动作」。Agent Lite 仅通过原生 API（module_control）操作已启用模块，模块代码与数据文件全程防篡改。", "Developer pluggable Harness interface: extend Project card categories, dedicated pages, and bundled SKILL + native actions. Agent Lite controls enabled modules via native API (module_control) while module code & data files remain tamper-proof."),
		func() {
			s.consoleQuietBtn("ext-mod-reload", s.tr("重新扫描 modules/", "Reload modules/"), func() {
				n := reg.ReloadFromDisk(modDir)
				s.syncModuleSkills()
				s.viewsSetNotice(fmt.Sprintf(s.tr("已扫描模块目录，加载 %d 个本地模块", "Scanned modules dir, loaded %d disk modules"), n))
			})
		},
		func() {
			s.consoleCard("ext-mod-list", func() {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("已挂载模块（%d）", "Mounted Modules (%d)"), len(mods))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					if modDir != "" {
						ui.Text(modDir).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
					}
				})
				ui.Text(s.tr("防篡改沙箱保护：Agent Lite 可调用模块声明的原生 API 并唤起模块页面，禁止直接修改 modules/ 代码或 modules_data/ 数据文件。", "Tamper-proof sandbox: Agent Lite can invoke declared native actions and open module views, while direct edits to modules/ code or modules_data/ files are blocked.")).Style(
					style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3),
				)
				if len(mods) == 0 {
					ui.Text(s.tr("当前未安装外部业务模块。", "No external modules installed.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
					ui.Text(s.tr("开发者可通过 Go RegisterModule(AgentLiteModule{...}) 或在 modules/<id>/module.json 放置模块包，自由追加业务专属页面与项目卡片分组。", "Developers can register Go AgentLiteModule implementations or place modules/<id>/module.json to mount business pages and project card categories.")).Style(
						style.FontSize(12), style.LineHeight(1.55), style.TextColor(theme.Ink3),
					)
				}
				if len(mods) > 0 {
					lk := curLook()
					s.consoleList("ext-mod-rows", len(mods), func(i int) {
						m := mods[i]
						s.consoleRow("ext-mod-"+m.ID, nil, func() {
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(6)).Children(func() {
								ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
									s.consoleToggleSwitch("ext-mod-sw-"+m.ID, "Toggle "+m.Name, m.Enabled, func() {
										reg.SetEnabled(m.ID, !m.Enabled)
										s.syncModuleSkills()
										s.invalidate()
									})
									ui.Text(m.Name).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink))
									if m.Version != "" {
										s.consolePill("v"+m.Version, lk.TonalBg, theme.Ink2)
									}
									if m.SourcePath != "" {
										s.consolePill(s.tr("动态安装", "Disk"), lk.Accent.Container, lk.Accent.OnContainer)
									} else {
										s.consolePill("Go SDK", theme.OkBg, theme.OkFg)
									}
									if strings.TrimSpace(m.SkillMarkdown) != "" || strings.TrimSpace(m.SkillName) != "" {
										skBadge := "SKILL"
										if sn := strings.TrimSpace(m.SkillName); sn != "" {
											skBadge = "SKILL · " + sn
										}
										s.consolePill(skBadge, lk.TonalBg, lk.TonalFg)
									}
									if len(m.Actions) > 0 {
										s.consolePill(fmt.Sprintf(s.tr("%d 个原生动作", "%d Actions"), len(m.Actions)), lk.TonalBg, theme.Ink2)
									}
									s.consolePill(s.tr("防篡改", "Tamper-proof"), lk.TonalBg, theme.Ink3)
									ui.Spacer()
								})
								if m.Description != "" {
									ui.Text(m.Description).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink2))
								}
								if len(m.Categories) > 0 {
									var names []string
									for _, c := range m.Categories {
										names = append(names, c.Label)
									}
									ui.Text(s.tr("项目分类扩展：", "Project categories: ")+strings.Join(names, " · ")).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
								}
								if len(m.Actions) > 0 {
									ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
										ui.Text(s.tr("原生动作 API：", "Native Actions:")).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
										for idx, act := range m.Actions {
											if idx >= 8 {
												s.consolePill(fmt.Sprintf("+%d", len(m.Actions)-8), lk.TonalBg, theme.Ink3)
												break
											}
											lbl := act.Name
											if act.ReadOnly {
												lbl += " · RO"
											}
											s.consolePill(lbl, lk.TonalBg, theme.Ink2)
										}
									})
								}
								if len(m.Pages) > 0 {
									ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
										ui.Text(s.tr("模块页面：", "Pages:")).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
										for _, pg := range m.Pages {
											pg := pg
											s.consoleTintedBtn("ext-mod-pg-"+m.ID+"-"+pg.ID, pg.Title+" →", func() {
												s.console.activeModuleID = m.ID
												s.console.activeModulePageID = pg.ID
												s.consoleSwitchView(cViewModulePage)
											})
										}
									})
								}
							})
						})
					})
				}
				_ = accent
			})
		},
	)
}
