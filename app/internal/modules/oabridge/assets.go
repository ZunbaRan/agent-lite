// Package oabridge implements Agent Lite's zero-Node, pure-Go Design & Office
// Studio runtime compatible with Open Artifacts static editors (Apache-2.0)
// and Agent Lite's clean-room Verify side-by-side acceptance viewer.
package oabridge

import (
	"archive/zip"
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentlite/internal/modules"
)

//go:embed assets/assets.zip
var embeddedAssetsZip []byte

//go:embed builtin_module/*
var embeddedBuiltinModuleFS embed.FS

const (
	BuiltinModuleID      = "artifact-studio"
	BuiltinModuleVersion = "1.0.0"
)

type assetArchive struct {
	once  sync.Once
	err   error
	files map[string]*zip.File
	wasm  []byte
	cores []byte
}

var globalAssets assetArchive

func (a *assetArchive) init() error {
	a.once.Do(func() {
		zr, err := zip.NewReader(bytes.NewReader(embeddedAssetsZip), int64(len(embeddedAssetsZip)))
		if err != nil {
			a.err = fmt.Errorf("open embedded studio assets.zip: %w", err)
			return
		}
		a.files = make(map[string]*zip.File, len(zr.File))
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			clean := path.Clean(strings.TrimPrefix(f.Name, "./"))
			a.files[clean] = f
			if a.wasm == nil && strings.HasPrefix(clean, "editors/sheets/assets/open_artifacts_sheets_bg") && strings.HasSuffix(clean, ".wasm") {
				data, rerr := readZipEntry(f)
				if rerr != nil {
					a.err = rerr
					return
				}
				a.wasm = data
			}
		}
		if cf, ok := a.files["oa_cores.bundle.js"]; ok {
			data, rerr := readZipEntry(cf)
			if rerr != nil {
				a.err = rerr
				return
			}
			a.cores = data
		} else {
			a.err = errors.New("missing oa_cores.bundle.js in embedded studio assets.zip")
		}
	})
	return a.err
}

func readZipEntry(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// ReadEmbeddedAsset reads one static file from the embedded studio zip archive.
func ReadEmbeddedAsset(rel string) ([]byte, bool) {
	if err := globalAssets.init(); err != nil {
		return nil, false
	}
	clean := path.Clean(strings.TrimPrefix(rel, "/"))
	if clean == "." || strings.HasPrefix(clean, "..") {
		return nil, false
	}
	f, ok := globalAssets.files[clean]
	if !ok {
		return nil, false
	}
	data, err := readZipEntry(f)
	if err != nil {
		return nil, false
	}
	return data, true
}

func sheetsWasmBytes() ([]byte, error) {
	if err := globalAssets.init(); err != nil {
		return nil, err
	}
	if len(globalAssets.wasm) == 0 {
		return nil, errors.New("open_artifacts_sheets_bg.wasm not found in embedded assets")
	}
	return globalAssets.wasm, nil
}

func coresBundleBytes() ([]byte, error) {
	if err := globalAssets.init(); err != nil {
		return nil, err
	}
	return globalAssets.cores, nil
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
