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
}
