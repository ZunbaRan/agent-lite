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

// RemoveWithBackup exports any uncommitted diff (git diff HEAD) and untracked
// file list from worktreePath into <BaseDir>/.backups/<name>-<ts>.patch before
// forcing worktree removal and pruning git worktree metadata.
// If the worktree has no uncommitted diff and no untracked files, backupPatchPath
// is returned empty and no backup file is created.
func (m *Manager) RemoveWithBackup(repoDir, worktreePath string) (backupPatchPath string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	repoRoot, err := gitTopLevel(repoDir)
	if err != nil {
		return "", err
	}

	resolvedBase := resolvePath(m.baseDir())
	resolvedWT := resolvePath(worktreePath)
	if !isSubPath(resolvedBase, resolvedWT) {
		return "", fmt.Errorf("%w: %s", ErrOutsideBaseDir, worktreePath)
	}

	if fi, statErr := os.Stat(resolvedWT); statErr == nil && fi.IsDir() {
		diffOut, diffErr := runGit(resolvedWT, nil, "diff", "HEAD")
		if diffErr != nil {
			// Fall back to plain diff if HEAD is somehow missing.
			diffOut, _ = runGit(resolvedWT, nil, "diff")
		}
		untrackedOut, _ := runGit(resolvedWT, nil, "ls-files", "--others", "--exclude-standard")
		untrackedLines := splitNonEmptyLines(string(untrackedOut))

		if len(bytes.TrimSpace(diffOut)) > 0 || len(untrackedLines) > 0 {
			backupsDir := filepath.Join(m.baseDir(), backupsDirName)
			if err := os.MkdirAll(backupsDir, 0o755); err != nil {
				return "", fmt.Errorf("worktree: create backups dir: %w", err)
			}
			name := sanitizeSegment(filepath.Base(resolvedWT))
			if name == "" {
				name = "worktree"
			}
			ts := time.Now().UTC().Format("20060102-150405.000000000")
			backupPatchPath = filepath.Join(backupsDir, fmt.Sprintf("%s-%s.patch", name, ts))

			var buf bytes.Buffer
			fmt.Fprintf(&buf, "# Agent Lite Worktree Backup\n")
			fmt.Fprintf(&buf, "# Repo: %s\n", repoRoot)
			fmt.Fprintf(&buf, "# Worktree: %s\n", resolvedWT)
			fmt.Fprintf(&buf, "# Timestamp: %s\n", time.Now().UTC().Format(time.RFC3339))
			if len(untrackedLines) > 0 {
				fmt.Fprintf(&buf, "# Untracked files:\n")
				for _, u := range untrackedLines {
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
			if err := os.WriteFile(backupPatchPath, buf.Bytes(), 0o600); err != nil {
				return "", fmt.Errorf("worktree: write backup patch: %w", err)
			}
		}
	}

	if out, err := runGit(repoRoot, nil, "worktree", "remove", "--force", resolvedWT); err != nil {
		// If git already lost track of the worktree directory, remove it directly before pruning.
		if _, statErr := os.Stat(resolvedWT); statErr == nil {
			if rmErr := os.RemoveAll(resolvedWT); rmErr != nil {
				return backupPatchPath, fmt.Errorf("worktree: git worktree remove failed: %w (%s)", err, strings.TrimSpace(string(out)))
			}
		}
	}
	if out, err := runGit(repoRoot, nil, "worktree", "prune"); err != nil {
		return backupPatchPath, fmt.Errorf("worktree: git worktree prune failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	return backupPatchPath, nil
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
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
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

func splitNonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}
