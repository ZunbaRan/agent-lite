// Package plugindsl defines the L2 declarative plugin view schema (views.json),
// cross-file bundle validation (manifest.json + schema.pb.json + views.json),
// KPI aggregation helpers, and atomic plugin bundle installation.
package plugindsl

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"agentlite/internal/pbhost"
	"agentlite/internal/plugin"
	"agentlite/internal/store"
)

// ViewsSpec is the root structure of views.json for an L2 declarative plugin.
type ViewsSpec struct {
	Views []ViewSpec `json:"views"`
}

// ViewSpec defines one renderable L2 card view (addressed by plugin:view ID).
type ViewSpec struct {
	ID             string         `json:"id"`                         // e.g. "ledger:main"
	Title          string         `json:"title,omitempty"`            // card title
	Template       string         `json:"template,omitempty"`         // "master_detail" | "summary"
	Collection     string         `json:"collection"`                 // collection name in schema.pb.json
	PreferredWidth int            `json:"preferred_width,omitempty"`  // optional desktop card width in px (omit for mobile-friendly ~360px; 460-680 for wide PC split modules)
	TitleField     string         `json:"title_field,omitempty"`      // primary row text field
	SubtitleField string         `json:"subtitle_field,omitempty"` // secondary row field
	BadgeField    string         `json:"badge_field,omitempty"`    // tag/select badge field
	ValueField    string         `json:"value_field,omitempty"`    // numeric/amount field shown on right
	ValuePrefix   string         `json:"value_prefix,omitempty"`   // e.g. "¥" or "$"
	CheckField    string         `json:"check_field,omitempty"`    // optional bool field for one-click checkbox
	FilterField   string         `json:"filter_field,omitempty"`   // optional select field rendered as filter pills
	SummaryKPIs   []SummaryKPI   `json:"summary_kpis,omitempty"`   // live computed KPI strip at top of card
	QuickAdd      []QuickAddItem `json:"quick_add,omitempty"`      // inline quick-create fields
	DetailFields  []string       `json:"detail_fields,omitempty"`  // fields editable in horizontal Master-Detail sidecar
}

// SummaryKPI defines one live-aggregated KPI tile over a collection's records.
type SummaryKPI struct {
	Label  string `json:"label"`
	Op     string `json:"op"`               // "count" | "sum" | "avg" | "count_true"
	Field  string `json:"field,omitempty"`  // required for sum / avg / count_true
	Prefix string `json:"prefix,omitempty"` // e.g. "¥"
	Suffix string `json:"suffix,omitempty"` // e.g. "%"
	Tone   string `json:"tone,omitempty"`   // ok | warn | danger | neutral
}

// QuickAddItem configures one field in the card's inline quick-add bar.
type QuickAddItem struct {
	Field       string `json:"field"`
	Placeholder string `json:"placeholder,omitempty"`
}

// Bundle groups all four files that make up a complete L2 self-built App.
type Bundle struct {
	Manifest    plugin.Manifest             `json:"manifest"`
	Schema      pbhost.Schema               `json:"schema"`
	Views       ViewsSpec                   `json:"views"`
	SkillMD     string                      `json:"skill_md,omitempty"`
	SeedRecords map[string][]map[string]any `json:"seed_records,omitempty"`
}

// View looks up a ViewSpec by fragment ID (falling back to the first view).
func (v ViewsSpec) View(id string) (ViewSpec, bool) {
	for _, vw := range v.Views {
		if vw.ID == id {
			return vw, true
		}
	}
	if len(v.Views) > 0 {
		return v.Views[0], true
	}
	return ViewSpec{}, false
}

// LoadViews reads and parses views.json from path.
func LoadViews(path string) (ViewsSpec, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return ViewsSpec{}, err
	}
	var spec ViewsSpec
	if err := json.Unmarshal(b, &spec); err != nil {
		return ViewsSpec{}, fmt.Errorf("parse views.json: %w", err)
	}
	return spec, nil
}

// LoadSchema reads and parses schema.pb.json from path.
func LoadSchema(path string) (pbhost.Schema, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return pbhost.Schema{}, err
	}
	var s pbhost.Schema
	if err := json.Unmarshal(b, &s); err != nil {
		return pbhost.Schema{}, fmt.Errorf("parse schema.pb.json: %w", err)
	}
	return s, nil
}

// ParseBundleFlexible decodes an L2 Bundle JSON payload tolerating harmless
// extra keys (like "label" on a ViewSpec, mapped to "title") before running
// NormalizeBundle.
func ParseBundleFlexible(raw []byte) (Bundle, []string, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return Bundle{}, nil, fmt.Errorf("invalid bundle JSON: %w", err)
	}
	if vRaw, ok := top["views"]; ok {
		var vwObj map[string]json.RawMessage
		if json.Unmarshal(vRaw, &vwObj) == nil {
			if listRaw, ok := vwObj["views"]; ok {
				var items []map[string]json.RawMessage
				if json.Unmarshal(listRaw, &items) == nil {
					for i := range items {
						if _, hasT := items[i]["title"]; !hasT {
							if lbl, ok := items[i]["label"]; ok {
								items[i]["title"] = lbl
							}
						}
					}
					if b, err := json.Marshal(items); err == nil {
						vwObj["views"] = b
						if b2, err := json.Marshal(vwObj); err == nil {
							top["views"] = b2
						}
					}
				}
			}
		}
	}
	rebuilt, err := json.Marshal(top)
	if err != nil {
		return Bundle{}, nil, err
	}
	var b Bundle
	if err := json.Unmarshal(rebuilt, &b); err != nil {
		return Bundle{}, nil, fmt.Errorf("decode bundle: %w", err)
	}
	fixes := NormalizeBundle(&b)
	return b, fixes, nil
}

// NormalizeBundle applies weak-model safety-floor auto-healing to an L2 plugin
// bundle before validation: harmonizes any invalid/rainbow tones to a single
// canonical V6 HCT Seed (including all board slots), fills missing defaults
// (kind, category, version, primary_view, primary capability), and clamps
// preferred_width safely into [320, 720].
func NormalizeBundle(b *Bundle) []string {
	if b == nil {
		return nil
	}
	var fixes []string
	if canon, ok := plugin.CanonicalTone(b.Manifest.Tone); ok {
		b.Manifest.Tone = canon
	} else {
		old := b.Manifest.Tone
		b.Manifest.Tone = fallbackSeed(old)
		if strings.TrimSpace(old) != "" {
			fixes = append(fixes, fmt.Sprintf("manifest.tone %q→%q", old, b.Manifest.Tone))
		}
	}
	if canon, ok := plugin.CanonicalIcon(b.Manifest.Icon); ok {
		b.Manifest.Icon = canon
	} else {
		old := b.Manifest.Icon
		b.Manifest.Icon = plugin.InferIcon(b.Manifest.ID, b.Manifest.Name, b.Manifest.Description)
		if strings.TrimSpace(old) != "" {
			fixes = append(fixes, fmt.Sprintf("manifest.icon %q→%q", old, b.Manifest.Icon))
		}
	}
	if b.Manifest.Kind == "" {
		b.Manifest.Kind = plugin.KindL2
	}
	if b.Manifest.Category == "" {
		b.Manifest.Category = plugin.CategoryCustom
	}
	if b.Manifest.Version == "" {
		b.Manifest.Version = "1.0.0"
	}
	prefixViewID := func(raw string) string {
		raw = strings.TrimSpace(raw)
		if raw != "" && !strings.Contains(raw, ":") && b.Manifest.ID != "" {
			fixes = append(fixes, fmt.Sprintf("view_id %q→%q", raw, b.Manifest.ID+":"+raw))
			return b.Manifest.ID + ":" + raw
		}
		return raw
	}
	for i := range b.Views.Views {
		vw := &b.Views.Views[i]
		vw.ID = prefixViewID(vw.ID)
		if vw.PreferredWidth != 0 {
			if vw.PreferredWidth < 320 {
				vw.PreferredWidth = 320
			} else if vw.PreferredWidth > 720 {
				vw.PreferredWidth = 720
			}
		}
		if vw.Template == "" {
			vw.Template = "master_detail"
		}
	}
	if b.Manifest.PrimaryView == "" && len(b.Views.Views) > 0 {
		b.Manifest.PrimaryView = b.Views.Views[0].ID
		fixes = append(fixes, "inferred primary_view")
	} else {
		b.Manifest.PrimaryView = prefixViewID(b.Manifest.PrimaryView)
	}
	if b.Manifest.Board != nil {
		for i := range b.Manifest.Board.Slots {
			sl := &b.Manifest.Board.Slots[i]
			sl.FragmentID = prefixViewID(sl.FragmentID)
			if sl.Tone != b.Manifest.Tone {
				sl.Tone = b.Manifest.Tone
				fixes = append(fixes, fmt.Sprintf("board.slots[%d].tone→%s", i, b.Manifest.Tone))
			}
			if sl.ColSpan <= 0 {
				sl.ColSpan = 6
			} else if sl.ColSpan > 12 {
				sl.ColSpan = 12
			}
		}
	}
	for i := range b.Manifest.Capabilities {
		c := &b.Manifest.Capabilities[i]
		c.ID = prefixViewID(c.ID)
		if c.Fragment != "" {
			c.Fragment = prefixViewID(c.Fragment)
		}
	}
	// Ensure EVERY declared view is exposed as an open capability so show_card
	// actions and chips can open any view of a multi-module PC system.
	haveCap := map[string]bool{}
	for _, c := range b.Manifest.Capabilities {
		haveCap[c.ID] = true
	}
	for _, vw := range b.Views.Views {
		if vw.ID == "" || haveCap[vw.ID] {
			continue
		}
		haveCap[vw.ID] = true
		label := vw.Title
		if label == "" {
			label = b.Manifest.Name
		}
		if label == "" {
			label = vw.ID
		}
		when := "the user wants to open or view " + label
		if vw.ID == b.Manifest.PrimaryView && b.Manifest.Description != "" {
			when = b.Manifest.Description
		}
		b.Manifest.Capabilities = append(b.Manifest.Capabilities, plugin.CapabilityDef{
			ID:       vw.ID,
			Kind:     "open",
			Label:    label,
			When:     when,
			Fragment: vw.ID,
		})
	}
	return fixes
}

func fallbackSeed(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "green", "emerald", "sage", "olive":
		return "moss"
	case "purple", "violet", "lavender":
		return "iris"
	case "red", "coral", "orange", "warm":
		return "terracotta"
	case "yellow", "amber", "gold":
		return "ochre"
	case "cyan", "aqua", "sky":
		return "teal"
	case "magenta", "berry":
		return "rose"
	default:
		return "slate"
	}
}

// ValidateBundle checks manifest + schema + views together, including all cross-file
// collection and field references, returning actionable errors for agent self-repair.
func ValidateBundle(b Bundle) error {
	var errs []string
	if err := b.Manifest.Validate(); err != nil {
		errs = append(errs, err.Error())
	}
	if err := b.Schema.Validate(); err != nil {
		errs = append(errs, err.Error())
	}
	if len(b.Views.Views) == 0 {
		errs = append(errs, "views.json requires at least one view")
	}

	viewIDs := map[string]bool{}
	for i, vw := range b.Views.Views {
		if strings.TrimSpace(vw.ID) == "" || !strings.Contains(vw.ID, ":") {
			errs = append(errs, fmt.Sprintf("views[%d].id must use app:view format, got %q", i, vw.ID))
		}
		viewIDs[vw.ID] = true
		switch vw.Template {
		case "master_detail", "summary":
		default:
			errs = append(errs, fmt.Sprintf("views[%d].template must be master_detail|summary, got %q", i, vw.Template))
		}
		col, ok := b.Schema.Collection(vw.Collection)
		if !ok {
			errs = append(errs, fmt.Sprintf("views[%d].collection %q does not exist in schema.pb.json", i, vw.Collection))
			continue
		}
		hasField := func(name string) bool {
			for _, f := range col.Fields {
				if f.Name == name {
					return true
				}
			}
			return false
		}
		checkFieldRef := func(role, name string) {
			if name != "" && !hasField(name) {
				errs = append(errs, fmt.Sprintf("views[%d].%s references unknown field %q in collection %q", i, role, name, col.Name))
			}
		}
		if vw.Template == "master_detail" && vw.TitleField == "" {
			errs = append(errs, fmt.Sprintf("views[%d]: master_detail requires title_field", i))
		}
		checkFieldRef("title_field", vw.TitleField)
		checkFieldRef("subtitle_field", vw.SubtitleField)
		checkFieldRef("badge_field", vw.BadgeField)
		checkFieldRef("value_field", vw.ValueField)
		checkFieldRef("check_field", vw.CheckField)
		checkFieldRef("filter_field", vw.FilterField)
		// V6 M3 Expressive anti-overspec density guardrails.
		if len(vw.SummaryKPIs) > 3 {
			errs = append(errs, fmt.Sprintf("views[%d].summary_kpis has %d items; max 3 KPIs per card so SparklineKPIs stay legible", i, len(vw.SummaryKPIs)))
		}
		if len(vw.QuickAdd) > 2 {
			errs = append(errs, fmt.Sprintf("views[%d].quick_add has %d fields; max 2 inline quick_add fields per card", i, len(vw.QuickAdd)))
		}
		if vw.FilterField != "" {
			for _, f := range col.Fields {
				if f.Name == vw.FilterField && len(f.Options) > 5 {
					errs = append(errs, fmt.Sprintf("views[%d].filter_field %q has %d options; max 5 options so ConnectedGroup tabs never overflow", i, vw.FilterField, len(f.Options)))
				}
			}
		}
		for _, qa := range vw.QuickAdd {
			checkFieldRef("quick_add", qa.Field)
		}
		for _, df := range vw.DetailFields {
			checkFieldRef("detail_fields", df)
		}
		for j, kpi := range vw.SummaryKPIs {
			switch kpi.Op {
			case "count":
			case "sum", "avg", "count_true", "max", "min":
				if kpi.Field == "" || !hasField(kpi.Field) {
					errs = append(errs, fmt.Sprintf("views[%d].summary_kpis[%d]: op %q requires valid field in %q", i, j, kpi.Op, col.Name))
				}
			default:
				errs = append(errs, fmt.Sprintf("views[%d].summary_kpis[%d]: unknown op %q (valid: count, sum, avg, count_true, max, min)", i, j, kpi.Op))
			}
		}
	}

	if b.Manifest.PrimaryView != "" && len(viewIDs) > 0 && !viewIDs[b.Manifest.PrimaryView] {
		errs = append(errs, fmt.Sprintf("manifest.primary_view %q is not defined in views.json", b.Manifest.PrimaryView))
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid L2 plugin bundle: %s", strings.Join(errs, "; "))
	}
	return nil
}

// InstallBundle validates and atomically writes manifest.json, schema.pb.json,
// views.json, and skill.md under <pluginsDir>/<manifest.id>/.
func InstallBundle(pluginsDir string, b Bundle) (string, error) {
	if b.Manifest.Kind == "" {
		b.Manifest.Kind = plugin.KindL2
	}
	if b.Manifest.Category == "" {
		b.Manifest.Category = plugin.CategoryCustom
	}
	if len(b.Manifest.Collections) == 0 {
		for _, c := range b.Schema.Collections {
			b.Manifest.Collections = append(b.Manifest.Collections, c.Name)
		}
	}
	if b.Manifest.Board != nil && b.Manifest.Tone != "" {
		for i := range b.Manifest.Board.Slots {
			if b.Manifest.Board.Slots[i].Tone == "" {
				b.Manifest.Board.Slots[i].Tone = b.Manifest.Tone
			}
		}
	}
	if err := ValidateBundle(b); err != nil {
		return "", err
	}
	dir := filepath.Join(pluginsDir, b.Manifest.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	writeJSON := func(name string, v any) error {
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		return store.WriteAtomic(filepath.Join(dir, name), append(raw, '\n'))
	}
	if err := writeJSON("manifest.json", b.Manifest); err != nil {
		return "", err
	}
	if err := writeJSON("schema.pb.json", b.Schema); err != nil {
		return "", err
	}
	if err := writeJSON("views.json", b.Views); err != nil {
		return "", err
	}
	skill := strings.TrimSpace(b.SkillMD)
	if skill == "" {
		skill = fmt.Sprintf("# %s\n\nOpen `%s` to view or edit %s records.", b.Manifest.Name, b.Manifest.PrimaryView, b.Manifest.Name)
	}
	if err := store.WriteAtomic(filepath.Join(dir, "skill.md"), []byte(skill+"\n")); err != nil {
		return "", err
	}
	return dir, nil
}

// EvalKPI computes the formatted value of a SummaryKPI over records.
func EvalKPI(kpi SummaryKPI, recs []pbhost.Record) string {
	var val float64
	switch kpi.Op {
	case "count":
		val = float64(len(recs))
	case "sum":
		for _, r := range recs {
			val += AsFloat(r.Data[kpi.Field])
		}
	case "avg":
		if len(recs) > 0 {
			for _, r := range recs {
				val += AsFloat(r.Data[kpi.Field])
			}
			val /= float64(len(recs))
		}
	case "count_true":
		for _, r := range recs {
			if AsBool(r.Data[kpi.Field]) {
				val++
			}
		}
	case "max":
		if len(recs) > 0 {
			val = AsFloat(recs[0].Data[kpi.Field])
			for _, r := range recs[1:] {
				if f := AsFloat(r.Data[kpi.Field]); f > val {
					val = f
				}
			}
		}
	case "min":
		if len(recs) > 0 {
			val = AsFloat(recs[0].Data[kpi.Field])
			for _, r := range recs[1:] {
				if f := AsFloat(r.Data[kpi.Field]); f < val {
					val = f
				}
			}
		}
	}
	num := formatNum(val)
	return kpi.Prefix + num + kpi.Suffix
}

// AsFloat parses a numeric or string field value safely.
func AsFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f
	}
	return 0
}

// AsBool interprets a boolean or truthy string value.
func AsBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true") || x == "1"
	case float64:
		return x != 0
	case int:
		return x != 0
	}
	return false
}

func formatNum(v float64) string {
	if math.Abs(v-math.Round(v)) < 0.005 {
		return strconv.FormatInt(int64(math.Round(v)), 10)
	}
	return fmt.Sprintf("%.1f", v)
}
