package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/card"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// Panel size (plan §5.2). On desktop, Chips are rendered inside the same
// transparent window directly beneath the Panel card (saving a whole GPU
// swapchain + Skia context and keeping Panel + Chips animations locked).
const (
	panelW      = 416
	panelH      = 660
	panelPad    = 14
	panelChipsH = 112
)

type panelState struct {
	md    markdown.Options
	input     ui.Element
	inputArea *ui.TextAreaElement
}

func (s *Shell) panelSugState() (list []suggestion, ghost string, typing, explicitTrigger, open bool) {
	list, ghost = s.suggestions()
	trimmedIn := strings.TrimSpace(s.chat.input)
	typing = trimmedIn != ""
	explicitTrigger = strings.HasPrefix(trimmedIn, "/") || strings.Contains(s.chat.input, "@")
	if !explicitTrigger && len(s.chat.msgs) > 0 && len(list) > 3 {
		list = list[:3]
	}
	open = !s.chat.sugClosed && !s.chat.running && !s.needsSetup() && s.chat.status != "offline" && len(list) > 0 && (!typing || explicitTrigger)
	return list, ghost, typing, explicitTrigger, open
}

// PanelView builds the chat panel, as the prototype's: a header, the
// conversation (or the morning greeting), the status line, suggestions
// over the composer, and the composer. Chips float under the panel in a
// window of their own (chipsView).
func (s *Shell) PanelView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))

	ui.Shortcut(ui.Cmd, ui.KeyN, s.newChat)
	ui.Shortcut(ui.Cmd, ui.KeyB, s.toggleWorkspaceCard)
	ui.Shortcut(ui.Cmd, ui.KeyK, s.toggleExplore)
	ui.Shortcut(ui.Cmd, ui.KeyComma, func() { s.openFragment("builtin:settings", nil, "user") })
	ui.Shortcut(0, ui.KeyEscape, func() {
		_, _, _, _, open := s.panelSugState()
		if open {
			s.chat.sugClosed, s.chat.sel = true, -1
			s.invalidate()
			return
		}
		s.hidePanel()
	})
	ui.Shortcut(0, ui.KeyDown, func() {
		list, _, _, _, open := s.panelSugState()
		if open && len(list) > 0 {
			s.chat.sel = min(s.chat.sel+1, len(list)-1)
			s.invalidate()
		}
	})
	ui.Shortcut(0, ui.KeyUp, func() {
		list, _, _, _, open := s.panelSugState()
		if open && len(list) > 0 {
			s.chat.sel = max(s.chat.sel-1, -1)
			s.invalidate()
		}
	})
	ui.Shortcut(0, ui.KeyTab, func() {
		s.acceptGhost()
	})

	inSig := s.strSig("chat:input", &s.chat.input)
	focusSig := ui.NewSignal(s.chat.focusIn)
	sugsOpenMemo := ui.NewMemo(func() bool {
		_ = s.revSig().Get()
		_ = focusSig.Get()
		return s.sugsOpen()
	})

	ui.Watch(func() uint64 { return s.revSig().Get() }, func(_, _ uint64) {
		s.drainToasts()
	})

	buildCard := func(card ui.Element) {
		card.Children(func() {
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				s.header()
				s.sideChatBanner()
				if s.chat.status == agent.Offline && !s.needsSetup() {
					s.offlineBanner()
				}
			})
			ui.Box().Key("body").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
				s.messagesMount(inSig)
			})
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				_ = inSig.Get()
				_ = sugsOpenMemo.Get()
				list, ghost, typing, explicitTrigger, open := s.panelSugState()
				if !open {
					s.chat.sel = -1
				}
				if open && typing && explicitTrigger {
					ui.Column().Key("sugwrap").Style(style.Padding(4, 14, 6, 14)).Children(func() {
						s.sugsView("p:sugs", list, ghost, false)
					})
				}
			})
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				s.bgStatusStrip(false)
				s.statusLine()
			})
			s.composerMount(inSig, focusSig)
			if s.panel != nil {
				s.panelResizeGrip()
			}
		})
	}

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		if s.panel == nil {
			// Headless tests render the bare 400×560 panel card.
			root := ui.Column().Key("proot").Style(
				style.Width(style.Fill), style.Height(style.Fill), style.Radius(24),
				style.Dynamic(func() style.Attr {
					_ = s.themeSig().Get()
					return style.Background(theme.SurfaceLowest)
				}),
				style.Overflow(style.Clip),
			)
			buildCard(root)
			return
		}
		motion := ui.NewAnimated(1, ui.Smooth)
		ui.Watch(func() uint64 {
			_ = s.revSig().Get()
			return s.panelRun
		}, func(run, prev uint64) {
			if run > 0 && run != prev {
				if s.panelClosing {
					motion.Play([]ui.Keyframe{
						{Value: 1},
						{At: 220 * time.Millisecond, Value: 0, Ease: curveIn},
					})
				} else {
					motion.Play([]ui.Keyframe{
						{Value: 0},
						{At: 420 * time.Millisecond, Value: 1, Ease: curveSpring},
					})
				}
			}
		})
		shellCol := ui.Column().Key("pshell").Style(
			style.Width(style.Fill), style.Height(style.Fill), style.Padding(panelPad), style.Gap(12),
			style.Dynamic(func() style.Attr {
				_ = s.revSig().Get()
				if s.panelSource == "tray" {
					return style.Origin(0.88, 0.05)
				}
				return style.Origin(0.88, 0.95)
			}),
			ui.LivePose(func() style.Transform {
				k := motion.Get()
				dy := float32(28)
				if s.panelSource == "tray" {
					dy = -18
				}
				sc := 0.92 + 0.08*k
				if s.panelClosing {
					sc = 0.90 + 0.10*k
				}
				return style.Transform{Y: dy * (1 - k), Scale: sc}
			}),
			ui.LiveOpacity(func() float32 {
				k := motion.Get()
				if s.panelClosing {
					return k
				}
				return min(float32(1), max(float32(0), k*2.2))
			}),
		)
		shellCol.Children(func() {
			card := ui.Column().Key("proot").Style(
				style.Height(func() float32 {
					_ = s.revSig().Get()
					return float32(s.panelCardH())
				}),
				style.Radius(24),
				style.Dynamic(func() style.Attr {
					_ = s.themeSig().Get()
					return style.Of(
						style.Background(theme.SurfaceLowest),
						style.BorderWidth(1), style.BorderColor(theme.Line),
						style.Shadow(theme.Elev3),
					)
				}),
				style.Overflow(style.Clip),
			)
			buildCard(card)
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				_ = inSig.Get()
				if s.chipsShown() || (s.panelClosing && len(s.chat.chips) > 0) {
					s.chipsInline()
				}
			})
		})
	})
}

func (s *Shell) panelCardW() int {
	if s.panelCurW >= 340 {
		return s.panelCurW
	}
	return panelW
}

func (s *Shell) panelCardH() int {
	if s.panelCurH >= 380 {
		return s.panelCurH
	}
	return panelH
}

// panelResizeGrip lets the user drag the bottom-right corner of the Chat card
// to resize width & height smoothly, just like any other desktop App card.
func (s *Shell) panelResizeGrip() {
	var startCursor mygo.Point
	var startW, startH int
	var startX, startY int
	g := ui.Box().Key("presize").Style(
		style.Position(style.Absolute), style.Right(2), style.Bottom(2),
		style.Width(24), style.Height(24), style.Padding(0, 4, 4, 0),
		style.Cursor(style.CursorResizeNWSE),
		style.Opacity(0.65), style.Hover(style.Opacity(1)), style.Pressed(style.Opacity(1)),
	).Label(s.tr("调整 Agent Lite 大小", "Resize Agent Lite")).Role(ui.RoleButton)

	g.OnPointer(func(ev ui.PointerEvent) {
		if s.panel == nil {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			s.panelResizing = true
			b := s.panel.Bounds()
			startX, startY = b.X, b.Y
			startW, startH = s.panelCardW(), s.panelCardH()
			s.panelResizeW, s.panelResizeH = float64(startW), float64(startH)
			startCursor = mygo.Screen.CursorScreenPoint()
		case ui.PointerMove:
			if !s.panelResizing {
				return
			}
			p := mygo.Screen.CursorScreenPoint()
			nw := clamp(startW+(p.X-startCursor.X), 340, 720)
			nh := clamp(startH+(p.Y-startCursor.Y), 380, 820)
			s.panelResizeW, s.panelResizeH = float64(nw), float64(nh)
			if nw != s.panelCardW() || nh != s.panelCardH() {
				s.panelCurW, s.panelCurH = nw, nh
				s.panelResizeGen++
				gen := s.panelResizeGen
				next := rect{X: startX, Y: startY, Width: nw + 2*panelPad, Height: nh + panelChipsH + 2*panelPad}
				s.invalidate()
				go mygo.RunOnMain(func() {
					if s.panel == nil || s.panelResizeGen != gen || s.quitting {
						return
					}
					s.panel.SetBounds(next)
				})
			}
		case ui.PointerRelease, ui.PointerCancel:
			s.panelResizing = false
		}
	})
	g.Children(func() {
		ui.Icon(iconGrow).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin, 0, 0, style.AutoMargin))
	})
}

// modelShort is the model's name in the header ("V4 Flash").
func (s *Shell) modelShort() string {
	if strings.Contains(s.settings.get().Model, "pro") {
		return "V4 Pro"
	}
	return "V4 Flash"
}

// statusText is the header's state word.
func (s *Shell) statusText() (string, bool) {
	switch {
	case s.needsSetup():
		return s.tr("需要配置", "Setup needed"), true
	case s.chat.status == agent.Offline:
		return s.tr("已离线", "Offline"), true
	case s.chat.status == agent.Starting:
		return s.tr("启动中", "Starting"), false
	case s.pendingConfirm():
		return s.tr("等待确认", "Waiting for you"), false
	case s.chat.running && s.chat.tool == "" && s.lastAgentMsg() != nil:
		return s.tr("回复中", "Replying"), false
	case s.chat.running:
		return s.tr("思考中", "Thinking"), false
	}
	return s.tr("准备就绪", "Ready"), false
}

func (s *Shell) sessionUsage() agent.SessionUsage {
	if sp, ok := s.backend.(agent.StatsProvider); ok {
		return sp.SessionStats()
	}
	return agent.SessionUsage{}
}

func fmtShortTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func (s *Shell) header() {
	c := ui.Current()
	busy := s.chat.running || s.chat.status == agent.Busy
	hdr := ui.Column().Key("header").Style(
		style.Background(theme.Surface), style.NoShrink(true),
	).DragWindow()
	s.enter(hdr, "p:open:hdr", poseFadeUp, style.Transform{}, soft)
	hdr.Children(func() {
		ui.Row().Style(style.Padding(11, 10, 10, 12), style.Gap(4), style.Align(style.Center)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
				wsOn := s.frags.byID("builtin:workspace") != nil
				iconBtn("ws-drawer", s.tr("工作区与旁聊 (⌘B)", "Workspace & Side Chats (⌘B)"), iconSidebar, iconStyle{
					size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 14,
					on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: wsOn,
				}).OnClick(s.toggleWorkspaceCard)
				theme.Mark(6, busy, c.Now())
				ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
					ui.Text(s.settings.get().EffectiveAgentName()).Style(style.Font(theme.Display), style.FontSize(14), style.FontWeight(600), style.LetterSpacing(-0.2), style.LineHeight(1.05), style.SingleLine(true))
					st, warn := s.statusText()
					u := s.sessionUsage()
					devMode := s.settings.get().DeveloperMode
					ui.Row().Style(style.Margin(3, 0, 0, 0), style.Gap(4), style.Align(style.Center)).Children(func() {
						stCol := theme.Ink2
						if warn {
							stCol = theme.TomatoD
						}
						ui.Text(st).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(stCol), style.LineHeight(1), style.NoWrap(true))
						if !(devMode && u.Input+u.CacheRead > 0) {
							ui.Text("· "+s.modelShort()).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.LineHeight(1), style.SingleLine(true))
						}
						if devMode {
							if pct, ok := u.LastCacheHitRate(); ok {
								bg, fg := theme.SurfaceContainer, theme.Ink2
								if u.ContextTokens >= sweetSpotCompactTokens*85/100 {
									bg, fg = theme.WaitBg, theme.WaitFg
								} else if pct >= 50 {
									bg, fg = theme.OkBg, theme.OkFg
								}
								lbl := fmt.Sprintf("Cache %d%%", pct)
								if u.ContextTokens > 0 {
									lbl = fmt.Sprintf("%d%% · %s/96k", pct, fmtShortTokens(u.ContextTokens))
								}
								cumPct, _ := u.CacheHitRate()
								coldTag := ""
								if u.LastColdStart {
									coldTag = s.tr(" (冷启动/TTL重热)", " (cold start / TTL re-warm)")
								}
								tip := fmt.Sprintf(
									s.tr("本轮缓存命中: %d%%%s · 会话累计: %d%% (%s cached / %s input · %s out · 上下文 %s / 96k)",
										"Last turn cache hit: %d%%%s · Session avg: %d%% (%s cached / %s input · %s out · active ctx %s / 96k)"),
									pct, coldTag, cumPct, fmtShortTokens(u.CacheRead), fmtShortTokens(u.Input+u.CacheRead), fmtShortTokens(u.Output), fmtShortTokens(u.ContextTokens),
								)
								ui.Box().Key("cache-hit").Style(style.Padding(1, 5), style.Radius(999), style.Background(bg), style.NoShrink(true), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(lbl).Tooltip(tip).Children(func() {
									ui.Text(lbl).Style(style.FontSize(9.5), style.FontWeight(500), style.FontFeatures("tnum"), style.TextColor(fg), style.SingleLine(true))
								}).OnClick(func() {
									s.openTrace(0)
								})
							}
						}
					})
				})
			})
			ui.Row().Style(style.Gap(0), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				if s.upd.status == updReady {
					ui.Box().Key("upd-relaunch").Style(style.Padding(4, 10), style.MinHeight(24), style.Radius(999), style.Background(theme.Blue), style.Cursor(style.CursorPointer), style.NoShrink(true)).Role(ui.RoleButton).
						Label(s.tr("重启以完成更新", "Restart to Update")).Tooltip(s.tr("重启并切换到新版本 v"+s.upd.version, "Restart Agent Lite to launch v"+s.upd.version)).Children(func() {
						ui.Text(s.tr("重启更新 →", "Restart →")).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(theme.PureWhite), style.Margin(style.AutoMargin), style.SingleLine(true))
					}).OnClick(func() {
						s.relaunchForUpdate()
					})
				}
				if s.settings.get().DeveloperMode {
					traceOn := s.frags.byID("builtin:trace") != nil
					iconBtn("trace", s.tr("查看执行轨迹", "Show agent trace"), iconPulse, iconStyle{size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 13.5, on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: traceOn}).OnClick(func() {
						if f := s.frags.byID("builtin:trace"); f != nil {
							s.closeFragment(f, "user")
						} else {
							s.openTrace(0)
						}
					})
				}
				ibxPending := 0
				if s.data != nil && s.data.Inbox != nil {
					ibxPending = s.data.Inbox.PendingCount()
				}
				ibxOn := s.frags.byID("builtin:inbox") != nil
				ui.Box().Key("hdr-ibx-wrap").Style(style.Position(style.Relative), style.NoShrink(true)).Children(func() {
					iconBtn("inbox-hdr", s.tr("待处理收件箱", "Inbox"), iconInbox, iconStyle{
						size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 13.5,
						on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: ibxOn,
					}).OnClick(func() {
						if f := s.frags.byID("builtin:inbox"); f != nil {
							s.closeFragment(f, "user")
						} else {
							s.openFragment("builtin:inbox", nil, "user")
						}
					})
					if ibxPending > 0 {
						ui.Box().Key("ibx-dot").Style(
							style.Position(style.Absolute), style.Top(2), style.Right(2),
							style.Width(6), style.Height(6), style.Radius(3),
							style.Background(theme.TomatoD),
						).PassThrough(true)
					}
				})
				expOn := s.exploreOpen()
				iconBtn("catalog", s.tr("探索应用、历史聊天与本机文件 (⌘K)", "Explore apps, history & local files (⌘K)"), iconSearch, iconStyle{
					size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 13.5,
					on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: expOn,
				}).OnClick(s.toggleExplore)
				iconBtn("new", s.tr("新建旁聊 (⌘N)", "New side chat (⌘N)"), iconPlus, iconStyle{size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, turn: 90, iconPx: 13.5}).OnClick(s.newChat)
				iconBtn("toconsole", s.tr("展开至桌面控制台", "Expand to Console"), iconExpand, iconStyle{size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 12.5}).OnClick(func() {
					s.ShowConsole("panel")
				})
				iconBtn("tolite", s.tr("切回轻量模式", "Switch to Lite mode"), iconShrink, iconStyle{size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 12.5}).OnClick(func() {
					s.showLite("panel")
				})
				iconBtn("settings", s.tr("偏好设置", "Settings"), iconGear, iconStyle{size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, turn: 120, iconPx: 13.5}).OnClick(func() {
					s.openAppManual("settings", "user")
				})
				iconBtn("close", s.tr("收起面板", "Close chat"), iconClose, iconStyle{size: 24, fg: theme.Ink3, hover: theme.SurfaceHigh, turn: 90, iconPx: 12}).OnClick(s.hidePanel)
			})
		})
		ui.Box().Key("hdr-line").Style(style.Height(1), style.Background(theme.Line), style.NoShrink(true))
	})
}

// sideChatBanner renders a sleek slim bar ONLY when the user is currently in a
// Side Chat, giving instant clarity + 1-click return to Main Workspace.
// In Main Chat it renders nothing so the default panel stays completely clean.
func (s *Shell) sideChatBanner() {
	if s.isMainSession() {
		return
	}
	rec := s.activeSession()
	if rec == nil {
		return
	}
	slate := theme.Seed(theme.SeedSlate)
	ui.Row().Key("side-banner").Style(style.Margin(6, 14, 4, 14), style.Padding(6, 10), style.Radius(12), style.Gap(8), style.Background(theme.SurfaceLow), style.Align(style.Center)).Children(func() {
		ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(slate.Primary), style.NoShrink(true))
		prefix := s.tr("旁聊 · ", "Side · ")
		if rec.Kind == "workbench" {
			prefix = s.tr("工作台 · ", "Workbench · ")
		}
		label := prefix + rec.Title
		tip := ""
		if rec.Project != "" {
			tip = s.tr("已关联事项：", "Linked event: ") + rec.Project
		}
		txt := ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
		if tip != "" {
			txt.Tooltip(tip)
		}
		ui.Box().Key("side-back-main").Style(
			style.Padding(3, 9), style.Radius(999), style.Background(theme.SecContainer),
			style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("回到主工作区", "Back to Main")).Children(func() {
			ui.Text(s.tr("← 主工作区", "← Main")).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.SingleLine(true))
		}).OnClick(func() {
			s.switchSession(mainSessionID)
		})
	})
}

// offlineBanner is a tonal error banner when Pi stopped.
func (s *Shell) offlineBanner() {
	b := ui.Row().Key("banner").Style(style.Margin(6, 14, 4, 14), style.Background(theme.ErrBg), style.Radius(14), style.Padding(10, 12), style.Gap(10), style.Align(style.Center))
	s.enter(b, "p:banner", poseDealIn, style.Transform{}, springy)
	b.Children(func() {
		ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
			ui.Text("Agent offline").Style(style.FontWeight(600), style.TextColor(theme.ErrFg))
			ui.Text("The agent process stopped. Your todos and notes still work.").Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
		})
		btnEl("Restart", btnPrimary, true).Key("offline-restart").OnClick(func() {
			go s.backend.Restart()
		})
	})
}

type chatListItem struct {
	id   int // >0 for message id; -1 for inline next steps
	msg  *message
	rev  uint64 // non-zero only for id==-1 so inline next steps refresh when sugs change
	skin string // active theme skin so bubbles and markdown refresh on theme switch
}

// messageVisible reports whether a chat message should appear in the visible
// conversation stream. Agent text replies stay buffered until complete (m.done)
// so both Chat and Lite pop in finished bubbles smoothly in one shot instead of
// jittering token-by-token.
func (s *Shell) messageVisible(m *message) bool {
	if m == nil || m.role == roleStep {
		return false
	}
	if m.role == roleAgent {
		if !m.done || m.provisional || strings.TrimSpace(m.text) == "" {
			return false
		}
	}
	return true
}

func (s *Shell) hasVisibleChatMsgs() bool {
	for _, m := range s.chat.msgs {
		if s.messageVisible(m) {
			return true
		}
	}
	return false
}

func (s *Shell) messagesMount(inSig *ui.Signal[string]) {
	hasMsgs := ui.NewMemo(func() bool {
		_ = s.revSig().Get()
		return s.hasVisibleChatMsgs()
	})
	ui.Dynamic(func() {
		if !hasMsgs.Get() {
			ui.ScrollView().Key("messages").Style(style.Grow(1), style.Height(style.Fill), style.Padding(8, 18, 16, 18)).Children(func() {
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					_ = s.themeSig().Get()
					_ = inSig.Get()
					list, _, typing, _, open := s.panelSugState()
					s.emptyMessagesView(open && !typing, list)
				})
			})
			return
		}
		itemsFn := func() []chatListItem {
			rev := s.revSig().Get()
			_ = s.themeSig().Get()
			_ = inSig.Get()
			skin := theme.Skin()
			list, _, typing, _, open := s.panelSugState()
			msgs := s.chat.msgs
			out := make([]chatListItem, 0, len(msgs)+1)
			for _, m := range msgs {
				if !s.messageVisible(m) {
					continue
				}
				out = append(out, chatListItem{id: m.id, msg: m, skin: skin})
			}
			if open && !typing && len(list) > 0 {
				out = append(out, chatListItem{id: -1, rev: rev, skin: skin})
			}
			return out
		}
		ui.List(itemsFn, func(it chatListItem) int { return it.id }, func(it chatListItem, _ ui.ListRow) {
			if it.id == -1 {
				list, _, _, _, _ := s.panelSugState()
				s.nextStepBubbles(list, false)
				return
			}
			m := it.msg
			wSt := style.Of()
			from, a := poseDealIn, curve(curveSpring, 600)
			switch {
			case m.role == roleUser:
				from, a = poseSendUp, curve(curveSpring, 500) // flies up from the composer
				wSt = style.Origin(1, 1)
			case m.role == roleAgent:
				from, a = style.Transform{Y: 16, Scale: 0.94}, curve(curveSpring, 480)
				wSt = style.Origin(0, 1)
			case m.role == roleNotice:
				from = posePopIn
			}
			w := ui.Column().Key(m.id).Style(wSt)
			s.enter(w, "p:msg:"+fmt.Sprint(m.id), from, style.Transform{}, a)
			w.Children(func() {
				if m.role == roleAgent {
					isProv := ui.NewMemo(func() bool {
						_ = s.revSig().Get()
						return m.provisional
					})
					ui.Dynamic(func() {
						if isProv.Get() {
							ui.Box().Key("awhisper").Style(style.AlignSelf(style.Start), style.MaxWidth(344), style.Padding(2, 6), style.Opacity(0.68)).Children(func() {
								ui.Text(func() string {
									_ = s.revSig().Get()
									return oneLine(m.text, 120)
								}).Style(style.FontSize(12), style.TextColor(theme.Ink3))
							})
							return
						}
						ui.Box().Key("abub").Style(
							style.AlignSelf(style.Start), style.MaxWidth(344), style.Padding(10, 14),
							style.Radius(18, 18, 18, 6),
							style.Dynamic(func() style.Attr {
								_ = s.themeSig().Get()
								return style.Background(theme.SurfaceLow)
							}),
						).Children(func() {
							s.agentText(m, 13.5)
						})
					})
				} else {
					ui.Dynamic(func() {
						_ = s.revSig().Get()
						s.message(m)
					})
				}
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					for idx, xm := range s.chat.msgs {
						if xm == m {
							if t := s.traceEndingAt(idx); t != nil {
								s.traceLink(t)
							}
							break
						}
					}
				})
			})
		}).FollowEnd().Style(style.Grow(1), style.Height(style.Fill), style.Padding(8, 18, 16, 18), style.Gap(14)).Key("messages")
	})
}

func (s *Shell) emptyMessagesView(showNextSteps bool, sugs []suggestion) {
	c := ui.Current()
	rec := s.activeSession()
	if !s.isMainSession() && rec != nil && rec.Project != "" {
		// Event-bound Side Chat empty state: show the linked Event title +
		// L1 OVERVIEW.md preview instead of a generic time-of-day greeting.
		evTitle := rec.Title
		evPreview := ""
		if s.mem != nil {
			if raw, _, err := s.mem.Read("event", rec.Project); err == nil && strings.TrimSpace(raw) != "" {
				var bodyLines []string
				for _, ln := range strings.Split(raw, "\n") {
					t := strings.TrimSpace(ln)
					if t == "" || strings.HasPrefix(t, "<!--") {
						continue
					}
					if strings.HasPrefix(t, "# ") {
						if h := strings.TrimSpace(strings.TrimPrefix(t, "# ")); h != "" {
							evTitle = h
						}
						continue
					}
					if strings.HasPrefix(t, "## ") {
						continue
					}
					bodyLines = append(bodyLines, strings.TrimLeft(t, "-* "))
					if len(bodyLines) >= 3 {
						break
					}
				}
				evPreview = strings.Join(bodyLines, "\n")
			}
		}
		seed := theme.Seed(theme.SeedSlate)
		ui.Column().Style(style.Margin(style.AutoMargin), style.Padding(16, 14, 12, 14), style.Gap(12), style.Align(style.Center)).Children(func() {
			kit.CloverIcon("ev-ico", seed, iconSpark, 36)
			ui.Box().Key("ev-badge").Style(style.Padding(3, 10), style.Radius(999), style.Background(theme.SecContainer)).Children(func() {
				ui.Text(s.tr("事件旁聊 · 已关联长期记忆", "Event Side Chat · Memory Linked")).
					Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.NoWrap(true))
			})
			ui.Text(evTitle).Key("ev-title").Style(style.Font(theme.Display), style.FontSize(22), style.FontWeight(600), style.LetterSpacing(-0.5), style.LineHeight(1.25), style.TextAlign(style.Center), style.MaxWidth(320))
			if evPreview != "" {
				ui.Column().Key("ev-ov").Style(style.Width(style.Percent(100)), style.MaxWidth(320), style.Padding(10, 12), style.Gap(4), style.Radius(14), style.Background(theme.SurfaceLow)).Children(func() {
					ui.Text(s.tr("当前事件概览", "Current Event Overview")).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.Ink3))
					ui.Text(apps.Shorten(evPreview, 180)).Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink2))
				})
			}
			ui.Text(s.tr("这里的讨论不会打扰主线，关闭或切回时会自动沉淀到该事件记忆。", "Discussion stays focused here and automatically distills back into this event's memory.")).Key("ev-sub").
				Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.TextAlign(style.Center), style.MaxWidth(310))
		})
		return
	}
	ui.Column().Style(style.Margin(style.AutoMargin), style.Padding(16, 14, 12, 14), style.Gap(14), style.Align(style.Center)).Children(func() {
		mk := ui.Box().Key("emark").Children(func() { theme.Mark(18, false, c.Now()) })
		s.enter(mk, "p:open:emark", posePopIn, style.Transform{}, curve(curveSpring, 700))
		h := ui.Text(s.greeting(s.data.Now())).Key("etitle").Style(style.Font(theme.Display), style.FontSize(34), style.FontWeight(600), style.LetterSpacing(-1.2), style.LineHeight(1), style.TextAlign(style.Center))
		s.enter(h, "p:open:etitle", poseDealIn, style.Transform{}, delayed(curve(curveSpring, 700), 150*time.Millisecond))
		sub := ui.Text(s.tr("点选下方推荐，或直接告诉我你想做什么。", "Pick a piece below, or type what you need.")).Key("esub").Style(style.TextColor(theme.Ink3), style.TextAlign(style.Center))
		s.enter(sub, "p:open:esub", poseFadeUp, style.Transform{}, delayed(curve(curveOut, 600), 300*time.Millisecond))
		if showNextSteps && len(sugs) > 0 {
			s.nextStepBubbles(sugs, true)
		}
	})
}

// greeting is the empty panel's big word.
func (s *Shell) greeting(now time.Time) string {
	switch h := now.Hour(); {
	case h >= 5 && h < 12:
		return s.tr("早安。", "Morning.")
	case h >= 12 && h < 18:
		return s.tr("午安。", "Afternoon.")
	}
	return s.tr("晚上好。", "Evening.")
}

// traceEndingAt is the turn whose last message is msgs[i], once it shows
// something to link from.
func (s *Shell) traceEndingAt(i int) *traceTurn {
	m := s.chat.msgs[i]
	if m.turn == 0 || m.role == roleUser {
		return nil
	}
	if i+1 < len(s.chat.msgs) && s.chat.msgs[i+1].turn == m.turn {
		return nil
	}
	if m.role == roleAgent && !m.done {
		return nil // still streaming
	}
	return s.turnByID(m.turn)
}

// traceLink is a quiet 4-dot icon micro-button under a turn (no "12 steps · 7s"
// technical text in the chat stream); clicking opens the full Trace inspector.
func (s *Shell) traceLink(t *traceTurn) {
	c := ui.Current()
	if !s.settings.get().DeveloperMode {
		return
	}
	ui.Box().Key("tl").Style(
		style.Width(24), style.Height(24),
		style.AlignSelf(style.Start), style.Margin(4, 0, 0, 2), style.Radius(12),
		style.Cursor(style.CursorPointer), style.Opacity(0.55),
		style.Hover(style.Background(theme.Paper2), style.Opacity(1)),
	).Label("Open trace for this turn").Tooltip("View trace").Role(ui.RoleButton).Children(func() {
		ui.Box().Style(style.Margin(style.AutoMargin)).Children(func() {
			theme.Mark(5, false, c.Now())
		})
	}).OnClick(func() {
		s.openTrace(t.id)
	})
}

func (s *Shell) message(m *message) {
	c := ui.Current()
	switch m.role {
	case roleUser:
		slate := theme.Seed(theme.SeedSlate)
		ui.Column().Style(style.Align(style.End), style.Gap(5)).Children(func() {
			ui.Text(apps.Shorten(m.text, 600)).Selectable().Style(style.Padding(9, 14), style.Background(slate.Container), style.TextColor(slate.OnContainer), style.FontSize(13.5), style.LineHeight(1.6), style.MaxWidth(290), style.Radius(18, 18, 6, 18))
			if len(m.ctx) > 0 && s.settings.get().DeveloperMode {
				ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
					ui.Row().Style(style.Gap(2)).Children(func() {
						for i, app := range m.ctx {
							ui.Box().Key(i).Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(theme.ToneFor(app).Fill))
						}
					})
					word := "events"
					if len(m.ctx) == 1 {
						word = "event"
					}
					ui.Textf("Sent with %d app %s", len(m.ctx), word).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
			}
		})
	case roleAgent:
		if m.provisional {
			// Soft borderless whisper while tools run; pruned into Trace once
			// the final post-tool reply streams in (or promoted if it was final).
			ui.Box().Key("awhisper").Style(style.AlignSelf(style.Start), style.MaxWidth(344), style.Padding(2, 6), style.Opacity(0.68)).Children(func() {
				ui.Text(oneLine(m.text, 120)).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			})
			return
		}
		// Personal Agent speech bubble (tonal SurfaceLow, zero border/shadow).
		ui.Box().Key("abub").Style(style.AlignSelf(style.Start), style.MaxWidth(344), style.Padding(10, 14), style.Background(theme.SurfaceLow), style.Radius(18, 18, 18, 6)).Children(func() {
			s.agentText(m, 13.5)
		})
	case roleStep:
		// Tool execution steps stay hidden from the main conversation stream;
		// users can inspect full execution via the Trace icon whenever desired.
	case roleNotice:
		col := theme.Ink2
		if m.isErr {
			col = theme.TomatoD
		}
		ui.Row().Style(style.AlignSelf(style.Center), style.Gap(8), style.Align(style.Center), style.Padding(5, 12, 5, 9), style.Radius(999), style.Background(theme.SurfaceContainer)).Children(func() {
			theme.Mark(5, false, c.Now())
			ui.Text(m.text).Style(style.FontSize(11.5), style.TextColor(col), style.Shrink(1))
			if m.action != nil {
				btnEl(m.actionL, btnPrimary, true).Key("notice-act").OnClick(m.action)
			}
		})
	case roleCard:
		switch {
		case m.setup != "":
			s.setupCard(m)
		case m.confirm != nil:
			s.confirmView(m.confirm)
		case m.card != nil:
			s.cardView(m.card)
		}
	}
}

// stepGroupView renders an inline Codex-style tool step line inside the chat
// stream (e.g. "Searched todos · Checked reminders"), between intermediate
// agent narrations and final output. Clicking opens the detailed Trace card.
func (s *Shell) stepGroupView(m *message) {
	summary, phase, live := stepGroupSummary(m.steps)
	if summary == "" {
		return
	}
	seed, ico, _ := litePhaseMeta(phase)
	fg := theme.Ink3
	icoColor := theme.Ink3
	rowSt := style.Of(
		style.AlignSelf(style.Start), style.Gap(7), style.Padding(3, 8, 3, 6),
		style.Radius(10), style.Align(style.Center), style.Cursor(style.CursorPointer),
	)
	if live {
		fg = theme.Ink2
		icoColor = seed.Primary
		rowSt = style.Of(rowSt, style.Background(seed.Container.Alpha(0.55)))
	} else {
		rowSt = style.Of(rowSt, style.Hover(style.Background(theme.Paper2)))
	}
	ui.Row().Key("step").Group().Style(rowSt).Label(summary).Role(ui.RoleButton).Children(func() {
		ui.Icon(ico).Style(style.FontSize(12), style.TextColor(icoColor))
		txtSt := style.Of(style.FontSize(12), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
		if !live {
			txtSt = style.Of(txtSt, style.GroupHover(style.TextColor(theme.Ink2)))
		}
		ui.Text(summary).Style(txtSt)
		if live && s.panel != nil {
			ui.Box().Key("sw").Style(style.Width(32)).Children(func() {
				kit.WavyProgress("w", seed, 1, true, s.liteNow())
			})
		}
	}).OnClick(func() {
		if m.turn > 0 {
			s.openTrace(m.turn)
		}
	})
}

// markdownOpts returns markdown rendering options aligned with Quiet M3E Bright
// typography (capped at 600 weight, clean tonal inline code chips).
func (s *Shell) markdownOpts() *markdown.Options {
	s.ps.md.Theme = &markdown.Theme{
		Link:           theme.Blue,
		LinkWeight:     500,
		StrongWeight:   600,
		CodeBackground: theme.SurfaceContainer,
	}
	return &s.ps.md
}

// agentText renders a completed agent reply as Markdown in one clean shot.
func (s *Shell) agentText(m *message, size float32) {
	md := s.imMarkdownOpts()
	ui.Column().Style(style.FontSize(size), style.LineHeight(1.68)).Children(func() {
		markdown.View(m.text, md)
	})
}

// poppedCardStub renders a compact Artifact Reference pill inside Chat when an
// Interactive UI card lives outside on the desktop, keeping Chat spacious while
// showing exactly where the artifact was generated and letting 1 click focus/reopen it.
func (s *Shell) poppedCardStub(cd *card.Card) {
	seed := theme.Seed(cd.Tone)
	openNow := s.isCardPinned(cd)
	sub := "已展开到桌面 · " + cardArtifactSummary(cd)
	btnLbl := "查看"
	if !openNow {
		sub = "桌面卡片已关闭 · " + cardArtifactSummary(cd)
		btnLbl = "重新打开"
	}
	ui.Row().Key("popstub").Style(
		style.Padding(10, 12), style.Gap(10), style.Radius(16),
		style.Background(theme.SurfaceLow),
		style.Hover(style.Background(theme.SurfaceHigh)),
		style.Align(style.Center), style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(cd.Title + " — " + btnLbl).Children(func() {
		kit.CloverIcon("ico", seed, iconWindow, 28)
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(cd.Title).Style(style.Font(theme.Display), style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
			ui.Text(sub).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
		})
		ui.Box().Key("act").Style(style.Padding(4, 10), style.Radius(999), style.Background(theme.SecContainer)).Children(func() {
			ui.Text(btnLbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.NoWrap(true))
		})
	}).OnClick(func() {
		s.pinCard(cd)
	})
}

// cardView is a card from the agent (show_card), as the prototype's:
// a result with an eyebrow and Copy, an action with a check and Undo, or
// a plain card with its blocks.
func (s *Shell) cardView(cd *card.Card) {
	// If this Interactive UI artifact was popped out onto the desktop (either
	// automatically because it exceeded half the Chat height, or manually pinned),
	// keep Chat clean with a sleek clickable Artifact Reference Stub.
	if cd.PoppedOut || s.isCardPinned(cd) {
		s.poppedCardStub(cd)
		return
	}
	var copyAct *card.Action
	for i := range cd.Actions {
		if cd.Actions[i].Kind == "copy" {
			copyAct = &cd.Actions[i]
		}
	}
	box := cardBox()
	dispTitle := s.localizeActionTitle(cd.Title)
	switch {
	case cd.Undo != nil && len(cd.Blocks) == 0:
		// An action done: ✓ Added "x" · Undo.
		box.Children(func() {
			ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
				ok := ui.Box().Key("ok").Style(style.Width(24), style.Height(24), style.Radius(12), style.Background(theme.OkBg))
				s.enter(ok, fmt.Sprintf("p:ok:%p", cd), posePopIn, style.Transform{}, delayed(curve(curveSpring, 500), 150*time.Millisecond))
				ok.Children(func() {
					ui.Icon(iconCheck).Style(style.FontSize(13), style.TextColor(theme.OkFg), style.Margin(style.AutoMargin))
				})
				ui.Text(dispTitle).Style(style.Grow(1))
				if cd.Faded {
					fine(s.tr("已撤销", "Undone"))
				} else {
					btnEl(s.tr("撤销", "Undo"), btnGhost, true).Key("card-undo").OnClick(func() {
						s.undoCard(cd)
					})
				}
			})
		})
		return
	}
	box.Children(func() {
		pinned := s.isCardPinned(cd)
		pinBtn := func() {
			if !cd.CanPin() {
				return
			}
			lbl := s.tr("钉到桌面", "Pin")
			if pinned {
				lbl = s.tr("已钉住", "Pinned")
			}
			mini("pin", lbl).OnClick(func() {
				s.pinCard(cd)
			})
		}
		if copyAct != nil {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				eyebrow(dispTitle, theme.Mint)
				ui.Spacer()
				pinBtn()
				label := s.tr("复制", "Copy")
				if s.copiedCard == cd {
					label = s.tr("已复制", "Copied")
				}
				btnEl(label, btnPrimary, true).Key("card-copy").OnClick(func() {
					s.cardAction(cd, *copyAct)
					s.copiedCard = cd
					s.invalidate()
				})
			})
		} else {
			title := dispTitle
			if cd.Faded {
				title += s.tr(" · 已撤销", " · undone")
			}
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				cardTitle(title).Style(style.Grow(1), style.MinWidth(0))
				pinBtn()
			})
		}
		s.cardBlocksView(cd, true)
		var rest []card.Action
		for _, a := range cd.Actions {
			if a.Kind != "copy" {
				rest = append(rest, a)
			}
		}
		showFooterPin := cd.CanPin() && hasTallCardBlocks(cd)
		hasUndo := cd.Undo != nil && !cd.Faded
		if len(rest) > 0 || hasUndo || showFooterPin {
			ui.Row().Key("acts").Style(style.Wrap(true), style.Gap(6), style.Align(style.Center)).Children(func() {
				for i, a := range rest {
					a := a
					actLabel := s.localizeActionLabel(a.Label)
					ui.Row().Key(i).Group().Style(
						style.Padding(6, 12), style.Radius(999), style.Gap(5), style.Align(style.Center),
						style.Background(theme.SecContainer),
						style.Hover(style.Background(theme.SurfaceHigh)),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(actLabel).Children(func() {
						if a.Kind == "open" {
							ui.Icon(iconWindow).Style(style.FontSize(11), style.TextColor(theme.OnSecContainer))
						} else if a.Kind == "ask" || a.Kind == "fill" {
							ui.Icon(iconSpark).Style(style.FontSize(11), style.TextColor(theme.OnSecContainer))
						}
						ui.Text(actLabel).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.SingleLine(true))
					}).OnClick(func() {
						s.cardAction(cd, a)
					})
				}
				if showFooterPin {
					lbl := s.tr("钉到桌面", "Pin to desktop")
					if pinned {
						lbl = s.tr("已钉住", "Pinned")
					}
					mini("pin-footer", lbl).OnClick(func() {
						s.pinCard(cd)
					})
				}
				if hasUndo {
					ui.Spacer()
					btnEl(s.tr("撤销", "Undo"), btnGhost, true).Key("card-undo-foot").OnClick(func() {
						s.undoCard(cd)
					})
				}
			})
		}
	})
}

func hasTallCardBlocks(cd *card.Card) bool {
	if len(cd.Blocks) > 1 {
		return true
	}
	for _, b := range cd.Blocks {
		switch b.Type {
		case "chart", "compare", "timeline", "tabs", "checklist", "simulator":
			return true
		}
	}
	return false
}

// confirmView is the prototype's confirm card: what will change, Cancel
// and the red verb, and the promise that nothing changes until then.
func (s *Shell) confirmView(cc *confirmCard) {
	cardBox().Children(func() {
		cardTitle(s.localizeConfirmTitle(cc.req.Title))
		ui.Column().Style(style.Gap(5)).Children(func() {
			for i, it := range cc.req.Items {
				if i == 8 {
					fine(fmt.Sprintf(s.tr("还有 %d 项", "and %d more"), len(cc.req.Items)-8))
					break
				}
				row := ui.Row().Key(i).Style(style.Gap(8), style.Align(style.Center))
				s.enter(row, fmt.Sprintf("p:cl:%p:%d", cc, i), poseDealIn, style.Transform{}, stagger(curve(curveSpring, 500), 0, 70*time.Millisecond, i))
				row.Children(func() {
					ui.Box().Style(style.Width(8), style.Height(8), style.Radius(2), style.Background(theme.Tomato), style.Rotate(45))
					ui.Text(it).Style(style.TextColor(theme.Ink2), style.Shrink(1))
				})
			}
		})
		switch cc.state {
		case confirmPending:
			ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
				ghostButton(s.tr("取消", "Cancel")).Key("cf-no").OnClick(func() {
					s.answerConfirm(cc, false)
				})
				dangerButton(s.localizeConfirmVerb(cc.req.Verb)).Key("cf-yes").OnClick(func() {
					s.answerConfirm(cc, true)
				})
			})
			fine(s.tr("确认前不会做任何改动，2 分钟后自动取消。", "Nothing changes until you confirm. Cancels itself after 2 minutes."))
		case confirmYes:
			s.resolved(fmt.Sprintf("%p", cc), s.tr("已确认", "Confirmed"))
		case confirmNo:
			s.resolved(fmt.Sprintf("%p", cc), s.tr("已取消 · 未做任何改动", "Cancelled · nothing changed"))
		case confirmExpired:
			s.resolved(fmt.Sprintf("%p", cc), s.tr("超时未确认 · 未做任何改动", "No answer · nothing changed"))
		}
	})
}

func (s *Shell) resolved(id, text string) {
	t := ui.Text(text).Key("resolved").Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
	s.enter(t, "p:res:"+id+text, posePopIn, style.Transform{}, curve(curveSpring, 450))
}

// statusLine is what the agent does now, over the composer.
func (s *Shell) statusLine() {
	c := ui.Current()
	line := s.statusLineText()
	if line == "" {
		return
	}
	slate := theme.Seed(theme.SeedSlate)
	ui.Column().Key("statusline").Style(style.Padding(0, 18, 8, 18), style.Gap(4)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			theme.Mark(4.5, true, c.Now())
			t := ui.Text(line).Key(line).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(slate.Primary))
			s.enter(t, "p:st:"+line, poseFadeUp, style.Transform{}, curve(curveOut, 350))
		})
		kit.WavyProgress("think-wave", slate, 1.0, !s.pendingConfirm(), c.Now())
	})
}

func (s *Shell) statusLineText() string {
	switch {
	case !s.chat.running:
		return ""
	case s.pendingConfirm():
		return s.tr("等待你的确认…", "Waiting for your confirmation…")
	case s.chat.tool != "":
		return s.chat.tool
	case s.lastAgentMsg() != nil && !s.lastAgentMsg().done:
		return s.tr("组织回复中…", "Drafting reply…")
	default:
		return s.tr("思考中…", "Thinking…")
	}
}

func (s *Shell) composerMount(inSig *ui.Signal[string], focusSig *ui.Signal[bool]) {
	c := ui.Current()
	comp := ui.Column().Key("composer").Style(style.Margin(2, 12, 12, 12), style.Gap(6))
	s.enter(comp, "p:open:comp", poseFadeUp, style.Transform{}, delayed(soft, 240*time.Millisecond))
	comp.Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			if s.chat.attached != "" {
				ui.Row().Key("attached").Style(style.Gap(8), style.Padding(6, 6, 6, 10), style.Radius(10), style.Background(theme.Paper2), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(theme.Mint))
					ui.Text(apps.Shorten(strings.Join(strings.Fields(s.chat.attached), " "), 48)).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Grow(1))
					iconBtn("unattach", "Remove", iconClose, iconStyle{size: 26, fg: theme.Ink3, hover: theme.Paper3, iconPx: 12, turn: 90}).OnClick(func() {
						s.chat.attached = ""
						s.invalidate()
					})
				})
			}
		})
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			_ = inSig.Get()
			if s.chat.hasAnswer {
				a := s.chat.answer
				ui.Row().Key("answer").Style(style.Gap(8), style.Padding(6, 6, 6, 12), style.Radius(14), style.Background(theme.White), style.BorderWidth(1), style.BorderColor(theme.Line), style.Align(style.Center)).Children(func() {
					ui.Text("= "+a.Text).Style(style.Font(theme.Display), style.FontSize(15), style.FontWeight(600), style.Grow(1)).Selectable()
					fine("↵ copy")
					btnEl("Ask", btnGhost, true).Key("ans-ask").Tooltip("Send to the agent instead").OnClick(func() {
						s.submit(true)
					})
				})
			}
		})
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			if len(s.chat.pendingImages) > 0 {
				s.pendingImagesStrip("panel", false)
			}
		})
		row := ui.Row().Key("inputrow").Style(
			style.Gap(8), style.Align(style.End), style.Padding(5, 5, 5, 10), style.Radius(28),
			style.Dynamic(func() style.Attr {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				bd := theme.Outline
				if focusSig.Get() {
					bd = theme.Blue
				}
				return style.Of(
					style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(bd),
					style.Shadow(theme.Elev1),
				)
			}),
		)
		row.Children(func() {
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				if n := s.bus.Queued(); len(n) > 0 && s.settings.get().DeveloperMode {
					ui.Row().Key("qdots").Style(style.Gap(4), style.Padding(2, 7), style.Margin(0, 0, 7, 0), style.Radius(999), style.Background(theme.SurfaceContainer), style.Align(style.Center), style.NoShrink(true), style.Cursor(style.CursorPointer)).Tooltip(s.tr("已附带当前窗口状态（不含剪贴板）· 点击清除", "Window context queued (clipboard excluded) · click to clear")).Children(func() {
						ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(theme.ToneFor(eventApp(n[len(n)-1])).Fill))
						ui.Text(fmt.Sprint(len(n))).Style(style.FontSize(10), style.FontWeight(500), style.FontFeatures("tnum"), style.TextColor(theme.Ink2), style.SingleLine(true))
					}).OnClick(func() {
						_ = s.bus.Take(s.data.Now())
						s.invalidate()
					})
				}
			})
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				slashOn := strings.HasPrefix(strings.TrimSpace(inSig.Get()), "/")
				bg, fg := theme.SurfaceContainer, theme.Ink2
				if slashOn {
					bg, fg = theme.SecContainer, theme.OnSecContainer
				}
				ui.Box().Key("slash-btn").Style(
					style.Width(26), style.Height(26), style.Radius(13), style.Margin(0, 2, 5, 0),
					style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("玩法与快捷指令", "Playbooks & Slash Commands")).Tooltip(s.tr("打开玩法与快捷指令菜单 (/)", "Open playbooks & slash menu (/)")).Children(func() {
					ui.Text("/").Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.TextColor(fg), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					if strings.TrimSpace(s.chat.input) == "/" {
						s.setChatInput("")
						s.chat.sugClosed = true
					} else {
						s.setChatInput("/")
						s.chat.sugClosed = false
						s.chat.sel = -1
					}
					s.focusInput = true
					s.invalidate()
				})
			})
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				hasImgs := len(s.chat.pendingImages) > 0
				bg, fg := theme.SurfaceContainer, theme.Ink2
				if hasImgs {
					bg, fg = theme.SecContainer, theme.OnSecContainer
				}
				ui.Box().Key("panel-appshot").Style(
					style.Width(26), style.Height(26), style.Radius(13), style.Margin(0, 0, 5, 0),
					style.Background(bg), style.Hover(style.Background(func() style.Color {
						if hasImgs {
							return bg
						}
						return theme.SurfaceHigh
					}())),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("AppShot 抓取前台窗口截图", "Capture Foreground Window AppShot")).Tooltip(s.tr("AppShot 抓取前台窗口截图", "Capture foreground window screenshot (AppShot)")).Children(func() {
					ui.Icon(lucide.Camera()).Style(style.FontSize(13), style.TextColor(fg), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					s.triggerAppShot()
				})
			})
			ui.Box().Key("inwrap").Style(style.Grow(1), style.MinWidth(0)).Children(func() {
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					draft := inSig.Get()
					focused := focusSig.Get()
					composing := s.ps.inputArea != nil && s.ps.inputArea.Composing()
					if focused && !composing && !strings.Contains(draft, "\n") {
						_, ghost, _, _, _ := s.panelSugState()
						ghostOver(draft, ghost, 13, 6)
					}
				})
				ta := ui.TextArea(inSig).Lines(1, 4).Placeholder(func() string {
					_ = s.revSig().Get()
					draft := inSig.Get()
					focused := focusSig.Get()
					_, ghost, _, _, _ := s.panelSugState()
					switch {
					case s.needsSetup():
						return s.tr("请先配置 DeepSeek API 密钥", "Connect DeepSeek first")
					case s.chat.status == agent.Offline:
						return s.tr("助理离线", "Agent offline")
					case s.chat.attached != "":
						return s.tr("要我怎么处理这段内容？（润色、翻译、建待办…）", "What should I do with it? (rewrite, translate, make todos…)")
					case draft == "" && ghost != "" && focused:
						return "" // Layer 1 empty-box ghost prompt takes the placeholder slot cleanly
					default:
						return s.tr("有什么想交给我的？/ 玩法 · ⌘K 探索", "Ask anything · / playbooks · ⌘K explore")
					}
				}).OnTextKey(func(k ui.TextKey) bool {
					if k.Key == ui.KeyTab && k.Mods == 0 {
						s.chat.input = k.Text()
						_, ghost, _, _, _ := s.panelSugState()
						if ghost != "" && !s.chat.running && !s.needsSetup() {
							next := k.Text() + ghost
							s.setChatInput(next)
							k.SetText(next)
							s.chat.sel = -1
							s.clearSmartSuggestions(false)
							if strings.TrimSpace(next) == s.sug.nextGhost {
								s.sug.nextGhost = ""
							}
							s.invalidate()
							return true
						}
					}
					if k.Key == ui.KeyDown && k.Mods == 0 {
						list, _, _, _, open := s.panelSugState()
						if open && len(list) > 0 {
							s.chat.sel = min(s.chat.sel+1, len(list)-1)
							s.invalidate()
							return true
						}
					}
					if k.Key == ui.KeyUp && k.Mods == 0 {
						list, _, _, _, open := s.panelSugState()
						if open && len(list) > 0 {
							s.chat.sel = max(s.chat.sel-1, -1)
							s.invalidate()
							return true
						}
					}
					if k.Key == ui.KeyEnter && (k.Mods == 0 || k.Mods == ui.Cmd) {
						s.chat.input = k.Text()
						s.updateAnswer()
						if k.Mods == ui.Cmd && s.chat.running {
							s.submitSteer()
						} else {
							s.enterPressed()
						}
						k.SetText(s.chat.input)
						s.invalidate()
						return true
					}
					return false // Shift+Enter inserts a newline cleanly
				}).OnChange(func() {
					s.chat.input = inSig.Peek()
					s.updateAnswer()
					s.chat.sel, s.chat.sugClosed = -1, false
					s.onDraftChanged()
				})
				s.ps.inputArea = ta
				ta.Key("input").Ref(&s.ps.input).OnFocus(func(in bool) {
					s.trackFocusBool(in)
					focusSig.Set(in)
					if !in && s.panel != nil {
						c.After(220*time.Millisecond, func() { s.invalidate() })
					}
				}).Style(
					style.Dynamic(func() style.Attr {
						_ = s.themeSig().Get()
						return style.PlaceholderColor(theme.Ink3)
					}),
					style.Padding(8, 6), style.MinHeight(36), style.Background(style.Transparent), style.BorderWidth(0), style.BorderColor(style.Transparent), style.Width(style.Fill),
				).Label(s.tr("输入消息", "Message"))
				ui.Watch(func() uint64 { return s.revSig().Get() }, func(_, _ uint64) {
					if s.focusInput && !s.panelClosing {
						s.focusInput = false
						s.ps.input.Focus()
					}
				})
			})
			ui.Show(func() bool {
				_ = s.revSig().Get()
				draft := inSig.Get()
				focused := focusSig.Get()
				composing := s.ps.inputArea != nil && s.ps.inputArea.Composing()
				_, ghost, _, _, _ := s.panelSugState()
				return ghost != "" && focused && !composing && !strings.Contains(draft, "\n")
			}, func() {
				ui.Box().Key("tabwrap").Style(style.Margin(0, 0, 9, 0)).Children(func() { tabKey() })
			})
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				draft := inSig.Get()
				if s.chat.running {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						if strings.TrimSpace(draft) != "" {
							ui.Box().Key("panel-steer").Style(
								style.Height(28), style.Padding(0, 9), style.Radius(999),
								style.Background(theme.SecContainer), style.Hover(style.Background(theme.SurfaceHigh)),
								style.Cursor(style.CursorPointer), style.Align(style.Center),
							).Role(ui.RoleButton).Label(s.tr("插话纠偏", "Steer")).Tooltip(s.tr("⌘Enter · 插话纠偏", "⌘Enter · Steer running turn")).Children(func() {
								ui.Text(s.tr("插话纠偏", "Steer")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.Margin(style.AutoMargin, 0))
							}).OnClick(func() {
								s.submitSteer()
							})
						}
						sendButton(s.tr("停止", "Stop"), iconStop, false, 38).OnClick(s.stop)
					})
				} else {
					disabled := strings.TrimSpace(draft) == "" && s.chat.attached == "" && len(s.chat.pendingImages) == 0 && s.chat.sel < 0
					sendButton(s.tr("发送", "Send"), iconSend, disabled, 38).OnClick(func() {
						if !disabled {
							s.enterPressed()
						}
					})
				}
			})
		})
	})
}

// trackFocusBool remembers whether the input has focus, and when it lost it
// (a click on a suggestion blurs the input first).
func (s *Shell) trackFocusBool(f bool) {
	if !f && s.chat.focusIn {
		s.chat.blurAt = time.Now()
	}
	if f && !s.chat.focusIn {
		s.chat.sugClosed = false
	}
	s.chat.focusIn = f
}

// enterPressed sends the input, or the suggestion picked with the arrow
// keys.
func (s *Shell) enterPressed() {
	list, _ := s.suggestions()
	if !s.chat.sugClosed && !s.chat.running && s.chat.sel >= 0 && s.chat.sel < len(list) {
		s.pickSuggestion(list[s.chat.sel])
		return
	}
	s.submit(false)
}

// eventApp guesses which app a queued event came from, for its dot.
func eventApp(text string) string {
	for _, a := range []string{"todo", "note", "reminder", "timer", "snippet"} {
		if strings.Contains(text, a) {
			return a
		}
	}
	if strings.Contains(text, "clip") {
		return "clip"
	}
	return "agent"
}

// sendButton is the composer's round MD3 primary button: Slate Primary when
// ready, translucent disabled chip when empty, TomatoD stop square while running.
func sendButton(label string, icon *ui.SVG, disabled bool, size float32) ui.Element {
	isStop := label == "Stop" || label == "停止"
	slate := theme.Seed(theme.SeedSlate)
	bg, fg := slate.Primary, slate.OnPrimary
	st := style.Of(
		style.Width(size), style.Height(size), style.Radius(size/2),
		style.Origin(0.5, 0.5),
		ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: curve(curveSpring, 500)}),
	)
	switch {
	case isStop:
		bg, fg = theme.TomatoD, theme.PureWhite
		st = style.Of(st, style.Background(bg), style.Cursor(style.CursorPointer), style.Pressed(style.Scale(0.88)))
	case disabled:
		bg, fg = theme.Ink.Alpha(0.08), theme.Ink.Alpha(0.38)
		st = style.Of(st, style.Background(bg))
	default:
		st = style.Of(
			st,
			style.Background(bg), style.Cursor(style.CursorPointer),
			style.Hover(style.Background(slate.Primary.Alpha(0.90)), style.Y(-1)),
			style.Pressed(style.Scale(0.88)),
		)
	}
	px := float32(16)
	if isStop {
		px = 12
	}
	return ui.Box().Key(label).Style(st).Label(label).Tooltip(label).Role(ui.RoleButton).Disabled(disabled).Children(func() {
		ui.Icon(icon).Style(style.FontSize(px), style.TextColor(fg), style.Margin(style.AutoMargin))
	})
}

// submit sends the input. With a quick answer showing, Enter copies it
// instead, unless force sends it to the agent.
func (s *Shell) submit(force bool) {
	if s.chat.hasAnswer && !force {
		s.useAnswer()
		return
	}
	text := strings.TrimSpace(s.chat.input)
	if s.chat.attached != "" {
		if text == "" {
			text = "Help me with this text"
		}
		text += ":\n\n" + s.chat.attached
		s.chat.attached = ""
	}
	s.send(text, "typed")
}

// submitSteer dispatches mid-flight steering guidance from the Panel composer.
func (s *Shell) submitSteer() {
	text := strings.TrimSpace(s.chat.input)
	if text == "" && len(s.chat.pendingImages) == 0 {
		return
	}
	s.sendSteer(text, "typed")
}
