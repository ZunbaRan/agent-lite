package shell

import (
	"fmt"
	"math"
	"runtime"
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

type panelScrollState struct {
	state           *ui.ScrollState
	spring          *imSpringScrollController
	sessID          string
	lastMsgCount    int
	lastScrollMaxY  float32
	savedScrollY    float32
	lastObservedY   float32
	restoringScroll bool
	stickToBottom   bool
	forceScroll     bool
}

const panelNextSugsHoldWindow = 1500 * time.Millisecond

type panelState struct {
	md           markdown.Options
	streamMdOpts *markdown.Options
	streamMdKey  string
	input        ui.Element
	inputArea    *ui.TextAreaElement
	scroll       *panelScrollState
	stepOpenSigs map[int]*ui.Signal[bool]
	stepToggled  map[int]bool
	turnDoneAt   time.Time
	turnDoneGen  uint64
	lastRegion   [3]int
}

// syncPanelInputRegion restricts the transparent outer panel window's mouse hit
// area on Windows/Linux to the visible card (plus inline chips when shown), so
// the 14px shadow inset and 112px bottom chips reserve pass clicks through to
// apps behind the panel.
func (s *Shell) syncPanelInputRegion() {
	if runtime.GOOS == "darwin" || s.panel == nil {
		return
	}
	pw, ph := s.panelCardW(), s.panelCardH()
	hasChips := 0
	if s.chipsShown() || (s.panelClosing && len(s.chat.chips) > 0) {
		hasChips = 1
	}
	key := [3]int{pw, ph, hasChips}
	if s.ps.lastRegion == key {
		return
	}
	s.ps.lastRegion = key
	h := ph
	if hasChips == 1 {
		h = ph + 12 + panelChipsH
	}
	s.panel.SetInputRegion([]mygo.Rectangle{{
		X:      panelPad,
		Y:      panelPad,
		Width:  pw,
		Height: h,
	}})
}

func (s *Shell) panelScroll() *panelScrollState {
	if s.ps.scroll == nil {
		s.ps.scroll = &panelScrollState{
			state:         ui.NewScrollState(),
			spring:        newIMSpringScrollController(),
			stickToBottom: true,
		}
	}
	if s.ps.scroll.state == nil {
		s.ps.scroll.state = ui.NewScrollState()
	}
	if s.ps.scroll.spring == nil {
		s.ps.scroll.spring = newIMSpringScrollController()
	}
	return s.ps.scroll
}

func (s *Shell) markPanelUserSend() {
	ps := s.panelScroll()
	ps.stickToBottom = true
	ps.forceScroll = true
	ps.spring.Reset(peekScrollY(ps.state))
	s.ps.turnDoneAt = time.Time{}
	s.ps.turnDoneGen++
}

func (s *Shell) panelEnsureStepOpenSig(msgID int, initial bool) *ui.Signal[bool] {
	if s.ps.stepOpenSigs == nil {
		s.ps.stepOpenSigs = map[int]*ui.Signal[bool]{}
	}
	if s.ps.stepToggled == nil {
		s.ps.stepToggled = map[int]bool{}
	}
	if sig, ok := s.ps.stepOpenSigs[msgID]; ok && sig != nil {
		return sig
	}
	if len(s.ps.stepOpenSigs) > 128 {
		cutoff := msgID - 64
		for id := range s.ps.stepOpenSigs {
			if id < cutoff {
				delete(s.ps.stepOpenSigs, id)
				delete(s.ps.stepToggled, id)
			}
		}
	}
	sig := ui.NewSignal(initial)
	s.ps.stepOpenSigs[msgID] = sig
	return sig
}

// panelPendingNextSugs reports whether async Layer 1 LLM follow-up suggestions
// are still in flight for the just-finished turn. Suppressing generic Layer 0
// fallback chips during this brief hold window eliminates the post-TurnDone
// stale-chips -> LLM-chips double-jump in Mode 1 Panel.
func (s *Shell) panelPendingNextSugs() bool {
	if s.suggester == nil || !s.settings.get().smartSuggestEnabled() || s.needsSetup() || len(s.chat.msgs) == 0 {
		return false
	}
	if len(s.sug.nextItems) > 0 || s.sug.nextMade || s.ps.turnDoneAt.IsZero() {
		return false
	}
	return time.Since(s.ps.turnDoneAt) < panelNextSugsHoldWindow
}

// armNextSugsHold starts the brief hold window while async Layer 1 LLM
// follow-up suggestions compute, preventing generic fallback chips from
// flashing right before the contextual chips float in.
func (s *Shell) armNextSugsHold() {
	s.ps.turnDoneGen++
	gen := s.ps.turnDoneGen
	if s.suggester != nil && s.settings.get().smartSuggestEnabled() && !s.needsSetup() && len(s.chat.msgs) > 0 {
		s.ps.turnDoneAt = time.Now()
		if s.panel != nil {
			// Fallback wake: if async SuggestNext fails or exceeds the hold window
			// without returning LLM items, reveal local contextual chips cleanly once.
			time.AfterFunc(panelNextSugsHoldWindow+40*time.Millisecond, func() {
				if s.quitting {
					return
				}
				s.onMain(func() {
					if s.ps.turnDoneGen != gen || s.chat.running || len(s.sug.nextItems) > 0 {
						return
					}
					s.sug.revealSeq++
					s.sug.revealAt = time.Now()
					s.invalidate()
				})
			})
		}
	} else {
		s.ps.turnDoneAt = time.Time{}
	}
}

// panelOnTurnDone collapses completed expandable step groups in Mode 1 Panel
// with Agent Lite's calm 380ms post-TurnDone breathing pause on live windows (and
// immediately with 0 timers in headless ui.Tester runs), and arms the brief
// fallback-chip hold window while async LLM follow-up suggestions load.
func (s *Shell) panelOnTurnDone(turnID int) {
	s.armNextSugsHold()

	var targets []*message
	for i := len(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m == nil {
			continue
		}
		if m.role == roleUser {
			break
		}
		if m.role == roleStep && (turnID == 0 || m.turn == 0 || m.turn == turnID) {
			targets = append(targets, m)
		}
	}
	for _, m := range targets {
		if s.ps.stepToggled[m.id] {
			continue
		}
		if s.panel == nil {
			sig := s.panelEnsureStepOpenSig(m.id, false)
			if sig.Peek() {
				sig.Set(false)
			}
			continue
		}
		sig := s.panelEnsureStepOpenSig(m.id, true)
		msgID := m.id
		// Calm 380ms breathing pause after TurnDone so the last streamed words
		// finish fading in before the cushioned spring fold starts.
		time.AfterFunc(380*time.Millisecond, func() {
			if s.quitting {
				return
			}
			s.onMainNoInv(func() {
				if !s.ps.stepToggled[msgID] && sig.Peek() {
					sig.Set(false)
				}
			})
		})
	}
}

func (s *Shell) panelSugState() (list []suggestion, ghost string, typing, explicitTrigger, open bool) {
	list, ghost = s.suggestions()
	trimmedIn := strings.TrimSpace(s.chat.input)
	typing = trimmedIn != ""
	explicitTrigger = strings.HasPrefix(trimmedIn, "/") || strings.Contains(s.chat.input, "@")
	if !explicitTrigger && len(s.chat.msgs) > 0 && len(list) > 3 {
		list = list[:3]
	}
	if !explicitTrigger && !typing && len(s.chat.msgs) > 0 && s.panelPendingNextSugs() {
		return nil, ghost, typing, explicitTrigger, false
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
	ui.Shortcut(ui.Cmd, ui.KeyE, func() { s.ZoomUpMode("panel-shortcut") })
	ui.Shortcut(ui.Cmd|ui.Shift, ui.KeyP, func() { s.RestoreAllClickThroughStickers() })
	ui.Shortcut(ui.Cmd, ui.KeyComma, func() { s.openFragment("builtin:settings", nil, "user") })
	ui.Shortcut(0, ui.KeyEscape, func() {
		if s.handleDesktopGuideEsc(time.Now()) {
			return
		}
		if s.permPopOpen(permAtPanel) {
			s.closePermPop()
			s.invalidate()
			return
		}
		if iaExt(s).modelPopOpen && iaExt(s).modelPopAnchor == "panel" {
			iaExt(s).modelPopOpen = false
			s.invalidate()
			return
		}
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
		s.SyncDraftSignal(inSig)
		s.drainToasts()
		s.syncPanelInputRegion()
	})

	buildCard := func(card ui.Element) {
		chatCtx := theme.LookCtx{
			Host:  theme.HostChat,
			Width: float32(s.panelCardW()),
			Seed:  theme.SeedSlate,
		}
		withLookCtx(chatCtx, 0, func() {
			card.Children(func() {
				lookDynamic(func() {
					_ = s.revSig().Get()
					s.header()
					s.renderPanelModelPopover()
					if s.permPopOpen(permAtPanel) {
						s.permissionCard(permAtPanel, s.activeSessID(), style.Margin(4, 12))
					}
					s.sideChatBanner()
					if s.chat.status == agent.Offline && !s.needsSetup() {
						s.offlineBanner()
					}
				})
				ui.Box().Key("body").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
					s.messagesMount(inSig)
				})
				lookDynamic(func() {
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
				lookDynamic(func() {
					_ = s.revSig().Get()
					s.bgStatusStrip(false)
					sid := s.activeSessID()
					if _, ok := s.ActiveTakeoverSession(sid); ok {
						ui.Box().Key("p-to-wrap").Style(style.Padding(0, 14, 6, 14)).Children(func() { s.renderTakeoverCard(sid) })
					}
					if _, ok := s.ActiveEarlyAssumptionReview(sid); ok {
						ui.Box().Key("p-ear-wrap").Style(style.Padding(0, 14, 6, 14)).Children(func() { s.renderEarlySidecarCard(sid) })
					}
					if _, ok := s.GetPartialDeliveryLedger(sid); ok {
						ui.Box().Key("p-pdl-wrap").Style(style.Padding(0, 14, 6, 14)).Children(func() { s.renderPartialDeliveryCard(sid) })
					}
				})
				s.statusLine()
				s.composerMount(inSig, focusSig)
				if s.panel != nil {
					s.panelResizeGrip()
				}
			})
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
			withLookCtx(theme.LookCtx{Host: theme.HostChat, Width: float32(s.panelCardW()), Seed: theme.SeedSlate}, 0, func() {
				lookDynamic(func() {
					_ = s.revSig().Get()
					_ = inSig.Get()
					if s.chipsShown() || (s.panelClosing && len(s.chat.chips) > 0) {
						s.chipsInline()
					}
				})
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
					s.syncPanelInputRegion()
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

// modelShort is the active session's model name in the header ("V4 Flash").
func (s *Shell) modelShort() string {
	model := ""
	if rec := s.activeSession(); rec != nil && strings.TrimSpace(rec.Model) != "" {
		model = rec.Model
	} else if s.settings != nil {
		model = s.settings.get().Model
	}
	model = strings.TrimSpace(model)
	if strings.Contains(model, "/") {
		_, disp := catalogModelDisplayMeta(model)
		if disp != "" {
			return disp
		}
	}
	if strings.Contains(strings.ToLower(model), "pro") {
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
	case s.chat.running:
		return s.tr("正在输入…", "Typing…"), false
	}
	return s.tr("准备就绪", "Ready"), false
}

func (s *Shell) sessionUsage() agent.SessionUsage {
	b := s.backendForSession(s.sess.activeID)
	if b == nil {
		b = s.backend
	}
	if sp, ok := b.(agent.StatsProvider); ok {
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

func fmtWindowShort(n int) string {
	if n <= 0 {
		return ""
	}
	if n >= 1_000_000 && n%1_000_000 == 0 {
		return fmt.Sprintf("%dM", n/1_000_000)
	}
	if n >= 1_000 && n%1_000 == 0 {
		return fmt.Sprintf("%dk", n/1_000)
	}
	return fmtShortTokens(n)
}

// formatContextMeter formats the unified Context Occupancy pill and tooltip
// shared across Panel and Workbench so the header percentage ALWAYS represents
// Context Occupancy against the model's effective compaction budget, while
// exposing KV Cache Hit % and the active model's ContextWindow in the tooltip.
func (s *Shell) formatContextMeter(ctxToks int, cachePct int, hasCache bool, u agent.SessionUsage, withPrefix bool) (lbl, tip string, ctxPct int, warn bool) {
	budget := effectiveCompactionBudget(u.ContextWindow)
	budgetLbl := fmtWindowShort(budget)
	ctxPct = min(100, (ctxToks*100)/max(1, budget))
	warn = ctxToks >= budget*85/100
	if withPrefix {
		lbl = fmt.Sprintf("%s %d%% · %s/%s", s.tr("上下文", "Ctx"), ctxPct, fmtShortTokens(ctxToks), budgetLbl)
	} else {
		lbl = fmt.Sprintf("%d%% · %s/%s", ctxPct, fmtShortTokens(ctxToks), budgetLbl)
	}
	tip = fmt.Sprintf(
		s.tr("上下文占用：%s / %s 压缩预算 (%d%%)", "Context occupancy: %s / %s compaction budget (%d%%)"),
		fmtShortTokens(ctxToks), budgetLbl, ctxPct,
	)
	if u.ContextWindow > 0 {
		tip += fmt.Sprintf(s.tr(" · 模型窗口 %s", " · Model window %s"), fmtWindowShort(u.ContextWindow))
	}
	if hasCache {
		cumPct, _ := u.CacheHitRate()
		coldTag := ""
		if u.LastColdStart {
			coldTag = s.tr(" (冷启动/TTL重热)", " (cold start / TTL re-warm)")
		}
		tip += fmt.Sprintf(
			s.tr(" · KV 缓存命中 %d%%%s（累计 %d%% · 输入 %s · 输出 %s）",
				" · KV cache hit %d%%%s (avg %d%% · In %s · Out %s)"),
			cachePct, coldTag, cumPct, fmtShortTokens(u.Input+u.CacheRead), fmtShortTokens(u.Output),
		)
	}
	if ctxPct > 25 {
		tip += s.tr(" · 点击立即压缩上下文", " · Click to compact context")
	}
	return lbl, tip, ctxPct, warn
}

func (s *Shell) header() {
	c := ui.Current()
	busy := s.panel != nil && (s.chat.running || s.chat.status == agent.Busy)
	hdr := ui.Column().Key("header").Style(
		style.Background(theme.Surface), style.NoShrink(true),
	).DragWindow()
	s.enter(hdr, "p:open:hdr", poseFadeUp, style.Transform{}, soft)
	hdr.Children(func() {
		ui.Row().Style(style.Padding(10, 10, 4, 12), style.Gap(4), style.Align(style.Center)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Grow(1), style.MinWidth(0), style.Overflow(style.Clip)).Children(func() {
				wsOn := s.frags.byID("builtin:workspace") != nil
				iconBtn("ws-drawer", s.tr("工作区与旁聊 (⌘B)", "Workspace & Side Chats (⌘B)"), iconSidebar, iconStyle{
					size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 14,
					on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: wsOn,
				}).OnClick(s.toggleWorkspaceCard)
				if busy {
					s.renderAgentActivityOrb("hdr-orb", s.activeSessID(), 20)
				} else {
					theme.Mark(6, false, c.Now())
				}
				ui.Text(s.settings.get().EffectiveAgentName()).Style(
					style.Font(theme.Display), style.FontSize(14), style.FontWeight(600),
					style.LetterSpacing(-0.2), style.LineHeight(1.05), style.SingleLine(true),
					style.Grow(1), style.MinWidth(0),
				)
			})
			ui.Row().Style(style.Gap(0), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				if s.upd.status == updReady {
					short := s.tr("重启更新 →", "Restart →")
					if s.upd.downloadPath != "" {
						short = s.updateReadyAction() + " →"
					}
					ui.Box().Key("upd-relaunch").Style(style.Padding(4, 10), style.MinHeight(24), style.Radius(999), style.Background(theme.Blue), style.Cursor(style.CursorPointer), style.NoShrink(true)).Role(ui.RoleButton).
						Label(s.updateReadyAction()).Tooltip(s.updateSummaryText()).Children(func() {
						ui.Text(short).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(theme.PureWhite), style.Margin(style.AutoMargin), style.SingleLine(true))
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
				isDark := theme.IsDark()
				skinIcon := lucide.Moon()
				skinTip := s.tr("切换至深墨模式", "Switch to Dark Ink")
				if isDark {
					skinIcon = lucide.Sun()
					skinTip = s.tr("切换至纸面模式", "Switch to Paper")
				}
				iconBtn("p-skin", skinTip, skinIcon, iconStyle{size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 13}).OnClick(func() {
					next := theme.SkinSoftDark
					if theme.Skin() == theme.SkinSoftDark {
						next = theme.SkinDark
					} else if theme.Skin() == theme.SkinDark {
						next = theme.SkinPaper
					}
					_ = s.ApplyThemeSkin(next)
				})
				iconBtn("toconsole", s.tr("展开至桌面控制台 (⌘E)", "Expand to Board (⌘E)"), iconExpand, iconStyle{size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 12.5}).OnClick(func() {
					_ = s.SwitchMode(ModeBoard, "panel")
				})
				iconBtn("tolite", s.tr("切回轻量模式", "Switch to Lite mode"), iconShrink, iconStyle{size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 12.5}).OnClick(func() {
					_ = s.SwitchMode(ModeLite, "panel")
				})
				iconBtn("settings", s.tr("偏好设置", "Settings"), iconGear, iconStyle{size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, turn: 120, iconPx: 13.5}).OnClick(func() {
					s.openAppManual("settings", "user")
				})
				iconBtn("close", s.tr("收起面板", "Close chat"), iconClose, iconStyle{size: 24, fg: theme.Ink3, hover: theme.SurfaceHigh, turn: 90, iconPx: 12}).OnClick(s.hidePanel)
			})
		})
		st, warn := s.statusText()
		ui.Row().Key("hdr-status-row").Style(
			style.Padding(0, 12, 8, 42), style.Gap(6), style.Align(style.Center),
			style.Width(style.Fill), style.Overflow(style.Clip),
		).Children(func() {
			stCol := theme.Ink2
			if warn {
				stCol = theme.TomatoD
			}
			ui.Text(st).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(stCol), style.LineHeight(1), style.NoWrap(true))
			if !s.shouldShowContextPill(false) {
				s.RenderUnifiedModelCapsule("panel")
			} else {
				s.RenderUnifiedContextPill("cache-hit", false)
			}
			ui.Spacer()
			s.permissionChip(permAtPanel, s.activeSessID(), nil)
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
			b := s.backendForSession(s.sess.activeID)
			if b == nil {
				b = s.backend
			}
			if b != nil {
				go b.Restart()
			}
		})
	})
}

// messageVisible reports whether a chat message should appear in the visible
// conversation stream. Both live replies and substantive mid-loop agent
// messages emitted before/between tool calls remain visible as normal bubbles.
func (s *Shell) messageVisible(m *message) bool {
	if m == nil || m.role == roleStep {
		return false
	}
	if m.role == roleAgent {
		return strings.TrimSpace(m.text) != "" || len(m.parts) > 0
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
		_ = s.mediaTailSignal().Get()
		_ = s.revSig().Get()
		_ = s.streamBusySig().Get()
		return s.hasVisibleBotIMMsgs() || s.botIMShouldShowTyping()
	})
	wbGuardID := ui.NewMemo(func() string {
		_ = s.revSig().Get()
		if !s.isWorkbenchSessionActive() {
			return ""
		}
		if rec := s.activeSession(); rec != nil && strings.TrimSpace(rec.ID) != "" {
			return rec.ID
		}
		return "workbench"
	})
	lookDynamic(func() {
		if wbGuardID.Get() != "" {
			rec := s.activeSession()
			title := s.tr("工作台会话", "Workbench")
			wbID := ""
			if rec != nil {
				wbID = rec.ID
				if strings.TrimSpace(rec.Title) != "" {
					title = rec.Title
				}
			}
			ui.Column().Key("panel-wb-guard").Style(
				style.Grow(1), style.Height(style.Fill), style.Padding(28, 24),
				style.Align(style.Center), style.Justify(style.Center), style.Gap(12),
			).Children(func() {
				ui.Icon(lucide.Folder()).Style(style.FontSize(26), style.TextColor(theme.Ink2))
				ui.Text(s.tr("工作台线程仅支持看板模式", "Workbench threads open in Board")).Style(
					style.Font(theme.Display), style.FontSize(16), style.FontWeight(600), style.TextColor(theme.Ink), style.TextAlign(style.Center),
				)
				ui.Text(fmt.Sprintf(s.tr("「%s」属于工作台线程，悬浮 Chat 仅支持 Bot 对话。", "%q is a workbench thread. Floating Chat is for Bot threads only."), title)).Style(
					style.FontSize(12), style.TextColor(theme.Ink3), style.LineHeight(1.5), style.TextAlign(style.Center), style.MaxWidth(300),
				)
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					btnEl(s.tr("在看板打开", "Open in Board"), btnPrimary, true).Key("panel-wb-open-board").OnClick(func() {
						s.openWorkbenchInBoard(wbID)
					})
					btnEl(s.tr("切回 Bot 对话", "Switch to Bot Chat"), btnGhost, true).Key("panel-wb-back-bot").OnClick(func() {
						s.EnsureChatSafeSession()
						s.invalidate()
					})
				})
			})
			return
		}
		if !hasMsgs.Get() {
			if s.ps.scroll != nil && s.ps.scroll.spring != nil {
				s.ps.scroll.spring.Reset(0)
			}
			ui.ScrollView().Key("messages").Style(style.Grow(1), style.Height(style.Fill), style.Padding(8, 18, 16, 18)).Children(func() {
				lookDynamic(func() {
					_ = s.revSig().Get()
					_ = s.themeSig().Get()
					_ = inSig.Get()
					list, _, typing, _, open := s.panelSugState()
					s.emptyMessagesView(open && !typing, list)
				})
			})
			return
		}
		lookDynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			s.syncBotIMMotionState()

			// Persistent ScrollState with synchronous pre-mount restoration
			// (zero y=0 flash on rebuild!), critically-damped spring follow,
			// upward-scroll yield, and subtle top/bottom edge fade mask.
			ps := s.panelScroll()
			springCtrl := s.ensurePanelSpringScroll()
			sessSwitched := false
			if ps.sessID != s.sess.activeID {
				ps.sessID = s.sess.activeID
				ps.lastMsgCount = 0
				ps.lastScrollMaxY = 0
				ps.savedScrollY = 0
				ps.lastObservedY = 0
				ps.stickToBottom = true
				ps.forceScroll = false
				sessSwitched = true
				springCtrl.Reset(0)
			}
			ps.restoringScroll = true
			if sessSwitched || ps.stickToBottom || ps.forceScroll {
				ps.state.ScrollTo(0, math.MaxFloat32)
			} else {
				ps.state.ScrollTo(0, ps.savedScrollY)
			}

			maskSolid := style.RGB(0, 0, 0)
			sv := ui.ScrollView().Key("messages").TrackScroll(ps.state).Style(
				style.Grow(1), style.MinHeight(0), style.Height(style.Fill), style.Width(style.Fill),
			).Mask(ui.Mask{
				Image: ui.LinearGradient{
					Angle: 180,
					Stops: []ui.GradientStop{
						{At: 0.00, Color: style.Transparent},
						{At: 0.025, Color: maskSolid},
						{At: 0.96, Color: maskSolid},
						{At: 1.00, Color: style.Transparent},
					},
				},
			})

			springMount := springCtrl.BeginMount(s.imSpringScrollEnabled())
			var inner ui.Element
			sv.Children(func() {
				inner = ui.Column().Style(
					style.Width(style.Fill), style.Padding(8, 18, 16, 18), style.Gap(14),
				)
				inner.Children(func() {
					for idx, m := range s.chat.msgs {
						if !s.botIMMessageVisible(m) {
							if m != nil && m.role == roleAgent {
								s.renderMessagePartsSized(m, true)
							}
							continue
						}
						idx, m := idx, m
						springMount.WrapRow(fmt.Sprintf("p-im-spr-%d", m.id), func() {
							s.panelRenderMessageItem(idx, m)
						})
					}
					s.renderMediaTailSized(true)
					s.renderBotIMTypingIndicator(false, "p")
					// Inline next-step bubbles subscribe to inSig locally so typing
					// never rebuilds the ScrollView or interrupts markdown.Stream,
					// and animate in smoothly (Spring 300ms Bounce 0 + 220ms EaseOut
					// opacity) once per generation instead of snapping in 1 frame.
					nextStepsShow := ui.NewMemo(func() bool {
						_ = s.revSig().Get()
						_ = inSig.Get()
						list, _, typing, _, open := s.panelSugState()
						return open && !typing && len(list) > 0
					})
					ui.Show(nextStepsShow, func() {
						seenKey := fmt.Sprintf("p:nsb-tray:%d:%d", s.chipsRound, s.sug.nextGen)
						firstShow := !s.seen[seenKey]
						if s.seen == nil {
							s.seen = map[string]bool{}
						}
						s.seen[seenKey] = true

						outerSt := style.Of(
							style.Width(style.Fill),
							style.NoShrink(true),
							ui.Animate(&ui.Transition{
								Animation: ui.Animation{
									Spring: ui.SpringOptions{Duration: 300 * time.Millisecond, Bounce: 0},
								},
							}),
							style.Exit(style.Collapse(true)),
						)
						innerSt := style.Of(
							style.Width(style.Fill),
							style.NoShrink(true),
							style.Exit(style.Opacity(0)),
							ui.Animate(&ui.Transition{
								Opacity:      true,
								Pose:         true,
								Animation:    ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut},
								ExitDuration: 150 * time.Millisecond,
								ExitEase:     ui.EaseOut,
							}),
						)
						if firstShow {
							outerSt = style.Of(outerSt, style.Enter(style.Collapse(true)))
							innerSt = style.Of(innerSt, style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 6})))
						}

						ui.Column().Key(fmt.Sprintf("p-nsb-outer-%d-%d", s.chipsRound, s.sug.nextGen)).Style(outerSt).Children(func() {
							ui.Column().Key(fmt.Sprintf("p-nsb-inner-%d-%d", s.chipsRound, s.sug.nextGen)).Style(innerSt).Children(func() {
								lookDynamic(func() {
									_ = s.revSig().Get()
									_ = s.themeSig().Get()
									_ = inSig.Get()
									list, _, typing, _, open := s.panelSugState()
									if open && !typing && len(list) > 0 {
										s.nextStepBubbles(list, false)
									}
								})
							})
						})
					})
				})
			})

			springMount.Attach(sv, ps.state, func() bool { return ps.restoringScroll }, s.imSpringScrollLive())

			// Yield auto-scroll ONLY on genuine user upward scroll (> 56px),
			// re-arming within 24px of bottom; never misread mount frames.
			ui.Effect(func() {
				y := ps.state.Y()
				maxY := ps.state.MaxY()
				scrolling := ps.state.Scrolling()
				prevMaxY := ps.lastScrollMaxY
				ps.lastScrollMaxY = maxY
				if maxY <= 0 {
					ps.stickToBottom = true
					ps.savedScrollY = 0
					ps.lastObservedY = 0
					return
				}
				if ps.restoringScroll {
					return
				}
				if y == 0 && ps.lastObservedY > 80 && ps.stickToBottom {
					ps.state.ScrollTo(0, maxY)
					return
				}
				if !ps.forceScroll && !scrolling && maxY <= prevMaxY+1 {
					dist := maxY - y
					if y < ps.lastObservedY-4 && dist > 56 {
						ps.stickToBottom = false
					} else if dist <= 24 {
						ps.stickToBottom = true
					}
				}
				ps.savedScrollY = y
				ps.lastObservedY = y
			})

			svSz := sv.Size()
			inSz := inner.Size()
			msgCount := len(s.chat.msgs)
			var followTarget scrollFollowTarget
			ui.Effect(func() {
				sh := svSz.Get().Height
				ih := inSz.Get().Height
				if sh <= 0 {
					return
				}
				targetBottom, targetChanged := followTarget.update(ih, sh)
				if ih <= sh {
					ps.lastMsgCount = msgCount
					ps.forceScroll = false
					ps.restoringScroll = false
					ps.savedScrollY = 0
					ps.lastObservedY = 0
					springCtrl.Reset(0)
					return
				}
				if ps.restoringScroll {
					restoreY := targetBottom
					if !ps.stickToBottom && !ps.forceScroll {
						restoreY = min(ps.savedScrollY, targetBottom)
					}
					ps.state.ScrollTo(0, restoreY)
					ps.lastMsgCount = msgCount
					ps.savedScrollY = restoreY
					ps.lastObservedY = restoreY
					ps.lastScrollMaxY = targetBottom
					ps.forceScroll = false
					ps.restoringScroll = false
					springCtrl.Reset(float64(restoreY))
					return
				}
				newMsg := msgCount > ps.lastMsgCount
				forced := ps.forceScroll
				if targetChanged || newMsg || forced {
					ps.lastMsgCount = msgCount
					ps.forceScroll = false
					if !ps.stickToBottom && !forced {
						return
					}
					if forced {
						springCtrl.Reset(peekScrollY(ps.state))
					}
					if s.panel == nil {
						ps.state.ScrollTo(0, targetBottom)
						ps.savedScrollY = targetBottom
						ps.lastObservedY = targetBottom
						springCtrl.Reset(float64(targetBottom))
						return
					}
					// Velocity-preserving critically-damped 120Hz spring glide:
					// 300ms on send / new message, 240ms during live streaming.
					dur := 240 * time.Millisecond
					if newMsg || forced {
						dur = 300 * time.Millisecond
					}
					ps.state.ScrollTo(0, targetBottom, ui.Animation{
						Spring: ui.SpringOptions{Duration: dur, Bounce: 0},
					})
				}
			})
		})
	})
}

func (s *Shell) panelRenderMessageItem(idx int, m *message) {
	wSt := style.Of()
	from, a := poseDealIn, curve(curveSpring, 600)
	stickerArmed := s.isBotIMBubbleStickerArmed(m.id)
	switch {
	case m.role == roleUser:
		from = style.Transform{Y: 14, Scale: 0.97}
		a = ui.Animation{Spring: ui.SpringOptions{Duration: 280 * time.Millisecond, Bounce: 0}}
		wSt = style.Origin(0.95, 1)
	case m.role == roleAgent:
		from = style.Transform{Y: 10, Scale: 0.985}
		a = ui.Animation{Spring: ui.SpringOptions{Duration: 260 * time.Millisecond, Bounce: 0}}
		wSt = style.Origin(0.05, 1)
	case m.role == roleNotice:
		from = posePopIn
	}
	w := ui.Column().Key(m.id).Group().Style(wSt)
	if stickerArmed {
		s.markBotIMEnterSeen(m.id)
	} else {
		s.enter(w, "p:msg:"+fmt.Sprint(m.id), from, style.Transform{}, a)
	}
	w.Children(func() {
		if m.role == roleAgent {
			ui.Row().Style(style.Gap(4), style.Align(style.End), style.AlignSelf(style.Start)).Children(func() {
				abub := ui.Box().Key("abub").Style(
					style.MaxWidth(344), style.Padding(10, 14),
					style.Radius(6, 18, 18, 18),
					style.Background(theme.SurfaceLow),
					style.Position(style.Relative),
				)
				s.applyBotIMStickerPose(abub, m.id, 0.08, 0.85)
				abub.Children(func() {
					s.agentText(m, 13.5)
					s.renderMessagePartsSized(m, true)
					s.renderBotIMStickerFlash(m.id, 6, 18, 18, 18, false)
				})
				if t := s.traceEndingAt(idx); t != nil {
					s.traceLink(t)
				}
			})
		} else {
			s.message(m)
			if t := s.traceEndingAt(idx); t != nil {
				s.traceLink(t)
			}
		}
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
			lkEv := curLook()
			ui.Box().Key("ev-badge").Style(style.Padding(3, 10), style.Radius(999), style.Background(lkEv.TonalBg)).Children(func() {
				ui.Text(s.tr("事件旁聊 · 已关联长期记忆", "Event Side Chat · Memory Linked")).
					Style(style.FontSize(11), style.FontWeight(500), style.TextColor(lkEv.TonalFg), style.NoWrap(true))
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

// traceLink is a hover-revealed micro-button beside a completed turn (invisible
// at rest so completed bubbles stay clean with zero orphaned brand marks);
// clicking opens the full Trace inspector in DeveloperMode.
func (s *Shell) traceLink(t *traceTurn) {
	if !s.settings.get().DeveloperMode {
		return
	}
	ui.Box().Key("tl").Style(
		style.Width(22), style.Height(22),
		style.AlignSelf(style.End), style.Margin(0, 0, 2, 0), style.Radius(11),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
		style.Opacity(0),
		style.GroupHover(style.Opacity(0.7)),
		style.Hover(style.Background(theme.Paper2), style.Opacity(1)),
		ui.Animate(&ui.Transition{Opacity: true, Animation: curve(curveOut, 150)}),
	).Label("Open trace for this turn").Tooltip("View trace").Role(ui.RoleButton).Children(func() {
		ui.Icon(iconPulse).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
	}).OnClick(func() {
		s.openTrace(t.id)
	})
}

func (s *Shell) message(m *message) {
	c := ui.Current()
	switch m.role {
	case roleUser:
		lk := curLook()
		ui.Column().Style(style.Align(style.End), style.Gap(5)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(4)).Children(func() {
				ui.Box().Key(fmt.Sprintf("p-usr-copy-%d", m.id)).Style(
					style.Width(22), style.Height(22), style.Radius(11),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
					style.Opacity(0), style.GroupHover(style.Opacity(0.75)),
					style.Hover(style.Background(lk.RowHover), style.Opacity(1)),
					ui.Animate(&ui.Transition{Opacity: true, Animation: curve(curveOut, 150)}),
				).Label(s.tr("复制消息", "Copy message")).Tooltip(s.tr("复制消息", "Copy message")).Role(ui.RoleButton).Children(func() {
					ui.Icon(iconCopy).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					s.copyText(m.text)
				})
				ubub := ui.Box().Key(fmt.Sprintf("p-ubub-%d", m.id)).Style(
					style.Padding(9, 14), style.Background(lk.Accent.Container),
					style.MaxWidth(290), style.Radius(18, 6, 18, 18),
					style.Position(style.Relative),
				)
				s.applyBotIMStickerPose(ubub, m.id, 0.92, 0.85)
				ubub.Children(func() {
					ui.Text(apps.Shorten(m.text, 600)).Selectable().Style(
						style.TextColor(lk.Accent.OnContainer), style.FontSize(13.5), style.LineHeight(1.6),
					)
					s.renderBotIMStickerFlash(m.id, 18, 6, 18, 18, true)
				})
			})
			s.renderMessagePartsSized(m, true)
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
		// Adaptive Personal Agent speech bubble (lk.Tile + TileBorder in calm; soft expressive tile in L2 Chat).
		lk := curLook()
		ui.Row().Style(style.Align(style.End), style.Gap(4)).Children(func() {
			abub := ui.Box().Key("abub").Style(
				style.AlignSelf(style.Start), style.MaxWidth(344), style.Padding(10, 14),
				style.Background(lk.Tile), style.BorderWidth(lk.TileBorderW), style.BorderColor(lk.TileBorder),
				style.Radius(6, 18, 18, 18), style.Position(style.Relative),
			)
			s.applyBotIMStickerPose(abub, m.id, 0.08, 0.85)
			abub.Children(func() {
				s.agentText(m, 13.5)
				s.renderMessagePartsSized(m, true)
				s.renderBotIMStickerFlash(m.id, 6, 18, 18, 18, false)
			})
			if m.done && strings.TrimSpace(m.text) != "" {
				ui.Box().Key(fmt.Sprintf("p-act-sticker-%d", m.id)).Style(
					style.Width(22), style.Height(22), style.Radius(11),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
					style.Opacity(0), style.GroupHover(style.Opacity(0.75)),
					style.Hover(style.Background(lk.RowHover), style.Opacity(1)),
					ui.Animate(&ui.Transition{Opacity: true, Animation: curve(curveOut, 150)}),
				).Label(s.tr("置顶贴纸", "Pin Sticker")).Tooltip(s.tr("贴纸穿透（置顶悬浮参考）", "Pin as click-through sticker")).Role(ui.RoleButton).Children(func() {
					ui.Icon(lucide.Pin()).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					body := strings.TrimSpace(s.sanitizeMessageTextForCopy(s.activeSessID(), m))
					if body == "" {
						body = strings.TrimSpace(m.text)
					}
					s.PinReferenceSticker(oneLine(body, 28), body)
				})
			}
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
			if m.action != nil {
				btnEl(m.actionL, btnPrimary, true).Key("notice-act").Style(style.NoShrink(true)).OnClick(m.action)
			}
			ui.Text(m.text).Style(style.FontSize(11.5), style.TextColor(col), style.Shrink(1), style.MinWidth(0))
		})
	case roleCard:
		switch {
		case m.setup != "":
			s.setupCard(m)
		case m.confirm != nil:
			s.confirmView(m.confirm)
		case m.cardRef != nil:
			s.renderInlineCardRefBubble(m, false)
		case m.card != nil:
			s.cardView(m.card)
		}
	}
}

// stepGroupView renders an expandable inline step group with cushioned spring
// collapse physics (540ms Bounce 0.20 outer collapse with zero ExitDuration /
// ExitEase override, 240ms EaseInOut inner dissolve, 420ms Bounce 0.24 chevron).
// Toggling updates only the local openSig with 0 full-window rebuilds.
func (s *Shell) stepGroupView(m *message) {
	if m == nil {
		return
	}
	summary, phase, live := stepGroupSummary(m.steps)
	if summary == "" {
		return
	}
	openSig := s.panelEnsureStepOpenSig(m.id, live)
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
	ui.Column().Key(fmt.Sprintf("p-step-grp-%d", m.id)).Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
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
			ui.Icon(iconNext).Style(
				style.FontSize(11), style.TextColor(theme.Ink3.Alpha(0.75)), style.NoShrink(true),
				style.Dynamic(func() style.Attr {
					if openSig.Get() {
						return style.Rotate(90)
					}
					return style.Rotate(0)
				}),
				ui.Animate(&ui.Transition{
					Pose: true,
					Animation: ui.Animation{
						Spring: ui.SpringOptions{
							Duration: thumbDur,
							Bounce:   0,
						},
					},
				}),
			)
		}).OnClick(func() {
			if s.ps.stepToggled == nil {
				s.ps.stepToggled = map[int]bool{}
			}
			s.ps.stepToggled[m.id] = true
			openSig.Set(!openSig.Peek())
		})

		ui.Show(openSig, func() {
			outer := ui.Column().Key(fmt.Sprintf("p-step-outer-%d", m.id)).Style(
				style.Width(style.Fill),
				style.NoShrink(true),
				ui.Animate(&ui.Transition{
					Animation: ui.Animation{
						Spring: ui.SpringOptions{
							Duration: foldDur,
							Bounce:   0,
						},
					},
				}),
				style.Enter(style.Collapse(true)),
				style.Exit(style.Collapse(true)),
			)
			outer.Children(func() {
				inner := ui.Column().Key(fmt.Sprintf("p-step-inner-%d", m.id)).Style(
					style.Width(style.Fill),
					style.NoShrink(true),
					style.Padding(4, 6, 4, 16),
					style.Gap(4),
					ui.Animate(&ui.Transition{
						Opacity:      true,
						Pose:         true,
						Animation:    ui.Animation{Duration: 280 * time.Millisecond, Ease: curveOut},
						ExitDuration: 240 * time.Millisecond,
						ExitEase:     ui.EaseInOut,
					}),
					style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: -6})),
					style.Exit(style.Opacity(0), style.Pose(style.Transform{Y: -6})),
				)
				inner.Children(func() {
					for i, st := range m.steps {
						lbl := st.doneL
						if lbl == "" {
							lbl = st.label
						}
						if lbl == "" {
							lbl = st.tool
						}
						col := theme.Ink2
						if st.isErr {
							col = theme.TomatoD
						}
						ui.Row().Key(i).Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Box().Style(style.Width(5), style.Height(5), style.Radius(3), style.Background(col.Alpha(0.6)), style.NoShrink(true))
							ui.Text(lbl).Style(style.FontSize(11.5), style.TextColor(col), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
						})
					}
					if m.turn > 0 {
						ui.Box().Key("step-trace").Style(
							style.AlignSelf(style.Start), style.Padding(2, 6), style.Radius(6),
							style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(s.tr("查看执行轨迹", "View trace")).Children(func() {
							ui.Text(s.tr("查看执行轨迹 →", "View trace →")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
						}).OnClick(func() {
							s.openTrace(m.turn)
						})
					}
				})
			})
		})
	})
}

// panelStreamMarkdownOpts returns a cached *markdown.Options configured for
// Agent Lite's 120Hz liquid per-word/CJK fade on live windows (ByWord, CatchUp 120ms,
// Fade 220ms) and synchronous AtOnce reveal (Fade -1, 0 timers) headless.
func (s *Shell) panelStreamMarkdownOpts(size float32) *markdown.Options {
	if size <= 0 {
		size = 13.5
	}
	live := s.panel != nil && !s.reduceMotion()
	key := fmt.Sprintf("%s:%.2f", s.markdownCacheKey(), size)
	if s.ps.streamMdOpts != nil && s.ps.streamMdKey == key {
		return s.ps.streamMdOpts
	}
	opts := s.imMarkdownOpts()
	if opts.Theme != nil {
		opts.Theme.FontSize = size
	}
	if live {
		opts.Reveal = nativeStreamReveal()
	} else {
		opts.Reveal = &markdown.Reveal{
			Unit: markdown.AtOnce,
			Fade: -1,
		}
	}
	s.ps.streamMdOpts = opts
	s.ps.streamMdKey = key
	return opts
}

// markdownOpts returns markdown rendering options aligned with Quiet M3E Bright
// typography (capped at 600 weight, clean tonal inline code chips).
func (s *Shell) markdownOpts() *markdown.Options {
	s.ps.md.Theme = &markdown.Theme{
		Link:                theme.Blue,
		LinkWeight:          500,
		StrongWeight:        600,
		Code:                theme.Ink,
		CodeBackground:      theme.InlineCodeBg,
		CodeBlockBackground: theme.CodeBlockBg,
		CodeBlockBorder:     theme.CodeBlockEdge,
		CodeBlockRadius:     10,
	}
	s.configureMarkdownMath(&s.ps.md)
	return &s.ps.md
}

// agentText renders completed agent replies with markdown.View and active
// streaming replies at 120Hz via native markdown.Stream (zero full-window rebuilds).
func (s *Shell) agentText(m *message, size float32) {
	opts := s.panelStreamMarkdownOpts(size)
	ui.Column().Style(style.FontSize(size), style.LineHeight(1.68)).Children(func() {
		s.consoleRenderAgentBubbleBodyForSurface(m, opts, widgetSurfaceSummary)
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
		if cc.state == confirmPending && s.confirmHasExtendedFeatures(cc) {
			if diffs := s.ConfirmDiffItems(cc); len(diffs) > 0 {
				ui.Column().Key("p-cf-diffs").Style(style.Padding(8, 10), style.Radius(10), style.Gap(4), style.Background(theme.ErrBg), style.BorderWidth(1), style.BorderColor(theme.Tomato)).Children(func() {
					ui.Text(s.tr("⚠ 内容/附件已变更（仅列出变更项）", "⚠ Changed Items Only")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.TomatoD))
					for i, d := range diffs {
						ui.Text(fmt.Sprintf("• %s: %s → %s", d.Label, d.OldValue, d.NewValue)).Key(fmt.Sprintf("p-cf-d-%d", i)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.TomatoD))
					}
				})
			}
			if secrets := s.ConfirmSecretFindings(cc); len(secrets) > 0 {
				ui.Column().Key("p-cf-sec").Style(style.Padding(8, 10), style.Radius(10), style.Gap(5), style.Background(theme.WaitBg)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("🔒 检测到 %d 处敏感字段", "🔒 %d secret(s) detected"), len(secrets))).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.TomatoD))
					if !cc.req.ReadOnlyArgs {
						s.consolePrimaryBtn("p-cf-redact", s.tr("一键脱敏并原地重检放行", "Redact & Re-Check to Resume"), func() {
							s.RedactAndRecheckConfirm(cc)
						})
					} else {
						ui.Text(s.tr("外部代理不支持改写参数，请拒绝执行", "External agent args are read-only; decline recommended")).Style(style.FontSize(11), style.TextColor(theme.TomatoD))
					}
				})
			}
			s.renderConfirmEditableFields("p-cf", cc, s.ensureConfirmMeta(cc))
		}
		switch cc.state {
		case confirmPending:
			ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
				ghostButton(s.tr("取消", "Cancel")).Key("cf-no").OnClick(func() {
					s.answerConfirm(cc, false)
				})
				yesLbl := s.localizeConfirmVerb(cc.req.Verb)
				if s.ConfirmHasEdits(cc) {
					yesLbl = s.tr("按修改后参数放行", "Approve with Edited Args")
				}
				dangerButton(yesLbl).Key("cf-yes").OnClick(func() {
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

// statusLine renders the reactive Confirm cue over the composer in Bot IM mode
// (during normal generation the IM-style "正在输入…" bubble inside the chat
// stream replaces technical thinking/tool bars).
func (s *Shell) statusLine() {
	busySig := s.streamBusySig()
	ui.Show(func() bool {
		_ = s.revSig().Get()
		_ = busySig.Get()
		return s.chat.running && s.pendingConfirm()
	}, func() {
		slate := theme.Seed(theme.SeedSlate)
		rowEl := ui.Row().Key(fmt.Sprintf("p-statusline-%d", streamExt(s).turnSeq)).Style(
			style.Padding(0, 18, 8, 18), style.Gap(8), style.Align(style.Center), style.Overflow(style.Clip),
			style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 6})),
			style.Exit(style.Opacity(0), style.Height(0)),
			ui.Animate(&ui.Transition{
				Pose:         true,
				Opacity:      true,
				Height:       true,
				Animation:    delayed(curve(curveOut, 220), 120*time.Millisecond),
				ExitDuration: 220 * time.Millisecond,
				ExitEase:     curveOut,
				ExitDelay:    -1,
			}),
		)
		rowEl.Children(func() {
			theme.Mark(4.5, false, ui.Current().Now())
			ui.Text(func() string {
				_ = busySig.Get()
				if !s.chat.running || !s.pendingConfirm() {
					return ""
				}
				return s.tr("等待你的确认…", "Waiting for your confirmation…")
			}).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(slate.Primary))
		})
	})
}

func (s *Shell) statusLineText() string {
	switch {
	case !s.chat.running:
		return ""
	case s.pendingConfirm():
		return s.tr("等待你的确认…", "Waiting for your confirmation…")
	case strings.TrimSpace(s.chat.tool) != "":
		return s.chat.tool
	case s.hasActiveStreamingText():
		return ""
	default:
		return s.tr("思考中…", "Thinking…")
	}
}

func (s *Shell) composerMount(inSig *ui.Signal[string], focusSig *ui.Signal[bool]) {
	c := ui.Current()
	comp := ui.Column().Key("composer").Style(style.Margin(2, 12, 12, 12), style.Gap(6))
	s.enter(comp, "p:open:comp", poseFadeUp, style.Transform{}, delayed(soft, 240*time.Millisecond))
	comp.Children(func() {
		lookDynamic(func() {
			_ = s.revSig().Get()
			if s.chat.attached != "" {
				ui.Row().Key("attached").Style(style.Gap(8), style.Padding(6, 6, 6, 10), style.Radius(10), style.Background(theme.Paper2), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(theme.Mint))
					ui.Text(apps.Shorten(strings.Join(strings.Fields(s.chat.attached), " "), 48)).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Grow(1))
					iconBtn("unattach", "Remove", iconClose, iconStyle{size: 26, fg: theme.Ink3, hover: theme.Paper3, iconPx: 12, turn: 90}).OnClick(func() {
						s.SetDraftAttached(s.DraftSessionID(), "")
					})
				})
			}
		})
		lookDynamic(func() {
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
		lookDynamic(func() {
			_ = s.revSig().Get()
			if s.hasPendingAttachments() {
				s.pendingImagesStrip("panel", false)
			}
		})
		ui.Box().Key("p-comp-frame").Style(style.Width(style.Fill), style.Position(style.Relative)).Children(func() {
			row := ui.Row().Key("inputrow").Style(
				style.Width(style.Fill),
				style.Gap(8), style.Align(style.End), style.Padding(7, 6, 7, 10), style.Radius(24),
				style.Dynamic(func() style.Attr {
					_ = s.revSig().Get()
					_ = s.streamBusySig().Get()
					_ = s.themeSig().Get()
					bd := theme.Outline
					if s.chat.running {
						// Dim static focus border while executing so the 2-layer orbiting
						// jewel comet ring owns the composer perimeter cleanly on Paper & Dark.
						if theme.IsDark() {
							bd = theme.Line
						} else {
							bd = theme.Outline.Alpha(0.5)
						}
					} else if focusSig.Get() {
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
				lookDynamic(func() {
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
				s.uploadPlusButton("panel-upload", 28).Style(style.Margin(0, 0, 4, 0))
				lookDynamic(func() {
					_ = s.revSig().Get()
					if strings.TrimSpace(s.console.replyQuoteText) != "" {
						ui.Box().Style(style.Margin(0, 0, 5, 0), style.NoShrink(true)).Children(func() {
							s.renderInlineComposerQuote("p-inline-quote", func() {
								if s.ps.inputArea != nil {
									s.ps.inputArea.Focus()
								}
							})
						})
					}
				})
				ui.Box().Key("inwrap").Style(
					style.Grow(1), style.MinWidth(0), style.Margin(2, 0),
					style.Radius(12), style.Overflow(style.Clip),
				).Children(func() {
					lookDynamic(func() {
						_ = s.revSig().Get()
						draft := inSig.Get()
						focused := focusSig.Get()
						composing := s.ps.inputArea != nil && s.ps.inputArea.Composing()
						if focused && !composing && !strings.Contains(draft, "\n") {
							_, ghost, _, _, _ := s.panelSugState()
							panelGhostOver(draft, ghost, 13.5, 6)
						}
					})
					ta := ui.TextArea(inSig).Lines(1, 6).Placeholder(func() string {
						_ = s.revSig().Get()
						draft := inSig.Get()
						focused := focusSig.Get()
						_, ghost, _, _, _ := s.panelSugState()
						switch {
						case s.needsSetup():
							return s.tr("请先连接模型服务商", "Connect a model provider first")
						case s.chat.status == agent.Offline:
							return s.tr("助理离线", "Agent offline")
						case s.chat.attached != "":
							return s.tr("要怎么处理这段内容？", "What should I do with it?")
						case draft == "" && ghost != "" && focused:
							return "" // Layer 1 empty-box ghost prompt takes the placeholder slot cleanly
						default:
							return s.tr("发消息 · ⌘K", "Message · ⌘K")
						}
					}).OnPaste(func(text string) bool {
						return s.TryPasteComposerAttachmentWithText(text)
					}).OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyBackspace && k.Mods == 0 && strings.TrimSpace(s.console.replyQuoteText) != "" {
							atStart := k.Text() == ""
							if !atStart && s.ps.inputArea != nil {
								a, b := s.ps.inputArea.TextSelection()
								atStart = a == 0 && b == 0
							}
							if atStart {
								s.ClearDraftReplyQuote(s.DraftSessionID())
								return true
							}
						}
						if k.Key == ui.KeyTab && k.Mods == 0 {
							s.SetDraftText(s.DraftSessionID(), k.Text())
							_, ghost, _, _, _ := s.panelSugState()
							if ghost != "" && !s.chat.running && !s.needsSetup() {
								next := k.Text() + ghost
								s.SetDraftText(s.DraftSessionID(), next)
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
							s.SetDraftText(s.DraftSessionID(), k.Text())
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
						s.SetDraftText(s.DraftSessionID(), inSig.Peek())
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
						style.FontSize(13.5), style.LineHeight(1.45), style.Padding(8, 6), style.MinHeight(36), style.Background(style.Transparent), style.BorderWidth(0), style.BorderColor(style.Transparent), style.Width(style.Fill),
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
				ui.Row().Key("panel-comp-actions").Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					lookDynamic(func() {
						_ = s.revSig().Get()
						_ = s.streamBusySig().Get()
						draft := inSig.Get()
						if !s.chat.running || (strings.TrimSpace(draft) == "" && !s.hasPendingAttachments()) {
							return
						}
						ui.Box().Key("panel-steer").Style(
							style.Height(28), style.Padding(0, 9), style.Radius(999),
							style.Background(theme.SecContainer), style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer), style.Align(style.Center),
							style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.92})),
							ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: curve(curveOut, 150)}),
						).Role(ui.RoleButton).Label(s.tr("插话纠偏", "Steer")).Tooltip(s.tr("⌘Enter · 插话纠偏", "⌘Enter · Steer running turn")).Children(func() {
							ui.Text(s.tr("插话纠偏", "Steer")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.Margin(style.AutoMargin, 0))
						}).OnClick(func() {
							s.submitSteer()
						})
					})

					ui.Box().Key("panel-primary-action").Style(
						style.Width(38), style.Height(38), style.Radius(19),
						style.Origin(0.5, 0.5), style.NoShrink(true),
						style.Pressed(style.Scale(0.88)),
						style.Dynamic(func() style.Attr {
							_ = s.revSig().Get()
							_ = s.streamBusySig().Get()
							_ = s.themeSig().Get()
							draft := inSig.Get()
							if s.chat.running {
								return style.Of(
									style.Background(theme.TomatoD),
									style.Cursor(style.CursorPointer),
								)
							}
							disabled := strings.TrimSpace(draft) == "" && s.chat.attached == "" && !s.hasPendingAttachments() && s.chat.sel < 0
							if disabled {
								return style.Of(
									style.Background(theme.Ink.Alpha(0.08)),
									style.Cursor(style.CursorDefault),
								)
							}
							slate := theme.Seed(theme.SeedSlate)
							return style.Of(
								style.Background(slate.Primary),
								style.Cursor(style.CursorPointer),
								style.Hover(style.Background(slate.Primary.Alpha(0.90)), style.Y(-1)),
							)
						}),
						ui.Animate(&ui.Transition{
							Colors:    true,
							Pose:      true,
							Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut},
						}),
					).Role(ui.RoleButton).Label(func() string {
						_ = s.revSig().Get()
						_ = s.streamBusySig().Get()
						if s.chat.running {
							return s.tr("停止", "Stop")
						}
						return s.tr("发送", "Send")
					}).Children(func() {
						// Use ui.Show keyed on s.chat.running so 1s busySig ticks and draft edits
						// NEVER re-mount or replay the Enter fade animation on the Stop/Send icon.
						ui.Show(func() bool {
							_ = s.revSig().Get()
							_ = s.streamBusySig().Get()
							return s.chat.running
						}, func() {
							stopIco := ui.Icon(iconStop).Key("p-ico-stop").Style(
								style.FontSize(12), style.TextColor(theme.PureWhite), style.Margin(style.AutoMargin),
							)
							ts := s.streamTurnStart()
							if s.panel != nil && (ts.IsZero() || time.Since(ts) < 220*time.Millisecond) {
								stopIco.Style(
									style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.84})),
									ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}}),
								)
							}
						}, func() {
							ui.Icon(iconSend).Key("p-ico-send").Style(
								style.FontSize(16), style.Margin(style.AutoMargin),
								style.Dynamic(func() style.Attr {
									_ = s.themeSig().Get()
									draft := inSig.Get()
									slate := theme.Seed(theme.SeedSlate)
									fg := slate.OnPrimary
									if strings.TrimSpace(draft) == "" && s.chat.attached == "" && !s.hasPendingAttachments() && s.chat.sel < 0 {
										fg = theme.Ink.Alpha(0.38)
									}
									return style.TextColor(fg)
								}),
							)
						})
					}).OnClick(func() {
						if s.chat.running {
							s.stop()
							return
						}
						draft := inSig.Peek()
						disabled := strings.TrimSpace(draft) == "" && s.chat.attached == "" && !s.hasPendingAttachments() && s.chat.sel < 0
						if !disabled {
							s.enterPressed()
						}
					})
				})
			})
			s.consoleComposerSheen(24)
		})
	})
}

// panelGhostOver draws the inline ghost completion with a 6px right inset and
// single-line ellipsis so long ghost text never collides with the Tab badge.
func panelGhostOver(draft, ghost string, size float32, left float32) {
	if ghost == "" {
		return
	}
	ui.Row().Key("ghost").Style(
		style.Position(style.Absolute), style.Top(8), style.Left(left), style.Right(6),
		style.Align(style.Baseline), style.Overflow(style.ClipX),
	).PassThrough(true).Children(func() {
		if draft != "" {
			ui.Text(draft).Style(style.FontSize(size), style.TextColor(style.Transparent), style.NoWrap(true), style.NoShrink(true))
		}
		ui.Text(ghost).Style(style.FontSize(size), style.TextColor(theme.Ink3), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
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
	if s.isWorkbenchSessionActive() && !s.IsConsoleVisible() {
		s.EnsureChatSafeSession()
	}
	if s.chat.hasAnswer && !force {
		s.useAnswer()
		return
	}
	text := s.consumeDraftQuoteMarkdown(strings.TrimSpace(s.chat.input))
	if s.chat.attached != "" {
		if text == "" {
			text = "Help me with this text"
		}
		text += ":\n\n" + s.chat.attached
		s.SetDraftAttached(s.DraftSessionID(), "")
	}
	s.ClearDraft(s.DraftSessionID())
	s.send(text, "typed")
}

// submitSteer dispatches mid-flight steering guidance from the Panel composer.
func (s *Shell) submitSteer() {
	if s.isWorkbenchSessionActive() && !s.IsConsoleVisible() {
		s.EnsureChatSafeSession()
	}
	text := strings.TrimSpace(s.chat.input)
	if text == "" && !s.hasPendingAttachments() {
		return
	}
	s.ClearDraft(s.DraftSessionID())
	s.sendSteer(text, "typed")
}
