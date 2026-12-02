package shell

import (
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// The hint: a paper pill at the bottom of the screen with the mark and one
// line, for 2.8 seconds (the prototype's flashHint): "2 cards made room for
// Safari", "8 windows open: related ones now pile up by group", "Copied".

type hintState struct {
	text  string
	until time.Time
	n     int
	w     int // the pill's measured width
}

const hintH = 40 + 2*hintPad
const hintPad = 18

func (s *Shell) showHint(text string) {
	s.hint.text, s.hint.n = text, s.hint.n+1
	s.hint.until = time.Now().Add(2800 * time.Millisecond)
	if s.panel == nil {
		return
	}
	if s.hintW == nil {
		s.hintW = mygo.NewWindow(mygo.WindowOptions{
			Title: "Agent Lite Hint", Panel: true, Hidden: true, Frameless: true, Transparent: true,
			DisableShadow: true, DisableResize: true, Width: 420, Height: hintH, Content: ui.View(s.hintView),
		})
		s.hintW.SetIgnoreMouseEvents(true)
	}
	s.placeHint()
	s.hintW.ShowInactive()
	s.hintW.Invalidate()
	n := s.hint.n
	go func() {
		time.Sleep(2800 * time.Millisecond)
		mygo.RunOnMain(func() {
			if s.hint.n == n && s.hintW != nil {
				w := s.hintW
				s.hintW = nil
				w.Destroy()
			}
		})
	}()
}

func (s *Shell) placeHint() {
	w := s.frags.work
	if w.Width == 0 {
		w = mygo.Screen.PrimaryDisplay().WorkArea
	}
	width := max(200, s.hint.w+2*hintPad)
	s.hintW.SetBounds(rect{X: w.X + (w.Width-width)/2, Y: w.Y + w.Height - 80 - hintH + hintPad, Width: width, Height: hintH})
}

func (s *Shell) hintView(c *ui.Context) {
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	pill := ui.Row(c.Key("hint")).AlignSelf(ui.Center).Margin(hintPad).Gap(10).AlignItems(ui.Center).Padding(10, 18, 10, 12).Radius(999).
		Background(theme.Paper).Role(ui.RoleStatus).Shadow(0, 12, 24, -12, ui.RGBA(0, 0, 0, 0.45))
	s.enter(c, pill, "h:"+s.hint.text+string(rune('0'+s.hint.n%10)), poseDealIn, ui.Pose{}, curve(curveSpring, 600))
	pill.Children(func() {
		theme.Mark(c, 5, false, c.Now())
		ui.Text(c, s.hint.text).FontSize(12.5).FontWeight(600).NoWrap()
	})
	if w := int(pill.LayoutBounds().W + 0.5); w > 0 && w != s.hint.w {
		s.hint.w = w
		go mygo.RunOnMain(func() {
			if s.hintW != nil {
				s.placeHint()
			}
		})
	}
}
