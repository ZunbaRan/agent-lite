package shell

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	ochart "github.com/oneo-me/onevra/source/components/chart"

	"agentlite/internal/card"
	"agentlite/internal/theme"
)

// cardBlocksView renders every block of an Interactive UI v2 card (both
// inside chat messages and when pinned onto the desktop).
func (s *Shell) cardBlocksView(c *ui.Context, cd *card.Card) {
	st := cd.EnsureState()
	for i, b := range cd.Blocks {
		b := b
		switch b.Type {
		case "markdown":
			ui.Column(c.Key(i)).LineHeight(1.55).Children(func() { markdown.View(c, b.Text, &s.ps.md) })

		case "list":
			ui.Column(c.Key(i)).Gap(6).Children(func() {
				for j, it := range b.Items {
					ui.Row(c.Key(j)).Gap(10).AlignItems(ui.Baseline).Children(func() {
						if it.Meta != "" {
							ui.Text(c, it.Meta).Font(theme.Display).FontWeight(700).FontSize(12).
								Background(theme.Sun).TextColor(theme.PureInk).Radius(6).Padding(0, 6).FontFeatures("tnum")
						} else {
							ui.Box(c).Size(8, 8).Radius(2).Background(theme.Sun).Rotate(45)
						}
						ui.Text(c, it.Title).Grow(1)
					})
				}
			})

		case "kv":
			ui.Column(c.Key(i)).Gap(4).Children(func() {
				for j, p := range b.Pairs {
					ui.Row(c.Key(j)).Gap(12).Children(func() {
						ui.Text(c, p[0]).FontSize(12).TextColor(theme.Ink3).Width(84)
						ui.Text(c, p[1]).Grow(1)
					})
				}
			})

		case "kpi_grid":
			s.renderKPIGrid(c.Key(i), b.KPIs)

		case "chart":
			if b.Chart != nil {
				s.renderChartBlock(c.Key(i), b.Chart)
			}

		case "compare":
			if b.Compare != nil {
				s.renderCompareBlock(c.Key(i), b.Compare)
			}

		case "timeline":
			s.renderTimelineBlock(c.Key(i), b.Steps)

		case "tabs":
			s.renderTabsBlock(c.Key(i), i, b.Tabs, st)

		case "checklist":
			s.renderChecklistBlock(c.Key(i), i, b.Checks, st)

		case "simulator":
			if b.Sim != nil {
				s.renderSimulatorBlock(c.Key(i), i, b.Sim, st)
			}
		}
	}
}

func (s *Shell) renderKPIGrid(c *ui.Context, kpis []card.KPI) {
	// Lay out in rows of up to 3 tiles so both chat cards and desktop cards stay crisp.
	const cols = 3
	ui.Column(c).Gap(7).Children(func() {
		for start := 0; start < len(kpis); start += cols {
			end := min(len(kpis), start+cols)
			ui.Row(c.Key(start)).Gap(7).Children(func() {
				for j := start; j < end; j++ {
					k := kpis[j]
					ui.Column(c.Key(j)).Grow(1).Basis(0).MinWidth(0).Padding(9, 10).Gap(3).
						Radius(13).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
						ui.Text(c, k.Label).FontSize(10.5).FontWeight(650).TextColor(theme.Ink3).SingleLine()
						ui.Text(c, k.Value).Font(theme.Display).FontSize(19).FontWeight(800).
							LetterSpacing(-0.4).FontFeatures("tnum").SingleLine()
						if k.Delta != "" {
							bg, fg := theme.OkBg, theme.OkFg
							switch k.Tone {
							case "warn":
								bg, fg = theme.WaitBg, theme.WaitFg
							case "danger":
								bg, fg = theme.ErrBg, theme.ErrFg
							case "neutral":
								bg, fg = theme.Paper3, theme.Ink2
							}
							ui.Text(c, k.Delta).FontSize(10).FontWeight(700).TextColor(fg).
								Background(bg).Radius(999).Padding(1, 6).AlignSelf(ui.Start).SingleLine()
						}
					})
				}
			})
		}
	})
}

func (s *Shell) renderChartBlock(c *ui.Context, spec *card.ChartSpec) {
	palette := []ui.Color{theme.Blue, theme.Tomato, theme.Mint, theme.Lilac, theme.Sun, theme.Teal}
	plotH := spec.Height
	if plotH <= 0 {
		plotH = 156
	}
	animDur := 260 * time.Millisecond
	if s.panel == nil {
		// Headless UI tests: skip chart transition frames so ui.Tester settles immediately.
		animDur = -1
	}
	fmtVal := func(v float64) string {
		if spec.Unit != "" {
			return formatNum(v) + spec.Unit
		}
		return formatNum(v)
	}
	opts := ochart.Options{
		PlotHeight:        plotH,
		HideLegend:        len(spec.Series) <= 1 && spec.Kind != "donut",
		FormatValue:       fmtVal,
		AnimationDuration: animDur,
	}

	ui.Column(c).Padding(10, 10, 8, 10).Radius(14).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
		if spec.Kind == "donut" {
			var slices []ochart.Slice
			if len(spec.Series) > 0 {
				vals := spec.Series[0].Values
				for i, v := range vals {
					lbl := fmt.Sprintf("#%d", i+1)
					if i < len(spec.Labels) {
						lbl = spec.Labels[i]
					}
					slices = append(slices, ochart.Slice{
						ID:    strconv.Itoa(i),
						Label: lbl,
						Value: v,
						Color: palette[i%len(palette)],
					})
				}
			}
			ochart.Donut(c.Key("donut"), nil, slices, opts)
			return
		}

		data := ochart.Data{Labels: spec.Labels}
		for i, ser := range spec.Series {
			col := palette[i%len(palette)]
			if ser.Tone != "" {
				col = theme.ToneByName(ser.Tone).Fill
			}
			id := ser.Name
			if id == "" {
				id = strconv.Itoa(i)
			}
			data.Series = append(data.Series, ochart.Series{
				ID:     id,
				Label:  ser.Name,
				Values: ser.Values,
				Color:  col,
			})
		}
		switch spec.Kind {
		case "line":
			ochart.Line(c.Key("line"), nil, data, opts)
		case "area":
			ochart.Area(c.Key("area"), nil, data, opts)
		default:
			ochart.Bar(c.Key("bar"), nil, data, opts)
		}
	})
}

func (s *Shell) renderCompareBlock(c *ui.Context, cmp *card.CompareSpec) {
	ui.Column(c).Radius(13).Border(1, theme.Line).Background(theme.Paper2).Clip().Children(func() {
		// Header row
		ui.Row(c.Key("hdr")).Padding(7, 10).Gap(8).Background(theme.Paper3).Children(func() {
			for colIdx, h := range cmp.Headers {
				txt := ui.Text(c.Key(colIdx), h).FontSize(11).FontWeight(750).Grow(1).Basis(0).SingleLine()
				if cmp.HighlightCol > 0 && colIdx == cmp.HighlightCol {
					txt.TextColor(theme.Blue)
				} else {
					txt.TextColor(theme.Ink2)
				}
			}
		})
		for rIdx, row := range cmp.Rows {
			ui.Box(c.Key(fmt.Sprintf("sep-%d", rIdx))).Height(1).Background(theme.Line)
			ui.Row(c.Key(rIdx)).Padding(7, 10).Gap(8).AlignItems(ui.Center).Children(func() {
				for colIdx := range cmp.Headers {
					val := ""
					if colIdx < len(row) {
						val = row[colIdx]
					}
					t := ui.Text(c.Key(colIdx), val).FontSize(11.5).Grow(1).Basis(0)
					switch {
					case colIdx == 0:
						t.FontWeight(650).TextColor(theme.Ink2)
					case cmp.HighlightCol > 0 && colIdx == cmp.HighlightCol:
						t.FontWeight(750).TextColor(theme.Ink)
					default:
						t.TextColor(theme.Ink3)
					}
				}
			})
		}
	})
}

func (s *Shell) renderTimelineBlock(c *ui.Context, steps []card.TimelineStep) {
	ui.Column(c).Gap(8).Children(func() {
		for i, st := range steps {
			dotColor := theme.Line
			switch st.Status {
			case "done":
				dotColor = theme.Mint
			case "active":
				dotColor = theme.Blue
			default:
				dotColor = theme.Ink3
			}
			ui.Row(c.Key(i)).Gap(10).AlignItems(ui.Start).Children(func() {
				ui.Column(c).AlignItems(ui.Center).Width(14).Padding(4, 0, 0, 0).Children(func() {
					ui.Box(c).Size(9, 9).Radius(4.5).Background(dotColor)
					if i < len(steps)-1 {
						ui.Box(c).Width(2).Height(20).Background(theme.Line).Margin(3, 0, 0, 0)
					}
				})
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, st.Title).FontSize(12.5).FontWeight(700).Shrink(1)
						if st.Time != "" {
							ui.Text(c, st.Time).Font(mono).FontSize(10.5).TextColor(theme.Ink3).SingleLine()
						}
					})
					if st.Detail != "" {
						ui.Text(c, st.Detail).FontSize(11.5).TextColor(theme.Ink2)
					}
				})
			})
		}
	})
}

func (s *Shell) renderTabsBlock(c *ui.Context, blockIdx int, panes []card.TabPane, st *card.UIState) {
	active := st.Tabs[blockIdx]
	if active < 0 || active >= len(panes) {
		active = 0
	}
	labels := make([]string, len(panes))
	for i, p := range panes {
		labels[i] = p.Label
	}
	ui.Column(c).Gap(8).Children(func() {
		if tabs(c, "tabbar", &active, labels...) {
			st.Tabs[blockIdx] = active
			s.invalidate()
		}
		p := panes[active]
		ui.Column(c.Key(active)).Gap(6).Padding(8, 10).Radius(12).Background(theme.Paper2).Children(func() {
			if strings.TrimSpace(p.Text) != "" {
				markdown.View(c, p.Text, &s.ps.md)
			}
			for j, it := range p.Items {
				ui.Row(c.Key(j)).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Size(6, 6).Radius(3).Background(theme.Blue)
					ui.Text(c, it.Title).FontSize(12.5).Grow(1)
					if it.Meta != "" {
						fine(c, it.Meta)
					}
				})
			}
			for j, kv := range p.Pairs {
				ui.Row(c.Key(fmt.Sprintf("kv-%d", j))).Gap(10).Children(func() {
					ui.Text(c, kv[0]).FontSize(11.5).TextColor(theme.Ink3).Width(80)
					ui.Text(c, kv[1]).FontSize(12).Grow(1)
				})
			}
		})
	})
}

func (s *Shell) renderChecklistBlock(c *ui.Context, blockIdx int, checks []card.CheckItem, st *card.UIState) {
	ui.Column(c).Gap(6).Children(func() {
		for j, ch := range checks {
			key := card.CheckKey(blockIdx, j)
			done := st.Checks[key]
			row := ui.Row(c.Key(j)).Gap(9).Padding(7, 9).Radius(11).Background(theme.Paper2).
				AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(ch.Label)
			if row.Hovered() {
				row.Background(theme.Paper3)
			}
			if row.Children(func() {
				box := ui.Box(c.Key("ck")).Size(18, 18).Radius(6).Border(1.5, theme.Ink3)
				if done {
					box.Background(theme.Mint).Border(1.5, theme.Mint)
				}
				box.Children(func() {
					if done {
						ui.Icon(c, iconCheck).FontSize(11).TextColor(theme.PureInk).Margin(ui.Auto)
					}
				})
				txt := ui.Text(c, ch.Label).FontSize(12.5).FontWeight(600).Grow(1)
				if done {
					txt.TextColor(theme.Ink3)
				}
				if ch.Meta != "" {
					fine(c, ch.Meta)
				}
			}).Clicked() {
				st.Checks[key] = !done
				s.invalidate()
			}
		}
	})
}

func (s *Shell) renderSimulatorBlock(c *ui.Context, blockIdx int, sim *card.SimSpec, st *card.UIState) {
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

	ui.Column(c).Gap(8).Padding(10, 11).Radius(13).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, fmt.Sprintf("%s %s%s", sim.Label, formatNum(val), sim.Unit)).
				FontSize(12).FontWeight(700).Grow(1)
			ui.Text(c, fmt.Sprintf("%s %s%s", sim.OutputLabel, formatNum(out), sim.OutputUnit)).
				Font(theme.Display).FontSize(13.5).FontWeight(800).TextColor(theme.Blue).FontFeatures("tnum")
		})
		// Progress track
		ui.Box(c.Key("track")).Height(6).Radius(3).Background(theme.Paper3).Clip().Children(func() {
			ui.Box(c).FillHeight().WidthPercent(pct * 100).Radius(3).Background(theme.Blue)
		})
		// Interactive controls: - / preset stops / +
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if mini(c, "dec", "−") {
				val = math.Max(sim.Min, val-step)
				st.SimVal[blockIdx] = val
				s.invalidate()
			}
			for idx, frac := range []float64{0, 0.5, 1} {
				preset := sim.Min + (sim.Max-sim.Min)*frac
				if step >= 1 {
					preset = math.Round(preset)
				}
				if mini(c, fmt.Sprintf("p-%d", idx), formatNum(preset)+sim.Unit) {
					st.SimVal[blockIdx] = preset
					s.invalidate()
				}
			}
			ui.Spacer(c)
			if mini(c, "inc", "+") {
				val = math.Min(sim.Max, val+step)
				st.SimVal[blockIdx] = val
				s.invalidate()
			}
		})
	})
}

func formatNum(v float64) string {
	if math.Abs(v-math.Round(v)) < 0.005 {
		return strconv.FormatInt(int64(math.Round(v)), 10)
	}
	return fmt.Sprintf("%.1f", v)
}

// ---------- Pin to Desktop ----------

func (s *Shell) isCardPinned(cd *card.Card) bool {
	for _, f := range s.frags.open {
		if f.pinnedCard == cd {
			return true
		}
	}
	return false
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
	s.invalidate()
	return f
}

func (f *fragment) pinnedCardView(c *ui.Context) {
	cd := f.pinnedCard
	if cd == nil {
		emptyState(c, "Empty card.")
		return
	}
	s := f.s
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Gap(10).Children(func() {
			s.cardBlocksView(c, cd)
			if len(cd.Actions) > 0 {
				ui.Row(c).Gap(6).Justify(ui.End).Children(func() {
					for i, a := range cd.Actions {
						a := a
						kind := btnGhost
						if a.Kind == "copy" {
							kind = btnPrimary
						}
						if btnEl(c.Key(i), a.Label, kind, true).Clicked() {
							s.cardAction(cd, a)
						}
					}
				})
			}
		})
	})
}
