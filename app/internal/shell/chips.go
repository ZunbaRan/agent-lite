package shell

import (
	"fmt"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/capability"
	"agentlite/internal/theme"
)

// Chips float under the panel, right-aligned, as the prototype's: tone
// cards that open a window, paper ones with a spark that ask the agent.
// They fall in like dealt cards, a beat apart. They live in a window of
// their own so the desktop shows between them.

const (
	chipsW   = 470
	chipsPad = 16 // room for their shadows
	chipsGap = 16 // between the panel and the chips
)

// chipsShown reports whether the chips window has something to show.
func (s *Shell) chipsShown() bool {
	return s.panel != nil && s.panel.IsVisible() && len(s.chat.chips) > 0 && !s.chat.running &&
		!s.needsSetup() && s.chat.status != agent.Offline
}

// updateChips shows, moves or hides the chips window with the panel.
func (s *Shell) updateChips() {
	if s.panel == nil {
		return
	}
	if !s.chipsShown() {
		if s.chipsWin != nil && s.chipsWin.IsVisible() {
			s.chipsWin.Hide()
		}
		return
	}
	if s.chipsWin == nil {
		s.chipsWin = mygo.NewWindow(mygo.WindowOptions{
			Title: "Agent Lite Chips", Panel: true, Hidden: true, Frameless: true, Transparent: true,
			DisableShadow: true, DisableResize: true, Width: chipsW + 2*chipsPad, Height: 120, Content: ui.View(s.chipsView),
		})
		s.chipsWin.OnBlur(s.blurred)
	}
	// Move it only when the panel moved or the chips changed height.
	if pb := s.panel.Bounds(); !s.chipsWin.IsVisible() || pb != s.chipsFor || s.chipsH != s.chipsForH {
		s.chipsFor, s.chipsForH = pb, s.chipsH
		s.placeChips()
	}
	if !s.chipsWin.IsVisible() {
		s.replay("c:")
		s.chipsWin.ShowInactive()
	}
}

func (s *Shell) placeChips() {
	b := s.panel.Bounds()
	h := max(60, s.chipsH)
	w := chipsW + 2*chipsPad
	x := b.X + b.Width - w + chipsPad
	y := b.Y + b.Height + chipsGap - chipsPad
	// Under the panel when there is room, else above it.
	d := mygo.Screen.DisplayMatching(b).WorkArea
	if y+h > d.Y+d.Height {
		y = b.Y - h - chipsGap + chipsPad
	}
	if r := (rect{X: x, Y: y, Width: w, Height: h}); s.chipsWin.Bounds() != r {
		s.chipsWin.SetBounds(r)
	}
}

func (s *Shell) chipsView(c *ui.Context) {
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	row := ui.Row(c.Key("chips")).Wrap().Gap(10).Justify(ui.End).Padding(chipsPad)
	row.Children(func() {
		for i, ch := range s.chat.chips {
			ch := ch
			if s.chipView(c, i, ch, "c:"+fmt.Sprint(s.chipsRound, i, ch.ID, ch.Label)) {
				s.runChip(ch)
			}
		}
	})
	if h := int(row.LayoutBounds().H + 0.5); h > 0 && h != s.chipsH {
		s.chipsH = h
		go mygo.RunOnMain(func() {
			if s.chipsWin != nil && s.panel != nil {
				s.chipsForH = s.chipsH
				s.placeChips()
			}
		})
	}
}

// chipView is one chip; it reports a click.
func (s *Shell) chipView(c *ui.Context, i int, ch capability.Chip, id string) bool {
	tone := toneOf(ch.ID)
	chip := ui.Row(c.Key(id)).Height(40).Padding(0, 15, 0, 11).Gap(8).Radius(14).AlignItems(ui.Center).
		Label(ch.Label).Role(ui.RoleButton).Cursor(ui.CursorPointer).Focusable()
	bg, fg := tone.Fill, tone.On
	if ch.Kind == capability.Ask {
		bg, fg = theme.Paper, theme.Ink
	}
	chip.Background(bg)
	if chip.Hovered() {
		chip.Shadow(0, 20, 30, -14, ui.RGBA(0, 0, 0, 0.9))
	} else {
		chip.Shadow(0, 14, 26, -14, ui.RGBA(0, 0, 0, 0.8))
	}
	to := lift(chip, i)
	if chip.Pressed() {
		to = ui.Pose{Scale: 0.9}
	}
	// deal: they fall in from above, turning, a beat apart.
	s.enter(c, chip, id, poseDeal, to, stagger(curve(curveSpring, 750), 120*time.Millisecond, 75*time.Millisecond, i))
	return chip.Children(func() {
		if ch.Kind == capability.Ask {
			sp := ui.Box(c.Key("spark"))
			r := float32(0)
			if chip.Hovered() {
				r = 90
			}
			sp.TransformOrigin(0.5, 0.5).AnimatePose(ui.Pose{Rotate: r, Scale: 1 + r/600}, curve(curveSpring, 600))
			sp.Children(func() { ui.Icon(c, iconSpark).FontSize(15).TextColor(sparkColor(tone)) })
		} else {
			ui.Icon(c, iconWindow).FontSize(15).TextColor(fg)
		}
		ui.Text(c, ch.Label).FontWeight(650).TextColor(fg).SingleLine()
	}).Clicked()
}
