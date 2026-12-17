package card

import (
	"math"
	"strings"
	"testing"
)

func TestValidateInteractiveUIv2(t *testing.T) {
	openable := func(id string) bool { return id == "todo:list" }

	good := Card{
		Title: "Q4 Growth Snapshot",
		Tone:  "blue",
		Blocks: []Block{
			{Type: "kpi_grid", KPIs: []KPI{
				{Label: "MRR", Value: "$142K", Delta: "+38%", Tone: "ok"},
				{Label: "Retention", Value: "94.2%", Delta: "+6.1pp", Tone: "ok"},
			}},
			{Type: "chart", Chart: &ChartSpec{
				Kind:   "bar",
				Labels: []string{"Oct", "Nov", "Dec"},
				Series: []ChartSeries{{Name: "ARR", Values: []float64{109, 142, 160}}},
				Unit:   "K",
			}},
			{Type: "compare", Compare: &CompareSpec{
				Headers:      []string{"Feature", "Node Pi", "pi-go"},
				Rows:         [][]string{{"Startup", "255ms", "2ms"}, {"Memory", "180MB", "<10MB"}},
				HighlightCol: 2,
			}},
			{Type: "timeline", Steps: []TimelineStep{
				{Time: "P0", Title: "Embed pi-go", Status: "done"},
				{Time: "P1", Title: "Interactive UI v2", Status: "active"},
			}},
			{Type: "tabs", Tabs: []TabPane{
				{Label: "Summary", Text: "Ready to ship."},
				{Label: "Details", Pairs: [][2]string{{"Owner", "Core"}}},
			}},
			{Type: "checklist", Checks: []CheckItem{
				{Label: "Run vet", Done: true},
				{Label: "Ship release", Done: false},
			}},
			{Type: "simulator", Sim: &SimSpec{
				Label: "Q1 Growth", Unit: "%", Min: 10, Max: 80, Step: 5, Default: 38,
				OutputLabel: "Projected ARR", OutputUnit: "K",
				Formula: "percent", Base: 142, Factor: 12,
			}},
		},
		Actions: []Action{
			{ID: "open", Label: "Open todos", Kind: "open", Target: "todo:list"},
		},
	}

	if err := good.Validate(openable); err != nil {
		t.Fatalf("expected valid Interactive UI v2 card, got: %v", err)
	}
	if !good.CanPin() {
		t.Errorf("expected interactive card to be pinnable")
	}
	txt := good.Text()
	for _, want := range []string{"Q4 Growth Snapshot", "MRR: $142K", "Embed pi-go", "[x] Run vet"} {
		if !strings.Contains(txt, want) {
			t.Errorf("Card.Text missing %q:\n%s", want, txt)
		}
	}

	// Verify simulator percent formula: 142 * 1.38 * 12 = 2351.52
	got := good.Blocks[6].Sim.Compute(38)
	if math.Abs(got-2351.52) > 0.01 {
		t.Errorf("Sim.Compute(38) = %v, want ~2351.52", got)
	}
}

func TestValidateErrorsAreActionable(t *testing.T) {
	bad := Card{
		Title: "Broken",
		Blocks: []Block{
			{Type: "chart", Chart: &ChartSpec{Kind: "pie"}},
			{Type: "simulator", Sim: &SimSpec{Label: "X", OutputLabel: "Y", Min: 10, Max: 5}},
		},
	}
	err := bad.Validate(func(string) bool { return false })
	if err == nil {
		t.Fatal("expected validation error")
	}
	msg := err.Error()
	for _, want := range []string{"bar|line|area|donut", "labels must not be empty", "max (5) must be greater than min (10)"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error missing %q: %s", want, msg)
		}
	}
}

func TestParseFlexibleHealsWeakModelSlips(t *testing.T) {
	// 1. Double-encoded JSON string + top-level width + simulator alias + checklist items alias
	raw := []byte(`{"width": 540, "card": "{\"title\":\"Budget\",\"tone\":\"neon-purple\",\"blocks\":[{\"type\":\"simulator\",\"title\":\"Monthly\",\"simulator\":{\"label\":\"Save\",\"min\":1000,\"max\":5000,\"default\":2000,\"output_label\":\"Months\",\"factor\":12}},{\"type\":\"checklist\",\"items\":[{\"title\":\"Pack passport\",\"done\":true}]}],\"actions\":[{\"label\":\"Refine\",\"kind\":\"fill\",\"value\":\"帮我调低预算\"}]}"}`)
	cd, fixes, err := ParseFlexible(raw)
	if err != nil {
		t.Fatalf("ParseFlexible failed: %v", err)
	}
	if len(fixes) == 0 {
		t.Errorf("expected non-empty auto-heal fixes")
	}
	if cd.Width != 540 {
		t.Errorf("width = %d, want 540", cd.Width)
	}
	if cd.Tone != "slate" && cd.Tone != "iris" {
		t.Errorf("tone = %q, want canonical seed", cd.Tone)
	}
	if cd.Blocks[0].Sim == nil || cd.Blocks[0].Sim.OutputLabel != "Months" {
		t.Errorf("simulator alias not healed: %+v", cd.Blocks[0])
	}
	if len(cd.Blocks[1].Checks) != 1 || cd.Blocks[1].Checks[0].Label != "Pack passport" {
		t.Errorf("checklist items alias not healed: %+v", cd.Blocks[1])
	}
	if cd.Actions[0].Prompt != "帮我调低预算" || cd.Actions[0].ID == "" {
		t.Errorf("action fill.value->prompt not healed: %+v", cd.Actions[0])
	}
	if err := cd.Validate(func(string) bool { return false }); err != nil {
		t.Errorf("healed card failed Validate: %v", err)
	}

	// 2. Compare columns->headers + flattened compare fields
	raw2 := []byte(`{"card":{"title":"Macs","tone":"teal","blocks":[{"type":"compare","columns":["Model","RAM","Price"],"rows":[["Air","24G","9999"]]}]}}`)
	cd2, _, err := ParseFlexible(raw2)
	if err != nil {
		t.Fatalf("ParseFlexible(compare) failed: %v", err)
	}
	if cd2.Blocks[0].Compare == nil || len(cd2.Blocks[0].Compare.Headers) != 3 {
		t.Fatalf("compare alias not healed: %+v", cd2.Blocks[0])
	}
}

// Both spellings of open_artifact survive parsing without a capability lookup.
func TestOpenArtifact(t *testing.T) {
	c, _, err := ParseFlexible([]byte(`{"artifact_ref":{"id":"a"},"card":{"title":"Report","actions":[
		{"label":"Preview","type":"open_artifact","artifact_ref":{"id":"a","revision_id":"r","open_mode":"preview"}},
		{"label":"Latest","kind":"open_artifact","target":"b"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(nil); err != nil {
		t.Fatal(err)
	}
	if c.ArtifactRef == nil || c.ArtifactRef.ID != "a" || len(c.Actions) != 2 ||
		c.Actions[1].ArtifactRef == nil || c.Actions[1].ArtifactRef.ID != "b" ||
		c.Actions[0].Kind != "open_artifact" || c.Actions[0].Target != "a" ||
		c.Actions[0].ArtifactRef == nil || *c.Actions[0].ArtifactRef != (ArtifactRef{ID: "a", RevisionID: "r", OpenMode: "preview"}) {
		t.Fatalf("lost reference: %+v", c)
	}
	c.Actions = []Action{{Label: "Open", Type: "open_artifact", Target: "a"}}
	if err := c.Validate(nil); err != nil {
		t.Fatal(err)
	}
	c.Actions[0].Target = " "
	if c.Validate(nil) == nil {
		t.Fatal("accepted missing target")
	}
	c.Actions[0].ArtifactRef = &ArtifactRef{ID: "b"}
	c.Actions[0].Target = "a"
	if c.Validate(nil) == nil {
		t.Fatal("accepted conflicting targets")
	}
	c.Actions[0].Target = "b"
	c.ArtifactRef.ID = ""
	if c.Validate(nil) == nil {
		t.Fatal("accepted empty card artifact ID")
	}
}
