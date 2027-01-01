package modules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	SourceMarketplace = "marketplace"
	SourceLocalZip    = "local_zip"
	SourceLocalDir    = "local_dir"
)

type InstalledRecord struct {
	ID             string    `json:"id"`
	Version        string    `json:"version"`
	Enabled        bool      `json:"enabled"`
	SourceKind     string    `json:"source_kind"`
	SourceURL      string    `json:"source_url,omitempty"`
	SHA256         string    `json:"sha256,omitempty"`
	TrustLevel     string    `json:"trust_level,omitempty"`
	Signature      string    `json:"signature,omitempty"`
	Publisher      string    `json:"publisher,omitempty"`
	InstalledAt    time.Time `json:"installed_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	PendingVersion string    `json:"pending_version,omitempty"`
	PendingRestart bool      `json:"pending_restart"`
}

type ModuleGrant struct {
	ModuleID           string    `json:"module_id"`
	GrantedPermissions []string  `json:"granted_permissions"`
	LLMTiers           []string  `json:"llm_tiers,omitempty"`
	DailyTokenLimit    int       `json:"daily_token_limit,omitempty"`
	ApprovedAt         time.Time `json:"approved_at"`
}

type MarketplaceSource struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	URL              string    `json:"url"`
	PublicKey        string    `json:"public_key,omitempty"`
	RequireSignature bool      `json:"require_signature,omitempty"`
	Enabled          bool      `json:"enabled"`
	Builtin          bool      `json:"builtin"`
	AddedAt          time.Time `json:"added_at"`
}

// Shared across handles so opening a second store cannot lose a concurrent
// read-modify-write. Archive extraction and network I/O never hold these locks.
var registryMu sync.RWMutex
var kvMu sync.RWMutex

type StateStore struct{ dir string }

func NewStateStore(modulesDir string) *StateStore {
	return &StateStore{dir: filepath.Join(modulesDir, ".registry")}
}

// Reject links even for the final component of a pre-existing directory.
func checkDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("expected directory, got %s at %s", info.Mode(), dir)
	}
	return nil
}

func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	return checkDir(dir)
}

func checkRegular(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular file: %s", path)
	}
	return nil
}

func readRegular(path string) ([]byte, error) {
	if err := checkRegular(path); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

func atomicWrite(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := ensureDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".writing-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return atomicWrite(path, b)
}

func readJSON(path string, dst any) error {
	if err := checkDir(filepath.Dir(path)); err != nil {
		return err
	}
	b, err := readRegular(path)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(b, dst); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func readMap[T any](path string) (map[string]T, error) {
	var m map[string]T
	err := readJSON(path, &m)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]T), nil
	}
	if err == nil && m == nil {
		return nil, fmt.Errorf("invalid null store %s", path)
	}
	return m, err
}

func (s *StateStore) installedPath() string { return filepath.Join(s.dir, "installed.json") }

func (s *StateStore) grantsPath() string { return filepath.Join(s.dir, "grants.json") }

func (s *StateStore) ListInstalled() (map[string]InstalledRecord, error) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	return readMap[InstalledRecord](s.installedPath())
}

func (s *StateStore) GetInstalled(id string) (InstalledRecord, bool, error) {
	m, err := s.ListInstalled()
	r, ok := m[id]
	return r, ok, err
}

func (s *StateStore) SetInstalled(r InstalledRecord) error {
	if err := checkID(r.ID, nil); err != nil {
		return err
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	m, err := readMap[InstalledRecord](s.installedPath())
	if err != nil {
		return err
	}
	m[r.ID] = r
	return writeJSON(s.installedPath(), m)
}

func (s *StateStore) SetEnabled(id string, enabled bool) error {
	registryMu.Lock()
	defer registryMu.Unlock()
	m, err := readMap[InstalledRecord](s.installedPath())
	if err != nil {
		return err
	}
	r, ok := m[id]
	if !ok {
		return os.ErrNotExist
	}
	r.Enabled = enabled
	r.UpdatedAt = time.Now().UTC()
	m[id] = r
	return writeJSON(s.installedPath(), m)
}

func (s *StateStore) GetGrant(id string) (ModuleGrant, bool, error) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	grants, err := readMap[ModuleGrant](s.grantsPath())
	g, ok := grants[id]
	return g, ok, err
}

func (s *StateStore) SetGrant(g ModuleGrant) error {
	if err := checkID(g.ModuleID, nil); err != nil {
		return err
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	grants, err := readMap[ModuleGrant](s.grantsPath())
	if err != nil {
		return err
	}
	if g.ApprovedAt.IsZero() {
		g.ApprovedAt = time.Now().UTC()
	}
	grants[g.ModuleID] = g
	return writeJSON(s.grantsPath(), grants)
}

func (s *StateStore) ListSources() ([]MarketplaceSource, error) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	var sources []MarketplaceSource
	err := readJSON(filepath.Join(s.dir, "sources.json"), &sources)
	if errors.Is(err, os.ErrNotExist) {
		return []MarketplaceSource{DefaultMarketplaceSource()}, nil
	}
	if err == nil && strings.TrimSpace(os.Getenv("AGENT_LITE_MARKETPLACE_URL")) == "" {
		for i := range sources {
			if sources[i].Builtin && sources[i].ID == "official" && IsOfficialMarketplaceURL(sources[i].URL) {
				sources[i].URL = OfficialMarketplaceURL
				if sources[i].PublicKey == "" {
					sources[i].PublicKey = OfficialMarketplacePublicKeyHex
					sources[i].RequireSignature = true
				}
			}
		}
	}
	return sources, err
}

func (s *StateStore) SetSources(sources []MarketplaceSource) error {
	registryMu.Lock()
	defer registryMu.Unlock()
	seen := map[string]bool{}
	for _, src := range sources {
		if src.ID == "" || seen[src.ID] {
			return fmt.Errorf("invalid or duplicate source id %q", src.ID)
		}
		seen[src.ID] = true
	}
	return writeJSON(filepath.Join(s.dir, "sources.json"), sources)
}

const (
	MaxKVValueBytes = 256 << 10
	DefaultKVMaxMB  = 10
)

var keyPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.:-]{0,255}$`)

// KVStore is scoped to a single module. Values are JSON and quota accounting
// includes the keys and the full serialized representation of kv.json.
type KVStore struct {
	root, id string
	maxMB    int
}

func NewKVStore(dataRoot, modID string, maxMB int) *KVStore {
	if maxMB <= 0 {
		maxMB = DefaultKVMaxMB
	}
	return &KVStore{dataRoot, modID, maxMB}
}

func (k *KVStore) path() (string, error) {
	if err := checkID(k.id, nil); err != nil {
		return "", err
	}
	if k.root == "" {
		return "", fmt.Errorf("empty module data root")
	}
	return filepath.Join(k.root, k.id, "kv.json"), nil
}

func checkKey(key string) error {
	if !keyPattern.MatchString(key) || strings.Contains(key, "..") {
		return fmt.Errorf("invalid storage key %q", key)
	}
	return nil
}

func (k *KVStore) Get(key string) (json.RawMessage, bool, error) {
	if err := checkKey(key); err != nil {
		return nil, false, err
	}
	kvMu.RLock()
	defer kvMu.RUnlock()
	p, err := k.path()
	if err != nil {
		return nil, false, err
	}
	m, err := readMap[json.RawMessage](p)
	v, ok := m[key]
	return v, ok, err
}

func (k *KVStore) Set(key string, value json.RawMessage) error {
	if len(value) > MaxKVValueBytes || !json.Valid(value) {
		return fmt.Errorf("storage value must be valid JSON up to %d bytes", MaxKVValueBytes)
	}
	return k.update(key, value)
}

func (k *KVStore) Delete(key string) error { return k.update(key, nil) }

func (k *KVStore) update(key string, value json.RawMessage) error {
	if err := checkKey(key); err != nil {
		return err
	}
	kvMu.Lock()
	defer kvMu.Unlock()
	p, err := k.path()
	if err != nil {
		return err
	}
	m, err := readMap[json.RawMessage](p)
	if err != nil {
		return err
	}
	if value == nil {
		if _, ok := m[key]; !ok {
			return nil
		}
		delete(m, key)
	} else {
		m[key] = value
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return err
	}
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if value != nil && (len(b)-1)/(1<<20) >= k.maxMB {
		return fmt.Errorf("module storage quota of %d MiB exceeded", k.maxMB)
	}
	return atomicWrite(p, b)
}

func (k *KVStore) List(prefix string) ([]string, error) {
	kvMu.RLock()
	defer kvMu.RUnlock()
	p, err := k.path()
	if err != nil {
		return nil, err
	}
	m, err := readMap[json.RawMessage](p)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(m))
	for key := range m {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys, nil
}
