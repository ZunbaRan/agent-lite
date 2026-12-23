package shell

import (
	"hash/fnv"
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/botroster"
	"agentlite/internal/theme"
)

// ==================== BOT MASCOTS ====================
//
// Every Bot is one of eight characters drawn in code, in the colors of its
// seed. At rest it blinks and now and then looks aside. Those moments follow
// from the Bot's ID and the clock alone, so between two of them the view asks
// for exactly one wake-up and draws no frames.

// mascotMotion says how lively one drawing is.
type mascotMotion int

const (
	mascotStill   mascotMotion = iota // small or repeated: never moves
	mascotIdle                        // blinks and glances
	mascotWorking                     // floats and scans while its Bot works
)

const (
	mascotFrame     = 16 * time.Millisecond
	mascotBlink     = 170 * time.Millisecond
	mascotGlanceIn  = 140 * time.Millisecond
	mascotGlanceEnd = 1100 * time.Millisecond // the glance in, held and back
)

// mascotPose is the part of a drawing that changes. The zero value is at rest
// with open eyes.
type mascotPose struct {
	lid    float32 // 0 open, 1 closed
	lookX  float32 // -1 left, 1 right
	lookY  float32 // -1 up, 1 down
	bob    float32 // -1 up, 1 down
	lean   float32 // degrees
	dangle float32 // -1..1, what hangs from the character
}

func mascotSeed(botID string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(botID))
	return h.Sum32()
}

// mascotHash gives each cycle of each character its own numbers.
func mascotHash(seed uint32, cycle int64) uint64 {
	x := uint64(seed)<<32 ^ uint64(cycle)
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	return x ^ x>>31
}

// mascotCycle is one stretch of idle time with one blink and perhaps a glance.
type mascotCycle struct {
	blink  time.Duration // when it starts
	glance time.Duration // when it starts, 0 for none
	lookX  float32
	lookY  float32
}

func mascotPeriod(seed uint32) time.Duration {
	return time.Duration(4600+seed%2400) * time.Millisecond
}

func mascotCycleAt(seed uint32, cycle int64) mascotCycle {
	h := mascotHash(seed, cycle)
	c := mascotCycle{blink: time.Duration(200+h%1800) * time.Millisecond}
	if (h>>16)%3 == 0 {
		c.glance = 2500 * time.Millisecond
		c.lookX = 1
		if (h>>20)&1 == 0 {
			c.lookX = -1
		}
		c.lookY = float32((h>>24)%3)*0.4 - 0.4
	}
	return c
}

// mascotIdlePose returns the resting pose at now and how long it holds.
func mascotIdlePose(seed uint32, now time.Time) (mascotPose, time.Duration) {
	period := mascotPeriod(seed)
	// Each character has its own phase, so that a list never blinks together.
	at := time.Duration(now.UnixMilli())*time.Millisecond + time.Duration(seed%7919)*time.Millisecond
	cycle, t := int64(at/period), at%period
	c := mascotCycleAt(seed, cycle)

	switch {
	case t < c.blink:
		return mascotPose{}, c.blink - t
	case t < c.blink+mascotBlink:
		x := float64(t-c.blink) / float64(mascotBlink)
		return mascotPose{lid: float32(math.Sin(math.Pi * x))}, mascotFrame
	}
	if c.glance > 0 {
		switch g := t - c.glance; {
		case g < 0:
			return mascotPose{}, -g
		case g < mascotGlanceEnd:
			k, hold := float32(1), mascotFrame
			switch back := mascotGlanceEnd - g; {
			case g < mascotGlanceIn:
				k = float32(g) / float32(mascotGlanceIn)
			case back < mascotGlanceIn:
				k = float32(back) / float32(mascotGlanceIn)
			default:
				hold = back - mascotGlanceIn + time.Millisecond
			}
			k = k * k * (3 - 2*k)
			return mascotPose{lookX: c.lookX * k, lookY: c.lookY * k}, hold
		}
	}
	return mascotPose{}, period - t + mascotCycleAt(seed, cycle+1).blink
}

// mascotWorkingPose floats, scans from side to side and still blinks.
func mascotWorkingPose(seed uint32, now time.Time) mascotPose {
	idle, _ := mascotIdlePose(seed, now)
	t := float64(now.UnixMilli()%3_600_000)/1000 + float64(seed%97)/13
	wave := func(period float64) float32 { return float32(math.Sin(2 * math.Pi * t / period)) }
	return mascotPose{
		lid: idle.lid, lookX: wave(1.7), lookY: 0.25 * wave(2.9),
		bob: wave(0.95), lean: 3 * wave(1.9), dangle: wave(1.25),
	}
}

// mascotAvatar draws b's character on a rounded tile of its container color.
func (s *Shell) mascotAvatar(b botroster.BotProfile, size float32, motion mascotMotion) ui.Element {
	pal := botAvatarPalette(b.AvatarSeed)
	kind, seed := b.MascotKind(), mascotSeed(b.ID)
	el := ui.Box().Style(
		style.Width(size), style.Height(size), style.Radius(size*0.32),
		style.Background(pal.Container), style.NoShrink(true),
	)
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		var pose mascotPose
		// Without a window, on a software painter or with reduced motion the
		// drawing is still and never asks for another frame.
		if motion != mascotStill && s.panel != nil && !p.ReduceMotion() && p.Accelerated() {
			if motion == mascotWorking {
				pose = mascotWorkingPose(seed, p.Now())
				s.requestShaderTick(p)
			} else {
				var hold time.Duration
				pose, hold = mascotIdlePose(seed, p.Now())
				p.RepaintAfter(max(hold, mascotFrame))
			}
		}
		paintMascot(p, r, kind, pal, pose)
	})
	return el
}

// botProfileOrStub finds a Bot by ID. A deleted Bot still has its messages, so
// it keeps a stable look and is named by its ID.
func (s *Shell) botProfileOrStub(botID string) botroster.BotProfile {
	if s.botSvc != nil {
		if b, ok := s.botSvc.Roster.Get(botID, true); ok {
			return b
		}
	}
	return botroster.BotProfile{ID: botID, Name: botID, AvatarSeed: botID}
}

// botMotion is mascotWorking while b answers in its own chat, in a group or for
// another Bot, and mascotIdle otherwise.
func (s *Shell) botMotion(b botroster.BotProfile) mascotMotion {
	if s.isSessionRunningLocked(botSessionID(b.ID)) {
		return mascotWorking
	}
	for _, name := range botUIExt(s).activeGroupTyper {
		if name == b.Name {
			return mascotWorking
		}
	}
	for _, x := range s.botExchanges() {
		if x.Status == "open" && x.CallID != "" && x.ToBotID == b.ID {
			return mascotWorking
		}
	}
	return mascotIdle
}

// mascotLabel names a character for people.
func (s *Shell) mascotLabel(kind string) string {
	switch kind {
	case botroster.MascotNova:
		return s.tr("星核", "Nova")
	case "owl":
		return s.tr("猫头鹰", "Owl")
	case "hound":
		return s.tr("猎犬", "Hound")
	case "otter":
		return s.tr("水獭", "Otter")
	case "fox":
		return s.tr("狐狸", "Fox")
	case "angler":
		return s.tr("灯笼鱼", "Angler")
	case "cubit":
		return s.tr("方块机", "Cubit")
	case "crane":
		return s.tr("纸鹤", "Crane")
	}
	return kind
}

// mascotPicker is a row with every character in the colors of b. onPick gets
// the chosen one.
func (s *Shell) mascotPicker(keyPrefix string, b botroster.BotProfile, selected string, onPick func(kind string)) {
	accent := s.consoleAccent()
	ui.Row().Key(keyPrefix+"-row").Style(style.Width(style.Fill), style.Gap(6), style.Wrap(true)).Children(func() {
		for _, kind := range botroster.Mascots {
			kind := kind
			look := b
			look.Mascot = kind
			border := style.Transparent
			if kind == selected {
				border = accent.Primary
			}
			lbl := s.tr("形象：", "Mascot: ") + s.mascotLabel(kind)
			ui.Box().Key(keyPrefix+"-"+kind).Style(
				style.Padding(3), style.Radius(15), style.BorderWidth(2), style.BorderColor(border),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(lbl).Tooltip(s.mascotLabel(kind)).Children(func() {
				s.mascotAvatar(look, 36, mascotStill)
			}).OnClick(func() { onPick(kind) })
		}
	})
}

// ---------- painting ----------

// mascotPen maps a 100×100 box onto the avatar.
type mascotPen struct {
	p    *ui.Painter
	x, y float32
	k    float32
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

func (m mascotPen) shape(col style.Color, build func(q *mascotPath)) {
	q := mascotPath{pen: m}
	build(&q)
	q.Close()
	m.p.FillPath(&q.Path, col)
}

func (m mascotPen) dot(x, y, r float32, col style.Color) {
	m.box(x-r, y-r, 2*r, 2*r, r, col)
}

func (m mascotPen) box(x, y, w, h, r float32, col style.Color) {
	m.p.Fill(ui.Rect{X: m.x + x*m.k, Y: m.y + y*m.k, W: w * m.k, H: h * m.k}, col, r*m.k)
}

// mirrored draws build twice, the second time flipped around the middle.
func (m mascotPen) mirrored(col style.Color, build func(q *mascotPath, fx func(x float32) float32)) {
	for _, flip := range []bool{false, true} {
		fx := func(x float32) float32 {
			if flip {
				return 100 - x
			}
			return x
		}
		m.shape(col, func(q *mascotPath) { build(q, fx) })
	}
}

// eyes draws the two slits around cx, cy, gap apart.
func (m mascotPen) eyes(cx, cy, gap float32, pose mascotPose, col style.Color) {
	const w, h = 7.5, 17
	open := max(2.6, h*(1-pose.lid))
	x, y := cx+5*pose.lookX, cy+4*pose.lookY
	for _, dx := range []float32{-gap / 2, gap / 2} {
		m.box(x+dx-w/2, y-open/2, w, open, min(w, open)/2, col)
	}
}

func paintMascot(p *ui.Painter, r ui.Rect, kind string, pal theme.SeedPalette, pose mascotPose) {
	size := min(r.W, r.H)
	if size <= 0 {
		return
	}
	k := size / 100
	m := mascotPen{p: p, x: r.X + (r.W-size)/2, y: r.Y + (r.H-size)/2 + 4*pose.bob*k, k: k}
	body, eye := pal.Primary, pal.OnPrimary
	soft := pal.Primary.Mix(pal.Container, 0.45)
	deep := pal.Primary.Mix(pal.OnContainer, 0.45)

	draw := func() {
		switch kind {
		case "owl":
			m.shape(body, func(q *mascotPath) {
				q.move(20, 16)
				q.quad(32, 27, 42, 26)
				q.quad(50, 24, 58, 26)
				q.quad(68, 27, 80, 16)
				q.cube(90, 44, 88, 88, 50, 88)
				q.cube(12, 88, 10, 44, 20, 16)
			})
			m.dot(36, 50, 14.5, deep)
			m.dot(64, 50, 14.5, deep)
			m.shape(soft, func(q *mascotPath) {
				q.move(44, 62)
				q.line(56, 62)
				q.line(50, 72)
			})
			m.eyes(50, 50, 28, pose, eye)

		case "hound":
			m.mirrored(deep, func(q *mascotPath, fx func(float32) float32) {
				q.move(fx(32), 24)
				q.cube(fx(6), 20, fx(4), 70, fx(18), 74)
				q.cube(fx(32), 74, fx(34), 44, fx(36), 32)
			})
			m.shape(body, func(q *mascotPath) {
				q.move(30, 25)
				q.quad(50, 13, 70, 25)
				q.cube(80, 48, 74, 87, 50, 88)
				q.cube(26, 87, 20, 48, 30, 25)
			})
			m.box(39, 62, 22, 18, 9, soft)
			m.box(44, 62, 12, 8, 4, eye)
			m.eyes(50, 46, 24, pose, eye)

		case "otter":
			m.dot(24, 28, 10, deep)
			m.dot(76, 28, 10, deep)
			m.shape(body, func(q *mascotPath) {
				q.move(50, 18)
				q.cube(80, 18, 92, 42, 88, 60)
				q.cube(84, 82, 66, 87, 50, 87)
				q.cube(34, 87, 16, 82, 12, 60)
				q.cube(8, 42, 20, 18, 50, 18)
			})
			m.dot(42, 69, 10, soft)
			m.dot(58, 69, 10, soft)
			m.box(45, 59, 10, 7, 3.5, eye)
			m.eyes(50, 45, 30, pose, eye)

		case "fox":
			m.shape(body, func(q *mascotPath) {
				q.move(14, 10)
				q.line(36, 28)
				q.quad(50, 24, 64, 28)
				q.line(86, 10)
				q.cube(94, 44, 78, 68, 50, 90)
				q.cube(22, 68, 6, 44, 14, 10)
			})
			m.mirrored(soft, func(q *mascotPath, fx func(float32) float32) {
				q.move(fx(16), 55)
				q.quad(fx(40), 58, fx(50), 90)
				q.quad(fx(25), 74, fx(16), 55)
			})
			m.dot(50, 85, 4.5, eye)
			m.eyes(50, 48, 27, pose, eye)

		case "angler":
			tipX, tipY := 20+4*pose.dangle, 15+3*pose.bob
			var lure mascotPath
			lure.pen = m
			lure.move(44, 36)
			lure.quad(42, 6, tipX, tipY)
			p.StrokePath(&lure.Path, 4.5*k, deep)
			m.dot(tipX, tipY, 10, soft.Alpha(0.45))
			m.dot(tipX, tipY, 6, body)
			m.shape(body, func(q *mascotPath) {
				q.move(9, 60)
				q.cube(12, 26, 58, 24, 74, 48)
				q.line(93, 34)
				q.quad(86, 57, 93, 80)
				q.line(74, 68)
				q.cube(58, 94, 12, 92, 9, 60)
			})
			m.shape(deep, func(q *mascotPath) {
				q.move(18, 72)
				q.quad(34, 84, 50, 74)
				q.quad(34, 78, 18, 72)
			})
			m.eyes(37, 54, 24, pose, eye)

		case "cubit":
			m.box(8, 42, 12, 22, 5, deep)
			m.box(80, 42, 12, 22, 5, deep)
			m.box(28, 78, 14, 12, 4, deep)
			m.box(58, 78, 14, 12, 4, deep)
			m.box(16, 18, 68, 66, 17, body)
			m.box(24, 24, 52, 7, 3.5, soft)
			m.box(24, 37, 52, 31, 12, deep)
			m.eyes(50, 52.5, 25, pose, eye)

		case "crane":
			m.mirrored(soft, func(q *mascotPath, fx func(float32) float32) {
				q.move(fx(3), 28+4*pose.dangle)
				q.line(fx(40), 42)
				q.line(fx(24), 70)
			})
			m.shape(deep, func(q *mascotPath) {
				q.move(50, 30)
				q.line(40, 7)
				q.line(66, 22)
			})
			m.shape(body, func(q *mascotPath) {
				q.move(50, 20)
				q.line(84, 60)
				q.line(50, 91)
				q.line(16, 60)
			})
			m.shape(deep.Alpha(0.35), func(q *mascotPath) {
				q.move(50, 20)
				q.line(84, 60)
				q.line(50, 91)
			})
			m.eyes(50, 57, 24, pose, eye)

		default: // nova, a rounded five-point star
			m.dot(84, 16, 4+pose.dangle, soft)
			m.dot(14, 24, 2.8, soft)
			m.shape(body, func(q *mascotPath) {
				point := func(i int) (x, y float32) {
					rad := 47.0
					if i%2 == 1 {
						rad = 32
					}
					a := float64(i)*math.Pi/5 - math.Pi/2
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
			m.box(27, 38, 46, 34, 17, deep)
			m.eyes(50, 55, 23, pose, eye)
		}
	}
	if pose.lean != 0 {
		p.Transform(ui.Rotation(pose.lean).Around(r.X+r.W/2, r.Y+r.H/2), draw)
		return
	}
	draw()
}

// ---------- where mascots stand in for other avatars ----------

// chatAgentAvatar stands left of a reply in the chat on screen: the Bot's
// character in its own chat, the spark everywhere else.
func (s *Shell) chatAgentAvatar(accent theme.SeedPalette, latest bool) {
	if rec := s.activeSession(); rec != nil && rec.Kind == "bot" && rec.BotID != "" {
		b := s.botProfileOrStub(rec.BotID)
		motion := mascotStill
		if latest {
			motion = s.botMotion(b)
		}
		s.mascotAvatar(b, 30, motion)
		return
	}
	ui.Box().Style(
		style.Width(30), style.Height(30), style.Radius(15),
		style.Background(accent.Primary), style.Margin(2, 0, 0, 0), style.NoShrink(true),
	).Children(func() {
		ui.Icon(iconSpark).Style(style.FontSize(13.5), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
	})
}

// botMentionChip is an @mention with the Bot's face in front.
func (s *Shell) botMentionChip(b botroster.BotProfile, label string) {
	pal := botAvatarPalette(b.AvatarSeed)
	ui.Row().Style(
		style.Padding(2, 8, 2, 3), style.Radius(999), style.Gap(4), style.Align(style.Center),
		style.Background(pal.Container), style.NoShrink(true),
	).Children(func() {
		s.mascotAvatar(b, 16, mascotStill)
		ui.Text(label).Style(style.FontSize(curLook().Type.Caption), style.FontWeight(500), style.TextColor(pal.OnContainer), style.SingleLine(true))
	})
}

// newBotMascotField chooses the character of a Bot that does not exist yet.
// Clicking the chosen one again leaves the choice to the Bot's ID.
func (s *Shell) newBotMascotField(key string) {
	bu := botUIExt(s)
	ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
		ui.Text(s.tr("形象（可选，不选则自动分配）", "Mascot (optional, assigned if left out)")).Style(
			style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3),
		)
		s.mascotPicker(key, botroster.BotProfile{AvatarSeed: "new"}, bu.newBotMascot, func(kind string) {
			if bu.newBotMascot == kind {
				kind = ""
			}
			bu.newBotMascot = kind
			s.invalidate()
		})
	})
}
