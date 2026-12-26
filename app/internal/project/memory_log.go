package project

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentlite/internal/memory"
)

// The project memory log. Lessons the members' agents record are rows, not
// edits of a file: an append never needs the hash of anything, so any number
// of them at once all succeed. MEMORY.md is a rendering of the log that
// travels to every replica like any other file.

// MemoryFile is the rendered project memory.
const MemoryFile = "MEMORY.md"

const (
	memoryHeader     = "# Project Auto-Memory (MEMORY.md)"
	memoryEntryMax   = 8 << 10
	memorySummaryMax = 256 << 10
)

// memoryLogSchema is applied by OpenShared. rendered_sha is the hash of the
// MEMORY.md the log last wrote: a file with another one was edited by hand.
const memoryLogSchema = `
CREATE TABLE IF NOT EXISTS project_memory_entries (
	seq        INTEGER PRIMARY KEY AUTOINCREMENT,
	id         TEXT NOT NULL,
	project_id TEXT NOT NULL,
	author     TEXT NOT NULL,
	thread_id  TEXT NOT NULL DEFAULT '',
	kind       TEXT NOT NULL DEFAULT 'lesson',
	text       TEXT NOT NULL,
	pinned     INTEGER NOT NULL DEFAULT 0,
	idem_key   TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS project_memory_entries_project ON project_memory_entries (project_id, seq);
CREATE UNIQUE INDEX IF NOT EXISTS project_memory_entries_key ON project_memory_entries (project_id, idem_key) WHERE idem_key <> '';
CREATE TABLE IF NOT EXISTS project_memory_compactions (
	project_id   TEXT PRIMARY KEY,
	through_seq  INTEGER NOT NULL DEFAULT 0,
	summary      TEXT NOT NULL DEFAULT '',
	rendered_sha TEXT NOT NULL DEFAULT '',
	updated_at   INTEGER NOT NULL
);`

// MemoryEntry is one recorded lesson, decision or fact.
type MemoryEntry struct {
	Seq       uint64    `json:"seq"`
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id"`
	Author    string    `json:"author"` // @handle, set by the server
	ThreadID  string    `json:"thread_id,omitempty"`
	Kind      string    `json:"kind"`
	Text      string    `json:"text"`
	Pinned    bool      `json:"pinned,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// MemoryEntryInput is a new entry. A repeated Key returns the entry the first
// call made.
type MemoryEntryInput struct {
	Text     string `json:"text"`
	Kind     string `json:"kind,omitempty"` // default "lesson"
	ThreadID string `json:"thread_id,omitempty"`
	Pinned   bool   `json:"pinned,omitempty"`
	Key      string `json:"key,omitempty"`
}

// MemoryCompaction is the summary that stands for the entries up to
// ThroughSeq. The entries themselves are kept.
type MemoryCompaction struct {
	ThroughSeq uint64    `json:"through_seq"`
	Summary    string    `json:"summary,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`

	renderedSHA string
}

func cleanMemoryText(text string, limit int) (string, error) {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if len(text) > limit {
		return "", fmt.Errorf("%w: this memory text is longer than %d KB", ErrInvalid, limit>>10)
	}
	if secretRE.MatchString(text) {
		return "", fmt.Errorf("%w: %w", ErrInvalid, memory.ErrSecretRejected)
	}
	return text, nil
}

const memoryColumns = `seq, id, project_id, author, thread_id, kind, text, pinned, created_at`

func scanMemory(scan func(dest ...any) error) (MemoryEntry, error) {
	var e MemoryEntry
	var pinned int
	var at int64
	if err := scan(&e.Seq, &e.ID, &e.ProjectID, &e.Author, &e.ThreadID, &e.Kind, &e.Text, &pinned, &at); err != nil {
		return MemoryEntry{}, err
	}
	e.Pinned = pinned != 0
	e.CreatedAt = time.Unix(at, 0).UTC()
	return e, nil
}

func (s *Shared) memoryEntries(where string, args ...any) ([]MemoryEntry, error) {
	rows, err := s.db.Query(`SELECT `+memoryColumns+` FROM project_memory_entries WHERE `+where+` ORDER BY seq`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MemoryEntry{}
	for rows.Next() {
		e, err := scanMemory(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Shared) memoryCompaction(pid string) (MemoryCompaction, error) {
	var c MemoryCompaction
	var at int64
	err := s.db.QueryRow(`SELECT through_seq, summary, rendered_sha, updated_at FROM project_memory_compactions WHERE project_id = ?`, pid).
		Scan(&c.ThroughSeq, &c.Summary, &c.renderedSHA, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return MemoryCompaction{}, nil
	}
	if at > 0 {
		c.UpdatedAt = time.Unix(at, 0).UTC()
	}
	return c, err
}

// memoryLine renders an entry as one Markdown bullet; further lines of its
// text are indented below it.
func memoryLine(e MemoryEntry) string {
	var sb strings.Builder
	sb.WriteString("- ")
	if e.Pinned {
		sb.WriteString("[PIN] ")
	}
	fmt.Fprintf(&sb, "[%s] %s", e.CreatedAt.UTC().Format("2006-01-02 15:04"), e.Author)
	if e.Kind != "" && e.Kind != "lesson" {
		sb.WriteString(" (" + e.Kind + ")")
	}
	text := e.Text
	for _, bullet := range []string{"- ", "* "} {
		text = strings.TrimPrefix(text, bullet)
	}
	sb.WriteString(": " + strings.ReplaceAll(text, "\n", "\n  "))
	return sb.String()
}

// renderMemory is MEMORY.md: pinned entries, the entries after the compaction
// newest first, then the summary of everything before them.
func renderMemory(entries []MemoryEntry, c MemoryCompaction) string {
	var pinned, recent []string
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		switch {
		case e.Pinned:
			pinned = append(pinned, memoryLine(e))
		case e.Seq > c.ThroughSeq:
			recent = append(recent, memoryLine(e))
		}
	}
	var sb strings.Builder
	sb.WriteString(memoryHeader + "\n")
	for _, part := range []string{strings.Join(pinned, "\n"), strings.Join(recent, "\n"), strings.TrimSpace(c.Summary)} {
		if part != "" {
			sb.WriteString("\n" + part + "\n")
		}
	}
	return sb.String()
}

// adoptMemoryFile takes over a MEMORY.md the log did not write: one from
// before the log existed, or one a member edited as a file. Its text becomes
// the summary of all entries so far, and a pinned entry whose line was
// removed is no longer pinned. It reports whether there was anything to adopt.
func (s *Shared) adoptMemoryFile(r projectRow) (bool, error) {
	b, err := os.ReadFile(filepath.Join(s.dir(r), MemoryFile))
	if os.IsNotExist(err) {
		return false, nil // the log restores it
	}
	if err != nil {
		return false, err
	}
	c, err := s.memoryCompaction(r.id)
	if err != nil {
		return false, err
	}
	sum := hashBytes(b)
	if sum == c.renderedSHA {
		return false, nil
	}
	pinned, err := s.memoryEntries(`project_id = ? AND pinned = 1`, r.id)
	if err != nil {
		return false, err
	}
	body := strings.ReplaceAll(string(b), "\r\n", "\n")
	body = strings.TrimPrefix(strings.TrimSpace(body), memoryHeader)
	var unpin []uint64
	for _, e := range pinned {
		line := memoryLine(e)
		if strings.Contains(body, line) {
			body = strings.Replace(body, line, "", 1)
		} else {
			unpin = append(unpin, e.Seq)
		}
	}
	return true, s.inTx(func(tx *sql.Tx) error {
		for _, seq := range unpin {
			if _, err := tx.Exec(`UPDATE project_memory_entries SET pinned = 0 WHERE seq = ?`, seq); err != nil {
				return err
			}
		}
		var last uint64
		if err := tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM project_memory_entries WHERE project_id = ?`, r.id).Scan(&last); err != nil {
			return err
		}
		return s.saveCompactionTx(tx, r.id, last, strings.TrimSpace(body), sum)
	})
}

func (s *Shared) saveCompactionTx(tx *sql.Tx, pid string, through uint64, summary, sum string) error {
	_, err := tx.Exec(`INSERT INTO project_memory_compactions (project_id, through_seq, summary, rendered_sha, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(project_id) DO UPDATE SET through_seq = excluded.through_seq, summary = excluded.summary,
			rendered_sha = excluded.rendered_sha, updated_at = excluded.updated_at`,
		pid, through, summary, sum, s.now().Unix())
	return err
}

// writeMemoryFile renders the log into MEMORY.md and records the change. The
// hash is stored after the file: a crash in between makes the next call adopt
// what is on disk, which repeats nothing and loses nothing.
func (s *Shared) writeMemoryFile(r projectRow, a Actor) error {
	entries, err := s.memoryEntries(`project_id = ?`, r.id)
	if err != nil {
		return err
	}
	c, err := s.memoryCompaction(r.id)
	if err != nil {
		return err
	}
	abs := filepath.Join(s.dir(r), MemoryFile)
	body := []byte(renderMemory(entries, c))
	s.keepBlobOf(abs)
	if err := writeFileAtomic(abs, body); err != nil {
		return err
	}
	s.keepBlob(body)
	if err := s.inTx(func(tx *sql.Tx) error {
		return s.saveCompactionTx(tx, r.id, c.ThroughSeq, c.Summary, hashBytes(body))
	}); err != nil {
		return err
	}
	_, err = s.record(r, a.UID, a.At())
	return err
}

// AppendMemoryEntry records an entry and renders MEMORY.md. It needs no hash
// and never conflicts.
func (s *Shared) AppendMemoryEntry(a Actor, pid string, in MemoryEntryInput) (MemoryEntry, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return MemoryEntry{}, err
	}
	text, err := cleanMemoryText(in.Text, memoryEntryMax)
	if err != nil {
		return MemoryEntry{}, err
	}
	if text == "" {
		return MemoryEntry{}, fmt.Errorf("%w: a memory entry needs text", ErrInvalid)
	}
	kind := clipText(strings.ToLower(oneLine(in.Kind)), 32)
	if kind == "" {
		kind = "lesson"
	}
	key := strings.TrimSpace(in.Key)
	if key != "" {
		prev, err := s.memoryEntries(`project_id = ? AND idem_key = ?`, r.id, key)
		if err != nil {
			return MemoryEntry{}, err
		}
		if len(prev) > 0 {
			return prev[0], nil
		}
	}
	if _, err := s.adoptMemoryFile(r); err != nil {
		return MemoryEntry{}, err
	}
	now := s.now()
	e := MemoryEntry{
		ID: newItemID("mem", now), ProjectID: r.id, Author: a.At(), ThreadID: clipText(oneLine(in.ThreadID), 128),
		Kind: kind, Text: text, Pinned: in.Pinned, CreatedAt: now.UTC().Truncate(time.Second),
	}
	pinned := 0
	if e.Pinned {
		pinned = 1
	}
	res, err := s.db.Exec(`INSERT INTO project_memory_entries (id, project_id, author, thread_id, kind, text, pinned, idem_key, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.ProjectID, e.Author, e.ThreadID, e.Kind, e.Text, pinned, key, e.CreatedAt.Unix())
	if err != nil {
		return MemoryEntry{}, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return MemoryEntry{}, err
	}
	e.Seq = uint64(seq)
	return e, s.writeMemoryFile(r, a)
}

// ListMemoryEntries returns the entries after afterSeq, oldest first, and the
// current compaction. Compacted entries are still listed.
func (s *Shared) ListMemoryEntries(a Actor, pid string, afterSeq uint64) ([]MemoryEntry, MemoryCompaction, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return nil, MemoryCompaction{}, err
	}
	entries, err := s.memoryEntries(`project_id = ? AND seq > ?`, r.id, afterSeq)
	if err != nil {
		return nil, MemoryCompaction{}, err
	}
	c, err := s.memoryCompaction(r.id)
	return entries, c, err
}

// CompactMemoryThrough makes summary stand for the entries up to throughSeq
// in MEMORY.md. Entries recorded since then are not touched. A compaction
// older than the current one is refused, and so is one that would replace a
// MEMORY.md somebody edited after the summary was written: read it again.
func (s *Shared) CompactMemoryThrough(a Actor, pid string, throughSeq uint64, summary string) error {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return err
	}
	if summary, err = cleanMemoryText(summary, memorySummaryMax); err != nil {
		return err
	}
	if summary == "" {
		return fmt.Errorf("%w: a compaction needs a summary", ErrInvalid)
	}
	adopted, err := s.adoptMemoryFile(r)
	if err != nil {
		return err
	}
	if adopted {
		sum, _ := hashFile(filepath.Join(s.dir(r), MemoryFile))
		return s.conflict(r.id, &ConflictError{Path: MemoryFile, CurrentHash: sum})
	}
	c, err := s.memoryCompaction(r.id)
	if err != nil {
		return err
	}
	if throughSeq < c.ThroughSeq {
		return fmt.Errorf("%w: the memory is already compacted through %d", ErrInvalid, c.ThroughSeq)
	}
	err = s.inTx(func(tx *sql.Tx) error {
		// Never past the last entry: a later one must not vanish.
		var last uint64
		if err := tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM project_memory_entries WHERE project_id = ?`, r.id).Scan(&last); err != nil {
			return err
		}
		return s.saveCompactionTx(tx, r.id, min(throughSeq, last), summary, c.renderedSHA)
	})
	if err != nil {
		return err
	}
	return s.writeMemoryFile(r, a)
}
