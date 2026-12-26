package shell

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func findDiffFile(files []wbDiffFile, path string) (wbDiffFile, bool) {
	for _, f := range files {
		if f.path == path {
			return f, true
		}
	}
	return wbDiffFile{}, false
}

func TestWbUntrackedDiffFiles_RendersAddedEntriesAndSkipsUnsafeBlobs(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "src/new.go", []byte("package demo\r\n\nfunc 你好() {}\n"))
	var long strings.Builder
	for i := 1; i <= wbDiffMaxRenderLines+30; i++ {
		fmt.Fprintf(&long, "line %d\n", i)
	}
	writeTestFile(t, root, "long.txt", []byte(long.String()))
	writeTestFile(t, root, "img.bin", append([]byte("PNG"), 0, 1, 2, 3))
	writeTestFile(t, root, "huge.log", bytes.Repeat([]byte("x"), wbUntrackedMaxBytes+1))
	writeTestFile(t, root, "empty.txt", nil)

	paths := []string{"src/new.go", "long.txt", "img.bin", "huge.log", "empty.txt", "gone.txt"}
	files := wbUntrackedDiffFiles(root, paths)
	if len(files) != len(paths) {
		t.Fatalf("want %d entries, got %d", len(paths), len(files))
	}
	for i, p := range paths {
		if files[i].path != p {
			t.Fatalf("entry %d path = %q, want %q (git order kept)", i, files[i].path, p)
		}
	}

	src, _ := findDiffFile(files, "src/new.go")
	if src.add != 3 || src.del != 0 || !src.open {
		t.Fatalf("src/new.go counts: add=%d del=%d open=%v", src.add, src.del, src.open)
	}
	wantSrc := []wbDiffLine{
		{ln: 1, kind: "add", text: "package demo"},
		{ln: 2, kind: "add", text: ""},
		{ln: 3, kind: "add", text: "func 你好() {}"},
	}
	if len(src.lines) != len(wantSrc) {
		t.Fatalf("src/new.go lines = %+v", src.lines)
	}
	for i, l := range wantSrc {
		if src.lines[i] != l {
			t.Fatalf("src/new.go line %d = %+v, want %+v", i, src.lines[i], l)
		}
	}

	lg, _ := findDiffFile(files, "long.txt")
	if lg.add != wbDiffMaxRenderLines+30 {
		t.Fatalf("long.txt add = %d, want %d", lg.add, wbDiffMaxRenderLines+30)
	}
	if len(lg.lines) != wbDiffMaxRenderLines+1 {
		t.Fatalf("long.txt rendered %d lines, want %d + note", len(lg.lines), wbDiffMaxRenderLines)
	}
	if last := lg.lines[len(lg.lines)-1]; last.kind != "gap" || !strings.Contains(last.text, "30 more added lines") {
		t.Fatalf("long.txt overflow note = %+v", last)
	}

	for _, tc := range []struct{ path, want string }{
		{"img.bin", "binary"},
		{"huge.log", "too large"},
		{"empty.txt", "empty"},
		{"gone.txt", "unreadable"},
	} {
		f, _ := findDiffFile(files, tc.path)
		if f.add != 0 || len(f.lines) != 1 || f.lines[0].kind != "gap" || !strings.Contains(f.lines[0].text, tc.want) {
			t.Fatalf("%s: want one %q note, got add=%d lines=%+v", tc.path, tc.want, f.add, f.lines)
		}
	}

	if err := os.Symlink(filepath.Join(root, "long.txt"), filepath.Join(root, "link.txt")); err == nil {
		got := wbUntrackedDiffFiles(root, []string{"link.txt"})
		if len(got) != 1 || len(got[0].lines) != 1 || !strings.Contains(got[0].lines[0].text, "symlink") {
			t.Fatalf("symlink must not be followed: %+v", got)
		}
	}
}

func TestWbCollectWorkbenchDiff_UnbornHeadAndUntrackedFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	writeTestFile(t, root, "staged.go", []byte("package a\n"))
	writeTestFile(t, root, "notes/todo.md", []byte("- ship\n"))
	writeTestFile(t, root, ".gitignore", []byte("ignored.txt\n"))
	writeTestFile(t, root, "ignored.txt", []byte("secret\n"))
	git("add", "staged.go")

	// Unborn HEAD: the staged file shows against the empty tree, untracked
	// files show as added, ignored files stay hidden.
	files, omitted, err := wbCollectWorkbenchDiff(root)
	if err != nil || omitted != 0 {
		t.Fatalf("unborn HEAD: err=%v omitted=%d", err, omitted)
	}
	for _, p := range []string{"staged.go", "notes/todo.md", ".gitignore"} {
		f, ok := findDiffFile(files, p)
		if !ok || f.add == 0 {
			t.Fatalf("unborn HEAD: %s missing or empty in %+v", p, files)
		}
	}
	if _, ok := findDiffFile(files, "ignored.txt"); ok {
		t.Fatalf("ignored file must not appear")
	}

	// After a commit, a modified tracked file and a fresh untracked file both show.
	git("add", "-A")
	git("commit", "-q", "-m", "init")
	writeTestFile(t, root, "staged.go", []byte("package b\n"))
	writeTestFile(t, root, "fresh.txt", []byte("hello\nworld\n"))
	files, _, err = wbCollectWorkbenchDiff(root)
	if err != nil {
		t.Fatalf("after commit: %v", err)
	}
	mod, ok := findDiffFile(files, "staged.go")
	if !ok || mod.add != 1 || mod.del != 1 {
		t.Fatalf("modified file entry = %+v (ok=%v)", mod, ok)
	}
	fresh, ok := findDiffFile(files, "fresh.txt")
	if !ok || fresh.add != 2 || fresh.lines[0].kind != "add" || fresh.lines[0].text != "hello" {
		t.Fatalf("untracked entry = %+v (ok=%v)", fresh, ok)
	}

	// A subdirectory resolves to the same repo-relative paths.
	if err := os.MkdirAll(filepath.Join(root, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub, _, err := wbCollectWorkbenchDiff(filepath.Join(root, "notes"))
	if err != nil {
		t.Fatalf("subdir: %v", err)
	}
	if _, ok := findDiffFile(sub, "fresh.txt"); !ok {
		t.Fatalf("subdir lookup lost repo-relative untracked path: %+v", sub)
	}

	// Outside any repo: no entries, no error.
	none, _, err := wbCollectWorkbenchDiff(t.TempDir())
	if err != nil || len(none) != 0 {
		t.Fatalf("non-repo dir: files=%+v err=%v", none, err)
	}
}
