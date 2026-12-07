package shell

import (
	"fmt"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/macos"
	"agentlite/internal/theme"
)

// The ball: a click opens the capsule on top and puts the cards out on
// the bottom layer with the dock (the owner's call, 2026-11-10). Hovering
// it fans out petals (PROTOTYPE_V2 §2.1): Chat opens the full panel,
// Windows opens Manage. The prototype's "Contract review" and "Build an
// app" petals are not in the MVP; Clipboard and Today take their places.

const petalsW, petalsH = 240, 4*46 + 12

type petal struct {
	label, sub string
	tone       theme.Tone
	run        func()
}

func (s *Shell) petalList() []petal {
	n := len(s.frags.open)
	sub := ""
	if n > 0 {
		sub = fmt.Sprintf("· %d", n)
	}
	clips := ""
	if k := len(s.data.Clips.Search("", "", 0)); k > 0 {
		clips = fmt.Sprintf("· %d", k)
	}
	var list []petal
	if k := s.stowedCount(); k > 0 {
		list = append(list, petal{
			label: "Restore",
			sub:   fmt.Sprintf("· %d", k),
			tone:  theme.Tone{Fill: theme.Sun, On: theme.Ink},
			run:   s.restoreAll,
		})
	}
	list = append(list,
		petal{"Today", "", theme.ToneFor("today"), func() { s.openFragment("today:brief", nil, "petal") }},
		petal{"Clipboard", clips, theme.ToneFor("clip"), func() { s.openFragment("clip:history", nil, "petal") }},
		petal{"Windows", sub, theme.Tone{Fill: theme.Sun, On: theme.Ink}, s.openManage},
		petal{"Chat", "", theme.ToneFor("agent"), func() { s.hideLite(); s.showPanel("ball") }},
	)
	return list
}

// ballClicked opens the capsule without relocating existing cards or the dock.
// If the hover petals are open, they fold smoothly down into the ball as the
// Lite capsule blooms upward out of the same spot.
func (s *Shell) ballClicked() {
	s.ballClickAt = time.Now()
	s.ballHoverSince = time.Time{}
	hadPetals := s.petals != nil && s.petals.IsVisible() && !s.petalsClosing
	s.hidePetals()
	if s.liteVisible() && !s.lite.closing && (s.lite.barHidden || s.lite.barClosing) {
		// Reply bubble is floating with input bar collapsed: clicking the ball
		// smoothly pops the input bar right back open beneath the reply!
		s.expandLiteBar()
		return
	}
	if s.liteVisible() && !s.lite.closing && time.Since(s.lastBlur) > 300*time.Millisecond {
		if s.liteHasActiveContent() {
			s.collapseLiteBar()
		} else {
			s.hideLite()
		}
		return
	}
	if hadPetals && s.panel != nil {
		clickedAt := s.ballClickAt
		go func() {
			time.Sleep(45 * time.Millisecond)
			mygo.RunOnMain(func() {
				if s.ballClickAt.Equal(clickedAt) && !s.quitting {
					s.showLite("ball")
				}
			})
		}()
		return
	}
	s.showLite("ball")
}

// watchBallHover polls the global cursor position while the ball is on
// screen so hovering the inactive floating ball fans out its vertical menu
// (Today / Clipboard / Windows / Chat) on the first hover without requiring
// a click or activation, and moving from the ball up into the menu never
// flickers shut.
func (s *Shell) watchBallHover() {
	// Event-driven OS global mouse monitor catches every click on blank desktop
	// space or other apps (even brief trackpad taps) with 0ms latency.
	stopOutside := macos.WatchOutsideClick(func() {
		if s.quitting {
			return
		}
		s.hidePetals()
		s.dismissLiteOnOutsideClick()
		// Main Chat panel behaves like a persistent App card: never auto-hide on desktop click.
		s.collapseDock()
	})
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) { stopOutside() })

	go func() {
		// Adaptive polling: 40ms (25 Hz) ONLY when cursor is near the ball,
		// dragging, or petals are open; backs off to 240ms (~4 Hz) when idle
		// so Agent Lite stays near 0% CPU on battery.
		timer := time.NewTimer(240 * time.Millisecond)
		defer timer.Stop()
		for range timer.C {
			if s.quitting {
				return
			}
			hot := false
			mygo.RunOnMain(func() { hot = s.pollBallHover() })
			if hot {
				timer.Reset(40 * time.Millisecond)
			} else {
				timer.Reset(240 * time.Millisecond)
			}
		}
	}()
}

func ptInRect(p mygo.Point, r rect) bool {
	return p.X >= r.X && p.X <= r.X+r.Width && p.Y >= r.Y && p.Y <= r.Y+r.Height
}

// pointInOwnWindow reports whether screen point pt lands inside any
// currently visible Agent Lite window.
func (s *Shell) pointInOwnWindow(pt mygo.Point) bool {
	wins := []*mygo.Window{s.panel, s.chipsWin, s.lite.win, s.petals, s.ball, s.dock, s.shelf, s.manage, s.hintW, s.board.win, s.side.win}
	for _, w := range s.pileWs {
		wins = append(wins, w)
	}
	for _, f := range s.frags.open {
		if f.win != nil {
			wins = append(wins, f.win)
		}
	}
	for _, w := range wins {
		if w != nil && w.IsVisible() && ptInRect(pt, w.Bounds()) {
			return true
		}
	}
	return false
}

func (s *Shell) pollBallHover() (hot bool) {
	if s.quitting {
		return false
	}
	pt := mygo.Screen.CursorScreenPoint()

	// Detect clicks on blank space / other apps outside Agent Lite windows
	// and trigger exit animations immediately (0 ms delay).
	down := macos.LeftMouseDown()
	if down && !s.mouseWasDown && !s.pointInOwnWindow(pt) {
		s.hidePetals()
		s.dismissLiteOnOutsideClick()
		// Main Chat panel stays open until explicitly closed or stowed by the user.
		s.collapseDock()
	}
	s.mouseWasDown = down

	if s.ball == nil || !s.ball.IsVisible() {
		return down
	}
	wakeBall := func() {
		s.ballActiveAt = time.Now()
		if s.ballDimmed {
			s.ballDimmed = false
			s.invalidate()
		}
	}
	// While Panel or Lite is actively open, the ball is in use: keep petals hidden and ball awake.
	if (s.liteVisible() && !s.lite.closing) || (s.panel != nil && s.panel.IsVisible() && !s.panelClosing) {
		wakeBall()
		if s.petals != nil && s.petals.IsVisible() && !s.petalsClosing {
			s.hidePetals()
		}
		if s.ballIn {
			s.ballIn = false
			s.invalidate()
		}
		s.ballHoverSince = time.Time{}
		return down || s.ballDragging
	}
	disc := s.ballDisc()
	hitBall := rect{X: disc.X - 6, Y: disc.Y - 6, Width: disc.Width + 12, Height: disc.Height + 12}
	inBall := ptInRect(pt, hitBall)
	nearBall := ptInRect(pt, rect{X: disc.X - 160, Y: disc.Y - 220, Width: disc.Width + 320, Height: disc.Height + 360})

	if inBall != s.ballIn {
		s.ballIn = inBall
		s.invalidate()
	}

	petalsOpen := s.petals != nil && s.petals.IsVisible() && !s.petalsClosing
	inPetals := false
	if s.petals != nil && s.petals.IsVisible() {
		pb := s.petals.Bounds()
		// Petals are right-aligned inside pb; keep the hover bridge tight to
		// the visible pills column and the ball so moving away closes promptly.
		menuLeft := pb.X + 70
		bridge := rect{
			X:      min(menuLeft, hitBall.X),
			Y:      pb.Y - 4,
			Width:  max(pb.X+pb.Width, hitBall.X+hitBall.Width) - min(menuLeft, hitBall.X),
			Height: (hitBall.Y + hitBall.Height) - (pb.Y - 4),
		}
		inPetals = ptInRect(pt, bridge)
	}

	// Keep ball fully opaque while interacted with, dragged, or showing live work;
	// after 2s of inactivity, fade softly to semi-transparent so it stays unobtrusive.
	if inBall || inPetals || petalsOpen || s.ballDragging || s.chat.running || len(s.data.Timers.Running()) > 0 || s.runningBGCount() > 0 {
		wakeBall()
	} else {
		if s.ballActiveAt.IsZero() {
			s.ballActiveAt = time.Now()
		}
		if !s.ballDimmed && time.Since(s.ballActiveAt) >= 2*time.Second {
			s.ballDimmed = true
			s.invalidate()
		}
	}

	if inBall && !s.ballDragging && time.Since(s.ballClickAt) > 500*time.Millisecond && time.Since(s.ballDraggedAt) > 400*time.Millisecond {
		if s.ballHoverSince.IsZero() {
			s.ballHoverSince = time.Now()
		}
		// Short hover-intent delay (120 ms): fast direct clicks open Lite
		// cleanly without ever flashing the petals menu.
		if !petalsOpen && time.Since(s.ballHoverSince) >= 120*time.Millisecond {
			s.showPetals()
			petalsOpen = true
		}
	} else if !inBall {
		s.ballHoverSince = time.Time{}
	}

	if petalsOpen {
		if inBall || inPetals {
			s.petalsLeftAt = time.Time{}
		} else {
			if s.petalsLeftAt.IsZero() {
				s.petalsLeftAt = time.Now()
			}
			if time.Since(s.petalsLeftAt) >= 180*time.Millisecond {
				s.hidePetals()
			}
		}
	}
	return nearBall || inBall || petalsOpen || s.ballDragging || down || !s.ballDimmed
}

// ballHover is kept for non-windowed tests.
func (s *Shell) ballHover(in bool) {
	s.ballIn = in
	if in && !s.liteVisible() && (s.panel == nil || !s.panel.IsVisible()) {
		s.showPetals()
	} else if !in && !s.petalsIn {
		s.hidePetals()
	}
}

func (s *Shell) showPetals() {
	if (s.liteVisible() && !s.lite.closing) || (s.panel != nil && s.panel.IsVisible() && !s.panelClosing) {
		return // the ball is in use
	}
	if s.petals == nil {
		s.petals = mygo.NewWindow(mygo.WindowOptions{
			Title: "Agent Lite Petals", Panel: true, Hidden: true, Frameless: true, Transparent: true,
			DisableShadow: true, DisableResize: true, Width: petalsW, Height: petalsH, Content: ui.View(s.petalsView),
		})
	}
	s.petalsLeftAt = time.Time{}
	if s.petals.IsVisible() {
		if s.petalsClosing {
			// User re-hovered mid-exit: cancel closing and smoothly spring back up.
			s.petalsClosing = false
			s.petalsGen++
			s.petalsRun++
			s.petalsShownAt = time.Now()
			s.invalidate()
		}
		return
	}
	b := s.ballDisc()
	ph := len(s.petalList())*46 + 12
	s.petalsClosing = false
	s.petalsGen++
	s.petalsRun++
	s.petalsShownAt = time.Now()
	// Their right edges line up with the ball's, just above it.
	s.petals.SetBounds(rect{X: b.X + b.Width + 10 - petalsW, Y: b.Y - ph + 2, Width: petalsW, Height: ph})
	s.petals.ShowInactive()
	s.invalidate()
}

func (s *Shell) hidePetals() {
	s.petalsIn = false
	s.petalsLeftAt = time.Time{}
	if s.petals == nil || !s.petals.IsVisible() || s.petalsClosing {
		return
	}
	if s.panel == nil {
		s.petals.Hide()
		return
	}
	// Animate petals folding smoothly down to transparent before hiding the
	// window. Leaving the backing store transparent prevents any stale
	// 1-frame flash on the next showPetals().
	s.petalsClosing = true
	s.petalsGen++
	s.petalsRun++
	gen := s.petalsGen
	s.invalidate()
	n := len(s.petalList())
	wait := time.Duration(max(0, n-1))*36*time.Millisecond + 165*time.Millisecond
	go func() {
		time.Sleep(wait)
		mygo.RunOnMain(func() {
			if s.petals != nil && s.petalsClosing && s.petalsGen == gen {
				s.petalsClosing = false
				s.petals.Hide()
			}
		})
		// Reclaim idle petals GPU surface if unused for 12s (recreates on next hover).
		time.Sleep(12 * time.Second)
		mygo.RunOnMain(func() {
			if s.petals != nil && !s.petals.IsVisible() && s.petalsGen == gen {
				w := s.petals
				s.petals = nil
				w.Destroy()
			}
		})
	}()
}

func (s *Shell) petalsView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))
	type petalsKey struct {
		run     uint64
		closing bool
		count   int
		stowed  int
		skin    string
	}
	pk := ui.NewMemo(func() petalsKey {
		_ = s.revSig().Get()
		_ = s.themeSig().Get()
		return petalsKey{
			run:     s.petalsRun,
			closing: s.petalsClosing,
			count:   len(s.petalList()),
			stowed:  s.stowedCount(),
			skin:    theme.Skin(),
		}
	})
	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		ui.Dynamic(func() {
			_ = pk.Get()
			ps := s.petalList()
			col := ui.Column().Key("petals").Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(6, 10, 6, 6), style.Gap(8), style.Justify(style.End), style.Align(style.End))
			col.OnHover(func(in bool) { s.petalsIn = in })
			col.Children(func() {
				for i, p := range ps {
					p := p
					slot := ui.Box().Key(fmt.Sprintf("slot-%d-%s", s.petalsRun, p.label)).Style(style.Origin(1, 1))
					if s.petalsRun > 0 {
						if s.petalsClosing {
							k := ui.Keyframes([]ui.Keyframe{
								{Value: 1},
								{At: 135 * time.Millisecond, Value: 0, Ease: curveIn},
							}, ui.KeyframeOptions{Delay: time.Duration(i) * 36 * time.Millisecond})
							slot.Style(
								ui.LivePose(func() style.Transform {
									v := k.Get()
									return style.Transform{Y: 38 * (1 - v), Scale: 0.45 + 0.55*v}
								}),
								ui.LiveOpacity(k),
							)
						} else {
							k := ui.Keyframes([]ui.Keyframe{
								{Value: 0},
								{At: 420 * time.Millisecond, Value: 1, Ease: curveSpring},
							}, ui.KeyframeOptions{Delay: time.Duration(len(ps)-1-i) * 38 * time.Millisecond})
							slot.Style(
								ui.LivePose(func() style.Transform {
									v := k.Get()
									return style.Transform{Y: 38 * (1 - v), Scale: 0.45 + 0.55*v}
								}),
								ui.LiveOpacity(func() float32 {
									return min(float32(1), max(float32(0), k.Get()*2.2))
								}),
							)
						}
					}
					slot.Children(func() {
						st := style.Of(
							style.Height(38), style.Padding(0, 14, 0, 11), style.Gap(8), style.Radius(14),
							style.Background(p.tone.Fill), style.Align(style.Center), style.Cursor(style.CursorPointer),
							style.Origin(1, 0.5),
							style.Shadow(style.BoxShadow{X: 0, Y: 14, Blur: 26, Spread: -12, Color: style.RGBA(0, 0, 0, 0.9)}),
						)
						if !s.petalsClosing {
							st = style.Of(st,
								style.Hover(style.X(-6), style.Scale(1.05)),
								style.Pressed(style.Scale(0.92)),
								ui.Animate(&ui.Transition{Pose: true, Animation: snap}),
							)
						}
						b := ui.Row().Key(p.label).Style(st).Label(p.label).Role(ui.RoleButton)
						b.Children(func() {
							ui.Text(p.label).Style(style.FontWeight(700), style.TextColor(p.tone.On), style.SingleLine(true))
							if p.sub != "" {
								ui.Text(p.sub).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(p.tone.On), style.Opacity(0.75), style.SingleLine(true))
							}
						}).OnClick(func() {
							if !s.petalsClosing {
								s.hidePetals()
								s.usage.log("petal", map[string]any{"label": p.label})
								p.run()
							}
						})
					})
				}
			})
		})
	})
}
