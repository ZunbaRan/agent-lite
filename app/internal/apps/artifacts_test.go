package apps

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentlite/internal/card"
	"agentlite/internal/store"
)

func TestArtifacts_StandaloneCards_Deliverables_And_ExcludesBGArtifacts(t *testing.T) {
	tmp := t.TempDir()
	dir, err := store.Open(filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 23, 0, 0, 0, time.Local)
	d, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	// 1. Operational Undo-only ack card (CanPin()==false) MUST NOT enter Artifacts.
	if _, ok := d.Artifacts.RecordCard(card.Card{Title: "Added 1 todo", Undo: func() {}}, "main", ""); ok {
		t.Fatalf("undo ack card must not be recorded as a standalone artifact")
	}

	// 2. Real Interactive UI card IS recorded, deduplicated, and assignable to a Project.
	uiCard := card.Card{
		Title: "并购风险对比矩阵",
		Tone:  "iris",
		Blocks: []card.Block{
			{Type: "markdown", Text: "方案A vs 方案B 赔付上限对比"},
			{Type: "checklist", Checks: []card.CheckItem{{Label: "核验赔付上限"}}},
		},
	}
	ca, added := d.Artifacts.RecordCard(uiCard, "main", "xinghai-ma")
	if !added || ca.Title != "并购风险对比矩阵" || ca.ProjectID != "xinghai-ma" || len(ca.BlockTypes) != 2 {
		t.Fatalf("unexpected CardArtifact: added=%v ca=%+v", added, ca)
	}
	if _, added2 := d.Artifacts.RecordCard(uiCard, "main", "xinghai-ma"); added2 {
		t.Fatalf("identical card should deduplicate")
	}

	// 3. Formal deliverables in projects/<id>/deliverables/ & artifacts/files/ ARE listed,
	//    while background worker scratch files in sessions/*/bg_artifacts/result.md are STRICTLY EXCLUDED!
	wsRoot := filepath.Join(tmp, "workspace")
	bgScratch := filepath.Join(wsRoot, "sessions", "main", "bg_artifacts", "bg-1", "result.md")
	_ = os.MkdirAll(filepath.Dir(bgScratch), 0o700)
	_ = os.WriteFile(bgScratch, []byte("# Intermediate BG Scratch Draft"), 0o600)

	f1, err := d.Artifacts.SaveFile(wsRoot, "xinghai-ma", "SPA_Review_Final.md", []byte("# Final Review"))
	if err != nil {
		t.Fatalf("SaveFile project deliverable: %v", err)
	}
	f2, err := d.Artifacts.SaveFile(wsRoot, "", "Q4_Memo.md", []byte("# Standalone Memo"))
	if err != nil {
		t.Fatalf("SaveFile standalone: %v", err)
	}

	files := d.Artifacts.ListFiles(wsRoot, "", "")
	if len(files) != 2 {
		t.Fatalf("expected exactly 2 formal files (excluding bg_artifacts/result.md), got %d: %+v", len(files), files)
	}
	for _, f := range files {
		if f.Name == "result.md" {
			t.Fatalf("bg_artifacts/result.md MUST NEVER appear in Artifacts: %+v", f)
		}
	}

	// 4. DeleteFile refuses to delete anything outside formal deliverables.
	if err := d.Artifacts.DeleteFile(wsRoot, bgScratch); err == nil {
		t.Fatalf("DeleteFile must refuse deleting outside deliverables/")
	}
	if err := d.Artifacts.DeleteFile(wsRoot, f1.Path); err != nil {
		t.Fatalf("DeleteFile formal deliverable failed: %v", err)
	}
	if err := d.Artifacts.DeleteFile(wsRoot, f2.Path); err != nil {
		t.Fatalf("DeleteFile standalone failed: %v", err)
	}
}
