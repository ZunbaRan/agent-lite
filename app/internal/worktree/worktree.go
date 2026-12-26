package worktree

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxWorktrees is the default cap on managed worktrees.
	DefaultMaxWorktrees = 15
	branchPrefix        = "agentlite/"
	backupsDirName      = ".backups"
)

var (
	// ErrNotGitRepo is returned when a directory is not inside a git repository.
	ErrNotGitRepo = errors.New("worktree: directory is not inside a git repository")
	// ErrMaxWorktreesReached is returned when creating another worktree would exceed MaxWorktrees.
	ErrMaxWorktreesReached = errors.New("worktree: maximum managed worktree limit reached")
	// ErrOutsideBaseDir is returned when a path is outside the manager's BaseDir.
	ErrOutsideBaseDir = errors.New("worktree: path is outside managed base directory")
)

var unsafeNameRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// Info describes a managed git worktree.
type Info struct {
	Path      string
	Branch    string
	Head      string
	RepoRoot  string
	SessionID string
	Dirty     bool
	CreatedAt time.Time
}

// Manager creates, lists, and safely removes isolated git worktrees under BaseDir.
type Manager struct {
	BaseDir      string
	MaxWorktrees int
	mu           sync.Mutex
}

// NewManager creates a Manager with sensible defaults.
// If baseDir is empty, it defaults to ~/.agent_lite/worktrees.
// If maxWorktrees <= 0, it defaults to DefaultMaxWorktrees.
func NewManager(baseDir string, maxWorktrees int) *Manager {
	if strings.TrimSpace(baseDir) == "" {
		baseDir = defaultBaseDir()
	}
	if maxWorktrees <= 0 {
		maxWorktrees = DefaultMaxWorktrees
	}
	return &Manager{
		BaseDir:      baseDir,
		MaxWorktrees: maxWorktrees,
	}
}

func defaultBaseDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "agent_lite", "worktrees")
	}
	return filepath.Join(home, ".agent_lite", "worktrees")
}

func (m *Manager) baseDir() string {
	if strings.TrimSpace(m.BaseDir) != "" {
		return m.BaseDir
	}
	return defaultBaseDir()
}

func (m *Manager) maxWorktrees() int {
	if m.MaxWorktrees > 0 {
		return m.MaxWorktrees
	}
	return DefaultMaxWorktrees
}

// Create creates a new managed git worktree for sessionID on branch
// agentlite/<sanitized-sessionID>. If baseBranch is non-empty it is used as the
// starting point; otherwise HEAD is used. When syncDirty is true, uncommitted
// tracked changes from repoDir are applied into the new worktree.
func (m *Manager) Create(repoDir, sessionID, baseBranch string, syncDirty bool) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	repoRoot, err := gitTopLevel(repoDir)
	if err != nil {
		return Info{}, err
	}

	sanitizedSession := sanitizeSegment(sessionID)
	if sanitizedSession == "" {
		return Info{}, errors.New("worktree: sessionID must contain at least one alphanumeric character")
	}

	base := m.baseDir()
	if err := os.MkdirAll(base, 0o755); err != nil {
		return Info{}, fmt.Errorf("worktree: create base dir: %w", err)
	}

	// Prune stale git worktree metadata before counting.
	_, _ = runGit(repoRoot, nil, "worktree", "prune")

	count, err := m.countManagedDirs(base)
	if err != nil {
		return Info{}, err
	}
	if count >= m.maxWorktrees() {
		return Info{}, fmt.Errorf("%w (%d/%d)", ErrMaxWorktreesReached, count, m.maxWorktrees())
	}

	repoName := sanitizeSegment(filepath.Base(repoRoot))
	if repoName == "" {
		repoName = "repo"
	}
	dirName := repoName + "-" + sanitizedSession
	targetPath := filepath.Join(base, dirName)
	if _, err := os.Stat(targetPath); err == nil {
		return Info{}, fmt.Errorf("worktree: target path already exists: %s", targetPath)
	}

	branch := branchPrefix + sanitizedSession
	args := []string{"worktree", "add", "-b", branch, targetPath}
	if b := strings.TrimSpace(baseBranch); b != "" {
		args = append(args, b)
	}
	if out, err := runGit(repoRoot, nil, args...); err != nil {
		return Info{}, fmt.Errorf("worktree: git worktree add failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	if syncDirty {
		diffOut, err := runGit(repoRoot, nil, "diff", "--binary", "HEAD")
		if err != nil {
			// Best-effort cleanup if diff fails unexpectedly, though keep worktree?
			// Returning error after rolling back avoids half-initialized state.
			_, _ = runGit(repoRoot, nil, "worktree", "remove", "--force", targetPath)
			_, _ = runGit(repoRoot, nil, "worktree", "prune")
			return Info{}, fmt.Errorf("worktree: capture dirty diff: %w", err)
		}
		if len(bytes.TrimSpace(diffOut)) > 0 {
			if applyOut, err := runGit(targetPath, diffOut, "apply", "--allow-empty"); err != nil {
				// Retry without --allow-empty in case of older git versions.
				if applyOut2, err2 := runGit(targetPath, diffOut, "apply"); err2 != nil {
					_, _ = runGit(repoRoot, nil, "worktree", "remove", "--force", targetPath)
					_, _ = runGit(repoRoot, nil, "worktree", "prune")
					return Info{}, fmt.Errorf("worktree: apply dirty diff: %w (%s / %s)", err2, strings.TrimSpace(string(applyOut)), strings.TrimSpace(string(applyOut2)))
				}
			}
		}
	}

	resolvedTarget := resolvePath(targetPath)
	headSHA := ""
	if out, err := runGit(resolvedTarget, nil, "rev-parse", "HEAD"); err == nil {
		headSHA = strings.TrimSpace(string(out))
	}
	dirty, _ := isWorktreeDirty(resolvedTarget)

	return Info{
		Path:      resolvedTarget,
		Branch:    branch,
		Head:      headSHA,
		RepoRoot:  repoRoot,
		SessionID: sanitizedSession,
		Dirty:     dirty,
		CreatedAt: time.Now(),
	}, nil
}

// List returns active managed worktrees belonging to the git repository at repoDir.
func (m *Manager) List(repoDir string) ([]Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	repoRoot, err := gitTopLevel(repoDir)
	if err != nil {
		return nil, err
	}

	out, err := runGit(repoRoot, nil, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("worktree: git worktree list failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	resolvedBase := resolvePath(m.baseDir())
	entries := parsePorcelainWorktrees(string(out))
	var managed []Info
	for _, e := range entries {
		wtPath := resolvePath(e.path)
		if !isSubPath(resolvedBase, wtPath) {
			continue
		}
		// Skip entries whose directory no longer exists on disk.
		fi, err := os.Stat(wtPath)
		if err != nil || !fi.IsDir() {
			continue
		}
		dirty, _ := isWorktreeDirty(wtPath)
		sessionID := ""
		if strings.HasPrefix(e.branch, branchPrefix) {
			sessionID = strings.TrimPrefix(e.branch, branchPrefix)
		}
		managed = append(managed, Info{
			Path:      wtPath,
			Branch:    e.branch,
			Head:      e.head,
			RepoRoot:  repoRoot,
			SessionID: sessionID,
			Dirty:     dirty,
			CreatedAt: fi.ModTime(),
		})
	}
	return managed, nil
}

// BackupResult describes the safety snapshot RemoveWithBackupResult took
// before it removed a worktree. All fields are empty when the worktree was
// clean (no tracked, staged, binary or untracked changes) or already gone.
type BackupResult struct {
	// Ref is the backup ref, refs/agentlite/backup/<name>-<ts>, in the
	// repository that owns the worktree. It points at Commit.
	Ref string
	// Commit is the backup commit: the full worktree tree (tracked, staged,
	// binary and untracked files; ignored files excluded) whose parent is the
	// worktree's HEAD (no parent on an unborn HEAD).
	Commit string
	// PatchPath is <BaseDir>/.backups/<name>-<ts>.patch, a `git diff --binary`
	// from the worktree's HEAD to Commit (includes untracked and binary files).
	PatchPath string
	// Untracked lists the untracked files captured in the snapshot.
	Untracked []string
}

// RemoveWithBackup is RemoveWithBackupResult returning only the patch path.
// The backup ref is always created when the worktree had changes; callers that
// tell the user where their work went should use RemoveWithBackupResult.
func (m *Manager) RemoveWithBackup(repoDir, worktreePath string) (backupPatchPath string, err error) {
	res, err := m.RemoveWithBackupResult(repoDir, worktreePath)
	return res.PatchPath, err
}

// RemoveWithBackupResult snapshots every uncommitted change in worktreePath
// (modified, staged, binary and untracked files) into a real git commit
// stored at refs/agentlite/backup/<name>-<ts> in the repository, writes a
// binary-safe patch of the same change to <BaseDir>/.backups/<name>-<ts>.patch,
// and only then forces worktree removal and prunes git worktree metadata.
//
// If any backup step fails the worktree is left untouched and an error is
// returned: a worktree is never removed without a verified backup of its
// changes. A clean worktree is removed without creating a ref or patch.
func (m *Manager) RemoveWithBackupResult(repoDir, worktreePath string) (BackupResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	repoRoot, err := gitTopLevel(repoDir)
	if err != nil {
		return BackupResult{}, err
	}

	resolvedBase := resolvePath(m.baseDir())
	resolvedWT := resolvePath(worktreePath)
	if !isSubPath(resolvedBase, resolvedWT) {
		return BackupResult{}, fmt.Errorf("%w: %s", ErrOutsideBaseDir, worktreePath)
	}

	var res BackupResult
	if fi, statErr := os.Stat(resolvedWT); statErr == nil && fi.IsDir() {
		res, err = m.snapshotWorktree(repoRoot, resolvedWT)
		if err != nil {
			return BackupResult{}, fmt.Errorf("worktree: backup failed, worktree kept at %s: %w", resolvedWT, err)
		}
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return BackupResult{}, fmt.Errorf("worktree: stat worktree: %w", statErr)
	}

	if out, err := runGit(repoRoot, nil, "worktree", "remove", "--force", resolvedWT); err != nil {
		// If git already lost track of the worktree directory, remove it directly before pruning.
		if _, statErr := os.Stat(resolvedWT); statErr == nil {
			if rmErr := os.RemoveAll(resolvedWT); rmErr != nil {
				return res, fmt.Errorf("worktree: git worktree remove failed: %w (%s)", err, strings.TrimSpace(string(out)))
			}
		}
	}
	if out, err := runGit(repoRoot, nil, "worktree", "prune"); err != nil {
		return res, fmt.Errorf("worktree: git worktree prune failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	return res, nil
}

// snapshotWorktree records the full state of wt into a backup commit + ref +
// patch. It returns an empty result when wt has nothing to back up. It never
// touches wt's own index or files: staging happens in a temporary index.
func (m *Manager) snapshotWorktree(repoRoot, wt string) (BackupResult, error) {
	statusOut, err := runGit(wt, nil, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return BackupResult{}, fmt.Errorf("git status: %w (%s)", err, strings.TrimSpace(string(statusOut)))
	}
	changed, untracked := parsePorcelainStatusZ(statusOut)
	if !changed {
		return BackupResult{}, nil
	}

	backupsDir := filepath.Join(m.baseDir(), backupsDirName)
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		return BackupResult{}, fmt.Errorf("create backups dir: %w", err)
	}

	headSHA := ""
	unborn := false
	if out, err := runGit(wt, nil, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err == nil {
		headSHA = strings.TrimSpace(string(out))
	}
	if headSHA == "" {
		// Distinguish an unborn branch from a broken repository: an unborn
		// HEAD is still a symbolic ref to a branch that does not exist yet.
		if out, err := runGit(wt, nil, "symbolic-ref", "--quiet", "HEAD"); err != nil {
			return BackupResult{}, fmt.Errorf("resolve HEAD: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		unborn = true
	}

	tmpDir, err := os.MkdirTemp("", "agentlite-wt-backup-*")
	if err != nil {
		return BackupResult{}, fmt.Errorf("create temp index dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	indexEnv := []string{"GIT_INDEX_FILE=" + filepath.Join(tmpDir, "index")}

	if unborn {
		if out, err := runGitEnv(wt, indexEnv, nil, "read-tree", "--empty"); err != nil {
			return BackupResult{}, fmt.Errorf("git read-tree --empty: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	} else {
		if out, err := runGitEnv(wt, indexEnv, nil, "read-tree", headSHA); err != nil {
			return BackupResult{}, fmt.Errorf("git read-tree HEAD: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}
	if out, err := runGitEnv(wt, indexEnv, nil, "add", "-A"); err != nil {
		return BackupResult{}, fmt.Errorf("git add -A: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	treeOut, err := runGitEnv(wt, indexEnv, nil, "write-tree")
	if err != nil {
		return BackupResult{}, fmt.Errorf("git write-tree: %w (%s)", err, strings.TrimSpace(string(treeOut)))
	}
	tree := strings.TrimSpace(string(treeOut))
	if tree == "" {
		return BackupResult{}, errors.New("git write-tree returned an empty tree id")
	}

	now := time.Now().UTC()
	name := sanitizeRefComponent(filepath.Base(wt) + "-" + now.Format("20060102-150405.000000000"))
	ref := "refs/agentlite/backup/" + name
	if out, err := runGit(repoRoot, nil, "check-ref-format", ref); err != nil {
		return BackupResult{}, fmt.Errorf("invalid backup ref %q: %w (%s)", ref, err, strings.TrimSpace(string(out)))
	}

	msg := fmt.Sprintf("Agent Lite worktree backup\n\nWorktree: %s\nRepo: %s\nTimestamp: %s\n", wt, repoRoot, now.Format(time.RFC3339))
	commitArgs := []string{"commit-tree", "--no-gpg-sign", tree}
	if !unborn {
		commitArgs = append(commitArgs, "-p", headSHA)
	}
	commitArgs = append(commitArgs, "-m", msg)
	commitOut, err := runGitEnv(wt, backupIdentityEnv(wt), nil, commitArgs...)
	if err != nil {
		return BackupResult{}, fmt.Errorf("git commit-tree: %w (%s)", err, strings.TrimSpace(string(commitOut)))
	}
	commit := strings.TrimSpace(string(commitOut))
	if commit == "" {
		return BackupResult{}, errors.New("git commit-tree returned an empty commit id")
	}

	// Linked worktrees share the object database and refs/* (outside the
	// per-worktree namespaces) with the main repository, so the ref written
	// from repoRoot outlives the worktree. The empty old value makes git
	// refuse to overwrite an existing ref of the same name.
	if out, err := runGit(repoRoot, nil, "update-ref", "-m", "agentlite: worktree backup", ref, commit, ""); err != nil {
		return BackupResult{}, fmt.Errorf("git update-ref %s: %w (%s)", ref, err, strings.TrimSpace(string(out)))
	}
	verifyOut, err := runGit(repoRoot, nil, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return BackupResult{}, fmt.Errorf("verify backup ref %s: %w (%s)", ref, err, strings.TrimSpace(string(verifyOut)))
	}
	if got := strings.TrimSpace(string(verifyOut)); got != commit {
		return BackupResult{}, fmt.Errorf("verify backup ref %s: points at %q, want %q", ref, got, commit)
	}

	base := headSHA
	if unborn {
		emptyTree, err := runGit(repoRoot, []byte{}, "mktree")
		if err != nil {
			return BackupResult{}, fmt.Errorf("git mktree: %w (%s)", err, strings.TrimSpace(string(emptyTree)))
		}
		base = strings.TrimSpace(string(emptyTree))
	}
	diffOut, err := runGit(repoRoot, nil, "diff", "--binary", "--full-index", "--no-color", "--no-ext-diff", "--no-textconv", base, commit)
	if err != nil {
		return BackupResult{}, fmt.Errorf("git diff --binary: %w (%s)", err, strings.TrimSpace(string(diffOut)))
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# Agent Lite Worktree Backup\n")
	fmt.Fprintf(&buf, "# Repo: %s\n", repoRoot)
	fmt.Fprintf(&buf, "# Worktree: %s\n", wt)
	fmt.Fprintf(&buf, "# Timestamp: %s\n", now.Format(time.RFC3339))
	fmt.Fprintf(&buf, "# Backup ref: %s\n", ref)
	fmt.Fprintf(&buf, "# Backup commit: %s\n", commit)
	if unborn {
		fmt.Fprintf(&buf, "# Base: (unborn HEAD)\n")
	} else {
		fmt.Fprintf(&buf, "# Base: %s\n", headSHA)
	}
	if len(untracked) > 0 {
		fmt.Fprintf(&buf, "# Untracked files:\n")
		for _, u := range untracked {
			fmt.Fprintf(&buf, "#   %s\n", u)
		}
	}
	buf.WriteByte('\n')
	if len(diffOut) > 0 {
		buf.Write(diffOut)
		if diffOut[len(diffOut)-1] != '\n' {
			buf.WriteByte('\n')
		}
	}
	patchPath := filepath.Join(backupsDir, name+".patch")
	if err := os.WriteFile(patchPath, buf.Bytes(), 0o600); err != nil {
		return BackupResult{}, fmt.Errorf("write backup patch (backup ref %s kept): %w", ref, err)
	}

	return BackupResult{Ref: ref, Commit: commit, PatchPath: patchPath, Untracked: untracked}, nil
}

// parsePorcelainStatusZ parses `git status --porcelain=v1 -z` output. changed
// reports any entry at all (modified, staged, deleted, renamed, untracked);
// untracked lists the "??" paths.
func parsePorcelainStatusZ(out []byte) (changed bool, untracked []string) {
	tokens := strings.Split(string(out), "\x00")
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if len(tok) < 4 {
			continue
		}
		changed = true
		xy, path := tok[:2], tok[3:]
		if xy == "??" {
			untracked = append(untracked, path)
			continue
		}
		// Renames and copies carry their source path as the next token.
		if xy[0] == 'R' || xy[0] == 'C' || xy[1] == 'R' || xy[1] == 'C' {
			i++
		}
	}
	return changed, untracked
}

// backupIdentityEnv supplies a committer/author identity for the backup
// commit when neither the environment nor git config provides one, so the
// backup works on machines with no git identity configured.
func backupIdentityEnv(dir string) []string {
	var env []string
	name := gitConfigValue(dir, "user.name")
	email := gitConfigValue(dir, "user.email")
	if name == "" {
		if os.Getenv("GIT_AUTHOR_NAME") == "" {
			env = append(env, "GIT_AUTHOR_NAME=Agent Lite Backup")
		}
		if os.Getenv("GIT_COMMITTER_NAME") == "" {
			env = append(env, "GIT_COMMITTER_NAME=Agent Lite Backup")
		}
	}
	if email == "" {
		if os.Getenv("GIT_AUTHOR_EMAIL") == "" {
			env = append(env, "GIT_AUTHOR_EMAIL=backup@agentlite.local")
		}
		if os.Getenv("GIT_COMMITTER_EMAIL") == "" {
			env = append(env, "GIT_COMMITTER_EMAIL=backup@agentlite.local")
		}
	}
	return env
}

// gitConfigValue returns the effective value of key in dir, or "" when the
// key is unset (git config --get exits 1 for an unset key, which is the
// expected "no value" answer here, not a failure).
func gitConfigValue(dir, key string) string {
	out, err := runGit(dir, nil, "config", "--get", key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// sanitizeRefComponent turns s into a single valid ref path component per
// git check-ref-format: only [A-Za-z0-9._-], no "..", no leading "." or "-",
// no trailing "." and no ".lock" suffix.
func sanitizeRefComponent(s string) string {
	s = unsafeNameRe.ReplaceAllString(strings.TrimSpace(s), "-")
	for strings.Contains(s, "..") {
		s = strings.ReplaceAll(s, "..", ".")
	}
	for {
		before := s
		s = strings.TrimLeft(s, ".-")
		s = strings.TrimRight(s, ".")
		s = strings.TrimSuffix(s, ".lock")
		if s == before {
			break
		}
	}
	if s == "" {
		return "worktree"
	}
	return s
}

func (m *Manager) countManagedDirs(base string) (int, error) {
	entries, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("worktree: read base dir: %w", err)
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		count++
	}
	return count, nil
}

type porcelainEntry struct {
	path   string
	head   string
	branch string
}

func parsePorcelainWorktrees(out string) []porcelainEntry {
	var res []porcelainEntry
	var cur *porcelainEntry
	flush := func() {
		if cur != nil && cur.path != "" {
			res = append(res, *cur)
		}
		cur = nil
	}
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur = &porcelainEntry{path: strings.TrimPrefix(line, "worktree ")}
		case cur != nil && strings.HasPrefix(line, "HEAD "):
			cur.head = strings.TrimPrefix(line, "HEAD ")
		case cur != nil && strings.HasPrefix(line, "branch "):
			b := strings.TrimPrefix(line, "branch ")
			cur.branch = strings.TrimPrefix(b, "refs/heads/")
		}
	}
	flush()
	return res
}

func gitTopLevel(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", ErrNotGitRepo
	}
	out, err := runGit(dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrNotGitRepo, dir)
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return "", fmt.Errorf("%w: %s", ErrNotGitRepo, dir)
	}
	return resolvePath(root), nil
}

func isWorktreeDirty(dir string) (bool, error) {
	out, err := runGit(dir, nil, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

func runGit(dir string, stdin []byte, args ...string) ([]byte, error) {
	return runGitEnv(dir, nil, stdin, args...)
}

// runGitEnv runs git in dir with extraEnv appended to the process environment
// (later entries win, so extraEnv overrides inherited values).
func runGitEnv(dir string, extraEnv []string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if stderr.Len() > 0 {
			return stderr.Bytes(), err
		}
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

func sanitizeSegment(s string) string {
	s = strings.TrimSpace(s)
	s = unsafeNameRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-.")
	for strings.Contains(s, "..") {
		s = strings.ReplaceAll(s, "..", "-")
	}
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return strings.Trim(s, "-.")
}

func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if eval, err := filepath.EvalSymlinks(abs); err == nil {
		return eval
	}
	// If target doesn't exist yet, resolve parent so /var -> /private/var matches.
	parent := filepath.Dir(abs)
	if evalParent, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Join(evalParent, filepath.Base(abs))
	}
	return abs
}

func isSubPath(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == "" {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}
