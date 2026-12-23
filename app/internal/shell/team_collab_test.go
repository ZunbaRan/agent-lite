package shell

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/project"
	"agentlite/internal/theme"
)

// TestForkSnapshotSeedAndLineage forks a teammate's snapshot in the app: the
// thread header names its origin, and the seed goes out once.
func TestForkSnapshotSeedAndLineage(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	p, err := e.s.mem.CreateProjectSpace("proj-fork", "Fork 项目", "general", "")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	snap := project.Snapshot{
		ID: "snap-1", ProjectID: p.ID, Title: "接口改版", Author: project.Member{UID: "u-1", Handle: "mei"}, CreatedAt: time.Now(),
		Messages: []project.SnapshotMsg{{Role: "user", Text: "怎么拆？"}, {Role: "assistant", Text: "按资源拆。"}},
	}
	rec, err := e.s.forkFromSnapshot(snap, "")
	if err != nil {
		t.Fatalf("forkFromSnapshot: %v", err)
	}
	if rec.ForkedFrom != "snap:snap-1" || rec.ForkedFromTitle != "@mei" || rec.Home != "" || rec.Project != p.ID {
		t.Fatalf("fork record: %+v", rec)
	}
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	if txt := strings.Join(ct.Texts(), " | "); !strings.Contains(txt, "Fork 自 @mei 的快照") {
		t.Fatalf("the thread view does not show where it came from: %s", txt)
	}

	first, _ := e.s.assembleTurnContext(rec.ID, "继续")
	if strings.Count(first, "[snapshot_seed id=") != 1 || !strings.Contains(first, "@mei: 怎么拆？") {
		t.Fatalf("the first turn has no seed: %q", first)
	}
	if second, _ := e.s.assembleTurnContext(rec.ID, "继续"); strings.Contains(second, "[snapshot_seed") {
		t.Fatalf("the seed was delivered twice: %q", second)
	}
	// A message that could not be sent gives the seed back.
	e.s.returnSnapshotSeed(rec.ID, first)
	if again, _ := e.s.assembleTurnContext(rec.ID, "继续"); !strings.Contains(again, "[snapshot_seed id=") {
		t.Fatalf("the seed was lost with the failed message: %q", again)
	}
}

func TestSaveDeliverableNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	a := project.Artifact{ID: "art-1", Kind: "markdown", Title: "../../规范"}
	first, err := saveDeliverable(dir, a, []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := saveDeliverable(dir, a, []byte("two"))
	if err != nil {
		t.Fatal(err)
	}
	if first == second || filepath.Dir(first) != dir || filepath.Dir(second) != dir || filepath.Ext(second) != ".md" {
		t.Fatalf("saved to %q and %q", first, second)
	}
	if b, _ := os.ReadFile(first); string(b) != "one" {
		t.Fatalf("the first file changed: %q", b)
	}
}
