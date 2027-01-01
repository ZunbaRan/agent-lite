package shell

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/macos"
	"agentlite/internal/theme"
)

// The ball: a click opens Lite mode; hovering fans out vertical petals:
// Chat is always anchored at the bottom right above the ball, while the 4
// slots above Chat are dynamic based on the user's most recently used apps
// (with Restore promoted to slot 0 whenever cards are stowed).

const petalsW, petalsH = 240, 5*46 + 52

type petal struct {
	id         string
	label, sub string
	tone       theme.Tone
	run        func()
}

var defaultRecentPetalApps = []string{"today", "todo", "calendar", "clip", "inbox", "note"}

// canonicalAppID normalizes any fragment/view/splash/plugin ID to the stable
// app ID tracked in Settings.RecentApps for dynamic floating-ball petals.
func (s *Shell) canonicalAppID(viewOrID string) string {
	id := strings.TrimSpace(viewOrID)
	if id == "" || strings.HasPrefix(id, "card:") {
		return ""
	}
	if strings.HasPrefix(id, "splash:") {
		return strings.TrimPrefix(id, "splash:")
	}
	switch strings.ToLower(id) {
	case "builtin:detail", "builtin:setting", "builtin:workspace", "builtin:tools", "builtin:update":
		return ""
	case "windows", "manage":
		return "windows"
	case "mac-pulse", "disk:analyzer":
		return "mac-pulse"
	case "today", "today:brief":
		return "today"
	case "calendar", "calendar:view", "calendar:gantt":
		return "calendar"
	case "todo", "todo:list":
		return "todo"
	case "note", "note:list":
		return "note"
	case "reminder", "reminder:list":
		return "reminder"
	case "timer", "timer:list":
		return "timer"
	case "clip", "clip:history":
		return "clip"
	case "snippet", "snippet:list":
		return "snippet"
	case "artifacts", "builtin:artifacts":
		return "artifacts"
	case "ideas", "builtin:ideas":
		return "ideas"
	case "connectors", "builtin:connectors":
		return "connectors"
	case "mcp-manager", "mcp", "builtin:mcp":
		return "mcp-manager"
	case "skills-manager", "skills", "builtin:skills":
		return "skills-manager"
	case "apps", "builtin:apps":
		return "apps"
	case "rules", "builtin:rules":
		return "rules"
	case "bg-tasks", "tasks", "builtin:tasks":
		return "bg-tasks"
	case "trace", "builtin:trace":
		return "trace"
	case "settings", "builtin:settings":
		return "settings"
	case "permissions", "builtin:permissions":
		return "permissions"
	case "inbox", "builtin:inbox":
		return "inbox"
	case "a2a", "builtin:a2a":
		return "a2a"
	}
	if s.plugins != nil {
		if p, ok := s.plugins.Get(id); ok && !p.Builtin {
			return p.Manifest.ID
		}
		if p, ok := s.plugins.ByView(id); ok && !p.Builtin {
			return p.Manifest.ID
		}
	}
	return ""
}

func (s *Shell) recordRecentApp(viewOrID string) {
	if s == nil || s.settings == nil {
		return
	}
	if appID := s.canonicalAppID(viewOrID); appID != "" {
		s.settings.usedApp(appID)
	}
}

func seedTone(seed string) theme.Tone {
	p := theme.Seed(seed)
	return theme.Tone{Fill: p.Primary, On: p.OnPrimary}
}

func (s *Shell) petalForApp(appID string) (petal, bool) {
	if s.settings != nil && slices.Contains(s.settings.get().DisabledApps, appID) {
		return petal{}, false
	}
	if appID == "windows" {
		sub := ""
		if n := len(s.frags.open); n > 0 {
			sub = fmt.Sprintf("· %d", n)
		}
		return petal{
			id: "windows", label: s.tr("窗口", "Windows"), sub: sub,
			tone: theme.Tone{Fill: theme.Sun, On: theme.PureInk},
			run:  s.openManage,
		}, true
	}
	// Resolve live badge count for apps that benefit from a glanceable count.
	badge := ""
	switch appID {
	case "clip":
		if k := len(s.data.Clips.Search("", "", 0)); k > 0 {
			badge = fmt.Sprintf("· %d", k)
		}
	case "todo":
		if k := len(s.data.Todos.List(apps.FilterOpen)); k > 0 {
			badge = fmt.Sprintf("· %d", k)
		}
	case "note":
		if k := len(s.data.Notes.Recent("", 0)); k > 0 {
			badge = fmt.Sprintf("· %d", k)
		}
	case "reminder":
		if k := len(s.data.Reminders.All()); k > 0 {
			badge = fmt.Sprintf("· %d", k)
		}
	case "timer":
		if k := len(s.data.Timers.Running()); k > 0 {
			badge = fmt.Sprintf("· %d", k)
		}
	case "inbox":
		if s.data.Inbox != nil {
			if k := s.data.Inbox.UnreadCount(); k > 0 {
				badge = fmt.Sprintf("· %d", k)
			}
		}
	case "bg-tasks":
		if k := s.runningBGCount(); k > 0 {
			badge = fmt.Sprintf("· %d", k)
		}
	case "a2a":
		if s.a2aNode != nil {
			if snap := s.a2aNode.Status(); snap.Running && snap.OnlinePeers > 0 {
				badge = fmt.Sprintf("· %d", snap.OnlinePeers)
			}
		}
	}

	// Built-in splash-backed apps (all 22 built-ins share splashSpecFor for consistent title & Seed color).
	if spec, ok := s.splashSpecFor("splash:" + appID); ok {
		id := appID
		return petal{
			id: id, label: spec.Title, sub: badge,
			tone: seedTone(spec.Seed),
			run:  func() { s.openAppManual(id, "petal") },
		}, true
	}

	// Installed custom L2/L3 plugin.
	if s.plugins != nil {
		if p, ok := s.plugins.Get(appID); ok && !p.Builtin {
			seed := p.Manifest.Tone
			if seed == "" {
				seed = theme.SeedTeal
			}
			id := p.Manifest.ID
			return petal{
				id: id, label: p.Manifest.Name, sub: badge,
				tone: seedTone(seed),
				run:  func() { s.openAppManual(id, "petal") },
			}, true
		}
	}
	return petal{}, false
}

func (s *Shell) petalList() []petal {
	const totalBeforeChat = 4
	var list []petal
	if k := s.stowedCount(); k > 0 {
		list = append(list, petal{
			id:    "restore",
			label: s.tr("恢复", "Restore"),
			sub:   fmt.Sprintf("· %d", k),
			tone:  theme.Tone{Fill: theme.Sun, On: theme.PureInk},
			run:   s.restoreAll,
		})
	}

	// Explore (探索) is ALWAYS anchored at the top of the floating-ball petals
	// (right beneath Restore when cards are stowed) so users always have one
	// permanent muscle-memory entry to discover every App & search everything.
	list = append(list, petal{
		id:    "explore",
		label: s.tr("探索", "Explore"),
		sub:   cmdKey("K"),
		tone:  seedTone(theme.SeedIris),
		run:   s.openExplore,
	})

	// Pinned apps take priority over dynamic MRU recent apps (never bumped out!).
	seen := map[string]bool{}
	var pinnedIDs []string
	var candidates []string
	if s.settings != nil {
		st := s.settings.get()
		pinnedIDs = st.PinnedApps
		candidates = append(candidates, st.PinnedApps...)
		candidates = append(candidates, st.RecentApps...)
	}
	candidates = append(candidates, defaultRecentPetalApps...)
	for _, appID := range candidates {
		if len(list) >= totalBeforeChat {
			break
		}
		if seen[appID] {
			continue
		}
		seen[appID] = true
		if p, ok := s.petalForApp(appID); ok {
			if slices.Contains(pinnedIDs, appID) {
				if p.sub == "" {
					p.sub = "📌"
				} else {
					p.sub = "📌 " + p.sub
				}
			}
			list = append(list, p)
		}
	}

	// Chat is always anchored last (closest to the floating ball).
	list = append(list, petal{
		id: "chat", label: s.tr("对话", "Chat"), sub: "",
		tone: theme.ToneFor("agent"),
		run: func() {
			if s.liteVisible() {
				s.liteToPanel()
				return
			}
			s.showPanel("ball")
		},
	})
	return list
}

// ballClicked ALWAYS opens Lite mode (closing any open hover petals first).
// Clicking the ball never merely dismisses petals without opening Lite.
func (s *Shell) ballClicked() {
	s.ballClickAt = time.Now()
	s.ballHoverSince = time.Time{}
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
		s.hideExplore()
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
	wins := []*mygo.Window{s.panel, s.chipsWin, s.lite.win, s.petals, s.ball, s.dock, s.shelf, s.manage, s.explore.win, s.hintW, s.board.win, s.side.win}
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
	if down && !s.mouseWasDown && !s.ballDragging && !s.pointInOwnWindow(pt) {
		s.hidePetals()
		s.hideExplore()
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
	// While Panel or the Lite input capsule is actively open, the ball is in use:
	// keep petals hidden and ball awake. When ONLY a floating Lite reply bubble
	// remains (barHidden), hovering the ball still opens petals so Chat and
	// recent apps stay reachable.
	if s.petalsBlocked() {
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

	// Petals stay open once hovered until the user clicks an item, clicks the
	// floating ball (which opens Lite), or clicks external desktop space.
	// Moving the mouse away from the ball/petals does NOT auto-dismiss them.
	if petalsOpen {
		s.petalsLeftAt = time.Time{}
	}
	return nearBall || inBall || petalsOpen || s.ballDragging || down
}

// petalsBlocked reports whether the floating ball is actively paired with an
// open Chat panel or an expanded Lite input capsule. Floating Lite reply cards
// with the input bar tucked away (barHidden) do NOT block hover petals.
func (s *Shell) petalsBlocked() bool {
	liteBarOpen := s.liteVisible() && !s.lite.closing && !s.lite.barHidden && !s.lite.barClosing
	panelOpen := s.panel != nil && s.panel.IsVisible() && !s.panelClosing
	return liteBarOpen || panelOpen
}

// ballHover is kept for non-windowed tests.
func (s *Shell) ballHover(in bool) {
	s.ballIn = in
	if in && !s.petalsBlocked() {
		s.showPetals()
	}
}

func (s *Shell) showPetals() {
	if s.petalsBlocked() {
		return // the ball is in use
	}
	if s.petals == nil {
		s.petals = mygo.NewWindow(mygo.WindowOptions{
			Title: "Agent Lite Petals", Panel: true, Hidden: true, Frameless: true, Transparent: true,
			DisableShadow: true, DisableResize: true, Width: petalsW, Height: petalsH, Content: ui.View(s.petalsView),
		})
		macos.DisableWindowAnimation(s.petals.NativeHandle())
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
	ph := len(s.petalList())*46 + 62
	s.petalsClosing = false
	s.petalsGen++
	s.petalsRun++
	s.petalsShownAt = time.Now()
	// Sit cleanly above the ball with room for shadows so the petals window
	// never overlaps or clips a hard shadow edge across the top of the ball,
	// clamped cleanly inside the active display's WorkArea on both X and Y.
	var wa rect
	if s.panel != nil {
		wa = mygo.Screen.DisplayNearestPoint(mygo.Point{X: b.X + b.Width/2, Y: b.Y + b.Height/2}).WorkArea
	}
	s.petals.SetBounds(clampPetalsBounds(b, wa, petalsW, ph))
	s.petals.ShowInactive()
	s.invalidate()
}

// clampPetalsBounds places the petals window above the floating ball (flipping
// below if there is not enough room above) and clamps X & Y strictly within wa.
func clampPetalsBounds(ball, wa rect, w, h int) rect {
	x := ball.X + ball.Width + 10 - w
	y := ball.Y - h - 4
	if wa.Width > 0 && wa.Height > 0 {
		const pad = 4
		if y < wa.Y+pad {
			below := ball.Y + ball.Height + 6
			if below+h <= wa.Y+wa.Height-pad {
				y = below
			}
		}
		if x < wa.X+pad {
			x = wa.X + pad
		}
		if maxX := wa.X + wa.Width - w - pad; maxX >= wa.X+pad && x > maxX {
			x = maxX
		}
		if y < wa.Y+pad {
			y = wa.Y + pad
		}
		if maxY := wa.Y + wa.Height - h - pad; maxY >= wa.Y+pad && y > maxY {
			y = maxY
		}
	}
	return rect{X: x, Y: y, Width: w, Height: h}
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
		run        uint64
		closing    bool
		count      int
		stowed     int
		trayCount  int
		ctStickers int
		skin       string
		sig        string
	}
	pk := ui.NewMemo(func() petalsKey {
		_ = s.revSig().Get()
		_ = s.themeSig().Get()
		ps := s.petalList()
		var sb strings.Builder
		for _, p := range ps {
			sb.WriteString(p.id)
			sb.WriteByte(':')
			sb.WriteString(p.label)
			sb.WriteString(p.sub)
			sb.WriteByte('|')
		}
		return petalsKey{
			run:        s.petalsRun,
			closing:    s.petalsClosing,
			count:      len(ps),
			stowed:     s.stowedCount(),
			trayCount:  s.TrayCount(),
			ctStickers: len(s.ClickThroughStickers()),
			skin:       theme.Skin(),
			sig:        sb.String(),
		}
	})
	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		ui.Dynamic(func() {
			_ = pk.Get()
			ps := s.petalList()
			col := ui.Column().Key("petals").Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(6, 10, 14, 6), style.Gap(8), style.Justify(style.End), style.Align(style.End))
			col.OnHover(func(in bool) { s.petalsIn = in })
			col.Children(func() {
				// Quick desktop magic pills: Temporary Material Tray / Drop Portal & Click-Through Sticker Restore.
				if !s.petalsClosing {
					accent := s.consoleAccent()
					ui.Row().Key("petals-magic-bar").Style(style.Gap(6), style.Align(style.Center), style.Justify(style.End)).Children(func() {
						if ct := len(s.ClickThroughStickers()); ct > 0 {
							lbl := fmt.Sprintf(s.tr("恢复贴纸 · %d", "Restore · %d"), ct)
							ui.Row().Key("petal-restore-stickers").Style(
								style.Height(30), style.Padding(0, 10), style.Gap(5), style.Radius(999),
								style.Background(accent.Primary), style.Align(style.Center),
								style.Cursor(style.CursorPointer), style.Shadow(theme.Elev2),
							).Role(ui.RoleButton).Label(lbl).Children(func() {
								ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(accent.OnPrimary), style.SingleLine(true))
							}).OnClick(func() {
								s.hidePetals()
								s.RestoreAllClickThroughStickers()
							})
						}
						trayLabel := s.tr("收集筐", "Tray")
						if n := s.TrayCount(); n > 0 {
							trayLabel = fmt.Sprintf("%s · %d", trayLabel, n)
						}
						ui.Row().Key("petal-drop-portal").Style(
							style.Height(30), style.Padding(0, 11), style.Gap(5), style.Radius(999),
							style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
							style.Hover(style.Background(theme.SecContainer)),
							style.Align(style.Center), style.Cursor(style.CursorPointer), style.Shadow(theme.Elev2),
						).Role(ui.RoleButton).Label(s.tr("打开收集筐 / 任意门", "Open Drop Portal / Tray")).Children(func() {
							ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(accent.Primary), style.NoShrink(true))
							ui.Text(trayLabel).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
						}).OnClick(func() {
							s.hidePetals()
							s.ToggleDropPortal()
						})
					})
				}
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
							style.Height(36), style.Padding(0, 14, 0, 11), style.Gap(8), style.Radius(999),
							style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
							style.Align(style.Center), style.Cursor(style.CursorPointer),
							style.Origin(1, 0.5),
							style.Shadow(theme.Elev2),
						)
						if !s.petalsClosing {
							st = style.Of(st,
								style.Hover(style.Background(theme.SecContainer), style.X(-4), style.Scale(1.03)),
								style.Pressed(style.Scale(0.94)),
								ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
							)
						}
						b := ui.Row().Key(p.label).Group().Style(st).Label(p.label).Role(ui.RoleButton)
						b.Children(func() {
							ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(p.tone.Fill), style.NoShrink(true))
							ui.Text(p.label).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.GroupHover(style.TextColor(theme.OnSecContainer)), style.SingleLine(true))
							if p.sub != "" {
								ui.Text(p.sub).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true))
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
