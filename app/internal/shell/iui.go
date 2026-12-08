package shell

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"
	"github.com/egoist/mygo/ui/markdown"

	"agentlite/internal/card"
	"agentlite/internal/theme"
)

// cardBlocksView renders every block of an Interactive UI v2 card (both
// inside chat messages when inChat=true, and when pinned onto the desktop).
// All blocks inherit a single V6 HCT Seed derived from cd.Tone so dynamic
// agent cards stay visually disciplined and never drift into rainbow chrome.
func (s *Shell) cardBlocksView(cd *card.Card, inChat bool) {
	st := cd.EnsureState()
	seed := theme.Seed(cd.Tone)
	for i, b := range cd.Blocks {
		b := b
		switch b.Type {
		case "markdown":
			ui.Column().Key(i).Style(style.LineHeight(1.55)).Children(func() { markdown.View(b.Text, s.markdownOpts()) })

		case "list":
			ui.Column().Key(i).Style(style.Gap(8)).Children(func() {
				for j, it := range b.Items {
					meta := s.localizeDayLabel(strings.TrimSpace(it.Meta))
					title := strings.TrimSpace(it.Title)
					longMeta := len([]rune(meta)) > 6 || strings.Contains(meta, "\n")
					if longMeta {
						// Two-row vertical stack: keeps short titles & inline ①②③ numbering
						// intact on Row 1 and wraps long summaries cleanly on Row 2 (fixes P1/P5/P6).
						ui.Column().Key(j).Style(style.Gap(3)).Children(func() {
							ui.Row().Style(style.Gap(8), style.Align(style.Start)).Children(func() {
								ui.Box().Style(style.Width(7), style.Height(7), style.Radius(2), style.Background(seed.Primary), style.NoShrink(true), style.Rotate(45), style.Margin(5, 0, 0, 0))
								if title != "" {
									ui.Text(title).Selectable().Style(style.FontWeight(700), style.TextColor(theme.Ink), style.LineHeight(1.42), style.Grow(1), style.MinWidth(0))
								} else {
									ui.Text(meta).Selectable().Style(style.FontSize(12.5), style.TextColor(theme.Ink2), style.LineHeight(1.48), style.Grow(1), style.MinWidth(0))
								}
							})
							if title != "" {
								ui.Text(meta).Selectable().Style(style.FontSize(12), style.TextColor(theme.Ink2), style.LineHeight(1.48), style.Padding(0, 0, 0, 15))
							}
						})
					} else {
						ui.Row().Key(j).Style(style.Gap(8), style.Align(style.Start)).Children(func() {
							ui.Box().Style(style.Width(7), style.Height(7), style.Radius(2), style.Background(seed.Primary), style.NoShrink(true), style.Rotate(45), style.Margin(5, 0, 0, 0))
							ui.Text(title).Selectable().Style(style.Grow(1), style.MinWidth(0), style.LineHeight(1.42))
							if meta != "" {
								ui.Text(meta).Selectable().Style(style.Font(theme.Display), style.FontWeight(700), style.FontSize(11.5), style.Background(seed.Container), style.TextColor(seed.OnContainer), style.Radius(6), style.Padding(1, 6), style.FontFeatures("tnum"), style.MaxWidth(116), style.SingleLine(true), style.NoShrink(true))
							}
						})
					}
				}
			})

		case "kv":
			ui.Column().Key(i).Style(style.Gap(5)).Children(func() {
				for j, p := range b.Pairs {
					if len([]rune(strings.TrimSpace(p[0]))) > 10 {
						ui.Column().Key(j).Style(style.Gap(2)).Children(func() {
							ui.Text(p[0]).Selectable().Style(style.FontSize(11.5), style.FontWeight(650), style.TextColor(theme.Ink3))
							ui.Text(p[1]).Selectable().Style(style.LineHeight(1.45))
						})
					} else {
						ui.Row().Key(j).Style(style.Gap(12), style.Align(style.Start)).Children(func() {
							ui.Text(p[0]).Selectable().Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Width(84), style.NoShrink(true))
							ui.Text(p[1]).Selectable().Style(style.Grow(1), style.MinWidth(0), style.LineHeight(1.45))
						})
					}
				}
			})

		case "kpi_grid":
			s.renderKPIGrid(i, b.KPIs, seed)

		case "chart":
			if b.Chart != nil {
				s.renderChartBlock(i, b.Chart, seed, inChat)
			}

		case "compare":
			if b.Compare != nil {
				s.renderCompareBlock(i, b.Compare, seed)
			}

		case "timeline":
			s.renderTimelineBlock(i, b.Steps, seed)

		case "tabs":
			s.renderTabsBlock(i, b.Tabs, st, seed)

		case "checklist":
			s.renderChecklistBlock(i, b.Checks, st, seed)

		case "simulator":
			if b.Sim != nil {
				s.renderSimulatorBlock(i, b.Sim, st, seed)
			}
		}
	}
}

// kpiDeltaColors resolves a KPI delta pill's background/foreground colors.
// Only semantic status tones (ok/warn/danger/neutral) override the card's V6
// single Seed; arbitrary per-KPI color names inherit the card Seed so models
// cannot produce multi-color rainbow KPI rows inside one card.
func kpiDeltaColors(tone string, seed theme.SeedPalette) (bg, fg style.Color) {
	switch strings.ToLower(strings.TrimSpace(tone)) {
	case "ok":
		return theme.OkBg, theme.OkFg
	case "warn":
		return theme.WaitBg, theme.WaitFg
	case "danger":
		return theme.ErrBg, theme.ErrFg
	case "neutral":
		return theme.Paper3, theme.Ink2
	default:
		return seed.Container, seed.OnContainer
	}
}

// chartPlotHeight clamps chart heights so inline chat charts stay compact
// enough to keep the card header and Pin control visible without scrolling,
// while pinned desktop cards can expand more generously.
func chartPlotHeight(requested float32, inChat bool) float32 {
	if inChat {
		if requested <= 0 {
			return 140
		}
		if requested < 116 {
			return 116
		}
		if requested > 152 {
			return 152
		}
		return requested
	}
	if requested <= 0 {
		return 168
	}
	if requested < 120 {
		return 120
	}
	if requested > 220 {
		return 220
	}
	return requested
}

func (s *Shell) renderKPIGrid(blockIdx int, kpis []card.KPI, seed theme.SeedPalette) {
	// Lay out in balanced rows: 2×2 for 4 KPIs (and 2 for 2) so mobile-width cards
	// stay crisp with zero awkward lonely single-tile rows; 3 cols for 3 or 5+.
	cols := 3
	if len(kpis) == 2 || len(kpis) == 4 {
		cols = 2
	}
	ui.Column().Key(blockIdx).Style(style.Gap(7)).Children(func() {
		for start := 0; start < len(kpis); start += cols {
			end := min(len(kpis), start+cols)
			ui.Row().Key(start).Style(style.Gap(7)).Children(func() {
				for j := start; j < end; j++ {
					k := kpis[j]
					ui.Column().Key(j).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Padding(9, 10), style.Gap(3), style.Radius(13), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
						ui.Text(k.Label).Style(style.FontSize(10.5), style.FontWeight(650), style.TextColor(theme.Ink3), style.SingleLine(true))
						ui.Text(k.Value).Style(style.Font(theme.Display), style.FontSize(19), style.FontWeight(800), style.LetterSpacing(-0.4), style.FontFeatures("tnum"), style.SingleLine(true))
						if k.Delta != "" {
							bg, fg := kpiDeltaColors(k.Tone, seed)
							ui.Text(k.Delta).Style(style.FontSize(10), style.FontWeight(700), style.TextColor(fg), style.Background(bg), style.Radius(999), style.Padding(1, 6), style.AlignSelf(style.Start), style.SingleLine(true))
						}
					})
				}
			})
		}
	})
}

func (s *Shell) renderChartBlock(blockIdx int, spec *card.ChartSpec, seed theme.SeedPalette, inChat bool) {
	// Lead with the card's single Seed; add harmonious V6 Seed primaries only
	// when multi-series or donut charts genuinely need series differentiation.
	palette := []style.Color{seed.Primary}
	for _, name := range theme.SeedNames {
		if name != seed.Name {
			palette = append(palette, theme.Seed(name).Primary)
		}
	}
	plotH := chartPlotHeight(spec.Height, inChat)
	fmtVal := func(v float64) string {
		if spec.Unit != "" {
			return formatNum(v) + spec.Unit
		}
		return formatNum(v)
	}

	ui.Column().Key(blockIdx).Style(style.Padding(10, 10, 8, 10), style.Gap(8), style.Radius(14), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
		if spec.Kind == "donut" {
			var vals []float64
			var labels []string
			var colors []style.Color
			if len(spec.Series) > 0 {
				for i, v := range spec.Series[0].Values {
					if v <= 0 {
						continue
					}
					lbl := fmt.Sprintf("#%d", i+1)
					if i < len(spec.Labels) {
						lbl = spec.Labels[i]
					}
					vals = append(vals, v)
					labels = append(labels, lbl)
					colors = append(colors, palette[i%len(palette)])
				}
			}
			if len(vals) == 0 {
				fine("No chart data")
				return
			}
			slices := chart.Pie(vals, 0.03)
			size := min(plotH, float32(156))
			outerR := size/2 - 4
			innerR := outerR * 0.58
			ui.Row().Key("donut").Style(style.Gap(14), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Label("Donut chart").Draw(func(p *ui.Painter, r ui.Rect) {
					cx, cy := r.X+r.W/2, r.Y+r.H/2
					for i, sl := range slices {
						p.FillPath(chart.Sector(cx, cy, innerR, outerR, sl), colors[i])
					}
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
					for i, lbl := range labels {
						ui.Row().Key(i).Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(colors[i]), style.NoShrink(true))
							ui.Text(lbl).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
							ui.Text(fmtVal(vals[i])).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(theme.Ink), style.FontFeatures("tnum"), style.NoShrink(true))
						})
					}
				})
			})
			return
		}

		// Cartesian charts (bar / line / area) powered by MyGo 1.0 ui/chart.
		singleSeries := len(spec.Series) <= 1
		seriesColors := make([]style.Color, len(spec.Series))
		var allVals []float64
		nPts := len(spec.Labels)
		for i, ser := range spec.Series {
			col := palette[i%len(palette)]
			if !singleSeries && ser.Tone != "" {
				col = theme.Seed(ser.Tone).Primary
			}
			seriesColors[i] = col
			allVals = append(allVals, ser.Values...)
			if len(ser.Values) > nPts {
				nPts = len(ser.Values)
			}
		}
		if nPts == 0 || len(spec.Series) == 0 {
			fine("No chart data")
			return
		}
		labels := make([]string, nPts)
		for i := range labels {
			if i < len(spec.Labels) {
				labels[i] = spec.Labels[i]
			} else {
				labels[i] = fmt.Sprintf("#%d", i+1)
			}
		}
		lo, hi := chart.Extent(allVals...)
		if lo > 0 {
			lo = 0
		}
		if hi <= lo {
			hi = lo + 1
		}
		xScale := chart.NewBand(labels...).Padding(0.28, 0.14)
		yScale := chart.NewLinear(lo, hi).Nice(4)
		yScale.Format = fmtVal
		yTicks := yScale.Ticks(4)
		xTicks := xScale.Ticks()
		axisLabel := func(_ chart.Side, tick chart.Tick) {
			ui.Text(tick.Label).Style(style.NoWrap(true), style.FontSize(10), style.TextColor(theme.Ink3))
		}
		chart.Plot(chart.Axes{Left: yTicks, Bottom: xTicks, Label: axisLabel, Gap: 6}, func(area ui.Element) {
			area.Draw(func(p *ui.Painter, r ui.Rect) {
				for _, tk := range yTicks {
					py := chart.Y(r, tk.At)
					p.Line(r.X, py, r.X+r.W, py, 1, theme.Line)
				}
				if spec.Kind == "line" || spec.Kind == "area" {
					for si, ser := range spec.Series {
						if len(ser.Values) == 0 {
							continue
						}
						xs := make([]float32, len(ser.Values))
						ys := make([]float32, len(ser.Values))
						for j, v := range ser.Values {
							xs[j] = xScale.At(j)
							ys[j] = yScale.At(v)
						}
						col := seriesColors[si]
						if spec.Kind == "area" {
							p.FillPath(chart.Area(r, xs, nil, ys, chart.CurveMonotone), col.Alpha(0.18))
						}
						p.StrokePath(chart.Line(r, xs, ys, chart.CurveMonotone), 2.2, col)
					}
				}
			})
			if spec.Kind != "line" && spec.Kind != "area" {
				sc := max(1, len(spec.Series))
				for i := range labels {
					band := xScale.Band(i)
					subW := (band.Hi - band.Lo) / float32(sc)
					for si, ser := range spec.Series {
						if i >= len(ser.Values) {
							continue
						}
						v := ser.Values[i]
						xSpan := chart.Span{Lo: band.Lo + float32(si)*subW, Hi: band.Lo + float32(si+1)*subW}
						if sc > 1 {
							gap := subW * 0.08
							xSpan.Lo += gap
							xSpan.Hi -= gap
						}
						tip := fmt.Sprintf("%s: %s", labels[i], fmtVal(v))
						if ser.Name != "" {
							tip = fmt.Sprintf("%s · %s", ser.Name, tip)
						}
						chart.Rect(xSpan, yScale.Span(0, v)).
							Style(style.Radius(4), style.Background(seriesColors[si])).
							Tooltip(tip)
					}
				}
			} else {
				for si, ser := range spec.Series {
					for j, v := range ser.Values {
						tip := fmt.Sprintf("%s: %s", labels[j], fmtVal(v))
						if ser.Name != "" {
							tip = fmt.Sprintf("%s · %s", ser.Name, tip)
						}
						chart.Point(xScale.At(j), yScale.At(v), 7, 7).
							Style(style.Radius(3.5), style.Background(seriesColors[si])).
							Tooltip(tip)
					}
				}
			}
		}).Label("Chart").Style(style.Height(plotH))

		if !singleSeries {
			ui.Row().Key("legend").Style(style.Wrap(true), style.Gap(10), style.Align(style.Center)).Children(func() {
				for i, ser := range spec.Series {
					lbl := ser.Name
					if lbl == "" {
						lbl = fmt.Sprintf("Series %d", i+1)
					}
					ui.Row().Key(i).Style(style.Gap(5), style.Align(style.Center)).Children(func() {
						ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(seriesColors[i]))
						ui.Text(lbl).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.SingleLine(true))
					})
				}
			})
		}
	})
}

func (s *Shell) renderCompareBlock(blockIdx int, cmp *card.CompareSpec, seed theme.SeedPalette) {
	ui.Column().Key(blockIdx).Style(style.Radius(13), style.BorderWidth(1), style.BorderColor(theme.Line), style.Background(theme.Paper2), style.Overflow(style.Clip)).Children(func() {
		// Header row
		ui.Row().Key("hdr").Style(style.Padding(7, 10), style.Gap(8), style.Background(theme.Paper3)).Children(func() {
			for colIdx, h := range cmp.Headers {
				col := theme.Ink2
				if cmp.HighlightCol > 0 && colIdx == cmp.HighlightCol {
					col = seed.Primary
				}
				ui.Text(h).Key(colIdx).Selectable().Style(style.FontSize(11), style.FontWeight(750), style.TextColor(col), style.Grow(1), style.Basis(0), style.MinWidth(0), style.LineHeight(1.3))
			}
		})
		for rIdx, row := range cmp.Rows {
			ui.Box().Key(fmt.Sprintf("sep-%d", rIdx)).Style(style.Height(1), style.Background(theme.Line))
			ui.Row().Key(rIdx).Style(style.Padding(7, 10), style.Gap(8), style.Align(style.Start)).Children(func() {
				for colIdx := range cmp.Headers {
					val := ""
					if colIdx < len(row) {
						val = row[colIdx]
					}
					var col style.Color
					var w style.Weight
					switch {
					case colIdx == 0:
						w, col = 650, theme.Ink2
					case cmp.HighlightCol > 0 && colIdx == cmp.HighlightCol:
						w, col = 750, theme.Ink
					default:
						w, col = 400, theme.Ink3
					}
					ui.Text(val).Key(colIdx).Selectable().Style(style.FontSize(11.5), style.FontWeight(w), style.TextColor(col), style.Grow(1), style.Basis(0), style.MinWidth(0), style.LineHeight(1.38))
				}
			})
		}
	})
}

func (s *Shell) renderTimelineBlock(blockIdx int, steps []card.TimelineStep, seed theme.SeedPalette) {
	ui.Column().Key(blockIdx).Style(style.Gap(8)).Children(func() {
		for i, st := range steps {
			dotColor := theme.Ink3
			if st.Status == "done" || st.Status == "active" {
				dotColor = seed.Primary
			}
			ui.Row().Key(i).Style(style.Gap(10), style.Align(style.Start)).Children(func() {
				ui.Column().Style(style.Align(style.Center), style.Width(14), style.Padding(4, 0, 0, 0)).Children(func() {
					ui.Box().Style(style.Width(9), style.Height(9), style.Radius(4.5), style.Background(dotColor))
					if i < len(steps)-1 {
						ui.Box().Style(style.Width(2), style.Height(20), style.Background(theme.Line), style.Margin(3, 0, 0, 0))
					}
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(st.Title).Selectable().Style(style.FontSize(12.5), style.FontWeight(700), style.Grow(1), style.MinWidth(0), style.LineHeight(1.38))
						if st.Time != "" {
							ui.Text(st.Time).Selectable().Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true), style.NoShrink(true))
						}
					})
					if st.Detail != "" {
						ui.Text(st.Detail).Selectable().Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.LineHeight(1.45))
					}
				})
			})
		}
	})
}

func (s *Shell) renderTabsBlock(blockIdx int, panes []card.TabPane, st *card.UIState, seed theme.SeedPalette) {
	active := st.Tabs[blockIdx]
	if active < 0 || active >= len(panes) {
		active = 0
	}
	labels := make([]string, len(panes))
	for i, p := range panes {
		labels[i] = p.Label
	}
	ui.Column().Key(blockIdx).Style(style.Gap(8)).Children(func() {
		tabsSeed("tabbar", seed, active, func(idx int) {
			st.Tabs[blockIdx] = idx
			s.invalidate()
		}, labels...)
		p := panes[active]
		ui.Column().Key(active).Style(style.Gap(6), style.Padding(8, 10), style.Radius(12), style.Background(theme.Paper2)).Children(func() {
			if strings.TrimSpace(p.Text) != "" {
				markdown.View(p.Text, s.markdownOpts())
			}
			for j, it := range p.Items {
				title := strings.TrimSpace(it.Title)
				meta := s.localizeDayLabel(strings.TrimSpace(it.Meta))
				stack := meta != "" && (len([]rune(meta)) > 14 || len([]rune(title)) > 8 || strings.Contains(meta, "\n"))
				if stack {
					// Stack label above wrapping body so long labels never collapse into 1-char vertical columns (fixes P4/P8).
					ui.Column().Key(j).Style(style.Gap(3)).Children(func() {
						ui.Row().Style(style.Gap(8), style.Align(style.Start)).Children(func() {
							ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(seed.Primary), style.NoShrink(true), style.Margin(5, 0, 0, 0))
							ui.Text(title).Selectable().Style(style.FontSize(12.5), style.FontWeight(700), style.TextColor(theme.Ink), style.LineHeight(1.4), style.Grow(1), style.MinWidth(0))
						})
						ui.Text(meta).Selectable().Style(style.FontSize(12), style.TextColor(theme.Ink2), style.LineHeight(1.48), style.Padding(0, 0, 0, 14))
					})
				} else {
					ui.Row().Key(j).Style(style.Gap(8), style.Align(style.Start)).Children(func() {
						ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(seed.Primary), style.NoShrink(true), style.Margin(5, 0, 0, 0))
						ui.Text(title).Selectable().Style(style.FontSize(12.5), style.FontWeight(650), style.Grow(1), style.MinWidth(0), style.LineHeight(1.4))
						if meta != "" {
							ui.Text(meta).Selectable().Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.NoShrink(true))
						}
					})
				}
			}
			for j, kv := range p.Pairs {
				if len([]rune(strings.TrimSpace(kv[0]))) > 10 {
					ui.Column().Key(fmt.Sprintf("kv-%d", j)).Style(style.Gap(2)).Children(func() {
						ui.Text(kv[0]).Selectable().Style(style.FontSize(11.5), style.FontWeight(650), style.TextColor(theme.Ink3))
						ui.Text(kv[1]).Selectable().Style(style.FontSize(12), style.LineHeight(1.45))
					})
				} else {
					ui.Row().Key(fmt.Sprintf("kv-%d", j)).Style(style.Gap(10), style.Align(style.Start)).Children(func() {
						ui.Text(kv[0]).Selectable().Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.Width(80), style.NoShrink(true))
						ui.Text(kv[1]).Selectable().Style(style.FontSize(12), style.Grow(1), style.MinWidth(0), style.LineHeight(1.45))
					})
				}
			}
		})
	})
}

func (s *Shell) renderChecklistBlock(blockIdx int, checks []card.CheckItem, st *card.UIState, seed theme.SeedPalette) {
	ui.Column().Key(blockIdx).Style(style.Gap(6)).Children(func() {
		for j, ch := range checks {
			ch := ch
			key := card.CheckKey(blockIdx, j)
			done := st.Checks[key]
			row := ui.Row().Key(j).Style(
				style.Gap(9), style.Padding(7, 9), style.Radius(11), style.Background(theme.Paper2),
				style.Hover(style.Background(theme.Paper3)),
				style.Align(style.Center), style.Cursor(style.CursorPointer),
			).Label(ch.Label)
			row.Children(func() {
				r := float32(6)
				boxSt := style.Of(style.Width(18), style.Height(18), style.Radius(r), style.BorderWidth(1.5), style.BorderColor(theme.Ink3), style.NoShrink(true))
				if done {
					boxSt = style.Of(style.Width(18), style.Height(18), style.Radius(9), style.Background(seed.Primary), style.BorderWidth(1.5), style.BorderColor(seed.Primary), style.NoShrink(true))
				}
				ui.Box().Key("ck").Style(boxSt).Children(func() {
					if done {
						ui.Icon(iconCheck).Style(style.FontSize(11), style.TextColor(seed.OnPrimary), style.Margin(style.AutoMargin))
					}
				})
				txtSt := style.Of(style.FontSize(12.5), style.FontWeight(600), style.Grow(1), style.MinWidth(0))
				if done {
					txtSt = style.Of(txtSt, style.TextColor(theme.Ink3))
				}
				ui.Text(ch.Label).Selectable().Style(txtSt)
				if ch.Meta != "" {
					ui.Text(ch.Meta).Selectable().Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
				}
			}).OnClick(func() {
				st.Checks[key] = !done
				s.invalidate()
			})
		}
	})
}

func (s *Shell) renderSimulatorBlock(blockIdx int, sim *card.SimSpec, st *card.UIState, seed theme.SeedPalette) {
	val, ok := st.SimVal[blockIdx]
	if !ok {
		val = sim.Default
	}
	step := sim.EffectiveStep()
	out := sim.Compute(val)
	pct := float32(0)
	if sim.Max > sim.Min {
		pct = float32(math.Max(0, math.Min(1, (val-sim.Min)/(sim.Max-sim.Min))))
	}

	ui.Column().Key(blockIdx).Style(style.Gap(8), style.Padding(10, 11), style.Radius(13), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(fmt.Sprintf("%s %s%s", sim.Label, formatNum(val), sim.Unit)).
				Style(style.FontSize(12), style.FontWeight(700), style.Grow(1))
			ui.Text(fmt.Sprintf("%s %s%s", sim.OutputLabel, formatNum(out), sim.OutputUnit)).
				Style(style.Font(theme.Display), style.FontSize(13.5), style.FontWeight(800), style.TextColor(seed.Primary), style.FontFeatures("tnum"))
		})
		// Progress track
		ui.Box().Key("track").Style(style.Height(6), style.Radius(3), style.Background(theme.Paper3), style.Overflow(style.Clip)).Children(func() {
			ui.Box().Style(style.Height(style.Fill), style.Width(style.Percent(pct*100)), style.Radius(3), style.Background(seed.Primary))
		})
		// Interactive controls: - / preset stops / +
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			mini("dec", "−").OnClick(func() {
				st.SimVal[blockIdx] = math.Max(sim.Min, val-step)
				s.invalidate()
			})
			for idx, frac := range []float64{0, 0.5, 1} {
				preset := sim.Min + (sim.Max-sim.Min)*frac
				if step >= 1 {
					preset = math.Round(preset)
				}
				presetVal := preset
				mini(fmt.Sprintf("p-%d", idx), formatNum(presetVal)+sim.Unit).OnClick(func() {
					st.SimVal[blockIdx] = presetVal
					s.invalidate()
				})
			}
			ui.Spacer()
			mini("inc", "+").OnClick(func() {
				st.SimVal[blockIdx] = math.Min(sim.Max, val+step)
				s.invalidate()
			})
		})
	})
}

func formatNum(v float64) string {
	if math.Abs(v-math.Round(v)) < 0.005 {
		return strconv.FormatInt(int64(math.Round(v)), 10)
	}
	return fmt.Sprintf("%.1f", v)
}

// ---------- Auto-Pop Estimation & Pin to Desktop ----------

// estimateCardHeight estimates an Interactive UI card's rendered height inside
// the Chat panel so tall cards (> half panel height) automatically pop out onto
// the desktop beside Chat instead of being clipped in the narrow chat viewport.
func estimateCardHeight(cd *card.Card) int {
	if cd == nil {
		return 0
	}
	h := 62 // header + outer padding
	for _, b := range cd.Blocks {
		h += 10 // inter-block gap
		switch b.Type {
		case "markdown":
			lines := max(1, strings.Count(b.Text, "\n")+1)
			runes := len([]rune(b.Text))
			lines = max(lines, (runes+22)/23)
			h += 18 + lines*22
		case "kpi_grid":
			rows := (len(b.KPIs) + 2) / 3
			if rows < 1 {
				rows = 1
			}
			h += rows * 78
		case "chart":
			ph := 152
			if b.Chart != nil && b.Chart.Height > 0 {
				ph = int(chartPlotHeight(b.Chart.Height, true))
			}
			h += ph + 36
		case "compare":
			rows := 0
			if b.Compare != nil {
				rows = len(b.Compare.Rows)
			}
			h += 40 + rows*38
		case "timeline":
			h += len(b.Steps) * 48
		case "tabs":
			h += 148
		case "checklist":
			h += len(b.Checks) * 40
		case "simulator":
			h += 104
		case "list":
			h += len(b.Items) * 30
		case "kv":
			h += len(b.Pairs) * 26
		}
	}
	if len(cd.Actions) > 0 {
		h += 44
	}
	return h
}

// cardArtifactSummary builds a concise Chinese/neutral badge summary of what
// blocks live inside an artifact card that popped out onto the desktop.
func cardArtifactSummary(cd *card.Card) string {
	var parts []string
	seen := map[string]bool{}
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			parts = append(parts, s)
		}
	}
	for _, b := range cd.Blocks {
		switch b.Type {
		case "kpi_grid":
			add("指标")
		case "chart":
			add("图表")
		case "compare":
			add("对比表")
		case "timeline":
			add("时间线")
		case "tabs":
			add("分栏")
		case "checklist":
			add("清单")
		case "simulator":
			add("模拟器")
		case "markdown":
			add("文稿")
		}
	}
	if len(parts) == 0 {
		return "交互卡片"
	}
	return strings.Join(parts, " · ")
}

func (s *Shell) isCardPinned(cd *card.Card) bool {
	for _, f := range s.frags.open {
		if f.pinnedCard == cd {
			return true
		}
	}
	return false
}

// estimateDesktopCardHeight estimates the full desktop height of a pinned
// Interactive UI card at cardW width (header + padding + desktop chart height
// + blocks + actions). Callers clamp this at 2/3 of the screen height.
func estimateDesktopCardHeight(cd *card.Card, cardW int) int {
	if cd == nil {
		return 360
	}
	if cardW <= 0 {
		cardW = 376
	}
	charsPerLine := max(18, (cardW-48)/13)
	h := 88 // header (54) + body vertical padding (26) + cushion
	for _, b := range cd.Blocks {
		h += 10
		switch b.Type {
		case "markdown":
			lines := max(1, strings.Count(b.Text, "\n")+1)
			runes := len([]rune(b.Text))
			lines = max(lines, (runes+charsPerLine-1)/charsPerLine)
			h += 14 + lines*22
		case "kpi_grid":
			cols := 3
			if len(b.KPIs) == 2 || len(b.KPIs) == 4 {
				cols = 2
			}
			rows := max(1, (len(b.KPIs)+cols-1)/cols)
			h += rows * 82
		case "chart":
			ph := 168
			if b.Chart != nil && b.Chart.Height > 0 {
				ph = int(chartPlotHeight(b.Chart.Height, false))
			}
			h += ph + 52
		case "compare":
			rows := 0
			if b.Compare != nil {
				rows = len(b.Compare.Rows)
			}
			h += 42 + rows*40
		case "timeline":
			h += len(b.Steps) * 52
		case "tabs":
			h += 168
		case "checklist":
			h += len(b.Checks) * 44
		case "simulator":
			h += 110
		case "list":
			h += len(b.Items) * 32
		case "kv":
			h += len(b.Pairs) * 28
		}
	}
	if len(cd.Actions) > 0 {
		rows := max(1, (len(cd.Actions)+2)/3)
		h += 14 + rows*36
	}
	return h
}

// pinCard tears an interactive chat card out onto the desktop as a standalone
// floating fragment window, preserving all local interaction state.
func (s *Shell) pinCard(cd *card.Card) *fragment {
	if cd == nil {
		return nil
	}
	for _, f := range s.frags.open {
		if f.pinnedCard == cd {
			if f.stowed || f.autoStow {
				s.restoreCard(f)
			} else if f.win != nil {
				s.frags.z++
				f.z = s.frags.z
				f.win.Show()
				s.toLayer(f.win)
			}
			return f
		}
	}
	s.frags.n++
	id := "pinned:" + strconv.Itoa(s.frags.n)
	f := s.openFragment(id, nil, "user")
	f.pinnedCard = cd
	cd.PoppedOut = true
	if f.win != nil && strings.TrimSpace(cd.Title) != "" {
		f.win.SetTitle(cd.Title)
	}
	// Size to full natural content height (capped at 2/3 screen height) and ideal
	// width (mobile-adapted by default, or explicit split-PC module width).
	a := s.cardArea()
	wantW, wantH := s.ownCardSize(f, a.work)
	// Clamp width so wide comparison/table cards NEVER overlap the Chat Panel on the right.
	availW := a.right - a.work.X - cardGap - 12
	if availW >= 340 && wantW > availW {
		wantW = availW
	}
	right := a.right
	if s.settings.get().Arrange == "group" {
		// Keep a newly popped-out card expanded beside Chat (and step left of
		// any already-open loose cards so multi-card UX splits fan out cleanly
		// side-by-side instead of stacking on the same pixel).
		for _, o := range s.frags.open {
			if o == f || o.loose == nil || !s.showing(o) {
				continue
			}
			if o.loose.X < right && o.loose.X-cardGap >= a.work.X+wantW {
				right = min(right, o.loose.X)
			}
		}
		x := max(a.work.X+12, right-cardGap-wantW)
		y := min(a.top()+16, max(a.top(), a.bottom()-wantH))
		r := rect{X: x, Y: y, Width: wantW, Height: wantH}
		f.loose = &r
		f.placed = &r
	} else {
		x := max(a.work.X+12, a.right-cardGap-wantW)
		y := min(a.top()+28, max(a.top()+8, a.bottom()-wantH))
		r := rect{X: x, Y: y, Width: wantW, Height: wantH}
		f.placed = &r
	}
	if f.win != nil && f.placed != nil {
		f.moving = true
		f.win.SetBounds(rect{X: f.placed.X - cardPad, Y: f.placed.Y - cardPad, Width: f.placed.Width + 2*cardPad, Height: f.placed.Height + 2*cardPad})
		f.moving = false
	}
	s.arrange()
	s.invalidate()
	return f
}

func (f *fragment) pinnedCardView() {
	cd := f.pinnedCard
	if cd == nil {
		emptyState("Empty card.")
		return
	}
	s := f.s
	var col ui.Element
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		col = ui.Column().Key("pcol").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(10))
		col.Children(func() {
			s.cardBlocksView(cd, false)
			if len(cd.Actions) > 0 {
				seed := theme.Seed(cd.Tone)
				ui.Row().Key("pacts").Style(style.Wrap(true), style.Gap(6)).Children(func() {
					for i, a := range cd.Actions {
						a := a
						pill := ui.Row().Key(i).Group().Style(
							style.Padding(6, 12), style.Radius(999), style.Gap(5), style.Align(style.Center),
							style.Background(seed.Container), style.BorderWidth(1), style.BorderColor(seed.Primary.Alpha(0.24)),
							style.Hover(style.Background(seed.Primary)),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(a.Label)
						fgAttr := style.Of(style.TextColor(seed.OnContainer), style.GroupHover(style.TextColor(seed.OnPrimary)))
						pill.Children(func() {
							if a.Kind == "open" {
								ui.Icon(iconWindow).Style(style.FontSize(11), fgAttr)
							} else if a.Kind == "ask" || a.Kind == "fill" {
								ui.Icon(iconSpark).Style(style.FontSize(11), fgAttr)
							}
							ui.Text(a.Label).Style(style.FontSize(12), style.FontWeight(700), fgAttr, style.SingleLine(true))
						}).OnClick(func() {
							s.cardAction(cd, a)
						})
					}
				})
			}
		})
	})
	sz := col.Size()
	ui.Effect(func() {
		if h := sz.Get().Height; h > 0 {
			f.noteContentHeight(h)
		}
	})
}

// formatCardPlainText serializes any Interactive UI v2 card into clean copyable text.
func formatCardPlainText(cd *card.Card) string {
	if cd == nil {
		return ""
	}
	var sb strings.Builder
	if strings.TrimSpace(cd.Title) != "" {
		sb.WriteString("# " + strings.TrimSpace(cd.Title) + "\n\n")
	}
	for _, b := range cd.Blocks {
		switch b.Type {
		case "markdown":
			if t := strings.TrimSpace(b.Text); t != "" {
				sb.WriteString(t + "\n\n")
			}
		case "list":
			for _, it := range b.Items {
				if it.Title != "" && it.Meta != "" {
					fmt.Fprintf(&sb, "- %s: %s\n", strings.TrimSpace(it.Title), strings.TrimSpace(it.Meta))
				} else if it.Title != "" {
					fmt.Fprintf(&sb, "- %s\n", strings.TrimSpace(it.Title))
				} else if it.Meta != "" {
					fmt.Fprintf(&sb, "- %s\n", strings.TrimSpace(it.Meta))
				}
			}
			sb.WriteByte('\n')
		case "kv":
			for _, p := range b.Pairs {
				fmt.Fprintf(&sb, "%s: %s\n", strings.TrimSpace(p[0]), strings.TrimSpace(p[1]))
			}
			sb.WriteByte('\n')
		case "kpi_grid":
			for _, k := range b.KPIs {
				fmt.Fprintf(&sb, "- %s: %s", k.Label, k.Value)
				if k.Delta != "" {
					fmt.Fprintf(&sb, " (%s)", k.Delta)
				}
				sb.WriteByte('\n')
			}
			sb.WriteByte('\n')
		case "compare":
			if b.Compare != nil {
				sb.WriteString(strings.Join(b.Compare.Headers, " | ") + "\n")
				for _, r := range b.Compare.Rows {
					sb.WriteString(strings.Join(r, " | ") + "\n")
				}
				sb.WriteByte('\n')
			}
		case "timeline":
			for _, st := range b.Steps {
				fmt.Fprintf(&sb, "- %s", st.Title)
				if st.Time != "" {
					fmt.Fprintf(&sb, " (%s)", st.Time)
				}
				sb.WriteByte('\n')
				if st.Detail != "" {
					fmt.Fprintf(&sb, "  %s\n", st.Detail)
				}
			}
			sb.WriteByte('\n')
		case "tabs":
			for _, p := range b.Tabs {
				fmt.Fprintf(&sb, "## %s\n", p.Label)
				if strings.TrimSpace(p.Text) != "" {
					sb.WriteString(strings.TrimSpace(p.Text) + "\n")
				}
				for _, it := range p.Items {
					if it.Meta != "" {
						fmt.Fprintf(&sb, "- %s: %s\n", strings.TrimSpace(it.Title), strings.TrimSpace(it.Meta))
					} else {
						fmt.Fprintf(&sb, "- %s\n", strings.TrimSpace(it.Title))
					}
				}
				for _, kv := range p.Pairs {
					fmt.Fprintf(&sb, "%s: %s\n", strings.TrimSpace(kv[0]), strings.TrimSpace(kv[1]))
				}
				sb.WriteByte('\n')
			}
		case "checklist":
			for _, ch := range b.Checks {
				fmt.Fprintf(&sb, "- [ ] %s", ch.Label)
				if ch.Meta != "" {
					fmt.Fprintf(&sb, " (%s)", ch.Meta)
				}
				sb.WriteByte('\n')
			}
			sb.WriteByte('\n')
		}
	}
	return strings.TrimSpace(sb.String())
}
