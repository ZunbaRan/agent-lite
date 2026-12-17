// Package pbhost provides Agent Lite V5's on-demand local PocketBase runtime
// and collection CRUD facade (ROADMAP_V5 Phase 4).
//
// Memory discipline: the runtime stays completely idle (0 MB, 0 sockets) until
// an L2 plugin actually accesses a collection. If a `pocketbase` binary is
// installed on PATH or in <dataDir>/bin, pbhost starts a single local
// subprocess on 127.0.0.1:<random> backed by <dataDir>/pb_data; otherwise it
// transparently uses an embedded pure-Go SQLite collection engine
// (<dataDir>/l2_collections.db in WAL mode with FTS5 + JSON query support) and
// automatically migrates any legacy local-json collection files on first start
// so self-built L2 apps work out of the box with zero extra setup.
package pbhost

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// FieldTypes lists supported L2 schema field types.
var FieldTypes = []string{"text", "number", "bool", "select", "date"}

// FieldSpec describes one column in a PocketBase collection.
type FieldSpec struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"` // text | number | bool | select | date
	Label    string   `json:"label,omitempty"`
	Required bool     `json:"required,omitempty"`
	Options  []string `json:"options,omitempty"` // for select fields
	Default  any      `json:"default,omitempty"`
}

// CollectionSpec describes one PocketBase collection in schema.pb.json.
type CollectionSpec struct {
	Name   string      `json:"name"`
	Fields []FieldSpec `json:"fields"`
}

// Schema is the root structure of schema.pb.json.
type Schema struct {
	Collections []CollectionSpec `json:"collections"`
}

var identRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,48}$`)

// Validate checks schema.pb.json and returns an actionable error for agents.
func (s Schema) Validate() error {
	var errs []string
	if len(s.Collections) == 0 {
		return errors.New("schema requires at least one collection")
	}
	seenCol := map[string]bool{}
	for i, c := range s.Collections {
		if !identRe.MatchString(c.Name) {
			errs = append(errs, fmt.Sprintf("collections[%d].name %q must match ^[a-z][a-z0-9_]{1,48}$", i, c.Name))
		}
		if seenCol[c.Name] {
			errs = append(errs, fmt.Sprintf("duplicate collection %q", c.Name))
		}
		seenCol[c.Name] = true
		if len(c.Fields) == 0 {
			errs = append(errs, fmt.Sprintf("collection %q needs at least one field", c.Name))
		}
		seenFld := map[string]bool{}
		for j, f := range c.Fields {
			if !identRe.MatchString(f.Name) {
				errs = append(errs, fmt.Sprintf("collection %q fields[%d].name %q must match ^[a-z][a-z0-9_]{1,48}$", c.Name, j, f.Name))
			}
			if seenFld[f.Name] {
				errs = append(errs, fmt.Sprintf("collection %q has duplicate field %q", c.Name, f.Name))
			}
			seenFld[f.Name] = true
			if !slices.Contains(FieldTypes, f.Type) {
				errs = append(errs, fmt.Sprintf("collection %q field %q: unknown type %q (valid: %s)", c.Name, f.Name, f.Type, strings.Join(FieldTypes, ", ")))
			}
			if f.Type == "select" && len(f.Options) == 0 {
				errs = append(errs, fmt.Sprintf("collection %q field %q: select field requires options", c.Name, f.Name))
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid schema: %s", strings.Join(errs, "; "))
	}
	return nil
}

// Collection looks up a collection spec by name.
func (s Schema) Collection(name string) (CollectionSpec, bool) {
	for _, c := range s.Collections {
		if c.Name == name {
			return c, true
		}
	}
	return CollectionSpec{}, false
}

// Record is one stored document in a collection.
type Record struct {
	ID      string         `json:"id"`
	Created time.Time      `json:"created"`
	Updated time.Time      `json:"updated"`
	Data    map[string]any `json:"data"`
}

// Host manages on-demand PocketBase startup (or embedded pure-Go SQLite
// collection engine) and thread-safe collection CRUD operations.
type Host struct {
	mu          sync.Mutex
	dataDir     string // <userData>/pb_data
	binPath     string // optional explicit pocketbase binary path
	disableSubp bool   // tests can force pure-Go SQLite store

	started bool
	mode    string // "" (idle) | "pocketbase" | "sqlite"
	baseURL string
	cmd     *exec.Cmd
	client  *http.Client

	sql     *sqliteEngine
	schemas map[string]CollectionSpec

	subsMu    sync.RWMutex
	nextSubID uint64
	subs      map[uint64]func(target string)
}

// DisableSubprocess forces Host to use the embedded pure-Go SQLite engine
// instead of spawning an external pocketbase binary.
func (h *Host) DisableSubprocess() {
	h.mu.Lock()
	h.disableSubp = true
	h.mu.Unlock()
}

// NewHost creates an idle Host bound to dataDir (zero memory/processes until used).
func NewHost(dataDir string) *Host {
	return &Host{
		dataDir: dataDir,
		client:  &http.Client{Timeout: 8 * time.Second},
		schemas: map[string]CollectionSpec{},
	}
}

// Mode returns "" while idle, "pocketbase" when backed by an external
// pocketbase subprocess, or "sqlite" when using the embedded pure-Go SQLite
// collection engine.
func (h *Host) Mode() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.mode
}

// DBPath returns the filesystem path of the embedded SQLite database.
func (h *Host) DBPath() string {
	return filepath.Join(h.dataDir, sqliteDBFilename)
}

// EnsureStarted lazily initializes the host on first L2 plugin access.
func (h *Host) EnsureStarted(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ensureStartedLocked(ctx)
}

func (h *Host) ensureStartedLocked(ctx context.Context) error {
	if h.started {
		return nil
	}
	if err := os.MkdirAll(h.dataDir, 0o700); err != nil {
		return err
	}
	eng, err := openSQLiteEngine(h.DBPath())
	if err != nil {
		return err
	}
	if _, _, merr := eng.migrateLegacyJSON(ctx, filepath.Join(h.dataDir, "collections")); merr != nil {
		_ = eng.close()
		return fmt.Errorf("migrate legacy local-json collections: %w", merr)
	}
	if persistedSchemas, serr := eng.loadSchemas(ctx); serr == nil {
		for k, v := range persistedSchemas {
			if _, exists := h.schemas[k]; !exists {
				h.schemas[k] = v
			}
		}
	}
	h.sql = eng

	if !h.disableSubp {
		if bin := h.findBinary(); bin != "" {
			if err := h.startPocketBaseLocked(ctx, bin); err == nil {
				h.started = true
				h.mode = "pocketbase"
				return nil
			}
		}
	}
	h.started = true
	h.mode = "sqlite"
	return nil
}

func (h *Host) findBinary() string {
	if h.binPath != "" {
		if _, err := os.Stat(h.binPath); err == nil {
			return h.binPath
		}
	}
	localBin := filepath.Join(filepath.Dir(h.dataDir), "bin", "pocketbase")
	if _, err := os.Stat(localBin); err == nil {
		return localBin
	}
	if p, err := exec.LookPath("pocketbase"); err == nil {
		return p
	}
	return ""
}

func (h *Host) startPocketBaseLocked(ctx context.Context, bin string) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	cmd := exec.Command(bin, "serve", "--http="+addr, "--dir="+h.dataDir)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return err
	}
	baseURL := "http://" + addr
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			_ = cmd.Process.Kill()
			return ctx.Err()
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/health", nil)
		resp, err := h.client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				h.cmd = cmd
				h.baseURL = baseURL
				return nil
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	return errors.New("pocketbase health check timed out")
}

// EnsureSchema validates and registers all collections in s idempotently.
func (h *Host) EnsureSchema(ctx context.Context, s Schema) error {
	if err := s.Validate(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		return err
	}
	for _, col := range s.Collections {
		h.schemas[col.Name] = col
		if err := h.sql.upsertSchema(ctx, col); err != nil {
			return err
		}
		if h.mode == "pocketbase" {
			_ = h.syncPBCollectionLocked(ctx, col)
		}
	}
	return nil
}

func (h *Host) syncPBCollectionLocked(ctx context.Context, col CollectionSpec) error {
	// Best-effort collection creation when running against an unlocked local PB instance.
	fields := make([]map[string]any, 0, len(col.Fields))
	for _, f := range col.Fields {
		ft := f.Type
		if ft == "select" {
			fields = append(fields, map[string]any{"name": f.Name, "type": "select", "required": f.Required, "values": f.Options, "maxSelect": 1})
			continue
		}
		fields = append(fields, map[string]any{"name": f.Name, "type": ft, "required": f.Required})
	}
	body, _ := json.Marshal(map[string]any{
		"name":       col.Name,
		"type":       "base",
		"listRule":   "",
		"viewRule":   "",
		"createRule": "",
		"updateRule": "",
		"deleteRule": "",
		"fields":     fields,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.baseURL+"/api/collections", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// List returns records of a collection ordered newest-first.
func (h *Host) List(ctx context.Context, collection string) ([]Record, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		return nil, err
	}
	return h.sql.list(ctx, collection)
}

// Get returns a single record by ID from collection.
func (h *Host) Get(ctx context.Context, collection, id string) (Record, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		return Record{}, err
	}
	return h.sql.get(ctx, collection, id)
}

// Query filters and searches records in collection using SQLite FTS5 and
// json_extract predicates, ordered newest-first.
func (h *Host) Query(ctx context.Context, collection string, opts QueryOpts) ([]Record, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		return nil, err
	}
	return h.sql.query(ctx, collection, opts)
}

// Count returns the total number of records in collection.
func (h *Host) Count(ctx context.Context, collection string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		return 0, err
	}
	return h.sql.count(ctx, collection)
}

// Create validates and inserts a new record into collection.
func (h *Host) Create(ctx context.Context, collection string, data map[string]any) (Record, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		return Record{}, err
	}
	clean, err := h.validateDataLocked(collection, data, false)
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
	if err := h.sql.insert(ctx, collection, rec); err != nil {
		return Record{}, err
	}
	out := cloneRecord(rec)
	h.mu.Unlock()
	h.notifyStateChanged(collection)
	h.mu.Lock()
	return out, nil
}

// Update merges patch into an existing record in collection.
func (h *Host) Update(ctx context.Context, collection, id string, patch map[string]any) (Record, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		return Record{}, err
	}
	cur, err := h.sql.get(ctx, collection, id)
	if err != nil {
		return Record{}, err
	}
	merged := cloneMap(cur.Data)
	for k, v := range patch {
		merged[k] = v
	}
	clean, err := h.validateDataLocked(collection, merged, true)
	if err != nil {
		return Record{}, err
	}
	cur.Data = clean
	cur.Updated = time.Now().UTC()
	if err := h.sql.update(ctx, collection, cur); err != nil {
		return Record{}, err
	}
	out := cloneRecord(cur)
	h.mu.Unlock()
	h.notifyStateChanged(collection)
	h.mu.Lock()
	return out, nil
}

// Delete removes a record by ID from collection.
func (h *Host) Delete(ctx context.Context, collection, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStartedLocked(ctx); err != nil {
		return err
	}
	if err := h.sql.delete(ctx, collection, id); err != nil {
		return err
	}
	h.mu.Unlock()
	h.notifyStateChanged(collection)
	h.mu.Lock()
	return nil
}

// DeleteCollection removes an entire L2 plugin collection (in-memory cache,
// SQLite rows/schema, any legacy local JSON files, and PocketBase collection if running).
func (h *Host) DeleteCollection(ctx context.Context, collection string) error {
	collection = strings.TrimSpace(collection)
	if !identRe.MatchString(collection) {
		return fmt.Errorf("invalid collection name %q", collection)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.schemas, collection)

	if h.sql == nil {
		if _, err := os.Stat(h.DBPath()); err == nil {
			if err := h.ensureStartedLocked(ctx); err != nil {
				return err
			}
		}
	}
	if h.sql != nil {
		if err := h.sql.deleteCollection(ctx, collection); err != nil {
			return err
		}
	}
	for _, p := range []string{h.colPath(collection), h.schemaPath(collection)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if h.mode == "pocketbase" && h.baseURL != "" && h.client != nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, h.baseURL+"/api/collections/"+collection, nil)
		if err == nil {
			if resp, rerr := h.client.Do(req); rerr == nil {
				_ = resp.Body.Close()
			}
		}
	}
	h.mu.Unlock()
	h.notifyStateChanged(collection)
	h.mu.Lock()
	return nil
}

// Close closes the embedded SQLite engine and stops the PocketBase subprocess
// if one was started.
func (h *Host) Close() error {
	h.mu.Lock()
	cmd := h.cmd
	eng := h.sql
	h.cmd = nil
	h.sql = nil
	h.started = false
	h.mode = ""
	h.mu.Unlock()

	var closeErr error
	if eng != nil {
		closeErr = eng.close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(os.Interrupt)
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
		}
	}
	return closeErr
}

func (h *Host) validateDataLocked(collection string, in map[string]any, _ bool) (map[string]any, error) {
	out := cloneMap(in)
	col, hasSchema := h.schemas[collection]
	if !hasSchema {
		return out, nil
	}
	for _, f := range col.Fields {
		v, exists := out[f.Name]
		if !exists || v == nil || v == "" {
			if f.Default != nil {
				out[f.Name] = f.Default
				v = f.Default
				exists = true
			}
		}
		if f.Required && (!exists || v == nil || strings.TrimSpace(fmt.Sprint(v)) == "") {
			return nil, fmt.Errorf("field %q is required in %q", f.Name, collection)
		}
		if f.Type == "select" && exists && v != nil && fmt.Sprint(v) != "" {
			s := fmt.Sprint(v)
			if !slices.Contains(f.Options, s) {
				return nil, fmt.Errorf("field %q must be one of [%s], got %q", f.Name, strings.Join(f.Options, ", "), s)
			}
		}
	}
	return out, nil
}

func (h *Host) colPath(collection string) string {
	return filepath.Join(h.dataDir, "collections", collection+".json")
}

func (h *Host) schemaPath(collection string) string {
	return filepath.Join(h.dataDir, "collections", collection+".schema.json")
}

func newRecID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "rec_" + hex.EncodeToString(b[:])
}

func cloneRecord(r Record) Record {
	r.Data = cloneMap(r.Data)
	return r
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
