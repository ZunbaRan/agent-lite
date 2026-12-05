package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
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
	liteW    = 490
	litePad  = 18 // room around the content for its shadows
	liteBarH = 60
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
	input          ui.Handle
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
	if s.settings.get().Mode == ModeLite && !s.needsSetup() {
		s.showLite(source)
		return
	}
	s.showPanel(source)
}

func (s *Shell) toggleMain(source string) {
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
	if s.lite.win != nil {
		s.lite.win.Invalidate()
	}
	go func() {
		time.Sleep(225 * time.Millisecond)
		mygo.RunOnMain(func() {
			if s.lite.barClosing && s.lite.barGen == gen {
				s.lite.barClosing = false
				s.lite.barHidden = true
				s.lite.cardShiftFromY = -shift
				s.lite.cardShiftRun++
				if s.lite.win != nil {
					s.lite.win.Invalidate()
				}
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
		s.lite.win.Invalidate()
	}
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
		// Each opening starts empty, unless a turn is still running.
		if !s.chat.running {
			s.lite.from = s.chat.next
			s.lite.bubbles = nil
			s.resetLiteTurnFade()
		}
		s.chat.input, s.chat.hasAnswer = "", false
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
	s.lite.win.Invalidate()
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
	s.lite.win.Invalidate()
	wait := barDelay + 175*time.Millisecond
	go func() {
		time.Sleep(wait)
		mygo.RunOnMain(func() {
			if s.lite.win != nil && s.lite.closing && s.lite.gen == gen {
				s.lite.closing = false
				s.lite.barHidden = false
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

// LiteView builds the capsule and the cards above it.
func (s *Shell) LiteView(c *ui.Context) {
	s.runQueued()
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	s.drainToasts(c)
	if s.lite.focus {
		s.lite.focus = false
		s.lite.input.Focus(c)
	}
	now := s.liteNow()
	s.litePruneBubbles(now)
	turns := s.liteTurns()
	// Keep only turns that already have non-provisional reply messages/cards in
	// liteCards so intermediate pre-tool narrations or running turns never
	// clobber the previous session's reply card above them.
	var replyTurns []liteTurn
	for _, t := range turns {
		hasVisible := false
		for _, m := range t.msgs {
			if m.role == roleAgent && m.provisional {
				continue
			}
			if m.role == roleStep {
				continue
			}
			hasVisible = true
			break
		}
		if hasVisible {
			replyTurns = append(replyTurns, t)
		}
	}
	list, ghost := s.suggestions()
	trimmedIn := strings.TrimSpace(s.chat.input)
	typing := trimmedIn != ""
	explicitTrigger := strings.HasPrefix(trimmedIn, "/") || strings.Contains(s.chat.input, "@")
	hasActivity := s.chat.running || s.pro.pendingGreeting
	barVisible := !s.lite.barHidden
	// Keep reply cards rock-solid while typing a follow-up so the user can read
	// the answer while composing. Typing filters suggestions when empty, or on
	// explicit `/` commands and `@` mentions.
	showCards := len(replyTurns) > 0
	showSugs := barVisible && !s.lite.barClosing && s.sugsOpen() && len(list) > 0 && ((len(replyTurns) == 0 && (!hasActivity || typing)) || explicitTrigger)
	if s.lite.closing {
		showSugs = s.lite.hadSugs && len(list) > 0
	} else {
		s.lite.hadSugs = showSugs
		if showSugs {
			s.lite.hadSugCount = len(list)
		} else {
			s.lite.hadSugCount = 0
		}
		if showCards {
			s.lite.hadCardCount = min(3, len(replyTurns))
		} else {
			s.lite.hadCardCount = 0
		}
	}
	if !showSugs {
		s.chat.sel = -1
	}
	if showSugs || (ghost != "" && !s.chat.running && !s.needsSetup()) {
		s.sugKeys(c, list, ghost)
	}

	// Esc: dismiss autocomplete while typing; otherwise close Lite smoothly.
	c.OnShortcut(0, ui.KeyEscape, func() {
		if showSugs && typing {
			s.chat.sugClosed, s.chat.sel = true, -1
			return
		}
		s.hideLite()
	})

	outer := ui.Column(c.Key("lite")).Fill().Padding(litePad).Justify(ui.End)
	var col ui.Element
	outer.Children(func() {
		col = ui.Column(c.Key("stack")).Gap(10).TransformOrigin(0.92, 1)
		col.Children(func() {
			if showCards {
				s.liteCards(c, replyTurns, now)
			}
			showChips := barVisible && !showSugs && showCards && !s.chat.running && (len(s.sug.nextItems) > 0 || (s.chat.turnHadChips && len(s.chat.chips) > 0))
			if s.lite.barClosing {
				showChips = s.lite.hadChips && showCards && !s.chat.running
			} else if !s.lite.closing {
				s.lite.hadChips = showChips
			}
			if showChips {
				s.liteChips(c)
			}
			if showSugs {
				s.sugsView(c, "l:open:sugs", list, ghost, true)
			}
			// Match Chat mode: no stacked floating execution phase bubbles in Lite.
			// Show only a single quiet live status pill while actively running.
			if line := s.statusLineText(); line != "" {
				st := ui.Row(c.Key("lstat")).AlignSelf(ui.End).Margin(0, 20, 0, 0).Gap(8).AlignItems(ui.Center).Padding(5, 13, 5, 9).
					Radius(999).Background(ui.RGBA(23, 21, 28, 0.88))
				s.enter(c, st, "l:stat:"+line, poseFadeUp, ui.Pose{}, curve(curveOut, 300))
				st.Children(func() {
					theme.Mark(c, 5, true, c.Now())
					ui.Text(c, line).FontSize(12).FontWeight(650).TextColor(theme.White)
				})
			}
			if barVisible && !s.lite.barClosing && s.chat.hasAnswer {
				a := s.chat.answer
				ui.Row(c.Key("answer")).Gap(8).Padding(8, 8, 8, 16).Radius(18).Background(theme.Paper).AlignItems(ui.Center).
					Shadow(0, 14, 28, -14, ui.RGBA(0, 0, 0, 0.55)).Children(func() {
					ui.Text(c, "= "+a.Text).Font(theme.Display).FontSize(16).FontWeight(800).Selectable().Grow(1)
					fine(c, "↵ copy")
					if btnEl(c, "Ask", btnGhost, true).Tooltip("Send to the agent instead").Clicked() {
						s.liteSubmit(true)
					}
				})
			}
			s.bgStatusStrip(c, true)
			if barVisible {
				s.liteBar(c, ghost)
			}
		})
	})

	// The window grows upward with what it shows (freeze size while closing or bar-tucking).
	if !s.lite.closing && !s.lite.barClosing {
		if b := col.LayoutBounds(); b.H > 0 {
			h := min(liteMaxH, int(b.H+0.5)+2*litePad)
			if h != s.lite.h {
				s.lite.h = h
				if s.lite.win != nil {
					go mygo.RunOnMain(s.placeLite)
				}
			}
		}
	}
}

func (s *Shell) liteRunChip(ch capability.Chip) {
	s.chat.input, s.chat.hasAnswer = "", false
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
func (s *Shell) liteCards(c *ui.Context, turns []liteTurn, now time.Time) {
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

	needTick := false
	start := max(0, len(turns)-3)
	cardsCol := ui.Column(c.Key("lcards")).Gap(8).Padding(6, 2, 2, 2)
	if s.lite.cardShiftRun > 0 && s.lite.cardShiftFromY != 0 {
		dur := 320 * time.Millisecond
		ease := curveOut
		if s.lite.cardShiftFromY > 0 {
			dur = 420 * time.Millisecond
			ease = curveSpring
		}
		gy := cardsCol.Keyframes("lcardGlide", []ui.Keyframe{
			{Value: s.lite.cardShiftFromY},
			{At: dur, Value: 0, Ease: ease},
		}, ui.KeyframeOptions{Run: s.lite.cardShiftRun})
		cardsCol.Translate(0, gy)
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
					needTick = true
					if elapsed < litePrevHoldDur {
						prevOp, prevDy, prevScale = 1, 0, 0.98
					} else {
						p := float32(elapsed-litePrevHoldDur) / float32(litePrevFadeDur)
						if p > 1 {
							p = 1
						}
						ease := p * p * (3 - 2*p)
						prevOp = max(0, 1-ease)
						prevDy = -10 * ease
						prevScale = 0.98 - 0.05*ease
					}
				}
			}

			slot := ui.Box(c.Key("lslot-" + key)).TransformOrigin(0.92, 1)
			if s.lite.run > 0 {
				if s.lite.closing {
					idx := i - start
					k := slot.Keyframes("lcardVis", []ui.Keyframe{
						{Value: 1},
						{At: 135 * time.Millisecond, Value: 0, Ease: curveIn},
					}, ui.KeyframeOptions{Run: s.lite.run, Delay: time.Duration(idx) * 34 * time.Millisecond})
					slot.Translate(0, 36*(1-k)).Scale(0.78+0.22*k, 0.78+0.22*k).Opacity(k)
				} else if !newest {
					slot.Translate(0, prevDy).Scale(prevScale, prevScale).Opacity(prevOp)
				} else {
					k := slot.Keyframes("lcardVis", []ui.Keyframe{
						{Value: 1},
						{At: time.Millisecond, Value: 1},
					}, ui.KeyframeOptions{Run: s.lite.run})
					slot.Opacity(k)
				}
			} else if !newest {
				slot.Translate(0, prevDy).Scale(prevScale, prevScale).Opacity(prevOp)
			}
			slot.Children(func() {
				// A silent note (an app notice alone) is a dark pill.
				if len(t.msgs) == 1 && t.msgs[0].role == roleNotice && t.prompt == "" {
					m := t.msgs[0]
					n := ui.Row(c.Key(key)).AlignSelf(ui.End).Gap(8).AlignItems(ui.Center).Padding(6, 13, 6, 9).Radius(999).Background(ui.RGBA(23, 21, 28, 0.88))
					if !newest {
						s.lite.turnHovered[tkey] = n.Hovered()
					}
					s.enter(c, n, "l:note:"+key, posePop, ui.Pose{}, curve(curveSpring, 500))
					n.Children(func() {
						theme.Mark(c, 5, false, c.Now())
						ui.Text(c, m.text).FontSize(12).TextColor(theme.White)
						if newest {
							if iconBtn(c, "dismiss-note", s.tr("关闭", "Dismiss"), iconClose, iconStyle{size: 20, fg: theme.White.Alpha(0.75), hover: theme.White.Alpha(0.16), turn: 90, iconPx: 10}) {
								s.dismissLiteReplies()
							}
						}
					})
					return
				}
				card := ui.Column(c.Key(key)).Radius(24).Background(theme.Paper).Shadow(0, 30, 60, -24, ui.RGBA(0, 0, 0, 0.6)).TransformOrigin(0.85, 1)
				if !newest {
					// Stay crisp & readable during the 1s hold, then fade smoothly away.
					s.lite.turnHovered[tkey] = card.Hovered()
					card.Padding(12, 16).Gap(6).Children(func() {
						if t.prompt != "" {
							ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
								theme.Mark(c, 5, false, c.Now())
								ui.Text(c, oneLine(t.prompt, 70)).FontSize(11).FontWeight(650).TextColor(theme.Ink3).SingleLine()
							})
						}
						if body := firstLine(t); body != "" {
							ui.Text(c, oneLine(body, 180)).FontSize(13.5).LineHeight(1.45).TextColor(theme.Ink)
						}
					})
					return
				}
				s.enter(c, card, "l:card:"+key, posePop, ui.Pose{}, curve(curveSpring, 650))
				card.Padding(14, 16).Gap(10).Children(func() {
					if t.prompt != "" {
						ui.Row(c).Gap(7).AlignItems(ui.Center).Padding(0, 28, 0, 0).Children(func() {
							theme.Mark(c, 5, false, c.Now())
							ui.Text(c, oneLine(t.prompt, 70)).FontSize(11.5).FontWeight(650).TextColor(theme.Ink2).SingleLine()
						})
					}
					if len(t.msgs) == 0 && s.chat.running {
						fine(c, s.tr("思考中…", "Thinking…"))
					}
					for _, m := range t.msgs {
						if (m.role == roleAgent && m.provisional) || m.role == roleStep {
							continue
						}
						ui.Column(c.Key(m.id)).Children(func() {
							if m.role == roleAgent {
								s.agentText(c, m, 14.5)
							} else {
								s.message(c, m)
							}
							if tr := s.liteTraceAt(t, m); tr != nil {
								s.traceLink(c, tr)
							}
						})
					}
					ui.Box(c.Key("x")).Absolute().Top(8).Right(8).Children(func() {
						xb := ui.Box(c.Key("dismiss")).Size(24, 24).Radius(12).Background(theme.Paper2.Alpha(0.85)).
							Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr("关闭回复", "Dismiss")).Tooltip(s.tr("关闭回复", "Dismiss"))
						if xb.Hovered() {
							xb.Background(theme.Paper3)
						}
						if xb.Children(func() {
							ui.Icon(c, iconClose).FontSize(12).TextColor(theme.Ink2).Margin(ui.Auto)
						}).Clicked() {
							s.dismissLiteReplies()
						}
					})
				})
			})
		}
	})
	if needTick && s.panel != nil {
		c.After(33 * time.Millisecond)
	}
}

// liteBubblesView renders the floating ephemeral execution bubbles (Thinking,
// Search, Tool, Output) stacked smoothly above the Lite capsule. Each step pops
// in with its own V6 Seed Clover icon + live wavy motion, then lingers briefly
// with a check mark and floats away on its own TTL — never clobbering prior
// session reply cards.
func (s *Shell) liteBubblesView(c *ui.Context, now time.Time) {
	needTick := false
	ui.Column(c.Key("lbubbles")).Gap(6).AlignItems(ui.End).Margin(0, 8, 0, 0).Children(func() {
		for _, b := range s.lite.bubbles {
			b := b
			seed, icon, tag := litePhaseMeta(b.phase)
			live := b.doneAt.IsZero()
			op, dy, sc := liteBubbleVisual(b, now)
			if live || (!b.doneAt.IsZero() && !b.hovered) {
				needTick = true
			}
			pill := ui.Row(c.Key(fmt.Sprintf("lb-%d", b.id))).Gap(8).AlignItems(ui.Center).
				Padding(5, 11, 5, 6).Radius(999).Background(theme.Paper).
				Border(1, seed.Container).
				Shadow(0, 12, 24, -12, ui.RGBA(0, 0, 0, 0.36)).
				TransformOrigin(0.92, 1)
			b.hovered = pill.Hovered()
			if b.hovered && !live {
				// Hovering freezes fade-out so the user can inspect the step.
				op, dy, sc = 1, 0, 1
			}
			s.enter(c, pill, fmt.Sprintf("l:bub:%d", b.id), posePop, ui.Pose{}, curve(curveSpring, 460))
			if op < 1 || dy != 0 || sc != 1 {
				pill.Opacity(op).Translate(0, dy).Scale(sc, sc)
			}
			pill.Children(func() {
				// 4-leaf Clover identity icon in the phase's V6 Seed.
				kit.CloverIcon(c, "ico", seed, icon, 22)
				ui.Text(c, tag).FontSize(10).FontWeight(750).TextColor(seed.OnContainer).
					Background(seed.Container).Radius(999).Padding(1, 6).NoWrap()
				ui.Text(c, oneLine(b.label, 38)).FontSize(12).FontWeight(650).TextColor(theme.Ink).SingleLine()
				if live {
					ui.Box(c.Key("wavebox")).Width(40).Children(func() {
						kit.WavyProgress(c, "wave", seed, 1, s.panel != nil, now)
					})
				} else if b.isErr {
					ui.Icon(c, iconClose).FontSize(11).TextColor(theme.TomatoD)
				} else {
					ui.Icon(c, iconCheck).FontSize(11).TextColor(seed.Primary)
				}
			})
		}
	})
	if needTick && s.panel != nil {
		c.After(33 * time.Millisecond)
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
func (s *Shell) liteChips(c *ui.Context) {
	row := ui.Row(c.Key("lchips")).Wrap().Gap(6).Justify(ui.End).TransformOrigin(0.92, 1)
	chipRun := s.lite.run + s.lite.barRun
	if chipRun > 0 {
		if s.lite.closing || s.lite.barClosing {
			delay := time.Duration(s.lite.hadCardCount) * 34 * time.Millisecond
			if s.lite.barClosing && !s.lite.closing {
				delay = 0
			}
			k := row.Keyframes("lchipsVis", []ui.Keyframe{
				{Value: 1},
				{At: 130 * time.Millisecond, Value: 0, Ease: curveIn},
			}, ui.KeyframeOptions{Run: chipRun, Delay: delay})
			row.Translate(0, 26*(1-k)).Scale(0.82+0.18*k, 0.82+0.18*k).Opacity(k)
		} else if s.lite.barRun > 0 {
			k := row.Keyframes("lchipsVis", []ui.Keyframe{
				{Value: 0},
				{At: 360 * time.Millisecond, Value: 1, Ease: curveSpring},
			}, ui.KeyframeOptions{Run: chipRun, Delay: 70 * time.Millisecond})
			op := min(float32(1), max(float32(0), k*2.2))
			row.Translate(0, 22*(1-k)).Scale(0.86+0.14*k, 0.86+0.14*k).Opacity(op)
		} else {
			k := row.Keyframes("lchipsVis", []ui.Keyframe{
				{Value: 1},
				{At: time.Millisecond, Value: 1},
			}, ui.KeyframeOptions{Run: chipRun})
			row.Opacity(k)
		}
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
				b := ui.Row(c.Key(fmt.Sprint("lns-", i, it.Prompt))).Height(30).Padding(0, 11, 0, 9).Gap(5).Radius(999).
					Background(seed.Container).Border(1, seed.Primary.Alpha(0.28)).AlignItems(ui.Center).
					Label(it.Prompt).Cursor(ui.CursorPointer).Role(ui.RoleButton).Shadow(0, 10, 20, -12, ui.RGBA(0, 0, 0, 0.45))
				fg := seed.OnContainer
				if b.Hovered() {
					b.Background(seed.Primary).Border(1, seed.Primary)
					fg = seed.OnPrimary
				}
				if b.Children(func() {
					ui.Icon(c, iconSpark).FontSize(11).TextColor(fg)
					ui.Text(c, oneLine(it.Prompt, 36)).FontSize(11.5).FontWeight(650).TextColor(fg).NoWrap()
				}).Clicked() {
					s.send(it.Prompt, "lite_next")
				}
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
			b := ui.Box(c.Key(fmt.Sprint(i, ch.ID, lbl))).Height(32).Padding(0, 11, 0, 9).Radius(11).Label(lbl).Cursor(ui.CursorPointer).
				Role(ui.RoleButton).Shadow(0, 14, 26, -14, ui.RGBA(0, 0, 0, 0.8))
			bg, fg := tone.Fill, tone.On
			if ch.Kind == capability.Ask {
				bg, fg = theme.Paper, theme.Ink
			}
			b.Background(bg)
			to := lift(b, i)
			if b.Pressed() {
				to = ui.Pose{Scale: 0.9}
			}
			s.enter(c, b, fmt.Sprint("l:chip:", s.chipsRound, i, ch.ID), poseDeal, to,
				stagger(curve(curveSpring, 750), 120*time.Millisecond, 75*time.Millisecond, i))
			if b.Children(func() {
				ui.Text(c, lbl).FontSize(12).FontWeight(650).TextColor(fg).SingleLine().Margin(ui.Auto, 0)
			}).Clicked() {
				s.liteRunChip(ch)
			}
		}
	})
}

// liteBar is the capsule: a ring that shows the state around the input —
// faint and slow when ready, spinning in the app colors while the agent
// works, amber while it waits for you.
func (s *Shell) liteBar(c *ui.Context, ghost string) {
	now := c.Now()
	wait := s.pendingConfirm()
	live := s.chat.running
	var stops []ui.GradientStop
	if wait {
		amber, pale := theme.Sun, ui.Hex("#FFF3C4")
		stops = []ui.GradientStop{{Color: amber, At: 0}, {Color: pale, At: 0.25}, {Color: amber, At: 0.5}, {Color: pale, At: 0.75}, {Color: amber, At: 1}}
	} else {
		a := float32(0.4)
		if live {
			a = 1
		}
		cols := []ui.Color{theme.Tomato, theme.Sun, theme.Mint, theme.Blue, theme.Lilac, theme.Tomato}
		for i, col := range cols {
			stops = append(stops, ui.GradientStop{Color: col.Alpha(a), At: float32(i) / float32(len(cols)-1)})
		}
	}
	bar := ui.Row(c.Key("lbar")).Height(liteBarH).Radius(liteBarH/2).Background(theme.Paper).Padding(0, 8, 0, 16).Gap(8).
		AlignItems(ui.Center).Shadow(0, 26, 50, -18, ui.RGBA(0, 0, 0, 0.85)).TransformOrigin(0.92, 1)
	// Bidirectional Keyframes on single key "liteBar" (0 → 1 enter, 1 → 0 exit)
	// supporting both whole-window hideLite() and bar-only collapseLiteBar() / expandLiteBar().
	barRun := s.lite.run + s.lite.barRun
	if barRun > 0 {
		if s.lite.closing || s.lite.barClosing {
			delay := s.lite.exitBarDelay
			dur := 145 * time.Millisecond
			if s.lite.barClosing && !s.lite.closing {
				delay = 35 * time.Millisecond
				dur = 180 * time.Millisecond
			}
			k := bar.Keyframes("liteBar", []ui.Keyframe{
				{Value: 1},
				{At: dur, Value: 0, Ease: curveIn},
			}, ui.KeyframeOptions{Run: barRun, Delay: delay})
			bar.Translate(0, 44*(1-k)).Scale(0.64+0.36*k, 0.64+0.36*k).Opacity(k)
		} else {
			k := bar.Keyframes("liteBar", []ui.Keyframe{
				{Value: 0},
				{At: 420 * time.Millisecond, Value: 1, Ease: curveSpring},
			}, ui.KeyframeOptions{Run: barRun})
			op := min(float32(1), max(float32(0), k*2.2))
			bar.Translate(0, 42*(1-k)).Scale(0.64+0.36*k, 0.64+0.36*k).Opacity(op)
		}
	}
	period := 4 * time.Second
	if live {
		period = 1300 * time.Millisecond
	}
	angle := float32(0)
	if s.panel != nil && !wait {
		// The ring turns: slowly when ready, fast while the agent works.
		angle = bar.Loop(fmt.Sprint("ring", period), period, ui.Linear) * 360
	}
	bar.Border(3, ui.Color{}).BorderConicGradient(ui.ConicGradient{Angle: angle, Oklab: true, Stops: stops})
	bar.Children(func() {
		active := s.liteActivePhase()
		if live && active != nil {
			seed, icon, _ := litePhaseMeta(active.phase)
			kit.CloverIcon(c, "lmark", seed, icon, 28)
		} else {
			theme.Mark(c, 6, live, now)
		}
		if live && s.panel != nil {
			c.After(33 * time.Millisecond)
		}
		ph := s.tr("问点什么，或直接交代任务…", "Ask Agent Lite")
		if wait {
			ph = s.tr("等待上方确认…", "Waiting for your answer above")
		} else if live {
			ph = s.tr("可以继续补充，或点右侧停止…", "Type next message, or click stop…")
		} else if s.chat.input == "" && ghost != "" && s.chat.focusIn {
			ph = "" // Layer 1 empty-box ghost prompt takes the placeholder slot cleanly
		}
		var in ui.Element
		ui.Box(c.Key("inwrap")).Grow(1).Children(func() {
			if s.chat.focusIn {
				ghostOver(c, s.chat.input, ghost, 15, 2)
			}
			in = ui.TextInput(c.Key("input"), &s.chat.input).Bind(&s.lite.input).Placeholder(ph).PlaceholderColor(theme.Ink3).Label(s.tr("向 Agent Lite 提问", "Ask Agent Lite")).
				FontSize(15).Padding(8, 2).MinHeight(38).Background(ui.Transparent).Border(0, ui.Transparent).Fill()
		})
		s.trackFocus(in)
		if in.Changed() {
			s.updateAnswer()
			s.chat.sel, s.chat.sugClosed = -1, false
			s.onDraftChanged()
		}
		if ghost != "" && s.chat.focusIn {
			tabKey(c)
		}
		if iconBtn(c, "expand", s.tr("展开完整对话面板", "Open in Panel mode, with the full chat"), iconExpand, iconStyle{size: 34, fg: theme.Ink, hover: theme.Paper2, iconPx: 15}) {
			s.liteToPanel()
		}
		if s.chat.running {
			if sendButton(c, s.tr("停止", "Stop"), iconStop, false, 44) {
				s.stop()
			}
		} else if in.Submitted() || sendButton(c, s.tr("发送", "Send"), iconSend, strings.TrimSpace(s.chat.input) == "" && s.chat.sel < 0, 44) {
			s.enterPressed()
		}
		if live {
			seed := theme.Seed(theme.SeedIris)
			if active != nil {
				seed, _, _ = litePhaseMeta(active.phase)
			}
			ui.Box(c.Key("lwave")).Absolute().Bottom(0).Left(26).Right(26).Height(10).PassThrough().Children(func() {
				kit.WavyProgress(c, "w", seed, 1, s.panel != nil, s.liteNow())
			})
		}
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
	s.usage.log("lite_expand", nil)
	s.showPanel("lite")
}
