package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/langateway"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// ==================== MAGPIE-STYLE LAN MODEL API GATEWAY & PEER INVITE UI ====================
//
// Decoupled LAN capabilities in Settings -> Team & LAN:
//   1. Join via `agentlite://join` Invite Link & Connected Peer Project Hosts (`Peers[]`).
//   2. Signed A2A Knock-to-Join incoming approval list & 1-click Peer Knock button.
//   3. Opt-in Magpie-style LAN Model API Relay (`internal/langateway`):
//      shares API-key-only OpenAI / Anthropic providers via metered `sk-al-lan-...`
//      keys with model allowlists & token quotas, plus 1-click Guest mounting into
//      CustomProviders.

type lanGatewayUIState struct {
	loaded          bool
	loadedAt        time.Time
	busy            bool
	err             string
	status          control.LANGatewayStatusResponse
	peers           []control.PeerHostStatus
	lastMintedKey   string
	lastMintedLabel string

	listenDraft   string
	keyNameDraft  string
	keyModelDraft string
	keyQuotaDraft string

	// Guest side: 1-click mount remote LAN gateway into CustomProviders
	mountOpen      bool
	mountNameDraft string
	mountURLDraft  string
	mountKeyDraft  string

	// 1-click agentlite://join deep-link box
	inviteLinkDraft string
}

var (
	lanGWUIMu  sync.Mutex
	lanGWUIMap = map[*Shell]*lanGatewayUIState{}
)

func lanGWUI(s *Shell) *lanGatewayUIState {
	lanGWUIMu.Lock()
	defer lanGWUIMu.Unlock()
	st := lanGWUIMap[s]
	if st == nil {
		st = &lanGatewayUIState{
			listenDraft:   langateway.DefaultListen,
			keyQuotaDraft: "500000",
		}
		lanGWUIMap[s] = st
	}
	return st
}

// collectEligibleLANGatewayUpstreams extracts API-key-only OpenAI / Anthropic
// providers from Settings (plus DeepSeek API key if configured), excluding any
// personal OAuth/ACP subscriptions or already-mounted sk-al-lan-* relays.
func (s *Shell) collectEligibleLANGatewayUpstreams() (upstreams []langateway.Upstream, labels []string) {
	if s == nil || s.settings == nil {
		return nil, nil
	}
	st := s.settings.get()
	usedDialect := map[string]bool{}

	for _, cp := range st.CustomProviders {
		if !cp.Enabled || strings.TrimSpace(cp.APIKey) == "" || strings.HasPrefix(strings.TrimSpace(cp.APIKey), langateway.KeyPrefix) {
			continue
		}
		var modelIDs []string
		for _, m := range cp.Models {
			if id := strings.TrimSpace(m.ID); id != "" {
				modelIDs = append(modelIDs, id)
			}
		}
		u := langateway.Upstream{
			Dialect:  cp.Protocol,
			BaseURL:  cp.BaseURL,
			APIKey:   cp.APIKey,
			AuthKind: "api_key",
			Models:   modelIDs,
		}
		if err := langateway.ValidateUpstream(u); err != nil {
			continue
		}
		dialectKey := "openai"
		if strings.Contains(strings.ToLower(cp.Protocol), "anthropic") {
			dialectKey = "anthropic"
		}
		if usedDialect[dialectKey] {
			continue
		}
		usedDialect[dialectKey] = true
		upstreams = append(upstreams, u)
		lbl := strings.TrimSpace(cp.DisplayName)
		if lbl == "" {
			lbl = cp.ID
		}
		labels = append(labels, fmt.Sprintf("%s (%s)", lbl, dialectKey))
	}

	// Also allow built-in API keys (DeepSeek / OpenRouter / Anthropic) when no CustomProvider took that dialect slot
	if !usedDialect["openai"] && strings.TrimSpace(st.DeepSeekAPIKey) != "" {
		u := langateway.Upstream{
			Dialect:  "openai",
			BaseURL:  "https://api.deepseek.com/v1",
			APIKey:   strings.TrimSpace(st.DeepSeekAPIKey),
			AuthKind: "api_key",
			Models:   []string{"deepseek-chat", "deepseek-reasoner"},
		}
		if langateway.ValidateUpstream(u) == nil {
			usedDialect["openai"] = true
			upstreams = append(upstreams, u)
			labels = append(labels, "DeepSeek API (openai)")
		}
	}
	if !usedDialect["openai"] && strings.TrimSpace(st.OpenRouterAPIKey) != "" {
		u := langateway.Upstream{
			Dialect:  "openai",
			BaseURL:  "https://openrouter.ai/api/v1",
			APIKey:   strings.TrimSpace(st.OpenRouterAPIKey),
			AuthKind: "api_key",
		}
		if langateway.ValidateUpstream(u) == nil {
			usedDialect["openai"] = true
			upstreams = append(upstreams, u)
			labels = append(labels, "OpenRouter API (openai)")
		}
	}
	if !usedDialect["anthropic"] && strings.TrimSpace(st.AnthropicAPIKey) != "" {
		u := langateway.Upstream{
			Dialect:  "anthropic",
			BaseURL:  "https://api.anthropic.com/v1",
			APIKey:   strings.TrimSpace(st.AnthropicAPIKey),
			AuthKind: "api_key",
		}
		if langateway.ValidateUpstream(u) == nil {
			usedDialect["anthropic"] = true
			upstreams = append(upstreams, u)
			labels = append(labels, "Anthropic API (anthropic)")
		}
	}
	return upstreams, labels
}

// StartShellLANGateway starts this Shell's opt-in LAN Model API Relay using
// eligible local API-key providers.
func (s *Shell) StartShellLANGateway(listen string) (control.LANGatewayStatusResponse, error) {
	upstreams, _ := s.collectEligibleLANGatewayUpstreams()
	if len(upstreams) == 0 {
		return control.LANGatewayStatusResponse{}, errors.New(s.tr(
			"未找到可共享的 API Key 服务商（个人 OAuth / ACP 订阅凭证禁止局域网转发，请先在「模型服务商」配置自定义 API Key）",
			"No eligible API-key provider found (personal OAuth / ACP subscriptions cannot be relayed on LAN)",
		))
	}
	dev, _ := s.teamCore()
	return dev.StartLANGateway(listen, upstreams, true)
}

// StopShellLANGateway stops this Shell's LAN Model API Relay.
func (s *Shell) StopShellLANGateway() (control.LANGatewayStatusResponse, error) {
	dev, _ := s.teamCore()
	return dev.StopLANGateway()
}

// AddRemoteLANGatewayProvider probes a teammate's LAN Model API Relay (`/v1/models`)
// with a `sk-al-lan-...` key and mounts it into CustomProviders in 1 click.
func (s *Shell) AddRemoteLANGatewayProvider(ctx context.Context, displayName, baseURL, gatewayKey string) (CustomProviderConfig, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	gatewayKey = strings.TrimSpace(gatewayKey)
	if baseURL == "" || !strings.HasPrefix(gatewayKey, langateway.KeyPrefix) {
		return CustomProviderConfig{}, errors.New(s.tr("请输入局域网网关地址（如 http://192.168.1.50:19881/v1）与 sk-al-lan- 开头的网关密钥", "Enter a valid LAN gateway /v1 URL and a sk-al-lan-... key"))
	}
	if !strings.HasSuffix(baseURL, "/v1") {
		baseURL += "/v1"
	}

	var models []CustomProviderModel
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+"/models", nil)
	if err == nil {
		req.Header.Set("Authorization", "Bearer "+gatewayKey)
		if resp, derr := (&http.Client{Timeout: 4 * time.Second}).Do(req); derr == nil {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var parsed struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				}
				if json.Unmarshal(raw, &parsed) == nil {
					for _, m := range parsed.Data {
						if id := strings.TrimSpace(m.ID); id != "" {
							models = append(models, CustomProviderModel{ID: id, ContextWindow: 128000})
						}
					}
				}
			}
		}
	}
	if len(models) == 0 {
		models = []CustomProviderModel{{ID: "deepseek-chat", ContextWindow: 128000}}
	}

	if strings.TrimSpace(displayName) == "" {
		displayName = s.tr("同伴局域网网关", "Peer LAN Gateway")
	}
	slug := "lan-gw-" + memory.SanitizeSlug(displayName)
	if slug == "lan-gw-" {
		slug = "lan-gateway"
	}

	cfg := CustomProviderConfig{
		ID:          slug,
		DisplayName: strings.TrimSpace(displayName),
		Protocol:    "openai-completions",
		BaseURL:     baseURL,
		APIKey:      gatewayKey,
		Models:      models,
		Enabled:     true,
	}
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
	s.recordSettingTouch("providers")
	return cfg, nil
}

func (s *Shell) ensureLANGatewayUILoaded() {
	st := lanGWUI(s)
	if st.busy || (st.loaded && time.Since(st.loadedAt) < 8*time.Second) {
		return
	}
	dev, _ := s.teamCore()
	if s.team.inline {
		gwSt, _ := dev.LANGatewayStatus()
		peers := dev.PeerStatuses(context.Background())
		st.status = gwSt
		st.peers = peers
		st.loaded, st.loadedAt = true, time.Now()
		return
	}
	if !st.loaded {
		gwSt, _ := dev.LANGatewayStatus()
		st.status = gwSt
		st.loaded, st.loadedAt = true, time.Now()
	}
	st.busy = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		gwSt, _ := dev.LANGatewayStatus()
		peers := dev.PeerStatuses(ctx)
		s.onMain(func() {
			st.busy = false
			st.status = gwSt
			st.peers = peers
			st.loaded, st.loadedAt = true, time.Now()
			s.invalidate()
		})
	}()
}

// renderTeamLANPeerConnectionsCard renders the 1-click `agentlite://join` deep
// link box and the list of joined secondary LAN Peer Project Hosts (`Peers[]`).
func (s *Shell) renderTeamLANPeerConnectionsCard(host SurfaceHost) {
	s.ensureLANGatewayUILoaded()
	st := lanGWUI(s)

	s.renderSettingCardChrome("", "c-set-lan-peers", host, func() {
		s.teamCardHeader(
			s.tr("局域网协作项目与邀请链接", "LAN Project Hosts & Invite Links"),
			s.tr("无需离开当前团队服务器，粘贴同伴分享的 agentlite://join 邀请链接即可并行加入多个局域网共创项目（证书指纹自动锁定，仅客户端角色）。", "Join teammates' LAN-shared projects via agentlite://join links alongside your primary Team Server (pinned TLS, client-only role)."),
			func() {
				if len(st.peers) > 0 {
					s.consolePill(fmt.Sprintf(s.tr("%d 个同伴主机", "%d peer host(s)"), len(st.peers)), theme.OkBg, theme.OkFg)
				} else {
					s.consolePill(s.tr("可并行挂载", "Multi-host ready"), theme.Paper3, theme.Ink3)
				}
			},
		)

		joinByLink := func() {
			rawLink := strings.TrimSpace(s.strSig("lan:join:link", &st.inviteLinkDraft).Peek())
			if rawLink == "" {
				st.err = s.tr("请粘贴 agentlite://join?... 邀请链接", "Paste an agentlite://join?... invite link")
				s.invalidate()
				return
			}
			st.err = ""
			run := func() error {
				ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
				defer cancel()
				dev, _ := s.teamCore()
				_, parsed, err := dev.JoinInviteURL(ctx, rawLink, "", "")
				if err != nil {
					return err
				}
				s.syncTeamPeerLinksAndProjects()
				if parsed.ProjectID != "" {
					if t := s.teamProjects(); t != nil {
						_, _ = s.joinProjectOnSpecificOrAnyHost(ctx, parsed.ServerID, parsed.ProjectID)
					}
				}
				return nil
			}
			if s.team.inline {
				if err := run(); err != nil {
					st.err = err.Error()
				} else {
					s.setStr("lan:join:link", &st.inviteLinkDraft, "")
					st.loaded = false
					s.viewsSetNotice(s.tr("已通过邀请链接加入局域网项目", "Joined project via invite link"))
				}
				s.invalidate()
				return
			}
			go func() {
				err := run()
				s.onMain(func() {
					if err != nil {
						st.err = err.Error()
					} else {
						s.setStr("lan:join:link", &st.inviteLinkDraft, "")
						st.loaded = false
						s.team.ui.loaded = false
						s.viewsSetNotice(s.tr("已通过邀请链接加入局域网项目", "Joined project via invite link"))
					}
					s.invalidate()
				})
			}()
		}

		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			s.bindInput("lan:join:link", &st.inviteLinkDraft, nil).
				Placeholder("agentlite://join?url=https%3A%2F%2F192.168.1.50%3A19882&code=AL-...&fp=sha256%3A...&peer=1").
				OnSubmit(joinByLink).Key("in-lan-join-link").
				Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
			s.consolePrimaryBtn("btn-lan-join-link", s.tr("一键加入", "Join Link"), joinByLink)
		})

		if len(st.peers) > 0 {
			ui.Column().Key("lan-peer-hosts-list").Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
				for _, p := range st.peers {
					p := p
					ui.Row().Key("lan-ph-"+p.ServerID).Style(
						style.Padding(8, 12), style.Radius(10), style.Gap(8), style.Align(style.Center),
						style.Background(theme.Paper2), style.Wrap(true),
					).Children(func() {
						dot := theme.Ink3
						if p.Reachable {
							dot = theme.OkFg
						}
						ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(dot), style.NoShrink(true))
						name := p.ServerName
						if name == "" {
							name = p.URL
						}
						ui.Text("📡 " + name).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(p.ActiveURL).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
						if p.TLSFingerprint != "" {
							s.consolePill(s.tr("🔒 指纹锁定", "🔒 Pinned TLS"), theme.OkBg, theme.OkFg)
						}
						s.consolePill(s.tr("仅客户端", "Client-only"), theme.Paper3, theme.Ink2)
						ui.Spacer()
						if p.Reachable {
							ui.Text(fmt.Sprintf("%dms", p.LatencyMs)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.OkFg))
						} else {
							ui.Text(s.tr("离线缓存可读", "Offline cache")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
						}
						s.consoleCardMutedGhostBtn("lan-ph-leave-"+p.ServerID, s.tr("断开", "Leave"), true, func() {
							go func() {
								ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
								defer cancel()
								dev, _ := s.teamCore()
								_ = dev.ServerLeavePeer(ctx, p.ServerID)
								s.syncTeamPeerLinksAndProjects()
								s.onMain(func() {
									st.loaded = false
									s.invalidate()
								})
							}()
						})
					})
				}
			})
		}
	})
}

// renderLANGatewayCard renders the Magpie-style LAN Model API Relay settings card.
func (s *Shell) renderLANGatewayCard(host SurfaceHost) {
	s.ensureLANGatewayUILoaded()
	st := lanGWUI(s)
	gw := st.status
	_, providerLabels := s.collectEligibleLANGatewayUpstreams()

	s.renderSettingCardChrome("", "c-set-lan-gateway", host, func() {
		s.teamCardHeader(
			s.tr("局域网模型 API 网关（Magpie 模式）", "LAN Model API Gateway (Magpie Relay)"),
			s.tr("将本机配置的 API Key 模型以独立网关密钥（sk-al-lan-…）按模型白名单与 Token 额度共享给局域网同伴，真实密钥永不出本机；个人 OAuth / ACP 订阅严格隔离不转发。", "Share your configured API-key models on the LAN via metered sk-al-lan-… keys with model filters and token quotas. Real API keys never leave this machine."),
			func() {
				if gw.Running {
					s.consolePill(s.tr("运行中", "Running"), theme.OkBg, theme.OkFg)
				} else {
					s.consolePill(s.tr("已关闭", "Off"), theme.Paper3, theme.Ink3)
				}
			},
		)

		if st.err != "" {
			ui.Text(st.err).Style(style.FontSize(12), style.TextColor(theme.ErrFg))
		}

		// Eligible upstream providers line
		provSummary := s.tr("暂无可转发的 API Key 服务商（请先在「模型服务商」添加自定义 API Key 或 DeepSeek Key）", "No API-key provider configured yet")
		if len(providerLabels) > 0 {
			provSummary = s.tr("可转发上游：", "Eligible upstreams: ") + strings.Join(providerLabels, " · ")
		}
		ui.Text(provSummary).Style(style.FontSize(12), style.TextColor(theme.Ink2))

		// Gateway Start / Stop controls
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			if !gw.Running {
				s.bindInput("langw:listen", &st.listenDraft, nil).
					Placeholder(langateway.DefaultListen).Key("in-langw-listen").
					Style(style.Width(120), s.consoleInputStyle())
				s.consolePrimaryBtn("btn-langw-start", s.tr("开启局域网模型网关", "Start LAN Gateway"), func() {
					listen := strings.TrimSpace(s.strSig("langw:listen", &st.listenDraft).Peek())
					res, err := s.StartShellLANGateway(listen)
					if err != nil {
						st.err = err.Error()
					} else {
						st.err = ""
						st.status = res
					}
					s.invalidate()
				})
			} else {
				primaryEndpoint := gw.LocalBaseURL
				if len(gw.LANBaseURLs) > 0 {
					primaryEndpoint = gw.LANBaseURLs[0]
				}
				s.teamCopyRow("langw-ep", primaryEndpoint)
				s.consoleQuietBtn("btn-langw-stop", s.tr("关闭网关", "Stop Gateway"), func() {
					res, _ := s.StopShellLANGateway()
					st.status = res
					st.err = ""
					s.invalidate()
				})
			}
			s.consoleQuietBtn("btn-langw-mount-tog", s.tr("接入同伴的模型网关", "Connect Peer Gateway"), func() {
				st.mountOpen = !st.mountOpen
				s.invalidate()
			})
		})

		// One-time newly minted key banner
		if st.lastMintedKey != "" {
			ui.Column().Key("langw-minted-box").Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(6),
				style.Background(theme.OkBg),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("新网关密钥已签发（%s）· 仅显示一次，请立即复制：", "New gateway key (%s) · shown once:"), st.lastMintedLabel)).
						Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.OkFg), style.Grow(1))
					s.consoleCardQuietBtn("langw-minted-hide", s.tr("已保存", "Dismiss"), func() {
						st.lastMintedKey = ""
						s.invalidate()
					})
				})
				s.teamCopyRow("langw-minted-sec", st.lastMintedKey)
			})
		}

		// Create named Gateway Key row
		mintKey := func() {
			name := strings.TrimSpace(s.strSig("langw:kname", &st.keyNameDraft).Peek())
			if name == "" {
				name = s.tr("局域网同伴", "LAN Teammate")
			}
			rawModels := strings.TrimSpace(s.strSig("langw:kmodels", &st.keyModelDraft).Peek())
			var models []string
			for _, part := range strings.Split(rawModels, ",") {
				if m := strings.TrimSpace(part); m != "" {
					models = append(models, m)
				}
			}
			quota, _ := strconv.ParseInt(strings.TrimSpace(s.strSig("langw:kquota", &st.keyQuotaDraft).Peek()), 10, 64)
			dev, _ := s.teamCore()
			k, secret, err := dev.CreateLANGatewayKey(name, models, max(quota, 0))
			if err != nil {
				st.err = err.Error()
			} else {
				st.err = ""
				st.lastMintedKey = secret
				st.lastMintedLabel = k.Name
				s.setStr("langw:kname", &st.keyNameDraft, "")
				st.status, _ = dev.LANGatewayStatus()
			}
			s.invalidate()
		}

		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			s.bindInput("langw:kname", &st.keyNameDraft, nil).
				Placeholder(s.tr("密钥备注（如 Bob 的 Mac）", "Key label (e.g. Bob's Mac)")).
				Key("in-langw-kname").Style(style.Width(170), s.consoleInputStyle())
			s.bindInput("langw:kmodels", &st.keyModelDraft, nil).
				Placeholder(s.tr("模型白名单（留空全部，如 deepseek-*）", "Allowed models (e.g. deepseek-*)")).
				Key("in-langw-kmodels").Style(style.Grow(1), style.MinWidth(160), s.consoleInputStyle())
			s.bindInput("langw:kquota", &st.keyQuotaDraft, nil).
				Placeholder(s.tr("Token 上限（0 不限）", "Token cap (0=unlimited)")).
				Key("in-langw-kquota").Style(style.Width(135), s.consoleInputStyle())
			s.consoleQuietBtn("btn-langw-mint", s.tr("+ 签发密钥", "+ Create Key"), mintKey)
		})

		// Existing Gateway Keys table
		if len(gw.Keys) > 0 {
			ui.Column().Key("langw-keys-list").Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
				for _, k := range gw.Keys {
					k := k
					ui.Row().Key("langw-k-"+k.ID).Style(
						style.Padding(8, 12), style.Radius(10), style.Gap(8), style.Align(style.Center),
						style.Background(theme.Paper2), style.Wrap(true),
					).Children(func() {
						ui.Text(k.Name).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(k.Prefix).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
						if len(k.AllowedModels) > 0 {
							s.consolePill(strings.Join(k.AllowedModels, ","), theme.SurfaceLow, theme.Ink2)
						} else {
							s.consolePill(s.tr("全部模型", "All models"), theme.SurfaceLow, theme.Ink3)
						}
						quotaTxt := fmt.Sprintf(s.tr("已用 %d tokens", "%d tokens used"), k.UsedTokens)
						if k.MaxTokensQuota > 0 {
							quotaTxt = fmt.Sprintf("%d / %d tokens", k.UsedTokens, k.MaxTokensQuota)
						}
						ui.Text(quotaTxt).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink2))
						if k.Revoked {
							s.consolePill(s.tr("已吊销", "Revoked"), theme.ErrBg, theme.ErrFg)
						}
						ui.Spacer()
						revLbl := s.tr("吊销", "Revoke")
						if k.Revoked {
							revLbl = s.tr("恢复", "Restore")
						}
						s.consoleCardGhostBtn("langw-kr-"+k.ID, revLbl, func() {
							dev, _ := s.teamCore()
							_, _ = dev.RevokeLANGatewayKey(k.ID, !k.Revoked)
							st.status, _ = dev.LANGatewayStatus()
							s.invalidate()
						})
						s.consoleCardMutedGhostBtn("langw-kd-"+k.ID, s.tr("删除", "Delete"), true, func() {
							dev, _ := s.teamCore()
							_ = dev.DeleteLANGatewayKey(k.ID)
							st.status, _ = dev.LANGatewayStatus()
							s.invalidate()
						})
					})
				}
			})
		}

		// 1-Click Guest Mount section
		if st.mountOpen {
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(curLook().Divider))
			ui.Text(s.tr("接入局域网同伴共享的模型网关（自动探测 /v1/models 并注册到模型列表）", "Mount a teammate's LAN Model Gateway (auto-discovers /v1/models)")).
				Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
			mountNow := func() {
				name := strings.TrimSpace(s.strSig("langw:mname", &st.mountNameDraft).Peek())
				u := strings.TrimSpace(s.strSig("langw:murl", &st.mountURLDraft).Peek())
				key := strings.TrimSpace(s.strSig("langw:mkey", &st.mountKeyDraft).Peek())
				go func() {
					cfg, err := s.AddRemoteLANGatewayProvider(context.Background(), name, u, key)
					s.onMain(func() {
						if err != nil {
							st.err = err.Error()
						} else {
							st.err = ""
							st.mountOpen = false
							s.setStr("langw:mkey", &st.mountKeyDraft, "")
							s.viewsSetNotice(fmt.Sprintf(s.tr("已挂载局域网模型网关：%s（%d 个模型）", "Mounted LAN Gateway: %s (%d models)"), cfg.DisplayName, len(cfg.Models)))
						}
						s.invalidate()
					})
				}()
			}
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				s.bindInput("langw:mname", &st.mountNameDraft, nil).
					Placeholder(s.tr("显示名（如 小林的网关）", "Name (e.g. Xiaolin's Gateway)")).
					Key("in-langw-mname").Style(style.Width(160), s.consoleInputStyle())
				s.bindInput("langw:murl", &st.mountURLDraft, nil).
					Placeholder("http://192.168.1.50:19881/v1").
					Key("in-langw-murl").Style(style.Grow(1), style.MinWidth(180), s.consoleInputStyle())
				s.bindInput("langw:mkey", &st.mountKeyDraft, nil).
					Placeholder("sk-al-lan-...").
					Key("in-langw-mkey").Style(style.Width(180), s.consoleInputStyle())
				s.consolePrimaryBtn("btn-langw-mount-save", s.tr("探测并挂载", "Probe & Mount"), mountNow)
			})
		}
	})
}

// renderA2AKnockApprovalRows renders live Ed25519-verified incoming A2A knocks
// so the user can approve pairing (sealing the pairing token via X25519) or deny.
func (s *Shell) renderA2AKnockApprovalRows() {
	node := s.A2ANode()
	if node == nil {
		return
	}
	knocks := node.ListKnocks()
	var pendingCount int
	for _, k := range knocks {
		if k.Status == "pending" {
			pendingCount++
		}
	}
	if pendingCount == 0 {
		return
	}
	ui.Column().Key("a2a-knocks-banner").Style(
		style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(8),
		style.Background(theme.WaitBg),
	).Children(func() {
		ui.Text(fmt.Sprintf(s.tr("🔔 %d 条来自局域网同伴的签名敲门请求（Ed25519 身份已校验）", "🔔 %d verified LAN knock request(s)"), pendingCount)).
			Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.WaitFg))
		for _, k := range knocks {
			if k.Status != "pending" {
				continue
			}
			k := k
			who := strings.TrimSpace(k.DisplayName)
			if who == "" {
				who = k.AgentName
			}
			if who == "" {
				who = k.RemoteIP
			}
			ui.Row().Key("a2a-knock-"+k.ID).Style(
				style.Padding(7, 10), style.Radius(8), style.Gap(8), style.Align(style.Center),
				style.Background(theme.Surface), style.Wrap(true),
			).Children(func() {
				ui.Text(who).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(k.PersonID).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
				ui.Text(k.RemoteIP).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
				ui.Spacer()
				s.consolePrimaryBtn("a2a-knock-ok-"+k.ID, s.tr("批准配对", "Approve"), func() {
					if node.PairingToken() == "" {
						// Ensure a pairing token exists before sealing
						_, _ = s.ensureA2APairingToken()
					}
					if err := node.ApproveKnock(k.ID); err != nil {
						s.viewsSetNotice(err.Error())
					} else {
						s.viewsSetNotice(s.tr("已通过 ECDH 加密批准敲门配对：", "Approved knock via ECDH: ") + who)
					}
					s.invalidate()
				})
				s.consoleQuietBtn("a2a-knock-no-"+k.ID, s.tr("拒绝", "Deny"), func() {
					_ = node.DenyKnock(k.ID)
					s.invalidate()
				})
			})
		}
	})
}

func (s *Shell) ensureA2APairingToken() (string, error) {
	node := s.A2ANode()
	if node == nil {
		return "", fmt.Errorf("a2a node unavailable")
	}
	if tok := strings.TrimSpace(node.PairingToken()); tok != "" {
		return tok, nil
	}
	tok := "al-pair-" + control.NewULID(time.Now())[:12]
	node.SetPairingToken(tok)
	return tok, nil
}

// knockLANPeerAsync sends an Ed25519-signed knock to rawAddr using this device's
// Local Passport and polls until approved (automatically installing the sealed
// pairing token!).
func (s *Shell) knockLANPeerAsync(rawAddr string) {
	pp := s.LocalPassport()
	node := s.A2ANode()
	if pp == nil || node == nil {
		s.viewsSetNotice(s.tr("本地身份护照未就绪，无法发起签名敲门", "Local Passport unavailable"))
		return
	}
	s.viewsSetNotice(s.tr("已发送签名敲门请求，等待对方批准…", "Sent signed knock; waiting for approval…"))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		ticket, err := node.Knock(ctx, rawAddr, pp)
		if err != nil {
			s.onMain(func() { s.viewsSetNotice(err.Error()) })
			return
		}
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				res, perr := node.PollKnock(ctx, ticket)
				if perr != nil {
					continue
				}
				if res.Status == "denied" {
					s.onMain(func() { s.viewsSetNotice(s.tr("对方拒绝了敲门请求", "Knock request was denied")) })
					return
				}
				if res.Status == "approved" && res.PairingToken != "" {
					node.SetPairingToken(res.PairingToken)
					_, _ = node.ProbePeer(ctx, rawAddr, true)
					s.onMain(func() {
						s.viewsSetNotice(s.tr("敲门已获批！已完成加密配对连接：", "Knock approved & paired with ") + ticket.HostAgentName)
						s.invalidate()
					})
					return
				}
			}
		}
	}()
}
