// Package oabridge implements Agent Lite's 100% self-owned, zero-Node, pure-Go
// (`CGO_ENABLED=0`) Design & Office Collaborative Studio runtime across 8 Studio
// project types: `docs`, `design`, `design-system`, `slides`, `sheets`,
// `whiteboard`, `canvas` (Velvet Infinite Canvas), and `verify`.
package oabridge

import (
	"embed"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"agentlite/internal/modules"
	"agentlite/internal/modules/oabridge/canvascore"
	"agentlite/internal/modules/oabridge/designcore"
	"agentlite/internal/modules/oabridge/docscore"
	"agentlite/internal/modules/oabridge/dscore"
	"agentlite/internal/modules/oabridge/sheetscore"
	"agentlite/internal/modules/oabridge/slidescore"
	"agentlite/internal/modules/oabridge/wbcore"
)

//go:embed verify_ui/index.html
var embeddedVerifyHTML string

//go:embed builtin_module/*
var embeddedBuiltinModuleFS embed.FS

const (
	BuiltinModuleID      = "artifact-studio"
	BuiltinModuleVersion = "2.2.0"
)

// EditorHTMLForType returns the self-owned single-file Chinese 4-skin Web editor
// HTML for one of the 8 Studio artifact types.
func EditorHTMLForType(artType string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(artType)) {
	case TypeDocs:
		return docscore.EditorHTML(), true
	case TypeSheets:
		return sheetscore.EditorHTML(), true
	case TypeWhiteboard:
		return wbcore.EditorHTML(), true
	case TypeCanvas:
		return canvascore.EditorHTML(), true
	case TypeDesign:
		return designcore.EditorHTML(), true
	case TypeSlides:
		return slidescore.EditorHTML(), true
	case TypeDesignSystem:
		return dscore.EditorHTML(), true
	case TypeVerify:
		return embeddedVerifyHTML, true
	default:
		return "", false
	}
}

// BuiltinModuleFiles returns the embedded module.json, SKILL.md, LICENSE, and NOTICE.
func BuiltinModuleFiles() (map[string][]byte, error) {
	entries, err := embeddedBuiltinModuleFS.ReadDir("builtin_module")
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		b, err := embeddedBuiltinModuleFS.ReadFile(path.Join("builtin_module", entry.Name()))
		if err != nil {
			return nil, err
		}
		out[entry.Name()] = b
	}
	return out, nil
}

// EnsureBuiltinModuleInstalled pre-installs `artifact-studio` into `modulesDir`
// through Agent Lite's verified Installer if not yet installed (or upgrades its
// files when a newer built-in version ships), preserving user enable/disable choice.
func EnsureBuiltinModuleInstalled(modulesDir, dataRoot, hostVersion string) error {
	if strings.TrimSpace(modulesDir) == "" {
		return nil
	}
	state := modules.NewStateStore(modulesDir)
	existing, found, err := state.GetInstalled(BuiltinModuleID)
	if err == nil && found && existing.Version == BuiltinModuleVersion {
		return nil
	}
	files, err := BuiltinModuleFiles()
	if err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp("", "agentlite-artifact-studio-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(tmpDir, name), content, 0o644); err != nil {
			return err
		}
	}
	if strings.TrimSpace(dataRoot) == "" {
		dataRoot = filepath.Dir(modulesDir)
	}
	installer := modules.NewInstaller(modulesDir, dataRoot, hostVersion, nil, state)
	rec, err := installer.InstallFromDir(tmpDir, modules.InstallOptions{
		ExpectedID:      BuiltinModuleID,
		ExpectedVersion: BuiltinModuleVersion,
		SourceKind:      modules.SourceMarketplace,
		SourceURL:       "builtin://artifact-studio",
		InitialGrant: &modules.ModuleGrant{
			ModuleID:           BuiltinModuleID,
			GrantedPermissions: []string{"llm", "project_read", "project_write", "lan"},
			LLMTiers:           []string{"fast", "default", "quality"},
			ApprovedAt:         time.Now().UTC(),
		},
	})
	if err != nil {
		return err
	}
	if found && !existing.Enabled {
		rec.Enabled = false
		_ = state.SetInstalled(rec)
	}
	return nil
}
