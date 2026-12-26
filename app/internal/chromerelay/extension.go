package chromerelay

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

//go:embed extension
var extensionFS embed.FS

const extensionName = "Agent Lite Relay"

// ExportExtension writes the unpacked extension to destDir, for "Load unpacked"
// on chrome://extensions. Chrome derives the extension's ID from this path, so
// exporting to the same place again keeps the pairing. A directory with other
// contents is refused.
func ExportExtension(destDir string) error {
	if !filepath.IsAbs(destDir) {
		return errors.New("chromerelay: destination must be an absolute path")
	}
	entries, err := os.ReadDir(destDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("chromerelay: export: %w", err)
	}
	if len(entries) > 0 && !holdsExtension(destDir) {
		return fmt.Errorf("chromerelay: %s is not empty and is not an exported extension", destDir)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("chromerelay: export: %w", err)
	}
	files, err := fs.Sub(extensionFS, "extension")
	if err != nil {
		return err
	}
	return fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		dest := filepath.Join(destDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0o644)
	})
}

func holdsExtension(dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return false
	}
	var m struct {
		Name string `json:"name"`
	}
	return json.Unmarshal(raw, &m) == nil && m.Name == extensionName
}

// ExtensionDir is where the extension is exported when nobody names a place:
// Config.ExtensionDir, or a folder next to the saved pairing, or "".
func (h *Hub) ExtensionDir() string {
	switch {
	case h.cfg.ExtensionDir != "":
		return h.cfg.ExtensionDir
	case h.cfg.StatePath != "":
		return filepath.Join(filepath.Dir(h.cfg.StatePath), "chrome-extension")
	}
	return ""
}
