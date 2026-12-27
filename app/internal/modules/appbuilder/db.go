package appbuilder

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentlite/internal/pbhost"
	"agentlite/pkg/appkit"
)

var ErrTxConflict = errors.New("appbuilder: transaction conflict (read-set changed)")

const internalRegistryKey = "_builder_collections_meta"

// WhereClause defines a structured query predicate over record fields.
type WhereClause struct {
	Field string `json:"field"`
	Op    string `json:"op"` // == | != | > | >= | < | <= | in | contains
	Value any    `json:"value"`
}

// QueryRequest defines a collection query from either JS SDK or MCP db_read.
type QueryRequest struct {
	Collection string        `json:"collection"`
	Where      []WhereClause `json:"where,omitempty"`
	Filter     map[string]any `json:"filter,omitempty"` // shorthand equality map
	OrderBy    string        `json:"orderBy,omitempty"`   // "field" or "-field" / "field desc"
	Direction  string        `json:"direction,omitempty"` // "asc" | "desc"
	Limit      int           `json:"limit,omitempty"`
	Offset     int           `json:"offset,omitempty"`
}

// WriteOp defines one atomic mutation in writeBatch or runTransaction.
type WriteOp struct {
	Op         string         `json:"op"` // create | set | update | delete | kv_set | kv_delete
	Collection string         `json:"collection,omitempty"`
	ID         string         `json:"id,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
	Key        string         `json:"key,omitempty"`
	Value      any            `json:"value,omitempty"`
}

// TxReadAssertion captures an optimistic concurrency check on a record or KV entry.
type TxReadAssertion struct {
	Kind       string `json:"kind"` // "record" | "kv"
	Collection string `json:"collection,omitempty"`
	ID         string `json:"id,omitempty"`
	Key        string `json:"key,omitempty"`
	ETag       string `json:"etag"`
}

// DBChangeEvent is broadcast over SSE onSnapshot whenever a DataSpace commits mutations.
type DBChangeEvent struct {
	Seq         uint64   `json:"seq"`
	DataSpaceID string   `json:"data_space_id"`
	Collections []string `json:"collections,omitempty"`
	KVChanged   bool     `json:"kv_changed,omitempty"`
	Timestamp   string   `json:"timestamp"`
}

// CollectionSummary is returned to the Graphical DB Browser tab in Viewer Shell.
type CollectionSummary struct {
	Name         string   `json:"name"`
	Count        int      `json:"count"`
	SampleFields []string `json:"sample_fields,omitempty"`
}

// RecordDTO flattens pbhost.Record metadata + user fields cleanly for React apps.
type RecordDTO struct {
	ID        string         `json:"id"`
	CreatedAt string         `json:"created_at"`
	UpdatedAt string         `json:"updated_at"`
	ETag      string         `json:"_etag"`
	Data      map[string]any `json:"data"`
}

// FlattenRecord merges `id`, `_createdAt`, `_updatedAt`, `_etag` alongside user fields
// so `row.id` and `row.amount` work naturally in React tables and Recharts charts.
func FlattenRecord(rec pbhost.Record) map[string]any {
	out := make(map[string]any, len(rec.Data)+4)
	for k, v := range rec.Data {
		out[k] = v
	}
	out["id"] = rec.ID
	out["_createdAt"] = rec.Created.UTC().Format(time.RFC3339Nano)
	out["_updatedAt"] = rec.Updated.UTC().Format(time.RFC3339Nano)
	out["_etag"] = recordETag(rec)
	return out
}

func recordETag(rec pbhost.Record) string {
	raw, _ := json.Marshal(rec.Data)
	sum := sha256.Sum256(append([]byte(fmt.Sprintf("%s:%d:", rec.ID, rec.Updated.UTC().UnixNano())), raw...))
	return hex.EncodeToString(sum[:8])
}

func kvETag(found bool, raw json.RawMessage) string {
	if !found {
		return "absent"
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// DataSpaceEngine provides isolated, reactive SQLite collections + KV + optimistic transactions
// for one DataSpaceID backed directly by Agent Lite's shared pbhost.Host.
type DataSpaceEngine struct {
	pb          *pbhost.Host
	dataSpaceID string
	nsAppID     string
	storage     *appkit.AppStorage

	mu                 sync.Mutex
	seq                uint64
	knownCollections   map[string]bool
	nsToLocal          map[string]string
	subs               map[uint64]func(DBChangeEvent)
	subSeq             uint64
	suppressInternalKV atomic.Int32
	unsubHost          func()
}

func compactDataSpaceAppID(ds string) string {
	clean := appkit.SanitizeNamespaceIdent(ds)
	// Keep nsAppID <= 24 chars so "<nsAppID>__<collection>" fits well inside pbhost's 48-char limit.
	if len(clean) <= 20 {
		return "b_" + clean
	}
	sum := sha256.Sum256([]byte(ds))
	return "b_" + clean[:13] + "_" + hex.EncodeToString(sum[:4])
}

func NewDataSpaceEngine(pb *pbhost.Host, dataSpaceID string) *DataSpaceEngine {
	ds := strings.TrimSpace(dataSpaceID)
	if ds == "" {
		ds = "ds_local_default"
	}
	nsAppID := compactDataSpaceAppID(ds)
	st := appkit.NewAppStorage(pb, nsAppID)
	eng := &DataSpaceEngine{
		pb:               pb,
		dataSpaceID:      ds,
		nsAppID:          nsAppID,
		storage:          st,
		knownCollections: map[string]bool{},
		nsToLocal:        map[string]string{},
		subs:             map[uint64]func(DBChangeEvent){},
	}
	eng.loadKnownCollections()

	if pb != nil {
		prefix := appkit.SanitizeNamespaceIdent(nsAppID) + "__"
		kvTbl := st.KVTableName()
		eng.unsubHost = pb.OnStateChanged(func(target string) {
			if target == kvTbl {
				if eng.suppressInternalKV.Load() > 0 {
					return
				}
				eng.broadcastChange(nil, true)
				return
			}
			if localCol, ok := eng.lookupLocalCollection(target, prefix); ok {
				eng.broadcastChange([]string{localCol}, false)
			}
		})
	}
	return eng
}

func (e *DataSpaceEngine) nsCollection(local string) string {
	cleanLocal := appkit.SanitizeNamespaceIdent(local)
	nsCol := e.storage.CollectionName(cleanLocal)
	e.mu.Lock()
	e.nsToLocal[nsCol] = cleanLocal
	e.mu.Unlock()
	return nsCol
}

func (e *DataSpaceEngine) lookupLocalCollection(target, prefix string) (string, bool) {
	e.mu.Lock()
	if local, ok := e.nsToLocal[target]; ok {
		e.mu.Unlock()
		return local, true
	}
	e.mu.Unlock()
	if strings.HasPrefix(target, prefix) {
		return strings.TrimPrefix(target, prefix), true
	}
	return "", false
}

func (e *DataSpaceEngine) Close() {
	if e.unsubHost != nil {
		e.unsubHost()
		e.unsubHost = nil
	}
}

func (e *DataSpaceEngine) DataSpaceID() string { return e.dataSpaceID }

func (e *DataSpaceEngine) Subscribe(fn func(DBChangeEvent)) func() {
	if fn == nil {
		return func() {}
	}
	e.mu.Lock()
	e.subSeq++
	id := e.subSeq
	e.subs[id] = fn
	e.mu.Unlock()
	return func() {
		e.mu.Lock()
		delete(e.subs, id)
		e.mu.Unlock()
	}
}

func (e *DataSpaceEngine) broadcastChange(cols []string, kvChanged bool) {
	e.mu.Lock()
	for _, c := range cols {
		if c != "" {
			e.knownCollections[c] = true
		}
	}
	e.seq++
	ev := DBChangeEvent{
		Seq:         e.seq,
		DataSpaceID: e.dataSpaceID,
		Collections: cols,
		KVChanged:   kvChanged,
		Timestamp:   time.Now().UTC().Format(time.RFC3339Nano),
	}
	cbs := make([]func(DBChangeEvent), 0, len(e.subs))
	for _, fn := range e.subs {
		cbs = append(cbs, fn)
	}
	e.mu.Unlock()

	for _, fn := range cbs {
		fn(ev)
	}
}

func (e *DataSpaceEngine) loadKnownCollections() {
	if e.storage == nil || e.pb == nil {
		return
	}
	var names []string
	if ok, err := e.storage.KVGetValue(context.Background(), internalRegistryKey, &names); err == nil && ok {
		e.mu.Lock()
		for _, n := range names {
			if n != "" {
				e.knownCollections[n] = true
				e.nsToLocal[e.storage.CollectionName(n)] = n
			}
		}
		e.mu.Unlock()
	}
}

func (e *DataSpaceEngine) noteCollections(ctx context.Context, cols ...string) {
	e.mu.Lock()
	added := false
	for _, c := range cols {
		c = appkit.SanitizeNamespaceIdent(c)
		if c != "" {
			e.nsToLocal[e.storage.CollectionName(c)] = c
			if !e.knownCollections[c] {
				e.knownCollections[c] = true
				added = true
			}
		}
	}
	var all []string
	if added {
		all = make([]string, 0, len(e.knownCollections))
		for k := range e.knownCollections {
			all = append(all, k)
		}
		sort.Strings(all)
	}
	e.mu.Unlock()
	if added && e.storage != nil && e.pb != nil {
		e.suppressInternalKV.Add(1)
		defer e.suppressInternalKV.Add(-1)
		_ = e.storage.KVSetValue(ctx, internalRegistryKey, all)
	}
}

func (e *DataSpaceEngine) EnsureCollections(ctx context.Context, specs []pbhost.CollectionSpec) error {
	if len(specs) == 0 || e.storage == nil {
		return nil
	}
	names := make([]string, 0, len(specs))
	for _, s := range specs {
		names = append(names, s.Name)
	}
	e.noteCollections(ctx, names...)
	return e.storage.EnsureCollections(ctx, specs)
}

// Get fetches one record by collection & ID along with its optimistic ETag.
func (e *DataSpaceEngine) Get(ctx context.Context, collection, id string) (map[string]any, string, bool, error) {
	col := appkit.SanitizeNamespaceIdent(collection)
	rec, err := e.storage.Get(ctx, col, id)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return nil, "absent", false, nil
		}
		return nil, "", false, err
	}
	return FlattenRecord(rec), recordETag(rec), true, nil
}

// Query executes structured filtering, sorting, and pagination over a collection.
func (e *DataSpaceEngine) Query(ctx context.Context, req QueryRequest) ([]map[string]any, error) {
	col := appkit.SanitizeNamespaceIdent(req.Collection)
	recs, err := e.storage.List(ctx, col)
	if err != nil {
		return nil, err
	}

	clauses := append([]WhereClause(nil), req.Where...)
	for k, v := range req.Filter {
		clauses = append(clauses, WhereClause{Field: k, Op: "==", Value: v})
	}

	rows := make([]map[string]any, 0, len(recs))
	for _, r := range recs {
		flat := FlattenRecord(r)
		if matchesAllWhere(flat, clauses) {
			rows = append(rows, flat)
		}
	}

	if orderBy := strings.TrimSpace(req.OrderBy); orderBy != "" {
		desc := strings.EqualFold(req.Direction, "desc")
		if strings.HasPrefix(orderBy, "-") {
			desc = true
			orderBy = strings.TrimPrefix(orderBy, "-")
		} else if parts := strings.Fields(orderBy); len(parts) == 2 {
			orderBy = parts[0]
			if strings.EqualFold(parts[1], "desc") {
				desc = true
			}
		}
		slices.SortStableFunc(rows, func(a, b map[string]any) int {
			c := compareDynamicValues(a[orderBy], b[orderBy])
			if desc {
				return -c
			}
			return c
		})
	}

	if req.Offset > 0 {
		if req.Offset >= len(rows) {
			return []map[string]any{}, nil
		}
		rows = rows[req.Offset:]
	}
	if req.Limit > 0 && req.Limit < len(rows) {
		rows = rows[:req.Limit]
	}
	return rows, nil
}

// ExecuteBatch runs a multi-operation writeBatch atomically inside a single SQLite transaction.
func (e *DataSpaceEngine) ExecuteBatch(ctx context.Context, ops []WriteOp) ([]map[string]any, error) {
	return e.ExecuteTransaction(ctx, nil, ops)
}

// ExecuteTransaction verifies every assertion in readSet and applies all ops atomically
// inside one short SQLite transaction, evaluating FieldValue operators ($op: increment, etc.).
func (e *DataSpaceEngine) ExecuteTransaction(ctx context.Context, readSet []TxReadAssertion, ops []WriteOp) ([]map[string]any, error) {
	if e.pb == nil {
		return nil, errors.New("appbuilder: pbhost database is not configured")
	}
	results := make([]map[string]any, 0, len(ops))
	touchedCols := make([]string, 0, len(ops))

	err := e.pb.WithTx(ctx, func(tx *pbhost.Tx) error {
		// 1. Validate optimistic concurrency readSet
		for _, a := range readSet {
			switch a.Kind {
			case "record":
				nsCol := e.nsCollection(a.Collection)
				rec, gerr := tx.Get(ctx, nsCol, a.ID)
				actualETag := "absent"
				if gerr == nil {
					actualETag = recordETag(rec)
				} else if !strings.Contains(gerr.Error(), "not found") {
					return gerr
				}
				if actualETag != a.ETag {
					return ErrTxConflict
				}
			case "kv":
				if a.Key == internalRegistryKey {
					return errors.New("reserved kv key")
				}
				raw, found, gerr := tx.KVGet(ctx, e.storage.KVTableName(), a.Key)
				if gerr != nil {
					return gerr
				}
				if kvETag(found, raw) != a.ETag {
					return ErrTxConflict
				}
			}
		}

		// 2. Execute atomic mutations
		nowISO := time.Now().UTC().Format(time.RFC3339Nano)
		for _, op := range ops {
			kind := strings.ToLower(strings.TrimSpace(op.Op))
			switch kind {
			case "create", "add":
				localCol := appkit.SanitizeNamespaceIdent(op.Collection)
				nsCol := e.nsCollection(localCol)
				evaluated := applyFieldOperators(nil, op.Data, nowISO)
				var rec pbhost.Record
				var cerr error
				if strings.TrimSpace(op.ID) != "" {
					rec, cerr = tx.UpsertWithID(ctx, nsCol, op.ID, evaluated)
				} else {
					rec, cerr = tx.Create(ctx, nsCol, evaluated)
				}
				if cerr != nil {
					return cerr
				}
				touchedCols = append(touchedCols, localCol)
				results = append(results, FlattenRecord(rec))

			case "set":
				if strings.TrimSpace(op.ID) == "" {
					return errors.New("set requires record id")
				}
				localCol := appkit.SanitizeNamespaceIdent(op.Collection)
				nsCol := e.nsCollection(localCol)
				evaluated := applyFieldOperators(nil, op.Data, nowISO)
				rec, uerr := tx.UpsertWithID(ctx, nsCol, op.ID, evaluated)
				if uerr != nil {
					return uerr
				}
				touchedCols = append(touchedCols, localCol)
				results = append(results, FlattenRecord(rec))

			case "update", "patch":
				if strings.TrimSpace(op.ID) == "" {
					return errors.New("update requires record id")
				}
				localCol := appkit.SanitizeNamespaceIdent(op.Collection)
				nsCol := e.nsCollection(localCol)
				prev, gerr := tx.Get(ctx, nsCol, op.ID)
				var rec pbhost.Record
				var uerr error
				if gerr != nil && strings.Contains(gerr.Error(), "not found") {
					evaluated := applyFieldOperators(nil, op.Data, nowISO)
					rec, uerr = tx.UpsertWithID(ctx, nsCol, op.ID, evaluated)
				} else if gerr != nil {
					return gerr
				} else {
					evaluated := applyFieldOperators(prev.Data, op.Data, nowISO)
					rec, uerr = tx.UpsertWithID(ctx, nsCol, op.ID, evaluated)
				}
				if uerr != nil {
					return uerr
				}
				touchedCols = append(touchedCols, localCol)
				results = append(results, FlattenRecord(rec))

			case "delete":
				localCol := appkit.SanitizeNamespaceIdent(op.Collection)
				nsCol := e.nsCollection(localCol)
				if derr := tx.Delete(ctx, nsCol, op.ID); derr != nil && !strings.Contains(derr.Error(), "not found") {
					return derr
				}
				touchedCols = append(touchedCols, localCol)
				results = append(results, map[string]any{"id": op.ID, "deleted": true})

			case "kv_set":
				if op.Key == internalRegistryKey {
					return errors.New("reserved kv key")
				}
				raw, merr := json.Marshal(op.Value)
				if merr != nil {
					return merr
				}
				if serr := tx.KVSet(ctx, e.storage.KVTableName(), op.Key, raw); serr != nil {
					return serr
				}
				results = append(results, map[string]any{"key": op.Key, "ok": true})

			case "kv_delete":
				if op.Key == internalRegistryKey {
					return errors.New("reserved kv key")
				}
				if derr := tx.KVDelete(ctx, e.storage.KVTableName(), op.Key); derr != nil {
					return derr
				}
				results = append(results, map[string]any{"key": op.Key, "deleted": true})

			default:
				return fmt.Errorf("unsupported db write op %q", op.Op)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(touchedCols) > 0 {
		e.noteCollections(ctx, touchedCols...)
	}
	return results, nil
}

// KV helpers (filtering out internal collection registry key)
func (e *DataSpaceEngine) KVGet(ctx context.Context, key string) (json.RawMessage, string, bool, error) {
	if key == internalRegistryKey {
		return nil, "absent", false, errors.New("reserved kv key")
	}
	raw, found, err := e.storage.KVGet(ctx, key)
	if err != nil {
		return nil, "", false, err
	}
	return raw, kvETag(found, raw), found, nil
}

func (e *DataSpaceEngine) KVSet(ctx context.Context, key string, val any) error {
	if key == internalRegistryKey {
		return errors.New("reserved kv key")
	}
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	return e.storage.KVSet(ctx, key, raw)
}

func (e *DataSpaceEngine) KVDelete(ctx context.Context, key string) error {
	if key == internalRegistryKey {
		return errors.New("reserved kv key")
	}
	return e.storage.KVDelete(ctx, key)
}

func (e *DataSpaceEngine) KVList(ctx context.Context, prefix string) ([]string, error) {
	keys, err := e.storage.KVList(ctx, prefix)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if k != internalRegistryKey {
			out = append(out, k)
		}
	}
	return out, nil
}

// InspectCollections powers the Viewer Shell's Graphical DB Browser tab.
func (e *DataSpaceEngine) InspectCollections(ctx context.Context) ([]CollectionSummary, map[string]any, error) {
	e.mu.Lock()
	cols := make([]string, 0, len(e.knownCollections))
	for k := range e.knownCollections {
		cols = append(cols, k)
	}
	e.mu.Unlock()
	sort.Strings(cols)

	summaries := make([]CollectionSummary, 0, len(cols))
	for _, c := range cols {
		recs, err := e.storage.List(ctx, c)
		if err != nil {
			continue
		}
		fieldSet := map[string]bool{}
		limit := len(recs)
		if limit > 15 {
			limit = 15
		}
		for i := 0; i < limit; i++ {
			for k := range recs[i].Data {
				fieldSet[k] = true
			}
		}
		fields := make([]string, 0, len(fieldSet))
		for f := range fieldSet {
			fields = append(fields, f)
		}
		sort.Strings(fields)
		summaries = append(summaries, CollectionSummary{
			Name:         c,
			Count:        len(recs),
			SampleFields: fields,
		})
	}

	kvKeys, _ := e.KVList(ctx, "")
	kvDump := make(map[string]any, len(kvKeys))
	for _, k := range kvKeys {
		if raw, _, ok, err := e.KVGet(ctx, k); err == nil && ok {
			var v any
			if json.Unmarshal(raw, &v) == nil {
				kvDump[k] = v
			}
		}
	}
	return summaries, kvDump, nil
}

// CopyToAppStorage copies all collection records and non-internal KV entries from
// this Builder DataSpace into a promoted .almod v3 module's AppKit storage namespace
// so 1-click promotion ("固化为桌面模块") preserves 100% of user-entered business rows.
func (e *DataSpaceEngine) CopyToAppStorage(ctx context.Context, dstModuleID string) error {
	if e == nil || e.pb == nil || strings.TrimSpace(dstModuleID) == "" {
		return nil
	}
	dst := appkit.NewAppStorage(e.pb, dstModuleID)
	e.mu.Lock()
	cols := make([]string, 0, len(e.knownCollections))
	for k := range e.knownCollections {
		cols = append(cols, k)
	}
	e.mu.Unlock()
	sort.Strings(cols)

	return e.pb.WithTx(ctx, func(tx *pbhost.Tx) error {
		for _, c := range cols {
			recs, err := tx.List(ctx, e.storage.CollectionName(c))
			if err != nil {
				continue
			}
			dstCol := dst.CollectionName(c)
			flatRows := make([]map[string]any, 0, len(recs))
			for _, r := range recs {
				if _, uerr := tx.UpsertWithID(ctx, dstCol, r.ID, r.Data); uerr != nil {
					return uerr
				}
				flatRows = append(flatRows, FlattenRecord(r))
			}
			// Also mirror flattened rows under KV "col:<c>" so promoted .almod v3
			// WebViews using module-sdk-adapter.mjs (window.AgentLite.storage) read
			// 100% of the migrated SQLite records immediately.
			if rawCol, merr := json.Marshal(flatRows); merr == nil {
				if serr := tx.KVSet(ctx, dst.KVTableName(), "col:"+c, rawCol); serr != nil {
					return serr
				}
			}
		}
		keys, err := tx.KVList(ctx, e.storage.KVTableName(), "")
		if err == nil {
			for _, k := range keys {
				if k == internalRegistryKey {
					continue
				}
				if raw, ok, gerr := tx.KVGet(ctx, e.storage.KVTableName(), k); gerr == nil && ok {
					if serr := tx.KVSet(ctx, dst.KVTableName(), k, raw); serr != nil {
						return serr
					}
				}
			}
		}
		return nil
	})
}

// ---------- FieldValue Operators & Predicate Helpers ----------

func applyFieldOperators(base, patch map[string]any, nowISO string) map[string]any {
	out := make(map[string]any, len(base)+len(patch))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range patch {
		if k == "id" || k == "_etag" || k == "_createdAt" || k == "_updatedAt" {
			continue
		}
		opMap, isMap := v.(map[string]any)
		if !isMap {
			out[k] = v
			continue
		}
		opName, hasOp := opMap["$op"].(string)
		if !hasOp {
			out[k] = v
			continue
		}
		switch opName {
		case "increment":
			by, _ := toFloat64(opMap["by"])
			cur, _ := toFloat64(out[k])
			out[k] = cur + by
		case "serverTimestamp":
			out[k] = nowISO
		case "deleteField":
			delete(out, k)
		case "arrayUnion":
			arr := toAnySlice(out[k])
			for _, add := range toAnySlice(opMap["values"]) {
				if !sliceContainsJSON(arr, add) {
					arr = append(arr, add)
				}
			}
			out[k] = arr
		case "arrayRemove":
			arr := toAnySlice(out[k])
			rem := toAnySlice(opMap["values"])
			filtered := make([]any, 0, len(arr))
			for _, item := range arr {
				if !sliceContainsJSON(rem, item) {
					filtered = append(filtered, item)
				}
			}
			out[k] = filtered
		default:
			out[k] = v
		}
	}
	return out
}

func matchesAllWhere(row map[string]any, clauses []WhereClause) bool {
	for _, c := range clauses {
		val := row[c.Field]
		op := strings.TrimSpace(strings.ToLower(c.Op))
		if op == "" || op == "=" {
			op = "=="
		}
		switch op {
		case "==":
			if compareDynamicValues(val, c.Value) != 0 {
				return false
			}
		case "!=":
			if compareDynamicValues(val, c.Value) == 0 {
				return false
			}
		case ">":
			if compareDynamicValues(val, c.Value) <= 0 {
				return false
			}
		case ">=":
			if compareDynamicValues(val, c.Value) < 0 {
				return false
			}
		case "<":
			if compareDynamicValues(val, c.Value) >= 0 {
				return false
			}
		case "<=":
			if compareDynamicValues(val, c.Value) > 0 {
				return false
			}
		case "in":
			if !sliceContainsJSON(toAnySlice(c.Value), val) {
				return false
			}
		case "contains":
			if arr, ok := val.([]any); ok {
				if !sliceContainsJSON(arr, c.Value) {
					return false
				}
			} else {
				if !strings.Contains(strings.ToLower(fmt.Sprint(val)), strings.ToLower(fmt.Sprint(c.Value))) {
					return false
				}
			}
		}
	}
	return true
}

func compareDynamicValues(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}
	if fa, okA := toStrictNumericFloat64(a); okA {
		if fb, okB := toStrictNumericFloat64(b); okB {
			return cmp.Compare(fa, fb)
		}
	}
	if ba, okA := a.(bool); okA {
		if bb, okB := b.(bool); okB {
			if ba == bb {
				return 0
			}
			if !ba {
				return -1
			}
			return 1
		}
	}
	return cmp.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

func toStrictNumericFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func toAnySlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

func sliceContainsJSON(arr []any, target any) bool {
	tb, _ := json.Marshal(target)
	for _, x := range arr {
		xb, _ := json.Marshal(x)
		if string(xb) == string(tb) {
			return true
		}
	}
	return false
}
