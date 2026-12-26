package pbhost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	kvTableRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,80}$`)
	kvKeyRe   = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.:/-]{0,255}$`)
)

const MaxKVValueBytes = 256 << 10

func validateKVTableAndKey(tableName, key string) error {
	if !kvTableRe.MatchString(tableName) {
		return fmt.Errorf("invalid kv table name %q", tableName)
	}
	if key != "" && (!kvKeyRe.MatchString(key) || strings.Contains(key, "..")) {
		return fmt.Errorf("invalid kv key %q", key)
	}
	return nil
}

// OnStateChanged subscribes fn to committed mutations on any collection or KV table.
// Callbacks are always invoked outside Host's mutex so subscribers may safely query Host.
func (h *Host) OnStateChanged(fn func(target string)) func() {
	if h == nil || fn == nil {
		return func() {}
	}
	h.subsMu.Lock()
	if h.subs == nil {
		h.subs = map[uint64]func(target string){}
	}
	h.nextSubID++
	id := h.nextSubID
	h.subs[id] = fn
	h.subsMu.Unlock()
	return func() {
		h.subsMu.Lock()
		delete(h.subs, id)
		h.subsMu.Unlock()
	}
}

func (h *Host) notifyStateChanged(targets ...string) {
	if h == nil || len(targets) == 0 {
		return
	}
	h.subsMu.RLock()
	if len(h.subs) == 0 {
		h.subsMu.RUnlock()
		return
	}
	fns := make([]func(string), 0, len(h.subs))
	for _, fn := range h.subs {
		fns = append(fns, fn)
	}
	h.subsMu.RUnlock()

	seen := map[string]bool{}
	for _, t := range targets {
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		for _, fn := range fns {
			fn(t)
		}
	}
}

// KVGet reads a JSON value by key from a standard SQLite KV table (e.g. "<app_id>__kv").
func (h *Host) KVGet(ctx context.Context, tableName, key string) (json.RawMessage, bool, error) {
	if err := validateKVTableAndKey(tableName, key); err != nil || key == "" {
		if err == nil {
			err = errors.New("kv key is required")
		}
		return nil, false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		return nil, false, err
	}
	return kvGetQ(ctx, h.sql.db, tableName, key)
}

// KVSet writes a JSON value by key into a standard SQLite KV table (e.g. "<app_id>__kv").
func (h *Host) KVSet(ctx context.Context, tableName, key string, value json.RawMessage) error {
	if err := validateKVTableAndKey(tableName, key); err != nil || key == "" {
		if err == nil {
			err = errors.New("kv key is required")
		}
		return err
	}
	if len(value) == 0 || len(value) > MaxKVValueBytes || !json.Valid(value) {
		return fmt.Errorf("kv value must be valid JSON up to %d bytes", MaxKVValueBytes)
	}
	h.mu.Lock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		h.mu.Unlock()
		return err
	}
	err := kvSetQ(ctx, h.sql.db, tableName, key, value)
	h.mu.Unlock()
	if err != nil {
		return err
	}
	h.notifyStateChanged(tableName)
	return nil
}

// KVDelete deletes a key from a standard SQLite KV table.
func (h *Host) KVDelete(ctx context.Context, tableName, key string) error {
	if err := validateKVTableAndKey(tableName, key); err != nil || key == "" {
		if err == nil {
			err = errors.New("kv key is required")
		}
		return err
	}
	h.mu.Lock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		h.mu.Unlock()
		return err
	}
	changed, err := kvDeleteQ(ctx, h.sql.db, tableName, key)
	h.mu.Unlock()
	if err != nil {
		return err
	}
	if changed {
		h.notifyStateChanged(tableName)
	}
	return nil
}

// KVList lists keys matching prefix in a standard SQLite KV table, sorted lexicographically.
func (h *Host) KVList(ctx context.Context, tableName, prefix string) ([]string, error) {
	if !kvTableRe.MatchString(tableName) {
		return nil, fmt.Errorf("invalid kv table name %q", tableName)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		return nil, err
	}
	return kvListQ(ctx, h.sql.db, tableName, prefix)
}

// DeleteKVTable purges all entries in tableName.
func (h *Host) DeleteKVTable(ctx context.Context, tableName string) error {
	if !kvTableRe.MatchString(tableName) {
		return fmt.Errorf("invalid kv table name %q", tableName)
	}
	h.mu.Lock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		h.mu.Unlock()
		return err
	}
	res, err := h.sql.db.ExecContext(ctx, `DELETE FROM kv_store WHERE table_name = ?`, tableName)
	h.mu.Unlock()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		h.notifyStateChanged(tableName)
	}
	return nil
}

// KVTableBytes returns the approximate stored UTF-8 byte footprint of all
// non-internal keys and JSON values in tableName, used for module storage quota enforcement.
func (h *Host) KVTableBytes(ctx context.Context, tableName string) (int64, error) {
	if !kvTableRe.MatchString(tableName) {
		return 0, fmt.Errorf("invalid kv table name %q", tableName)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		return 0, err
	}
	var total int64
	err := h.sql.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(LENGTH(key) + LENGTH(value_json) + 6), 0)
		 FROM kv_store
		 WHERE table_name = ? AND key != '_migrated_legacy_kv_json'`,
		tableName,
	).Scan(&total)
	return total, err
}

// PurgeNamespaceCollections deletes all collection records belonging to "<nsPrefix>__*".
func (h *Host) PurgeNamespaceCollections(ctx context.Context, nsPrefix string) error {
	ns := strings.TrimSuffix(strings.TrimSpace(nsPrefix), "__")
	if !kvTableRe.MatchString(ns) {
		return fmt.Errorf("invalid namespace prefix %q", nsPrefix)
	}
	h.mu.Lock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		h.mu.Unlock()
		return err
	}
	likePat := ns + "\\_\\_%"
	_, err := h.sql.db.ExecContext(ctx, `DELETE FROM records WHERE collection LIKE ? ESCAPE '\'`, likePat)
	_, _ = h.sql.db.ExecContext(ctx, `DELETE FROM records_fts WHERE collection LIKE ? ESCAPE '\'`, likePat)
	h.mu.Unlock()
	return err
}

// Tx provides atomic multi-collection and KV reads/writes inside a single SQLite transaction.
type Tx struct {
	host    *Host
	sqlTx   *sql.Tx
	touched []string
}

// WithTx executes fn inside an atomic SQLite transaction. If fn returns an error,
// all record and KV writes roll back and no OnStateChanged subscribers fire.
func (h *Host) WithTx(ctx context.Context, fn func(tx *Tx) error) error {
	if fn == nil {
		return nil
	}
	h.mu.Lock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		h.mu.Unlock()
		return err
	}
	sqlTx, err := h.sql.db.BeginTx(ctx, nil)
	if err != nil {
		h.mu.Unlock()
		return err
	}
	t := &Tx{host: h, sqlTx: sqlTx}
	runErr := fn(t)
	if runErr != nil {
		_ = sqlTx.Rollback()
		h.mu.Unlock()
		return runErr
	}
	if commitErr := sqlTx.Commit(); commitErr != nil {
		_ = sqlTx.Rollback()
		h.mu.Unlock()
		return commitErr
	}
	touched := append([]string(nil), t.touched...)
	h.mu.Unlock()
	h.notifyStateChanged(touched...)
	return nil
}

func (t *Tx) Get(ctx context.Context, collection, id string) (Record, error) {
	var createdNs, updatedNs int64
	var dataJSON string
	err := t.sqlTx.QueryRowContext(ctx,
		`SELECT created_at, updated_at, data_json FROM records WHERE collection = ? AND id = ?`,
		collection, id,
	).Scan(&createdNs, &updatedNs, &dataJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, fmt.Errorf("record %q not found in %q", id, collection)
	}
	if err != nil {
		return Record{}, err
	}
	return decodeRecord(id, createdNs, updatedNs, dataJSON)
}

func (t *Tx) List(ctx context.Context, collection string) ([]Record, error) {
	rows, err := t.sqlTx.QueryContext(ctx,
		`SELECT id, created_at, updated_at, data_json
		 FROM records
		 WHERE collection = ?
		 ORDER BY created_at DESC, id DESC`,
		collection,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRecordRows(rows)
}

func (t *Tx) Count(ctx context.Context, collection string) (int, error) {
	var n int
	err := t.sqlTx.QueryRowContext(ctx, `SELECT COUNT(*) FROM records WHERE collection = ?`, collection).Scan(&n)
	return n, err
}

func (t *Tx) Create(ctx context.Context, collection string, data map[string]any) (Record, error) {
	clean, err := t.host.validateDataLocked(collection, data, false)
	if err != nil {
		return Record{}, err
	}
	now := time.Now().UTC()
	rec := Record{
		ID:      newRecID(),
		Created: now,
		Updated: now,
		Data:    clean,
	}
	dataJSON, err := json.Marshal(rec.Data)
	if err != nil {
		return Record{}, err
	}
	searchText := buildRecordSearchText(rec.Data)
	if _, err := t.sqlTx.ExecContext(ctx,
		`INSERT INTO records (collection, id, created_at, updated_at, data_json) VALUES (?, ?, ?, ?, ?)`,
		collection, rec.ID, rec.Created.UTC().UnixNano(), rec.Updated.UTC().UnixNano(), string(dataJSON),
	); err != nil {
		return Record{}, err
	}
	if _, err := t.sqlTx.ExecContext(ctx,
		`INSERT INTO records_fts (collection, record_id, search_text) VALUES (?, ?, ?)`,
		collection, rec.ID, searchText,
	); err != nil {
		return Record{}, err
	}
	t.touched = append(t.touched, collection)
	return cloneRecord(rec), nil
}

// UpsertWithID inserts or replaces a record with an explicit caller-supplied ID inside the transaction.
func (t *Tx) UpsertWithID(ctx context.Context, collection, id string, data map[string]any) (Record, error) {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 || strings.ContainsAny(id, "/\\\x00") {
		return Record{}, fmt.Errorf("invalid record id %q", id)
	}
	clean, err := t.host.validateDataLocked(collection, data, false)
	if err != nil {
		return Record{}, err
	}
	now := time.Now().UTC()
	created := now
	if prev, gerr := t.Get(ctx, collection, id); gerr == nil {
		created = prev.Created
	}
	rec := Record{
		ID:      id,
		Created: created,
		Updated: now,
		Data:    clean,
	}
	dataJSON, err := json.Marshal(rec.Data)
	if err != nil {
		return Record{}, err
	}
	searchText := buildRecordSearchText(rec.Data)
	if _, err := t.sqlTx.ExecContext(ctx,
		`INSERT INTO records (collection, id, created_at, updated_at, data_json)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(collection, id) DO UPDATE SET updated_at = excluded.updated_at, data_json = excluded.data_json`,
		collection, rec.ID, rec.Created.UTC().UnixNano(), rec.Updated.UTC().UnixNano(), string(dataJSON),
	); err != nil {
		return Record{}, err
	}
	_, _ = t.sqlTx.ExecContext(ctx, `DELETE FROM records_fts WHERE collection = ? AND record_id = ?`, collection, rec.ID)
	if _, err := t.sqlTx.ExecContext(ctx,
		`INSERT INTO records_fts (collection, record_id, search_text) VALUES (?, ?, ?)`,
		collection, rec.ID, searchText,
	); err != nil {
		return Record{}, err
	}
	t.touched = append(t.touched, collection)
	return cloneRecord(rec), nil
}

func (t *Tx) Update(ctx context.Context, collection, id string, patch map[string]any) (Record, error) {
	cur, err := t.Get(ctx, collection, id)
	if err != nil {
		return Record{}, err
	}
	merged := cloneMap(cur.Data)
	for k, v := range patch {
		merged[k] = v
	}
	clean, err := t.host.validateDataLocked(collection, merged, true)
	if err != nil {
		return Record{}, err
	}
	cur.Data = clean
	cur.Updated = time.Now().UTC()
	dataJSON, err := json.Marshal(cur.Data)
	if err != nil {
		return Record{}, err
	}
	searchText := buildRecordSearchText(cur.Data)
	res, err := t.sqlTx.ExecContext(ctx,
		`UPDATE records SET updated_at = ?, data_json = ? WHERE collection = ? AND id = ?`,
		cur.Updated.UTC().UnixNano(), string(dataJSON), collection, cur.ID,
	)
	if err != nil {
		return Record{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Record{}, fmt.Errorf("record %q not found in %q", cur.ID, collection)
	}
	if _, err := t.sqlTx.ExecContext(ctx, `DELETE FROM records_fts WHERE collection = ? AND record_id = ?`, collection, cur.ID); err != nil {
		return Record{}, err
	}
	if _, err := t.sqlTx.ExecContext(ctx, `INSERT INTO records_fts (collection, record_id, search_text) VALUES (?, ?, ?)`, collection, cur.ID, searchText); err != nil {
		return Record{}, err
	}
	t.touched = append(t.touched, collection)
	return cloneRecord(cur), nil
}

func (t *Tx) Delete(ctx context.Context, collection, id string) error {
	res, err := t.sqlTx.ExecContext(ctx, `DELETE FROM records WHERE collection = ? AND id = ?`, collection, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("record %q not found in %q", id, collection)
	}
	if _, err := t.sqlTx.ExecContext(ctx, `DELETE FROM records_fts WHERE collection = ? AND record_id = ?`, collection, id); err != nil {
		return err
	}
	t.touched = append(t.touched, collection)
	return nil
}

func (t *Tx) KVGet(ctx context.Context, tableName, key string) (json.RawMessage, bool, error) {
	if err := validateKVTableAndKey(tableName, key); err != nil || key == "" {
		if err == nil {
			err = errors.New("kv key is required")
		}
		return nil, false, err
	}
	return kvGetQ(ctx, t.sqlTx, tableName, key)
}

func (t *Tx) KVSet(ctx context.Context, tableName, key string, value json.RawMessage) error {
	if err := validateKVTableAndKey(tableName, key); err != nil || key == "" {
		if err == nil {
			err = errors.New("kv key is required")
		}
		return err
	}
	if len(value) == 0 || len(value) > MaxKVValueBytes || !json.Valid(value) {
		return fmt.Errorf("kv value must be valid JSON up to %d bytes", MaxKVValueBytes)
	}
	if err := kvSetQ(ctx, t.sqlTx, tableName, key, value); err != nil {
		return err
	}
	t.touched = append(t.touched, tableName)
	return nil
}

func (t *Tx) KVDelete(ctx context.Context, tableName, key string) error {
	if err := validateKVTableAndKey(tableName, key); err != nil || key == "" {
		if err == nil {
			err = errors.New("kv key is required")
		}
		return err
	}
	changed, err := kvDeleteQ(ctx, t.sqlTx, tableName, key)
	if err != nil {
		return err
	}
	if changed {
		t.touched = append(t.touched, tableName)
	}
	return nil
}

func (t *Tx) KVList(ctx context.Context, tableName, prefix string) ([]string, error) {
	if !kvTableRe.MatchString(tableName) {
		return nil, fmt.Errorf("invalid kv table name %q", tableName)
	}
	return kvListQ(ctx, t.sqlTx, tableName, prefix)
}

type sqlQueryExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func kvGetQ(ctx context.Context, q sqlQueryExec, tableName, key string) (json.RawMessage, bool, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value_json FROM kv_store WHERE table_name = ? AND key = ?`, tableName, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return json.RawMessage(raw), true, nil
}

func kvSetQ(ctx context.Context, q sqlQueryExec, tableName, key string, value json.RawMessage) error {
	_, err := q.ExecContext(ctx,
		`INSERT OR REPLACE INTO kv_store (table_name, key, value_json, updated_at) VALUES (?, ?, ?, ?)`,
		tableName, key, string(value), time.Now().UTC().UnixNano(),
	)
	return err
}

func kvDeleteQ(ctx context.Context, q sqlQueryExec, tableName, key string) (bool, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM kv_store WHERE table_name = ? AND key = ?`, tableName, key)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func kvListQ(ctx context.Context, q sqlQueryExec, tableName, prefix string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT key FROM kv_store WHERE table_name = ? ORDER BY key ASC`, tableName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		if prefix == "" || strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, rows.Err()
}
