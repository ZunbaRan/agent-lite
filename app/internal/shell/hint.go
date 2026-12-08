package shell

import (
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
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

func estimateHintPillWidth(text string) int {
	w := 76.0 // mark + gaps + pill horizontal padding
	for _, r := range text {
		if r > 0x7f {
			w += 13.5
		} else {
			w += 7.5
		}
	}
	return clamp(int(w+0.5), 220, 620)
}

func (s *Shell) showHint(text string) {
	s.hint.text, s.hint.n = text, s.hint.n+1
	s.hint.until = time.Now().Add(2800 * time.Millisecond)
	s.hint.w = estimateHintPillWidth(text)
	if s.panel == nil {
		return
	}
	if s.hintW == nil {
		s.hintW = mygo.NewWindow(mygo.WindowOptions{
			Title: "Agent Lite Hint", Panel: true, Hidden: true, Frameless: true, Transparent: true,
			DisableShadow: true, DisableResize: true, Width: s.hint.w + 2*hintPad, Height: hintH, Content: ui.View(s.hintView),
		})
		s.hintW.SetIgnoreMouseEvents(true)
	}
	s.placeHint()
	s.hintW.ShowInactive()
	s.invalidate()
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

func (s *Shell) hintView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))
	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			pill := ui.Row().Key("hint").Style(style.AlignSelf(style.Center), style.Margin(hintPad), style.Gap(10), style.Align(style.Center), style.Padding(10, 18, 10, 12), style.Radius(999), style.Background(theme.Paper), style.Shadow(style.BoxShadow{X: 0, Y: 12, Blur: 24, Spread: -12, Color: style.RGBA(0, 0, 0, 0.45)})).Role(ui.RoleStatus)
			s.enter(pill, "h:"+s.hint.text+string(rune('0'+s.hint.n%10)), poseDealIn, style.Transform{}, curve(curveSpring, 600))
			pill.Children(func() {
				theme.Mark(5, false, c.Now())
				ui.Text(s.hint.text).Style(style.FontSize(12.5), style.FontWeight(600), style.NoWrap(true))
			})
			sz := pill.Size()
			ui.Effect(func() {
				if w := int(sz.Get().Width + 0.5); w > 0 && w != s.hint.w {
					s.hint.w = w
					go mygo.RunOnMain(func() {
						if s.hintW != nil {
							s.placeHint()
						}
					})
				}
			})
		})
	})
}
