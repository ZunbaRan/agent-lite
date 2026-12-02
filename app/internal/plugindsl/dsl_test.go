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
