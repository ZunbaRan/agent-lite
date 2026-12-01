package shell

import "github.com/egoist/mygo"

// Card layouts (PROTOTYPE_V2 §4, V3 §2, V4 §1): pure functions from the
// screen's free area to card frames, so tests can check them.

type rect = mygo.Rectangle

// Layout sizes, as the prototype's.
const (
	cardGap      = 12
	tidyW        = 336 // a Tidy column
	tidyMinH     = 130 // a card squeezed into a full column
	tidySoloMaxH = 520
	stackW       = 300
	stackH       = 380
	pileW        = 320
	pileH        = 300
	pilePeek     = 32 // a card behind the front one shows this much header
	pileInset    = 9
	pillW        = 220 // a stowed card on the shelf
	pillH        = 34
	pillGap      = 8
	shelfLite    = 52 // in Lite mode the dock sits under the shelf
	dockRoom     = 84 // kept free at the bottom for the dock
)

// slot is a card to place: its key and its share of a column.
type slot struct {
	key    string
	weight float64
}

// area is where cards may go: the display's work area without the strip
// at its right where the panel (or the capsule and ball) sits.
type area struct {
	work  rect // the display's work area
	right int  // cards stay left of this x
	// shelfTop is the top of the stowed cards' column at the bottom-left,
	// or 0 without one; cards over it stop above it.
	shelfTop int
	// apps are other apps' windows (PROTOTYPE_V4 §3): a column only uses
	// its longest stretch that none of them covers.
	apps []rect
}

func (a area) top() int    { return a.work.Y + cardGap }
func (a area) bottom() int { return a.work.Y + a.work.Height - dockRoom }

// tidyLayout puts cards in columns left of the panel, nearest first, each
// column split by the cards' weights. Cards that fit nowhere come back in
// over; the caller tucks them onto the shelf ("no room").
func tidyLayout(a area, items []slot) (out map[string]rect, over []string) {
	type col struct {
		x, top, bottom, cap, n int
		wt                     float64
		items                  []slot
	}
	var cols []*col
	for x := a.right - cardGap - tidyW; x >= a.work.X+8 && len(cols) < 3; x -= tidyW + cardGap {
		c := &col{x: x, top: a.top(), bottom: a.bottom()}
		if a.shelfTop > 0 && x < a.work.X+16+pillW {
			c.bottom = min(c.bottom, a.shelfTop-cardGap)
		}
		c.top, c.bottom = freeStretch(c.top, c.bottom, x, tidyW, a.apps)
		if l := c.bottom - c.top; l >= 240 {
			c.cap = (l + cardGap) / (tidyMinH + cardGap)
		}
		cols = append(cols, c)
	}
	for _, it := range items {
		var ok []*col
		for _, c := range cols {
			if len(c.items) < c.cap {
				ok = append(ok, c)
			}
		}
		if len(ok) == 0 {
			over = append(over, it.key)
			continue
		}
		c := ok[0]
		if len(ok) > 1 && ok[1].wt < ok[0].wt {
			c = ok[1]
		}
		c.items = append(c.items, it)
		c.wt += it.weight
	}
	out = map[string]rect{}
	for _, c := range cols {
		n := len(c.items)
		if n == 0 {
			continue
		}
		room := c.bottom - c.top
		free := room - cardGap*(n-1)
		y := c.top
		for _, it := range c.items {
			h := min(room, tidySoloMaxH)
			if n > 1 {
				h = max(tidyMinH, int(float64(free)*it.weight/c.wt))
			}
			out[it.key] = rect{X: c.x, Y: y, Width: tidyW, Height: h}
			y += h + cardGap
		}
	}
	return out, over
}

// stackLayout fans the cards out like a hand of cards, back (first) to
// front (last), ending next to the panel.
func stackLayout(a area, keys []string) map[string]rect {
	out := map[string]rect{}
	n := len(keys)
	x0 := max(a.work.X+8, a.right-cardGap-stackW-(n-1)*26)
	y0 := a.top() + 28
	for i, k := range keys {
		y := min(y0+i*30, a.bottom()-stackH)
		out[k] = rect{X: x0 + i*26, Y: y, Width: stackW, Height: stackH}
	}
	return out
}

// pile is one group's cards, back to front.
type pile struct {
	group string
	keys  []string
}

// pileLayout gives each group a pile on a grid left of the panel, or where
// the user dragged it (at). The front card is whole; up to three behind it
// show their headers, each a little narrower, like a deck. Further cards
// hide behind those. It also returns each pile's top-left, for its label.
func pileLayout(a area, piles []pile, at map[string]mygo.Point) (map[string]rect, map[string]mygo.Point) {
	out := map[string]rect{}
	tops := map[string]mygo.Point{}
	var slots [][2]int
	for x := a.right - cardGap - pileW; x >= a.work.X+8; x -= pileW + 24 {
		for _, y := range []int{a.top() + 30, a.top() + 30 + pileH + 3*pilePeek + 40} {
			if y+pileH+3*pilePeek <= a.bottom() {
				slots = append(slots, [2]int{x, y})
			}
		}
	}
	if len(slots) == 0 {
		slots = [][2]int{{a.work.X + 8, a.top()}}
	}
	for i, p := range piles {
		sl := slots[min(i, len(slots)-1)]
		if pt, ok := at[p.group]; ok {
			sl = [2]int{pt.X, pt.Y}
		}
		tops[p.group] = mygo.Point{X: sl[0], Y: sl[1]}
		n := len(p.keys)
		peeks := min(n-1, 3)
		for j, k := range p.keys {
			off := max(0, j-(n-1-peeks))
			inset := (peeks - off) * pileInset
			out[k] = rect{X: sl[0] + inset, Y: sl[1] + off*pilePeek, Width: pileW - 2*inset, Height: pileH}
		}
	}
	return out, tops
}

// shelfLayout stacks stowed cards as pills up from the bottom-left corner,
// first key lowest, as the prototype's shelf (higher in Lite mode, where
// the dock moves under it). It returns the pills and the shelf's top edge.
func shelfLayout(work rect, keys []string, lite bool) (map[string]rect, int) {
	out := map[string]rect{}
	y := work.Y + work.Height - 38 - pillH
	if lite {
		y -= shelfLite
	}
	for _, k := range keys {
		out[k] = rect{X: work.X + 24, Y: y, Width: pillW, Height: pillH}
		y -= pillH + pillGap
	}
	return out, y + pillH + pillGap
}

// cardWeight is a card's share of a Tidy column.
func cardWeight(id string) float64 {
	switch id {
	case "todo:list", "clip:history", "builtin:settings":
		return 1.4
	case "note:list", "today:brief", "builtin:catalog", "builtin:windows":
		return 1.2
	case "timer:list":
		return 0.8
	}
	return 1
}

// freeStretch is the longest part of [top, bottom] in the column at x,
// w wide, that no rect covers (with a 10 px margin).
func freeStretch(top, bottom, x, w int, over []rect) (int, int) {
	free := [][2]int{{top, bottom}}
	for _, o := range over {
		if o.X-10 >= x+w || o.X+o.Width+10 <= x {
			continue
		}
		ot, ob := o.Y-10, o.Y+o.Height+10
		var next [][2]int
		for _, f := range free {
			if a, b := f[0], min(f[1], ot); b > a {
				next = append(next, [2]int{a, b})
			}
			if a, b := max(f[0], ob), f[1]; b > a {
				next = append(next, [2]int{a, b})
			}
		}
		free = next
	}
	best := [2]int{top, top}
	for _, f := range free {
		if f[1]-f[0] > best[1]-best[0] {
			best = f
		}
	}
	return best[0], best[1]
}
