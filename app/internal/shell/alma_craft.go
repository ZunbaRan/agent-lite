package shell

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/macos"
	"agentlite/internal/modelbroker"
	"agentlite/internal/theme"
)

const (
	defaultChatWindowSize = 64
	chatWindowStep        = 64
	maxSessionNavHistory  = 16
)

type almaCraftState struct {
	// Session Back/Forward stack (⌘[ / ⌘], zero extra top-bar buttons).
	navBack    []string
	navForward []string
	navActive  string
	navMoving  bool

	// Hold-⌘ emergent shortcut overlay (⌘1..⌘9 on top sidebar items).
	cmdHeldSig   *ui.Signal[bool]
	cmdReleaseAt time.Time
	quickTargets []string // ordered top-9 session IDs rendered in current sidebar pass

	// Context & Steward Inspector popover anchored to the single green context pill.
	ctxPopOpen   bool
	ctxPopAnchor string

	// Per-session dynamic virtualization window cap (default 64 latest messages).
	msgWindowCap map[string]int

	// TurnMinimap velocity tracker for adaptive Force Touch ratchet detents.
	lastMinimapTurn int
	lastMinimapAt   time.Time

	// Global Double-Tap ⌘ foreground AppShot watcher stop handle.
	stopDoubleTapCmd func()

	// Track sessions already queued for 1s async TierFast auto-titling.
	autoTitled map[string]bool
}

var (
	craftMu   sync.Mutex
	craftExts = map[*Shell]*almaCraftState{}
)

func craftExt(s *Shell) *almaCraftState {
	craftMu.Lock()
	defer craftMu.Unlock()
	if st, ok := craftExts[s]; ok {
		return st
	}
	st := &almaCraftState{
		cmdHeldSig:   ui.NewSignal(false),
		msgWindowCap: map[string]int{},
		autoTitled:   map[string]bool{},
	}
	craftExts[s] = st
	return st
}

// ==================== 1. TAHOE CONCENTRIC NATIVE GLASS & VIBRANCY ====================

// syncAllWindowVibrancy applies real AppKit NSGlassEffectView / NSVisualEffectView
// vibrancy when SkinGlass is active (and system ReduceTransparency is false), and
// clears it cleanly on opaque skins so switching skins is atomic.
func (s *Shell) syncAllWindowVibrancy() {
	if s == nil || s.panel == nil {
		return
	}
	vib := mygo.VibrancyNone
	if theme.Skin() == theme.SkinGlass {
		vib = mygo.VibrancyGlass
	}
	for _, w := range []*mygo.Window{s.console.win, s.panel, s.lite.win} {
		if w != nil {
			w.SetVibrancy(vib)
		}
	}
}

// tahoeConcentricSidebarRadius computes Alma's OS-aware concentric inner corner
// radius (outer window radius minus 8px inset -> 26-8 = 18px on macOS 26 Tahoe,
// clamped to >= 12px on Sequoia and other OSes).
func (s *Shell) tahoeConcentricSidebarRadius(win *mygo.Window) float32 {
	if s.panel == nil || win == nil {
		return 14
	}
	r := float32(win.CornerRadius())
	if r <= 0 {
		return 14
	}
	return max(12, r-8)
}

// applyTahoeSidebarGlass wraps the left sidebar element in a concentric native
// macOS Tahoe Liquid Glass island when SkinGlass is active and ReduceTransparency
// is off, degrading cleanly to solid tonal surface otherwise.
func (s *Shell) applyTahoeSidebarGlass(el ui.Element, win *mygo.Window) ui.Element {
	if theme.Skin() != theme.SkinGlass || ui.Current().Preferences().ReduceTransparency {
		return el
	}
	rad := s.tahoeConcentricSidebarRadius(win)
	el.Style(
		style.Margin(8, 2, 8, 8),
		style.Radius(rad),
		style.Overflow(style.Clip),
		style.BorderWidth(1),
		style.BorderColor(theme.Line),
	)
	if s.panel != nil {
		el.NativeGlass(ui.NativeGlassSpec{Style: 0})
	}
	return el
}

// ==================== 2. DOUBLE-TAP ⌘ FOREGROUND APPSHOT ====================

func (s *Shell) isDoubleTapCmdShotEnabled() bool {
	if s == nil || s.settings == nil {
		return false
	}
	v := s.settings.get().DoubleTapCmdShot
	return v == nil || *v
}

func (s *Shell) syncDoubleTapCmdWatcher() {
	if s == nil || s.panel == nil {
		return
	}
	st := craftExt(s)
	if !s.isDoubleTapCmdShotEnabled() {
		if st.stopDoubleTapCmd != nil {
			st.stopDoubleTapCmd()
			st.stopDoubleTapCmd = nil
		}
		return
	}
	if st.stopDoubleTapCmd != nil {
		return
	}
	st.stopDoubleTapCmd = macos.WatchDoubleTapCmd(func() {
		if s.quitting || !s.isDoubleTapCmdShotEnabled() {
			return
		}
		s.triggerDoubleTapCmdAppShot()
	})
}

func (s *Shell) stopDoubleTapCmdWatcher() {
	if s == nil {
		return
	}
	st := craftExt(s)
	if st.stopDoubleTapCmd != nil {
		st.stopDoubleTapCmd()
		st.stopDoubleTapCmd = nil
	}
}

func (s *Shell) triggerDoubleTapCmdAppShot() {
	macos.PlayShutterSound()
	macos.PerformHaptic(macos.HapticGeneric)
	s.onMain(func() {
		if !s.IsConsoleVisible() && !s.panelShowing() && !s.liteShowing() {
			s.showMain("double-cmd-appshot")
		}
		s.captureAppShotAsync()
	})
}

// ==================== 3. SESSION BACK/FORWARD & HOLD-⌘ SHORTCUTS ====================

func (s *Shell) recordSessionNavVisit(id string) {
	if s == nil || id == "" {
		return
	}
	st := craftExt(s)
	if st.navActive == "" {
		cur := s.activeSessID()
		if cur == "" {
			cur = mainSessionID
		}
		st.navActive = cur
	}
	if st.navActive == id {
		return
	}
	if !st.navMoving {
		st.navBack = append(st.navBack, st.navActive)
		if len(st.navBack) > maxSessionNavHistory {
			st.navBack = st.navBack[len(st.navBack)-maxSessionNavHistory:]
		}
		st.navForward = nil
	}
	st.navActive = id
}

func (s *Shell) navigateSessionBack() {
	st := craftExt(s)
	for len(st.navBack) > 0 {
		prev := st.navBack[len(st.navBack)-1]
		st.navBack = st.navBack[:len(st.navBack)-1]
		if prev == s.activeSessID() || s.sessionByID(prev) == nil {
			continue
		}
		st.navForward = append(st.navForward, s.activeSessID())
		st.navMoving = true
		s.switchSession(prev)
		st.navMoving = false
		s.consoleSwitchView(cViewChat)
		macos.PerformHaptic(macos.HapticAlignment)
		return
	}
}

func (s *Shell) navigateSessionForward() {
	st := craftExt(s)
	for len(st.navForward) > 0 {
		next := st.navForward[len(st.navForward)-1]
		st.navForward = st.navForward[:len(st.navForward)-1]
		if next == s.activeSessID() || s.sessionByID(next) == nil {
			continue
		}
		st.navBack = append(st.navBack, s.activeSessID())
		st.navMoving = true
		s.switchSession(next)
		st.navMoving = false
		s.consoleSwitchView(cViewChat)
		macos.PerformHaptic(macos.HapticAlignment)
		return
	}
}

func (s *Shell) resetQuickSidebarTargets() {
	craftExt(s).quickTargets = craftExt(s).quickTargets[:0]
}

// registerQuickSidebarTarget assigns the next 1..9 quick-jump slot to sessID
// and returns its 1-based shortcut number (or 0 once 9 slots are filled).
func (s *Shell) registerQuickSidebarTarget(sessID string) int {
	if sessID == "" {
		return 0
	}
	st := craftExt(s)
	for i, existing := range st.quickTargets {
		if existing == sessID {
			return i + 1
		}
	}
	if len(st.quickTargets) >= 9 {
		return 0
	}
	st.quickTargets = append(st.quickTargets, sessID)
	return len(st.quickTargets)
}

// renderHoldCmdBadge renders an emergent ⌘1..⌘9 keycap badge that stays
// completely hidden at rest and illuminates smoothly only while ⌘ is held.
func (s *Shell) renderHoldCmdBadge(slot int) {
	if slot < 1 || slot > 9 {
		return
	}
	st := craftExt(s)
	ui.Show(st.cmdHeldSig.Get, func() {
		ui.Box().Key(fmt.Sprintf("c-cmd-kbd-%d", slot)).Style(
			style.Padding(1, 5), style.Radius(5),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.NoShrink(true),
			style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.9})),
			style.Exit(style.Opacity(0)),
			ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut}}),
		).Children(func() {
			ui.Text(fmt.Sprintf("⌘%d", slot)).Style(style.Font(mono), style.FontSize(10), style.FontWeight(600), style.TextColor(theme.Ink2))
		})
	})
}

// mountConsoleSessionShortcuts wires ⌘[ / ⌘] session Back/Forward, ⌘1..⌘9
// quick session jump, and Hold-⌘ keycap reveal inside ConsoleView (zero extra buttons).
func (s *Shell) mountConsoleSessionShortcuts(root ui.Element) {
	ui.Shortcut(ui.Cmd, ui.KeyBracketLeft, s.navigateSessionBack)
	ui.Shortcut(ui.Cmd, ui.KeyBracketRight, s.navigateSessionForward)
	keys := [9]ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9}
	for idx, k := range keys {
		slotIdx := idx
		ui.Shortcut(ui.Cmd, k, func() {
			st := craftExt(s)
			if slotIdx < len(st.quickTargets) {
				target := st.quickTargets[slotIdx]
				if target != "" {
					s.switchSession(target)
					s.consoleSwitchView(cViewChat)
					macos.PerformHaptic(macos.HapticAlignment)
				}
			}
		})
	}
	if s.panel == nil {
		return
	}
	st := craftExt(s)
	root.OnKey(func(ev ui.KeyEvent) bool {
		if ev.Mods == ui.Cmd && !st.cmdHeldSig.Peek() {
			st.cmdHeldSig.Set(true)
		}
		return false
	}).OnKeyUp(func(ev ui.KeyEvent) bool {
		if ev.Mods&ui.Cmd == 0 && st.cmdHeldSig.Peek() {
			st.cmdHeldSig.Set(false)
		}
		return false
	})
}

// ==================== 4. EMERGENT "WORKING N" SIDEBAR LIVE SECTION ====================

func (s *Shell) collectWorkingSessions() []SessionRecord {
	var out []SessionRecord
	for _, r := range s.sess.records {
		if s.isSessionActivelyRunning(r.ID) {
			out = append(out, r)
		}
	}
	return out
}

func (s *Shell) isSessionActivelyRunning(sessID string) bool {
	if sessID == "" {
		return false
	}
	if sessID == s.activeSessID() && s.chat.running {
		return true
	}
	return s.isSessionRunningLocked(sessID)
}

// renderSubrailWorkingSection renders a live pinned "运行中 N" group at the top
// of the sidebar ONLY while 1+ sessions/Bots/Workbenches are actively working.
// It reports whether it drew anything.
func (s *Shell) renderSubrailWorkingSection() bool {
	working := s.collectWorkingSessions()
	if len(working) == 0 {
		return false
	}
	accent := s.consoleAccent()
	ui.Column().Key("c-sr-working-sec").Style(
		style.Padding(4, 4, 6, 4), style.Radius(14), style.Gap(2),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		staggeredSidebarRowMotion(0),
	).Children(func() {
		ui.Row().Style(style.Padding(3, 8), style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(theme.OkFg))
			ui.Text(fmt.Sprintf(s.tr("运行中 %d", "Working %d"), len(working))).Style(
				style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1),
			)
		})
		for i, rec := range working {
			rec := rec
			isAct := s.console.view == cViewChat && s.activeSessID() == rec.ID
			bg, fg := style.Transparent, theme.Ink
			if isAct {
				bg, fg = theme.SecContainer, theme.OnSecContainer
			}
			title := strings.TrimSpace(rec.Title)
			if title == "" || rec.IsMainBot() {
				title = s.settings.get().EffectiveAgentName()
			}
			row := ui.Row().Key("c-sr-wrk-" + rec.ID).Style(
				style.Height(30), style.Padding(0, 9), style.Radius(10), style.Gap(7), style.Align(style.Center),
				style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer),
				staggeredSidebarRowMotion(i),
			).Role(ui.RoleButton).Label(title).Children(func() {
				ico := lucide.MessageSquare()
				switch rec.Kind {
				case "workbench":
					ico = lucide.Folder()
				case "bot":
					ico = lucide.Bot()
				case "bot_group":
					ico = lucide.Users()
				}
				ui.Icon(ico).Style(style.FontSize(12.5), style.TextColor(accent.Primary), style.NoShrink(true))
				ui.Text(title).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(fg), style.Grow(1), style.SingleLine(true))
			}).OnClick(func() {
				s.switchSession(rec.ID)
				s.consoleSwitchView(cViewChat)
			})
			s.attachSidebarLamp("wrk:"+rec.ID, 10, row)
		}
	})
	return true
}

// ==================== 5. 3-STATE FLOATING SCROLL-TO-BOTTOM PILL ====================

// renderFloatingScrollPill renders Alma's emergent bottom-center scroll pill:
// invisible while at bottom; smoothly emerges when scrolled up > 28px showing:
//   - "跟随实时输出" while streaming
//   - "+N 条新消息" when unread messages arrived below
//   - compact 32x32 circular down-chevron when idle.
func (s *Shell) renderFloatingScrollPill(key string, scrollSt *ui.ScrollState, unread int, onJump func()) {
	if scrollSt == nil {
		return
	}
	busySig := s.streamBusySig()
	ui.Show(func() bool {
		maxY := scrollSt.MaxY()
		y := scrollSt.Y()
		return maxY > 24 && (maxY-y) > 36
	}, func() {
		ui.Row().Key(key + "-wrap").PassThrough(true).Style(
			style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(14),
			style.Justify(style.Center), style.ZIndex(28),
		).Children(func() {
			ui.Dynamic(func() {
				_ = busySig.Get()
				_ = s.themeSig().Get()
				isStreaming := s.chat.running
				label := ""
				switch {
				case isStreaming:
					label = s.tr("跟随实时输出", "Follow live reply")
				case unread > 0:
					label = fmt.Sprintf(s.tr("+%d 条新消息", "Jump to %d new"), unread)
				}
				isCircle := label == ""
				pill := ui.Row().Key(key).Role(ui.RoleButton).Label(s.tr("回到底部", "Scroll to bottom")).Style(
					style.Height(32),
					style.When(isCircle, style.Width(32), style.Justify(style.Center)),
					style.When(!isCircle, style.Padding(0, 12), style.Gap(5)),
					style.Radius(16), style.Align(style.Center),
					style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Shadow(theme.Elev2),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Pressed(style.Scale(0.93)),
					style.Cursor(style.CursorPointer),
					style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 8, Scale: 0.92})),
					style.Exit(style.Opacity(0), style.Pose(style.Transform{Y: 6, Scale: 0.94})),
					ui.Animate(&ui.Transition{
						Opacity:   true,
						Pose:      true,
						Animation: ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.CubicBezier(0.4, 0, 0.2, 1)},
					}),
				)
				pill.Children(func() {
					ui.Icon(lucide.ArrowDown()).Style(style.FontSize(13.5), style.TextColor(theme.Ink), style.NoShrink(true))
					if !isCircle {
						ui.Text(label).Style(style.FontSize(12), style.FontWeight(550), style.TextColor(theme.Ink), style.SingleLine(true))
					}
				}).OnClick(func() {
					macos.PerformHaptic(macos.HapticAlignment)
					if onJump != nil {
						onJump()
					}
				})
			})
		})
	})
}

// ==================== 6. WINDOWED MESSAGE VIRTUALIZATION & BITMAP TRIM ====================

// windowedChatMessages keeps long 100+ turn conversations smooth by mounting
// only the active tail window (expanding smoothly on demand) and trimming
// decoded offscreen thumbnail bitmaps outside the mounted window.
func (s *Shell) windowedChatMessages(sessID string, msgs []*message) (visible []*message, hiddenCount int, expand func()) {
	total := len(msgs)
	st := craftExt(s)
	capN := st.msgWindowCap[sessID]
	if capN <= 0 {
		capN = defaultChatWindowSize
	}
	if total <= capN {
		s.trimThumbnailsToMessages(msgs)
		return msgs, 0, nil
	}
	start := total - capN
	// Never split a user turn from its immediate following agent response.
	if start > 0 && msgs[start] != nil && msgs[start].role == roleAgent {
		start--
	}
	visible = msgs[start:]
	hiddenCount = start
	s.trimThumbnailsToMessages(visible)
	expand = func() {
		st.msgWindowCap[sessID] = capN + chatWindowStep
		s.invalidate()
	}
	return visible, hiddenCount, expand
}

func (s *Shell) trimThumbnailsToMessages(msgs []*message) {
	if s.thumbs == nil || len(msgs) == 0 {
		return
	}
	keep := make(map[string]bool, 16)
	for _, m := range msgs {
		if m == nil {
			continue
		}
		for _, p := range m.parts {
			if p.AssetID != "" {
				keep[p.AssetID] = true
			}
		}
	}
	s.thumbs.TrimOffscreen(keep, 28)
}

func (s *Shell) renderLoadEarlierMessagesPill(key string, hiddenCount int, expand func()) {
	if hiddenCount <= 0 || expand == nil {
		return
	}
	ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(2, 0, 6, 0)).Children(func() {
		ui.Row().Key(key).Role(ui.RoleButton).Style(
			style.Height(26), style.Padding(0, 12), style.Radius(999), style.Gap(5), style.Align(style.Center),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Children(func() {
			ui.Icon(lucide.ChevronUp()).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			ui.Text(fmt.Sprintf(s.tr("加载更早 %d 条消息", "Load %d earlier messages"), hiddenCount)).Style(
				style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2),
			)
		}).OnClick(expand)
	})
}

// ==================== 7. MINIMAP VELOCITY HAPTICS & 1S ASYNC AUTO-TITLE ====================

func (s *Shell) fireMinimapRatchetHaptic(turnIdx, totalTurns int) {
	if s == nil || s.panel == nil {
		return
	}
	st := craftExt(s)
	now := time.Now()
	if st.lastMinimapTurn == turnIdx {
		return
	}
	vel := float64(200)
	if !st.lastMinimapAt.IsZero() {
		dt := now.Sub(st.lastMinimapAt).Seconds()
		if dt > 0 {
			steps := math.Abs(float64(turnIdx - st.lastMinimapTurn))
			vel = (steps * 28.0) / dt
		}
	}
	st.lastMinimapTurn = turnIdx
	st.lastMinimapAt = now
	atEdge := turnIdx <= 1 || turnIdx >= totalTurns
	macos.RatchetHaptic(vel, atEdge)
}

// maybeAsyncAutoTitleSession generates a crisp 1-second session title via
// modelbroker.TierFast right as Turn 1 starts thinking, without waiting for a
// slow high-thinking main model turn to complete.
func (s *Shell) maybeAsyncAutoTitleSession(sessID, userPrompt string) {
	if s == nil || s.panel == nil || sessID == "" || sessID == mainSessionID {
		return
	}
	rec := s.sessionByID(sessID)
	if rec == nil || rec.IsMainBot() || rec.Kind == "bot" || rec.Kind == "bot_group" {
		return
	}
	curTitle := strings.TrimSpace(rec.Title)
	trimmedPrompt := strings.TrimSpace(userPrompt)
	if len([]rune(trimmedPrompt)) < 12 {
		return
	}
	// Only auto-title if session still has default/placeholder or raw truncated first prompt title.
	defaultPrefix := s.tr("新对话", "New Chat")
	isRawTrunc := curTitle == "" || strings.HasPrefix(curTitle, defaultPrefix) || strings.HasPrefix(trimmedPrompt, strings.TrimSuffix(curTitle, "…"))
	if !isRawTrunc {
		return
	}
	st := craftExt(s)
	craftMu.Lock()
	if st.autoTitled[sessID] {
		craftMu.Unlock()
		return
	}
	st.autoTitled[sessID] = true
	craftMu.Unlock()

	broker := s.ModelBroker()
	if broker == nil {
		return
	}
	sys := "Summarize the user's message into a concise 4-10 word title (6-14 Chinese chars if Chinese). Output ONLY the title text, no quotes, no punctuation."
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		resp, err := broker.Complete(ctx, modelbroker.Caller{
			ModuleID:        "builtin:autotitle",
			CallerKind:      "native",
			AllowedTiers:    []modelbroker.Tier{modelbroker.TierFast, modelbroker.TierDefault},
			MaxOutputTokens: 32,
		}, modelbroker.ChatRequest{
			Tier:            modelbroker.TierFast,
			System:          sys,
			Messages:        []modelbroker.Message{{Role: "user", Content: truncateRunes(trimmedPrompt, 360, "…")}},
			MaxOutputTokens: 32,
		})
		if err != nil {
			return
		}
		clean := strings.Trim(strings.TrimSpace(resp.Text), `"'“”‘’。！!？?. `)
		if idx := strings.IndexAny(clean, "\r\n"); idx > 0 {
			clean = strings.TrimSpace(clean[:idx])
		}
		if clean == "" || len([]rune(clean)) > 24 {
			return
		}
		s.onMain(func() {
			if r := s.sessionByID(sessID); r != nil {
				r.Title = clean
				s.saveSessions()
				s.invalidate()
			}
		})
	}()
}
