package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/capability"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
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

func (s *Shell) liteActivePhase() *liteBubble {
	for i := len(s.lite.bubbles) - 1; i >= 0; i-- {
		if s.lite.bubbles[i].doneAt.IsZero() {
			return s.lite.bubbles[i]
		}
	}
	return nil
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
	if s.liteVisible() && !s.lite.closing && s.lite.barHidden {
		// Floating reply bubble is visible with bar tucked away: clicking ball /
		// shortcut smoothly re-expands the input bar beneath the reply!
		s.expandLiteBar()
		return
	}
	if s.liteVisible() && !s.lite.closing && time.Since(s.lastBlur) > 300*time.Millisecond {
		s.hideLite()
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
// into the ball while leaving floating agent reply bubbles on screen until
// manually dismissed via ×.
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
	shift := float32(liteBarH + 10)
	if s.lite.hadChips {
		shift += 40
	}
	s.invalidate()
	go func() {
		time.Sleep(225 * time.Millisecond)
		mygo.RunOnMain(func() {
			if s.lite.barClosing && s.lite.barGen == gen {
				s.lite.barClosing = false
				s.lite.barHidden = true
				s.lite.cardShiftFromY = -shift
				s.lite.cardShiftRun++
				s.invalidate()
			}
		})
	}()
}

// expandLiteBar smoothly pops the Lite input capsule (and follow-up chips) back
// beneath any floating reply bubble while gliding the reply bubble gently upward.
func (s *Shell) expandLiteBar() {
	wasCollapsed := s.lite.barHidden || s.lite.barClosing
	s.lite.barHidden = false
	s.lite.barClosing = false
	s.lite.barGen++
	s.lite.barRun++
	if wasCollapsed {
		shift := float32(liteBarH + 10)
		if s.lite.hadChips {
			shift += 40
		}
		s.lite.cardShiftFromY = shift
		s.lite.cardShiftRun++
	}
	s.chat.sugClosed = false
	s.lite.focus = true
	if s.lite.win != nil {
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
	if s.panel == nil {
		return
	}
	if s.needsSetup() {
		s.showPanel(source)
		return
	}
	if s.lite.win == nil {
		s.lite.win = mygo.NewWindow(mygo.WindowOptions{
			Title: "Agent Lite", Panel: true, Hidden: true, Frameless: true, Transparent: true, DisableShadow: true,
			DisableResize: true, Width: liteW + 2*litePad, Height: liteBarH + 2*litePad, Content: ui.View(s.LiteView),
		})
		s.lite.win.OnBlur(s.blurred)
		s.lite.win.OnClose(func(e *mygo.CloseEvent) {
			if s.quitting {
				return
			}
			e.PreventDefault()
			s.hideLite()
		})
	}
	wasOpen := s.lite.win.IsVisible() && !s.lite.closing
	if wasOpen && (s.lite.barHidden || s.lite.barClosing) {
		s.expandLiteBar()
		return
	}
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
			s.resetLiteTurnFade()
		}
		s.setChatInput("")
		s.chat.hasAnswer = false
		s.chat.sugClosed = false
		s.lite.sel = -1
		s.lite.run++
		s.lite.shownAt = time.Now()
		s.replay("l:open:")
		s.data.Reminders.MarkSeen()
		s.rankChips()
		s.usage.log("lite_open", map[string]any{"source": source})
		if s.lite.h == 0 {
			s.lite.h = liteBarH + 2*litePad
		}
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

// placeLite puts the capsule directly above the floating ball, right-aligned
// with the ball, growing upward. Sitting above the ball keeps it clear of
// the centered bottom dock so opening Lite never shoves the dock or cards.
func (s *Shell) placeLite() {
	if s.lite.win == nil {
		return
	}
	var right, bottom int
	if s.ball != nil && s.ball.IsVisible() {
		b := s.ballDisc()
		right, bottom = b.X+b.Width+litePad, b.Y-12+litePad
	} else {
		w := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint()).WorkArea
		right, bottom = w.X+w.Width-24+litePad, w.Y+w.Height-96+litePad
	}
	width := liteW + 2*litePad
	s.lite.win.SetBounds(rect{X: right - width, Y: bottom - s.lite.h, Width: width, Height: s.lite.h})
}

func (s *Shell) hideLite() {
	if !s.liteVisible() || s.lite.closing {
		return
	}
	if s.pendingConfirm() {
		return // a question waits for an answer
	}
	if s.panel == nil {
		s.lite.win.Hide()
		return
	}
	// Smoothly tuck items back into the ball in reverse sequential order
	// (top → bottom, then capsule last), snappier and faster than entrance.
	s.lite.closing = true
	s.lite.barClosing = false
	s.lite.barGen++
	s.lite.gen++
	s.lite.run++
	var barDelay time.Duration
	switch {
	case s.lite.hadSugs && s.lite.hadSugCount > 0:
		barDelay = 15*time.Millisecond + time.Duration(s.lite.hadSugCount)*34*time.Millisecond
	case s.lite.hadCardCount > 0:
		barDelay = time.Duration(s.lite.hadCardCount)*34*time.Millisecond + 15*time.Millisecond
	}
	s.lite.exitBarDelay = barDelay
	gen := s.lite.gen
	s.invalidate()
	wait := barDelay + 175*time.Millisecond
	go func() {
		time.Sleep(wait)
		mygo.RunOnMain(func() {
			if s.lite.win != nil && s.lite.closing && s.lite.gen == gen {
				s.lite.closing = false
				s.lite.barHidden = false
				s.lite.win.Hide()
				s.invalidate()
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
	id     int
	prompt string
	msgs   []*message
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
			t.prompt = m.text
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
	for _, t := range turns {
		hasVisible := false
		for _, m := range t.msgs {
			if !s.messageVisible(m) {
				continue
			}
			hasVisible = true
			break
		}
		if hasVisible {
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
	ui.Shortcut(0, ui.KeyEscape, func() {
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
		s.drainToasts()
	})

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		var col ui.Element
		ui.Column().Key("lite").Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(litePad), style.Justify(style.End)).Children(func() {
			col = ui.Column().Key("stack").Style(style.Gap(10), style.Origin(0.92, 1))
			col.Children(func() {
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					now := s.liteNow()
					s.litePruneBubbles(now)
					replyTurns, _, _, _, showCards, _ := s.liteViewState()
					if !s.lite.closing {
						if showCards {
							s.lite.hadCardCount = min(3, len(replyTurns))
						} else {
							s.lite.hadCardCount = 0
						}
					}
					if showCards {
						s.liteCards(replyTurns, now)
					}
				})
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					_ = inSig.Get()
					_ = sugsOpenMemo.Get()
					_, list, ghost, _, showCards, showSugs := s.liteViewState()
					barVisible := !s.lite.barHidden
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
					showChips := barVisible && !showSugs && showCards && !s.chat.running && (len(s.sug.nextItems) > 0 || (s.chat.turnHadChips && len(s.chat.chips) > 0))
					if s.lite.barClosing {
						showChips = s.lite.hadChips && showCards && !s.chat.running
					} else if !s.lite.closing {
						s.lite.hadChips = showChips
					}
					if showChips {
						s.liteChips()
					}
					if showSugs {
						s.sugsView("l:open:sugs", list, ghost, true)
					}
					if line := s.statusLineText(); line != "" {
						st := ui.Row().Key("lstat").Style(style.AlignSelf(style.End), style.Margin(0, 20, 0, 0), style.Gap(8), style.Align(style.Center), style.Padding(5, 13, 5, 9), style.Radius(999), style.Background(style.RGBA(23, 21, 28, 0.88)))
						s.enter(st, "l:stat:"+line, poseFadeUp, style.Transform{}, curve(curveOut, 300))
						st.Children(func() {
							theme.Mark(5, true, c.Now())
							ui.Text(line).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.White))
						})
					}
					if barVisible && !s.lite.barClosing && s.chat.hasAnswer {
						a := s.chat.answer
						ui.Row().Key("answer").Style(style.Gap(8), style.Padding(7, 8, 7, 14), style.Radius(16), style.Background(theme.Paper), style.BorderWidth(1), style.BorderColor(theme.Line), style.Align(style.Center), style.Shadow(style.BoxShadow{X: 0, Y: 4, Blur: 12, Spread: -4, Color: style.RGBA(0, 0, 0, 0.16)})).Children(func() {
							ui.Text("= "+a.Text).Style(style.Font(theme.Display), style.FontSize(16), style.FontWeight(800), style.Grow(1)).Selectable()
							fine("↵ copy")
							btnEl("Ask", btnGhost, true).Key("lite-ans-ask").Tooltip("Send to the agent instead").OnClick(func() {
								s.liteSubmit(true)
							})
						})
					}
					s.bgStatusStrip(true)
				})
				ui.Show(func() bool {
					_ = s.revSig().Get()
					return !s.lite.barHidden
				}, func() {
					s.liteBarMount(inSig, focusSig)
				})
			})
		})

		// The window grows upward with what it shows (freeze size while closing or bar-tucking).
		colSize := col.Size()
		ui.Effect(func() {
			sz := colSize.Get()
			if !s.lite.closing && !s.lite.barClosing && sz.Height > 0 {
				h := min(liteMaxH, int(sz.Height+0.5)+2*litePad)
				if h != s.lite.h {
					s.lite.h = h
					if s.lite.win != nil {
						go mygo.RunOnMain(s.placeLite)
					}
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
			if s.lite.run > 0 && s.lite.closing {
				idx := i - start
				slotKey = fmt.Sprintf("lslot-close-%d-%s", s.lite.run, key)
				k := ui.Keyframes([]ui.Keyframe{
					{Value: 1},
					{At: 135 * time.Millisecond, Value: 0, Ease: curveIn},
				}, ui.KeyframeOptions{Delay: time.Duration(idx) * 34 * time.Millisecond})
				slotSt = style.Of(
					slotSt,
					ui.LivePose(func() style.Transform {
						v := k.Get()
						return style.Transform{Y: 36 * (1 - v), Scale: 0.78 + 0.22*v}
					}),
					ui.LiveOpacity(k),
				)
			} else if !newest {
				slotSt = style.Of(slotSt, style.Y(prevDy), style.Scale(prevScale), style.Opacity(prevOp))
			}
			ui.Box().Key(slotKey).Style(slotSt).Children(func() {
				// A silent note (an app notice alone) is a dark pill.
				if len(t.msgs) == 1 && t.msgs[0].role == roleNotice && t.prompt == "" {
					m := t.msgs[0]
					n := ui.Row().Key(key).Style(style.AlignSelf(style.End), style.Gap(8), style.Align(style.Center), style.Padding(6, 13, 6, 9), style.Radius(999), style.Background(style.RGBA(23, 21, 28, 0.88)))
					if !newest {
						n.OnHover(func(in bool) { s.lite.turnHovered[tkey] = in })
					}
					s.enter(n, "l:note:"+key, posePop, style.Transform{}, curve(curveSpring, 500))
					n.Children(func() {
						theme.Mark(5, false, c.Now())
						ui.Text(m.text).Style(style.FontSize(12), style.TextColor(theme.White))
						if newest {
							iconBtn("dismiss-note", s.tr("关闭", "Dismiss"), iconClose, iconStyle{size: 20, fg: theme.White.Alpha(0.75), hover: theme.White.Alpha(0.16), turn: 90, iconPx: 10}).OnClick(s.dismissLiteReplies)
						}
					})
					return
				}
				if !newest {
					// Stay crisp & readable during the 1s hold, then fade smoothly away.
					ui.Column().Key(key).Style(
						style.Radius(20), style.Background(theme.Paper),
						style.BorderWidth(1), style.BorderColor(theme.Line),
						style.Shadow(style.BoxShadow{X: 0, Y: 5, Blur: 14, Spread: -4, Color: style.RGBA(0, 0, 0, 0.16)}),
						style.Origin(0.85, 1), style.Padding(12, 14), style.Gap(6),
					).OnHover(func(in bool) {
						s.lite.turnHovered[tkey] = in
					}).Children(func() {
						if t.prompt != "" {
							ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
								theme.Mark(5, false, c.Now())
								ui.Text(oneLine(t.prompt, 70)).Style(style.FontSize(11), style.FontWeight(650), style.TextColor(theme.Ink3), style.SingleLine(true))
							})
						}
						if body := firstLine(t); body != "" {
							ui.Text(oneLine(body, 180)).Style(style.FontSize(13.5), style.LineHeight(1.45), style.TextColor(theme.Ink))
						}
					})
					return
				}
				card := ui.Column().Key(key).Style(
					style.Radius(20), style.Background(theme.Paper),
					style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Shadow(style.BoxShadow{X: 0, Y: 5, Blur: 14, Spread: -4, Color: style.RGBA(0, 0, 0, 0.16)}),
					style.Origin(0.85, 1), style.Padding(13, 15), style.Gap(9),
				)
				s.enter(card, "l:card:"+key, posePop, style.Transform{}, curve(curveSpring, 520))
				card.Children(func() {
					if t.prompt != "" {
						ui.Row().Style(style.Gap(7), style.Align(style.Center), style.Padding(0, 58, 0, 0)).Children(func() {
							theme.Mark(5, false, c.Now())
							ui.Text(oneLine(t.prompt, 70)).Style(style.FontSize(11.5), style.FontWeight(650), style.TextColor(theme.Ink2), style.SingleLine(true))
						})
					}
					// Cap tall Lite reply bubbles in a scrollable container so long
					// answers NEVER push the follow-up chips or 48px input bar off
					// the bottom of the Lite window.
					ui.ScrollView().Key("lcard-scroll-"+key).Style(style.MaxHeight(420), style.MinHeight(0)).Children(func() {
						ui.Column().Style(style.Gap(8), style.Padding(0, 2, 2, 0)).Children(func() {
							for _, m := range t.msgs {
								if !s.messageVisible(m) {
									continue
								}
								mc := ui.Column().Key(m.id)
								s.enter(mc, fmt.Sprintf("l:msg:%d", m.id), style.Transform{Y: 10, Scale: 0.96}, style.Transform{}, curve(curveSpring, 400))
								mc.Children(func() {
									if m.role == roleAgent {
										s.agentText(m, 14)
									} else {
										s.message(m)
									}
									if tr := s.liteTraceAt(t, m); tr != nil {
										s.traceLink(tr)
									}
								})
							}
						})
					})
					ui.Row().Key("x").Style(style.Position(style.Absolute), style.Top(8), style.Right(8), style.Gap(4), style.Align(style.Center)).Children(func() {
						ui.Box().Key("expand-chat").Style(
							style.Width(24), style.Height(24), style.Radius(12),
							style.Background(theme.Paper2.Alpha(0.85)),
							style.Hover(style.Background(theme.Paper3)),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(s.tr("展开完整对话", "Open in Chat")).Tooltip(s.tr("展开完整对话", "Open in Chat")).Children(func() {
							ui.Icon(iconExpand).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
						}).OnClick(s.liteToPanel)
						ui.Box().Key("dismiss").Style(
							style.Width(24), style.Height(24), style.Radius(12),
							style.Background(theme.Paper2.Alpha(0.85)),
							style.Hover(style.Background(theme.Paper3)),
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

// liteBubblesView renders the floating ephemeral execution bubbles (Thinking,
// Search, Tool, Output) stacked smoothly above the Lite capsule. Each step pops
// in with its own V6 Seed Clover icon + live wavy motion, then lingers briefly
// with a check mark and floats away on its own TTL — never clobbering prior
// session reply cards.
func (s *Shell) liteBubblesView(now time.Time) {
	c := ui.Current()
	nextTickDelay := time.Duration(0)
	scheduleTick := func(d time.Duration) {
		if d < 50*time.Millisecond {
			d = 50 * time.Millisecond
		}
		if nextTickDelay == 0 || d < nextTickDelay {
			nextTickDelay = d
		}
	}
	ui.Column().Key("lbubbles").Style(style.Gap(6), style.Align(style.End), style.Margin(0, 8, 0, 0)).Children(func() {
		for _, b := range s.lite.bubbles {
			b := b
			seed, icon, tag := litePhaseMeta(b.phase)
			live := b.doneAt.IsZero()
			op, dy, sc := liteBubbleVisual(b, now)
			// Live bubbles animate via GPU-local WavyProgress (p.RepaintAfter) and
			// MUST NOT trigger 30Hz global s.invalidate() tree rebuilds!
			if !live && !b.hovered {
				elapsed := now.Sub(b.doneAt)
				fadeStart := b.ttl - 450*time.Millisecond
				if fadeStart < 0 {
					fadeStart = 0
				}
				if elapsed < fadeStart {
					scheduleTick(fadeStart - elapsed)
				} else if elapsed < b.ttl {
					scheduleTick(80 * time.Millisecond)
				} else {
					scheduleTick(50 * time.Millisecond)
				}
			}
			if b.hovered && !live {
				op, dy, sc = 1, 0, 1
			}
			pillSt := style.Of(
				style.Gap(8), style.Align(style.Center), style.Padding(5, 11, 5, 6), style.Radius(999),
				style.Background(theme.Paper), style.BorderWidth(1), style.BorderColor(seed.Container),
				style.Shadow(style.BoxShadow{X: 0, Y: 3, Blur: 10, Spread: -3, Color: style.RGBA(0, 0, 0, 0.14)}),
				style.Origin(0.92, 1),
			)
			if op < 1 {
				pillSt = style.Of(pillSt, style.Opacity(op))
			}
			pill := ui.Row().Key(fmt.Sprintf("lb-%d", b.id)).Style(pillSt).OnHover(func(in bool) { b.hovered = in })
			s.enter(pill, fmt.Sprintf("l:bub:%d", b.id), posePop, style.Transform{Y: dy, Scale: sc}, curve(curveSpring, 460))
			pill.Children(func() {
				// 4-leaf Clover identity icon in the phase's V6 Seed.
				kit.CloverIcon("ico", seed, icon, 22)
				ui.Text(tag).Style(style.FontSize(10), style.FontWeight(750), style.TextColor(seed.OnContainer), style.Background(seed.Container), style.Radius(999), style.Padding(1, 6), style.NoWrap(true))
				ui.Text(oneLine(b.label, 38)).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink), style.SingleLine(true))
				if live {
					ui.Box().Key("wavebox").Style(style.Width(40)).Children(func() {
						kit.WavyProgress("wave", seed, 1, s.panel != nil, now)
					})
				} else if b.isErr {
					ui.Icon(iconClose).Style(style.FontSize(11), style.TextColor(theme.TomatoD))
				} else {
					ui.Icon(iconCheck).Style(style.FontSize(11), style.TextColor(seed.Primary))
				}
			})
		}
	})
	if nextTickDelay > 0 && s.panel != nil {
		cancel := c.After(nextTickDelay, func() { s.invalidate() })
		ui.OnCleanup(cancel)
	}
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
	rowSt := style.Of(style.Wrap(true), style.Gap(6), style.Justify(style.End), style.Origin(0.92, 1))
	rowKey := "lchips"
	closing := s.lite.closing || s.lite.barClosing
	if chipRun > 0 && closing {
		rowKey = fmt.Sprintf("lchips-out-%d", chipRun)
		delay := time.Duration(s.lite.hadCardCount) * 34 * time.Millisecond
		if s.lite.barClosing && !s.lite.closing {
			delay = 0
		}
		k := ui.Keyframes([]ui.Keyframe{
			{Value: 1},
			{At: 130 * time.Millisecond, Value: 0, Ease: curveIn},
		}, ui.KeyframeOptions{Delay: delay})
		rowSt = style.Of(
			rowSt,
			ui.LivePose(func() style.Transform {
				v := k.Get()
				return style.Transform{Y: 26 * (1 - v), Scale: 0.82 + 0.18*v}
			}),
			ui.LiveOpacity(k),
		)
	}
	row := ui.Row().Key(rowKey).Style(rowSt)
	if chipRun > 0 && !closing && s.lite.barRun > 0 {
		// Play follow-up chips entrance strictly ONCE per barRun so hover or
		// background invalidations never replay the pop-in animation.
		s.enter(row, fmt.Sprintf("l:chips:%d", chipRun), style.Transform{Y: 22, Scale: 0.86}, style.Transform{}, delayed(curve(curveSpring, 360), 70*time.Millisecond))
	}
	row.Children(func() {
		// Prefer LLM context-aware next steps in the active session's language
		// (avoiding mismatched static English chips like "Remind me in 10 minutes").
		if s.settings.get().smartSuggestEnabled() && len(s.sug.nextItems) > 0 {
			palette := []string{theme.SeedIris, theme.SeedTerracotta, theme.SeedTeal}
			for i, it := range s.sug.nextItems {
				if i >= 3 {
					break
				}
				it := it
				seed := theme.Seed(palette[i%len(palette)])
				ui.Row().Key(fmt.Sprint("lns-", i, it.Prompt)).Group().Style(
					style.Height(30), style.MaxWidth(liteW-8), style.Padding(0, 11, 0, 9), style.Gap(5), style.Radius(999),
					style.Background(seed.Container), style.BorderWidth(1), style.BorderColor(seed.Primary.Alpha(0.28)),
					style.Hover(style.Background(seed.Primary), style.BorderColor(seed.Primary)),
					style.Align(style.Center), style.Cursor(style.CursorPointer),
					style.Shadow(style.BoxShadow{X: 0, Y: 3, Blur: 10, Spread: -3, Color: style.RGBA(0, 0, 0, 0.14)}),
				).Label(it.Prompt).Role(ui.RoleButton).Children(func() {
					ui.Icon(iconSpark).Style(style.FontSize(11), style.NoShrink(true), style.TextColor(seed.OnContainer), style.GroupHover(style.TextColor(seed.OnPrimary)))
					ui.Text(oneLine(it.Prompt, 24)).Style(style.FontSize(11.5), style.FontWeight(650), style.TextColor(seed.OnContainer), style.GroupHover(style.TextColor(seed.OnPrimary)), style.SingleLine(true), style.Shrink(1))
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
			tone := toneOf(ch.ID)
			bg, fg := tone.Fill, tone.On
			if ch.Kind == capability.Ask {
				bg, fg = theme.Paper, theme.Ink
			}
			b := ui.Box().Key(fmt.Sprint(i, ch.ID, lbl)).Style(
				style.Height(32), style.Padding(0, 11, 0, 9), style.Radius(11),
				style.Background(bg), style.Cursor(style.CursorPointer),
				style.BorderWidth(1), style.BorderColor(theme.Line),
				style.Shadow(style.BoxShadow{X: 0, Y: 3, Blur: 10, Spread: -3, Color: style.RGBA(0, 0, 0, 0.15)}),
				hoverLift(i),
				style.Pressed(style.Scale(0.9)),
			).Label(lbl).Role(ui.RoleButton)
			s.enter(b, fmt.Sprint("l:chip:", s.chipsRound, i, ch.ID), poseDeal, style.Transform{},
				stagger(curve(curveSpring, 750), 120*time.Millisecond, 75*time.Millisecond, i))
			b.Children(func() {
				ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(fg), style.SingleLine(true), style.Margin(style.AutoMargin, 0))
			}).OnClick(func() {
				s.liteRunChip(ch)
			})
		}
	})
}

// liteBarMount mounts the Lite capsule once so the TextInput never loses focus
// or IME composition across reactive updates, while animating open/close and
// the rotating border ring purely on the GPU.
func (s *Shell) liteBarMount(inSig *ui.Signal[string], focusSig *ui.Signal[bool]) {
	c := ui.Current()
	motion := ui.NewAnimated(1, ui.Smooth)
	ui.Watch(func() uint64 {
		_ = s.revSig().Get()
		return s.lite.run + s.lite.barRun
	}, func(barRun, prev uint64) {
		if barRun > 0 && barRun != prev {
			if s.lite.closing || s.lite.barClosing {
				delay := s.lite.exitBarDelay
				dur := 145 * time.Millisecond
				if s.lite.barClosing && !s.lite.closing {
					delay = 35 * time.Millisecond
					dur = 180 * time.Millisecond
				}
				motion.Play([]ui.Keyframe{
					{Value: 1},
					{At: dur, Value: 0, Ease: curveIn},
				}, ui.KeyframeOptions{Delay: delay})
			} else {
				motion.Play([]ui.Keyframe{
					{Value: 0},
					{At: 420 * time.Millisecond, Value: 1, Ease: curveSpring},
				})
			}
		}
	})

	var slowRing *ui.Animated
	if s.panel != nil {
		slowRing = ui.Loop(4*time.Second, ui.Linear)
	}

	bar := ui.Row().Key("lbar").Style(
		style.Height(liteBarH), style.NoShrink(true), style.Radius(liteBarH/2),
		style.Dynamic(func() style.Attr {
			_ = s.themeSig().Get()
			return style.Background(theme.Paper)
		}),
		style.Padding(0, 7, 0, 14), style.Gap(6), style.Align(style.Center),
		style.Shadow(style.BoxShadow{X: 0, Y: 5, Blur: 14, Spread: -4, Color: style.RGBA(0, 0, 0, 0.18)}),
		style.Origin(0.92, 1),
		style.Dynamic(func() style.Attr {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			wait := s.pendingConfirm()
			live := s.chat.running
			if !wait && !live {
				// Crisp 1px resting hairline border — never a thick muddy rainbow ring at idle.
				return style.Of(style.BorderWidth(1), style.BorderColor(theme.Line))
			}
			var stops []ui.GradientStop
			if wait {
				amber, pale := theme.Sun, style.Hex("#FFF3C4")
				stops = []ui.GradientStop{{Color: amber, At: 0}, {Color: pale, At: 0.25}, {Color: amber, At: 0.5}, {Color: pale, At: 0.75}, {Color: amber, At: 1}}
			} else {
				cols := []style.Color{theme.Tomato, theme.Sun, theme.Mint, theme.Blue, theme.Lilac, theme.Tomato}
				for i, col := range cols {
					stops = append(stops, ui.GradientStop{Color: col.Alpha(0.88), At: float32(i) / float32(len(cols)-1)})
				}
			}
			angle := float32(0)
			if slowRing != nil && !wait {
				angle = slowRing.Get() * 1080
			}
			return style.Of(style.BorderWidth(1.5), ui.BorderGradient(ui.ConicGradient{Angle: angle, Oklab: true, Stops: stops}))
		}),
		ui.LivePose(func() style.Transform {
			k := motion.Get()
			dy := float32(42) * (1 - k)
			if s.lite.closing || s.lite.barClosing {
				dy = 44 * (1 - k)
			}
			return style.Transform{Y: dy, Scale: 0.64 + 0.36*k}
		}),
		ui.LiveOpacity(func() float32 {
			k := motion.Get()
			if s.lite.closing || s.lite.barClosing {
				return k
			}
			return min(float32(1), max(float32(0), k*2.2))
		}),
	)

	bar.Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			live := s.chat.running
			active := s.liteActivePhase()
			if live && active != nil {
				seed, icon, _ := litePhaseMeta(active.phase)
				kit.CloverIcon("lmark", seed, icon, 24)
			} else {
				theme.Mark(5, live, c.Now())
			}
		})
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			slashOn := strings.HasPrefix(strings.TrimSpace(inSig.Get()), "/")
			iris := theme.Seed(theme.SeedIris)
			bg, fg := theme.Paper2, theme.Ink2
			if slashOn {
				bg, fg = iris.Container, iris.Primary
			}
			ui.Box().Key("lslash").Style(
				style.Width(24), style.Height(24), style.Radius(12),
				style.Background(bg), style.Hover(style.Background(iris.Container)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("玩法与快捷指令", "Playbooks & Slash Commands")).Tooltip(s.tr("玩法与快捷指令 (/) · ⌘K 探索", "Playbooks (/) · ⌘K Explore")).Children(func() {
				ui.Text("/").Style(style.Font(mono), style.FontSize(12), style.FontWeight(800), style.TextColor(fg), style.Margin(style.AutoMargin))
			}).OnClick(func() {
				if strings.TrimSpace(s.chat.input) == "/" {
					s.setChatInput("")
					s.chat.sugClosed = true
				} else {
					s.setChatInput("/")
					s.chat.sugClosed = false
					s.chat.sel = -1
				}
				s.lite.focus = true
				s.invalidate()
			})
		})
		ui.Box().Key("inwrap").Style(style.Grow(1), style.MinWidth(0)).Children(func() {
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				draft := inSig.Get()
				composing := s.lite.inputCtrl != nil && s.lite.inputCtrl.Composing()
				if focusSig.Get() && !composing {
					_, ghost := s.suggestions()
					ghostOver(draft, ghost, 13.5, 6)
				}
			})
			in := ui.TextInput(inSig).Placeholder(func() string {
				_ = s.revSig().Get()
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
					return s.tr("问点什么，或输入 / 玩法 · ⌘K 探索…", "Ask Agent Lite · / playbooks · ⌘K explore")
				}
			}).OnTextKey(func(k ui.TextKey) bool {
				if k.Key == ui.KeyTab && k.Mods == 0 {
					s.chat.input = k.Text()
					_, ghost := s.suggestions()
					if ghost != "" && !s.chat.running && !s.needsSetup() {
						next := k.Text() + ghost
						s.setChatInput(next)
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
				if s.chat.running {
					return
				}
				s.chat.input = inSig.Peek()
				s.updateAnswer()
				s.enterPressed()
			}).OnChange(func() {
				s.chat.input = inSig.Peek()
				s.updateAnswer()
				s.chat.sel, s.chat.sugClosed = -1, false
				s.onDraftChanged()
			})
			s.lite.inputCtrl = in
			in.Key("input").Ref(&s.lite.input).OnFocus(func(foc bool) {
				s.trackFocusBool(foc)
				focusSig.Set(foc)
				if !foc && s.panel != nil {
					c.After(220*time.Millisecond, func() { s.invalidate() })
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
			_ = s.themeSig().Get()
			iconBtn("expand", s.tr("展开完整对话面板", "Open in Panel mode, with the full chat"), iconExpand, iconStyle{size: 28, fg: theme.Ink2, hover: theme.Paper2, iconPx: 13}).OnClick(s.liteToPanel)
		})
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			draft := inSig.Get()
			if s.chat.running {
				sendButton(s.tr("停止", "Stop"), iconStop, false, 32).OnClick(s.stop)
			} else {
				disabled := strings.TrimSpace(draft) == "" && s.chat.sel < 0
				sendButton(s.tr("发送", "Send"), iconSend, disabled, 32).OnClick(func() {
					if !disabled {
						s.enterPressed()
					}
				})
			}
		})
		ui.Show(func() bool {
			_ = s.revSig().Get()
			return s.chat.running
		}, func() {
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				active := s.liteActivePhase()
				seed := theme.Seed(theme.SeedIris)
				if active != nil {
					seed, _, _ = litePhaseMeta(active.phase)
				}
				ui.Box().Key("lwave").Style(style.Position(style.Absolute), style.Bottom(0), style.Left(26), style.Right(26), style.Height(10)).PassThrough(true).Children(func() {
					kit.WavyProgress("w", seed, 1, s.panel != nil, s.liteNow())
				})
			})
		})
	})
}

func (s *Shell) liteSubmit(force bool) {
	if strings.TrimSpace(s.chat.input) == "" {
		return
	}
	s.submit(force)
}

// liteToPanel switches to the panel, which has the whole conversation.
func (s *Shell) liteToPanel() {
	if s.lite.win != nil {
		s.lite.win.Hide()
	}
	s.lite.closing = false
	s.lite.barHidden = false
	s.lite.barClosing = false
	s.usage.log("lite_expand", nil)
	s.showPanel("lite")
}
