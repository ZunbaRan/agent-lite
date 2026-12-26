package shell

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	// wbDiffEmptyTreeHash is git's well-known SHA-1 empty tree; diffing
	// against it shows every tracked (staged) file as added while HEAD is
	// unborn. wbDiffEmptyTree asks git first so SHA-256 repositories work.
	wbDiffEmptyTreeHash = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

	// wbUntrackedMaxBytes is the largest untracked file previewed in the Diff
	// tab; larger files get a "too large" entry and are not read past it.
	wbUntrackedMaxBytes = 256 << 10

	// wbUntrackedSniffBytes is how much of a file is checked for NUL bytes.
	wbUntrackedSniffBytes = 8 << 10

	// wbUntrackedMaxFiles bounds how many untracked files one refresh reads.
	wbUntrackedMaxFiles = 200

	// wbDiffMaxRenderLines matches parseUnifiedDiff's per-file line budget.
	wbDiffMaxRenderLines = 120
)

// wbCollectWorkbenchDiff returns the Diff tab entries for the git work tree
// containing dir: tracked changes against HEAD (or the empty tree when HEAD
// is unborn) followed by untracked, non-ignored files as added entries, plus
// how many untracked files were left out by wbUntrackedMaxFiles. A dir outside
// any git work tree yields no entries and no error.
func wbCollectWorkbenchDiff(dir string) (files []wbDiffFile, omittedUntracked int, err error) {
	topRaw, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		// Not a git work tree (or no git): the Diff tab is simply empty.
		return nil, 0, nil
	}
	root := strings.TrimSpace(string(topRaw))
	if root == "" {
		return nil, 0, nil
	}

	base := "HEAD"
	if exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", "HEAD^{commit}").Run() != nil {
		base = wbDiffEmptyTree(root)
	}
	raw, err := exec.Command("git", "-C", root, "diff", "--no-color", "--no-ext-diff", "--src-prefix=a/", "--dst-prefix=b/", "--unified=2", base).Output()
	if err != nil {
		return nil, 0, fmt.Errorf("git diff %s: %w", base, wbGitErr(err))
	}
	var out []wbDiffFile
	if len(bytes.TrimSpace(raw)) > 0 {
		out = parseUnifiedDiff(string(raw))
	}

	listed, err := exec.Command("git", "-C", root, "ls-files", "--others", "--exclude-standard", "-z").Output()
	if err != nil {
		return out, 0, fmt.Errorf("git ls-files --others: %w", wbGitErr(err))
	}
	var paths []string
	for _, p := range strings.Split(string(listed), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	if len(paths) > wbUntrackedMaxFiles {
		omittedUntracked = len(paths) - wbUntrackedMaxFiles
		paths = paths[:wbUntrackedMaxFiles]
	}
	return append(out, wbUntrackedDiffFiles(root, paths)...), omittedUntracked, nil
}

// wbGitErr folds git's stderr into an *exec.ExitError so the log says why.
func wbGitErr(err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if msg := strings.TrimSpace(string(ee.Stderr)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
	}
	return err
}

// wbUntrackedDiffFiles renders untracked files (slash paths relative to root,
// as git ls-files prints them) as all-added diff entries. Binary, oversized,
// unreadable and non-regular files get a single note line instead of content.
func wbUntrackedDiffFiles(root string, paths []string) []wbDiffFile {
	if len(paths) == 0 {
		return nil
	}
	out := make([]wbDiffFile, 0, len(paths))
	for _, p := range paths {
		out = append(out, wbUntrackedDiffFile(root, p))
	}
	return out
}

func wbDiffNote(text string) wbDiffLine {
	return wbDiffLine{ln: 0, kind: "gap", text: text}
}

func wbUntrackedDiffFile(root, rel string) wbDiffFile {
	df := wbDiffFile{path: rel, open: true}
	full := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	if err != nil {
		df.lines = []wbDiffLine{wbDiffNote("new file · unreadable: " + err.Error())}
		return df
	}
	if !info.Mode().IsRegular() {
		kind := "special file"
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			kind = "symlink"
		case info.IsDir():
			kind = "directory"
		}
		df.lines = []wbDiffLine{wbDiffNote("new " + kind + " · not previewed")}
		return df
	}
	if info.Size() > wbUntrackedMaxBytes {
		df.lines = []wbDiffLine{wbDiffNote(fmt.Sprintf("new file · too large to preview (%s)", wbHumanBytes(info.Size())))}
		return df
	}

	f, err := os.Open(full)
	if err != nil {
		df.lines = []wbDiffLine{wbDiffNote("new file · unreadable: " + err.Error())}
		return df
	}
	data, readErr := io.ReadAll(io.LimitReader(f, wbUntrackedMaxBytes+1))
	closeErr := f.Close()
	if readErr != nil {
		df.lines = []wbDiffLine{wbDiffNote("new file · unreadable: " + readErr.Error())}
		return df
	}
	if closeErr != nil {
		df.lines = []wbDiffLine{wbDiffNote("new file · unreadable: " + closeErr.Error())}
		return df
	}
	if len(data) > wbUntrackedMaxBytes {
		// Grew after Lstat.
		df.lines = []wbDiffLine{wbDiffNote(fmt.Sprintf("new file · too large to preview (>%s)", wbHumanBytes(wbUntrackedMaxBytes)))}
		return df
	}
	if bytes.IndexByte(data[:min(len(data), wbUntrackedSniffBytes)], 0) >= 0 {
		df.lines = []wbDiffLine{wbDiffNote(fmt.Sprintf("new binary file · %s", wbHumanBytes(int64(len(data)))))}
		return df
	}
	if len(data) == 0 {
		df.lines = []wbDiffLine{wbDiffNote("new empty file")}
		return df
	}

	text := strings.TrimSuffix(string(data), "\n")
	lines := strings.Split(text, "\n")
	df.add = len(lines)
	limit := min(len(lines), wbDiffMaxRenderLines)
	df.lines = make([]wbDiffLine, 0, limit+1)
	for i := 0; i < limit; i++ {
		df.lines = append(df.lines, wbDiffLine{ln: i + 1, kind: "add", text: strings.TrimSuffix(lines[i], "\r")})
	}
	if rest := len(lines) - limit; rest > 0 {
		df.lines = append(df.lines, wbDiffNote(fmt.Sprintf("↕ %d more added lines", rest)))
	}
	return df
}

func wbHumanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// wbDiffEmptyTree returns the empty tree id in the repository's own object
// format (SHA-1 or SHA-256), computed without writing to the object store.
// It falls back to the SHA-1 constant only if git cannot hash it.
func wbDiffEmptyTree(root string) string {
	cmd := exec.Command("git", "-C", root, "hash-object", "-t", "tree", "--stdin")
	cmd.Stdin = bytes.NewReader(nil)
	out, err := cmd.Output()
	if id := strings.TrimSpace(string(out)); err == nil && id != "" {
		return id
	}
	return wbDiffEmptyTreeHash
}
