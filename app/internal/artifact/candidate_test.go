package artifact

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStageAndPromoteCandidateRevision(t *testing.T) {
	dir := t.TempDir()
	workFile := filepath.Join(dir, "contract.md")
	initial := []byte("# 服务协议\n\n第一条 服务范围\n")
	if err := os.WriteFile(workFile, initial, 0o600); err != nil {
		t.Fatal(err)
	}

	svc, err := Open(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer svc.Close()

	art, err := svc.Create(CreateInput{
		Kind:        "markdown",
		Title:       "服务协议",
		MIME:        "text/markdown",
		WorkingPath: workFile,
		Author:      "user",
		Content:     initial,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	proposed := []byte("# 服务协议\n\n第一条 服务范围\n\n第二条 累计赔偿责任上限不超过已付总额 100%。\n")
	cand, err := svc.StageCandidate(CandidateInput{
		ArtifactID:     art.ID,
		BaseRevisionID: art.HeadRevisionID,
		Author:         "loops",
		Note:           "补充责任上限条款",
		Content:        proposed,
	})
	if err != nil {
		t.Fatalf("StageCandidate: %v", err)
	}

	// Unpromoted candidate must not pollute normal Versions() list.
	vers, err := svc.Versions(art.ID)
	if err != nil || len(vers) != 1 {
		t.Fatalf("Versions() before promotion should only list 1 live revision, got %d (err=%v)", len(vers), err)
	}
	pendingList, err := svc.ListCandidates(art.ID, CandidatePending)
	if err != nil || len(pendingList) != 1 || pendingList[0].RevisionID != cand.ID {
		t.Fatalf("ListCandidates(pending): err=%v list=%+v", err, pendingList)
	}

	// Head and working file on disk MUST remain untouched before promotion!
	curArt, err := svc.Get(art.ID)
	if err != nil || curArt.HeadRevisionID != art.HeadRevisionID {
		t.Fatalf("StageCandidate should not advance head; got head=%q want=%q", curArt.HeadRevisionID, art.HeadRevisionID)
	}
	diskBytes, _ := os.ReadFile(workFile)
	if string(diskBytes) != string(initial) {
		t.Fatalf("StageCandidate must not overwrite working file before user approval")
	}

	// Candidate content is readable and diffable against head.
	candRead, err := svc.ReadContent(art.ID, cand.ID)
	if err != nil || string(candRead) != string(proposed) {
		t.Fatalf("ReadContent(candidate): err=%v got=%q", err, string(candRead))
	}

	// Promoting with a wrong expected head fails with ErrRevisionConflict.
	if _, err := svc.PromoteCandidate(art.ID, cand.ID, "wrong-head"); err != ErrRevisionConflict {
		t.Fatalf("expected ErrRevisionConflict on stale head, got %v", err)
	}

	// Promoting with expected head atomically updates head and WorkingPath.
	promoted, err := svc.PromoteCandidate(art.ID, cand.ID, art.HeadRevisionID)
	if err != nil {
		t.Fatalf("PromoteCandidate: %v", err)
	}
	if promoted.HeadRevisionID != cand.ID {
		t.Fatalf("expected head=%q, got %q", cand.ID, promoted.HeadRevisionID)
	}
	diskAfter, _ := os.ReadFile(workFile)
	if string(diskAfter) != string(proposed) {
		t.Fatalf("working file after promotion mismatch: %q", string(diskAfter))
	}
	// Once promoted, Versions() includes the promoted revision.
	versAfter, err := svc.Versions(art.ID)
	if err != nil || len(versAfter) != 2 {
		t.Fatalf("Versions() after promotion want 2, got %d (err=%v)", len(versAfter), err)
	}
}

func TestStageCandidateDoesNotBreakSubsequentSaveAndRejectsStaleParent(t *testing.T) {
	dir := t.TempDir()
	workFile := filepath.Join(dir, "budget.md")
	v1 := []byte("预算：100 万\n")
	if err := os.WriteFile(workFile, v1, 0o600); err != nil {
		t.Fatal(err)
	}
	svc, err := Open(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	art, err := svc.Create(CreateInput{
		Kind:        "markdown",
		Title:       "预算单",
		WorkingPath: workFile,
		Author:      "user",
		Content:     v1,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Stage candidate against v1 (takes revision number 2).
	candV1, err := svc.StageCandidate(CandidateInput{
		ArtifactID:     art.ID,
		BaseRevisionID: art.HeadRevisionID,
		Author:         "loops",
		Content:        []byte("预算：120 万\n"),
	})
	if err != nil {
		t.Fatalf("StageCandidate: %v", err)
	}

	// 2. Ordinary user save on top of v1 MUST succeed (takes revision number 3, no UNIQUE collision!)
	// and automatically marks candV1 as stale.
	v2 := []byte("预算：150 万（财务手改）\n")
	artV2, err := svc.Update(UpdateInput{
		ArtifactID:         art.ID,
		ExpectedRevisionID: art.HeadRevisionID,
		Author:             "user",
		Content:            v2,
	})
	if err != nil {
		t.Fatalf("Update after StageCandidate failed (P0-1 regression): %v", err)
	}

	// 3. Attempting to promote candV1 by passing the new head artV2.HeadRevisionID MUST fail with ErrCandidateStale (P0-2)!
	if _, err := svc.PromoteCandidate(art.ID, candV1.ID, artV2.HeadRevisionID); err != ErrCandidateStale {
		t.Fatalf("expected ErrCandidateStale when promoting candidate whose parent!=head, got %v", err)
	}

	staleCands, err := svc.ListCandidates(art.ID, CandidateStale)
	if err != nil || len(staleCands) != 1 || staleCands[0].RevisionID != candV1.ID {
		t.Fatalf("expected candV1 marked stale, got err=%v cands=%+v", err, staleCands)
	}

	// 4. Rejecting a candidate marks it rejected and blocks promotion.
	candV2, err := svc.StageCandidate(CandidateInput{
		ArtifactID:     art.ID,
		BaseRevisionID: artV2.HeadRevisionID,
		Author:         "loops",
		Content:        []byte("预算：160 万\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RejectCandidate(art.ID, candV2.ID); err != nil {
		t.Fatalf("RejectCandidate: %v", err)
	}
	if _, err := svc.PromoteCandidate(art.ID, candV2.ID, artV2.HeadRevisionID); err != ErrInvalid {
		t.Fatalf("expected ErrInvalid promoting rejected candidate, got %v", err)
	}
}
