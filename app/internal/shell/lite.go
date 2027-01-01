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

	"agentlite/internal/capability"
	"agentlite/internal/macos"
	"agentlite/internal/theme"
)

// Lite mode (PROTOTYPE_V3_DESIGN §3 + V6 bubble stream): one capsule input next
// to the ball; session replies float above it as cards (never clobbered by a
// new turn's thinking/tool activity), while ephemeral execution bubbles
// (Thinking / Search / Tool / Output) pop up with phase icons & wavy motion
// and fade away smoothly once each step finishes.

const (
	liteW    = 400
	litePad  = 18 // room around the content for light unclipped shadows
	liteBarH = 48
	liteMaxH = 720

	phaseThinking = "thinking"
	phaseSearch   = "search"
	phaseTool     = "tool"
	phaseOutput   = "output"

	bubbleFadeDur   = 650 * time.Millisecond
	litePrevHoldDur = 1000 * time.Millisecond // keep previous reply bubble crisp for 1s after a new one appears
	litePrevFadeDur = 450 * time.Millisecond  // smooth fade-out duration after the 1s hold
)

type liteBubble struct {
	id        int
	phase     string // thinking | search | tool | output
	label     string
	tool      string
	createdAt time.Time
	doneAt    time.Time // zero while live; set when step completes
	ttl       time.Duration
	hovered   bool
	isErr     bool
}

type liteState struct {
	win            *mygo.Window
	input          ui.Element
	inputCtrl      *ui.TextInputElement
	from           int // messages after this id show; each opening starts empty
	h              int // the window's height
	focus          bool
	sel            int // the suggestion picked with the arrow keys, -1 for none
	closing        bool
	hidden         bool    // true once hideLite hid s.lite.win so hidden invalidations never paint a ghost frame
	barHidden      bool    // true when outside click collapsed ONLY the input bar while keeping reply bubble(s) floating
	barClosing     bool    // true while the input bar alone is playing its tuck-down exit
	barGen         uint64  // cancels stale bar-collapse timers
	barRun         uint64  // keyframes run counter for independent bar enter/exit
	cardShiftRun   uint64  // keyframes run counter for smooth reply-card vertical glide on bar collapse/expand
	cardShiftFromY float32 // starting Y offset (px) when reply cards glide to new resting slot
	hadChips       bool    // freeze follow-up chips mounted during barClosing so they animate out smoothly
	hadSugs        bool
	hadSugCount    int
	hadCardCount   int
	exitBarDelay   time.Duration
	gen            uint64
	run            uint64
	exitRun        uint64
	shownAt        time.Time
	bubbles        []*liteBubble
	nextBubble     int
	prevNewestKey  string
	turnReplacedAt map[string]time.Time
	turnHovered    map[string]bool
	nowFn          func() time.Time // optional clock override for unit tests

	// 120Hz native 120Hz streaming Markdown options cache (theme + live/headless).
	streamMdOpts *markdown.Options
	streamMdKey  string

	// Persisted ScrollState for Lite reply cards (zero-frame rebuild immunity,
	// velocity-preserving critically-damped spring follow, upward-scroll yield).
	scrollState     *ui.ScrollState
	scrollTurnKey   string
	lastMsgCount    int
	lastScrollMaxY  float32
	savedScrollY    float32
	lastObservedY   float32
	restoringScroll bool
	stickToBottom   bool
	forceScroll     bool

	// Reactive live execution phase pill state (0 full-window rebuilds).
	phaseOpenSig *ui.Signal[bool]
	phaseHoldGen uint64
	phaseHolding bool
	phaseLastTxt string

	// Live exit snapshots so cushioned spring collapses never flash empty on frame 1.
	lastCards []liteTurn
	lastSugs  []suggestion
	lastGhost string
	contentH  int // latest measured stack height for post-collapse compaction only
}

func (s *Shell) liteScrollState() *ui.ScrollState {
	if s.lite.scrollState == nil {
		s.lite.scrollState = ui.NewScrollState()
		s.lite.stickToBottom = true
	}
	return s.lite.scrollState
}

func (s *Shell) resetLiteScroll() {
	s.lite.scrollTurnKey = ""
	s.lite.lastMsgCount = 0
	s.lite.lastScrollMaxY = 0
	s.lite.savedScrollY = 0
	s.lite.lastObservedY = 0
	s.lite.restoringScroll = false
	s.lite.stickToBottom = true
	s.lite.forceScroll = true
}

// liteStreamMarkdownOpts returns a theme-cached *markdown.Options configured
// with Agent Lite's 120Hz per-word GPU fade on live desktop windows and synchronous
// AtOnce reveal (0 timers / 0 idle frames) in headless ui.Tester runs.
func (s *Shell) liteStreamMarkdownOpts() *markdown.Options {
	live := s.panel != nil && !s.reduceMotion()
	key := s.markdownCacheKey()
	if s.lite.streamMdOpts != nil && s.lite.streamMdKey == key {
		return s.lite.streamMdOpts
	}
	opts := s.imMarkdownOpts()
	if live {
		opts.Reveal = nativeStreamReveal()
	} else {
		opts.Reveal = &markdown.Reveal{
			Unit: markdown.AtOnce,
			Fade: -1,
		}
	}
	s.lite.streamMdOpts = opts
	s.lite.streamMdKey = key
	return opts
}

// liteShouldShowPhasePill reports whether the reactive live execution phase
// pill should currently be displayed above the Lite capsule.
func (s *Shell) liteShouldShowPhasePill() bool {
	if !s.chat.running {
		return false
	}
	if s.pendingConfirm() || strings.TrimSpace(s.chat.tool) != "" {
		return true
	}
	return !s.hasActiveStreamingText()
}

// liteCollapsibleSpringAttr returns cushioned spring collapse styling for Lite
// surfaces (suggestions, follow-up chips, cards). On live desktop windows it
// animates both enter and exit with genuine spring physics (no ExitDuration
// override); headless tests unmount cleanly on single frames when allowHeadlessExit
// is false.
func (s *Shell) liteCollapsibleSpringAttr(dur time.Duration, bounce float64, allowHeadlessExit bool) style.Attr {
	bounce = 0 // Calm Motion: folds land once, no overshoot
	tr := ui.Animate(&ui.Transition{
		Opacity: true,
		Pose:    true,
		Animation: ui.Animation{
			Spring: ui.SpringOptions{
				Duration: dur,
				Bounce:   bounce,
			},
		},
		ExitDuration: 150 * time.Millisecond,
		ExitEase:     curveOut,
		ExitDelay:    -1,
	})
	if s.panel == nil && !allowHeadlessExit {
		return style.Of(style.Enter(style.Collapse(true)), tr)
	}
	return style.Of(
		style.Enter(style.Collapse(true)),
		style.Exit(style.Collapse(true), style.Opacity(0), style.Pose(style.Transform{Y: 6, Scale: 0.97})),
		tr,
	)
}

func (s *Shell) liteInnerFadePoseAttr(enterY, enterScale float32, dur time.Duration, bounce float64, allowHeadlessExit bool) style.Attr {
	return s.liteInnerFadePoseOpts(enterY, enterScale, dur, bounce, 120*time.Millisecond, 0, allowHeadlessExit)
}

func (s *Shell) liteInnerFadePoseOpts(enterY, enterScale float32, dur time.Duration, bounce float64, exitDur, enterDelay time.Duration, allowHeadlessExit bool) style.Attr {
	enterPose := style.Transform{Y: enterY, Scale: enterScale}
	exitPose := style.Transform{Y: enterY * 0.6, Scale: enterScale}
	bounce = 0 // Calm Motion: no overshoot on default entrances
	enterAnim := ui.Animation{
		Delay:  enterDelay,
		Spring: ui.SpringOptions{Duration: dur, Bounce: bounce},
	}
	if s.panel == nil && !allowHeadlessExit {
		return style.Of(
			style.Enter(style.Opacity(0), style.Pose(enterPose)),
			ui.Animate(&ui.Transition{
				Opacity:   true,
				Pose:      true,
				Animation: enterAnim,
			}),
		)
	}
	return style.Of(
		style.Enter(style.Opacity(0), style.Pose(enterPose)),
		style.Exit(style.Opacity(0), style.Pose(exitPose)),
		ui.Animate(&ui.Transition{
			Opacity:      true,
			Pose:         true,
			Animation:    enterAnim,
			ExitDuration: exitDur,
			ExitEase:     curveOut,
			ExitDelay:    -1,
		}),
	)
}

// liteCursorOnBall reports whether the floating ball is focused or currently
// under the mouse pointer, so clicking the ball while Lite is open never arms
// s.lastBlur and prevents toggleLite / ballClicked from closing Lite cleanly.
func (s *Shell) liteCursorOnBall() bool {
	if s.ball == nil {
		return false
	}
	if s.ball.IsFocused() {
		return true
	}
	if s.panel == nil || !s.ball.IsVisible() {
		return false
	}
	pt := mygo.Screen.CursorScreenPoint()
	b := s.ballDisc()
	const pad = 10
	return pt.X >= b.X-pad && pt.X <= b.X+b.Width+pad && pt.Y >= b.Y-pad && pt.Y <= b.Y+b.Height+pad
}

// liteGhostOver renders the inline ghost completion inside Lite's input box
// with right padding and single-line ellipsis truncation so CJK glyphs are
// never sliced vertically against the adjacent Tab badge.
func liteGhostOver(draft, ghost string, size float32, left float32) {
	if ghost == "" {
		return
	}
	ui.Row().Key("ghost").Style(
		style.Position(style.Absolute),
		style.Top(8), style.Left(left), style.Right(6),
		style.Align(style.Baseline), style.Overflow(style.ClipX),
	).PassThrough(true).Children(func() {
		if draft != "" {
			ui.Text(draft).Style(style.FontSize(size), style.TextColor(style.Transparent), style.NoWrap(true), style.NoShrink(true))
		}
		ui.Text(ghost).Style(style.FontSize(size), style.TextColor(theme.Ink3), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
	})
}

func (s *Shell) liteNow() time.Time {
	if s.lite.nowFn != nil {
		return s.lite.nowFn()
	}
	return time.Now()
}

func litePhaseMeta(phase string) (seed theme.SeedPalette, icon *ui.SVG, tag string) {
	switch phase {
	case phaseSearch:
		return theme.Seed(theme.SeedTeal), iconSearch, "Search"
	case phaseTool:
		return theme.Seed(theme.SeedTerracotta), iconTool, "Tool"
	case phaseOutput:
		return theme.Seed(theme.SeedMoss), iconOutput, "Output"
	default:
		return theme.Seed(theme.SeedIris), iconThink, "Think"
	}
}

// litePushPhase pops a new execution activity bubble into the Lite stream and
// marks any previously running phase bubble as completed so it fades out gently
// without clobbering prior session reply cards.
func (s *Shell) litePushPhase(phase, label, tool string) {
	now := s.liteNow()
	for _, b := range s.lite.bubbles {
		if b.doneAt.IsZero() {
			if b.phase == phase && b.label == label && b.tool == tool {
				return // already showing this exact active step
			}
			b.doneAt = now
			if b.ttl == 0 {
				b.ttl = 2400 * time.Millisecond
			}
		}
	}
	// Deduplicate stale completed "thinking" bubbles so the bubble stack stays
	// crisp (e.g. Search -> Tool -> Output instead of repeated "Thinking…" pills).
	if phase == phaseThinking || phase == phaseOutput {
		kept := s.lite.bubbles[:0]
		for _, b := range s.lite.bubbles {
			if b.phase == phaseThinking && !b.doneAt.IsZero() && !b.hovered {
				continue
			}
			kept = append(kept, b)
		}
		s.lite.bubbles = kept
	}
	s.lite.nextBubble++
	s.lite.bubbles = append(s.lite.bubbles, &liteBubble{
		id:        s.lite.nextBubble,
		phase:     phase,
		label:     label,
		tool:      tool,
		createdAt: now,
		ttl:       2400 * time.Millisecond,
	})
	if len(s.lite.bubbles) > 4 {
		s.lite.bubbles = s.lite.bubbles[len(s.lite.bubbles)-4:]
	}
}

// liteCompleteToolPhase marks a running tool/search bubble finished so it shows
// a quick completion check and fades away on its own TTL.
func (s *Shell) liteCompleteToolPhase(tool string, isErr bool) {
	now := s.liteNow()
	for i := len(s.lite.bubbles) - 1; i >= 0; i-- {
		b := s.lite.bubbles[i]
		if !b.doneAt.IsZero() {
			continue
		}
		if (tool != "" && b.tool == tool) || b.phase == phaseTool || b.phase == phaseSearch {
			b.doneAt = now
			b.isErr = isErr
			b.ttl = 2600 * time.Millisecond
			return
		}
	}
}

// liteFinishTurn marks all remaining live activity bubbles finished so they
// gracefully float away after the reply lands.
func (s *Shell) liteFinishTurn() {
	now := s.liteNow()
	for _, b := range s.lite.bubbles {
		if b.doneAt.IsZero() {
			b.doneAt = now
			b.ttl = 2200 * time.Millisecond
		}
	}
}

func (s *Shell) litePruneBubbles(now time.Time) {
	if len(s.lite.bubbles) == 0 {
		return
	}
	kept := s.lite.bubbles[:0]
	for _, b := range s.lite.bubbles {
		if !b.doneAt.IsZero() && !b.hovered && now.Sub(b.doneAt) >= b.ttl {
			continue
		}
		kept = append(kept, b)
	}
	s.lite.bubbles = kept
}

func liteBubbleVisual(b *liteBubble, now time.Time) (opacity, dy, scale float32) {
	if b.doneAt.IsZero() || b.hovered {
		return 1, 0, 1
	}
	rem := b.ttl - now.Sub(b.doneAt)
	if rem >= bubbleFadeDur {
		return 1, 0, 1
	}
	if rem <= 0 {
		return 0, -10, 0.94
	}
	t := float32(rem) / float32(bubbleFadeDur)
	op := t * t * (3 - 2*t) // smoothstep
	return op, -10 * (1 - op), 0.94 + 0.06*op
}

func (s *Shell) liteVisible() bool { return s.lite.win != nil && s.lite.win.IsVisible() }

// showMain opens what the ball and tray open: the panel or the capsule.
func (s *Shell) showMain(source string) {
	if s.settings.get().Mode == ModeConsole && !s.needsSetup() {
		s.ShowConsole(source)
		return
	}
	if s.settings.get().Mode == ModeLite && !s.needsSetup() {
		s.showLite(source)
		return
	}
	s.showPanel(source)
}

func (s *Shell) toggleMain(source string) {
	if s.settings.get().Mode == ModeConsole && !s.needsSetup() {
		s.ToggleConsole(source)
		return
	}
	if s.settings.get().Mode == ModeLite && !s.needsSetup() {
		s.toggleLite(source)
		return
	}
	s.togglePanel(source)
}

func (s *Shell) toggleLite(source string) {
	if s.liteVisible() && !s.lite.closing && (s.lite.barHidden || s.lite.barClosing) {
		// Floating reply bubble is visible with bar tucked away: clicking ball /
		// shortcut smoothly re-expands the input bar beneath the reply!
		s.expandLiteBar()
		return
	}
	if s.liteVisible() && !s.lite.closing && (source == "ball" || source == "shortcut" || time.Since(s.lastBlur) > 300*time.Millisecond) {
		if source == "ball" && s.liteHasActiveContent() {
			s.collapseLiteBar()
		} else {
			s.hideLite()
		}
		return
	}
	if !s.liteVisible() || s.lite.closing {
		s.showLite(source)
	}
}

// liteHasActiveContent reports whether Lite currently displays (or is awaiting)
// an agent reply that should stay floating when the user clicks the desktop.
func (s *Shell) liteHasActiveContent() bool {
	return len(s.liteTurns()) > 0 || s.chat.running || s.pro.pendingGreeting
}

// dismissLiteOnOutsideClick implements the user-friendly Lite outside-click
// behavior: if an agent reply is visible (or streaming), tuck ONLY the input
// capsule away so the user can keep reading while working in other apps, and
// close the reply manually via its × button. When Lite is empty, close all.
func (s *Shell) dismissLiteOnOutsideClick() {
	if !s.liteVisible() || s.lite.closing || s.pendingConfirm() {
		return
	}
	if s.liteHasActiveContent() {
		s.collapseLiteBar()
		return
	}
	s.hideLite()
}

// collapseLiteBar smoothly tucks ONLY the Lite input bar + follow-up chips away
// into the ball using opacity + scale + translate (zero guillotine clipping)
// while leaving floating agent reply bubbles on screen until dismissed via ×.
func (s *Shell) collapseLiteBar() {
	if !s.liteVisible() || s.lite.closing || s.lite.barHidden || s.lite.barClosing {
		return
	}
	s.chat.sugClosed, s.chat.sel = true, -1
	if s.panel == nil {
		s.lite.barHidden = true
		s.invalidate()
		return
	}
	s.lite.barClosing = true
	s.lite.barGen++
	s.lite.barRun++
	gen := s.lite.barGen
	s.invalidate()
	go func() {
		// Wait >500ms so all exit animations settle completely before compacting
		// the transparent NSWindow frame once (zero mid-animation pogo-jumping).
		time.Sleep(520 * time.Millisecond)
		mygo.RunOnMain(func() {
			if s.lite.barClosing && s.lite.barGen == gen {
				s.lite.barClosing = false
				s.lite.barHidden = true
				if s.lite.contentH > 0 {
					s.lite.h = min(liteMaxH, max(liteBarH+2*litePad, s.lite.contentH))
				}
				s.placeLite()
				s.invalidate()
			}
		})
	}()
}

// expandLiteBar smoothly pops the Lite input capsule (and follow-up chips) back
// beneath any floating reply bubble, restoring the generous fixed overlay height
// synchronously BEFORE showing so the bar never pogo-jumps vertically.
func (s *Shell) expandLiteBar() {
	s.lite.hidden = false
	s.lite.barHidden = false
	s.lite.barClosing = false
	s.lite.barGen++
	s.lite.barRun++
	s.chat.sugClosed = false
	s.lite.focus = true
	if s.lite.win != nil {
		s.lite.h = liteMaxH
		s.placeLite()
		s.lite.win.Show()
	}
	s.invalidate()
}

// dismissLiteReplies clears the visible Lite reply bubbles when the user clicks
// their manual × close button. If the input bar was already collapsed by an
// outside click, hide the entire Lite window cleanly.
func (s *Shell) dismissLiteReplies() {
	s.lite.from = s.chat.next
	s.lite.bubbles = nil
	s.resetLiteTurnFade()
	s.resetLiteScroll()
	if s.lite.barHidden {
		s.hideLite()
	}
	s.invalidate()
}

func (s *Shell) resetLiteTurnFade() {
	s.lite.prevNewestKey = ""
	s.lite.turnReplacedAt = nil
	s.lite.turnHovered = nil
}

func (s *Shell) showLite(source string) {
	s.CapturePrevFrontApp()
	s.EnsureLiteSafeSession()
	s.showLitePreserveDraft(source, false)
}

func (s *Shell) showLitePreserveDraft(source string, preserveDraft bool) {
	if s.panel == nil {
		if preserveDraft {
			unifiedExt(s).liteOpen = true
			s.invalidate()
		}
		return
	}
	if s.needsSetup() {
		s.showPanel(source)
		return
	}
	if s.lite.win == nil {
		s.lite.win = mygo.NewWindow(mygo.WindowOptions{
			Title: "Agent Lite", Panel: true, Hidden: true, Frameless: true, Transparent: true, DisableShadow: true,
			DisableResize: true, Width: liteW + 2*litePad, Height: liteMaxH, Content: ui.View(s.LiteView),
		})
		macos.DisableWindowAnimation(s.lite.win.NativeHandle())
		s.lite.win.OnBlur(func() {
			// Ignore blur caused by clicking the floating ball so ballClicked /
			// toggleLite can cleanly close or collapse open Lite without tripping
			// the 300ms lastBlur guard.
			if s.liteCursorOnBall() {
				return
			}
			s.blurred()
		})
		s.lite.win.OnClose(func(e *mygo.CloseEvent) {
			if s.quitting {
				return
			}
			e.PreventDefault()
			s.hideLite()
		})
		s.lite.win.OnFileDrop(func(e *mygo.FileDropEvent) {
			if e != nil {
				s.handleWindowFileDrop(e.Paths, "lite")
			}
		})
	}
	wasOpen := s.lite.win.IsVisible() && !s.lite.closing
	if wasOpen && (s.lite.barHidden || s.lite.barClosing) {
		s.expandLiteBar()
		return
	}
	unifiedExt(s).liteOpen = true
	s.lite.hidden = false
	s.lite.closing = false
	s.lite.barHidden = false
	s.lite.barClosing = false
	s.lite.cardShiftRun = 0
	s.lite.cardShiftFromY = 0
	s.lite.hadChips = false
	s.lite.gen++
	s.lite.barGen++
	s.lite.barRun++
	if !wasOpen {
		if s.panel.IsVisible() {
			s.panelClosing = false
			s.panelGen++
			s.panel.Hide()
			s.updateChips()
		}
		// Each opening starts empty, unless a turn is still running or a HITL/confirm card needs attention.
		if !s.chat.running && !s.pendingConfirm() && source != "hitl" && source != "confirm" {
			s.lite.from = s.chat.next
			s.lite.bubbles = nil
			s.lite.lastCards = nil
			s.resetLiteTurnFade()
			s.resetLiteScroll()
		}
		if preserveDraft || s.DraftText(s.DraftSessionID()) != "" {
			s.applySessionDraftToLive(s.DraftSessionID())
		} else {
			s.ClearDraft(s.DraftSessionID())
		}
		s.chat.hasAnswer = false
		s.chat.sugClosed = false
		s.lite.sel = -1
		s.lite.run++
		s.lite.shownAt = time.Now()
		s.replay("l:open:")
		s.data.Reminders.MarkSeen()
		s.rankChips()
		s.usage.log("lite_open", map[string]any{"source": source})
		// Pre-allocate the full generous transparent overlay height while open
		// so card growth, phase pill, and chips animate purely in GPU layout
		// space with ZERO async NSWindow.setFrame pogo-jumps!
		s.lite.h = liteMaxH
		s.placeLite()
	}
	if !wasOpen && len(s.chat.msgs) == 0 {
		s.maybeProactiveOnOpen()
	}
	s.lite.focus = true
	s.lite.win.Show()
	s.invalidate()
	s.refreshBadge()
	if !s.settings.get().LiteHinted {
		s.settings.update(func(x *Settings) { x.LiteHinted = true })
		s.showHint("Lite mode: type, or pick a suggestion. Esc closes it")
	}
}

// placeLite puts the bottom-aligned transparent Lite overlay directly above the
// floating ball, right-aligned with the ball, clamped cleanly inside the active
// display work area. Keeping a fixed generous height while open avoids racing
// native NSWindow.setFrame against 120Hz layout springs.
func (s *Shell) placeLite() {
	if s.lite.win == nil {
		return
	}
	var w rect
	var right, bottom int
	if s.ball != nil && s.ball.IsVisible() {
		b := s.ballDisc()
		if s.panel != nil {
			w = mygo.Screen.DisplayNearestPoint(mygo.Point{X: b.X + b.Width/2, Y: b.Y + b.Height/2}).WorkArea
		}
		right, bottom = b.X+b.Width+litePad, b.Y-12+litePad
	} else {
		if s.panel != nil {
			w = mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint()).WorkArea
		}
		right, bottom = w.X+w.Width-24+litePad, w.Y+w.Height-96+litePad
	}
	h := s.lite.h
	if h <= 0 || !s.lite.barHidden {
		h = liteMaxH
	}
	maxAvail := bottom - w.Y - 12
	if maxAvail < liteBarH+2*litePad {
		maxAvail = liteBarH + 2*litePad
	}
	if h > maxAvail {
		h = maxAvail
	}
	s.lite.h = h
	width := liteW + 2*litePad
	s.lite.win.SetBounds(clampLiteBounds(right, bottom, width, h, w))
}

// clampLiteBounds keeps the visible Lite capsule inside the active display's
// WorkArea horizontally and vertically (accounting for the transparent litePad
// shadow margin around the capsule).
func clampLiteBounds(right, bottom, width, height int, wa rect) rect {
	x := right - width
	y := bottom - height
	if wa.Width > 0 && wa.Height > 0 {
		minX := wa.X + 8 - litePad
		maxX := wa.X + wa.Width - 8 + litePad - width
		if x < minX {
			x = minX
		}
		if maxX >= minX && x > maxX {
			x = maxX
		}
		minY := wa.Y + 4 - litePad
		maxY := wa.Y + wa.Height - 4 + litePad - height
		if y < minY {
			y = minY
		}
		if maxY >= minY && y > maxY {
			y = maxY
		}
	}
	return rect{X: x, Y: y, Width: width, Height: height}
}

func (s *Shell) hideLite() {
	unifiedExt(s).liteOpen = false
	if s.permPopOpen(permAtLite) {
		s.closePermPop()
	}
	if !s.liteVisible() || s.lite.closing {
		return
	}
	if s.pendingConfirm() {
		return // a question waits for an answer
	}
	if s.panel == nil {
		s.lite.hidden = true
		s.lite.win.Hide()
		return
	}
	// Smoothly fade & tuck all surfaces to 100% transparent before ordering out.
	// Once hidden, keep s.lite.hidden=true (and do NOT trigger a post-hide
	// rebuild with closing=false) so CAMetalLayer never flashes a ghost frame
	// during or after orderOut:.
	s.lite.closing = true
	s.lite.hidden = false
	s.lite.barClosing = false
	s.lite.barGen++
	s.lite.gen++
	s.lite.run++
	s.lite.exitBarDelay = 0
	gen := s.lite.gen
	s.invalidate()
	go func() {
		time.Sleep(220 * time.Millisecond)
		mygo.RunOnMain(func() {
			if s.lite.win != nil && s.lite.closing && s.lite.gen == gen {
				s.lite.hidden = true
				s.lite.closing = false
				s.lite.barHidden = false
				s.lite.lastCards = nil
				s.lite.lastSugs = nil
				s.lite.win.Hide()
			}
		})
		// Reclaim idle Lite window GPU surface after 15s hidden; chat state stays intact.
		time.Sleep(15 * time.Second)
		mygo.RunOnMain(func() {
			if s.lite.win != nil && !s.lite.win.IsVisible() && s.lite.gen == gen {
				w := s.lite.win
				s.lite.win = nil
				w.Destroy()
			}
		})
	}()
}

func (s *Shell) pendingConfirm() bool {
	for _, m := range s.chat.msgs {
		if m.confirm != nil && m.confirm.state == confirmPending {
			return true
		}
	}
	return false
}

// liteTurn is one prompt and what came back.
type liteTurn struct {
	id          int
	promptMsgID int
	user        *message
	prompt      string
	msgs        []*message
}

func (s *Shell) liteTurns() []liteTurn {
	var turns []liteTurn
	for _, m := range s.chat.msgs {
		if m.id <= s.lite.from || m.role == roleStep {
			continue
		}
		if m.role == roleUser || len(turns) == 0 {
			turns = append(turns, liteTurn{id: m.id})
		}
		t := &turns[len(turns)-1]
		if m.role == roleUser {
			t.user = m
			t.prompt = m.text
			t.promptMsgID = m.id
		} else {
			t.msgs = append(t.msgs, m)
		}
	}
	return turns
}

// liteSuggestions are the ranker's chips; while typing, the ones that
// match what is typed.
func (s *Shell) liteSuggestions() []capability.Chip {
	q := strings.ToLower(strings.TrimSpace(s.chat.input))
	if q == "" {
		return s.chat.chips
	}
	var out []capability.Chip
	for _, ch := range s.chat.chips {
		l := strings.ToLower(ch.Label)
		ok := true
		for _, w := range strings.Fields(q) {
			if !strings.Contains(l, w) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, ch)
		}
	}
	return out
}

func (s *Shell) liteViewState() (replyTurns []liteTurn, list []suggestion, ghost string, typing, showCards, showSugs bool) {
	turns := s.liteTurns()
	for i, t := range turns {
		hasVisible := t.user != nil && len(t.user.parts) > 0
		for _, m := range t.msgs {
			if !s.messageVisible(m) {
				continue
			}
			hasVisible = true
			break
		}
		// Mount the active in-flight turn immediately on submit (before Token #1)
		// so the user prompt pill lifts in and plays its 20° shimmer sweep at t=0ms.
		isActivePending := s.chat.running && i == len(turns)-1 && strings.TrimSpace(t.prompt) != ""
		if hasVisible || isActivePending {
			replyTurns = append(replyTurns, t)
		}
	}
	list, ghost = s.suggestions()
	trimmedIn := strings.TrimSpace(s.chat.input)
	typing = trimmedIn != ""
	explicitTrigger := strings.HasPrefix(trimmedIn, "/") || strings.Contains(s.chat.input, "@")
	hasActivity := s.chat.running || s.pro.pendingGreeting
	barVisible := !s.lite.barHidden
	showCards = len(replyTurns) > 0
	showSugs = barVisible && !s.lite.barClosing && s.sugsOpen() && len(list) > 0 && ((len(replyTurns) == 0 && (!hasActivity || typing)) || explicitTrigger)
	if s.lite.closing {
		showSugs = s.lite.hadSugs && len(list) > 0
	}
	return replyTurns, list, ghost, typing, showCards, showSugs
}

// LiteView builds the capsule and the cards above it.
func (s *Shell) LiteView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))

	ui.Shortcut(ui.Cmd, ui.KeyK, s.toggleExplore)
	ui.Shortcut(ui.Cmd, ui.KeyE, func() { s.ZoomUpMode("lite-shortcut") })
	ui.Shortcut(ui.Cmd|ui.Shift, ui.KeyP, func() { s.RestoreAllClickThroughStickers() })
	ui.Shortcut(ui.Cmd, ui.KeyEnter, func() {
		if !s.chat.running && strings.TrimSpace(s.chat.input) == "" && s.liteLatestCompletedReplyText() != "" {
			_ = s.PasteBackToPrevApp("")
		}
	})
	ui.Shortcut(0, ui.KeyEscape, func() {
		if s.handleDesktopGuideEsc(time.Now()) {
			return
		}
		if s.IsDropPortalOpen() {
			s.CloseDropPortal()
			return
		}
		if s.permPopOpen(permAtLite) {
			s.closePermPop()
			s.invalidate()
			return
		}
		_, _, _, typing, _, showSugs := s.liteViewState()
		if showSugs && typing {
			s.chat.sugClosed, s.chat.sel = true, -1
			s.invalidate()
			return
		}
		s.hideLite()
	})
	ui.Shortcut(0, ui.KeyDown, func() {
		_, list, _, _, _, showSugs := s.liteViewState()
		if showSugs && len(list) > 0 {
			s.chat.sel = min(s.chat.sel+1, len(list)-1)
			s.invalidate()
		}
	})
	ui.Shortcut(0, ui.KeyUp, func() {
		_, list, _, _, _, showSugs := s.liteViewState()
		if showSugs && len(list) > 0 {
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
	})

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		var col ui.Element
		ui.Column().Key("lite").Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(litePad), style.Justify(style.End)).Children(func() {
			col = ui.Column().Key("stack").Style(style.Gap(10), style.Origin(0.92, 1))
			col.Children(func() {
				// 1. Floating Reply Cards (topmost slot: unclipped spring landing & dismiss, 120Hz native streaming)
				ui.Show(func() bool {
					_ = s.revSig().Get()
					_ = s.mediaTailSignal().Get()
					replyTurns, _, _, _, showCards, _ := s.liteViewState()
					if !s.lite.closing {
						if showCards {
							s.lite.hadCardCount = min(3, len(replyTurns))
						} else {
							s.lite.hadCardCount = 0
						}
					}
					return showCards && !s.lite.closing && !s.lite.hidden
				}, func() {
					inner := ui.Column().Key("lcards-inner").Style(
						style.Width(style.Fill), style.NoShrink(true),
						s.liteInnerFadePoseOpts(12, 0.98, 420*time.Millisecond, 0.14, 160*time.Millisecond, 0, false),
					)
					inner.Children(func() {
						ui.Dynamic(func() {
							_ = s.revSig().Get()
							now := s.liteNow()
							s.litePruneBubbles(now)
							replyTurns, _, _, _, showCards, _ := s.liteViewState()
							if showCards {
								s.lite.lastCards = replyTurns
								s.liteCards(replyTurns, now)
							} else if s.panel != nil && len(s.lite.lastCards) > 0 {
								// Keep exiting cards visible while smooth opacity/pose dismiss finishes.
								s.liteCards(s.lite.lastCards, now)
							}
						})
					})
				})

				// 2. Follow-up Chips (delayed enter opacity + fast 120ms curveOut exit prevents guillotine slicing)
				ui.Show(func() bool {
					_ = s.revSig().Get()
					_ = inSig.Get()
					_ = sugsOpenMemo.Get()
					_, _, _, _, showCards, showSugs := s.liteViewState()
					barVisible := !s.lite.barHidden && !s.lite.barClosing && !s.lite.closing && !s.lite.hidden
					showChips := barVisible && !showSugs && showCards && !s.chat.running && (len(s.sug.nextItems) > 0 || (s.chat.turnHadChips && len(s.chat.chips) > 0))
					if !s.lite.closing && !s.lite.barClosing {
						s.lite.hadChips = showChips
					}
					return showChips
				}, func() {
					outer := ui.Column().Key("lchips-collapse").Style(
						style.Width(style.Fill), style.NoShrink(true),
						s.liteCollapsibleSpringAttr(400*time.Millisecond, 0.14, false),
					)
					outer.Children(func() {
						inner := ui.Column().Key("lchips-inner").Style(
							style.Width(style.Fill), style.NoShrink(true),
							s.liteInnerFadePoseOpts(8, 0.97, 360*time.Millisecond, 0.14, 120*time.Millisecond, 70*time.Millisecond, false),
						)
						inner.Children(func() {
							ui.Dynamic(func() {
								_ = s.revSig().Get()
								s.liteChips()
							})
						})
					})
				})

				// 3. Suggestions / Slash Menu (fast 120ms curveOut exit before height clips)
				ui.Show(func() bool {
					_ = s.revSig().Get()
					_ = inSig.Get()
					_ = sugsOpenMemo.Get()
					_, list, _, _, _, showSugs := s.liteViewState()
					if !s.lite.closing {
						s.lite.hadSugs = showSugs
						if showSugs {
							s.lite.hadSugCount = len(list)
						} else {
							s.lite.hadSugCount = 0
						}
					}
					if !showSugs {
						s.chat.sel = -1
					}
					return showSugs && !s.lite.closing && !s.lite.hidden
				}, func() {
					outer := ui.Column().Key("lsugs-collapse").Style(
						style.Width(style.Fill), style.NoShrink(true),
						s.liteCollapsibleSpringAttr(400*time.Millisecond, 0.14, false),
					)
					outer.Children(func() {
						inner := ui.Column().Key("lsugs-inner").Style(
							style.Width(style.Fill), style.NoShrink(true),
							s.liteInnerFadePoseOpts(8, 0.97, 360*time.Millisecond, 0.14, 120*time.Millisecond, 50*time.Millisecond, false),
						)
						inner.Children(func() {
							ui.Dynamic(func() {
								_ = s.revSig().Get()
								_ = inSig.Get()
								_ = sugsOpenMemo.Get()
								_, list, ghost, _, _, showSugs := s.liteViewState()
								if showSugs {
									s.lite.lastSugs = list
									s.lite.lastGhost = ghost
									s.sugsView("l:open:sugs", list, ghost, true)
								} else if s.panel != nil && len(s.lite.lastSugs) > 0 {
									s.sugsView("l:open:sugs", s.lite.lastSugs, s.lite.lastGhost, true)
								}
							})
						})
					})
				})

				// 4. Reactive Live Execution Phase Pill (driven by streamBusySig, 0 full rebuilds)
				s.liteBubblesView()

				// 5. Quick local answer, background status strip, attention pill, active-session pill, pending images
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					_ = inSig.Get()
					barVisible := !s.lite.barHidden && !s.lite.hidden
					if barVisible && !s.lite.barClosing && !s.lite.closing && s.chat.hasAnswer {
						a := s.chat.answer
						ui.Row().Key("answer").Style(style.Gap(8), style.Padding(7, 8, 7, 14), style.Radius(16), style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline), style.Align(style.Center), style.Shadow(theme.Elev2)).Children(func() {
							ui.Text("= "+a.Text).Style(style.Font(theme.Display), style.FontSize(16), style.FontWeight(600), style.Grow(1)).Selectable()
							fine("↵ copy")
							btnEl("Ask", btnGhost, true).Key("lite-ans-ask").Tooltip("Send to the agent instead").OnClick(func() {
								s.liteSubmit(true)
							})
						})
					}
					if !s.lite.closing && !s.lite.hidden {
						s.bgStatusStrip(true)
						s.liteAttentionPill()
						s.liteStickerRestorePill()
					}
					if barVisible && !s.lite.barClosing && !s.lite.closing && s.IsDropPortalOpen() {
						s.dropPortalInlineCard(false)
					}
					if barVisible && !s.lite.barClosing && !s.lite.closing {
						if badge := s.ActiveSessionBadgeLabel(); badge != "" {
							accent := s.consoleAccent()
							ui.Row().Key("lite-session-pill").Style(
								style.AlignSelf(style.End), style.Gap(6), style.Padding(3, 8, 3, 10),
								style.Radius(999), style.Background(theme.SurfaceLowest),
								style.BorderWidth(1), style.BorderColor(theme.Outline),
								style.Align(style.Center), style.Shadow(theme.Elev1),
							).Children(func() {
								ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(accent.Primary), style.NoShrink(true))
								ui.Text(badge).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
								ui.Box().Key("lite-back-main").Style(
									style.Padding(2, 7), style.Radius(999), style.Background(theme.SecContainer),
									style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
								).Role(ui.RoleButton).Label(s.tr("切回主聊", "Back to Main")).Children(func() {
									ui.Text(s.tr("切回主聊", "Main")).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.SingleLine(true))
								}).OnClick(func() {
									s.switchSession(mainSessionID)
								})
							})
						}
					}
					if barVisible && !s.lite.barClosing && !s.lite.closing && s.hasPendingAttachments() {
						s.pendingImagesStrip("lite", true)
					}
				})

				// 5b. Permission options, right above the button that opens them
				ui.Show(func() bool {
					_ = s.revSig().Get()
					return s.permPopOpen(permAtLite) && !s.lite.barHidden && !s.lite.barClosing && !s.lite.closing && !s.lite.hidden
				}, func() {
					ui.Dynamic(func() {
						_ = s.revSig().Get()
						s.permissionCard(permAtLite, s.activeSessID(), style.Margin(0, 4))
					})
				})

				// 6. Floating Capsule Bar (cushioned spring expand/collapse + single-pass orbiting glow ring)
				ui.Show(func() bool {
					_ = s.revSig().Get()
					return !s.lite.barHidden && !s.lite.barClosing && !s.lite.closing && !s.lite.hidden
				}, func() {
					s.liteBarMount(inSig, focusSig)
				})
			})
		})

		// Track stack height for post-collapse compaction ONLY — never call
		// async NSWindow.setFrame during live growth/animation so the Lite bar
		// stays rock-solid vertically with zero pogo-jumping.
		colSize := col.Size()
		var lastRegionH int
		ui.Effect(func() {
			sz := colSize.Get()
			if sz.Height > 0 {
				s.lite.contentH = min(liteMaxH, int(sz.Height+0.5)+2*litePad)
				h := min(liteMaxH-2*litePad, int(sz.Height+0.5)+8)
				if runtime.GOOS != "darwin" && s.lite.win != nil && h != lastRegionH {
					lastRegionH = h
					s.lite.win.SetInputRegion([]mygo.Rectangle{{
						X:      max(0, litePad-4),
						Y:      max(0, liteMaxH-litePad-h),
						Width:  liteW + 8,
						Height: h + 8,
					}})
				}
			}
		})
	})
}

func (s *Shell) liteRunChip(ch capability.Chip) {
	s.setChatInput("")
	s.chat.hasAnswer = false
	s.runChip(ch)
	if ch.Kind == capability.Open {
		s.hideLite()
	}
}

func liteTurnKey(t liteTurn) string {
	if t.id > 0 {
		return fmt.Sprintf("t%d", t.id)
	}
	for _, m := range t.msgs {
		if m.id > 0 {
			return fmt.Sprintf("m%d", m.id)
		}
	}
	return "p:" + oneLine(t.prompt, 40)
}

// liteCards shows the newest reply bubble in full. When a new reply bubble
// arrives, the previous bubble stays readable for 1s (litePrevHoldDur) and
// then smoothly fades out over 450ms (hovering freezes fade-out so the user
// can finish reading).
func (s *Shell) liteCards(turns []liteTurn, now time.Time) {
	c := ui.Current()
	if len(turns) == 0 {
		return
	}
	if s.lite.turnReplacedAt == nil {
		s.lite.turnReplacedAt = map[string]time.Time{}
	}
	if s.lite.turnHovered == nil {
		s.lite.turnHovered = map[string]bool{}
	}
	newestKey := liteTurnKey(turns[len(turns)-1])
	if newestKey != s.lite.prevNewestKey {
		if s.lite.prevNewestKey != "" {
			if _, exists := s.lite.turnReplacedAt[s.lite.prevNewestKey]; !exists {
				s.lite.turnReplacedAt[s.lite.prevNewestKey] = now
			}
		}
		s.lite.prevNewestKey = newestKey
	}

	nextTickDelay := time.Duration(0)
	scheduleTick := func(d time.Duration) {
		if d < 50*time.Millisecond {
			d = 50 * time.Millisecond
		}
		if nextTickDelay == 0 || d < nextTickDelay {
			nextTickDelay = d
		}
	}
	start := max(0, len(turns)-3)
	cardsSt := style.Of(style.Gap(8), style.Padding(6, 2, 2, 2))
	cardsCol := ui.Column().Key(fmt.Sprintf("lcards-%d", s.lite.cardShiftRun)).Style(cardsSt)
	if s.lite.cardShiftRun > 0 && s.lite.cardShiftFromY != 0 {
		shiftKey := fmt.Sprintf("l:shift:%d", s.lite.cardShiftRun)
		if s.seen == nil {
			s.seen = map[string]bool{}
		}
		if !s.seen[shiftKey] {
			s.seen[shiftKey] = true
			dur := 320 * time.Millisecond
			ease := curveOut
			if s.lite.cardShiftFromY > 0 {
				dur = 420 * time.Millisecond
				ease = curveSpring
			}
			gy := ui.Keyframes([]ui.Keyframe{
				{Value: s.lite.cardShiftFromY},
				{At: dur, Value: 0, Ease: ease},
			})
			cardsCol.Style(ui.LivePose(func() style.Transform { return style.Transform{Y: gy.Get()} }))
		}
	}
	cardsCol.Children(func() {
		for i := start; i < len(turns); i++ {
			t := turns[i]
			newest := i == len(turns)-1
			tkey := liteTurnKey(t)
			key := fmt.Sprint("turn", s.lite.from, "_", tkey)

			prevOp, prevDy, prevScale := float32(1), float32(0), float32(1)
			if !newest {
				repAt, ok := s.lite.turnReplacedAt[tkey]
				if !ok {
					repAt = now
					s.lite.turnReplacedAt[tkey] = now
				}
				elapsed := now.Sub(repAt)
				hovered := s.lite.turnHovered[tkey]
				if elapsed >= litePrevHoldDur+litePrevFadeDur && !hovered {
					continue // previous bubble finished its 1s hold + fade-out
				}
				if !hovered {
					if elapsed < litePrevHoldDur {
						prevOp, prevDy, prevScale = 1, 0, 0.98
						// Sleep cleanly until the 1s hold ends instead of 30Hz global invalidation.
						scheduleTick(litePrevHoldDur - elapsed)
					} else {
						p := float32(elapsed-litePrevHoldDur) / float32(litePrevFadeDur)
						if p > 1 {
							p = 1
						}
						ease := p * p * (3 - 2*p)
						prevOp = max(0, 1-ease)
						prevDy = -10 * ease
						prevScale = 0.98 - 0.05*ease
						scheduleTick(66 * time.Millisecond)
					}
				}
			}

			slotKey := "lslot-" + key
			slotSt := style.Of(style.Origin(0.92, 1))
			if !newest {
				slotSt = style.Of(slotSt, style.Y(prevDy), style.Scale(prevScale), style.Opacity(prevOp))
			}
			ui.Box().Key(slotKey).Style(slotSt).Children(func() {
				// A silent note (an app notice alone) is an inverse MD3 toast pill.
				if len(t.msgs) == 1 && t.msgs[0].role == roleNotice && t.prompt == "" {
					m := t.msgs[0]
					n := ui.Row().Key(key).Style(style.AlignSelf(style.End), style.Gap(8), style.Align(style.Center), style.Padding(6, 13, 6, 9), style.Radius(999), style.Background(theme.InvBg), style.Shadow(theme.Elev3))
					if !newest {
						n.OnHover(func(in bool) { s.lite.turnHovered[tkey] = in })
					}
					s.enter(n, "l:note:"+key, style.Transform{Y: 12, Scale: 0.98}, style.Transform{}, ui.Animation{
						Spring: ui.SpringOptions{Duration: 360 * time.Millisecond, Bounce: 0},
					})
					n.Children(func() {
						theme.Mark(5, false, c.Now())
						ui.Text(m.text).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.InvFg))
						if newest {
							iconBtn("dismiss-note", s.tr("关闭", "Dismiss"), iconClose, iconStyle{size: 20, fg: theme.InvFg.Alpha(0.75), hover: theme.InvFg.Alpha(0.16), turn: 90, iconPx: 10}).OnClick(s.dismissLiteReplies)
						}
					})
					return
				}
				if !newest {
					// Stay crisp & readable during the 1s hold, then fade smoothly away.
					ui.Column().Key(key).Style(
						style.Radius(22), style.Background(theme.SurfaceLowest),
						style.BorderWidth(1), style.BorderColor(theme.Line),
						style.Shadow(theme.Elev3),
						style.Origin(0.85, 1), style.Padding(12, 14), style.Gap(6),
					).OnHover(func(in bool) {
						s.lite.turnHovered[tkey] = in
					}).Children(func() {
						if t.prompt != "" {
							ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
								theme.Mark(5, false, c.Now())
								ui.Text(oneLine(t.prompt, 70)).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true))
							})
						}
						if body := firstLine(t); body != "" {
							ui.Text(oneLine(body, 180)).Style(style.FontSize(13.5), style.LineHeight(1.5), style.TextColor(theme.Ink))
						}
					})
					return
				}
				card := ui.Column().Key(key).Style(
					style.Radius(22), style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Shadow(theme.Elev3),
					style.Origin(0.85, 1), style.Padding(14, 16), style.Gap(9),
				)
				s.enter(card, "l:card:"+key, style.Transform{Y: 12, Scale: 0.98}, style.Transform{}, ui.Animation{
					Spring: ui.SpringOptions{Duration: 360 * time.Millisecond, Bounce: 0},
				})
				card.Children(func() {
					if t.prompt != "" {
						accent := s.consoleAccent()
						promptPill := ui.Row().Key(fmt.Sprintf("lprompt-%d", t.promptMsgID)).Style(
							style.Position(style.Relative),
							style.AlignSelf(style.Start),
							style.MaxWidth(liteW-96),
							style.Gap(7), style.Align(style.Center),
							style.Padding(5, 10, 5, 9), style.Margin(0, 58, 0, 0),
							style.Radius(14, 14, 4, 14),
							style.Background(accent.Container.Alpha(0.72)),
							style.Origin(0.05, 1),
						)
						s.enter(promptPill, "l:prompt:"+key, style.Transform{Y: 10, Scale: 0.97}, style.Transform{}, ui.Animation{
							Spring: ui.SpringOptions{Duration: 280 * time.Millisecond, Bounce: 0},
						})
						promptPill.Children(func() {
							theme.Mark(4.5, false, c.Now())
							ui.Text(oneLine(t.prompt, 70)).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(accent.OnContainer), style.SingleLine(true), style.Shrink(1))
							if t.promptMsgID > 0 {
								s.consoleRenderUserBubbleShimmer(t.promptMsgID, 14, 14, 4, 14)
							}
						})
					}
					// Keep the newest turn subscribed even before the first reply.
					{
						// Persisted ScrollState with zero-frame rebuild immunity, velocity-preserving
						// spring auto-scroll (240ms stream / 300ms new reply), upward-scroll yield,
						// and soft top/bottom ui.Mask edge fade.
						svState := s.liteScrollState()
						turnSwitched := s.lite.scrollTurnKey != tkey
						if turnSwitched {
							s.lite.scrollTurnKey = tkey
							s.lite.lastMsgCount = 0
							s.lite.lastScrollMaxY = 0
							s.lite.savedScrollY = 0
							s.lite.lastObservedY = 0
							s.lite.stickToBottom = true
							s.lite.forceScroll = true
						}
						s.lite.restoringScroll = true
						if turnSwitched || s.lite.stickToBottom || s.lite.forceScroll {
							svState.ScrollTo(0, math.MaxFloat32)
						} else {
							svState.ScrollTo(0, s.lite.savedScrollY)
						}
						maskSolid := style.RGB(0, 0, 0)
						cardSV := ui.ScrollView().Key("lcard-scroll-"+key).TrackScroll(svState).Style(style.MaxHeight(420), style.MinHeight(0)).Mask(ui.Mask{
							Image: ui.LinearGradient{
								Angle: 180,
								Stops: []ui.GradientStop{
									{At: 0.00, Color: style.Transparent},
									{At: 0.025, Color: maskSolid},
									{At: 0.955, Color: maskSolid},
									{At: 1.00, Color: style.Transparent},
								},
							},
						})
						var cardInner ui.Element
						visCount := 0
						cardSV.Children(func() {
							cardInner = ui.Column().Style(style.Gap(8), style.Padding(4, 2, 8, 0))
							cardInner.Children(func() {
								if t.user != nil {
									s.renderMessagePartsSized(t.user, true)
								}
								for _, m := range t.msgs {
									if !s.messageVisible(m) {
										if m.role == roleAgent {
											s.renderMessagePartsSized(m, true)
										}
										continue
									}
									visCount++
									mc := ui.Column().Key(m.id)
									s.enter(mc, fmt.Sprintf("l:msg:%d", m.id), style.Transform{Y: 8, Scale: 0.99}, style.Transform{}, ui.Animation{
										Spring: ui.SpringOptions{Duration: 320 * time.Millisecond, Bounce: 0},
									})
									mc.Children(func() {
										if m.role == roleAgent {
											ui.Column().Style(style.FontSize(13.5), style.LineHeight(1.68)).Children(func() {
												s.consoleRenderAgentBubbleBodyForSurface(m, s.liteStreamMarkdownOpts(), widgetSurfaceSummary)
												s.renderMessagePartsSized(m, true)
											})
										} else {
											s.message(m)
										}
									})
								}
								s.renderMediaTailSized(true)
							})
						})
						// Yield auto-scroll ONLY on genuine user upward scroll — never while
						// restoring a freshly mounted ScrollView or on a transient y=0 frame.
						ui.Effect(func() {
							y := svState.Y()
							maxY := svState.MaxY()
							scrolling := svState.Scrolling()
							prevMaxY := s.lite.lastScrollMaxY
							s.lite.lastScrollMaxY = maxY
							if maxY <= 0 {
								s.lite.stickToBottom = true
								s.lite.savedScrollY = 0
								s.lite.lastObservedY = 0
								return
							}
							if s.lite.restoringScroll {
								return
							}
							if y == 0 && s.lite.lastObservedY > 60 && s.lite.stickToBottom {
								svState.ScrollTo(0, maxY)
								return
							}
							if !s.lite.forceScroll && !scrolling && maxY <= prevMaxY+1 {
								dist := maxY - y
								if y < s.lite.lastObservedY-4 && dist > 48 {
									s.lite.stickToBottom = false
								} else if dist <= 24 {
									s.lite.stickToBottom = true
								}
							}
							s.lite.savedScrollY = y
							s.lite.lastObservedY = y
						})
						svSz := cardSV.Size()
						inSz := cardInner.Size()
						msgCountSnap := visCount
						var followTarget scrollFollowTarget
						ui.Effect(func() {
							sh := svSz.Get().Height
							ih := inSz.Get().Height
							if sh <= 0 {
								return
							}
							targetBottom, targetChanged := followTarget.update(ih, sh)
							if ih <= sh {
								s.lite.lastMsgCount = msgCountSnap
								s.lite.forceScroll = false
								s.lite.restoringScroll = false
								s.lite.savedScrollY = 0
								s.lite.lastObservedY = 0
								return
							}
							if s.lite.restoringScroll {
								restoreY := targetBottom
								if !s.lite.stickToBottom && !s.lite.forceScroll {
									restoreY = min(s.lite.savedScrollY, targetBottom)
								}
								svState.ScrollTo(0, restoreY)
								s.lite.lastMsgCount = msgCountSnap
								s.lite.savedScrollY = restoreY
								s.lite.lastObservedY = restoreY
								s.lite.lastScrollMaxY = targetBottom
								s.lite.forceScroll = false
								s.lite.restoringScroll = false
								return
							}
							newMsg := msgCountSnap > s.lite.lastMsgCount
							forced := s.lite.forceScroll
							if targetChanged || newMsg || forced {
								s.lite.lastMsgCount = msgCountSnap
								s.lite.forceScroll = false
								if !s.lite.stickToBottom && !forced {
									return
								}
								if s.panel == nil {
									svState.ScrollTo(0, targetBottom)
									s.lite.savedScrollY = targetBottom
									s.lite.lastObservedY = targetBottom
									return
								}
								dur := 240 * time.Millisecond
								if newMsg || forced {
									dur = 300 * time.Millisecond
								}
								svState.ScrollTo(0, targetBottom, ui.Animation{
									Spring: ui.SpringOptions{Duration: dur, Bounce: 0},
								})
							}
						})
					}
					s.liteReplyActionBar(t)
					ui.Row().Key("x").Style(style.Position(style.Absolute), style.Top(9), style.Right(9), style.Gap(4), style.Align(style.Center)).Children(func() {
						ui.Box().Key("expand-chat").Style(
							style.Width(26), style.Height(26), style.Radius(13),
							style.Background(theme.SurfaceContainer),
							style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(s.tr("展开完整对话", "Open in Chat")).Tooltip(s.tr("展开完整对话", "Open in Chat")).Children(func() {
							ui.Icon(iconExpand).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
						}).OnClick(s.liteToPanel)
						ui.Box().Key("dismiss").Style(
							style.Width(26), style.Height(26), style.Radius(13),
							style.Background(theme.SurfaceContainer),
							style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(s.tr("关闭回复", "Dismiss")).Tooltip(s.tr("关闭回复", "Dismiss")).Children(func() {
							ui.Icon(iconClose).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
						}).OnClick(s.dismissLiteReplies)
					})
				})
			})
		}
	})
	if nextTickDelay > 0 && s.panel != nil {
		cancel := c.After(nextTickDelay, func() { s.invalidate() })
		ui.OnCleanup(cancel)
	}
}

// liteBubblesView renders the reactive live execution phase pill above the Lite
// capsule, driven purely by s.streamBusySig() + runningSig (0 full-window rebuilds,
// GPU text shimmer live-only). When the reply completes (TurnDone) or hands off
// to live streaming text, it pauses for a calm 380ms breathing beat live (immediate
// headless) and folds away on a zero-bounce spring (Spring{340ms, Bounce: 0}
// + 240ms EaseInOut inner dissolve) instead of snapping out.
func (s *Shell) liteBubblesView() {
	c := ui.Current()
	st := streamExt(s)
	busySig := s.streamBusySig()
	runSig := st.runningSig
	wantPhase := func() bool {
		return s.liteShouldShowPhasePill() && !s.lite.closing && !s.lite.hidden
	}
	initWant := wantPhase()
	if initWant {
		if txt := s.statusLineText(); txt != "" {
			s.lite.phaseLastTxt = txt
		}
	}
	openSig := ui.NewSignal(initWant)
	s.lite.phaseOpenSig = openSig

	ui.Watch(func() bool {
		_ = busySig.Get()
		_ = runSig.Get()
		_ = s.revSig().Get()
		return wantPhase()
	}, func(want, _ bool) {
		if want {
			if txt := s.statusLineText(); txt != "" {
				s.lite.phaseLastTxt = txt
			}
			s.lite.phaseHoldGen++
			s.lite.phaseHolding = false
			if !openSig.Peek() {
				openSig.Set(true)
			}
			return
		}
		if !openSig.Peek() {
			s.lite.phaseHolding = false
			return
		}
		if s.panel == nil || s.hasActiveStreamingText() {
			// Immediate handoff when Token #1 starts streaming (and always
			// immediate headless with 0 timers) so "思考中…" never lingers below
			// live text. Reserve the 380ms breathing beat strictly for
			// post-TurnDone / tool-only completion.
			s.lite.phaseHoldGen++
			s.lite.phaseHolding = false
			openSig.Set(false)
			return
		}
		if s.lite.phaseHolding {
			return
		}
		s.lite.phaseHolding = true
		s.lite.phaseHoldGen++
		gen := s.lite.phaseHoldGen
		time.AfterFunc(380*time.Millisecond, func() {
			if s.quitting {
				return
			}
			s.onMainNoInv(func() {
				if s.lite.phaseHoldGen != gen {
					return
				}
				s.lite.phaseHolding = false
				if !wantPhase() {
					openSig.Set(false)
				}
			})
		})
	})

	ui.Show(openSig, func() {
		outer := ui.Column().Key("lphase-outer").Style(
			style.Width(style.Fill),
			style.Align(style.End),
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
			inner := ui.Row().Key("lstat").Style(
				style.AlignSelf(style.End), style.Margin(0, 20, 0, 0),
				style.Gap(8), style.Align(style.Center),
				style.Padding(5, 13, 5, 9), style.Radius(999),
				style.Background(theme.InvBg), style.Shadow(theme.Elev3),
				style.Origin(0.92, 1),
				ui.Animate(&ui.Transition{
					Opacity:      true,
					Pose:         true,
					Animation:    ui.Animation{Duration: 220 * time.Millisecond, Ease: curveOut},
					ExitDuration: 120 * time.Millisecond,
					ExitEase:     curveOut,
				}),
				style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 6, Scale: 0.96})),
				style.Exit(style.Opacity(0), style.Pose(style.Transform{Y: -3, Scale: 0.96})),
			)
			inner.Children(func() {
				theme.Mark(5, false, c.Now())
				s.streamStatusLabel(func() string {
					_ = busySig.Get()
					_ = runSig.Get()
					_ = s.revSig().Get()
					if txt := s.statusLineText(); txt != "" {
						s.lite.phaseLastTxt = txt
						return txt
					}
					return s.lite.phaseLastTxt
				}, style.Of(style.FontSize(12), style.FontWeight(500)), theme.InvFg)
				ui.Show(func() bool {
					_ = busySig.Get()
					_ = runSig.Get()
					if s.panel == nil || !s.chat.running {
						return false
					}
					start := s.streamTurnStart()
					return !start.IsZero() && int(time.Since(start).Seconds()) >= 1
				}, func() {
					ui.Text(func() string {
						_ = busySig.Get()
						start := s.streamTurnStart()
						if start.IsZero() {
							return ""
						}
						sec := int(time.Since(start).Seconds())
						if sec < 1 {
							return ""
						}
						return fmt.Sprintf("%ds", sec)
					}).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.InvFg.Alpha(0.68)))
				})
			})
		})
	})
}

// liteTraceAt is the trace link under a lite card's last message.
func (s *Shell) liteTraceAt(t liteTurn, m *message) *traceTurn {
	if len(t.msgs) == 0 || t.msgs[len(t.msgs)-1] != m || m.turn == 0 {
		return nil
	}
	if m.role == roleAgent && !m.done {
		return nil
	}
	return s.turnByID(m.turn)
}

func firstLine(t liteTurn) string {
	for i := len(t.msgs) - 1; i >= 0; i-- {
		m := t.msgs[i]
		switch {
		case m.role == roleAgent && strings.TrimSpace(m.text) != "":
			return strings.TrimSpace(strings.SplitN(strings.TrimSpace(m.text), "\n", 2)[0])
		case m.card != nil:
			return m.card.Title
		case m.confirm != nil:
			return m.confirm.req.Title
		case m.role == roleNotice:
			return m.text
		}
	}
	if t.prompt != "" {
		return t.prompt
	}
	return "…"
}

// oneLine collapses s to one line of at most n characters.
func oneLine(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n-1]) + "…"
}

// liteChips are the agent's follow-up chips, small, under the cards.
func (s *Shell) liteChips() {
	chipRun := s.lite.run + s.lite.barRun
	row := ui.Row().Key("lchips").Style(style.Wrap(true), style.Gap(6), style.Justify(style.End), style.Origin(0.92, 1))
	if chipRun > 0 && !s.lite.closing && !s.lite.barClosing && s.lite.barRun > 0 {
		// Play follow-up chips entrance strictly ONCE per barRun using cushioned spring physics.
		s.enter(row, fmt.Sprintf("l:chips:%d", chipRun), style.Transform{Y: 12, Scale: 0.96}, style.Transform{}, ui.Animation{
			Spring: ui.SpringOptions{Duration: 360 * time.Millisecond, Bounce: 0},
		})
	}
	row.Children(func() {
		slate := theme.Seed(theme.SeedSlate)
		// Prefer LLM context-aware next steps in the active session's language
		// (avoiding mismatched static English chips like "Remind me in 10 minutes").
		if s.settings.get().smartSuggestEnabled() && len(s.sug.nextItems) > 0 {
			for i, it := range s.sug.nextItems {
				if i >= 3 {
					break
				}
				it := it
				ui.Row().Key(fmt.Sprint("lns-", i, it.Prompt)).Group().Style(
					style.Height(30), style.MaxWidth(liteW-8), style.Padding(0, 11, 0, 9), style.Gap(5), style.Radius(999),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SecContainer), style.BorderColor(slate.Primary.Alpha(0.32))),
					style.Align(style.Center), style.Cursor(style.CursorPointer),
					style.Shadow(theme.Elev1),
				).Label(it.Prompt).Role(ui.RoleButton).Children(func() {
					ui.Icon(iconSpark).Style(style.FontSize(11), style.NoShrink(true), style.TextColor(slate.Primary))
					ui.Text(oneLine(it.Prompt, 24)).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink), style.GroupHover(style.TextColor(theme.OnSecContainer)), style.SingleLine(true), style.Shrink(1))
				}).OnClick(func() {
					s.send(it.Prompt, "lite_next")
				})
			}
			return
		}
		for i, ch := range s.chat.chips {
			ch := ch
			lbl := ch.Label
			if cp, ok := s.reg.Get(ch.ID); ok {
				lbl, _ = s.capDisplay(cp)
			}
			b := ui.Box().Key(fmt.Sprint(i, ch.ID, lbl)).Group().Style(
				style.Height(32), style.Padding(0, 11, 0, 10), style.Radius(999),
				style.Background(theme.SurfaceLowest), style.Cursor(style.CursorPointer),
				style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.Shadow(theme.Elev1),
				style.Hover(style.Background(theme.SecContainer), style.BorderColor(slate.Primary.Alpha(0.32)), style.Y(-1)),
				style.Pressed(style.Scale(0.95)),
			).Label(lbl).Role(ui.RoleButton)
			s.enter(b, fmt.Sprint("l:chip:", s.chipsRound, i, ch.ID), poseDeal, style.Transform{},
				stagger(curve(curveSignature, 750), 120*time.Millisecond, 75*time.Millisecond, i)) // the one signature overshoot (Calm Motion)
			b.Children(func() {
				ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink), style.GroupHover(style.TextColor(theme.OnSecContainer)), style.SingleLine(true), style.Margin(style.AutoMargin, 0))
			}).OnClick(func() {
				s.liteRunChip(ch)
			})
		}
	})
}

// liteBarMount mounts the Lite capsule once so the TextInput never loses focus
// or IME composition across reactive updates, while animating cushioned spring
// expand/collapse and Agent Lite's single-pass orbiting perimeter glow ring on the GPU.
func (s *Shell) liteBarMount(inSig *ui.Signal[string], focusSig *ui.Signal[bool]) {
	c := ui.Current()
	st := streamExt(s)
	busySig := s.streamBusySig()
	runSig := st.runningSig
	barRadius := float32(liteBarH) / 2

	// Wrap with >= 8px bottom & side inset (NO style.Collapse clipping!) so the
	// single-pass orbiting halo shines unclipped and bar hide/show uses pure
	// Opacity + Scale(0.96->1) + Y(8->0) instead of guillotining the capsule.
	barInset := ui.Column().Key("lbar-inset").Style(
		style.Width(style.Fill),
		style.NoShrink(true),
		style.Padding(6, 4, 8, 4),
	)
	barInset.Children(func() {
		frame := ui.Box().Key("lbar-frame").Style(
			style.Width(style.Fill),
			style.Position(style.Relative),
			style.Origin(0.92, 1),
			s.liteInnerFadePoseOpts(8, 0.96, 420*time.Millisecond, 0.18, 170*time.Millisecond, 0, true),
		)
		frame.Children(func() {
			bar := ui.Row().Key("lbar").Style(
				style.Width(style.Fill), style.Height(liteBarH), style.NoShrink(true), style.Radius(barRadius),
				style.Padding(0, 7, 0, 14), style.Gap(6), style.Align(style.Center),
				style.Dynamic(func() style.Attr {
					_ = s.revSig().Get()
					_ = busySig.Get()
					_ = runSig.Get()
					_ = s.themeSig().Get()
					wait := s.pendingConfirm()
					live := s.chat.running
					foc := focusSig.Get()
					bdW, bdC := float32(1), theme.Outline
					switch {
					case wait:
						bdW, bdC = 1.5, theme.Sun
					case live:
						// Dim static focus border during execution so the single-pass
						// orbiting comet and halo shine around the capsule.
						bdW = 1
						if theme.IsDark() {
							bdC = theme.Line
						} else {
							bdC = theme.Outline.Alpha(0.5)
						}
					case foc:
						bdW, bdC = 1.5, theme.Blue
					}
					return style.Of(
						style.Background(theme.SurfaceLowest),
						style.BorderWidth(bdW), style.BorderColor(bdC),
						style.Shadow(theme.Elev2),
					)
				}),
			)

			bar.Children(func() {
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					_ = runSig.Get()
					if s.chat.running {
						s.renderAgentActivityOrb("lmark", s.activeSessID(), 24)
					} else {
						theme.Mark(5, false, c.Now())
					}
				})
				s.uploadPlusButton("lite-upload", 28)
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					_ = s.themeSig().Get()
					n := s.TrayCount()
					open := s.IsDropPortalOpen()
					accent := s.consoleAccent()
					bg, fg := style.Transparent, theme.Ink2
					if open || n > 0 {
						bg, fg = theme.SecContainer, theme.OnSecContainer
					}
					ui.Box().Key("lite-drop-portal").Style(
						style.Width(28), style.Height(28), style.Radius(14), style.Position(style.Relative),
						style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(s.tr("收集筐 / 任意门", "Drop Portal / Material Tray")).Tooltip(s.tr("收集筐 / 任意门：暂存多份素材后合并发送", "Drop Portal / Material Tray: stage materials before sending")).Children(func() {
						ui.Icon(iconInbox).Style(style.FontSize(13.5), style.TextColor(fg), style.Margin(style.AutoMargin))
						if n > 0 {
							ui.Box().Key("lite-drop-badge").Style(
								style.Position(style.Absolute), style.Top(-2), style.Right(-2),
								style.MinWidth(14), style.Height(14), style.Padding(0, 3), style.Radius(7),
								style.Background(accent.Primary),
							).Children(func() {
								ui.Text(fmt.Sprint(n)).Style(style.FontSize(9), style.FontWeight(700), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
							})
						}
					}).OnClick(s.ToggleDropPortal)
				})
				ui.Box().Key("inwrap").Style(style.Grow(1), style.MinWidth(0)).Children(func() {
					ui.Dynamic(func() {
						_ = s.revSig().Get()
						draft := inSig.Get()
						composing := s.lite.inputCtrl != nil && s.lite.inputCtrl.Composing()
						if focusSig.Get() && !composing {
							_, ghost := s.suggestions()
							liteGhostOver(draft, ghost, 13.5, 6)
						}
					})
					in := ui.TextInput(inSig).Placeholder(func() string {
						_ = s.revSig().Get()
						_ = runSig.Get()
						draft := inSig.Get()
						focused := focusSig.Get()
						wait := s.pendingConfirm()
						live := s.chat.running
						_, ghost := s.suggestions()
						switch {
						case wait:
							return s.tr("等待上方确认…", "Waiting for your answer above")
						case live:
							return s.tr("可以继续补充，或点右侧停止…", "Type next message, or click stop…")
						case draft == "" && ghost != "" && focused:
							return "" // Layer 1 empty-box ghost prompt takes the placeholder slot cleanly
						default:
							return s.tr("问点什么 · ⌘K 探索", "Ask · ⌘K Explore")
						}
					}).OnPaste(func(text string) bool {
						return s.TryPasteComposerAttachmentWithText(text)
					}).OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyTab && k.Mods == 0 {
							s.SetDraftText(s.DraftSessionID(), k.Text())
							_, ghost := s.suggestions()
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
							_, list, _, _, _, showSugs := s.liteViewState()
							if showSugs && len(list) > 0 {
								s.chat.sel = min(s.chat.sel+1, len(list)-1)
								s.invalidate()
								return true
							}
						}
						if k.Key == ui.KeyEnter && k.Mods == ui.Cmd && strings.TrimSpace(k.Text()) == "" && !s.chat.running && s.liteLatestCompletedReplyText() != "" {
							_ = s.PasteBackToPrevApp("")
							return true
						}
						if k.Key == ui.KeyUp && k.Mods == 0 {
							_, list, _, _, _, showSugs := s.liteViewState()
							if showSugs && len(list) > 0 {
								s.chat.sel = max(s.chat.sel-1, -1)
								s.invalidate()
								return true
							}
						}
						return false
					}).OnSubmit(func() {
						s.SetDraftText(s.DraftSessionID(), inSig.Peek())
						if s.chat.running && strings.TrimSpace(s.chat.input) == "" && !s.hasPendingAttachments() {
							return
						}
						s.updateAnswer()
						s.liteSubmitEnter()
					}).OnChange(func() {
						s.SetDraftText(s.DraftSessionID(), inSig.Peek())
						s.updateAnswer()
						s.chat.sel, s.chat.sugClosed = -1, false
						s.onDraftChanged()
					})
					s.lite.inputCtrl = in
					in.Key("input").Ref(&s.lite.input).OnFocus(func(foc bool) {
						s.trackFocusBool(foc)
						focusSig.Set(foc)
						if !foc && s.panel != nil {
							c.After(220*time.Millisecond, func() {
								if !s.lite.closing && !s.lite.hidden {
									s.invalidate()
								}
							})
						}
					}).Style(
						style.Dynamic(func() style.Attr {
							_ = s.themeSig().Get()
							return style.PlaceholderColor(theme.Ink3)
						}),
						style.FontSize(13.5), style.Padding(8, 6), style.MinHeight(34), style.Background(style.Transparent), style.BorderWidth(0), style.BorderColor(style.Transparent), style.Width(style.Fill), style.Height(style.Fill),
					).Label(s.tr("向 Agent Lite 提问", "Ask Agent Lite"))
					ui.Watch(func() uint64 { return s.revSig().Get() }, func(_, _ uint64) {
						if s.lite.focus {
							s.lite.focus = false
							s.lite.input.Focus()
						}
					})
				})
				ui.Show(func() bool {
					_ = s.revSig().Get()
					_ = inSig.Get()
					composing := s.lite.inputCtrl != nil && s.lite.inputCtrl.Composing()
					if !focusSig.Get() || composing {
						return false
					}
					_, ghost := s.suggestions()
					return ghost != ""
				}, func() {
					tabKey()
				})
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					_ = s.themeSig().Get()
					s.permissionIconButton(permAtLite, s.activeSessID(), 24)
					iconBtn("expand", s.tr("展开完整对话面板", "Open in Panel mode, with the full chat"), iconExpand, iconStyle{size: 28, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 13}).OnClick(s.liteToPanel)
				})
				// Smooth 150ms EaseOut in-place Send <-> Stop morph on the primary action circle.
				ui.Box().Key("lite-primary-action").Style(
					style.Width(32), style.Height(32), style.Radius(16), style.NoShrink(true),
					style.Pressed(style.Scale(0.92)),
					style.Dynamic(func() style.Attr {
						_ = s.revSig().Get()
						_ = busySig.Get()
						_ = runSig.Get()
						_ = s.themeSig().Get()
						draft := inSig.Get()
						accent := s.consoleAccent()
						if s.chat.running {
							return style.Of(
								style.Background(theme.Ink.Alpha(0.10)),
								style.Hover(style.Background(theme.Ink.Alpha(0.16))),
								style.Cursor(style.CursorPointer),
							)
						}
						disabled := strings.TrimSpace(draft) == "" && !s.hasPendingAttachments() && s.chat.sel < 0
						if disabled {
							return style.Of(
								style.Background(theme.Ink.Alpha(0.08)),
								style.Hover(style.Background(theme.Ink.Alpha(0.08))),
								style.Cursor(style.CursorDefault),
							)
						}
						return style.Of(
							style.Background(accent.Primary),
							style.Hover(style.Background(accent.Primary)),
							style.Cursor(style.CursorPointer),
						)
					}),
					ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}}),
				).Role(ui.RoleButton).Label(func() string {
					_ = s.revSig().Get()
					_ = busySig.Get()
					_ = runSig.Get()
					if s.chat.running {
						return s.tr("停止", "Stop")
					}
					return s.tr("发送", "Send")
				}).Children(func() {
					isRunning := func() bool {
						_ = s.revSig().Get()
						_ = runSig.Get()
						return s.chat.running
					}
					ui.Show(isRunning, func() {
						stopSt := style.Of(
							style.FontSize(11), style.TextColor(theme.TomatoD), style.Margin(style.AutoMargin),
						)
						if s.panel != nil && s.isFreshStreamTurn() {
							stopSt = style.Of(
								stopSt,
								style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.84})),
								ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}}),
							)
						}
						ui.Icon(iconStop).Key("l-ico-stop").Style(stopSt)
					})
					ui.Show(func() bool { return !isRunning() }, func() {
						ui.Icon(iconSend).Key("l-ico-send").Style(
							style.FontSize(14), style.Margin(style.AutoMargin),
							style.Dynamic(func() style.Attr {
								_ = s.revSig().Get()
								_ = s.themeSig().Get()
								draft := inSig.Get()
								accent := s.consoleAccent()
								disabled := strings.TrimSpace(draft) == "" && !s.hasPendingAttachments() && s.chat.sel < 0
								fg := accent.OnPrimary
								if disabled {
									fg = theme.Ink.Alpha(0.38)
								}
								return style.TextColor(fg)
							}),
							style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.84})),
							ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}}),
						)
					})
				}).OnClick(func() {
					if s.chat.running {
						s.liteFinishTurn()
						s.stopActiveTurn()
						return
					}
					draft := inSig.Peek()
					disabled := strings.TrimSpace(draft) == "" && !s.hasPendingAttachments() && s.chat.sel < 0
					if !disabled {
						s.liteSubmitEnter()
					}
				})
			})

			// Single-pass comet and halo matching the capsule radius.
			s.consoleComposerSheen(barRadius)
		})
	})
}

func (s *Shell) liteSubmitEnter() {
	list, _ := s.suggestions()
	if !s.chat.sugClosed && !s.chat.running && s.chat.sel >= 0 && s.chat.sel < len(list) {
		s.EnsureLiteSafeSession()
		s.pickSuggestion(list[s.chat.sel])
		return
	}
	s.liteSubmit(false)
}

func (s *Shell) liteSubmit(force bool) {
	if strings.TrimSpace(s.chat.input) == "" && !s.hasPendingAttachments() {
		return
	}
	// Guard against silently firing a casual Lite prompt into a code Workbench.
	raw := s.chat.input
	imgs := s.chat.pendingImages
	files := s.chat.pendingFiles
	if switched, _ := s.EnsureLiteSafeSession(); switched {
		s.SetDraftText(mainSessionID, raw)
		if len(imgs) > 0 {
			s.chat.pendingImages = imgs
		}
		if len(files) > 0 {
			s.chat.pendingFiles = files
		}
	}
	s.submit(force)
}

// liteToPanel switches to L2 Chat (Panel) via the unified mode bus,
// preserving draft text, attachments, and running stream continuity.
func (s *Shell) liteToPanel() {
	s.usage.log("lite_expand", nil)
	_ = s.SwitchMode(ModeChat, "lite")
}
