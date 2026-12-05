package shell

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/card"
	"agentlite/internal/theme"
)

func TestThemeSwitchingAndPersistence(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.setLanguage(LangEN)
	if theme.Skin() != theme.SkinPaper {
		t.Fatalf("default skin = %q, want %q", theme.Skin(), theme.SkinPaper)
	}

	f := e.s.openFragment("builtin:settings", nil, "test")
	tt := ui.NewTester(f.view, 340, 520)
	settle(tt)

	if err := tt.Click("Dark"); err != nil {
		t.Fatalf("click Dark: %v", err)
	}
	tt.Frame()
	if theme.Skin() != theme.SkinDark {
		t.Fatalf("skin after Dark = %q, want %q", theme.Skin(), theme.SkinDark)
	}
	if got := e.s.Settings().Theme; got != theme.SkinDark {
		t.Fatalf("persisted theme = %q, want %q", got, theme.SkinDark)
	}

	if err := tt.Click("Glass"); err != nil {
		t.Fatalf("click Glass: %v", err)
	}
	tt.Frame()
	if theme.Skin() != theme.SkinGlass {
		t.Fatalf("skin after Glass = %q, want %q", theme.Skin(), theme.SkinGlass)
	}
}

func TestInteractiveUIv2BlocksAndPinToDesktop(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.setLanguage(LangEN)
	cd := card.Card{
		Title: "Q4 Review",
		Tone:  "blue",
		Blocks: []card.Block{
			{Type: "kpi_grid", KPIs: []card.KPI{
				{Label: "ARR", Value: "$142K", Delta: "+38%", Tone: "ok"},
				{Label: "Ret", Value: "94.2%", Delta: "+6.1pp", Tone: "ok"},
			}},
			{Type: "chart", Chart: &card.ChartSpec{
				Kind:   "bar",
				Labels: []string{"Oct", "Nov", "Dec"},
				Series: []card.ChartSeries{{Name: "Rev", Values: []float64{109, 142, 160}}},
				Unit:   "K",
				Height: 120,
			}},
			{Type: "compare", Compare: &card.CompareSpec{
				Headers:      []string{"Item", "Old", "New"},
				Rows:         [][]string{{"Start", "255ms", "2ms"}},
				HighlightCol: 2,
			}},
			{Type: "timeline", Steps: []card.TimelineStep{
				{Time: "P0", Title: "Embed pi-go", Status: "done"},
				{Time: "P1", Title: "Interactive UI", Status: "active"},
			}},
			{Type: "tabs", Tabs: []card.TabPane{
				{Label: "Overview", Text: "Tab one body"},
				{Label: "Metrics", Text: "Tab two body"},
			}},
			{Type: "checklist", Checks: []card.CheckItem{
				{Label: "Verify theme", Done: false},
			}},
			{Type: "simulator", Sim: &card.SimSpec{
				Label: "Growth", Unit: "%", Min: 10, Max: 80, Step: 10, Default: 20,
				OutputLabel: "Annual", OutputUnit: "K",
				Formula: "percent", Base: 100, Factor: 12,
			}},
		},
	}

	e.s.showCard(cd)

	// Render inside chat panel (tall enough to keep all 7 blocks + header in view) and verify blocks & Pin button.
	tt := ui.NewTester(e.s.PanelView, panelW, 1400)
	settle(tt)
	for _, want := range []string{"Q4 Review", "$142K", "Embed pi-go", "Tab one body", "Annual 1440K", "Pin"} {
		if !tt.HasText(want) {
			t.Errorf("chat card missing %q; texts=%q", want, tt.Texts())
		}
	}

	// Interact with tabs, checklist, and simulator locally (zero model calls).
	if err := tt.Click("Metrics"); err != nil {
		t.Fatalf("click Metrics tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Tab two body") {
		t.Errorf("expected Tab two body after switching tab; texts=%q", tt.Texts())
	}

	if err := tt.Click("+"); err != nil {
		t.Fatalf("click simulator +: %v", err)
	}
	tt.Frame()
	// Growth moved 20 -> 30: 100 * 1.3 * 12 = 1560K
	if !tt.HasText("Annual 1560K") {
		t.Errorf("expected updated simulator output Annual 1560K; texts=%q", tt.Texts())
	}

	// Pin to Desktop and verify a standalone pinned fragment opens with shared state.
	if err := tt.Click("Pin"); err != nil {
		t.Fatalf("click Pin: %v", err)
	}
	tt.Frame()
	var pinned *fragment
	for _, f := range e.s.frags.open {
		if f.pinnedCard != nil {
			pinned = f
			break
		}
	}
	if pinned == nil {
		t.Fatalf("expected pinned fragment to open")
	}
	ft := ui.NewTester(pinned.view, 380, 900)
	settle(ft)
	for _, want := range []string{"Q4 Review", "Tab two body", "Annual 1560K"} {
		if !ft.HasText(want) {
			t.Errorf("pinned desktop card missing shared state %q; texts=%q", want, ft.Texts())
		}
	}
	if len(e.fake.Prompts) != 0 {
		t.Errorf("local Interactive UI actions must not trigger model prompts, got %d", len(e.fake.Prompts))
	}
}

func TestInteractiveUIChartClampSingleSeedAndFooterPin(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	// 1. Inline chat charts clamp tall heights to keep header + Pin visible;
	// pinned desktop charts allow taller heights up to 220px.
	if got := chartPlotHeight(200, true); got != 152 {
		t.Errorf("chartPlotHeight(200, inChat=true) = %v, want 152", got)
	}
	if got := chartPlotHeight(0, true); got != 140 {
		t.Errorf("chartPlotHeight(0, inChat=true) = %v, want 140", got)
	}
	if got := chartPlotHeight(200, false); got != 200 {
		t.Errorf("chartPlotHeight(200, inChat=false) = %v, want 200", got)
	}
	if got := chartPlotHeight(320, false); got != 220 {
		t.Errorf("chartPlotHeight(320, inChat=false) = %v, want 220", got)
	}

	// 2. Non-semantic KPI tones lock onto the card's single V6 Seed; semantic tones stay intact.
	seed := theme.Seed("terracotta")
	for _, tone := range []string{"", "teal", "slate", "terracotta"} {
		bg, fg := kpiDeltaColors(tone, seed)
		if bg != seed.Container || fg != seed.OnContainer {
			t.Errorf("kpiDeltaColors(%q) = (%v,%v), want card seed (%v,%v)", tone, bg, fg, seed.Container, seed.OnContainer)
		}
	}
	if bg, fg := kpiDeltaColors("warn", seed); bg != theme.WaitBg || fg != theme.WaitFg {
		t.Errorf("kpiDeltaColors(warn) did not preserve semantic wait colors")
	}
	if bg, fg := kpiDeltaColors("danger", seed); bg != theme.ErrBg || fg != theme.ErrFg {
		t.Errorf("kpiDeltaColors(danger) did not preserve semantic err colors")
	}

	// 3. Tall chart cards expose a bottom-footer "Pin to desktop" button that pins the card.
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	e.s.showCard(card.Card{
		Title: "本周咖啡消费",
		Tone:  "terracotta",
		Blocks: []card.Block{
			{Type: "kpi_grid", KPIs: []card.KPI{
				{Label: "本周总消费", Value: "¥175", Delta: "5 笔", Tone: "terracotta"},
				{Label: "日均消费", Value: "¥35", Delta: "5 天", Tone: "teal"},
			}},
			{Type: "chart", Chart: &card.ChartSpec{
				Kind:   "bar",
				Labels: []string{"周一", "周二", "周三"},
				Series: []card.ChartSeries{{Name: "消费", Tone: "terracotta", Values: []float64{32, 28, 38}}},
				Unit:   "元",
				Height: 200,
			}},
		},
	})
	tt := ui.NewTester(e.s.PanelView, panelW, 640)
	settle(tt)
	if !tt.HasText("Pin to desktop") {
		t.Fatalf("expected footer 'Pin to desktop' button on chart card; texts=%q", tt.Texts())
	}
	if err := tt.Click("Pin to desktop"); err != nil {
		t.Fatalf("click footer Pin to desktop: %v", err)
	}
	tt.Frame()
	pinnedCount := 0
	for _, f := range e.s.frags.open {
		if f.pinnedCard != nil {
			pinnedCount++
		}
	}
	if pinnedCount != 1 {
		t.Fatalf("expected 1 pinned fragment after clicking footer Pin to desktop, got %d", pinnedCount)
	}
}
