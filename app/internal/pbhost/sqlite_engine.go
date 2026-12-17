package pbhost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	_ "modernc.org/sqlite"
)

const sqliteDBFilename = "l2_collections.db"

// QueryOpts configures indexed SQLite JSON and FTS5 queries against a collection.
type QueryOpts struct {
	// Search runs a full-text FTS5 query across all record fields (supports
	// English tokens and CJK bigrams).
	Search string
	// Filter applies exact field equality predicates via SQLite json_extract.
	// Keys must be valid field identifiers matching ^[a-z][a-z0-9_]{1,48}$.
	Filter map[string]any
	// Limit bounds the number of returned records (0 means no limit).
	Limit int
	// Offset skips the first Offset records (requires Limit > 0 or uses LIMIT -1).
	Offset int
}

type sqliteEngine struct {
	path string
	db   *sql.DB
}

func openSQLiteEngine(dbPath string) (*sqliteEngine, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, err
	}
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	// Serializing connections avoids SQLITE_BUSY under concurrent goroutines
	// while keeping WAL mode active for crash safety and fast durability.
	db.SetMaxOpenConns(1)

	eng := &sqliteEngine{path: dbPath, db: db}
	if err := eng.initSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return eng, nil
}

func (e *sqliteEngine) initSchema() error {
	const ddl = `
PRAGMA journal_mode = WAL;
PRAGMA synchronous = NORMAL;

CREATE TABLE IF NOT EXISTS pbhost_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS collections (
	name TEXT PRIMARY KEY,
	schema_json TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS records (
	collection TEXT NOT NULL,
	id TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	data_json TEXT NOT NULL,
	PRIMARY KEY (collection, id)
);

CREATE INDEX IF NOT EXISTS idx_records_col_created ON records(collection, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_records_col_updated ON records(collection, updated_at DESC);

CREATE VIRTUAL TABLE IF NOT EXISTS records_fts USING fts5(
	collection UNINDEXED,
	record_id UNINDEXED,
	search_text,
	tokenize='unicode61'
);

CREATE TABLE IF NOT EXISTS kv_store (
	table_name TEXT NOT NULL,
	key TEXT NOT NULL,
	value_json TEXT NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (table_name, key)
);
`
	_, err := e.db.Exec(ddl)
	if err != nil {
		return fmt.Errorf("init pbhost sqlite schema: %w", err)
	}
	return nil
}

func (e *sqliteEngine) close() error {
	if e == nil || e.db == nil {
		return nil
	}
	return e.db.Close()
}

func (e *sqliteEngine) journalMode(ctx context.Context) (string, error) {
	var mode string
	if err := e.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(mode)), nil
}

// migrateLegacyJSON performs an automatic, idempotent, 1-time import of any
// legacy flat-JSON files under <dataDir>/collections/*.json into SQLite so zero
// existing L2 app data is lost on upgrade.
func (e *sqliteEngine) migrateLegacyJSON(ctx context.Context, legacyDir string) (migratedCols int, migratedRecs int, err error) {
	var doneVal string
	err = e.db.QueryRowContext(ctx, `SELECT value FROM pbhost_meta WHERE key = 'legacy_json_migrated'`).Scan(&doneVal)
	if err == nil {
		return 0, 0, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, err
	}

	entries, rerr := os.ReadDir(legacyDir)
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return 0, 0, rerr
	}

	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	nowNano := time.Now().UTC().UnixNano()
	seenCols := map[string]bool{}

	for _, de := range entries {
		if de.IsDir() || strings.HasPrefix(de.Name(), ".") || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		fullPath := filepath.Join(legacyDir, de.Name())
		raw, readErr := os.ReadFile(fullPath)
		if readErr != nil || len(raw) == 0 {
			continue
		}

		// Legacy schema file: <collection>.schema.json
		if strings.HasSuffix(de.Name(), ".schema.json") {
			var col CollectionSpec
			if json.Unmarshal(raw, &col) != nil || col.Name == "" {
				continue
			}
			sb, merr := json.Marshal(col)
			if merr != nil {
				continue
			}
			if _, execErr := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO collections (name, schema_json, updated_at) VALUES (?, ?, ?)`,
				col.Name, string(sb), nowNano,
			); execErr != nil {
				err = execErr
				return 0, 0, err
			}
			continue
		}

		// Legacy records file: <collection>.json
		colName := strings.TrimSuffix(de.Name(), ".json")
		if colName == "" {
			continue
		}
		var recs []Record
		if json.Unmarshal(raw, &recs) != nil {
			continue
		}
		for _, rec := range recs {
			if rec.ID == "" {
				rec.ID = newRecID()
			}
			if rec.Created.IsZero() {
				rec.Created = time.Now().UTC()
			}
			if rec.Updated.IsZero() {
				rec.Updated = rec.Created
			}
			if rec.Data == nil {
				rec.Data = map[string]any{}
			}
			dataJSON, merr := json.Marshal(rec.Data)
			if merr != nil {
				err = merr
				return 0, 0, err
			}
			res, execErr := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO records (collection, id, created_at, updated_at, data_json) VALUES (?, ?, ?, ?, ?)`,
				colName, rec.ID, rec.Created.UTC().UnixNano(), rec.Updated.UTC().UnixNano(), string(dataJSON),
			)
			if execErr != nil {
				err = execErr
				return 0, 0, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				searchText := buildRecordSearchText(rec.Data)
				if _, ftsErr := tx.ExecContext(ctx,
					`INSERT INTO records_fts (collection, record_id, search_text) VALUES (?, ?, ?)`,
					colName, rec.ID, searchText,
				); ftsErr != nil {
					err = ftsErr
					return 0, 0, err
				}
				migratedRecs++
				if !seenCols[colName] {
					seenCols[colName] = true
					migratedCols++
				}
			}
		}
	}

	if _, err = tx.ExecContext(ctx,
		`INSERT OR REPLACE INTO pbhost_meta (key, value) VALUES ('legacy_json_migrated', ?)`,
		time.Now().UTC().Format(time.RFC3339Nano),
	); err != nil {
		return 0, 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, 0, err
	}
	return migratedCols, migratedRecs, nil
}

func (e *sqliteEngine) loadSchemas(ctx context.Context) (map[string]CollectionSpec, error) {
	rows, err := e.db.QueryContext(ctx, `SELECT name, schema_json FROM collections`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]CollectionSpec{}
	for rows.Next() {
		var name, raw string
		if err := rows.Scan(&name, &raw); err != nil {
			return nil, err
		}
		var col CollectionSpec
		if err := json.Unmarshal([]byte(raw), &col); err == nil {
			if col.Name == "" {
				col.Name = name
			}
			out[col.Name] = col
		}
	}
	return out, rows.Err()
}

func (e *sqliteEngine) upsertSchema(ctx context.Context, col CollectionSpec) error {
	b, err := json.Marshal(col)
	if err != nil {
		return err
	}
	_, err = e.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO collections (name, schema_json, updated_at) VALUES (?, ?, ?)`,
		col.Name, string(b), time.Now().UTC().UnixNano(),
	)
	return err
}

func (e *sqliteEngine) list(ctx context.Context, collection string) ([]Record, error) {
	rows, err := e.db.QueryContext(ctx,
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

func (e *sqliteEngine) get(ctx context.Context, collection, id string) (Record, error) {
	var createdNs, updatedNs int64
	var dataJSON string
	err := e.db.QueryRowContext(ctx,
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

func (e *sqliteEngine) count(ctx context.Context, collection string) (int, error) {
	var n int
	err := e.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM records WHERE collection = ?`, collection).Scan(&n)
	return n, err
}

func (e *sqliteEngine) insert(ctx context.Context, collection string, rec Record) error {
	dataJSON, err := json.Marshal(rec.Data)
	if err != nil {
		return err
	}
	searchText := buildRecordSearchText(rec.Data)

	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if _, err = tx.ExecContext(ctx,
		`INSERT INTO records (collection, id, created_at, updated_at, data_json) VALUES (?, ?, ?, ?, ?)`,
		collection, rec.ID, rec.Created.UTC().UnixNano(), rec.Updated.UTC().UnixNano(), string(dataJSON),
	); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO records_fts (collection, record_id, search_text) VALUES (?, ?, ?)`,
		collection, rec.ID, searchText,
	); err != nil {
		return err
	}
	err = tx.Commit()
	return err
}

func (e *sqliteEngine) update(ctx context.Context, collection string, rec Record) error {
	dataJSON, err := json.Marshal(rec.Data)
	if err != nil {
		return err
	}
	searchText := buildRecordSearchText(rec.Data)

	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	res, err := tx.ExecContext(ctx,
		`UPDATE records SET updated_at = ?, data_json = ? WHERE collection = ? AND id = ?`,
		rec.Updated.UTC().UnixNano(), string(dataJSON), collection, rec.ID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		err = fmt.Errorf("record %q not found in %q", rec.ID, collection)
		return err
	}
	if _, err = tx.ExecContext(ctx,
		`DELETE FROM records_fts WHERE collection = ? AND record_id = ?`,
		collection, rec.ID,
	); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO records_fts (collection, record_id, search_text) VALUES (?, ?, ?)`,
		collection, rec.ID, searchText,
	); err != nil {
		return err
	}
	err = tx.Commit()
	return err
}

func (e *sqliteEngine) delete(ctx context.Context, collection, id string) error {
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	res, err := tx.ExecContext(ctx, `DELETE FROM records WHERE collection = ? AND id = ?`, collection, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		err = fmt.Errorf("record %q not found in %q", id, collection)
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM records_fts WHERE collection = ? AND record_id = ?`, collection, id); err != nil {
		return err
	}
	err = tx.Commit()
	return err
}

func (e *sqliteEngine) deleteCollection(ctx context.Context, collection string) error {
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if _, err = tx.ExecContext(ctx, `DELETE FROM records WHERE collection = ?`, collection); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM records_fts WHERE collection = ?`, collection); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM collections WHERE name = ?`, collection); err != nil {
		return err
	}
	err = tx.Commit()
	return err
}

func (e *sqliteEngine) query(ctx context.Context, collection string, opts QueryOpts) ([]Record, error) {
	// Validate filter field names upfront to guarantee safe json_extract paths.
	filterKeys := make([]string, 0, len(opts.Filter))
	for k := range opts.Filter {
		if !identRe.MatchString(k) {
			return nil, fmt.Errorf("invalid filter field name %q", k)
		}
		filterKeys = append(filterKeys, k)
	}
	sort.Strings(filterKeys)

	search := strings.TrimSpace(opts.Search)
	if search != "" {
		ftsQuery := buildRecordFTSQuery(search, false)
		if ftsQuery == "" {
			return []Record{}, nil
		}
		recs, err := e.runQuery(ctx, collection, ftsQuery, filterKeys, opts)
		if err != nil {
			return nil, err
		}
		if len(recs) == 0 {
			if orQuery := buildRecordFTSQuery(search, true); orQuery != "" && orQuery != ftsQuery {
				return e.runQuery(ctx, collection, orQuery, filterKeys, opts)
			}
		}
		return recs, nil
	}
	return e.runQuery(ctx, collection, "", filterKeys, opts)
}

func (e *sqliteEngine) runQuery(ctx context.Context, collection, ftsQuery string, filterKeys []string, opts QueryOpts) ([]Record, error) {
	var sb strings.Builder
	var args []any

	if ftsQuery != "" {
		sb.WriteString(`SELECT r.id, r.created_at, r.updated_at, r.data_json
			FROM records r
			JOIN records_fts f ON f.collection = r.collection AND f.record_id = r.id
			WHERE r.collection = ? AND f.search_text MATCH ?`)
		args = append(args, collection, ftsQuery)
	} else {
		sb.WriteString(`SELECT r.id, r.created_at, r.updated_at, r.data_json
			FROM records r
			WHERE r.collection = ?`)
		args = append(args, collection)
	}

	for _, k := range filterKeys {
		v := opts.Filter[k]
		jsonPath := "$." + k
		if v == nil {
			fmt.Fprintf(&sb, " AND json_extract(r.data_json, '%s') IS NULL", jsonPath)
			continue
		}
		fmt.Fprintf(&sb, " AND json_extract(r.data_json, '%s') = ?", jsonPath)
		switch tv := v.(type) {
		case bool:
			if tv {
				args = append(args, 1)
			} else {
				args = append(args, 0)
			}
		default:
			args = append(args, tv)
		}
	}

	sb.WriteString(" ORDER BY r.created_at DESC, r.id DESC")
	if opts.Limit > 0 {
		sb.WriteString(" LIMIT ?")
		args = append(args, opts.Limit)
		if opts.Offset > 0 {
			sb.WriteString(" OFFSET ?")
			args = append(args, opts.Offset)
		}
	} else if opts.Offset > 0 {
		sb.WriteString(" LIMIT -1 OFFSET ?")
		args = append(args, opts.Offset)
	}

	rows, err := e.db.QueryContext(ctx, sb.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRecordRows(rows)
}

func scanRecordRows(rows *sql.Rows) ([]Record, error) {
	out := []Record{}
	for rows.Next() {
		var id string
		var createdNs, updatedNs int64
		var dataJSON string
		if err := rows.Scan(&id, &createdNs, &updatedNs, &dataJSON); err != nil {
			return nil, err
		}
		rec, err := decodeRecord(id, createdNs, updatedNs, dataJSON)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func decodeRecord(id string, createdNs, updatedNs int64, dataJSON string) (Record, error) {
	data := map[string]any{}
	if strings.TrimSpace(dataJSON) != "" {
		if err := json.Unmarshal([]byte(dataJSON), &data); err != nil {
			return Record{}, fmt.Errorf("decode record %q data: %w", id, err)
		}
	}
	return Record{
		ID:      id,
		Created: time.Unix(0, createdNs).UTC(),
		Updated: time.Unix(0, updatedNs).UTC(),
		Data:    data,
	}, nil
}

func buildRecordSearchText(data map[string]any) string {
	var parts []string
	collectSearchValues(data, &parts)
	raw := strings.Join(parts, " ")
	return buildFTSSearchTokens(raw)
}

func collectSearchValues(v any, out *[]string) {
	switch tv := v.(type) {
	case nil:
		return
	case string:
		if s := strings.TrimSpace(tv); s != "" {
			*out = append(*out, s)
		}
	case bool:
		if tv {
			*out = append(*out, "true")
		} else {
			*out = append(*out, "false")
		}
	case int:
		*out = append(*out, strconv.Itoa(tv))
	case int64:
		*out = append(*out, strconv.FormatInt(tv, 10))
	case float64:
		*out = append(*out, strconv.FormatFloat(tv, 'f', -1, 64))
	case map[string]any:
		keys := make([]string, 0, len(tv))
		for k := range tv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			collectSearchValues(tv[k], out)
		}
	case []any:
		for _, elem := range tv {
			collectSearchValues(elem, out)
		}
	default:
		if s := strings.TrimSpace(fmt.Sprint(tv)); s != "" {
			*out = append(*out, s)
		}
	}
}

// buildFTSSearchTokens normalizes text for SQLite FTS5 unicode61 tokenization,
// splitting CJK runs into overlapping bigrams so Chinese substring queries work.
func buildFTSSearchTokens(s string) string {
	var out strings.Builder
	var word []rune
	var cjk []rune

	emit := func(tok string) {
		if tok == "" {
			return
		}
		if out.Len() > 0 {
			out.WriteByte(' ')
		}
		out.WriteString(tok)
	}
	flushWord := func() {
		if len(word) > 0 {
			emit(strings.ToLower(string(word)))
			word = word[:0]
		}
	}
	flushCJK := func() {
		if len(cjk) == 1 {
			emit(string(cjk))
		} else if len(cjk) >= 2 {
			for i := 0; i < len(cjk)-1; i++ {
				emit(string(cjk[i : i+2]))
			}
		}
		cjk = cjk[:0]
	}

	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushCJK()
			word = append(word, r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return out.String()
}

func buildRecordFTSQuery(raw string, useOR bool) string {
	toks := strings.Fields(buildFTSSearchTokens(raw))
	if len(toks) == 0 {
		return ""
	}
	seen := map[string]bool{}
	quoted := make([]string, 0, len(toks))
	for _, t := range toks {
		if seen[t] {
			continue
		}
		seen[t] = true
		quoted = append(quoted, `"`+strings.ReplaceAll(t, `"`, `""`)+`"`)
		if len(quoted) >= 12 {
			break
		}
	}
	if useOR {
		return strings.Join(quoted, " OR ")
	}
	return strings.Join(quoted, " ")
}
