package card

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ParseFlexible decodes a show_card tool argument payload with weak-model
// fault tolerance:
//   - Accepts {"card": {...}}, double-encoded {"card": "{...json...}"},
//     top-level {"card": {...}, "width": 520}, or unwrapped {"title": ...}.
//   - Absorbs intuitive block-level aliases that models naturally emit
//     ("simulator" -> sim, "columns" -> headers, "items" -> checks on
//     checklist, flattened chart/compare/sim fields, extra section "title").
//   - Always finishes by calling c.Normalize().
func ParseFlexible(raw []byte) (Card, []string, error) {
	var fixes []string
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return Card{}, nil, fmt.Errorf("invalid JSON arguments: %w", err)
	}

	var cardRaw json.RawMessage
	var outerWidth int
	if wRaw, ok := root["width"]; ok {
		_ = json.Unmarshal(wRaw, &outerWidth)
	}
	if cr, ok := root["card"]; ok && len(cr) > 0 {
		cardRaw = cr
	} else if _, hasTitle := root["title"]; hasTitle {
		// Unwrapped card object passed directly at root.
		cardRaw = raw
		fixes = append(fixes, "unwrapped root card object")
	} else {
		return Card{}, nil, fmt.Errorf("missing required field \"card\"")
	}

	// Unwrap double-encoded JSON string ("card": "{\"title\":...}") if needed.
	trimmed := strings.TrimSpace(string(cardRaw))
	if strings.HasPrefix(trimmed, "\"") {
		var inner string
		if err := json.Unmarshal(cardRaw, &inner); err == nil && strings.HasPrefix(strings.TrimSpace(inner), "{") {
			cardRaw = []byte(inner)
			fixes = append(fixes, "unwrapped double-encoded card JSON string")
		}
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(cardRaw, &obj); err != nil {
		return Card{}, nil, fmt.Errorf("card must be a JSON object: %w", err)
	}

	// Like width, a reference may be supplied alongside a wrapped card.
	if ref, ok := root["artifact_ref"]; ok && obj != nil && obj["artifact_ref"] == nil {
		obj["artifact_ref"] = ref
		fixes = append(fixes, "promoted top-level artifact_ref into card")
	}

	// Normalize blocks array flexibly before final typed unmarshal.
	if bRaw, ok := obj["blocks"]; ok && len(bRaw) > 0 {
		var rawBlocks []json.RawMessage
		if err := json.Unmarshal(bRaw, &rawBlocks); err == nil {
			normBlocks := make([]json.RawMessage, 0, len(rawBlocks))
			for idx, rb := range rawBlocks {
				nb, bFixes := normalizeRawBlock(rb, idx)
				fixes = append(fixes, bFixes...)
				normBlocks = append(normBlocks, nb)
			}
			if encoded, err := json.Marshal(normBlocks); err == nil {
				obj["blocks"] = encoded
			}
		}
	}

	rebuilt, err := json.Marshal(obj)
	if err != nil {
		return Card{}, nil, fmt.Errorf("re-encode card: %w", err)
	}
	var c Card
	if err := json.Unmarshal(rebuilt, &c); err != nil {
		return Card{}, nil, fmt.Errorf("decode card: %w", err)
	}
	if c.Width == 0 && outerWidth > 0 {
		c.Width = outerWidth
		fixes = append(fixes, "promoted top-level width into card")
	}
	fixes = append(fixes, c.Normalize()...)
	return c, fixes, nil
}

func normalizeRawBlock(raw json.RawMessage, idx int) (json.RawMessage, []string) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw, nil
	}
	var fixes []string
	var typ string
	if tr, ok := m["type"]; ok {
		_ = json.Unmarshal(tr, &typ)
	}
	typ = strings.ToLower(strings.TrimSpace(typ))

	// Accept alias "simulator" -> "sim" or flattened simulator fields.
	if typ == "simulator" {
		if _, hasSim := m["sim"]; !hasSim {
			if simAlias, ok := m["simulator"]; ok {
				m["sim"] = simAlias
				delete(m, "simulator")
				fixes = append(fixes, fmt.Sprintf("blocks[%d]: simulator→sim", idx))
			} else if _, hasMin := m["min"]; hasMin {
				simObj := pickKeys(m, "label", "unit", "min", "max", "step", "default", "output_label", "output_unit", "formula", "base", "factor")
				if b, err := json.Marshal(simObj); err == nil {
					m["sim"] = b
					fixes = append(fixes, fmt.Sprintf("blocks[%d]: nested flattened sim fields", idx))
				}
			}
		}
	}

	// Accept flattened chart fields or alias keys on chart block.
	if typ == "chart" {
		if _, hasChart := m["chart"]; !hasChart {
			if _, hasLabels := m["labels"]; hasLabels {
				chObj := pickKeys(m, "kind", "labels", "series", "unit", "height")
				if _, ok := chObj["kind"]; !ok {
					chObj["kind"] = json.RawMessage(`"bar"`)
				}
				if b, err := json.Marshal(chObj); err == nil {
					m["chart"] = b
					fixes = append(fixes, fmt.Sprintf("blocks[%d]: nested flattened chart fields", idx))
				}
			}
		}
	}

	// Accept "columns" -> "headers" and flattened compare fields on compare block.
	if typ == "compare" {
		if cmpRaw, hasCmp := m["compare"]; hasCmp {
			var cm map[string]json.RawMessage
			if json.Unmarshal(cmpRaw, &cm) == nil {
				if _, hasH := cm["headers"]; !hasH {
					if cols, ok := cm["columns"]; ok {
						cm["headers"] = cols
						delete(cm, "columns")
						if b, err := json.Marshal(cm); err == nil {
							m["compare"] = b
							fixes = append(fixes, fmt.Sprintf("blocks[%d]: columns→headers", idx))
						}
					}
				}
			}
		} else {
			if _, hasH := m["headers"]; !hasH {
				if cols, ok := m["columns"]; ok {
					m["headers"] = cols
				}
			}
			if _, hasH := m["headers"]; hasH {
				cmpObj := pickKeys(m, "headers", "rows", "highlight_col")
				if b, err := json.Marshal(cmpObj); err == nil {
					m["compare"] = b
					fixes = append(fixes, fmt.Sprintf("blocks[%d]: nested flattened compare fields", idx))
				}
			}
		}
	}

	// Accept "items" as alias for "checks" on checklist block (mapping title -> label).
	if typ == "checklist" {
		if _, hasChecks := m["checks"]; !hasChecks {
			if itemsRaw, ok := m["items"]; ok {
				var rawItems []map[string]json.RawMessage
				if json.Unmarshal(itemsRaw, &rawItems) == nil {
					for i := range rawItems {
						if _, hasL := rawItems[i]["label"]; !hasL {
							if t, ok := rawItems[i]["title"]; ok {
								rawItems[i]["label"] = t
							} else if t, ok := rawItems[i]["text"]; ok {
								rawItems[i]["label"] = t
							}
						}
					}
					if b, err := json.Marshal(rawItems); err == nil {
						m["checks"] = b
						delete(m, "items")
						fixes = append(fixes, fmt.Sprintf("blocks[%d]: checklist items→checks", idx))
					}
				}
			}
		}
	}

	// Accept "items" as alias for "kpis" on kpi_grid, "steps" on timeline, "tabs" on tabs.
	if typ == "kpi_grid" {
		if _, ok := m["kpis"]; !ok {
			if alias, ok := m["items"]; ok {
				m["kpis"] = alias
				delete(m, "items")
				fixes = append(fixes, fmt.Sprintf("blocks[%d]: kpi_grid items→kpis", idx))
			}
		}
	}
	if typ == "timeline" {
		if _, ok := m["steps"]; !ok {
			if alias, ok := m["items"]; ok {
				m["steps"] = alias
				delete(m, "items")
				fixes = append(fixes, fmt.Sprintf("blocks[%d]: timeline items→steps", idx))
			}
		}
	}
	if typ == "tabs" {
		if _, ok := m["tabs"]; !ok {
			if alias, ok := m["panes"]; ok {
				m["tabs"] = alias
				delete(m, "panes")
				fixes = append(fixes, fmt.Sprintf("blocks[%d]: tabs panes→tabs", idx))
			}
		}
	}

	out, err := json.Marshal(m)
	if err != nil {
		return raw, fixes
	}
	return out, fixes
}

func pickKeys(m map[string]json.RawMessage, keys ...string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}
