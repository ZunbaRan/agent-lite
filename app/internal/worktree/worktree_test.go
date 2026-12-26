package worktree

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
}

func gitOut(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, stderr.String())
	}
	return stdout.Bytes()
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	requireGit(t)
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

func TestRemoveWithBackupResultSnapshotsFullTreeIntoRef(t *testing.T) {
	repoDir := initTestRepo(t)
	baseDir := filepath.Join(t.TempDir(), "wt")
	mgr := NewManager(baseDir, 5)

	info, err := mgr.Create(repoDir, "snap me", "", false)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	modified := "package main\n\nfunc main() { println(\"MODIFIED_TRACKED\") }\n"
	if err := os.WriteFile(filepath.Join(info.Path, "main.go"), []byte(modified), 0o644); err != nil {
		t.Fatalf("modify main.go: %v", err)
	}
	staged := "staged but never committed\n"
	if err := os.WriteFile(filepath.Join(info.Path, "staged.txt"), []byte(staged), 0o644); err != nil {
		t.Fatalf("write staged.txt: %v", err)
	}
	gitOut(t, info.Path, "add", "staged.txt")
	binary := []byte{0x00, 0xff, 0x10, 0x00, 0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x7f}
	if err := os.MkdirAll(filepath.Join(info.Path, "assets"), 0o755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(info.Path, "assets", "blob.bin"), binary, 0o644); err != nil {
		t.Fatalf("write blob.bin: %v", err)
	}
	untracked := "untracked notes that must survive\n"
	if err := os.WriteFile(filepath.Join(info.Path, "scratch.txt"), []byte(untracked), 0o644); err != nil {
		t.Fatalf("write scratch.txt: %v", err)
	}

	res, err := mgr.RemoveWithBackupResult(repoDir, info.Path)
	if err != nil {
		t.Fatalf("RemoveWithBackupResult failed: %v", err)
	}
	if !strings.HasPrefix(res.Ref, "refs/agentlite/backup/") {
		t.Fatalf("unexpected backup ref %q", res.Ref)
	}
	if res.Commit == "" {
		t.Fatalf("expected backup commit id")
	}

	// The ref lives in the main repository after the worktree is gone.
	if got := strings.TrimSpace(string(gitOut(t, repoDir, "rev-parse", res.Ref))); got != res.Commit {
		t.Fatalf("ref %s points at %q, want %q", res.Ref, got, res.Commit)
	}
	if got := strings.TrimSpace(string(gitOut(t, repoDir, "rev-parse", res.Ref+"^"))); got != info.Head {
		t.Fatalf("backup parent = %q, want worktree HEAD %q", got, info.Head)
	}
	if got := string(gitOut(t, repoDir, "show", res.Ref+":scratch.txt")); got != untracked {
		t.Fatalf("untracked content = %q, want %q", got, untracked)
	}
	if got := string(gitOut(t, repoDir, "show", res.Ref+":staged.txt")); got != staged {
		t.Fatalf("staged content = %q, want %q", got, staged)
	}
	if got := string(gitOut(t, repoDir, "show", res.Ref+":main.go")); got != modified {
		t.Fatalf("modified content = %q, want %q", got, modified)
	}
	if got := gitOut(t, repoDir, "cat-file", "blob", res.Ref+":assets/blob.bin"); !bytes.Equal(got, binary) {
		t.Fatalf("binary content did not round-trip: got %v want %v", got, binary)
	}
	foundUntracked := false
	for _, u := range res.Untracked {
		if u == "scratch.txt" {
			foundUntracked = true
		}
	}
	if !foundUntracked {
		t.Fatalf("expected scratch.txt in untracked list, got %v", res.Untracked)
	}

	// The patch exists, names the ref, and applies cleanly (binary included)
	// to a checkout of the same base commit.
	if !strings.HasPrefix(res.PatchPath, filepath.Join(baseDir, ".backups")) || !strings.HasSuffix(res.PatchPath, ".patch") {
		t.Fatalf("unexpected patch path %q", res.PatchPath)
	}
	patch, err := os.ReadFile(res.PatchPath)
	if err != nil {
		t.Fatalf("read patch: %v", err)
	}
	for _, want := range []string{res.Ref, "MODIFIED_TRACKED", "scratch.txt", "staged.txt", "GIT binary patch"} {
		if !bytes.Contains(patch, []byte(want)) {
			t.Fatalf("patch missing %q:\n%s", want, patch)
		}
	}
	gitOut(t, repoDir, "apply", "--check", res.PatchPath)

	if _, err := os.Stat(info.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree directory removed, stat err=%v", err)
	}
	// The user's branch is untouched by the backup.
	if got := strings.TrimSpace(string(gitOut(t, repoDir, "rev-parse", info.Branch))); got != info.Head {
		t.Fatalf("branch %s moved to %q, want %q", info.Branch, got, info.Head)
	}
}

func TestRemoveWithBackupKeepsWorktreeWhenBackupFails(t *testing.T) {
	repoDir := initTestRepo(t)
	mgr := NewManager(filepath.Join(t.TempDir(), "wt"), 5)

	info, err := mgr.Create(repoDir, "keep-me", "", false)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(info.Path, "precious.txt"), []byte("do not lose\n"), 0o644); err != nil {
		t.Fatalf("write precious.txt: %v", err)
	}
	// A ref named refs/agentlite/backup makes every refs/agentlite/backup/<x>
	// impossible to create (directory/file conflict), so update-ref fails.
	gitOut(t, repoDir, "update-ref", "refs/agentlite/backup", "HEAD")

	res, err := mgr.RemoveWithBackupResult(repoDir, info.Path)
	if err == nil {
		t.Fatalf("expected backup failure, got result %+v", res)
	}
	if res.Ref != "" || res.PatchPath != "" {
		t.Fatalf("expected empty result on failure, got %+v", res)
	}
	if got, err := os.ReadFile(filepath.Join(info.Path, "precious.txt")); err != nil || string(got) != "do not lose\n" {
		t.Fatalf("worktree must be kept on backup failure: content=%q err=%v", got, err)
	}
	list, err := mgr.List(repoDir)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(list) != 1 || list[0].Path != info.Path {
		t.Fatalf("expected worktree still registered, got %+v", list)
	}
	// The user's own index was never touched by the temporary snapshot index.
	if status := string(gitOut(t, info.Path, "status", "--porcelain")); !strings.Contains(status, "?? precious.txt") {
		t.Fatalf("expected precious.txt still untracked in the real index, status:\n%s", status)
	}

	// A bad repoRoot also refuses before touching the worktree.
	if _, err := mgr.RemoveWithBackupResult(t.TempDir(), info.Path); !errors.Is(err, ErrNotGitRepo) {
		t.Fatalf("expected ErrNotGitRepo for bad repo dir, got %v", err)
	}
	if _, err := os.Stat(info.Path); err != nil {
		t.Fatalf("worktree removed despite bad repo dir: %v", err)
	}
}

func TestSanitizeRefComponentProducesValidRefs(t *testing.T) {
	requireGit(t)
	for _, in := range []string{
		"repo-side-1", " spaced name ", "a..b", "~^:?*[\\x", ".hidden", "-dash", "trail.", "name.lock",
		"x.lock.lock", "@", "@{u}", "中文-会话", "", "...", "a/b/c",
	} {
		got := sanitizeRefComponent(in)
		if got == "" {
			t.Fatalf("sanitizeRefComponent(%q) is empty", in)
		}
		cmd := exec.Command("git", "check-ref-format", "refs/agentlite/backup/"+got)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sanitizeRefComponent(%q) = %q is not a valid ref: %v %s", in, got, err, out)
		}
	}
}
