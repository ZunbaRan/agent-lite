package shell

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// setupCard is the first-run card, as the prototype's "Connect DeepSeek":
// the API key, and the pinned Pi (installed, or a button to install it).
func (s *Shell) setupCard(c *ui.Context, m *message) {
	ui.Column(c).Gap(10).Children(func() {
		if m.setup == "key" || !s.hasKey {
			ui.Text(c, "Welcome. One step before we start.").FontSize(14).LineHeight(1.5)
		}
		cardBox(c).Children(func() {
			switch m.setup {
			case "key":
				cardTitle(c, "Connect DeepSeek")
				ui.Text(c, "Agent Lite runs on the DeepSeek API. Paste your key to start.").LineHeight(1.45)
				ui.Column(c).Gap(5).Children(func() {
					ui.Text(c, "API key").FontSize(12).FontWeight(700)
					ui.Row(c).Gap(6).Children(func() {
						in := field(ui.TextInput(c, &s.chat.keyInput).Password().Placeholder("sk-…").Label("DeepSeek API key")).Grow(1)
						save := btnEl(c, "Save", btnPrimary, false).Disabled(strings.TrimSpace(s.chat.keyInput) == "")
						if save.Clicked() || in.Submitted() {
							s.saveKey()
						}
					})
				})
				if s.chat.keyError != "" {
					e := ui.Text(c.Key("err"), s.chat.keyError).FontSize(12).FontWeight(600).TextColor(theme.TomatoD)
					k := e.Keyframes("shake"+s.chat.keyError, []ui.Keyframe{{Value: 0}, {At: 100 * time.Millisecond, Value: -5}, {At: 300 * time.Millisecond, Value: 5}, {At: 400 * time.Millisecond, Value: 0}})
					e.Translate(k, 0)
				}
				if s.piOK {
					label := "Pi " + piVersion + " found"
					if strings.HasPrefix(piVersion, "pi-go") {
						label = piVersion + " ready"
					}
					okLine(c, label)
				}
				fine(c, s.tr("明文保存于 ~/.agent_lite/setting.json（仅发送至 api.deepseek.com，升级不弹钥匙串）。", "Saved in ~/.agent_lite/setting.json. Sent only to api.deepseek.com."))
				ui.Link(c, "Get a key", "https://platform.deepseek.com/api_keys").FontSize(12)
			case "permissions":
				s.permissionsBody(c, true, nil)
			case "pi":
				cardTitle(c, "Install the agent runtime")
				msg := "Agent Lite runs Pi " + piVersion + " in its own folder. It needs Node.js; installing takes about a minute."
				if s.piErr != "" {
					msg = s.piErr
				}
				ui.Text(c, msg).LineHeight(1.45)
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					if s.chat.installing {
						theme.Mark(c, 5, true, c.Now())
						fine(c, "Installing…")
						c.After(33 * time.Millisecond)
						return
					}
					ui.Spacer(c)
					if btnEl(c, "Install Pi "+piVersion, btnPrimary, false).Clicked() && s.onInstall != nil {
						s.chat.installing = true
						go func() {
							err := s.onInstall()
							s.onMain(func() {
								s.chat.installing = false
								if err != nil {
									s.piErr = "Install failed: " + err.Error()
									return
								}
								s.SetupDone(false, true)
							})
						}()
					}
				})
			}
		})
	})
}

// okLine is the prototype's mint-dotted "found" line.
func okLine(c *ui.Context, s string) {
	ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
		ui.Box(c).Size(8, 8).Radius(4).Background(theme.Mint)
		ui.Text(c, s).FontSize(12).FontWeight(600).TextColor(theme.Ink2)
	})
}

func (s *Shell) saveKey() {
	key := strings.TrimSpace(s.chat.keyInput)
	if key == "" {
		return
	}
	s.chat.keyInput = ""
	if s.onKey == nil {
		return
	}
	if err := s.onKey(key); err != nil {
		s.chat.keyError = err.Error()
		return
	}
	s.chat.keyError = ""
	s.SetupDone(true, false)
}

// piVersion is shown in the setup card; main sets it from the pin.
var piVersion = "1.4.0"

// SetPiVersion tells the setup card which version it installs.
func SetPiVersion(v string) { piVersion = v }

// setRow is the prototype's .setrow: a label with a line under it, the
// control on the right, a rule below.
func setRow(c *ui.Context, key, label, desc string, control func()) {
	ui.Row(c.Key(key)).Gap(8).Padding(10, 0).AlignItems(ui.Center).Border(0, ui.Transparent).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Children(func() {
			ui.Text(c, label)
			if desc != "" {
				ui.Text(c, desc).FontSize(11.5).TextColor(theme.Ink3)
			}
		})
		control()
	})
	ui.Box(c.Key(key + "-rule")).Height(1).Background(theme.Line)
}

// settingsView is the Settings card.
func (f *fragment) settingsView(c *ui.Context) {
	s := f.s
	st := s.settings.get()
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Children(func() {
			if f.inBoard != "system-console" {
				setRow(c, "managers", s.tr("管理中心", "Manage"), s.tr("扩展工具、技能、我的应用与后台任务", "MCP, skills, apps, and background tasks"), func() {
					ui.Row(c).Gap(4).Children(func() {
						if mini(c, "m-mcp", s.tr("工具", "MCP")) {
							s.openFragment("builtin:mcp", nil, "user")
						}
						if mini(c, "m-sk", s.tr("技能", "Skills")) {
							s.openFragment("builtin:skills", nil, "user")
						}
						if mini(c, "m-app", s.tr("应用", "Apps")) {
							s.openFragment("builtin:apps", nil, "user")
						}
						if mini(c, "m-bg", s.tr("任务", "Tasks")) {
							s.openFragment("builtin:tasks", nil, "user")
						}
					})
				})
			}
			keyStatus := s.tr("未配置 · ~/.agent_lite/setting.json", "Missing · ~/.agent_lite/setting.json")
			if s.hasKey {
				keyStatus = s.tr("明文保存于 ~/.agent_lite/setting.json", "Saved in ~/.agent_lite/setting.json")
			}
			setRow(c, "key", s.tr("DeepSeek API 密钥", "DeepSeek API key"), keyStatus, func() {
				btnLbl := s.tr("更换", "Replace")
				if f.replacing {
					btnLbl = s.tr("取消", "Cancel")
				}
				if mini(c, "replace", btnLbl) {
					f.replacing = !f.replacing
				}
			})
			if f.replacing {
				ui.Row(c.Key("newkey")).Gap(6).Padding(8, 0).Children(func() {
					in := field(ui.TextInput(c, &f.keyDraft).Password().Placeholder("sk-…").Label(s.tr("新 API 密钥", "New API key"))).Grow(1)
					if (btnEl(c, s.tr("保存", "Save"), btnPrimary, true).Disabled(strings.TrimSpace(f.keyDraft) == "").Clicked() || in.Submitted()) && s.onKey != nil && strings.TrimSpace(f.keyDraft) != "" {
						if err := s.onKey(strings.TrimSpace(f.keyDraft)); err != nil {
							f.keyMsg = err.Error()
						} else {
							f.keyMsg, f.replacing = s.tr("已保存，助理已重启。", "Saved. The agent restarted."), false
							s.SetupDone(true, false)
						}
						f.keyDraft = ""
					}
				})
			}
			if f.keyMsg != "" {
				fine(c, f.keyMsg).Padding(4, 0)
			}
			model := 0
			if strings.Contains(st.Model, "pro") {
				model = 1
			}
			setRow(c, "model", s.tr("模型", "Model"), st.Model, func() {
				if v, ok := seg(c, "model", model, "Flash", "Pro"); ok {
					m := Models[v]
					s.settings.update(func(x *Settings) { x.Model = m })
					go s.backend.SetModel(m, "")
				}
			})
			think := slices.Index(Thinkings, st.Thinking)
			setRow(c, "thinking", s.tr("思考深度", "Thinking"), s.tr("默认低 · 关闭响应最快", "Default Low · Off is fastest"), func() {
				if v, ok := seg(c, "thinking", think, s.tr("关闭", "Off"), s.tr("低", "Low"), s.tr("中", "Mid"), s.tr("高", "High")); ok {
					t := Thinkings[v]
					s.settings.update(func(x *Settings) { x.Thinking = t })
					go s.backend.SetModel("", t)
				}
			})
			mode := 0
			if st.Mode == ModeLite {
				mode = 1
			}
			setRow(c, "mode", s.tr("默认展开方式", "Mode"), s.tr("点击悬浮球或菜单栏时打开", "What the ball and tray open"), func() {
				if v, ok := seg(c, "mode", mode, s.tr("面板", "Panel"), s.tr("轻量", "Lite")); ok {
					s.setMode(v == 1)
				}
			})
			smartSug := st.smartSuggestEnabled()
			setRow(c, "smart-sug", s.tr("智能建议与补全", "Smart suggestions"), s.tr("对话后推荐下一步 & 按 Tab 幽灵补全", "AI next-step prompts & Tab ghost completion"), func() {
				if sw(c, "smart-sug", s.tr("智能建议与补全", "Smart suggestions"), &smartSug) {
					v := smartSug
					s.settings.update(func(x *Settings) { x.SmartSuggest = &v })
					if !v {
						s.clearSmartSuggestions(true)
					}
				}
			})
			skinIdx := slices.Index(theme.Skins, st.Theme)
			if skinIdx < 0 {
				skinIdx = 0
			}
			setRow(c, "theme", s.tr("外观主题", "Theme"), s.tr("暖纸、深墨或毛玻璃风格", "Warm Paper, Dark Ink, or Frosted Glass"), func() {
				if v, ok := seg(c, "theme", skinIdx, s.tr("暖纸", "Paper"), s.tr("深墨", "Dark"), s.tr("毛玻璃", "Glass")); ok {
					sk := theme.Skins[v]
					s.settings.update(func(x *Settings) { x.Theme = sk })
					theme.SetSkin(sk)
					s.invalidate()
				}
			})
			langIdx := 0
			if st.Language == LangEN {
				langIdx = 1
			}
			langDesc := s.tr("界面与助理回复默认跟随此语言（当前会话保持原语言）", "UI and agent replies default to this language (sticky per session)")
			if s.chat.sessionLang != "" && s.chat.sessionLang != st.Language {
				langDesc = s.tr(
					fmt.Sprintf("当前会话保持%s · 新建对话将使用%s", langDisplayName(s.chat.sessionLang), langDisplayName(st.Language)),
					fmt.Sprintf("Current session stays %s · new chats use %s", langDisplayName(s.chat.sessionLang), langDisplayName(st.Language)),
				)
			} else if s.chat.sessionLang != "" {
				langDesc = s.tr(
					fmt.Sprintf("当前会话已锁定为%s", langDisplayName(s.chat.sessionLang)),
					fmt.Sprintf("Locked to %s for current session", langDisplayName(s.chat.sessionLang)),
				)
			}
			setRow(c, "lang", s.tr("语言 / Language", "Language / 语言"), langDesc, func() {
				if v, ok := seg(c, "lang", langIdx, "中文", "English"); ok {
					s.setLanguage(Languages[v])
				}
			})
			setRow(c, "keys", s.tr("全局快捷键", "Shortcuts"), s.tr("轻量模式 / 完整面板快捷呼出", "Lite / Panel, whatever the mode"), func() {
				lite, panel := keysLabel(s.liteShortcut), keysLabel(s.shortcut)
				if lite == "" {
					lite = "—"
				}
				if panel == "" {
					panel = "—"
				}
				kbd(c, lite+" · "+panel).Tooltip(s.shortcutErr)
			})
			layer := 0
			if st.CardsLayer == "floating" {
				layer = 1
			}
			layerDesc := s.tr("贴在桌面上，位于其他应用窗口之下", "Under your apps, on the desktop")
			if layer == 1 {
				layerDesc = s.tr("始终悬浮在其他应用窗口之上", "Above your apps")
			}
			setRow(c, "layer", s.tr("卡片层级", "Cards layer"), layerDesc, func() {
				if v, ok := seg(c, "layer", layer, s.tr("贴桌面", "Bottom"), s.tr("置顶悬浮", "Floating")); ok {
					s.settings.update(func(x *Settings) {
						x.CardsLayer = map[int]string{0: "bottom", 1: "floating"}[v]
					})
					s.relayer()
					s.arrange()
				}
			})
			motionIdx := max(0, slices.Index(CardMotions, st.CardMotion))
			setRow(c, "motion", s.tr("卡片出现特效", "Card entrance"), s.tr("切换立即实时预览当前卡片的入场动效", "Switch to preview card entrance motion live"), func() {
				if v, ok := seg(c, "motion", motionIdx,
					s.tr("3D翻折", "Hinge"),
					s.tr("反折", "Fold"),
					s.tr("渐入", "Fade"),
					s.tr("弹跳", "Pop"),
					s.tr("侧滑", "Glide"),
				); ok {
					s.setCardMotion(CardMotions[v])
				}
			})
			room := st.MakeRoom
			setRow(c, "room", s.tr("自动避让其他窗口", "Make room around my apps"), s.tr("桌面卡片自动让出你正在用的应用区域", "Cards move out of your apps' way"), func() {
				if sw(c, "room", s.tr("自动避让其他窗口", "Make room around my apps"), &room) {
					s.settings.update(func(x *Settings) { x.MakeRoom = room })
					s.arrange()
				}
			})
			ball := st.Ball
			setRow(c, "ball", s.tr("桌面悬浮球", "Floating ball"), "", func() {
				if sw(c, "ball", s.tr("桌面悬浮球", "Floating ball"), &ball) {
					s.setBall(ball)
				}
			})
			login := s.openAtLogin()
			setRow(c, "login", s.tr("开机自动启动", "Launch at login"), "", func() {
				if sw(c, "login", s.tr("开机自动启动", "Launch at login"), &login) {
					s.setOpenAtLogin(login)
				}
			})

			section(c, s.tr("剪贴板历史", "Clipboard history"))
			paused := st.clipPaused(s.data.Now())
			setRow(c, "pause", s.tr("暂停记录剪贴板", "Pause history"), s.tr("暂停期间复制的内容不会被保存", "Copies aren't kept while paused"), func() {
				if sw(c, "pause", s.tr("暂停记录剪贴板", "Pause history"), &paused) {
					s.setClipPaused(paused, 0)
				}
			})
			fine(c, s.tr("永不记录：密码管理器标记的敏感内容，以及以下应用的复制内容：", "Never kept: items password managers mark as concealed, and copies from these apps:")).Padding(8, 0, 4, 0)
			for _, id := range st.ClipExclude {
				id := id
				ui.Row(c.Key(id)).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, id).Font(mono).FontSize(11.5).Grow(1).SingleLine()
					if iconButton(c, "rm"+id, s.tr("移除", "Remove"), "✕") {
						s.settings.update(func(x *Settings) {
							x.ClipExclude = slices.DeleteFunc(x.ClipExclude, func(v string) bool { return v == id })
						})
					}
				})
			}
			ui.Row(c).Gap(6).Padding(6, 0).Children(func() {
				f.input(c, "excl", &f.excludeDraft, s.tr("应用 Bundle ID，例如 com.example.App", "App bundle ID, as com.example.App"), s.tr("排除应用", "Exclude app")).Grow(1)
				if btnEl(c, s.tr("添加", "Add"), btnPlain, true).Disabled(strings.TrimSpace(f.excludeDraft) == "").Clicked() {
					id := strings.TrimSpace(f.excludeDraft)
					s.settings.update(func(x *Settings) {
						if !slices.Contains(x.ClipExclude, id) {
							x.ClipExclude = append(x.ClipExclude, id)
						}
					})
					f.excludeDraft = ""
				}
			})
			if fr := s.clip.lastFront(); fr != "" {
				fine(c, s.tr("上一个使用的应用：", "The app you were last in: ")+fr)
			}

			section(c, s.tr("今日概览", "Today"))
			brief, review := st.TodayBrief, st.TodayReview
			setRow(c, "brief", s.tr("晨间简报", "Morning brief"), s.tr("每天早上首次打开时展示今日概览", "Opens Today the first time each morning"), func() {
				if sw(c, "brief", s.tr("晨间简报", "Morning brief"), &brief) {
					s.settings.update(func(x *Settings) { x.TodayBrief = brief })
				}
			})
			setRow(c, "review", s.tr("晚间回顾", "Evening review"), s.tr("每天 18:00 后提示收尾当天事项", "Offers to wrap up the day after 6 pm"), func() {
				if sw(c, "review", s.tr("晚间回顾", "Evening review"), &review) {
					s.settings.update(func(x *Settings) { x.TodayReview = review })
				}
			})

			perms := s.currentPermissions()
			setRow(c, "perms", s.tr("系统权限授权", "Mac permissions"), s.tr(
				fmt.Sprintf("已授权 %d/3（屏幕录制 · 辅助功能 · 完全磁盘访问）", perms.GrantedCount()),
				fmt.Sprintf("%d/3 granted (Screen Recording · Accessibility · Full Disk)", perms.GrantedCount()),
			), func() {
				if mini(c, "open-perms", s.tr("管理", "Manage")) {
					s.openFragment("builtin:permissions", nil, "user")
				}
			})

			devMode := st.DeveloperMode
			setRow(c, "devmode", s.tr("开发者模式", "Developer mode"), s.tr("在主界面显示执行轨迹入口、缓存命中率与底层诊断信息", "Show agent trace button, cache hit rate, and diagnostics"), func() {
				if sw(c, "devmode", s.tr("开发者模式", "Developer mode"), &devMode) {
					s.settings.update(func(x *Settings) { x.DeveloperMode = devMode })
					s.invalidate()
				}
			})

			section(c, s.tr("应用更新", "App updates"))
			setRow(c, "updates", s.tr("原地自动更新", "In-place updates"), s.updateSummaryText(), func() {
				switch s.upd.status {
				case updChecking, updDownloading:
					fine(c, s.tr("检查中…", "Working…"))
				case updAvailable:
					if btnEl(c, s.tr("安装 v"+s.upd.version, "Install v"+s.upd.version), btnPrimary, true).Clicked() {
						s.installUpdate()
					}
				case updReady:
					if btnEl(c, s.tr("重启以完成更新 →", "Restart to Update →"), btnPrimary, true).Clicked() {
						s.relaunchForUpdate()
					}
				default:
					if mini(c, "upd-chk", s.tr("检查更新", "Check")) {
						s.checkUpdates(true)
					}
				}
			})
			ui.Row(c).Gap(8).Padding(12, 0, 4, 0).AlignItems(ui.Center).Children(func() {
				rtLabel := "Pi " + piVersion
				if strings.HasPrefix(piVersion, "pi-go") {
					rtLabel = piVersion
				}
				fine(c, s.tr("Agent Lite · 你的个人数据保留在本机，仅对话内容会发送给 DeepSeek。", "Agent Lite · "+rtLabel+" · your data stays on this Mac, except what you send to DeepSeek.")).Grow(1)
				if btnEl(c, s.tr("退出", "Quit"), btnGhost, true).Clicked() {
					mygo.App.Quit()
				}
			})
		})
	})
}

func keysLabel(shortcut string) string {
	r := strings.NewReplacer("CmdOrCtrl+", "⌘ ", "Cmd+", "⌘ ", "Ctrl+", "⌃ ", "Alt+", "⌥ ", "Shift+", "⇧ ")
	return r.Replace(shortcut)
}

// ---------- toasts ----------

type pendingToast struct {
	msg  string
	undo func()
}

// drainToasts shows queued toasts in whichever window is building: in a
// card, the card's own toast; elsewhere, a hint at the bottom.
func (s *Shell) drainToasts(c *ui.Context) {
	if len(s.toasts) == 0 {
		return
	}
	for _, p := range s.toasts {
		s.showHint(p.msg)
	}
	s.toasts = nil
}

func (s *Shell) toastUndo(msg string, undo func()) {
	s.toasts = append(s.toasts, pendingToast{msg: msg, undo: undo})
	s.invalidate()
}

func transferText(text string) transfer.Data { return transfer.TextData(text) }

func (s *Shell) copyFiles(paths []string) {
	if s.panel == nil {
		return
	}
	s.clip.ignoreNext("")
	_ = mygo.Clipboard.WriteFiles(paths...)
}

func (s *Shell) copyImage(path string) {
	if s.panel == nil || path == "" {
		return
	}
	b, err := readFile(path)
	if err != nil {
		return
	}
	s.clip.ignoreNext("")
	_ = mygo.Clipboard.Write(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, b))))
}
