package shell

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/store"
	"agentlite/internal/worktree"
)

// newShellWithSessionsFile builds a Shell over a data dir whose sessions.json
// already holds raw (written before New, as on app launch).
func newShellWithSessionsFile(t *testing.T, raw []byte, asDir bool) (*Shell, string) {
	t.Helper()
	root := t.TempDir()
	dir, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "sessions.json")
	if asDir {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	} else if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	data, err := apps.Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Data: data, Registry: capability.New(), Bus: bus.New(), Backend: agent.NewFake(), Dir: dir, HasKey: true, PiOK: true})
	if err != nil {
		t.Fatal(err)
	}
	return s, root
}

func TestCorruptSessionsJSONIsBackedUpAndNeverOverwritten(t *testing.T) {
	corrupt := []byte(`{"active_id":"main","sessions":[{"id":"side-1","kind":"side","title":"precious work"`)
	s, root := newShellWithSessionsFile(t, corrupt, false)
	path := filepath.Join(root, "sessions.json")

	// The app still starts with a usable Main session in memory.
	if s.mainSession() == nil {
		t.Fatalf("expected a main session after a failed load")
	}
	s.startSideChat("new chat after failed load", "")
	s.saveSessions()

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read sessions.json: %v", err)
	}
	if !bytes.Equal(got, corrupt) {
		t.Fatalf("sessions.json was overwritten after a failed load:\n%s", got)
	}
	backups, err := filepath.Glob(filepath.Join(root, "sessions.json.corrupt-*"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected one corrupt backup, got %v (err %v)", backups, err)
	}
	if b, err := os.ReadFile(backups[0]); err != nil || !bytes.Equal(b, corrupt) {
		t.Fatalf("backup content mismatch: %q err=%v", b, err)
	}

	// An explicit reset lets saves through again.
	s.resetSessionsLoadGuard()
	s.saveSessions()
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read sessions.json after reset: %v", err)
	}
	var disk sessionsDisk
	if err := json.Unmarshal(got, &disk); err != nil {
		t.Fatalf("sessions.json after reset is not valid JSON: %v", err)
	}
	if len(disk.Sessions) == 0 || disk.Sessions[0].ID != mainSessionID {
		t.Fatalf("expected saved sessions to start with main, got %+v", disk.Sessions)
	}
}

func TestUnreadableSessionsJSONBlocksSaves(t *testing.T) {
	// A directory in place of the file is a read error that is not ErrNotExist.
	s, root := newShellWithSessionsFile(t, nil, true)
	if s.sess.loadErr == nil {
		t.Fatalf("expected the read error to be recorded")
	}
	s.saveSessions()
	fi, err := os.Stat(filepath.Join(root, "sessions.json"))
	if err != nil || !fi.IsDir() {
		t.Fatalf("sessions.json must be left alone after a read error: fi=%v err=%v", fi, err)
	}
	if partial, _ := filepath.Glob(filepath.Join(root, "sessions.json.corrupt-*")); len(partial) != 0 {
		t.Fatalf("a failed backup must not leave partial copies: %v", partial)
	}
}

func TestMissingSessionsJSONLoadsEmptyAndSaves(t *testing.T) {
	e := newEnv(t)
	if e.s.sess.loadErr != nil {
		t.Fatalf("a missing sessions.json must load as empty, got %v", e.s.sess.loadErr)
	}
	e.s.saveSessions()
	if _, err := os.Stat(filepath.Join(e.s.dir.Path(), "sessions.json")); err != nil {
		t.Fatalf("expected sessions.json written: %v", err)
	}
}

// worktreeTestRepo makes mem.Root() a git repo with one commit and returns a
// workbench session bound to a fresh managed worktree of it.
func worktreeTestRepo(t *testing.T, e *env) (repoRoot string, rec *SessionRecord, info worktree.Info) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	repoRoot = e.s.mem.Root()
	gitT(t, repoRoot, "init")
	gitT(t, repoRoot, "config", "user.email", "test@agentlite.local")
	gitT(t, repoRoot, "config", "user.name", "Agent Lite Test")
	gitT(t, repoRoot, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(repoRoot, "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, repoRoot, "add", "app.txt")
	gitT(t, repoRoot, "commit", "-m", "init")

	wb := e.s.StartWorkbenchSession("WT Safety")
	rec = e.s.sessionByID(wb.ID)
	mgr := worktree.NewManager(filepath.Join(e.s.agentDir, "worktrees"), worktree.DefaultMaxWorktrees)
	var err error
	info, err = mgr.Create(repoRoot, rec.ID, "", false)
	if err != nil {
		t.Fatalf("create worktree: %v", err)
	}
	rec.WorktreePath = info.Path
	rec.WorktreeBranch = info.Branch
	return repoRoot, rec, info
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v (%s)", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestDeleteSideChatKeepsUnmergedBranchAndBacksUpDirtyWork(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	repoRoot, rec, info := worktreeTestRepo(t, e)
	id := rec.ID

	// One commit the main repository does not have, plus untracked work.
	if err := os.WriteFile(filepath.Join(info.Path, "feature.txt"), []byte("committed on branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, info.Path, "add", "feature.txt")
	gitT(t, info.Path, "commit", "-m", "feature")
	if err := os.WriteFile(filepath.Join(info.Path, "notes.txt"), []byte("not yet committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dirty, ahead, err := e.s.sessionWorktreeRisk(*rec)
	if err != nil || !dirty || ahead != 1 {
		t.Fatalf("sessionWorktreeRisk = dirty %v ahead %d err %v; want true 1 nil", dirty, ahead, err)
	}

	e.s.deleteSideChat(id)
	if e.s.sessionByID(id) != nil {
		t.Fatalf("expected session deleted")
	}
	if _, err := os.Stat(info.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree removed, stat err=%v", err)
	}
	if out := gitT(t, repoRoot, "branch", "--list", info.Branch); out == "" {
		t.Fatalf("branch %s with an unmerged commit must be kept", info.Branch)
	}
	if got := gitT(t, repoRoot, "show", info.Branch+":feature.txt"); got != "committed on branch" {
		t.Fatalf("kept branch lost its commit: %q", got)
	}
	refs := gitT(t, repoRoot, "for-each-ref", "--format=%(refname)", "refs/agentlite/backup/")
	if refs == "" || strings.Contains(refs, "\n") {
		t.Fatalf("expected exactly one backup ref, got %q", refs)
	}
	if got := gitT(t, repoRoot, "show", refs+":notes.txt"); got != "not yet committed" {
		t.Fatalf("backup ref missing untracked work: %q", got)
	}
}

func TestRequestDeleteSideChatAsksBeforeDeletingRiskyWorktree(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	repoRoot, rec, info := worktreeTestRepo(t, e)
	id := rec.ID
	if err := os.WriteFile(filepath.Join(info.Path, "app.txt"), []byte("v2 uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// First click: the git check runs off the main thread and arms the button.
	e.s.requestDeleteSideChat(id, false)
	waitUntil(t, 5*time.Second, func() bool {
		e.s.runQueued()
		return e.s.isSideDeleteArmed(id)
	}, "delete armed for a dirty worktree")
	if e.s.sessionByID(id) == nil {
		t.Fatalf("a risky session must not be deleted on the first click")
	}
	if _, err := os.Stat(info.Path); err != nil {
		t.Fatalf("worktree must survive the first click: %v", err)
	}

	// Second click inside the window deletes, backing the change up first.
	e.s.requestDeleteSideChat(id, false)
	if e.s.sessionByID(id) != nil {
		t.Fatalf("expected deletion on the confirming click")
	}
	if e.s.isSideDeleteArmed(id) {
		t.Fatalf("arm must be cleared after deletion")
	}
	refs := gitT(t, repoRoot, "for-each-ref", "--format=%(refname)", "refs/agentlite/backup/")
	if refs == "" {
		t.Fatalf("expected a backup ref for the dirty worktree")
	}
	if got := gitT(t, repoRoot, "show", refs+":app.txt"); got != "v2 uncommitted" {
		t.Fatalf("backup ref content = %q", got)
	}
	// No commits ahead: the branch is merged into HEAD and is cleaned up.
	if out := gitT(t, repoRoot, "branch", "--list", info.Branch); out != "" {
		t.Fatalf("merged branch %s should be deleted, got %q", info.Branch, out)
	}
}

func TestRequestDeleteSideChatCleanWorktreeNeedsOneClick(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	_, rec, info := worktreeTestRepo(t, e)
	id := rec.ID

	e.s.requestDeleteSideChat(id, false)
	waitUntil(t, 5*time.Second, func() bool {
		e.s.runQueued()
		return e.s.sessionByID(id) == nil
	}, "clean worktree session deleted after one click")
	if _, err := os.Stat(info.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree removed, stat err=%v", err)
	}
}

func TestMissingWorktreeFailsClosed(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	repoRoot := e.s.mem.Root()
	wb := e.s.StartWorkbenchSession("Lost WT")
	rec := e.s.sessionByID(wb.ID)
	rec.WorkDir = repoRoot // the checkout the worktree was isolating from
	rec.WorktreePath = filepath.Join(t.TempDir(), "gone-worktree")
	rec.WorktreeBranch = "agentlite/gone"

	wantSessDir, err := e.s.mem.SessionDir(wb.ID)
	if err != nil {
		t.Fatalf("SessionDir: %v", err)
	}
	if got := e.s.ActiveWorkDir(rec); got != wantSessDir {
		t.Fatalf("ActiveWorkDir with a missing worktree = %q, want the session's own dir %q (never WorkDir %q)", got, wantSessDir, repoRoot)
	}
	if got := e.s.ActiveWorkDirForSession(wb.ID); got == repoRoot {
		t.Fatalf("ActiveWorkDirForSession fell back to the main checkout %q", got)
	}
	if got := e.s.explicitBoundWorkDir(rec); got != "" {
		t.Fatalf("explicitBoundWorkDir with a missing worktree = %q, want empty", got)
	}
}
