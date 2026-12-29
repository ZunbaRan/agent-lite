// Package serve is Agent Lite's multi-user team server: the engine behind
// `agent-lite serve` and behind the server the desktop app can host for a
// team on its own machine.
//
// A Server is a self-contained value. New opens its data directory, Start
// binds the listener, Stop shuts everything down. It keeps no package-level
// state and never exits the process, so several can live in one process (the
// tests do that) and a GUI can start and stop one at will.
//
// One listener serves three things:
//   - /v2/*  the multi-user routes: invites, tokens, users, devices
//   - /v1/*  the existing control contract, answered by the caller's Tenant
//   - /      a small embedded web console
package serve

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/store"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

// SchemaVersion is the version of server.db written to server.json.
const SchemaVersion = 1

// Meta is the content of <data>/server.json.
type Meta struct {
	ServerID      string    `json:"server_id"`
	Name          string    `json:"name"`
	CreatedAt     time.Time `json:"created_at"`
	SchemaVersion int       `json:"schema_version"`
}

// loadOrCreateMeta reads server.json, creating it on first start. A name
// given on a later start renames the server.
func loadOrCreateMeta(dataDir, name string, now time.Time) (Meta, error) {
	path := filepath.Join(dataDir, "server.json")
	name = strings.TrimSpace(name)
	var meta Meta
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		if jerr := json.Unmarshal(b, &meta); jerr != nil {
			return Meta{}, fmt.Errorf("read %s: %w", path, jerr)
		}
		if meta.SchemaVersion > SchemaVersion {
			return Meta{}, fmt.Errorf("%s was written by a newer agent-lite (schema %d, this build knows %d)", path, meta.SchemaVersion, SchemaVersion)
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return Meta{}, err
	}
	changed := false
	if meta.ServerID == "" {
		meta.ServerID = control.NewULID(now)
		meta.CreatedAt = now.UTC()
		changed = true
	}
	if name != "" && name != meta.Name {
		meta.Name = name
		changed = true
	}
	if meta.Name == "" {
		meta.Name = control.DefaultServerName
		changed = true
	}
	if meta.SchemaVersion != SchemaVersion {
		meta.SchemaVersion = SchemaVersion
		changed = true
	}
	if changed {
		out, merr := json.MarshalIndent(meta, "", "  ")
		if merr != nil {
			return Meta{}, merr
		}
		if werr := store.WriteAtomic(path, append(out, '\n')); werr != nil {
			return Meta{}, werr
		}
	}
	return meta, nil
}

// openDB opens (creating if needed) server.db with WAL and foreign keys on,
// and applies the schema. The pool holds one connection: every statement is
// serialized, and code in this package never runs a query while another
// result set is open.
func openDB(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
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
	if _, err := db.Exec("PRAGMA journal_mode = WAL"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("enable WAL on %s: %w", path, err)
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply schema to %s: %w", path, err)
	}
	// Columns that older files lack, then the indexes on them: schema.sql
	// runs before the columns exist in such a file, so it cannot hold them.
	for _, m := range []struct{ table, column, decl string }{
		{"users", "password_hash", "TEXT NOT NULL DEFAULT ''"},
		{"users", "person_id", "TEXT NOT NULL DEFAULT ''"},
		{"devices", "pubkey", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := addColumn(db, m.table, m.column, m.decl); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("migrate %s: %w", path, err)
		}
	}
	for _, stmt := range []string{
		// One account per person. SQLite cannot add a UNIQUE column, and
		// most rows hold '', so this is a partial index.
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_users_person ON users(person_id) WHERE person_id <> ''`,
		`CREATE INDEX IF NOT EXISTS idx_devices_uid ON devices(uid)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("migrate %s: %w", path, err)
		}
	}
	return db, nil
}

// addColumn adds a column to a table that an older version created without
// it. The names are constants of this package, never input.
func addColumn(db *sql.DB, table, column, decl string) error {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('`+table+`') WHERE name = ?`, column).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + decl)
	return err
}

// inTx runs fn in one transaction and commits when it returns nil.
func (s *Server) inTx(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// auditTx appends one audit row inside tx.
func auditTx(tx *sql.Tx, at time.Time, uid, action, target, detail string) error {
	_, err := tx.Exec(`INSERT INTO audit (at, uid, action, target, detail) VALUES (?, ?, ?, ?, ?)`,
		at.Unix(), uid, action, target, detail)
	return err
}

func unixTime(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}
