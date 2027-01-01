package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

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
	case "calendar:view":
		return 396, 570
	case "calendar:gantt":
		return 620, 490
	case "builtin:ideas":
		return 384, 500
	case "builtin:rules":
		return 404, 530
	case "builtin:connectors":
		return 404, 520
	case "builtin:artifacts":
		return 424, 540
	case "builtin:inbox":
		return 408, 540
	case "builtin:a2a":
		return 418, 560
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
	case "builtin:update":
		return 384, 480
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
	if w, h, ok := surfaceCardSize(id); ok {
		return w, h
	}
	if isSplashID(id) {
		return 376, 536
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
			// Give comparison tables, tabs, and rich list/timeline cards generous width so text wraps cleanly.
			want := w
			for _, b := range f.pinnedCard.Blocks {
				switch b.Type {
				case "compare":
					if b.Compare != nil {
						cw := 480
						if len(b.Compare.Headers) >= 4 {
							cw = 560
						}
						want = max(want, cw)
					}
				case "tabs":
					want = max(want, 520)
				case "list":
					for _, it := range b.Items {
						if len([]rune(it.Title))+len([]rune(it.Meta)) > 40 {
							want = max(want, 520)
							break
						}
					}
				case "timeline":
					want = max(want, 480)
				}
			}
			w = clamp(want, w, maxW)
		}
		if f.measuredH > 0 {
			h = clamp(f.measuredH, 240, maxH)
		} else {
			h = clamp(estimateDesktopCardHeight(f.pinnedCard, w), 260, maxH)
		}
		return w, h
	}

	// L2 self-built apps: honor explicit view preferred_width (split PC modules),
	// poster splash dimensions, or wide Blueprint Board slot col_span (>= 7 of 12 cols).
	if s.plugins != nil {
		if p, ok := s.plugins.ByView(f.id); ok && !p.Builtin {
			if p.Manifest.SplashView != "" && p.Manifest.SplashView == f.id {
				return 376, min(536, maxH)
			}
			if p.ViewsPath != "" {
				if !f.cachedPrefWSet {
					f.cachedPrefWSet = true
					if spec, err := plugindsl.LoadViews(p.ViewsPath); err == nil {
						if vw, ok := spec.View(f.id); ok && vw.PreferredWidth > 0 {
							f.cachedPrefW = vw.PreferredWidth
						}
					}
				}
				if f.cachedPrefW > 0 {
					w = clamp(f.cachedPrefW, 320, maxW)
				}
			}
			if w == fragW {
				if _, sl := s.findBlueprint(f.id); sl != nil && sl.ColSpan >= 7 {
					w = clamp(sl.ColSpan*64, 440, maxW)
				}
			}
		}
	}

	if sid, ok := ParseSurfaceFragmentID(f.id); ok {
		surfMaxW := maxW
		surfMaxH := maxH
		wideWorkspace := false
		if spec, found := f.lookupOwnSurface(); found {
			if spec.DefaultW > surfMaxW {
				wideWorkspace = true
				if work.Width > 0 {
					surfMaxW = max(surfMaxW, work.Width-80)
				} else {
					surfMaxW = spec.DefaultW
				}
			}
			if spec.DefaultH > surfMaxH {
				if work.Height > 0 {
					surfMaxH = max(surfMaxH, work.Height-80)
				} else {
					surfMaxH = spec.DefaultH
				}
			}
			if spec.DefaultW > 0 {
				w = clamp(spec.DefaultW, 320, surfMaxW)
			}
			if spec.DefaultH > 0 {
				h = spec.DefaultH
			}
		}
		minH := 240
		if strings.HasPrefix(sid, "setting:") && isCompactSettingSurface(strings.TrimPrefix(sid, "setting:")) {
			minH = 180
		}
		if f.measuredH > 0 && !wideWorkspace {
			h = clamp(f.measuredH, minH, surfMaxH)
		} else {
			h = clamp(h, minH, surfMaxH)
		}
		return w, h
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
	} else if sid, ok := ParseSurfaceFragmentID(f.id); ok && strings.HasPrefix(sid, "setting:") && isCompactSettingSurface(strings.TrimPrefix(sid, "setting:")) {
		minH = 180
	}
	fullH := clamp(int(contentH+0.5)+88, minH, maxAutoCardHeight(work))
	f.measuredH = fullH
	if f.userSize != nil || f.resizing || f.isCompacted() || f.win == nil || f.s.panel == nil || time.Since(f.draggedAt) < 350*time.Millisecond {
		return
	}
	if f.autoFitH == fullH {
		return
	}
	// Never reallocate the OS window backing store via SetBounds while the
	// card's entrance animation is still in flight — coalesce into one single
	// fit right after the entrance completes.
	if rem := time.Until(f.entranceUntil); rem > 0 {
		f.autoFitGen++
		gen := f.autoFitGen
		hCopy := contentH
		time.AfterFunc(rem+20*time.Millisecond, func() {
			if f.s.quitting {
				return
			}
			f.s.onMainNoInv(func() {
				if f.autoFitGen != gen || f.win == nil || f.resizing || f.userSize != nil || f.isCompacted() {
					return
				}
				f.noteContentHeight(hCopy)
			})
		})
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
		f.setLiveSize(next.Width, next.Height)
		f.moving = false
	})
}

// cardTone is the color of a card's header.
func (f *fragment) tone() theme.Tone {
	if f.pinnedCard != nil {
		return theme.ToneByName(f.pinnedCard.Tone)
	}
	if _, ok := ParseSurfaceFragmentID(f.id); ok {
		if spec, found := f.lookupOwnSurface(); found && spec.Tone != "" {
			return theme.ToneFor(spec.Tone)
		}
		return theme.ToneFor("agent")
	}
	switch f.id {
	case "builtin:catalog", "builtin:settings", "builtin:skills", "builtin:tasks", "builtin:workspace", "builtin:ideas", "builtin:rules", "builtin:connectors", "builtin:artifacts":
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
	if _, ok := ParseSurfaceFragmentID(f.id); ok {
		if spec, found := f.lookupOwnSurface(); found && spec.Seed != "" {
			return theme.Seed(spec.Seed)
		}
		return theme.Seed(theme.SeedSlate)
	}
	if isSplashID(f.id) {
		return theme.Seed(f.s.splashSeed(f.id))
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
	if _, ok := ParseSurfaceFragmentID(f.id); ok {
		if spec, found := f.lookupOwnSurface(); found {
			return f.s.surfaceGlyph(spec)
		}
		return "◈"
	}
	switch f.id {
	case "today:brief":
		return "☀"
	case "todo:list":
		return "✓"
	case "calendar:view", "calendar:gantt":
		return "▦"
	case "builtin:ideas":
		return "✦"
	case "builtin:rules":
		return "§"
	case "builtin:connectors":
		return "⛓"
	case "builtin:artifacts":
		return "◈"
	case "builtin:inbox":
		return "✉"
	case "builtin:a2a":
		return "◎"
	case "note:list":
		return "✎"
	case "reminder:list":
		return "!"
	case "timer:list":
		return "◷"
	case "clip:history", "snippet:list":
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
	if f.isSplashCard() {
		return true
	}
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
	if sid, ok := ParseSurfaceFragmentID(f.id); ok {
		return "Board › " + sid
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
func (f *fragment) view() {
	// Direct mounts are also used by the headless renderer.
	if f.parked() {
		(&cardPane{current: f}).view()
		return
	}
	f.pane().view()
}

func (p *cardPane) view() {
	c := ui.Current()
	s := p.current.s
	s.attachView(c)
	s.trackCardPane(c, p)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))
	ui.Shortcut(ui.Cmd, ui.KeyK, s.toggleExplore)
	ui.Shortcut(ui.Alt, ui.KeyLeft, func() { p.current.travel(false) })
	ui.Shortcut(ui.Alt, ui.KeyRight, func() { p.current.travel(true) })
	ui.Shortcut(0, ui.KeyEscape, func() {
		f := p.current
		if f.page.menu != "" {
			f.page.menu = ""
			s.invalidate()
			return
		}
		s.requestPageClose(f)
	})

	type frameKey struct {
		page   *fragment
		stowed bool
		run    uint64
		motion string
	}
	fk := ui.NewMemo(func() frameKey {
		_ = s.revSig().Get()
		f := p.current
		return frameKey{page: f,
			stowed: f.stowed || f.autoStow,
			run:    f.run,
			motion: s.settings.get().CardMotion,
		}
	})

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		ui.Dynamic(func() {
			k := fk.Get()
			f := k.page
			if k.stowed {
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					f.pillView()
				})
				return
			}
			ui.Column().Key("page-"+f.inst).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { f.cardShellView(k.motion, k.run) })
		})
	})
}

func (f *fragment) cardShellView(motion string, run uint64) {
	c := ui.Current()
	s := f.s
	pad := float32(0)
	if s.panel != nil {
		pad = cardPad
	}
	hovered := ui.NewSignal(false)
	type chromeState struct {
		elevated bool
		th       *ui.Theme
	}
	chromeMemo := ui.NewMemo(func() chromeState {
		_ = s.revSig().Get()
		stacked := s.frags.mode == "stack"
		grouped := s.frags.mode == "group" && f.loose == nil
		return chromeState{elevated: stacked || grouped, th: s.themeSig().Get()}
	})
	workingMemo := ui.NewMemo(func() bool {
		_ = s.revSig().Get()
		return s.working(f) != nil
	})
	stackMemo := ui.NewMemo(func() bool {
		_ = s.revSig().Get()
		return s.frags.mode == "stack"
	})
	rot := ui.AnimateTo(func() float32 {
		_ = s.revSig().Get()
		return f.rot
	}, curve(curveSpring, 380))
	liftY := ui.AnimateTo(func() float32 {
		_ = s.revSig().Get()
		stacked := s.frags.mode == "stack"
		grouped := s.frags.mode == "group" && f.loose == nil
		if (stacked || grouped) && hovered.Get() {
			return -6
		}
		return 0
	}, snap)

	ui.Box().Key("cwrap").Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(pad)).Children(func() {
		// cardTilt rotates the whole card + protruding tape together in Stack
		// mode (matching prototype .win.stacked) and gently lifts on hover.
		ui.Box().Key("ctilt").Style(
			style.Width(style.Fill), style.Height(style.Fill), style.Origin(0.5, 0.5),
			ui.LivePose(func() style.Transform {
				r, y := rot.Get(), liftY.Get()
				if abs32(r) < 0.02 && abs32(y) < 0.05 {
					return style.Transform{}
				}
				return style.Transform{Rotate: r, Y: y}
			}),
		).Children(func() {
			box := ui.Column().Key("card").Style(
				style.Width(style.Fill), style.Height(style.Fill),
				style.Radius(22), style.Overflow(style.Clip),
				style.Dynamic(func() style.Attr {
					ch := chromeMemo.Get()
					border := theme.Line
					if ch.elevated {
						border = theme.Outline
					}
					// Use Elev2 (24px blur) instead of Elev3 (48px blur): fits cleanly
					// inside cardPad=16 with zero edge clipping and 4× lower Gaussian
					// blur cost during 60–120Hz pop-out & resize animations.
					return style.Of(
						style.Background(theme.SurfaceLowest),
						style.BorderWidth(1), style.BorderColor(border),
						style.Shadow(theme.Elev2),
					)
				}),
			).OnHover(func(in bool) {
				f.hovered = in
				hovered.Set(in)
			})
			applyCardEntrance(box, motion, run)

			box.Children(func() {
				cardHost := theme.HostLite
				if strings.HasPrefix(f.id, "surface:") {
					cardHost = theme.HostCard
				}
				cardLookCtx := func() theme.LookCtx {
					sz := f.liveSizeSig().Get()
					return theme.LookCtx{
						Host:  cardHost,
						Width: float32(sz[0]),
						Seed:  f.seed().Name,
						Skin:  theme.Skin(),
					}
				}
				// Dynamic header + hero wash (kept separate from body so persistent
				// ScrollViews inside Settings/Workspace preserve scroll offset).
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					_ = s.themeSig().Get()
					withLookCtx(cardLookCtx(), 0, func() {
						tone := f.tone()
						w := s.working(f)
						if f.hasHeroWash() {
							kit.OrganicWashOverlay("hwash", f.seed())
						}
						f.headerView(tone, w)
					})
				})
				body := ui.Column().Key("fb").Style(style.Grow(1), style.MinHeight(0), style.MinWidth(0), style.Overflow(style.ClipX), style.Padding(12, 14, 14, 14), style.Gap(10))
				body.Children(func() {
					switch {
					case strings.HasPrefix(f.id, "surface:"):
						withLookCtx(cardLookCtx(), 0, func() {
							f.body()
						})
					case f.id == "builtin:settings" || f.id == "builtin:workspace":
						withLookCtx(cardLookCtx(), 0, func() {
							f.body()
						})
					default:
						ui.Dynamic(func() {
							_ = s.revSig().Get()
							_ = s.themeSig().Get()
							withLookCtx(cardLookCtx(), 0, func() {
								f.body()
							})
						})
					}
				})
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					_ = f.liveSizeSig().Get()
					f.toastView()
					f.pageMenu()
				})
				ui.Watch(func() uint64 { return s.revSig().Get() }, func(_, _ uint64) {
					s.drainToasts()
				})

				// Agent activity border ring overlay (clean Primary / Sun pulse — zero rainbow conic gradient).
				ui.Show(func() bool {
					return workingMemo.Get()
				}, func() {
					waitLoop := ui.Loop(1200*time.Millisecond, ui.Bounce(ui.EaseInOut))
					ui.Box().Key("agring").Style(
						style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
						style.Radius(22), style.BorderWidth(2),
						style.Dynamic(func() style.Attr {
							_ = s.revSig().Get()
							w := s.working(f)
							if w == nil {
								return style.BorderWidth(0)
							}
							a := 0.45 + 0.55*(0.5+0.5*waitLoop.Get())
							if w.wait {
								return style.BorderColor(theme.Sun.Alpha(a))
							}
							return style.BorderColor(theme.Blue.Alpha(a))
						}),
					).PassThrough(true)
					var cancelWork func()
					ui.Effect(func() {
						_ = s.revSig().Get()
						if cancelWork != nil {
							cancelWork()
							cancelWork = nil
						}
						if w := s.working(f); w != nil {
							if d := time.Until(w.until) + 50*time.Millisecond; d > 0 {
								cancelWork = c.After(d, func() { s.invalidate() })
							}
						}
					})
					ui.OnCleanup(func() {
						if cancelWork != nil {
							cancelWork()
						}
					})
				})

				f.resizeGrip()

				// Agent pointer overlay (mounted only while agent is working on f).
				ui.Show(func() bool {
					return workingMemo.Get()
				}, func() {
					f.pointerMount()
				})
			})

			ui.Show(func() bool {
				return stackMemo.Get()
			}, func() {
				// Masking tape sits OUTSIDE box's clip so it cleanly protrudes
				// above the card's top border, just like the prototype's .tape.
				ui.Box().Key("tape").Style(style.Position(style.Absolute), style.Top(-5), style.Left(0), style.Right(0), style.Height(20)).PassThrough(true).Children(func() {
					t := ui.Box().Key("strip").Style(
						style.Width(84), style.Height(20),
						style.Margin(0, style.AutoMargin), style.Radius(2),
						style.Background(theme.SurfaceLowest.Alpha(0.75)),
						style.Shadow(theme.Elev1),
						style.Rotate(-3),
					)
					s.enter(t, fmt.Sprint("f:", f.inst, ":tape"), posePopIn, style.Transform{Rotate: -3}, delayed(curve(curveSpring, 450), 120*time.Millisecond))
				})
			})
		})
	})
}

func (f *fragment) headerView(_ theme.Tone, w *cardWork) {
	s := f.s
	bp, _ := s.findBlueprint(f.id)
	seed := f.seed()
	// V6 Material 3 Expressive clean paper header: zero thick candy bar;
	// 4-leaf Clover identity badge in the App's Seed Container + crisp title.
	hdrRow := ui.Row().Key("fh").Style(style.Padding(9, 8, 7, 10), style.Gap(4), style.MinHeight(44), style.Align(style.Center), style.Background(style.Transparent)).DragWindow()
	if s.settings.get().DeveloperMode {
		hdrRow.Tooltip(f.sub())
	}
	hdrRow.Children(func() {
		f.navArrows()
		ico := s.appIcon(f.id)
		if _, isSurface := ParseSurfaceFragmentID(f.id); isSurface {
			if spec, found := f.lookupOwnSurface(); found {
				ico = s.surfaceIcon(spec)
			}
		}
		if f.liveSizeSig().Peek()[0] >= 410 || f.appKey() == "" {
			kit.CloverIcon("clover", seed, ico, 26)
		}
		f.pageTitle()
		if w != nil {
			label, fg := "Agent · "+w.verb, seed.OnContainer
			if w.wait {
				label, fg = "Agent · waiting for you", theme.WaitFg
			}
			bg := seed.Container
			if w.wait {
				bg = theme.WaitBg
			}
			b := ui.Row().Key("agb").Style(style.Gap(6), style.Align(style.Center), style.Padding(2, 8, 2, 6), style.Radius(999), style.Background(bg))
			s.enter(b, "f:"+f.inst+":agb", posePopIn, style.Transform{}, curve(curveSpring, 400))
			b.Children(func() {
				s.renderAgentActivityOrb("agb-orb", "", 16)
				ui.Text(label).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
			})
		}
		if bp != nil {
			boardLabel := s.tr("工作台", "Board")
			boardTip := s.tr("展开为完整工作台", "Open "+bp.Title+" board")
			if bp.ID == "system-console" {
				boardLabel = s.tr("控制台", "Console")
				boardTip = s.tr("合体展开为完整系统控制台", "Open full System Console")
			}
			ui.Box().Key("bp").Group().Style(
				style.Padding(3, 10), style.MinHeight(26), style.Radius(999),
				style.Background(seed.Container),
				style.Hover(style.Background(seed.Container.Mix(theme.Ink, 0.06))),
				ui.Animate(&ui.Transition{Colors: true, Radius: true, Animation: snap}),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Label(s.tr("展开 "+boardLabel, "Assemble "+bp.Title)).Tooltip(boardTip).Role(ui.RoleButton).Children(func() {
				ui.Text(boardLabel).Style(
					style.FontSize(11), style.FontWeight(500),
					style.TextColor(seed.OnContainer),
					style.Margin(style.AutoMargin), style.SingleLine(true),
				)
			}).OnClick(func() {
				s.AssembleBoardFocused(bp.ID, f.id)
			})
		}
		if f.pinnedCard != nil {
			cdCopy := f.pinnedCard
			iconBtn("copy-card", s.tr("复制整张卡片内容", "Copy card content"), iconCopy, iconStyle{size: 26, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 13}).OnClick(func() {
				txt := formatCardPlainText(cdCopy)
				if txt != "" {
					s.copyText(txt)
					s.toast(s.tr("已复制卡片内容", "Copied card content"))
				}
			})
		}
		iconBtn("pin-sticker", s.tr("贴纸穿透（置顶悬浮参考）", "Pin as click-through sticker"), lucide.Pin(), iconStyle{size: 26, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 13}).OnClick(func() {
			body := ""
			if f.pinnedCard != nil {
				body = formatCardPlainText(f.pinnedCard)
			}
			if strings.TrimSpace(body) == "" {
				body = f.summary()
			}
			if strings.TrimSpace(body) == "" {
				body = f.title()
			}
			s.PinReferenceSticker(f.title(), body)
		})
		if _, canDock := s.fragmentDockSurfaceID(f); canDock {
			dockLbl := s.tr("放回看板", "Dock")
			ui.Box().Key("dock-to-board").Group().Style(
				style.Padding(3, 10), style.MinHeight(26), style.Radius(999),
				style.Background(seed.Container),
				style.Hover(style.Background(seed.Container.Mix(theme.Ink, 0.06))),
				ui.Animate(&ui.Transition{Colors: true, Radius: true, Animation: snap}),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Label(dockLbl).Tooltip(s.tr("收回卡片并在看板中定位到此模块/内置应用", "Dock card back into Board")).Role(ui.RoleButton).Children(func() {
				if f.appKey() != "" && f.liveSizeSig().Peek()[0] < 380 {
					ui.Icon(lucide.PanelsTopLeft()).Style(style.FontSize(14), style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin))
					return
				}
				ui.Text(dockLbl).Style(
					style.FontSize(11), style.FontWeight(500),
					style.TextColor(seed.OnContainer),
					style.Margin(style.AutoMargin), style.SingleLine(true),
				)
			}).OnClick(func() {
				_ = s.DockFragmentToBoard(f)
			})
		}
		f.pageActions()
		iconBtn("close", s.tr("关闭 "+f.title(), "Close "+f.title()), iconClose, iconStyle{size: 26, fg: theme.Ink3, hover: theme.SurfaceHigh, turn: 90, iconPx: 13}).OnClick(func() {
			s.requestPageClose(f)
		})
	})
	f.pageTabs()
}

// cardBentoTier maps a logical card width to its responsive Bento breakpoint
// index (0: <480, 1: 480–767, 2: 768–1023, 3: >=1024) so live surface card
// resizes only trigger a cross-breakpoint reflow when the column tier changes.
func cardBentoTier(w int) int {
	switch {
	case w >= 1024:
		return 3
	case w >= 768:
		return 2
	case w >= 480:
		return 1
	default:
		return 0
	}
}

// resizeGrip is the corner handle: dragging it resizes the card smoothly at
// 60–120Hz without thrashing unrelated windows, keeping f.curW / f.curH live.
func (f *fragment) resizeGrip() {
	var startCursor mygo.Point
	var startW, startH int
	var startX, startY int
	var lastW, lastH int
	var lastTier int
	g := ui.Box().Key("resize").Style(
		style.Position(style.Absolute), style.Right(0), style.Bottom(0),
		style.Width(26), style.Height(26), style.Padding(0, 4, 4, 0),
		style.Cursor(style.CursorResizeNWSE),
		style.Opacity(0.7), style.Hover(style.Opacity(1)), style.Pressed(style.Opacity(1)),
	).Label(f.s.tr("调整大小 "+f.title(), "Resize "+f.title())).Role(ui.RoleButton)

	g.OnPointer(func(ev ui.PointerEvent) {
		if f.win == nil || f.s.panel == nil {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			f.animGen++
			f.gliding = false
			f.resizing = true
			b := f.win.Bounds()
			startX, startY, startW, startH = b.X, b.Y, b.Width, b.Height
			lastW, lastH = b.Width, b.Height
			logicalW, logicalH := b.Width-2*cardPad, b.Height-2*cardPad
			lastTier = cardBentoTier(logicalW)
			f.setLiveSize(logicalW, logicalH)
			f.resizeW, f.resizeH = float64(b.Width), float64(b.Height)
			startCursor = mygo.Screen.CursorScreenPoint()
			if f.rot != 0 {
				f.rot = 0
				f.s.invalidate()
			}
		case ui.PointerMove:
			if !f.resizing {
				return
			}
			p := mygo.Screen.CursorScreenPoint()
			nw := max(260+2*cardPad, startW+(p.X-startCursor.X))
			nh := max(200+2*cardPad, startH+(p.Y-startCursor.Y))
			if work := f.s.frags.work; work.Width > 0 && work.Height > 0 {
				maxW := max(320+2*cardPad, work.Width-16+2*cardPad)
				maxH := max(240+2*cardPad, work.Height-16+2*cardPad)
				nw = min(nw, maxW)
				nh = min(nh, maxH)
			}
			if nw == lastW && nh == lastH {
				return
			}
			lastW, lastH = nw, nh
			logicalW, logicalH := nw-2*cardPad, nh-2*cardPad
			f.resizeW, f.resizeH = float64(nw), float64(nh)
			f.setLiveSize(logicalW, logicalH)
			// Only emit a surface reflow pulse when crossing a Bento breakpoint
			// (480 / 768 / 1024px) — never thrash unrelated windows per pixel.
			if strings.HasPrefix(f.id, "surface:") {
				if tier := cardBentoTier(logicalW); tier != lastTier {
					lastTier = tier
					f.s.invalidate()
				}
			}
			f.resizeGen++
			gen := f.resizeGen
			next := rect{X: startX, Y: startY, Width: nw, Height: nh}
			go mygo.RunOnMain(func() {
				if f.win == nil || f.resizeGen != gen || f.s.quitting {
					return
				}
				f.moving = true
				f.win.SetBounds(next)
				f.moving = false
			})
		case ui.PointerRelease, ui.PointerCancel:
			if f.resizing {
				f.resizing = false
				finalW, finalH := lastW, lastH
				f.resizeGen++
				gen := f.resizeGen
				go mygo.RunOnMain(func() {
					if f.win == nil || f.resizing || f.s.quitting {
						return
					}
					if f.resizeGen == gen && finalW > 0 && finalH > 0 {
						cur := f.win.Bounds()
						if cur.Width != finalW || cur.Height != finalH {
							f.moving = true
							f.win.SetBounds(rect{X: startX, Y: startY, Width: finalW, Height: finalH})
							f.moving = false
						}
					}
					f.s.cardResized(f)
				})
			}
		}
	})
	g.Children(func() {
		ui.Icon(iconGrow).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin, 0, 0, style.AutoMargin))
	})
}

// pointerMount renders the agent's own pointer while the agent works on f:
// a lime arrow labelled "Agent · adding", drawn inside the card.
func (f *fragment) pointerMount() {
	c := ui.Current()
	s := f.s
	targetPos := func() (float32, float32) {
		cb := c.Root().LayoutBounds()
		tx, ty := float32(70), float32(120)
		w := s.working(f)
		if w == nil {
			return tx, ty
		}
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
		return tx, ty
	}

	_, initY := targetPos()
	ax := ui.NewAnimated(-24, curve(curveGlide, 650))
	ay := ui.NewAnimated(initY+40, curve(curveGlide, 650))
	ui.Watch(func() [2]float32 {
		_ = s.revSig().Get()
		x, y := targetPos()
		return [2]float32{x, y}
	}, func(p, _ [2]float32) {
		ax.Set(p[0])
		ay.Set(p[1])
	})
	op := ui.AnimateTo(func() float32 {
		_ = s.revSig().Get()
		w := s.working(f)
		if w == nil || (time.Now().After(w.until) && !w.live && !w.wait) {
			return 0
		}
		return 1
	}, curve(curveOut, 400))

	f.ptrShown = true
	ui.OnCleanup(func() { f.ptrShown = false })

	ui.Box().Key("acur").Style(
		style.Position(style.Absolute), style.Left(0), style.Top(0),
		style.Shadow(theme.Elev2),
		ui.LivePose(func() style.Transform {
			return style.Transform{X: ax.Get(), Y: ay.Get()}
		}),
		ui.LiveOpacity(op),
	).PassThrough(true).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			w := s.working(f)
			if w == nil {
				return
			}
			arrow := iconAgentArrow
			label := "Agent · " + w.verb
			if w.wait {
				arrow, label = iconAgentWait, "Agent · waiting for you"
			}
			press := ui.Keyframes([]ui.Keyframe{{Value: 1}, {At: 175 * time.Millisecond, Value: 0.8}, {At: 350 * time.Millisecond, Value: 1, Ease: curveSpring}})
			ui.Box().Key(fmt.Sprintf("arrow-%d", w.click)).Style(
				style.Origin(0.5, 0.5),
				ui.LivePose(func() style.Transform {
					sc := press.Get()
					return style.Transform{Scale: sc}
				}),
			).Children(func() {
				ui.Image(arrow).Style(style.Width(22), style.Height(24))
			})
			ui.Row().Key("acur-l").Style(style.Position(style.Absolute), style.Left(16), style.Top(18), style.Gap(6), style.Align(style.Center), style.Padding(3, 8, 3, 6), style.Radius(8), style.Background(theme.InvBg)).Children(func() {
				theme.Mark(5, true, c.Now())
				ui.Text(label).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(theme.InvFg), style.NoWrap(true))
			})
			// A click ripples out from the tip.
			if w.click > 0 {
				rk := ui.Keyframes([]ui.Keyframe{{Value: 0.2}, {At: 700 * time.Millisecond, Value: 1.7, Ease: curveOut}})
				fade := ui.Keyframes([]ui.Keyframe{{Value: 1}, {At: 700 * time.Millisecond, Value: 0, Ease: curveOut}})
				ui.Box().Key(fmt.Sprintf("ripple-%d", w.click)).Style(
					style.Position(style.Absolute), style.Left(-15), style.Top(-15),
					style.Width(36), style.Height(36), style.Radius(18),
					style.BorderWidth(2), style.BorderColor(theme.Blue),
					style.Origin(0.5, 0.5),
					ui.LivePose(func() style.Transform {
						sc := rk.Get()
						return style.Transform{Scale: sc}
					}),
					ui.LiveOpacity(fade),
				).PassThrough(true)
			}
		})
	})
}

// rowFxStyle gives a row a tonal highlight when the agent updates or flags it.
func (f *fragment) rowFxStyle(row ui.Element, id string) *rowEffect {
	c := ui.Current()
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
		row.Style(style.Radius(10), style.Background(theme.OkBg))
	case "flag":
		row.Style(style.Radius(10), style.Background(theme.ErrBg))
	}
	if d := time.Until(e.until) + 30*time.Millisecond; d > 0 {
		cancel := c.After(d, func() { f.s.invalidate() })
		ui.OnCleanup(cancel)
	}
	return e
}

// typingCaret is the agent's caret after a row it is writing.
func (f *fragment) typingCaret(e *rowEffect) {
	c := ui.Current()
	if e == nil || time.Now().After(e.typing) {
		return
	}
	blink := ui.Loop(800*time.Millisecond, ui.Linear)
	ui.Box().Key("typing").Style(
		style.Width(2), style.Height(14),
		style.Background(theme.Blue), style.Margin(0, 0, 0, 2),
		ui.LiveOpacity(func() float32 {
			if blink.Get() >= 0.5 {
				return 0
			}
			return 1
		}),
	)
	if d := time.Until(e.typing) + 20*time.Millisecond; d > 0 {
		cancel := c.After(d, func() { f.s.invalidate() })
		ui.OnCleanup(cancel)
	}
}

// toastView is a card's toast pill (§7.6: InvBg + InvFg, Radius 999, Elev3).
func (f *fragment) toastView() {
	c := ui.Current()
	t := f.toast
	if t == nil || time.Now().After(t.until) {
		f.toast = nil
		return
	}
	if d := time.Until(t.until) + 20*time.Millisecond; d > 0 {
		cancel := c.After(d, func() { f.s.invalidate() })
		ui.OnCleanup(cancel)
	}
	bar := ui.Row().Key(fmt.Sprint("toast", t.n)).Style(style.Position(style.Absolute), style.Left(12), style.Right(12), style.Bottom(12), style.Background(theme.InvBg), style.Radius(999), style.Padding(7, 8, 7, 14), style.Gap(8), style.Align(style.Center), style.Shadow(theme.Elev3)).Role(ui.RoleStatus)
	f.s.enter(bar, fmt.Sprint("f:", f.inst, ":toast:", t.n), poseDealIn, style.Transform{}, curve(curveSpring, 550))
	bar.Children(func() {
		ui.Text(t.msg).Style(style.FontSize(12), style.TextColor(theme.InvFg), style.Grow(1))
		if t.undo != nil {
			undoLbl := f.s.tr("撤销", "Undo")
			ui.Box().Key("undo").Style(
				style.Padding(2, 11), style.MinHeight(24), style.Radius(999),
				style.Background(theme.Sun), style.Cursor(style.CursorPointer),
				style.Hover(style.Scale(1.06)),
				ui.Animate(&ui.Transition{Pose: true, Animation: snap}),
			).Label(undoLbl).Role(ui.RoleButton).Children(func() {
				ui.Text(undoLbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.PureInk), style.Margin(style.AutoMargin))
			}).OnClick(func() {
				t.undo()
				f.toast = nil
				f.s.invalidate()
			})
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
func (f *fragment) body() {
	if f.page.event != "" && f.s.side.master == f {
		ui.ScrollView().Key("inline-event").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			ui.Column().Style(style.Gap(10)).Children(func() {
				f.s.sidecarCalendarEventBody()
				mini("event-detach", f.s.tr("独立打开详情", "Open details separately")).OnClick(func() {
					f.page.event = ""
					f.s.placeSidecar()
					f.s.invalidate()
				})
			})
		})
		return
	}
	switch f.id {
	case "builtin:catalog":
		f.catalog()
	case "todo:list":
		f.todos()
	case "calendar:view":
		f.calendarView()
	case "calendar:gantt":
		f.calendarGanttView()
	case "builtin:ideas":
		f.ideasCardView()
	case "builtin:rules":
		f.rulesCardView()
	case "builtin:connectors":
		f.connectorsCardView()
	case "builtin:artifacts":
		f.artifactsCardView()
	case "builtin:inbox":
		f.inboxCardView()
	case "builtin:a2a":
		f.a2aCardView()
	case "note:list":
		f.notes()
	case "reminder:list":
		f.reminders()
	case "timer:list":
		f.timers()
	case "clip:history":
		f.clips()
	case "snippet:list":
		f.snippets()
	case "today:brief":
		f.today()
	case "builtin:mcp":
		f.mcpManagerView()
	case "builtin:skills":
		f.skillsManagerView()
	case "builtin:apps":
		f.appsManagerView()
	case "builtin:tasks":
		f.bgTasksView()
	case "builtin:settings":
		f.settingsView()
	case "builtin:setting":
		f.singleSettingView()
	case "builtin:permissions":
		f.permissionsView()
	case "builtin:update":
		f.updateCardView()
	case "builtin:workspace":
		f.workspaceCardView()
	case "disk:analyzer":
		f.macPulseView()
	case "builtin:trace":
		f.traceView()
	case "builtin:tools":
		f.toolsView()
	case "builtin:detail":
		f.detailView()
	case "builtin:diff":
		f.diffView()
	default:
		if _, ok := ParseSurfaceFragmentID(f.id); ok {
			if spec, found := f.lookupOwnSurface(); found {
				f.s.renderSurfaceBody(spec, HostFloatingCard, f)
				return
			}
			fine(f.s.tr("该看板模块不存在或已删除。", "Surface not found."))
			return
		}
		if isSplashID(f.id) {
			f.splashCardView()
			return
		}
		if f.pinnedCard != nil {
			f.pinnedCardView()
			return
		}
		if p, ok := f.s.plugins.ByView(f.id); ok && !p.Builtin {
			f.externalPluginView(p)
			return
		}
		fine("This view isn't available.")
	}
}
