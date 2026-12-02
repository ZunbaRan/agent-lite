package shell

import (
	"testing"

	"github.com/egoist/mygo"
)

func overlap(a, b rect) bool {
	return a.X < b.X+b.Width && b.X < a.X+a.Width && a.Y < b.Y+b.Height && b.Y < a.Y+a.Height
}

func TestTidyLayout(t *testing.T) {
	a := area{work: rect{X: 0, Y: 33, Width: 1512, Height: 900}, right: 1090}
	items := []slot{{"a", 1.4}, {"b", 1.2}, {"c", 1}, {"d", 0.8}}
	out, over := tidyLayout(a, items)
	if len(over) != 0 || len(out) != 4 {
		t.Fatalf("placed %d, over %v", len(out), over)
	}
	var rs []rect
	for k, r := range out {
		if r.X+r.Width > a.right || r.X < a.work.X || r.Y < a.top() || r.Y+r.Height > a.bottom() {
			t.Errorf("%s at %+v leaves the area", k, r)
		}
		rs = append(rs, r)
	}
	for i := range rs {
		for j := i + 1; j < len(rs); j++ {
			if overlap(rs[i], rs[j]) {
				t.Errorf("cards overlap: %+v %+v", rs[i], rs[j])
			}
		}
	}
	// Too many for the columns: the rest come back for the shelf.
	var many []slot
	for i := 0; i < 30; i++ {
		many = append(many, slot{string(rune('A' + i)), 1})
	}
	out, over = tidyLayout(a, many)
	if len(over) == 0 || len(out)+len(over) != 30 {
		t.Errorf("placed %d, over %d", len(out), len(over))
	}
	// The shelf shortens the columns over it.
	a.shelfTop = 700
	out, _ = tidyLayout(a, many[:12])
	for _, r := range out {
		if r.X < a.work.X+16+pillW && r.Y+r.Height > a.shelfTop {
			t.Errorf("card %+v covers the shelf", r)
		}
	}
}

func TestPileLayout(t *testing.T) {
	a := area{work: rect{X: 0, Y: 33, Width: 1512, Height: 900}, right: 1090}
	out, tops := pileLayout(a, []pile{{"personal", []string{"a", "b", "c", "d", "e"}}, {"tools", []string{"x"}}}, nil)
	front, back := out["e"], out["d"]
	if front.Width != pileW || back.Width != front.Width || back.Height != front.Height || back.Y >= front.Y || back.X <= front.X {
		t.Errorf("front %+v, behind %+v", front, back)
	}
	if front.Y-out["a"].Y != 4*pilePeek {
		t.Errorf("four headers should peek in diagonal staircase: %+v / %+v", out["a"], front)
	}
	if overlap(out["x"], front) {
		t.Errorf("piles overlap: %+v %+v", out["x"], front)
	}
	// A pile dragged by its label stays where it was dropped.
	moved, _ := pileLayout(a, []pile{{"tools", []string{"x"}}}, map[string]mygo.Point{"tools": {X: 100, Y: 200}})
	if moved["x"].X != 100 || moved["x"].Y != 200 || tops["tools"] == (mygo.Point{}) {
		t.Errorf("moved pile %+v, tops %+v", moved["x"], tops)
	}
}

func TestShelfLayout(t *testing.T) {
	w := rect{X: 0, Y: 33, Width: 1512, Height: 900}
	out, top := shelfLayout(w, []string{"a", "b", "c"}, false)
	if out["a"].Y <= out["b"].Y || top != out["c"].Y {
		t.Errorf("pills %+v, top %d", out, top)
	}
	// In Lite mode the shelf sits higher, over the dock.
	lite, _ := shelfLayout(w, []string{"a"}, true)
	if lite["a"].Y >= out["a"].Y {
		t.Errorf("lite shelf %+v not above %+v", lite["a"], out["a"])
	}
}

func TestTidyMakesRoomAroundApps(t *testing.T) {
	a := area{work: rect{X: 0, Y: 33, Width: 1512, Height: 900}, right: 1090}
	// An app window over the right column's top half.
	a.apps = []rect{{X: 600, Y: 33, Width: 900, Height: 420}}
	out, over := tidyLayout(a, []slot{{"a", 1}, {"b", 1}, {"c", 1}})
	for k, r := range out {
		for _, ap := range a.apps {
			if overlap(r, ap) {
				t.Errorf("card %s %+v under the app %+v", k, r, ap)
			}
		}
	}
	if len(out)+len(over) != 3 {
		t.Errorf("lost cards: %v %v", out, over)
	}
	// A window over everything: no room, all to the shelf.
	a.apps = []rect{{X: 0, Y: 0, Width: 1512, Height: 960}}
	out, over = tidyLayout(a, []slot{{"a", 1}})
	if len(out) != 0 || len(over) != 1 {
		t.Errorf("full-screen app: placed %v, over %v", out, over)
	}
}
