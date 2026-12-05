package shell

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/macos"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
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
		StateKey: "panel", Content: ui.View(s.PanelView),
	})
	// Quitting closes every window: let it. Otherwise closing hides.
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { s.quitting = true })
	// Opening the app again shows the panel of the one running.
	mygo.App.OnSecondInstance(func([]string, string) { s.showMain("reopen") })
	s.panel.OnClose(func(e *mygo.CloseEvent) {
		if s.quitting {
			return
		}
		e.PreventDefault()
		s.hidePanel()
	})
	s.panel.OnBlur(s.blurred)

	s.setUpTray()
	s.registerShortcut()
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
	s.startAutoUpdateCheck()

	if s.needsSetup() {
		s.settings.update(func(x *Settings) { x.Onboarded = true })
		s.showPanel("first-run")
	} else if !s.settings.get().Onboarded {
		s.settings.update(func(x *Settings) { x.Onboarded = true })
		s.showMain("first-run")
	}
	s.demo()
}

// eventLoop moves agent events onto the main thread.
func (s *Shell) eventLoop() {
	for e := range s.backend.Events() {
		e := e
		s.panel.Update(func() {
			s.applyEvent(e)
			s.invalidate()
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
	s.panel.Invalidate()
	if !wasOpen {
		for i, ch := range s.chat.chips {
			s.usage.log("chip_shown", map[string]any{"id": ch.ID, "source": "ranker", "rank": i})
		}
	}
	if s.liteVisible() {
		s.lite.closing = false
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
	s.panel.Invalidate()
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
			own := []*mygo.Window{s.panel, s.lite.win, s.ball, s.dock, s.shelf, s.chipsWin, s.manage, s.petals, s.hintW, s.board.win, s.side.win}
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
			// Keep Lite visible while the agent is actively streaming bubbles.
			if !s.chat.running && !s.pendingConfirm() {
				s.hideLite()
			}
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
		{Label: "Open Panel", Accelerator: s.shortcut, Click: func(*mygo.MenuItem, *mygo.Window) { s.showPanel("tray") }},
		{Label: "Open Lite", Accelerator: s.liteShortcut, Click: func(*mygo.MenuItem, *mygo.Window) { s.showLite("tray") }},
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
		s.hidePanel()
		s.showLite("mode")
	}
}

// refreshBadge shows due reminders plus overdue todos on the tray and ball.
func (s *Shell) refreshBadge() {
	n := s.badgeCount()
	if s.tray != nil {
		if n > 0 {
			s.tray.SetTitle(fmt.Sprint(n))
		} else {
			s.tray.SetTitle("")
		}
	}
	if s.ball != nil {
		s.ball.Invalidate()
	}
}

func (s *Shell) badgeCount() int {
	return len(s.data.Reminders.Unseen()) + len(s.data.Todos.List(apps.FilterOverdue))
}

// trayIcon draws the four-dot mark, black on transparent for macOS to
// tint (a template image).
func trayIcon() []byte {
	const size = 36
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const r, c1, c2 = 6.5, 11.0, 25.0 // dot radius and centers
	for y := range size {
		for x := range size {
			for _, cx := range []float64{c1, c2} {
				for _, cy := range []float64{c1, c2} {
					dx, dy := float64(x)+0.5-cx, float64(y)+0.5-cy
					if d := math.Hypot(dx, dy); d <= r+0.5 {
						a := uint8(255)
						if d > r-0.5 {
							a = uint8(255 * (r + 0.5 - d))
						}
						if a > img.NRGBAAt(x, y).A {
							img.SetNRGBA(x, y, color.NRGBA{A: a})
						}
					}
				}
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

// ballView is the prototype's ball: an ink disc with the four-dot mark. It
// swells and squares off when hovered, and its dots spread; it wobbles and
// sends out two waves when a reminder fires; a running timer draws a sun
// ring; the badge counts what is due.
func (s *Shell) ballView(c *ui.Context) {
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	now := s.data.Now()
	running := s.data.Timers.Running()
	bgRun := s.runningBGCount()
	if len(running) > 0 {
		c.After(time.Second)
	}
	ui.Box(c).Fill().Children(func() {
		activeCookie := s.chat.running || len(running) > 0 || bgRun > 0
		cookieSeed := theme.Seed(theme.SeedIris)
		if !s.chat.running && bgRun == 0 && len(running) > 0 {
			cookieSeed = theme.Seed(theme.SeedTerracotta)
		}
		orb := ui.Box(c.Key("orb")).Size(ballSize, ballSize).Margin(ui.Auto).
			Label(s.tr("打开 Agent Lite · 悬停查看更多 · 拖拽移动", "Open Agent Lite. Hover for more · Drag to move")).
			Tooltip(s.tr("点击打开 · 拖拽移动", "Click to open · Drag to move")).Cursor(ui.CursorPointer).Role(ui.RoleButton)

		// Pointer-captured press & drag: lets the user move the ball anywhere on
		// screen while distinguishing drags from clicks cleanly.
		_, _, held := orb.Dragged()
		if held && s.ball != nil && s.panel != nil {
			p := mygo.Screen.CursorScreenPoint()
			if !s.ballDragging {
				x, y := s.ball.Position()
				s.ballDragging = true
				s.ballDragMoved = false
				s.ballDragCursor = p
				s.ballDragWin = mygo.Point{X: x, Y: y}
				s.ballActiveAt = time.Now()
				s.ballDimmed = false
				s.ballHoverSince = time.Time{}
				s.hidePetals()
			}
			ddx := p.X - s.ballDragCursor.X
			ddy := p.Y - s.ballDragCursor.Y
			if ddx*ddx+ddy*ddy >= 16 {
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
			c.After(16 * time.Millisecond)
		} else if s.ballDragging {
			moved := s.ballDragMoved
			s.ballDragging = false
			s.ballDragMoved = false
			s.ballActiveAt = time.Now()
			if moved {
				s.ballDraggedAt = time.Now()
			}
		}

		if activeCookie {
			angle := math.Mod(float64(now.UnixMilli())/8000.0, 1.0) * 2 * math.Pi
			orb.Background(ui.Transparent).Draw(func(p *ui.Painter, r ui.Rect) {
				cx, cy := r.X+r.W/2, r.Y+r.H/2
				rad := min(r.W, r.H) / 2
				p.FillPath(kit.SoftBlossomPath(cx, cy+3, rad, angle), cookieSeed.Primary.Alpha(0.30))
				p.FillPath(kit.SoftBlossomPath(cx, cy, rad, angle), cookieSeed.Primary)
			})
			c.After(33 * time.Millisecond)
		} else {
			orb.Background(theme.Ink).Border(1, ui.RGBA(255, 255, 255, 0.08)).Shadow(0, 18, 30, -12, ui.RGBA(0, 0, 0, 0.9))
		}
		hov := s.ballIn || orb.Hovered()
		if orb.Pressed() || held {
			// Mouse down means the user intends to click/drag the ball:
			// suppress any hover petal popup immediately and keep it fully opaque.
			s.ballClickAt = time.Now()
			s.ballActiveAt = time.Now()
			s.ballDimmed = false
			s.ballHoverSince = time.Time{}
		}
		r := float32(ballSize) / 2
		if hov && !held {
			r = ballSize * 0.4
		}
		if !activeCookie {
			orb.Radius(orb.AnimateTo("r", r, curve(curveSpring, 550)))
		}
		pose := ui.Pose{}
		switch {
		case held || orb.Pressed():
			pose = ui.Pose{Scale: 0.9}
		case hov:
			pose = ui.Pose{Scale: 1.1}
		}
		orb.TransformOrigin(0.5, 0.5).AnimatePose(pose, curve(curveSpring, 550))
		// Fade softly to semi-transparent after 2s of inactivity.
		targetOp := float32(1.0)
		if s.ballDimmed && !hov && !held && !activeCookie {
			targetOp = 0.38
		}
		orb.Opacity(orb.AnimateTo("idleOp", targetOp, curve(curveOut, 420)))
		// wobble: a squash and stretch when a reminder fires.
		run := s.pulseRun
		sx := orb.Keyframes("wobx", []ui.Keyframe{{Value: 1}, {At: 180 * time.Millisecond, Value: 1.25}, {At: 360 * time.Millisecond, Value: 0.85}, {At: 540 * time.Millisecond, Value: 1.08}, {At: 900 * time.Millisecond, Value: 1, Ease: curveSpring}}, ui.KeyframeOptions{Run: run})
		sy := orb.Keyframes("woby", []ui.Keyframe{{Value: 1}, {At: 180 * time.Millisecond, Value: 0.8}, {At: 360 * time.Millisecond, Value: 1.15}, {At: 540 * time.Millisecond, Value: 0.95}, {At: 900 * time.Millisecond, Value: 1, Ease: curveSpring}}, ui.KeyframeOptions{Run: run})
		orb.Scale(sx, sy)
		if len(running) > 0 {
			p := float32(running[0].Progress(now))
			orb.Border(3, ui.Color{}).BorderConicGradient(ui.ConicGradient{Stops: []ui.GradientStop{
				{Color: theme.Sun, At: 0}, {Color: theme.Sun, At: p}, {Color: ui.RGBA(255, 255, 255, 0.14), At: p}, {Color: ui.RGBA(255, 255, 255, 0.14), At: 1}}})
		}
		if orb.Children(func() {
			if run > 0 {
				for i, col := range []ui.Color{theme.Blue, theme.Mint} {
					w := ui.Box(c.Key(fmt.Sprint("wave", i))).Absolute().Left(0).Top(0).Size(ballSize, ballSize).Radius(ballSize/2).Border(3, col).PassThrough()
					opts := ui.KeyframeOptions{Run: run, Delay: time.Duration(i) * 250 * time.Millisecond}
					k := w.Keyframes("wave", []ui.Keyframe{{Value: 1}, {At: 1400 * time.Millisecond, Value: 2.4, Ease: curveOut}}, opts)
					o := w.Keyframes("waveo", []ui.Keyframe{{Value: 0.9}, {At: 1400 * time.Millisecond, Value: 0, Ease: curveOut}}, opts)
					w.Scale(k, k).Opacity(o)
				}
			}
			gap := float32(3)
			if hov {
				gap = 7
			}
			ui.Box(c.Key("mark")).Margin(ui.Auto).Children(func() {
				theme.MarkGap(c, 8, orb.AnimateTo("gap", gap, curve(curveSpring, 400)), s.chat.running || bgRun > 0, now)
			})
			if s.chat.running || bgRun > 0 {
				c.After(33 * time.Millisecond)
			}
			if bgRun > 0 {
				iris := theme.Seed(theme.SeedIris)
				bgb := ui.Box(c.Key("bgbadge")).Absolute().Top(-3).Left(-3).MinWidth(22).Height(22).Radius(11).Padding(0, 6).
					Background(iris.Primary).Border(3, ui.Hex("#1D1B22")).Tooltip(fmt.Sprintf("%d background task(s) running", bgRun))
				s.enter(c, bgb, fmt.Sprint("b:bg:", bgRun), posePopIn, ui.Pose{}, curve(curveSpring, 500))
				bgb.Children(func() {
					ui.Text(c, fmt.Sprint(bgRun)).FontSize(11).FontWeight(800).FontFeatures("tnum").TextColor(iris.OnPrimary).Margin(ui.Auto)
				})
			}
			if n := s.badgeCount(); n > 0 {
				b := ui.Box(c.Key("badge")).Absolute().Top(-3).Right(-3).MinWidth(22).Height(22).Radius(11).Padding(0, 6).
					Background(theme.Tomato).Border(3, ui.Hex("#1D1B22"))
				s.enter(c, b, fmt.Sprint("b:badge:", n), posePopIn, ui.Pose{}, curve(curveSpring, 500))
				b.Children(func() {
					ui.Text(c, fmt.Sprint(n)).FontSize(11.5).FontWeight(800).FontFeatures("tnum").TextColor(theme.Ink).Margin(ui.Auto)
				})
			}
			if stowed := s.stowedCount(); stowed > 0 {
				sb := ui.Box(c.Key("stowed-badge")).Absolute().Bottom(-3).Left(-3).MinWidth(21).Height(21).Radius(10.5).Padding(0, 5).
					Background(theme.Sun).Border(3, ui.Hex("#1D1B22")).Tooltip(fmt.Sprintf("%d stowed window(s) · hover to restore", stowed))
				s.enter(c, sb, fmt.Sprint("b:stow:", stowed), posePopIn, ui.Pose{}, curve(curveSpring, 500))
				sb.Children(func() {
					ui.Text(c, fmt.Sprint(stowed)).FontSize(10.5).FontWeight(800).FontFeatures("tnum").TextColor(theme.PureInk).Margin(ui.Auto)
				})
			}
		}).Clicked() && !s.ballDragMoved && time.Since(s.ballDraggedAt) > 150*time.Millisecond {
			s.ballClicked()
		}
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
