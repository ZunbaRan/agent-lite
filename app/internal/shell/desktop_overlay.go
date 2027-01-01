package shell

import (
	"context"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/macos"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

const (
	defaultDesktopGuideDuration = 15 * time.Second
	desktopGuideDoubleEscWindow = 550 * time.Millisecond

	stickerRestoreGlobalShortcut = "CmdOrCtrl+Shift+P"

	stickerMinOpacity     = 0.35
	stickerMaxOpacity     = 0.95
	stickerDefaultOpacity = 0.88
	stickerDefaultW       = 328
	stickerDefaultH       = 256
)

// DesktopGuideTarget describes a screen region to highlight with a transparent,
// click-through teaching ring without moving the user's cursor or stealing focus.
type DesktopGuideTarget struct {
	X, Y, W, H int
	Label      string
	Hint       string
	AppName    string
	Duration   time.Duration
}

// ReferenceSticker represents an always-on-top translucent floating reference
// note that can toggle mouse click-through and window opacity.
type ReferenceSticker struct {
	ID           string
	Title        string
	Body         string
	Opacity      float64
	ClickThrough bool
	CreatedAt    time.Time

	win        *mygo.Window
	opacitySig *ui.Signal[float64]
}

type desktopOverlayState struct {
	mu           sync.Mutex
	guide        *DesktopGuideTarget
	guideWin     *mygo.Window
	guideTimer   *time.Timer
	guideStopEsc func()
	guideGen     uint64
	lastEscAt    time.Time

	stickers      []*ReferenceSticker
	nextStickerID int

	shortcutMu                sync.Mutex
	stickerShortcutRegistered bool
	registerShortcutHook      func(acc string, fn func()) error
	unregisterShortcutHook    func(acc string)
	watchGlobalEscHook        func(fn func()) func()
}

var (
	desktopOverlayMu     sync.Mutex
	desktopOverlayStates = map[*Shell]*desktopOverlayState{}
)

func desktopOverlayExt(s *Shell) *desktopOverlayState {
	desktopOverlayMu.Lock()
	st, ok := desktopOverlayStates[s]
	if !ok {
		st = &desktopOverlayState{}
		desktopOverlayStates[s] = st
	}
	desktopOverlayMu.Unlock()
	return st
}

// computeDesktopGuideLayout calculates the frameless overlay window bounds and
// the target highlight rectangle's local coordinates inside that window.
func computeDesktopGuideLayout(t DesktopGuideTarget) (winBounds rect, ringX, ringY, ringW, ringH int) {
	const (
		padX      = 96
		padTop    = 56
		padBottom = 92
		minWinW   = 300
		minWinH   = 188
	)
	tw := max(24, t.W)
	th := max(24, t.H)

	w := max(minWinW, tw+2*padX)
	h := max(minWinH, th+padTop+padBottom)
	leftPad := (w - tw) / 2
	topPad := padTop

	winBounds = rect{
		X:      t.X - leftPad,
		Y:      t.Y - topPad,
		Width:  w,
		Height: h,
	}
	return winBounds, leftPad, topPad, tw, th
}

// ShowDesktopGuide displays a transparent, always-on-top, click-through
// teaching overlay around target without moving the user's cursor or stealing
// focus from the target app.
func (s *Shell) ShowDesktopGuide(target DesktopGuideTarget) {
	if s == nil {
		return
	}
	if target.W <= 0 {
		target.W = 88
	}
	if target.H <= 0 {
		target.H = 36
	}
	if target.Duration <= 0 {
		target.Duration = defaultDesktopGuideDuration
	}
	target.Label = strings.TrimSpace(target.Label)
	target.AppName = strings.TrimSpace(target.AppName)
	target.Hint = strings.TrimSpace(target.Hint)
	if target.Hint == "" {
		target.Hint = s.tr("点这里 · 双按 Esc 收起", "Click here · Press Esc twice to dismiss")
	}

	st := desktopOverlayExt(s)
	quitting := shellQuittingFlag(s)

	st.mu.Lock()
	oldTimer := st.guideTimer
	st.guideTimer = nil
	oldStopEsc := st.guideStopEsc
	st.guideStopEsc = nil
	st.guideGen++
	gen := st.guideGen
	copyTarget := target
	st.guide = &copyTarget
	st.lastEscAt = time.Time{}
	existingWin := st.guideWin
	escHook := st.watchGlobalEscHook

	// Auto-expire cleanly after Duration (default 15s).
	st.guideTimer = time.AfterFunc(target.Duration, func() {
		if quitting.Load() {
			return
		}
		s.onMain(func() {
			if quitting.Load() || s.quitting {
				return
			}
			st.mu.Lock()
			match := st.guideGen == gen && st.guide != nil
			st.mu.Unlock()
			if match {
				s.DismissDesktopGuide()
			}
		})
	})
	st.mu.Unlock()

	if oldTimer != nil {
		oldTimer.Stop()
	}
	if oldStopEsc != nil {
		oldStopEsc()
	}

	if s.panel != nil {
		bounds, _, _, _, _ := computeDesktopGuideLayout(copyTarget)
		win := existingWin
		if win == nil {
			created := mygo.NewWindow(mygo.WindowOptions{
				Title:             "Agent Lite Teaching Guide",
				Panel:             true,
				Hidden:            true,
				Frameless:         true,
				Transparent:       true,
				AlwaysOnTop:       true,
				SkipTaskbar:       true,
				DisableShadow:     true,
				DisableResize:     true,
				IgnoreMouseEvents: true,
				X:                 bounds.X,
				Y:                 bounds.Y,
				Width:             bounds.Width,
				Height:            bounds.Height,
				Content:           ui.View(s.desktopGuideView),
			})
			macos.DisableWindowAnimation(created.NativeHandle())
			var redundant *mygo.Window
			st.mu.Lock()
			if st.guideWin == nil {
				st.guideWin = created
				win = created
			} else {
				win = st.guideWin
				redundant = created
			}
			st.mu.Unlock()
			if redundant != nil {
				redundant.Destroy()
			}
		}
		st.mu.Lock()
		stillCurrent := st.guideGen == gen && st.guide != nil
		st.mu.Unlock()
		if stillCurrent && win != nil {
			win.SetBounds(bounds)
			win.SetIgnoreMouseEvents(true)
			macos.SetFloatLayer(win.NativeHandle())
			macos.SetWindowClickThrough(win.NativeHandle(), true)
			win.ShowInactive()
		}
	}

	if escHook != nil || s.panel != nil {
		escCb := func() {
			if quitting.Load() {
				return
			}
			s.onMain(func() {
				if quitting.Load() || s.quitting {
					return
				}
				s.handleDesktopGuideEscForGen(gen, time.Now())
			})
		}
		var stopEsc func()
		if escHook != nil {
			stopEsc = escHook(escCb)
		} else {
			stopEsc = macos.WatchGlobalEsc(escCb)
		}
		if stopEsc != nil {
			st.mu.Lock()
			if st.guideGen == gen && st.guide != nil {
				st.guideStopEsc = stopEsc
				st.mu.Unlock()
			} else {
				st.mu.Unlock()
				stopEsc()
			}
		}
	}
	s.invalidate()
}

// ShowDesktopGuideFromMCP adapts an MCP desktop_guide call onto the UI thread.
func (s *Shell) ShowDesktopGuideFromMCP(_ context.Context, req mcpserver.DesktopGuideRequest) error {
	if s == nil {
		return fmt.Errorf("shell unavailable")
	}
	dur := defaultDesktopGuideDuration
	if req.DurationSec > 0 {
		dur = time.Duration(min(120, req.DurationSec)) * time.Second
	}
	target := DesktopGuideTarget{
		X:        req.X,
		Y:        req.Y,
		W:        req.W,
		H:        req.H,
		Label:    req.Label,
		Hint:     req.Hint,
		AppName:  req.App,
		Duration: dur,
	}
	done := make(chan struct{})
	s.onMain(func() {
		s.ShowDesktopGuide(target)
		close(done)
	})
	<-done
	return nil
}

// DismissDesktopGuide hides and tears down any active teaching guide overlay.
func (s *Shell) DismissDesktopGuide() {
	if s == nil {
		return
	}
	st := desktopOverlayExt(s)
	st.mu.Lock()
	wasActive := st.guide != nil
	st.guide = nil
	st.lastEscAt = time.Time{}
	st.guideGen++
	if st.guideTimer != nil {
		st.guideTimer.Stop()
		st.guideTimer = nil
	}
	if st.guideStopEsc != nil {
		st.guideStopEsc()
		st.guideStopEsc = nil
	}
	win := st.guideWin
	st.mu.Unlock()
	if win != nil {
		win.Hide()
	}
	if wasActive {
		s.invalidate()
	}
}

// ActiveDesktopGuide returns a snapshot copy of the currently displayed
// teaching guide target, or nil when none is active.
func (s *Shell) ActiveDesktopGuide() *DesktopGuideTarget {
	if s == nil {
		return nil
	}
	st := desktopOverlayExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.guide == nil {
		return nil
	}
	cp := *st.guide
	return &cp
}

// handleDesktopGuideEsc tracks double-Esc presses within 550ms to dismiss an
// active teaching guide overlay. Returns true when the guide was dismissed.
func (s *Shell) handleDesktopGuideEsc(now time.Time) bool {
	return s.handleDesktopGuideEscForGen(0, now)
}

// handleDesktopGuideEscForGen validates guideGen before tracking a double-Esc
// dismissal so a queued Escape callback from an older guide can never arm or
// dismiss a newer replacement guide.
func (s *Shell) handleDesktopGuideEscForGen(gen uint64, now time.Time) bool {
	if s == nil {
		return false
	}
	st := desktopOverlayExt(s)
	st.mu.Lock()
	if st.guide == nil || (gen != 0 && st.guideGen != gen) {
		st.mu.Unlock()
		return false
	}
	if !st.lastEscAt.IsZero() && now.Sub(st.lastEscAt) <= desktopGuideDoubleEscWindow {
		st.mu.Unlock()
		s.DismissDesktopGuide()
		return true
	}
	st.lastEscAt = now
	st.mu.Unlock()
	return false
}

func (s *Shell) setWatchGlobalEscHook(fn func(func()) func()) {
	if s == nil {
		return
	}
	st := desktopOverlayExt(s)
	st.mu.Lock()
	st.watchGlobalEscHook = fn
	st.mu.Unlock()
}

// desktopGuideView renders the transparent breathing guide ring, directional
// arrow, and hint callout pill. Never starts idle animation loops headless.
func (s *Shell) desktopGuideView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))

	ui.Shortcut(0, ui.KeyEscape, func() {
		s.handleDesktopGuideEsc(time.Now())
	})

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).PassThrough(true).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			target := s.ActiveDesktopGuide()
			if target == nil {
				return
			}
			bounds, ringX, ringY, ringW, ringH := computeDesktopGuideLayout(*target)
			accent := s.consoleAccent()

			// Animated breathing pulse on live windows only (0 idle frames in headless tests).
			var pulseLoop *ui.Animated
			if s.panel != nil && !s.reduceMotion() {
				pulseLoop = ui.Loop(1350*time.Millisecond, ui.Bounce(ui.EaseInOut))
			}

			ui.Box().Key("dguide-canvas").Style(
				style.Position(style.Relative),
				style.Width(style.Fill), style.Height(style.Fill),
				style.Background(style.Transparent),
			).PassThrough(true).Children(func() {
				// Outer breathing halo around target bounds.
				halo := ui.Box().Key("dguide-halo").Style(
					style.Position(style.Absolute),
					style.Left(float32(ringX-6)), style.Top(float32(ringY-6)),
					style.Width(float32(ringW+12)), style.Height(float32(ringH+12)),
					style.Radius(14), style.Origin(0.5, 0.5),
					style.BorderWidth(3), style.BorderColor(accent.Primary.Alpha(0.45)),
					style.Background(accent.Primary.Alpha(0.08)),
				).PassThrough(true)
				if pulseLoop != nil {
					halo.Style(
						ui.LivePose(func() style.Transform {
							p := pulseLoop.Get()
							return style.Transform{Scale: 1.0 + 0.055*p}
						}),
						ui.LiveOpacity(ui.NewMemo(func() float32 {
							return 0.48 + 0.42*pulseLoop.Get()
						})),
					)
				}

				// Crisp inner ring locked precisely on the target control.
				ui.Box().Key("dguide-ring").Style(
					style.Position(style.Absolute),
					style.Left(float32(ringX-2)), style.Top(float32(ringY-2)),
					style.Width(float32(ringW+4)), style.Height(float32(ringH+4)),
					style.Radius(10),
					style.BorderWidth(2.5), style.BorderColor(accent.Primary),
					style.Background(style.Transparent),
				).PassThrough(true)

				// Directional arrow pointing cleanly into the top center of the target.
				arrowTop := max(6, ringY-30)
				arrowLeft := ringX + ringW/2 - 12
				arrowBox := ui.Box().Key("dguide-arrow").Style(
					style.Position(style.Absolute),
					style.Left(float32(arrowLeft)), style.Top(float32(arrowTop)),
					style.Width(24), style.Height(24), style.Radius(12),
					style.Background(accent.Primary), style.Shadow(theme.Elev2),
				).PassThrough(true)
				if pulseLoop != nil {
					arrowBox.Style(ui.LivePose(func() style.Transform {
						return style.Transform{Y: -4 * pulseLoop.Get()}
					}))
				}
				arrowBox.Children(func() {
					ui.Icon(lucide.ArrowDown()).Style(
						style.FontSize(13), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin),
					)
				})

				// High-contrast callout pill below the ring.
				calloutTop := ringY + ringH + 14
				if calloutTop > bounds.Height-62 {
					calloutTop = max(8, bounds.Height-62)
				}
				ui.Row().Key("dguide-callout-wrap").Style(
					style.Position(style.Absolute),
					style.Left(12), style.Right(12), style.Top(float32(calloutTop)),
					style.Justify(style.Center),
				).PassThrough(true).Children(func() {
					ui.Column().Key("dguide-callout").Style(
						style.Padding(8, 14), style.Radius(16), style.Gap(2),
						style.Background(theme.InvBg), style.Shadow(theme.Elev3),
						style.MaxWidth(float32(max(220, bounds.Width-28))),
					).PassThrough(true).Children(func() {
						if target.Label != "" || target.AppName != "" {
							title := target.Label
							if target.AppName != "" && title != "" {
								title = target.AppName + " · " + title
							} else if title == "" {
								title = target.AppName
							}
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								ui.Icon(lucide.MousePointerClick()).Style(style.FontSize(12), style.TextColor(accent.Primary), style.NoShrink(true))
								ui.Text(oneLine(title, 44)).Style(
									style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.InvFg), style.SingleLine(true),
								)
							})
						}
						ui.Text(target.Hint).Style(
							style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.InvFg.Alpha(0.84)), style.SingleLine(true),
						)
					})
				})
			})
		})
	})
}

// ==================== CLICK-THROUGH REFERENCE STICKERS ====================

func clampStickerOpacity(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return stickerDefaultOpacity
	}
	if v < stickerMinOpacity {
		return stickerMinOpacity
	}
	if v > stickerMaxOpacity {
		return stickerMaxOpacity
	}
	return math.Round(v*100) / 100
}

// PinReferenceSticker opens a compact floating translucent always-on-top
// reference sticker window with an opacity slider and mouse click-through toggle.
func (s *Shell) PinReferenceSticker(title, body string) *ReferenceSticker {
	if s == nil {
		return nil
	}
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
	if title == "" {
		title = s.tr("参考贴纸", "Reference Sticker")
	}
	if body == "" {
		body = title
	}

	st := desktopOverlayExt(s)
	st.mu.Lock()
	st.nextStickerID++
	id := fmt.Sprintf("sticker-%d", st.nextStickerID)
	stk := &ReferenceSticker{
		ID:           id,
		Title:        oneLine(title, 40),
		Body:         body,
		Opacity:      stickerDefaultOpacity,
		ClickThrough: false,
		CreatedAt:    time.Now(),
		opacitySig:   ui.NewSignal(stickerDefaultOpacity),
	}
	idx := len(st.stickers)
	st.stickers = append(st.stickers, stk)
	stkTitle := stk.Title
	stkOpacity := stk.Opacity
	st.mu.Unlock()

	if s.panel != nil {
		wa := mygo.Screen.PrimaryDisplay().WorkArea
		x := wa.X + wa.Width - stickerDefaultW - 36 - (idx%4)*24
		y := wa.Y + 64 + (idx%4)*28
		stkID := id
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:         stkTitle,
			Panel:         true,
			Hidden:        true,
			Frameless:     true,
			Transparent:   true,
			AlwaysOnTop:   true,
			SkipTaskbar:   true,
			DisableShadow: true,
			X:             x,
			Y:             y,
			Width:         stickerDefaultW,
			Height:        stickerDefaultH,
			MinWidth:      240,
			MinHeight:     160,
			Opacity:       stkOpacity,
			Content: ui.View(func() {
				s.stickerView(stkID)
			}),
		})
		win.OnClose(func(e *mygo.CloseEvent) {
			if s.quitting || s.isQuitting() {
				return
			}
			e.PreventDefault()
			s.CloseReferenceSticker(stkID)
		})
		macos.DisableWindowAnimation(win.NativeHandle())
		macos.SetFloatLayer(win.NativeHandle())

		st.mu.Lock()
		_, cur := s.findStickerLocked(st, stkID)
		if cur == nil {
			st.mu.Unlock()
			win.Destroy()
			return stk
		}
		cur.win = win
		curOpacity := cur.Opacity
		curCT := cur.ClickThrough
		st.mu.Unlock()

		win.SetOpacity(curOpacity)
		win.SetIgnoreMouseEvents(curCT)
		macos.SetWindowAlpha(win.NativeHandle(), curOpacity)
		macos.SetWindowClickThrough(win.NativeHandle(), curCT)
		win.ShowInactive()
	}

	s.toast(s.tr("已置顶为参考贴纸", "Pinned as floating reference sticker"))
	s.invalidate()
	return stk
}

// ReferenceStickers returns a shallow snapshot slice of currently open stickers.
func (s *Shell) ReferenceStickers() []*ReferenceSticker {
	if s == nil {
		return nil
	}
	st := desktopOverlayExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]*ReferenceSticker, len(st.stickers))
	copy(out, st.stickers)
	return out
}

// ClickThroughStickers returns all stickers currently in mouse click-through mode.
func (s *Shell) ClickThroughStickers() []*ReferenceSticker {
	if s == nil {
		return nil
	}
	st := desktopOverlayExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []*ReferenceSticker
	for _, stk := range st.stickers {
		if stk.ClickThrough {
			out = append(out, stk)
		}
	}
	return out
}

// HasClickThroughStickers reports whether at least one sticker has click-through enabled.
func (s *Shell) HasClickThroughStickers() bool {
	return len(s.ClickThroughStickers()) > 0
}

func (s *Shell) findStickerLocked(st *desktopOverlayState, id string) (int, *ReferenceSticker) {
	for i, stk := range st.stickers {
		if stk.ID == id {
			return i, stk
		}
	}
	return -1, nil
}

func (s *Shell) setStickerShortcutHooks(reg func(acc string, fn func()) error, unreg func(acc string)) {
	if s == nil {
		return
	}
	st := desktopOverlayExt(s)
	st.mu.Lock()
	st.registerShortcutHook = reg
	st.unregisterShortcutHook = unreg
	st.mu.Unlock()
}

func (s *Shell) isStickerRestoreShortcutRegistered() bool {
	if s == nil {
		return false
	}
	st := desktopOverlayExt(s)
	st.shortcutMu.Lock()
	defer st.shortcutMu.Unlock()
	return st.stickerShortcutRegistered
}

// syncStickerRestoreShortcut dynamically registers the global click-through
// restore shortcut ONLY when clickThroughCount transitions 0 -> 1, and
// immediately unregisters it when clickThroughCount returns to 0 so global
// Cmd/Ctrl+Shift+P is never hijacked while idle.
func (s *Shell) syncStickerRestoreShortcut() {
	if s == nil {
		return
	}
	st := desktopOverlayExt(s)
	st.shortcutMu.Lock()
	defer st.shortcutMu.Unlock()

	st.mu.Lock()
	wantActive := false
	for _, stk := range st.stickers {
		if stk.ClickThrough {
			wantActive = true
			break
		}
	}
	regHook := st.registerShortcutHook
	unregHook := st.unregisterShortcutHook
	st.mu.Unlock()

	if wantActive == st.stickerShortcutRegistered {
		return
	}
	if wantActive {
		if regHook != nil {
			if err := regHook(stickerRestoreGlobalShortcut, func() { s.RestoreAllClickThroughStickers() }); err == nil {
				st.stickerShortcutRegistered = true
			}
			return
		}
		if s.panel == nil {
			return
		}
		if err := mygo.GlobalShortcut.Register(stickerRestoreGlobalShortcut, func() { s.RestoreAllClickThroughStickers() }); err != nil {
			log.Printf("shortcut %s: %v", stickerRestoreGlobalShortcut, err)
			return
		}
		st.stickerShortcutRegistered = true
		return
	}
	if unregHook != nil {
		unregHook(stickerRestoreGlobalShortcut)
	} else if s.panel != nil {
		mygo.GlobalShortcut.Unregister(stickerRestoreGlobalShortcut)
	}
	st.stickerShortcutRegistered = false
}

// SetStickerClickThrough enables or disables OS mouse click-through on sticker id.
func (s *Shell) SetStickerClickThrough(id string, on bool) bool {
	if s == nil {
		return false
	}
	st := desktopOverlayExt(s)
	st.mu.Lock()
	_, stk := s.findStickerLocked(st, id)
	if stk == nil {
		st.mu.Unlock()
		return false
	}
	stk.ClickThrough = on
	win := stk.win
	st.mu.Unlock()

	if win != nil {
		win.SetIgnoreMouseEvents(on)
		macos.SetWindowClickThrough(win.NativeHandle(), on)
	}
	s.syncStickerRestoreShortcut()
	if on {
		s.toast(s.tr("贴纸已开启鼠标穿透 · ⌘⇧P 或从悬浮球恢复交互", "Sticker click-through enabled · ⌘⇧P or ball pill to restore"))
	} else {
		s.toast(s.tr("贴纸已恢复可交互", "Sticker interaction restored"))
	}
	s.invalidate()
	return true
}

// SetStickerOpacity adjusts a reference sticker's translucency within [0.35, 0.95].
func (s *Shell) SetStickerOpacity(id string, opacity float64) bool {
	if s == nil {
		return false
	}
	clamped := clampStickerOpacity(opacity)
	st := desktopOverlayExt(s)
	st.mu.Lock()
	_, stk := s.findStickerLocked(st, id)
	if stk == nil {
		st.mu.Unlock()
		return false
	}
	stk.Opacity = clamped
	win := stk.win
	sig := stk.opacitySig
	st.mu.Unlock()

	if sig != nil && math.Abs(sig.Peek()-clamped) > 0.001 {
		sig.Set(clamped)
	}
	if win != nil {
		win.SetOpacity(clamped)
		macos.SetWindowAlpha(win.NativeHandle(), clamped)
	}
	s.invalidate()
	return true
}

// RestoreAllClickThroughStickers disables click-through on every pass-through
// sticker so the user can move, edit opacity, copy, or close them again.
func (s *Shell) RestoreAllClickThroughStickers() int {
	if s == nil {
		return 0
	}
	st := desktopOverlayExt(s)
	st.mu.Lock()
	var restored []*mygo.Window
	for _, stk := range st.stickers {
		if stk.ClickThrough {
			stk.ClickThrough = false
			restored = append(restored, stk.win)
		}
	}
	st.mu.Unlock()
	for _, w := range restored {
		if w != nil {
			w.SetIgnoreMouseEvents(false)
			macos.SetWindowClickThrough(w.NativeHandle(), false)
		}
	}
	s.syncStickerRestoreShortcut()
	if len(restored) > 0 {
		s.toast(fmt.Sprintf(s.tr("已恢复 %d 张贴纸的鼠标交互", "Restored interaction for %d sticker(s)"), len(restored)))
		s.invalidate()
	}
	return len(restored)
}

// CloseReferenceSticker closes and removes a single reference sticker.
func (s *Shell) CloseReferenceSticker(id string) bool {
	if s == nil {
		return false
	}
	st := desktopOverlayExt(s)
	st.mu.Lock()
	idx, stk := s.findStickerLocked(st, id)
	if stk == nil {
		st.mu.Unlock()
		return false
	}
	st.stickers = append(st.stickers[:idx], st.stickers[idx+1:]...)
	win := stk.win
	stk.win = nil
	st.mu.Unlock()

	if win != nil {
		win.SetIgnoreMouseEvents(false)
		macos.SetWindowClickThrough(win.NativeHandle(), false)
		win.Destroy()
	}
	s.syncStickerRestoreShortcut()
	s.invalidate()
	return true
}

// CloseAllReferenceStickers closes every open reference sticker.
func (s *Shell) CloseAllReferenceStickers() {
	if s == nil {
		return
	}
	st := desktopOverlayExt(s)
	st.mu.Lock()
	old := st.stickers
	st.stickers = nil
	st.mu.Unlock()
	for _, stk := range old {
		if stk.win != nil {
			stk.win.SetIgnoreMouseEvents(false)
			macos.SetWindowClickThrough(stk.win.NativeHandle(), false)
			stk.win.Destroy()
		}
	}
	s.syncStickerRestoreShortcut()
	if len(old) > 0 {
		s.invalidate()
	}
}

func (s *Shell) cleanupDesktopOverlays() {
	if s == nil {
		return
	}
	s.DismissDesktopGuide()
	s.CloseAllReferenceStickers()
	s.syncStickerRestoreShortcut()
	st := desktopOverlayExt(s)
	st.mu.Lock()
	gw := st.guideWin
	st.guideWin = nil
	st.mu.Unlock()
	if gw != nil {
		gw.Destroy()
	}
}

// stickerView renders one floating translucent reference sticker window.
func (s *Shell) stickerView(id string) {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))

	ui.Shortcut(ui.Cmd|ui.Shift, ui.KeyP, func() {
		s.RestoreAllClickThroughStickers()
	})
	ui.Shortcut(0, ui.KeyEscape, func() {
		s.CloseReferenceSticker(id)
	})

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(8), style.Background(style.Transparent)).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			st := desktopOverlayExt(s)
			st.mu.Lock()
			_, stk := s.findStickerLocked(st, id)
			var snap ReferenceSticker
			var opSig *ui.Signal[float64]
			if stk != nil {
				snap = *stk
				opSig = stk.opacitySig
			}
			st.mu.Unlock()
			if stk == nil {
				return
			}
			accent := s.consoleAccent()
			bdCol := theme.Outline
			if snap.ClickThrough {
				bdCol = accent.Primary.Alpha(0.7)
			}

			ui.Column().Key("stk-card-"+id).Style(
				style.Width(style.Fill), style.Height(style.Fill),
				style.Radius(18), style.Overflow(style.Clip),
				style.Background(theme.SurfaceLowest.Alpha(float32(snap.Opacity))),
				style.BorderWidth(1.5), style.BorderColor(bdCol),
				style.Shadow(theme.Elev2),
			).Children(func() {
				// Draggable top bar.
				ui.Row().Key("stk-hdr").Style(
					style.Padding(8, 10, 6, 12), style.Gap(6), style.Align(style.Center),
					style.Background(theme.SurfaceContainer.Alpha(0.6)),
				).DragWindow().Children(func() {
					ui.Icon(lucide.Pin()).Style(style.FontSize(12), style.TextColor(accent.Primary), style.NoShrink(true))
					ui.Text(snap.Title).Style(
						style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink),
						style.SingleLine(true), style.Grow(1), style.MinWidth(0),
					)
					ctLabel := s.tr("开启鼠标穿透", "Click-Through")
					ctBg, ctFg := theme.SecContainer, theme.OnSecContainer
					if snap.ClickThrough {
						ctLabel = s.tr("穿透中", "Pass-Through")
						ctBg, ctFg = accent.Primary, accent.OnPrimary
					}
					ui.Row().Key("stk-ct-toggle").Style(
						style.Padding(3, 8), style.Radius(999), style.Gap(4), style.Align(style.Center),
						style.Background(ctBg), style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(ctLabel).Tooltip(s.tr("点击穿透到下方应用（⌘⇧P 恢复交互）", "Let clicks pass through to underlying app (⌘⇧P to restore)")).Children(func() {
						if snap.ClickThrough {
							ui.Icon(lucide.EyeOff()).Style(style.FontSize(11), style.TextColor(ctFg))
						} else {
							ui.Icon(lucide.Eye()).Style(style.FontSize(11), style.TextColor(ctFg))
						}
						ui.Text(ctLabel).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(ctFg), style.SingleLine(true))
					}).OnClick(func() {
						s.SetStickerClickThrough(id, !snap.ClickThrough)
					})
					iconBtn("stk-copy", s.tr("复制贴纸内容", "Copy sticker"), iconCopy, iconStyle{size: 22, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 11}).OnClick(func() {
						s.copyText(snap.Body)
						s.toast(s.tr("已复制贴纸内容", "Copied sticker"))
					})
					iconBtn("stk-close", s.tr("关闭贴纸", "Close sticker"), iconClose, iconStyle{size: 22, fg: theme.Ink3, hover: theme.SurfaceHigh, turn: 90, iconPx: 11}).OnClick(func() {
						s.CloseReferenceSticker(id)
					})
				})

				// Opacity control strip (0.35 .. 0.95).
				ui.Row().Key("stk-op-row").Style(
					style.Padding(5, 12), style.Gap(8), style.Align(style.Center),
					style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
				).Children(func() {
					ui.Text(s.tr("透明度", "Opacity")).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.NoShrink(true))
					if opSig != nil {
						ui.Slider(opSig, stickerMinOpacity, stickerMaxOpacity).Key("stk-op-slider").
							Label(s.tr("贴纸透明度", "Sticker opacity")).
							Style(style.Grow(1), style.MinWidth(80), style.Height(18)).
							OnChange(func() {
								s.SetStickerOpacity(id, opSig.Peek())
							})
					}
					ui.Text(fmt.Sprintf("%d%%", int(math.Round(snap.Opacity*100)))).Style(
						style.Font(mono), style.FontSize(10.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.NoShrink(true),
					)
				})

				// Reference body.
				ui.ScrollView().Key("stk-body-sv").Style(style.Grow(1), style.MinHeight(0), style.Padding(10, 12)).Children(func() {
					txt := ui.Text(snap.Body).Style(style.FontSize(12.5), style.LineHeight(1.55), style.TextColor(theme.Ink))
					if !snap.ClickThrough {
						txt.Selectable()
					}
				})

				if snap.ClickThrough {
					ui.Row().Key("stk-ct-banner").Style(
						style.Padding(4, 12), style.Align(style.Center), style.Justify(style.Center),
						style.Background(accent.Container.Alpha(0.75)),
					).Children(func() {
						ui.Text(s.tr("鼠标穿透中 · 按 ⌘⇧P 或点悬浮球恢复", "Click-through active · Press ⌘⇧P to restore")).Style(
							style.FontSize(10.5), style.FontWeight(500), style.TextColor(accent.OnContainer), style.SingleLine(true),
						)
					})
				}
			})
		})
	})
}

// liteStickerRestorePill renders an interactive Quiet-M3E pill whenever one or
// more reference stickers are in click-through mode so the user can immediately
// restore interaction or close them.
func (s *Shell) liteStickerRestorePill() {
	ct := s.ClickThroughStickers()
	if len(ct) == 0 {
		return
	}
	accent := s.consoleAccent()
	ui.Row().Key("lite-sticker-restore-pill").Style(
		style.AlignSelf(style.End), style.Gap(7), style.Align(style.Center),
		style.Padding(5, 8, 5, 11), style.Radius(999),
		style.Background(theme.SurfaceLowest),
		style.BorderWidth(1), style.BorderColor(accent.Primary.Alpha(0.45)),
		style.Shadow(theme.Elev2),
	).Children(func() {
		ui.Icon(lucide.Pin()).Style(style.FontSize(12), style.TextColor(accent.Primary), style.NoShrink(true))
		ui.Text(fmt.Sprintf(s.tr("%d 张穿透贴纸", "%d click-through sticker(s)"), len(ct))).Style(
			style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true),
		)
		ui.Box().Key("lite-sticker-restore-btn").Style(
			style.Padding(3, 9), style.Radius(999), style.Background(accent.Primary),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("恢复贴纸交互", "Restore Stickers")).Children(func() {
			ui.Text(s.tr("恢复交互", "Restore")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnPrimary), style.SingleLine(true))
		}).OnClick(func() {
			s.RestoreAllClickThroughStickers()
		})
		iconBtn("lite-sticker-close-all", s.tr("关闭全部贴纸", "Close all stickers"), iconClose, iconStyle{size: 20, fg: theme.Ink3, hover: theme.SurfaceHigh, turn: 90, iconPx: 10}).OnClick(func() {
			s.CloseAllReferenceStickers()
		})
	})
}
