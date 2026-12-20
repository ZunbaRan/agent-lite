package shell

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/imbridge"
	"agentlite/internal/launchd"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// ==================== MERGE-SAFE PER-SHELL CHANNELS & DREAMS STATE ====================

type channelsDreamsState struct {
	loaded bool

	// Feishu Bot form drafts
	feishuEnabled    bool
	feishuWebhook    string
	feishuListenAddr string
	feishuAppID      string
	feishuAppSecret  string
	feishuVerifyTok  string
	feishuAdvanced   bool
	feishuTesting    bool
	feishuFeedback   string
	feishuErr        bool

	// A2A pairing token draft
	a2aTokenDraft string

	// macOS launchd status cache (avoid forking launchctl on every render frame)
	launchdPlistDir  string // optional override for tests; empty => ~/Library/LaunchAgents
	launchdChecked   bool
	launchdBusy      bool
	launchdStatus    launchd.AgentStatus
	launchdFeedback  string
	launchdErr       bool

	// Safe Memory Dreams UI state
	dreamBusy       bool
	dreamFeedback   string
	dreamErr        bool
	dreamExpandedID string

	// Master-Detail navigation state ("feishu" | "launchd" | "a2a" | "dreams")
	selectedItem      string
	lastHighlightedID string
}

var (
	chDreamsMu  sync.Mutex
	chDreamsMap = map[*Shell]*channelsDreamsState{}
)

func chDreamsExt(s *Shell) *channelsDreamsState {
	chDreamsMu.Lock()
	defer chDreamsMu.Unlock()
	st, ok := chDreamsMap[s]
	if !ok {
		st = &channelsDreamsState{}
		chDreamsMap[s] = st
	}
	return st
}

// ==================== FEISHU BRIDGE LIFECYCLE ====================

// initFeishuBridge starts the Feishu inbound HTTP bridge on startup when enabled
// and ListenAddr is configured in Settings.
func (s *Shell) initFeishuBridge() {
	if s.settings == nil {
		return
	}
	cfg := s.settings.get().Feishu
	if !cfg.Enabled || strings.TrimSpace(cfg.ListenAddr) == "" {
		return
	}
	if err := s.applyFeishuConfig(cfg, false); err != nil {
		s.toast(s.tr("飞书桥接启动失败：", "Feishu bridge failed to start: ") + err.Error())
	}
}

// stopFeishuBridge shuts down the active FeishuBridge cleanly on quit or disable.
func (s *Shell) stopFeishuBridge() {
	s.feishuMu.Lock()
	br := s.feishuBridge
	cancel := s.feishuCancel
	s.feishuBridge = nil
	s.feishuCancel = nil
	s.feishuMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if br != nil {
		_ = br.Close()
	}
}

// feishuBridgeStatus returns the current runtime status snapshot of the Feishu bridge.
func (s *Shell) feishuBridgeStatus() imbridge.BridgeStatus {
	s.feishuMu.Lock()
	br := s.feishuBridge
	s.feishuMu.Unlock()
	if br == nil {
		addr := ""
		if s.settings != nil {
			addr = strings.TrimSpace(s.settings.get().Feishu.ListenAddr)
		}
		return imbridge.BridgeStatus{Running: false, ListenAddr: addr}
	}
	return br.Status()
}

// applyFeishuConfig persists cfg (when save==true) and starts or stops FeishuBridge accordingly.
func (s *Shell) applyFeishuConfig(cfg imbridge.FeishuConfig, save bool) error {
	cfg.WebhookURL = strings.TrimSpace(cfg.WebhookURL)
	cfg.ListenAddr = strings.TrimSpace(cfg.ListenAddr)
	cfg.AppID = strings.TrimSpace(cfg.AppID)
	cfg.AppSecret = strings.TrimSpace(cfg.AppSecret)
	cfg.VerificationToken = strings.TrimSpace(cfg.VerificationToken)
	if cfg.Enabled && cfg.ListenAddr == "" {
		cfg.ListenAddr = imbridge.DefaultListenAddr
	}

	if save && s.settings != nil {
		s.settings.update(func(x *Settings) {
			x.Feishu = cfg
		})
	}

	// Restart cleanly on every config change.
	s.stopFeishuBridge()

	if !cfg.Enabled || cfg.ListenAddr == "" {
		s.invalidate()
		return nil
	}

	br := imbridge.NewFeishuBridge(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	if err := br.Start(ctx, func(msg imbridge.InboundMessage) {
		s.handleIncomingFeishuMessage(msg)
	}); err != nil {
		cancel()
		s.invalidate()
		return err
	}

	s.feishuMu.Lock()
	s.feishuBridge = br
	s.feishuCancel = cancel
	s.feishuMu.Unlock()
	s.invalidate()
	return nil
}

// handleIncomingFeishuMessage routes an inbound Feishu bot message into the
// unified Inbox so it appears immediately in both "需要我" and "待办 / 收件箱".
func (s *Shell) handleIncomingFeishuMessage(msg imbridge.InboundMessage) {
	if s.data == nil || s.data.Inbox == nil {
		return
	}
	sender := strings.TrimSpace(msg.SenderOpenID)
	if sender == "" {
		sender = s.tr("飞书用户", "Feishu User")
	}
	title := oneLine(msg.Text, 56)
	if title == "" {
		title = s.tr("来自飞书的新消息", "New Feishu message")
	}
	extID := strings.TrimSpace(msg.MessageID)
	if extID == "" {
		extID = strings.TrimSpace(msg.EventID)
	}
	if extID != "" {
		extID = "feishu:" + extID
	}
	src := s.tr("飞书 Bot", "Feishu Bot")
	if msg.ChatID != "" {
		src = fmt.Sprintf("%s · %s", src, msg.ChatID)
	}
	body := msg.Text
	if guardErr := msg.GuardScheduleCommand(); guardErr != nil {
		body = "[BLOCKED: " + guardErr.Error() + "]\n\n" + body
	}
	_, err := s.data.Inbox.Add(apps.NewInboxItem{
		ExternalID:  extID,
		Kind:        apps.InboxTriage,
		Title:       title,
		Body:        body,
		Source:      src,
		FromAgentID: sender,
		FromName:    sender,
		ThreadID:    msg.ChatID,
		MessageKind: "chat",
	})
	if err == nil {
		s.onMain(func() {
			s.consoleToast(s.tr("收到飞书消息，已加入「需要我」与收件箱", "Feishu message routed to My Attention & Inbox"))
			s.invalidate()
		})
	}
}

// ==================== A2A PAIRING TOKEN HELPERS ====================

func generatePairingToken() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("agl-%d", time.Now().UnixNano())
	}
	return "agl-" + hex.EncodeToString(b[:])
}

func (s *Shell) setA2APairingToken(tok string) {
	tok = strings.TrimSpace(tok)
	if s.settings != nil {
		s.settings.update(func(x *Settings) {
			x.A2APairingToken = tok
		})
	}
	if s.a2aNode != nil {
		s.a2aNode.SetPairingToken(tok)
	}
	s.invalidate()
}

// ==================== LAUNCHD HELPERS ====================

func (s *Shell) refreshLaunchdStatusSync(checkLaunchctl bool) launchd.AgentStatus {
	cd := chDreamsExt(s)
	st := launchd.Status(cd.launchdPlistDir, launchd.DefaultLabel, checkLaunchctl)
	cd.launchdStatus = st
	cd.launchdChecked = true
	return st
}

func (s *Shell) launchdLogPath() string {
	if s.dir != nil && s.dir.Path() != "" {
		return filepath.Join(s.dir.Path(), "launchd.log")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".agent_lite", "launchd.log")
	}
	return ""
}

// ==================== SETTINGS TAB: CHANNELS, DAEMON, A2A TOKEN & DREAMS ====================

func (s *Shell) ensureChannelsDreamsLoaded() *channelsDreamsState {
	cd := chDreamsExt(s)
	if !cd.loaded {
		cd.loaded = true
		st := Settings{}
		if s.settings != nil {
			st = s.settings.get()
		}
		cd.feishuEnabled = st.Feishu.Enabled
		listenAddr := strings.TrimSpace(st.Feishu.ListenAddr)
		if listenAddr == "" {
			listenAddr = imbridge.DefaultListenAddr
		}
		s.setStr("ch:feishu:webhook", &cd.feishuWebhook, st.Feishu.WebhookURL)
		s.setStr("ch:feishu:listen", &cd.feishuListenAddr, listenAddr)
		s.setStr("ch:feishu:appid", &cd.feishuAppID, st.Feishu.AppID)
		s.setStr("ch:feishu:secret", &cd.feishuAppSecret, st.Feishu.AppSecret)
		s.setStr("ch:feishu:vtok", &cd.feishuVerifyTok, st.Feishu.VerificationToken)
		s.setStr("ch:a2a:token", &cd.a2aTokenDraft, st.A2APairingToken)
	}
	if !cd.launchdChecked {
		// In headless test mode (s.panel == nil) avoid shelling out to launchctl;
		// in live macOS app perform a real launchctl status check.
		s.refreshLaunchdStatusSync(s.panel != nil)
	}
	return cd
}

const (
	chItemFeishu  = "feishu"
	chItemLaunchd = "launchd"
	chItemA2A     = "a2a"
	chItemDreams  = "dreams"
)

// useMasterDetailLayout reports whether the active surface is wide enough for
// a left-list / right-detail split (standard Board and wide surfaces). Compact
// widths and narrow floating cards degrade cleanly to stacked top-selector + detail.
func (s *Shell) useMasterDetailLayout(lk theme.Look) bool {
	if lk.Density == theme.DensityCompact {
		return false
	}
	if s.currentSurfaceHost() == HostFloatingCard {
		return lk.Density == theme.DensityExpanded || lk.Density == theme.DensityWide
	}
	return lk.Host != theme.HostCard && lk.Host != theme.HostBoardSlot
}

type channelNavItem struct {
	id          string
	icon        *ui.SVG
	title       string
	shortTitle  string
	statusText  string
	dotColor    style.Color
	statusColor style.Color
}

func (s *Shell) consoleSettingsChannelsDreamsTab() {
	cd := s.ensureChannelsDreamsLoaded()
	lk := curLook()

	// Honor deep-link / portal highlight targeting "channels-launchd"
	curHL := iaExt(s).highlightSettingID
	if curHL == "channels-launchd" && cd.lastHighlightedID != curHL {
		cd.selectedItem = chItemLaunchd
		cd.lastHighlightedID = curHL
	} else if curHL == "" {
		cd.lastHighlightedID = ""
	}

	switch cd.selectedItem {
	case chItemFeishu, chItemLaunchd, chItemA2A, chItemDreams:
	default:
		cd.selectedItem = chItemFeishu
	}

	// Snapshot live statuses for left-list indicators
	feishuSt := s.feishuBridgeStatus()
	feishuStatusText := s.tr("未启用", "Stopped")
	feishuDot, feishuStatusFg := theme.Ink3, theme.Ink3
	if feishuSt.Running {
		feishuStatusText = s.tr("运行中", "Running")
		feishuDot, feishuStatusFg = theme.OkFg, theme.OkFg
	}

	ldSt := cd.launchdStatus
	ldStatusText := s.tr("未安装", "Not Installed")
	ldDot, ldStatusFg := theme.Ink3, theme.Ink3
	switch {
	case ldSt.Installed && ldSt.Loaded:
		ldStatusText = s.tr("运行中", "Loaded")
		ldDot, ldStatusFg = theme.OkFg, theme.OkFg
	case ldSt.Installed:
		ldStatusText = s.tr("已安装", "Installed")
		ldDot, ldStatusFg = theme.WaitFg, theme.WaitFg
	}

	savedTok := ""
	if s.settings != nil {
		savedTok = strings.TrimSpace(s.settings.get().A2APairingToken)
	}
	a2aStatusText := s.tr("未设密钥", "No Token")
	a2aDot, a2aStatusFg := theme.Ink3, theme.Ink3
	if savedTok != "" {
		a2aStatusText = s.tr("已开启鉴权", "Enforced")
		a2aDot, a2aStatusFg = theme.OkFg, theme.OkFg
	}

	pendingDreams, appliedDreams := 0, 0
	if s.mem != nil {
		if list, err := s.mem.ListDreamProposals(); err == nil {
			for _, p := range list {
				switch p.Status {
				case memory.DreamStatusPending:
					pendingDreams++
				case memory.DreamStatusApplied:
					appliedDreams++
				}
			}
		}
	}
	dreamsStatusText := s.tr("就绪", "Ready")
	dreamsDot, dreamsStatusFg := theme.Ink3, theme.Ink3
	if pendingDreams > 0 {
		dreamsStatusText = fmt.Sprintf(s.tr("待审 %d 份", "%d Pending"), pendingDreams)
		dreamsDot, dreamsStatusFg = lk.Accent.Primary, lk.Accent.Primary
	} else if appliedDreams > 0 {
		dreamsStatusText = fmt.Sprintf(s.tr("已应用 %d 份", "%d Applied"), appliedDreams)
		dreamsDot, dreamsStatusFg = theme.OkFg, theme.OkFg
	}

	items := []channelNavItem{
		{
			id:          chItemFeishu,
			icon:        lucide.Webhook(),
			title:       s.tr("飞书 Bot 渠道桥接", "Feishu Bot Channel Bridge"),
			shortTitle:  s.tr("飞书 Bot 渠道桥接", "Feishu Bot"),
			statusText:  feishuStatusText,
			dotColor:    feishuDot,
			statusColor: feishuStatusFg,
		},
		{
			id:          chItemLaunchd,
			icon:        lucide.Activity(),
			title:       s.tr("macOS 后台常驻守护 (launchd)", "macOS Background Daemon (launchd)"),
			shortTitle:  s.tr("macOS 后台常驻守护", "macOS Daemon"),
			statusText:  ldStatusText,
			dotColor:    ldDot,
			statusColor: ldStatusFg,
		},
		{
			id:          chItemA2A,
			icon:        lucide.Lock(),
			title:       s.tr("局域网 A2A 配对密钥", "LAN A2A Pairing Token"),
			shortTitle:  s.tr("局域网 A2A 配对密钥", "A2A Token"),
			statusText:  a2aStatusText,
			dotColor:    a2aDot,
			statusColor: a2aStatusFg,
		},
		{
			id:          chItemDreams,
			icon:        lucide.Sparkles(),
			title:       s.tr("Safe Memory Dreams · 记忆整理审阅", "Safe Memory Dreams"),
			shortTitle:  s.tr("Safe Memory Dreams", "Memory Dreams"),
			statusText:  dreamsStatusText,
			dotColor:    dreamsDot,
			statusColor: dreamsStatusFg,
		},
	}

	renderDetail := func() {
		switch cd.selectedItem {
		case chItemLaunchd:
			s.consoleLaunchdCard(cd)
		case chItemA2A:
			s.consoleA2APairingCard(cd)
		case chItemDreams:
			s.consoleMemoryDreamsCard(cd)
		default:
			s.consoleFeishuCard(cd)
		}
	}

	if s.useMasterDetailLayout(lk) {
		ui.Row().Key("c-set-ch-split").Style(
			style.Width(style.Fill), style.MinWidth(0), style.Gap(16), style.Align(style.Stretch),
		).Children(func() {
			// Left Master List Pane (fixed 236px, single adaptive lk.Tile container)
			ui.Column().Key("c-set-ch-master").Style(
				style.Width(236), style.NoShrink(true),
				style.Padding(12, 10), style.Radius(lk.ROuter), style.Gap(4),
				style.Background(lk.Tile), style.BorderWidth(lk.TileBorderW), style.BorderColor(lk.TileBorder),
			).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Padding(2, 8, 6, 8), style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Text(s.tr("渠道与后台服务", "Channels & Services")).Style(
						style.FontSize(lk.Type.Caption), style.FontWeight(600), style.TextColor(theme.Ink3),
						style.Grow(1), style.MinWidth(0), style.SingleLine(true),
					)
					ui.Text(fmt.Sprintf("%d", len(items))).Style(
						style.FontSize(lk.Type.Caption), style.FontWeight(500), style.TextColor(theme.Ink3), style.NoShrink(true),
					)
				})

				for _, it := range items {
					it := it
					act := cd.selectedItem == it.id
					bg, hoverBg := style.Transparent, lk.RowHover
					fg, iconFg, fw := theme.Ink, theme.Ink3, style.Weight(500)
					barCol := style.Transparent
					if act {
						bg, hoverBg = lk.SelBg, lk.SelBg
						fg, iconFg, fw = lk.SelFg, lk.Accent.Primary, style.Weight(600)
						barCol = lk.Accent.Primary
					}
					ui.Row().Key("ch-nav-"+it.id).Style(
						style.Width(style.Fill), style.MinWidth(0), style.Padding(9, 10, 9, 6),
						style.Radius(lk.RInner), style.Gap(8), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(hoverBg)),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(it.title).Children(func() {
						ui.Box().Style(
							style.Width(3), style.Height(24), style.Radius(999),
							style.Background(barCol), style.NoShrink(true),
						)
						ui.Icon(it.icon).Style(style.FontSize(14), style.TextColor(iconFg), style.NoShrink(true))
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
							ui.Text(it.title).Style(
								style.FontSize(12.5), style.LineHeight(1.3), style.FontWeight(fw), style.TextColor(fg),
							)
							ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
								ui.Box().Style(
									style.Width(6), style.Height(6), style.Radius(3),
									style.Background(it.dotColor), style.NoShrink(true),
								)
								ui.Text(it.statusText).Style(
									style.FontSize(lk.Type.Caption), style.FontWeight(500),
									style.TextColor(it.statusColor), style.SingleLine(true),
								)
							})
						})
					}).OnClick(func() {
						cd.selectedItem = it.id
						s.invalidate()
					})
				}
			})

			// Right Detail Pane (Grow(1), MinWidth(0))
			ui.Column().Key("c-set-ch-detail").Style(
				style.Grow(1), style.MinWidth(0), style.Gap(12),
			).Children(func() {
				renderDetail()
			})
		})
		return
	}

	// Compact / narrow floating card fallback: top wrapping selector bar + bottom detail
	ui.Column().Key("c-set-ch-compact").Style(
		style.Width(style.Fill), style.MinWidth(0), style.Gap(12),
	).Children(func() {
		s.consoleCard("c-set-ch-compact-nav", func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
				for _, it := range items {
					it := it
					act := cd.selectedItem == it.id
					bg, hoverBg := lk.TonalBg, lk.RowHover
					fg, fw := theme.Ink2, style.Weight(500)
					if act {
						bg, hoverBg = lk.SelBg, lk.SelBg
						fg, fw = lk.SelFg, style.Weight(600)
					}
					ui.Row().Key("ch-cnav-"+it.id).Style(
						style.Padding(6, 10), style.Radius(999), style.Gap(6), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(hoverBg)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(it.title).Children(func() {
						ui.Box().Style(
							style.Width(6), style.Height(6), style.Radius(3),
							style.Background(it.dotColor), style.NoShrink(true),
						)
						ui.Text(it.shortTitle).Style(
							style.FontSize(lk.Type.Meta), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true),
						)
					}).OnClick(func() {
						cd.selectedItem = it.id
						s.invalidate()
					})
				}
			})
		})
		renderDetail()
	})
}

// 1. Feishu Bot Channel Card (internal/imbridge)
func (s *Shell) consoleFeishuCard(cd *channelsDreamsState) {
	status := s.feishuBridgeStatus()
	lk := curLook()

	readFormCfg := func(enabled bool) imbridge.FeishuConfig {
		return imbridge.FeishuConfig{
			Enabled:           enabled,
			WebhookURL:        strings.TrimSpace(s.strSig("ch:feishu:webhook", &cd.feishuWebhook).Peek()),
			ListenAddr:        strings.TrimSpace(s.strSig("ch:feishu:listen", &cd.feishuListenAddr).Peek()),
			AppID:             strings.TrimSpace(s.strSig("ch:feishu:appid", &cd.feishuAppID).Peek()),
			AppSecret:         strings.TrimSpace(s.strSig("ch:feishu:secret", &cd.feishuAppSecret).Peek()),
			VerificationToken: strings.TrimSpace(s.strSig("ch:feishu:vtok", &cd.feishuVerifyTok).Peek()),
		}
	}

	saveAndApply := func(enabled bool) {
		cfg := readFormCfg(enabled)
		cd.feishuEnabled = cfg.Enabled
		if cfg.Enabled && cfg.ListenAddr == "" {
			cfg.ListenAddr = imbridge.DefaultListenAddr
			s.setStr("ch:feishu:listen", &cd.feishuListenAddr, cfg.ListenAddr)
		}
		if err := s.applyFeishuConfig(cfg, true); err != nil {
			cd.feishuErr = true
			cd.feishuFeedback = s.tr("启动失败：", "Start failed: ") + err.Error()
		} else if cfg.Enabled {
			cd.feishuErr = false
			cd.feishuFeedback = s.tr("飞书桥接已启用并监听 ", "Feishu bridge active on ") + s.feishuBridgeStatus().ListenAddr
		} else {
			cd.feishuErr = false
			cd.feishuFeedback = s.tr("已保存配置（飞书监听已停止）", "Saved (Feishu listener stopped)")
		}
		s.invalidate()
	}

	s.consoleCard("c-set-feishu", func() {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(3)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
					ui.Text(s.tr("飞书 Bot 渠道桥接", "Feishu Bot Channel Bridge")).Style(
						style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					if status.Running {
						s.consolePill(s.tr("运行中 · ", "Running · ")+status.ListenAddr, theme.OkBg, theme.OkFg)
					} else {
						s.consolePill(s.tr("未启用", "Stopped"), lk.TonalBg, theme.Ink3)
					}
				})
				ui.Text(s.tr("通过自定义 Webhook 推送测试/提醒，并监听飞书事件回调直接路由至「需要我」与收件箱。", "Send alerts via Webhook and route inbound Feishu events straight into My Attention & Inbox.")).Style(
					style.FontSize(lk.Type.Meta), style.LineHeight(1.45), style.TextColor(theme.Ink3),
				)
			})
			s.consoleToggleSwitch("feishu-enable-tog", s.tr("启用飞书桥接", "Enable Feishu Bridge"), cd.feishuEnabled, func() {
				saveAndApply(!cd.feishuEnabled)
			})
		})

		// Primary fields: stacked label + full-width input to prevent any horizontal clipping
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(10)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
				ui.Text("Webhook URL").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				s.bindInput("ch:feishu:webhook", &cd.feishuWebhook, nil).
					Placeholder("https://open.feishu.cn/open-apis/bot/v2/hook/...").
					Key("feishu-webhook-in").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
			})
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
				ui.Text(s.tr("回调监听地址", "Listen Addr")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
					s.bindInput("ch:feishu:listen", &cd.feishuListenAddr, nil).
						Placeholder(imbridge.DefaultListenAddr).
						Key("feishu-listen-in").Style(style.Grow(1), style.MinWidth(140), s.consoleInputStyle())
					advLbl := s.tr("OpenAPI 凭据 ▾", "OpenAPI ▾")
					if cd.feishuAdvanced {
						advLbl = s.tr("收起凭据 ▴", "Hide ▴")
					}
					s.consoleQuietBtn("feishu-adv-btn", advLbl, func() {
						cd.feishuAdvanced = !cd.feishuAdvanced
						s.invalidate()
					})
				})
			})
		})

		// Optional AppID / AppSecret / VerificationToken (compact tonal sub-block)
		if cd.feishuAdvanced {
			ui.Column().Key("feishu-adv-box").Style(
				style.Width(style.Fill), style.MinWidth(0),
				style.Padding(12), style.Radius(lk.RInner), style.Gap(10), style.Background(lk.TonalBg),
			).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(10), style.Wrap(true)).Children(func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(160), style.Gap(4)).Children(func() {
						ui.Text("App ID").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
						s.bindInput("ch:feishu:appid", &cd.feishuAppID, nil).
							Placeholder("cli_xxxxxxxx").
							Key("feishu-appid-in").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(160), style.Gap(4)).Children(func() {
						ui.Text("App Secret").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
						s.bindInput("ch:feishu:secret", &cd.feishuAppSecret, nil).
							Placeholder(s.tr("可选", "optional")).
							Key("feishu-secret-in").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
					})
				})
				ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
					ui.Text("Verify Token").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
					s.bindInput("ch:feishu:vtok", &cd.feishuVerifyTok, nil).
						Placeholder(s.tr("飞书事件订阅 Verification Token（可选）", "Feishu event Verification Token (optional)")).
						Key("feishu-vtok-in").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
				})
			})
		}

		// Runtime counters + Action bar (fully wrapping, zero overflow)
		ui.Row().Style(
			style.Width(style.Fill), style.MinWidth(0),
			style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(8), style.Wrap(true),
		).Children(func() {
			if status.Running || status.InboundCount > 0 || status.OutboundCount > 0 {
				ui.Text(fmt.Sprintf(s.tr("收件 %d · 发送 %d", "In %d · Out %d"), status.InboundCount, status.OutboundCount)).Style(
					style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3),
				)
			} else {
				ui.Box().Style(style.Width(1), style.Height(1))
			}
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				s.consoleTintedBtn("feishu-save-btn", s.tr("保存配置", "Save Config"), func() {
					saveAndApply(cd.feishuEnabled)
				})
				testLbl := s.tr("发送测试消息", "Send Test Message")
				if cd.feishuTesting {
					testLbl = s.tr("发送中…", "Sending…")
				}
				s.consolePrimaryBtn("feishu-test-btn", testLbl, func() {
					if cd.feishuTesting {
						return
					}
					cfg := readFormCfg(cd.feishuEnabled)
					if cfg.WebhookURL == "" {
						cd.feishuErr = true
						cd.feishuFeedback = s.tr("请先填写飞书自定义机器人 Webhook URL", "Please enter a Feishu Webhook URL first")
						s.invalidate()
						return
					}
					cd.feishuTesting = true
					cd.feishuErr = false
					cd.feishuFeedback = s.tr("正在发送测试消息…", "Sending test message…")
					s.invalidate()
					go func() {
						br := imbridge.NewFeishuBridge(cfg)
						ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
						defer cancel()
						err := br.SendWebhookText(ctx,
							s.tr("Agent Lite 渠道连通性测试", "Agent Lite Channel Test"),
							s.tr("来自 Agent Lite 的测试消息：飞书 Webhook 通道工作正常。", "Test message from Agent Lite: Feishu webhook channel is reachable."),
						)
						s.onMain(func() {
							cd.feishuTesting = false
							if err != nil {
								cd.feishuErr = true
								cd.feishuFeedback = s.tr("发送失败：", "Send failed: ") + err.Error()
							} else {
								cd.feishuErr = false
								cd.feishuFeedback = s.tr("测试消息已成功发送至飞书", "Test message sent to Feishu")
							}
							s.invalidate()
						})
					}()
				})
			})
		})

		if cd.feishuFeedback != "" {
			bg, fg := lk.TonalBg, theme.Ink2
			if cd.feishuErr {
				bg, fg = theme.ErrBg, theme.ErrFg
			}
			ui.Row().Key("feishu-fb").Style(
				style.Width(style.Fill), style.MinWidth(0),
				style.Padding(7, 10), style.Radius(lk.RInner), style.Background(bg), style.Align(style.Center),
			).Children(func() {
				ui.Text(cd.feishuFeedback).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg), style.Grow(1), style.MinWidth(0))
			})
		}
	})
}

// 2. macOS launchd Background Daemon Card (internal/launchd)
func (s *Shell) consoleLaunchdCard(cd *channelsDreamsState) {
	st := cd.launchdStatus
	exePath, _ := os.Executable()
	lk := curLook()

	s.consoleSettingHighlightCard("channels-launchd", "c-set-launchd", func() {
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(3)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				ui.Text(s.tr("macOS 后台常驻守护 (launchd)", "macOS Background Daemon (launchd)")).Style(
					style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink),
				)
				switch {
				case st.Installed && st.Loaded:
					s.consolePill(s.tr("已安装 · 运行中", "Installed · Loaded"), theme.OkBg, theme.OkFg)
				case st.Installed:
					s.consolePill(s.tr("已安装 · 未加载", "Installed · Idle"), theme.WaitBg, theme.WaitFg)
				default:
					s.consolePill(s.tr("未安装", "Not Installed"), lk.TonalBg, theme.Ink3)
				}
			})
			ui.Text(s.tr("注册用户级 LaunchAgent，实现登录自启与崩溃自动拉起，保障定时任务与渠道监听在线。", "Register a user LaunchAgent for auto-start at login and automatic keep-alive.")).Style(
				style.FontSize(lk.Type.Meta), style.LineHeight(1.45), style.TextColor(theme.Ink3),
			)
		})

		// Compact info block (tonal surface, zero border/shadow)
		ui.Column().Key("launchd-meta").Style(
			style.Width(style.Fill), style.MinWidth(0),
			style.Padding(10, 12), style.Radius(lk.RInner), style.Gap(6), style.Background(lk.TonalBg),
		).Children(func() {
			rowInfo := func(k, v string) {
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(k).Style(style.Width(64), style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.Text(v).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink2), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
				})
			}
			lbl := st.Label
			if lbl == "" {
				lbl = launchd.DefaultLabel
			}
			binDisplay := st.BinaryPath
			if binDisplay == "" {
				binDisplay = exePath
			}
			rowInfo("Label", lbl)
			if st.PlistPath != "" {
				rowInfo("Plist", st.PlistPath)
			}
			if binDisplay != "" {
				rowInfo("Binary", binDisplay)
			}
		})

		ui.Row().Style(
			style.Width(style.Fill), style.MinWidth(0),
			style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(8), style.Wrap(true),
		).Children(func() {
			s.consoleQuietBtn("launchd-refresh-btn", s.tr("刷新状态", "Refresh"), func() {
				s.refreshLaunchdStatusSync(s.panel != nil)
				cd.launchdErr = false
				cd.launchdFeedback = s.tr("已刷新 launchd 守护状态", "Refreshed launchd status")
				s.invalidate()
			})
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				if st.Installed {
					s.consoleQuietBtn("launchd-uninstall-btn", s.tr("卸载守护", "Uninstall Daemon"), func() {
						if cd.launchdBusy {
							return
						}
						cd.launchdBusy = true
						s.invalidate()
						runLaunchctl := s.panel != nil
						dir := cd.launchdPlistDir
						go func() {
							err := launchd.Uninstall(dir, launchd.DefaultLabel, runLaunchctl)
							next := launchd.Status(dir, launchd.DefaultLabel, runLaunchctl)
							s.onMain(func() {
								cd.launchdBusy = false
								cd.launchdStatus = next
								cd.launchdChecked = true
								if err != nil {
									cd.launchdErr = true
									cd.launchdFeedback = s.tr("卸载失败：", "Uninstall failed: ") + err.Error()
								} else {
									cd.launchdErr = false
									cd.launchdFeedback = s.tr("已卸载 macOS 常驻守护", "Uninstalled macOS LaunchAgent")
								}
								s.invalidate()
							})
						}()
					})
				}
				installLbl := s.tr("安装常驻守护", "Install Daemon")
				if st.Installed {
					installLbl = s.tr("重新安装守护", "Reinstall Daemon")
				}
				if cd.launchdBusy {
					installLbl = s.tr("处理中…", "Working…")
				}
				s.consolePrimaryBtn("launchd-install-btn", installLbl, func() {
					if cd.launchdBusy {
						return
					}
					bin, err := os.Executable()
					if err != nil || strings.TrimSpace(bin) == "" {
						cd.launchdErr = true
						cd.launchdFeedback = s.tr("无法获取当前可执行文件路径", "Failed to resolve executable path")
						s.invalidate()
						return
					}
					cd.launchdBusy = true
					s.invalidate()
					runLaunchctl := s.panel != nil
					dir := cd.launchdPlistDir
					logPath := s.launchdLogPath()
					go func() {
						cfg := launchd.Config{
							Label:      launchd.DefaultLabel,
							BinaryPath: bin,
							KeepAlive:  true,
							RunAtLoad:  true,
							LogPath:    logPath,
						}
						plistPath, err := launchd.Install(dir, cfg, runLaunchctl)
						next := launchd.Status(dir, launchd.DefaultLabel, runLaunchctl)
						s.onMain(func() {
							cd.launchdBusy = false
							cd.launchdStatus = next
							cd.launchdChecked = true
							if err != nil {
								cd.launchdErr = true
								cd.launchdFeedback = s.tr("安装失败：", "Install failed: ") + err.Error()
							} else {
								cd.launchdErr = false
								cd.launchdFeedback = s.tr("已安装常驻守护：", "Installed LaunchAgent: ") + filepath.Base(plistPath)
							}
							s.invalidate()
						})
					}()
				})
			})
		})

		if cd.launchdFeedback != "" {
			bg, fg := lk.TonalBg, theme.Ink2
			if cd.launchdErr {
				bg, fg = theme.ErrBg, theme.ErrFg
			}
			ui.Row().Key("launchd-fb").Style(
				style.Width(style.Fill), style.MinWidth(0),
				style.Padding(7, 10), style.Radius(lk.RInner), style.Background(bg), style.Align(style.Center),
			).Children(func() {
				ui.Text(cd.launchdFeedback).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg), style.Grow(1), style.MinWidth(0))
			})
		}
	})
}

// 3. LAN A2A Pairing Token Card (internal/a2a)
func (s *Shell) consoleA2APairingCard(cd *channelsDreamsState) {
	lk := curLook()
	savedTok := ""
	if s.settings != nil {
		savedTok = strings.TrimSpace(s.settings.get().A2APairingToken)
	}
	enforced := savedTok != ""

	saveToken := func() {
		tok := strings.TrimSpace(s.strSig("ch:a2a:token", &cd.a2aTokenDraft).Peek())
		s.setA2APairingToken(tok)
		if tok == "" {
			s.viewsSetNotice(s.tr("已清除 A2A 配对密钥（局域网恢复开放模式）", "Cleared A2A pairing token (open LAN mode)"))
		} else {
			s.viewsSetNotice(s.tr("已保存并应用局域网 A2A 配对密钥", "Saved & applied LAN A2A pairing token"))
		}
	}

	s.consoleCard("c-set-a2a-token", func() {
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(3)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				ui.Text(s.tr("局域网 A2A 配对密钥", "LAN A2A Pairing Token")).Style(
					style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink),
				)
				if enforced {
					s.consolePill(s.tr("已开启密钥鉴权", "Token Enforced"), theme.OkBg, theme.OkFg)
				} else {
					s.consolePill(s.tr("未设密钥", "No Token"), lk.TonalBg, theme.Ink3)
				}
			})
			ui.Text(s.tr("设置后，所有入站与出站局域网 A2A 请求均通过 X-AgentLite-Token 校验，防止同网段误连。", "When set, all LAN A2A endpoints require matching X-AgentLite-Token header.")).Style(
				style.FontSize(lk.Type.Meta), style.LineHeight(1.45), style.TextColor(theme.Ink3),
			)
		})

		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Text(s.tr("共享配对密钥（X-AgentLite-Token）", "Shared Pairing Token (X-AgentLite-Token)")).Style(
				style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2),
			)
			s.bindInput("ch:a2a:token", &cd.a2aTokenDraft, nil).
				Placeholder(s.tr("留空则不校验；点击下方可随机生成共享密钥", "Leave empty to disable; click Generate for a random secret")).
				OnSubmit(saveToken).Key("a2a-token-in").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
		})

		ui.Row().Style(
			style.Width(style.Fill), style.MinWidth(0),
			style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(8), style.Wrap(true),
		).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				s.consoleTintedBtn("a2a-token-gen", s.tr("随机生成", "Generate"), func() {
					tok := generatePairingToken()
					s.setStr("ch:a2a:token", &cd.a2aTokenDraft, tok)
					s.setA2APairingToken(tok)
					s.viewsSetNotice(s.tr("已生成并应用新的 A2A 配对密钥", "Generated & applied new A2A pairing token"))
				})
				if enforced {
					s.consoleQuietBtn("a2a-token-clear", s.tr("清除", "Clear"), func() {
						s.setStr("ch:a2a:token", &cd.a2aTokenDraft, "")
						s.setA2APairingToken("")
						s.viewsSetNotice(s.tr("已清除 A2A 配对密钥", "Cleared A2A pairing token"))
					})
				}
			})
			s.consolePrimaryBtn("a2a-token-save", s.tr("保存密钥", "Save Token"), saveToken)
		})
	})
}

// 4. Safe Memory Dreams Card (internal/memory)
func (s *Shell) consoleMemoryDreamsCard(cd *channelsDreamsState) {
	lk := curLook()
	accent := lk.Accent

	var allProposals []memory.DreamProposal
	var pending []memory.DreamProposal
	appliedCnt := 0
	if s.mem != nil {
		if list, err := s.mem.ListDreamProposals(); err == nil {
			allProposals = list
			for _, p := range list {
				switch p.Status {
				case memory.DreamStatusPending:
					pending = append(pending, p)
				case memory.DreamStatusApplied:
					appliedCnt++
				}
			}
		}
	}

	s.consoleCard("c-set-dreams", func() {
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(8)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(3)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
					ui.Icon(lucide.Sparkles()).Style(style.FontSize(14.5), style.TextColor(accent.Primary), style.NoShrink(true))
					ui.Text(s.tr("Safe Memory Dreams · 记忆整理审阅", "Safe Memory Dreams")).Style(
						style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					if len(pending) > 0 {
						s.consolePill(fmt.Sprintf(s.tr("待审 %d 份", "%d Pending"), len(pending)), lk.SelBg, lk.SelFg)
					} else if appliedCnt > 0 {
						s.consolePill(fmt.Sprintf(s.tr("已应用 %d 份", "%d Applied"), appliedCnt), theme.OkBg, theme.OkFg)
					}
				})
				ui.Text(s.tr("先克隆分析 USER.md、近期日记与知识库，生成零破坏提案供你审阅；确认应用前自动备份原文件。", "Clone-first consolidation preview across USER.md, daily notes & wiki; automatically backs up before applying.")).Style(
					style.FontSize(lk.Type.Meta), style.LineHeight(1.45), style.TextColor(theme.Ink3),
				)
			})
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				genLbl := s.tr("生成整理提案（不改原文件）", "Build Proposal (Safe)")
				if cd.dreamBusy {
					genLbl = s.tr("分析中…", "Analyzing…")
				}
				s.consolePrimaryBtn("dreams-build-btn", genLbl, func() {
					if s.mem == nil || cd.dreamBusy {
						return
					}
					cd.dreamBusy = true
					cd.dreamErr = false
					cd.dreamFeedback = ""
					s.invalidate()
					mem := s.mem
					go func() {
						prop, err := mem.BuildDreamProposal()
						s.onMain(func() {
							cd.dreamBusy = false
							if err != nil {
								cd.dreamErr = true
								cd.dreamFeedback = s.tr("生成提案失败：", "Build proposal failed: ") + err.Error()
							} else {
								cd.dreamErr = false
								cd.dreamExpandedID = prop.ID
								cd.dreamFeedback = s.tr("已生成安全整理提案（未改动任何原记忆文件）：", "Built non-destructive proposal: ") + prop.Summary
							}
							s.invalidate()
						})
					}()
				})
			})
		})

		if cd.dreamFeedback != "" {
			bg, fg := lk.TonalBg, theme.Ink2
			if cd.dreamErr {
				bg, fg = theme.ErrBg, theme.ErrFg
			}
			ui.Row().Key("dreams-fb").Style(
				style.Width(style.Fill), style.MinWidth(0),
				style.Padding(7, 10), style.Radius(lk.RInner), style.Background(bg), style.Align(style.Center),
			).Children(func() {
				ui.Text(cd.dreamFeedback).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg), style.Grow(1), style.MinWidth(0))
			})
		}

		if len(pending) == 0 {
			emptyNote := s.tr("暂无待审阅的整理提案。点击上方按钮可立即扫描记忆并预览整理建议（绝不修改原文件）。", "No pending consolidation proposals. Click Build Proposal to preview safely.")
			if len(allProposals) > 0 {
				emptyNote = fmt.Sprintf(s.tr("当前无待审提案（历史记录 %d 份，已应用 %d 份）。", "No pending proposals (%d total, %d applied)."), len(allProposals), appliedCnt)
			}
			ui.Box().Key("dreams-empty").Style(
				style.Width(style.Fill), style.MinWidth(0), style.Padding(12, 14), style.Radius(lk.RInner), style.Background(lk.TonalBg),
			).Children(func() {
				ui.Text(emptyNote).Style(style.FontSize(lk.Type.Meta), style.LineHeight(1.45), style.TextColor(theme.Ink3))
			})
			return
		}

		for _, prop := range pending {
			prop := prop
			expanded := cd.dreamExpandedID == prop.ID
			ui.Column().Key("dream-prop-"+prop.ID).Style(
				style.Width(style.Fill), style.MinWidth(0), style.Padding(12, 14), style.Radius(lk.RInner), style.Gap(8),
				style.Background(lk.TonalBg),
			).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(6)).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(prop.Summary).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(fmt.Sprintf("%s · %s", prop.ID, prop.CreatedAt.Local().Format("2006-01-02 15:04"))).Style(
							style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3),
						)
					})
					ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
						s.consolePill(fmt.Sprintf(s.tr("去重 %d", "Dedup %d"), prop.DuplicatesRemoved), lk.Tile, theme.Ink2)
						s.consolePill(fmt.Sprintf(s.tr("陈旧 %d", "Stale %d"), prop.StaleCount), lk.Tile, theme.Ink2)
						s.consolePill(fmt.Sprintf(s.tr("晋升主题 %d", "Topics %d"), len(prop.PromotedTopics)), accent.Container, accent.OnContainer)
					})
				})

				if len(prop.PromotedTopics) > 0 {
					ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("拟新建 Wiki 主题：", "Promote to Wiki:")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
						for _, tp := range prop.PromotedTopics {
							s.consolePill(fmt.Sprintf("#%s (%d)", tp.Title, tp.Mentions), lk.Tile, theme.Ink)
						}
					})
				}

				// Compact diff summary / expandable preview
				diffSummary := formatDreamDiffPreview(prop, expanded, s.uiChinese)
				ui.Column().Key("dream-diff-"+prop.ID).Style(
					style.Width(style.Fill), style.MinWidth(0), style.Padding(8, 10), style.Radius(lk.RField), style.Gap(4),
					style.Background(lk.Tile),
				).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(8)).Children(func() {
						ui.Text(s.tr("USER.md 变更预览", "USER.md Diff Preview")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
						ui.Spacer()
						togLbl := s.tr("展开详情", "Expand")
						if expanded {
							togLbl = s.tr("收起", "Collapse")
						}
						ui.Box().Key("dream-exp-"+prop.ID).Style(
							style.Padding(2, 8), style.Radius(999),
							style.Hover(style.Background(lk.RowHover)), style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(togLbl).Children(func() {
							ui.Text(togLbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
						}).OnClick(func() {
							if expanded {
								cd.dreamExpandedID = ""
							} else {
								cd.dreamExpandedID = prop.ID
							}
							s.invalidate()
						})
					})
					ui.Text(diffSummary).Style(style.Font(mono), style.FontSize(11), style.LineHeight(1.5), style.TextColor(theme.Ink2))
				})

				// Actions: Apply (with auto-backup) & Discard
				ui.Row().Style(
					style.Width(style.Fill), style.MinWidth(0),
					style.Align(style.Center), style.Justify(style.End), style.Gap(8), style.Wrap(true),
				).Children(func() {
					s.consoleQuietBtn("dream-discard-"+prop.ID, s.tr("丢弃", "Discard"), func() {
						if s.mem == nil {
							return
						}
						if err := s.mem.DiscardDreamProposal(prop.ID); err != nil {
							cd.dreamErr = true
							cd.dreamFeedback = s.tr("丢弃失败：", "Discard failed: ") + err.Error()
						} else {
							cd.dreamErr = false
							cd.dreamFeedback = s.tr("已丢弃提案，原记忆文件保持不变。", "Proposal discarded; live memory untouched.")
						}
						s.invalidate()
					})
					s.consoleTintedBtn("dream-apply-"+prop.ID, s.tr("审阅并应用（自动备份）", "Review & Apply (Backup)"), func() {
						if s.mem == nil {
							return
						}
						backupPath, err := s.mem.ApplyDreamProposal(prop.ID)
						if err != nil {
							cd.dreamErr = true
							cd.dreamFeedback = s.tr("应用失败：", "Apply failed: ") + err.Error()
						} else {
							cd.dreamErr = false
							cd.dreamFeedback = s.tr("已安全应用提案，原文件已备份至：", "Applied safely; backup saved at: ") + filepath.Base(backupPath)
						}
						s.invalidate()
					})
				})
			})
		}
	})
}

func formatDreamDiffPreview(p memory.DreamProposal, expanded bool, zh bool) string {
	origLines := splitNonEmptyLines(p.OriginalUserMD)
	propLines := splitNonEmptyLines(p.ProposedUserMD)
	if strings.TrimSpace(p.OriginalUserMD) == strings.TrimSpace(p.ProposedUserMD) {
		if zh {
			return fmt.Sprintf("USER.md 内容已足够整洁（共 %d 行，无需删除重复行）。", len(origLines))
		}
		return fmt.Sprintf("USER.md is already clean (%d lines, no duplicate lines to remove).", len(origLines))
	}
	var b strings.Builder
	if zh {
		fmt.Fprintf(&b, "原文件 %d 行 → 整理后 %d 行（去除 %d 条重复）", len(origLines), len(propLines), p.DuplicatesRemoved)
	} else {
		fmt.Fprintf(&b, "Original %d lines → Proposed %d lines (-%d duplicates)", len(origLines), len(propLines), p.DuplicatesRemoved)
	}
	if !expanded {
		return b.String()
	}
	propSet := map[string]bool{}
	for _, l := range propLines {
		propSet[l] = true
	}
	removed := 0
	for _, l := range origLines {
		if !propSet[l] {
			if removed == 0 {
				b.WriteString("\n")
			}
			if removed < 6 {
				fmt.Fprintf(&b, "- %s\n", oneLine(l, 72))
			}
			removed++
		}
	}
	if removed > 6 {
		if zh {
			fmt.Fprintf(&b, "…其余 %d 条重复项已省略", removed-6)
		} else {
			fmt.Fprintf(&b, "…%d more duplicate line(s)", removed-6)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func splitNonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}
