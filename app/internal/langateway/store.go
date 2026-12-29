package langateway

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// File is the key store's name in the data directory.
const File = "lan_gateway.json"

// KeyPrefix starts every key of the gateway, so that it is never taken for
// a provider's own key.
const KeyPrefix = "sk-al-lan-"

const (
	storeVersion  = 1
	maxKeys       = 256
	maxNameRunes  = 80
	maxModelRules = 64
)

// ErrKeyNotFound is returned for a key ID the store does not have.
var ErrKeyNotFound = errors.New("langateway: no such key")

// Key is one guest's access to the relay. The key itself is shown once, when
// it is created; the store keeps its hash.
type Key struct {
	ID     string `json:"id"`     // "lk-" + 10 characters
	Name   string `json:"name"`   // whose key it is
	Prefix string `json:"prefix"` // the first characters of the key, to recognise it by
	Hash   string `json:"hash"`   // hex SHA-256 of the key
	// AllowedModels limits the key to these models. An entry may end in "*"
	// ("gpt-4o*"). Empty allows every model the host offers.
	AllowedModels []string `json:"allowed_models,omitempty"`
	// MaxTokensQuota is how many tokens (input and output together) the key
	// may use in all. 0 is no limit.
	MaxTokensQuota int64     `json:"max_tokens_quota"`
	UsedTokens     int64     `json:"used_tokens"`
	Requests       int64     `json:"requests"`
	Revoked        bool      `json:"revoked"`
	CreatedAt      time.Time `json:"created_at"`
	LastUsedAt     time.Time `json:"last_used_at,omitzero"`
}

// Remaining returns the tokens left, or -1 when the key has no limit.
func (k Key) Remaining() int64 {
	if k.MaxTokensQuota <= 0 {
		return -1
	}
	return max(0, k.MaxTokensQuota-k.UsedTokens)
}

// AllowsModel reports whether the key may use model.
func (k Key) AllowsModel(model string) bool {
	return len(k.AllowedModels) == 0 || matchModel(k.AllowedModels, model)
}

// matchModel reports whether model is one of rules. A rule is a model name,
// or a pattern of path.Match ("claude-*").
func matchModel(rules []string, model string) bool {
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	for _, rule := range rules {
		if rule == model {
			return true
		}
		if strings.ContainsAny(rule, "*?[") {
			if ok, err := path.Match(rule, model); err == nil && ok {
				return true
			}
		}
	}
	return false
}

func cleanModels(models []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, m := range models {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			continue
		}
		if len(m) > 128 || strings.ContainsAny(m, " \t\r\n/") {
			return nil, fmt.Errorf("langateway: %q is not a model name", m)
		}
		if strings.ContainsAny(m, "*?[") {
			if _, err := path.Match(m, "x"); err != nil {
				return nil, fmt.Errorf("langateway: %q is not a valid model pattern", m)
			}
		}
		seen[m] = true
		out = append(out, m)
	}
	if len(out) > maxModelRules {
		return nil, fmt.Errorf("langateway: at most %d models per key", maxModelRules)
	}
	return out, nil
}

type storeFile struct {
	Version int   `json:"version"`
	Keys    []Key `json:"keys"`
}

// Store is the key store: <dataDir>/lan_gateway.json, mode 0600, replaced
// atomically at every change. It is safe for concurrent use.
type Store struct {
	path string
	now  func() time.Time

	mu       sync.Mutex
	keys     []Key
	byHash   map[string]int   // hash → index in keys
	reserved map[string]int64 // key ID → tokens promised to requests in flight
}

// OpenStore opens the key store of dataDir, creating the directory when
// needed. A file that cannot be read is an error and is left as it is.
func OpenStore(dataDir string) (*Store, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, errors.New("langateway: a data directory is required")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dataDir, File), now: time.Now, reserved: map[string]int64{}}
	raw, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		var f storeFile
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("langateway: %s is not readable: %w", s.path, err)
		}
		if f.Version > storeVersion {
			return nil, fmt.Errorf("langateway: %s was written by a newer agent-lite", s.path)
		}
		s.keys = f.Keys
	}
	s.reindexLocked()
	return s, nil
}

func (s *Store) reindexLocked() {
	s.byHash = make(map[string]int, len(s.keys))
	for i, k := range s.keys {
		s.byHash[k.Hash] = i
	}
}

func (s *Store) indexLocked(id string) int {
	for i := range s.keys {
		if s.keys[i].ID == id {
			return i
		}
	}
	return -1
}

func (s *Store) saveLocked() error {
	keys := s.keys
	if keys == nil {
		keys = []Key{}
	}
	raw, err := json.MarshalIndent(storeFile{Version: storeVersion, Keys: keys}, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.path, append(raw, '\n'))
}

// writeAtomic writes data to p with mode 0600 through a temporary file of
// the same directory: a crash leaves the old file or the new one.
func writeAtomic(p string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name() // os.CreateTemp made it with mode 0600
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, p); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func hashKey(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func randomBase32(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)), nil
}

func cleanName(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	if utf8.RuneCountInString(name) > maxNameRunes {
		name = string([]rune(name)[:maxNameRunes])
	}
	return name
}

// Create makes a key. secret is the key to hand to the guest
// ("sk-al-lan-…"); it cannot be read again.
func (s *Store) Create(name string, allowedModels []string, maxTokensQuota int64) (key Key, secret string, err error) {
	models, err := cleanModels(allowedModels)
	if err != nil {
		return Key{}, "", err
	}
	if maxTokensQuota < 0 {
		return Key{}, "", errors.New("langateway: the token quota cannot be negative")
	}
	body, err := randomBase32(20) // 160 bits
	if err != nil {
		return Key{}, "", err
	}
	id, err := randomBase32(7)
	if err != nil {
		return Key{}, "", err
	}
	secret = KeyPrefix + body
	key = Key{
		ID:             "lk-" + id[:10],
		Name:           cleanName(name),
		Prefix:         secret[:len(KeyPrefix)+4] + "…",
		Hash:           hashKey(secret),
		AllowedModels:  models,
		MaxTokensQuota: maxTokensQuota,
		CreatedAt:      s.now().UTC().Truncate(time.Second),
	}
	if key.Name == "" {
		key.Name = "guest"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.keys) >= maxKeys {
		return Key{}, "", fmt.Errorf("langateway: at most %d keys; delete one first", maxKeys)
	}
	s.keys = append(s.keys, key)
	if err := s.saveLocked(); err != nil {
		s.keys = s.keys[:len(s.keys)-1]
		return Key{}, "", err
	}
	s.reindexLocked()
	return key, secret, nil
}

// List returns the keys, oldest first.
func (s *Store) List() []Key {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Key, len(s.keys))
	for i, k := range s.keys {
		k.AllowedModels = append([]string(nil), k.AllowedModels...)
		out[i] = k
	}
	return out
}

// Get returns one key.
func (s *Store) Get(id string) (Key, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexLocked(id)
	if i < 0 {
		return Key{}, false
	}
	k := s.keys[i]
	k.AllowedModels = append([]string(nil), k.AllowedModels...)
	return k, true
}

// change applies fn to the key id and saves. A save that fails undoes it.
func (s *Store) change(id string, fn func(k *Key) error) (Key, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexLocked(id)
	if i < 0 {
		return Key{}, ErrKeyNotFound
	}
	before := s.keys[i]
	if err := fn(&s.keys[i]); err != nil {
		s.keys[i] = before
		return Key{}, err
	}
	if err := s.saveLocked(); err != nil {
		s.keys[i] = before
		return Key{}, err
	}
	return s.keys[i], nil
}

// Revoke turns a key off (revoked true) or on again. A revoked key is
// refused from the next request on; a stream already running ends by itself.
func (s *Store) Revoke(id string, revoked bool) (Key, error) {
	return s.change(id, func(k *Key) error { k.Revoked = revoked; return nil })
}

// Update changes a key's name, models and quota. The use so far is kept.
func (s *Store) Update(id, name string, allowedModels []string, maxTokensQuota int64) (Key, error) {
	models, err := cleanModels(allowedModels)
	if err != nil {
		return Key{}, err
	}
	if maxTokensQuota < 0 {
		return Key{}, errors.New("langateway: the token quota cannot be negative")
	}
	return s.change(id, func(k *Key) error {
		if n := cleanName(name); n != "" {
			k.Name = n
		}
		k.AllowedModels, k.MaxTokensQuota = models, maxTokensQuota
		return nil
	})
}

// ResetUsage sets a key's used tokens back to zero.
func (s *Store) ResetUsage(id string) (Key, error) {
	return s.change(id, func(k *Key) error { k.UsedTokens = 0; return nil })
}

// Delete removes a key.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexLocked(id)
	if i < 0 {
		return ErrKeyNotFound
	}
	before := append([]Key(nil), s.keys...)
	s.keys = append(s.keys[:i:i], s.keys[i+1:]...)
	if err := s.saveLocked(); err != nil {
		s.keys = before
		return err
	}
	delete(s.reserved, id)
	s.reindexLocked()
	return nil
}

// lookup finds the key a guest presented. ok is false for an unknown key;
// a revoked one is returned, for the caller to refuse by name.
func (s *Store) lookup(secret string) (Key, bool) {
	secret = strings.TrimSpace(secret)
	if !strings.HasPrefix(secret, KeyPrefix) || len(secret) > 128 {
		return Key{}, false
	}
	h := hashKey(secret)
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.byHash[h]
	if !ok {
		return Key{}, false
	}
	return s.keys[i], true
}

// reserve promises tokens of the key's quota to a request that is about to
// run, so that requests running at once cannot spend the same tokens. It is
// false when the key is gone or revoked, or when what is left (minus what is
// promised already) is less than tokens; left says how much there was.
// Every reserve that succeeds is followed by exactly one settle.
func (s *Store) reserve(id string, tokens int64) (ok bool, left int64) {
	tokens = max(tokens, 0)
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexLocked(id)
	if i < 0 || s.keys[i].Revoked {
		return false, 0
	}
	k := s.keys[i]
	if k.MaxTokensQuota > 0 {
		left = max(0, k.MaxTokensQuota-k.UsedTokens-s.reserved[id])
		if tokens > left {
			return false, left
		}
	} else {
		left = -1
	}
	s.reserved[id] += tokens
	return true, left
}

// settle ends a reservation and books what the request really used.
func (s *Store) settle(id string, reserved, used int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.reserved[id] - max(reserved, 0); r > 0 {
		s.reserved[id] = r
	} else {
		delete(s.reserved, id)
	}
	i := s.indexLocked(id)
	if i < 0 {
		return
	}
	s.keys[i].UsedTokens += max(used, 0)
	s.keys[i].Requests++
	s.keys[i].LastUsedAt = s.now().UTC().Truncate(time.Second)
	// The count in memory stands even when the disk refuses: the quota
	// holds for as long as the process lives.
	_ = s.saveLocked()
}
