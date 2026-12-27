package readex

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

func TestFullLifecycleCloseReopenAndCascade(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "readex.db")

	svc, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%q): %v", dbPath, err)
	}

	// 1. Create workspace with inline Markdown + base session.
	ws, err := svc.CreateWorkspace(Workspace{
		Title:         "Fresnel Optics & Brewster Angle",
		ProjectID:     "proj-optics",
		DocTitle:      "Chapter 4: Reflection at Dielectric Interfaces",
		DocMarkdown:   "# Fresnel Equations\n\nConsider $n_1 \\sin\\theta_i = n_2 \\sin\\theta_t$.",
		BaseSessionID: "sess-root-1",
		BaseEntryID:   "entry-msg-42",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if ws.LayoutMode != LayoutSplit {
		t.Errorf("default LayoutMode = %q, want %q", ws.LayoutMode, LayoutSplit)
	}

	// 2. Upsert two multi-tab labs.
	lab1, err := svc.UpsertLabTab(LabTab{
		WorkspaceID:    ws.ID,
		Title:          "Dielectric Interface",
		Source:         `<Lab title="Dielectric"><Slider name="theta" min="0" max="90" value="67" /></Lab>`,
		OriginEntryID:  "entry-msg-42",
		LiveValuesJSON: `{"theta": 67, "n": 1.52}`,
	})
	if err != nil {
		t.Fatalf("UpsertLabTab 1: %v", err)
	}
	lab2, err := svc.UpsertLabTab(LabTab{
		WorkspaceID:    ws.ID,
		Title:          "Thin-Film Coating",
		Source:         `<Lab title="Coating"><Slider name="thickness_nm" min="50" max="600" value="138" /></Lab>`,
		ArtifactID:     "art-lab-2",
		RevisionID:     "rev-1",
		LiveValuesJSON: `{"thickness_nm": 138}`,
	})
	if err != nil {
		t.Fatalf("UpsertLabTab 2: %v", err)
	}

	// Workspace should have auto-selected lab1 as ActiveLabID.
	wsCheck, err := svc.GetWorkspace(ws.ID)
	if err != nil {
		t.Fatalf("GetWorkspace: %v", err)
	}
	if wsCheck.ActiveLabID != lab1.ID {
		t.Errorf("ActiveLabID = %q, want %q", wsCheck.ActiveLabID, lab1.ID)
	}

	// 3. Create immutable snapshot before mutating live values.
	snap, err := svc.CreateSnapshot(Snapshot{
		WorkspaceID:    ws.ID,
		LabID:          lab1.ID,
		LabTitle:       lab1.Title,
		ValuesJSON:     `{"theta": 67, "n": 1.52, "R_s": 0.245, "R_p": 0.001}`,
		Summary:        "θ_i=67°, n=1.52 → R=12.30%",
		SectionHeading: "Brewster Angle",
	})
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	// Mutate live values on lab1 and update workspace doc/layout.
	if _, err = svc.UpdateLabValues(lab1.ID, `{"theta": 15, "n": 2.42}`); err != nil {
		t.Fatalf("UpdateLabValues: %v", err)
	}
	if _, err = svc.UpdateWorkspaceDoc(ws.ID, "Updated Title", "# Updated Doc", "art-doc-1", "rev-doc-9"); err != nil {
		t.Fatalf("UpdateWorkspaceDoc: %v", err)
	}
	if _, err = svc.SetWorkspaceLayout(ws.ID, LayoutLab, lab2.ID); err != nil {
		t.Fatalf("SetWorkspaceLayout: %v", err)
	}
	if _, err = svc.SetWorkspaceBaseSession(ws.ID, "sess-root-2", "entry-msg-99"); err != nil {
		t.Fatalf("SetWorkspaceBaseSession: %v", err)
	}

	// 4. Create 3 follow-up cards (pinned, formula, archived).
	card1, err := svc.CreateCard(FollowUpCard{
		WorkspaceID:    ws.ID,
		SessionID:      "sess-fork-1",
		Title:          "Why does R_p drop to zero at 56.7°?",
		SourceKind:     SourceParams,
		SectionHeading: "Brewster Angle",
		SnapshotID:     snap.ID,
		Pinned:         true,
	})
	if err != nil {
		t.Fatalf("CreateCard 1: %v", err)
	}
	card2, err := svc.CreateCard(FollowUpCard{
		WorkspaceID: ws.ID,
		SessionID:   "sess-fork-2",
		Title:       "Explain physical meaning of cosh^2 s denominator",
		SourceKind:  SourceFormula,
		QuoteText:   `G = \frac{1}{\cosh^2 s} \begin{pmatrix} 1+k^2 & k \\ k & 1 \end{pmatrix}`,
	})
	if err != nil {
		t.Fatalf("CreateCard 2: %v", err)
	}
	card3, err := svc.CreateCard(FollowUpCard{
		WorkspaceID: ws.ID,
		Title:       "What happens under total internal reflection?",
		SourceKind:  SourceSelection,
		QuoteText:   "When n_1 > n_2 and theta_i exceeds theta_c...",
	})
	if err != nil {
		t.Fatalf("CreateCard 3: %v", err)
	}

	// Close and reopen database to prove durable WAL persistence!
	if err = svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Also verify opening via parent directory resolves to dir/readex.db seamlessly.
	svc2, err := Open(dir)
	if err != nil {
		t.Fatalf("Reopen via dir: %v", err)
	}
	defer svc2.Close()

	reopenedWS, err := svc2.GetWorkspace(ws.ID)
	if err != nil {
		t.Fatalf("GetWorkspace after reopen: %v", err)
	}
	if reopenedWS.LayoutMode != LayoutLab || reopenedWS.ActiveLabID != lab2.ID {
		t.Errorf("unexpected layout/active lab after reopen: %+v", reopenedWS)
	}
	if reopenedWS.DocArtifactID != "art-doc-1" || reopenedWS.BaseSessionID != "sess-root-2" {
		t.Errorf("unexpected doc/session fields after reopen: %+v", reopenedWS)
	}

	labs, err := svc2.ListLabTabs(ws.ID)
	if err != nil || len(labs) != 2 {
		t.Fatalf("ListLabTabs: len=%d err=%v", len(labs), err)
	}
	vals, err := labs[0].LiveValues()
	if err != nil || vals["theta"] != float64(15) {
		t.Errorf("expected updated live theta=15, got %v (err=%v)", vals, err)
	}

	// Verify snapshot remained 100% immutable despite lab live values changing AND even after deleting lab1!
	if err = svc2.DeleteLabTab(lab1.ID); err != nil {
		t.Fatalf("DeleteLabTab: %v", err)
	}
	reopenedSnap, err := svc2.GetSnapshot(snap.ID)
	if err != nil {
		t.Fatalf("GetSnapshot after lab delete: %v", err)
	}
	snapVals, err := reopenedSnap.Values()
	if err != nil || snapVals["theta"] != float64(67) || reopenedSnap.Summary != "θ_i=67°, n=1.52 → R=12.30%" {
		t.Errorf("snapshot mutated or corrupted: %+v vals=%v", reopenedSnap, snapVals)
	}

	// Verify SQLite-level snapshot immutability trigger blocks raw UPDATE statements.
	err = svc2.store.write(func(tx *sql.Tx) error {
		_, e := tx.Exec("UPDATE snapshots SET summary='tampered' WHERE id=?", snap.ID)
		return e
	})
	if err == nil {
		t.Errorf("expected SQLite BEFORE UPDATE trigger on snapshots to reject mutation")
	}

	// Verify card focus, state transitions, and pinned ordering.
	// Focusing card3 should keep pinned card1 open, collapse non-pinned card2, and open card3.
	if _, err = svc2.FocusCard(ws.ID, card3.ID); err != nil {
		t.Fatalf("FocusCard(card3): %v", err)
	}
	c1After, _ := svc2.GetCard(card1.ID)
	c2After, _ := svc2.GetCard(card2.ID)
	c3After, _ := svc2.GetCard(card3.ID)
	if c1After.State != CardOpen {
		t.Errorf("pinned card1 should stay open, got %q", c1After.State)
	}
	if c2After.State != CardCollapsed {
		t.Errorf("non-pinned card2 should collapse when card3 is focused, got %q", c2After.State)
	}
	if c3After.State != CardOpen {
		t.Errorf("focused card3 should be open, got %q", c3After.State)
	}

	// Single-card toggle mode (FocusCard with collapseOthers=false).
	toggled, err := svc2.FocusCard(ws.ID, card3.ID, false)
	if err != nil || toggled.State != CardCollapsed {
		t.Errorf("expected FocusCard(..., false) on open card3 to toggle to collapsed, got %+v err=%v", toggled, err)
	}

	// Archive card2 and verify ListCards excludes archived by default and includes when requested.
	if _, err = svc2.SetCardState(card2.ID, CardArchived); err != nil {
		t.Fatalf("SetCardState archived: %v", err)
	}
	activeCards, err := svc2.ListCards(ws.ID)
	if err != nil || len(activeCards) != 2 {
		t.Fatalf("expected 2 non-archived cards, got %d (err=%v)", len(activeCards), err)
	}
	if activeCards[0].ID != card1.ID || !activeCards[0].Pinned {
		t.Errorf("expected pinned card1 stacked first, got %+v", activeCards[0])
	}
	allCards, err := svc2.ListCards(ws.ID, true)
	if err != nil || len(allCards) != 3 {
		t.Fatalf("expected 3 total cards including archived, got %d (err=%v)", len(allCards), err)
	}

	// Delete active lab2 and verify workspace ActiveLabID resets cleanly to "".
	if err = svc2.DeleteLabTab(lab2.ID); err != nil {
		t.Fatalf("DeleteLabTab 2: %v", err)
	}
	wsAfterLabDel, _ := svc2.GetWorkspace(ws.ID)
	if wsAfterLabDel.ActiveLabID != "" {
		t.Errorf("expected ActiveLabID cleared when last lab deleted, got %q", wsAfterLabDel.ActiveLabID)
	}

	// Cascade delete workspace and verify labs, snapshots, and cards are all removed.
	if err = svc2.DeleteWorkspace(ws.ID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	if _, err = svc2.GetWorkspace(ws.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound for deleted workspace, got %v", err)
	}
	if _, err = svc2.GetSnapshot(snap.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound for cascaded snapshot, got %v", err)
	}
	if _, err = svc2.GetCard(card1.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound for cascaded card, got %v", err)
	}
}

func TestValidationAndNotFoundErrors(t *testing.T) {
	svc, err := Open(filepath.Join(t.TempDir(), "readex.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer svc.Close()

	if _, err := svc.CreateWorkspace(Workspace{LayoutMode: "invalid"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("expected ErrInvalid for bad LayoutMode, got %v", err)
	}
	ws, err := svc.CreateWorkspace(Workspace{Title: "Valid"})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := svc.UpsertLabTab(LabTab{WorkspaceID: ws.ID, LiveValuesJSON: "not-json"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("expected ErrInvalid for malformed LiveValuesJSON, got %v", err)
	}
	if _, err := svc.CreateSnapshot(Snapshot{WorkspaceID: ws.ID, ValuesJSON: `["array-not-map"]`}); !errors.Is(err, ErrInvalid) {
		t.Errorf("expected ErrInvalid for non-object ValuesJSON, got %v", err)
	}
	if _, err := svc.CreateCard(FollowUpCard{WorkspaceID: ws.ID, SourceKind: "unknown"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("expected ErrInvalid for bad SourceKind, got %v", err)
	}
	if _, err := svc.GetWorkspace("non-existent"); !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

func TestConcurrentReadsAndWritesRaceFree(t *testing.T) {
	svc, err := Open(filepath.Join(t.TempDir(), "readex.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer svc.Close()

	ws, err := svc.CreateWorkspace(Workspace{
		Title:       "Concurrent Readex Stress",
		ProjectID:   "proj-race",
		DocMarkdown: "# Parallel Derivations",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	lab, err := svc.UpsertLabTab(LabTab{
		WorkspaceID: ws.ID,
		Title:       "Shared Lab",
		Source:      "<Lab />",
	})
	if err != nil {
		t.Fatalf("UpsertLabTab: %v", err)
	}

	const workers = 10
	const iters = 12
	var wg sync.WaitGroup

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				valJSON := fmt.Sprintf(`{"worker": %d, "step": %d}`, workerID, i)
				if _, err := svc.UpdateLabValues(lab.ID, valJSON); err != nil {
					t.Errorf("UpdateLabValues(%d,%d): %v", workerID, i, err)
					return
				}
				snap, err := svc.CreateSnapshot(Snapshot{
					WorkspaceID: ws.ID,
					LabID:       lab.ID,
					LabTitle:    lab.Title,
					ValuesJSON:  valJSON,
					Summary:     fmt.Sprintf("w=%d step=%d", workerID, i),
				})
				if err != nil {
					t.Errorf("CreateSnapshot(%d,%d): %v", workerID, i, err)
					return
				}
				card, err := svc.CreateCard(FollowUpCard{
					WorkspaceID: ws.ID,
					Title:       fmt.Sprintf("Question %d-%d", workerID, i),
					SourceKind:  SourceParams,
					SnapshotID:  snap.ID,
					Pinned:      i == 0,
				})
				if err != nil {
					t.Errorf("CreateCard(%d,%d): %v", workerID, i, err)
					return
				}
				if i%3 == 0 {
					if _, err := svc.FocusCard(ws.ID, card.ID); err != nil {
						t.Errorf("FocusCard(%d,%d): %v", workerID, i, err)
						return
					}
				}
				if _, err := svc.ListCards(ws.ID); err != nil {
					t.Errorf("ListCards: %v", err)
					return
				}
				if _, err := svc.ListSnapshots(ws.ID); err != nil {
					t.Errorf("ListSnapshots: %v", err)
					return
				}
				if _, err := svc.ListWorkspaces("proj-race"); err != nil {
					t.Errorf("ListWorkspaces: %v", err)
					return
				}
			}
		}(w)
	}
	wg.Wait()

	snaps, err := svc.ListSnapshots(ws.ID)
	if err != nil || len(snaps) != workers*iters {
		t.Fatalf("expected %d snapshots, got %d (err=%v)", workers*iters, len(snaps), err)
	}
	cards, err := svc.ListCards(ws.ID, true)
	if err != nil || len(cards) != workers*iters {
		t.Fatalf("expected %d cards, got %d (err=%v)", workers*iters, len(cards), err)
	}
}
