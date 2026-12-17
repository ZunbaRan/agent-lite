package appkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"agentlite/internal/pbhost"
)

// SanitizeNamespaceIdent converts an app ID or collection name (e.g. "invoice-pilot")
// into a valid pbhost SQLite identifier matching ^[a-z][a-z0-9_]+$.
func SanitizeNamespaceIdent(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "app"
	}
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= 'a' && ch <= 'z':
			sb.WriteByte(ch)
		case ch >= '0' && ch <= '9':
			if sb.Len() == 0 {
				sb.WriteString("a_")
			}
			sb.WriteByte(ch)
		default:
			if sb.Len() == 0 {
				sb.WriteByte('a')
			}
			sb.WriteByte('_')
		}
	}
	out := strings.Trim(sb.String(), "_")
	if out == "" {
		return "app"
	}
	if out[0] < 'a' || out[0] > 'z' {
		out = "a_" + out
	}
	return out
}

// NamespacedCollection returns the isolated pbhost collection name "<app_id>__<collection>"
// bounded cleanly within pbhost's 49-char identifier limit.
func NamespacedCollection(appID, collection string) string {
	col := strings.TrimSpace(collection)
	ns := SanitizeNamespaceIdent(appID)
	prefix := ns + "__"
	if strings.HasPrefix(col, prefix) {
		return clampIdent48(col)
	}
	return clampIdent48(prefix + SanitizeNamespaceIdent(col))
}

// NamespacedKVTable returns the built-in SQLite KV table name "<app_id>__kv".
func NamespacedKVTable(appID string) string {
	return SanitizeNamespaceIdent(appID) + "__kv"
}

func clampIdent48(ident string) string {
	if len(ident) <= 48 {
		return ident
	}
	sum := sha256.Sum256([]byte(ident))
	suffix := "_" + hex.EncodeToString(sum[:3])
	return ident[:48-len(suffix)] + suffix
}

// AppStorage provides an app-scoped facade over pbhost.Host with automatic
// "<app_id>__<collection>" table namespacing, a built-in "<app_id>__kv" SQLite
// KV table, atomic multi-operation transactions, and reactive change subscriptions.
type AppStorage struct {
	pb    *pbhost.Host
	appID string
	ns    string
	kvTbl string
}

// NewAppStorage creates an isolated AppStorage view over pb for appID.
func NewAppStorage(pb *pbhost.Host, appID string) *AppStorage {
	ns := SanitizeNamespaceIdent(appID)
	return &AppStorage{
		pb:    pb,
		appID: strings.TrimSpace(appID),
		ns:    ns,
		kvTbl: ns + "__kv",
	}
}

// Host returns the underlying *pbhost.Host.
func (s *AppStorage) Host() *pbhost.Host {
	if s == nil {
		return nil
	}
	return s.pb
}

// AppID returns the owning app's canonical ID.
func (s *AppStorage) AppID() string {
	if s == nil {
		return ""
	}
	return s.appID
}

// CollectionName maps a local collection name (e.g. "invoices") to "<app_id>__invoices".
func (s *AppStorage) CollectionName(col string) string {
	return NamespacedCollection(s.appID, col)
}

// KVTableName returns "<app_id>__kv".
func (s *AppStorage) KVTableName() string {
	if s == nil {
		return ""
	}
	return s.kvTbl
}

// EnsureCollections registers namespaced CollectionSpecs idempotently in pbhost.
func (s *AppStorage) EnsureCollections(ctx context.Context, cols []pbhost.CollectionSpec) error {
	if s == nil || s.pb == nil || len(cols) == 0 {
		return nil
	}
	nsCols := make([]pbhost.CollectionSpec, 0, len(cols))
	for _, c := range cols {
		cp := c
		cp.Name = s.CollectionName(c.Name)
		nsCols = append(nsCols, cp)
	}
	return s.pb.EnsureSchema(ctx, pbhost.Schema{Collections: nsCols})
}

func (s *AppStorage) requireHost() error {
	if s == nil || s.pb == nil {
		return errors.New("appkit: pbhost storage is not configured")
	}
	return nil
}

func (s *AppStorage) List(ctx context.Context, collection string) ([]pbhost.Record, error) {
	if err := s.requireHost(); err != nil {
		return nil, err
	}
	return s.pb.List(ctx, s.CollectionName(collection))
}

func (s *AppStorage) Get(ctx context.Context, collection, id string) (pbhost.Record, error) {
	if err := s.requireHost(); err != nil {
		return pbhost.Record{}, err
	}
	return s.pb.Get(ctx, s.CollectionName(collection), id)
}

func (s *AppStorage) Query(ctx context.Context, collection string, opts pbhost.QueryOpts) ([]pbhost.Record, error) {
	if err := s.requireHost(); err != nil {
		return nil, err
	}
	return s.pb.Query(ctx, s.CollectionName(collection), opts)
}

func (s *AppStorage) Count(ctx context.Context, collection string) (int, error) {
	if err := s.requireHost(); err != nil {
		return 0, err
	}
	return s.pb.Count(ctx, s.CollectionName(collection))
}

func (s *AppStorage) Create(ctx context.Context, collection string, data map[string]any) (pbhost.Record, error) {
	if err := s.requireHost(); err != nil {
		return pbhost.Record{}, err
	}
	return s.pb.Create(ctx, s.CollectionName(collection), data)
}

func (s *AppStorage) Update(ctx context.Context, collection, id string, patch map[string]any) (pbhost.Record, error) {
	if err := s.requireHost(); err != nil {
		return pbhost.Record{}, err
	}
	return s.pb.Update(ctx, s.CollectionName(collection), id, patch)
}

func (s *AppStorage) Delete(ctx context.Context, collection, id string) error {
	if err := s.requireHost(); err != nil {
		return err
	}
	return s.pb.Delete(ctx, s.CollectionName(collection), id)
}

// ---------- Built-in <app_id>__kv SQLite KV Operations ----------

func (s *AppStorage) KVGet(ctx context.Context, key string) (json.RawMessage, bool, error) {
	if err := s.requireHost(); err != nil {
		return nil, false, err
	}
	return s.pb.KVGet(ctx, s.kvTbl, key)
}

func (s *AppStorage) KVGetValue(ctx context.Context, key string, dst any) (bool, error) {
	raw, ok, err := s.KVGet(ctx, key)
	if err != nil || !ok {
		return false, err
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s *AppStorage) KVSet(ctx context.Context, key string, value json.RawMessage) error {
	if err := s.requireHost(); err != nil {
		return err
	}
	return s.pb.KVSet(ctx, s.kvTbl, key, value)
}

func (s *AppStorage) KVSetValue(ctx context.Context, key string, val any) error {
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	return s.KVSet(ctx, key, raw)
}

func (s *AppStorage) KVDelete(ctx context.Context, key string) error {
	if err := s.requireHost(); err != nil {
		return err
	}
	return s.pb.KVDelete(ctx, s.kvTbl, key)
}

func (s *AppStorage) KVList(ctx context.Context, prefix string) ([]string, error) {
	if err := s.requireHost(); err != nil {
		return nil, err
	}
	return s.pb.KVList(ctx, s.kvTbl, prefix)
}

// AppTx wraps pbhost.Tx with automatic "<app_id>__" collection & KV namespacing.
type AppTx struct {
	s  *AppStorage
	tx *pbhost.Tx
}

func (t *AppTx) Get(ctx context.Context, collection, id string) (pbhost.Record, error) {
	return t.tx.Get(ctx, t.s.CollectionName(collection), id)
}

func (t *AppTx) List(ctx context.Context, collection string) ([]pbhost.Record, error) {
	return t.tx.List(ctx, t.s.CollectionName(collection))
}

func (t *AppTx) Count(ctx context.Context, collection string) (int, error) {
	return t.tx.Count(ctx, t.s.CollectionName(collection))
}

func (t *AppTx) Create(ctx context.Context, collection string, data map[string]any) (pbhost.Record, error) {
	return t.tx.Create(ctx, t.s.CollectionName(collection), data)
}

func (t *AppTx) Update(ctx context.Context, collection, id string, patch map[string]any) (pbhost.Record, error) {
	return t.tx.Update(ctx, t.s.CollectionName(collection), id, patch)
}

func (t *AppTx) Delete(ctx context.Context, collection, id string) error {
	return t.tx.Delete(ctx, t.s.CollectionName(collection), id)
}

func (t *AppTx) KVGet(ctx context.Context, key string) (json.RawMessage, bool, error) {
	return t.tx.KVGet(ctx, t.s.kvTbl, key)
}

func (t *AppTx) KVSet(ctx context.Context, key string, value json.RawMessage) error {
	return t.tx.KVSet(ctx, t.s.kvTbl, key, value)
}

func (t *AppTx) KVSetValue(ctx context.Context, key string, val any) error {
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	return t.tx.KVSet(ctx, t.s.kvTbl, key, raw)
}

func (t *AppTx) KVDelete(ctx context.Context, key string) error {
	return t.tx.KVDelete(ctx, t.s.kvTbl, key)
}

// WithTx executes fn atomically across this app's namespaced collections and KV table.
func (s *AppStorage) WithTx(ctx context.Context, fn func(tx *AppTx) error) error {
	if err := s.requireHost(); err != nil {
		return err
	}
	return s.pb.WithTx(ctx, func(tx *pbhost.Tx) error {
		return fn(&AppTx{s: s, tx: tx})
	})
}

// OnStateChanged subscribes to committed mutations affecting this app's collections or KV table.
// The callback receives the local unprefixed collection name (or "kv" for "<app_id>__kv").
func (s *AppStorage) OnStateChanged(fn func(localTarget string)) func() {
	if s == nil || s.pb == nil || fn == nil {
		return func() {}
	}
	prefix := s.ns + "__"
	return s.pb.OnStateChanged(func(target string) {
		if target == s.kvTbl {
			fn("kv")
			return
		}
		if strings.HasPrefix(target, prefix) {
			fn(strings.TrimPrefix(target, prefix))
		}
	})
}

// EvalCountQuery evaluates a declarative count query like "invoices?approved=false"
// against this app's namespaced collection.
func (s *AppStorage) EvalCountQuery(ctx context.Context, expr string) (int, error) {
	if err := s.requireHost(); err != nil {
		return 0, err
	}
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return 0, nil
	}
	col, rawQuery, hasQuery := strings.Cut(expr, "?")
	col = strings.TrimSpace(col)
	if col == "" {
		return 0, fmt.Errorf("empty collection in count query %q", expr)
	}
	if !hasQuery || strings.TrimSpace(rawQuery) == "" {
		return s.Count(ctx, col)
	}
	vals, err := url.ParseQuery(rawQuery)
	if err != nil {
		return 0, err
	}
	filter := make(map[string]any, len(vals))
	for k, list := range vals {
		if len(list) == 0 {
			continue
		}
		v := list[0]
		switch {
		case strings.EqualFold(v, "true"):
			filter[k] = true
		case strings.EqualFold(v, "false"):
			filter[k] = false
		default:
			if n, nerr := strconv.ParseInt(v, 10, 64); nerr == nil {
				filter[k] = n
			} else if f, ferr := strconv.ParseFloat(v, 64); ferr == nil {
				filter[k] = f
			} else {
				filter[k] = v
			}
		}
	}
	recs, err := s.Query(ctx, col, pbhost.QueryOpts{Filter: filter})
	if err != nil {
		return 0, err
	}
	return len(recs), nil
}

// MigrateLegacyKVFile performs an idempotent 1-time import from a legacy
// modules_data/<id>/kv.json file into "<app_id>__kv" inside pbhost SQLite.
func (s *AppStorage) MigrateLegacyKVFile(ctx context.Context, kvJSONPath string) (int, error) {
	if err := s.requireHost(); err != nil || strings.TrimSpace(kvJSONPath) == "" {
		return 0, err
	}
	const markerKey = "_migrated_legacy_kv_json"
	if _, done, err := s.KVGet(ctx, markerKey); err == nil && done {
		return 0, nil
	}
	raw, err := os.ReadFile(kvJSONPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return 0, err
	}
	migrated := 0
	err = s.WithTx(ctx, func(tx *AppTx) error {
		for k, v := range legacy {
			if _, exists, gerr := tx.KVGet(ctx, k); gerr == nil && exists {
				continue
			}
			if serr := tx.KVSet(ctx, k, v); serr != nil {
				return serr
			}
			migrated++
		}
		return tx.KVSetValue(ctx, markerKey, true)
	})
	return migrated, err
}
