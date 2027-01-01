package modules

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var loopPackIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// LoopPackSpec declares a purely declarative .almod v3 domain inspection pack
// consumed by the built-in Loops engine. Packs contain zero executable code so
// they run safely and identically across desktop platforms.
type LoopPackSpec struct {
	PackSchema         int                    `json:"pack_schema"`
	Domain             string                 `json:"domain,omitempty"` // "kb" | "sales" | "legal" | "ops" | "code" | "custom"
	Templates          []LoopTemplateSpec     `json:"templates"`
	Extractors         []LoopExtractorSpec    `json:"extractors,omitempty"`
	Metrics            []LoopMetricDefSpec    `json:"metrics,omitempty"`
	ChangesetTemplates []LoopChangesetTplSpec `json:"changeset_templates,omitempty"`
	MustReport         []string               `json:"must_report,omitempty"`
}

// LoopTemplateSpec defines one selectable standing Loop archetype inside a pack.
type LoopTemplateSpec struct {
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	Icon            string   `json:"icon,omitempty"`
	Objective       string   `json:"objective"`
	DefaultSchedule string   `json:"default_schedule,omitempty"` // "daily_morning" | "workday_morning" | "every_4h" | "manual"
	Metrics         []string `json:"metrics,omitempty"`
	Extractors      []string `json:"extractors,omitempty"`
	Rubric          string   `json:"rubric,omitempty"`          // relative path to markdown rubric file or inline rubric
	RubricMarkdown  string   `json:"rubric_markdown,omitempty"` // optional inline rubric markdown
	Changesets      []string `json:"changesets,omitempty"`
}

// LoopExtractorSpec declares a schema-bound objective fact extractor for unstructured docs.
type LoopExtractorSpec struct {
	ID       string                  `json:"id"`
	Title    string                  `json:"title"`
	FactType string                  `json:"fact_type"`
	FileGlob string                  `json:"file_glob,omitempty"`
	Prompt   string                  `json:"prompt,omitempty"`
	Fields   []LoopExtractorFieldDef `json:"fields"`
}

// LoopExtractorFieldDef restricts extracted fact attributes to observable primitives
// (forbidding back-door LLM self-grading fields like subjective risk scores).
type LoopExtractorFieldDef struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"` // "string" | "date" | "amount" | "number" | "enum" | "clause_quote"
	EnumValues  []string `json:"enum_values,omitempty"`
	Description string   `json:"description,omitempty"`
}

// LoopMetricDefSpec declares a deterministic metric specification inside a pack.
type LoopMetricDefSpec struct {
	ID         string             `json:"id"`
	Name       string             `json:"name"`
	Unit       string             `json:"unit,omitempty"`
	SourceKind string             `json:"source_kind"` // "project_files" | "table_rows" | "facts"
	FactType   string             `json:"fact_type,omitempty"`
	Op         string             `json:"op"`        // "count" | "ratio" | "sum" | "avg" | "stale_files" | "conflict_pairs" | "missing_fact"
	Direction  string             `json:"direction"` // "down" | "up"
	Field      string             `json:"field,omitempty"`
	Filters    []LoopMetricFilter `json:"filters,omitempty"`
	Denom      []LoopMetricFilter `json:"denominator,omitempty"`
	NullPolicy string             `json:"null_policy,omitempty"` // "exclude" | "count_as_hit"
}

// LoopMetricFilter is one typed predicate compiled into deterministic Go/SQLite evaluation.
type LoopMetricFilter struct {
	Field  string   `json:"field"`
	Op     string   `json:"op"` // "eq" | "neq" | "in" | "contains" | "empty" | "not_empty" | "older_than_days" | "within_days" | "gt" | "lt"
	Value  string   `json:"value,omitempty"`
	Values []string `json:"values,omitempty"`
	Days   int      `json:"days,omitempty"`
	Num    float64  `json:"num,omitempty"`
}

// LoopChangesetTplSpec defines an internal deliverable template for Option A/B execution.
type LoopChangesetTplSpec struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Kind        string `json:"kind"` // "proposal_diff" | "studio_patch" | "copy_pack" | "thread_handoff"
	Description string `json:"description,omitempty"`
	TemplateMD  string `json:"template_md,omitempty"`
}

func validateLoopPack(m ManifestV2) ([]string, error) {
	lp := m.LoopPack
	if lp == nil {
		return nil, nil
	}
	if m.SchemaVersion < 3 {
		return nil, fmt.Errorf("loop_pack requires schema_version >= 3")
	}
	if m.Backend.Type != "" || len(m.Backend.Executables) > 0 || m.Backend.URL != "" {
		return nil, fmt.Errorf("declarative loop_pack cannot declare an executable backend")
	}
	if m.Permissions.NativeExecution {
		return nil, fmt.Errorf("declarative loop_pack cannot request native_execution permission")
	}
	if lp.PackSchema != 1 {
		return nil, fmt.Errorf("unsupported loop_pack.pack_schema %d (expected 1)", lp.PackSchema)
	}
	if len(lp.Templates) == 0 {
		return nil, fmt.Errorf("loop_pack must declare at least one template")
	}

	var paths []string
	seenTpl := map[string]bool{}
	for _, t := range lp.Templates {
		if !loopPackIDPattern.MatchString(t.ID) {
			return nil, fmt.Errorf("invalid loop template id %q", t.ID)
		}
		if seenTpl[t.ID] {
			return nil, fmt.Errorf("duplicate loop template id %q", t.ID)
		}
		seenTpl[t.ID] = true
		if strings.TrimSpace(t.Title) == "" || strings.TrimSpace(t.Objective) == "" {
			return nil, fmt.Errorf("loop template %q requires title and objective", t.ID)
		}
		if t.Rubric != "" {
			paths = append(paths, t.Rubric)
		}
	}

	validFieldKinds := []string{"string", "date", "amount", "number", "enum", "clause_quote"}
	supportedFactTypes := []string{"liability_cap_clause", "renewal_notice_clause", "client_commitment", "debt_marker"}
	for _, ex := range lp.Extractors {
		if !loopPackIDPattern.MatchString(ex.ID) {
			return nil, fmt.Errorf("invalid loop extractor id %q", ex.ID)
		}
		if strings.TrimSpace(ex.FactType) == "" {
			return nil, fmt.Errorf("loop extractor %q missing fact_type", ex.ID)
		}
		if !slices.Contains(supportedFactTypes, ex.FactType) {
			return nil, fmt.Errorf("unsupported loop extractor fact_type %q in %q", ex.FactType, ex.ID)
		}
		for _, f := range ex.Fields {
			if strings.TrimSpace(f.Name) == "" || !slices.Contains(validFieldKinds, f.Kind) {
				return nil, fmt.Errorf("invalid field %q (%q) in loop extractor %q", f.Name, f.Kind, ex.ID)
			}
		}
	}

	validMetricOps := []string{"count", "ratio", "sum", "avg", "stale_files", "conflict_pairs", "missing_fact"}
	validMetricSources := []string{"project_files", "table_rows", "facts"}
	validFilterOps := []string{"eq", "neq", "in", "contains", "empty", "not_empty", "older_than_days", "within_days", "gt", "lt"}
	for _, ms := range lp.Metrics {
		if !loopPackIDPattern.MatchString(ms.ID) {
			return nil, fmt.Errorf("invalid loop metric id %q", ms.ID)
		}
		if !slices.Contains(validMetricOps, ms.Op) {
			return nil, fmt.Errorf("invalid metric op %q for %q", ms.Op, ms.ID)
		}
		if !slices.Contains(validMetricSources, ms.SourceKind) {
			return nil, fmt.Errorf("invalid metric source_kind %q for %q", ms.SourceKind, ms.ID)
		}
		if ms.SourceKind == "facts" && !slices.Contains(supportedFactTypes, ms.FactType) {
			return nil, fmt.Errorf("unsupported metric fact_type %q for %q", ms.FactType, ms.ID)
		}
		for _, flt := range append(slices.Clone(ms.Filters), ms.Denom...) {
			if !slices.Contains(validFilterOps, flt.Op) {
				return nil, fmt.Errorf("invalid metric filter op %q in %q", flt.Op, ms.ID)
			}
		}
	}
	return paths, nil
}
