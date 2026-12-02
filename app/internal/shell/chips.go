package shell

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/capability"
	"agentlite/internal/theme"
)

// Chips render directly under the panel inside the Panel's single transparent
// window so the desktop shows between them while eliminating a second Metal
// swapchain & Skia UI context. chipsView is retained for headless unit tests.

const (
	chipsW   = 470
	chipsPad = 16 // room for their shadows in standalone tests
	chipsGap = 16
)

// chipsShown reports whether chips should show under the panel.
func (s *Shell) chipsShown() bool {
	return s.panel != nil && s.panel.IsVisible() && !s.panelClosing && len(s.chat.chips) > 0 && !s.chat.running &&
		!s.needsSetup() && s.chat.status != agent.Offline
}

func (s *Shell) hideChipsAnimated() {
	// Chips animate out together with s.panel's unified panelMotion Keyframes.
	if s.panel != nil {
		s.panel.Invalidate()
	}
}

// updateChips refreshes the inline chips inside the panel window.
func (s *Shell) updateChips() {
	if s.panel == nil {
		return
	}
	if s.chipsShown() {
		s.replay("c:")
	}
	s.panel.Invalidate()
}

// chipsInline renders the floating chips directly inside PanelView.
func (s *Shell) chipsInline(c *ui.Context) {
	ui.Row(c.Key("chips")).Wrap().Gap(8).Justify(ui.End).Children(func() {
		for i, ch := range s.chat.chips {
			ch := ch
			if s.chipView(c, i, ch, "c:"+fmt.Sprint(s.chipsRound, i, ch.ID, ch.Label)) && !s.panelClosing {
				s.runChip(ch)
			}
		}
	})
}

func (s *Shell) chipsView(c *ui.Context) {
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	ui.Row(c.Key("chips")).Wrap().Gap(10).Justify(ui.End).Padding(chipsPad).Children(func() {
		for i, ch := range s.chat.chips {
			ch := ch
			if s.chipView(c, i, ch, "c:"+fmt.Sprint(s.chipsRound, i, ch.ID, ch.Label)) {
				s.runChip(ch)
			}
		}
	})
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
