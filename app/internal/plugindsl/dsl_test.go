package plugindsl

import (
	"path/filepath"
	"strings"
	"testing"

	"agentlite/internal/pbhost"
	"agentlite/internal/plugin"
)

func TestGoldenTemplatesValidateAndInstall(t *testing.T) {
	dir := t.TempDir()
	for _, tpl := range GoldenTemplates() {
		if err := ValidateBundle(tpl); err != nil {
			t.Fatalf("golden template %q failed validation: %v", tpl.Manifest.ID, err)
		}
		installedDir, err := InstallBundle(dir, tpl)
		if err != nil {
			t.Fatalf("InstallBundle(%s): %v", tpl.Manifest.ID, err)
		}
		p, err := plugin.LoadDir(installedDir)
		if err != nil {
			t.Fatalf("LoadDir(%s): %v", tpl.Manifest.ID, err)
		}
		if p.ViewsPath == "" || p.SchemaPath == "" {
			t.Errorf("installed plugin %s missing views/schema paths: %+v", tpl.Manifest.ID, p)
		}
		if _, err := LoadViews(filepath.Join(installedDir, "views.json")); err != nil {
			t.Errorf("LoadViews(%s): %v", tpl.Manifest.ID, err)
		}
		if _, err := LoadSchema(filepath.Join(installedDir, "schema.pb.json")); err != nil {
			t.Errorf("LoadSchema(%s): %v", tpl.Manifest.ID, err)
		}
	}
}

func TestValidateBundleCatchesCrossFileFieldErrors(t *testing.T) {
	bad := LedgerTemplate()
	bad.Views.Views[0].TitleField = "nonexistent_field"
	err := ValidateBundle(bad)
	if err == nil || !strings.Contains(err.Error(), "nonexistent_field") {
		t.Fatalf("expected unknown field validation error, got %v", err)
	}
}

func TestValidateBundleAntiOverspecGuardrails(t *testing.T) {
	// 1. All golden templates must use canonical V6 HCT Seeds and pass validation.
	wantSeeds := map[string]string{
		"ledger": "moss",
		"habits": "terracotta",
		"crm":    "rose",
	}
	for _, tpl := range GoldenTemplates() {
		if err := ValidateBundle(tpl); err != nil {
			t.Fatalf("golden template %q failed validation: %v", tpl.Manifest.ID, err)
		}
		if want, ok := wantSeeds[tpl.Manifest.ID]; ok && tpl.Manifest.Tone != want {
			t.Errorf("golden template %q tone = %q, want canonical V6 seed %q", tpl.Manifest.ID, tpl.Manifest.Tone, want)
		}
	}

	// 2. Arbitrary hex or unknown tones are rejected with actionable V6 Seed list.
	for _, badTone := range []string{"#ff00ff", "neon-pink", "rainbow"} {
		b := LedgerTemplate()
		b.Manifest.Tone = badTone
		err := ValidateBundle(b)
		if err == nil || !strings.Contains(err.Error(), "not an allowed V6 HCT Seed") {
			t.Fatalf("expected V6 seed rejection for tone %q, got %v", badTone, err)
		}
	}

	// 3. Board slot tone conflicting with manifest.tone is rejected (Per-App Single Seed).
	bConflict := LedgerTemplate()
	bConflict.Manifest.Board.Slots[1].Tone = "rose"
	if err := ValidateBundle(bConflict); err == nil || !strings.Contains(err.Error(), "conflicts with manifest.tone") {
		t.Fatalf("expected board slot tone conflict error, got %v", err)
	}

	// 4. Board with > 4 slots is rejected.
	bSlots := LedgerTemplate()
	for len(bSlots.Manifest.Board.Slots) < 5 {
		bSlots.Manifest.Board.Slots = append(bSlots.Manifest.Board.Slots, plugin.BoardSlotSpec{
			FragmentID: "ledger:main", Label: "Extra", Tone: "moss", Row: 1, ColSpan: 6,
		})
	}
	if err := ValidateBundle(bSlots); err == nil || !strings.Contains(err.Error(), "max 4 slots") {
		t.Fatalf("expected max 4 slots error, got %v", err)
	}

	// 5. SummaryKPIs > 3 is rejected.
	bKPI := LedgerTemplate()
	bKPI.Views.Views[0].SummaryKPIs = []SummaryKPI{
		{Label: "A", Op: "count"},
		{Label: "B", Op: "count"},
		{Label: "C", Op: "count"},
		{Label: "D", Op: "count"},
	}
	if err := ValidateBundle(bKPI); err == nil || !strings.Contains(err.Error(), "max 3 KPIs") {
		t.Fatalf("expected max 3 KPIs error, got %v", err)
	}

	// 6. QuickAdd > 2 is rejected.
	bQA := LedgerTemplate()
	bQA.Views.Views[0].QuickAdd = []QuickAddItem{
		{Field: "title"},
		{Field: "amount"},
		{Field: "category"},
	}
	if err := ValidateBundle(bQA); err == nil || !strings.Contains(err.Error(), "max 2 inline quick_add") {
		t.Fatalf("expected max 2 quick_add error, got %v", err)
	}

	// 7. FilterField with > 5 select options is rejected.
	bFilter := LedgerTemplate()
	for i := range bFilter.Schema.Collections[0].Fields {
		if bFilter.Schema.Collections[0].Fields[i].Name == "category" {
			bFilter.Schema.Collections[0].Fields[i].Options = []string{"A", "B", "C", "D", "E", "F"}
		}
	}
	if err := ValidateBundle(bFilter); err == nil || !strings.Contains(err.Error(), "max 5 options") {
		t.Fatalf("expected max 5 options error, got %v", err)
	}
}

func TestEvalKPI(t *testing.T) {
	recs := []pbhost.Record{
		{ID: "1", Data: map[string]any{"amount": 30.0, "done": true}},
		{ID: "2", Data: map[string]any{"amount": 70.0, "done": false}},
	}
	if got := EvalKPI(SummaryKPI{Op: "sum", Field: "amount", Prefix: "¥"}, recs); got != "¥100" {
		t.Errorf("sum = %q, want ¥100", got)
	}
	if got := EvalKPI(SummaryKPI{Op: "avg", Field: "amount", Prefix: "¥"}, recs); got != "¥50" {
		t.Errorf("avg = %q, want ¥50", got)
	}
	if got := EvalKPI(SummaryKPI{Op: "count_true", Field: "done"}, recs); got != "1" {
		t.Errorf("count_true = %q, want 1", got)
	}
}
