package modules

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	MaxUnpackedBytes = 128 << 20
	MaxArchiveBytes  = MaxUnpackedBytes + 4<<20
	MaxModuleFiles   = 1000
)

type Installer struct {
	modulesDir, dataRoot, hostVersion string
	builtinIDs                        map[string]bool
	state                             *StateStore
}

func NewInstaller(modulesDir, dataRoot, hostVersion string, builtinIDs map[string]bool, state *StateStore) *Installer {
	if state == nil {
		state = NewStateStore(modulesDir)
	}
	return &Installer{modulesDir, dataRoot, hostVersion, maps.Clone(builtinIDs), state}
}

type InstallOptions struct {
	ExpectedSHA256  string
	ExpectedID      string
	ExpectedVersion string
	SourceKind      string
	SourceURL       string
	TrustLevel      string
	Signature       string
	Publisher       string
	InitialGrant    *ModuleGrant
	PendingRestart  bool
}

type InstalledModule struct {
	Manifest ManifestV2
	Record   InstalledRecord
	Dir      string
}

type currentVersion struct {
	Version        string    `json:"version"`
	InstalledAt    time.Time `json:"installed_at"`
	ManifestSHA256 string    `json:"manifest_sha256"`
}

type releaseInfo struct {
	currentVersion
	SourceKind string `json:"source_kind"`
	SourceURL  string `json:"source_url,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
	TrustLevel string `json:"trust_level,omitempty"`
	Signature  string `json:"signature,omitempty"`
	Publisher  string `json:"publisher,omitempty"`
}

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func (i *Installer) stage() (string, error) {
	if i.modulesDir == "" {
		return "", fmt.Errorf("empty modules directory")
	}
	base := filepath.Join(i.modulesDir, ".staging")
	if err := ensureDir(base); err != nil {
		return "", err
	}
	return os.MkdirTemp(base, "install-*")
}

// Extract from the exact byte stream that was hashed, even if the original
// archive is replaced or modified during installation.
func (i *Installer) InstallFromArchive(archivePath string, opts InstallOptions) (InstalledRecord, error) {
	var zero InstalledRecord
	switch strings.ToLower(filepath.Ext(archivePath)) {
	case ".zip", ".almod":
	default:
		return zero, fmt.Errorf("expected .zip or .almod")
	}
	if err := checkRegular(archivePath); err != nil {
		return zero, err
	}
	src, err := os.Open(archivePath)
	if err != nil {
		return zero, err
	}
	defer src.Close()
	if opts.SourceKind == "" {
		opts.SourceKind = SourceLocalZip
	}
	if opts.SourceURL == "" {
		opts.SourceURL = archivePath
	}
	return i.installArchive(context.Background(), src, 0, opts)
}

// Local archives and marketplace downloads share the same bounded stream,
// checksum and extraction path. The temporary file is never reopened by name.
func (i *Installer) installArchive(ctx context.Context, src io.Reader, expectedSize int64, opts InstallOptions) (InstalledRecord, error) {
	var zero InstalledRecord
	tmp, err := i.stage()
	if err != nil {
		return zero, err
	}
	defer os.RemoveAll(tmp)
	f, err := os.CreateTemp(tmp, "archive-*")
	if err != nil {
		return zero, err
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(src, MaxArchiveBytes+1))
	if err != nil {
		return zero, err
	}
	if n > MaxArchiveBytes || (expectedSize > 0 && n != expectedSize) {
		return zero, fmt.Errorf("invalid archive size")
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	if opts.ExpectedSHA256 != "" && !strings.EqualFold(opts.ExpectedSHA256, sum) {
		return zero, fmt.Errorf("archive SHA256 mismatch")
	}
	z, err := zip.NewReader(f, n)
	if err != nil {
		return zero, err
	}
	dest := filepath.Join(tmp, "package")
	pkg := packageWriter{root: dest}
	for _, file := range z.File {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		name := strings.TrimSuffix(file.Name, "/")
		if err := pkg.add(name, file.Mode(), file.UncompressedSize64, file.Open); err != nil {
			return zero, fmt.Errorf("zip entry %q: %w", name, err)
		}
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		return zero, err
	}
	if len(entries) == 1 && entries[0].IsDir() {
		dest = filepath.Join(dest, entries[0].Name())
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	return i.install(dest, sum, opts)
}

func (i *Installer) InstallFromDir(srcDir string, opts InstallOptions) (InstalledRecord, error) {
	var zero InstalledRecord
	if opts.ExpectedSHA256 != "" {
		return zero, fmt.Errorf("archive SHA256 requires an archive")
	}
	if srcDir == "" {
		return zero, fmt.Errorf("empty module source")
	}
	srcDir = filepath.Clean(srcDir)
	if err := checkDir(srcDir); err != nil {
		return zero, err
	}
	root, err := os.OpenRoot(srcDir)
	if err != nil {
		return zero, err
	}
	defer root.Close()
	tmp, err := i.stage()
	if err != nil {
		return zero, err
	}
	defer os.RemoveAll(tmp)
	staging, err := os.Stat(tmp)
	if err != nil {
		return zero, err
	}
	pkg := packageWriter{root: filepath.Join(tmp, "package")}
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		if os.SameFile(st, staging) {
			return fmt.Errorf("source directory contains installation staging area")
		}
		return pkg.add(name, st.Mode(), uint64(st.Size()), func() (io.ReadCloser, error) { return root.Open(filepath.FromSlash(name)) })
	})
	if err != nil {
		return zero, err
	}
	if opts.SourceKind == "" {
		opts.SourceKind = SourceLocalDir
	}
	if opts.SourceURL == "" {
		opts.SourceURL = srcDir
	}
	return i.install(pkg.root, "", opts)
}

// The destination is a new private directory. No link or special file is ever
// created, and exclusive creation also catches case-insensitive collisions.
type packageWriter struct {
	root        string
	files, dirs int
	bytes       int64
}

func (w *packageWriter) add(name string, mode fs.FileMode, size uint64, open func() (io.ReadCloser, error)) error {
	if !safePath(name) || (mode.Type() != 0 && mode.Type() != fs.ModeDir) {
		return fmt.Errorf("unsafe module entry %q (%s)", name, mode)
	}
	if name == "__MACOSX" || strings.HasPrefix(name, "__MACOSX/") {
		return nil
	}
	dst := filepath.Join(w.root, filepath.FromSlash(name))
	if mode.IsDir() {
		w.dirs++
		if w.dirs > MaxModuleFiles {
			return fmt.Errorf("too many module directories")
		}
		return os.MkdirAll(dst, 0700)
	}
	w.files++
	if w.files > MaxModuleFiles {
		return fmt.Errorf("too many module files")
	}
	if size > MaxUnpackedBytes || size > uint64(MaxUnpackedBytes-w.bytes) {
		return fmt.Errorf("unpacked size limit exceeded")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	src, err := open()
	if err != nil {
		return err
	}
	defer src.Close()
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600|mode.Perm()&0100)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(src, int64(size)+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if uint64(n) != size {
		return fmt.Errorf("unexpected size for %q", name)
	}
	w.bytes += n
	return nil
}

func (i *Installer) manifest(dir string) (ManifestV2, string, error) {
	var zero ManifestV2
	raw, err := readRegular(filepath.Join(dir, "module.json"))
	if err != nil {
		return zero, "", err
	}
	m, err := ParseManifest(raw)
	if err != nil {
		return zero, "", err
	}
	if err = ValidateManifest(m, i.builtinIDs); err != nil {
		return zero, "", err
	}
	if !HostVersionSatisfies(i.hostVersion, m.MinHostVersion) {
		return zero, "", fmt.Errorf("%s needs host %s or newer", m.ID, m.MinHostVersion)
	}
	if m.SchemaVersion == 1 && m.SkillMarkdown == "" && (m.Skill.Entry == "" || m.Skill.Entry == "SKILL.md") {
		b, err := readRegular(filepath.Join(dir, "SKILL.md"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return zero, "", err
		}
		if len(b) > 0 {
			m.Skill.Entry = "SKILL.md"
			m.SkillMarkdown = strings.TrimSpace(string(b))
			if m.Skill.Name == "" {
				m.Skill.Name = m.ID
			}
		}
	}
	return m, digest(raw), nil
}

// Version directories are immutable. Only current.json selects the active
// version. Keep provenance outside the untrusted package for later rollback.
func (i *Installer) install(dir, sum string, opts InstallOptions) (InstalledRecord, error) {
	var zero InstalledRecord
	m, hash, err := i.manifest(dir)
	if err != nil {
		return zero, err
	}
	if (opts.ExpectedID != "" && m.ID != opts.ExpectedID) || (opts.ExpectedVersion != "" && m.Version != opts.ExpectedVersion) {
		return zero, fmt.Errorf("package identity mismatch: got %s@%s", m.ID, m.Version)
	}
	switch opts.SourceKind {
	case SourceLocalZip, SourceLocalDir, SourceMarketplace:
	default:
		return zero, fmt.Errorf("invalid source kind %q", opts.SourceKind)
	}
	if g := opts.InitialGrant; g != nil && g.ModuleID != "" && g.ModuleID != m.ID {
		return zero, fmt.Errorf("grant module mismatch")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	records, err := readMap[InstalledRecord](i.state.installedPath())
	if err != nil {
		return zero, err
	}
	now := time.Now().UTC()
	r, exists := records[m.ID]
	if !exists {
		r = InstalledRecord{ID: m.ID, Enabled: true, InstalledAt: now}
	}
	base := filepath.Join(i.modulesDir, m.ID)
	versions := filepath.Join(base, "versions")
	for _, d := range []string{base, versions, filepath.Join(base, ".releases")} {
		if err := ensureDir(d); err != nil {
			return zero, err
		}
	}
	dst := filepath.Join(versions, m.Version)
	if _, err = os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		return zero, fmt.Errorf("cannot install over existing version %s", m.Version)
	}
	if err = os.Rename(dir, dst); err != nil {
		return zero, err
	}
	info := releaseInfo{
		currentVersion: currentVersion{m.Version, now, hash},
		SourceKind:     opts.SourceKind,
		SourceURL:      opts.SourceURL,
		SHA256:         sum,
		TrustLevel:     opts.TrustLevel,
		Signature:      opts.Signature,
		Publisher:      opts.Publisher,
	}
	meta := releasePath(base, m.Version)
	if err = writeJSON(meta, info); err != nil {
		return zero, errors.Join(err, os.RemoveAll(dst))
	}
	var current *currentVersion
	if opts.PendingRestart && exists && r.Version != "" {
		r.PendingVersion = m.Version
		r.PendingRestart = true
		r.UpdatedAt = now
	} else {
		r.activate(info)
		current = &info.currentVersion
	}
	records[m.ID] = r
	var grant *ModuleGrant
	if !exists && opts.InitialGrant != nil {
		g := *opts.InitialGrant
		g.ModuleID = m.ID
		if g.ApprovedAt.IsZero() {
			g.ApprovedAt = now
		}
		grant = &g
	}
	if err = i.commit(m.ID, records, grant, current); err != nil {
		return zero, errors.Join(err, os.Remove(meta), os.RemoveAll(dst))
	}
	return r, nil
}

func releasePath(base, v string) string { return filepath.Join(base, ".releases", v+".json") }

func (r *InstalledRecord) activate(info releaseInfo) {
	r.Version = info.Version
	r.SourceKind = info.SourceKind
	r.SourceURL = info.SourceURL
	r.SHA256 = info.SHA256
	r.TrustLevel = info.TrustLevel
	r.Signature = info.Signature
	r.Publisher = info.Publisher
	r.PendingVersion = ""
	r.PendingRestart = false
	r.UpdatedAt = time.Now().UTC()
}

// Publish current.json last. On a write error restore any registry files
// already replaced before releasing registryMu.
func (i *Installer) commit(id string, records map[string]InstalledRecord, grant *ModuleGrant, current *currentVersion) (err error) {
	type change struct {
		path  string
		value any
	}
	changes := []change{{i.state.installedPath(), records}}
	if _, keep := records[id]; !keep || grant != nil {
		grants, e := readMap[ModuleGrant](i.state.grantsPath())
		if e != nil {
			return e
		}
		if !keep {
			delete(grants, id)
		} else {
			grants[id] = *grant
		}
		changes = append(changes, change{i.state.grantsPath(), grants})
	}
	if current != nil {
		changes = append(changes, change{filepath.Join(i.modulesDir, id, "current.json"), current})
	}
	for _, c := range changes {
		old, e := readRegular(c.path)
		missing := errors.Is(e, os.ErrNotExist)
		if e != nil && !missing {
			return e
		}
		if err = writeJSON(c.path, c.value); err != nil {
			return err
		}
		defer func() {
			if err == nil {
				return
			}
			if missing {
				err = errors.Join(err, os.Remove(c.path))
			} else {
				err = errors.Join(err, atomicWrite(c.path, old))
			}
		}()
	}
	return nil
}

// LoadInstalled returns usable modules even when another module is corrupt.
// Unmanaged legacy directories are enabled by default.
func (i *Installer) LoadInstalled() ([]InstalledModule, error) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	entries, err := os.ReadDir(i.modulesDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	records, err := readMap[InstalledRecord](i.state.installedPath())
	if err != nil {
		return nil, err
	}
	var result []InstalledModule
	var errs []error
	for _, ent := range entries {
		id := ent.Name()
		if !ent.IsDir() || checkID(id, i.builtinIDs) != nil {
			continue
		}
		base := filepath.Join(i.modulesDir, id)
		dir := base
		var cur currentVersion
		err := readJSON(filepath.Join(base, "current.json"), &cur)
		switch {
		case err == nil:
			dir, err = versionDir(base, cur.Version)
		case errors.Is(err, os.ErrNotExist):
			_, err = os.Lstat(filepath.Join(dir, "module.json"))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		m, hash, err := i.manifest(dir)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		if m.ID != id || (dir != base && (cur.Version != m.Version || (cur.ManifestSHA256 != "" && hash != cur.ManifestSHA256))) {
			errs = append(errs, fmt.Errorf("manifest mismatch for %s", id))
			continue
		}
		r, ok := records[id]
		if !ok {
			r = InstalledRecord{ID: id, Enabled: true, InstalledAt: cur.InstalledAt, SourceKind: SourceLocalDir}
		}
		r.Version = m.Version
		result = append(result, InstalledModule{m, r, dir})
	}
	return result, errors.Join(errs...)
}

func versionDir(base, version string) (string, error) {
	if !validVersionDir(version) {
		return "", fmt.Errorf("invalid version %q", version)
	}
	versions := filepath.Join(base, "versions")
	dir := filepath.Join(versions, version)
	for _, d := range []string{base, versions, dir} {
		if err := checkDir(d); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// RetainedVersions returns all validated on-disk release versions retained for
// modID, sorted newest first so callers can offer one-click rollback.
func (i *Installer) RetainedVersions(modID string) ([]string, error) {
	if err := checkID(modID, i.builtinIDs); err != nil {
		return nil, err
	}
	registryMu.RLock()
	defer registryMu.RUnlock()
	base := filepath.Join(i.modulesDir, modID)
	entries, err := os.ReadDir(filepath.Join(base, "versions"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ent := range entries {
		ver := ent.Name()
		if !ent.IsDir() || !validVersionDir(ver) {
			continue
		}
		dir, err := versionDir(base, ver)
		if err != nil {
			continue
		}
		m, hash, err := i.manifest(dir)
		if err != nil || m.ID != modID || m.Version != ver {
			continue
		}
		var info releaseInfo
		if err := readJSON(releasePath(base, ver), &info); err != nil || info.Version != ver || info.ManifestSHA256 != hash {
			continue
		}
		out = append(out, ver)
	}
	slices.SortFunc(out, func(a, b string) int {
		if d, ok := compareVersions(b, a); ok {
			return d
		}
		return strings.Compare(b, a)
	})
	return out, nil
}

// Rollback revalidates the retained release before changing the active pointer.
func (i *Installer) Rollback(id, version string) (InstalledRecord, error) {
	registryMu.Lock()
	defer registryMu.Unlock()
	records, err := readMap[InstalledRecord](i.state.installedPath())
	if err != nil {
		return InstalledRecord{}, err
	}
	return i.activate(records, id, version)
}

func (i *Installer) activate(records map[string]InstalledRecord, id, version string) (InstalledRecord, error) {
	var zero InstalledRecord
	if err := checkID(id, i.builtinIDs); err != nil {
		return zero, err
	}
	r, ok := records[id]
	if !ok {
		return zero, os.ErrNotExist
	}
	base := filepath.Join(i.modulesDir, id)
	dir, err := versionDir(base, version)
	if err != nil {
		return zero, err
	}
	m, hash, err := i.manifest(dir)
	if err != nil {
		return zero, err
	}
	var info releaseInfo
	if err = readJSON(releasePath(base, version), &info); err != nil {
		return zero, err
	}
	if m.ID != id || m.Version != version || info.Version != version || info.ManifestSHA256 != hash {
		return zero, fmt.Errorf("release manifest mismatch for %s@%s", id, version)
	}
	r.activate(info)
	old := records[id]
	records[id] = r
	if err = i.commit(id, records, nil, &info.currentVersion); err != nil {
		records[id] = old
		return zero, err
	}
	return r, nil
}

func (i *Installer) ActivatePending() (int, error) {
	registryMu.Lock()
	defer registryMu.Unlock()
	records, err := readMap[InstalledRecord](i.state.installedPath())
	if err != nil {
		return 0, err
	}
	count := 0
	var errs []error
	for id, r := range records {
		if r.PendingVersion == "" || i.builtinIDs[id] {
			continue
		}
		if _, err := i.activate(records, id, r.PendingVersion); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		count++
	}
	return count, errors.Join(errs...)
}

func (i *Installer) Uninstall(modID string, purgeData bool) error {
	if err := checkID(modID, i.builtinIDs); err != nil {
		return err
	}
	if purgeData && i.dataRoot == "" {
		return fmt.Errorf("empty module data root")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	records, err := readMap[InstalledRecord](i.state.installedPath())
	if err != nil {
		return err
	}
	tmp, err := i.stage()
	if err != nil {
		return err
	}
	base := filepath.Join(i.modulesDir, modID)
	backup := filepath.Join(tmp, "removed")
	err = os.Rename(base, backup)
	moved := err == nil
	if !moved && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(err, os.Remove(tmp))
	}
	delete(records, modID)
	if err = i.commit(modID, records, nil, nil); err != nil {
		if moved {
			if restore := os.Rename(backup, base); restore != nil {
				return errors.Join(err, restore)
			}
		}
		return errors.Join(err, os.Remove(tmp))
	}
	err = os.RemoveAll(tmp)
	if purgeData {
		kvMu.Lock()
		defer kvMu.Unlock()
		err = errors.Join(err, os.RemoveAll(filepath.Join(i.dataRoot, modID)))
	}
	return err
}
