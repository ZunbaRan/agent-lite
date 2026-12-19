package modules

import (
	"embed"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"agentlite/internal/store"
)

// OfficialMarketplaceURL is the default public GitHub static index URL.
const OfficialMarketplaceURL = "https://raw.githubusercontent.com/ZunbaRan/agent-lite/main/marketplace/index.json"

//go:embed embedded_catalog/*
var embeddedCatalogFS embed.FS

// MaterializeEmbeddedCatalog writes the built-in offline/intranet marketplace
// mirror into <modulesDir>/.builtin-catalog/ and returns its local file:// index URL.
func MaterializeEmbeddedCatalog(modulesDir string) (string, error) {
	baseDir := strings.TrimSpace(modulesDir)
	if baseDir == "" {
		baseDir = filepath.Join(os.TempDir(), "agent-lite-builtin-catalog")
	} else {
		baseDir = filepath.Join(baseDir, ".builtin-catalog")
	}
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return "", err
	}
	entries, err := fs.ReadDir(embeddedCatalogFS, "embedded_catalog")
	if err != nil {
		return "", err
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		raw, rerr := embeddedCatalogFS.ReadFile("embedded_catalog/" + ent.Name())
		if rerr != nil {
			return "", rerr
		}
		dst := filepath.Join(baseDir, ent.Name())
		if err := store.WriteAtomic(dst, raw); err != nil {
			return "", err
		}
	}
	indexPath := filepath.ToSlash(filepath.Join(baseDir, "index.json"))
	if !strings.HasPrefix(indexPath, "/") {
		indexPath = "/" + indexPath
	}
	return (&url.URL{Scheme: "file", Path: indexPath}).String(), nil
}
