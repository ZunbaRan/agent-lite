package shell

import (
	_ "embed"
	"math"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"agentlite/internal/theme"
)

// As in MyGo's chat-glow example, compile once and keep mutable uniform
// values local to each mounted drawing.
var (
	//go:embed shaders/ring.kage
	ringSource string
	//go:embed shaders/shimmer.kage
	shimmerSource string
	//go:embed shaders/lamp.kage
	lampSource string

	composerRing  = shader.MustCompile(ringSource)
	ringPhase     = composerRing.Uniform("Phase")
	ringStrength  = composerRing.Uniform("Strength")
	ringPad       = composerRing.Uniform("Pad")
	ringRadius    = composerRing.Uniform("Radius")
	ringPrimary   = composerRing.Uniform("Primary")
	ringSecondary = composerRing.Uniform("Secondary")
	ringTip       = composerRing.Uniform("Tip")

	statusShimmer = shader.MustCompile(shimmerSource)
	shimmerPhase  = statusShimmer.Uniform("Phase")
	shimmerBase   = statusShimmer.Uniform("Base")
	shimmerShine  = statusShimmer.Uniform("Shine")

	sidebarLamp       = shader.MustCompile(lampSource)
	lampUniformX      = sidebarLamp.Uniform("X")
	lampUniformPower  = sidebarLamp.Uniform("Strength")
	lampUniformRadius = sidebarLamp.Uniform("Radius")
	lampUniformHot    = sidebarLamp.Uniform("Hot")
)

const composerGlowPad = 9

func (s *Shell) canAnimateShader(p *ui.Painter) bool {
	return s.panel != nil && s.chat.running && !p.ReduceMotion() && p.Accelerated()
}

func (s *Shell) isAnyShellWindowFocused() bool {
	if s.panel == nil {
		return true
	}
	if s.console.win != nil && s.console.win.IsFocused() {
		return true
	}
	if s.panel.IsFocused() {
		return true
	}
	if s.lite.win != nil && s.lite.win.IsFocused() {
		return true
	}
	return false
}

// requestShaderTick requests full-rate 60/120Hz frames when any Agent Lite window
// is focused, and throttles natively to 20fps via p.AnimationFrameRate(20) when
// unfocused to save GPU/battery while an agent works in the background.
func (s *Shell) requestShaderTick(p *ui.Painter) {
	if s.isAnyShellWindowFocused() {
		p.AnimationFrame()
		return
	}
	p.AnimationFrameRate(20)
}

func ringValues(radius float32, accent theme.SeedPalette) *shader.Values {
	// A white tip disappears against a light field.
	tip := accent.Primary.Mix(accent.Container, 0.75)
	if theme.IsDark() {
		tip = theme.PureWhite
	}
	return composerRing.NewValues().Float(ringPad, composerGlowPad).Float(ringRadius, radius).
		Color(ringPrimary, accent.Primary).Color(ringSecondary, accent.OnContainer).
		Color(ringTip, tip)
}

func (s *Shell) composerRingPainter(st *streamAnimState, radius float32) func(*ui.Painter, ui.Rect) {
	accent := s.consoleAccent()
	values := ringValues(radius, accent)
	return func(p *ui.Painter, r ui.Rect) {
		const pad = composerGlowPad
		if r.W <= 2*pad || r.H <= 2*pad {
			return
		}
		if !s.canAnimateShader(p) {
			box := ui.Rect{X: r.X + pad, Y: r.Y + pad, W: r.W - 2*pad, H: r.H - 2*pad}
			p.Border(box, accent.Primary.Alpha(0.35), 1.6, radius)
			return
		}
		now := p.Now()
		phase := st.streamGlowAngleDeg(now) / 360
		// Fade once per turn, even when the view is remounted mid-stream.
		t := min(1, max(0, float32(now.Sub(st.turnGlowStart))/float32(220*time.Millisecond)))
		values.Float(ringPhase, phase).Float(ringStrength, t*(2-t))
		composerRing.Draw(p, r, shader.Options{Values: values})
		s.requestShaderTick(p)
	}
}

// streamStatusLabel keeps the native text's wrapping and accessibility.
// Fill uses the same shaped glyphs (including the Workbench mono face)
// until the label or its available width changes.
func (s *Shell) streamStatusLabel(label func() string, font style.Attr, base style.Color) ui.Element {
	if s.panel == nil {
		return ui.Text(label).Style(font, style.TextColor(base))
	}
	started := streamExt(s).turnGlowStart
	if started.IsZero() {
		started = ui.Current().Now()
	}
	ink, shine := base, s.consoleAccent().Primary
	if base == theme.InvFg {
		// Lite's pill has the opposite contrast to the paper behind it.
		shine = base
		ink = base.Mix(s.consoleAccent().Primary, 0.2).Alpha(0.78)
	}
	values := statusShimmer.NewValues().Color(shimmerBase, ink).Color(shimmerShine, shine)
	text := ui.NewMemo(label)
	prev := text.Peek()
	layout := ui.Current().ShapeText(prev, font, 0)
	width := layout.Width
	return ui.Text(text).Style(font, style.TextColor(style.Transparent)).DrawOver(func(p *ui.Painter, r ui.Rect) {
		v := text.Peek()
		if v == "" || r.W <= 0 || r.H <= 0 {
			return
		}
		if prev != v || width != r.W {
			prev, width = v, r.W
			layout = p.ShapeText(v, font, width+0.5) // tolerate subpixel layout rounding
		}
		if !s.canAnimateShader(p) {
			p.Text(layout, r.X, r.Y, base)
			return
		}
		const period = 1600 * time.Millisecond
		phase := float32(p.Now().Sub(started)%period) / float32(period)
		statusShimmer.Fill(p, r, shader.Options{Values: values.Float(shimmerPhase, phase)}, func() {
			p.Text(layout, r.X, r.Y, theme.PureWhite)
		})
		s.requestShaderTick(p)
	})
}

type lampTrackState struct {
	curX      float32
	targetX   float32
	strength  float32
	hovering  bool
	init      bool
	lastFrame time.Time
}

var (
	lampTrackMu sync.Mutex
	lampTracks  = map[string]*lampTrackState{}
)

// attachSidebarLamp adds a restrained 72px OKLab hover-glide spotlight across
// sidebar rows (Chief / Specialist Bots / Groups / Workbenches). It requests
// zero frames at rest and disables automatically under ReduceMotion or headless tests.
func (s *Shell) attachSidebarLamp(key string, radius float32, el ui.Element) ui.Element {
	if s.panel == nil {
		return el
	}
	lampTrackMu.Lock()
	tr := lampTracks[key]
	if tr == nil {
		tr = &lampTrackState{}
		lampTracks[key] = tr
	}
	lampTrackMu.Unlock()

	accent := s.consoleAccent()
	el.OnPointerMove(func(x, _ float32) {
		b := el.Bounds()
		relX := x - b.X
		lampTrackMu.Lock()
		tr.targetX = relX
		if !tr.init {
			tr.curX = relX
			tr.init = true
		}
		tr.hovering = true
		lampTrackMu.Unlock()
		if el.Valid() {
			el.Repaint()
		}
	}).OnHover(func(in bool) {
		if !in {
			lampTrackMu.Lock()
			tr.hovering = false
			lampTrackMu.Unlock()
			if el.Valid() {
				el.Repaint()
			}
		}
	})

	vals := sidebarLamp.NewValues().Float(lampUniformRadius, radius)
	el.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if p.ReduceMotion() || !p.Accelerated() || r.W <= 0 || r.H <= 0 {
			return
		}
		now := p.Now()
		lampTrackMu.Lock()
		dt := float64(1.0 / 60.0)
		if !tr.lastFrame.IsZero() {
			if d := now.Sub(tr.lastFrame).Seconds(); d > 0 && d < 0.25 {
				dt = d
			}
		}
		tr.lastFrame = now
		decay := float32(math.Pow(0.78, dt*60.0))
		tr.curX = tr.targetX + (tr.curX-tr.targetX)*decay
		goalStr := float32(0)
		if tr.hovering {
			goalStr = 1
		}
		tr.strength = goalStr + (tr.strength-goalStr)*decay
		curX, strength, hovering := tr.curX, tr.strength, tr.hovering
		diffX := float32(math.Abs(float64(tr.curX - tr.targetX)))
		if !hovering && strength < 0.008 {
			tr.strength = 0
			strength = 0
		}
		lampTrackMu.Unlock()

		if strength <= 0.005 {
			return
		}
		hotAlpha := float32(0.085)
		if theme.IsDark() {
			hotAlpha = 0.12
		}
		hot := accent.Primary.MixOklab(theme.PureWhite, 0.35).Alpha(hotAlpha)
		vals.Float(lampUniformX, curX).Float(lampUniformPower, strength).Color(lampUniformHot, hot)
		sidebarLamp.Draw(p, r, shader.Options{Values: vals})
		if diffX > 0.15 || (hovering && strength < 0.992) || (!hovering && strength > 0.008) {
			p.AnimationFrame()
		}
	})
	return el
}
