package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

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
	list  ui.ListState
	md    markdown.Options
	input ui.Handle
}

// PanelView builds the chat panel, as the prototype's: a header, the
// conversation (or the morning greeting), the status line, suggestions
// over the composer, and the composer. Chips float under the panel in a
// window of their own (chipsView).
func (s *Shell) PanelView(c *ui.Context) {
	s.runQueued()
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	s.drainToasts(c)
	if s.focusInput && !s.panelClosing {
		s.focusInput = false
		s.ps.input.Focus(c)
	}
	c.OnShortcut(ui.Cmd, ui.KeyN, s.newChat)
	c.OnShortcut(ui.Cmd, ui.KeyB, s.toggleWorkspaceCard)
	c.OnShortcut(ui.Cmd, ui.KeyComma, func() { s.openFragment("builtin:settings", nil, "user") })

	list, ghost := s.suggestions()
	trimmedIn := strings.TrimSpace(s.chat.input)
	typing := trimmedIn != ""
	explicitTrigger := strings.HasPrefix(trimmedIn, "/") || strings.Contains(s.chat.input, "@")
	// NEXT STEPS is strictly an empty-input suggestion block: the moment the
	// user starts typing ordinary text, NEXT STEPS vanishes and typing shifts
	// cleanly into inline ghost-text suggestion + bottom App launcher matching.
	// Explicit `/` commands and `@` mentions still open their targeted picker.
	if len(s.chat.msgs) > 0 && len(list) > 3 {
		list = list[:3]
	}
	open := !s.chat.sugClosed && !s.chat.running && !s.needsSetup() && s.chat.status != "offline" && len(list) > 0 && (!typing || explicitTrigger)
	if !open {
		s.chat.sel = -1
	}
	if open || (ghost != "" && !s.chat.running && !s.needsSetup()) {
		s.sugKeys(c, list, ghost)
	}
	// Esc closes the suggestions first, then the panel.
	c.OnShortcut(0, ui.KeyEscape, func() {
		if open {
			s.chat.sugClosed, s.chat.sel = true, -1
			return
		}
		s.hidePanel()
	})

	dy := float32(28)
	ox, oy := float32(0.88), float32(0.95)
	if s.panelSource == "tray" {
		dy = -18
		ox, oy = 0.88, 0.05
	}
	buildCard := func(card ui.Element) {
		inlineNextSteps := open && !typing
		typingMenu := open && typing && explicitTrigger
		card.Children(func() {
			s.header(c)
			s.sideChatBanner(c)
			if s.chat.status == agent.Offline && !s.needsSetup() {
				s.offlineBanner(c)
			}
			ui.Box(c.Key("body")).Grow(1).MinHeight(0).Children(func() {
				s.messages(c, inlineNextSteps, list)
			})
			if typingMenu {
				ui.Column(c.Key("sugwrap")).Padding(4, 14, 6, 14).Children(func() {
					s.sugsView(c, "p:sugs", list, ghost, false)
				})
			}
			s.bgStatusStrip(c, false)
			s.statusLine(c)
			s.composer(c, ghost)
			if s.panel != nil {
				s.panelResizeGrip(c)
			}
		})
	}
	if s.panel == nil {
		// Headless tests render the bare 400×560 panel card.
		root := ui.Column(c.Key("proot")).Fill().Radius(26).Background(theme.Paper).ClipX().ClipY()
		buildCard(root)
		return
	}
	shellCol := ui.Column(c.Key("pshell")).Fill().Padding(panelPad).Gap(12).TransformOrigin(ox, oy)
	if s.panelRun > 0 {
		if s.panelClosing {
			k := shellCol.Keyframes("panelMotion", []ui.Keyframe{
				{Value: 1},
				{At: 220 * time.Millisecond, Value: 0, Ease: curveIn},
			}, ui.KeyframeOptions{Run: s.panelRun})
			shellCol.Translate(0, dy*(1-k)).Scale(0.90+0.10*k, 0.90+0.10*k).Opacity(k)
		} else {
			k := shellCol.Keyframes("panelMotion", []ui.Keyframe{
				{Value: 0},
				{At: 420 * time.Millisecond, Value: 1, Ease: curveSpring},
			}, ui.KeyframeOptions{Run: s.panelRun})
			op := min(float32(1), max(float32(0), k*2.2))
			shellCol.Translate(0, dy*(1-k)).Scale(0.92+0.08*k, 0.92+0.08*k).Opacity(op)
		}
	}
	shellCol.Children(func() {
		card := ui.Column(c.Key("proot")).Height(float32(s.panelCardH())).Radius(26).Background(theme.Paper).ClipX().ClipY().
			Shadow(0, 22, 42, -16, ui.RGBA(0, 0, 0, 0.52))
		buildCard(card)
		if s.chipsShown() || (s.panelClosing && len(s.chat.chips) > 0) {
			s.chipsInline(c)
		}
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
func (s *Shell) panelResizeGrip(c *ui.Context) {
	g := ui.Box(c.Key("presize")).Absolute().Right(2).Bottom(2).Size(24, 24).Padding(0, 4, 4, 0).
		Label(s.tr("调整 Agent Lite 大小", "Resize Agent Lite")).Role(ui.RoleButton).Cursor(ui.CursorResizeNWSE).Opacity(0.65)
	dx, dy, held := g.Dragged()
	if g.Hovered() || held {
		g.Opacity(1)
	}
	if held && s.panel != nil {
		if !s.panelResizing {
			s.panelResizing = true
			s.panelResizeW = float64(s.panelCardW())
			s.panelResizeH = float64(s.panelCardH())
		}
		if dx != 0 || dy != 0 {
			s.panelResizeW += float64(dx)
			s.panelResizeH += float64(dy)
			nw := clamp(int(s.panelResizeW+0.5), 340, 720)
			nh := clamp(int(s.panelResizeH+0.5), 380, 820)
			if nw != s.panelCardW() || nh != s.panelCardH() {
				s.panelCurW, s.panelCurH = nw, nh
				b := s.panel.Bounds()
				s.panelResizeGen++
				gen := s.panelResizeGen
				next := rect{X: b.X, Y: b.Y, Width: nw + 2*panelPad, Height: nh + panelChipsH + 2*panelPad}
				go mygo.RunOnMain(func() {
					if s.panel == nil || s.panelResizeGen != gen || s.quitting {
						return
					}
					s.panel.SetBounds(next)
					s.panel.Invalidate()
				})
			}
		}
	} else if s.panelResizing {
		s.panelResizing = false
	}
	g.Children(func() {
		ui.Icon(c, iconGrow).FontSize(12).TextColor(theme.Ink3).Margin(ui.Auto, 0, 0, ui.Auto)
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

func (s *Shell) header(c *ui.Context) {
	busy := s.chat.running || s.chat.status == agent.Busy
	hdr := ui.Row(c.Key("header")).Padding(16, 14, 12, 18).AlignItems(ui.Center).DragWindow()
	s.enter(c, hdr, "p:open:hdr", poseFadeUp, ui.Pose{}, soft)
	hdr.Children(func() {
		ui.Row(c).Gap(9).AlignItems(ui.Center).Grow(1).MinWidth(0).Children(func() {
			wsOn := s.frags.byID("builtin:workspace") != nil
			if iconBtn(c, "ws-drawer", s.tr("工作区与旁聊 (⌘B)", "Workspace & Side Chats (⌘B)"), iconSidebar, iconStyle{
				fg: theme.Ink2, hover: theme.Paper2, iconPx: 16,
				on: theme.Seed(theme.SeedIris).Container, onFg: theme.Seed(theme.SeedIris).Primary, isOn: wsOn,
			}) {
				s.toggleWorkspaceCard()
			}
			theme.Mark(c, 8, busy, c.Now())
			ui.Column(c).Grow(1).MinWidth(0).Children(func() {
				ui.Text(c, "Agent Lite").Font(theme.Display).FontSize(17).FontWeight(800).LetterSpacing(-0.34).LineHeight(1).SingleLine()
				st, warn := s.statusText()
				u := s.sessionUsage()
				devMode := s.settings.get().DeveloperMode
				ui.Row(c).Margin(3, 0, 0, 0).Gap(5).AlignItems(ui.Center).Children(func() {
					b := ui.Text(c, st).FontSize(11.5).FontWeight(600).TextColor(theme.Ink2).LineHeight(1).SingleLine()
					if warn {
						b.TextColor(theme.TomatoD)
					}
					ui.Text(c, "· "+s.modelShort()).FontSize(11.5).TextColor(theme.Ink3).LineHeight(1).SingleLine()
					if devMode {
						if pct, ok := u.CacheHitRate(); ok {
							bg, fg := theme.Paper2, theme.Ink2
							if u.ContextTokens >= sweetSpotCompactTokens*85/100 {
								bg, fg = theme.WaitBg, theme.WaitFg
							} else if pct >= 50 {
								bg, fg = theme.OkBg, theme.OkFg
							}
							lbl := fmt.Sprintf("Cache %d%%", pct)
							if u.ContextTokens > 0 {
								lbl = fmt.Sprintf("%d%% · %s/96k", pct, fmtShortTokens(u.ContextTokens))
							}
							tip := fmt.Sprintf("Prompt cache hit: %d%% (%s cached / %s input · %s out · active ctx %s / 96k)",
								pct, fmtShortTokens(u.CacheRead), fmtShortTokens(u.Input+u.CacheRead), fmtShortTokens(u.Output), fmtShortTokens(u.ContextTokens))
							cp := ui.Box(c.Key("cache-hit")).Padding(1, 6).Radius(999).Background(bg).Shrink(0).
								Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(lbl).Tooltip(tip)
							if cp.Children(func() {
								ui.Text(c, lbl).FontSize(10).FontWeight(700).FontFeatures("tnum").TextColor(fg).SingleLine()
							}).Clicked() {
								s.openTrace(0)
							}
						}
					}
				})
			})
		})
		ui.Row(c).Gap(2).AlignItems(ui.Center).Shrink(0).Children(func() {
			if s.upd.status == updReady {
				rb := ui.Box(c.Key("upd-relaunch")).Padding(4, 10).MinHeight(26).Radius(999).
					Background(theme.Blue).Cursor(ui.CursorPointer).Role(ui.RoleButton).
					Label(s.tr("重启以完成更新", "Restart to Update")).Tooltip(s.tr("重启并切换到新版本 v"+s.upd.version, "Restart Agent Lite to launch v"+s.upd.version)).Shrink(0)
				if rb.Children(func() {
					ui.Text(c, s.tr("重启更新 →", "Restart →")).FontSize(11).FontWeight(700).TextColor(theme.PureWhite).Margin(ui.Auto).SingleLine()
				}).Clicked() {
					s.relaunchForUpdate()
				}
			}
			if s.settings.get().DeveloperMode {
				traceOn := s.frags.byID("builtin:trace") != nil
				if iconBtn(c, "trace", s.tr("查看执行轨迹", "Show agent trace"), iconPulse, iconStyle{fg: theme.Ink, hover: theme.Paper2, iconPx: 17, on: theme.Graph, onFg: theme.White, isOn: traceOn}) {
					if f := s.frags.byID("builtin:trace"); f != nil {
						s.closeFragment(f, "user")
					} else {
						s.openTrace(0)
					}
				}
			}
			catOn := s.frags.byID("builtin:catalog") != nil
			if iconBtn(c, "catalog", s.tr("功能大全", "Everything"), iconTidy, iconStyle{fg: theme.Ink, hover: theme.Paper2, iconPx: 16, on: theme.Seed(theme.SeedIris).Container, onFg: theme.Seed(theme.SeedIris).OnContainer, isOn: catOn}) {
				if f := s.frags.byID("builtin:catalog"); f != nil {
					s.closeFragment(f, "user")
				} else {
					s.openFragment("builtin:catalog", nil, "user")
				}
			}
			if iconBtn(c, "new", s.tr("新建旁聊 (⌘N)", "New side chat (⌘N)"), iconPlus, iconStyle{fg: theme.Ink, hover: theme.Paper2, turn: 90}) {
				s.newChat()
			}
			if iconBtn(c, "tolite", s.tr("切回轻量模式", "Switch to Lite mode"), iconShrink, iconStyle{fg: theme.Ink, hover: theme.Paper2, iconPx: 15}) {
				s.showLite("panel")
			}
			if iconBtn(c, "settings", s.tr("偏好设置", "Settings"), iconGear, iconStyle{fg: theme.Ink, hover: theme.Paper2, turn: 120, iconPx: 17}) {
				s.openFragment("builtin:settings", nil, "user")
			}
			if iconBtn(c, "close", s.tr("收起面板", "Close chat"), iconClose, iconStyle{fg: theme.Ink2, hover: theme.Paper2, turn: 90, iconPx: 13}) {
				s.hidePanel()
			}
		})
	})
}

// sideChatBanner renders a sleek slim bar ONLY when the user is currently in a
// Side Chat, giving instant clarity + 1-click return to Main Workspace.
// In Main Chat it renders nothing so the default panel stays completely clean.
func (s *Shell) sideChatBanner(c *ui.Context) {
	if s.isMainSession() {
		return
	}
	rec := s.activeSession()
	if rec == nil {
		return
	}
	seed := theme.Seed(theme.SeedTeal)
	ui.Row(c.Key("side-banner")).Margin(0, 14, 6, 14).Padding(6, 10).Radius(12).Gap(8).
		Background(seed.Container.Alpha(0.7)).AlignItems(ui.Center).Children(func() {
		ui.Box(c).Size(6, 6).Radius(3).Background(seed.Primary).Shrink(0)
		label := s.tr("旁聊 · ", "Side · ") + rec.Title
		tip := ""
		if rec.Project != "" {
			tip = s.tr("已关联事项：", "Linked event: ") + rec.Project
		}
		txt := ui.Text(c, label).FontSize(11.5).FontWeight(650).TextColor(seed.OnContainer).Grow(1).MinWidth(0).SingleLine()
		if tip != "" {
			txt.Tooltip(tip)
		}
		back := ui.Box(c.Key("side-back-main")).Padding(3, 8).Radius(999).Background(theme.Elevated).
			Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr("回到主工作区", "Back to Main")).Shrink(0)
		if back.Hovered() {
			back.Background(theme.Paper2)
		}
		if back.Children(func() {
			ui.Text(c, s.tr("← 主工作区", "← Main")).FontSize(10.5).FontWeight(700).TextColor(seed.Primary).SingleLine()
		}).Clicked() {
			s.switchSession(mainSessionID)
		}
	})
}

// offlineBanner is the prototype's tomato banner when Pi stopped.
func (s *Shell) offlineBanner(c *ui.Context) {
	b := ui.Row(c.Key("banner")).Margin(0, 14, 6, 14).Background(theme.Tomato).Radius(16).Padding(10, 12).Gap(10).AlignItems(ui.Center)
	s.enter(c, b, "p:banner", poseDealIn, ui.Pose{}, springy)
	b.Children(func() {
		ui.Column(c).Grow(1).Children(func() {
			ui.Text(c, "Agent offline").FontWeight(700)
			ui.Text(c, "The agent process stopped. Your todos and notes still work.").FontSize(11.5).TextColor(theme.Ink)
		})
		if btnEl(c, "Restart", btnPrimary, true).Clicked() {
			go s.backend.Restart()
		}
	})
}

func (s *Shell) messages(c *ui.Context, showNextSteps bool, sugs []suggestion) {
	msgs := s.chat.msgs
	count := len(msgs)
	hasInlineSugs := showNextSteps && len(sugs) > 0 && len(msgs) > 0
	if hasInlineSugs {
		count++
	}
	s.ps.list.Key = func(i int) any {
		if i < len(msgs) {
			return msgs[i].id
		}
		return "next-steps-inline"
	}
	s.ps.list.FollowEnd = true
	ui.List(c.Key("messages"), &s.ps.list, count, func(i int) {
		if i == len(msgs) {
			s.nextStepBubbles(c, sugs, false)
			return
		}
		m := msgs[i]
		w := ui.Column(c.Key(m.id))
		from, a := poseDealIn, curve(curveSpring, 600)
		switch {
		case m.role == roleUser:
			from, a = poseSendUp, curve(curveSpring, 500) // flies up from the composer
			w.TransformOrigin(1, 1)
		case m.role == roleAgent:
			from, a = poseFadeUp, curve(curveOut, 450)
		case m.role == roleNotice:
			from = posePopIn
		}
		s.enter(c, w, "p:msg:"+fmt.Sprint(m.id), from, ui.Pose{}, a)
		w.Children(func() {
			s.message(c, m)
			if t := s.traceEndingAt(i); t != nil {
				s.traceLink(c, t)
			}
		})
	}).Grow(1).Padding(8, 18, 16, 18).Gap(14).Justify(ui.End).Children(func() {
		if len(msgs) == 0 {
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
				seed := theme.Seed(theme.SeedIris)
				ui.Column(c).Margin(ui.Auto).Padding(16, 14, 12, 14).Gap(12).AlignItems(ui.Center).Children(func() {
					kit.CloverIcon(c, "ev-ico", seed, iconSpark, 36)
					ui.Box(c.Key("ev-badge")).Padding(3, 10).Radius(999).Background(seed.Container).Children(func() {
						ui.Text(c, s.tr("事件旁聊 · 已关联长期记忆", "Event Side Chat · Memory Linked")).
							FontSize(11).FontWeight(700).TextColor(seed.OnContainer).NoWrap()
					})
					ui.Text(c.Key("ev-title"), evTitle).Font(theme.Display).FontSize(22).FontWeight(800).
						LetterSpacing(-0.5).LineHeight(1.25).TextAlign(ui.Center).MaxWidth(320)
					if evPreview != "" {
						ui.Column(c.Key("ev-ov")).WidthPercent(100).MaxWidth(320).Padding(10, 12).Gap(4).Radius(14).
							Background(theme.Paper2).Border(1, theme.Line).Children(func() {
							ui.Text(c, s.tr("当前事件概览", "Current Event Overview")).FontSize(10.5).FontWeight(750).TextColor(theme.Ink3)
							ui.Text(c, apps.Shorten(evPreview, 180)).FontSize(12).LineHeight(1.45).TextColor(theme.Ink2)
						})
					}
					ui.Text(c.Key("ev-sub"), s.tr("这里的讨论不会打扰主线，关闭或切回时会自动沉淀到该事件记忆。", "Discussion stays focused here and automatically distills back into this event's memory.")).
						FontSize(11.5).TextColor(theme.Ink3).TextAlign(ui.Center).MaxWidth(310)
				})
				return
			}
			ui.Column(c).Margin(ui.Auto).Padding(16, 14, 12, 14).Gap(14).AlignItems(ui.Center).Children(func() {
				mk := ui.Box(c.Key("emark")).Children(func() { theme.Mark(c, 18, false, c.Now()) })
				s.enter(c, mk, "p:open:emark", posePopIn, ui.Pose{}, curve(curveSpring, 700))
				h := ui.Text(c.Key("etitle"), s.greeting(s.data.Now())).Font(theme.Display).FontSize(34).FontWeight(800).LetterSpacing(-1.2).LineHeight(1).TextAlign(ui.Center)
				s.enter(c, h, "p:open:etitle", poseDealIn, ui.Pose{}, delayed(curve(curveSpring, 700), 150*time.Millisecond))
				sub := ui.Text(c.Key("esub"), s.tr("点选下方推荐，或直接告诉我你想做什么。", "Pick a piece below, or type what you need.")).TextColor(theme.Ink3).TextAlign(ui.Center)
				s.enter(c, sub, "p:open:esub", poseFadeUp, ui.Pose{}, delayed(curve(curveOut, 600), 300*time.Millisecond))
				if showNextSteps && len(sugs) > 0 {
					s.nextStepBubbles(c, sugs, true)
				}
			})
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
func (s *Shell) traceLink(c *ui.Context, t *traceTurn) {
	if !s.settings.get().DeveloperMode {
		return
	}
	b := ui.Box(c.Key("tl")).AlignSelf(ui.Start).Margin(4, 0, 0, 2).Size(24, 24).Radius(12).
		Cursor(ui.CursorPointer).Label("Open trace for this turn").Tooltip("View trace").Role(ui.RoleButton).Opacity(0.55)
	if b.Hovered() {
		b.Background(theme.Paper2).Opacity(1)
	}
	if b.Children(func() {
		ui.Box(c).Margin(ui.Auto).Children(func() {
			theme.Mark(c, 5, false, c.Now())
		})
	}).Clicked() {
		s.openTrace(t.id)
	}
}

func (s *Shell) message(c *ui.Context, m *message) {
	switch m.role {
	case roleUser:
		agentSeed := theme.Seed(theme.SeedIris)
		ui.Column(c).AlignItems(ui.End).Gap(5).Children(func() {
			ui.Text(c, apps.Shorten(m.text, 600)).Selectable().Padding(9, 14).Radius(18, 18, 6, 18).
				Background(agentSeed.Primary).TextColor(agentSeed.OnPrimary).MaxWidth(290)
			if len(m.ctx) > 0 && s.settings.get().DeveloperMode {
				ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
					ui.Row(c).Gap(2).Children(func() {
						for i, app := range m.ctx {
							ui.Box(c.Key(i)).Size(6, 6).Radius(3).Background(theme.ToneFor(app).Fill)
						}
					})
					word := "events"
					if len(m.ctx) == 1 {
						word = "event"
					}
					ui.Text(c, fmt.Sprintf("Sent with %d app %s", len(m.ctx), word)).FontSize(11).TextColor(theme.Ink3)
				})
			}
		})
	case roleAgent:
		if m.provisional {
			// Soft borderless whisper while tools run; pruned into Trace once
			// the final post-tool reply streams in (or promoted if it was final).
			ui.Box(c.Key("awhisper")).AlignSelf(ui.Start).MaxWidth(344).Padding(2, 6).Opacity(0.68).Children(func() {
				ui.Text(c, oneLine(m.text, 120)).FontSize(12).TextColor(theme.Ink3)
			})
			return
		}
		// Personal Agent speech bubble (supports full Markdown inside).
		ui.Box(c.Key("abub")).AlignSelf(ui.Start).MaxWidth(344).Padding(10, 14).
			Radius(18, 18, 18, 6).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
			s.agentText(c, m, 13.5)
		})
	case roleStep:
		// Tool execution steps stay hidden from the main conversation stream;
		// users can inspect full execution via the Trace icon whenever desired.
	case roleNotice:
		col := theme.Ink2
		if m.isErr {
			col = theme.TomatoD
		}
		ui.Row(c).AlignSelf(ui.Center).Gap(8).AlignItems(ui.Center).Padding(5, 12, 5, 9).Radius(999).Background(theme.Paper2).Children(func() {
			theme.Mark(c, 5, false, c.Now())
			ui.Text(c, m.text).FontSize(11.5).TextColor(col).Shrink(1)
			if m.action != nil && btnEl(c, m.actionL, btnPrimary, true).Clicked() {
				m.action()
			}
		})
	case roleCard:
		switch {
		case m.setup != "":
			s.setupCard(c, m)
		case m.confirm != nil:
			s.confirmView(c, m.confirm)
		case m.card != nil:
			s.cardView(c, m.card)
		}
	}
}

// stepGroupView renders an inline Codex-style tool step line inside the chat
// stream (e.g. "Searched todos · Checked reminders"), between intermediate
// agent narrations and final output. Clicking opens the detailed Trace card.
func (s *Shell) stepGroupView(c *ui.Context, m *message) {
	summary, phase, live := stepGroupSummary(m.steps)
	if summary == "" {
		return
	}
	seed, ico, _ := litePhaseMeta(phase)
	row := ui.Row(c.Key("step")).AlignSelf(ui.Start).Gap(7).Padding(3, 8, 3, 6).Radius(10).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(summary).Role(ui.RoleButton)
	fg := theme.Ink3
	icoColor := theme.Ink3
	if live {
		fg = theme.Ink2
		icoColor = seed.Primary
		row.Background(seed.Container.Alpha(0.55))
	} else if row.Hovered() {
		row.Background(theme.Paper2)
		fg = theme.Ink2
	}
	if row.Children(func() {
		ui.Icon(c, ico).FontSize(12).TextColor(icoColor)
		ui.Text(c, summary).FontSize(12).FontWeight(600).TextColor(fg).SingleLine()
		if live && s.panel != nil {
			ui.Box(c.Key("sw")).Width(32).Children(func() {
				kit.WavyProgress(c, "w", seed, 1, true, s.liteNow())
			})
		}
	}).Clicked() && m.turn > 0 {
		s.openTrace(m.turn)
	}
}

// markdownOpts returns markdown rendering options with visible, high-contrast
// clickable link styling that adapts dynamically to the active Light/Dark skin.
func (s *Shell) markdownOpts() *markdown.Options {
	s.ps.md.Theme = &markdown.Theme{
		Link:       theme.Blue,
		LinkWeight: 600,
	}
	return &s.ps.md
}

// agentText renders a reply as Markdown; while streaming, its caret pulses
// purely on the GPU compositor (zero full-panel view rebuilds between tokens).
func (s *Shell) agentText(c *ui.Context, m *message, size float32) {
	md := s.markdownOpts()
	col := ui.Column(c).FontSize(size).LineHeight(1.5)
	col.Children(func() {
		if m.done {
			markdown.View(c, m.text, md)
			return
		}
		markdown.Stream(c, m.text, md)
		caret := ui.Box(c.Key("caret")).Size(9, 9).Radius(3).Background(theme.Seed(theme.SeedIris).Primary).Margin(2, 0, 0, 0)
		k := caret.Loop("caret-pulse", 900*time.Millisecond, ui.Bounce(ui.EaseInOut))
		caret.TransformOrigin(0.5, 0.5).Scale(0.72+0.28*k, 0.72+0.28*k).Opacity(0.45 + 0.55*k)
	})
}

// poppedCardStub renders a compact Artifact Reference pill inside Chat when an
// Interactive UI card lives outside on the desktop, keeping Chat spacious while
// showing exactly where the artifact was generated and letting 1 click focus/reopen it.
func (s *Shell) poppedCardStub(c *ui.Context, cd *card.Card) {
	seed := theme.Seed(cd.Tone)
	openNow := s.isCardPinned(cd)
	sub := "已展开到桌面 · " + cardArtifactSummary(cd)
	btnLbl := "查看"
	if !openNow {
		sub = "桌面卡片已关闭 · " + cardArtifactSummary(cd)
		btnLbl = "重新打开"
	}
	stub := ui.Row(c.Key("popstub")).Padding(10, 12).Gap(10).Radius(16).Background(theme.Paper2).
		Border(1, seed.Primary.Alpha(0.24)).AlignItems(ui.Center).Cursor(ui.CursorPointer).
		Role(ui.RoleButton).Label(cd.Title + " — " + btnLbl)
	if stub.Hovered() {
		stub.Background(seed.Container).Border(1, seed.Primary.Alpha(0.42))
	}
	if stub.Children(func() {
		kit.CloverIcon(c, "ico", seed, iconWindow, 28)
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, cd.Title).Font(theme.Display).FontSize(13).FontWeight(750).TextColor(theme.Ink).SingleLine()
			ui.Text(c, sub).FontSize(11).TextColor(theme.Ink3).SingleLine()
		})
		ui.Box(c.Key("act")).Padding(4, 10).Radius(999).Background(seed.Primary).Children(func() {
			ui.Text(c, btnLbl).FontSize(11).FontWeight(750).TextColor(seed.OnPrimary).NoWrap()
		})
	}).Clicked() {
		s.pinCard(cd)
	}
}

// cardView is a card from the agent (show_card), as the prototype's:
// a result with an eyebrow and Copy, an action with a check and Undo, or
// a plain card with its blocks.
func (s *Shell) cardView(c *ui.Context, cd *card.Card) {
	// If this Interactive UI artifact was popped out onto the desktop (either
	// automatically because it exceeded half the Chat height, or manually pinned),
	// keep Chat clean with a sleek clickable Artifact Reference Stub.
	if cd.PoppedOut || s.isCardPinned(cd) {
		s.poppedCardStub(c, cd)
		return
	}
	var copyAct *card.Action
	for i := range cd.Actions {
		if cd.Actions[i].Kind == "copy" {
			copyAct = &cd.Actions[i]
		}
	}
	box := cardBox(c)
	dispTitle := s.localizeActionTitle(cd.Title)
	switch {
	case cd.Undo != nil && len(cd.Blocks) == 0:
		// An action done: ✓ Added "x" · Undo.
		box.Children(func() {
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				ok := ui.Box(c.Key("ok")).Size(24, 24).Radius(12).Background(theme.Mint)
				s.enter(c, ok, fmt.Sprintf("p:ok:%p", cd), posePopIn, ui.Pose{}, delayed(curve(curveSpring, 500), 150*time.Millisecond))
				ok.Children(func() { ui.Icon(c, iconCheck).FontSize(13).TextColor(theme.Ink).Margin(ui.Auto) })
				ui.Text(c, dispTitle).Grow(1)
				if cd.Faded {
					fine(c, s.tr("已撤销", "Undone"))
				} else if btnEl(c, s.tr("撤销", "Undo"), btnGhost, true).Clicked() {
					s.undoCard(cd)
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
			if mini(c, "pin", lbl) {
				s.pinCard(cd)
			}
		}
		if copyAct != nil {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				eyebrow(c, dispTitle, theme.Mint)
				ui.Spacer(c)
				pinBtn()
				label := s.tr("复制", "Copy")
				if s.copiedCard == cd {
					label = s.tr("已复制", "Copied")
				}
				if btnEl(c, label, btnPrimary, true).Clicked() {
					s.cardAction(cd, *copyAct)
					s.copiedCard = cd
				}
			})
		} else {
			title := dispTitle
			if cd.Faded {
				title += s.tr(" · 已撤销", " · undone")
			}
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				cardTitle(c, title).Grow(1).MinWidth(0)
				pinBtn()
			})
		}
		s.cardBlocksView(c, cd, true)
		var rest []card.Action
		for _, a := range cd.Actions {
			if a.Kind != "copy" {
				rest = append(rest, a)
			}
		}
		showFooterPin := cd.CanPin() && hasTallCardBlocks(cd)
		hasUndo := cd.Undo != nil && !cd.Faded
		if len(rest) > 0 || hasUndo || showFooterPin {
			seed := theme.Seed(cd.Tone)
			ui.Row(c.Key("acts")).Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
				for i, a := range rest {
					a := a
					actLabel := s.localizeActionLabel(a.Label)
					pill := ui.Row(c.Key(i)).Padding(6, 12).Radius(999).Gap(5).AlignItems(ui.Center).
						Background(seed.Container).Border(1, seed.Primary.Alpha(0.22)).
						Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(actLabel)
					if pill.Hovered() {
						pill.Background(seed.Primary)
					}
					fg := seed.OnContainer
					if pill.Hovered() {
						fg = seed.OnPrimary
					}
					if pill.Children(func() {
						if a.Kind == "open" {
							ui.Icon(c, iconWindow).FontSize(11).TextColor(fg)
						} else if a.Kind == "ask" || a.Kind == "fill" {
							ui.Icon(c, iconSpark).FontSize(11).TextColor(fg)
						}
						ui.Text(c, actLabel).FontSize(12).FontWeight(700).TextColor(fg).SingleLine()
					}).Clicked() {
						s.cardAction(cd, a)
					}
				}
				if showFooterPin {
					lbl := s.tr("钉到桌面", "Pin to desktop")
					if pinned {
						lbl = s.tr("已钉住", "Pinned")
					}
					if mini(c, "pin-footer", lbl) {
						s.pinCard(cd)
					}
				}
				if hasUndo {
					ui.Spacer(c)
					if btnEl(c.Key("undo"), s.tr("撤销", "Undo"), btnGhost, true).Clicked() {
						s.undoCard(cd)
					}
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
func (s *Shell) confirmView(c *ui.Context, cc *confirmCard) {
	cardBox(c).Children(func() {
		cardTitle(c, s.localizeConfirmTitle(cc.req.Title))
		ui.Column(c).Gap(5).Children(func() {
			for i, it := range cc.req.Items {
				if i == 8 {
					fine(c, fmt.Sprintf(s.tr("还有 %d 项", "and %d more"), len(cc.req.Items)-8))
					break
				}
				row := ui.Row(c.Key(i)).Gap(8).AlignItems(ui.Center)
				s.enter(c, row, fmt.Sprintf("p:cl:%p:%d", cc, i), poseDealIn, ui.Pose{}, stagger(curve(curveSpring, 500), 0, 70*time.Millisecond, i))
				row.Children(func() {
					ui.Box(c).Size(8, 8).Radius(2).Background(theme.Tomato).Rotate(45)
					ui.Text(c, it).TextColor(theme.Ink2).Shrink(1)
				})
			}
		})
		switch cc.state {
		case confirmPending:
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ghostButton(c, s.tr("取消", "Cancel")).Clicked() {
					s.answerConfirm(cc, false)
				}
				if dangerButton(c, s.localizeConfirmVerb(cc.req.Verb)).Clicked() {
					s.answerConfirm(cc, true)
				}
			})
			fine(c, s.tr("确认前不会做任何改动，2 分钟后自动取消。", "Nothing changes until you confirm. Cancels itself after 2 minutes."))
		case confirmYes:
			s.resolved(c, fmt.Sprintf("%p", cc), s.tr("已确认", "Confirmed"))
		case confirmNo:
			s.resolved(c, fmt.Sprintf("%p", cc), s.tr("已取消 · 未做任何改动", "Cancelled · nothing changed"))
		case confirmExpired:
			s.resolved(c, fmt.Sprintf("%p", cc), s.tr("超时未确认 · 未做任何改动", "No answer · nothing changed"))
		}
	})
}

func (s *Shell) resolved(c *ui.Context, id, text string) {
	t := ui.Text(c.Key("resolved"), text).FontSize(12).FontWeight(700).TextColor(theme.Ink2)
	s.enter(c, t, "p:res:"+id+text, posePopIn, ui.Pose{}, curve(curveSpring, 450))
}

// statusLine is what the agent does now, over the composer.
func (s *Shell) statusLine(c *ui.Context) {
	line := s.statusLineText()
	if line == "" {
		return
	}
	agentSeed := theme.Seed(theme.SeedIris)
	ui.Column(c.Key("statusline")).Padding(0, 18, 8, 18).Gap(4).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			theme.Mark(c, 4.5, true, c.Now())
			t := ui.Text(c.Key(line), line).FontSize(11.5).FontWeight(650).TextColor(agentSeed.Primary)
			s.enter(c, t, "p:st:"+line, poseFadeUp, ui.Pose{}, curve(curveOut, 350))
		})
		kit.WavyProgress(c, "think-wave", agentSeed, 1.0, !s.pendingConfirm(), c.Now())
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
	case s.lastAgentMsg() == nil:
		return s.tr("思考中…", "Thinking…")
	}
	return ""
}

func (s *Shell) composer(c *ui.Context, ghost string) {
	comp := ui.Column(c.Key("composer")).Margin(2, 12, 12, 12).Gap(6)
	s.enter(c, comp, "p:open:comp", poseFadeUp, ui.Pose{}, delayed(soft, 240*time.Millisecond))
	comp.Children(func() {
		if s.chat.attached != "" {
			ui.Row(c.Key("attached")).Gap(8).Padding(6, 6, 6, 10).Radius(10).Background(theme.Paper2).AlignItems(ui.Center).Children(func() {
				ui.Box(c).Size(8, 8).Radius(4).Background(theme.Mint)
				ui.Text(c, apps.Shorten(strings.Join(strings.Fields(s.chat.attached), " "), 48)).FontSize(12).TextColor(theme.Ink2).Grow(1)
				if iconBtn(c, "unattach", "Remove", iconClose, iconStyle{size: 26, fg: theme.Ink3, hover: theme.Paper3, iconPx: 12, turn: 90}) {
					s.chat.attached = ""
				}
			})
		}
		if s.chat.hasAnswer {
			a := s.chat.answer
			ui.Row(c.Key("answer")).Gap(8).Padding(6, 6, 6, 12).Radius(14).Background(theme.White).Border(1, theme.Line).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "= "+a.Text).Font(theme.Display).FontSize(15).FontWeight(800).Selectable().Grow(1)
				fine(c, "↵ copy")
				if btnEl(c, "Ask", btnGhost, true).Tooltip("Send to the agent instead").Clicked() {
					s.submit(true)
				}
			})
		}
		row := ui.Row(c.Key("inputrow")).Gap(8).AlignItems(ui.End).Padding(5, 5, 5, 10).Radius(24).Background(theme.White)
		row.Border(1.5, theme.Line)
		row.Children(func() {
			if n := s.bus.Queued(); len(n) > 0 && s.settings.get().DeveloperMode {
				cp := ui.Row(c.Key("qdots")).Gap(4).Padding(2, 7).Margin(0, 0, 7, 0).Radius(999).Background(theme.Paper2).AlignItems(ui.Center).Shrink(0).
					Cursor(ui.CursorPointer).Tooltip(s.tr("已附带当前窗口状态（不含剪贴板）· 点击清除", "Window context queued (clipboard excluded) · click to clear"))
				if cp.Children(func() {
					ui.Box(c).Size(6, 6).Radius(3).Background(theme.ToneFor(eventApp(n[len(n)-1])).Fill)
					ui.Text(c, fmt.Sprint(len(n))).FontSize(10).FontWeight(700).FontFeatures("tnum").TextColor(theme.Ink2).SingleLine()
				}).Clicked() {
					_ = s.bus.Take(s.data.Now())
				}
			}
			ph := s.tr("有什么想交给我的？Enter 发送 · Shift+Enter 换行", "Ask anything · Enter sends · Shift+Enter newline")
			switch {
			case s.needsSetup():
				ph = s.tr("请先配置 DeepSeek API 密钥", "Connect DeepSeek first")
			case s.chat.status == agent.Offline:
				ph = s.tr("助理离线", "Agent offline")
			case s.chat.attached != "":
				ph = s.tr("要我怎么处理这段内容？（润色、翻译、建待办…）", "What should I do with it? (rewrite, translate, make todos…)")
			case s.chat.input == "" && ghost != "" && s.chat.focusIn:
				ph = "" // Layer 1 empty-box ghost prompt takes the placeholder slot cleanly
			}
			var in ui.Element
			ui.Box(c.Key("inwrap")).Grow(1).MinWidth(0).Children(func() {
				if s.chat.focusIn && !strings.Contains(s.chat.input, "\n") {
					ghostOver(c, s.chat.input, ghost, 13, 6)
				}
				in = ui.TextArea(c.Key("input"), &s.chat.input).Lines(1, 4).Bind(&s.ps.input).Placeholder(ph).PlaceholderColor(theme.Ink3).Label(s.tr("输入消息", "Message")).
					Padding(8, 6).MinHeight(36).Background(ui.Transparent).Border(0, ui.Transparent).FillWidth().
					OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyTab && k.Mods == 0 && ghost != "" {
							next := k.Text() + ghost
							s.chat.input = next
							k.SetText(next)
							s.chat.sel = -1
							s.clearSmartSuggestions(false)
							if strings.TrimSpace(s.chat.input) == s.sug.nextGhost {
								s.sug.nextGhost = ""
							}
							s.invalidate()
							return true
						}
						if k.Key == ui.KeyEnter && k.Mods == 0 {
							s.chat.input = k.Text()
							s.updateAnswer()
							s.enterPressed()
							k.SetText(s.chat.input)
							s.invalidate()
							return true
						}
						return false // Shift+Enter inserts a newline cleanly
					})
			})
			s.trackFocus(in)
			if in.Focused() {
				row.Border(2, theme.Ink).Shadow(0, 10, 24, -12, ui.RGBA(0, 0, 0, 0.4))
			}
			if in.Changed() {
				s.updateAnswer()
				s.chat.sel, s.chat.sugClosed = -1, false
				s.onDraftChanged()
			}
			if ghost != "" && s.chat.focusIn && !strings.Contains(s.chat.input, "\n") {
				ui.Box(c.Key("tabwrap")).Margin(0, 0, 9, 0).Children(func() { tabKey(c) })
			}
			if s.chat.running {
				if sendButton(c, s.tr("停止", "Stop"), iconStop, false, 38) {
					s.stop()
				}
			} else if sendButton(c, s.tr("发送", "Send"), iconSend, strings.TrimSpace(s.chat.input) == "" && s.chat.attached == "" && s.chat.sel < 0, 38) {
				s.enterPressed()
			}
		})
	})
}

// trackFocus remembers whether the input has focus, and when it lost it
// (a click on a suggestion blurs the input first).
func (s *Shell) trackFocus(in ui.Element) {
	f := in.Focused()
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

// sendButton is the composer's round button: ink with an arrow, blue and
// tilted on hover, tomato with a square while the agent runs.
func sendButton(c *ui.Context, label string, icon *ui.SVG, disabled bool, size float32) bool {
	isStop := label == "Stop" || label == "停止"
	b := ui.Box(c.Key(label)).Size(size, size).Radius(size / 2).Label(label).Tooltip(label).Role(ui.RoleButton)
	bg, fg := theme.Ink, theme.White
	pose := ui.Pose{}
	switch {
	case isStop:
		bg, fg = theme.Tomato, theme.Ink
		b.Cursor(ui.CursorPointer)
	case disabled:
		bg, fg = ui.Hex("#E3DDD2"), ui.Hex("#8F8996")
	case b.Hovered():
		bg, pose = theme.Blue, ui.Pose{Y: -2, Rotate: -10}
		b.Cursor(ui.CursorPointer)
	default:
		b.Cursor(ui.CursorPointer)
	}
	if !disabled && b.Pressed() {
		pose = ui.Pose{Scale: 0.82}
	}
	b.TransformOrigin(0.5, 0.5).AnimatePose(pose, curve(curveSpring, 500))
	px := float32(16)
	if isStop {
		px = 12
	}
	clicked := b.Background(bg).Children(func() {
		ui.Icon(c, icon).FontSize(px).TextColor(fg).Margin(ui.Auto)
	}).Clicked()
	return clicked && !disabled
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
