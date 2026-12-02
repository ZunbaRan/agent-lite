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
