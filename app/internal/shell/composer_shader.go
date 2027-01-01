package shell

import (
	_ "embed"
	"math"
	"sync"
	"time"

	"github.com/egoist/mygo"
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

// canAnimateShader reports whether a decorative shader moves: a live
// window, a turn running, motion allowed, a GPU painter, and an Agent Lite
// window focused. Unfocused, every decoration rests on its held frame.
func (s *Shell) canAnimateShader(p *ui.Painter) bool {
	return s.panel != nil && s.chat.running && !p.ReduceMotion() && p.Accelerated() && s.decorRunning()
}

// calmFocusState is the true unfocused freeze's bookkeeping: the windows
// whose focus is watched, and a test's override.
type calmFocusState struct {
	hooked map[*mygo.Window]bool
	forced *bool // tests: pretend focused / unfocused without windows
}

var (
	calmFocusMu  sync.Mutex
	calmFocusExt = map[*Shell]*calmFocusState{}
)

func calmFocus(s *Shell) *calmFocusState {
	calmFocusMu.Lock()
	defer calmFocusMu.Unlock()
	st := calmFocusExt[s]
	if st == nil {
		st = &calmFocusState{hooked: map[*mygo.Window]bool{}}
		calmFocusExt[s] = st
	}
	return st
}

func (s *Shell) isAnyShellWindowFocused() bool {
	if f := calmFocus(s).forced; f != nil {
		return *f
	}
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

// decorRunning reports whether the endless decorations run: an Agent Lite
// window has the focus. It also watches the windows' focus (once each), so
// the decorations hear of the change.
func (s *Shell) decorRunning() bool {
	s.watchCalmFocus()
	return s.isAnyShellWindowFocused()
}

// watchCalmFocus hooks the focus of the shell's chat windows, each once.
// On every change it moves the shared paused clock (theme.SetMotionActive):
// the decorations hold their frame while unfocused and repaint once on
// focus, from where they stopped. Nothing is asked of a window in between.
func (s *Shell) watchCalmFocus() {
	if s.panel == nil {
		return
	}
	st := calmFocus(s)
	for _, w := range []*mygo.Window{s.panel, s.console.win, s.lite.win} {
		if w == nil || st.hooked[w] {
			continue
		}
		st.hooked[w] = true
		w.OnFocus(s.syncCalmFocus)
		w.OnBlur(s.syncCalmFocus)
		w.OnClosed(func() { delete(st.hooked, w) })
	}
}

// syncCalmFocus applies the windows' focus to the decorations. A blur is
// read a beat later: focus passing from one Agent Lite window to another
// blurs the first before it focuses the second.
func (s *Shell) syncCalmFocus() {
	if s.isAnyShellWindowFocused() {
		theme.SetMotionActive(true)
		return
	}
	time.AfterFunc(60*time.Millisecond, func() {
		if s.quitting {
			return
		}
		s.onMainNoInv(func() { theme.SetMotionActive(s.isAnyShellWindowFocused()) })
	})
}

// requestShaderTick asks for a decoration's next frame: at the display's
// rate while an Agent Lite window is focused, and none at all while it is
// not. (It was 20fps in the background: a working agent kept the GPU
// awake behind another app for as long as it worked.)
func (s *Shell) requestShaderTick(p *ui.Painter) {
	if s.decorRunning() {
		p.AnimationFrame()
	}
}

// requestLoopTick asks for the next frame of an endless, slow decoration
// (shimmer, breathe) on the shared 30fps wall-clock grid, and none while
// unfocused.
func (s *Shell) requestLoopTick(p *ui.Painter) {
	if s.decorRunning() {
		p.RepaintAfter(theme.LoopNext(p.Now()))
	}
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
		live := s.panel != nil && s.chat.running && !p.ReduceMotion() && p.Accelerated()
		if !live {
			box := ui.Rect{X: r.X + pad, Y: r.Y + pad, W: r.W - 2*pad, H: r.H - 2*pad}
			p.Border(box, accent.Primary.Alpha(0.35), 1.6, radius)
			return
		}
		// The comet rides the paused clock: behind another app it holds its
		// frame (and asks for none), and goes on from there on focus.
		now := p.Now()
		phase := ringPhaseAt(theme.MotionRan(now))
		// Fade once per turn, even when the view is remounted mid-stream.
		t := min(1, max(0, float32(now.Sub(st.turnGlowStart))/float32(220*time.Millisecond)))
		if !s.decorRunning() {
			t = 1
		}
		values.Float(ringPhase, phase).Float(ringStrength, t*(2-t))
		composerRing.Draw(p, r, shader.Options{Values: values})
		s.requestShaderTick(p)
	}
}

// ringPhaseAt is the composer comet's turn (0-1) after it has run for ran:
// 2.5s a revolution.
func ringPhaseAt(ran time.Duration) float32 {
	const rev = 2500 * time.Millisecond
	return float32(ran%rev) / float32(rev)
}

// shimmerRestAlpha is a status label's ink while its shimmer rests
// (unfocused, or motion reduced): the foreground at 45%, as the band's
// base is while it sweeps.
const shimmerRestAlpha = 0.45

// streamStatusLabel keeps the native text's wrapping and accessibility.
// Fill uses the same shaped glyphs (including the Workbench mono face)
// until the label or its available width changes.
//
// The shimmer is monochrome (Agent Lite's .shimmer-text): the foreground ink at
// 45% under a band of the full foreground, never the accent, swept every
// 2s on the shared wall-clock phase and painted on the shared 30fps grid.
// While no Agent Lite window is focused, or with reduced motion, the
// label rests at foreground 45% and asks for no frames.
func (s *Shell) streamStatusLabel(label func() string, font style.Attr, base style.Color) ui.Element {
	if s.panel == nil {
		return ui.Text(label).Style(font, style.TextColor(base))
	}
	fg := shimmerInk(base)
	rest := fg.Alpha(shimmerRestAlpha)
	values := statusShimmer.NewValues().Color(shimmerBase, rest).Color(shimmerShine, fg)
	text := ui.NewMemo(label)
	prev := text.Peek()
	layout := ui.Current().ShapeText(prev, font, 0)
	width := layout.Width
	el := ui.Text(text).Style(font, style.TextColor(style.Transparent)).DrawOver(func(p *ui.Painter, r ui.Rect) {
		v := text.Peek()
		if v == "" || r.W <= 0 || r.H <= 0 {
			return
		}
		if prev != v || width != r.W {
			prev, width = v, r.W
			layout = p.ShapeText(v, font, width+0.5) // tolerate subpixel layout rounding
		}
		if !s.chat.running {
			p.Text(layout, r.X, r.Y, base)
			return
		}
		if !s.canAnimateShader(p) {
			p.Text(layout, r.X, r.Y, rest)
			return
		}
		statusShimmer.Fill(p, r, shader.Options{Values: values.Float(shimmerPhase, theme.ShimmerAt(p.Now()))}, func() {
			p.Text(layout, r.X, r.Y, theme.PureWhite)
		})
		s.requestLoopTick(p)
	})
	theme.RepaintOnMotionChange(el)
	return el
}

// shimmerInk is the foreground a status label shimmers in: the skin's
// ink, or the pill's own foreground on Lite's inverse pill, whose
// contrast is the opposite of the paper's behind it.
func shimmerInk(base style.Color) style.Color {
	if base == theme.InvFg && base != theme.Ink {
		return base
	}
	return theme.Ink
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
