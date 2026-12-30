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
// Every Bot is one of twelve characters drawn in code (bot_mascot_paint.go),
// in the colors of its seed. At rest it blinks and now and then looks aside.
// Those moments follow from the Bot's ID and the clock alone, so between two of
// them the view asks for exactly one wake-up and draws no frames. Settings
// shows the livelier motions on a stage (bot_mascot_stage.go).

// mascotMotion says how lively one drawing is.
type mascotMotion int

const (
	mascotStill     mascotMotion = iota // small or repeated: never moves
	mascotIdle                          // blinks and glances
	mascotWorking                       // floats and scans while its Bot works
	mascotPlayful                       // hops and smiles: a greeting
	mascotBreathing                     // mascotIdle that also breathes, for the stage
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
	sway   float32 // -1..1, dangle a beat later: ears, fins, leaves
	twitch float32 // 0..1, a short perk of an ear or a tuft
	phase  float32 // 0..1 and around again: orbits, scans, pulses
	glow   float32 // 0..1, how much the character shines
	squint float32 // 0..1, smiling eyes
	hop    float32 // 0..1, off the ground
	squash float32 // -1 stretched, 1 flattened
}

// wave is a sine that turns n whole times per phase, so that it joins up
// where the phase starts over.
func (q mascotPose) wave(n int, offset float64) float32 {
	return float32(math.Sin(2 * math.Pi * (float64(n)*float64(q.phase) + offset)))
}

// mixPose is the pose k of the way from a to b. The phase takes the short way
// around.
func mixPose(a, b mascotPose, k float32) mascotPose {
	switch {
	case k <= 0:
		return a
	case k >= 1:
		return b
	}
	mix := func(x, y float32) float32 { return x + (y-x)*k }
	turn := b.phase - a.phase
	if turn > 0.5 {
		turn--
	} else if turn < -0.5 {
		turn++
	}
	phase := a.phase + turn*k
	phase -= float32(math.Floor(float64(phase)))
	return mascotPose{
		lid: mix(a.lid, b.lid), lookX: mix(a.lookX, b.lookX), lookY: mix(a.lookY, b.lookY),
		bob: mix(a.bob, b.bob), lean: mix(a.lean, b.lean),
		dangle: mix(a.dangle, b.dangle), sway: mix(a.sway, b.sway), twitch: mix(a.twitch, b.twitch),
		phase: phase, glow: mix(a.glow, b.glow), squint: mix(a.squint, b.squint),
		hop: mix(a.hop, b.hop), squash: mix(a.squash, b.squash),
	}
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
		lid := float32(math.Sin(math.Pi * x))
		return mascotPose{lid: lid, twitch: 0.5 * lid}, mascotFrame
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
			return mascotPose{
				lookX: c.lookX * k, lookY: c.lookY * k,
				dangle: 0.4 * c.lookX * k, sway: 0.4 * c.lookX * k, twitch: 0.7 * k,
			}, hold
		}
	}
	return mascotPose{}, period - t + mascotCycleAt(seed, cycle+1).blink
}

// mascotClock is the time in seconds that a character's loops run on.
func mascotClock(seed uint32, now time.Time) float64 {
	return float64(now.UnixMilli()%3_600_000)/1000 + float64(seed%97)/13
}

func mascotSine(t, period, late float64) float32 {
	return float32(math.Sin(2 * math.Pi * (t - late) / period))
}

func mascotTurn(t, period float64) float32 {
	_, f := math.Modf(t / period)
	return float32(f)
}

// mascotWorkingPose floats, scans from side to side and still blinks.
func mascotWorkingPose(seed uint32, now time.Time) mascotPose {
	idle, _ := mascotIdlePose(seed, now)
	t := mascotClock(seed, now)
	perk := max(0, mascotSine(t, 2.3, 0))
	return mascotPose{
		lid: idle.lid, lookX: mascotSine(t, 1.7, 0), lookY: 0.25 * mascotSine(t, 2.9, 0),
		bob: mascotSine(t, 0.95, 0), lean: 3 * mascotSine(t, 1.9, 0),
		dangle: mascotSine(t, 1.25, 0), sway: mascotSine(t, 1.25, 0.18),
		twitch: perk * perk * perk * perk,
		phase:  mascotTurn(t, 2.4), glow: 0.7 + 0.3*mascotSine(t, 1.6, 0),
	}
}

// mascotPlayfulPose hops, smiles and waves what it has to wave. t is in
// seconds, 0 on the ground.
func mascotPlayfulPose(t float64) mascotPose {
	const hop = 0.72
	up := float32(math.Abs(math.Sin(math.Pi * t / hop)))
	// Flat as it lands and takes off, long on the way.
	squash := 0.9*float32(math.Pow(1-float64(up), 4)) - 0.35*up
	// The eyes open for a moment every few hops.
	smile := float32(1)
	if math.Mod(t, 5*hop) > 4*hop {
		smile = 0
	}
	perk := max(0, mascotSine(t, hop, 0))
	return mascotPose{
		lookX: 0.35 * mascotSine(t, 4*hop, 0), lookY: -0.3 * up,
		lean: 7 * mascotSine(t, 2*hop, 0), dangle: mascotSine(t, hop, 0), sway: mascotSine(t, hop, 0.12),
		twitch: perk, phase: mascotTurn(t, 2*hop), glow: 0.85 + 0.15*up,
		squint: smile, hop: up, squash: squash,
	}
}

// mascotBreathingPose is the idle pose with a slow breath under it.
func mascotBreathingPose(seed uint32, now time.Time) mascotPose {
	pose, _ := mascotIdlePose(seed, now)
	t := mascotClock(seed, now)
	breath := mascotSine(t, 3.4, 0)
	pose.bob += 0.35 * breath
	pose.squash -= 0.22 * breath
	pose.dangle += 0.3 * mascotSine(t, 3.4, 0.4)
	pose.sway += 0.3 * mascotSine(t, 3.4, 0.7)
	pose.glow = 0.18 + 0.12*breath
	return pose
}

// mascotLive reports whether a drawing may move. Without a window, on a
// software painter or with reduced motion it is still and never asks for
// another frame.
func (s *Shell) mascotLive(p *ui.Painter) bool {
	return s.panel != nil && !p.ReduceMotion() && p.Accelerated()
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
		if motion != mascotStill && s.mascotLive(p) {
			switch motion {
			case mascotWorking:
				pose = mascotWorkingPose(seed, p.Now())
				s.requestShaderTick(p)
			case mascotPlayful:
				pose = mascotPlayfulPose(mascotClock(seed, p.Now()))
				s.requestShaderTick(p)
			case mascotBreathing:
				pose = mascotBreathingPose(seed, p.Now())
				s.requestLoopTick(p)
			default:
				var hold time.Duration
				pose, hold = mascotIdlePose(seed, p.Now())
				p.RepaintAfter(max(hold, mascotFrame))
			}
		}
		paintMascot(p, r, kind, pal, pose)
	})
	if motion > mascotIdle {
		theme.RepaintOnMotionChange(el)
	}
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
	case "orbit":
		return s.tr("星轨", "Orbit")
	case "prism":
		return s.tr("棱镜", "Prism")
	case "sprout":
		return s.tr("灵芽", "Sprout")
	case "pulse":
		return s.tr("脉冲", "Pulse")
	}
	return kind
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
