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
				fine(c, "Stored in macOS Keychain. Sent only to api.deepseek.com. Never shown or written to a file.")
				ui.Link(c, "Get a key", "https://platform.deepseek.com/api_keys").FontSize(12)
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
				setRow(c, "managers", "Manage", "MCP, skills, apps, and background tasks", func() {
					ui.Row(c).Gap(4).Children(func() {
						if mini(c, "m-mcp", "MCP") {
							s.openFragment("builtin:mcp", nil, "user")
						}
						if mini(c, "m-sk", "Skills") {
							s.openFragment("builtin:skills", nil, "user")
						}
						if mini(c, "m-app", "Apps") {
							s.openFragment("builtin:apps", nil, "user")
						}
						if mini(c, "m-bg", "Tasks") {
							s.openFragment("builtin:tasks", nil, "user")
						}
					})
				})
			}
			keyStatus := "Missing"
			if s.hasKey {
				keyStatus = "In macOS Keychain"
			}
			setRow(c, "key", "DeepSeek API key", keyStatus, func() {
				if mini(c, "replace", map[bool]string{true: "Cancel", false: "Replace"}[f.replacing]) {
					f.replacing = !f.replacing
				}
			})
			if f.replacing {
				ui.Row(c.Key("newkey")).Gap(6).Padding(8, 0).Children(func() {
					in := field(ui.TextInput(c, &f.keyDraft).Password().Placeholder("sk-…").Label("New API key")).Grow(1)
					if (btnEl(c, "Save", btnPrimary, true).Disabled(strings.TrimSpace(f.keyDraft) == "").Clicked() || in.Submitted()) && s.onKey != nil && strings.TrimSpace(f.keyDraft) != "" {
						if err := s.onKey(strings.TrimSpace(f.keyDraft)); err != nil {
							f.keyMsg = err.Error()
						} else {
							f.keyMsg, f.replacing = "Saved. The agent restarted.", false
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
			setRow(c, "model", "Model", st.Model, func() {
				if v, ok := seg(c, "model", model, "Flash", "Pro"); ok {
					m := Models[v]
					s.settings.update(func(x *Settings) { x.Model = m })
					go s.backend.SetModel(m, "")
				}
			})
			think := slices.Index(Thinkings, st.Thinking)
			setRow(c, "thinking", "Thinking", "Default Low · Off is fastest", func() {
				if v, ok := seg(c, "thinking", think, "Off", "Low", "Mid", "High"); ok {
					t := Thinkings[v]
					s.settings.update(func(x *Settings) { x.Thinking = t })
					go s.backend.SetModel("", t)
				}
			})
			mode := 0
			if st.Mode == ModeLite {
				mode = 1
			}
			setRow(c, "mode", "Mode", "What the ball and tray open", func() {
				if v, ok := seg(c, "mode", mode, "Panel", "Lite"); ok {
					s.setMode(v == 1)
				}
			})
			smartSug := st.smartSuggestEnabled()
			setRow(c, "smart-sug", "Smart suggestions", "AI next-step prompts & Tab ghost completion", func() {
				if sw(c, "smart-sug", "Smart suggestions", &smartSug) {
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
			setRow(c, "theme", "Theme", "Warm Paper, Dark Ink, or Frosted Glass", func() {
				if v, ok := seg(c, "theme", skinIdx, "Paper", "Dark", "Glass"); ok {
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
			langDesc := "Agent replies default to this language (sticky per session)"
			if s.chat.sessionLang != "" && s.chat.sessionLang != st.Language {
				langDesc = fmt.Sprintf("Current session stays %s · new chats use %s", langDisplayName(s.chat.sessionLang), langDisplayName(st.Language))
			} else if s.chat.sessionLang != "" {
				langDesc = fmt.Sprintf("Locked to %s for current session", langDisplayName(s.chat.sessionLang))
			}
			setRow(c, "lang", "Language / 语言", langDesc, func() {
				if v, ok := seg(c, "lang", langIdx, "中文", "English"); ok {
					s.setLanguage(Languages[v])
				}
			})
			setRow(c, "keys", "Shortcuts", "Lite / Panel, whatever the mode", func() {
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
			setRow(c, "layer", "Cards layer", map[int]string{0: "Under your apps, on the desktop", 1: "Above your apps"}[layer], func() {
				if v, ok := seg(c, "layer", layer, "Bottom", "Floating"); ok {
					s.settings.update(func(x *Settings) {
						x.CardsLayer = map[int]string{0: "bottom", 1: "floating"}[v]
					})
					s.relayer()
					s.arrange()
				}
			})
			room := st.MakeRoom
			setRow(c, "room", "Make room around my apps", "Cards move out of your apps' way", func() {
				if sw(c, "room", "Make room around my apps", &room) {
					s.settings.update(func(x *Settings) { x.MakeRoom = room })
					s.arrange()
				}
			})
			ball := st.Ball
			setRow(c, "ball", "Floating ball", "", func() {
				if sw(c, "ball", "Floating ball", &ball) {
					s.setBall(ball)
				}
			})
			login := s.openAtLogin()
			setRow(c, "login", "Launch at login", "", func() {
				if sw(c, "login", "Launch at login", &login) {
					s.setOpenAtLogin(login)
				}
			})

			section(c, "Clipboard history")
			paused := st.clipPaused(s.data.Now())
			setRow(c, "pause", "Pause history", "Copies aren't kept while paused", func() {
				if sw(c, "pause", "Pause history", &paused) {
					s.setClipPaused(paused, 0)
				}
			})
			fine(c, "Never kept: items password managers mark as concealed, and copies from these apps:").Padding(8, 0, 4, 0)
			for _, id := range st.ClipExclude {
				id := id
				ui.Row(c.Key(id)).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, id).Font(mono).FontSize(11.5).Grow(1).SingleLine()
					if iconButton(c, "rm"+id, "Remove", "✕") {
						s.settings.update(func(x *Settings) {
							x.ClipExclude = slices.DeleteFunc(x.ClipExclude, func(v string) bool { return v == id })
						})
					}
				})
			}
			ui.Row(c).Gap(6).Padding(6, 0).Children(func() {
				f.input(c, "excl", &f.excludeDraft, "App bundle ID, as com.example.App", "Exclude app").Grow(1)
				if btnEl(c, "Add", btnPlain, true).Disabled(strings.TrimSpace(f.excludeDraft) == "").Clicked() {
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
				fine(c, "The app you were last in: "+fr)
			}

			section(c, "Today")
			brief, review := st.TodayBrief, st.TodayReview
			setRow(c, "brief", "Morning brief", "Opens Today the first time each morning", func() {
				if sw(c, "brief", "Morning brief", &brief) {
					s.settings.update(func(x *Settings) { x.TodayBrief = brief })
				}
			})
			setRow(c, "review", "Evening review", "Offers to wrap up the day after 6 pm", func() {
				if sw(c, "review", "Evening review", &review) {
					s.settings.update(func(x *Settings) { x.TodayReview = review })
				}
			})

			section(c, "App updates")
			setRow(c, "updates", "In-place updates", s.updateSummaryText(), func() {
				switch s.upd.status {
				case updChecking, updDownloading:
					fine(c, "Working…")
				case updAvailable:
					if btnEl(c, "Install v"+s.upd.version, btnPrimary, true).Clicked() {
						s.installUpdate()
					}
				case updReady:
					if btnEl(c, "Restart to Update →", btnPrimary, true).Clicked() {
						s.relaunchForUpdate()
					}
				default:
					if mini(c, "upd-chk", "Check") {
						s.checkUpdates(true)
					}
				}
			})
			ui.Row(c).Gap(8).Padding(12, 0, 4, 0).AlignItems(ui.Center).Children(func() {
				rtLabel := "Pi " + piVersion
				if strings.HasPrefix(piVersion, "pi-go") {
					rtLabel = piVersion
				}
				fine(c, "Agent Lite · "+rtLabel+" · your data stays on this Mac, except what you send to DeepSeek.").Grow(1)
				if btnEl(c, "Quit", btnGhost, true).Clicked() {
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
