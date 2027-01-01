package shell

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
	"agentlite/internal/uilab"
)

// ==================== 1. <Plot> 2D FUNCTION & SERIES CHART ====================

func (s *Shell) renderReadexPlot2D(
	nodeKey string,
	initial uilab.EvalPlot,
	inst *uilab.LabInstance,
	revSig *ui.Signal[uint64],
) {
	lk := curLook()
	curPlot := initial
	plotTitle := initial.Title

	canvasH := float32(210)
	if initial.Height >= 120 && initial.Height <= 520 {
		canvasH = float32(initial.Height)
	}

	ui.Column().Key(nodeKey).Style(
		style.Width(style.Fill), style.Padding(10, 12), style.Radius(lk.RInner), style.Gap(6),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
	).Children(func() {
		if plotTitle != "" {
			ui.Text(plotTitle).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
		}
		canvas := ui.Box().Key(nodeKey+"-cv").Style(style.Width(style.Fill), style.Height(canvasH))
		canvas.Draw(func(p *ui.Painter, r ui.Rect) {
			defer func() { _ = recover() }()
			drawReadexPlot2DPainter(s, p, r, curPlot)
		})
		ui.Effect(func() {
			_ = revSig.Get()
			if ev := inst.Evaluate(); ev != nil {
				matched := false
				for _, cand := range ev.Plots {
					if cand.Offset == initial.Offset {
						curPlot = cand
						matched = true
						break
					}
				}
				if !matched {
					for _, cand := range ev.Plots {
						if cand.Title == plotTitle || len(ev.Plots) == 1 {
							curPlot = cand
							break
						}
					}
				}
			}
			if canvas.Valid() {
				canvas.Repaint()
			}
		})
	})
}

func drawReadexPlot2DPainter(s *Shell, p *ui.Painter, r ui.Rect, pl uilab.EvalPlot) {
	if p == nil || r.W < 40 || r.H < 40 {
		return
	}
	hasLegend := false
	for _, cv := range pl.Curves {
		if strings.TrimSpace(cv.Label) != "" {
			hasLegend = true
			break
		}
	}
	if !hasLegend {
		for _, bs := range pl.Bars {
			if strings.TrimSpace(bs.Label) != "" {
				hasLegend = true
				break
			}
		}
	}
	padL, padR, padT, padB := float32(50), float32(14), float32(12), float32(24)
	if hasLegend || pl.YLabel != "" {
		padT = 24
	}
	if pl.XLabel != "" {
		padB = 34
	}
	area := ui.Rect{X: r.X + padL, Y: r.Y + padT, W: r.W - padL - padR, H: r.H - padT - padB}
	if area.W <= 10 || area.H <= 10 {
		return
	}

	gridCol := theme.Line
	axisLblSt := style.Of(style.Font(mono), style.FontSize(10))
	isLog := strings.EqualFold(pl.Scale, "log") && pl.YMin > 0 && pl.YMax > pl.YMin
	ySpan := math.Abs(pl.YMax - pl.YMin)
	xSpan := math.Abs(pl.XMax - pl.XMin)

	// Gridlines & Y/X tick labels (4 steps)
	for i := 0; i <= 4; i++ {
		frac := float32(i) / 4.0
		gy := area.Y + area.H*(1-frac)
		p.Line(area.X, gy, area.X+area.W, gy, 1, gridCol)
		var yv float64
		if isLog {
			lMin, lMax := math.Log10(pl.YMin), math.Log10(pl.YMax)
			yv = math.Pow(10, lMin+(lMax-lMin)*float64(frac))
		} else {
			yv = pl.YMin + (pl.YMax-pl.YMin)*float64(frac)
			if ySpan > 0 && math.Abs(yv) <= 1e-4*ySpan {
				yv = 0
			}
		}
		if lay := p.ShapeText(compactAxisNum(yv), axisLblSt, 0); lay != nil {
			p.Text(lay, r.X+max(0, padL-6-lay.Width), gy-6, theme.Ink3)
		}

		gx := area.X + area.W*frac
		xv := pl.XMin + (pl.XMax-pl.XMin)*float64(frac)
		if xSpan > 0 && math.Abs(xv) <= 1e-4*xSpan {
			xv = 0
		}
		if i == 0 || i == 2 || i == 4 {
			if lay := p.ShapeText(compactAxisNum(xv), axisLblSt, 0); lay != nil {
				p.Text(lay, gx-lay.Width*0.5, area.Y+area.H+5, theme.Ink3)
			}
		}
	}
	if pl.YLabel != "" {
		if lay := p.ShapeText(pl.YLabel, axisLblSt, 0); lay != nil {
			p.Text(lay, area.X, r.Y+2, theme.Ink3)
		}
	}
	if pl.XLabel != "" {
		if lay := p.ShapeText(pl.XLabel, axisLblSt, 0); lay != nil {
			p.Text(lay, area.X+(area.W-lay.Width)*0.5, area.Y+area.H+18, theme.Ink3)
		}
	}
	if hasLegend {
		lx := area.X + area.W
		for ci := len(pl.Curves) - 1; ci >= 0; ci-- {
			lbl := strings.TrimSpace(pl.Curves[ci].Label)
			if lbl == "" {
				continue
			}
			col := readexSeriesColor(s, pl.Curves[ci].Tone, ci)
			if lay := p.ShapeText(lbl, axisLblSt, 0); lay != nil {
				lx -= lay.Width
				if lx < area.X+40 {
					break
				}
				p.Text(lay, lx, r.Y+2, col)
				lx -= 14
				p.Line(lx, r.Y+8, lx+10, r.Y+8, 2.1, col)
				lx -= 10
			}
		}
	}

	// Zero baseline highlight if 0 lies within (YMin, YMax)
	if pl.YMin < 0 && pl.YMax > 0 {
		zy := area.Y + area.H*float32(1-(0-pl.YMin)/(pl.YMax-pl.YMin))
		p.Line(area.X, zy, area.X+area.W, zy, 1.2, theme.Outline)
	}

	mapXY := func(x, y float64) (float32, float32) {
		fx := (x - pl.XMin) / max(1e-12, pl.XMax-pl.XMin)
		var fy float64
		if strings.EqualFold(pl.Scale, "log") && pl.YMin > 0 && pl.YMax > pl.YMin && y > 0 {
			fy = (math.Log10(y) - math.Log10(pl.YMin)) / max(1e-12, math.Log10(pl.YMax)-math.Log10(pl.YMin))
		} else {
			fy = (y - pl.YMin) / max(1e-12, pl.YMax-pl.YMin)
		}
		return area.X + float32(fx)*area.W, area.Y + float32(1-fy)*area.H
	}

	p.Clip(area, 0, func() {
		// Bars
		for _, bs := range pl.Bars {
			n := len(bs.Items)
			if n == 0 {
				continue
			}
			col := readexSeriesColor(s, bs.Tone, 0)
			bandW := area.W / float32(n)
			barW := max(6, bandW*0.58)
			_, yZero := mapXY(pl.XMin, max(0, pl.YMin))
			if pl.YMax < 0 {
				_, yZero = mapXY(pl.XMin, pl.YMax)
			}
			for idx, it := range bs.Items {
				if !it.Valid {
					continue
				}
				cx := area.X + (float32(idx)+0.5)*bandW
				_, yVal := mapXY(pl.XMin, it.Value)
				top := min(yZero, yVal)
				h := max(2, float32(math.Abs(float64(yZero-yVal))))
				p.Fill(ui.Rect{X: cx - barW*0.5, Y: top, W: barW, H: h}, col, 4)
			}
		}

		// Curves
		for ci, cv := range pl.Curves {
			col := readexSeriesColor(s, cv.Tone, ci)
			var seg [][2]float32
			flush := func() {
				if len(seg) >= 2 {
					if cv.Dashed {
						drawDashedPolyline2D(p, seg, 1.8, col)
					} else {
						p.StrokePolyline(seg, 2.1, col)
					}
				}
				seg = seg[:0]
			}
			for _, sm := range cv.Points {
				if !sm.Valid {
					flush()
					continue
				}
				px, py := mapXY(sm.X, sm.Y)
				seg = append(seg, [2]float32{px, py})
			}
			flush()
		}

		// Points
		for pi, pt := range pl.Points {
			if !pt.Valid {
				continue
			}
			col := readexSeriesColor(s, pt.Tone, pi)
			px, py := mapXY(pt.X, pt.Y)
			var dot ui.Path
			dot.Circle(px, py, 4.2)
			p.FillPath(&dot, col)
			if pt.Label != "" {
				if lay := p.ShapeText(pt.Label, axisLblSt, 120); lay != nil {
					p.Text(lay, px+6, py-7, col)
				}
			}
		}
	})
}

// ==================== 2. <Diagram> 2D VECTOR / RAY / LINKAGE CANVAS ====================

func (s *Shell) renderReadexDiagram2D(
	nodeKey string,
	initial uilab.EvalDiagram,
	inst *uilab.LabInstance,
	revSig *ui.Signal[uint64],
) {
	lk := curLook()
	curDiag := initial
	diagTitle := initial.Title

	canvasH := float32(236)
	if initial.Height >= 120 && initial.Height <= 560 {
		canvasH = float32(initial.Height)
	}

	ui.Column().Key(nodeKey).Style(
		style.Width(style.Fill), style.Padding(10, 12), style.Radius(lk.RInner), style.Gap(6),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
	).Children(func() {
		if diagTitle != "" {
			ui.Text(diagTitle).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
		}
		canvas := ui.Box().Key(nodeKey+"-dg").Style(style.Width(style.Fill), style.Height(canvasH))
		canvas.Draw(func(p *ui.Painter, r ui.Rect) {
			defer func() { _ = recover() }()
			drawReadexDiagram2DPainter(s, p, r, curDiag)
		})
		ui.Effect(func() {
			_ = revSig.Get()
			if ev := inst.Evaluate(); ev != nil {
				matched := false
				for _, cand := range ev.Diagrams {
					if cand.Offset == initial.Offset {
						curDiag = cand
						matched = true
						break
					}
				}
				if !matched {
					for _, cand := range ev.Diagrams {
						if cand.Title == diagTitle || len(ev.Diagrams) == 1 {
							curDiag = cand
							break
						}
					}
				}
			}
			if canvas.Valid() {
				canvas.Repaint()
			}
		})
	})
}

func drawReadexDiagram2DPainter(s *Shell, p *ui.Painter, r ui.Rect, dg uilab.EvalDiagram) {
	if p == nil || r.W < 24 || r.H < 24 {
		return
	}
	p.Fill(r, theme.SurfaceLow, 10)

	pad := float32(10)
	inner := ui.Rect{X: r.X + pad, Y: r.Y + pad, W: r.W - 2*pad, H: r.H - 2*pad}
	spanX := max(1e-9, dg.XRange[1]-dg.XRange[0])
	spanY := max(1e-9, dg.YRange[1]-dg.YRange[0])

	// Isotropic scale so geometric circles, rays, and refraction angles stay angle-true!
	scale := min(inner.W/float32(spanX), inner.H/float32(spanY))
	ox := inner.X + (inner.W-float32(spanX)*scale)*0.5
	oy := inner.Y + (inner.H-float32(spanY)*scale)*0.5

	toScreen := func(wx, wy float64) (float32, float32) {
		sx := ox + float32(wx-dg.XRange[0])*scale
		sy := oy + float32(dg.YRange[1]-wy)*scale
		return sx, sy
	}

	lblSt := style.Of(style.FontSize(10.5), style.FontWeight(600))

	p.Clip(r, 10, func() {
		for idx, pr := range dg.Primitives {
			if !pr.Valid {
				continue
			}
			col := readexDiagramColor(s, pr.Tone, pr.Muted, idx)
			sw := float32(1.8)
			if pr.Width > 0 {
				sw = float32(math.Max(0.8, math.Min(6, pr.Width)))
			}

			switch pr.Kind {
			case uilab.DiagramRect:
				x0, yTop := toScreen(pr.X, pr.Y+pr.H)
				x1, yBot := toScreen(pr.X+pr.W, pr.Y)
				rx := min(x0, x1)
				ry := min(yTop, yBot)
				rw := float32(math.Abs(float64(x1 - x0)))
				rh := float32(math.Abs(float64(yBot - yTop)))
				fillCol := col.Alpha(0.14)
				if strings.Contains(strings.ToLower(pr.Tone), "soft") {
					fillCol = s.consoleAccent().Container.Alpha(0.55)
				}
				p.Fill(ui.Rect{X: rx, Y: ry, W: rw, H: rh}, fillCol, 4)
				if pr.Text != "" {
					if lay := p.ShapeText(pr.Text, lblSt, rw-8); lay != nil {
						p.Text(lay, rx+6, ry+6, theme.Ink3)
					}
				}

			case uilab.DiagramLine:
				x1, y1 := toScreen(pr.X1, pr.Y1)
				x2, y2 := toScreen(pr.X2, pr.Y2)
				if pr.Dashed {
					drawDashedPolyline2D(p, [][2]float32{{x1, y1}, {x2, y2}}, sw, col)
				} else {
					p.StrokePolyline([][2]float32{{x1, y1}, {x2, y2}}, sw, col)
				}

			case uilab.DiagramArrow:
				x1, y1 := toScreen(pr.X1, pr.Y1)
				x2, y2 := toScreen(pr.X2, pr.Y2)
				drawVectorArrow2D(p, x1, y1, x2, y2, sw+0.3, col, pr.Dashed)
				if pr.Text != "" {
					if lay := p.ShapeText(pr.Text, lblSt, 150); lay != nil {
						mx := x1*0.5 + x2*0.5
						if x2 > x1 && x1 < inner.X+inner.W*0.5 && x2 <= inner.X+inner.W*0.52 {
							mx -= lay.Width * 0.75
						} else {
							mx += 6
						}
						my := y1*0.5 + y2*0.5 - 15
						mx = max(inner.X+2, min(mx, inner.X+inner.W-lay.Width-4))
						my = max(inner.Y+2, min(my, inner.Y+inner.H-lay.Height-2))
						p.Text(lay, mx, my, col)
					}
				}

			case uilab.DiagramCircle:
				cx, cy := toScreen(pr.CX, pr.CY)
				rad := float32(math.Abs(pr.R)) * scale
				if rad < 1.5 {
					rad = 3.5
				}
				var cp ui.Path
				cp.Circle(cx, cy, rad)
				if !pr.HasFill || pr.Fill {
					fillA := float32(0.16)
					if rad <= 6 {
						fillA = 1.0
					}
					p.FillPath(&cp, col.Alpha(fillA))
				}
				p.StrokePath(&cp, sw, col)
				if pr.Text != "" {
					if lay := p.ShapeText(pr.Text, lblSt, 140); lay != nil {
						p.Text(lay, cx+rad+5, cy-7, col)
					}
				}

			case uilab.DiagramArc:
				cx, cy := toScreen(pr.CX, pr.CY)
				rad := float32(math.Abs(pr.R)) * scale
				const steps = 28
				pts := make([][2]float32, 0, steps+1)
				for k := 0; k <= steps; k++ {
					deg := pr.StartDeg + (pr.EndDeg-pr.StartDeg)*float64(k)/steps
					ang := deg * math.Pi / 180.0
					pts = append(pts, [2]float32{
						cx + rad*float32(math.Cos(ang)),
						cy - rad*float32(math.Sin(ang)),
					})
				}
				p.StrokePolyline(pts, sw, col)
				if pr.Text != "" && len(pts) > 0 {
					mid := pts[len(pts)/2]
					if lay := p.ShapeText(pr.Text, lblSt, 120); lay != nil {
						p.Text(lay, mid[0]+4, mid[1]-8, col)
					}
				}

			case uilab.DiagramPolygon:
				if len(pr.Points) >= 3 {
					var poly ui.Path
					for k, pt := range pr.Points {
						sx, sy := toScreen(pt[0], pt[1])
						if k == 0 {
							poly.MoveTo(sx, sy)
						} else {
							poly.LineTo(sx, sy)
						}
					}
					poly.Close()
					p.FillPath(&poly, col.Alpha(0.16))
					p.StrokePath(&poly, sw, col)
				}

			case uilab.DiagramLabel:
				if pr.Text != "" {
					sx, sy := toScreen(pr.X, pr.Y)
					if lay := p.ShapeText(pr.Text, lblSt, 200); lay != nil {
						p.Text(lay, sx, sy-7, col)
					}
				}
			}
		}
	})
}

// ==================== 3. <Scene3D> INTERACTIVE 3D PARAMETRIC MANIFOLD ====================

type dragOrbitTracker struct {
	dragging bool
	startX   float32
	startY   float32
	startAz  float64
	startEl  float64
}

func (s *Shell) renderReadexScene3D(
	nodeKey string,
	initial uilab.EvalScene3D,
	inst *uilab.LabInstance,
	revSig *ui.Signal[uint64],
	onChanged func(markDirty bool),
) {
	lk := curLook()
	curScene := initial
	sceneTitle := initial.Title
	tracker := &dragOrbitTracker{}

	canvasH := float32(236)
	if initial.Height >= 140 && initial.Height <= 560 {
		canvasH = float32(initial.Height)
	}

	ui.Column().Key(nodeKey).Style(
		style.Width(style.Fill), style.Padding(10, 12), style.Radius(lk.RInner), style.Gap(6),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
			if sceneTitle != "" {
				ui.Text(sceneTitle).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true)).TooltipTruncated()
			} else {
				ui.Spacer()
			}
			ui.Text(s.tr("按住拖动旋转", "Drag to rotate")).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
		})

		canvas := ui.Box().Key(nodeKey+"-s3d").Style(
			style.Width(style.Fill), style.Height(canvasH), style.Cursor(style.CursorGrab),
		)
		canvas.OnPointer(func(ev ui.PointerEvent) {
			readexSafeCall(func() {
				switch ev.Kind {
				case ui.PointerPress:
					if ev.Button == 0 {
						az, el := inst.Orbit()
						tracker.dragging = true
						tracker.startX = ev.Window.X
						tracker.startY = ev.Window.Y
						tracker.startAz = az
						tracker.startEl = el
					}
				case ui.PointerMove:
					if tracker.dragging {
						dx := float64(ev.Window.X - tracker.startX)
						dy := float64(ev.Window.Y - tracker.startY)
						nextAz := tracker.startAz - dx*0.55
						nextEl := math.Max(-85, math.Min(85, tracker.startEl+dy*0.48))
						inst.SetOrbit(nextAz, nextEl)
						onChanged(false)
					}
				case ui.PointerRelease, ui.PointerCancel:
					tracker.dragging = false
				}
			})
		})
		canvas.Draw(func(p *ui.Painter, r ui.Rect) {
			defer func() { _ = recover() }()
			drawReadexScene3DPainter(s, p, r, curScene)
		})
		ui.Effect(func() {
			_ = revSig.Get()
			if ev := inst.Evaluate(); ev != nil {
				matched := false
				for _, cand := range ev.Scenes3D {
					if cand.Offset == initial.Offset {
						curScene = cand
						matched = true
						break
					}
				}
				if !matched {
					for _, cand := range ev.Scenes3D {
						if cand.Title == sceneTitle || len(ev.Scenes3D) == 1 {
							curScene = cand
							break
						}
					}
				}
			}
			if canvas.Valid() {
				canvas.Repaint()
			}
		})
	})
}

type quad3D struct {
	pts   [4][2]float32
	depth float64
	shade float32
	col   style.Color
	wire  bool
}

func drawReadexScene3DPainter(s *Shell, p *ui.Painter, r ui.Rect, sc uilab.EvalScene3D) {
	if p == nil || r.W < 30 || r.H < 30 {
		return
	}
	p.Fill(r, theme.SurfaceLow, 10)

	az := sc.Azimuth * math.Pi / 180.0
	el := sc.Elevation * math.Pi / 180.0
	cosAz, sinAz := math.Cos(az), math.Sin(az)
	cosEl, sinEl := math.Cos(el), math.Sin(el)

	// Bounding sphere auto-fit across all 3D vertices
	maxR := 1.0
	consider := func(x, y, z float64, ok bool) {
		if !ok {
			return
		}
		d := math.Sqrt(x*x + y*y + z*z)
		if d > maxR && !math.IsNaN(d) && !math.IsInf(d, 0) {
			maxR = d
		}
	}
	for _, m := range sc.Meshes {
		for _, v := range m.Vertices {
			consider(v.X, v.Y, v.Z, v.Valid)
		}
	}
	for _, c := range sc.Curves {
		for _, v := range c.Points {
			consider(v.X, v.Y, v.Z, v.Valid)
		}
	}
	for _, pt := range sc.Points {
		consider(pt.X, pt.Y, pt.Z, pt.Valid)
	}
	for _, ar := range sc.Arrows {
		consider(ar.X1, ar.Y1, ar.Z1, ar.Valid)
		consider(ar.X2, ar.Y2, ar.Z2, ar.Valid)
	}

	cx := r.X + r.W*0.5
	cy := r.Y + r.H*0.54
	scale := min(r.W, r.H) * 0.39 / float32(maxR)

	// Standard Z-up scientific camera projection (X forward-right, Y right-back, Z vertical up!)
	project := func(x, y, z float64) (sx, sy float32, depth float64) {
		// Rotate around Z by azimuth
		rx := -x*sinAz + y*cosAz
		ry := x*cosAz + y*sinAz
		rz := z
		// Tilt by elevation (vz = pos · (Right × Up) is positive toward camera)
		vy := rz*cosEl - ry*sinEl
		vz := rz*sinEl + ry*cosEl
		persp := 1.0 / math.Max(0.25, 1.0-0.14*(vz/maxR))
		sx = cx + float32(rx*persp)*scale
		sy = cy - float32(vy*persp)*scale
		return sx, sy, vz
	}

	lblSt := style.Of(style.Font(mono), style.FontSize(10), style.FontWeight(600))

	p.Clip(r, 10, func() {
		// 1. Subtle X / Y / Z reference axes
		axisLen := maxR * 1.12
		ox, oy, _ := project(0, 0, 0)
		for _, ax := range []struct {
			x, y, z float64
			lbl     string
		}{
			{axisLen, 0, 0, "x"},
			{0, axisLen, 0, "y"},
			{0, 0, axisLen, "z"},
		} {
			ex, ey, _ := project(ax.x, ax.y, ax.z)
			drawDashedPolyline2D(p, [][2]float32{{ox, oy}, {ex, ey}}, 1.0, theme.Outline)
			if lay := p.ShapeText(ax.lbl, lblSt, 24); lay != nil {
				p.Text(lay, ex+3, ey-6, theme.Ink3)
			}
		}

		// 2. Collect and depth-sort 3D surface quads (back-to-front Painter's algorithm)
		var quads []quad3D
		for mi, m := range sc.Meshes {
			if m.Rows < 2 || m.Cols < 2 || len(m.Vertices) < m.Rows*m.Cols {
				continue
			}
			baseCol := readexSeriesColor(s, m.Tone, mi)
			for i := 0; i < m.Rows-1; i++ {
				for j := 0; j < m.Cols-1; j++ {
					v00 := m.Vertices[i*m.Cols+j]
					v10 := m.Vertices[(i+1)*m.Cols+j]
					v11 := m.Vertices[(i+1)*m.Cols+(j+1)]
					v01 := m.Vertices[i*m.Cols+(j+1)]
					if !v00.Valid || !v10.Valid || !v11.Valid || !v01.Valid {
						continue
					}
					x0, y0, d0 := project(v00.X, v00.Y, v00.Z)
					x1, y1, d1 := project(v10.X, v10.Y, v10.Z)
					x2, y2, d2 := project(v11.X, v11.Y, v11.Z)
					x3, y3, d3 := project(v01.X, v01.Y, v01.Z)

					// Simple directional Lambert shading from top-right light
					ux, uy, uz := v10.X-v00.X, v10.Y-v00.Y, v10.Z-v00.Z
					vx, vy, vz := v01.X-v00.X, v01.Y-v00.Y, v01.Z-v00.Z
					nx := uy*vz - uz*vy
					ny := uz*vx - ux*vz
					nz := ux*vy - uy*vx
					nLen := math.Sqrt(nx*nx + ny*ny + nz*nz)
					shade := float32(0.65)
					if nLen > 1e-9 {
						dot := math.Abs((nx*0.45 + ny*0.35 + nz*0.82) / nLen)
						shade = float32(0.38 + 0.58*dot)
					}
					quads = append(quads, quad3D{
						pts:   [4][2]float32{{x0, y0}, {x1, y1}, {x2, y2}, {x3, y3}},
						depth: (d0 + d1 + d2 + d3) * 0.25,
						shade: shade,
						col:   baseCol,
						wire:  m.Wireframe,
					})
				}
			}
		}
		// Back-to-front Painter's algorithm: smaller vz (farther from camera) draws first.
		sort.Slice(quads, func(i, j int) bool { return quads[i].depth < quads[j].depth })
		for _, q := range quads {
			var path ui.Path
			path.MoveTo(q.pts[0][0], q.pts[0][1])
			path.LineTo(q.pts[1][0], q.pts[1][1])
			path.LineTo(q.pts[2][0], q.pts[2][1])
			path.LineTo(q.pts[3][0], q.pts[3][1])
			path.Close()
			if q.wire {
				p.FillPath(&path, q.col.Alpha(0.045*q.shade))
				p.StrokePath(&path, 0.85, q.col.Alpha(0.34))
			} else {
				p.FillPath(&path, q.col.Alpha(0.24*q.shade))
				p.StrokePath(&path, 0.65, q.col.Alpha(0.28))
			}
		}

		// 3. 3D Parametric Curves (e.g. green Fresnel latitude ring!)
		for ci, cv := range sc.Curves {
			col := readexSeriesColor(s, cv.Tone, ci+1)
			var seg [][2]float32
			flush := func() {
				if len(seg) >= 2 {
					if cv.Dashed {
						drawDashedPolyline2D(p, seg, 1.9, col)
					} else {
						p.StrokePolyline(seg, 2.3, col)
					}
				}
				seg = seg[:0]
			}
			for _, pt := range cv.Points {
				if !pt.Valid {
					flush()
					continue
				}
				sx, sy, _ := project(pt.X, pt.Y, pt.Z)
				seg = append(seg, [2]float32{sx, sy})
			}
			flush()
		}

		// 4. 3D Vector Arrows (e.g. surface normal n or tangent vectors)
		for ai, ar := range sc.Arrows {
			if !ar.Valid {
				continue
			}
			col := readexSeriesColor(s, ar.Tone, ai+2)
			x1, y1, _ := project(ar.X1, ar.Y1, ar.Z1)
			x2, y2, _ := project(ar.X2, ar.Y2, ar.Z2)
			drawVectorArrow2D(p, x1, y1, x2, y2, 2.1, col, ar.Dashed)
			if ar.Label != "" {
				if lay := p.ShapeText(ar.Label, lblSt, 120); lay != nil {
					p.Text(lay, x2+5, y2-8, col)
				}
			}
		}

		// 5. 3D Sampled Points (e.g. orange point P(n))
		for pi, pt := range sc.Points {
			if !pt.Valid {
				continue
			}
			col := readexSeriesColor(s, pt.Tone, pi+2)
			sx, sy, _ := project(pt.X, pt.Y, pt.Z)
			var halo, core ui.Path
			halo.Circle(sx, sy, 7.5)
			core.Circle(sx, sy, 4.2)
			p.FillPath(&halo, col.Alpha(0.22))
			p.FillPath(&core, col)
			if pt.Label != "" {
				if lay := p.ShapeText(pt.Label, lblSt, 140); lay != nil {
					p.Text(lay, sx+7, sy-7, col)
				}
			}
		}
	})
}

// ==================== SHARED VECTOR DRAWING HELPERS ====================

func readexSeriesColor(s *Shell, tone string, seriesIdx int) style.Color {
	t := strings.ToLower(strings.TrimSpace(tone))
	if t != "" {
		return readexToneColor(s, t)
	}
	palette := []style.Color{
		s.consoleAccent().Primary,
		theme.OkFg,
		theme.WaitFg,
		theme.Seed(theme.SeedIris).Primary,
		theme.Seed(theme.SeedTeal).Primary,
	}
	return palette[seriesIdx%len(palette)]
}

func readexDiagramColor(s *Shell, tone string, muted bool, idx int) style.Color {
	if muted {
		return theme.Ink3.Alpha(0.65)
	}
	if strings.TrimSpace(tone) != "" {
		return readexToneColor(s, tone)
	}
	return readexSeriesColor(s, "", idx)
}

func drawVectorArrow2D(p *ui.Painter, x1, y1, x2, y2, width float32, col style.Color, dashed bool) {
	if dashed {
		drawDashedPolyline2D(p, [][2]float32{{x1, y1}, {x2, y2}}, width, col)
	} else {
		p.StrokePolyline([][2]float32{{x1, y1}, {x2, y2}}, width, col)
	}
	dx := float64(x2 - x1)
	dy := float64(y2 - y1)
	dist := math.Hypot(dx, dy)
	if dist < 4 {
		return
	}
	ux, uy := dx/dist, dy/dist
	headLen := math.Min(9.5, dist*0.35)
	wing := headLen * 0.52
	bx := float64(x2) - ux*headLen
	by := float64(y2) - uy*headLen
	lx := float32(bx - uy*wing)
	ly := float32(by + ux*wing)
	rx := float32(bx + uy*wing)
	ry := float32(by - ux*wing)
	var head ui.Path
	head.MoveTo(x2, y2)
	head.LineTo(lx, ly)
	head.LineTo(rx, ry)
	head.Close()
	p.FillPath(&head, col)
}

func drawDashedPolyline2D(p *ui.Painter, pts [][2]float32, width float32, col style.Color) {
	const dashLen = 6.0
	const gapLen = 4.5
	const cycle = dashLen + gapLen
	phase := 0.0
	for i := 0; i < len(pts)-1; i++ {
		x0, y0 := float64(pts[i][0]), float64(pts[i][1])
		x1, y1 := float64(pts[i+1][0]), float64(pts[i+1][1])
		dx, dy := x1-x0, y1-y0
		segLen := math.Hypot(dx, dy)
		if segLen < 1e-4 {
			continue
		}
		ux, uy := dx/segLen, dy/segLen
		pos := 0.0
		for pos < segLen {
			inCycle := math.Mod(phase, cycle)
			remSeg := segLen - pos
			if inCycle < dashLen {
				step := math.Min(remSeg, dashLen-inCycle)
				p.StrokePolyline([][2]float32{
					{float32(x0 + ux*pos), float32(y0 + uy*pos)},
					{float32(x0 + ux*(pos+step)), float32(y0 + uy*(pos+step))},
				}, width, col)
				pos += step
				phase += step
			} else {
				step := math.Min(remSeg, cycle-inCycle)
				pos += step
				phase += step
			}
		}
	}
}

func compactAxisNum(v float64) string {
	av := math.Abs(v)
	switch {
	case av < 1e-9:
		return "0"
	case av >= 1000 || av < 0.01:
		return fmt.Sprintf("%.1e", v)
	case math.Abs(v-math.Round(v)) < 1e-4:
		return fmt.Sprintf("%.0f", v)
	case av >= 10:
		return fmt.Sprintf("%.1f", v)
	default:
		return fmt.Sprintf("%.2f", v)
	}
}
