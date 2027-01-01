package artifact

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

type Store struct{ db *sql.DB }

// OpenStore opens a dedicated SQLite file. Pragmas must apply to replacement
// connections too. IMMEDIATE reserves a writer before reading a CAS head.
func OpenStore(path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return nil, err
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: "_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_txlock=immediate"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db}
	if _, err = db.Exec("PRAGMA journal_mode=WAL"); err == nil {
		err = s.write(func(tx *sql.Tx) error { _, e := tx.Exec(schema); return e })
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }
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
type scanner interface{ Scan(...any) error }

func found(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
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
CREATE TABLE IF NOT EXISTS artifacts(
 id TEXT PRIMARY KEY, kind TEXT NOT NULL, title TEXT NOT NULL, mime TEXT, language TEXT,
 session TEXT, project TEXT, entry TEXT, head TEXT NOT NULL, working_path TEXT,
 state TEXT NOT NULL CHECK(state IN ('working','settled')), created INTEGER, updated INTEGER,
 FOREIGN KEY(id,head) REFERENCES revisions(artifact,id) DEFERRABLE INITIALLY DEFERRED);
CREATE INDEX IF NOT EXISTS by_session ON artifacts(session,updated);
CREATE INDEX IF NOT EXISTS by_project ON artifacts(project,kind,updated);
CREATE TABLE IF NOT EXISTS revisions(
 id TEXT PRIMARY KEY, artifact TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
 parent TEXT, number INTEGER NOT NULL, hash TEXT NOT NULL, size INTEGER, author TEXT, note TEXT,
 state TEXT CHECK(state IN ('working','settled')), created INTEGER,
 UNIQUE(artifact,number), UNIQUE(artifact,id),
 FOREIGN KEY(artifact,parent) REFERENCES revisions(artifact,id));
CREATE TABLE IF NOT EXISTS writes(
 session TEXT NOT NULL, record BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS session_writes ON writes(session);
CREATE TABLE IF NOT EXISTS deliveries(
 id TEXT PRIMARY KEY, session TEXT NOT NULL, entry TEXT, hidden INTEGER NOT NULL, record BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS session_deliveries ON deliveries(session,hidden,entry);
CREATE TABLE IF NOT EXISTS threads(
 id TEXT PRIMARY KEY, artifact TEXT NOT NULL, revision TEXT NOT NULL, body BLOB NOT NULL,
 FOREIGN KEY(artifact,revision) REFERENCES revisions(artifact,id) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS threads_by_version ON threads(artifact,revision);
CREATE TABLE IF NOT EXISTS reviews(
 id TEXT PRIMARY KEY, session TEXT NOT NULL, artifact TEXT NOT NULL, revision TEXT NOT NULL,
 idem TEXT NOT NULL, body BLOB NOT NULL, UNIQUE(session,artifact,idem),
 FOREIGN KEY(artifact,revision) REFERENCES revisions(artifact,id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS comments(
 seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT UNIQUE NOT NULL,
 thread TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE, artifact TEXT NOT NULL,
 revision TEXT NOT NULL, review TEXT REFERENCES reviews(id), reply TEXT REFERENCES comments(id),
 body BLOB NOT NULL,
 FOREIGN KEY(artifact,revision) REFERENCES revisions(artifact,id) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS comments_by_artifact ON comments(artifact,seq);
CREATE INDEX IF NOT EXISTS comments_by_thread ON comments(thread,seq);
CREATE TABLE IF NOT EXISTS cursors(
 session TEXT, consumer TEXT, artifact TEXT REFERENCES artifacts(id) ON DELETE CASCADE,
 seq INTEGER NOT NULL, PRIMARY KEY(session,consumer,artifact));
CREATE TABLE IF NOT EXISTS annotations(
 artifact TEXT, revision TEXT, body BLOB NOT NULL, PRIMARY KEY(artifact,revision),
 FOREIGN KEY(artifact,revision) REFERENCES revisions(artifact,id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS candidates(
 revision TEXT PRIMARY KEY,
 artifact TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
 base TEXT NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('pending','promoted','rejected','stale')),
 created INTEGER NOT NULL,
 updated INTEGER NOT NULL,
 FOREIGN KEY(artifact,revision) REFERENCES revisions(artifact,id) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS candidates_by_artifact ON candidates(artifact,status);
CREATE TABLE IF NOT EXISTS widget_states(
 session TEXT NOT NULL,
 delivery TEXT NOT NULL,
 revision TEXT NOT NULL,
 version INTEGER NOT NULL DEFAULT 1,
 epoch INTEGER NOT NULL DEFAULT 0,
 seq INTEGER NOT NULL DEFAULT 0,
 model_json BLOB,
 priv_json BLOB,
 updated INTEGER NOT NULL,
 PRIMARY KEY(session,delivery,revision));
CREATE INDEX IF NOT EXISTS widget_states_by_session ON widget_states(session);
`
