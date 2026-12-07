package kit

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// Seed resolves the active skin's V6 Material 3 Expressive SeedPalette for an
// app ID, fragment ID, or seed/legacy tone name.
func Seed(name string) theme.SeedPalette { return theme.Seed(name) }

// CloverPath builds a smooth 4-leaf organic Clover vector path (Fig 2 identity badge).
func CloverPath(cx, cy, r float32) *ui.Path {
	var p ui.Path
	const steps = 64
	for i := 0; i <= steps; i++ {
		t := float64(i) / steps * 2 * math.Pi
		rad := float64(r) * (0.85 + 0.13*math.Cos(4*(t-math.Pi/4)))
		x := cx + float32(rad*math.Cos(t))
		y := cy + float32(rad*math.Sin(t))
		if i == 0 {
			p.MoveTo(x, y)
		} else {
			p.LineTo(x, y)
		}
	}
	p.Close()
	return &p
}

// CookiePath builds a smooth 12-lobe Scalloped Cookie vector path (Fig 1 & Fig 2 hero badge).
func CookiePath(cx, cy, r float32, angleRad float64) *ui.Path {
	var p ui.Path
	const steps = 120
	for i := 0; i <= steps; i++ {
		t := float64(i) / steps * 2 * math.Pi
		rad := float64(r) * (0.88 + 0.088*math.Cos(12*(t-angleRad)))
		x := cx + float32(rad*math.Cos(t))
		y := cy + float32(rad*math.Sin(t))
		if i == 0 {
			p.MoveTo(x, y)
		} else {
			p.LineTo(x, y)
		}
	}
	p.Close()
	return &p
}

// SoftBlossomPath builds a gentle, pillowy 6-lobe rounded blossom path for
// small spinning indicators (like the active Floating Ball) so rotation feels
// soft and organic rather than spiky.
func SoftBlossomPath(cx, cy, r float32, angleRad float64) *ui.Path {
	var p ui.Path
	const steps = 96
	for i := 0; i <= steps; i++ {
		t := float64(i) / steps * 2 * math.Pi
		rad := float64(r) * (0.91 + 0.068*math.Cos(6*(t-angleRad)))
		x := cx + float32(rad*math.Cos(t))
		y := cy + float32(rad*math.Sin(t))
		if i == 0 {
			p.MoveTo(x, y)
		} else {
			p.LineTo(x, y)
		}
	}
	p.Close()
	return &p
}

// OrganicWashOverlay draws an optional, Hero-only subtle organic liquid blob in
// the top-right corner of a card (V6 rule: use ONLY on Hero/Cookie anchor cards,
// never on plain lists, editors, sidecars, or chat panels).
func OrganicWashOverlay(key any, seed theme.SeedPalette) {
	ui.Box().Key(key).Style(s.Position(s.Absolute), s.Top(-24), s.Right(-24), s.Width(168), s.Height(148)).PassThrough(true).Draw(func(p *ui.Painter, r ui.Rect) {
		var path ui.Path
		cx := r.X + r.W*0.56
		cy := r.Y + r.H*0.44
		rx := r.W * 0.48
		ry := r.H * 0.46
		const steps = 64
		for i := 0; i <= steps; i++ {
			t := float64(i) / steps * 2 * math.Pi
			wobble := 1.0 + 0.08*math.Cos(3*t+0.5) + 0.05*math.Sin(2*t-0.3)
			x := cx + float32(float64(rx)*wobble*math.Cos(t))
			y := cy + float32(float64(ry)*wobble*math.Sin(t))
			if i == 0 {
				path.MoveTo(x, y)
			} else {
				path.LineTo(x, y)
			}
		}
		path.Close()
		p.FillPath(&path, seed.Wash)
	})
}

// CloverIcon renders a 4-leaf organic Clover badge containing an *ui.SVG icon
// colored with the App's Seed Container / OnContainer tokens.
func CloverIcon(key any, seed theme.SeedPalette, icon *ui.SVG, size float32) ui.Element {
	if size <= 0 {
		size = 32
	}
	return ui.Box().Key(key).Style(s.Width(size), s.Height(size), s.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		p.FillPath(CloverPath(r.X+r.W/2, r.Y+r.H/2, min(r.W, r.H)/2), seed.Container)
	}).Children(func() {
		if icon != nil {
			ui.Icon(icon).Style(s.FontSize(size*0.48), s.TextColor(seed.OnContainer), s.Margin(s.AutoMargin))
		}
	})
}

// CloverGlyph renders a 4-leaf organic Clover badge containing a short text glyph
// (e.g. "¥", "✓", "Aa") colored with the App's Seed Container / OnContainer tokens.
func CloverGlyph(key any, seed theme.SeedPalette, glyph string, size float32) ui.Element {
	if size <= 0 {
		size = 30
	}
	return ui.Box().Key(key).Style(s.Width(size), s.Height(size), s.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		p.FillPath(CloverPath(r.X+r.W/2, r.Y+r.H/2, min(r.W, r.H)/2), seed.Container)
	}).Children(func() {
		ui.Text(glyph).Style(s.Font(theme.Display), s.FontSize(size*0.42), s.FontWeight(800), s.TextColor(seed.OnContainer), s.Margin(s.AutoMargin))
	})
}

// CookieHero renders a 12-lobe Scalloped Cookie interactive hero button (V6
// rule: max 1 per card). When spinning is true, it gently rotates via painter
// repaints; idle cookies request zero frames. Chain .OnClick(fn) to handle clicks.
func CookieHero(key any, seed theme.SeedPalette, size float32, label string, spinning bool, _ time.Time, inner func()) ui.Element {
	if size <= 0 {
		size = 64
	}
	btn := ui.Box().Key(key).Style(
		s.Width(size), s.Height(size), s.NoShrink(true), s.Cursor(s.CursorPointer),
		s.Origin(0.5, 0.5),
		s.Hover(s.Scale(1.06)),
		s.Pressed(s.Scale(0.92)),
		ui.Animate(&ui.Transition{Pose: true}),
	).Role(ui.RoleButton).Label(label)
	btn.Draw(func(p *ui.Painter, r ui.Rect) {
		angle := 0.0
		if spinning {
			angle = math.Mod(float64(p.Now().UnixMilli())/14000.0, 1.0) * 2 * math.Pi
			p.RepaintAfter(33 * time.Millisecond)
		}
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		rad := min(r.W, r.H) / 2
		// Soft physical drop shadow matching the Cookie silhouette.
		p.FillPath(CookiePath(cx, cy+3, rad, angle), seed.Primary.Alpha(0.24))
		p.FillPath(CookiePath(cx, cy, rad, angle), seed.Primary)
	})
	return btn.Children(func() {
		if inner != nil {
			ui.Column().Style(s.Margin(s.AutoMargin), s.Align(s.Center), s.Justify(s.Center)).Children(inner)
		}
	})
}

// ConnectedOption is one segment inside an M3 Expressive Connected Button Group.
type ConnectedOption struct {
	ID    string
	Label string
}

// ConnectedGroup renders an M3 Expressive Connected Button Group (Fig 2
// "规则 / 全局 / 直连"): unselected items use soft rounded rectangles while the
// active item morphs into a full pill in seed.Primary.
func ConnectedGroup(key any, seed theme.SeedPalette, opts []ConnectedOption, activeID string, onSelect func(string)) {
	ui.Row().Key(key).Style(s.Gap(4), s.Width(s.Fill)).Children(func() {
		for _, o := range opts {
			o := o
			active := o.ID == activeID
			st := s.Of(s.Padding(6.5, 10), s.Cursor(s.CursorPointer), s.Basis(0), s.MinWidth(0))
			if active {
				st = s.Of(st, s.Grow(1.22), s.Radius(999), s.Background(seed.Primary))
			} else {
				st = s.Of(st, s.Grow(1), s.Radius(10), s.Background(theme.Paper2), s.Hover(s.Background(theme.Paper3)))
			}
			b := ui.Box().Key(o.ID).Style(st).Role(ui.RoleButton).Label(o.Label).Children(func() {
				fg := theme.Ink2
				if active {
					fg = seed.OnPrimary
				}
				ui.Text(o.Label).Style(s.FontSize(11.5), s.FontWeight(650), s.TextColor(fg), s.SingleLine(true), s.Margin(s.AutoMargin))
			})
			if onSelect != nil {
				b.OnClick(func() { onSelect(o.ID) })
			}
		}
	})
}

// WavyProgress draws an M3 Expressive sine-wave progress indicator (Fig 3).
// When flowing is true, the wave gently translates via painter repaints;
// idle bars request zero frames.
func WavyProgress(key any, seed theme.SeedPalette, progress float32, flowing bool, _ time.Time) {
	if progress < 0 {
		progress = 0
	}
	if progress > 1 {
		progress = 1
	}
	ui.Box().Key(key).Style(s.Height(14), s.Width(s.Fill)).Draw(func(p *ui.Painter, r ui.Rect) {
		phase := 0.0
		if flowing {
			phase = math.Mod(float64(p.Now().UnixMilli())/650.0, 2*math.Pi)
			p.RepaintAfter(33 * time.Millisecond)
		}
		cy := r.Y + r.H/2
		x0 := r.X + 2
		x1 := r.X + r.W - 2
		if x1 <= x0 {
			return
		}
		split := x0 + (x1-x0)*progress
		if split < x1 {
			p.Line(split, cy, x1, cy, 2.4, theme.Line)
		}
		if split <= x0+2 {
			return
		}
		var wave ui.Path
		const amp = 3.2
		const freq = 0.42
		step := float32(2.0)
		first := true
		for x := x0; x <= split; x += step {
			y := cy + float32(amp*math.Sin(float64(x-x0)*freq-phase))
			if first {
				wave.MoveTo(x, y)
				first = false
			} else {
				wave.LineTo(x, y)
			}
		}
		p.StrokePath(&wave, 2.5, seed.Primary)
	})
}

// SparklineKPI renders a Fig 2-inspired KPI sub-card with bold tabular numerals
// and a soft bottom-right area sparkline curve derived from seed.
func SparklineKPI(key any, seed theme.SeedPalette, label, value, suffix, meta string, points []float32) {
	ui.Column().Key(key).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Padding(10, 12), s.Gap(3), s.Radius(16), s.Background(theme.Paper2), s.Overflow(s.ClipY)).Draw(func(p *ui.Painter, r ui.Rect) {
		if len(points) < 2 {
			return
		}
		minV, maxV := points[0], points[0]
		for _, v := range points[1:] {
			if v < minV {
				minV = v
			}
			if v > maxV {
				maxV = v
			}
		}
		span := maxV - minV
		if span < 0.001 {
			span = 1
		}
		w := r.W * 0.70
		x0 := r.X + r.W - w
		h := r.H * 0.48
		yBottom := r.Y + r.H + 1

		var area, stroke ui.Path
		for i, v := range points {
			t := float32(i) / float32(len(points)-1)
			x := x0 + t*w
			norm := (v - minV) / span
			y := yBottom - 4 - norm*(h-8)
			if i == 0 {
				area.MoveTo(x, yBottom)
				area.LineTo(x, y)
				stroke.MoveTo(x, y)
			} else {
				area.LineTo(x, y)
				stroke.LineTo(x, y)
			}
			if i == len(points)-1 {
				area.LineTo(x, yBottom)
				area.Close()
			}
		}
		p.FillPath(&area, seed.Spark)
		p.StrokePath(&stroke, 2.0, seed.Primary)
	}).Children(func() {
		ui.Text(label).Style(s.FontSize(10.5), s.FontWeight(650), s.TextColor(theme.Ink2), s.SingleLine(true))
		ui.Row().Style(s.Align(s.Baseline), s.Gap(2)).Children(func() {
			ui.Text(value).Style(s.Font(theme.Display), s.FontSize(20), s.FontWeight(800), s.LetterSpacing(-0.5), s.FontFeatures("tnum"), s.TextColor(theme.Ink), s.SingleLine(true))
			if suffix != "" {
				ui.Text(suffix).Style(s.FontSize(11), s.FontWeight(700), s.TextColor(theme.Ink2), s.SingleLine(true))
			}
		})
		if meta != "" {
			ui.Text(meta).Style(s.FontSize(10), s.TextColor(theme.Ink3), s.SingleLine(true))
		}
	})
}

// SeedPill renders a soft pill tinted with the App's Seed Container/OnContainer.
func SeedPill(text string, seed theme.SeedPalette) ui.Element {
	return ui.Text(text).Style(s.FontSize(10.5), s.FontWeight(700), s.TextColor(seed.OnContainer), s.Background(seed.Container), s.Radius(999), s.Padding(2, 8), s.SingleLine(true))
}
