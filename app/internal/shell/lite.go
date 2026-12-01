package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/capability"
	"agentlite/internal/theme"
)

// Lite mode (PROTOTYPE_V3_DESIGN §3): one capsule input next to the ball;
// replies pop up above it as cards. The newest is whole, up to two older
// ones shrink to a line. It shares the chat with the panel: ⤢ opens the
// panel with the full history.

const (
	liteW    = 430
	litePad  = 18 // room around the content for its shadows
	liteBarH = 60
	liteMaxH = 720
)

type liteState struct {
	win   *mygo.Window
	input ui.Handle
	from  int // messages after this id show; each opening starts empty
	h     int // the window's height
	focus bool
	sel   int // the suggestion picked with the arrow keys, -1 for none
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
	if s.liteVisible() && time.Since(s.lastBlur) > 300*time.Millisecond {
		s.hideLite()
		return
	}
	if !s.liteVisible() {
		s.showLite(source)
	}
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
	if !s.lite.win.IsVisible() {
		if s.panel.IsVisible() {
			s.panel.Hide()
		}
		// Each opening starts empty, unless a turn is still running.
		if !s.chat.running {
			s.lite.from = s.chat.next
		}
		s.chat.input, s.chat.hasAnswer = "", false
		s.lite.sel = -1
		s.replay("l:open:")
		s.data.Reminders.MarkSeen()
		s.rankChips()
		s.usage.log("lite_open", map[string]any{"source": source})
		if s.lite.h == 0 {
			s.lite.h = liteBarH + 2*litePad
		}
		s.placeLite()
	}
	s.lite.focus = true
	s.lite.win.Show()
	s.refreshBadge()
	// The dock moves to the left, clear of the capsule, and the shelf over it.
	if len(s.frags.open) > 0 {
		s.arrange()
	}
	if !s.settings.get().LiteHinted {
		s.settings.update(func(x *Settings) { x.LiteHinted = true })
		s.showHint("Lite mode: type, or pick a suggestion. Esc closes it")
	}
}

// placeLite puts the capsule left of the ball, bottoms aligned, the
// window growing upward.
func (s *Shell) placeLite() {
	if s.lite.win == nil {
		return
	}
	var right, bottom int
	if s.ball != nil && s.ball.IsVisible() {
		// Left of the ball, 14 apart, bottoms aligned (the prototype's
		// right: 104px with the ball at right: 30px).
		b := s.ballDisc()
		right, bottom = b.X-14+litePad, b.Y+b.Height+litePad
	} else {
		w := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint()).WorkArea
		right, bottom = w.X+w.Width-24+litePad, w.Y+w.Height-24+litePad
	}
	width := liteW + 2*litePad
	s.lite.win.SetBounds(rect{X: right - width, Y: bottom - s.lite.h, Width: width, Height: s.lite.h})
}

func (s *Shell) hideLite() {
	if !s.liteVisible() {
		return
	}
	if s.pendingConfirm() {
		return // a question waits for an answer
	}
	s.lite.win.Hide()
	if len(s.frags.open) > 0 {
		s.arrange()
	}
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
	prompt string
	msgs   []*message
}

func (s *Shell) liteTurns() []liteTurn {
	var turns []liteTurn
	for _, m := range s.chat.msgs {
		if m.id <= s.lite.from {
			continue
		}
		if m.role == roleUser || len(turns) == 0 {
			turns = append(turns, liteTurn{})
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
	turns := s.liteTurns()
	list, ghost := s.suggestions()
	typing := strings.TrimSpace(s.chat.input) != ""
	// Suggestions while empty, or while typing (they replace the cards).
	showSugs := s.sugsOpen() && len(list) > 0 && (len(turns) == 0 || typing)
	showCards := len(turns) > 0 && !(s.chat.focusIn && typing)
	if !showSugs {
		s.chat.sel = -1
	} else {
		s.sugKeys(c, list, ghost)
	}

	// Esc: suggestions first, then the capsule.
	c.OnShortcut(0, ui.KeyEscape, func() {
		if showSugs {
			s.chat.sugClosed, s.chat.sel = true, -1
			return
		}
		s.hideLite()
	})

	outer := ui.Column(c.Key("lite")).Fill().Padding(litePad).Justify(ui.End)
	var col ui.Element
	outer.Children(func() {
		col = ui.Column(c.Key("stack")).Gap(10).Children(func() {
			if showCards {
				s.liteCards(c, turns)
			}
			if !showSugs && showCards && !s.chat.running && s.chat.turnHadChips && len(s.chat.chips) > 0 {
				s.liteChips(c)
			}
			if showSugs {
				s.sugsView(c, "l:sugs", list, ghost, true)
			}
			if line := s.statusLineText(); line != "" {
				st := ui.Row(c.Key("lstat")).AlignSelf(ui.End).Margin(0, 20, 0, 0).Gap(8).AlignItems(ui.Center).Padding(5, 13, 5, 9).
					Radius(999).Background(ui.RGBA(23, 21, 28, 0.88))
				s.enter(c, st, "l:stat:"+line, poseFadeUp, ui.Pose{}, curve(curveOut, 300))
				st.Children(func() {
					theme.Mark(c, 5, true, c.Now())
					ui.Text(c, line).FontSize(12).FontWeight(650).TextColor(theme.White)
				})
				c.After(33 * time.Millisecond)
			}
			if s.chat.hasAnswer {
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
			s.liteBar(c, ghost)
		})
	})

	// The window grows upward with what it shows.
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

func (s *Shell) liteRunChip(ch capability.Chip) {
	s.chat.input, s.chat.hasAnswer = "", false
	s.runChip(ch)
	if ch.Kind == capability.Open {
		s.hideLite()
	}
}

// liteCards shows the newest turn whole and up to two older ones as a
// line, as the prototype's .lcard.
func (s *Shell) liteCards(c *ui.Context, turns []liteTurn) {
	start := max(0, len(turns)-3)
	ui.Column(c.Key("lcards")).Gap(8).Padding(6, 2, 2, 2).Children(func() {
		for i := start; i < len(turns); i++ {
			t := turns[i]
			newest := i == len(turns)-1
			key := fmt.Sprint("turn", s.lite.from, i)
			// A silent note (an app notice alone) is a dark pill.
			if len(t.msgs) == 1 && t.msgs[0].role == roleNotice && t.prompt == "" {
				m := t.msgs[0]
				n := ui.Row(c.Key(key)).AlignSelf(ui.End).Gap(8).AlignItems(ui.Center).Padding(6, 13, 6, 9).Radius(999).Background(ui.RGBA(23, 21, 28, 0.88))
				s.enter(c, n, "l:note:"+key, posePop, ui.Pose{}, curve(curveSpring, 500))
				n.Children(func() {
					theme.Mark(c, 5, false, c.Now())
					ui.Text(c, m.text).FontSize(12).TextColor(theme.White)
				})
				continue
			}
			card := ui.Column(c.Key(key)).Radius(24).Background(theme.Paper).Shadow(0, 30, 60, -24, ui.RGBA(0, 0, 0, 0.6)).TransformOrigin(0.85, 1)
			if !newest {
				// An older turn shrinks to a line; hovering brings it up.
				card.Padding(9, 16)
				pose := ui.Pose{Scale: 0.95, Fade: 0.4}
				if card.Hovered() {
					pose = ui.Pose{}
				}
				card.AnimatePose(pose, curve(curveSpring, 450))
				card.Children(func() {
					ui.Text(c, oneLine(firstLine(t), 90)).FontSize(12.5).TextColor(theme.Ink).SingleLine()
				})
				continue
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
					fine(c, "Thinking…")
				}
				for _, m := range t.msgs {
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
					if iconBtn(c, "dismiss", "Dismiss", iconClose, iconStyle{size: 26, fg: theme.Ink3, hover: theme.Paper2, turn: 90, iconPx: 12}) {
						s.lite.from = s.chat.next
					}
				})
			})
		}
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
func (s *Shell) liteChips(c *ui.Context) {
	ui.Row(c.Key("lchips")).Wrap().Gap(6).Justify(ui.End).Children(func() {
		for i, ch := range s.chat.chips {
			ch := ch
			tone := toneOf(ch.ID)
			b := ui.Box(c.Key(fmt.Sprint(i, ch.ID, ch.Label))).Height(32).Padding(0, 11, 0, 9).Radius(11).Label(ch.Label).Cursor(ui.CursorPointer).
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
				ui.Text(c, ch.Label).FontSize(12).FontWeight(650).TextColor(fg).SingleLine().Margin(ui.Auto, 0)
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
		AlignItems(ui.Center).Shadow(0, 26, 50, -18, ui.RGBA(0, 0, 0, 0.85)).TransformOrigin(1, 1)
	// liteIn: the capsule springs out of the ball.
	s.enter(c, bar, "l:open:bar", poseLiteIn, ui.Pose{}, curve(curveSpring, 700))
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
		theme.Mark(c, 6, live, now)
		if live {
			c.After(33 * time.Millisecond)
		}
		ph := "Ask Agent Lite"
		if wait {
			ph = "Waiting for your answer above"
		}
		var in ui.Element
		ui.Box(c.Key("inwrap")).Grow(1).Children(func() {
			if s.chat.focusIn {
				ghostOver(c, s.chat.input, ghost, 15, 2)
			}
			in = ui.TextInput(c.Key("input"), &s.chat.input).Bind(&s.lite.input).Placeholder(ph).PlaceholderColor(theme.Ink3).Label("Ask Agent Lite").
				FontSize(15).Padding(8, 2).MinHeight(38).Background(ui.Transparent).Border(0, ui.Transparent).Fill()
		})
		s.trackFocus(in)
		if in.Changed() {
			s.updateAnswer()
			s.chat.sel, s.chat.sugClosed = -1, false
		}
		if ghost != "" && s.chat.focusIn {
			tabKey(c)
		}
		if iconBtn(c, "expand", "Open in Panel mode, with the full chat", iconExpand, iconStyle{size: 34, fg: theme.Ink, hover: theme.Paper2, iconPx: 15}) {
			s.liteToPanel()
		}
		if s.chat.running {
			if sendButton(c, "Stop", iconStop, false, 44) {
				s.stop()
			}
			return
		}
		if in.Submitted() || sendButton(c, "Send", iconSend, strings.TrimSpace(s.chat.input) == "" && s.chat.sel < 0, 44) {
			s.enterPressed()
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
