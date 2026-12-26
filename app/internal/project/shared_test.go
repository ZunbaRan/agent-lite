package project

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentlite/internal/memory"
)

func corruptCopiesOf(t *testing.T, p string) []string {
	t.Helper()
	m, err := filepath.Glob(p + ".corrupt-*")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestLoadTodosFileMissingIsEmpty(t *testing.T) {
	todos, err := loadTodosFile(filepath.Join(t.TempDir(), "todos.json"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(todos) != 0 {
		t.Fatalf("todos = %+v, want none", todos)
	}
}

func TestLoadTodosFileCorruptIsKeptAndRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "todos.json")
	const bad = `[{"id":"t1","title":"Keep me"`
	mustWrite(t, p, bad)

	if _, err := loadTodosFile(p, time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)); err == nil {
		t.Fatal("a malformed todos.json must not load as an empty list")
	} else if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != bad {
		t.Fatalf("todos.json changed: %q", got)
	}
	copies := corruptCopiesOf(t, p)
	if len(copies) != 1 {
		t.Fatalf("want one corrupt copy, got %v", copies)
	}
	if b, err := os.ReadFile(copies[0]); err != nil || string(b) != bad {
		t.Fatalf("copy = %q, %v", b, err)
	}
}

func TestReadStateFileUnreadableIsAnError(t *testing.T) {
	// A directory where the file should be: reading fails with something other
	// than "not found", which must never read as empty.
	p := filepath.Join(t.TempDir(), "biz.json")
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := readStateFile(p); err == nil {
		t.Fatal("an unreadable state file must be an error")
	}
	if _, err := loadTodosFile(p, time.Now()); err == nil {
		t.Fatal("an unreadable todos.json must be an error")
	}
	if b, err := readStateFile(filepath.Join(t.TempDir(), "missing.json")); err != nil || b != nil {
		t.Fatalf("missing file = %q, %v; want empty", b, err)
	}
}

func TestWriteMetaRefusesToOverwriteCorruptMeta(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "_meta", "project.json")
	const bad = `{"title":"Real title",`
	mustWrite(t, p, bad)
	s := &Shared{opts: SharedOptions{Now: func() time.Time { return time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC) }}}

	err := s.writeMeta(dir, func(m *memory.ProjectMeta) { m.Title = "Clobbered" })
	if err == nil {
		t.Fatal("writeMeta wrote over a project.json it could not parse")
	}
	got, rerr := os.ReadFile(p)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if string(got) != bad {
		t.Fatalf("project.json changed: %q", got)
	}
	if copies := corruptCopiesOf(t, p); len(copies) != 1 {
		t.Fatalf("want one corrupt copy, got %v", copies)
	}

	// A missing file is still created.
	fresh := t.TempDir()
	if err := s.writeMeta(fresh, func(m *memory.ProjectMeta) { m.Title = "New" }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(fresh, "_meta", "project.json")); err != nil {
		t.Fatal(err)
	}
}
