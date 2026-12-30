package shell

import (
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// ==================== BOT MASCOTS: THE DRAWINGS ====================
//
// Every character is drawn in a 100×100 box, lit from the top left. Each part
// that moves reads the pose, and the zero pose is the character at rest.

// mascotDetailMin is the smallest avatar, in DIPs, that gets the fine lines,
// pupils and highlights. Below it only the silhouette and the eyes are drawn.
const mascotDetailMin = 24

// mascotInk is the set of colors of one drawing. All are opaque.
type mascotInk struct {
	body, hi, lo style.Color // the coat, in the light and in the shade
	tint         style.Color // pale parts: muzzles, inner ears
	deep         style.Color // dark parts: visors, backs of ears
	ink          style.Color // the darkest: pupils, noses
	eye          style.Color // small eyes right on the coat
	lumen        style.Color // what shines
	shine        style.Color // the light around it: brighter than the tile on every skin
	blush        style.Color
}

func mascotInkOf(pal theme.SeedPalette) mascotInk {
	sum := func(c style.Color) int { return int(c.R) + int(c.G) + int(c.B) }
	// The palette's dark color is OnContainer on light skins, OnPrimary on dark ones.
	dark := pal.OnContainer
	if sum(pal.OnPrimary) < sum(dark) {
		dark = pal.OnPrimary
	}
	ink := dark.Mix(style.Hex("#0B0D14"), 0.45)
	body := pal.Primary
	shine := theme.PureWhite
	if theme.IsDark() {
		shine = body.Mix(theme.PureWhite, 0.36)
	}
	return mascotInk{
		shine: shine,
		body:  body, hi: body.Mix(theme.PureWhite, 0.36), lo: body.Mix(ink, 0.32),
		tint: body.Mix(theme.PureWhite, 0.76), deep: body.Mix(ink, 0.62), ink: ink,
		eye: pal.OnPrimary, lumen: body.Mix(theme.PureWhite, 0.9),
		blush: style.Hex("#FF7D8E"),
	}
}

// mascotPen maps the 100×100 box onto the avatar.
type mascotPen struct {
	p    *ui.Painter
	x, y float32
	k    float32
	c    mascotInk
	fine bool // large enough for details
}

// mascotPath is a path in the units of the pen.
type mascotPath struct {
	ui.Path
	pen mascotPen
}

func (q *mascotPath) move(x, y float32) { q.MoveTo(q.pen.x+x*q.pen.k, q.pen.y+y*q.pen.k) }
func (q *mascotPath) line(x, y float32) { q.LineTo(q.pen.x+x*q.pen.k, q.pen.y+y*q.pen.k) }
func (q *mascotPath) quad(cx, cy, x, y float32) {
	q.QuadTo(q.pen.x+cx*q.pen.k, q.pen.y+cy*q.pen.k, q.pen.x+x*q.pen.k, q.pen.y+y*q.pen.k)
}
func (q *mascotPath) cube(ax, ay, bx, by, x, y float32) {
	q.CubeTo(q.pen.x+ax*q.pen.k, q.pen.y+ay*q.pen.k, q.pen.x+bx*q.pen.k, q.pen.y+by*q.pen.k, q.pen.x+x*q.pen.k, q.pen.y+y*q.pen.k)
}

func (q *mascotPath) poly(pts ...[2]float32) {
	for i, pt := range pts {
		if i == 0 {
			q.move(pt[0], pt[1])
		} else {
			q.line(pt[0], pt[1])
		}
	}
}

func (q *mascotPath) oval(cx, cy, rx, ry float32) {
	const c = 0.5523
	q.move(cx-rx, cy)
	q.cube(cx-rx, cy-c*ry, cx-c*rx, cy-ry, cx, cy-ry)
	q.cube(cx+c*rx, cy-ry, cx+rx, cy-c*ry, cx+rx, cy)
	q.cube(cx+rx, cy+c*ry, cx+c*rx, cy+ry, cx, cy+ry)
	q.cube(cx-c*rx, cy+ry, cx-rx, cy+c*ry, cx-rx, cy)
}

func (m mascotPen) path(build func(q *mascotPath)) *ui.Path {
	q := mascotPath{pen: m}
	build(&q)
	q.Close()
	return &q.Path
}

func (m mascotPen) shape(col style.Color, build func(q *mascotPath)) {
	m.p.FillPath(m.path(build), col)
}

// solid fills a shape as a rounded volume: light at the top left, shade at the
// bottom right.
func (m mascotPen) solid(hi, mid, lo style.Color, build func(q *mascotPath)) {
	m.p.FillPathRadialGradient(m.path(build), ui.RadialGradient{
		Center: ui.Point{X: 0.34, Y: 0.16},
		Stops:  []ui.GradientStop{{Color: hi, At: 0}, {Color: mid, At: 0.45}, {Color: lo, At: 1}},
	})
}

func (m mascotPen) coat(build func(q *mascotPath)) { m.solid(m.c.hi, m.c.body, m.c.lo, build) }

// fade fills a shape from one color to another along angle (180 is downwards).
func (m mascotPen) fade(from, to style.Color, angle float32, build func(q *mascotPath)) {
	m.p.FillPathGradient(m.path(build), ui.LinearGradient{From: from, To: to, Angle: angle})
}

func (m mascotPen) stroke(width float32, col style.Color, build func(q *mascotPath)) {
	q := mascotPath{pen: m}
	q.Cap(ui.RoundCap)
	q.Join(ui.RoundJoin)
	build(&q)
	m.p.StrokePath(&q.Path, width*m.k, col)
}

func (m mascotPen) rect(x, y, w, h float32) ui.Rect {
	return ui.Rect{X: m.x + x*m.k, Y: m.y + y*m.k, W: w * m.k, H: h * m.k}
}

func (m mascotPen) dot(x, y, r float32, col style.Color) { m.box(x-r, y-r, 2*r, 2*r, r, col) }

func (m mascotPen) box(x, y, w, h, r float32, col style.Color) {
	m.p.Fill(m.rect(x, y, w, h), col, r*m.k)
}

func (m mascotPen) boxFade(x, y, w, h, r float32, from, to style.Color) {
	m.p.FillGradient(m.rect(x, y, w, h), ui.LinearGradient{From: from, To: to, Angle: 180}, r*m.k)
}

// orb is a small lit ball.
func (m mascotPen) orb(x, y, r float32, from, to style.Color) {
	m.p.FillRadialGradient(m.rect(x-r, y-r, 2*r, 2*r), ui.RadialGradient{
		Center: ui.Point{X: 0.35, Y: 0.28},
		Stops:  []ui.GradientStop{{Color: from, At: 0}, {Color: to, At: 0.85}},
	}, r*m.k)
}

// halo is light that fades out r from its middle.
func (m mascotPen) halo(x, y, r float32, col style.Color, strength float32) {
	if strength <= 0.01 {
		return
	}
	m.p.FillRadialGradient(m.rect(x-r, y-r, 2*r, 2*r), ui.RadialGradient{
		Radius: r * m.k,
		Stops: []ui.GradientStop{
			{Color: col.Alpha(strength), At: 0}, {Color: col.Alpha(strength * 0.4), At: 0.45}, {Color: col.Alpha(0), At: 1},
		},
	}, r*m.k)
}

func (m mascotPen) turned(degrees, cx, cy float32, draw func()) {
	if degrees == 0 {
		draw()
		return
	}
	m.p.Transform(ui.Rotation(degrees).Around(m.x+cx*m.k, m.y+cy*m.k), draw)
}

// mirrored runs draw for the left and the right half: fx flips x, side is -1
// and 1.
func mirrored(draw func(fx func(x float32) float32, side float32)) {
	draw(func(x float32) float32 { return x }, -1)
	draw(func(x float32) float32 { return 100 - x }, 1)
}

// sheen is the soft reflection of a window on something glossy.
func (m mascotPen) sheen(cx, cy, rx, ry float32) {
	if m.fine {
		m.fade(theme.PureWhite.Alpha(0.42), theme.PureWhite.Alpha(0), 180, func(q *mascotPath) { q.oval(cx, cy, rx, ry) })
	}
}

// ---------- faces ----------

// smile draws the eyes as two arcs, and reports whether it did.
func (m mascotPen) smile(x, y, gap float32, pose mascotPose, col style.Color) bool {
	if pose.squint < 0.5 {
		return false
	}
	rise := 9 * (pose.squint*2 - 1)
	for _, dx := range []float32{-gap / 2, gap / 2} {
		m.stroke(4.6, col, func(q *mascotPath) {
			q.move(x+dx-6, y+rise/3)
			q.quad(x+dx, y+rise/3-1.6*rise, x+dx+6, y+rise/3)
		})
	}
	return true
}

func eyeOpen(pose mascotPose, h float32) float32 {
	return max(2.6, h*(1-max(pose.lid, min(1, 1.7*pose.squint))))
}

// eyes draws two eyes on the coat around cx, cy, gap apart: with pupils that
// follow the look when there is room, as slits when there is not.
func (m mascotPen) eyes(cx, cy, gap float32, pose mascotPose) {
	if !m.fine {
		m.slits(cx, cy, gap, pose, m.c.eye)
		return
	}
	x, y := cx+3*pose.lookX, cy+2.4*pose.lookY
	if m.smile(x, y, gap, pose, m.c.ink) {
		return
	}
	const w, h = 14, 19
	open := eyeOpen(pose, h)
	for _, dx := range []float32{-gap / 2, gap / 2} {
		if open < 4 {
			m.box(x+dx-w/2, y-1.3, w, 2.6, 1.3, m.c.ink) // the lid's edge
			continue
		}
		m.box(x+dx-w/2, y-open/2, w, open, min(w, open)/2, theme.PureWhite)
		ph := min(13, open-3)
		if ph < 2 {
			continue
		}
		px, py := x+dx+2.3*pose.lookX, y+1.8*pose.lookY*(open/h)
		m.box(px-4.6, py-ph/2, 9.2, ph, min(9.2, ph)/2, m.c.ink)
		if open > 0.55*h {
			m.dot(px-1.6, py-3, 2.1, theme.PureWhite)
			m.dot(px+1.9, py+2.8, 1.1, theme.PureWhite.Alpha(0.75))
		}
	}
}

// lamps draws two shining eyes behind glass.
func (m mascotPen) lamps(cx, cy, gap float32, pose mascotPose) {
	if !m.fine {
		m.slits(cx, cy, gap, pose, m.c.lumen)
		return
	}
	x, y := cx+5*pose.lookX, cy+3.4*pose.lookY
	for _, dx := range []float32{-gap / 2, gap / 2} {
		m.halo(x+dx, y, 14, m.c.hi, (0.4+0.35*pose.glow)*(1-0.7*pose.lid))
	}
	if m.smile(x, y, gap, pose, m.c.lumen) {
		return
	}
	const w, h = 9, 17
	open := eyeOpen(pose, h)
	for _, dx := range []float32{-gap / 2, gap / 2} {
		m.boxFade(x+dx-w/2, y-open/2, w, open, min(w, open)/2, m.c.lumen, m.c.hi)
		if open > 0.55*h {
			m.dot(x+dx-1.5, y-open/2+4.4, 1.9, theme.PureWhite)
		}
	}
}

func (m mascotPen) slits(cx, cy, gap float32, pose mascotPose, col style.Color) {
	x, y := cx+5*pose.lookX, cy+4*pose.lookY
	if m.smile(x, y, gap, pose, col) {
		return
	}
	const w, h = 9, 18
	open := eyeOpen(pose, h)
	for _, dx := range []float32{-gap / 2, gap / 2} {
		m.box(x+dx-w/2, y-open/2, w, open, min(w, open)/2, col)
	}
}

// cheeks blush as the character smiles.
func (m mascotPen) cheeks(cx, cy, gap float32, pose mascotPose) {
	if !m.fine {
		return
	}
	for _, dx := range []float32{-gap / 2, gap / 2} {
		m.halo(cx+dx, cy, 8, m.c.blush, 0.22+0.5*pose.squint)
	}
}

// mouth is a small smile that opens as the eyes do theirs.
func (m mascotPen) mouth(cx, cy, w float32, pose mascotPose, col style.Color) {
	if !m.fine {
		return
	}
	if pose.squint > 0.5 {
		m.shape(col, func(q *mascotPath) {
			q.move(cx-w, cy-1)
			q.quad(cx, cy+1, cx+w, cy-1)
			q.quad(cx, cy+4+7*pose.squint, cx-w, cy-1)
		})
		return
	}
	m.stroke(2, col, func(q *mascotPath) {
		q.move(cx-w, cy)
		q.quad(cx, cy+3.6, cx+w, cy)
	})
}

// ---------- characters ----------

func paintMascot(p *ui.Painter, r ui.Rect, kind string, pal theme.SeedPalette, pose mascotPose) {
	size := min(r.W, r.H)
	if size <= 0 {
		return
	}
	k := size / 100
	m := mascotPen{
		p: p, x: r.X + (r.W-size)/2, y: r.Y + (r.H-size)/2, k: k,
		c: mascotInkOf(pal), fine: size >= mascotDetailMin,
	}
	if m.fine {
		m.halo(50, 50, 50, m.c.shine, 0.75*pose.glow)
		// The shadow stays on the ground, and shrinks as the character leaves it.
		away := 1 - 0.35*pose.hop + 0.06*pose.bob
		p.Transform(ui.Scaling(1, 0.16).Around(m.x+50*k, m.y+93*k), func() {
			m.halo(50, 93, 34*away, m.c.ink, 0.4*away)
		})
	}
	feet := m.y + 90*k
	m.y += (4*pose.bob - 8*pose.hop) * k

	draw := func() { m.character(kind, pose) }
	move := ui.Identity
	if pose.squash != 0 {
		move = ui.Scaling(1+0.09*pose.squash, 1-0.09*pose.squash).Around(m.x+50*k, feet)
	}
	if pose.lean != 0 {
		move = move.Then(ui.Rotation(pose.lean).Around(m.x+50*k, m.y+50*k))
	}
	if move != ui.Identity {
		p.Transform(move, draw)
		return
	}
	draw()
}

func (m mascotPen) character(kind string, pose mascotPose) {
	switch kind {
	case "owl":
		m.owl(pose)
	case "hound":
		m.hound(pose)
	case "otter":
		m.otter(pose)
	case "fox":
		m.fox(pose)
	case "angler":
		m.angler(pose)
	case "cubit":
		m.cubit(pose)
	case "crane":
		m.crane(pose)
	case "orbit":
		m.orbit(pose)
	case "prism":
		m.prism(pose)
	case "sprout":
		m.sprout(pose)
	case "pulse":
		m.pulse(pose)
	default: // nova
		m.nova(pose)
	}
}

// nova is a rounded five-point star behind a visor, with starlets around it.
func (m mascotPen) nova(pose mascotPose) {
	c := m.c
	starlet := func(at float64, r float32) {
		a := 2 * math.Pi * (at + float64(pose.phase))
		x, y := 50+44*float32(math.Cos(a)), 50+42*float32(math.Sin(a))
		m.halo(x, y, 3*r, c.shine, 0.35+0.4*pose.glow)
		m.orb(x, y, r, c.lumen, c.body)
	}
	starlet(-0.13, 4.6+0.8*pose.dangle)
	starlet(0.59, 3.2+0.6*pose.sway)
	m.coat(func(q *mascotPath) {
		point := func(i int) (x, y float32) {
			rad := 47.0
			if i%2 == 1 {
				rad = 32
			} else {
				rad += 2.6 * float64(pose.glow*pose.wave(1, float64(i)/10)) // the tips breathe in turn
			}
			a := float64(i%10)*math.Pi/5 - math.Pi/2
			return 50 + float32(rad*math.Cos(a)), 54 + float32(rad*math.Sin(a))
		}
		mid := func(i int) (x, y float32) {
			ax, ay := point(i)
			bx, by := point(i + 1)
			return (ax + bx) / 2, (ay + by) / 2
		}
		q.move(mid(9))
		for i := range 10 {
			cx, cy := point(i)
			x, y := mid(i)
			q.quad(cx, cy, x, y)
		}
	})
	if m.fine {
		// The core shines on the forehead.
		m.halo(50, 27, 15, c.lumen, 0.6+0.4*pose.glow)
		s := 5.2 + 1.4*pose.glow
		m.shape(theme.PureWhite, func(q *mascotPath) {
			q.move(50, 27-s)
			q.quad(50, 27, 50+s, 27)
			q.quad(50, 27, 50, 27+s)
			q.quad(50, 27, 50-s, 27)
			q.quad(50, 27, 50, 27-s)
		})
		m.box(25, 36.5, 50, 37, 18.5, c.hi.Alpha(0.75))
	}
	m.boxFade(27, 38, 46, 34, 17, c.ink, c.deep)
	m.sheen(43, 43, 13, 3.6)
	m.lamps(50, 55.5, 22, pose)
}

// owl has tufts that perk and lenses that shine.
func (m mascotPen) owl(pose mascotPose) {
	c := m.c
	mirrored(func(fx func(float32) float32, side float32) {
		perk := 6*pose.twitch + 2*side*pose.dangle
		m.solid(c.body, c.lo, c.deep, func(q *mascotPath) {
			q.move(fx(17), 42)
			q.quad(fx(15), 22, fx(17-perk/2), 9-perk/2)
			q.quad(fx(30), 21, fx(46), 25)
		})
		if m.fine {
			m.fade(c.tint, c.body, 180, func(q *mascotPath) {
				q.move(fx(23), 34)
				q.quad(fx(20), 24, fx(21-perk/2), 17-perk/2)
				q.quad(fx(29), 24, fx(38), 27)
			})
		}
	})
	m.coat(func(q *mascotPath) {
		q.move(50, 23)
		q.cube(74, 23, 86, 38, 86, 57)
		q.cube(86, 80, 68, 90, 50, 90)
		q.cube(32, 90, 14, 80, 14, 57)
		q.cube(14, 38, 26, 23, 50, 23)
	})
	if m.fine {
		// Wings folded over the sides.
		mirrored(func(fx func(float32) float32, side float32) {
			m.turned(side*(3*pose.glow+5*pose.sway*side), fx(18), 54, func() {
				m.fade(c.lo, c.deep, 180, func(q *mascotPath) {
					q.move(fx(15), 54)
					q.cube(fx(27), 64, fx(28), 78, fx(22), 84)
					q.cube(fx(13), 78, fx(11), 66, fx(15), 54)
				})
			})
		})
		// The crest and the chest feathers.
		for i, y := range []float32{27, 32} {
			w := 7 - 2.5*float32(i)
			m.stroke(2.2, c.tint.Alpha(0.85), func(q *mascotPath) {
				q.move(50-w, y-2-2*pose.twitch)
				q.quad(50, y+4, 50+w, y-2-2*pose.twitch)
			})
		}
		for _, f := range [][2]float32{{41, 77}, {50, 79}, {59, 77}, {45.5, 83}, {54.5, 83}} {
			m.stroke(1.8, c.tint.Alpha(0.7), func(q *mascotPath) {
				q.move(f[0]-3, f[1]-1.5)
				q.quad(f[0], f[1]+2.5, f[0]+3, f[1]-1.5)
			})
		}
	}
	mirrored(func(fx func(float32) float32, _ float32) {
		x := fx(34.5)
		if m.fine {
			m.halo(x, 50, 24, c.lumen, 0.18+0.42*pose.glow)
			m.orb(x, 50, 17.5, c.lumen, c.tint)
		}
		m.orb(x, 50, 15, c.deep, c.ink)
	})
	m.fade(c.lumen, c.tint, 180, func(q *mascotPath) {
		q.move(44.5, 60)
		q.quad(50, 57, 55.5, 60)
		q.quad(54, 67, 50, 71)
		q.quad(46, 67, 44.5, 60)
	})
	m.lamps(50, 50, 31, pose)
}

// hound has ears that swing behind the head's own movement.
func (m mascotPen) hound(pose mascotPose) {
	c := m.c
	m.coat(func(q *mascotPath) {
		q.move(30, 24)
		q.quad(50, 12, 70, 24)
		q.cube(82, 46, 77, 89, 50, 89)
		q.cube(23, 89, 18, 46, 30, 24)
	})
	if m.fine {
		// A blaze between the eyes.
		m.fade(c.tint.Alpha(0.9), c.tint.Alpha(0.15), 180, func(q *mascotPath) {
			q.move(46, 18)
			q.quad(50, 16, 54, 18)
			q.quad(53, 40, 56, 58)
			q.line(44, 58)
			q.quad(47, 40, 46, 18)
		})
	}
	mirrored(func(fx func(float32) float32, side float32) {
		swing := pose.sway
		if side > 0 {
			swing = 0.6*pose.sway + 0.4*pose.dangle // not in step
		}
		m.turned(9*swing-side*9*pose.twitch-side*10*pose.hop, fx(31), 25, func() {
			m.solid(c.lo, c.deep, c.ink, func(q *mascotPath) {
				q.move(fx(35), 21)
				q.cube(fx(12), 13, fx(3), 50, fx(9), 66)
				q.cube(fx(13), 78, fx(27), 74, fx(29), 60)
				q.cube(fx(30), 46, fx(38), 36, fx(35), 21)
			})
		})
	})
	m.boxFade(35, 58, 30, 24, 12, theme.PureWhite, c.tint)
	m.mouth(50, 73, 6, pose, c.ink)
	if m.fine && pose.squint > 0.5 {
		m.box(46.8, 76, 6.4, 8, 3.2, c.blush)
	}
	m.boxFade(43, 58.5, 14, 9.5, 4.7, c.deep, c.ink)
	if m.fine {
		m.box(45.5, 60, 6, 2.6, 1.3, theme.PureWhite.Alpha(0.75))
	}
	m.eyes(50, 45, 25, pose)
}

// otter has whiskers, and a pearl of water that floats beside it.
func (m mascotPen) otter(pose mascotPose) {
	c := m.c
	mirrored(func(fx func(float32) float32, side float32) {
		x, y := fx(22), 27-2.5*pose.twitch-side*1.2*pose.sway
		m.orb(x, y, 11, c.body, c.deep)
		if m.fine {
			m.orb(x, y+0.8, 6, c.tint, c.body)
		}
	})
	m.coat(func(q *mascotPath) {
		q.move(50, 17)
		q.cube(80, 17, 92, 42, 88, 61)
		q.cube(84, 83, 66, 89, 50, 89)
		q.cube(34, 89, 16, 83, 12, 61)
		q.cube(8, 42, 20, 17, 50, 17)
	})
	m.sheen(42, 25, 17, 5)
	m.cheeks(50, 62, 58, pose)
	if m.fine {
		mirrored(func(fx func(float32) float32, side float32) {
			for i, dy := range []float32{-3, 2.5, 8} {
				lift := 3*pose.sway*side - 3*pose.twitch
				m.stroke(1.5, c.ink.Alpha(0.6), func(q *mascotPath) {
					q.move(fx(32), 68+dy*0.5)
					q.quad(fx(20), 66+dy, fx(8+float32(i%2)*2), 65+1.5*dy+lift)
				})
			}
		})
	}
	m.shape(c.tint, func(q *mascotPath) { q.oval(50, 74, 15, 10) })
	m.orb(41.5, 69, 10.5, theme.PureWhite, c.tint)
	m.orb(58.5, 69, 10.5, theme.PureWhite, c.tint)
	m.mouth(50, 75, 5, pose, c.ink)
	m.boxFade(43.5, 58, 13, 9, 4.5, c.deep, c.ink)
	if m.fine {
		m.box(46, 59.4, 5, 2.4, 1.2, theme.PureWhite.Alpha(0.75))
	}
	m.eyes(50, 44, 32, pose)

	if m.fine {
		x, y := 88+2*pose.sway, 19+3.5*pose.dangle
		m.halo(x, y, 13, c.shine, 0.3+0.5*pose.glow)
		m.orb(x, y, 6.6, theme.PureWhite, c.body)
		a := 2*math.Pi*float64(pose.phase) - 2.2
		m.dot(x+3.2*float32(math.Cos(a)), y+3.2*float32(math.Sin(a)), 1.5, theme.PureWhite)
	}
}

// fox has large two-tone ears whose tips twitch, and a wisp by its cheek.
func (m mascotPen) fox(pose mascotPose) {
	c := m.c
	mirrored(func(fx func(float32) float32, side float32) {
		tilt := side * 3 * pose.sway
		if side > 0 {
			tilt += 9 * pose.twitch
		} else {
			tilt -= 4 * pose.twitch
		}
		m.turned(tilt, fx(26), 36, func() {
			m.solid(c.hi, c.body, c.lo, func(q *mascotPath) {
				q.move(fx(11), 46)
				q.quad(fx(8), 20, fx(13), 9)
				q.quad(fx(15), 6, fx(19), 9)
				q.quad(fx(32), 18, fx(42), 32)
			})
			// The tip, then the inside.
			m.shape(c.ink.Mix(c.deep, 0.4), func(q *mascotPath) {
				q.move(fx(11), 18)
				q.quad(fx(11.5), 11, fx(13), 9)
				q.quad(fx(15), 6, fx(19), 9)
				q.quad(fx(23), 12, fx(26), 14.5)
				q.quad(fx(18), 14, fx(11), 18)
			})
			if m.fine {
				m.fade(c.deep, c.lo, 180, func(q *mascotPath) {
					q.move(fx(17), 40)
					q.quad(fx(14), 26, fx(17), 17)
					q.quad(fx(27), 24, fx(33), 33)
				})
			}
		})
	})
	m.coat(func(q *mascotPath) {
		q.move(50, 25)
		q.cube(72, 25, 90, 34, 90, 49)
		q.cube(90, 62, 68, 80, 56, 88)
		q.quad(50, 92, 44, 88)
		q.cube(32, 80, 10, 62, 10, 49)
		q.cube(10, 34, 28, 25, 50, 25)
	})
	mirrored(func(fx func(float32) float32, _ float32) {
		m.fade(theme.PureWhite, c.tint, 180, func(q *mascotPath) {
			q.move(fx(11), 54)
			q.cube(fx(26), 53, fx(43), 62, fx(50), 74)
			q.line(fx(50), 90)
			q.quad(fx(46), 89, fx(44), 88)
			q.cube(fx(34), 81, fx(14), 67, fx(11), 54)
		})
	})
	m.cheeks(50, 65, 46, pose)
	m.boxFade(44, 79, 12, 9, 4.5, c.deep, c.ink)
	if m.fine {
		m.box(46.3, 80.3, 4.6, 2.2, 1.1, theme.PureWhite.Alpha(0.75))
	}
	m.eyes(50, 48, 30, pose)

	if m.fine {
		x, y := 88+1.5*pose.sway, 80+3*pose.dangle
		m.halo(x, y, 13, c.shine, 0.35+0.5*pose.glow)
		m.fade(c.lumen, c.body, 180, func(q *mascotPath) {
			lick := 3 * pose.wave(2, 0) * pose.glow
			q.move(x+lick, y-9)
			q.cube(x+6, y-2, x+6, y+5, x, y+5.5)
			q.cube(x-6, y+5, x-5, y-2, x+lick, y-9)
		})
	}
}

// angler carries its own lamp.
func (m mascotPen) angler(pose mascotPose) {
	c := m.c
	// The tail beats, and the fin on the back follows it.
	m.turned(9*pose.sway, 72, 58, func() {
		m.solid(c.body, c.lo, c.deep, func(q *mascotPath) {
			q.move(68, 58)
			q.quad(82, 48, 92, 34)
			q.quad(97, 36, 95, 44)
			q.quad(89, 58, 95, 72)
			q.quad(97, 80, 92, 82)
			q.quad(82, 69, 68, 58)
		})
		if m.fine {
			for _, y := range []float32{44, 58, 72} {
				m.stroke(1.5, c.tint.Alpha(0.45), func(q *mascotPath) {
					q.move(78, 58+(y-58)*0.35)
					q.line(90, y)
				})
			}
		}
	})
	m.turned(5*pose.sway, 54, 38, func() {
		m.fade(c.lo, c.deep, 180, func(q *mascotPath) {
			q.move(43, 38)
			q.quad(54, 20, 70, 26)
			q.quad(64, 32, 68, 46)
		})
	})
	m.coat(func(q *mascotPath) {
		q.move(8, 60)
		q.cube(9, 27, 60, 26, 78, 55)
		q.quad(80, 59, 78, 63)
		q.cube(60, 97, 9, 94, 8, 60)
	})
	m.sheen(36, 39, 17, 5)
	m.fade(c.tint, c.tint.Alpha(0.35), 0, func(q *mascotPath) {
		q.move(13, 72)
		q.cube(26, 80, 46, 80, 60, 72)
		q.cube(48, 91, 24, 91, 13, 72)
	})
	if m.fine {
		m.stroke(2.4, c.ink, func(q *mascotPath) {
			q.move(17, 71)
			q.quad(33, 80+4*pose.squint, 50, 71)
		})
		for _, x := range []float32{26, 40} {
			m.shape(theme.PureWhite, func(q *mascotPath) { q.poly([2]float32{x - 2.6, 75}, [2]float32{x + 2.6, 75}, [2]float32{x, 70}) })
		}
		m.turned(14*pose.dangle, 60, 64, func() {
			m.fade(c.lo, c.deep, 90, func(q *mascotPath) {
				q.move(57, 62)
				q.quad(70, 60, 73, 69)
				q.quad(64, 74, 57, 66)
			})
		})
		// Bubbles rise while it works.
		for i := range 2 {
			at := float32(math.Mod(float64(pose.phase)+0.5*float64(i), 1))
			fade := pose.glow * float32(math.Sin(math.Pi*float64(at)))
			m.stroke(1.3, c.lumen.Alpha(0.9*fade), func(q *mascotPath) {
				q.oval(6+5*float32(i)+2*pose.wave(1, 0.3), 56-34*at, 2.4, 2.4)
			})
		}
	}
	m.eyes(35, 55, 25, pose)

	x, y := 20+5*pose.dangle, 15+3*pose.sway
	m.stroke(4, c.deep, func(q *mascotPath) {
		q.move(45, 37)
		q.quad(43+2*pose.sway, 6, x, y)
	})
	m.halo(x, y, 19+4*pose.wave(2, 0)*pose.glow, c.shine, 0.6+0.4*pose.glow)
	m.orb(x, y, 7.4, theme.PureWhite, c.hi)
}

// cubit is a small robot with a beacon, a scanning visor and floating pods.
func (m mascotPen) cubit(pose mascotPose) {
	c := m.c
	pulse := pose.glow * (0.5 + 0.5*pose.wave(2, 0))
	m.stroke(4, c.deep, func(q *mascotPath) {
		q.move(50, 22)
		q.quad(50, 14, 50+2.5*pose.sway, 10)
	})
	m.halo(50+2.5*pose.sway, 8, 13+4*pulse, c.shine, 0.35+0.6*pulse)
	m.orb(50+2.5*pose.sway, 8, 5.4, c.lumen, c.body)
	mirrored(func(fx func(float32) float32, side float32) {
		y := 42 + 3*pose.dangle*side
		m.boxFade(min(fx(3), fx(13)), y, 10, 23, 5, c.body, c.deep)
		if m.fine {
			m.box(min(fx(6.4), fx(9.6)), y+5, 3.2, 8, 1.6, c.lumen.Alpha(0.35+0.6*pulse))
		}
		m.boxFade(min(fx(28), fx(43)), 80, 15, 11, 4.5, c.lo, c.ink)
	})
	m.coat(func(q *mascotPath) {
		q.move(16, 38)
		q.cube(16, 23, 21, 18, 36, 18)
		q.line(64, 18)
		q.cube(79, 18, 84, 23, 84, 38)
		q.line(84, 65)
		q.cube(84, 80, 79, 85, 64, 85)
		q.line(36, 85)
		q.cube(21, 85, 16, 80, 16, 65)
	})
	if m.fine {
		m.box(29, 22, 42, 3.4, 1.7, theme.PureWhite.Alpha(0.4))
		m.box(21.5, 30.5, 57, 39, 14, c.hi.Alpha(0.75))
	}
	m.boxFade(23, 32, 54, 36, 13, c.ink, c.deep)
	if m.fine {
		// A line of light runs over the glass and back.
		x := 49 + 23*pose.wave(1, 0)
		m.p.FillGradient(m.rect(x-7, 35, 14, 30), ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{
			{Color: c.hi.Alpha(0), At: 0}, {Color: c.hi.Alpha(0.5 * pose.glow), At: 0.5}, {Color: c.hi.Alpha(0), At: 1},
		}}, 0)
		m.fade(theme.PureWhite.Alpha(0.2), theme.PureWhite.Alpha(0.02), 180, func(q *mascotPath) {
			q.poly([2]float32{33, 33}, [2]float32{46, 33}, [2]float32{36, 67}, [2]float32{27, 65}, [2]float32{25, 58})
		})
		for i := range 4 {
			on := max(0, pose.wave(1, 0.25-float64(i)/4)) // one after another
			m.dot(39.5+7*float32(i), 76.5, 2.1, c.lumen.Alpha(0.3+0.7*on))
		}
	}
	m.lamps(50, 50, 25, pose)
}

// crane is folded paper: flat planes in light and in shade, and two wings.
func (m mascotPen) crane(pose mascotPose) {
	c := m.c
	flap := 13*pose.dangle - 5*pose.hop
	// The tail, then the wings behind the body.
	m.fade(c.lo, c.deep, 90, func(q *mascotPath) {
		q.poly([2]float32{56, 38}, [2]float32{74 + 2*pose.sway, 10}, [2]float32{70, 46})
	})
	mirrored(func(fx func(float32) float32, side float32) {
		tip := [2]float32{fx(1), 30 + flap}
		elbow := [2]float32{fx(20), 35 + 0.45*flap}
		light, shade := c.tint, c.hi
		if side > 0 {
			light, shade = c.hi, c.body
		}
		m.fade(light, shade, 180, func(q *mascotPath) { q.poly(tip, elbow, [2]float32{fx(44), 36}, [2]float32{fx(36), 56}) })
		m.fade(c.body, c.lo, 180, func(q *mascotPath) {
			q.poly(tip, [2]float32{fx(40), 50}, [2]float32{fx(24), 70 + 0.2*flap})
		})
		if m.fine {
			m.stroke(1.1, theme.PureWhite.Alpha(0.55), func(q *mascotPath) { q.poly(tip, [2]float32{fx(40), 50}) })
		}
	})
	// The neck and the bent head.
	m.fade(c.hi, c.body, 180, func(q *mascotPath) {
		q.poly([2]float32{50, 34}, [2]float32{34 + 2*pose.sway, 6}, [2]float32{44, 40})
	})
	m.fade(c.deep, c.lo, 180, func(q *mascotPath) {
		q.poly([2]float32{34 + 2*pose.sway, 6}, [2]float32{22 + 2*pose.sway, 17 + 2*pose.twitch}, [2]float32{39 + pose.sway, 16})
	})
	// The body: the left plane in the light, the right one in the shade.
	m.fade(c.hi, c.body, 200, func(q *mascotPath) {
		q.poly([2]float32{50, 22}, [2]float32{50, 92}, [2]float32{15, 60})
	})
	m.fade(c.body, c.lo, 160, func(q *mascotPath) {
		q.poly([2]float32{50, 22}, [2]float32{85, 60}, [2]float32{50, 92})
	})
	if m.fine {
		m.fade(c.lo, c.deep, 180, func(q *mascotPath) {
			q.poly([2]float32{26, 70}, [2]float32{50, 76}, [2]float32{74, 70}, [2]float32{50, 92})
		})
		m.stroke(1.1, theme.PureWhite.Alpha(0.6), func(q *mascotPath) {
			q.poly([2]float32{26, 70}, [2]float32{50, 76}, [2]float32{74, 70})
		})
		m.stroke(1.1, theme.PureWhite.Alpha(0.4), func(q *mascotPath) { q.poly([2]float32{50, 22}, [2]float32{50, 44}) })
	}
	m.eyes(50, 57, 25, pose)
}

// orbit is a planet with a tilted ring, and a satellite that goes around it.
func (m mascotPen) orbit(pose mascotPose) {
	c := m.c
	const rx, ry, cy = 47, 14, 57
	at := func(turn float64) (x, y float32) {
		a := 2 * math.Pi * turn
		return 50 + rx*float32(math.Cos(a)), cy + ry*float32(math.Sin(a))
	}
	ring := func(from float64, col style.Color) {
		m.stroke(5, col, func(q *mascotPath) {
			for i := range 25 {
				x, y := at(from + 0.5*float64(i)/24)
				if i == 0 {
					q.move(x, y)
				} else {
					q.line(x, y)
				}
			}
		})
	}
	where := 0.12 + float64(pose.phase)
	moon := func() {
		x, y := at(where)
		size := 5.6 + 1.4*float32(math.Sin(2*math.Pi*where)) // nearer is larger
		m.halo(x, y, 2.6*size, c.shine, 0.4+0.5*pose.glow)
		m.orb(x, y, size, theme.PureWhite, c.hi)
	}
	behind := math.Sin(2*math.Pi*where) < 0
	tilt := -16 + 5*pose.dangle

	m.turned(tilt, 50, cy, func() {
		ring(0.5, c.lo)
		if behind {
			moon()
		}
	})
	m.coat(func(q *mascotPath) { q.oval(50, 49, 33, 33) })
	if m.fine {
		// Bands of cloud.
		m.p.ClipPath(m.path(func(q *mascotPath) { q.oval(50, 49, 33, 33) }), func() {
			m.stroke(4.5, c.tint.Alpha(0.28), func(q *mascotPath) {
				q.move(12, 33)
				q.quad(50, 24+2*pose.sway, 88, 26)
			})
			m.stroke(5, c.deep.Alpha(0.25), func(q *mascotPath) {
				q.move(12, 82)
				q.quad(50, 78+2*pose.sway, 88, 66)
			})
		})
	}
	m.sheen(41, 24, 14, 4.5)
	m.turned(tilt, 50, cy, func() {
		ring(0, c.tint)
		if !behind {
			moon()
		}
	})
	m.eyes(50, 45, 27, pose)
}

// prism is a cut stone. Light wanders from facet to facet.
func (m mascotPen) prism(pose mascotPose) {
	c := m.c
	m.halo(50, 50, 50, c.shine, 0.25*pose.glow)
	if m.fine {
		for i, sh := range [][3]float32{{12, 20, 5}, {89, 74, 6}, {88, 18, 3.6}} {
			x, y, r := sh[0], sh[1]+(3-float32(i))*pose.dangle, sh[2]
			m.turned(18*pose.sway, x, y, func() {
				m.fade(c.lumen, c.body, 150, func(q *mascotPath) {
					q.poly([2]float32{x, y - 1.5*r}, [2]float32{x + r, y}, [2]float32{x, y + 1.5*r}, [2]float32{x - r, y})
				})
			})
		}
	}
	outer := [6][2]float32{{50, 5}, {83, 28}, {83, 70}, {50, 95}, {17, 70}, {17, 28}}
	inner := [6][2]float32{{50, 22}, {72, 35}, {72, 64}, {50, 79}, {28, 64}, {28, 35}}
	for i := range 6 {
		j := (i + 1) % 6
		// The light comes from the top left and turns with the phase.
		a := 2 * math.Pi * (float64(i)/6 + 0.18 - float64(pose.phase))
		lit := float32(0.5 + 0.5*math.Cos(a))
		near, far := c.deep.Mix(c.tint, 0.15+0.85*lit), c.lo.Mix(c.hi, lit)
		m.fade(near, far, float32(60*i+30), func(q *mascotPath) { q.poly(outer[i], outer[j], inner[j], inner[i]) })
	}
	table := func(q *mascotPath) { q.poly(inner[:]...) }
	m.fade(c.hi, c.body, 160+20*pose.sway, table)
	if m.fine {
		m.p.ClipPath(m.path(table), func() {
			x := 58 + 60*pose.wave(1, 0)
			m.shape(theme.PureWhite.Alpha(0.24), func(q *mascotPath) {
				q.poly([2]float32{x, 15}, [2]float32{x + 13, 15}, [2]float32{x - 17, 85}, [2]float32{x - 30, 85})
			})
			m.shape(theme.PureWhite.Alpha(0.16), func(q *mascotPath) {
				q.poly([2]float32{x + 18, 15}, [2]float32{x + 22, 15}, [2]float32{x - 8, 85}, [2]float32{x - 12, 85})
			})
		})
		edge := theme.PureWhite.Alpha(0.5)
		m.stroke(1.1, edge, func(q *mascotPath) { q.poly(append(inner[:], inner[0])...) })
		for i := range 6 {
			m.stroke(0.9, edge.Alpha(0.7), func(q *mascotPath) { q.poly(outer[i], inner[i]) })
		}
		// A glint on the crown.
		s := 4 + 3*pose.glow*(0.5+0.5*pose.wave(2, 0))
		m.shape(theme.PureWhite, func(q *mascotPath) {
			q.move(28, 35-s)
			q.quad(28, 35, 28+s, 35)
			q.quad(28, 35, 28, 35+s)
			q.quad(28, 35, 28-s, 35)
			q.quad(28, 35, 28, 35-s)
		})
	}
	m.eyes(50, 50, 24, pose)
}

// sprout is a round seed with two leaves on its head.
func (m mascotPen) sprout(pose mascotPose) {
	c := m.c
	m.turned(7*pose.sway, 50, 40, func() {
		m.stroke(4.4, c.lo, func(q *mascotPath) {
			q.move(50, 42)
			q.quad(49, 32, 50, 24)
		})
		mirrored(func(fx func(float32) float32, side float32) {
			lift := side*(8*pose.dangle*side-10*pose.twitch-12*pose.hop) + 4*pose.sway
			m.turned(lift, 50, 25, func() {
				light, shade := c.tint, c.body
				if side > 0 {
					light, shade = c.hi, c.lo
				}
				m.fade(light, shade, 180, func(q *mascotPath) {
					q.move(fx(50), 26)
					q.cube(fx(44), 8, fx(26), 3, fx(12), 9)
					q.cube(fx(15), 25, fx(32), 34, fx(50), 26)
				})
				if m.fine {
					m.stroke(1.6, c.deep.Alpha(0.55), func(q *mascotPath) {
						q.move(fx(48), 25)
						q.quad(fx(34), 19, fx(20), 13)
					})
				}
			})
		})
	})
	mirrored(func(fx func(float32) float32, _ float32) {
		m.shape(c.deep, func(q *mascotPath) { q.oval(fx(38), 89, 8, 4.5) })
	})
	m.coat(func(q *mascotPath) {
		q.move(50, 37)
		q.cube(74, 37, 88, 50, 87, 67)
		q.cube(86, 83, 70, 90, 50, 90)
		q.cube(30, 90, 14, 83, 13, 67)
		q.cube(12, 50, 26, 37, 50, 37)
	})
	m.fade(c.tint.Alpha(0.75), c.tint.Alpha(0.1), 0, func(q *mascotPath) { q.oval(50, 78, 22, 11) })
	m.sheen(40, 45, 15, 4.5)
	m.cheeks(50, 71, 54, pose)
	m.mouth(50, 74, 4.6, pose, c.ink)
	m.eyes(50, 61, 30, pose)
	if m.fine {
		// Pollen drifts up from the leaves.
		for i := range 3 {
			up := float32(math.Mod(float64(pose.phase)+float64(i)/3, 1))
			fade := pose.glow * float32(math.Sin(math.Pi*float64(up)))
			m.dot(22+28*float32(i)+3*pose.wave(1, float64(i)/3), 34-30*up, 1.9, c.hi.Alpha(fade))
		}
	}
}

// pulse is a spirit of sound: bars of an equalizer beside it, a heartbeat on
// its chest.
func (m mascotPen) pulse(pose mascotPose) {
	c := m.c
	mirrored(func(fx func(float32) float32, side float32) {
		for i, rest := range []float32{12, 24} {
			h := rest + pose.glow*(9*pose.wave(2+i, float64(i)*0.3+0.1*float64(side))+5)
			x := fx(4 + 8.5*float32(i))
			m.boxFade(x-2.6, 52-h/2, 5.2, h, 2.6, c.hi, c.lo)
		}
	})
	hem := func(i int) float32 { return 88 + 2.6*pose.sway*float32(1-2*(i%2)) }
	m.coat(func(q *mascotPath) {
		q.move(21, 44)
		q.cube(21, 0, 79, 0, 79, 44)
		q.line(79, hem(0)-3)
		q.quad(74, hem(0)+5, 69.4, hem(0)-3)
		q.quad(64.5, hem(1)-9, 59.7, hem(1)-3)
		q.quad(50, hem(0)+11, 40.3, hem(1)-3)
		q.quad(35.5, hem(1)-9, 30.6, hem(0)-3)
		q.quad(26, hem(0)+5, 21, hem(1)-3)
	})
	m.sheen(43, 18, 13, 4.5)
	if m.fine {
		m.box(27.5, 26.5, 45, 32, 16, c.hi.Alpha(0.7))
	}
	m.boxFade(29, 28, 42, 29, 14.5, c.ink, c.deep)
	m.lamps(50, 42.5, 21, pose)
	if !m.fine {
		return
	}
	beat := 1 + 0.5*pose.glow*pose.wave(2, 0)
	trace := func(q *mascotPath) {
		q.poly([2]float32{29, 70}, [2]float32{40, 70}, [2]float32{44, 70 - 6*beat}, [2]float32{50, 70 + 7*beat},
			[2]float32{55, 70 - 3*beat}, [2]float32{58, 70}, [2]float32{71, 70})
	}
	m.stroke(5.5, c.lumen.Alpha(0.12+0.25*pose.glow), trace)
	m.stroke(2.3, c.lumen, trace)
	x := 50 - 21*float32(math.Cos(2*math.Pi*float64(pose.phase)))
	m.halo(x, 70, 7, theme.PureWhite, 0.8*pose.glow)
}
