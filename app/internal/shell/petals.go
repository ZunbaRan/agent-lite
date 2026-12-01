package shell

import (
	"fmt"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// The ball: a click opens the capsule on top and puts the cards out on
// the bottom layer with the dock (the owner's call, 2026-11-10). Hovering
// it fans out petals (PROTOTYPE_V2 §2.1): Chat opens the full panel,
// Windows opens Manage. The prototype's "Contract review" and "Build an
// app" petals are not in the MVP; Clipboard and Today take their places.

const petalsW, petalsH = 240, 4*46 + 12

type petal struct {
	label, sub string
	tone       theme.Tone
	run        func()
}

func (s *Shell) petalList() []petal {
	n := len(s.frags.open)
	sub := ""
	if n > 0 {
		sub = fmt.Sprintf("· %d", n)
	}
	clips := ""
	if k := len(s.data.Clips.Search("", "", 0)); k > 0 {
		clips = fmt.Sprintf("· %d", k)
	}
	return []petal{
		{"Today", "", theme.ToneFor("today"), func() { s.openFragment("today:brief", nil, "petal") }},
		{"Clipboard", clips, theme.ToneFor("clip"), func() { s.openFragment("clip:history", nil, "petal") }},
		{"Windows", sub, theme.Tone{Fill: theme.Sun, On: theme.Ink}, s.openManage},
		{"Chat", "", theme.ToneFor("agent"), func() { s.hideLite(); s.showPanel("ball") }},
	}
}

// ballClicked opens the capsule and brings the cards and the dock out.
func (s *Shell) ballClicked() {
	s.hidePetals()
	if s.liteVisible() && time.Since(s.lastBlur) > 300*time.Millisecond {
		s.hideLite()
		return
	}
	s.showLite("ball")
	if len(s.frags.open) > 0 {
		s.arrange()
	}
}

// ballHover runs when the pointer enters or leaves the ball.
func (s *Shell) ballHover(in bool) {
	s.ballIn = in
	s.updatePetals()
}

func (s *Shell) updatePetals() {
	if s.ball == nil {
		return
	}
	if s.ballIn || s.petalsIn {
		s.showPetals()
		return
	}
	// Leaving the ball for a petal crosses a gap: wait a moment.
	go func() {
		time.Sleep(260 * time.Millisecond)
		mygo.RunOnMain(func() {
			if !s.ballIn && !s.petalsIn {
				s.hidePetals()
			}
		})
	}()
}

func (s *Shell) showPetals() {
	if s.liteVisible() || (s.panel != nil && s.panel.IsVisible()) {
		return // the ball is in use
	}
	if s.petals == nil {
		s.petals = mygo.NewWindow(mygo.WindowOptions{
			Title: "Agent Lite Petals", Panel: true, Hidden: true, Frameless: true, Transparent: true,
			DisableShadow: true, DisableResize: true, Width: petalsW, Height: petalsH, Content: ui.View(s.petalsView),
		})
	}
	if s.petals.IsVisible() {
		return
	}
	b := s.ballDisc()
	s.replay("b:petal")
	// Their right edges line up with the ball's, just above it.
	s.petals.SetBounds(rect{X: b.X + b.Width + 10 - petalsW, Y: b.Y - petalsH + 2, Width: petalsW, Height: petalsH})
	s.petals.ShowInactive()
}

func (s *Shell) hidePetals() {
	s.petalsIn = false
	if s.petals != nil && s.petals.IsVisible() {
		s.petals.Hide()
	}
}

func (s *Shell) petalsView(c *ui.Context) {
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	ps := s.petalList()
	col := ui.Column(c.Key("petals")).Fill().Padding(6, 10, 6, 6).Gap(8).Justify(ui.End).AlignItems(ui.End)
	col.Children(func() {
		for i, p := range ps {
			p := p
			b := ui.Row(c.Key(p.label)).Height(38).Padding(0, 14, 0, 11).Gap(8).Radius(14).Background(p.tone.Fill).
				AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(p.label).TransformOrigin(1, 1).
				Shadow(0, 14, 26, -12, ui.RGBA(0, 0, 0, 0.9))
			to := ui.Pose{}
			if b.Hovered() {
				to = ui.Pose{X: -6, Scale: 1.05}
			}
			if b.Pressed() {
				to = ui.Pose{Scale: 0.92}
			}
			// They fan up out of the ball, the nearest first.
			s.enter(c, b, "b:petal:"+p.label, posePetal, to,
				delayed(curve(curveSpring, 550), time.Duration(len(ps)-1-i)*45*time.Millisecond))
			if b.Children(func() {
				ui.Text(c, p.label).FontWeight(700).TextColor(p.tone.On).SingleLine()
				if p.sub != "" {
					ui.Text(c, p.sub).FontSize(11.5).FontWeight(600).TextColor(p.tone.On).Opacity(0.75).SingleLine()
				}
			}).Clicked() {
				s.hidePetals()
				s.usage.log("petal", map[string]any{"label": p.label})
				p.run()
			}
		}
	})
	if in := col.Hovered(); in != s.petalsIn {
		s.petalsIn = in
		go mygo.RunOnMain(s.updatePetals)
	}
}
