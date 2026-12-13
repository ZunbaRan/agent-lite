package shell

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// setupCard is the first-run card, as the prototype's "Connect DeepSeek":
// the API key, and the pinned Pi (installed, or a button to install it).
func (s *Shell) setupCard(m *message) {
	c := ui.Current()
	ui.Column().Style(style.Gap(10)).Children(func() {
		if m.setup == "key" || !s.hasKey {
			ui.Text("Welcome. One step before we start.").Style(style.FontSize(14), style.LineHeight(1.5))
		}
		cardBox().Children(func() {
			switch m.setup {
			case "key":
				cardTitle("Connect DeepSeek")
				ui.Text("Agent Lite runs on the DeepSeek API. Paste your key to start.").Style(style.LineHeight(1.45))
				keySig := s.strSig("chat:keyInput", &s.chat.keyInput)
				ui.Column().Style(style.Gap(5)).Children(func() {
					ui.Text("API key").Style(style.FontSize(12), style.FontWeight(600))
					ui.Row().Style(style.Gap(6)).Children(func() {
						s.bindInput("chat:keyInput", &s.chat.keyInput, nil).
							Password(true).Placeholder("sk-…").OnSubmit(s.saveKey).
							Label("DeepSeek API key").
							Style(fieldStyle(), style.Grow(1))
						btnEl("Save", btnPrimary, false).Key("setup-key-save").
							Disabled(func() bool { return strings.TrimSpace(keySig.Get()) == "" }).
							OnClick(s.saveKey)
					})
				})
				if s.chat.keyError != "" {
					k := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 100 * time.Millisecond, Value: -5}, {At: 300 * time.Millisecond, Value: 5}, {At: 400 * time.Millisecond, Value: 0}})
					ui.Text(s.chat.keyError).Key("err-" + s.chat.keyError).Style(
						style.FontSize(12), style.FontWeight(600), style.TextColor(theme.TomatoD),
						ui.LivePose(func() style.Transform { return style.Transform{X: k.Get()} }),
					)
				}
				if s.piOK {
					label := "Pi " + piVersion + " found"
					if strings.HasPrefix(piVersion, "pi-go") {
						label = piVersion + " ready"
					}
					okLine(label)
				}
				fine(s.tr("明文保存于 ~/.agent_lite/setting.json（仅发送至 api.deepseek.com，升级不弹钥匙串）。", "Saved in ~/.agent_lite/setting.json. Sent only to api.deepseek.com."))
				ui.Link("Get a key", "https://platform.deepseek.com/api_keys").Style(style.FontSize(12))
			case "permissions":
				s.permissionsBody(true, nil)
			case "pi":
				cardTitle("Install the agent runtime")
				msg := "Agent Lite runs Pi " + piVersion + " in its own folder. It needs Node.js; installing takes about a minute."
				if s.piErr != "" {
					msg = s.piErr
				}
				ui.Text(msg).Style(style.LineHeight(1.45))
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					if s.chat.installing {
						theme.Mark(5, true, c.Now())
						fine("Installing…")
						return
					}
					ui.Spacer()
					btnEl("Install Pi "+piVersion, btnPrimary, false).Key("setup-install-pi").OnClick(func() {
						if s.onInstall == nil {
							return
						}
						s.chat.installing = true
						s.invalidate()
						go func() {
							err := s.onInstall()
							s.onMain(func() {
								s.chat.installing = false
								if err != nil {
									s.piErr = "Install failed: " + err.Error()
									s.invalidate()
									return
								}
								s.SetupDone(false, true)
							})
						}()
					})
				})
			}
		})
	})
}

// okLine is the prototype's mint-dotted "found" line.
func okLine(s string) {
	ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
		ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(theme.Mint))
		ui.Text(s).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
	})
}

func (s *Shell) saveKey() {
	key := strings.TrimSpace(s.chat.keyInput)
	if key == "" {
		return
	}
	s.setStr("chat:keyInput", &s.chat.keyInput, "")
	if s.onKey == nil {
		return
	}
	if err := s.onKey(key); err != nil {
		s.chat.keyError = err.Error()
		s.invalidate()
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
func setRow(key, label, desc string, control func()) {
	ui.Row().Key(key).Style(style.Gap(8), style.Padding(10, 0), style.Align(style.Center), style.BorderWidth(0), style.BorderColor(style.Transparent)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
			ui.Text(label)
			if desc != "" {
				ui.Text(desc).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			}
		})
		control()
	})
	ui.Box().Key(key+"-rule").Style(style.Height(1), style.Background(theme.Line))
}

// setRowStacked lays label + description above a full-width control row, used
// for multi-option controls (4-5 pills) inside compact floating cards so labels
// never squeeze into a narrow vertical column.
func setRowStacked(key, label, desc string, control func()) {
	ui.Column().Key(key).Style(style.Gap(8), style.Padding(10, 0)).Children(func() {
		ui.Column().Style(style.Gap(1)).Children(func() {
			ui.Text(label)
			if desc != "" {
				ui.Text(desc).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			}
		})
		control()
	})
	ui.Box().Key(key+"-rule").Style(style.Height(1), style.Background(theme.Line))
}

// settingsView is the Settings card. Keeps a single persistent ScrollView so
// toggling switches or themes updates in-place without jumping back to top.
func (f *fragment) settingsView() {
	s := f.s
	ui.ScrollView().Key("set-scroll").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			st := s.settings.get()
			ui.Column().Children(func() {
				if f.inBoard != "system-console" {
					setRowStacked("managers", s.tr("管理中心", "Manage"), s.tr("扩展工具、技能、我的应用与后台任务", "MCP, skills, apps, and background tasks"), func() {
						ui.Row().Style(style.Gap(5), style.Wrap(true)).Children(func() {
							mini("m-mcp", s.tr("工具", "MCP")).OnClick(func() { s.openFragment("builtin:mcp", nil, "user") })
							mini("m-sk", s.tr("技能", "Skills")).OnClick(func() { s.openFragment("builtin:skills", nil, "user") })
							mini("m-app", s.tr("应用", "Apps")).OnClick(func() { s.openFragment("builtin:apps", nil, "user") })
							mini("m-bg", s.tr("任务", "Tasks")).OnClick(func() { s.openFragment("builtin:tasks", nil, "user") })
							mini("m-a2a", s.tr("A2A", "A2A")).OnClick(func() { s.openFragment("builtin:a2a", nil, "user") })
							mini("m-ibx", s.tr("收件箱", "Inbox")).OnClick(func() { s.openFragment("builtin:inbox", nil, "user") })
						})
					})
				}
			keyStatus := s.tr("未配置 · ~/.agent_lite/setting.json", "Missing · ~/.agent_lite/setting.json")
			if s.hasKey {
				keyStatus = s.tr("明文保存于 ~/.agent_lite/setting.json", "Saved in ~/.agent_lite/setting.json")
			}
			setRow("key", s.tr("DeepSeek API 密钥", "DeepSeek API key"), keyStatus, func() {
				btnLbl := s.tr("更换", "Replace")
				if f.replacing {
					btnLbl = s.tr("取消", "Cancel")
				}
				mini("replace", btnLbl).OnClick(func() {
					f.replacing = !f.replacing
					s.invalidate()
				})
			})
			if f.replacing {
				keySig := s.strSig(f.inst+":keyDraft", &f.keyDraft)
				saveKey := func() {
					v := strings.TrimSpace(keySig.Peek())
					if s.onKey == nil || v == "" {
						return
					}
					if err := s.onKey(v); err != nil {
						f.keyMsg = err.Error()
					} else {
						f.keyMsg, f.replacing = s.tr("已保存，助理已重启。", "Saved. The agent restarted."), false
						s.SetupDone(true, false)
					}
					s.setStr(f.inst+":keyDraft", &f.keyDraft, "")
					s.invalidate()
				}
				ui.Row().Key("newkey").Style(style.Gap(6), style.Padding(8, 0)).Children(func() {
					s.bindInput(f.inst+":keyDraft", &f.keyDraft, nil).
						Password(true).Placeholder("sk-…").OnSubmit(saveKey).
						Label(s.tr("新 API 密钥", "New API key")).
						Style(fieldStyle(), style.Grow(1))
					btnEl(s.tr("保存", "Save"), btnPrimary, true).Key("set-key-save").
						Disabled(func() bool { return strings.TrimSpace(keySig.Get()) == "" }).
						OnClick(saveKey)
				})
			}
			if f.keyMsg != "" {
				fine(f.keyMsg).Style(style.Padding(4, 0))
			}
			model := 0
			if strings.Contains(st.Model, "pro") {
				model = 1
			}
			setRow("model", s.tr("模型", "Model"), st.Model, func() {
				seg("model", model, func(v int) {
					m := Models[v]
					s.settings.update(func(x *Settings) { x.Model = m })
					go s.backend.SetModel(m, "")
					s.invalidate()
				}, "Flash", "Pro")
			})
			think := slices.Index(Thinkings, st.Thinking)
			setRow("thinking", s.tr("思考深度", "Thinking"), s.tr("默认低 · 关闭响应最快", "Default Low · Off is fastest"), func() {
				seg("thinking", think, func(v int) {
					t := Thinkings[v]
					s.settings.update(func(x *Settings) { x.Thinking = t })
					go s.backend.SetModel("", t)
					s.invalidate()
				}, s.tr("关闭", "Off"), s.tr("低", "Low"), s.tr("中", "Mid"), s.tr("高", "High"))
			})
			mode := 0
			if st.Mode == ModeLite {
				mode = 1
			}
			setRow("mode", s.tr("默认展开方式", "Mode"), s.tr("点击悬浮球或菜单栏时打开", "What the ball and tray open"), func() {
				seg("mode", mode, func(v int) {
					s.setMode(v == 1)
				}, s.tr("面板", "Panel"), s.tr("轻量", "Lite"))
			})
			setRow("smart-sug", s.tr("智能建议与补全", "Smart suggestions"), s.tr("对话后推荐下一步 & 按 Tab 幽灵补全", "AI next-step prompts & Tab ghost completion"), func() {
				sw("smart-sug", s.tr("智能建议与补全", "Smart suggestions"), st.smartSuggestEnabled(), func(v bool) {
					val := v
					s.settings.update(func(x *Settings) { x.SmartSuggest = &val })
					if !val {
						s.clearSmartSuggestions(true)
					}
					s.invalidate()
				})
			})
			skinIdx := max(0, slices.Index(theme.Skins, st.Theme))
			setRow("theme", s.tr("外观主题", "Theme"), s.tr("暖纸、深墨或毛玻璃风格", "Warm Paper, Dark Ink, or Frosted Glass"), func() {
				seg("theme", skinIdx, func(v int) {
					sk := theme.Skins[v]
					s.settings.update(func(x *Settings) { x.Theme = sk })
					theme.SetSkin(sk)
					s.themeSig().Set(theme.Pieces())
					s.invalidate()
				}, s.tr("暖纸", "Paper"), s.tr("深墨", "Dark"), s.tr("毛玻璃", "Glass"))
			})
			setRow("agent-name", s.tr("助理名称", "Agent name"), s.tr("显示在主界面与局域网 A2A", "Header & LAN A2A name"), func() {
				if f.fields == nil {
					f.fields = map[string]string{}
				}
				if _, ok := f.fields["agent_name_init"]; !ok {
					f.fields["agent_name"] = st.EffectiveAgentName()
					f.fields["agent_name_init"] = "1"
				}
				nameDraft := f.fields["agent_name"]
				nameSig := s.strSig(f.inst+":agentname", &nameDraft)
				saveName := func() {
					n := strings.TrimSpace(nameSig.Peek())
					if n == "" {
						n = "Agent Lite"
					}
					s.settings.update(func(x *Settings) { x.AgentName = n })
					f.fields["agent_name"] = n
					nameSig.Set(n)
					s.sess.scopeSent = false
					s.syncA2AIdentity()
					s.toast(s.tr("助理名称已更新为：", "Agent renamed to: ") + n)
					s.invalidate()
				}
				ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
					s.bindInput(f.inst+":agentname", &nameDraft, func(v string) {
						f.fields["agent_name"] = v
					}).Placeholder(s.tr("例如：小陆 / Jarvis", "e.g. Jarvis")).OnSubmit(saveName).
						Key("set-agent-name").Label(s.tr("助理名称", "Agent name")).Style(fieldStyle(), style.Width(122))
					mini("set-agent-name-save", s.tr("保存", "Save")).OnClick(saveName)
				})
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
			setRow("lang", s.tr("语言 / Language", "Language / 语言"), langDesc, func() {
				seg("lang", langIdx, func(v int) {
					s.setLanguage(Languages[v])
				}, "中文", "English")
			})
			setRow("keys", s.tr("全局快捷键", "Shortcuts"), s.tr("轻量模式 / 完整面板快捷呼出", "Lite / Panel, whatever the mode"), func() {
				lite, panel := keysLabel(s.liteShortcut), keysLabel(s.shortcut)
				if lite == "" {
					lite = "—"
				}
				if panel == "" {
					panel = "—"
				}
				kbd(lite + " · " + panel).Tooltip(s.shortcutErr)
			})
			layer := 0
			if st.CardsLayer == "floating" {
				layer = 1
			}
			layerDesc := s.tr("贴在桌面上，位于其他应用窗口之下", "Under your apps, on the desktop")
			if layer == 1 {
				layerDesc = s.tr("始终悬浮在其他应用窗口之上", "Above your apps")
			}
			setRow("layer", s.tr("卡片层级", "Cards layer"), layerDesc, func() {
				seg("layer", layer, func(v int) {
					s.settings.update(func(x *Settings) {
						x.CardsLayer = map[int]string{0: "bottom", 1: "floating"}[v]
					})
					s.relayer()
					s.arrange()
					s.invalidate()
				}, s.tr("贴桌面", "Bottom"), s.tr("置顶悬浮", "Floating"))
			})
			motionIdx := max(0, slices.Index(CardMotions, st.CardMotion))
			motionRow := setRow
			if f.inBoard != "system-console" {
				motionRow = setRowStacked
			}
			motionRow("motion", s.tr("卡片出现特效", "Card entrance"), s.tr("切换立即实时预览当前卡片的入场动效", "Switch to preview card entrance motion live"), func() {
				seg("motion", motionIdx, func(v int) {
					s.setCardMotion(CardMotions[v])
				},
					s.tr("3D翻折", "Hinge"),
					s.tr("反折", "Fold"),
					s.tr("渐入", "Fade"),
					s.tr("弹跳", "Pop"),
					s.tr("侧滑", "Glide"),
				)
			})
			setRow("room", s.tr("自动避让其他窗口", "Make room around my apps"), s.tr("桌面卡片自动让出你正在用的应用区域", "Cards move out of your apps' way"), func() {
				sw("room", s.tr("自动避让其他窗口", "Make room around my apps"), st.MakeRoom, func(room bool) {
					s.settings.update(func(x *Settings) { x.MakeRoom = room })
					s.arrange()
					s.invalidate()
				})
			})
			setRow("ball", s.tr("桌面悬浮球", "Floating ball"), "", func() {
				sw("ball", s.tr("桌面悬浮球", "Floating ball"), st.Ball, func(ball bool) {
					s.setBall(ball)
				})
			})
			setRow("login", s.tr("开机自动启动", "Launch at login"), "", func() {
				sw("login", s.tr("开机自动启动", "Launch at login"), s.openAtLogin(), func(login bool) {
					s.setOpenAtLogin(login)
					s.invalidate()
				})
			})

			section(s.tr("剪贴板历史", "Clipboard history"))
			setRow("pause", s.tr("暂停记录剪贴板", "Pause history"), s.tr("暂停期间复制的内容不会被保存", "Copies aren't kept while paused"), func() {
				sw("pause", s.tr("暂停记录剪贴板", "Pause history"), st.clipPaused(s.data.Now()), func(paused bool) {
					s.setClipPaused(paused, 0)
				})
			})
			fine(s.tr("永不记录：密码管理器标记的敏感内容，以及以下应用的复制内容：", "Never kept: items password managers mark as concealed, and copies from these apps:")).Style(style.Padding(8, 0, 4, 0))
			for _, id := range st.ClipExclude {
				id := id
				ui.Row().Key(id).Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(id).Style(style.Font(mono), style.FontSize(11.5), style.Grow(1), style.SingleLine(true))
					iconButton("rm"+id, s.tr("移除", "Remove"), "✕").OnClick(func() {
						s.settings.update(func(x *Settings) {
							x.ClipExclude = slices.DeleteFunc(x.ClipExclude, func(v string) bool { return v == id })
						})
						s.invalidate()
					})
				})
			}
			exclSig := s.strSig(f.inst+":excl", &f.excludeDraft)
			addExcl := func() {
				id := strings.TrimSpace(exclSig.Peek())
				if id == "" {
					return
				}
				s.settings.update(func(x *Settings) {
					if !slices.Contains(x.ClipExclude, id) {
						x.ClipExclude = append(x.ClipExclude, id)
					}
				})
				s.setStr(f.inst+":excl", &f.excludeDraft, "")
				s.invalidate()
			}
			ui.Row().Style(style.Gap(6), style.Padding(6, 0)).Children(func() {
				f.input("excl", &f.excludeDraft, s.tr("应用 Bundle ID，例如 com.example.App", "App bundle ID, as com.example.App"), s.tr("排除应用", "Exclude app")).
					OnSubmit(addExcl).
					Style(style.Grow(1))
				btnEl(s.tr("添加", "Add"), btnPlain, true).Key("excl-add").
					Disabled(func() bool { return strings.TrimSpace(exclSig.Get()) == "" }).
					OnClick(addExcl)
			})
			if fr := s.clip.lastFront(); fr != "" {
				fine(s.tr("上一个使用的应用：", "The app you were last in: ") + fr)
			}

			section(s.tr("今日概览", "Today"))
			setRow("brief", s.tr("晨间简报", "Morning brief"), s.tr("每天早上首次打开时展示今日概览", "Opens Today the first time each morning"), func() {
				sw("brief", s.tr("晨间简报", "Morning brief"), st.TodayBrief, func(brief bool) {
					s.settings.update(func(x *Settings) { x.TodayBrief = brief })
					s.invalidate()
				})
			})
			setRow("review", s.tr("晚间回顾", "Evening review"), s.tr("每天 18:00 后提示收尾当天事项", "Offers to wrap up the day after 6 pm"), func() {
				sw("review", s.tr("晚间回顾", "Evening review"), st.TodayReview, func(review bool) {
					s.settings.update(func(x *Settings) { x.TodayReview = review })
					s.invalidate()
				})
			})

			perms := s.currentPermissions()
			setRow("perms", s.tr("系统权限授权", "Mac permissions"), s.tr(
				fmt.Sprintf("已授权 %d/4（屏幕录制 · 辅助功能 · 完全磁盘访问 · 通知）", perms.GrantedCount()),
				fmt.Sprintf("%d/4 granted (Screen · Accessibility · Full Disk · Notifications)", perms.GrantedCount()),
			), func() {
				mini("open-perms", s.tr("管理", "Manage")).OnClick(func() {
					s.openFragment("builtin:permissions", nil, "user")
				})
			})

			setRow("devmode", s.tr("开发者模式", "Developer mode"), s.tr("在主界面显示执行轨迹入口、缓存命中率与底层诊断信息", "Show agent trace button, cache hit rate, and diagnostics"), func() {
				sw("devmode", s.tr("开发者模式", "Developer mode"), st.DeveloperMode, func(devMode bool) {
					s.settings.update(func(x *Settings) { x.DeveloperMode = devMode })
					s.invalidate()
				})
			})

			section(s.tr("应用更新", "App updates"))
			setRow("update-alerts", s.tr("新版本提醒", "Update alerts"), s.tr("检测到新版本发布时自动弹出升级卡片", "Automatically pop up an upgrade card when a new version is available"), func() {
				sw("update-alerts", s.tr("新版本提醒", "Update alerts"), st.EffectiveUpdateAlerts(), func(on bool) {
					s.settings.update(func(x *Settings) {
						v := on
						x.UpdateAlerts = &v
					})
					s.invalidate()
				})
			})
			setRow("updates", s.tr("原地自动更新", "In-place updates"), s.updateSummaryText(), func() {
				switch s.upd.status {
				case updChecking, updDownloading:
					fine(s.tr("检查中…", "Working…"))
				case updAvailable:
					btnEl(s.tr("升级 v"+s.upd.version, "Update v"+s.upd.version), btnPrimary, true).Key("upd-install").OnClick(func() {
						s.openFragment("builtin:update", nil, "user")
					})
				case updReady:
					btnEl(s.tr("重启以完成更新 →", "Restart to Update →"), btnPrimary, true).Key("upd-relaunch").OnClick(func() {
						s.relaunchForUpdate()
					})
				default:
					mini("upd-chk", s.tr("检查更新", "Check")).OnClick(func() {
						s.checkUpdates(true)
					})
				}
			})
			ui.Row().Style(style.Gap(8), style.Padding(12, 0, 4, 0), style.Align(style.Center)).Children(func() {
				rtLabel := "Pi " + piVersion
				if strings.HasPrefix(piVersion, "pi-go") {
					rtLabel = piVersion
				}
				fine(s.tr("Agent Lite · 你的个人数据保留在本机，仅对话内容会发送给 DeepSeek。", "Agent Lite · "+rtLabel+" · your data stays on this Mac, except what you send to DeepSeek.")).Style(style.Grow(1))
				btnEl(s.tr("退出", "Quit"), btnGhost, true).Key("set-quit").OnClick(func() {
					mygo.App.Quit()
				})
			})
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
func (s *Shell) drainToasts() {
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
