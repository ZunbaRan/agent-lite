// Package scriptcheck executes zero-token scheduled check scripts inside a
// pure-Go read-only JavaScript sandbox (goja) with transactional SQLite KV
// deduplication cursors (modernc.org/sqlite).
package scriptcheck

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	// MaxStateKeys bounds total persisted KV keys per schedule.
	MaxStateKeys = 128
	// MaxStateKeyBytes bounds a single KV key length.
	MaxStateKeyBytes = 256
	// MaxStateValueBytes bounds a single JSON-encoded KV value length (64 KiB).
	MaxStateValueBytes = 64 << 10
)

// StateDiff captures the staged KV state mutations produced by one script run.
type StateDiff struct {
	Updated map[string]any `json:"updated,omitempty"`
	Deleted []string       `json:"deleted,omitempty"`
}

// HasChanges reports whether the script mutated or deleted any KV entry.
func (d StateDiff) HasChanges() bool {
	return len(d.Updated) > 0 || len(d.Deleted) > 0
}

// StateStore persists per-schedule deduplication cursors in pure-Go SQLite.
type StateStore struct {
	path string
	db   *sql.DB
	mu   sync.Mutex
}

// OpenStateStore opens or creates the SQLite KV state database at path.
// Passing ":memory:" opens an isolated in-memory database (useful in tests).
func OpenStateStore(path string) (*StateStore, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, errors.New("scriptcheck state db path is required")
	}
	var dsn string
	if trimmed == ":memory:" {
		dsn = "file:scriptcheck_mem?mode=memory&cache=shared&_pragma=busy_timeout(3000)"
	} else {
		if err := os.MkdirAll(filepath.Dir(trimmed), 0o700); err != nil {
			return nil, err
		}
		dsn = fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(3000)", trimmed)
	}
	// For ":memory:", avoid sharing across distinct OpenStateStore(":memory:") instances:
	if trimmed == ":memory:" {
		dsn = "file::memory:?_pragma=busy_timeout(3000)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &StateStore{path: trimmed, db: db}
	if err := s.initSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *StateStore) initSchema() error {
	const ddl = `
CREATE TABLE IF NOT EXISTS schedule_script_state (
	schedule_id TEXT NOT NULL,
	key         TEXT NOT NULL,
	value_json  TEXT NOT NULL,
	updated_at  INTEGER NOT NULL,
	PRIMARY KEY (schedule_id, key)
);
CREATE INDEX IF NOT EXISTS idx_sss_schedule ON schedule_script_state(schedule_id);
`
	_, err := s.db.Exec(ddl)
	return err
}

// Close closes the underlying SQLite database handle.
func (s *StateStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Path returns the backing database path.
func (s *StateStore) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// LoadScheduleState reads a snapshot of all persisted KV pairs for scheduleID.
func (s *StateStore) LoadScheduleState(scheduleID string) (map[string]any, error) {
	out := map[string]any{}
	if s == nil || s.db == nil || strings.TrimSpace(scheduleID) == "" {
		return out, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.Query(
		`SELECT key, value_json FROM schedule_script_state WHERE schedule_id = ?`,
		strings.TrimSpace(scheduleID),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var k, raw string
		if err := rows.Scan(&k, &raw); err != nil {
			return nil, err
		}
		var val any
		if err := json.Unmarshal([]byte(raw), &val); err != nil {
			val = raw
		}
		out[k] = val
	}
	return out, rows.Err()
}

// ApplyStateDiff atomically commits a staged StateDiff for scheduleID.
func (s *StateStore) ApplyStateDiff(scheduleID string, diff StateDiff) error {
	if s == nil || s.db == nil {
		return nil
	}
	sid := strings.TrimSpace(scheduleID)
	if sid == "" || !diff.HasChanges() {
		return nil
	}
	nowUnix := time.Now().Unix()

	// Pre-serialize all updated values before opening the SQL transaction.
	encoded := make(map[string]string, len(diff.Updated))
	for k, v := range diff.Updated {
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("encode state key %q: %w", k, err)
		}
		encoded[k] = string(b)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, delKey := range diff.Deleted {
		if _, err := tx.Exec(`DELETE FROM schedule_script_state WHERE schedule_id = ? AND key = ?`, sid, delKey); err != nil {
			return err
		}
	}
	for k, rawJSON := range encoded {
		if _, err := tx.Exec(
			`INSERT INTO schedule_script_state (schedule_id, key, value_json, updated_at)
			 VALUES (?, ?, ?, ?)
			 ON CONFLICT(schedule_id, key) DO UPDATE SET
			   value_json = excluded.value_json,
			   updated_at = excluded.updated_at`,
			sid, k, rawJSON, nowUnix,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteScheduleState removes all persisted KV state for a deleted schedule.
func (s *StateStore) DeleteScheduleState(scheduleID string) error {
	if s == nil || s.db == nil {
		return nil
	}
	sid := strings.TrimSpace(scheduleID)
	if sid == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM schedule_script_state WHERE schedule_id = ?`, sid)
	return err
}

// stagedState buffers state.get/set/delete/keys in memory during script execution
// so state mutations are never persisted if the script fails, runs in dry-run mode,
// or fails to deliver a wake:true notification to the target session.
type stagedState struct {
	base    map[string]string // key -> canonical JSON from SQLite snapshot
	overlay map[string]string // key -> canonical JSON staged in this run
	deleted map[string]bool   // key -> staged deletion
}

func newStagedState(initial map[string]any) *stagedState {
	base := make(map[string]string, len(initial))
	for k, v := range initial {
		if b, err := json.Marshal(v); err == nil {
			base[k] = string(b)
		}
	}
	return &stagedState{
		base:    base,
		overlay: map[string]string{},
		deleted: map[string]bool{},
	}
}

func validateStateKey(key string) (string, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return "", errors.New("state key must be a non-empty string")
	}
	if len(k) > MaxStateKeyBytes {
		return "", fmt.Errorf("state key exceeds maximum length (%d bytes)", MaxStateKeyBytes)
	}
	return k, nil
}

func (st *stagedState) get(key string) (any, bool, error) {
	k, err := validateStateKey(key)
	if err != nil {
		return nil, false, err
	}
	if st.deleted[k] {
		return nil, false, nil
	}
	raw, ok := st.overlay[k]
	if !ok {
		raw, ok = st.base[k]
	}
	if !ok {
		return nil, false, nil
	}
	var val any
	if err := json.Unmarshal([]byte(raw), &val); err != nil {
		return raw, true, nil
	}
	return val, true, nil
}

func (st *stagedState) set(key string, val any) error {
	k, err := validateStateKey(key)
	if err != nil {
		return err
	}
	b, err := json.Marshal(val)
	if err != nil {
		return fmt.Errorf("state.set(%q): value is not JSON-serializable: %w", k, err)
	}
	if len(b) > MaxStateValueBytes {
		return fmt.Errorf("state.set(%q): serialized value (%d B) exceeds %d B cap", k, len(b), MaxStateValueBytes)
	}

	// Count total keys if adding a new key.
	_, existsNow := st.overlay[k]
	if !existsNow && !st.deleted[k] {
		_, existsNow = st.base[k]
	}
	if !existsNow && len(st.keys()) >= MaxStateKeys {
		return fmt.Errorf("state.set(%q): maximum %d keys per schedule exceeded", k, MaxStateKeys)
	}

	delete(st.deleted, k)
	st.overlay[k] = string(b)
	return nil
}

func (st *stagedState) del(key string) (bool, error) {
	k, err := validateStateKey(key)
	if err != nil {
		return false, err
	}
	_, inOverlay := st.overlay[k]
	_, inBase := st.base[k]
	existed := (inOverlay || inBase) && !st.deleted[k]
	delete(st.overlay, k)
	if inBase {
		st.deleted[k] = true
	} else {
		delete(st.deleted, k)
	}
	return existed, nil
}

func (st *stagedState) keys() []string {
	set := map[string]struct{}{}
	for k := range st.base {
		if !st.deleted[k] {
			set[k] = struct{}{}
		}
	}
	for k := range st.overlay {
		set[k] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (st *stagedState) diff() StateDiff {
	var d StateDiff
	for k, raw := range st.overlay {
		if prev, ok := st.base[k]; ok && prev == raw {
			continue
		}
		if d.Updated == nil {
			d.Updated = map[string]any{}
		}
		var val any
		if err := json.Unmarshal([]byte(raw), &val); err != nil {
			val = raw
		}
		d.Updated[k] = val
	}
	for k := range st.deleted {
		if _, had := st.base[k]; had {
			d.Deleted = append(d.Deleted, k)
		}
	}
	sort.Strings(d.Deleted)
	return d
}
