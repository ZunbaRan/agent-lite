package shell

import (
	_ "embed"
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
)

const composerGlowPad = 9

func (s *Shell) canAnimateShader(p *ui.Painter) bool {
	return s.panel != nil && s.chat.running && !p.ReduceMotion() && p.Accelerated()
}

func ringValues(radius float32, accent theme.SeedPalette) *shader.Values {
	// A white tip disappears against a light field.
	tip := accent.Primary.Mix(accent.Container, 0.75)
	if theme.Skin() == theme.SkinDark {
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
		p.AnimationFrame()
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
		p.AnimationFrame()
	})
}
