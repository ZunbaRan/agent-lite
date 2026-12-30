package readex

import (
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store wraps a pure-Go modernc.org/sqlite database connection in WAL mode.
type Store struct {
	db   *sql.DB
	path string
}

// OpenStore opens or creates the Readex SQLite database at dbPath (or dbPath/readex.db
// if dbPath points to an existing directory), enabling WAL mode, foreign keys, and
// IMMEDIATE write transactions.
func OpenStore(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, ErrInvalid
	}
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	if info, statErr := os.Stat(abs); statErr == nil && info.IsDir() {
		abs = filepath.Join(abs, "readex.db")
	}
	if err = os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, err
	}

	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u := url.URL{
		Scheme:   "file",
		Path:     p,
		RawQuery: "_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_txlock=immediate",
	}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)

	s := &Store{db: db, path: abs}
	if _, err = db.Exec("PRAGMA journal_mode=WAL"); err == nil {
		err = s.write(func(tx *sql.Tx) error {
			if _, e := tx.Exec(schema); e != nil {
				return e
			}
			return migrateColumns(tx)
		})
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// addedColumns lists the columns introduced after the first released schema.
// CREATE TABLE IF NOT EXISTS leaves an existing table as it is, so databases
// from older builds get them through ALTER TABLE.
var addedColumns = []struct{ table, column, def string }{
	{"workspaces", "version", "INTEGER NOT NULL DEFAULT 1"},
	{"workspaces", "version_note", "TEXT NOT NULL DEFAULT ''"},
	{"workspace_revisions", "own_note", "TEXT NOT NULL DEFAULT ''"},
	{"follow_up_cards", "placement", "TEXT NOT NULL DEFAULT 'docked'"},
	{"follow_up_cards", "anchor_y", "REAL NOT NULL DEFAULT 0"},
	{"follow_up_cards", "float_x", "REAL NOT NULL DEFAULT 0"},
	{"follow_up_cards", "float_y", "REAL NOT NULL DEFAULT 0"},
	{"follow_up_cards", "float_w", "REAL NOT NULL DEFAULT 0"},
	{"follow_up_cards", "float_h", "REAL NOT NULL DEFAULT 0"},
	{"follow_up_cards", "written_in", "INTEGER NOT NULL DEFAULT 0"},
}

// migrateColumns adds every missing column. It is a no-op on a current database.
func migrateColumns(tx *sql.Tx) error {
	existing := map[string]map[string]bool{}
	for _, c := range addedColumns {
		cols, ok := existing[c.table]
		if !ok {
			var err error
			if cols, err = tableColumns(tx, c.table); err != nil {
				return err
			}
			existing[c.table] = cols
		}
		if cols[c.column] {
			continue
		}
		if _, err := tx.Exec("ALTER TABLE " + c.table + " ADD COLUMN " + c.column + " " + c.def); err != nil {
			return err
		}
		cols[c.column] = true
	}
	return nil
}

func tableColumns(q querier, table string) (map[string]bool, error) {
	names, err := collect(q, func(row scanner) (string, error) {
		var name string
		err := row.Scan(&name)
		return name, err
	}, "SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, err
	}
	cols := make(map[string]bool, len(names))
	for _, n := range names {
		cols[n] = true
	}
	return cols, nil
}

// Path returns the resolved absolute path of the SQLite database file.
func (s *Store) Path() string { return s.path }

// Close closes the underlying SQLite database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) write(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type querier interface {
	QueryRow(string, ...any) *sql.Row
	Query(string, ...any) (*sql.Rows, error)
}

type scanner interface {
	Scan(...any) error
}

func found(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

func collect[T any](q querier, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

func now() time.Time             { return time.Now().UTC() }
func instant(ns int64) time.Time { return time.Unix(0, ns).UTC() }

const schema = `
CREATE TABLE IF NOT EXISTS workspaces (
	id              TEXT PRIMARY KEY,
	title           TEXT NOT NULL,
	project_id      TEXT NOT NULL DEFAULT '',
	doc_title       TEXT NOT NULL DEFAULT '',
	doc_markdown    TEXT NOT NULL DEFAULT '',
	doc_artifact_id TEXT NOT NULL DEFAULT '',
	doc_revision_id TEXT NOT NULL DEFAULT '',
	base_session_id TEXT NOT NULL DEFAULT '',
	base_entry_id   TEXT NOT NULL DEFAULT '',
	layout_mode     TEXT NOT NULL CHECK(layout_mode IN ('split','reading','lab')),
	active_lab_id   TEXT NOT NULL DEFAULT '',
	version         INTEGER NOT NULL DEFAULT 1,
	version_note    TEXT NOT NULL DEFAULT '',
	created         INTEGER NOT NULL,
	updated         INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS workspaces_by_project ON workspaces(project_id, updated DESC);
CREATE INDEX IF NOT EXISTS workspaces_by_updated ON workspaces(updated DESC);

CREATE TABLE IF NOT EXISTS lab_tabs (
	id               TEXT PRIMARY KEY,
	workspace_id     TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
	title            TEXT NOT NULL,
	source           TEXT NOT NULL DEFAULT '',
	artifact_id      TEXT NOT NULL DEFAULT '',
	revision_id      TEXT NOT NULL DEFAULT '',
	origin_entry_id  TEXT NOT NULL DEFAULT '',
	live_values_json TEXT NOT NULL DEFAULT '{}',
	ord              INTEGER NOT NULL DEFAULT 0,
	updated          INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS lab_tabs_by_workspace ON lab_tabs(workspace_id, ord ASC, updated ASC);

CREATE TABLE IF NOT EXISTS snapshots (
	id              TEXT PRIMARY KEY,
	workspace_id    TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
	lab_id          TEXT NOT NULL DEFAULT '',
	lab_title       TEXT NOT NULL DEFAULT '',
	values_json     TEXT NOT NULL DEFAULT '{}',
	summary         TEXT NOT NULL DEFAULT '',
	section_heading TEXT NOT NULL DEFAULT '',
	created         INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS snapshots_by_workspace ON snapshots(workspace_id, created DESC);

CREATE TRIGGER IF NOT EXISTS snapshots_immutable
BEFORE UPDATE ON snapshots
BEGIN
	SELECT RAISE(ABORT, 'readex: snapshot is immutable');
END;

CREATE TABLE IF NOT EXISTS follow_up_cards (
	id              TEXT PRIMARY KEY,
	workspace_id    TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
	session_id      TEXT NOT NULL DEFAULT '',
	title           TEXT NOT NULL,
	source_kind     TEXT NOT NULL CHECK(source_kind IN ('params','selection','formula','general')),
	quote_text      TEXT NOT NULL DEFAULT '',
	section_heading TEXT NOT NULL DEFAULT '',
	snapshot_id     TEXT NOT NULL DEFAULT '',
	state           TEXT NOT NULL CHECK(state IN ('open','collapsed','archived')),
	pinned          INTEGER NOT NULL DEFAULT 0,
	ord             INTEGER NOT NULL DEFAULT 0,
	placement       TEXT NOT NULL DEFAULT 'docked',
	anchor_y        REAL NOT NULL DEFAULT 0,
	float_x         REAL NOT NULL DEFAULT 0,
	float_y         REAL NOT NULL DEFAULT 0,
	float_w         REAL NOT NULL DEFAULT 0,
	float_h         REAL NOT NULL DEFAULT 0,
	written_in      INTEGER NOT NULL DEFAULT 0,
	created         INTEGER NOT NULL,
	updated         INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS cards_by_workspace ON follow_up_cards(workspace_id, state, pinned DESC, ord ASC);

CREATE TABLE IF NOT EXISTS workspace_revisions (
	id           TEXT PRIMARY KEY,
	workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
	version      INTEGER NOT NULL,
	title        TEXT NOT NULL,
	doc_title    TEXT NOT NULL DEFAULT '',
	doc_markdown TEXT NOT NULL DEFAULT '',
	labs_json    TEXT NOT NULL DEFAULT '[]',
	note         TEXT NOT NULL DEFAULT '',
	own_note     TEXT NOT NULL DEFAULT '',
	created      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS revisions_by_workspace ON workspace_revisions(workspace_id, version DESC);
`
