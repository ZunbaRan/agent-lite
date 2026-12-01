package shell

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/capability"
	"agentlite/internal/theme"
)

// Composer suggestions (PROTOTYPE_V2 §1): with the input focused and empty,
// up to four suggestions float above it, ranked from context, each with
// why it is there; while typing, the ones that match, and a ghost
// completion Tab accepts. Picking one runs it exactly as if typed.

type suggestion struct {
	chip           capability.Chip
	prompt         string // a free prompt, when there is no chip
	fill           bool   // fills the input instead of sending ("Add a todo: ")
	label          string
	why            string
	tone           theme.Tone
	pre, hit, post string
}

// common prompts join the pool while typing, as the prototype's.
var common = []struct {
	text, app string
	fill      bool
}{
	{"What do I have to do today?", "todo", false},
	{"Add a todo: ", "todo", true},
	{"Remind me in 30 minutes to ", "reminder", true},
	{"Delete all finished todos", "todo", false},
	{"Show my notes", "note", false},
}

// suggestions are the list for the current input, and the ghost text that
// completes it.
func (s *Shell) suggestions() ([]suggestion, string) {
	draft := s.chat.input
	q := strings.ToLower(strings.TrimSpace(draft))
	var pool []suggestion
	seen := map[string]bool{}
	addChip := func(ch capability.Chip, why string) {
		if seen[strings.ToLower(ch.Label)] {
			return
		}
		seen[strings.ToLower(ch.Label)] = true
		pool = append(pool, suggestion{chip: ch, label: ch.Label, why: why, tone: toneOf(ch.ID)})
	}
	for _, ch := range s.ranked {
		addChip(ch, ch.Why)
	}
	if q == "" {
		out := pool[:min(4, len(pool))]
		for i := range out {
			out[i].post = out[i].label
		}
		return out, ""
	}
	for _, cp := range s.reg.All() {
		if len(cp.Needs) > 0 {
			continue
		}
		if ch, err := s.reg.Chip(cp.ID, "", nil, "suggest"); err == nil {
			addChip(ch, "common")
		}
	}
	for _, cm := range common {
		if !seen[strings.ToLower(cm.text)] {
			seen[strings.ToLower(cm.text)] = true
			pool = append(pool, suggestion{prompt: strings.TrimSpace(cm.text), fill: cm.fill, label: cm.text, why: "common", tone: theme.ToneFor(cm.app)})
		}
	}
	var starts, inside []suggestion
	for _, x := range pool {
		i := strings.Index(strings.ToLower(x.label), q)
		switch {
		case i == 0:
			starts = append(starts, x)
		case i > 0:
			inside = append(inside, x)
		}
	}
	list := append(starts, inside...)
	list = list[:min(4, len(list))]
	for k := range list {
		x := &list[k]
		i := strings.Index(strings.ToLower(x.label), q)
		n := len(q)
		x.pre, x.hit, x.post = x.label[:i], x.label[i:i+n], x.label[i+n:]
	}
	ghost := ""
	if len(starts) > 0 && len(starts[0].label) > len(draft) && strings.HasPrefix(strings.ToLower(starts[0].label), strings.ToLower(draft)) {
		ghost = starts[0].label[len(draft):]
	}
	return list, ghost
}

// pickSuggestion runs a suggestion as if typed.
func (s *Shell) pickSuggestion(x suggestion) {
	s.chat.sel = -1
	if x.fill {
		s.chat.input = x.label
		s.focusInput, s.lite.focus = true, true
		return
	}
	s.chat.input, s.chat.hasAnswer = "", false
	if x.prompt != "" {
		s.send(x.prompt, "suggestion")
		return
	}
	s.runChip(x.chip)
}

// sugsOpen reports whether the suggestions show: the input has (or just
// had) focus, nothing runs, and Esc didn't close them.
func (s *Shell) sugsOpen() bool {
	focus := s.chat.focusIn || time.Since(s.chat.blurAt) < 200*time.Millisecond
	return focus && !s.chat.sugClosed && !s.chat.running && !s.needsSetup() && s.chat.status != "offline"
}

// sugsView draws the list: a heading, then white rows that turn ink when
// hovered or picked with the arrow keys. dark is the heading's color on
// the desktop (Lite mode).
func (s *Shell) sugsView(c *ui.Context, key string, list []suggestion, ghost string, onDesk bool) {
	head := "Suggested for right now"
	if strings.TrimSpace(s.chat.input) != "" {
		head = "Matches"
		if ghost != "" {
			head += " · Tab completes"
		}
	}
	ui.Column(c.Key(key)).Gap(6).Children(func() {
		hc := theme.Ink3
		if onDesk {
			hc = ui.Hex("#E9E4F2")
		}
		h := ui.Text(c.Key("sugs-h"), strings.ToUpper(head)).FontSize(10.5).FontWeight(700).LetterSpacing(0.63).TextColor(hc).Padding(0, 0, 0, 4)
		s.enter(c, h, key+":h:"+head, poseFadeUp, ui.Pose{}, curve(curveOut, 300))
		for i, x := range list {
			x := x
			row := ui.Row(c.Key("sug"+x.label)).Gap(10).Padding(8, 10, 8, 12).Radius(14).Background(theme.White).
				Border(1, theme.Line).AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(x.label).Role(ui.RoleButton).
				Shadow(0, 12, 26, -14, ui.RGBA(0, 0, 0, 0.5))
			fg, why := theme.Ink, theme.Ink3
			to := ui.Pose{}
			if row.Hovered() || i == s.chat.sel {
				row.Background(theme.Ink).Border(1, theme.Ink)
				to = ui.Pose{X: 5}
				fg, why = theme.White, ui.Hex("#C9C4D2")
			}
			if row.Pressed() {
				to = ui.Pose{Scale: 0.97}
			}
			// sugIn: they rise one after another.
			s.enter(c, row, key+":"+x.label, poseSugIn, to, stagger(curve(curveSpring, 500), 0, 50*time.Millisecond, i))
			if row.Children(func() {
				ui.Row(c).Grow(1).Shrink(1).MinWidth(0).Children(func() {
					if x.pre != "" {
						ui.Text(c, x.pre).TextColor(fg).SingleLine()
					}
					if x.hit != "" {
						ui.Text(c, x.hit).FontWeight(800).TextColor(fg).Underline().DecorationColor(x.tone.Fill).DecorationThickness(2).SingleLine()
					}
					ui.Text(c, x.post).TextColor(fg).SingleLine().Shrink(1)
				})
				if x.why != "" {
					ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
						ui.Box(c).Size(7, 7).Radius(3.5).Background(x.tone.Fill)
						ui.Text(c, x.why).FontSize(11).TextColor(why).SingleLine()
					})
				}
			}).Clicked() {
				s.pickSuggestion(x)
				if !x.fill && s.liteVisible() && x.prompt == "" && x.chip.Kind == capability.Open {
					s.hideLite()
				}
			}
		}
	})
}

// sugKeys handles the keys of an open list: ↑ ↓ move, Tab completes, Esc
// closes the list (the caller closes the window on a second Esc).
func (s *Shell) sugKeys(c *ui.Context, list []suggestion, ghost string) {
	if len(list) == 0 {
		return
	}
	c.OnShortcut(0, ui.KeyDown, func() { s.chat.sel = min(s.chat.sel+1, len(list)-1) })
	c.OnShortcut(0, ui.KeyUp, func() { s.chat.sel = max(s.chat.sel-1, -1) })
	if ghost != "" {
		c.OnShortcut(0, ui.KeyTab, func() {
			s.chat.input += ghost
			s.chat.sel = -1
		})
	}
}

// ghostOver draws the ghost completion behind an input: the typed text in
// clear, the rest in gray, at the input's text position.
func ghostOver(c *ui.Context, draft, ghost string, size float32, left float32) {
	if ghost == "" || draft == "" {
		return
	}
	ui.Row(c.Key("ghost")).Absolute().Top(0).Bottom(0).Left(left).Right(0).AlignItems(ui.Center).PassThrough().ClipX().Children(func() {
		ui.Text(c, draft).FontSize(size).TextColor(ui.Transparent).NoWrap()
		ui.Text(c, ghost).FontSize(size).TextColor(ui.Hex("#A09AAA")).NoWrap()
	})
}

// tabKey is the small "Tab" key next to a ghost completion.
func tabKey(c *ui.Context) {
	k := ui.Text(c.Key("tabk"), "Tab").Font(mono).FontSize(10).FontWeight(700).Background(theme.Paper2).Radius(5).Padding(1, 5).TextColor(theme.Ink2)
	k.AnimatePose(ui.Pose{}, curve(curveSpring, 300))
}
