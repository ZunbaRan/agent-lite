// Package card is the declarative Interactive UI v2 card schema (ROADMAP_V5
// Phase 1): backward-compatible with v0 (markdown, list, kv) and extended with
// rich static-data interactive blocks (kpi_grid, chart, compare, timeline,
// tabs, checklist, simulator) that can also be pinned onto the desktop.
package card

import (
	"fmt"
	"math"
	"strings"
)

// ArtifactRef links a card to a versioned document without embedding its body.
type ArtifactRef struct {
	ID         string `json:"id"`
	RevisionID string `json:"revision_id,omitempty"`
	OpenMode   string `json:"open_mode,omitempty"`
}

// Card is a result, interactive UI, confirm or setup card in the chat or
// pinned as a floating desktop card.
type Card struct {
	Title       string       `json:"title"`
	Tone        string       `json:"tone,omitempty" jsonschema:"V6 HCT Seed: slate|moss|iris|terracotta|ochre|teal|rose"`
	Width       int          `json:"width,omitempty" jsonschema:"px width; omit for mobile 376px, or 460-640 for wide split-PC modules"`
	Pinnable    *bool        `json:"pinnable,omitempty" jsonschema:"allow desktop pin (default true)"`
	Blocks      []Block      `json:"blocks,omitempty"`
	Actions     []Action     `json:"actions,omitempty"`
	ArtifactRef *ArtifactRef `json:"artifact_ref,omitempty"`

	// Host-only fields (never populated by the model).
	Kind      string   `json:"-"` // "", "confirm", "setup", "error"
	Undo      func()   `json:"-"` // shows an Undo action
	Faded     bool     `json:"-"` // undone or expired
	PoppedOut bool     `json:"-"` // true when tall Interactive UI auto-popped out onto the desktop
	State     *UIState `json:"-"` // local interactive widget state (tabs, checks, simulators)
}

// UIState holds purely local client-side interaction state for a Card.
type UIState struct {
	Tabs   map[int]int     // block index -> active tab index
	Checks map[string]bool // "block:item" -> checked
	SimVal map[int]float64 // block index -> current simulator input value
}

// EnsureState lazily initializes local interaction state from block defaults.
func (c *Card) EnsureState() *UIState {
	if c.State == nil {
		c.State = &UIState{
			Tabs:   map[int]int{},
			Checks: map[string]bool{},
			SimVal: map[int]float64{},
		}
		for i, b := range c.Blocks {
			switch b.Type {
			case "checklist":
				for j, ch := range b.Checks {
					c.State.Checks[checkKey(i, j)] = ch.Done
				}
			case "simulator":
				if b.Sim != nil {
					c.State.SimVal[i] = b.Sim.Default
				}
			}
		}
	}
	return c.State
}

// CheckKey returns the stable key for a checklist item in UIState.Checks.
func CheckKey(blockIdx, itemIdx int) string { return checkKey(blockIdx, itemIdx) }

func checkKey(blockIdx, itemIdx int) string { return fmt.Sprintf("%d:%d", blockIdx, itemIdx) }

// CanPin reports whether the card should expose the "Pin to Desktop" control.
func (c *Card) CanPin() bool {
	if c.Kind != "" || c.Undo != nil {
		return false
	}
	if c.Pinnable != nil {
		return *c.Pinnable
	}
	for _, b := range c.Blocks {
		switch b.Type {
		case "kpi_grid", "chart", "compare", "timeline", "tabs", "checklist", "simulator":
			return true
		}
	}
	return len(c.Blocks) > 0
}

// Block is one visual/interactive section of a Card.
type Block struct {
	Type    string         `json:"type" jsonschema:"markdown|list|kv|kpi_grid|chart|compare|timeline|tabs|checklist|simulator"`
	Text    string         `json:"text,omitempty"`
	Items   []Item         `json:"items,omitempty"`
	Pairs   [][2]string    `json:"pairs,omitempty"`
	KPIs    []KPI          `json:"kpis,omitempty"`
	Chart   *ChartSpec     `json:"chart,omitempty"`
	Compare *CompareSpec   `json:"compare,omitempty"`
	Steps   []TimelineStep `json:"steps,omitempty"`
	Tabs    []TabPane      `json:"tabs,omitempty"`
	Checks  []CheckItem    `json:"checks,omitempty"`
	Sim     *SimSpec       `json:"sim,omitempty"`
}

// Item is a row of a list block.
type Item struct {
	ID    string `json:"id,omitempty"`
	Title string `json:"title"`
	Meta  string `json:"meta,omitempty"`
}

// KPI is one metric tile in a kpi_grid block.
type KPI struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Delta string `json:"delta,omitempty"`
	Tone  string `json:"tone,omitempty"` // ok | warn | danger | neutral
}

// ChartSpec defines a bar, line, area, or donut chart.
type ChartSpec struct {
	Kind   string        `json:"kind"` // bar | line | area | donut
	Labels []string      `json:"labels"`
	Series []ChartSeries `json:"series"`
	Unit   string        `json:"unit,omitempty"`
	Height float32       `json:"height,omitempty"`
}

// ChartSeries is one data series in a ChartSpec.
type ChartSeries struct {
	Name   string    `json:"name,omitempty"`
	Values []float64 `json:"values"`
	Tone   string    `json:"tone,omitempty"`
}

// CompareSpec defines a multi-option comparison matrix.
type CompareSpec struct {
	Headers      []string   `json:"headers"`
	Rows         [][]string `json:"rows"`
	HighlightCol int        `json:"highlight_col,omitempty"` // 1-based column index to highlight (0 = none)
}

// TimelineStep is one milestone in a timeline block.
type TimelineStep struct {
	Time   string `json:"time,omitempty"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	Status string `json:"status,omitempty"` // done | active | pending
}

// TabPane is one selectable tab in a tabs block.
type TabPane struct {
	Label string      `json:"label"`
	Text  string      `json:"text,omitempty"`
	Items []Item      `json:"items,omitempty"`
	Pairs [][2]string `json:"pairs,omitempty"`
}

// CheckItem is an interactive toggleable step in a checklist block.
type CheckItem struct {
	Label string `json:"label"`
	Done  bool   `json:"done,omitempty"`
	Meta  string `json:"meta,omitempty"`
}

// SimSpec defines a client-side live formula simulator with interactive slider/stepper.
type SimSpec struct {
	Label       string  `json:"label"`
	Unit        string  `json:"unit,omitempty"`
	Min         float64 `json:"min"`
	Max         float64 `json:"max"`
	Step        float64 `json:"step,omitempty"`
	Default     float64 `json:"default"`
	OutputLabel string  `json:"output_label"`
	OutputUnit  string  `json:"output_unit,omitempty"`
	Formula     string  `json:"formula,omitempty"` // linear | percent | compound
	Base        float64 `json:"base,omitempty"`
	Factor      float64 `json:"factor,omitempty"`
}

// Compute evaluates the simulator output for input value v.
func (s SimSpec) Compute(v float64) float64 {
	factor := s.Factor
	if factor == 0 {
		factor = 1
	}
	switch s.Formula {
	case "percent":
		return s.Base * (1 + v/100.0) * factor
	case "compound":
		return s.Base * math.Pow(1+v/100.0, factor)
	default: // linear
		return s.Base + v*factor
	}
}

// EffectiveStep returns a positive step size for the simulator.
func (s SimSpec) EffectiveStep() float64 {
	if s.Step > 0 {
		return s.Step
	}
	span := s.Max - s.Min
	if span <= 0 {
		return 1
	}
	step := span / 20
	if step >= 1 {
		return math.Round(step)
	}
	return step
}

// Action is a button on a card.
type Action struct {
	ID          string       `json:"id,omitempty"`
	Label       string       `json:"label"`
	Kind        string       `json:"kind,omitempty"` // copy | open | ask | fill | open_artifact
	Type        string       `json:"type,omitempty"` // alias for Kind
	ArtifactRef *ArtifactRef `json:"artifact_ref,omitempty"`
	Value       string       `json:"value,omitempty"`  // copy: the text
	Target      string       `json:"target,omitempty"` // open: a capability ID
	Prompt      string       `json:"prompt,omitempty"` // ask: message to send; fill: draft prefix to prefill in input
}

// Limits keep cards fast and focused.
const (
	MaxBlocks  = 8
	MaxActions = 4
	MaxItems   = 30
	MaxKPIs    = 6
	MaxTabs    = 6
	MaxSteps   = 12
)

var validBlockTypes = "markdown, list, kv, kpi_grid, chart, compare, timeline, tabs, checklist, simulator"

// CanonicalSeed maps any tone/color alias (or arbitrary hex/unknown string from
// a weak model) into one of the 7 curated V6 Material 3 Expressive HCT Seeds.
func CanonicalSeed(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "", "slate", "blue", "gray", "grey", "indigo", "navy", "neutral", "default":
		return "slate"
	case "moss", "mint", "lime", "green", "emerald", "sage", "olive", "forest":
		return "moss"
	case "iris", "lilac", "purple", "violet", "lavender", "plum", "amethyst":
		return "iris"
	case "terracotta", "tomato", "red", "coral", "orange", "rust", "crimson", "warm":
		return "terracotta"
	case "ochre", "sun", "yellow", "amber", "gold", "mustard", "honey":
		return "ochre"
	case "teal", "cyan", "aqua", "turquoise", "sky", "ocean":
		return "teal"
	case "rose", "pink", "magenta", "berry", "blush", "fuchsia":
		return "rose"
	default:
		return "slate"
	}
}

// Normalize applies weak-model safety-floor auto-healing before validation:
// - harmonizes any arbitrary color/hex/rainbow tone to a single V6 HCT Seed
// - promotes Action.Value -> Action.Prompt on ask/fill actions (common weak-model slip)
// - fills missing Action IDs and missing copy Value
// - clamps Width into [320, 720] and widens 5-column compare cards automatically
// - fixes inverted simulator ranges, missing chart series names, and out-of-bounds indices
func (c *Card) Normalize() []string {
	var fixes []string
	if c == nil {
		return nil
	}
	if strings.TrimSpace(c.Tone) != "" {
		canon := CanonicalSeed(c.Tone)
		if !strings.EqualFold(strings.TrimSpace(c.Tone), canon) {
			fixes = append(fixes, fmt.Sprintf("tone %q→%q", c.Tone, canon))
		}
		c.Tone = canon
	} else {
		c.Tone = "slate"
	}
	if c.Width != 0 {
		if c.Width < 320 {
			c.Width = 320
		} else if c.Width > 720 {
			c.Width = 720
		}
	}
	for i := range c.Blocks {
		b := &c.Blocks[i]
		b.Type = strings.ToLower(strings.TrimSpace(b.Type))
		switch b.Type {
		case "kpi_grid":
			for j := range b.KPIs {
				switch strings.ToLower(strings.TrimSpace(b.KPIs[j].Tone)) {
				case "", "ok", "warn", "danger", "neutral":
					b.KPIs[j].Tone = strings.ToLower(strings.TrimSpace(b.KPIs[j].Tone))
				default:
					// Lock arbitrary rainbow per-KPI colors back to card Seed.
					b.KPIs[j].Tone = ""
				}
			}
		case "chart":
			if b.Chart != nil {
				b.Chart.Kind = strings.ToLower(strings.TrimSpace(b.Chart.Kind))
				if b.Chart.Kind == "pie" {
					b.Chart.Kind = "donut"
					fixes = append(fixes, "chart kind pie→donut")
				}
				for j := range b.Chart.Series {
					if strings.TrimSpace(b.Chart.Series[j].Name) == "" {
						b.Chart.Series[j].Name = fmt.Sprintf("Series %d", j+1)
					}
					if b.Chart.Series[j].Tone != "" {
						b.Chart.Series[j].Tone = CanonicalSeed(b.Chart.Series[j].Tone)
					}
					if len(b.Chart.Labels) > 0 && len(b.Chart.Series[j].Values) > len(b.Chart.Labels) {
						b.Chart.Series[j].Values = b.Chart.Series[j].Values[:len(b.Chart.Labels)]
					}
				}
			}
		case "compare":
			if b.Compare != nil {
				if len(b.Compare.Headers) == 5 && c.Width == 0 {
					c.Width = 520 // smart split-PC width floor for 5-column compare tables
				}
				if b.Compare.HighlightCol < 0 || b.Compare.HighlightCol >= len(b.Compare.Headers) {
					b.Compare.HighlightCol = 0
				}
			}
		case "simulator":
			if b.Sim != nil {
				if b.Sim.Max < b.Sim.Min {
					b.Sim.Min, b.Sim.Max = b.Sim.Max, b.Sim.Min
					fixes = append(fixes, "swapped inverted simulator min/max")
				}
				if b.Sim.Default < b.Sim.Min {
					b.Sim.Default = b.Sim.Min
				} else if b.Sim.Default > b.Sim.Max {
					b.Sim.Default = b.Sim.Max
				}
				switch strings.ToLower(strings.TrimSpace(b.Sim.Formula)) {
				case "", "linear", "percent", "compound":
					b.Sim.Formula = strings.ToLower(strings.TrimSpace(b.Sim.Formula))
				default:
					b.Sim.Formula = "linear"
				}
			}
		}
	}
	seenIDs := map[string]bool{}
	for i := range c.Actions {
		a := &c.Actions[i]
		a.Kind = strings.ToLower(strings.TrimSpace(a.Kind))
		a.Type = strings.ToLower(strings.TrimSpace(a.Type))
		if a.Kind == "" {
			a.Kind = a.Type
		}
		if a.Kind == "open_artifact" {
			if a.Type == "" {
				a.Type = a.Kind
			}
			if a.ArtifactRef == nil && strings.TrimSpace(a.Target) != "" {
				a.Target = strings.TrimSpace(a.Target)
				a.ArtifactRef = &ArtifactRef{ID: a.Target}
			}
			if a.ArtifactRef != nil && strings.TrimSpace(a.Target) == "" {
				a.Target = a.ArtifactRef.ID
			}
		}
		if strings.TrimSpace(a.ID) == "" || seenIDs[a.ID] {
			a.ID = fmt.Sprintf("act-%d", i+1)
		}
		seenIDs[a.ID] = true
		switch a.Kind {
		case "ask", "fill":
			if strings.TrimSpace(a.Prompt) == "" && strings.TrimSpace(a.Value) != "" {
				a.Prompt = a.Value
				fixes = append(fixes, fmt.Sprintf("actions[%d]: promoted value→prompt", i))
			}
		case "copy":
			if strings.TrimSpace(a.Value) == "" {
				a.Value = c.Text()
			}
		}
	}
	return fixes
}

// CheckDesignFloor enforces V6 UX density guardrails for agent-generated cards
// so weak models cannot emit overcrowded kitchen-sink cards. Errors include
// direct UX Designer guidance (split into 2 cards or use tabs) for 1-shot repair.
func (c Card) CheckDesignFloor() error {
	var errs []string
	if len(c.Blocks) > 5 {
		errs = append(errs, fmt.Sprintf("card has %d blocks (max 5 for a readable ~2/3-screen card); split into 2 focused show_card calls or consolidate into a tabs block", len(c.Blocks)))
	}
	for i, b := range c.Blocks {
		switch b.Type {
		case "kpi_grid":
			if len(b.KPIs) > 4 {
				errs = append(errs, fmt.Sprintf("blocks[%d]: kpi_grid has %d KPIs (max 4 for balanced 2x2 or 3-col mobile layout); keep the top 3-4 metrics or split into a second card", i, len(b.KPIs)))
			}
		case "compare":
			if b.Compare != nil && len(b.Compare.Headers) > 5 {
				errs = append(errs, fmt.Sprintf("blocks[%d]: compare has %d columns (max 5 to prevent horizontal overflow); summarize to <=4 columns or split into tabs", i, len(b.Compare.Headers)))
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("design floor: %s", strings.Join(errs, "; "))
	}
	return nil
}

// Validate checks a card from the agent and returns an error the model can
// act on: what was expected, what came, and the valid options. isOpenable
// reports whether a capability ID can be opened.
func (c Card) Validate(isOpenable func(id string) bool) error {
	var errs []string
	if strings.TrimSpace(c.Title) == "" {
		errs = append(errs, "title is required")
	}
	if c.ArtifactRef != nil && strings.TrimSpace(c.ArtifactRef.ID) == "" {
		errs = append(errs, "artifact_ref.id is required")
	}
	if len(c.Blocks) == 0 && len(c.Actions) == 0 {
		errs = append(errs, "a card needs at least one block or action")
	}
	if len(c.Blocks) > MaxBlocks {
		errs = append(errs, fmt.Sprintf("at most %d blocks, got %d", MaxBlocks, len(c.Blocks)))
	}
	if len(c.Actions) > MaxActions {
		errs = append(errs, fmt.Sprintf("at most %d actions, got %d", MaxActions, len(c.Actions)))
	}
	for i, b := range c.Blocks {
		switch b.Type {
		case "markdown":
			if strings.TrimSpace(b.Text) == "" {
				errs = append(errs, fmt.Sprintf("blocks[%d]: markdown needs text", i))
			}
		case "list":
			if len(b.Items) == 0 || len(b.Items) > MaxItems {
				errs = append(errs, fmt.Sprintf("blocks[%d]: list needs 1 to %d items, got %d", i, MaxItems, len(b.Items)))
			}
			for j, it := range b.Items {
				if strings.TrimSpace(it.Title) == "" {
					errs = append(errs, fmt.Sprintf("blocks[%d].items[%d]: title is required", i, j))
				}
			}
		case "kv":
			if len(b.Pairs) == 0 {
				errs = append(errs, fmt.Sprintf("blocks[%d]: kv needs pairs, as [[\"Due\",\"18:00\"]]", i))
			}
		case "kpi_grid":
			if len(b.KPIs) == 0 || len(b.KPIs) > MaxKPIs {
				errs = append(errs, fmt.Sprintf("blocks[%d]: kpi_grid needs 1 to %d kpis, got %d", i, MaxKPIs, len(b.KPIs)))
			}
			for j, k := range b.KPIs {
				if strings.TrimSpace(k.Label) == "" || strings.TrimSpace(k.Value) == "" {
					errs = append(errs, fmt.Sprintf("blocks[%d].kpis[%d]: label and value are required", i, j))
				}
			}
		case "chart":
			if b.Chart == nil {
				errs = append(errs, fmt.Sprintf("blocks[%d]: chart needs chart spec", i))
				continue
			}
			switch b.Chart.Kind {
			case "bar", "line", "area", "donut":
			default:
				errs = append(errs, fmt.Sprintf("blocks[%d].chart: kind must be bar|line|area|donut, got %q", i, b.Chart.Kind))
			}
			if len(b.Chart.Labels) == 0 {
				errs = append(errs, fmt.Sprintf("blocks[%d].chart: labels must not be empty", i))
			}
			if len(b.Chart.Series) == 0 {
				errs = append(errs, fmt.Sprintf("blocks[%d].chart: series must not be empty", i))
			}
			for j, s := range b.Chart.Series {
				if len(s.Values) == 0 {
					errs = append(errs, fmt.Sprintf("blocks[%d].chart.series[%d]: values must not be empty", i, j))
				}
			}
		case "compare":
			if b.Compare == nil || len(b.Compare.Headers) < 2 || len(b.Compare.Rows) == 0 {
				errs = append(errs, fmt.Sprintf("blocks[%d]: compare needs at least 2 headers and 1 row", i))
			}
		case "timeline":
			if len(b.Steps) == 0 || len(b.Steps) > MaxSteps {
				errs = append(errs, fmt.Sprintf("blocks[%d]: timeline needs 1 to %d steps, got %d", i, MaxSteps, len(b.Steps)))
			}
			for j, st := range b.Steps {
				if strings.TrimSpace(st.Title) == "" {
					errs = append(errs, fmt.Sprintf("blocks[%d].steps[%d]: title is required", i, j))
				}
			}
		case "tabs":
			if len(b.Tabs) == 0 || len(b.Tabs) > MaxTabs {
				errs = append(errs, fmt.Sprintf("blocks[%d]: tabs needs 1 to %d tabs, got %d", i, MaxTabs, len(b.Tabs)))
			}
			for j, tb := range b.Tabs {
				if strings.TrimSpace(tb.Label) == "" {
					errs = append(errs, fmt.Sprintf("blocks[%d].tabs[%d]: label is required", i, j))
				}
			}
		case "checklist":
			if len(b.Checks) == 0 || len(b.Checks) > MaxItems {
				errs = append(errs, fmt.Sprintf("blocks[%d]: checklist needs 1 to %d checks, got %d", i, MaxItems, len(b.Checks)))
			}
			for j, ch := range b.Checks {
				if strings.TrimSpace(ch.Label) == "" {
					errs = append(errs, fmt.Sprintf("blocks[%d].checks[%d]: label is required", i, j))
				}
			}
		case "simulator":
			if b.Sim == nil {
				errs = append(errs, fmt.Sprintf("blocks[%d]: simulator needs sim spec", i))
				continue
			}
			if strings.TrimSpace(b.Sim.Label) == "" || strings.TrimSpace(b.Sim.OutputLabel) == "" {
				errs = append(errs, fmt.Sprintf("blocks[%d].sim: label and output_label are required", i))
			}
			if b.Sim.Max <= b.Sim.Min {
				errs = append(errs, fmt.Sprintf("blocks[%d].sim: max (%v) must be greater than min (%v)", i, b.Sim.Max, b.Sim.Min))
			}
		default:
			errs = append(errs, fmt.Sprintf("blocks[%d]: unknown type %q; valid types: %s", i, b.Type, validBlockTypes))
		}
	}
	ids := map[string]bool{}
	for i, a := range c.Actions {
		if a.Label == "" {
			errs = append(errs, fmt.Sprintf("actions[%d]: label is required", i))
		}
		if a.ID != "" && ids[a.ID] {
			errs = append(errs, fmt.Sprintf("actions[%d]: id %q is used twice", i, a.ID))
		}
		ids[a.ID] = true
		kind := a.Kind
		if kind == "" {
			kind = a.Type
		} else if a.Type != "" && kind != a.Type {
			errs = append(errs, fmt.Sprintf("actions[%d]: conflicting kind and type", i))
		}
		if a.ArtifactRef != nil && strings.TrimSpace(a.ArtifactRef.ID) == "" {
			errs = append(errs, fmt.Sprintf("actions[%d]: artifact_ref.id is required", i))
		}
		switch kind {
		case "open_artifact":
			if a.ArtifactRef == nil && strings.TrimSpace(a.Target) == "" {
				errs = append(errs, fmt.Sprintf("actions[%d]: open_artifact needs target or artifact_ref.id", i))
			} else if a.ArtifactRef != nil && strings.TrimSpace(a.Target) != "" && a.Target != a.ArtifactRef.ID {
				errs = append(errs, fmt.Sprintf("actions[%d]: target and artifact_ref.id disagree", i))
			}
		case "copy":
			if a.Value == "" {
				errs = append(errs, fmt.Sprintf("actions[%d]: copy needs value, the text to copy", i))
			}
		case "open":
			if !isOpenable(a.Target) {
				errs = append(errs, fmt.Sprintf("actions[%d]: open needs target, a capability ID of kind open (as todo:list); got %q", i, a.Target))
			}
		case "ask":
			if strings.TrimSpace(a.Prompt) == "" {
				errs = append(errs, fmt.Sprintf("actions[%d]: ask needs prompt, the message to send when clicked", i))
			}
		case "fill":
			if strings.TrimSpace(a.Prompt) == "" {
				errs = append(errs, fmt.Sprintf("actions[%d]: fill needs prompt, the starter text to prefill into the input box", i))
			}
		default:
			errs = append(errs, fmt.Sprintf("actions[%d]: unknown kind %q; valid kinds: copy, open, open_artifact, ask, fill", i, kind))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid card: %s", strings.Join(errs, "; "))
	}
	return nil
}

// Text is the card as plain text, for copying and tests.
func (c Card) Text() string {
	var b strings.Builder
	b.WriteString(c.Title)
	for _, bl := range c.Blocks {
		b.WriteString("\n")
		switch bl.Type {
		case "markdown":
			b.WriteString(bl.Text)
		case "list":
			for _, it := range bl.Items {
				b.WriteString("• " + it.Title)
				if it.Meta != "" {
					b.WriteString(" (" + it.Meta + ")")
				}
				b.WriteString("\n")
			}
		case "kv":
			for _, p := range bl.Pairs {
				b.WriteString(p[0] + ": " + p[1] + "\n")
			}
		case "kpi_grid":
			for _, k := range bl.KPIs {
				b.WriteString(k.Label + ": " + k.Value)
				if k.Delta != "" {
					b.WriteString(" (" + k.Delta + ")")
				}
				b.WriteString("\n")
			}
		case "chart":
			if bl.Chart != nil {
				for _, s := range bl.Chart.Series {
					b.WriteString(s.Name + ": ")
					for i, v := range s.Values {
						if i > 0 {
							b.WriteString(", ")
						}
						if i < len(bl.Chart.Labels) {
							b.WriteString(bl.Chart.Labels[i] + "=")
						}
						b.WriteString(fmt.Sprintf("%g%s", v, bl.Chart.Unit))
					}
					b.WriteString("\n")
				}
			}
		case "compare":
			if bl.Compare != nil {
				b.WriteString(strings.Join(bl.Compare.Headers, " | ") + "\n")
				for _, r := range bl.Compare.Rows {
					b.WriteString(strings.Join(r, " | ") + "\n")
				}
			}
		case "timeline":
			for _, st := range bl.Steps {
				if st.Time != "" {
					b.WriteString("[" + st.Time + "] ")
				}
				b.WriteString(st.Title)
				if st.Detail != "" {
					b.WriteString(" — " + st.Detail)
				}
				b.WriteString("\n")
			}
		case "tabs":
			for _, tb := range bl.Tabs {
				b.WriteString("[" + tb.Label + "] " + tb.Text + "\n")
			}
		case "checklist":
			for _, ch := range bl.Checks {
				mark := "[ ] "
				if ch.Done {
					mark = "[x] "
				}
				b.WriteString(mark + ch.Label + "\n")
			}
		case "simulator":
			if bl.Sim != nil {
				v := bl.Sim.Default
				b.WriteString(fmt.Sprintf("%s: %g%s → %s: %g%s\n",
					bl.Sim.Label, v, bl.Sim.Unit, bl.Sim.OutputLabel, bl.Sim.Compute(v), bl.Sim.OutputUnit))
			}
		}
	}
	return strings.TrimSpace(b.String())
}
