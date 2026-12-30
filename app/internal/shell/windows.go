package shell

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"os"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/macos"
	"agentlite/internal/theme"
)

// The ball is 60 across, as the prototype's; its window leaves room
// around it for the hover swell, the badge and the waves of a pulse.
const (
	ballSize = 60
	ballPad  = 16
	ballWin  = ballSize + 2*ballPad
)

// Run creates the windows, the tray and the shortcut, and starts the
// background loops. Call it from mygo.App.WhenReady.
func (s *Shell) Run() {
	s.panel = mygo.NewWindow(mygo.WindowOptions{
		Title: "Agent Lite", Panel: true, Hidden: true, Frameless: true, Transparent: true,
		DisableShadow: true, Width: panelW + 2*panelPad, Height: panelH + panelChipsH + 2*panelPad,
		MinWidth: 340 + 2*panelPad, MinHeight: 380 + panelChipsH + 2*panelPad,
		Page:     mygo.PageOptions{DevTools: mygo.DevToolsEnabled},
		StateKey: "panel", Content: ui.View(s.PanelView),
	})
	// Quitting closes every window: let it. Otherwise closing hides.
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) {
		s.quitting = true
		s.closeAllSessionRuntimes()
	})
	// Clicking the macOS Dock icon (applicationShouldHandleReopen:) or opening
	// the app again brings forward the active surface or opens Console.
	mygo.App.OnActivate(func(hasVisibleWindows bool) { s.handleDockActivate(hasVisibleWindows) })
	mygo.App.OnSecondInstance(func([]string, string) { s.handleDockActivate(false) })
	s.setUpDock()
	s.panel.OnClose(func(e *mygo.CloseEvent) {
		if s.quitting {
			return
		}
		e.PreventDefault()
		s.hidePanel()
	})
	s.panel.OnBlur(s.blurred)
	s.panel.OnFileDrop(func(e *mygo.FileDropEvent) {
		if e != nil {
			s.handleWindowFileDrop(e.Paths, "panel")
		}
	})

	s.setUpTray()
	s.registerShortcut()
	s.syncAllWindowVibrancy()
	s.syncDoubleTapCmdWatcher()
	if s.settings.get().Ball {
		s.showBall()
	}
	go s.eventLoop()
	s.watchApps()
	s.watchBallHover()
	go s.scheduler()
	s.startClipWatch()
	s.data.OnChange(func(string) {
		if s.panel != nil {
			s.panel.Update(s.refreshBadge)
		}
	})
	s.refreshBadge()
	macos.RefreshNotificationsGranted()
	s.startAutoUpdateCheck()
	s.startAutoDetectLocalACP()
	s.initA2A()
	s.initFeishuBridge()
	s.initTelegramBridge()
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		s.stopDoubleTapCmdWatcher()
		s.stopFeishuBridge()
		s.stopTelegramBridge()
		s.stopA2A()
	})

	if os.Getenv("AGENT_LITE_CONSOLE") == "1" {
		s.ShowConsole("startup-env")
	} else if s.needsSetup() {
		s.settings.update(func(x *Settings) { x.Onboarded = true })
		s.showPanel("first-run")
	} else if !s.settings.get().Onboarded {
		s.settings.update(func(x *Settings) { x.Onboarded = true })
		s.showMain("first-run")
	} else if s.settings.get().Mode == ModeConsole {
		s.ShowConsole("startup")
	}
	s.demo()
}

// eventLoop moves agent events onto the main thread.
// applyEvent / applySessionEvent own fine-grained invalidation so streaming
// TextDelta / ThinkDelta / Console show_chips never trigger full-window rebuilds.
func (s *Shell) eventLoop() {
	for e := range s.backend.Events() {
		e := e
		s.panel.Update(func() {
			if s.backendFactory != nil {
				s.applySessionEvent(mainSessionID, e)
			} else {
				s.applyEvent(e)
			}
		})
	}
}

// panelShowing reports whether the main Chat panel is currently open on the desktop.
func (s *Shell) panelShowing() bool {
	if s.panel != nil {
		return s.panel.IsVisible() && !s.panelClosing
	}
	return s.panelOpen
}

// showPanel shows the panel: under the tray icon, next to the ball, or on
// the display with the pointer. The main Chat panel behaves like a persistent
// desktop App card — it never auto-hides on blur, and only closes or stows on
// explicit user action.
func (s *Shell) showPanel(source string) {
	s.panelOpen = true
	s.panelStowed = false
	if s.panel == nil {
		s.updateDock()
		return
	}
	wasOpen := s.panel.IsVisible() && !s.panelClosing
	s.panelClosing = false
	s.panelGen++
	if !wasOpen {
		s.panelSource = source
		s.chat.sugClosed = false
		s.panelRun++
		s.replay("p:open:")
		s.placePanel(source)
		s.data.Reminders.MarkSeen()
		s.rankChips()
		s.maybeBrief()
		s.usage.log("panel_open", map[string]any{"source": source})
	}
	s.focusInput = true
	s.panel.Show()
	macos.SetFloatLayer(s.panel.NativeHandle())
	s.invalidate()
	if !wasOpen {
		for i, ch := range s.chat.chips {
			s.usage.log("chip_shown", map[string]any{"id": ch.ID, "source": "ranker", "rank": i})
		}
	}
	if s.liteVisible() {
		s.lite.closing = false
		s.lite.hidden = true
		s.lite.gen++
		s.lite.win.Hide()
	}
	// Tidy keeps the cards left of the panel; the dock comes back to the
	// middle.
	if len(s.frags.open) > 0 {
		s.arrange()
	} else {
		s.updateDock()
	}
	s.updateChips()
	s.refreshBadge()
	if !wasOpen && len(s.chat.msgs) == 0 {
		s.maybeProactiveOnOpen()
	}
}

// placePanel puts the panel where the prototype has it: the top-right
// of the display, 12 under the menu bar and 20 from the edge, with the
// chips under it. From the ball, the display is the ball's; from the tray,
// the tray's; otherwise the one with the pointer.
func (s *Shell) placePanel(source string) {
	var d mygo.Display
	switch {
	case source == "tray" && s.tray != nil:
		d = mygo.Screen.DisplayMatching(s.tray.Bounds())
	case source == "ball" && s.ball != nil:
		d = mygo.Screen.DisplayMatching(s.ballDisc())
	default:
		d = mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint())
	}
	w := d.WorkArea
	pw := s.panelCardW()
	ph := s.panelCardH()
	if maxH := w.Height - panelChipsH - 2*panelPad - 12; maxH >= 420 && ph > maxH {
		ph = maxH
		s.panelCurH = ph
	}
	s.panel.SetBounds(rect{
		X:      w.X + w.Width - 20 - pw - panelPad,
		Y:      max(w.Y, w.Y+12-panelPad),
		Width:  pw + 2*panelPad,
		Height: ph + panelChipsH + 2*panelPad,
	})
}

func clamp(v, lo, hi int) int {
	if hi < lo {
		return lo
	}
	return max(lo, min(v, hi))
}

func (s *Shell) hidePanel() {
	s.hidePanelInternal(false)
}

// stowPanel tucks the main Chat panel away like any other desktop App card;
// clicking Restore on the Dock or Shelf brings it right back.
func (s *Shell) stowPanel() {
	if !s.panelShowing() {
		return
	}
	s.hidePanelInternal(true)
}

func (s *Shell) hidePanelInternal(stowing bool) {
	// A confirm waiting for an answer keeps the panel up.
	if s.pendingConfirm() {
		return
	}
	s.panelOpen = false
	s.panelStowed = stowing
	if s.panel == nil || !s.panel.IsVisible() || s.panelClosing {
		s.updateDock()
		return
	}
	// Smoothly fade & shrink the panel and its chips together before hiding
	// so the backing store ends transparent and exit feels tactile.
	s.panelClosing = true
	s.panelGen++
	s.panelRun++
	gen := s.panelGen
	s.invalidate()
	s.hideChipsAnimated()
	s.updateDock()
	go func() {
		time.Sleep(265 * time.Millisecond)
		mygo.RunOnMain(func() {
			if s.panel != nil && s.panelClosing && s.panelGen == gen {
				s.panelClosing = false
				s.panel.Hide()
				s.updateChips()
				s.updateDock()
			}
		})
	}()
}

func (s *Shell) togglePanel(source string) {
	if s.panelShowing() {
		s.hidePanel()
		return
	}
	s.showPanel(source)
}

// blurred hides the Lite capsule when the user clicks outside and no turn is
// actively running. The main Chat panel NEVER auto-hides on blur — like all
// other App cards, it stays on screen until the user explicitly closes or stows it.
func (s *Shell) blurred() {
	s.lastBlur = time.Now()
	if s.panel == nil {
		return
	}
	go func() {
		time.Sleep(120 * time.Millisecond)
		s.panel.Update(func() {
			if s.pickingAttachments {
				return
			}
			own := []*mygo.Window{s.panel, s.lite.win, s.ball, s.dock, s.shelf, s.chipsWin, s.manage, s.petals, s.hintW, s.board.win, s.side.win, s.console.win}
			for _, w := range s.pileWs {
				own = append(own, w)
			}
			for _, w := range own {
				if w != nil && w.IsFocused() {
					return
				}
			}
			for _, f := range s.frags.open {
				if f.win != nil && f.win.IsFocused() {
					return
				}
			}
			// Ignore transient focus handoff right after Console -> Lite mode switch.
			if time.Since(s.console.lastModeSwitchAt) < 700*time.Millisecond {
				return
			}
			// Outside click / app switch: collapse only the Lite input bar when
			// reply bubbles are visible or streaming so the user never loses replies.
			s.dismissLiteOnOutsideClick()
		})
	}()
}

// ---------- tray ----------

func (s *Shell) setUpTray() {
	tray, err := mygo.NewTray(mygo.TrayOptions{Icon: trayIcon(), IconIsTemplate: true, ToolTip: "Agent Lite"})
	if err != nil {
		log.Printf("no tray icon: %v", err)
		return
	}
	s.tray = tray
	tray.OnClick(func() { s.toggleMain("tray") })
	tray.OnRightClick(func() {
		tray.SetMenu(s.trayMenu())
		tray.PopUpMenu()
	})
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) { tray.Destroy() })
}

func (s *Shell) trayMenu() *mygo.Menu {
	st := s.settings.get()
	paused := st.clipPaused(s.data.Now())
	pauseLabel := "Pause Clipboard History for 1 Hour"
	if paused {
		pauseLabel = "Resume Clipboard History"
	}
	cards := []*mygo.MenuItem{}
	if n := s.dockWindowCount(); n > 0 {
		if k := s.stowedCount(); k > 0 {
			cards = append(cards, &mygo.MenuItem{Label: fmt.Sprintf("Restore %d Cards", k), Click: func(*mygo.MenuItem, *mygo.Window) { s.restoreAll() }})
		} else {
			cards = append(cards, &mygo.MenuItem{Label: "Stow All Cards", Click: func(*mygo.MenuItem, *mygo.Window) { s.stowAll() }})
		}
		cards = append(cards, &mygo.MenuItem{Label: "Close All Cards", Click: func(*mygo.MenuItem, *mygo.Window) { s.closeAllCards() }}, mygo.Separator())
	}
	items := []*mygo.MenuItem{
		{Label: s.tr("打开控制台 (Board)", "Open Board"), Click: func(*mygo.MenuItem, *mygo.Window) { _ = s.SwitchMode(ModeBoard, "tray") }},
		{Label: s.tr("探索 (⌘K)", "Explore (⌘K)"), Click: func(*mygo.MenuItem, *mygo.Window) { s.openExplore() }},
		{Label: "Open Chat", Accelerator: s.shortcut, Click: func(*mygo.MenuItem, *mygo.Window) { _ = s.SwitchMode(ModeChat, "tray") }},
		{Label: "Open Lite", Accelerator: s.liteShortcut, Click: func(*mygo.MenuItem, *mygo.Window) { _ = s.SwitchMode(ModeLite, "tray") }},
		{Label: "New Chat", Click: func(*mygo.MenuItem, *mygo.Window) { s.newChat(); s.showMain("tray") }},
		{Label: "Lite Mode", Type: mygo.MenuItemCheckbox, Checked: st.Mode == ModeLite, Click: func(it *mygo.MenuItem, _ *mygo.Window) { s.setMode(it.Checked) }},
		mygo.Separator(),
	}
	items = append(items, cards...)
	bgLabel := "Background Tasks"
	if n := s.runningBGCount(); n > 0 {
		bgLabel = fmt.Sprintf("Background Tasks (%d running)", n)
	}
	return mygo.NewMenu(append(items, []*mygo.MenuItem{
		{Label: bgLabel, Click: func(*mygo.MenuItem, *mygo.Window) { s.openFragment("builtin:tasks", nil, "tray") }},
		{Label: "Clipboard History", Click: func(*mygo.MenuItem, *mygo.Window) { s.openFragment("clip:history", nil, "tray") }},
		{Label: pauseLabel, Click: func(*mygo.MenuItem, *mygo.Window) { s.setClipPaused(!paused, time.Hour) }},
		mygo.Separator(),
		{Label: "Floating Ball", Type: mygo.MenuItemCheckbox, Checked: st.Ball, Click: func(it *mygo.MenuItem, _ *mygo.Window) { s.setBall(it.Checked) }},
		{Label: s.tr("显示程序坞图标", "Show Dock Icon"), Type: mygo.MenuItemCheckbox, Checked: st.EffectiveDockIcon(), Click: func(it *mygo.MenuItem, _ *mygo.Window) { s.SetDockIcon(it.Checked) }},
		{Label: "Settings…", Click: func(*mygo.MenuItem, *mygo.Window) { s.openFragment("builtin:settings", nil, "tray") }},
		mygo.Separator(),
		{Role: mygo.RoleQuit},
	}...))
}

// setMode chooses what the ball and tray open.
func (s *Shell) setMode(lite bool) {
	mode := ModePanel
	if lite {
		mode = ModeLite
	}
	s.settings.update(func(x *Settings) { x.Mode = mode })
	s.usage.log("mode", map[string]any{"mode": mode})
	if lite && s.panel != nil && s.panel.IsVisible() {
		_ = s.SwitchMode(ModeLite, "mode")
	}
}

// refreshBadge shows due reminders plus overdue todos on the tray, Dock icon and ball.
func (s *Shell) refreshBadge() {
	n := s.badgeCount()
	if s.tray != nil {
		if n > 0 {
			s.tray.SetTitle(fmt.Sprint(n))
		} else {
			s.tray.SetTitle("")
		}
	}
	if s.panel != nil {
		if s.settings != nil && s.settings.get().EffectiveDockIcon() {
			mygo.App.SetBadgeCount(n)
		} else {
			mygo.App.SetBadgeCount(0)
		}
	}
	if s.ball != nil {
		s.invalidate()
	}
}

// ---------- macOS Dock ----------

// DockActivationPolicy maps the Dock icon preference to a macOS activation policy.
func DockActivationPolicy(show bool) mygo.ActivationPolicy {
	if show {
		return mygo.ActivationPolicyRegular
	}
	return mygo.ActivationPolicyAccessory
}

func (s *Shell) setUpDock() {
	if s.panel == nil {
		return
	}
	on := s.settings.get().EffectiveDockIcon()
	want := DockActivationPolicy(on)
	if mygo.App.ActivationPolicy() != want {
		mygo.App.SetActivationPolicy(want)
	}
	if on {
		s.refreshDockMenu()
	}
}

func (s *Shell) refreshDockMenu() {
	if s.panel == nil {
		return
	}
	mygo.App.Dock.SetMenu(s.dockMenu())
}

func (s *Shell) dockMenu() *mygo.Menu {
	return mygo.NewMenu([]*mygo.MenuItem{
		{Label: s.tr("打开控制台 (Board)", "Open Board"), Click: func(*mygo.MenuItem, *mygo.Window) { _ = s.SwitchMode(ModeBoard, "dock-menu") }},
		{Label: s.tr("打开轻浮窗 (Lite)", "Open Lite"), Click: func(*mygo.MenuItem, *mygo.Window) { _ = s.SwitchMode(ModeLite, "dock-menu") }},
		{Label: s.tr("打开悬浮对话 (Chat)", "Open Chat"), Click: func(*mygo.MenuItem, *mygo.Window) { _ = s.SwitchMode(ModeChat, "dock-menu") }},
		mygo.Separator(),
		{Label: s.tr("新建对话", "New Chat"), Click: func(*mygo.MenuItem, *mygo.Window) { s.newChat(); s.handleDockActivate(false) }},
	})
}

// SetDockIcon persists and applies the macOS Dock icon visibility preference
// at runtime, switching between ActivationPolicyRegular and ActivationPolicyAccessory.
func (s *Shell) SetDockIcon(on bool) {
	v := on
	s.settings.update(func(x *Settings) { x.DockIcon = &v })
	if s.panel != nil {
		if on {
			mygo.App.Dock.Show()
			s.refreshDockMenu()
		} else {
			mygo.App.Dock.Hide()
		}
		s.refreshBadge()
	}
	s.usage.log("dock_icon_toggle", map[string]any{"on": on})
	s.invalidate()
}

// handleDockActivate handles macOS Dock icon clicks and app reopen events
// (applicationShouldHandleReopen:hasVisibleWindows:). Even when the floating
// ball keeps hasVisibleWindows true, clicking the Dock icon focuses whichever
// main window is visible, or opens Console (or setup/Panel) when none are open.
func (s *Shell) handleDockActivate(_ bool) {
	if s.quitting {
		return
	}
	if s.panel != nil && mygo.App.IsHidden() {
		mygo.App.Show()
	}
	if s.needsSetup() {
		s.showPanel("dock")
		if s.panel != nil {
			s.panel.Focus()
			mygo.App.Focus()
		}
		return
	}
	switch {
	case s.IsConsoleVisible():
		s.ShowConsole("dock")
	case s.panelShowing():
		s.showPanel("dock")
		if s.panel != nil {
			s.panel.Focus()
			mygo.App.Focus()
		}
	case s.liteVisible():
		s.showLite("dock")
		if s.lite.win != nil {
			s.lite.win.Focus()
		}
		if s.panel != nil {
			mygo.App.Focus()
		}
	default:
		if s.settings != nil && s.settings.get().Mode == ModePanel {
			s.showPanel("dock")
			if s.panel != nil {
				s.panel.Focus()
				mygo.App.Focus()
			}
			return
		}
		s.ShowConsole("dock")
	}
}

func (s *Shell) badgeCount() int {
	return len(s.data.Reminders.Unseen()) + len(s.data.Todos.List(apps.FilterOverdue))
}

// trayIcon draws the brand mark's silhouette, black on transparent for
// macOS to tint (a template image): 18pt at 2x, 4x4 samples a pixel. The
// mark's sides lie on whole pixels, so its straight edges stay sharp.
func trayIcon() []byte {
	const (
		size  = 36
		inset = 2
		sub   = 4
	)
	leaves := theme.MarkOutline(inset, inset, size-2*inset, 3)
	// inside is the even-odd rule; the leaves never overlap.
	inside := func(x, y float32) bool {
		in := false
		for _, leaf := range leaves {
			q := leaf[len(leaf)-1]
			for _, p := range leaf {
				if (p[1] > y) != (q[1] > y) && x < p[0]+(q[0]-p[0])*(y-p[1])/(q[1]-p[1]) {
					in = !in
				}
				q = p
			}
		}
		return in
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := range size {
		for x := range size {
			hits := 0
			for sy := range sub {
				for sx := range sub {
					if inside(float32(x)+(float32(sx)+0.5)/sub, float32(y)+(float32(sy)+0.5)/sub) {
						hits++
					}
				}
			}
			if hits > 0 {
				img.SetNRGBA(x, y, color.NRGBA{A: uint8(hits * 255 / (sub * sub))})
			}
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

// ---------- shortcut ----------

func (s *Shell) registerShortcut() {
	want := s.settings.get().Shortcut
	for _, acc := range []string{want, DefaultShortcut, "CmdOrCtrl+Alt+Shift+Space"} {
		if acc == "" {
			continue
		}
		if err := mygo.GlobalShortcut.Register(acc, func() { s.togglePanel("shortcut") }); err == nil {
			s.shortcut, s.shortcutErr = acc, ""
			break
		} else {
			s.shortcutErr = err.Error()
			log.Printf("shortcut %s: %v", acc, err)
		}
	}
	// Option-Space opens Lite mode, whatever the mode setting says.
	if err := mygo.GlobalShortcut.Register(LiteShortcut, func() { s.toggleLite("shortcut") }); err == nil {
		s.liteShortcut = LiteShortcut
	} else {
		log.Printf("shortcut %s: %v", LiteShortcut, err)
	}
}

// ---------- floating ball ----------

func (s *Shell) showBall() {
	if s.ball != nil {
		s.ball.Show()
		return
	}
	s.ball = mygo.NewWindow(mygo.WindowOptions{
		Title: "Agent Lite Ball", Frameless: true, Transparent: true, AlwaysOnTop: true, SkipTaskbar: true,
		DisableResize: true, DisableShadow: true, Width: ballWin, Height: ballWin, Hidden: true,
		Content: ui.View(s.ballView),
	})
	s.ball.SetVisibleOnAllWorkspaces(true)
	s.ball.SetPosition(s.ballPosition())
	// Where the user drags it, it stays (also across launches).
	s.ball.OnMove(func() {
		x, y := s.ball.Position()
		x, y = x+ballPad, y+ballPad // the disc's top-left
		if p := s.settings.get().BallPos; p == nil || p.X != x || p.Y != y {
			s.settings.update(func(st *Settings) { st.BallPos = &Point{x, y} })
		}
		if s.liteVisible() {
			s.placeLite()
		}
	})
	s.ballActiveAt = time.Now()
	s.ballDimmed = false
	s.ball.Show()
}

// ballPosition is the ball window's place: where the user left the ball,
// or the bottom-right corner of the main display, 30 from each edge (the
// prototype's place for it).
func (s *Shell) ballPosition() (int, int) {
	if p := s.settings.get().BallPos; p != nil {
		for _, d := range mygo.Screen.Displays() {
			w := d.WorkArea
			if p.X >= w.X-ballSize/2 && p.X <= w.X+w.Width-ballSize/2 && p.Y >= w.Y-ballSize/2 && p.Y <= w.Y+w.Height-ballSize/2 {
				return p.X - ballPad, p.Y - ballPad
			}
		}
	}
	w := mygo.Screen.PrimaryDisplay().WorkArea
	return w.X + w.Width - ballSize - 30 - ballPad, w.Y + w.Height - ballSize - 30 - ballPad
}

// ballDisc is the ball's disc on screen.
func (s *Shell) ballDisc() rect {
	b := s.ball.Bounds()
	return rect{X: b.X + ballPad, Y: b.Y + ballPad, Width: ballSize, Height: ballSize}
}

func (s *Shell) setBall(on bool) {
	s.settings.update(func(x *Settings) { x.Ball = on })
	if on {
		s.showBall()
	} else if s.ball != nil {
		s.ball.Hide()
	}
	s.usage.log("ball_toggle", map[string]any{"on": on})
}

// ballView is the prototype's ball: an ink disc with the brand mark. It
// swells and squares off when hovered, and the mark's leaves bloom; it
// wobbles and sends out two waves when a reminder fires; the badge counts
// what is due.
// While an agent works the activity orb takes the mark's place, and a running
// timer alone draws its countdown there.
func (s *Shell) ballView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		sessRunMemo := ui.NewMemo(func() bool {
			_ = s.revSig().Get()
			_ = s.anyActivitySig().Get()
			if _, ok := s.anySessionActivelyRunning(); ok {
				return true
			}
			_, finishing := s.anySessionOrbFinishing(time.Now())
			return finishing
		})
		// The mark's gap, which opens as the disc swells. It lives outside the
		// Dynamic, whose every run makes its elements anew, and only the mark
		// follows it.
		bloom := ui.AnimateTo(func() float32 {
			_ = s.revSig().Get()
			if s.ballIn {
				return 7
			}
			return 3
		}, curve(curveSpring, 550))
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			now := s.data.Now()
			running := s.data.Timers.Running()
			bgRun := s.runningBGCount()
			sessRun := sessRunMemo.Get()
			agentRun := sessRun || bgRun > 0
			activeCookie := agentRun || len(running) > 0
			hov := s.ballIn
			held := s.ballDragging
			r := float32(ballSize) / 2
			if hov && !held {
				r = ballSize * 0.4
			}
			targetOp := float32(1.0)
			if s.ballDimmed && !hov && !held && !activeCookie {
				targetOp = 0.38
			}

			orbSt := style.Of(
				style.Width(ballSize), style.Height(ballSize),
				style.Margin(style.AutoMargin), style.Cursor(style.CursorPointer),
				style.Origin(0.5, 0.5),
				style.Opacity(targetOp),
				style.Hover(style.Scale(1.1), style.Radius(ballSize*0.4)),
				style.Pressed(style.Scale(0.9)),
				ui.Animate(&ui.Transition{Pose: true, Opacity: true, Radius: true, Colors: true, Animation: curve(curveSpring, 550)}),
			)
			if activeCookie {
				// The activity orb brings its own disc.
				orbSt = style.Of(orbSt, style.Background(style.Transparent))
			} else {
				orbBg := theme.PureInk
				if theme.IsDark() {
					orbBg = theme.SurfaceContainer
				}
				orbSt = style.Of(orbSt,
					style.Radius(r),
					style.Background(orbBg),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Shadow(theme.Elev2),
				)
			}

			orb := ui.Box().Key("orb").Style(orbSt).
				Label(s.tr("打开 Agent Lite · 悬停查看更多 · 拖拽移动", "Open Agent Lite. Hover for more · Drag to move")).
				Role(ui.RoleButton)

			// Pointer-captured press & drag: lets the user move the ball anywhere on
			// screen while distinguishing drags from clicks cleanly.
			orb.OnPointer(func(ev ui.PointerEvent) {
				switch ev.Kind {
				case ui.PointerPress:
					s.ballClickAt = time.Now()
					s.ballActiveAt = time.Now()
					s.ballDimmed = false
					s.ballHoverSince = time.Time{}
					if s.ball != nil && s.panel != nil {
						p := mygo.Screen.CursorScreenPoint()
						x, y := s.ball.Position()
						s.ballDragging = true
						s.ballDragMoved = false
						s.ballDragCursor = p
						s.ballDragWin = mygo.Point{X: x, Y: y}
					}
				case ui.PointerMove:
					if !s.ballDragging || s.ball == nil || s.panel == nil {
						return
					}
					p := mygo.Screen.CursorScreenPoint()
					ddx := p.X - s.ballDragCursor.X
					ddy := p.Y - s.ballDragCursor.Y
					if ddx*ddx+ddy*ddy >= 16 {
						if !s.ballDragMoved {
							s.hidePetals()
						}
						s.ballDragMoved = true
						s.ballDraggedAt = time.Now()
						nx, ny := s.ballDragWin.X+ddx, s.ballDragWin.Y+ddy
						s.ballDragGen++
						gen := s.ballDragGen
						go mygo.RunOnMain(func() {
							if s.ball == nil || s.ballDragGen != gen || s.quitting {
								return
							}
							primaryH := mygo.Screen.PrimaryDisplay().Bounds.Height
							if !macos.MoveWindow(s.ball.NativeHandle(), nx, ny, ballWin, primaryH) {
								s.ball.SetPosition(nx, ny)
							}
							bx, by := nx+ballPad, ny+ballPad
							if cur := s.settings.get().BallPos; cur == nil || cur.X != bx || cur.Y != by {
								s.settings.update(func(st *Settings) { st.BallPos = &Point{bx, by} })
							}
							if s.liteVisible() {
								s.placeLite()
							}
						})
					}
				case ui.PointerRelease:
					if s.ballDragging {
						moved := s.ballDragMoved
						s.ballDragging = false
						s.ballDragMoved = false
						s.ballActiveAt = time.Now()
						if moved {
							s.ballDraggedAt = time.Now()
						} else {
							// Fire click reliably on pointer release so clicking
							// the ball while petals are visible ALWAYS opens Lite.
							s.ballClicked()
						}
					}
				case ui.PointerCancel:
					if s.ballDragging {
						s.ballDragging = false
						s.ballDragMoved = false
						s.ballActiveAt = time.Now()
					}
				}
			})

			run := s.pulseRun
			orb.Children(func() {
				if run > 0 && time.Now().Before(s.pulseUntil) {
					for i, col := range []style.Color{theme.Blue, theme.Mint} {
						opts := ui.KeyframeOptions{Delay: time.Duration(i) * 250 * time.Millisecond}
						k := ui.Keyframes([]ui.Keyframe{{Value: 1}, {At: 1400 * time.Millisecond, Value: 2.4, Ease: curveOut}}, opts)
						o := ui.Keyframes([]ui.Keyframe{{Value: 0.9}, {At: 1400 * time.Millisecond, Value: 0, Ease: curveOut}}, opts)
						ui.Box().Key(fmt.Sprintf("wave-%d-%d", run, i)).Style(
							style.Position(style.Absolute), style.Left(0), style.Top(0),
							style.Width(ballSize), style.Height(ballSize), style.Radius(ballSize/2),
							style.BorderWidth(3), style.BorderColor(col),
							ui.LivePose(func() style.Transform { v := k.Get(); return style.Transform{Scale: v} }),
							ui.LiveOpacity(o),
						).PassThrough(true)
					}
				}
				if activeCookie {
					const orbPx = 56
					ui.Box().Key("activity").Style(
						style.Position(style.Absolute), style.Left((ballSize-orbPx)/2), style.Top((ballSize-orbPx)/2),
						style.Width(orbPx), style.Height(orbPx),
					).PassThrough(true).Children(func() {
						if agentRun {
							s.renderAgentActivityOrb("activity-orb", "", orbPx)
							return
						}
						timer := running[0]
						s.renderTimerOrb("timer-orb", orbPx, func() float64 {
							if timer.Length <= 0 {
								return 0.5
							}
							return timer.Progress(s.data.Now())
						})
					})
				} else {
					ui.Box().Key("mark").Style(style.Margin(style.AutoMargin)).Children(func() {
						ui.Dynamic(func() { theme.MarkGap(8, bloom.Get(), false, now) })
					})
				}
				if bgRun > 0 {
					slate := theme.Seed(theme.SeedSlate)
					bgb := ui.Box().Key("bgbadge").Style(style.Position(style.Absolute), style.Top(-3), style.Left(-3), style.MinWidth(22), style.Height(22), style.Radius(11), style.Padding(0, 6), style.Background(slate.Primary), style.BorderWidth(2), style.BorderColor(theme.InvBg))
					s.enter(bgb, fmt.Sprint("b:bg:", bgRun), posePopIn, style.Transform{}, curve(curveSpring, 500))
					bgb.Children(func() {
						ui.Text(fmt.Sprint(bgRun)).Style(style.FontSize(11), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(slate.OnPrimary), style.Margin(style.AutoMargin))
					})
				}
				if n := s.badgeCount(); n > 0 {
					b := ui.Box().Key("badge").Style(style.Position(style.Absolute), style.Top(-3), style.Right(-3), style.MinWidth(22), style.Height(22), style.Radius(11), style.Padding(0, 6), style.Background(theme.TomatoD), style.BorderWidth(2), style.BorderColor(theme.InvBg))
					s.enter(b, fmt.Sprint("b:badge:", n), posePopIn, style.Transform{}, curve(curveSpring, 500))
					b.Children(func() {
						ui.Text(fmt.Sprint(n)).Style(style.FontSize(11), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(theme.PureWhite), style.Margin(style.AutoMargin))
					})
				}
				if stowed := s.stowedCount(); stowed > 0 {
					sb := ui.Box().Key("stowed-badge").Style(style.Position(style.Absolute), style.Bottom(-3), style.Left(-3), style.MinWidth(21), style.Height(21), style.Radius(10.5), style.Padding(0, 5), style.Background(theme.Sun), style.BorderWidth(2), style.BorderColor(theme.InvBg))
					s.enter(sb, fmt.Sprint("b:stow:", stowed), posePopIn, style.Transform{}, curve(curveSpring, 500))
					sb.Children(func() {
						ui.Text(fmt.Sprint(stowed)).Style(style.FontSize(10.5), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(theme.PureInk), style.Margin(style.AutoMargin))
					})
				}
			}).OnClick(func() {
				// On real macOS windows, PointerRelease already handles non-drag clicks;
				// keep OnClick for headless tests where s.panel == nil.
				if s.panel == nil && !s.ballDragMoved && time.Since(s.ballDraggedAt) > 150*time.Millisecond {
					s.ballClicked()
				}
			})
		})
	})
}

// ---------- settings actions ----------

func (s *Shell) openAtLogin() bool {
	if s.panel == nil {
		return false // tests: no app
	}
	return mygo.App.OpenAtLogin()
}

func (s *Shell) setOpenAtLogin(on bool) {
	if err := mygo.App.SetOpenAtLogin(on); err != nil {
		s.toast("Couldn't change: " + err.Error())
	}
}

func (s *Shell) setClipPaused(paused bool, d time.Duration) {
	s.settings.update(func(x *Settings) {
		x.ClipPaused = paused
		x.ClipResume = time.Time{}
		if paused && d > 0 {
			x.ClipResume = time.Now().Add(d)
		}
	})
	s.usage.log("clip_pause", map[string]any{"paused": paused})
	s.invalidate()
}

func readFile(path string) ([]byte, error) { return os.ReadFile(path) }
