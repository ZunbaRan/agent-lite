package sheetscore

import "testing"

func TestSetCellAndWriteCellsLLMAliasPayloads(t *testing.T) {
	dir := t.TempDir()
	if err := Scaffold(dir, "SaaS 财务模型"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	host, err := NewHost(dir)
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer host.Close()

	// Exact Track 2 T04 LLM payload (`op: "setCell", ref: "A1", input: "test"`) plus
	// `raw` formula string, `text` alias, style-only `setCell`, and `writeCells` with `data`.
	_, err = host.AgentUpdate(map[string]any{
		"kind": "applyEdits",
		"base": 1,
		"edits": []any{
			map[string]any{"op": "setCell", "sheet": "Sheet1", "ref": "A1", "input": "test"},
			map[string]any{"op": "setCell", "sheet": "Sheet1", "ref": "B1", "raw": "=120+280"},
			map[string]any{"op": "setCell", "sheet": "Sheet1", "ref": "C1", "text": "年度营收"},
			map[string]any{"op": "setCell", "sheet": "Sheet1", "ref": "B1", "style": map[string]any{"bold": true}},
			map[string]any{"op": "writeCells", "sheet": "Sheet1", "topLeft": "A2", "data": [][]any{{"Q1", 150, "=B1+B2"}}},
			map[string]any{
				"kind":  "addChart",
				"sheet": "Sheet1",
				"chart": map[string]any{
					"id":    "chart_rev",
					"type":  "line",
					"title": "季度营收趋势",
					"range": "Sheet1!A1:C2",
					"x":     480,
					"y":     28,
					"w":     420,
					"h":     260,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("AgentUpdate with LLM alias fields failed: %v", err)
	}

	overview, err := host.AgentRead(nil, nil)
	if err != nil {
		t.Fatalf("AgentRead(overview): %v", err)
	}
	charts, ok := overview["charts"].([]ChartSpec)
	if !ok {
		if rawCharts, rok := overview["charts"].([]any); rok && len(rawCharts) == 1 {
			cm, _ := rawCharts[0].(map[string]any)
			if cm["type"] != "line" || cm["title"] != "季度营收趋势" || cm["range"] != "Sheet1!A1:C2" {
				t.Fatalf("unexpected nested addChart result: %#v", cm)
			}
		} else {
			t.Fatalf("expected 1 chart in overview, got %#v", overview["charts"])
		}
	} else if len(charts) != 1 || charts[0].Type != "line" || charts[0].Title != "季度营收趋势" || charts[0].Range != "Sheet1!A1:C2" {
		t.Fatalf("unexpected nested addChart ChartSpec: %+v", charts)
	}

	res, err := host.AgentRead(map[string]any{
		"kind":  "readCells",
		"sheet": "Sheet1",
		"range": "A1:C2",
	}, nil)
	if err != nil {
		t.Fatalf("AgentRead: %v", err)
	}
	cells, ok := res["cells"].(map[string]any)
	if !ok {
		t.Fatalf("expected cells map in AgentRead, got %#v", res)
	}

	cellVal := func(ref string) any {
		t.Helper()
		cm, ok := cells[ref].(map[string]any)
		if !ok {
			t.Fatalf("missing cell %s in %#v", ref, cells)
		}
		return cm["v"]
	}
	if got := cellVal("A1"); got != "test" {
		t.Fatalf("A1 (setCell input:\"test\") = %#v, want \"test\"", got)
	}
	assertAlmostEqual(t, "B1 (setCell raw:\"=120+280\" + style-only setCell)", cellVal("B1"), 400, 1e-6)
	if got := cellVal("C1"); got != "年度营收" {
		t.Fatalf("C1 (setCell text:\"年度营收\") = %#v, want \"年度营收\"", got)
	}
	assertAlmostEqual(t, "C2 (writeCells data:[...])", cellVal("C2"), 550, 1e-6)
}
