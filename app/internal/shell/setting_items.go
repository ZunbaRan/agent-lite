package shell

import (
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/applog"
	"agentlite/internal/macos"
	"agentlite/internal/memory"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// ==================== SINGLE-SOURCE-OF-TRUTH SETTING ITEMS ====================
//
// Every setting item in consoleSettingCatalog() renders through ONE canonical
// function: s.renderSettingItem(itemID, host). Both L3 Board Settings
// (HostBoard) and torn-out floating cards (HostFloatingCard, including legacy
// builtin:settings & builtin:setting) share this exact renderer and programmatic
// read/write API.

type SettingItemSnapshot struct {
	ID       string   `json:"id"`
	Tab      string   `json:"tab"`
	TabLabel string   `json:"tab_label"`
	Title    string   `json:"title"`
	Subtitle string   `json:"subtitle"`
	Type     string   `json:"type"` // "bool" | "enum" | "string" | "composite"
	Value    any      `json:"value"`
	Options  []string `json:"options,omitempty"`
}

type settingItemsExtState struct {
	apiKeyReplacing bool
	apiKeyDraft     string
	apiKeyMsg       string
}

var (
	settingItemsMu   sync.Mutex
	settingItemsExts = map[*Shell]*settingItemsExtState{}
)

func settingItemsExt(s *Shell) *settingItemsExtState {
	settingItemsMu.Lock()
	st, ok := settingItemsExts[s]
	settingItemsMu.Unlock()
	if ok {
		return st
	}
	settingItemsMu.Lock()
	defer settingItemsMu.Unlock()
	if st, ok = settingItemsExts[s]; ok {
		return st
	}
	st = &settingItemsExtState{}
	settingItemsExts[s] = st
	return st
}

// ==================== SHARED SIDE-EFFECT HELPERS ====================

func (s *Shell) applySurfaceThemeSkin(skin string) error {
	sk := strings.ToLower(strings.TrimSpace(skin))
	if !slices.Contains(theme.Skins, sk) {
		return fmt.Errorf("invalid theme skin %q (want one of %v)", skin, theme.Skins)
	}
	theme.SetSkin(sk)
	if s.settings != nil {
		s.settings.update(func(x *Settings) { x.Theme = sk })
	}
	s.themeSig().Set(theme.Pieces())
	s.recordSettingTouch("theme-skin")
	s.invalidate()
	return nil
}

func (s *Shell) applyFloatingBall(on bool) {
	if s.panel == nil {
		// Headless-safe: update persisted setting without creating a native OS window.
		if s.settings != nil {
			s.settings.update(func(x *Settings) { x.Ball = on })
		}
		if s.usage != nil {
			s.usage.log("ball_toggle", map[string]any{"on": on})
		}
	} else {
		s.setBall(on)
	}
	s.recordSettingTouch("floating-ball")
	s.invalidate()
}

func (s *Shell) applyAutoApproveLocalSetting(on bool) {
	if s.settings != nil {
		s.settings.update(func(x *Settings) {
			v := on
			x.AutoApproveLocal = &v
		})
	}
	s.recordSettingTouch("auto-approve-local")
	s.invalidate()
}

func (s *Shell) applySmartSuggestSetting(on bool) {
	if s.settings != nil {
		s.settings.update(func(x *Settings) {
			v := on
			x.SmartSuggest = &v
		})
	}
	if !on {
		s.clearSmartSuggestions(true)
	}
	s.recordSettingTouch("smart-suggest")
	s.invalidate()
}

func (s *Shell) applyMakeRoomSetting(on bool) {
	if s.settings != nil {
		s.settings.update(func(x *Settings) { x.MakeRoom = on })
	}
	s.arrange()
	s.recordSettingTouch("make-room")
	s.invalidate()
}

func (s *Shell) applyClipRecordSetting(record bool) {
	s.setClipPaused(!record, 0)
	s.recordSettingTouch("clip-record")
}

func (s *Shell) applyAgentNameSetting(name string) {
	n := strings.TrimSpace(name)
	if s.settings != nil {
		s.settings.update(func(x *Settings) { x.AgentName = n })
	}
	ve := viewsExt(s)
	ve.agentNameLoaded = true
	s.setStr("console:set:agentname", &ve.agentNameDraft, n)
	s.sess.scopeSent = false
	s.syncA2AIdentity()
	s.syncMainBotIdentity()
	s.recordSettingTouch("a2a-name")
	s.invalidate()
}

func maskAPIKey(raw string) string {
	k := strings.TrimSpace(raw)
	if k == "" {
		return ""
	}
	if len(k) <= 8 {
		return "sk-***"
	}
	return k[:3] + "…" + k[len(k)-4:]
}

// settingTitleStyle is a setting row's title in Quiet-M3E typography.
func settingTitleStyle() style.Attr {
	return style.Of(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
}

// ==================== SHARED SETTING CARD CHROME ====================

// renderSettingCardChrome wraps any setting item body:
//   - HostBoard: renders SurfaceLowest bordered card + highlight ring + top-right "↗ 拆出卡片" (or "已拆出 · 放回") button.
//   - HostFloatingCard: renders clean borderless content directly inside cardframe.go (zero double border/header).
func (s *Shell) renderSettingCardChrome(settingID, key string, host SurfaceHost, body func()) {
	if host == HostFloatingCard {
		ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(10)).Children(body)
		return
	}
	hl := settingID != "" && s.isSettingHighlighted(settingID)
	if inSettingsKit() {
		// Settings grid: inside an sGroup the item is one row of the group's card;
		// on its own it is one sgCard. A search / deep-link target is ringed
		// (card) or tinted (row) instead of carrying a "已定位" banner.
		if sgInGroup() {
			sgGroupItem(key, hl, body)
		} else {
			sgCardHL(key, hl, body)
		}
		return
	}
	lk := curLook()
	borderCol := lk.TileBorder
	borderW := lk.TileBorderW
	if hl {
		borderCol = lk.Accent.Primary.Alpha(0.45)
		borderW = 1.5
	}
	ui.Column().Key(key).Style(
		style.Width(style.Fill), style.Padding(lk.PadTileV, lk.PadTileH), style.Radius(lk.ROuter), style.Gap(10),
		style.Background(lk.Tile), style.BorderWidth(borderW), style.BorderColor(borderCol),
	).Children(func() {
		if hl {
			ui.Row().Key(key + "-chrome").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
				s.consolePill(s.tr("已定位", "Located"), lk.TonalBg, lk.Accent.Primary)
				ui.Text(s.tr("已为你定位到此设置项", "Navigated directly to this setting")).Style(
					style.FontSize(lk.Type.Caption), style.FontWeight(500), style.TextColor(theme.Ink3),
				)
			})
		}
		withContainerDepth(1, body)
	})
}

// ==================== CANONICAL SINGLE SETTING ITEM RENDERER ====================

// renderSettingItem renders ONE canonical setting item for either HostBoard or
// HostFloatingCard. Returns false only if itemID is unknown.
func (s *Shell) renderSettingItem(itemID string, host SurfaceHost) bool {
	canon := normalizeSettingItemID(itemID)
	if canon == "" {
		return false
	}
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}

	// Dynamic external MCP server item: mcp-<name>
	if strings.HasPrefix(canon, "mcp-") && canon != "mcp-list" {
		srvName := strings.TrimPrefix(canon, "mcp-")
		return s.renderSingleMCPSettingItem(srvName, host)
	}

	switch canon {
	case "default-model":
		curModel := st.Model
		if curModel == "" {
			curModel = Models[0]
		}
		curThink := wbClampThinkingForModel(curModel, st.Thinking)
		levels := wbSupportedThinkingLevels(curModel)

		s.renderSettingCardChrome("default-model", "c-set-models", host, func() {
			if host == HostBoard && !inSettingsKit() {
				ui.Text(s.tr("默认模型与思考深度", "Default Model & Thinking Depth")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("全局默认模型会同步应用于轻卡概览、主对话与新会话；思考深度按模型能力自动对齐。", "Default model syncs across Overview, Chat, and new sessions; thinking levels align to the selected model.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			}

			if len(Models) <= 3 {
				ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Padding(2, 0)).Children(func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(s.tr("默认模型", "Default Model")).Style(settingTitleStyle())
						ui.Text(curModel).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
					opts := make([]string, len(Models))
					activeIdx := 0
					for i, m := range Models {
						short := m
						if host == HostFloatingCard {
							if strings.Contains(m, "pro") {
								short = "Pro"
							} else if strings.Contains(m, "flash") {
								short = "Flash"
							}
						}
						opts[i] = short
						if curModel == m {
							activeIdx = i
						}
					}
					s.consoleSegmentedLabeled("set-mdl-seg", opts, Models, activeIdx, func(i int) {
						m := Models[i]
						nextThink := wbClampThinkingForModel(m, curThink)
						s.applyDefaultModelThinking(m, nextThink)
						s.consoleToast(s.tr("已切换默认模型：", "Model switched: ") + s.modelCapsuleLabel(m, nextThink))
					})
				})
			} else {
				accent := s.consoleAccent()
				ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(2, 0)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
						ui.Text(s.tr("默认模型", "Default Model")).Style(settingTitleStyle(), style.Grow(1))
						ui.Text(curModel).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
					for _, grp := range s.groupedCatalogModels(Models) {
						grp := grp
						ui.Column().Key("set-mdl-grp-"+grp.providerID).Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
							ui.Text(grp.title).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
							ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
								for _, m := range grp.models {
									m := m
									act := curModel == m
									bg, fg, bc, fw := theme.SurfaceLowest, theme.Ink2, theme.Line, style.Weight(500)
									if act {
										bg, fg, bc, fw = accent.Container, accent.OnContainer, accent.Primary.Alpha(0.45), style.Weight(600)
									}
									_, disp := catalogModelDisplayMeta(m)
									pillLbl := disp
									if host != HostFloatingCard && strings.Contains(m, "/") {
										shortID := m[strings.IndexByte(m, '/')+1:]
										if !strings.EqualFold(disp, shortID) {
											pillLbl = disp + " · " + shortID
										}
									}
									rad := float32(999)
									if inSettingsKit() {
										rad = mgBtnRadius
									}
									ui.Row().Key("set-mdl-chip-"+m).Style(
										style.Height(26), style.Padding(0, 10), style.Radius(rad), style.Align(style.Center),
										style.Background(bg), style.BorderWidth(1), style.BorderColor(bc),
										style.Cursor(style.CursorPointer),
									).Role(ui.RoleButton).Label(m).Tooltip(m).Children(func() {
										ui.Text(pillLbl).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
									}).OnClick(func() {
										nextThink := wbClampThinkingForModel(m, curThink)
										s.applyDefaultModelThinking(m, nextThink)
										s.consoleToast(s.tr("已切换默认模型：", "Model switched: ") + s.modelCapsuleLabel(m, nextThink))
									})
								}
							})
						})
					}
				})
			}

			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(curLook().Divider))

			ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Padding(4, 0)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("思考深度", "Thinking Depth")).Style(settingTitleStyle())
					if host == HostBoard {
						ui.Text(s.tr("当前配置：", "Active: ")+s.modelCapsuleLabel(curModel, curThink)).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					}
				})
				thinkLabels := make([]string, len(levels))
				thinkA11y := make([]string, len(levels))
				thinkIdx := 0
				for i, lv := range levels {
					lbl := s.thinkingDepthLabel(lv)
					thinkLabels[i] = lbl
					thinkA11y[i] = s.tr("思考：", "Think: ") + lbl
					if curThink == lv {
						thinkIdx = i
					}
				}
				s.consoleSegmentedLabeled("set-thk-seg", thinkLabels, thinkA11y, thinkIdx, func(i int) {
					lv := levels[i]
					s.applyDefaultModelThinking(curModel, lv)
					s.consoleToast(s.tr("已更新思考深度：", "Thinking updated: ") + s.modelCapsuleLabel(curModel, lv))
				})
			})
		})
		return true

	case "providers":
		s.renderProvidersSettingCard(host)
		return true

	case "api-key":
		se := settingItemsExt(s)
		keySig := s.strSig("setting:apikey:draft", &se.apiKeyDraft)
		saveKey := func() {
			v := strings.TrimSpace(keySig.Peek())
			if v == "" {
				return
			}
			s.SaveAPIKey(v)
			if s.onKey != nil {
				if err := s.onKey(v); err != nil {
					se.apiKeyMsg = err.Error()
					s.invalidate()
					return
				}
				s.completeProviderSetup("deepseek", true)
			}
			se.apiKeyMsg = s.tr("已保存至 ~/.agent_lite/setting.json。", "Saved to ~/.agent_lite/setting.json.")
			se.apiKeyReplacing = false
			s.setStr("setting:apikey:draft", &se.apiKeyDraft, "")
			s.recordSettingTouch("api-key")
			s.invalidate()
		}
		keyStatus := s.tr("未配置 · ~/.agent_lite/setting.json", "Missing · ~/.agent_lite/setting.json")
		if s.hasDeepSeekConfigured(st) {
			masked := maskAPIKey(st.DeepSeekAPIKey)
			if masked != "" {
				keyStatus = s.tr("已配置（", "Configured (") + masked + s.tr("）· ~/.agent_lite/setting.json", ") · ~/.agent_lite/setting.json")
			} else {
				keyStatus = s.tr("已保存于 ~/.agent_lite/setting.json", "Saved in ~/.agent_lite/setting.json")
			}
		}

		s.renderSettingCardChrome("api-key", "c-set-apikey", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("DeepSeek API 密钥", "DeepSeek API key")).Style(settingTitleStyle())
					ui.Text(keyStatus).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				btnLbl := s.tr("更换", "Replace")
				if se.apiKeyReplacing {
					btnLbl = s.tr("取消", "Cancel")
				}
				s.consoleQuietBtn("cset-key-replace", btnLbl, func() {
					se.apiKeyReplacing = !se.apiKeyReplacing
					se.apiKeyMsg = ""
					s.invalidate()
				})
			})
			if se.apiKeyReplacing || (host == HostFloatingCard && !s.hasDeepSeekConfigured(st)) {
				ui.Row().Key("cset-key-row").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					s.bindInput("setting:apikey:draft", &se.apiKeyDraft, nil).
						Password(true).Placeholder("sk-…").OnSubmit(saveKey).
						Key("cset-key-in").Label(s.tr("新 API 密钥", "New API key")).
						Style(style.Grow(1), s.consoleInputStyle())
					s.consolePrimaryBtn("cset-key-save", s.tr("保存", "Save"), saveKey)
				})
			}
			if se.apiKeyMsg != "" {
				ui.Text(se.apiKeyMsg).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
			}
		})
		return true

	case "smart-suggest":
		on := st.smartSuggestEnabled()
		s.renderSettingCardChrome("smart-suggest", "c-set-suggest", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("智能建议与 Tab 补全", "Smart Suggestions & Tab Completion")).Style(settingTitleStyle())
					ui.Text(s.tr("在输入框中根据当前上下文提供一键补全与后续建议芯片。", "Provide context-aware ghost completions and follow-up chips while typing.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("sw-smart-suggest", s.tr("智能建议与 Tab 补全", "Smart Suggestions"), on, func() {
					s.applySmartSuggestSetting(!on)
				})
			})
		})
		return true

	case "theme-skin":
		s.renderSettingCardChrome("theme-skin", "c-set-ui", host, func() {
			if host == HostBoard && !inSettingsKit() {
				ui.Text(s.tr("外观主题与默认呼出形态", "Appearance Theme & Launch Mode")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("自定义桌面客户端主题皮肤与默认打开形态。", "Choose theme skin and default launch mode.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			}

			ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Padding(4, 0)).Children(func() {
				ui.Text(s.tr("外观主题", "Theme")).Style(settingTitleStyle(), style.Grow(1), style.SingleLine(true))
				skinIDs := []string{theme.SkinPaper, theme.SkinSoftDark, theme.SkinDark, theme.SkinGlass}
				skinLabels := []string{s.tr("纸面", "Paper"), s.tr("柔暗", "Soft"), s.tr("深墨", "Dark"), s.tr("磨砂", "Glass")}
				skinIdx := 0
				for i, id := range skinIDs {
					if theme.Skin() == id {
						skinIdx = i
						break
					}
				}
				s.consoleSegmented("set-sk-seg", skinLabels, skinIdx, func(i int) {
					_ = s.applySurfaceThemeSkin(skinIDs[i])
				})
			})

			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(curLook().Divider))

			ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Padding(4, 0)).Children(func() {
				ui.Text(s.tr("默认呼出形态", "Default Mode")).Style(settingTitleStyle(), style.Grow(1), style.SingleLine(true))
				modeIDs := []string{ModeLite, ModePanel, ModeConsole}
				modeLabels := []string{s.tr("轻浮窗", "Lite"), s.tr("对话卡", "Chat"), s.tr("看板", "Board")}
				modeIdx := 0
				for i, id := range modeIDs {
					if st.Mode == id {
						modeIdx = i
						break
					}
				}
				s.consoleSegmented("set-md-seg", modeLabels, modeIdx, func(i int) {
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.Mode = modeIDs[i] })
					}
					s.recordSettingTouch("theme-skin")
					s.invalidate()
				})
			})
		})
		return true

	case "language":
		s.renderSettingCardChrome("language", "c-set-lang", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("语言 / Language", "Language / 语言")).Style(settingTitleStyle())
					ui.Text(s.tr("界面与新会话默认回复语言（当前会话保持原语言）", "Default UI and new-session reply language")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
				})
				langIDs := []string{LangZH, LangEN}
				langIdx := 0
				if st.Language == LangEN {
					langIdx = 1
				}
				s.consoleSegmented("cset-lang-seg", []string{"中文", "English"}, langIdx, func(i int) {
					if s.settings != nil {
						s.setLanguage(langIDs[i])
					} else {
						s.invalidate()
					}
					s.recordSettingTouch("language")
				})
			})
		})
		return true

	case "make-room":
		s.renderSettingCardChrome("make-room", "c-set-makeroom", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("卡片自动避让其他窗口", "Auto Make-Room for Cards")).Style(settingTitleStyle())
					ui.Text(s.tr("关闭后桌面卡片保持固定坐标，方便形成空间记忆", "Turn off to anchor desktop cards in place")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("cset-makeroom-sw", s.tr("卡片自动避让其他窗口", "Auto Make-Room for Cards"), st.MakeRoom, func() {
					s.applyMakeRoomSetting(!st.MakeRoom)
				})
			})
		})
		return true

	case "floating-ball":
		s.renderSettingCardChrome("floating-ball", "c-set-ball", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("桌面悬浮球与 Dock 图标", "Floating Ball & Dock Icon")).Style(settingTitleStyle())
					ui.Text(s.tr("在桌面角落保留一键呼出轻浮窗的常驻悬浮球", "Keep the desktop floating ball for quick access")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("cset-ball-sw", s.tr("显示桌面悬浮球", "Show Floating Ball"), st.Ball, func() {
					s.applyFloatingBall(!st.Ball)
				})
			})
		})
		return true

	case "update-alerts":
		updOn := st.EffectiveUpdateAlerts()
		s.renderSettingCardChrome("update-alerts", "c-set-upd", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("新版本提醒与自动更新", "Update Alerts & In-Place Updates")).Style(settingTitleStyle())
					ui.Text(s.tr("检测到新版本时提示原地更新，不丢失系统授权", "Notify on new versions with in-place TCC-safe updates")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("cset-upd-sw", s.tr("新版本提醒与自动更新", "Update Alerts"), updOn, func() {
					next := !updOn
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.UpdateAlerts = &next })
					}
					s.recordSettingTouch("update-alerts")
					s.invalidate()
				})
			})
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Text(s.updateSummaryText()).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.Grow(1), style.SingleLine(true))
				switch s.upd.status {
				case updChecking, updDownloading:
					fine(s.tr("检查中…", "Working…"))
				case updAvailable:
					s.consoleGhostBtn("cset-upd-rechk", s.tr("重新检查", "Recheck"), func() {
						s.checkUpdates(true)
					})
					s.consolePrimaryBtn("cset-upd-install", s.tr("升级 v"+s.upd.version, "Update v"+s.upd.version), func() {
						s.openFragment("builtin:update", nil, "user")
					})
				case updReady:
					s.consolePrimaryBtn("cset-upd-relaunch", s.updateReadyAction()+" →", func() {
						s.relaunchForUpdate()
					})
				default:
					s.consoleQuietBtn("cset-upd-chk", s.tr("检查更新", "Check"), func() {
						s.checkUpdates(true)
					})
				}
			})
		})
		return true

	case "developer-mode":
		s.renderSettingCardChrome("developer-mode", "c-set-devmode", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("开发者模式", "Developer Mode")).Style(settingTitleStyle())
					ui.Text(s.tr("显示执行轨迹、缓存命中率、MyGo 调试器与详细运行日志", "Show trace, cache hit rate, MyGo Inspector & diagnostic logs")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("cset-devmode-sw", s.tr("开发者模式", "Developer Mode"), st.DeveloperMode, func() {
					next := !st.DeveloperMode
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.DeveloperMode = next })
					}
					applog.SetDebug(next)
					applog.Info("settings", "developer_mode_changed", "enabled", next)
					s.recordSettingTouch("developer-mode")
					s.invalidate()
				})
			})
			ui.Row().Key("cset-nested-deleg-row").Style(style.Align(style.Center), style.Gap(10), style.Padding(8, 10), style.Radius(12), style.Background(theme.SurfaceLow)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("允许多层委派（独立子会话再派子会话）", "Allow Multi-Level Delegation")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("开启后，独立子会话可继续创建下级子会话；并行用量会明显增加（默认关闭）", "Allow delegated child sessions to spawn further child sessions (off by default)")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("cset-nested-deleg-sw", s.tr("允许多层委派", "Allow Multi-Level Delegation"), st.NestedDelegation, func() {
					next := !st.NestedDelegation
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.NestedDelegation = next })
					}
					applog.Info("settings", "nested_delegation_changed", "enabled", next)
					s.invalidate()
				})
			})
			ui.Row().Key("cset-inline-widgets-row").Style(style.Align(style.Center), style.Gap(10), style.Padding(8, 10), style.Radius(12), style.Background(theme.SurfaceLow)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("聊天正文内嵌 HTML Widget", "Inline HTML Widgets in Chat")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("在工作台与看板宽屏对话正文中直接嵌入零网络交互式图表与控件；关闭后自动退化为原生摘要卡片", "Embed zero-network interactive HTML charts/widgets inline in wide Workbench & Board chat; degrades to native summary cards when off")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("cset-inline-widgets-sw", s.tr("内嵌 HTML Widget", "Inline HTML Widgets"), s.IsInlineHTMLWidgetsEnabled(), func() {
					s.SetInlineHTMLWidgetsEnabled(!s.IsInlineHTMLWidgetsEnabled())
				})
			})
			ui.Row().Key("cset-dev-tools-row").Style(style.Gap(8), style.Wrap(true), style.Align(style.Center), style.Margin(4, 0, 0, 0)).Children(func() {
				s.consoleQuietBtn("cset-mygo-insp", s.tr("MyGo 调试器 (⌥⌘I)", "MyGo Inspector (⌥⌘I)"), func() {
					s.ToggleMyGoInspector()
				})
				s.consoleQuietBtn("cset-open-logs", s.tr("打开日志目录", "Open Logs Folder"), func() {
					s.OpenDiagnosticLogsFolder()
				})
			})
		})
		return true

	case "global-hotkeys":
		s.renderSettingCardChrome("global-hotkeys", "c-set-hotkeys", host, func() {
			lk := curLook()
			ui.Text(s.tr("全局快捷键速查", "Global Hotkeys")).Style(style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(s.tr("在任意桌面应用中均可随时呼出 Agent Lite 或直达检索与设置。", "Summon Agent Lite, Search, or Settings from any desktop app.")).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))

			hotkeys := []struct{ k, label, keys string }{
				{"hk-lite", s.tr("呼出轻浮窗", "Toggle Lite Bar"), platformText("⌥ Space")},
				{"hk-panel", s.tr("呼出侧边对话卡", "Toggle Side Panel"), platformText("⌥⇧ Space")},
				{"hk-cmdk", s.tr("全局检索（设置 / 对话 / 应用）", "Global Search"), platformText("⌘ K")},
				{"hk-set", s.tr("打开设置", "Open Settings"), platformText("⌘ ,")},
			}
			s.consoleList("hk-list", len(hotkeys), func(i int) {
				hk := hotkeys[i]
				s.consoleRow(hk.k, nil, func() {
					ui.Text(hk.label).Style(style.FontSize(lk.Type.Body), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
					ui.Box().Style(
						style.Padding(3, 8), style.Radius(8), style.Background(lk.TonalBg),
						style.NoShrink(true),
					).Children(func() {
						ui.Text(hk.keys).Style(style.Font(mono), style.FontSize(lk.Type.Caption), style.FontWeight(600), style.TextColor(lk.TonalFg))
					})
				})
			})
		})
		return true

	case "morning-brief":
		s.renderSettingCardChrome("morning-brief", "c-set-morning", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("晨间简报（每日 09:00）", "Morning Briefing (09:00)")).Style(settingTitleStyle())
					ui.Text(s.tr("每天早上自动整理今日日程、未完成高优待办与重点提醒。", "Summarize today's schedule, top todos, and reminders each morning.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("sw-morning-brief", s.tr("晨间简报", "Morning Briefing"), st.TodayBrief, func() {
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.TodayBrief = !x.TodayBrief })
					}
					s.recordSettingTouch("morning-brief")
					s.invalidate()
				})
			})
		})
		return true

	case "evening-review":
		s.renderSettingCardChrome("evening-review", "c-set-evening", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("晚间回顾（18:00 后）", "Evening Review (After 18:00)")).Style(settingTitleStyle())
					ui.Text(s.tr("傍晚自动汇总当日产出与未闭环事项，关闭后不再晚间推送打扰。", "Wrap up the day after 18:00. Turn off to stop evening pushes.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("sw-evening-review", s.tr("晚间回顾", "Evening Review"), st.TodayReview, func() {
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.TodayReview = !x.TodayReview })
					}
					s.recordSettingTouch("evening-review")
					s.invalidate()
				})
			})
		})
		return true

	case "auto-approve-local":
		autoLocal := st.EffectiveAutoApproveLocal()
		s.renderSettingCardChrome("auto-approve-local", "c-set-auto-approve", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text(s.tr("本地操作免审批模式", "Auto-Approve Local Actions")).Style(settingTitleStyle())
						if autoLocal {
							s.consolePill(s.tr("已开启 · 免打扰", "Enabled"), theme.OkBg, theme.OkFg)
						} else {
							s.consolePill(s.tr("逐条确认", "Ask Each Time"), theme.WaitBg, theme.WaitFg)
						}
					})
					ui.Text(s.tr("日常查看项目、读取本机文件与执行常规命令自动放行，不再弹出 bash 技术确认框；跨人 A2A 分享、对外发送与系统破坏命令始终受保护。", "Routine local reads and workspace commands run silently without technical bash popups. Cross-user A2A, outbound sends, and destructive commands remain protected.")).
						Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("sw-auto-approve", s.tr("切换本地操作免审批模式", "Toggle Local Auto-Approve"), autoLocal, func() {
					s.applyAutoApproveLocalSetting(!autoLocal)
				})
			})
		})
		return true

	case "perm-screen":
		items := s.permissionItems()
		missing := 0
		for _, it := range items {
			if !it.granted {
				missing++
			}
		}
		s.renderSettingCardChrome("perm-screen", "c-set-perms", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text(s.tr("macOS 系统权限", "macOS System Permissions")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
						if missing == 0 {
							s.consolePill(s.tr("全部已授权", "All Granted"), theme.OkBg, theme.OkFg)
						} else {
							s.consolePill(fmt.Sprintf(s.tr("%d 项待授权", "%d Needed"), missing), theme.WaitBg, theme.WaitFg)
						}
					})
					ui.Text(s.tr("所有感知与权限仅在本机运行生效，绝不上传屏幕内容。", "Permissions stay strictly local on your Mac.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleQuietBtn("cset-perm-refresh", s.tr("刷新状态", "Refresh"), func() {
					macos.RefreshNotificationsGranted()
					s.refreshPermissionsNow()
					s.consoleToast(s.tr("已刷新 macOS 权限状态", "Permissions refreshed"))
				})
			})

			for _, it := range items {
				it := it
				ui.Row().Key("cset-pr-"+it.key).Style(
					style.Padding(7, 12), style.Radius(11), style.Gap(10), style.Align(style.Center),
					style.Background(theme.SurfaceLow),
				).Children(func() {
					ui.Icon(it.icon).Style(style.FontSize(15), style.TextColor(theme.Ink2), style.NoShrink(true))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
							ui.Text(it.title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
							if it.granted {
								s.consolePill(s.tr("已授权", "Granted"), theme.OkBg, theme.OkFg)
							} else {
								s.consolePill(s.tr("未授权", "Not Granted"), theme.WaitBg, theme.WaitFg)
							}
						})
						ui.Text(it.desc).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
					if !it.granted {
						s.consoleTintedBtn("cset-grant-"+it.key, s.tr("前往授权", "Grant"), func() {
							macos.OpenPrivacyPane(it.key)
							s.recordSettingTouch("perm-screen")
						})
					}
				})
			}
		})
		return true

	case "clip-record":
		recording := !st.ClipPaused
		s.renderSettingCardChrome("clip-record", "c-set-clip", host, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text(s.tr("记录剪贴板历史", "Record Clipboard History")).Style(settingTitleStyle())
						if recording {
							s.consolePill(s.tr("记录中", "Recording"), theme.OkBg, theme.OkFg)
						} else {
							s.consolePill(s.tr("已暂停", "Paused"), theme.WaitBg, theme.WaitFg)
						}
					})
					ui.Text(s.tr("关闭即暂停记录本机复制内容；助理永远无法读取剪贴板明文。", "Turn off to pause recording. The assistant never reads clipboard contents.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("sw-clip-record", s.tr("切换记录剪贴板历史", "Toggle Clipboard Recording"), recording, func() {
					s.applyClipRecordSetting(!recording)
				})
			})

			if len(st.ClipExclude) > 0 && host == HostBoard {
				ui.Column().Style(style.Gap(6)).Children(func() {
					ui.Text(s.tr("永不记录的密码管理器与隐私应用：", "Always excluded password managers & private apps:")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
						seen := map[string]bool{}
						var names []string
						for _, bid := range st.ClipExclude {
							lbl := friendlyClipExcludeName(s, bid)
							if !seen[lbl] {
								seen[lbl] = true
								names = append(names, lbl)
							}
						}
						for i, lbl := range names {
							if i >= 6 {
								s.consolePill(fmt.Sprintf("+%d", len(names)-6), theme.SurfaceContainer, theme.Ink2)
								break
							}
							s.consolePill(lbl, theme.SurfaceContainer, theme.Ink2)
						}
					})
				})
			}
		})
		return true

	case "mcp-list":
		s.renderWithSurfaceHost(host, func() {
			s.consoleSettingsMCPSection()
		})
		return true

	case "conn-feishu":
		s.renderConnectorsSettingCard(host)
		return true

	case "domain-modules":
		s.renderProjectTemplatesSettingCard(host)
		return true

	case "channels-launchd":
		cd := s.ensureChannelsDreamsLoaded()
		s.renderWithSurfaceHost(host, func() {
			s.consoleLaunchdCard(cd)
		})
		return true

	case "a2a-name":
		ve := viewsExt(s)
		if !ve.agentNameLoaded {
			ve.agentNameLoaded = true
			s.setStr("console:set:agentname", &ve.agentNameDraft, strings.TrimSpace(st.AgentName))
		}
		node := s.A2ANode()
		snap := node.Status()
		machineName := ResolveMachineAgentName()
		placeholder := s.tr("默认使用机器名：", "Default machine name: ") + machineName

		s.renderSettingCardChrome("a2a-name", "c-set-a2a", host, func() {
			saveIdentity := func() {
				name := strings.TrimSpace(s.strSig("console:set:agentname", &ve.agentNameDraft).Peek())
				s.applyAgentNameSetting(name)
				if name == "" {
					s.viewsSetNotice(s.tr("已恢复默认机器名身份：", "Reverted to machine identity: ") + machineName)
				} else {
					s.viewsSetNotice(s.tr("已更新对外 Agent 身份名称：", "Updated Agent identity: ") + name)
				}
			}

			if host == HostBoard {
				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							ui.Text(s.tr("局域网 A2A 协同节点", "LAN A2A Collaboration Node")).Style(settingTitleStyle())
							if snap.Running {
								s.consolePill(s.tr("在线 · ", "Online · ")+snap.ListenAddr, theme.OkBg, theme.OkFg)
							} else {
								s.consolePill(s.tr("离线", "Offline"), theme.Paper3, theme.Ink3)
							}
						})
						ui.Text(fmt.Sprintf(s.tr("Agent ID: %s · 发现端口 %d · 在线同伴 %d / %d", "Agent ID: %s · Discovery %d · Online peers %d/%d"),
							snap.Identity.AgentID, snap.DiscoveryPort, snap.OnlinePeers, snap.TotalPeers)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
					})
					togLbl := s.tr("开启 LAN A2A", "Enable LAN A2A")
					if snap.Running {
						togLbl = s.tr("停止节点", "Stop Node")
					}
					s.consolePrimaryBtn("a2a-toggle-btn", togLbl, func() {
						if _, err := s.SetA2AEnabled(!snap.Running, 0); err != nil {
							s.viewsSetNotice(err.Error())
						} else {
							s.invalidate()
						}
					})
				})
			}

			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(s.tr("对外名称：", "Agent Name:")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.NoShrink(true))
				s.bindInput("console:set:agentname", &ve.agentNameDraft, nil).
					Placeholder(placeholder).
					OnSubmit(saveIdentity).Key("a2a-name-in").Label(s.tr("助理名称", "Agent name")).
					Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
				s.consoleQuietBtn("a2a-name-save", s.tr("保存身份", "Save"), saveIdentity)
			})
		})
		return true

	case "rules-optional":
		s.consoleSettingsRulesTab()
		return true
	}
	return false
}

func (s *Shell) loadProjectTemplateDrafts(ia *consoleIAState, tpl projectTemplateSpec) {
	ia.projTplSelectedID = tpl.Module.ID
	ia.projTplNameDraft = tpl.Module.Name
	ia.projTplSummaryDraft = tpl.Module.Summary
	ia.projTplRulesDraft = tpl.Instructions
	ia.projTplFoldersDraft = slices.Clone(tpl.Folders)
	s.setStr("console:ptpl:name", &ia.projTplNameDraft, tpl.Module.Name)
	s.setStr("console:ptpl:sum", &ia.projTplSummaryDraft, tpl.Module.Summary)
	s.setStr("console:ptpl:rules", &ia.projTplRulesDraft, tpl.Instructions)
	for idx, f := range ia.projTplFoldersDraft {
		s.setStr(fmt.Sprintf("console:ptpl:fn:%d", idx), &ia.projTplFoldersDraft[idx].Name, f.Name)
		s.setStr(fmt.Sprintf("console:ptpl:fu:%d", idx), &ia.projTplFoldersDraft[idx].UploadGuide, f.UploadGuide)
		s.setStr(fmt.Sprintf("console:ptpl:fa:%d", idx), &ia.projTplFoldersDraft[idx].AgentGuide, f.AgentGuide)
	}
}

// renderProjectTemplatesSettingCard renders 项目模板 (`domain-modules`):
// a previewable & editable Left-List / Right-Detail manager explaining and
// customizing each project template's guided directories and initial PROJECT/AGENTS rules.
func (s *Shell) renderProjectTemplatesSettingCard(host SurfaceHost) {
	ve := viewsExt(s)
	ia := iaExt(s)
	lk := curLook()
	tpls := s.effectiveProjectTemplates()

	// Compact fallback on narrow Floating Cards.
	if !inSettingsKit() || host != HostBoard {
		s.renderSettingCardChrome("domain-modules", "c-set-domains", host, func() {
			ui.Text(s.tr("项目模板", "Project Templates")).Style(style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(s.tr("新建项目时可选的预设模板，包含专属资料指引目录与初始项目指令。", "Templates for new projects, bundling guided directories and initial project instructions.")).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))
			s.consoleList("set-dom-list", len(tpls), func(i int) {
				dm := tpls[i].Module
				on := ve.isDomainEnabled(dm.ID)
				locked := dm.ID == "general"
				s.consoleRow("set-dom-"+dm.ID, nil, func() {
					s.consoleMonogram(dm)
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(dm.Name).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(dm.Summary).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))
					})
					if locked {
						s.consolePill(s.tr("底座常驻", "Base"), lk.TonalBg, theme.Ink3)
					} else {
						s.consoleToggleSwitch("dom-tog-"+dm.ID, dm.Name, on, func() {
							ve.domainEnabled[dm.ID] = !on
							_ = s.bizSetDomainEnabled(dm.ID, !on)
							s.recordSettingTouch("domain-modules")
							s.invalidate()
						})
					}
				})
			})
		})
		return
	}

	var sel *projectTemplateSpec
	for i := range tpls {
		if tpls[i].Module.ID == ia.projTplSelectedID {
			sel = &tpls[i]
			break
		}
	}
	if sel == nil && len(tpls) > 0 {
		sel = &tpls[0]
		ia.projTplSelectedID = sel.Module.ID
	}

	if ia.projTplAddOpen {
		closeAdd := func() {
			ia.projTplAddOpen = false
			ia.projTplNewErr = ""
			s.invalidate()
		}
		s.consoleModalDialog("cset-ptpl-add", s.tr("新建项目模板", "New Project Template"),
			s.tr("自定义项目类型、资料指引目录与初始项目指令，新建项目时可直接选用。", "Define a custom project template with guided folders and initial instructions."),
			480, closeAdd, func() {
				if ia.projTplNewErr != "" {
					ui.Text(ia.projTplNewErr).Style(style.FontSize(sgTextDesc), style.TextColor(theme.TomatoD))
				}
				s.bindInput("console:ptpl:newname", &ia.projTplNewName, nil).
					Placeholder(s.tr("模板名称，如 法务合规 / 学术研究", "Template name, e.g. Legal Review")).
					Key("cset-ptpl-newname").Style(style.Width(style.Fill), sgInputStyle())
				s.bindInput("console:ptpl:newsum", &ia.projTplNewSummary, nil).
					Placeholder(s.tr("一句话说明适用场景与包含内容", "One-line summary")).
					Key("cset-ptpl-newsum").Style(style.Width(style.Fill), sgInputStyle())
				modalFooter(func() {
					mgBtn("cset-ptpl-cancel", s.tr("取消", "Cancel"), mgOutline, false, closeAdd)
					mgBtn("cset-ptpl-create", s.tr("创建并编辑", "Create & Edit"), mgPrimary, false, func() {
						nm := strings.TrimSpace(s.strSig("console:ptpl:newname", &ia.projTplNewName).Peek())
						sum := strings.TrimSpace(s.strSig("console:ptpl:newsum", &ia.projTplNewSummary).Peek())
						if nm == "" {
							ia.projTplNewErr = s.tr("请输入模板名称", "Template name is required")
							s.invalidate()
							return
						}
						slug := memory.SanitizeSlug(nm)
						if slug == "" {
							slug = fmt.Sprintf("tpl-%d", time.Now().Unix()%100000)
						}
						for _, existing := range tpls {
							if existing.Module.ID == slug {
								slug = fmt.Sprintf("%s-%d", slug, time.Now().Unix()%1000)
								break
							}
						}
						if sum == "" {
							sum = s.tr("自定义项目模板（含资料目录指引与初始项目指令）", "Custom project template")
						}
						ov := bizProjectTemplateOverride{
							ID:           slug,
							Name:         nm,
							Badge:        nm,
							Summary:      sum,
							Instructions: "# " + nm + "\n- 优先参考本项目资料库与核验规范处理任务。",
							HasFolders:   true,
							Custom:       true,
						}
						if err := s.bizSaveProjectTemplate(ov); err != nil {
							ia.projTplNewErr = err.Error()
							s.invalidate()
							return
						}
						ve.domainEnabled[slug] = true
						ia.projTplAddOpen = false
						ia.projTplNewErr = ""
						s.setStr("console:ptpl:newname", &ia.projTplNewName, "")
						s.setStr("console:ptpl:newsum", &ia.projTplNewSummary, "")
						if created, ok := s.findProjectTemplate(slug); ok {
							s.loadProjectTemplateDrafts(ia, created)
							ia.projTplEditing = true
						}
						s.viewsSetNotice(s.tr("已创建项目模板：", "Created project template: ") + nm)
					})
				})
			})
	}

	ui.Column().Key("c-set-domains").Style(style.Width(style.Fill), style.Gap(sgStackY)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(sgInlineX)).Children(func() {
			ui.Text(s.tr("新建项目时按模板装配专属业务面板、「文件」指引目录与初始项目指令；点击左侧任一模板可预览或自定义编辑。",
				"Templates seed guided folders in Files and initial project instructions when creating a project. Select a template on the left to preview or edit.")).
				Style(style.FontSize(sgTextDesc), style.LineHeight(1.45), style.TextColor(theme.Ink3), style.Grow(1), style.MinWidth(0))
			mgBtn("cset-ptpl-new-btn", s.tr("+ 新建模板", "+ New Template"), mgOutline, true, func() {
				ia.projTplAddOpen = true
				ia.projTplNewErr = ""
				s.invalidate()
			})
		})

		sgSplitLayout("cset-ptpl-split", s.isSettingHighlighted("domain-modules"), func() {
			for _, tpl := range tpls {
				tpl := tpl
				dm := tpl.Module
				on := ve.isDomainEnabled(dm.ID)
				sgSplitCompactRow(
					"set-dom-nav-"+dm.ID,
					dm.Glyph,
					dm.Name,
					dm.Summary,
					sel != nil && sel.Module.ID == dm.ID,
					on, theme.OkFg, s.tr("已启用", "Enabled"),
					func() {
						ia.projTplSelectedID = dm.ID
						ia.projTplEditing = false
						s.invalidate()
					},
				)
			}
		}, func() {
			if sel == nil {
				return
			}
			dm := sel.Module
			on := ve.isDomainEnabled(dm.ID)
			locked := dm.ID == "general"

			ui.Row().Key("set-dom-hd-"+dm.ID).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
				s.consoleMonogram(dm)
				ui.Column().Style(style.Grow(1), style.MinWidth(160), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
						ui.Text(dm.Name).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
						if locked {
							sgChip(s.tr("底座常驻", "Base"), lk.TonalBg, theme.Ink3)
						} else if !sel.Builtin {
							sgChip(s.tr("自定义模板", "Custom"), lk.Accent.Container, lk.Accent.OnContainer)
						} else if sel.Customized {
							sgChip(s.tr("已自定义", "Customized"), lk.Accent.Container, lk.Accent.OnContainer)
						} else {
							sgChip(s.tr("内置预设", "Built-in"), theme.SurfaceContainer, theme.Ink2)
						}
					})
					ui.Text(dm.Summary).Style(style.FontSize(sgTextDesc), style.LineHeight(1.45), style.TextColor(theme.Ink2))
				})

				if !ia.projTplEditing {
					mgBtn("dom-edit-"+dm.ID, s.tr("编辑模板", "Edit"), mgOutline, true, func() {
						s.loadProjectTemplateDrafts(ia, *sel)
						ia.projTplEditing = true
						s.invalidate()
					})
					if sel.Builtin && sel.Customized {
						mgBtn("dom-reset-"+dm.ID, s.tr("恢复默认", "Reset"), mgGhost, true, func() {
							_ = s.bizResetOrDeleteProjectTemplate(dm.ID)
							s.viewsSetNotice(s.tr("已恢复默认模板：", "Reset template to default: ") + dm.Name)
						})
					} else if !sel.Builtin {
						mgBtn("dom-del-"+dm.ID, s.tr("删除", "Delete"), mgDanger, true, func() {
							_ = s.bizResetOrDeleteProjectTemplate(dm.ID)
							delete(ve.domainEnabled, dm.ID)
							ia.projTplSelectedID = "product-dev"
							s.viewsSetNotice(s.tr("已删除自定义模板：", "Deleted custom template: ") + dm.Name)
						})
					}
				}
				if !locked {
					sgSwitch("dom-tog-"+dm.ID, s.tr("启用 ", "Enable ")+dm.Name, on, func() {
						ve.domainEnabled[dm.ID] = !on
						_ = s.bizSetDomainEnabled(dm.ID, !on)
						s.recordSettingTouch("domain-modules")
						s.invalidate()
					})
				}
			})

			sgRuleLine()

			if ia.projTplEditing {
				ui.Column().Key("dom-editor-"+dm.ID).Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
					ui.Text(s.tr("模板名称与简介", "Template Name & Summary")).Style(style.FontSize(sgTextCap), style.FontWeight(600), style.TextColor(theme.Ink2))
					s.bindInput("console:ptpl:name", &ia.projTplNameDraft, nil).
						Placeholder(s.tr("模板名称", "Template name")).
						Key("dom-in-name").Style(style.Width(style.Fill), sgInputStyle())
					s.bindInput("console:ptpl:sum", &ia.projTplSummaryDraft, nil).
						Placeholder(s.tr("模板一句话简介", "Template summary")).
						Key("dom-in-sum").Style(style.Width(style.Fill), sgInputStyle())

					ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
						ui.Text(s.tr("预设资料目录与 Agent 约束", "Guided Folders & Agent Constraints")).Style(style.FontSize(sgTextCap), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1))
						mgBtn("dom-add-folder", s.tr("+ 添加目录", "+ Add Folder"), mgOutline, true, func() {
							idx := len(ia.projTplFoldersDraft)
							nf := consoleBusinessFolder{
								ID:       fmt.Sprintf("bm-%s-%d", dm.ID, time.Now().UnixNano()%100000),
								DomainID: dm.ID,
							}
							ia.projTplFoldersDraft = append(ia.projTplFoldersDraft, nf)
							s.setStr(fmt.Sprintf("console:ptpl:fn:%d", idx), &ia.projTplFoldersDraft[idx].Name, "")
							s.setStr(fmt.Sprintf("console:ptpl:fu:%d", idx), &ia.projTplFoldersDraft[idx].UploadGuide, "")
							s.setStr(fmt.Sprintf("console:ptpl:fa:%d", idx), &ia.projTplFoldersDraft[idx].AgentGuide, "")
							s.invalidate()
						})
					})
					for idx := range ia.projTplFoldersDraft {
						idx := idx
						ui.Column().Key(fmt.Sprintf("dom-fld-ed-%d", idx)).Style(
							style.Width(style.Fill), style.Padding(10, 12), style.Radius(lk.RInner), style.Gap(6),
							style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(lk.Divider),
						).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
								s.bindInput(fmt.Sprintf("console:ptpl:fn:%d", idx), &ia.projTplFoldersDraft[idx].Name, nil).
									Placeholder(s.tr("目录名称（如：架构规范）", "Folder name")).
									Key(fmt.Sprintf("dom-fn-%d", idx)).Style(style.Grow(1), sgInputStyle())
								mgBtn(fmt.Sprintf("dom-fdel-%d", idx), s.tr("移除", "Remove"), mgGhost, true, func() {
									for k := range ia.projTplFoldersDraft {
										ia.projTplFoldersDraft[k].Name = s.strSig(fmt.Sprintf("console:ptpl:fn:%d", k), &ia.projTplFoldersDraft[k].Name).Peek()
										ia.projTplFoldersDraft[k].UploadGuide = s.strSig(fmt.Sprintf("console:ptpl:fu:%d", k), &ia.projTplFoldersDraft[k].UploadGuide).Peek()
										ia.projTplFoldersDraft[k].AgentGuide = s.strSig(fmt.Sprintf("console:ptpl:fa:%d", k), &ia.projTplFoldersDraft[k].AgentGuide).Peek()
									}
									ia.projTplFoldersDraft = append(ia.projTplFoldersDraft[:idx], ia.projTplFoldersDraft[idx+1:]...)
									for k, f := range ia.projTplFoldersDraft {
										s.setStr(fmt.Sprintf("console:ptpl:fn:%d", k), &ia.projTplFoldersDraft[k].Name, f.Name)
										s.setStr(fmt.Sprintf("console:ptpl:fu:%d", k), &ia.projTplFoldersDraft[k].UploadGuide, f.UploadGuide)
										s.setStr(fmt.Sprintf("console:ptpl:fa:%d", k), &ia.projTplFoldersDraft[k].AgentGuide, f.AgentGuide)
									}
									s.invalidate()
								})
							})
							s.bindInput(fmt.Sprintf("console:ptpl:fu:%d", idx), &ia.projTplFoldersDraft[idx].UploadGuide, nil).
								Placeholder(s.tr("上传资料指引（给人看的整理说明）", "Upload guide for users")).
								Key(fmt.Sprintf("dom-fu-%d", idx)).Style(style.Width(style.Fill), sgInputStyle())
							s.bindInput(fmt.Sprintf("console:ptpl:fa:%d", idx), &ia.projTplFoldersDraft[idx].AgentGuide, nil).
								Placeholder(s.tr("Agent 调用约束（处理任务时的核对要求）", "Constraint for the Agent")).
								Key(fmt.Sprintf("dom-fa-%d", idx)).Style(style.Width(style.Fill), sgInputStyle())
						})
					}

					ui.Text(s.tr("初始项目指令（新建该项目类型时自动写入项目 AGENTS.md）", "Initial Project Instructions (seeded into project AGENTS.md on creation)")).
						Style(style.FontSize(sgTextCap), style.FontWeight(600), style.TextColor(theme.Ink2))
					s.bindArea("console:ptpl:rules", &ia.projTplRulesDraft, nil).Lines(5, 9).
						Placeholder(s.tr("输入新建项目时默认装配的项目规则与检查清单…", "Default project instructions…")).
						Key("dom-in-rules").Style(
						style.Width(style.Fill), style.Padding(10, 12), style.Radius(lk.RField),
						style.Background(lk.Field), style.BorderWidth(1), style.BorderColor(lk.Divider),
						style.Font(mono), style.FontSize(11.5),
					)

					ui.Row().Style(style.Justify(style.End), style.Gap(8)).Children(func() {
						mgBtn("dom-cancel-"+dm.ID, s.tr("取消", "Cancel"), mgOutline, false, func() {
							ia.projTplEditing = false
							s.invalidate()
						})
						mgBtn("dom-save-"+dm.ID, s.tr("保存模板", "Save Template"), mgPrimary, false, func() {
							nm := strings.TrimSpace(s.strSig("console:ptpl:name", &ia.projTplNameDraft).Peek())
							sum := strings.TrimSpace(s.strSig("console:ptpl:sum", &ia.projTplSummaryDraft).Peek())
							rules := strings.TrimSpace(s.strSig("console:ptpl:rules", &ia.projTplRulesDraft).Peek())
							if nm == "" {
								nm = dm.Name
							}
							var savedFolders []bizProjectTemplateFolder
							for k, f := range ia.projTplFoldersDraft {
								fn := strings.TrimSpace(s.strSig(fmt.Sprintf("console:ptpl:fn:%d", k), &ia.projTplFoldersDraft[k].Name).Peek())
								fu := strings.TrimSpace(s.strSig(fmt.Sprintf("console:ptpl:fu:%d", k), &ia.projTplFoldersDraft[k].UploadGuide).Peek())
								fa := strings.TrimSpace(s.strSig(fmt.Sprintf("console:ptpl:fa:%d", k), &ia.projTplFoldersDraft[k].AgentGuide).Peek())
								if fn == "" {
									continue
								}
								fid := f.ID
								if fid == "" {
									fid = fmt.Sprintf("bm-%s-%d", dm.ID, k+1)
								}
								savedFolders = append(savedFolders, bizProjectTemplateFolder{
									ID:          fid,
									Name:        fn,
									UploadGuide: fu,
									AgentGuide:  fa,
								})
							}
							ov := bizProjectTemplateOverride{
								ID:           dm.ID,
								Name:         nm,
								Badge:        nm,
								Glyph:        dm.Glyph,
								Seed:         dm.Seed,
								Summary:      sum,
								Instructions: rules,
								Folders:      savedFolders,
								HasFolders:   true,
								Custom:       !sel.Builtin,
							}
							if err := s.bizSaveProjectTemplate(ov); err != nil {
								s.viewsSetNotice(err.Error())
								return
							}
							ia.projTplEditing = false
							s.recordSettingTouch("domain-modules")
							s.viewsSetNotice(s.tr("已保存项目模板：", "Saved project template: ") + nm)
						})
					})
				})
				return
			}

			// Read-only preview mode: Guided Directories + Initial Project Instructions
			ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				ui.Text(fmt.Sprintf(s.tr("预设资料目录（%d）", "Guided Directories (%d)"), len(sel.Folders))).
					Style(style.FontSize(sgTextCap), style.FontWeight(600), style.TextColor(theme.Ink2))
				if len(sel.Folders) == 0 {
					ui.Text(s.tr("该模板不额外挂载专项资料目录，使用通用文件空间（点击右上角「编辑模板」可添加专属目录）。",
						"Uses universal file folders. Click Edit above to add template-specific guided folders.")).
						Style(style.FontSize(sgTextDesc), style.TextColor(theme.Ink3))
				} else {
					for _, bf := range sel.Folders {
						bf := bf
						ui.Column().Key("dom-prev-f-"+bf.ID).Style(
							style.Width(style.Fill), style.Padding(10, 12), style.Radius(lk.RInner), style.Gap(4),
							style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(lk.Divider),
						).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
								ui.Icon(lucide.FolderOpen()).Style(style.FontSize(13), style.TextColor(lk.Accent.Primary), style.NoShrink(true))
								ui.Text(bf.Name).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
							})
							if bf.UploadGuide != "" {
								ui.Text(s.tr("上传指引：", "Upload: ")+bf.UploadGuide).Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink2))
							}
							if bf.AgentGuide != "" {
								ui.Text(s.tr("Agent 约束：", "Agent: ")+bf.AgentGuide).Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3))
							}
						})
					}
				}
			})

			ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
				ui.Text(s.tr("初始项目指令预览（AGENTS.md）", "Initial Project Instructions Preview (AGENTS.md)")).
					Style(style.FontSize(sgTextCap), style.FontWeight(600), style.TextColor(theme.Ink2))
				ui.Column().Key("dom-prev-rules-"+dm.ID).Style(
					style.Width(style.Fill), style.Padding(10, 12), style.Radius(lk.RInner),
					style.Background(lk.TonalBg),
				).Children(func() {
					ui.Text(sel.Instructions).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
				})
			})
		})
	})
}

func (s *Shell) renderSingleMCPSettingItem(srvName string, host SurfaceHost) bool {
	if s.mcpStore == nil {
		return false
	}
	srvs, err := s.mcpStore.List()
	if err != nil {
		return false
	}
	var target *sysmgr.MCPServer
	for i := range srvs {
		if !srvs[i].Builtin && strings.EqualFold(srvs[i].Name, srvName) {
			target = &srvs[i]
			break
		}
	}
	if target == nil {
		return false
	}
	srv := *target
	itemID := "mcp-" + srv.Name
	enabled := srv.IsEnabled()
	short, desc, pBg, pFg := s.mcpExposureMeta(srv.EffectiveExposure())

	s.renderSettingCardChrome(itemID, "c-set-"+itemID, host, func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text("MCP · "+srv.Name).Style(settingTitleStyle())
			s.consolePill(short+" · "+desc, pBg, pFg)
			ui.Spacer()
			s.consoleToggleSwitch("cset-mcp-single-en-"+srv.Name, srv.Name, enabled, func() {
				_ = s.mcpStore.SetEnabled(srv.Name, !enabled)
				s.recordSettingTouch(itemID)
				s.reloadAgentAsync(s.tr("已更新 MCP 状态：", "Updated MCP: ") + srv.Name)
			})
		})
		ui.Text(srv.TransportSummary()).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
			curExp := srv.EffectiveExposure()
			for _, exp := range sysmgr.Exposures {
				exp := exp
				eShort, _, _, _ := s.mcpExposureMeta(exp)
				active := curExp == exp
				bg, fg, fw := theme.SurfaceLow, theme.Ink2, style.Weight(500)
				if active {
					bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
				}
				ui.Row().Key("cset-mcp-single-exp-"+srv.Name+"-"+exp).Style(
					style.Height(26), style.Padding(0, 10), style.Radius(999), style.Align(style.Center),
					style.Background(bg), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(srv.Name + " " + eShort).Children(func() {
					ui.Text(eShort).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
				}).OnClick(func() {
					_ = s.mcpStore.SetExposure(srv.Name, exp)
					s.recordSettingTouch(itemID)
					s.reloadAgentAsync(fmt.Sprintf("%s → %s", srv.Name, eShort))
				})
			}
		})
	})
	return true
}

// ==================== RESPONSIVE SETTINGS CARD GRID HELPERS ====================

// settingsGridCardStyle returns crisp Paper/Dark/SoftDark/Glass card styling
// for top-level (depth-0) settings cards placed directly on the canvas
// (strictly obeying the One-Container Rule — never nested inside an outer box).
func settingsGridCardStyle(lk theme.Look, highlighted bool) style.Attr {
	borderCol := lk.TileBorder
	borderW := lk.TileBorderW
	if borderW <= 0 {
		borderW = 1
		borderCol = theme.Outline
	}
	hoverBg := theme.Surface
	hoverBorder := theme.Outline
	if theme.IsDark() {
		hoverBg = lk.RowHover.Over(lk.Tile)
		hoverBorder = theme.PureWhite.Alpha(0.15)
	} else {
		hoverBorder = lk.Accent.Primary.Alpha(0.28)
	}
	if highlighted {
		borderCol = lk.Accent.Primary.Alpha(0.55)
		borderW = 1.5
		hoverBorder = borderCol
	}
	return style.Of(
		style.Width(style.Fill),
		style.Grow(1),
		style.MinWidth(0),
		style.Padding(13, 14),
		style.Radius(settingsGridCardRadius(lk)),
		style.Gap(9),
		style.Background(lk.Tile),
		style.BorderWidth(borderW),
		style.BorderColor(borderCol),
		style.Hover(style.Of(
			style.Background(hoverBg),
			style.BorderColor(hoverBorder),
		)),
	)
}

// settingsGridCardRadius returns the Look's outer tile radius.
func settingsGridCardRadius(lk theme.Look) float32 {
	return lk.ROuter
}

func (s *Shell) consoleCardQuietBtn(key, label string, onClick func()) ui.Element {
	lk := curLook()
	bdCol := theme.Outline
	fg := theme.Ink2
	if lk.E >= 0.5 {
		bdCol = lk.Identity.Primary.Alpha(0.30)
		fg = lk.Identity.OnContainer
	}
	return ui.Row().Key(key).Style(
		style.Height(28), style.Padding(0, 11), style.Radius(999), style.Align(style.Center),
		style.Background(style.Transparent), style.BorderWidth(1), style.BorderColor(bdCol),
		style.Hover(style.Background(lk.RowHover)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	}).OnClick(onClick)
}

func (s *Shell) consoleCardGhostBtn(key, label string, onClick func()) ui.Element {
	lk := curLook()
	return ui.Row().Key(key).Style(
		style.Height(26), style.Padding(0, 8), style.Radius(999), style.Align(style.Center),
		style.Background(style.Transparent), style.Hover(style.Background(lk.RowHover)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(lk.Accent.Primary), style.SingleLine(true))
	}).OnClick(onClick)
}

func (s *Shell) consoleCardMutedGhostBtn(key, label string, danger bool, onClick func()) ui.Element {
	lk := curLook()
	hoverBg := lk.RowHover
	fg := theme.Ink2
	if danger {
		hoverBg = theme.ErrBg
		fg = theme.TomatoD
	}
	return ui.Row().Key(key).Style(
		style.Height(26), style.Padding(0, 8), style.Radius(999), style.Align(style.Center),
		style.Background(style.Transparent), style.Hover(style.Background(hoverBg)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	}).OnClick(onClick)
}

// renderSettingHighlightBanner displays the canonical "已定位" deep-link banner
// for borderless card-grid setting sections (One-Container Rule compliant).
func (s *Shell) renderSettingHighlightBanner(settingID, key string) {
	if settingID == "" || !s.isSettingHighlighted(settingID) {
		return
	}
	lk := curLook()
	ui.Row().Key(key).Style(
		style.Width(style.Fill), style.Align(style.Center), style.Gap(8),
		style.Padding(7, 12), style.Radius(lk.RInner),
		style.Background(lk.Accent.Container.Over(lk.Tile)),
		style.BorderWidth(1), style.BorderColor(lk.Accent.Primary.Alpha(0.32)),
	).Children(func() {
		s.consolePill(s.tr("已定位", "Located"), lk.Accent.Primary, lk.Accent.OnPrimary)
		ui.Text(s.tr("已为你定位到此设置项", "Navigated directly to this setting")).Style(
			style.FontSize(lk.Type.Caption), style.FontWeight(500), style.TextColor(lk.Accent.OnContainer),
		)
	})
}

// settingsCardGridCols computes the responsive column count for Settings card grids:
//   - Wide/standard Board (availW >= minThreeColW, default 860): 3 columns (~305-320px/card)
//   - Medium Board (minTwoColW .. < minThreeColW, default 560..859): 2 columns
//   - Narrow Board (< minTwoColW) or HostFloatingCard: 1 column
func settingsCardGridCols(host SurfaceHost, availW, minTwoColW, minThreeColW float32) int {
	if host == HostFloatingCard {
		return 1
	}
	if minTwoColW <= 0 {
		minTwoColW = 560
	}
	if minThreeColW <= 0 {
		minThreeColW = 860
	}
	if availW >= minThreeColW {
		return 3
	}
	if availW >= minTwoColW {
		return 2
	}
	return 1
}

// renderSettingsCardGrid lays out count equal-width, equal-height cards in a
// responsive 3-column grid on wide/standard boards (>= 860px), 2 columns on
// medium panes (560..<860px), and 1 column on narrow panes or floating cards,
// with an optional full-width slot immediately below any row (e.g. an expanded
// connector manifest inspector).
func (s *Shell) renderSettingsCardGrid(
	key string,
	host SurfaceHost,
	minTwoColW float32,
	count int,
	renderCard func(i int),
	renderAfterRow func(rowStart, rowEnd int),
) {
	if count <= 0 {
		return
	}
	const minThreeColW float32 = 860
	container := ui.Box().Key(key).Style(style.Width(style.Fill), style.Position(style.Relative))
	boxSize := container.Size()
	container.Children(func() {
		lookDynamic(func() {
			w := boxSize.Get().Width
			if w <= 0 {
				w = s.currentSurfaceWidth()
				if host == HostBoard {
					if s.console.view == cViewSettings {
						maxW := settingsTabMaxWidth(viewsExt(s).settingsTab)
						if w > maxW {
							w = maxW
						}
					}
					w = max(0, w-56) // c-set-body horizontal padding (28 + 28)
				}
			}
			cols := settingsCardGridCols(host, w, minTwoColW, minThreeColW)
			ui.Column().Key(fmt.Sprintf("%s-c%d", key, cols)).Style(
				style.Width(style.Fill), style.Gap(12),
			).Children(func() {
				for r := 0; r < count; r += cols {
					rowEnd := min(r+cols, count)
					if cols == 1 {
						idx := r
						ui.Column().Key(fmt.Sprintf("%s-cell-%d", key, idx)).Style(
							style.Width(style.Fill), style.MinWidth(0),
						).Children(func() {
							withContainerDepth(0, func() {
								renderCard(idx)
							})
						})
					} else {
						ui.Row().Key(fmt.Sprintf("%s-row-%d", key, r)).Style(
							style.Width(style.Fill), style.Gap(12), style.Align(style.Stretch),
						).Children(func() {
							for c := 0; c < cols; c++ {
								idx := r + c
								if idx < count {
									ui.Column().Key(fmt.Sprintf("%s-cell-%d", key, idx)).Style(
										style.Grow(1), style.Basis(0), style.MinWidth(0),
									).Children(func() {
										withContainerDepth(0, func() {
											renderCard(idx)
										})
									})
								} else {
									// Empty track preserves uniform 1/cols width on incomplete trailing rows.
									ui.Box().Key(fmt.Sprintf("%s-sp-%d-%d", key, r, c)).Style(
										style.Grow(1), style.Basis(0), style.MinWidth(0),
									)
								}
							}
						})
					}
					if renderAfterRow != nil {
						renderAfterRow(r, rowEnd)
					}
				}
			})
		})
	})
}

func connectorVisualMeta(c sysmgr.Connector) (glyph, seedName string) {
	switch c.ID {
	case "feishu":
		return "飞", theme.SeedTeal
	case "wechat":
		return "微", theme.SeedMoss
	case "notion":
		return "N", theme.SeedSlate
	case "apple-pim":
		return "历", theme.SeedTerracotta
	case "obsidian":
		return "O", theme.SeedIris
	case "github":
		return "GH", theme.SeedSlate
	case "gitlab":
		return "GL", theme.SeedTerracotta
	case "jira":
		return "J", theme.SeedSlate
	case "email":
		return "@", theme.SeedOchre
	case "linear":
		return "L", theme.SeedIris
	case "slack":
		return "#", theme.SeedRose
	case "local-data":
		return "DB", theme.SeedMoss
	case "google-workspace":
		return "G", theme.SeedTeal
	}
	seedName = theme.SeedSlate
	switch c.Category {
	case "workspace":
		seedName = theme.SeedTeal
	case "comms":
		seedName = theme.SeedMoss
	case "dev":
		seedName = theme.SeedSlate
	case "knowledge":
		seedName = theme.SeedIris
	case "local":
		seedName = theme.SeedOchre
	case "plugin":
		seedName = theme.SeedRose
	}
	rs := []rune(strings.TrimSpace(c.Name))
	if len(rs) > 0 {
		glyph = strings.ToUpper(string(rs[0]))
	} else {
		glyph = "C"
	}
	return glyph, seedName
}

func renderConnectorMonogram(lk theme.Look, glyph, seedName string) {
	seed := theme.Seed(seedName)
	bg := seed.Container.Over(lk.Tile)
	fontSize := float32(12.5)
	if len([]rune(glyph)) >= 2 {
		fontSize = 10.5
	}
	ui.Box().Style(
		style.Width(30), style.Height(30), style.Radius(9),
		style.Background(bg),
		style.BorderWidth(1), style.BorderColor(seed.Primary.Alpha(0.20)),
		style.NoShrink(true),
	).Children(func() {
		ui.Text(glyph).Style(
			style.Font(theme.Display), style.FontSize(fontSize), style.FontWeight(700),
			style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin),
		)
	})
}

func stripLeadingMarkdownHeading(raw string) string {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n"), "\n")
	var kept []string
	skippedHeading := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if !skippedHeading && strings.HasPrefix(t, "#") {
			skippedHeading = true
			continue
		}
		if t == "" && len(kept) == 0 {
			continue
		}
		kept = append(kept, strings.TrimPrefix(strings.TrimPrefix(t, "- "), "* "))
	}
	out := strings.TrimSpace(strings.Join(kept, " · "))
	if out == "" {
		return strings.TrimSpace(raw)
	}
	return out
}

func (s *Shell) renderOptionalRulesSettingSection(host SurfaceHost) {
	ve := viewsExt(s)
	lk := curLook()
	ui.Column().Key("c-set-rules-l2").Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
		s.renderSettingHighlightBanner("rules-optional", "c-set-rules-l2-hl")

		if s.mem == nil {
			ui.Column().Style(settingsGridCardStyle(lk, false)).Children(func() {
				ui.Text(s.tr("记忆工作区尚未初始化。", "Memory workspace unavailable.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			})
			return
		}
		snap := s.mem.ListRules()
		enabledCount := 0
		for _, opt := range snap.Optional {
			if opt.Enabled {
				enabledCount++
			}
		}

		// Section header directly on canvas (One-Container Rule)
		ui.Row().Key("c-set-rules-l2-hd").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(200), style.Gap(3)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(7), style.Wrap(true)).Children(func() {
					ui.Icon(lucide.SlidersHorizontal()).Style(style.FontSize(14), style.TextColor(lk.Accent.Primary), style.NoShrink(true))
					ui.Text(fmt.Sprintf(s.tr("L2 · 团队可选规则（%d）", "L2 · Optional Rules (%d)"), len(snap.Optional))).Style(
						style.FontSize(14.5), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					if enabledCount > 0 {
						s.consolePill(fmt.Sprintf(s.tr("%d 已启用", "%d active"), enabledCount), theme.OkBg, theme.OkFg)
					}
				})
				ui.Text(s.tr("按业务场景随时启停的团队协作规范（org/rules/*.md），严格服从 L1 强制红线。",
					"Toggleable team rulebooks per workflow (org/rules/*.md), strictly subordinate to L1.")).
					Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink3))
			})
			s.consoleQuietBtn("set-add-opt", s.tr("+ 新增可选规则", "+ Add Optional"), func() {
				ve.addRuleOpen = true
				ve.addRuleTier = "optional"
				ve.rulesEditOptSlug = ""
				ve.rulesEditOptEnabled = true
				s.setStr("console:rule:title", &ve.addRuleTitle, "")
				s.setStr("console:rule:body", &ve.addRuleBody, "")
				s.invalidate()
			})
		})

		if host == HostFloatingCard && ve.addRuleOpen {
			s.renderInlineAddRuleForm(snap)
		}

		if len(snap.Optional) == 0 {
			ui.Row().Key("sopt-empty").Style(
				style.Width(style.Fill), style.Padding(16, 18), style.Radius(lk.ROuter), style.Gap(12), style.Align(style.Center),
				style.Background(lk.Tile), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
			).Children(func() {
				seed := theme.Seed(theme.SeedSlate)
				ui.Box().Style(
					style.Width(36), style.Height(36), style.Radius(10),
					style.Background(seed.Container.Over(lk.Tile)), style.NoShrink(true),
				).Children(func() {
					ui.Icon(lucide.BookOpen()).Style(style.FontSize(16), style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(s.tr("暂无团队可选规则", "No Optional Rules Yet")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("暂无团队可选规则，可点击右上角添加法务口径、邮件规范或代码评审标准。", "No optional rules yet. Add toggleable rulebooks for legal, email, or review standards.")).
						Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink3))
				})
				s.consoleTintedBtn("sopt-empty-add", s.tr("创建规则", "Create Rule"), func() {
					ve.addRuleOpen = true
					ve.addRuleTier = "optional"
					ve.rulesEditOptSlug = ""
					ve.rulesEditOptEnabled = true
					s.setStr("console:rule:title", &ve.addRuleTitle, "")
					s.setStr("console:rule:body", &ve.addRuleBody, "")
					s.invalidate()
				})
			})
			return
		}

		s.renderSettingsCardGrid("sopt-grid", host, 560, len(snap.Optional), func(i int) {
			opt := snap.Optional[i]
			cardLook := curLook()
			seed := theme.Seed(theme.SeedTeal)
			iconBg, iconFg := theme.SurfaceContainer, theme.Ink3
			stLbl, stBg, stFg := s.tr("已停用", "Disabled"), theme.SurfaceContainer, theme.Ink3
			if theme.IsDark() {
				stFg = theme.Ink2
			}
			if opt.Enabled {
				iconBg, iconFg = seed.Container.Over(cardLook.Tile), seed.OnContainer
				stLbl, stBg, stFg = s.tr("已启用", "Active"), theme.OkBg, theme.OkFg
			}
			editing := ve.addRuleOpen && ve.addRuleTier == "optional" && ve.rulesEditOptSlug == opt.Slug

			ui.Column().Key("sopt-"+opt.Slug).Style(settingsGridCardStyle(cardLook, editing)).Children(func() {
				withContainerDepth(1, func() {
					// Top row: icon badge + title + enable toggle switch
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
						ui.Box().Style(
							style.Width(28), style.Height(28), style.Radius(8),
							style.Background(iconBg), style.NoShrink(true),
						).Children(func() {
							ui.Icon(lucide.BookOpen()).Style(style.FontSize(14), style.TextColor(iconFg), style.Margin(style.AutoMargin))
						})
						ui.Text(opt.Title).Style(
							style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink),
							style.Grow(1), style.MinWidth(0), style.SingleLine(true),
						)
						s.consoleToggleSwitch("sopt-tog-"+opt.Slug, opt.Title, opt.Enabled, func() {
							_, _ = s.mem.ToggleOptionalRule(opt.Slug, !opt.Enabled)
							s.sess.scopeSent = false
							s.recordSettingTouch("rules-optional")
							s.invalidate()
						})
					})

					// Middle: readable summary
					summary := consoleExcerpt(stripLeadingMarkdownHeading(opt.Content), 84)
					ui.Text(summary).Style(
						style.FontSize(12), style.LineHeight(1.48), style.TextColor(theme.Ink2),
					)

					ui.Spacer()
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(cardLook.Divider))

					// Footer: status pill + slug + edit/delete
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(5)).Children(func() {
						s.consolePill(stLbl, stBg, stFg)
						ui.Text(opt.Slug).Style(
							style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3),
							style.SingleLine(true), style.Grow(1), style.MinWidth(0),
						)
						ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Children(func() {
							s.consoleCardGhostBtn("sopt-edit-"+opt.Slug, s.tr("编辑", "Edit"), func() {
								ve.addRuleOpen = true
								ve.addRuleTier = "optional"
								ve.rulesEditOptSlug = opt.Slug
								ve.rulesEditOptEnabled = opt.Enabled
								s.setStr("console:rule:title", &ve.addRuleTitle, opt.Title)
								s.setStr("console:rule:body", &ve.addRuleBody, stripLeadingMarkdownHeading(opt.Content))
								s.invalidate()
							}).Label(s.tr("编辑 ", "Edit ") + opt.Title)
							s.consoleCardMutedGhostBtn("sopt-del-"+opt.Slug, s.tr("删除", "Delete"), true, func() {
								if err := s.mem.DeleteOptionalRule(opt.Slug); err != nil {
									s.viewsSetNotice(err.Error())
									return
								}
								if ve.rulesEditOptSlug == opt.Slug {
									ve.addRuleOpen = false
									ve.rulesEditOptSlug = ""
								}
								s.sess.scopeSent = false
								s.recordSettingTouch("rules-optional")
								s.viewsSetNotice(s.tr("已删除可选规则：", "Deleted optional rule: ") + opt.Title)
							}).Label(s.tr("删除 ", "Delete ") + opt.Title)
						})
					})
				})
			})
		}, nil)
	})
}

// renderCustomConnectorForm is the card "+ 自定义连接器" opens.
func (s *Shell) renderCustomConnectorForm(ia *consoleIAState) {
	closeForm := func() {
		ia.customConnOpen = false
		ia.customConnErr = ""
		s.invalidate()
	}
	s.consoleModalDialog("cset-custom-conn-form", s.tr("打包自定义连接器", "Package a Custom Connector"),
		s.tr("凭证经保险库隔离，仅支持 API Key / OAuth 2.0 与 HTTPS 裸域名白名单。", "Credentials stay in the vault. API Key or OAuth 2.0, HTTPS domain allowlist only."),
		480, closeForm, func() {
				if ia.customConnErr != "" {
					ui.Text(ia.customConnErr).Style(style.FontSize(11.5), style.TextColor(theme.TomatoD))
				}
				s.bindInput("console:conn:cname", &ia.customConnName, nil).
					Placeholder(s.tr("服务名称（如 Acme DMS）", "Service name")).
					Key("cset-cc-name").Style(style.Width(style.Fill), s.consoleInputStyle())
				s.bindInput("console:conn:chosts", &ia.customConnHosts, nil).
					Placeholder(s.tr("HTTPS 域名白名单（如 api.acme.com）", "Allowed HTTPS host, e.g. api.acme.com")).
					Key("cset-cc-hosts").Style(style.Width(style.Fill), s.consoleInputStyle())
				ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
					ui.Text(s.tr("鉴权方案：", "Auth:")).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
					for _, opt := range []struct{ id, lbl string }{
						{"api_key", "API Key (Vault Surrogate)"},
						{"oauth", "OAuth 2.0 Code"},
					} {
						opt := opt
						act := ia.customConnAuth == opt.id
						bg, fg := theme.SurfaceContainer, theme.Ink2
						if act {
							bg, fg = theme.SecContainer, theme.OnSecContainer
						}
						ui.Row().Key("cset-cc-auth-" + opt.id).Style(
							style.Height(mgBtnSmH), style.Padding(0, 10), style.Radius(mgBtnRadius), style.Align(style.Center),
							style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(opt.lbl).Children(func() {
							ui.Text(opt.lbl).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg))
						}).OnClick(func() {
							ia.customConnAuth = opt.id
							s.invalidate()
						})
					}
				})
				modalFooter(func() {
					s.consoleQuietBtn("cset-cc-cancel", s.tr("取消", "Cancel"), closeForm)
					s.consolePrimaryBtn("cset-cc-save", s.tr("注册连接器", "Register"), func() {
						name := strings.TrimSpace(s.strSig("console:conn:cname", &ia.customConnName).Peek())
						rawHosts := strings.TrimSpace(s.strSig("console:conn:chosts", &ia.customConnHosts).Peek())
						var hosts []string
						for _, part := range strings.FieldsFunc(rawHosts, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
							if strings.TrimSpace(part) != "" {
								hosts = append(hosts, strings.TrimSpace(part))
							}
						}
						created, err := s.connStore.RegisterCustomConnector(sysmgr.CustomConnectorSpec{
							Name:         name,
							AuthKind:     ia.customConnAuth,
							AllowedHosts: hosts,
						})
						if err != nil {
							ia.customConnErr = err.Error()
							s.invalidate()
							return
						}
						ia.customConnOpen = false
						ia.customConnErr = ""
						ia.connExpandedID = created.ID
						s.setStr("console:conn:cname", &ia.customConnName, "")
						s.setStr("console:conn:chosts", &ia.customConnHosts, "")
						s.viewsSetNotice(s.tr("已创建自定义受控连接器：", "Registered custom connector: ") + created.Name)
					})
				})
			})
}

func (s *Shell) renderConnectorManifestPanel(c sysmgr.Connector, ia *consoleIAState) {
	lk := curLook()
	glyph, seedName := connectorVisualMeta(c)
	panelSt := style.Of(
		style.Width(style.Fill), style.Padding(14, 16), style.Radius(lk.ROuter), style.Gap(12),
		style.Background(lk.Tile), style.BorderWidth(1.2), style.BorderColor(lk.Accent.Primary.Alpha(0.36)),
	)
	if inSettingsKit() { // part of the open connector row: tonal inset panel, no double border
		panelSt = style.Of(
			style.Width(style.Fill), style.Padding(12, 14), style.Radius(lk.RInner), style.Gap(10),
			style.Background(lk.TonalBg),
		)
	}
	ui.Column().Key("conn-manifest-" + c.ID).Style(panelSt).Children(func() {
		// Inspector header identifying the expanded connector. Inside the
		// Settings list the open row above already names it and closes it.
		if inSettingsKit() {
			ui.Text(s.tr("权限与能力清单", "Policies & Manifest")).Style(
				style.FontSize(sgTextCap), style.FontWeight(600), style.TextColor(theme.Ink3), style.SingleLine(true),
			)
		} else {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10)).Children(func() {
			renderConnectorMonogram(lk, glyph, seedName)
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(c.Name + " · " + s.tr("权限与能力清单", "Policies & Manifest")).Style(
					style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true),
				)
				ui.Text(c.Description).Style(style.FontSize(11.5), style.LineHeight(1.4), style.TextColor(theme.Ink3))
			})
			s.consoleQuietBtn("conn-manifest-close-"+c.ID, s.tr("关闭", "Close"), func() {
				ia.connExpandedID = ""
				s.invalidate()
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(lk.Divider))
		}
		// 1. Background Sync, Preferred & Quota / CONNECTOR.md header bar
		ui.Row().Style(style.Align(style.Center), style.Gap(14), style.Wrap(true)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Text(s.tr("允许后台定时任务调用", "Background Sync")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink))
				s.consoleToggleSwitch("conn-bg-"+c.ID, c.Name+" background sync", c.AllowBackground, func() {
					_, _ = s.connStore.SetAllowBackground(c.ID, !c.AllowBackground)
					s.invalidate()
				})
			})
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Text(s.tr("设为同类任务首选", "Preferred")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink))
				s.consoleToggleSwitch("conn-pref-"+c.ID, c.Name+" preferred", c.Preferred, func() {
					_, _ = s.connStore.SetPreferred(c.ID, !c.Preferred)
					s.invalidate()
				})
			})
			if c.Quota != nil && (c.Quota.PerMinute > 0 || c.Quota.PerDay > 0) {
				s.consolePill(
					fmt.Sprintf(s.tr("配额 %d/分 · %d/天", "Quota %d/min · %d/day"), c.Quota.PerMinute, c.Quota.PerDay),
					theme.SurfaceContainer, theme.Ink2,
				)
			}
			ui.Spacer()
			s.consoleQuietBtn("conn-probe-"+c.ID, s.tr("探测本机环境", "Probe Env"), func() {
				if ia.connProbeNotice == nil {
					ia.connProbeNotice = map[string]string{}
				}
				if pr, err := s.connStore.ProbeEnvironment(c.ID); err == nil {
					prefix := "⚠ "
					if pr.Ready {
						prefix = "✓ "
					}
					ia.connProbeNotice[c.ID] = prefix + pr.Detail
				}
				s.invalidate()
			})
			showDoc := ia.connShowDocID == c.ID
			docLbl := s.tr("查看 CONNECTOR.md", "View CONNECTOR.md")
			if showDoc {
				docLbl = s.tr("收起手册", "Hide Manual")
			}
			s.consoleQuietBtn("conn-doc-"+c.ID, docLbl, func() {
				if showDoc {
					ia.connShowDocID = ""
				} else {
					ia.connShowDocID = c.ID
				}
				s.invalidate()
			})
		})

		if ia.connProbeNotice != nil && ia.connProbeNotice[c.ID] != "" {
			ui.Text(ia.connProbeNotice[c.ID]).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
		}

		if len(c.ConfigFields) > 0 {
			if ia.connCfgDrafts == nil {
				ia.connCfgDrafts = map[string]string{}
			}
			ui.Column().Key("conn-cfg-" + c.ID).Style(
				style.Width(style.Fill), style.Padding(12, 14), style.Radius(lk.RInner), style.Gap(8),
				style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(lk.Divider),
			).Children(func() {
				ui.Text(s.tr("连接参数配置（本地加密保存，模型不可直接读取密钥明文）", "Connection Parameters (stored locally; secrets hidden from prompts)")).
					Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
				for _, fld := range c.ConfigFields {
					fld := fld
					dKey := c.ID + "::" + fld.Key
					if ia.connCfgDrafts == nil {
						ia.connCfgDrafts = map[string]string{}
					}
					if _, hasDraft := ia.connCfgDrafts[dKey]; !hasDraft {
						ia.connCfgDrafts[dKey] = c.Config[fld.Key]
						s.setStr("conn:cfg:"+dKey, nil, c.Config[fld.Key])
					}
					ui.Column().Style(style.Gap(4), style.Width(style.Fill)).Children(func() {
						ui.Text(fld.Label).Style(style.FontSize(11), style.TextColor(theme.Ink3))
						inp := s.bindInput("conn:cfg:"+dKey, nil, func(v string) {
							if ia.connCfgDrafts == nil {
								ia.connCfgDrafts = map[string]string{}
							}
							ia.connCfgDrafts[dKey] = v
						}).Placeholder(fld.Placeholder)
						if fld.Secret {
							inp.Password(true)
						}
						inp.Key("conn-inp-" + dKey).Style(
							style.Height(30), style.Width(style.Fill), style.Padding(0, 10), style.Radius(8),
							style.FontSize(12), style.TextColor(theme.Ink),
							style.Background(lk.Field), style.BorderWidth(1), style.BorderColor(lk.Divider),
						)
					})
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					s.consoleTintedBtn("conn-cfg-save-"+c.ID, s.tr("保存参数", "Save Params"), func() {
						patch := map[string]string{}
						for _, fld := range c.ConfigFields {
							dKey := c.ID + "::" + fld.Key
							if v, ok := ia.connCfgDrafts[dKey]; ok {
								patch[fld.Key] = v
							}
						}
						if len(patch) > 0 {
							_, _ = s.connStore.UpdateConfig(c.ID, patch)
						}
						if ia.connProbeNotice == nil {
							ia.connProbeNotice = map[string]string{}
						}
						if pr, err := s.connStore.ProbeEnvironment(c.ID); err == nil {
							prefix := "✓ 已保存 · "
							if !pr.Ready {
								prefix = "已保存 · "
							}
							ia.connProbeNotice[c.ID] = prefix + pr.Detail
						}
						s.invalidate()
					})
				})
			})
		}

		if ia.connShowDocID == c.ID {
			if doc, err := s.connStore.ReadDoc(c.ID); err == nil && strings.TrimSpace(doc) != "" {
				ui.Box().Style(
					style.Width(style.Fill), style.Padding(10, 12), style.Radius(lk.RInner),
					style.Background(theme.CodeBlockBg), style.BorderWidth(1), style.BorderColor(theme.CodeBlockEdge),
				).Children(func() {
					ui.Text(strings.TrimSpace(doc)).Style(style.Font(mono), style.FontSize(11), style.LineHeight(1.5), style.TextColor(theme.Ink2))
				})
			}
		}

		// 2. Per-Action Allow / Ask / Deny Matrix (flat divider list inside inspector — One-Container Rule)
		if len(c.Actions) > 0 {
			ui.Text(s.tr("动作权限清单（与 OAuth Scope 分离，清单外能力不可调用）", "Per-Action Permissions (decoupled from OAuth scope)")).
				Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
			s.consoleList("conn-acts-"+c.ID, len(c.Actions), func(i int) {
				act := c.Actions[i]
				effPol := c.EffectiveActionPolicy(act)
				s.consoleRow("conn-act-"+c.ID+"-"+act.ID, nil, func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
							ui.Text(act.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
							ui.Text(act.ID).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
						})
						if act.CLIPath != "" {
							ui.Text(act.CLIPath).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
						}
					})
					ui.Row().Style(style.Gap(4), style.NoShrink(true)).Children(func() {
						for _, pOpt := range []struct {
							pol sysmgr.ConnectorActionPolicy
							lbl string
						}{
							{sysmgr.ActionAllow, s.tr("允许", "Allow")},
							{sysmgr.ActionAsk, s.tr("询问", "Ask")},
							{sysmgr.ActionDeny, s.tr("禁止", "Deny")},
						} {
							pOpt := pOpt
							sel := effPol == pOpt.pol
							bg, fg := theme.SurfaceContainer, theme.Ink2
							if sel {
								bg, fg = theme.SecContainer, theme.OnSecContainer
							}
							ui.Row().Key(fmt.Sprintf("conn-pol-%s-%s-%s", c.ID, act.ID, pOpt.pol)).Style(
								style.Height(24), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
								style.Background(bg), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(act.Title + " " + pOpt.lbl).Children(func() {
								ui.Text(pOpt.lbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg))
							}).OnClick(func() {
								_, _ = s.connStore.SetActionPolicy(c.ID, act.ID, pOpt.pol)
								s.invalidate()
							})
						}
					})
				})
			})
		}

		// 3. Action-granular Audit Trail
		if len(c.RecentAccess) > 0 {
			ui.Text(s.tr("最近动作审计日志", "Recent Action Audit")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
			for idx, logItem := range c.RecentAccess {
				if idx >= 4 {
					break
				}
				line := fmt.Sprintf("%s · %s [%s]", logItem.At.Format("15:04:05"), logItem.Action, logItem.Decision)
				if logItem.Approver != "" {
					line += " · " + logItem.Approver
				}
				if logItem.Detail != "" {
					line += " (" + logItem.Detail + ")"
				}
				ui.Text(line).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
			}
		}
	})
}

// renderInlineAddRuleForm is the rule dialog of a floating Settings card:
// a dialog over the card, like the Console's (consoleSettingsRulesInlineTab).
func (s *Shell) renderInlineAddRuleForm(snap memory.RulesSnapshot) {
	ve := viewsExt(s)
	formTitle := s.tr("新增个人规则（追加至 USER.md）", "Add Personal Rule (USER.md)")
	if ve.addRuleTier == "optional" {
		if ve.rulesEditOptSlug != "" {
			formTitle = s.tr("编辑 L2 团队可选规则", "Edit L2 Optional Rule")
		} else {
			formTitle = s.tr("新增 L2 团队可选规则", "Add L2 Optional Rule")
		}
	}
	closeRuleForm := func() {
		ve.addRuleOpen = false
		ve.rulesEditOptSlug = ""
		s.invalidate()
	}
	s.consoleModalDialog("set-rule-form-inline", formTitle, "", 500, closeRuleForm, func() {
		if ve.addRuleTier == "optional" {
			s.bindInput("console:rule:title", &ve.addRuleTitle, nil).
				Placeholder(s.tr("规则名称（如：对外邮件口径规范）", "Rule title")).
				Key("rule-in-t-f").Style(style.Width(style.Fill), s.consoleInputStyle())
		}
		s.bindArea("console:rule:body", &ve.addRuleBody, nil).Lines(2, 4).
			Placeholder(s.tr("输入规则条目（服从 L1 强制红线）…", "Rule content…")).
			Key("rule-in-b-f").Style(modalAreaStyle())
		modalFooter(func() {
			s.consoleQuietBtn("rule-cancel-in", s.tr("取消", "Cancel"), closeRuleForm)
			s.consolePrimaryBtn("rule-save-btn-f", s.tr("保存规则", "Save Rule"), func() {
				content := strings.TrimSpace(s.strSig("console:rule:body", &ve.addRuleBody).Peek())
				if content == "" || s.mem == nil {
					return
				}
				if ve.addRuleTier == "optional" {
					t := strings.TrimSpace(s.strSig("console:rule:title", &ve.addRuleTitle).Peek())
					if t == "" {
						return
					}
					enabled := true
					if ve.rulesEditOptSlug != "" {
						enabled = ve.rulesEditOptEnabled
					}
					if _, err := s.mem.SetOptionalRule(ve.rulesEditOptSlug, t, content, enabled); err != nil {
						s.viewsSetNotice(err.Error())
						return
					}
					wasEdit := ve.rulesEditOptSlug != ""
					s.setStr("console:rule:title", &ve.addRuleTitle, "")
					s.setStr("console:rule:body", &ve.addRuleBody, "")
					ve.addRuleOpen = false
					ve.rulesEditOptSlug = ""
					s.sess.scopeSent = false
					if wasEdit {
						s.viewsSetNotice(s.tr("已更新 L2 规则：", "Updated optional rule: ") + t)
					} else {
						s.viewsSetNotice(s.tr("已新增并启用 L2 规则：", "Added optional rule: ") + t)
					}
					return
				}
				if conflicts := memory.CheckRuleConflict(content); len(conflicts) > 0 {
					s.viewsSetNotice(strings.Join(conflicts, "; "))
					return
				}
				next := content
				if !strings.HasPrefix(next, "-") && !strings.HasPrefix(next, "#") {
					next = "- " + next
				}
				if strings.TrimSpace(snap.Personal.Content) != "" {
					next = strings.TrimRight(snap.Personal.Content, "\n") + "\n" + next
				}
				if _, err := s.mem.Write("user", "", next+"\n"); err != nil {
					s.viewsSetNotice(err.Error())
					return
				}
				s.setStr("console:rule:body", &ve.addRuleBody, "")
				ve.addRuleOpen = false
				s.sess.scopeSent = false
				s.viewsSetNotice(s.tr("已保存个人规则至 USER.md", "Saved personal rule to USER.md"))
			})
		})
	})
}

// ==================== UNIFIED FLOATING CARD ENTRYPOINTS ====================

// renderUnifiedSettingsCard powers legacy builtin:settings with ZERO duplicated
// settings logic by rendering the canonical setting items inside a single
// persistent ScrollView.
func (s *Shell) renderUnifiedSettingsCard(f *fragment) {
	items := []string{
		"default-model",
		"theme-skin",
		"language",
		"a2a-name",
		"api-key",
		"smart-suggest",
		"providers",
		"auto-approve-local",
		"make-room",
		"floating-ball",
		"clip-record",
		"morning-brief",
		"evening-review",
		"developer-mode",
		"update-alerts",
		"perm-screen",
	}

	ui.ScrollView().Key("set-scroll").TrackScroll(f.pageScroll()).Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		lookDynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			s.renderWithSurfaceHost(HostFloatingCard, func() {
				ui.Column().Key("unified-set-card").Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
					if f != nil && f.inBoard == "" {
						mini("browse-categories", s.tr("按分类浏览设置", "Browse settings categories")).OnClick(func() { f.togglePageMenu("pages") })
					}
					for i, id := range items {
						if i > 0 {
							ui.Box().Key("uset-div-"+id).Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
						}
						s.renderSettingItem(id, HostFloatingCard)
					}

					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
					ui.Row().Key("uset-foot").Style(style.Gap(8), style.Padding(6, 0, 4, 0), style.Align(style.Center)).Children(func() {
						s.consoleQuietBtn("uset-open-board", s.tr("在看板中打开全部设置 →", "Open Full Board Settings →"), func() {
							if f != nil {
								s.closeFragment(f, "dock")
							}
							_ = s.DockSurfaceToBoard("settings:models")
						})
						ui.Spacer()
						btnEl(s.tr("退出", "Quit"), btnGhost, true).Key("set-quit").OnClick(func() {
							mygo.App.Quit()
						})
					})
				})
			})
		})
	})
}

// renderSingleSettingSurface powers legacy builtin:setting?key=... using the
// exact same canonical setting item renderer as surface:setting:<id>.
func (s *Shell) renderSingleSettingSurface(settingKey string, f *fragment) {
	normKey := normalizeSettingKey(settingKey)
	canonID := normalizeSettingItemID(normKey)

	ui.Column().Key("ss-"+canonID).Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
		s.renderWithSurfaceHost(HostFloatingCard, func() {
			if !s.renderSettingItem(canonID, HostFloatingCard) {
				fine(s.tr("未指定具体设置项，点击下方打开完整偏好设置。", "Open full Settings below to configure this option."))
			}
		})

		ui.Row().Key("ss-foot").Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			fine("~/.agent_lite/setting.json").Style(style.Grow(1), style.SingleLine(true))
			if _, ok := s.LookupSurface("setting:" + canonID); ok {
				mini("ss-dock", s.tr("放回看板", "Dock")).OnClick(func() {
					if f != nil {
						s.closeFragment(f, "dock")
					}
					_ = s.DockSurfaceToBoard("setting:" + canonID)
				})
			}
			mini("ss-all", s.tr("全部设置 →", "All settings →")).OnClick(func() {
				if f != nil {
					f.visit("builtin:settings")
				} else {
					s.openFragment("builtin:settings", nil, "user")
				}
			})
		})
	})
}

// ==================== PROGRAMMATIC READ / WRITE SETTINGS API ====================

func (s *Shell) snapshotForDef(def consoleSettingDef) SettingItemSnapshot {
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	snap := SettingItemSnapshot{
		ID:       def.ID,
		Tab:      def.Tab,
		TabLabel: def.TabLabel,
		Title:    def.Title,
		Subtitle: def.Subtitle,
	}

	if strings.HasPrefix(def.ID, "mcp-") && def.ID != "mcp-list" {
		srvName := strings.TrimPrefix(def.ID, "mcp-")
		snap.Type = "composite"
		snap.Options = slices.Clone(sysmgr.Exposures)
		val := map[string]any{"enabled": false, "exposure": "deferred"}
		if s.mcpStore != nil {
			if srvs, err := s.mcpStore.List(); err == nil {
				for _, srv := range srvs {
					if strings.EqualFold(srv.Name, srvName) {
						val["enabled"] = srv.IsEnabled()
						val["exposure"] = srv.EffectiveExposure()
						break
					}
				}
			}
		}
		snap.Value = val
		return snap
	}

	switch def.ID {
	case "default-model":
		curM := st.Model
		if curM == "" {
			curM = Models[0]
		}
		snap.Type = "composite"
		snap.Value = map[string]any{
			"model":    curM,
			"thinking": wbClampThinkingForModel(curM, st.Thinking),
		}
		snap.Options = slices.Clone(Models)
	case "providers":
		snap.Type = "composite"
		snap.Value = map[string]any{
			"custom_count":     len(st.CustomProviders),
			"openai_state":     effectiveOpenAIState(st).State,
			"antigravity_accs": len(effectiveACPAccounts(st, s)),
		}
	case "api-key":
		snap.Type = "string"
		snap.Value = maskAPIKey(st.DeepSeekAPIKey)
	case "theme-skin":
		sk := st.Theme
		if sk == "" {
			sk = theme.Skin()
		}
		snap.Type = "enum"
		snap.Value = sk
		snap.Options = slices.Clone(theme.Skins)
	case "language":
		lg := st.Language
		if lg == "" {
			lg = LangZH
		}
		snap.Type = "enum"
		snap.Value = lg
		snap.Options = slices.Clone(Languages)
	case "a2a-name":
		snap.Type = "string"
		snap.Value = st.EffectiveAgentName()
	case "a2a-enabled":
		snap.Type = "bool"
		snap.Value = st.EffectiveA2AEnabled()
	case "a2a-pairing":
		snap.Type = "string"
		snap.Value = strings.TrimSpace(st.A2APairingToken)
	case "domain-modules":
		ve := viewsExt(s)
		domMap := map[string]bool{}
		for _, dm := range s.effectiveDomainModules() {
			domMap[dm.ID] = ve.isDomainEnabled(dm.ID)
		}
		snap.Type = "composite"
		snap.Value = domMap
	case "perm-screen":
		p := s.currentPermissions()
		snap.Type = "composite"
		snap.Value = map[string]bool{
			"screen":        p.ScreenRecording,
			"accessibility": p.Accessibility,
			"disk":          p.FullDiskAccess,
			"notifications": p.Notifications,
		}
	case "global-hotkeys":
		snap.Type = "composite"
		snap.Value = map[string]string{
			"lite":     "Alt+Space",
			"panel":    "Alt+Shift+Space",
			"search":   "Cmd+K",
			"settings": "Cmd+,",
		}
	case "mcp-list":
		snap.Type = "composite"
		count := 0
		if s.mcpStore != nil {
			if srvs, err := s.mcpStore.List(); err == nil {
				count = len(srvs)
			}
		}
		snap.Value = map[string]any{"count": count}
	case "conn-feishu":
		snap.Type = "composite"
		status := "disconnected"
		if s.connStore != nil {
			if c, ok := s.connStore.Get("feishu"); ok {
				status = string(c.Status)
			}
		}
		snap.Value = map[string]any{"status": status}
	case "rules-optional":
		snap.Type = "composite"
		optCount := 0
		if s.mem != nil {
			optCount = len(s.mem.ListRules().Optional)
		}
		snap.Value = map[string]any{"optional_count": optCount}
	case "channels-launchd":
		snap.Type = "composite"
		snap.Value = map[string]any{"open_at_login": s.openAtLogin()}
	default:
		if def.GetBool != nil {
			snap.Type = "bool"
			snap.Value = def.GetBool()
		} else {
			snap.Type = "composite"
		}
	}
	return snap
}

// ListSettingsSnapshot returns structured snapshots for every canonical setting
// item (21 static + dynamic mcp-*).
func (s *Shell) ListSettingsSnapshot() []SettingItemSnapshot {
	defs := s.consoleSettingCatalog()
	out := make([]SettingItemSnapshot, 0, len(defs))
	for _, def := range defs {
		out = append(out, s.snapshotForDef(def))
	}
	return out
}

// GetSettingSnapshot resolves id (including aliases / "setting:" prefix) and
// returns its current live SettingItemSnapshot.
func (s *Shell) GetSettingSnapshot(id string) (SettingItemSnapshot, bool) {
	canon := normalizeSettingItemID(id)
	if canon == "" {
		return SettingItemSnapshot{}, false
	}
	for _, def := range s.consoleSettingCatalog() {
		if strings.EqualFold(def.ID, canon) {
			return s.snapshotForDef(def), true
		}
	}
	switch canon {
	case "a2a-enabled":
		return s.snapshotForDef(consoleSettingDef{ID: "a2a-enabled", Tab: "team", TabLabel: s.settingsTabLabel("team"), Title: "LAN A2A Node Enabled"}), true
	case "a2a-pairing":
		return s.snapshotForDef(consoleSettingDef{ID: "a2a-pairing", Tab: "team", TabLabel: s.settingsTabLabel("team"), Title: "LAN A2A Pairing Token"}), true
	case "inline-html-widgets":
		return SettingItemSnapshot{
			ID:       "inline-html-widgets",
			Tab:      "developer",
			TabLabel: s.settingsTabLabel("developer"),
			Title:    s.tr("聊天正文内嵌 HTML Widget", "Inline HTML Widgets in Chat"),
			Subtitle: s.tr("宽屏对话正文零网络交互式 HTML 图表与控件", "Zero-network interactive inline HTML charts & controls"),
			Type:     "bool",
			Value:    s.IsInlineHTMLWidgetsEnabled(),
		}, true
	case "widget-m0-probe":
		if !s.inlineWidgetProbeAllowed() {
			return SettingItemSnapshot{}, false
		}
		out, err := s.runInlineWidgetM0ProbeCommand("telemetry")
		if err != nil {
			return SettingItemSnapshot{}, false
		}
		return SettingItemSnapshot{
			ID:       "widget-m0-probe",
			Tab:      "developer",
			TabLabel: s.settingsTabLabel("developer"),
			Title:    "Inline HTML Widget M0 Probe",
			Type:     "string",
			Value:    out,
		}, true
	}
	return SettingItemSnapshot{}, false
}

func coerceBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case int:
		return x != 0, true
	case int64:
		return x != 0, true
	case float64:
		return x != 0, true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "yes", "on", "enable", "enabled", "开", "开启":
			return true, true
		case "false", "0", "no", "off", "disable", "disabled", "关", "关闭":
			return false, true
		}
	}
	return false, false
}

// SetSettingValue mutates any canonical setting item AND applies its real
// runtime side effect (theme skin, model/thinking backend switch, language,
// floating ball, arrange, smart suggestion clearing, MCP reload, etc.).
func (s *Shell) SetSettingValue(id string, value any) (SettingItemSnapshot, error) {
	canon := normalizeSettingItemID(id)
	if canon == "" {
		return SettingItemSnapshot{}, fmt.Errorf("empty setting id")
	}

	// Dynamic MCP server toggle / exposure update
	if strings.HasPrefix(canon, "mcp-") && canon != "mcp-list" {
		if s.mcpStore == nil {
			return SettingItemSnapshot{}, fmt.Errorf("mcp store not initialized")
		}
		srvName := strings.TrimPrefix(canon, "mcp-")
		srvs, err := s.mcpStore.List()
		if err != nil {
			return SettingItemSnapshot{}, err
		}
		var exact string
		for _, srv := range srvs {
			if !srv.Builtin && strings.EqualFold(srv.Name, srvName) {
				exact = srv.Name
				break
			}
		}
		if exact == "" {
			return SettingItemSnapshot{}, fmt.Errorf("unknown MCP server %q", srvName)
		}
		if b, ok := coerceBool(value); ok {
			if err := s.mcpStore.SetEnabled(exact, b); err != nil {
				return SettingItemSnapshot{}, err
			}
		} else if str, ok := value.(string); ok {
			exp := strings.ToLower(strings.TrimSpace(str))
			if !slices.Contains(sysmgr.Exposures, exp) {
				return SettingItemSnapshot{}, fmt.Errorf("invalid MCP value %q (want bool or exposure %v)", str, sysmgr.Exposures)
			}
			if err := s.mcpStore.SetExposure(exact, exp); err != nil {
				return SettingItemSnapshot{}, err
			}
		} else if m, ok := value.(map[string]any); ok {
			if ev, has := m["enabled"]; has {
				if b, ok := coerceBool(ev); ok {
					if err := s.mcpStore.SetEnabled(exact, b); err != nil {
						return SettingItemSnapshot{}, err
					}
				}
			}
			if expv, has := m["exposure"]; has {
				if expStr, ok := expv.(string); ok && slices.Contains(sysmgr.Exposures, strings.ToLower(strings.TrimSpace(expStr))) {
					if err := s.mcpStore.SetExposure(exact, strings.ToLower(strings.TrimSpace(expStr))); err != nil {
						return SettingItemSnapshot{}, err
					}
				}
			}
		} else {
			return SettingItemSnapshot{}, fmt.Errorf("unsupported value %T for %s", value, canon)
		}
		s.recordSettingTouch("mcp-" + exact)
		s.reloadAgentAsync(s.tr("已更新 MCP：", "Updated MCP: ") + exact)
		snap, _ := s.GetSettingSnapshot("mcp-" + exact)
		return snap, nil
	}

	switch canon {
	case "default-model":
		st := Settings{}
		if s.settings != nil {
			st = s.settings.get()
		}
		nextM, nextT := st.Model, st.Thinking
		if nextM == "" {
			nextM = Models[0]
		}
		switch v := value.(type) {
		case string:
			raw := strings.ToLower(strings.TrimSpace(v))
			if raw == "" {
				return SettingItemSnapshot{}, fmt.Errorf("empty model/thinking value")
			}
			// Support "model:thinking" or "model/thinking"
			sep := ""
			if strings.Contains(raw, ":") {
				sep = ":"
			} else if strings.Contains(raw, "/") {
				sep = "/"
			}
			parts := []string{raw}
			if sep != "" {
				parts = strings.SplitN(raw, sep, 2)
			}
			matched := false
			for _, p := range parts {
				p = strings.TrimSpace(p)
				switch {
				case p == "pro" || p == "deepseek-v4-pro":
					nextM = "deepseek-v4-pro"
					matched = true
				case p == "flash" || p == "deepseek-v4-flash":
					nextM = "deepseek-v4-flash"
					matched = true
				case slices.Contains(Thinkings, p):
					nextT = p
					matched = true
				case slices.Contains(Models, p):
					nextM = p
					matched = true
				}
			}
			if !matched {
				return SettingItemSnapshot{}, fmt.Errorf("invalid model/thinking value %q", v)
			}
		case map[string]any:
			if mv, ok := v["model"].(string); ok && strings.TrimSpace(mv) != "" {
				m := strings.ToLower(strings.TrimSpace(mv))
				if m == "pro" {
					m = "deepseek-v4-pro"
				} else if m == "flash" {
					m = "deepseek-v4-flash"
				}
				if !slices.Contains(Models, m) {
					return SettingItemSnapshot{}, fmt.Errorf("invalid model %q", mv)
				}
				nextM = m
			}
			if tv, ok := v["thinking"].(string); ok && strings.TrimSpace(tv) != "" {
				tl := strings.ToLower(strings.TrimSpace(tv))
				if !slices.Contains(Thinkings, tl) {
					return SettingItemSnapshot{}, fmt.Errorf("invalid thinking level %q", tv)
				}
				nextT = tl
			}
		default:
			return SettingItemSnapshot{}, fmt.Errorf("unsupported value %T for default-model", value)
		}
		s.applyDefaultModelThinking(nextM, nextT)

	case "api-key":
		str, ok := value.(string)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("api-key requires string value")
		}
		trimmed := strings.TrimSpace(str)
		s.SaveAPIKey(trimmed)
		if trimmed != "" && s.onKey != nil {
			if err := s.onKey(trimmed); err != nil {
				return SettingItemSnapshot{}, err
			}
			s.completeProviderSetup("deepseek", true)
		}
		s.recordSettingTouch("api-key")
		s.invalidate()

	case "smart-suggest":
		b, ok := coerceBool(value)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("smart-suggest requires boolean value")
		}
		s.applySmartSuggestSetting(b)

	case "theme-skin":
		switch v := value.(type) {
		case string:
			raw := strings.ToLower(strings.TrimSpace(v))
			if slices.Contains(theme.Skins, raw) {
				if err := s.applySurfaceThemeSkin(raw); err != nil {
					return SettingItemSnapshot{}, err
				}
			} else if raw == ModeLite || raw == ModePanel || raw == ModeConsole || raw == "chat" || raw == "board" {
				mode := raw
				if mode == "chat" {
					mode = ModePanel
				} else if mode == "board" {
					mode = ModeConsole
				}
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.Mode = mode })
				}
				s.recordSettingTouch("theme-skin")
				s.invalidate()
			} else {
				return SettingItemSnapshot{}, fmt.Errorf("invalid theme-skin value %q (want paper|dark|glass)", v)
			}
		case map[string]any:
			if sk, ok := v["theme"].(string); ok && strings.TrimSpace(sk) != "" {
				if err := s.applySurfaceThemeSkin(sk); err != nil {
					return SettingItemSnapshot{}, err
				}
			}
			if md, ok := v["mode"].(string); ok && strings.TrimSpace(md) != "" {
				mode := strings.ToLower(strings.TrimSpace(md))
				if mode == "chat" {
					mode = ModePanel
				} else if mode == "board" {
					mode = ModeConsole
				}
				if mode != ModeLite && mode != ModePanel && mode != ModeConsole {
					return SettingItemSnapshot{}, fmt.Errorf("invalid mode %q", md)
				}
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.Mode = mode })
				}
				s.recordSettingTouch("theme-skin")
				s.invalidate()
			}
		default:
			return SettingItemSnapshot{}, fmt.Errorf("unsupported value %T for theme-skin", value)
		}

	case "language":
		str, ok := value.(string)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("language requires string value (zh|en)")
		}
		switch strings.ToLower(strings.TrimSpace(str)) {
		case "zh", "zh-cn", "cn", "中文":
			s.setLanguage(LangZH)
		case "en", "en-us", "english", "英文":
			s.setLanguage(LangEN)
		default:
			return SettingItemSnapshot{}, fmt.Errorf("invalid language %q (want zh|en)", str)
		}
		s.recordSettingTouch("language")

	case "make-room":
		b, ok := coerceBool(value)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("make-room requires boolean value")
		}
		s.applyMakeRoomSetting(b)

	case "floating-ball":
		b, ok := coerceBool(value)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("floating-ball requires boolean value")
		}
		s.applyFloatingBall(b)

	case "update-alerts":
		b, ok := coerceBool(value)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("update-alerts requires boolean value")
		}
		if s.settings != nil {
			s.settings.update(func(x *Settings) {
				v := b
				x.UpdateAlerts = &v
			})
		}
		s.recordSettingTouch("update-alerts")
		s.invalidate()

	case "developer-mode":
		b, ok := coerceBool(value)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("developer-mode requires boolean value")
		}
		if s.settings != nil {
			s.settings.update(func(x *Settings) { x.DeveloperMode = b })
		}
		applog.SetDebug(b)
		applog.Info("settings", "developer_mode_changed", "enabled", b, "via", "api")
		s.recordSettingTouch("developer-mode")
		s.invalidate()

	case "morning-brief":
		b, ok := coerceBool(value)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("morning-brief requires boolean value")
		}
		if s.settings != nil {
			s.settings.update(func(x *Settings) { x.TodayBrief = b })
		}
		s.recordSettingTouch("morning-brief")
		s.invalidate()

	case "evening-review":
		b, ok := coerceBool(value)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("evening-review requires boolean value")
		}
		if s.settings != nil {
			s.settings.update(func(x *Settings) { x.TodayReview = b })
		}
		s.recordSettingTouch("evening-review")
		s.invalidate()

	case "auto-approve-local":
		b, ok := coerceBool(value)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("auto-approve-local requires boolean value")
		}
		s.applyAutoApproveLocalSetting(b)

	case "clip-record":
		b, ok := coerceBool(value)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("clip-record requires boolean value")
		}
		s.applyClipRecordSetting(b)

	case "a2a-name":
		str, ok := value.(string)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("a2a-name requires string value")
		}
		s.applyAgentNameSetting(str)

	case "a2a-enabled":
		b, ok := coerceBool(value)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("a2a-enabled requires boolean value")
		}
		if _, err := s.SetA2AEnabled(b, 0); err != nil {
			return SettingItemSnapshot{}, err
		}

	case "a2a-pairing":
		str, ok := value.(string)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("a2a-pairing requires string value")
		}
		s.setA2APairingToken(strings.TrimSpace(str))
		s.syncA2AIdentity()

	case "inline-html-widgets":
		b, ok := coerceBool(value)
		if !ok {
			return SettingItemSnapshot{}, fmt.Errorf("inline-html-widgets requires boolean value")
		}
		s.SetInlineHTMLWidgetsEnabled(b)

	case "widget-m0-probe":
		out, err := s.runInlineWidgetM0ProbeCommand(fmt.Sprint(value))
		if err != nil {
			return SettingItemSnapshot{}, err
		}
		return SettingItemSnapshot{
			ID:       "widget-m0-probe",
			Tab:      "developer",
			TabLabel: s.settingsTabLabel("developer"),
			Title:    "Inline HTML Widget M0 Probe",
			Type:     "string",
			Value:    out,
		}, nil

	case "domain-modules":
		ve := viewsExt(s)
		switch v := value.(type) {
		case map[string]any:
			for domID, rawOn := range v {
				if domID == "general" {
					continue
				}
				if on, ok := coerceBool(rawOn); ok {
					ve.domainEnabled[domID] = on
					_ = s.bizSetDomainEnabled(domID, on)
				}
			}
		case string:
			k, rawOn, ok := strings.Cut(v, "=")
			if !ok {
				return SettingItemSnapshot{}, fmt.Errorf("domain-modules string format must be <domain>=<bool>")
			}
			on, ok := coerceBool(rawOn)
			if !ok {
				return SettingItemSnapshot{}, fmt.Errorf("invalid bool %q for domain-modules", rawOn)
			}
			domID := strings.TrimSpace(k)
			if domID != "general" && domID != "" {
				ve.domainEnabled[domID] = on
				_ = s.bizSetDomainEnabled(domID, on)
			}
		default:
			return SettingItemSnapshot{}, fmt.Errorf("unsupported value %T for domain-modules", value)
		}
		s.recordSettingTouch("domain-modules")
		s.invalidate()

	case "global-hotkeys", "perm-screen", "mcp-list", "conn-feishu", "rules-optional", "channels-launchd":
		return SettingItemSnapshot{}, fmt.Errorf("setting %q is a composite interactive section; manage via its dedicated command or UI surface", canon)

	default:
		return SettingItemSnapshot{}, fmt.Errorf("unknown setting %q", id)
	}

	snap, ok := s.GetSettingSnapshot(canon)
	if !ok {
		return SettingItemSnapshot{}, fmt.Errorf("setting %q not found after update", canon)
	}
	return snap, nil
}

// ==================== JSON BRIDGE HELPERS (CONTROL IPC) ====================

// SettingsSnapshotJSON returns JSON-encoded SettingItemSnapshots for all items.
func (s *Shell) SettingsSnapshotJSON() []byte {
	b, _ := json.Marshal(s.ListSettingsSnapshot())
	return b
}

// GetSettingJSON returns the JSON-encoded snapshot for a single setting item.
func (s *Shell) GetSettingJSON(id string) ([]byte, bool) {
	snap, ok := s.GetSettingSnapshot(id)
	if !ok {
		return nil, false
	}
	b, _ := json.Marshal(snap)
	return b, true
}

// SetSettingAnyJSON mutates setting id with value and returns its updated JSON snapshot.
func (s *Shell) SetSettingAnyJSON(id string, value any) ([]byte, error) {
	snap, err := s.SetSettingValue(id, value)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(snap)
	return b, nil
}

// ToggleMyGoInspector opens or closes MyGo's UI Inspector / DevTools on the
// active Console or Panel window.
//
// Note: Native MyGo ui.View Surface windows have target.Page() == nil (MyGo
// v1.0.0-beta.2 wires native UI Inspector to F12 / ⌥⌘I / RoleToggleDevTools
// rather than exposing a Window.Page() WebView). Guarding Page() == nil
// prevents a deterministic SIGSEGV and degrades cleanly with a toast hint.
func (s *Shell) ToggleMyGoInspector() {
	if s == nil {
		return
	}
	var target *mygo.Window
	var name string
	switch {
	case s.console.win != nil && s.panel == nil:
		target, name = s.console.win, "console"
	case s.panel != nil && s.console.win == nil:
		target, name = s.panel, "panel"
	case s.console.win != nil && s.panel != nil:
		if s.console.win.IsVisible() {
			target, name = s.console.win, "console"
		} else if s.panel.IsVisible() {
			target, name = s.panel, "panel"
		} else {
			target, name = s.console.win, "console"
		}
	}
	s.toggleMyGoWindowInspector(target, name)
}

func (s *Shell) toggleMyGoWindowInspector(target *mygo.Window, name string) {
	if s == nil {
		return
	}
	if target == nil {
		applog.Warn("mygo", "inspector_toggle_no_window")
		shortcut := "⌥⌘I / F12"
		if runtime.GOOS != "darwin" {
			shortcut = "Ctrl+Shift+I / F12"
		}
		s.consoleToast(fmt.Sprintf(
			s.tr("当前未找到可调试窗口，请打开主窗口后按 %s 呼出 MyGo 调试器", "No active window; open a window and press %s for MyGo Inspector"),
			shortcut,
		))
		return
	}
	page := target.Page()
	if page == nil {
		applog.Info("mygo", "inspector_toggle_native_surface", "window", name)
		shortcut := "⌥⌘I / F12"
		if runtime.GOOS != "darwin" {
			shortcut = "Ctrl+Shift+I / F12"
		}
		s.consoleToast(fmt.Sprintf(
			s.tr("原生 MyGo 窗口请直接按 %s 呼出/关闭 UI 调试器", "Native MyGo window: press %s to toggle UI Inspector"),
			shortcut,
		))
		return
	}
	applog.Info("mygo", "inspector_toggle", "window", name)
	page.ToggleDevTools()
}

// OpenDiagnosticLogsFolder reveals the Agent Lite logs directory (agent-lite.log
// & crash.log) in Finder / Explorer / file manager.
func (s *Shell) OpenDiagnosticLogsFolder() {
	paths := applog.ActivePaths()
	applog.Info("ui", "open_logs_folder", "dir", paths.Dir)
	if err := openLocalPath(paths.Dir); err != nil {
		s.consoleToast(s.tr("无法打开日志目录: ", "Couldn't open logs folder: ") + err.Error())
		return
	}
	s.consoleToast(s.tr("已打开日志目录: ", "Opened logs folder: ") + paths.Dir)
}
