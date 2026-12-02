package pbhost

import (
	"context"
	"strings"
	"testing"
)

func TestHostLazyIdleAndCRUDPersistence(t *testing.T) {
	dir := t.TempDir()
	h := NewHost(dir)
	h.disableSubp = true // exercise embedded local store deterministically

	// Idle before first access (zero memory / processes).
	if h.Mode() != "" {
		t.Fatalf("expected idle mode before access, got %q", h.Mode())
	}

	schema := Schema{
		Collections: []CollectionSpec{{
			Name: "expenses",
			Fields: []FieldSpec{
				{Name: "title", Type: "text", Required: true},
				{Name: "amount", Type: "number", Required: true},
				{Name: "category", Type: "select", Options: []string{"Food", "Transport", "SaaS"}, Default: "Food"},
				{Name: "reimbursed", Type: "bool", Default: false},
			},
		}},
	}
	ctx := context.Background()
	if err := h.EnsureSchema(ctx, schema); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if h.Mode() != "local-json" {
		t.Fatalf("expected local-json mode, got %q", h.Mode())
	}

	// Reject invalid select option with actionable error.
	if _, err := h.Create(ctx, "expenses", map[string]any{"title": "Coffee", "amount": 32, "category": "Invalid"}); err == nil || !strings.Contains(err.Error(), "Food") {
		t.Fatalf("expected select option validation error, got %v", err)
	}

	rec, err := h.Create(ctx, "expenses", map[string]any{"title": "Latte", "amount": 36.5})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if rec.Data["category"] != "Food" {
		t.Errorf("expected default category Food, got %v", rec.Data["category"])
	}

	if _, err := h.Update(ctx, "expenses", rec.ID, map[string]any{"reimbursed": true}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	// Reload from disk with a brand-new Host to prove persistence across restarts.
	h2 := NewHost(dir)
	h2.disableSubp = true
	list, err := h2.List(ctx, "expenses")
	if err != nil || len(list) != 1 {
		t.Fatalf("reloaded list = %+v (err=%v)", list, err)
	}
	if list[0].Data["title"] != "Latte" || list[0].Data["reimbursed"] != true {
		t.Errorf("unexpected persisted record: %+v", list[0].Data)
	}

	if err := h2.Delete(ctx, "expenses", rec.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	list, _ = h2.List(ctx, "expenses")
	if len(list) != 0 {
		t.Fatalf("expected empty list after delete, got %+v", list)
	}
}
