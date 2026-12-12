package worktree

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	repoDir := filepath.Join(t.TempDir(), "sample-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	mustGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	mustGit("init")
	mustGit("config", "user.email", "test@agentlite.dev")
	mustGit("config", "user.name", "Agent Lite Test")
	mustGit("config", "commit.gpgsign", "false")

	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("initial line\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	mustGit("add", ".")
	mustGit("commit", "-m", "initial commit")
	return repoDir
}

func TestCreateAndListWithSyncDirty(t *testing.T) {
	repoDir := initTestRepo(t)
	baseDir := filepath.Join(t.TempDir(), "worktrees")
	mgr := NewManager(baseDir, 5)

	// Make uncommitted edit in main repo.
	dirtyContent := "initial line\nlive uncommitted edit\n"
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte(dirtyContent), 0o644); err != nil {
		t.Fatalf("modify README: %v", err)
	}

	info, err := mgr.Create(repoDir, "sess 01/alpha", "", true)
	if err != nil {
		t.Fatalf("Create(syncDirty=true) failed: %v", err)
	}
	if info.Branch != "agentlite/sess-01-alpha" {
		t.Fatalf("unexpected branch: %q", info.Branch)
	}
	if info.SessionID != "sess-01-alpha" {
		t.Fatalf("unexpected sessionID: %q", info.SessionID)
	}
	if info.Head == "" {
		t.Fatalf("expected non-empty Head SHA")
	}
	if !info.Dirty {
		t.Fatalf("expected synced worktree to be marked dirty")
	}

	gotBytes, err := os.ReadFile(filepath.Join(info.Path, "README.md"))
	if err != nil {
		t.Fatalf("read synced README: %v", err)
	}
	if string(gotBytes) != dirtyContent {
		t.Fatalf("synced content mismatch:\ngot:  %q\nwant: %q", string(gotBytes), dirtyContent)
	}

	// Create a second worktree without syncing dirty edits.
	info2, err := mgr.Create(repoDir, "sess-clean", "", false)
	if err != nil {
		t.Fatalf("Create(syncDirty=false) failed: %v", err)
	}
	if info2.Dirty {
		t.Fatalf("expected non-synced worktree to be clean")
	}
	gotClean, err := os.ReadFile(filepath.Join(info2.Path, "README.md"))
	if err != nil {
		t.Fatalf("read clean README: %v", err)
	}
	if string(gotClean) != "initial line\n" {
		t.Fatalf("unexpected clean README: %q", string(gotClean))
	}

	list, err := mgr.List(repoDir)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 managed worktrees, got %d: %+v", len(list), list)
	}
	byBranch := map[string]Info{}
	for _, w := range list {
		byBranch[w.Branch] = w
	}
	if !byBranch["agentlite/sess-01-alpha"].Dirty {
		t.Fatalf("expected sess-01-alpha to be dirty in List")
	}
	if byBranch["agentlite/sess-clean"].Dirty {
		t.Fatalf("expected sess-clean to be clean in List")
	}
	if byBranch["agentlite/sess-01-alpha"].Head != info.Head {
		t.Fatalf("head mismatch in List: got %q want %q", byBranch["agentlite/sess-01-alpha"].Head, info.Head)
	}
}

func TestCreateSyncDirtyOnCleanRepo(t *testing.T) {
	repoDir := initTestRepo(t)
	mgr := NewManager(filepath.Join(t.TempDir(), "wt"), 5)

	info, err := mgr.Create(repoDir, "clean-sync", "", true)
	if err != nil {
		t.Fatalf("Create(syncDirty=true) on clean repo failed: %v", err)
	}
	if info.Dirty {
		t.Fatalf("expected clean worktree when repo is clean")
	}
}

func TestCreateNotGitRepo(t *testing.T) {
	notRepo := t.TempDir()
	mgr := NewManager(filepath.Join(t.TempDir(), "wt"), 5)

	_, err := mgr.Create(notRepo, "s1", "", false)
	if !errors.Is(err, ErrNotGitRepo) {
		t.Fatalf("expected ErrNotGitRepo, got %v", err)
	}
}

func TestMaxWorktreesLimit(t *testing.T) {
	repoDir := initTestRepo(t)
	mgr := NewManager(filepath.Join(t.TempDir(), "wt"), 2)

	w1, err := mgr.Create(repoDir, "one", "", false)
	if err != nil {
		t.Fatalf("create 1: %v", err)
	}
	if _, err := mgr.Create(repoDir, "two", "", false); err != nil {
		t.Fatalf("create 2: %v", err)
	}
	_, err = mgr.Create(repoDir, "three", "", false)
	if !errors.Is(err, ErrMaxWorktreesReached) {
		t.Fatalf("expected ErrMaxWorktreesReached, got %v", err)
	}

	// Removing one frees capacity for a new worktree.
	if _, err := mgr.RemoveWithBackup(repoDir, w1.Path); err != nil {
		t.Fatalf("remove w1: %v", err)
	}
	if _, err := mgr.Create(repoDir, "three", "", false); err != nil {
		t.Fatalf("create 3 after removal: %v", err)
	}
}

func TestRemoveWithBackupExportsDiffAndUntracked(t *testing.T) {
	repoDir := initTestRepo(t)
	baseDir := filepath.Join(t.TempDir(), "wt")
	mgr := NewManager(baseDir, 5)

	info, err := mgr.Create(repoDir, "backup-me", "", false)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	// Modify a tracked file and add an untracked file inside the worktree.
	if err := os.WriteFile(filepath.Join(info.Path, "main.go"), []byte("package main\n\nfunc main() { println(\"PRESERVE_THIS_CHANGE\") }\n"), 0o644); err != nil {
		t.Fatalf("modify main.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(info.Path, "scratch.txt"), []byte("untracked notes\n"), 0o644); err != nil {
		t.Fatalf("write scratch.txt: %v", err)
	}

	patchPath, err := mgr.RemoveWithBackup(repoDir, info.Path)
	if err != nil {
		t.Fatalf("RemoveWithBackup failed: %v", err)
	}
	if patchPath == "" {
		t.Fatalf("expected non-empty backup patch path")
	}
	if !strings.HasPrefix(patchPath, filepath.Join(baseDir, ".backups")) {
		t.Fatalf("backup patch not in .backups dir: %s", patchPath)
	}
	if !strings.HasSuffix(patchPath, ".patch") {
		t.Fatalf("backup patch missing .patch suffix: %s", patchPath)
	}

	patchBytes, err := os.ReadFile(patchPath)
	if err != nil {
		t.Fatalf("read backup patch: %v", err)
	}
	patchStr := string(patchBytes)
	if !strings.Contains(patchStr, "PRESERVE_THIS_CHANGE") {
		t.Fatalf("backup patch missing modified content:\n%s", patchStr)
	}
	if !strings.Contains(patchStr, "scratch.txt") {
		t.Fatalf("backup patch missing untracked file listing:\n%s", patchStr)
	}

	// Worktree directory should be gone and no longer listed.
	if _, err := os.Stat(info.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree directory to be removed, stat err=%v", err)
	}
	list, err := mgr.List(repoDir)
	if err != nil {
		t.Fatalf("List after removal failed: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected 0 managed worktrees after removal, got %d", len(list))
	}
}

func TestRemoveWithBackupCleanAndSafetyGuard(t *testing.T) {
	repoDir := initTestRepo(t)
	mgr := NewManager(filepath.Join(t.TempDir(), "wt"), 5)

	// Refuses to remove outside BaseDir (e.g. main repo itself).
	if _, err := mgr.RemoveWithBackup(repoDir, repoDir); !errors.Is(err, ErrOutsideBaseDir) {
		t.Fatalf("expected ErrOutsideBaseDir, got %v", err)
	}

	// Clean worktree produces no backup file.
	info, err := mgr.Create(repoDir, "clean-remove", "", false)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	patchPath, err := mgr.RemoveWithBackup(repoDir, info.Path)
	if err != nil {
		t.Fatalf("RemoveWithBackup clean failed: %v", err)
	}
	if patchPath != "" {
		t.Fatalf("expected empty backup patch path for clean worktree, got %q", patchPath)
	}
}
