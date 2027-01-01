package imbridge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// The commit-after-handling rule this store serves (a cursor is saved only
// once the message behind it was handled) follows Agent Lite's raftbridge.
// MIT License, Copyright (c) 2025-2026 yetone.

const (
	stateVersion  = 1
	stateSeenKeep = 1024
)

// persistedState is the JSON a channel keeps between runs. It never holds
// message text.
type persistedState struct {
	Version int               `json:"version"`
	Cursors map[string]string `json:"cursors,omitempty"`
	Seen    []string          `json:"seen,omitempty"` // oldest first
	Owners  []string          `json:"owners,omitempty"`
	Meta    map[string]string `json:"meta,omitempty"`
}

// StateStore is one channel's crash-safe state: cursors, the ring of recently
// handled message ids, and the paired owners. Every change is written to a
// 0600 temp file, synced and renamed over the old one. An empty path keeps
// the state in memory only.
type StateStore struct {
	path string

	mu   sync.Mutex
	st   persistedState
	seen map[string]struct{}
}

// OpenStateStore loads the state at path. A missing file is an empty state.
// An unreadable one is set aside (".corrupt") and replaced by an empty state:
// that forgets the owners, which refuses senders rather than admitting them.
func OpenStateStore(path string) (*StateStore, error) {
	s := &StateStore{path: strings.TrimSpace(path), seen: map[string]struct{}{}}
	s.st.Version = stateVersion
	if s.path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read channel state: %w", err)
	}
	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil || st.Version > stateVersion {
		if err := os.Rename(s.path, s.path+".corrupt"); err != nil {
			return nil, fmt.Errorf("set aside unreadable channel state: %w", err)
		}
		return s, nil
	}
	st.Version = stateVersion
	s.st = st
	for _, id := range st.Seen {
		s.seen[id] = struct{}{}
	}
	return s, nil
}

// stateFileFor names a channel's state file without putting the account id
// (a bot id or an address) in the file name.
func stateFileFor(dir, platform, account string) string {
	if dir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(account))
	return filepath.Join(dir, platform+"-"+hex.EncodeToString(sum[:6])+".json")
}

// Path is where the state is kept ("" for memory only).
func (s *StateStore) Path() string { return s.path }

// Cursor returns the committed cursor called name.
func (s *StateStore) Cursor(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Cursors[name]
}

// SetCursor commits a cursor. Callers do so only after the handler of every
// message up to it has returned.
func (s *StateStore) SetCursor(name, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Cursors[name] == value {
		return nil
	}
	if s.st.Cursors == nil {
		s.st.Cursors = map[string]string{}
	}
	s.st.Cursors[name] = value
	return s.saveLocked()
}

// Seen reports whether a message id was handled already.
func (s *StateStore) Seen(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.seen[id]
	return ok
}

// MarkSeen records handled message ids.
func (s *StateStore) MarkSeen(ids ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, id := range ids {
		if _, ok := s.seen[id]; ok || id == "" {
			continue
		}
		s.seen[id] = struct{}{}
		s.st.Seen = append(s.st.Seen, id)
		changed = true
	}
	if !changed {
		return nil
	}
	if n := len(s.st.Seen) - stateSeenKeep; n > 0 {
		for _, id := range s.st.Seen[:n] {
			delete(s.seen, id)
		}
		s.st.Seen = slices.Clone(s.st.Seen[n:])
	}
	return s.saveLocked()
}

// Owners lists the paired owner ids.
func (s *StateStore) Owners() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.st.Owners)
}

// IsOwner reports whether id was paired.
func (s *StateStore) IsOwner(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return id != "" && slices.Contains(s.st.Owners, id)
}

// AddOwner pairs id. It reports an error, and does not pair, when the owner
// cannot be saved.
func (s *StateStore) AddOwner(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("owner id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Contains(s.st.Owners, id) {
		return nil
	}
	s.st.Owners = append(s.st.Owners, id)
	if err := s.saveLocked(); err != nil {
		s.st.Owners = s.st.Owners[:len(s.st.Owners)-1]
		return err
	}
	return nil
}

// RemoveOwner unpairs id.
func (s *StateStore) RemoveOwner(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.st.Owners)
	s.st.Owners = slices.DeleteFunc(s.st.Owners, func(o string) bool { return o == id })
	if len(s.st.Owners) == n {
		return nil
	}
	return s.saveLocked()
}

// Meta returns a small channel-specific value (a context token, a group's
// inviter).
func (s *StateStore) Meta(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Meta[key]
}

// SetMeta stores a channel-specific value; "" removes it.
func (s *StateStore) SetMeta(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Meta[key] == value {
		return nil
	}
	if value == "" {
		delete(s.st.Meta, key)
	} else {
		if s.st.Meta == nil {
			s.st.Meta = map[string]string{}
		}
		s.st.Meta[key] = value
	}
	return s.saveLocked()
}

// reset forgets cursors and metadata (a new login), keeping nothing.
func (s *StateStore) reset() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st = persistedState{Version: stateVersion}
	clear(s.seen)
	return s.saveLocked()
}

func (s *StateStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	st := s.st
	st.Cursors, st.Meta = maps.Clone(st.Cursors), maps.Clone(st.Meta)
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, raw)
}

// writeFileAtomic replaces path with data: a synced 0600 temp file in the
// same folder, renamed over it.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*") // created 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// orderedCommitter turns out-of-order completions into an in-order cursor:
// a cursor is committed once everything begun before it is done as well.
type orderedCommitter struct {
	commit func(cursor string)

	mu      sync.Mutex
	slots   []*commitSlot
	retired bool
}

// Retire ends the line: what finishes from now on moves no cursor. It is for
// when the cursor's meaning changes (another account, a renumbered mailbox).
func (c *orderedCommitter) Retire() {
	c.mu.Lock()
	c.retired = true
	c.mu.Unlock()
}

type commitSlot struct {
	cursor string
	done   bool
}

// Begin reserves the next place in line. The returned func reports the
// outcome: false (the process is stopping) leaves the cursor where it is, so
// the message comes again.
func (c *orderedCommitter) Begin(cursor string) func(handled bool) {
	sl := &commitSlot{cursor: cursor}
	c.mu.Lock()
	c.slots = append(c.slots, sl)
	c.mu.Unlock()
	return func(handled bool) {
		if !handled {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		sl.done = true
		last := ""
		for len(c.slots) > 0 && c.slots[0].done {
			if c.slots[0].cursor != "" {
				last = c.slots[0].cursor
			}
			c.slots = c.slots[1:]
		}
		if last != "" && !c.retired {
			c.commit(last) // under mu: commits stay in order
		}
	}
}

// Pending is how many reservations are open.
func (c *orderedCommitter) Pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.slots)
}
