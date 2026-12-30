package shell

import (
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
				activeProv := s.chat.setupProvider
				if activeProv == "" {
					activeProv = "deepseek"
				}
				if activeProv == "deepseek" {
					cardTitle("Connect DeepSeek")
					ui.Text(s.tr("粘贴 DeepSeek API 密钥即可开始，或切换使用 OpenAI Auth、Antigravity ACP、自定义 API。", "Agent Lite runs on the DeepSeek API. Paste your key to start, or switch to another provider below.")).Style(style.LineHeight(1.45))
				} else {
					cardTitle(s.tr("连接模型服务商", "Connect a Model Provider"))
					ui.Text(s.tr("选择任意支持的模型服务商完成初始化，即可解锁对话与全部工具。", "Choose any supported model provider to activate Agent Lite.")).Style(style.LineHeight(1.45))
				}
				machineName := ResolveMachineAgentName()
				if !s.chat.setupNameInit {
					s.chat.setupNameInit = true
					prefill := machineName
					if s.settings != nil {
						if cur := strings.TrimSpace(s.settings.get().AgentName); cur != "" {
							prefill = cur
						}
					}
					s.setStr("chat:setupAgentName", &s.chat.setupAgentName, prefill)
				}
				ui.Column().Style(style.Gap(5)).Children(func() {
					ui.Text(s.tr("为主 Agent 起个名字", "Name your Chief Agent")).Style(style.FontSize(12), style.FontWeight(600))
					s.bindInput("chat:setupAgentName", &s.chat.setupAgentName, nil).
						Placeholder(s.tr("默认使用机器名：", "Default machine name: ") + machineName).
						OnSubmit(s.confirmSetupAgentName).
						Label(s.tr("为主 Agent 起个名字", "Chief Agent name")).
						Style(fieldStyle(), style.Width(style.Fill))
				})

				type setupProviderTab struct {
					id    string
					key   string
					label string
				}
				tabs := []setupProviderTab{
					{id: "deepseek", key: "setup-prov-deepseek", label: "DeepSeek API"},
					{id: "openai-auth", key: "setup-prov-openai", label: "OpenAI Auth"},
					{id: "antigravity-acp", key: "setup-prov-antigravity", label: "Antigravity ACP"},
					{id: "custom", key: "setup-prov-custom", label: s.tr("自定义 API", "Custom API")},
				}
				ui.Column().Style(style.Gap(5)).Children(func() {
					ui.Text(s.tr("模型服务商", "Model provider")).Style(style.FontSize(12), style.FontWeight(600))
					ui.Row().Style(style.Padding(3), style.Gap(4), style.Radius(12), style.Background(theme.SurfaceContainer), style.Wrap(true)).Children(func() {
						for _, tab := range tabs {
							tab := tab
							selected := activeProv == tab.id
							bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
							if selected {
								bg, fg, fw = theme.SurfaceLowest, theme.Ink, style.Weight(600)
							}
							ui.Row().Key(tab.key).Style(
								style.Height(28), style.Padding(0, 10), style.Radius(9),
								style.Align(style.Center), style.Background(bg), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(tab.label).Children(func() {
								ui.Text(tab.label).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg))
							}).OnClick(func() {
								s.chat.setupProvider = tab.id
								p := providerUI(s)
								if tab.id == "custom" && p.page != "custom:new" && !strings.HasPrefix(p.page, "custom:") {
									s.openCustomProviderDraft(nil)
									return
								}
								if tab.id == "antigravity-acp" && !p.acpAdvancedSynced && s.settings != nil {
									st := s.settings.get()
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
								}
								s.invalidate()
							})
						}
					})
				})

				switch activeProv {
				case "openai-auth":
					st := Settings{}
					if s.settings != nil {
						st = s.settings.get()
					}
					s.renderOpenAIAuthBody(st, providerUI(s), false)
				case "antigravity-acp":
					st := Settings{}
					if s.settings != nil {
						st = s.settings.get()
					}
					s.renderAntigravityACPBody(st, providerUI(s), false)
				case "custom":
					st := Settings{}
					if s.settings != nil {
						st = s.settings.get()
					}
					p := providerUI(s)
					if p.page != "custom:new" && !strings.HasPrefix(p.page, "custom:") {
						s.openCustomProviderDraft(nil)
					}
					s.renderCustomProviderEditorBody(st, p, false)
				default:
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
					fine(s.tr("明文保存于 ~/.agent_lite/setting.json（仅发送至 api.deepseek.com，升级不弹钥匙串）。", "Saved in ~/.agent_lite/setting.json. Sent only to api.deepseek.com."))
					ui.Link("Get a key", "https://platform.deepseek.com/api_keys").Style(style.FontSize(12))
				}
				if s.piOK {
					label := "Pi " + piVersion + " found"
					if strings.HasPrefix(piVersion, "pi-go") {
						label = piVersion + " ready"
					}
					okLine(label)
				}
			case "identity":
				machineName := ResolveMachineAgentName()
				if !s.chat.setupNameInit {
					s.chat.setupNameInit = true
					s.setStr("chat:setupAgentName", &s.chat.setupAgentName, s.settings.get().EffectiveAgentName())
				}
				cardTitle(s.tr("为主 Agent 起个名字", "Name your Chief Agent"))
				ui.Text(s.tr("主 Agent 是统管对话、工作台与专职 Bot 团队的总协调者（Chief）。回车即可直接采用本机机器名。", "Your Chief Agent coordinates Muse chats, Workbench threads, and specialist Bots. Press Enter to adopt your machine name.")).Style(style.LineHeight(1.45))
				ui.Row().Style(style.Gap(6)).Children(func() {
					s.bindInput("chat:setupAgentName", &s.chat.setupAgentName, nil).
						Placeholder(s.tr("默认使用机器名：", "Default machine name: ") + machineName).
						OnSubmit(s.confirmSetupAgentName).
						Label(s.tr("为主 Agent 起个名字", "Chief Agent name")).
						Style(fieldStyle(), style.Grow(1))
					btnEl(s.tr("确认", "Confirm"), btnPrimary, false).Key("setup-identity-save").
						OnClick(s.confirmSetupAgentName)
				})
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

func (s *Shell) confirmSetupAgentName() {
	chosen := strings.TrimSpace(s.chat.setupAgentName)
	if sig, ok := s.strSigs["chat:setupAgentName"]; ok && sig != nil {
		if v := strings.TrimSpace(sig.Peek()); v != "" || s.chat.setupAgentName != "" {
			chosen = v
		}
	}
	if chosen == "" {
		chosen = ResolveMachineAgentName()
	}
	s.applyAgentNameSetting(chosen)
	if strings.TrimSpace(s.chat.keyInput) != "" {
		s.saveKey()
	}
}

func (s *Shell) applySetupAgentNameIfNeeded() {
	chosen := strings.TrimSpace(s.chat.setupAgentName)
	if sig, ok := s.strSigs["chat:setupAgentName"]; ok && sig != nil {
		if v := strings.TrimSpace(sig.Peek()); v != "" {
			chosen = v
		}
	}
	if chosen != "" {
		s.applyAgentNameSetting(chosen)
	} else if s.settings != nil && strings.TrimSpace(s.settings.get().AgentName) == "" {
		s.applyAgentNameSetting(ResolveMachineAgentName())
	}
}

func (s *Shell) saveKey() {
	key := strings.TrimSpace(s.chat.keyInput)
	if key == "" {
		if sig, ok := s.strSigs["chat:keyInput"]; ok && sig != nil {
			key = strings.TrimSpace(sig.Peek())
		}
	}
	if key == "" {
		return
	}
	s.applySetupAgentNameIfNeeded()
	if s.onKey == nil {
		return
	}
	if err := s.onKey(key); err != nil {
		s.chat.keyError = err.Error()
		s.invalidate()
		return
	}
	s.setStr("chat:keyInput", &s.chat.keyInput, "")
	s.chat.keyError = ""
	s.completeProviderSetup("deepseek", true)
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

// settingsView delegates legacy builtin:settings directly to the unified
// canonical setting item renderer (setting_items.go) — zero duplicated logic.
func (f *fragment) settingsView() {
	f.s.renderUnifiedSettingsCard(f)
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
