package shell

import (
	"fmt"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// Pile labels (PROTOTYPE_V3 §2): in By group, a dark pill above each pile
// with the group, the count, Next (bring the card at the back forward) and
// Spread (Tidy just that group). Drag the label by its grip and the whole
// pile moves with it, and keeps that spot.

const pilePad = 6

func (s *Shell) updatePiles() {
	if s.panel == nil {
		return
	}
	if s.pileWs == nil {
		s.pileWs = map[string]*mygo.Window{}
	}
	want := map[string]bool{}
	if s.frags.mode == "group" {
		for g := range s.frags.tops {
			want[g] = true
		}
	}
	for g, w := range s.pileWs {
		if !want[g] {
			w.Destroy()
			delete(s.pileWs, g)
		}
	}
	for g := range want {
		g := g
		w := s.pileWs[g]
		if w == nil {
			w = mygo.NewWindow(mygo.WindowOptions{
				Title: "Agent Lite Pile", Panel: true, Hidden: true, Frameless: true, Transparent: true,
				DisableShadow: true, DisableResize: true, Width: 420, Height: 26 + 2*pilePad, Content: ui.View(func(c *ui.Context) { s.pileView(c, g) }),
			})
			w.OnMove(func() { s.pileMoved(g) })
			s.pileWs[g] = w
		}
		// Whenever a pile's label signature changes (e.g., 1→2 cards adds the
		// "Next" button or a group is renamed), open the window wide enough to
		// measure the true unclipped pill width before shrinking to fit.
		grp := s.groupByID(g)
		cards := s.pileCards(g)
		sig := fmt.Sprintf("%s:%v:%d", grp.Name, len(cards) > 1, len(cards)/10)
		if s.frags.pileKey == nil {
			s.frags.pileKey = map[string]string{}
		}
		if s.frags.pileKey[g] != sig {
			s.frags.pileKey[g] = sig
			if s.frags.pileW == nil {
				s.frags.pileW = map[string]int{}
			}
			s.frags.pileW[g] = 420
		}
		s.placePile(g)
		w.ShowInactive()
		s.toLayer(w)
		w.Invalidate()
	}
}

func (s *Shell) placePile(g string) {
	w, p := s.pileWs[g], s.frags.tops[g]
	if w == nil {
		return
	}
	width := max(120, s.frags.pileW[g]) + 2*pilePad
	r := rect{X: p.X - pilePad, Y: p.Y - 34 - pilePad, Width: width, Height: 26 + 2*pilePad}
	s.frags.pileMoving = true
	if w.Bounds() != r {
		w.SetBounds(r)
	}
	s.frags.pileMoving = false
}

// pileMoved runs when a label moved: when the user dragged it, the pile
// follows and stays there.
func (s *Shell) pileMoved(g string) {
	if s.frags.pileMoving || s.pileWs[g] == nil {
		return
	}
	b := s.pileWs[g].Bounds()
	p := mygo.Point{X: b.X + pilePad, Y: b.Y + pilePad + 34}
	if old, ok := s.frags.tops[g]; ok && old == p {
		return
	}
	s.dropPile(g, p)
}

// dropPile keeps a pile at p.
func (s *Shell) dropPile(g string, p mygo.Point) {
	if s.frags.pileAt == nil {
		s.frags.pileAt = map[string]mygo.Point{}
	}
	s.frags.pileAt[g] = p
	s.arrange()
}

// pileCards are a group's cards in its pile, back to front.
func (s *Shell) pileCards(g string) []*fragment {
	var out []*fragment
	for _, f := range s.frags.open {
		if s.groupOf(f) == g && s.showing(f) && f.loose == nil {
			out = append(out, f)
		}
	}
	slices.SortStableFunc(out, func(x, y *fragment) int { return x.z - y.z })
	return out
}

func (s *Shell) pileView(c *ui.Context, g string) {
	c.SetTheme(theme.Pieces())
	c.Root().Background(ui.Transparent)
	grp := s.groupByID(g)
	cards := s.pileCards(g)
	p := ui.Row(c.Key("pilet")).Margin(pilePad).Height(26).Padding(0, 4, 0, 6).Gap(6).Radius(999).AlignItems(ui.Center).AlignSelf(ui.Start).
		Background(ui.RGBA(23, 21, 28, 0.88)).Border(1, ui.RGBA(255, 255, 255, 0.1)).DragWindow().Cursor(ui.CursorGrab).
		Tooltip("Drag to move the whole pile")
	s.enter(c, p, "pl:"+g, poseDealIn, ui.Pose{}, curve(curveSpring, 550))
	p.Children(func() {
		ui.Column(c.Key("grip")).Gap(2).Margin(0, 2, 0, 0).Opacity(0.55).Children(func() {
			for r := range 3 {
				ui.Row(c.Key(r)).Gap(2).Children(func() {
					ui.Box(c.Key(0)).Size(3, 3).Radius(1.5).Background(theme.White)
					ui.Box(c.Key(1)).Size(3, 3).Radius(1.5).Background(theme.White)
				})
			}
		})
		ui.Box(c).Size(8, 8).Radius(3).Background(grp.Tone.Fill)
		ui.Text(c, grp.Name).FontSize(11.5).FontWeight(700).TextColor(theme.White).NoWrap()
		ui.Text(c, fmt.Sprint(len(cards))).FontSize(10.5).FontWeight(700).TextColor(grp.Tone.On).Background(grp.Tone.Fill).Radius(999).Padding(0, 7).LineHeight(1.6)
		if len(cards) > 1 && pileButton(c, "Next", "Bring the next window in "+grp.Name+" forward") {
			back := cards[0]
			s.frags.z++
			back.z = s.frags.z
			s.arrange()
		}
		if pileButton(c, "Spread", "Tidy just "+grp.Name) {
			s.focusGroup(g)
			s.setArrange("tidy")
		}
		if pileButton(c, "Original", "Restore original sizes for "+grp.Name) {
			s.restoreGroupSizes(g)
		}
	})
	if w := int(p.LayoutBounds().W + 0.5); w > 0 {
		want := w + 2 // tiny 2px safety cushion against subpixel rounding clip
		if want != s.frags.pileW[g] {
			if s.frags.pileW == nil {
				s.frags.pileW = map[string]int{}
			}
			s.frags.pileW[g] = want
			go mygo.RunOnMain(func() { s.placePile(g) })
		}
	}
}

func pileButton(c *ui.Context, label, desc string) bool {
	b := ui.Box(c.Key(label)).Height(19).Padding(0, 9).Radius(999).Background(ui.RGBA(255, 255, 255, 0.12)).Label(desc).Cursor(ui.CursorPointer)
	if b.Hovered() {
		b.Background(ui.RGBA(255, 255, 255, 0.26))
	}
	if b.Pressed() {
		b.AnimatePose(ui.Pose{Scale: 0.9}, snap)
	} else {
		b.AnimatePose(ui.Pose{}, snap)
	}
	return b.Children(func() {
		ui.Text(c, label).FontSize(10.5).FontWeight(700).TextColor(theme.White).Margin(ui.Auto)
	}).Clicked()
}
