package pbhost

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHostLazyIdleAndCRUDPersistence(t *testing.T) {
	dir := t.TempDir()
	h := NewHost(dir)
	h.disableSubp = true // exercise embedded pure-Go SQLite store deterministically
	t.Cleanup(func() { _ = h.Close() })

	// Idle before first access (zero memory / processes / DB files).
	if h.Mode() != "" {
		t.Fatalf("expected idle mode before access, got %q", h.Mode())
	}
	if _, err := os.Stat(h.DBPath()); !os.IsNotExist(err) {
		t.Fatalf("expected no SQLite file before first access, err=%v", err)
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
	if h.Mode() != "sqlite" {
		t.Fatalf("expected sqlite mode, got %q", h.Mode())
	}
	if _, err := os.Stat(filepath.Join(dir, "l2_collections.db")); err != nil {
		t.Fatalf("expected l2_collections.db created: %v", err)
	}
	if jm, err := h.sql.journalMode(ctx); err != nil || jm != "wal" {
		t.Fatalf("expected WAL journal_mode, got %q (err=%v)", jm, err)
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

	got, err := h.Get(ctx, "expenses", rec.ID)
	if err != nil || got.Data["title"] != "Latte" {
		t.Fatalf("Get = %+v (err=%v)", got, err)
	}

	if _, err := h.Update(ctx, "expenses", rec.ID, map[string]any{"reimbursed": true}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close h: %v", err)
	}

	// Reload from disk with a brand-new Host to prove SQLite persistence across restarts.
	h2 := NewHost(dir)
	h2.disableSubp = true
	t.Cleanup(func() { _ = h2.Close() })

	list, err := h2.List(ctx, "expenses")
	if err != nil || len(list) != 1 {
		t.Fatalf("reloaded list = %+v (err=%v)", list, err)
	}
	if list[0].Data["title"] != "Latte" || list[0].Data["reimbursed"] != true {
		t.Errorf("unexpected persisted record: %+v", list[0].Data)
	}

	// Schema should also be reloaded from SQLite even without re-calling EnsureSchema.
	if _, err := h2.Create(ctx, "expenses", map[string]any{"title": "Bad", "amount": 10, "category": "Nope"}); err == nil {
		t.Fatalf("expected persisted schema validation error after restart")
	}

	if err := h2.Delete(ctx, "expenses", rec.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	n, err := h2.Count(ctx, "expenses")
	if err != nil || n != 0 {
		t.Fatalf("expected count 0 after delete, got %d (err=%v)", n, err)
	}
	list, _ = h2.List(ctx, "expenses")
	if len(list) != 0 {
		t.Fatalf("expected empty list after delete, got %+v", list)
	}
}

func TestHostSQLite_FTSAndJSONQuery(t *testing.T) {
	dir := t.TempDir()
	h := NewHost(dir)
	h.disableSubp = true
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	schema := Schema{
		Collections: []CollectionSpec{{
			Name: "notes",
			Fields: []FieldSpec{
				{Name: "title", Type: "text", Required: true},
				{Name: "category", Type: "select", Options: []string{"work", "personal"}, Default: "work"},
				{Name: "pinned", Type: "bool", Default: false},
			},
		}},
	}
	if err := h.EnsureSchema(ctx, schema); err != nil {
		t.Fatal(err)
	}

	r1, err := h.Create(ctx, "notes", map[string]any{"title": "SQLite WAL benchmark report", "category": "work", "pinned": true})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	r2, err := h.Create(ctx, "notes", map[string]any{"title": "周末京都旅行攻略", "category": "personal", "pinned": false})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	_, err = h.Create(ctx, "notes", map[string]any{"title": "Quarterly budget review", "category": "work", "pinned": false})
	if err != nil {
		t.Fatal(err)
	}

	// 1. English FTS5 search.
	hits, err := h.Query(ctx, "notes", QueryOpts{Search: "benchmark"})
	if err != nil || len(hits) != 1 || hits[0].ID != r1.ID {
		t.Fatalf("FTS english search = %+v (err=%v)", hits, err)
	}

	// 2. CJK FTS5 search.
	hits, err = h.Query(ctx, "notes", QueryOpts{Search: "京都旅行"})
	if err != nil || len(hits) != 1 || hits[0].ID != r2.ID {
		t.Fatalf("FTS CJK search = %+v (err=%v)", hits, err)
	}

	// 3. JSON extract filter on string + bool.
	hits, err = h.Query(ctx, "notes", QueryOpts{Filter: map[string]any{"category": "work", "pinned": true}})
	if err != nil || len(hits) != 1 || hits[0].ID != r1.ID {
		t.Fatalf("JSON filter = %+v (err=%v)", hits, err)
	}

	// 4. Combined FTS + JSON filter + pagination.
	hits, err = h.Query(ctx, "notes", QueryOpts{Filter: map[string]any{"category": "work"}, Limit: 1, Offset: 1})
	if err != nil || len(hits) != 1 || hits[0].ID != r1.ID {
		t.Fatalf("paginated filter = %+v (err=%v)", hits, err)
	}

	// 5. Updating a record updates its FTS5 index immediately.
	if _, err := h.Update(ctx, "notes", r1.ID, map[string]any{"title": "Zero-copy ring buffer design"}); err != nil {
		t.Fatal(err)
	}
	if oldHits, err := h.Query(ctx, "notes", QueryOpts{Search: "benchmark"}); err != nil || len(oldHits) != 0 {
		t.Fatalf("expected old FTS token removed after update, got %+v (err=%v)", oldHits, err)
	}
	if newHits, err := h.Query(ctx, "notes", QueryOpts{Search: "ring buffer"}); err != nil || len(newHits) != 1 || newHits[0].ID != r1.ID {
		t.Fatalf("expected new FTS token indexed after update, got %+v (err=%v)", newHits, err)
	}

	// 6. Invalid filter key rejected safely.
	if _, err := h.Query(ctx, "notes", QueryOpts{Filter: map[string]any{"bad'key": "x"}}); err == nil {
		t.Fatalf("expected error for invalid filter key")
	}

	// 7. DeleteCollection purges records, FTS index, and schema cleanly.
	if err := h.DeleteCollection(ctx, "notes"); err != nil {
		t.Fatalf("DeleteCollection: %v", err)
	}
	if n, err := h.Count(ctx, "notes"); err != nil || n != 0 {
		t.Fatalf("expected 0 records after DeleteCollection, got %d (err=%v)", n, err)
	}
	if hits, err := h.Query(ctx, "notes", QueryOpts{Search: "ring"}); err != nil || len(hits) != 0 {
		t.Fatalf("expected 0 FTS hits after DeleteCollection, got %+v (err=%v)", hits, err)
	}
}

func TestHostSQLite_ConcurrentReadsAndWrites(t *testing.T) {
	dir := t.TempDir()
	h := NewHost(dir)
	h.disableSubp = true
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	schema := Schema{
		Collections: []CollectionSpec{{
			Name: "tasks",
			Fields: []FieldSpec{
				{Name: "title", Type: "text", Required: true},
				{Name: "done", Type: "bool", Default: false},
			},
		}},
	}
	if err := h.EnsureSchema(ctx, schema); err != nil {
		t.Fatal(err)
	}

	const writers = 8
	const perWriter = 10
	var wg sync.WaitGroup
	errCh := make(chan error, writers*3)

	// Launch concurrent writers creating and updating records.
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				rec, err := h.Create(ctx, "tasks", map[string]any{
					"title": fmt.Sprintf("worker-%d-task-%d", worker, i),
				})
				if err != nil {
					errCh <- fmt.Errorf("create w=%d i=%d: %w", worker, i, err)
					return
				}
				if i%2 == 0 {
					if _, err := h.Update(ctx, "tasks", rec.ID, map[string]any{"done": true}); err != nil {
						errCh <- fmt.Errorf("update w=%d i=%d: %w", worker, i, err)
						return
					}
				}
			}
		}(w)
	}

	// Launch concurrent readers listing and querying while writes are in flight.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := h.List(ctx, "tasks"); err != nil {
					errCh <- fmt.Errorf("list: %w", err)
					return
				}
				if _, err := h.Query(ctx, "tasks", QueryOpts{Search: "worker", Filter: map[string]any{"done": true}}); err != nil {
					errCh <- fmt.Errorf("query: %w", err)
					return
				}
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	total, err := h.Count(ctx, "tasks")
	if err != nil {
		t.Fatal(err)
	}
	if total != writers*perWriter {
		t.Fatalf("expected %d total records, got %d", writers*perWriter, total)
	}
	doneRecs, err := h.Query(ctx, "tasks", QueryOpts{Filter: map[string]any{"done": true}})
	if err != nil {
		t.Fatal(err)
	}
	if len(doneRecs) != writers*(perWriter/2) {
		t.Fatalf("expected %d done records, got %d", writers*(perWriter/2), len(doneRecs))
	}
}

func TestHostSQLite_AutoMigratesLegacyLocalJSONOnce(t *testing.T) {
	dir := t.TempDir()
	colDir := filepath.Join(dir, "collections")
	if err := os.MkdirAll(colDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Seed legacy local-json collection & schema files as written by older pbhost versions.
	legacySchema := CollectionSpec{
		Name: "ledger_entries",
		Fields: []FieldSpec{
			{Name: "title", Type: "text", Required: true},
			{Name: "amount", Type: "number", Required: true},
			{Name: "category", Type: "select", Options: []string{"Food", "Tools"}, Default: "Food"},
		},
	}
	sb, _ := json.MarshalIndent(legacySchema, "", "  ")
	if err := os.WriteFile(filepath.Join(colDir, "ledger_entries.schema.json"), sb, 0o600); err != nil {
		t.Fatal(err)
	}

	t1 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	legacyRecs := []Record{
		{ID: "rec_legacy_1", Created: t1, Updated: t1, Data: map[string]any{"title": "Espresso", "amount": 28.0, "category": "Food"}},
		{ID: "rec_legacy_2", Created: t2, Updated: t2, Data: map[string]any{"title": "机械键盘", "amount": 499.0, "category": "Tools"}},
	}
	rb, _ := json.MarshalIndent(legacyRecs, "", "  ")
	if err := os.WriteFile(filepath.Join(colDir, "ledger_entries.json"), rb, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	h := NewHost(dir)
	h.disableSubp = true

	// First access transparently migrates legacy local-json into l2_collections.db.
	recs, err := h.List(ctx, "ledger_entries")
	if err != nil {
		t.Fatalf("List after migration: %v", err)
	}
	if h.Mode() != "sqlite" {
		t.Fatalf("Mode = %q, want sqlite", h.Mode())
	}
	if len(recs) != 2 {
		t.Fatalf("expected 2 migrated records, got %d: %+v", len(recs), recs)
	}
	// Ordered newest-first (rec_legacy_2 before rec_legacy_1).
	if recs[0].ID != "rec_legacy_2" || recs[1].ID != "rec_legacy_1" {
		t.Fatalf("unexpected migrated ordering: %+v", recs)
	}

	// Migrated records must also be immediately searchable via FTS5 + JSON filter.
	ftsHits, err := h.Query(ctx, "ledger_entries", QueryOpts{Search: "机械键盘"})
	if err != nil || len(ftsHits) != 1 || ftsHits[0].ID != "rec_legacy_2" {
		t.Fatalf("expected migrated CJK record indexed in FTS5, got %+v (err=%v)", ftsHits, err)
	}

	// Migrated schema must enforce select options automatically.
	if _, err := h.Create(ctx, "ledger_entries", map[string]any{"title": "Bad", "amount": 1, "category": "Unknown"}); err == nil {
		t.Fatalf("expected migrated schema validation error")
	}

	// Delete one migrated record, close, and restart Host -> 1-time migration must NOT resurrect it!
	if err := h.Delete(ctx, "ledger_entries", "rec_legacy_1"); err != nil {
		t.Fatalf("Delete migrated record: %v", err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	h2 := NewHost(dir)
	h2.disableSubp = true
	t.Cleanup(func() { _ = h2.Close() })

	afterRestart, err := h2.List(ctx, "ledger_entries")
	if err != nil {
		t.Fatalf("List after restart: %v", err)
	}
	if len(afterRestart) != 1 || afterRestart[0].ID != "rec_legacy_2" {
		t.Fatalf("expected deleted legacy record not to resurrect after restart; got %+v", afterRestart)
	}
}
