package shell

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/imbridge"
	"agentlite/internal/mcpserver"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// ==================== SETTINGS PAGES (AGENT LITE GRID) ====================
//
// Three definitions keep the integration pages apart:
//
//	消息渠道   places where people talk to the assistant (a bot identity,
//	           an allowlist, pairing)
//	连接器     services the assistant reads from or acts on, under a
//	           permission manifest (allow / ask / deny per action)
//	MCP 服务器 tool servers the user adds by command or URL

// ---------- 通用 ----------

func (s *Shell) consoleSettingsAppearanceTab() {
	host := s.currentSurfaceHost()
	sGroup("cset-g-look", s.tr("外观", "Appearance"), func() {
		s.renderSettingItem("theme-skin", host)
		s.renderSettingItem("language", host)
	})
	sGroup("cset-g-window", s.tr("窗口", "Windows"), func() {
		s.renderSettingItem("make-room", host)
		s.renderSettingItem("floating-ball", host)
	})
	sGroup("cset-g-update", s.tr("更新", "Updates"), func() {
		s.renderSettingItem("update-alerts", host)
	})
	sGroup("cset-g-background", s.tr("后台运行", "Background"), func() {
		s.consoleLaunchdCard(s.ensureChannelsDreamsLoaded())
	})
}

// ---------- 模型 ----------

func (s *Shell) consoleSettingsModelsTab() {
	host := s.currentSurfaceHost()
	sGroup("cset-g-model", s.tr("默认模型", "Default model"), func() {
		s.renderSettingItem("default-model", host)
		s.renderSettingItem("smart-suggest", host)
	})
	sgSection("cset-g-providers", s.tr("模型服务商", "Providers"), func() {
		s.renderSettingItem("providers", host)
	})
}

// ---------- 快捷键 ----------

func (s *Shell) consoleSettingsShortcutsTab() {
	sGroup("cset-g-hotkeys", s.tr("全局快捷键", "Global hotkeys"), func() {
		s.renderSettingItem("global-hotkeys", s.currentSurfaceHost())
	})
}

// ---------- 权限与隐私 ----------

func (s *Shell) consoleSettingsPrivacyTab() {
	host := s.currentSurfaceHost()
	sGroup("cset-g-approve", s.tr("操作审批", "Approvals"), func() {
		s.renderSettingItem("auto-approve-local", host)
	})
	sGroup("cset-g-privacy", s.tr("系统权限与剪贴板", "System access & clipboard"), func() {
		s.renderSettingItem("perm-screen", host)
		s.renderSettingItem("clip-record", host)
	})
}

// ---------- 定时简报 ----------

func (s *Shell) consoleSettingsBriefingsTab() {
	host := s.currentSurfaceHost()
	sGroup("cset-g-briefings", s.tr("每日简报", "Daily briefings"), func() {
		s.renderSettingItem("morning-brief", host)
		s.renderSettingItem("evening-review", host)
	})
	sgSection("cset-g-feed-sources", s.tr("图文动态订阅源", "Graphic Feed subscriptions"), func() {
		var srcs []apps.FeedSource
		if s.data != nil && s.data.Feeds != nil {
			srcs = s.data.Feeds.ListSources()
		}
		sgCard("cset-feed-sources-card", func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(sgRowGapX)).Children(func() {
				sgRowText(
					s.tr("动态（图文信息流）", "Feed (Graphic & Article Stream)"),
					s.tr("按设定周期自动巡检关注话题与站点，生成纯图文动态卡片流。", "Periodically checks subscribed topics and sites into the graphic/article Feed."),
				)
				mgBtn("cset-open-feed-btn", s.tr("打开动态 →", "Open Feed →"), mgOutline, true, func() {
					s.consoleSwitchView(cViewFeed)
				})
				s.renderTearOutBtn("feed", "cset-feed-tear")
			})
			if len(srcs) > 0 {
				sgRuleLine()
				for i, src := range srcs {
					src := src
					if i > 0 {
						sgRuleLine()
					}
					ui.Row().Key("cset-fsrc-"+src.ID).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Padding(4, 0)).Children(func() {
						dotCol := theme.Ink3
						stTxt := s.tr("已暂停", "Paused")
						if src.Enabled {
							dotCol = theme.OkFg
							stTxt = s.tr("巡检中", "Active")
						}
						sgDot(dotCol, 6)
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(src.Name).Style(style.FontSize(sgTextTitle), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
							sub := src.ScheduleLabel
							if strings.TrimSpace(src.Target) != "" {
								if sub != "" {
									sub += " · "
								}
								sub += oneLine(src.Target, 56)
							}
							if sub != "" {
								ui.Text(sub).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink3), style.SingleLine(true))
							}
						})
						sgChip(stTxt, theme.SurfaceContainer, theme.Ink2)
					})
				}
			}
		})
	})
}

// ---------- 记忆 ----------

func (s *Shell) consoleSettingsMemoryTab() {
	sgSection("cset-g-dreams", s.tr("记忆整理", "Memory upkeep"), func() {
		s.consoleMemoryDreamsCard(s.ensureChannelsDreamsLoaded())
	})
}

// ---------- 开发者 ----------

func (s *Shell) consoleSettingsDeveloperTab() {
	host := s.currentSurfaceHost()
	sGroup("cset-g-dev", s.tr("调试与诊断", "Debugging & diagnostics"), func() {
		s.renderSettingItem("developer-mode", host)
	})
	sgSection("cset-g-domains", s.tr("项目模板", "Project templates"), func() {
		s.renderSettingItem("domain-modules", host)
	})
	sgSection("cset-g-slots", s.tr("扩展槽位", "Extension slots"), func() {
		s.consoleDeveloperSlotsCard()
	})
}

// ==================== 消息渠道 ====================

// ensureChannelTab picks the platform the 消息渠道 page shows and loads its
// drafts once: the one asked for, else the one already open, else the first
// connected platform, else Telegram.
func (s *Shell) ensureChannelTab(platform string) string {
	st := extUI(s)
	cur := Settings{}
	if s.settings != nil {
		cur = s.settings.get()
	}
	valid := func(p string) bool {
		for _, cp := range channelPlatforms {
			if cp == p {
				return true
			}
		}
		return false
	}
	pick := platform
	if !valid(pick) {
		pick = st.imPage
	}
	if !valid(pick) {
		pick = imbridge.PlatformTelegram
		for _, sp := range s.channelSpecs() {
			if channelConnected(cur, sp.platform) {
				pick = sp.platform
				break
			}
		}
	}
	_, loaded := st.chBase[pick]
	if st.imPage != pick || !loaded {
		st.imPage = pick
		s.loadChannelForm(pick, cur)
		f := st.channelForm(pick)
		*f.testing, *f.show, *f.notice, *f.err = false, false, "", ""
	}
	return pick
}

// consoleSettingsChannelsTab is 设置 → 消息渠道: one segmented strip of the six
// chat platforms (a green dot on the connected ones) over the selected
// platform's cards. The strip is the only sub-navigation.
func (s *Shell) consoleSettingsChannelsTab() {
	st := extUI(s)
	cur := Settings{}
	if s.settings != nil {
		cur = s.settings.get()
	}
	// A search hit or deep link for one platform ("channel-weixin") opens it.
	ia := iaExt(s)
	want := ""
	if hl := ia.highlightSettingID; strings.HasPrefix(hl, "channel-") && ia.channelSeenHL != hl {
		want = strings.TrimPrefix(hl, "channel-")
	}
	ia.channelSeenHL = ia.highlightSettingID
	active := s.ensureChannelTab(want)

	specs := s.channelSpecs()
	tabs := make([]sgTab, 0, len(specs))
	var sel channelSpec
	for _, sp := range specs {
		live, running := s.channelStatus(sp.platform)
		// The dot agrees with the page's badge: live once the bridge runs,
		// the saved config before that.
		on := channelConnected(cur, sp.platform)
		if running {
			on = live.Connected
		}
		tabs = append(tabs, sgTab{ID: sp.platform, Label: sp.title, Dot: on, DotA: sp.title + s.tr(" 已连接", " connected")})
		if sp.platform == active {
			sel = sp
		}
	}
	sgTabStrip("ch-tab", tabs, active, true, func(id string) {
		if id == st.imPage {
			return
		}
		s.openChannelPage(id, cur)
	})

	// Channels only answer while the app runs: say so when nothing keeps it up.
	cd := s.ensureChannelsDreamsLoaded()
	if !(cd.launchdStatus.Installed && cd.launchdStatus.Loaded) {
		sgNote("ch-bg-note", func() {
			ui.Text(s.tr("关闭窗口后消息渠道会停止收发。", "Channels stop when the window closes.")).Style(
				style.FontSize(sgTextDesc), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0),
			)
			sgLink("ch-bg-link", s.tr("通用 · 后台运行 →", "General · Background →"), func() {
				s.NavigateToConsoleSetting(setTabGeneral, "channels-launchd", "")
			})
		})
	}

	if sel.platform != "" {
		s.renderChannelCards(sel, cur, st)
	}
}

// renderChannelCards draws one platform: its brand card, the QR card (飞书 and
// 微信), the connection group, the email drafts and the access-control card.
func (s *Shell) renderChannelCards(sp channelSpec, cur Settings, st *extensionsUIState) {
	f := st.channelForm(sp.platform)
	kp := "ext-" + sp.key
	live, running := s.channelStatus(sp.platform)
	badge, dot := s.tr("未连接", "Not connected"), theme.Ink3
	switch {
	case running && live.Connected:
		badge, dot = s.tr("已连接", "Connected"), theme.OkFg
	case running && live.LastError != "":
		badge, dot = s.tr("连接异常", "Connection trouble"), theme.ErrFg
	case running:
		badge, dot = s.tr("连接中…", "Connecting…"), theme.WaitFg
	case channelConnected(cur, sp.platform):
		badge, dot = s.tr("已连接", "Connected"), theme.OkFg
	}

	ui.Column().Key("c-ext-im-"+sp.key).Style(style.Width(style.Fill), style.Gap(sgCardGap)).Children(func() {
		sgCardHL(kp+"-guide", s.isSettingHighlighted("channel-"+sp.platform), func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(12)).Children(func() {
				s.renderExtBrandTile(sp.mono, style.Hex(sp.color), style.Hex("#FFFFFF"))
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
						ui.Text(sp.title+s.tr(" 机器人", " Bot")).Style(style.FontSize(14.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Row().Key(kp+"-status").Style(style.Align(style.Center), style.Gap(5)).Children(func() {
							sgDot(dot, 6)
							ui.Text(badge).Style(style.FontSize(sgTextDesc), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
						})
					})
					ui.Text(sp.intro).Style(style.FontSize(sgTextTitle), style.LineHeight(1.45), style.TextColor(theme.Ink2))
					ui.Text(sp.guide).Style(style.FontSize(sgTextDesc), style.LineHeight(1.45), style.TextColor(theme.Ink3))
					if running && live.LastError != "" {
						ui.Text(oneLine(live.LastError, 240)).Key(kp+"-live-error").Style(style.FontSize(sgTextDesc), style.TextColor(theme.ErrFg))
					}
				})
			})
		})

		switch sp.platform {
		case imbridge.PlatformFeishu:
			sgSection(kp+"-qr-sec", s.tr("扫码登录", "Scan to connect"), func() { s.renderFeishuQRCard(cur, st) })
		case imbridge.PlatformWeChat:
			sgSection(kp+"-qr-sec", s.tr("扫码登录", "Scan to connect"), func() { s.renderWeixinQRCard() })
		}

		sgSection(kp+"-form-sec", s.tr("连接", "Connection"), func() {
			sgCard(kp+"-form", func() {
				s.renderChannelSwitch(kp+"-enable-sw", sp.enable, sp.enableNote, f, f.enabled)
				sgRuleLine()
				switch sp.platform {
				case imbridge.PlatformTelegram:
					s.renderTelegramFields(cur, st, f)
				case imbridge.PlatformFeishu:
					s.renderFeishuFields(cur, st, f)
				case imbridge.PlatformWeChat:
					s.renderChannelInput(f, "ext:wx:users", s.tr("允许的用户 ID（逗号分隔）", "Allowed user IDs (comma-separated)"), "xxxx@im.wechat")
					s.renderFailClosedNote(s.tr("名单为空时，只有扫码登录的机主能使用。", "With an empty list, only the owner who scanned can use it."))
				case imbridge.PlatformDingTalk:
					s.renderDingTalkFields(cur, f)
				case imbridge.PlatformDiscord:
					s.renderDiscordFields(cur, f)
				case imbridge.PlatformEmail:
					s.renderEmailChannelFields(cur, st, f)
				}
				sgRuleLine()
				s.renderChannelActions(sp, cur, st, f)
			})
		})

		if sp.platform == imbridge.PlatformEmail {
			s.renderEmailDraftsCard()
		}
		sgSection(kp+"-access-sec", s.tr("访问控制", "Access control"), func() {
			s.renderChannelAccessCard(sp.platform)
		})
	})
}

// ==================== 连接器 ====================

// connectorDisplay is how a connector reads on the 连接器 page. Three
// platforms also have a chat channel under 消息渠道; their connector names
// say which duty this one has, and link carries a one-line pointer to the
// other page.
func (s *Shell) connectorDisplay(c sysmgr.Connector) (name, desc, link string) {
	name, desc = c.Name, c.Description
	switch c.ID {
	case "feishu":
		name = s.tr("飞书文档与日历", "Feishu Docs & Calendar")
		desc = s.tr("读取云文档、多维表格、日历与飞书邮件；评论与编辑逐次确认", "Reads docs, bases, calendar and mail; comments and edits ask each time")
		link = s.tr("要在飞书里和助理对话，请前往 消息渠道", "To chat with the assistant in Feishu, go to Channels")
	case "wechat":
		name = s.tr("企业微信群推送", "WeCom Group Push")
		desc = s.tr("通过企业微信群机器人 Webhook 出站推送消息与 Markdown", "Outbound messages and Markdown through a WeCom group-bot webhook")
		link = s.tr("个人微信扫码对话请前往 消息渠道", "To chat over personal WeChat, go to Channels")
	case "email":
		name = s.tr("邮箱工具", "Email Tools")
		desc = s.tr("IMAP 收信检索与 SMTP 发信，内置多邮箱预设", "IMAP inbox search and SMTP send, with provider presets")
		link = s.tr("邮件对话渠道请前往 消息渠道", "For the email chat channel, go to Channels")
	}
	return name, desc, link
}

// connectorOn reports whether a connector row counts as connected: its
// manifest is connected, or (GitHub, 邮箱工具) its credentials are saved and on.
func connectorOn(c sysmgr.Connector, cur Settings) bool {
	switch {
	case c.Status == sysmgr.ConnConnected:
		return true
	case c.ID == "github":
		return isGitHubConnected(cur.GitHub)
	case c.ID == "email":
		return isEmailConnected(cur.Email)
	}
	return false
}

type connectorSection struct {
	id, title string
	items     []sysmgr.Connector
}

// connectorSections sorts the connectors into the page's categories: what is
// connected first, then the rest by kind. Empty categories are left out.
func (s *Shell) connectorSections(conns []sysmgr.Connector, cur Settings, q string) []connectorSection {
	order := []connectorSection{
		{id: "connected", title: s.tr("已连接", "Connected")},
		{id: "workspace", title: s.tr("办公协作", "Workspace")},
		{id: "comms", title: s.tr("消息推送", "Messaging")},
		{id: "dev", title: s.tr("开发", "Development")},
		{id: "knowledge", title: s.tr("知识库", "Knowledge")},
		{id: "local", title: s.tr("本机", "This Mac")},
		{id: "other", title: s.tr("自定义与插件", "Custom & plugins")},
	}
	idx := map[string]int{}
	for i, sec := range order {
		idx[sec.id] = i
	}
	q = strings.ToLower(strings.TrimSpace(q))
	for _, c := range conns {
		if q != "" {
			name, desc, _ := s.connectorDisplay(c)
			hay := strings.ToLower(c.ID + " " + c.Name + " " + name + " " + desc + " " + c.Description + " " + strings.Join(c.Aliases, " "))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		at := "other"
		if connectorOn(c, cur) || c.Status == sysmgr.ConnPaused {
			at = "connected"
		} else if _, ok := idx[c.Category]; ok && c.Category != "connected" {
			at = c.Category
		}
		order[idx[at]].items = append(order[idx[at]].items, c)
	}
	out := order[:0]
	for _, sec := range order {
		if len(sec.items) > 0 {
			out = append(out, sec)
		}
	}
	return out
}

// toggleConnectorRow opens or closes a connector's manifest and config in
// place. GitHub and 邮箱工具 load their credential drafts as they open.
func (s *Shell) toggleConnectorRow(c sysmgr.Connector, open bool) {
	ia := iaExt(s)
	st := extUI(s)
	if !open {
		ia.connExpandedID = ""
		st.connPage = ""
		s.invalidate()
		return
	}
	ia.connExpandedID = c.ID
	cur := Settings{}
	if s.settings != nil {
		cur = s.settings.get()
	}
	switch c.ID {
	case "github":
		s.openGitHubConfigPage(cur, st)
	case "email":
		s.openEmailConfigPage(cur, st)
	default:
		st.connPage = ""
		s.invalidate()
	}
}

const connSplitKey = "cset-conns-split"

// renderConnectorsSettingCard is 设置 → 连接器: a 244px Left-List grouped by
// category beside a Right-Detail pane for the selected connector. A narrow
// Settings card shows the list, then the detail; the single-setting card
// (setting:conn-feishu) keeps a 1-column list of inline rows.
func (s *Shell) renderConnectorsSettingCard(host SurfaceHost) {
	ia := iaExt(s)
	cardF := s.currentSurfaceFragment()
	compact := s.isCompactCardViewport()
	split := inSettingsKit() && (host == HostBoard || cardF != nil)
	cur := Settings{}
	if s.settings != nil {
		cur = s.settings.get()
	}
	var conns []sysmgr.Connector
	if s.connStore != nil {
		conns = s.connStore.List()
	}
	// A search hit or deep link for one connector ("connector-github") opens it.
	if hl := ia.highlightSettingID; strings.HasPrefix(hl, "connector-") && ia.connSeenHL != hl {
		id := strings.TrimPrefix(hl, "connector-")
		for _, c := range conns {
			if c.ID == id && ia.connExpandedID != id {
				ia.connExpandedID = id
				st := extUI(s)
				switch id {
				case "github":
					s.loadGitHubDrafts(cur, st)
					st.connPage = "github"
				case "email":
					s.loadEmailDrafts(cur, st)
					st.connPage = "email"
				}
			}
		}
	}
	ia.connSeenHL = ia.highlightSettingID

	ui.Column().Key("c-set-conns").Style(style.Width(style.Fill), style.Gap(sgCardGap)).Children(func() {
		// Toolbar: search on the left, "+ 自定义连接器" on the right.
		if !(split && s.splitDetailOpen(connSplitKey)) {
			ui.Row().Key("c-set-conns-hd").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(sgInlineX)).Children(func() {
				ui.Row().Key("cset-conn-search").Style(
					style.Grow(1), style.MinWidth(0), style.MaxWidth(320), style.Height(sgInputH), style.Padding(0, 12), style.Gap(7),
					style.Radius(999), style.Align(style.Center),
					style.Background(curLook().Field), style.BorderWidth(1), style.BorderColor(style.Transparent),
					style.FocusWithin(style.Background(theme.SurfaceLowest), style.BorderColor(curLook().Accent.Primary.Alpha(0.45))),
				).Children(func() {
					ui.Icon(iconSearch).Style(style.FontSize(13.5), style.TextColor(theme.Ink3), style.NoShrink(true))
					s.bindInput("console:conn:q", &ia.connQuery, func(string) { s.invalidate() }).
						Placeholder(s.tr("搜索连接器", "Search connectors")).Label(s.tr("搜索连接器", "Search connectors")).
						Key("cset-conn-q").Style(
						style.Grow(1), style.MinWidth(0), style.FontSize(12.5), style.TextColor(theme.Ink),
						style.Background(style.Transparent), style.BorderWidth(0),
					)
				})
				if !compact {
					ui.Spacer()
				}
				s.consoleQuietBtn("cset-conn-custom-btn", s.tr("+ 自定义连接器", "+ Custom Connector"), func() {
					ia.customConnOpen = true
					ia.customConnErr = ""
					if ia.customConnAuth == "" {
						ia.customConnAuth = "api_key"
					}
					s.invalidate()
				})
			})
		}

		if ia.customConnOpen && s.connStore != nil {
			s.renderCustomConnectorForm(ia)
		}

		if s.connStore == nil {
			sgCard("c-set-conns-none", func() {
				ui.Text(s.tr("当前运行环境未启用连接器存储。", "Connector store not initialized.")).Style(style.FontSize(sgTextTitle), style.TextColor(theme.Ink3))
			})
			return
		}

		secs := s.connectorSections(conns, cur, ia.connQuery)
		if len(secs) == 0 {
			s.splitItemGone(connSplitKey)
			sgCard("c-set-conns-empty", func() {
				ui.Text(s.tr("没有匹配的连接器。", "No connector matches.")).Style(style.FontSize(sgTextTitle), style.TextColor(theme.Ink3))
			})
			return
		}

		// The single-setting card: compact 1-column inline rows.
		if !split {
			for _, sec := range secs {
				sec := sec
				group := func() {
					for _, c := range sec.items {
						s.renderConnectorRow(c, cur, ia)
					}
				}
				if host == HostFloatingCard && !inSettingsKit() {
					withSettingsKit(func() { sGroup("sconn-sec-"+sec.id, sec.title, group) })
					continue
				}
				sGroup("sconn-sec-"+sec.id, sec.title, group)
			}
			return
		}

		// Settings page: Left-List (244px) / Right-Detail split layout.
		selID := s.cardLocalField("sel:"+connSplitKey, ia.connExpandedID)
		var sel *sysmgr.Connector
		for i := range secs {
			for j := range secs[i].items {
				c := &secs[i].items[j]
				if sel == nil {
					sel = c
				}
				if c.ID == selID {
					sel = c
					break
				}
			}
			if sel != nil && sel.ID == selID {
				break
			}
		}
		if sel != nil && selID != sel.ID {
			if cardF == nil {
				ia.connExpandedID = sel.ID
			} else {
				s.splitItemGone(connSplitKey)
			}
		}
		if sel != nil && cardF != nil {
			// A card loads a connector's drafts once, as its detail opens. The
			// drafts are shared, so an edit already open on the Board stays.
			if (!compact || s.splitDetailOpen(connSplitKey)) && cardF.fields["conn:loaded"] != sel.ID {
				cardF.setField("conn:loaded", sel.ID)
				if extUI(s).connPage != sel.ID {
					switch sel.ID {
					case "github":
						s.loadGitHubDrafts(cur, extUI(s))
					case "email":
						s.loadEmailDrafts(cur, extUI(s))
					}
				}
			}
		} else if sel != nil {
			st := extUI(s)
			switch sel.ID {
			case "github":
				if st.connPage != "github" {
					s.loadGitHubDrafts(cur, st)
					st.connPage = "github"
				}
			case "email":
				if st.connPage != "email" {
					s.loadEmailDrafts(cur, st)
					st.connPage = "email"
				}
			}
		}

		hl := s.isSettingHighlighted("conn-feishu") || (sel != nil && s.isSettingHighlighted("connector-"+sel.ID))
		detailKey := ""
		if sel != nil {
			detailKey = sel.ID
		}
		sgResponsiveSplitLayout(s, connSplitKey, detailKey, nil, hl, func() {
			unpicked := s.splitListUnpicked(connSplitKey)
			for _, sec := range secs {
				sgSplitGroupLabel("sconn-cap-"+sec.id, sec.title)
				for _, c := range sec.items {
					c := c
					name, desc, _ := s.connectorDisplay(c)
					glyph, _ := connectorVisualMeta(c)
					on := connectorOn(c, cur)
					dotOn, dotCol, dotLbl := false, theme.OkFg, ""
					switch {
					case on:
						dotOn, dotCol, dotLbl = true, theme.OkFg, s.tr("已连接", "Connected")
					case c.Status == sysmgr.ConnPaused:
						dotOn, dotCol, dotLbl = true, theme.WaitFg, s.tr("已暂停", "Paused")
					case c.Status == sysmgr.ConnReauthRequired:
						dotOn, dotCol, dotLbl = true, theme.TomatoD, s.tr("需重新授权", "Reauth required")
					}
					active := sel != nil && sel.ID == c.ID && !unpicked
					pick := s.splitPicker(connSplitKey, func(string) { s.toggleConnectorRow(c, true) })
					sgSplitCompactRow("sconn-nav-"+c.ID, glyph, name, desc, active, dotOn, dotCol, dotLbl, func() {
						pick(c.ID)
					})
				}
			}
		}, func() {
			if sel != nil {
				s.renderConnectorDetailPane(*sel, cur, ia)
			}
		})
	})
}

// renderConnectorDetailPane draws the selected connector's full configuration,
// lifecycle controls, and permission manifest in the Right-Detail pane.
func (s *Shell) renderConnectorDetailPane(c sysmgr.Connector, cur Settings, ia *consoleIAState) {
	name, desc, link := s.connectorDisplay(c)
	on := connectorOn(c, cur)
	glyph, seedName := connectorVisualMeta(c)
	needsCreds := c.ID == "github" || c.ID == "email"
	inCard := s.currentSurfaceFragment() != nil

	ui.Row().Key("sconn-det-hd-"+c.ID).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(12), style.Wrap(true)).Children(func() {
		renderConnectorMonogram(curLook(), glyph, seedName)
		ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(3)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Text(name).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
				switch {
				case on:
					sgChip(s.tr("已连接", "Connected"), theme.OkBg, theme.OkFg)
				case c.Status == sysmgr.ConnPaused:
					sgChip(s.tr("已暂停", "Paused"), theme.WaitBg, theme.WaitFg)
				case c.Status == sysmgr.ConnReauthRequired:
					sgChip(s.tr("需重新授权", "Reauth required"), theme.ErrBg, theme.ErrFg)
				default:
					sgChip(s.tr("未连接", "Not connected"), theme.SurfaceContainer, theme.Ink3)
				}
			})
			ui.Text(desc).Style(style.FontSize(sgTextDesc), style.LineHeight(1.45), style.TextColor(theme.Ink2))
		})
		if !on && c.Status != sysmgr.ConnPaused && !needsCreds {
			lbl := s.tr("连接", "Connect")
			if c.Status == sysmgr.ConnReauthRequired {
				lbl = s.tr("重新授权", "Reconnect")
			}
			mgBtn("conn-on-"+c.ID, lbl, mgPrimary, true, func() {
				_, _ = s.connStore.Connect(c.ID, nil)
				if !inCard {
					ia.connExpandedID = c.ID
				}
				s.viewsSetNotice(s.tr("已以只读模式连接：", "Connected (read-only): ") + name)
			})
		}
	})

	if link != "" {
		ui.Row().Key("sconn-link-"+c.ID).Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Text(link).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink3))
			sgLink("sconn-link-go-"+c.ID, s.tr("前往 →", "Open →"), func() {
				s.NavigateToConsoleSetting(setTabChannels, "channel-"+c.ID, "")
			})
		})
	}

	sgRuleLine()

	st := extUI(s)
	switch c.ID {
	case "github":
		s.renderGitHubConfigPage(cur, st)
	case "email":
		s.renderEmailConfigPage(cur, st)
	}

	ui.Row().Key("sconn-life-"+c.ID).Style(style.Align(style.Center), style.Gap(sgInlineX), style.Wrap(true)).Children(func() {
		permLbl := s.tr("只读", "Read-only")
		if c.Permission == sysmgr.PermReadWrite {
			permLbl = s.tr("分级读写", "Action-scoped")
		}
		switch c.Status {
		case sysmgr.ConnConnected:
			ui.Text(s.tr("当前权限：", "Access: ")+permLbl).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0))
			nextPerm, permBtn := sysmgr.PermReadWrite, s.tr("升为读写", "Allow Write")
			if c.Permission == sysmgr.PermReadWrite {
				nextPerm, permBtn = sysmgr.PermReadOnly, s.tr("切回只读", "Read-only")
			}
			mgBtn("conn-perm-"+c.ID, permBtn, mgOutline, true, func() {
				_, _ = s.connStore.SetPermission(c.ID, nextPerm)
				s.invalidate()
			})
			mgBtn("conn-pause-"+c.ID, s.tr("暂停", "Pause"), mgGhost, true, func() {
				_, _ = s.connStore.Pause(c.ID)
				s.invalidate()
			})
			mgBtn("conn-off-"+c.ID, s.tr("断开", "Disconnect"), mgDanger, true, func() {
				_, _ = s.connStore.Disconnect(c.ID)
				s.invalidate()
			})
		case sysmgr.ConnPaused:
			ui.Text(s.tr("已暂停：助理暂时不会调用它。", "Paused: the assistant will not call it.")).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0))
			mgBtn("conn-res-"+c.ID, s.tr("恢复连接", "Resume"), mgOutline, true, func() {
				_, _ = s.connStore.Resume(c.ID)
				s.invalidate()
			})
			mgBtn("conn-off-"+c.ID, s.tr("断开", "Disconnect"), mgDanger, true, func() {
				_, _ = s.connStore.Disconnect(c.ID)
				s.invalidate()
			})
		default:
			ui.Text(s.tr("尚未连接能力清单：连接后默认只读。", "Manifest not connected: connecting starts read-only.")).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0))
			if needsCreds {
				mgBtn("conn-man-on-"+c.ID, s.tr("连接能力清单", "Connect manifest"), mgOutline, true, func() {
					_, _ = s.connStore.Connect(c.ID, nil)
					s.invalidate()
				})
			}
		}
	})
	s.renderConnectorManifestPanel(c, ia)
}

// renderConnectorRow is one connector: its row, and under it (when open) the
// cross-link, config, lifecycle actions and permission manifest.
func (s *Shell) renderConnectorRow(c sysmgr.Connector, cur Settings, ia *consoleIAState) {
	name, desc, link := s.connectorDisplay(c)
	expanded := ia.connExpandedID == c.ID
	on := connectorOn(c, cur)
	glyph, seedName := connectorVisualMeta(c)
	needsCreds := c.ID == "github" || c.ID == "email"

	sgGroupItem("sconn-"+c.ID, s.isSettingHighlighted("connector-"+c.ID), func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(sgInlineX)).Children(func() {
			ui.Row().Key("sconn-open-"+c.ID).Style(
				style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(10), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(name).Children(func() {
				renderConnectorMonogram(curLook(), glyph, seedName)
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(sgTextY)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
						ui.Text(name).Style(style.FontSize(sgTextTitle), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
						switch {
						case on:
							ui.Row().Key("sconn-dot-" + c.ID).Label(s.tr("已连接", "Connected")).Children(func() { sgDot(theme.OkFg, 6) })
						case c.Status == sysmgr.ConnPaused:
							ui.Text(s.tr("已暂停", "Paused")).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
						case c.Status == sysmgr.ConnReauthRequired:
							ui.Text(s.tr("需重新授权", "Reauth required")).Style(style.FontSize(10.5), style.TextColor(theme.TomatoD), style.SingleLine(true))
						}
					})
					ui.Text(consoleExcerpt(desc, 64)).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
			}).OnClick(func() { s.toggleConnectorRow(c, !expanded) })

			switch {
			case expanded:
				mgBtn("conn-exp-"+c.ID, s.tr("收起", "Collapse"), mgGhost, true, func() { s.toggleConnectorRow(c, false) })
			case on || c.Status == sysmgr.ConnPaused:
				mgBtn("conn-exp-"+c.ID, s.tr("管理", "Manage"), mgOutline, true, func() { s.toggleConnectorRow(c, true) })
			case needsCreds:
				// These two connect with credentials: open the config in place.
				mgBtn("conn-on-"+c.ID, s.tr("连接", "Connect"), mgOutline, true, func() { s.toggleConnectorRow(c, true) })
			default:
				lbl := s.tr("连接", "Connect")
				if c.Status == sysmgr.ConnReauthRequired {
					lbl = s.tr("重新授权", "Reconnect")
				}
				mgBtn("conn-on-"+c.ID, lbl, mgOutline, true, func() {
					_, _ = s.connStore.Connect(c.ID, nil)
					ia.connExpandedID = c.ID
					s.viewsSetNotice(s.tr("已以只读模式连接：", "Connected (read-only): ") + name)
				})
			}
		})

		if !expanded {
			return
		}
		if link != "" {
			ui.Row().Key("sconn-link-"+c.ID).Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Text(link).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink3))
				// The chat channel of the same service: 企业微信群推送 ↔ 微信.
				sgLink("sconn-link-go-"+c.ID, s.tr("前往 →", "Open →"), func() {
					s.NavigateToConsoleSetting(setTabChannels, "channel-"+c.ID, "")
				})
			})
		}
		st := extUI(s)
		switch c.ID {
		case "github":
			s.renderGitHubConfigPage(cur, st)
		case "email":
			s.renderEmailConfigPage(cur, st)
		}
		// Lifecycle of the manifest connection.
		ui.Row().Key("sconn-life-"+c.ID).Style(style.Align(style.Center), style.Gap(sgInlineX), style.Wrap(true)).Children(func() {
			permLbl := s.tr("只读", "Read-only")
			if c.Permission == sysmgr.PermReadWrite {
				permLbl = s.tr("分级读写", "Action-scoped")
			}
			switch c.Status {
			case sysmgr.ConnConnected:
				ui.Text(s.tr("当前权限：", "Access: ")+permLbl).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0))
				nextPerm, permBtn := sysmgr.PermReadWrite, s.tr("升为读写", "Allow Write")
				if c.Permission == sysmgr.PermReadWrite {
					nextPerm, permBtn = sysmgr.PermReadOnly, s.tr("切回只读", "Read-only")
				}
				mgBtn("conn-perm-"+c.ID, permBtn, mgOutline, true, func() {
					_, _ = s.connStore.SetPermission(c.ID, nextPerm)
					s.invalidate()
				})
				mgBtn("conn-pause-"+c.ID, s.tr("暂停", "Pause"), mgGhost, true, func() {
					_, _ = s.connStore.Pause(c.ID)
					s.invalidate()
				})
				mgBtn("conn-off-"+c.ID, s.tr("断开", "Disconnect"), mgDanger, true, func() {
					_, _ = s.connStore.Disconnect(c.ID)
					s.invalidate()
				})
			case sysmgr.ConnPaused:
				ui.Text(s.tr("已暂停：助理暂时不会调用它。", "Paused: the assistant will not call it.")).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0))
				mgBtn("conn-res-"+c.ID, s.tr("恢复连接", "Resume"), mgOutline, true, func() {
					_, _ = s.connStore.Resume(c.ID)
					s.invalidate()
				})
				mgBtn("conn-off-"+c.ID, s.tr("断开", "Disconnect"), mgDanger, true, func() {
					_, _ = s.connStore.Disconnect(c.ID)
					s.invalidate()
				})
			default:
				ui.Text(s.tr("尚未连接能力清单：连接后默认只读。", "Manifest not connected: connecting starts read-only.")).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0))
				if needsCreds {
					mgBtn("conn-man-on-"+c.ID, s.tr("连接能力清单", "Connect manifest"), mgOutline, true, func() {
						_, _ = s.connStore.Connect(c.ID, nil)
						s.invalidate()
					})
				}
			}
		})
		s.renderConnectorManifestPanel(c, ia)
	})
}

func (s *Shell) consoleSettingsConnectorsTab() {
	s.renderSettingItem("conn-feishu", s.currentSurfaceHost())
}

// ==================== MCP ====================

func mcpServerMonogram(srv sysmgr.MCPServer) string {
	if srv.Builtin {
		return "LT"
	}
	clean := strings.TrimSpace(srv.Name)
	rs := []rune(clean)
	if len(rs) >= 2 {
		return strings.ToUpper(string(rs[:2]))
	}
	if len(rs) == 1 {
		return strings.ToUpper(string(rs[0]))
	}
	return "MC"
}

const mcpSplitKey = "cset-mcp-split"

// consoleSettingsMCPTab is 设置 → MCP: a toolbar (search + "+ 添加服务器")
// over a 244px Left-List of built-in `lite` and user MCP servers beside a
// Right-Detail inspector (read-only tool catalog for built-in `lite`, full
// switch + exposure + delete controls for user MCP servers).
func (s *Shell) consoleSettingsMCPTab() {
	ia := iaExt(s)
	cardF := s.currentSurfaceFragment()
	pick := s.splitPicker(mcpSplitKey, func(name string) { ia.mcpSelectedName = name })
	ui.Column().Key("c-set-mcp").Style(style.Width(style.Fill), style.Gap(sgCardGap)).Children(func() {
		if !s.splitDetailOpen(mcpSplitKey) {
			ui.Row().Key("c-set-mcp-hd").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(sgInlineX)).Children(func() {
				ui.Row().Key("cset-mcp-search").Style(
					style.Grow(1), style.MinWidth(0), style.MaxWidth(320), style.Height(sgInputH), style.Padding(0, 12), style.Gap(7),
					style.Radius(999), style.Align(style.Center),
					style.Background(curLook().Field), style.BorderWidth(1), style.BorderColor(style.Transparent),
					style.FocusWithin(style.Background(theme.SurfaceLowest), style.BorderColor(curLook().Accent.Primary.Alpha(0.45))),
				).Children(func() {
					ui.Icon(iconSearch).Style(style.FontSize(13.5), style.TextColor(theme.Ink3), style.NoShrink(true))
					s.bindInput("console:mcp:q", &ia.mcpQuery, func(string) { s.invalidate() }).
						Placeholder(s.tr("搜索 MCP", "Search MCP")).Label(s.tr("搜索 MCP", "Search MCP")).
						Key("cset-mcp-q").Style(
						style.Grow(1), style.MinWidth(0), style.FontSize(12.5), style.TextColor(theme.Ink),
						style.Background(style.Transparent), style.BorderWidth(0),
					)
				})
				if !s.isCompactCardViewport() {
					ui.Spacer()
				}
				mgBtn("cset-mcp-add-btn", s.tr("+ 添加服务器", "+ Add Server"), mgPrimary, false, func() {
					ia.mcpAddOpen = true
					ia.mcpAddErr = ""
					s.invalidate()
				})
			})
		}

		if ia.mcpAddOpen {
			s.renderMCPAddForm(ia)
		}

		if s.mcpStore == nil {
			sgCard("c-set-mcp-none", func() {
				ui.Text(s.tr("当前运行环境未启用 MCP 存储。", "MCP store not initialized.")).Style(style.FontSize(sgTextTitle), style.TextColor(theme.Ink3))
			})
			return
		}
		servers, err := s.mcpStore.List()
		if err != nil {
			sgCard("c-set-mcp-err", func() {
				ui.Text(err.Error()).Style(style.FontSize(sgTextTitle), style.TextColor(theme.TomatoD))
			})
			return
		}

		if hl := ia.highlightSettingID; strings.HasPrefix(hl, "mcp-") && ia.mcpSeenHL != hl {
			ia.mcpSelectedName = strings.TrimPrefix(hl, "mcp-")
		}
		ia.mcpSeenHL = ia.highlightSettingID

		q := strings.ToLower(strings.TrimSpace(ia.mcpQuery))
		var matched []sysmgr.MCPServer
		for _, srv := range servers {
			if q != "" && !strings.Contains(strings.ToLower(srv.Name+" "+srv.TransportSummary()+" "+srv.Description), q) {
				continue
			}
			matched = append(matched, srv)
		}
		if len(matched) == 0 {
			s.splitItemGone(mcpSplitKey)
			sgCard("c-set-mcp-empty", func() {
				msg := s.tr("还没有 MCP 服务，点击右上角添加。", "No MCP servers yet. Add one above.")
				if q != "" {
					msg = s.tr("没有匹配的 MCP 服务。", "No MCP server matches.")
				}
				ui.Text(msg).Style(style.FontSize(sgTextTitle), style.TextColor(theme.Ink3))
			})
			return
		}

		selName := s.cardLocalField("sel:"+mcpSplitKey, ia.mcpSelectedName)
		var sel *sysmgr.MCPServer
		for i := range matched {
			if matched[i].Name == selName {
				sel = &matched[i]
				break
			}
		}
		if sel == nil {
			sel = &matched[0]
			if cardF == nil {
				ia.mcpSelectedName = sel.Name
			} else {
				s.splitItemGone(mcpSplitKey)
			}
		}

		hl := s.isSettingHighlighted("mcp-list") || s.isSettingHighlighted("mcp-"+sel.Name)
		sgResponsiveSplitLayout(s, mcpSplitKey, sel.Name, nil, hl, func() {
			unpicked := s.splitListUnpicked(mcpSplitKey)
			hasBuiltin, hasExternal := false, false
			for _, srv := range matched {
				if srv.Builtin {
					hasBuiltin = true
				} else {
					hasExternal = true
				}
			}
			if hasBuiltin {
				sgSplitGroupLabel("cset-mcp-cap-bi", s.tr("内置", "Built-in"))
				for _, srv := range matched {
					if !srv.Builtin {
						continue
					}
					srv := srv
					sgSplitCompactRow(
						"cset-mcp-nav-"+srv.Name,
						mcpServerMonogram(srv),
						srv.Name,
						s.tr("内置 · 运行中", "Built-in · Running"),
						sel.Name == srv.Name && !unpicked,
						true, theme.OkFg, s.tr("运行中", "Running"),
						func() { pick(srv.Name) },
					)
				}
			}
			if hasExternal {
				sgSplitGroupLabel("cset-mcp-cap-ext", s.tr("外部服务", "External"))
				for _, srv := range matched {
					if srv.Builtin {
						continue
					}
					srv := srv
					en := srv.IsEnabled()
					tip := srv.TransportSummary()
					sgSplitCompactRow(
						"cset-mcp-nav-"+srv.Name,
						mcpServerMonogram(srv),
						srv.Name,
						tip,
						sel.Name == srv.Name && !unpicked,
						en, theme.OkFg, s.tr("运行中", "Running"),
						func() { pick(srv.Name) },
					)
				}
			}
		}, func() {
			s.renderMCPServerDetailPane(*sel, ia)
		})
	})
}

// renderMCPAddForm is the dialog "+ 添加服务器" opens: name, command or URL,
// and the exposure the server starts with.
func (s *Shell) renderMCPAddForm(ia *consoleIAState) {
	nameSig := s.strSig("console:mcp:name", &ia.mcpAddName)
	targetSig := s.strSig("console:mcp:target", &ia.mcpAddTarget)
	pick := s.splitPicker(mcpSplitKey, func(name string) { ia.mcpSelectedName = name })
	closeForm := func() {
		ia.mcpAddOpen = false
		ia.mcpAddErr = ""
		s.invalidate()
	}
	s.consoleModalDialog("cset-mcp-form", s.tr("添加 MCP 服务器", "Add an MCP Server"),
		s.tr("填写启动命令或 https 地址，保存后立即加载。", "A command or an https URL. It loads as soon as it is saved."),
		480, closeForm, func() {
			if ia.mcpAddErr != "" {
				ui.Text(ia.mcpAddErr).Style(style.FontSize(sgTextDesc), style.TextColor(theme.TomatoD))
			}
			s.bindInput("console:mcp:name", &ia.mcpAddName, nil).
				Placeholder(s.tr("名称，如 figma-dev", "Name, e.g. github")).
				Key("cset-mcp-name").Style(style.Width(style.Fill), sgInputStyle())
			s.bindInput("console:mcp:target", &ia.mcpAddTarget, nil).
				Placeholder(s.tr("命令或 https://… 地址", "Command or https://… URL")).
				Key("cset-mcp-target").Style(style.Width(style.Fill), sgInputStyle())
			save := func() {
				if s.mcpStore == nil {
					return
				}
				n := strings.TrimSpace(nameSig.Peek())
				tgt := strings.TrimSpace(targetSig.Peek())
				if n == "" || tgt == "" {
					ia.mcpAddErr = s.tr("请填写名称与地址/命令", "Name and target are required")
					s.invalidate()
					return
				}
				srv := buildMCPServer(n, tgt, ia.mcpAddExpIdx)
				if err := s.mcpStore.Upsert(srv); err != nil {
					ia.mcpAddErr = err.Error()
					s.invalidate()
					return
				}
				ia.mcpAddOpen = false
				ia.mcpAddErr = ""
				pick(srv.Name)
				s.setStr("console:mcp:name", &ia.mcpAddName, "")
				s.setStr("console:mcp:target", &ia.mcpAddTarget, "")
				s.recordSettingTouch("mcp-list")
				s.reloadAgentAsync(s.tr("已保存 MCP 服务：", "Saved MCP server: ") + srv.Name)
			}
			ui.Row().Style(style.Gap(sgInlineX), style.Align(style.Center), style.Wrap(true)).Children(func() {
				ui.Text(s.tr("暴露策略", "Exposure")).Style(style.FontSize(sgTextDesc), style.FontWeight(500), style.TextColor(theme.Ink2))
				tabs := make([]sgTab, 0, len(sysmgr.Exposures))
				active := ""
				for idx, exp := range sysmgr.Exposures {
					short, desc, _, _ := s.mcpExposureMeta(exp)
					tabs = append(tabs, sgTab{ID: exp, Label: short, Tip: desc})
					if idx == ia.mcpAddExpIdx {
						active = exp
					}
				}
				sgTabStrip("cset-mcp-add-exp", tabs, active, false, func(id string) {
					for idx, exp := range sysmgr.Exposures {
						if exp == id {
							ia.mcpAddExpIdx = idx
						}
					}
					s.invalidate()
				})
			})
			modalFooter(func() {
				mgBtn("cset-mcp-cancel", s.tr("取消", "Cancel"), mgOutline, false, closeForm)
				mgBtn("cset-mcp-save", s.tr("保存", "Save"), mgPrimary, false, save)
			})
		})
}

// renderMCPServerDetailPane renders the Right-Detail pane for the selected MCP server.
func (s *Shell) renderMCPServerDetailPane(srv sysmgr.MCPServer, ia *consoleIAState) {
	lk := curLook()
	enabled := srv.IsEnabled()
	removed := s.splitResetter(mcpSplitKey, func() { ia.mcpSelectedName = "lite" })

	ui.Row().Key("cset-mcp-det-hd-"+srv.Name).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
		ui.Text(srv.Name).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
		if srv.Builtin {
			sgChip(s.tr("内置 · 不可修改", "Built-in · Read-only"), theme.SurfaceContainer, theme.Ink2)
		}
		stLbl, stCol := s.tr("已停用", "Off"), theme.Ink3
		if enabled {
			stLbl, stCol = s.tr("运行中", "On"), theme.OkFg
		}
		ui.Row().Key("cset-mcp-st-"+srv.Name).Style(style.Align(style.Center), style.Gap(5), style.NoShrink(true)).Children(func() {
			sgDot(stCol, 6)
			ui.Text(stLbl).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink2), style.SingleLine(true))
		})
		ui.Spacer()
		if !srv.Builtin {
			sgSwitch("cset-mcp-en-"+srv.Name, s.tr("启用 ", "Enable ")+srv.Name, enabled, func() {
				_ = s.mcpStore.SetEnabled(srv.Name, !enabled)
				s.recordSettingTouch("mcp-" + srv.Name)
				s.reloadAgentAsync(s.tr("已更新 MCP 状态：", "Updated MCP: ") + srv.Name)
			})
			mgBtn("cset-mcp-del-"+srv.Name, s.tr("删除", "Delete"), mgDanger, true, func() {
				if err := s.mcpStore.Delete(srv.Name); err != nil {
					s.viewsSetNotice(err.Error())
					return
				}
				removed()
				s.reloadAgentAsync(s.tr("已移除 MCP 服务：", "Removed MCP server: ") + srv.Name)
			})
		}
	})

	ui.Box().Key("cset-mcp-tr-"+srv.Name).Style(
		style.Width(style.Fill), style.Padding(8, 12), style.Radius(lk.RInner), style.Background(lk.TonalBg),
	).Children(func() {
		ui.Text(srv.TransportSummary()).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink2), style.SingleLine(true))
	})

	if srv.Builtin {
		ui.Text(s.tr(
			"Agent Lite 进程内原生 MCP 服务（零端口内存管道），为助理提供待办、日程、动态、项目、工作室与桌面交互工具。内置服务默认直连常驻，无需配置且不可修改。",
			"In-process native MCP server (zero-socket memory pipe) powering Todos, Calendar, Feed, Projects, Studio and UI tools. Always on and read-only.",
		)).Style(style.FontSize(sgTextDesc), style.LineHeight(1.5), style.TextColor(theme.Ink2))

		tools := mcpserver.Tools()
		sgRuleLine()
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("内置工具目录（%d）", "Built-in Tools (%d)"), len(tools))).Style(
				style.FontSize(sgTextCap), style.FontWeight(600), style.TextColor(theme.Ink2),
			)
			ui.Spacer()
			ui.Text(s.tr("只读预览", "Read-only")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		})
		if len(tools) == 0 {
			ui.Text(s.tr("会话启动后自动挂载内置工具列表。", "Built-in tools mount automatically when the runtime starts.")).
				Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink3))
			return
		}
		ui.Column().Key("cset-mcp-lite-tools").Style(
			style.Width(style.Fill), style.Padding(10, 12), style.Radius(lk.RInner), style.Gap(8),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(lk.Divider),
		).Children(func() {
			for i, tl := range tools {
				if i > 0 {
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(lk.Divider))
				}
				ui.Column().Key("cset-mcp-lt-"+tl.Name).Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
						ui.Text(tl.Name).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink))
						if tl.Confirm {
							sgChip(s.tr("需确认", "Confirm"), theme.WaitBg, theme.WaitFg)
						}
					})
					if strings.TrimSpace(tl.Desc) != "" {
						ui.Text(oneLine(tl.Desc, 110)).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					}
				})
			}
		})
		return
	}

	if strings.TrimSpace(srv.Description) != "" {
		ui.Text(srv.Description).Style(style.FontSize(sgTextDesc), style.LineHeight(1.45), style.TextColor(theme.Ink2))
	}

	sgRuleLine()

	ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
		cur := srv.EffectiveExposure()
		_, desc, _, _ := s.mcpExposureMeta(cur)
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(s.tr("暴露策略", "Exposure")).Style(style.FontSize(sgTextCap), style.FontWeight(600), style.TextColor(theme.Ink2))
			ui.Text("· " + desc).Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink3), style.SingleLine(true))
		})
		tabs := make([]sgTab, 0, len(sysmgr.Exposures))
		for _, exp := range sysmgr.Exposures {
			short, eDesc, _, _ := s.mcpExposureMeta(exp)
			tabs = append(tabs, sgTab{ID: exp, Label: short, A11y: srv.Name + " " + short, Tip: eDesc})
		}
		sgTabStrip("cset-mcp-exp-"+srv.Name, tabs, cur, false, func(exp string) {
			_ = s.mcpStore.SetExposure(srv.Name, exp)
			s.recordSettingTouch("mcp-" + srv.Name)
			short, _, _, _ := s.mcpExposureMeta(exp)
			s.reloadAgentAsync(fmt.Sprintf("%s → %s", srv.Name, short))
		})
	})
}

// ==================== 开发者: extension slots ====================

// consoleDeveloperSlotsCard is the developer-owned slot registry and the
// X-Ray toggle that outlines the slots on every page.
func (s *Shell) consoleDeveloperSlotsCard() {
	s.consoleCard("c-set-slots", func() {
		lk := curLook()
		ui.Row().Style(style.Align(style.Center), style.Gap(sgRowGapX)).Children(func() {
			sgRowText(s.tr("开发者扩展边界", "Developer Extension Slots"), s.tr("仅供研发对照的槽位注册表与页面透视开关。", "Slot registry & X-Ray inspector for developers."))
			xrayLbl := s.tr("扩展边界透视", "X-Ray Slot Highlight")
			v := mgOutline
			if s.console.xrayMode {
				v = mgPrimary
			}
			mgIconBtn("set-xray-toggle", xrayLbl, lucide.ScanEye(), v, false, func() {
				s.console.xrayMode = !s.console.xrayMode
				if s.console.xrayMode {
					s.consoleToast(s.tr("已开启架构透视 · 虚线标出业务扩展槽位", "X-Ray enabled · extension slots highlighted"))
				} else {
					s.consoleToast(s.tr("已关闭架构透视", "X-Ray disabled"))
				}
				s.invalidate()
			})
		})
		slots := []struct{ id, desc string }{
			{"project.businessPanel", s.tr("项目详情业务面板槽（产品研发 / 客户交付 / 增长与内容 / 通用底座）", "Domain-specific Project Detail panel")},
			{"files.businessFolders", s.tr("文件空间业务指引目录槽（给人看的上传指引 + 给 Agent 看的调用约束）", "Guided folders in File Space")},
			{"workbench.artifactViewer", s.tr("工作台右侧分屏产物与 Diff 预览槽", "Workbench right split-pane viewer")},
			{"chat.actionCard", s.tr("高风险动作确认卡槽（串联审批门）", "High-risk action confirmation gate")},
			{"domain.registry", s.tr("业务模块注册与启停边界（控制项目与文件空间的挂载可见性）", "Domain module enable/disable registry")},
		}
		s.consoleList("set-slots-list", len(slots), func(i int) {
			sl := slots[i]
			s.consoleRow("sl-"+sl.id, nil, func() {
				ui.Text(sl.id).Style(style.Width(196), style.Font(mono), style.FontSize(lk.Type.Caption+0.5), style.FontWeight(600), style.TextColor(theme.Ink), style.NoShrink(true))
				ui.Text(sl.desc).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0))
			})
		})
	})
}
