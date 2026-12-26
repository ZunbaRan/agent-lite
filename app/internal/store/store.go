// Package store keeps the app's data as plain JSON files under one
// directory. Writes go to a temp file that is then renamed over the real
// one, so a crash never leaves a half-written file.
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Dir is a data directory.
type Dir struct {
	path string
	mu   sync.Mutex
}

// Open returns the store at path, creating it.
func Open(path string) (*Dir, error) {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, err
	}
	return &Dir{path: path}, nil
}

// Path is the directory itself.
func (d *Dir) Path() string { return d.path }

// Load reads name into v. A missing file leaves v as it is.
func (d *Dir) Load(name string, v any) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, err := os.ReadFile(filepath.Join(d.path, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// Save writes v to name atomically.
func (d *Dir) Save(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return WriteAtomic(filepath.Join(d.path, name), b)
}

// WriteAtomic writes b to path through a temp file in the same directory.
func WriteAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// Sub returns a subdirectory path, created.
func (d *Dir) Sub(name string) (string, error) {
	p := filepath.Join(d.path, name)
	return p, os.MkdirAll(p, 0o700)
}

// PreserveCorrupt keeps a byte-for-byte copy of a file that failed to read or
// parse, next to it as <path>.corrupt-<UTC time>-<content hash>, and returns
// the copy's path. The original is left untouched. A file that stays corrupt
// is preserved once: if a copy with the same content already exists, its path
// is returned instead of writing another one on every failed load.
func PreserveCorrupt(path string, at time.Time) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	tag := "-" + hex.EncodeToString(sum[:8])
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	prefix := base + ".corrupt-"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		name := e.Name()
		if e.Type().IsRegular() && strings.HasPrefix(name, prefix) && strings.HasSuffix(name, tag) {
			return filepath.Join(dir, name), nil
		}
	}
	dst := path + ".corrupt-" + at.UTC().Format("20060102T150405.000000000Z") + tag
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		os.Remove(dst)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(dst)
		return "", err
	}
	return dst, nil
}
