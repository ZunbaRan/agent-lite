package shell

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/botroster"
	"agentlite/internal/theme"
)

// ==================== BOT MASCOTS: STAGE, PICKER AND PALETTE ====================
//
// Where a Bot's look is chosen, its character stands on a small stage and moves
// in one of three ways. The characters below it move while the pointer is on
// them, and a row of swatches sets the colors.

const (
	mascotMorph     = 260 * time.Millisecond  // from one motion to another
	mascotBurst     = 1440 * time.Millisecond // two hops after a click
	mascotHoverEase = 180 * time.Millisecond
)

// ---------- stage ----------

// mascotStage is the state of one stage. It is touched on the main thread only.
type mascotStage struct {
	mode mascotMotion // mascotBreathing, mascotWorking or mascotPlayful

	burst   bool // clicked, and not drawn since
	burstAt time.Time

	shown mascotMotion // what the last frame drew
	since time.Time    // when it began
	from  mascotPose   // where it began
	last  mascotPose
}

// mascotStageFor returns the stage of one place, which starts out working, so
// that there is something to see.
func (s *Shell) mascotStageFor(key string) *mascotStage {
	bu := botUIExt(s)
	st := bu.mascotStages[key]
	if st == nil {
		if bu.mascotStages == nil {
			bu.mascotStages = map[string]*mascotStage{}
		}
		st = &mascotStage{mode: mascotWorking}
		bu.mascotStages[key] = st
	}
	return st
}

// step returns the pose at now, and whether it needs every frame of the display.
func (st *mascotStage) step(seed uint32, now time.Time) (pose mascotPose, fast bool) {
	if st.burst {
		st.burst, st.burstAt = false, now
		st.shown = mascotStill // so that a click during a burst starts over
	}
	motion := st.mode
	if !st.burstAt.IsZero() && now.Sub(st.burstAt) < mascotBurst {
		motion = mascotPlayful
	}
	if motion != st.shown {
		st.shown, st.since, st.from = motion, now, st.last
	}
	ran := now.Sub(st.since)
	switch motion {
	case mascotWorking:
		pose = mascotWorkingPose(seed, now)
	case mascotPlayful:
		pose = mascotPlayfulPose(ran.Seconds())
	default:
		pose = mascotBreathingPose(seed, now)
	}
	if ran < mascotMorph {
		k := float32(ran) / float32(mascotMorph)
		pose = mixPose(st.from, pose, k*k*(3-2*k))
	}
	st.last = pose
	return pose, motion != mascotBreathing || ran < mascotMorph
}

// mascotHeldPose stands for a motion where nothing may move.
func mascotHeldPose(motion mascotMotion) mascotPose {
	switch motion {
	case mascotWorking:
		return mascotPose{lookX: 0.7, lean: 3, dangle: 0.7, sway: 0.5, phase: 0.12, glow: 0.9}
	case mascotPlayful:
		return mascotPose{squint: 1, lean: -5, dangle: 0.8, sway: 0.6, twitch: 0.6, phase: 0.2, glow: 1, hop: 0.6, squash: -0.2}
	}
	return mascotPose{}
}

func (s *Shell) mascotMotionLabel(motion mascotMotion) string {
	switch motion {
	case mascotWorking:
		return s.tr("思考工作", "Working")
	case mascotPlayful:
		return s.tr("灵动互动", "Playful")
	}
	return s.tr("待机呼吸", "Idle")
}

// mascotBlurb says in a few words what moves.
func (s *Shell) mascotBlurb(kind string) string {
	switch kind {
	case "owl":
		return s.tr("耳羽轻挑，双镜泛光", "Tufts perk, lenses glow")
	case "hound":
		return s.tr("垂耳摆动，慢半拍跟上", "Floppy ears swing a beat behind")
	case "otter":
		return s.tr("胡须微颤，水珠浮动", "Whiskers quiver, a pearl floats")
	case "fox":
		return s.tr("耳尖抖动，灵火相随", "Ear tips twitch, a wisp follows")
	case "angler":
		return s.tr("提灯明灭，尾鳍摇曳", "The lure pulses, the tail sways")
	case "cubit":
		return s.tr("面罩扫描，信标闪烁", "The visor scans, the beacon blinks")
	case "crane":
		return s.tr("折翼扇动，光影翻折", "Paper wings beat, folds catch light")
	case "orbit":
		return s.tr("星环倾转，卫星巡行", "A satellite rounds the tilted ring")
	case "prism":
		return s.tr("晶面流光，折射游移", "Light wanders across the facets")
	case "sprout":
		return s.tr("双叶轻摇，花粉飘升", "Twin leaves sway, pollen drifts")
	case "pulse":
		return s.tr("声波律动，心跳闪过", "Bars dance, a heartbeat runs by")
	}
	return s.tr("星核发亮，星子环绕", "The core glows, starlets orbit")
}

// mascotPreview is the stage: b's character, large and moving, with its name
// and a switch for the motion. auto means that no character is chosen yet.
func (s *Shell) mascotPreview(key string, b botroster.BotProfile, auto, compact bool) {
	st := s.mascotStageFor(key)
	pal := botAvatarPalette(b.AvatarSeed)
	kind, seed := b.MascotKind(), mascotSeed(b.ID)
	size, pad := float32(78), float32(12)
	if compact {
		size, pad = 64, 10
	}
	name, blurb := s.mascotLabel(kind), s.mascotBlurb(kind)
	if auto {
		name = s.tr("自动分配", "Automatic")
		blurb = s.tr("创建时自动选定，也可在下方指定", "Assigned on creation, or pick one below")
	}

	ui.Row().Key(key+"-stage").Style(
		style.Width(style.Fill), style.MinWidth(0), style.Padding(pad), style.Gap(14), style.Align(style.Center),
		style.Radius(curLook().RInner), style.Background(curLook().TonalBg),
	).Children(func() {
		el := ui.Box().Key(key+"-avatar").Style(
			style.Width(size), style.Height(size), style.Radius(size*0.32), style.Background(pal.Container),
			style.NoShrink(true), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(s.tr("和形象打个招呼", "Greet the mascot"))
		el.Draw(func(p *ui.Painter, r ui.Rect) {
			if !s.mascotLive(p) {
				st.burst = false
				paintMascot(p, r, kind, pal, mascotHeldPose(st.mode))
				return
			}
			pose, fast := st.step(seed, p.Now())
			if fast {
				s.requestShaderTick(p)
			} else {
				s.requestLoopTick(p)
			}
			paintMascot(p, r, kind, pal, pose)
		})
		el.OnClick(func() {
			st.burst = true
			el.Repaint()
		})
		theme.RepaintOnMotionChange(el)

		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(3), style.Align(style.Start)).Children(func() {
			ui.Text(name).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
			ui.Text(blurb).Style(style.FontSize(curLook().Type.Meta), style.LineHeight(1.4), style.TextColor(theme.Ink3))
			ui.Box().Style(style.Height(3))
			motions := []mascotMotion{mascotBreathing, mascotWorking, mascotPlayful}
			var opts, labels []string
			active := 0
			for i, motion := range motions {
				if motion == st.mode {
					active = i
				}
				opts = append(opts, s.mascotMotionLabel(motion))
				labels = append(labels, s.tr("预览动态：", "Preview motion: ")+s.mascotMotionLabel(motion))
			}
			s.consoleSegmentedLabeled(key+"-motion", opts, labels, active, func(i int) {
				st.mode, st.burstAt = motions[i], time.Time{}
				s.invalidate()
			})
		})
	})
}

// ---------- picker ----------

// mascotHover eases a character of the picker in and out of its motion.
type mascotHover struct {
	level float32       // 0 at rest, 1 in full motion
	ran   time.Duration // how long it has moved; it stops as the pointer leaves
	last  time.Time
}

// step moves on to now, and returns the pose between rest and the motion.
func (h *mascotHover) step(over bool, rest mascotPose, now time.Time) mascotPose {
	dt := min(max(now.Sub(h.last), 0), 50*time.Millisecond)
	if h.level == 0 {
		dt, h.ran = 0, 0
	}
	h.last = now
	if over {
		h.ran += dt
		h.level = min(1, max(h.level, 0.001)+float32(dt)/float32(mascotHoverEase))
	} else {
		h.level = max(0, h.level-float32(dt)/float32(mascotHoverEase))
	}
	k := h.level
	return mixPose(rest, mascotPlayfulPose(h.ran.Seconds()), k*k*(3-2*k))
}

func (s *Shell) mascotHoverFor(key string) *mascotHover {
	bu := botUIExt(s)
	h := bu.mascotHovers[key]
	if h == nil {
		if bu.mascotHovers == nil {
			bu.mascotHovers = map[string]*mascotHover{}
		}
		h = &mascotHover{}
		bu.mascotHovers[key] = h
	}
	return h
}

// mascotPicker is a grid with every character in the colors of b. The one under
// the pointer moves, and the selected one idles. onPick gets the chosen one.
func (s *Shell) mascotPicker(keyPrefix string, b botroster.BotProfile, selected string, onPick func(kind string)) {
	const size, inset, gap, perRow = 36, 5, 6, 6
	accent := s.consoleAccent()
	pal := botAvatarPalette(b.AvatarSeed)
	ui.Row().Key(keyPrefix+"-row").Style(
		style.Width(style.Fill), style.MaxWidth(perRow*(size+2*inset+gap)-gap), style.Gap(gap), style.Wrap(true),
	).Children(func() {
		for _, kind := range botroster.Mascots {
			kind := kind
			chosen := kind == selected
			border := style.Transparent
			if chosen {
				border = accent.Primary
			}
			hover, seed := s.mascotHoverFor(keyPrefix+"-"+kind), mascotSeed(b.ID+kind)
			// The tile itself draws the character, so that Hovered covers its edge too.
			el := ui.Box().Key(keyPrefix+"-"+kind).Style(
				style.Width(size+2*inset), style.Height(size+2*inset),
				style.Radius(15), style.BorderWidth(2), style.BorderColor(border),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("形象：", "Mascot: ") + s.mascotLabel(kind)).Tooltip(s.mascotLabel(kind))
			el.Draw(func(p *ui.Painter, r ui.Rect) {
				var pose mascotPose
				if s.mascotLive(p) && s.decorRunning() {
					hold := time.Duration(0)
					if chosen {
						pose, hold = mascotIdlePose(seed, p.Now())
					}
					over := p.Hovered()
					pose = hover.step(over, pose, p.Now())
					if over || hover.level > 0 {
						s.requestShaderTick(p)
					} else if chosen {
						p.RepaintAfter(max(hold, mascotFrame))
					}
				} else {
					*hover = mascotHover{}
				}
				box := ui.Rect{X: r.X + (r.W-size)/2, Y: r.Y + (r.H-size)/2, W: size, H: size}
				p.Fill(box, pal.Container, size*0.32)
				paintMascot(p, box, kind, pal, pose)
			})
			el.OnClick(func() { onPick(kind) })
			theme.RepaintOnMotionChange(el)
		}
	})
}

// ---------- palette ----------

// botSwatch is a palette that a person can choose. Its seed is what
// BotProfile.AvatarSeed stores.
type botSwatch struct {
	seed   string
	zh, en string
	theme  string // a name of theme.SeedNames, or "" for botSkyPalette
}

var botSwatches = []botSwatch{
	{"chief-main", "石板蓝", "Slate", theme.SeedSlate},
	{"blue", "晴空", "Sky", ""},
	{"teal", "青碧", "Teal", theme.SeedTeal},
	{"mint", "苔绿", "Moss", theme.SeedMoss},
	{"amber", "琥珀", "Amber", theme.SeedOchre},
	{"terracotta", "陶土", "Terracotta", theme.SeedTerracotta},
	{"violet", "鸢紫", "Violet", theme.SeedIris},
	{"rose", "玫瑰", "Rose", theme.SeedRose},
}

// botSkyPalette is the one palette that only Bots have.
func botSkyPalette() theme.SeedPalette {
	if theme.IsDark() {
		sky := style.Hex("#7CC6F2")
		return theme.SeedPalette{
			Name: "sky", Primary: sky, OnPrimary: style.Hex("#0A2A3D"),
			Container: sky.Alpha(0.16), OnContainer: style.Hex("#C2E5FA"),
			Wash: sky.Alpha(0.10), Spark: sky.Alpha(0.28),
		}
	}
	sky := style.Hex("#0B72A8")
	return theme.SeedPalette{
		Name: "sky", Primary: sky, OnPrimary: theme.PureWhite,
		Container: style.Hex("#D3ECFB"), OnContainer: style.Hex("#0A4A6E"),
		Wash: sky.Alpha(0.085), Spark: sky.Alpha(0.22),
	}
}

func (w botSwatch) palette() theme.SeedPalette {
	if w.theme == "" {
		return botSkyPalette()
	}
	return theme.Seed(w.theme)
}

// botNamedPalette finds the palette that a seed names. Any other seed, such as
// a Bot's ID, names none.
func botNamedPalette(seed string) (theme.SeedPalette, bool) {
	name := strings.ToLower(strings.TrimSpace(seed))
	if name == "" {
		name = "chief-main"
	}
	for _, w := range botSwatches {
		if name == w.seed || name == w.theme {
			return w.palette(), true
		}
	}
	return theme.SeedPalette{}, false
}

// botPalettePicker is a row of swatches. The one whose colors current has is
// marked. onPick gets the seed to store.
func (s *Shell) botPalettePicker(keyPrefix, current string, none bool, onPick func(seed string)) {
	shown := botAvatarPalette(current).Name
	ui.Row().Key(keyPrefix+"-row").Style(style.Width(style.Fill), style.Gap(4), style.Wrap(true), style.Align(style.Center)).Children(func() {
		for _, w := range botSwatches {
			w := w
			pal := w.palette()
			ring := style.Transparent
			if !none && pal.Name == shown {
				ring = pal.Primary
			}
			ui.Box().Key(keyPrefix+"-"+w.seed).Style(
				style.Width(28), style.Height(28), style.Radius(999), style.BorderWidth(2), style.BorderColor(ring),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("配色：", "Palette: ") + s.tr(w.zh, w.en)).Tooltip(s.tr(w.zh, w.en)).
				Draw(func(p *ui.Painter, r ui.Rect) {
					const d = 18
					p.FillGradient(ui.Rect{X: r.X + (r.W-d)/2, Y: r.Y + (r.H-d)/2, W: d, H: d}, ui.LinearGradient{
						From: pal.Primary.Mix(theme.PureWhite, 0.3), To: pal.Primary, Angle: 160,
					}, d/2)
				}).
				OnClick(func() { onPick(w.seed) })
		}
	})
}

// ---------- the fields of the forms ----------

func (s *Shell) mascotFieldLabel(text string) {
	ui.Text(text).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
}

// botMascotField shows and changes the look of an existing Bot. A click saves at
// once, like the model choice next to it.
func (s *Shell) botMascotField(key string, b botroster.BotProfile) {
	save := func(patch botroster.UpdateBotPatch) {
		if _, err := s.UpdateBotProfileAndSession(b.ID, patch); err != nil {
			s.viewsSetNotice(err.Error())
		}
	}
	ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(6)).Children(func() {
		s.mascotFieldLabel(s.tr("形象", "Mascot"))
		s.mascotPreview(key, b, false, false)
		s.mascotPicker(key, b, b.MascotKind(), func(kind string) {
			save(botroster.UpdateBotPatch{Mascot: &kind})
		})
		s.mascotFieldLabel(s.tr("配色", "Palette"))
		s.botPalettePicker(key+"-pal", b.AvatarSeed, false, func(seed string) {
			save(botroster.UpdateBotPatch{AvatarSeed: &seed})
		})
	})
}

// newBotMascotField chooses the look of a Bot that does not exist yet. Clicking
// a chosen one again leaves the choice to the Bot's ID.
func (s *Shell) newBotMascotField(key string, compact bool) {
	bu := botUIExt(s)
	toggle := func(at *string, v string) {
		if *at == v {
			v = ""
		}
		*at = v
		s.invalidate()
	}
	look := botroster.BotProfile{ID: "new", AvatarSeed: bu.newBotSeed, Mascot: bu.newBotMascot}
	if look.AvatarSeed == "" {
		look.AvatarSeed = "new"
	}
	ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(6)).Children(func() {
		s.mascotFieldLabel(s.tr("形象（可选，不选则自动分配）", "Mascot (optional, assigned if left out)"))
		s.mascotPreview(key, look, bu.newBotMascot == "", compact)
		s.mascotPicker(key, look, bu.newBotMascot, func(kind string) { toggle(&bu.newBotMascot, kind) })
		s.mascotFieldLabel(s.tr("配色（可选，不选则自动分配）", "Palette (optional, assigned if left out)"))
		s.botPalettePicker(key+"-pal", look.AvatarSeed, bu.newBotSeed == "", func(seed string) { toggle(&bu.newBotSeed, seed) })
	})
}
