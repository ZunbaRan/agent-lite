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
// inside chat messages when inChat=true, and when pinned onto the desktop).
// All blocks inherit a single V6 HCT Seed derived from cd.Tone so dynamic
// agent cards stay visually disciplined and never drift into rainbow chrome.
func (s *Shell) cardBlocksView(c *ui.Context, cd *card.Card, inChat bool) {
	st := cd.EnsureState()
	seed := theme.Seed(cd.Tone)
	for i, b := range cd.Blocks {
		b := b
		switch b.Type {
		case "markdown":
			ui.Column(c.Key(i)).LineHeight(1.55).Children(func() { markdown.View(c, b.Text, s.markdownOpts()) })

		case "list":
			ui.Column(c.Key(i)).Gap(6).Children(func() {
				for j, it := range b.Items {
					ui.Row(c.Key(j)).Gap(10).AlignItems(ui.Baseline).Children(func() {
						if it.Meta != "" {
							ui.Text(c, s.localizeDayLabel(it.Meta)).Font(theme.Display).FontWeight(700).FontSize(12).
								Background(seed.Container).TextColor(seed.OnContainer).Radius(6).Padding(0, 6).FontFeatures("tnum").Shrink(0)
						} else {
							ui.Box(c).Size(8, 8).Radius(2).Background(seed.Primary).Rotate(45).Shrink(0)
						}
						ui.Text(c, it.Title).Grow(1).MinWidth(0)
					})
				}
			})

		case "kv":
			ui.Column(c.Key(i)).Gap(4).Children(func() {
				for j, p := range b.Pairs {
					ui.Row(c.Key(j)).Gap(12).Children(func() {
						ui.Text(c, p[0]).FontSize(12).TextColor(theme.Ink3).Width(84).Shrink(0)
						ui.Text(c, p[1]).Grow(1).MinWidth(0)
					})
				}
			})

		case "kpi_grid":
			s.renderKPIGrid(c.Key(i), b.KPIs, seed)

		case "chart":
			if b.Chart != nil {
				s.renderChartBlock(c.Key(i), b.Chart, seed, inChat)
			}

		case "compare":
			if b.Compare != nil {
				s.renderCompareBlock(c.Key(i), b.Compare, seed)
			}

		case "timeline":
			s.renderTimelineBlock(c.Key(i), b.Steps, seed)

		case "tabs":
			s.renderTabsBlock(c.Key(i), i, b.Tabs, st, seed)

		case "checklist":
			s.renderChecklistBlock(c.Key(i), i, b.Checks, st, seed)

		case "simulator":
			if b.Sim != nil {
				s.renderSimulatorBlock(c.Key(i), i, b.Sim, st, seed)
			}
		}
	}
}

// kpiDeltaColors resolves a KPI delta pill's background/foreground colors.
// Only semantic status tones (ok/warn/danger/neutral) override the card's V6
// single Seed; arbitrary per-KPI color names inherit the card Seed so models
// cannot produce multi-color rainbow KPI rows inside one card.
func kpiDeltaColors(tone string, seed theme.SeedPalette) (bg, fg ui.Color) {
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

func (s *Shell) renderKPIGrid(c *ui.Context, kpis []card.KPI, seed theme.SeedPalette) {
	// Lay out in balanced rows: 2×2 for 4 KPIs (and 2 for 2) so mobile-width cards
	// stay crisp with zero awkward lonely single-tile rows; 3 cols for 3 or 5+.
	cols := 3
	if len(kpis) == 2 || len(kpis) == 4 {
		cols = 2
	}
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
							bg, fg := kpiDeltaColors(k.Tone, seed)
							ui.Text(c, k.Delta).FontSize(10).FontWeight(700).TextColor(fg).
								Background(bg).Radius(999).Padding(1, 6).AlignSelf(ui.Start).SingleLine()
						}
					})
				}
			})
		}
	})
}

func (s *Shell) renderChartBlock(c *ui.Context, spec *card.ChartSpec, seed theme.SeedPalette, inChat bool) {
	// Lead with the card's single Seed; add harmonious V6 Seed primaries only
	// when multi-series or donut charts genuinely need series differentiation.
	palette := []ui.Color{seed.Primary}
	for _, name := range theme.SeedNames {
		if name != seed.Name {
			palette = append(palette, theme.Seed(name).Primary)
		}
	}
	plotH := chartPlotHeight(spec.Height, inChat)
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
		singleSeries := len(spec.Series) <= 1
		for i, ser := range spec.Series {
			col := palette[i%len(palette)]
			// Single-series charts stay 100% locked to the card's V6 Seed;
			// multi-series charts may use per-series Seed tones for clarity.
			if !singleSeries && ser.Tone != "" {
				col = theme.Seed(ser.Tone).Primary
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

func (s *Shell) renderCompareBlock(c *ui.Context, cmp *card.CompareSpec, seed theme.SeedPalette) {
	ui.Column(c).Radius(13).Border(1, theme.Line).Background(theme.Paper2).Clip().Children(func() {
		// Header row
		ui.Row(c.Key("hdr")).Padding(7, 10).Gap(8).Background(theme.Paper3).Children(func() {
			for colIdx, h := range cmp.Headers {
				txt := ui.Text(c.Key(colIdx), h).FontSize(11).FontWeight(750).Grow(1).Basis(0).MinWidth(0).SingleLine()
				if cmp.HighlightCol > 0 && colIdx == cmp.HighlightCol {
					txt.TextColor(seed.Primary)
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
					t := ui.Text(c.Key(colIdx), val).FontSize(11.5).Grow(1).Basis(0).MinWidth(0)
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

func (s *Shell) renderTimelineBlock(c *ui.Context, steps []card.TimelineStep, seed theme.SeedPalette) {
	ui.Column(c).Gap(8).Children(func() {
		for i, st := range steps {
			dotColor := theme.Line
			switch st.Status {
			case "done":
				dotColor = seed.Primary
			case "active":
				dotColor = seed.Primary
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

func (s *Shell) renderTabsBlock(c *ui.Context, blockIdx int, panes []card.TabPane, st *card.UIState, seed theme.SeedPalette) {
	active := st.Tabs[blockIdx]
	if active < 0 || active >= len(panes) {
		active = 0
	}
	labels := make([]string, len(panes))
	for i, p := range panes {
		labels[i] = p.Label
	}
	ui.Column(c).Gap(8).Children(func() {
		if tabsSeed(c, "tabbar", seed, &active, labels...) {
			st.Tabs[blockIdx] = active
			s.invalidate()
		}
		p := panes[active]
		ui.Column(c.Key(active)).Gap(6).Padding(8, 10).Radius(12).Background(theme.Paper2).Children(func() {
			if strings.TrimSpace(p.Text) != "" {
				markdown.View(c, p.Text, s.markdownOpts())
			}
			for j, it := range p.Items {
				ui.Row(c.Key(j)).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Size(6, 6).Radius(3).Background(seed.Primary).Shrink(0)
					ui.Text(c, it.Title).FontSize(12.5).Grow(1).MinWidth(0)
					if it.Meta != "" {
						fine(c, s.localizeDayLabel(it.Meta)).Shrink(0)
					}
				})
			}
			for j, kv := range p.Pairs {
				ui.Row(c.Key(fmt.Sprintf("kv-%d", j))).Gap(10).Children(func() {
					ui.Text(c, kv[0]).FontSize(11.5).TextColor(theme.Ink3).Width(80).Shrink(0)
					ui.Text(c, kv[1]).FontSize(12).Grow(1).MinWidth(0)
				})
			}
		})
	})
}

func (s *Shell) renderChecklistBlock(c *ui.Context, blockIdx int, checks []card.CheckItem, st *card.UIState, seed theme.SeedPalette) {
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
				r := float32(6)
				if done {
					r = 9
				}
				box := ui.Box(c.Key("ck")).Size(18, 18).Radius(r).Border(1.5, theme.Ink3).Shrink(0)
				if done {
					box.Background(seed.Primary).Border(1.5, seed.Primary)
				}
				box.Children(func() {
					if done {
						ui.Icon(c, iconCheck).FontSize(11).TextColor(seed.OnPrimary).Margin(ui.Auto)
					}
				})
				txt := ui.Text(c, ch.Label).FontSize(12.5).FontWeight(600).Grow(1).MinWidth(0)
				if done {
					txt.TextColor(theme.Ink3)
				}
				if ch.Meta != "" {
					fine(c, ch.Meta).Shrink(0)
				}
			}).Clicked() {
				st.Checks[key] = !done
				s.invalidate()
			}
		}
	})
}

func (s *Shell) renderSimulatorBlock(c *ui.Context, blockIdx int, sim *card.SimSpec, st *card.UIState, seed theme.SeedPalette) {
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
				Font(theme.Display).FontSize(13.5).FontWeight(800).TextColor(seed.Primary).FontFeatures("tnum")
		})
		// Progress track
		ui.Box(c.Key("track")).Height(6).Radius(3).Background(theme.Paper3).Clip().Children(func() {
			ui.Box(c).FillHeight().WidthPercent(pct * 100).Radius(3).Background(seed.Primary)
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

func (f *fragment) pinnedCardView(c *ui.Context) {
	cd := f.pinnedCard
	if cd == nil {
		emptyState(c, "Empty card.")
		return
	}
	s := f.s
	var col ui.Element
	ui.Scroll(c).Grow(1).Children(func() {
		col = ui.Column(c.Key("pcol")).FillWidth().MinWidth(0).Gap(10)
		col.Children(func() {
			s.cardBlocksView(c, cd, false)
			if len(cd.Actions) > 0 {
				seed := theme.Seed(cd.Tone)
				ui.Row(c.Key("pacts")).Wrap().Gap(6).Children(func() {
					for i, a := range cd.Actions {
						a := a
						pill := ui.Row(c.Key(i)).Padding(6, 12).Radius(999).Gap(5).AlignItems(ui.Center).
							Background(seed.Container).Border(1, seed.Primary.Alpha(0.24)).
							Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(a.Label)
						fg := seed.OnContainer
						if pill.Hovered() {
							pill.Background(seed.Primary)
							fg = seed.OnPrimary
						}
						if pill.Children(func() {
							if a.Kind == "open" {
								ui.Icon(c, iconWindow).FontSize(11).TextColor(fg)
							} else if a.Kind == "ask" || a.Kind == "fill" {
								ui.Icon(c, iconSpark).FontSize(11).TextColor(fg)
							}
							ui.Text(c, a.Label).FontSize(12).FontWeight(700).TextColor(fg).SingleLine()
						}).Clicked() {
							s.cardAction(cd, a)
						}
					}
				})
			}
		})
	})
	if h := col.LayoutBounds().H; h > 0 {
		f.noteContentHeight(h)
	}
}
