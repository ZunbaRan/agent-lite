package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/plugindsl"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// The card frame, as the prototype's .win: a header in the app's tone with
// a grip, the title, the card's id in mono, the agent's badge and a round
// close button; the body below; a resize grip in the corner. While the
// agent works on the card, a ring turns around it and its pointer moves
// to the row it changes.

// cardSize returns a card's default mobile-adapted size (356–384px wide so
// single cards read like crisp smartphone apps with zero horizontal scrolling).
func cardSize(id string) (int, int) {
	switch id {
	case "todo:list":
		return 356, 460
	case "builtin:catalog":
		return 372, 540
	case "note:list", "snippet:list":
		return 356, 430
	case "reminder:list":
		return 356, 360
	case "timer:list":
		return 364, 410
	case "builtin:settings":
		return 392, 590
	case "builtin:setting":
		return 364, 184
	case "builtin:permissions":
		return 392, 470
	case "builtin:workspace":
		return 324, 620
	case "disk:analyzer":
		return 388, 610
	case "builtin:mcp", "builtin:skills", "builtin:apps", "builtin:tasks":
		return 368, 490
	case "clip:history", "today:brief":
		return 364, 460
	case "builtin:trace":
		return 368, 490
	case "builtin:tools":
		return 360, 470
	case "builtin:detail":
		return 364, 460
	case "builtin:diff":
		return 440, 380
	}
	if strings.HasPrefix(id, "pinned:") {
		return 376, 460
	}
	return fragW, fragH
}

// maxAutoCardHeight caps auto-sized cards at 2/3 of the display work area height
// so cards expand to fit their full content when possible, while truly long
// content scrolls cleanly instead of taking over the whole screen.
func maxAutoCardHeight(work rect) int {
	if work.Height <= 0 {
		return 600
	}
	return max(360, work.Height*2/3)
}

// maxAutoCardWidth keeps wide split-PC modules safely inside the display area.
func maxAutoCardWidth(work rect) int {
	if work.Width <= 0 {
		return 720
	}
	return min(760, max(380, work.Width-120))
}

// naturalCardSize computes a card's ideal uncompacted (width, height):
//   - Width: honors explicit split-PC module widths (card.Width, L2 view
//     preferred_width, or wide Blueprint Board col_span >= 7), otherwise uses
//     mobile-adapted widths to avoid horizontal scrollbars.
//   - Height: fits full content (via runtime measuredH or block height estimate)
//     capped at 2/3 of the screen work area height.
func (s *Shell) naturalCardSize(f *fragment, work rect) (int, int) {
	w, h := cardSize(f.id)
	maxH := maxAutoCardHeight(work)
	maxW := maxAutoCardWidth(work)

	if f.pinnedCard != nil {
		if f.pinnedCard.Width > 0 {
			w = clamp(f.pinnedCard.Width, 320, maxW)
		} else {
			// Give comparison tables generous breathing room so titles & columns don't truncate.
			for _, b := range f.pinnedCard.Blocks {
				if b.Type == "compare" && b.Compare != nil {
					want := 480
					if len(b.Compare.Headers) >= 4 {
						want = 560
					}
					w = clamp(want, w, maxW)
					break
				}
			}
		}
		if f.measuredH > 0 {
			h = clamp(f.measuredH, 240, maxH)
		} else {
			h = clamp(estimateDesktopCardHeight(f.pinnedCard, w), 260, maxH)
		}
		return w, h
	}

	// L2 self-built apps: honor explicit view preferred_width (split PC modules)
	// or wide Blueprint Board slot col_span (>= 7 of 12 cols).
	if s.plugins != nil {
		if p, ok := s.plugins.ByView(f.id); ok && !p.Builtin {
			if p.ViewsPath != "" {
				if spec, err := plugindsl.LoadViews(p.ViewsPath); err == nil {
					if vw, ok := spec.View(f.id); ok && vw.PreferredWidth > 0 {
						w = clamp(vw.PreferredWidth, 320, maxW)
					}
				}
			}
			if w == fragW {
				if _, sl := s.findBlueprint(f.id); sl != nil && sl.ColSpan >= 7 {
					w = clamp(sl.ColSpan*64, 440, maxW)
				}
			}
		}
	}

	if f.measuredH > 0 {
		h = clamp(f.measuredH, 240, maxH)
	} else {
		h = min(h, maxH)
	}
	return w, h
}

// ownCardSize returns the card's "own" (original/remembered) width and height:
// the size the user manually dragged it to if any, otherwise its natural
// content-fitted size. Preserved untouched across Stack and By group compaction.
func (s *Shell) ownCardSize(f *fragment, work rect) (int, int) {
	if f.userSize != nil && f.userSize[0] >= 260 && f.userSize[1] >= 200 {
		w, h := f.userSize[0], f.userSize[1]
		if work.Width > 0 {
			w = min(w, max(260, work.Width-32))
		}
		if work.Height > 0 {
			h = min(h, max(200, work.Height-32))
		}
		return w, h
	}
	return s.naturalCardSize(f, work)
}

// isCompacted reports whether f is currently shrunk into a uniform Stack or
// By group pile (so auto-fit height must not fight the uniform pile frame).
func (f *fragment) isCompacted() bool {
	if f.stowed || f.autoStow || f.inBoard != "" {
		return true
	}
	switch f.s.frags.mode {
	case "stack":
		return true
	case "group":
		return f.loose == nil
	}
	return false
}

// noteContentHeight records the card's full unclipped content height measured
// from layout and, if the user hasn't manually resized it and it isn't
// compacted in a Stack/Group pile, smoothly fits the window height up to 2/3 of
// the screen height.
func (f *fragment) noteContentHeight(contentH float32) {
	if contentH <= 0 {
		return
	}
	work := f.s.frags.work
	if work.Height == 0 && f.s.panel != nil {
		work = f.s.cardArea().work
	}
	// 54px header + 26px body vertical padding + 8px breathing cushion.
	minH := 240
	if f.id == "timer:list" {
		minH = 380 // never clip big countdown clock or +5 min / Stop buttons
	}
	fullH := clamp(int(contentH+0.5)+88, minH, maxAutoCardHeight(work))
	f.measuredH = fullH
	if f.userSize != nil || f.resizing || f.isCompacted() || f.win == nil || f.s.panel == nil || time.Since(f.draggedAt) < 350*time.Millisecond {
		return
	}
	if f.autoFitH == fullH {
		return
	}
	b := f.win.Bounds()
	curH := b.Height - 2*cardPad
	if abs(curH-fullH) <= 10 {
		f.autoFitH = fullH
		return
	}
	f.autoFitH = fullH
	go mygo.RunOnMain(func() {
		if f.win == nil || f.resizing || f.userSize != nil || f.isCompacted() || f.s.quitting || time.Since(f.draggedAt) < 350*time.Millisecond {
			return
		}
		wb := f.win.Bounds()
		w := wb.Width - 2*cardPad
		x := wb.X + cardPad
		y := wb.Y + cardPad
		if work.Height > 0 {
			maxY := work.Y + work.Height - dockRoom - fullH
			if y > maxY {
				y = max(work.Y+cardGap, maxY)
			}
		}
		next := rect{X: x, Y: y, Width: w, Height: fullH}
		if f.loose != nil {
			r := next
			f.loose = &r
		}
		f.moving = true
		f.win.SetBounds(rect{X: next.X - cardPad, Y: next.Y - cardPad, Width: next.Width + 2*cardPad, Height: next.Height + 2*cardPad})
		f.placed = &next
		f.moving = false
	})
}

// cardTone is the color of a card's header.
func (f *fragment) tone() theme.Tone {
	if f.pinnedCard != nil {
		return theme.ToneByName(f.pinnedCard.Tone)
	}
	switch f.id {
	case "builtin:catalog", "builtin:settings", "builtin:skills", "builtin:tasks", "builtin:workspace":
		return theme.ToneFor("agent")
	case "builtin:mcp":
		return theme.Tone{Fill: theme.Blue, On: theme.PureWhite}
	case "builtin:apps":
		return theme.Tone{Fill: theme.Teal, On: theme.PureWhite}
	case "builtin:trace", "builtin:tools", "builtin:diff":
		return theme.Tone{Fill: theme.Graph, On: theme.White}
	case "builtin:detail":
		if e := f.s.findEv(f.s.trace.detail); e != nil {
			return evTone(e)
		}
		if f.s.trace.detail.hook != "" {
			return theme.Tone{Fill: theme.Hook, On: theme.White}
		}
		return theme.Tone{Fill: theme.Graph, On: theme.White}
	}
	if p, ok := f.s.plugins.ByView(f.id); ok && !p.Builtin {
		return theme.ToneByName(p.Manifest.Tone)
	}
	return toneOf(f.id)
}

// seed returns the fragment's V6 Material 3 Expressive HCT SeedPalette.
func (f *fragment) seed() theme.SeedPalette {
	if f.pinnedCard != nil && f.pinnedCard.Tone != "" {
		return theme.Seed(f.pinnedCard.Tone)
	}
	if f.id == "builtin:catalog" {
		return theme.Seed(theme.SeedIris)
	}
	if p, ok := f.s.plugins.ByView(f.id); ok && !p.Builtin && p.Manifest.Tone != "" {
		return theme.Seed(p.Manifest.Tone)
	}
	return theme.Seed(f.id)
}

// glyph returns the short icon glyph shown inside the card's 4-leaf Clover badge.
func (f *fragment) glyph() string {
	switch f.id {
	case "today:brief":
		return "☀"
	case "todo:list":
		return "✓"
	case "note:list":
		return "✎"
	case "reminder:list":
		return "!"
	case "timer:list":
		return "◷"
	case "clip:list", "snippet:list":
		return "⌘"
	case "builtin:apps":
		return "▦"
	case "builtin:mcp":
		return "⚡"
	case "builtin:catalog":
		return "✦"
	case "builtin:skills":
		return "✦"
	case "builtin:tasks":
		return "⚡"
	case "builtin:settings":
		return "⚙"
	}
	if strings.HasPrefix(f.id, "ledger:") {
		return "¥"
	}
	return "◆"
}

// hasHeroWash reports whether this floating card should show the optional
// V6 Hero-only top-right organic corner wash (strictly limited to hero status
// cards and active running timers).
func (f *fragment) hasHeroWash() bool {
	if f.id == "today:brief" || f.id == "builtin:catalog" {
		return true
	}
	if f.id == "timer:list" && len(f.s.data.Timers.Running()) > 0 {
		return true
	}
	if f.id == "builtin:tasks" && f.s.runningBGCount() > 0 {
		return true
	}
	return false
}

// sub is the mono line under the title: the card's id, or where it is.
func (f *fragment) sub() string {
	if f.pinnedCard != nil {
		return "Pinned UI"
	}
	s := f.s
	switch f.id {
	case "builtin:trace":
		if t := s.shownTurn(); t != nil {
			return fmt.Sprintf("turn %d of %d · pi-go", t.n, len(s.trace.turns))
		}
		return "pi-go · in-process"
	case "builtin:tools":
		return "Trace › list"
	case "builtin:detail":
		if t := s.turnByID(s.trace.detail.turn); t != nil {
			return fmt.Sprintf("Trace › turn %d › step", t.n)
		}
		return "Tools & hooks › detail"
	case "builtin:diff":
		if e := s.findEv(s.trace.diff); e != nil {
			return "Detail › " + e.name
		}
		return "diff"
	}
	return f.id
}

// cardPad is transparent breathing room around a card (or stowed pill)
// window so drop shadows, ±4° stacked card tilts (~12px corner swing), and
// protruding masking tape stay unclipped while keeping IOSurface area compact.
const cardPad = 16

// view is a card's window content.
func (f *fragment) view(c *ui.Context) {
	s := f.s
	s.runQueued()
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	tone := f.tone()
	if f.stowed || f.autoStow {
		f.pillView(c)
		return
	}
	c.OnShortcut(0, ui.KeyEscape, func() { s.closeFragment(f, "user") })
	s.drainToasts(c)

	pad := float32(0)
	if s.panel != nil {
		pad = cardPad
	}
	w := s.working(f)
	stacked := s.frags.mode == "stack"
	grouped := s.frags.mode == "group" && f.loose == nil
	wrap := ui.Box(c.Key("cwrap")).Fill().Padding(pad)
	wrap.Children(func() {
		// cardTilt rotates the whole card + protruding tape together in Stack
		// mode (matching prototype .win.stacked) and gently lifts on hover.
		tilt := ui.Box(c.Key("ctilt")).Fill().TransformOrigin(0.5, 0.5)
		rot := tilt.AnimateTo("rot", f.rot, curve(curveSpring, 380))
		liftY := float32(0)
		if (stacked || grouped) && f.hovered {
			liftY = -6
		}
		ty := tilt.AnimateTo("slift", liftY, snap)
		tilt.Rotate(rot).Translate(0, ty)
		tilt.Children(func() {
			box := ui.Column(c.Key("card")).Fill().Radius(22).Background(theme.Paper).ClipX().ClipY().
				Border(1, ui.RGBA(23, 21, 28, 0.08)).
				Shadow(0, 16, 30, -14, ui.RGBA(0, 0, 0, 0.55))
			if stacked {
				box.Border(1.5, ui.Hex("#E9E2D5")).
					Shadow(0, 18, 30, -12, ui.RGBA(0, 0, 0, 0.6))
			} else if grouped {
				box.Border(1.5, ui.RGBA(255, 255, 255, 0.72)).
					Shadow(0, 18, 34, -12, ui.RGBA(0, 0, 0, 0.62))
			}
			applyCardEntrance(box, s.settings.get().CardMotion, f.run)
			f.hovered = box.Hovered()
			if w != nil {
				// The agent's ring: lime, lilac and mint turning; amber while it
				// waits for you.
				if w.wait {
					a := 0.35 + 0.65*(0.5+0.5*float32(box.Loop("agwait", 1200*time.Millisecond, ui.Bounce(ui.EaseInOut))))
					box.Border(3, theme.Sun.Alpha(a))
				} else {
					ang := box.Loop("agring", 1600*time.Millisecond, ui.Linear) * 360
					box.Border(3, ui.Color{}).BorderConicGradient(ui.ConicGradient{Angle: ang, Oklab: true,
						Stops: []ui.GradientStop{{Color: theme.Lime, At: 0}, {Color: theme.Lilac, At: 0.33}, {Color: theme.Mint, At: 0.66}, {Color: theme.Lime, At: 1}}})
				}
				c.After(time.Until(w.until) + 50*time.Millisecond)
			}
			box.Children(func() {
				if f.hasHeroWash() {
					kit.OrganicWashOverlay(c, "hwash", f.seed())
				}
				f.headerView(c, tone, w)
				body := ui.Column(c.Key("fb")).Grow(1).MinHeight(0).MinWidth(0).ClipX().Padding(12, 14, 14, 14).Gap(10)
				body.Children(func() { f.body(c) })
				f.toastView(c)
				f.resizeGrip(c)
				if w != nil {
					f.pointer(c, w)
				} else {
					f.ptrShown = false
				}
			})
			if stacked {
				// Masking tape sits OUTSIDE box's clip so it cleanly protrudes
				// above the card's top border, just like the prototype's .tape.
				ui.Box(c.Key("tape")).Absolute().Top(-5).Left(0).Right(0).Height(20).PassThrough().Children(func() {
					t := ui.Box(c.Key("strip")).Size(84, 20).Margin(0, ui.Auto).Radius(2).Background(ui.RGBA(255, 255, 255, 0.6)).
						Shadow(0, 2, 4, 0, ui.RGBA(0, 0, 0, 0.14)).Rotate(-3)
					s.enter(c, t, fmt.Sprint("f:", f.inst, ":tape"), posePopIn, ui.Pose{}, delayed(curve(curveSpring, 450), 120*time.Millisecond))
				})
			}
		})
	})
}

func (f *fragment) headerView(c *ui.Context, _ theme.Tone, w *cardWork) {
	s := f.s
	bp, _ := s.findBlueprint(f.id)
	seed := f.seed()
	// V6 Material 3 Expressive clean paper header: zero thick candy bar;
	// 4-leaf Clover identity badge in the App's Seed Container + crisp title.
	hdrRow := ui.Row(c.Key("fh")).Padding(10, 10, 8, 12).Gap(8).MinHeight(44).AlignItems(ui.Center).
		Background(ui.Transparent).DragWindow()
	if s.settings.get().DeveloperMode {
		hdrRow.Tooltip(f.sub())
	}
	hdrRow.Children(func() {
		kit.CloverIcon(c, "clover", seed, s.appIcon(f.id), 30)
		ui.Text(c, f.title()).Font(theme.Display).FontSize(14.5).FontWeight(800).
			LetterSpacing(-0.22).LineHeight(1.1).TextColor(theme.Ink).SingleLine().Grow(1).MinWidth(0)
		if w != nil {
			label, fg := "Agent · "+w.verb, seed.OnPrimary
			if w.wait {
				label, fg = "Agent · waiting for you", theme.WaitFg
			}
			bg := seed.Primary
			if w.wait {
				bg = theme.WaitBg
			}
			b := ui.Row(c.Key("agb")).Gap(6).AlignItems(ui.Center).Padding(2, 8, 2, 6).Radius(999).Background(bg)
			s.enter(c, b, "f:"+f.inst+":agb", posePopIn, ui.Pose{}, curve(curveSpring, 400))
			b.Children(func() {
				theme.Mark(c, 4.5, true, c.Now())
				ui.Text(c, label).FontSize(10.5).FontWeight(750).TextColor(fg).SingleLine()
			})
		}
		if bp != nil {
			boardLabel := s.tr("工作台", "Board")
			boardTip := s.tr("展开为完整工作台", "Open "+bp.Title+" board")
			if bp.ID == "system-console" {
				boardLabel = s.tr("控制台", "Console")
				boardTip = s.tr("合体展开为完整系统控制台", "Open full System Console")
			}
			b := ui.Box(c.Key("bp")).Padding(3, 10).MinHeight(26).Radius(10).Background(seed.Container).
				Cursor(ui.CursorPointer).Label(s.tr("展开 "+boardLabel, "Assemble "+bp.Title)).Tooltip(boardTip).Shrink(0)
			fg := seed.OnContainer
			if b.Hovered() {
				b.Background(seed.Primary).Radius(999)
				fg = seed.OnPrimary
			}
			if b.Children(func() {
				ui.Text(c, boardLabel).FontSize(11).FontWeight(700).TextColor(fg).Margin(ui.Auto).SingleLine()
			}).Clicked() {
				s.AssembleBoardFocused(bp.ID, f.id)
			}
		}
		if iconBtn(c, "close", s.tr("关闭 "+f.title(), "Close "+f.title()), iconClose, iconStyle{size: 26, fg: theme.Ink3, hover: theme.Paper2, turn: 90, iconPx: 13}) {
			s.closeFragment(f, "user")
		}
	})
}

// resizeGrip is the corner handle: dragging it resizes the card, which
// then stays where the user put it. Uses Dragged(dx, dy) (pointer-captured
// across the entire drag even when the cursor leaves the corner box).
func (f *fragment) resizeGrip(c *ui.Context) {
	g := ui.Box(c.Key("resize")).Absolute().Right(0).Bottom(0).Size(26, 26).Padding(0, 4, 4, 0).
		Label(f.s.tr("调整大小 "+f.title(), "Resize "+f.title())).Role(ui.RoleButton).Cursor(ui.CursorResizeNWSE).Opacity(0.7)
	dx, dy, held := g.Dragged()
	if g.Hovered() || held {
		g.Opacity(1)
	}
	if held && f.win != nil && f.s.panel != nil {
		if !f.resizing {
			f.animGen++
			f.resizing = true
			b := f.win.Bounds()
			f.resizeW, f.resizeH = float64(b.Width), float64(b.Height)
			if f.rot != 0 {
				f.rot = 0
			}
		}
		if dx != 0 || dy != 0 {
			f.resizeW += float64(dx)
			f.resizeH += float64(dy)
			b := f.win.Bounds()
			nw := max(260+2*cardPad, int(f.resizeW+0.5))
			nh := max(200+2*cardPad, int(f.resizeH+0.5))
			if nw != b.Width || nh != b.Height {
				f.resizeGen++
				gen := f.resizeGen
				next := rect{X: b.X, Y: b.Y, Width: nw, Height: nh}
				go mygo.RunOnMain(func() {
					if f.win == nil || f.resizeGen != gen || f.s.quitting {
						return
					}
					f.moving = true
					f.win.SetBounds(next)
					f.moving = false
				})
			}
		}
	} else if f.resizing {
		f.resizing = false
		go mygo.RunOnMain(func() {
			if f.win != nil && !f.resizing {
				f.s.cardResized(f)
			}
		})
	}
	g.Children(func() {
		ui.Icon(c, iconGrow).FontSize(12).TextColor(theme.Ink3).Margin(ui.Auto, 0, 0, ui.Auto)
	})
}

// pointer is the agent's own pointer: a lime arrow labelled "Agent ·
// adding", drawn inside the card. It is not your cursor. It moves to the
// row the agent changes and waits at the corner while you are on the
// card.
func (f *fragment) pointer(c *ui.Context, w *cardWork) {
	cb := c.Root().LayoutBounds()
	tx, ty := float32(70), float32(120)
	switch w.target {
	case "header":
		tx, ty = max(64, cb.W*0.42), 20
	case "resize":
		tx, ty = max(64, cb.W-26), max(64, cb.H-26)
	default:
		if r, ok := f.rowPos[w.row]; ok && w.row != "" {
			tx, ty = r.X+min(r.W*0.55, 170), r.Y+r.H*0.5
		}
	}
	if w.wait {
		tx, ty = cb.W-200, 64 // at the card's corner, out of your way
	}
	gone := time.Now().After(w.until) && !w.live && !w.wait
	p := ui.Box(c.Key("acur")).Absolute().Left(0).Top(0).PassThrough()
	if !f.ptrShown {
		f.ptrShown = true
		p.Jump("ax", -24)
		p.Jump("ay", ty+40)
	}
	x := p.AnimateTo("ax", tx, curve(curveGlide, 650))
	y := p.AnimateTo("ay", ty, curve(curveGlide, 650))
	op := p.AnimateTo("aop", map[bool]float32{true: 0, false: 1}[gone], curve(curveOut, 400))
	p.Translate(x, y).Opacity(op).Shadow(0, 4, 8, 0, ui.RGBA(0, 0, 0, 0.45))
	p.Children(func() {
		arrow := iconAgentArrow
		label, fg := "Agent · "+w.verb, theme.Lime
		if w.wait {
			arrow, label, fg = iconAgentWait, "Agent · waiting for you", theme.Sun
		}
		a := ui.Box(c.Key("arrow"))
		press := a.Keyframes("press", []ui.Keyframe{{Value: 1}, {At: 175 * time.Millisecond, Value: 0.8}, {At: 350 * time.Millisecond, Value: 1, Ease: curveSpring}}, ui.KeyframeOptions{Run: w.click})
		a.Scale(press, press).Children(func() { ui.Image(c, arrow).Size(22, 24) })
		ui.Row(c.Key("acur-l")).Absolute().Left(16).Top(18).Gap(6).AlignItems(ui.Center).Padding(3, 8, 3, 6).Radius(8).Background(theme.Ink).Children(func() {
			theme.Mark(c, 5, true, c.Now())
			ui.Text(c, label).FontSize(10.5).FontWeight(750).TextColor(fg).NoWrap()
		})
		// A click ripples out from the tip.
		if w.click > 0 {
			r := ui.Box(c.Key("ripple")).Absolute().Left(-15).Top(-15).Size(36, 36).Radius(18).Border(2.5, ui.Hex("#9BD62A")).PassThrough()
			k := r.Keyframes("rip", []ui.Keyframe{{Value: 0.2}, {At: 700 * time.Millisecond, Value: 1.7, Ease: curveOut}}, ui.KeyframeOptions{Run: w.click})
			fade := r.Keyframes("ripo", []ui.Keyframe{{Value: 1}, {At: 700 * time.Millisecond, Value: 0, Ease: curveOut}}, ui.KeyframeOptions{Run: w.click})
			r.Scale(k, k).Opacity(fade)
		}
	})
}

// rowFxStyle gives a row the agent's effect: lime for what it wrote,
// tomato for what it flagged.
func (f *fragment) rowFxStyle(c *ui.Context, row ui.Element, id string) *rowEffect {
	if f.rowPos == nil {
		f.rowPos = map[string]ui.Rect{}
	}
	f.rowPos[id] = row.LayoutBounds()
	e := f.s.fx(id)
	if e == nil {
		return nil
	}
	switch e.kind {
	case "ag":
		row.Radius(10).LinearGradient(ui.LinearGradient{From: theme.Lime.Alpha(0.28), To: theme.Lime.Alpha(0.05), Angle: 90})
	case "flag":
		row.Radius(10).LinearGradient(ui.LinearGradient{From: theme.Tomato.Alpha(0.14), To: theme.Tomato.Alpha(0), Angle: 90})
		k := row.Keyframes("flag"+id, []ui.Keyframe{{Value: 0}, {At: 700 * time.Millisecond, Value: 1, Ease: curveOut}})
		row.Shadow(0, 0, 0, 10*k, theme.Tomato.Alpha(0.6*(1-k)))
	}
	c.After(time.Until(e.until) + 30*time.Millisecond)
	return e
}

// typingCaret is the agent's caret after a row it is writing.
func typingCaret(c *ui.Context, e *rowEffect) {
	if e == nil || time.Now().After(e.typing) {
		return
	}
	b := ui.Box(c.Key("typing")).Size(2, 14).Background(ui.Hex("#6E9A12")).Margin(0, 0, 0, 2)
	if (time.Now().UnixMilli()/400)%2 == 1 {
		b.Opacity(0)
	}
	c.After(100 * time.Millisecond)
}

// toastView is a card's toast, as the prototype's: an ink bar at the
// bottom with a sun Undo.
func (f *fragment) toastView(c *ui.Context) {
	t := f.toast
	if t == nil || time.Now().After(t.until) {
		f.toast = nil
		return
	}
	c.After(time.Until(t.until) + 20*time.Millisecond)
	bar := ui.Row(c.Key(fmt.Sprint("toast", t.n))).Absolute().Left(12).Right(12).Bottom(12).
		Background(theme.Ink).Radius(14).Padding(7, 8, 7, 14).Gap(8).AlignItems(ui.Center).
		Shadow(0, 10, 22, -10, ui.RGBA(0, 0, 0, 0.45)).Role(ui.RoleStatus)
	f.s.enter(c, bar, fmt.Sprint("f:", f.inst, ":toast:", t.n), poseDealIn, ui.Pose{}, curve(curveSpring, 550))
	bar.Children(func() {
		ui.Text(c, t.msg).FontSize(12).TextColor(theme.White).Grow(1)
		if t.undo != nil {
			undoLbl := f.s.tr("撤销", "Undo")
			b := ui.Box(c.Key("undo")).Padding(2, 11).MinHeight(24).Radius(999).Background(theme.Sun).Cursor(ui.CursorPointer).Label(undoLbl)
			if b.Hovered() {
				b.AnimatePose(ui.Pose{Scale: 1.08}, snap)
			} else {
				b.AnimatePose(ui.Pose{}, snap)
			}
			if b.Children(func() {
				ui.Text(c, undoLbl).FontSize(12).FontWeight(700).TextColor(theme.Ink).Margin(ui.Auto)
			}).Clicked() {
				t.undo()
				f.toast = nil
				f.s.invalidate()
			}
		}
	})
}

// cardToast shows a toast in f, with Undo when undo is set.
func (f *fragment) cardToast(msg string, undo func()) {
	n := 1
	if f.toast != nil {
		n = f.toast.n + 1
	}
	f.toast = &cardToastState{msg: msg, undo: undo, until: time.Now().Add(6 * time.Second), n: n}
	f.s.invalidate()
}

type cardToastState struct {
	msg   string
	undo  func()
	until time.Time
	n     int
}

// body is the card's content.
func (f *fragment) body(c *ui.Context) {
	switch f.id {
	case "builtin:catalog":
		f.catalog(c)
	case "todo:list":
		f.todos(c)
	case "note:list":
		f.notes(c)
	case "reminder:list":
		f.reminders(c)
	case "timer:list":
		f.timers(c)
	case "clip:history":
		f.clips(c)
	case "snippet:list":
		f.snippets(c)
	case "today:brief":
		f.today(c)
	case "builtin:mcp":
		f.mcpManagerView(c)
	case "builtin:skills":
		f.skillsManagerView(c)
	case "builtin:apps":
		f.appsManagerView(c)
	case "builtin:tasks":
		f.bgTasksView(c)
	case "builtin:settings":
		f.settingsView(c)
	case "builtin:setting":
		f.singleSettingView(c)
	case "builtin:permissions":
		f.permissionsView(c)
	case "builtin:workspace":
		f.workspaceCardView(c)
	case "disk:analyzer":
		f.macPulseView(c)
	case "builtin:trace":
		f.traceView(c)
	case "builtin:tools":
		f.toolsView(c)
	case "builtin:detail":
		f.detailView(c)
	case "builtin:diff":
		f.diffView(c)
	default:
		if f.pinnedCard != nil {
			f.pinnedCardView(c)
			return
		}
		if p, ok := f.s.plugins.ByView(f.id); ok && !p.Builtin {
			f.externalPluginView(c, p)
			return
		}
		fine(c, "This view isn't available.")
	}
}
