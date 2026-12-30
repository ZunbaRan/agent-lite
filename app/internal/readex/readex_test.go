package readex

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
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

// legacySchema is the schema of builds before placements and revisions.
const legacySchema = `
CREATE TABLE workspaces (
	id TEXT PRIMARY KEY, title TEXT NOT NULL,
	project_id TEXT NOT NULL DEFAULT '', doc_title TEXT NOT NULL DEFAULT '',
	doc_markdown TEXT NOT NULL DEFAULT '', doc_artifact_id TEXT NOT NULL DEFAULT '',
	doc_revision_id TEXT NOT NULL DEFAULT '', base_session_id TEXT NOT NULL DEFAULT '',
	base_entry_id TEXT NOT NULL DEFAULT '', layout_mode TEXT NOT NULL,
	active_lab_id TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL, updated INTEGER NOT NULL
);
CREATE TABLE follow_up_cards (
	id TEXT PRIMARY KEY,
	workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
	session_id TEXT NOT NULL DEFAULT '', title TEXT NOT NULL, source_kind TEXT NOT NULL,
	quote_text TEXT NOT NULL DEFAULT '', section_heading TEXT NOT NULL DEFAULT '',
	snapshot_id TEXT NOT NULL DEFAULT '', state TEXT NOT NULL,
	pinned INTEGER NOT NULL DEFAULT 0, ord INTEGER NOT NULL DEFAULT 0,
	created INTEGER NOT NULL, updated INTEGER NOT NULL
);
INSERT INTO workspaces(id,title,doc_markdown,layout_mode,created,updated) VALUES('ws','Old','# Old doc','split',1,1);
INSERT INTO follow_up_cards(id,workspace_id,title,source_kind,state,pinned,created,updated) VALUES('card','ws','Old card','general','open',1,1,1);
`

func TestLegacyDatabaseGetsNewColumns(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "readex.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err = db.Exec(legacySchema); err != nil {
		t.Fatalf("legacy schema: %v", err)
	}
	if err = db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// The second pass proves that the migration can run again.
	for pass := 1; pass <= 2; pass++ {
		svc, err := Open(dbPath)
		if err != nil {
			t.Fatalf("pass %d: Open: %v", pass, err)
		}
		ws, err := svc.GetWorkspace("ws")
		if err != nil || ws.Version != 1 || ws.DocMarkdown != "# Old doc" {
			t.Fatalf("pass %d: workspace = %+v err=%v", pass, ws, err)
		}
		card, err := svc.GetCard("card")
		if err != nil || !ValidPlacement(card.Placement) || !card.Pinned || card.Title != "Old card" {
			t.Fatalf("pass %d: card = %+v err=%v", pass, card, err)
		}
		if pass == 1 {
			_, err = svc.SetCardPlacement("card", PlacementFloating, 12.5, 40, 0)
		} else if card.Placement != PlacementFloating || card.FloatX != 12.5 {
			t.Errorf("placement lost on reopen: %+v", card)
		} else {
			_, err = svc.SaveRevisionSnapshot("ws", "after upgrade")
		}
		if err != nil {
			t.Fatalf("pass %d: write: %v", pass, err)
		}
		if err = svc.Close(); err != nil {
			t.Fatalf("pass %d: Close: %v", pass, err)
		}
	}
}

func openWithWorkspace(t *testing.T, w Workspace) (*Service, Workspace) {
	t.Helper()
	svc, err := Open(filepath.Join(t.TempDir(), "readex.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws, err := svc.CreateWorkspace(w)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	return svc, ws
}

func TestCardPlacementAndWrittenIn(t *testing.T) {
	svc, ws := openWithWorkspace(t, Workspace{Title: "Placement"})

	defaults := map[string]string{
		SourceSelection: PlacementAnchored,
		SourceFormula:   PlacementAnchored,
		SourceParams:    PlacementDocked,
		SourceGeneral:   PlacementDocked,
	}
	var card FollowUpCard
	for kind, want := range defaults {
		c, err := svc.CreateCard(FollowUpCard{WorkspaceID: ws.ID, SourceKind: kind})
		if err != nil || c.Placement != want {
			t.Errorf("CreateCard(%s): placement = %q err=%v, want %q", kind, c.Placement, err, want)
		}
		card = c
	}
	if _, err := svc.CreateCard(FollowUpCard{WorkspaceID: ws.ID, Placement: "sideways"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("CreateCard with a bad placement: err = %v", err)
	}

	if _, err := svc.SetCardPlacement(card.ID, PlacementFloating, 120.5, 64, 310.25); err != nil {
		t.Fatalf("SetCardPlacement: %v", err)
	}
	if _, err := svc.SetCardWrittenIn(card.ID, true); err != nil {
		t.Fatalf("SetCardWrittenIn: %v", err)
	}
	got, err := svc.GetCard(card.ID)
	if err != nil || got.Placement != PlacementFloating || got.FloatX != 120.5 || got.FloatY != 64 || got.AnchorY != 310.25 || !got.WrittenIn {
		t.Errorf("stored card = %+v err=%v", got, err)
	}

	if _, err := svc.SetCardPlacement(card.ID, "sideways", 0, 0, 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("SetCardPlacement with a bad placement: err = %v", err)
	}
	if _, err := svc.SetCardPlacement(card.ID, PlacementDocked, math.NaN(), 0, 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("SetCardPlacement with NaN: err = %v", err)
	}
	if _, err := svc.SetCardWrittenIn("missing", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetCardWrittenIn on a missing card: err = %v", err)
	}
}

func TestFocusCardKeepsFloatingAndPinnedOpen(t *testing.T) {
	svc, ws := openWithWorkspace(t, Workspace{Title: "Focus"})
	create := func(c FollowUpCard) string {
		t.Helper()
		c.WorkspaceID = ws.ID
		out, err := svc.CreateCard(c)
		if err != nil {
			t.Fatalf("CreateCard: %v", err)
		}
		return out.ID
	}
	floating := create(FollowUpCard{Placement: PlacementFloating})
	pinned := create(FollowUpCard{Pinned: true})
	docked := create(FollowUpCard{})
	anchored := create(FollowUpCard{SourceKind: SourceSelection})
	target := create(FollowUpCard{})

	if _, err := svc.FocusCard(ws.ID, target); err != nil {
		t.Fatalf("FocusCard: %v", err)
	}
	for id, want := range map[string]string{
		floating: CardOpen, pinned: CardOpen, target: CardOpen,
		docked: CardCollapsed, anchored: CardCollapsed,
	} {
		if c, err := svc.GetCard(id); err != nil || c.State != want {
			t.Errorf("card %+v: state want %q (err=%v)", c, want, err)
		}
	}
}

func TestRevisionSnapshotAndUndo(t *testing.T) {
	svc, ws := openWithWorkspace(t, Workspace{Title: "V1", DocTitle: "Doc 1", DocMarkdown: "# One"})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	lab1, err := svc.UpsertLabTab(LabTab{WorkspaceID: ws.ID, Title: "Lab 1", Source: "<Lab>1</Lab>", LiveValuesJSON: `{"theta":67}`})
	must(err)
	lab2, err := svc.UpsertLabTab(LabTab{WorkspaceID: ws.ID, Title: "Lab 2", Source: "<Lab>2</Lab>"})
	must(err)

	rev1, err := svc.SaveRevisionSnapshot(ws.ID, "first")
	must(err)
	if rev1.Version != 1 || rev1.Note != "first" || rev1.DocMarkdown != "# One" {
		t.Errorf("first revision = %+v", rev1)
	}

	// Rewrite everything: the document, one lab, remove a lab, add a lab.
	_, err = svc.UpdateWorkspaceTitle(ws.ID, "V2")
	must(err)
	_, err = svc.UpdateWorkspaceDoc(ws.ID, "Doc 2", "# Two", "", "")
	must(err)
	lab1.Source, lab1.LiveValuesJSON = "<Lab>changed</Lab>", `{"theta":5}`
	_, err = svc.UpsertLabTab(lab1)
	must(err)
	must(svc.DeleteLabTab(lab2.ID))
	lab3, err := svc.UpsertLabTab(LabTab{WorkspaceID: ws.ID, Title: "Lab 3"})
	must(err)
	_, err = svc.SetWorkspaceLayout(ws.ID, "", lab3.ID)
	must(err)

	rev2, err := svc.SaveRevisionSnapshot(ws.ID, "second")
	must(err)
	_, err = svc.UpdateWorkspaceDoc(ws.ID, "Doc 3", "# Three", "", "")
	must(err)
	cur, err := svc.GetWorkspace(ws.ID)
	must(err)
	if cur.Version != 3 {
		t.Errorf("version after two snapshots = %d, want 3", cur.Version)
	}
	revs, err := svc.ListRevisions(ws.ID)
	must(err)
	if len(revs) != 2 || revs[0].ID != rev2.ID || revs[1].ID != rev1.ID {
		t.Fatalf("revisions are not newest first: %+v", revs)
	}

	got, tabs, err := svc.UndoWorkspaceRevision(ws.ID)
	must(err)
	if got.Version != 2 || got.Title != "V2" || got.DocMarkdown != "# Two" || got.ActiveLabID != lab3.ID {
		t.Errorf("first undo = %+v", got)
	}
	if len(tabs) != 2 || tabs[0].ID != lab1.ID || tabs[1].ID != lab3.ID {
		t.Errorf("tabs after first undo = %+v", tabs)
	}

	got, tabs, err = svc.UndoWorkspaceRevision(ws.ID)
	must(err)
	if got.Version != 1 || got.Title != "V1" || got.DocTitle != "Doc 1" || got.DocMarkdown != "# One" {
		t.Errorf("second undo = %+v", got)
	}
	if len(tabs) != 2 || tabs[0].ID != lab1.ID || tabs[1].ID != lab2.ID ||
		tabs[0].Source != "<Lab>1</Lab>" || tabs[0].LiveValuesJSON != `{"theta":67}` {
		t.Errorf("tabs after second undo = %+v", tabs)
	}
	// Lab 3 is gone, so the workspace must open a tab that exists.
	if got.ActiveLabID != lab1.ID {
		t.Errorf("active lab = %q, want %q", got.ActiveLabID, lab1.ID)
	}

	if _, _, err = svc.UndoWorkspaceRevision(ws.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("undo with no revisions: err = %v", err)
	}
	if _, err = svc.SaveRevisionSnapshot("missing", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("snapshot of a missing workspace: err = %v", err)
	}
}

func TestSwitchWorkspaceVersionNonDestructiveAndBranchToV3(t *testing.T) {
	svc, ws := openWithWorkspace(t, Workspace{Title: "V1 Title", DocTitle: "Doc 1", DocMarkdown: "# Version One"})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	lab1, err := svc.UpsertLabTab(LabTab{
		WorkspaceID:    ws.ID,
		Title:          "Compound Lab",
		Source:         "<Lab>v1</Lab>",
		LiveValuesJSON: `{"rate":7}`,
	})
	must(err)

	if vers, err := svc.ListWorkspaceVersions(ws.ID); err != nil || len(vers) != 1 || vers[0].Version != 1 || !vers[0].Current || !vers[0].Latest {
		t.Fatalf("initial versions = %+v, err=%v", vers, err)
	}

	// Create v2.
	_, err = svc.SaveRevisionSnapshot(ws.ID, "补充费率与回撤")
	must(err)
	_, err = svc.UpdateWorkspaceTitle(ws.ID, "V2 Title")
	must(err)
	_, err = svc.UpdateWorkspaceDoc(ws.ID, "Doc 2", "# Version Two", "", "")
	must(err)
	lab1.Source, lab1.LiveValuesJSON = "<Lab>v2</Lab>", `{"rate":12}`
	_, err = svc.UpsertLabTab(lab1)
	must(err)

	vers, err := svc.ListWorkspaceVersions(ws.ID)
	must(err)
	if len(vers) != 2 || vers[0].Version != 2 || !vers[0].Current || !vers[0].Latest || vers[0].Note != "补充费率与回撤" ||
		vers[1].Version != 1 || vers[1].Current || vers[1].Note != "" {
		t.Fatalf("versions at v2 = %+v", vers)
	}

	// Switch back to v1 non-destructively: v2 must remain in the list.
	gotV1, tabsV1, err := svc.SwitchWorkspaceVersion(ws.ID, 1)
	must(err)
	if gotV1.Version != 1 || gotV1.Title != "V1 Title" || gotV1.DocMarkdown != "# Version One" {
		t.Fatalf("switched to v1 = %+v", gotV1)
	}
	if len(tabsV1) != 1 || tabsV1[0].Source != "<Lab>v1</Lab>" || tabsV1[0].LiveValuesJSON != `{"rate":7}` {
		t.Fatalf("tabs at v1 = %+v", tabsV1)
	}
	vers, err = svc.ListWorkspaceVersions(ws.ID)
	must(err)
	if len(vers) != 2 || vers[0].Version != 2 || vers[0].Current || !vers[0].Latest || vers[0].Note != "补充费率与回撤" ||
		vers[1].Version != 1 || !vers[1].Current {
		t.Fatalf("versions while viewing v1 = %+v", vers)
	}

	// Switch forward to v2 again: v2's document, lab source, and live values are intact.
	gotV2, tabsV2, err := svc.SwitchWorkspaceVersion(ws.ID, 2)
	must(err)
	if gotV2.Version != 2 || gotV2.Title != "V2 Title" || gotV2.DocMarkdown != "# Version Two" {
		t.Fatalf("switched back to v2 = %+v", gotV2)
	}
	if len(tabsV2) != 1 || tabsV2[0].Source != "<Lab>v2</Lab>" || tabsV2[0].LiveValuesJSON != `{"rate":12}` {
		t.Fatalf("tabs back at v2 = %+v", tabsV2)
	}

	// Switch to v1 and create a new iteration: must advance to v3 without clobbering v2!
	_, _, err = svc.SwitchWorkspaceVersion(ws.ID, 1)
	must(err)
	_, err = svc.SaveRevisionSnapshot(ws.ID, "从 v1 分支出的港股通对比")
	must(err)
	_, err = svc.UpdateWorkspaceDoc(ws.ID, "Doc 3", "# Version Three", "", "")
	must(err)

	vers, err = svc.ListWorkspaceVersions(ws.ID)
	must(err)
	if len(vers) != 3 ||
		vers[0].Version != 3 || !vers[0].Current || !vers[0].Latest || vers[0].Note != "从 v1 分支出的港股通对比" ||
		vers[1].Version != 2 || vers[1].Note != "补充费率与回撤" ||
		vers[2].Version != 1 || vers[2].Note != "" {
		t.Fatalf("versions after branching v1 -> v3 = %+v", vers)
	}

	// Verify legacy pre-0.11.4 revision rows (empty own_note + version_note) retain v2's note across switches.
	_, err = svc.store.db.Exec("UPDATE workspaces SET version_note='' WHERE id=?", ws.ID)
	must(err)
	wsLegacy, err := svc.CreateWorkspace(Workspace{Title: "Legacy V2", DocMarkdown: "# Legacy Two", Version: 2})
	must(err)
	_, err = svc.store.db.Exec(
		"INSERT INTO workspace_revisions(id,workspace_id,version,title,doc_title,doc_markdown,labs_json,note,own_note,created) VALUES('leg-r1',?,1,'Legacy V1','','# Legacy One','[]','旧版改写说明','',100)",
		wsLegacy.ID,
	)
	must(err)
	legVers, err := svc.ListWorkspaceVersions(wsLegacy.ID)
	must(err)
	if len(legVers) != 2 || legVers[0].Note != "旧版改写说明" || legVers[1].Note != "" {
		t.Fatalf("legacy versions before switch = %+v", legVers)
	}
	_, _, err = svc.SwitchWorkspaceVersion(wsLegacy.ID, 1)
	must(err)
	legVers, err = svc.ListWorkspaceVersions(wsLegacy.ID)
	must(err)
	if len(legVers) != 2 || legVers[0].Note != "旧版改写说明" || !legVers[1].Current {
		t.Fatalf("legacy versions after switch to v1 = %+v", legVers)
	}
}

func TestExtractSectionContext(t *testing.T) {
	short := "# Optics\n\nIntro.\n\n## Brewster **Angle** ##\n\nAt *this* angle\nR_p drops to zero.\n"
	for _, quote := range []string{"R_p drops to zero.", "angle   R_p drops", "At this angle R_p drops to ZERO"} {
		heading, excerpt := ExtractSectionContext(short, quote, 0)
		if heading != "Brewster **Angle**" || excerpt != strings.TrimSpace(short) {
			t.Errorf("quote %q: heading=%q excerpt=%q", quote, heading, excerpt)
		}
	}

	filler := strings.Repeat("填充文字 filler. ", 300)
	long := "# 总论\n\n" + filler +
		"\n\n```sh\n# not a heading\n```\n\n## 牌照\n\n境内牌照由工信部发放。\n\n" +
		"### 例外\n\n" + filler + "\n\n## 结论\n\n" + filler
	const limit = 800
	heading, excerpt := ExtractSectionContext(long, "境内牌照由工信部发放", limit)
	if heading != "牌照" {
		t.Errorf("heading = %q", heading)
	}
	if n := len([]rune(excerpt)); n > limit {
		t.Errorf("excerpt has %d runes, limit %d", n, limit)
	}
	for _, want := range []string{"- 总论\n", "  - 牌照\n", "    - 例外\n", "  - 结论\n", "境内牌照由工信部发放。"} {
		if !strings.Contains(excerpt, want) {
			t.Errorf("excerpt lacks %q:\n%s", want, excerpt)
		}
	}
	if strings.Contains(excerpt, "- not a heading") {
		t.Errorf("a code comment is in the outline:\n%s", excerpt)
	}

	// A quote deep inside a section that is longer than the limit.
	deep := "# A\n\n" + filler + "NEEDLE in the middle" + filler
	if heading, excerpt = ExtractSectionContext(deep, "NEEDLE in the middle", limit); heading != "A" || !strings.Contains(excerpt, "NEEDLE in the middle") {
		t.Errorf("deep quote: heading=%q excerpt=%q", heading, excerpt)
	}
	// Only the start of the quote is in the document.
	if heading, _ = ExtractSectionContext(long, "境内牌照由工信部发放。 例外 填充文字 and then other words", limit); heading != "牌照" {
		t.Errorf("prefix match: heading = %q", heading)
	}

	heading, excerpt = ExtractSectionContext(long, "nowhere to be found", limit)
	if heading != "" || !strings.Contains(excerpt, "- 结论") || len([]rune(excerpt)) > limit {
		t.Errorf("unmatched quote: heading=%q excerpt=%q", heading, excerpt)
	}
	for _, n := range []int{1, 5, 30} {
		if _, excerpt = ExtractSectionContext(long, "境内牌照", n); len([]rune(excerpt)) > n {
			t.Errorf("limit %d: excerpt %q is too long", n, excerpt)
		}
	}
}

func TestCardBoundsAndSizePersistence(t *testing.T) {
	svc, ws := openWithWorkspace(t, Workspace{Title: "Resize Persistence"})
	card, err := svc.CreateCard(FollowUpCard{
		WorkspaceID: ws.ID,
		Title:       "每月定投是什么意思呢",
		SourceKind:  SourceSelection,
		State:       CardOpen,
		Placement:   PlacementFloating,
		FloatX:      140,
		FloatY:      90,
		FloatW:      460,
		FloatH:      380,
	})
	if err != nil {
		t.Fatalf("CreateCard with FloatW/FloatH: %v", err)
	}
	if card.FloatW != 460 || card.FloatH != 380 {
		t.Fatalf("got FloatW=%v FloatH=%v, want 460x380", card.FloatW, card.FloatH)
	}

	updated, err := svc.SetCardBounds(card.ID, 200, 120, 580, 470)
	if err != nil {
		t.Fatalf("SetCardBounds: %v", err)
	}
	if updated.FloatX != 200 || updated.FloatY != 120 || updated.FloatW != 580 || updated.FloatH != 470 {
		t.Fatalf("SetCardBounds mismatch: %+v", updated)
	}

	resized, err := svc.SetCardSize(card.ID, 0, 0)
	if err != nil {
		t.Fatalf("SetCardSize reset: %v", err)
	}
	if resized.FloatW != 0 || resized.FloatH != 0 || resized.FloatX != 200 || resized.FloatY != 120 {
		t.Fatalf("SetCardSize should reset W/H while keeping X/Y: %+v", resized)
	}

	if _, err := svc.SetCardBounds(card.ID, 0, 0, -10, 100); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid on negative width, got %v", err)
	}
}
