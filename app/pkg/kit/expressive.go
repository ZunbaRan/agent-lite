package kit

import (
	"math"
	"time"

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
func OrganicWashOverlay(c *ui.Context, key any, seed theme.SeedPalette) {
	ui.Box(c.Key(key)).Absolute().Top(-24).Right(-24).Size(168, 148).PassThrough().Draw(func(p *ui.Painter, r ui.Rect) {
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
func CloverIcon(c *ui.Context, key any, seed theme.SeedPalette, icon *ui.SVG, size float32) ui.Element {
	if size <= 0 {
		size = 32
	}
	return ui.Box(c.Key(key)).Size(size, size).Shrink(0).Draw(func(p *ui.Painter, r ui.Rect) {
		p.FillPath(CloverPath(r.X+r.W/2, r.Y+r.H/2, min(r.W, r.H)/2), seed.Container)
	}).Children(func() {
		if icon != nil {
			ui.Icon(c, icon).FontSize(size * 0.48).TextColor(seed.OnContainer).Margin(ui.Auto)
		}
	})
}

// CloverGlyph renders a 4-leaf organic Clover badge containing a short text glyph
// (e.g. "¥", "✓", "Aa") colored with the App's Seed Container / OnContainer tokens.
func CloverGlyph(c *ui.Context, key any, seed theme.SeedPalette, glyph string, size float32) ui.Element {
	if size <= 0 {
		size = 30
	}
	return ui.Box(c.Key(key)).Size(size, size).Shrink(0).Draw(func(p *ui.Painter, r ui.Rect) {
		p.FillPath(CloverPath(r.X+r.W/2, r.Y+r.H/2, min(r.W, r.H)/2), seed.Container)
	}).Children(func() {
		ui.Text(c, glyph).Font(theme.Display).FontSize(size * 0.42).FontWeight(800).
			TextColor(seed.OnContainer).Margin(ui.Auto)
	})
}

// CookieHero renders a 12-lobe Scalloped Cookie interactive hero button (V6
// rule: max 1 per card). When spinning is true, it gently rotates and requests
// animation frames; idle cookies request zero frames.
func CookieHero(c *ui.Context, key any, seed theme.SeedPalette, size float32, label string, spinning bool, now time.Time, inner func()) bool {
	if size <= 0 {
		size = 64
	}
	angle := 0.0
	if spinning {
		angle = math.Mod(float64(now.UnixMilli())/14000.0, 1.0) * 2 * math.Pi
		c.After(33 * time.Millisecond)
	}
	btn := ui.Box(c.Key(key)).Size(size, size).Shrink(0).Cursor(ui.CursorPointer).
		Role(ui.RoleButton).Label(label).TransformOrigin(0.5, 0.5)
	if btn.Pressed() {
		btn.Scale(0.92, 0.92)
	} else if btn.Hovered() {
		btn.Scale(1.06, 1.06)
	}
	btn.Draw(func(p *ui.Painter, r ui.Rect) {
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		rad := min(r.W, r.H) / 2
		// Soft physical drop shadow matching the Cookie silhouette.
		p.FillPath(CookiePath(cx, cy+3, rad, angle), seed.Primary.Alpha(0.24))
		p.FillPath(CookiePath(cx, cy, rad, angle), seed.Primary)
	})
	return btn.Children(func() {
		if inner != nil {
			ui.Column(c).Margin(ui.Auto).AlignItems(ui.Center).Justify(ui.Center).Children(inner)
		}
	}).Clicked()
}

// ConnectedOption is one segment inside an M3 Expressive Connected Button Group.
type ConnectedOption struct {
	ID    string
	Label string
}

// ConnectedGroup renders an M3 Expressive Connected Button Group (Fig 2
// "规则 / 全局 / 直连"): unselected items use soft rounded rectangles while the
// active item morphs into a full pill in seed.Primary.
func ConnectedGroup(c *ui.Context, key any, seed theme.SeedPalette, opts []ConnectedOption, activeID string, onSelect func(string)) {
	ui.Row(c.Key(key)).Gap(4).FillWidth().Children(func() {
		for _, o := range opts {
			o := o
			active := o.ID == activeID
			b := ui.Box(c.Key(o.ID)).Padding(6.5, 10).Cursor(ui.CursorPointer).
				Role(ui.RoleButton).Label(o.Label).Basis(0).MinWidth(0)
			if active {
				b.Grow(1.22).Radius(999).Background(seed.Primary)
			} else {
				b.Grow(1).Radius(10).Background(theme.Paper2)
				if b.Hovered() {
					b.Background(theme.Paper3)
				}
			}
			if b.Children(func() {
				fg := theme.Ink2
				if active {
					fg = seed.OnPrimary
				}
				ui.Text(c, o.Label).FontSize(11.5).FontWeight(650).TextColor(fg).SingleLine().Margin(ui.Auto)
			}).Clicked() && onSelect != nil {
				onSelect(o.ID)
			}
		}
	})
}

// WavyProgress draws an M3 Expressive sine-wave progress indicator (Fig 3).
// When flowing is true, the wave gently translates and requests animation frames;
// idle bars request zero frames.
func WavyProgress(c *ui.Context, key any, seed theme.SeedPalette, progress float32, flowing bool, now time.Time) {
	if progress < 0 {
		progress = 0
	}
	if progress > 1 {
		progress = 1
	}
	phase := 0.0
	if flowing {
		phase = math.Mod(float64(now.UnixMilli())/650.0, 2*math.Pi)
		c.After(33 * time.Millisecond)
	}
	ui.Box(c.Key(key)).Height(14).FillWidth().Draw(func(p *ui.Painter, r ui.Rect) {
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
func SparklineKPI(c *ui.Context, key any, seed theme.SeedPalette, label, value, suffix, meta string, points []float32) {
	ui.Column(c.Key(key)).Grow(1).Basis(0).MinWidth(0).Padding(10, 12).Gap(3).
		Radius(16).Background(theme.Paper2).ClipX().ClipY().Draw(func(p *ui.Painter, r ui.Rect) {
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
		ui.Text(c, label).FontSize(10.5).FontWeight(650).TextColor(theme.Ink2).SingleLine()
		ui.Row(c).AlignItems(ui.Baseline).Gap(2).Children(func() {
			ui.Text(c, value).Font(theme.Display).FontSize(20).FontWeight(800).
				LetterSpacing(-0.5).FontFeatures("tnum").TextColor(theme.Ink).SingleLine()
			if suffix != "" {
				ui.Text(c, suffix).FontSize(11).FontWeight(700).TextColor(theme.Ink2).SingleLine()
			}
		})
		if meta != "" {
			ui.Text(c, meta).FontSize(10).TextColor(theme.Ink3).SingleLine()
		}
	})
}

// SeedPill renders a soft pill tinted with the App's Seed Container/OnContainer.
func SeedPill(c *ui.Context, text string, seed theme.SeedPalette) ui.Element {
	return ui.Text(c, text).FontSize(10.5).FontWeight(700).TextColor(seed.OnContainer).
		Background(seed.Container).Radius(999).Padding(2, 8).SingleLine()
}
