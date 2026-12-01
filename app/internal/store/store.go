// Package store keeps the app's data as plain JSON files under one
// directory. Writes go to a temp file that is then renamed over the real
// one, so a crash never leaves a half-written file.
package store

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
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
