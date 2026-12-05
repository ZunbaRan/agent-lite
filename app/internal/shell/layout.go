package shell

import "github.com/egoist/mygo"

// Card layouts (PROTOTYPE_V2 §4, V3 §2, V4 §1): pure functions from the
// screen's free area to card frames, so tests can check them.

type rect = mygo.Rectangle

// Layout sizes, as the prototype's.
const (
	cardGap      = 12
	tidyW        = 360 // a Tidy column (mobile-adapted default width)
	tidyMinH     = 130 // a card squeezed into a full column
	tidySoloMaxH = 600 // fallback cap when work.Height == 0
	stackW       = 310
	stackH       = 360
	pileW        = 310 // matches stackW/stackH so Stack ↔ By group switches need zero surface reallocations
	pileH        = 360
	pilePeek     = 34 // a card behind the front one peeks up this much
	pileStepX    = 28 // a card behind the front one steps right this much (diagonal staircase)
	pillW        = 220 // a stowed card on the shelf
	pillH        = 34
	pillGap      = 8
	shelfLite    = 52 // in Lite mode the dock sits under the shelf
	dockRoom     = 84 // kept free at the bottom for the ball/shelf
	handleRoom   = 48 // kept free at the top for the unified card handle (never overlaps cards)
)

// slot is a card to place: its key, its share of a column, and optional
// natural/preferred height so solo cards fit their content up to 2/3 screen height.
type slot struct {
	key    string
	weight float64
	prefW  int
	prefH  int
	maxH   int // optional hard ceiling (e.g. compact micro-cards like builtin:setting)
}

// sizedCard is a card with its exact own/original width and height for
// non-overlapping flow placement (e.g. one-click group original-size restore).
type sizedCard struct {
	key string
	w   int
	h   int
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

func (a area) top() int    { return a.work.Y + handleRoom }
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
	soloCap := maxAutoCardHeight(a.work)
	cursorRight := a.right - cardGap
	for _, c := range cols {
		n := len(c.items)
		if n == 0 {
			continue
		}
		colW := tidyW
		for _, it := range c.items {
			if it.prefW > colW {
				colW = min(it.prefW, 560)
			}
		}
		availW := cursorRight - (a.work.X + 8)
		if availW < tidyW {
			colW = max(260, availW)
		} else if colW > availW {
			colW = availW
		}
		colX := cursorRight - colW
		colTop, colBottom := c.top, c.bottom
		if colW != tidyW || colX != c.x {
			colTop, colBottom = a.top(), a.bottom()
			if a.shelfTop > 0 && colX < a.work.X+16+pillW {
				colBottom = min(colBottom, a.shelfTop-cardGap)
			}
			colTop, colBottom = freeStretch(colTop, colBottom, colX, colW, a.apps)
			if colBottom-colTop < 240 {
				// Fall back to standard narrow column if widening collides with another app.
				colW = tidyW
				colX = c.x
				colTop, colBottom = c.top, c.bottom
			}
		}
		room := colBottom - colTop
		free := room - cardGap*(n-1)
		y := colTop
		for _, it := range c.items {
			h := min(room, soloCap)
			if n == 1 && it.prefH > 0 {
				h = min(room, max(tidyMinH, it.prefH))
			} else if n > 1 {
				h = max(tidyMinH, int(float64(free)*it.weight/c.wt))
			}
			if it.maxH > 0 && h > it.maxH {
				h = max(tidyMinH, it.maxH)
			}
			out[it.key] = rect{X: colX, Y: y, Width: colW, Height: h}
			y += h + cardGap
		}
		cursorRight = colX - cardGap
	}
	return out, over
}

// flowOriginalLayout arranges cards right-to-left beside the panel at each
// card's exact own/original (w, h) dimensions without overlapping, wrapping
// into additional columns leftward as vertical space fills up.
func flowOriginalLayout(a area, items []sizedCard) map[string]rect {
	out := map[string]rect{}
	if len(items) == 0 {
		return out
	}
	top := a.top()
	bottom := a.bottom()
	if bottom <= top+160 {
		bottom = top + 600
	}
	availH := bottom - top
	rightEdge := a.right - cardGap
	colW := 0
	y := top
	cascaded := 0
	type pending struct {
		key  string
		y, h int
		w    int
	}
	var curCol []pending
	flushCol := func() {
		if len(curCol) == 0 {
			return
		}
		colLeft := max(a.work.X+8, rightEdge-colW)
		for _, p := range curCol {
			// Right-align cards inside the column so narrow cards sit cleanly beside Chat.
			x := max(a.work.X+8, rightEdge-p.w)
			if x+p.w > a.right-cardGap {
				x = max(a.work.X+8, a.right-cardGap-p.w)
			}
			out[p.key] = rect{X: x, Y: p.y, Width: p.w, Height: p.h}
		}
		rightEdge = colLeft - cardGap
		curCol = nil
		colW = 0
		y = top
	}
	for _, it := range items {
		w := max(260, it.w)
		h := max(200, it.h)
		if a.work.Width > 0 {
			w = min(w, max(260, a.work.Width-24))
		}
		if availH > 0 && h > availH {
			h = availH
		}
		if len(curCol) > 0 && y+h > bottom {
			flushCol()
		}
		// If columns ran past the left edge of the work area, cascade cleanly from top-left.
		if rightEdge-w < a.work.X+8 && len(curCol) == 0 {
			cx := clamp(a.work.X+16+cascaded*28, a.work.X+8, max(a.work.X+8, a.right-cardGap-w))
			cy := clamp(top+16+cascaded*28, top, max(top, bottom-h))
			out[it.key] = rect{X: cx, Y: cy, Width: w, Height: h}
			cascaded++
			continue
		}
		curCol = append(curCol, pending{key: it.key, y: y, w: w, h: h})
		colW = max(colW, w)
		y += h + cardGap
	}
	flushCol()
	return out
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

// pileLayout gives each group a uniform-size diagonal staircase pile left of
// the panel, or where the user dragged it (at). Every card keeps the same
// pileW×pileH size; cards behind step up (+pilePeek) and right (+pileStepX) so
// both their colored headers and right edges peek out cleanly.
func pileLayout(a area, piles []pile, at map[string]mygo.Point) (map[string]rect, map[string]mygo.Point) {
	out := map[string]rect{}
	tops := map[string]mygo.Point{}
	const maxSlotPeeks = 3
	slotW := pileW + maxSlotPeeks*pileStepX
	var slots [][2]int
	for x := a.right - cardGap - slotW; x >= a.work.X+8; x -= slotW + 24 {
		for _, y := range []int{a.top(), a.top() + pileH + maxSlotPeeks*pilePeek + 56} {
			if y+pileH+maxSlotPeeks*pilePeek <= a.bottom() {
				slots = append(slots, [2]int{x, y})
			}
		}
	}
	if len(slots) == 0 {
		slots = [][2]int{{max(a.work.X+8, a.right-cardGap-slotW), a.top()}}
	}
	for i, p := range piles {
		n := len(p.keys)
		peeks := min(n-1, 4)
		sl := slots[min(i, len(slots)-1)]
		if pt, ok := at[p.group]; ok {
			sl = [2]int{pt.X, pt.Y}
		} else if peeks < maxSlotPeeks {
			// Keep smaller piles snug against the right side of their slot.
			sl[0] += (maxSlotPeeks - peeks) * pileStepX
		}
		tops[p.group] = mygo.Point{X: sl[0], Y: sl[1]}
		for j, k := range p.keys {
			off := max(0, j-(n-1-peeks))
			stepRight := (peeks - off) * pileStepX
			out[k] = rect{X: sl[0] + stepRight, Y: sl[1] + off*pilePeek, Width: pileW, Height: pileH}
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
