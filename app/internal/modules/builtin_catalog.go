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

// OfficialMarketplaceURL is the primary GitHub Releases CDN index URL (immune to
// raw.githubusercontent.com binary size limits and rate throttling).
const OfficialMarketplaceURL = "https://github.com/ZunbaRan/agent-lite/releases/latest/download/marketplace-index.json"

// OfficialMarketplaceFallbackURL is the secondary GitHub Raw static mirror when
// a repository has not uploaded a release asset yet.
const OfficialMarketplaceFallbackURL = "https://raw.githubusercontent.com/ZunbaRan/agent-lite/main/marketplace/index.json"

// IsOfficialMarketplaceURL reports whether location matches one of the built-in
// official Agent Lite marketplace endpoints.
func IsOfficialMarketplaceURL(location string) bool {
	u := strings.TrimSpace(location)
	return u == OfficialMarketplaceURL || u == OfficialMarketplaceFallbackURL
}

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
