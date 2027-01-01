package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"agentlite/internal/memory"
)

// LocalHooks connects Local to device state owned by other packages (personal
// todos in internal/apps, console_biz.json in the shell, the signed-in
// identity). Every hook is optional; a nil hook means "nothing there".
type LocalHooks struct {
	// Me returns the current identity. Default: {Handle: "me"}.
	Me func() Member
	// BizScope returns the device-local scope console_biz.json holds for a project.
	BizScope func(projectID string) string
	// Todos returns the personal todos linked to the project.
	Todos func(projectID string) ([]Todo, error)
	// ApplyTodoOp applies one change to the personal todo list.
	ApplyTodoOp func(projectID string, op TodoOp) (Todo, error)
	// Biz returns the project's business slot data.
	Biz func(projectID string) (BizData, error)
	// ApplyBizOp applies one change to the business slot data and returns the result.
	ApplyBizOp func(projectID string, op BizOp) (BizData, error)
}

// Local serves projects that live on this machine by wrapping *memory.Store.
// The embedded backend is the store itself, so every v0.10.1 project method
// behaves exactly as before, overlay included.
//
// The file-level writes added here (PutFile, DeleteFile, PutRules, PutLinks,
// PutModuleData) refuse a Team Project replica with ErrOffline: a replica is a
// cache, and only the server may change it.
type Local struct {
	memory.ProjectBackend
	mem   *memory.Store
	hooks LocalHooks
	mu    sync.Mutex // serializes this store's check-then-write file operations
}

var _ Store = (*Local)(nil)

// NewLocal wraps mem. hooks may be the zero value.
func NewLocal(mem *memory.Store, hooks LocalHooks) *Local {
	return &Local{ProjectBackend: mem, mem: mem, hooks: hooks}
}

func (l *Local) me() Member {
	var m Member
	if l.hooks.Me != nil {
		m = l.hooks.Me()
	}
	if strings.TrimSpace(m.Handle) == "" {
		m.Handle = "me"
	}
	if m.Role == "" {
		m.Role = RoleOwner
	}
	return m
}

func (l *Local) bizScope(id string) string {
	if l.hooks.BizScope == nil {
		return ""
	}
	return l.hooks.BizScope(id)
}

func (l *Local) infoFor(meta memory.ProjectMeta) Info {
	scope, published := EffectiveScope(meta, l.bizScope(meta.ID))
	role := RoleOwner
	if meta.Origin != nil {
		// The replica records the caller's role at last sync; unknown means least privilege.
		role = RoleViewer
		if r, ok := ParseRole(meta.Origin.Role); ok {
			role = r
		}
	}
	me := l.me()
	me.Role = role
	inf := Info{
		ProjectMeta: meta,
		EffScope:    scope,
		Published:   published,
		MyRole:      role,
		Me:          me,
		Members:     []Member{me},
		PrefixRev:   CurrentPrefixRev(meta.Dir),
	}
	if meta.Origin != nil {
		inf.ChangeSeq = meta.Origin.Seq
	}
	return inf
}

// Info returns one project's view.
func (l *Local) Info(_ context.Context, id string) (Info, error) {
	meta, err := l.mem.GetProject(id)
	if err != nil {
		return Info{}, err
	}
	return l.infoFor(meta), nil
}

// List returns every project in the workspace.
func (l *Local) List(_ context.Context, includeArchived bool) ([]Info, error) {
	metas := l.mem.ListProjects(includeArchived)
	out := make([]Info, 0, len(metas))
	for _, m := range metas {
		out = append(out, l.infoFor(m))
	}
	return out, nil
}

// Create makes a new local project. A "shared" scope here is a Team Draft: it
// stays on this machine until it is published.
func (l *Local) Create(_ context.Context, in CreateInput) (Info, error) {
	scope := Scope(strings.ToLower(strings.TrimSpace(string(in.Scope))))
	switch scope {
	case "", ScopePersonal, ScopeIsolated, ScopeShared:
	default:
		return Info{}, fmt.Errorf("invalid project scope %q", in.Scope)
	}
	slug := memory.SanitizeSlug(in.ID)
	if slug == "" {
		slug = memory.SanitizeSlug(in.Title)
	}
	if slug == "" {
		return Info{}, errors.New("project id or title is required")
	}
	if _, err := l.mem.GetProject(slug); err == nil {
		return Info{}, fmt.Errorf("project %q already exists", slug)
	}
	meta, err := l.mem.CreateProjectSpace(slug, in.Title, in.Kind, in.Description)
	if err != nil {
		return Info{}, err
	}
	if scope != "" {
		if err := l.mem.SetProjectScope(meta.ID, string(scope)); err != nil {
			return Info{}, err
		}
		if meta, err = l.mem.GetProject(meta.ID); err != nil {
			return Info{}, err
		}
	}
	return l.infoFor(meta), nil
}

// Members returns the single local member.
func (l *Local) Members(ctx context.Context, id string) ([]Member, error) {
	inf, err := l.Info(ctx, id)
	if err != nil {
		return nil, err
	}
	return inf.Members, nil
}

// SetMember is a Team Project operation.
func (l *Local) SetMember(context.Context, string, string, Role) error { return ErrLocalOnly }

// RemoveMember is a Team Project operation.
func (l *Local) RemoveMember(context.Context, string, string) error { return ErrLocalOnly }

// Manifest lists the project's files, sorted by path. A local project has no
// change feed, so since is ignored and the returned sequence is 0.
func (l *Local) Manifest(_ context.Context, id string, _ uint64) ([]FileEntry, uint64, error) {
	meta, err := l.mem.GetProject(id)
	if err != nil {
		return nil, 0, err
	}
	var out []FileEntry
	walkErr := filepath.WalkDir(meta.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if p == meta.Dir {
			return nil
		}
		rel, rerr := filepath.Rel(meta.Dir, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") || rel == "_conflicts" || rel == "_meta/prefix" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasPrefix(name, ".") || isTransientName(name) {
			return nil
		}
		if rel == "_meta/replica.json" || rel == "_meta/mounts.json" {
			return nil // device-local, never part of the shared tree
		}
		fi, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		sum, herr := hashFile(p)
		if herr != nil {
			return nil
		}
		e := FileEntry{
			Path:      rel,
			SHA256:    sum,
			Size:      fi.Size(),
			Type:      fileType(name),
			UpdatedAt: fi.ModTime(),
		}
		if strings.HasPrefix(rel, "sources/") || strings.HasPrefix(rel, "deliverables/") {
			e.Summary = summarizeFile(p, name, fi.Size())
		}
		out = append(out, e)
		return nil
	})
	if walkErr != nil {
		return nil, 0, walkErr
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, 0, nil
}

// ReadFile returns a project file and its SHA-256.
func (l *Local) ReadFile(_ context.Context, id, relPath string) ([]byte, string, error) {
	meta, err := l.mem.GetProject(id)
	if err != nil {
		return nil, "", err
	}
	rel, err := cleanRelPath(relPath)
	if err != nil {
		return nil, "", err
	}
	abs, err := safeJoin(meta.Dir, rel)
	if err != nil {
		return nil, "", err
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", fmt.Errorf("%w: %s", ErrNotFound, rel)
		}
		return nil, "", err
	}
	return b, hashBytes(b), nil
}

// PutFile writes a project file. expected is the hash the caller last read;
// "" means the file must not exist yet. A mismatch returns *ConflictError.
func (l *Local) PutFile(_ context.Context, id, relPath string, data []byte, expected string) (string, error) {
	_, rel, abs, err := l.writableTarget(id, relPath)
	if err != nil {
		return "", err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := checkExpected(abs, rel, expected); err != nil {
		return "", err
	}
	if err := writeFileAtomic(abs, data); err != nil {
		return "", err
	}
	return hashBytes(data), nil
}

// DeleteFile removes a project file whose current hash is expected.
func (l *Local) DeleteFile(_ context.Context, id, relPath, expected string) error {
	_, rel, abs, err := l.writableTarget(id, relPath)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	fi, err := os.Lstat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s", ErrNotFound, rel)
		}
		return err
	}
	if fi.IsDir() {
		return fmt.Errorf("project: %s is a directory", rel)
	}
	if err := checkExpected(abs, rel, expected); err != nil {
		return err
	}
	return os.Remove(abs)
}

// PutRules replaces AGENTS.md with an expected-hash check, then applies the
// store's own validation (secrets, locked redlines). Empty content removes the
// rules and returns "".
func (l *Local) PutRules(_ context.Context, id, content, expected string) (string, error) {
	meta, err := l.localWritable(id)
	if err != nil {
		return "", err
	}
	abs := filepath.Join(meta.Dir, "AGENTS.md")
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := checkExpected(abs, "AGENTS.md", expected); err != nil {
		return "", err
	}
	if _, err := l.mem.SetProjectRules(meta.ID, content); err != nil {
		return "", err
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return hashBytes(b), nil
}

// PutLinks replaces sources/_links.json as a whole file with an expected-hash
// check. An empty list removes the file and returns "".
func (l *Local) PutLinks(_ context.Context, id string, links []memory.SourceLink, expected string) (string, error) {
	meta, err := l.localWritable(id)
	if err != nil {
		return "", err
	}
	clean := make([]memory.SourceLink, 0, len(links))
	for _, ln := range links {
		from := memory.SanitizeSlug(ln.FromProject)
		rel, rerr := cleanRelPath(ln.RelPath)
		if from == "" || rerr != nil {
			return "", fmt.Errorf("invalid source link %q -> %q", ln.FromProject, ln.RelPath)
		}
		if from == meta.ID {
			return "", errors.New("cannot link a project source to the same project")
		}
		ln.FromProject, ln.RelPath = from, rel
		ln.Label = strings.TrimSpace(ln.Label)
		if ln.Label == "" {
			ln.Label = path.Base(rel)
		}
		clean = append(clean, ln)
	}
	abs := filepath.Join(meta.Dir, "sources", "_links.json")
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := checkExpected(abs, "sources/_links.json", expected); err != nil {
		return "", err
	}
	if len(clean) == 0 {
		if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
			return "", err
		}
		return "", nil
	}
	b, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return "", err
	}
	if err := writeFileAtomic(abs, b); err != nil {
		return "", err
	}
	return hashBytes(b), nil
}

// Todos returns the personal todos linked to the project.
func (l *Local) Todos(_ context.Context, id string) ([]Todo, error) {
	meta, err := l.mem.GetProject(id)
	if err != nil {
		return nil, err
	}
	if l.hooks.Todos == nil {
		return []Todo{}, nil
	}
	todos, err := l.hooks.Todos(meta.ID)
	if err != nil {
		return nil, err
	}
	if todos == nil {
		todos = []Todo{}
	}
	return todos, nil
}

// ApplyTodoOp applies one change to the personal todo list.
func (l *Local) ApplyTodoOp(_ context.Context, id string, op TodoOp) (Todo, error) {
	meta, err := l.mem.GetProject(id)
	if err != nil {
		return Todo{}, err
	}
	if l.hooks.ApplyTodoOp == nil {
		return Todo{}, ErrLocalOnly
	}
	return l.hooks.ApplyTodoOp(meta.ID, op)
}

// Biz returns the project's business slot data and its hash.
func (l *Local) Biz(_ context.Context, id string) (BizData, string, error) {
	meta, err := l.mem.GetProject(id)
	if err != nil {
		return nil, "", err
	}
	if l.hooks.Biz == nil {
		return nil, "", nil
	}
	data, err := l.hooks.Biz(meta.ID)
	if err != nil || len(data) == 0 {
		return nil, "", err
	}
	return data, hashBytes(data), nil
}

// ApplyBizOp applies one change to the business slot data.
func (l *Local) ApplyBizOp(_ context.Context, id string, op BizOp) (BizData, error) {
	meta, err := l.mem.GetProject(id)
	if err != nil {
		return nil, err
	}
	if l.hooks.ApplyBizOp == nil {
		return nil, ErrLocalOnly
	}
	return l.hooks.ApplyBizOp(meta.ID, op)
}

// ModuleData returns a module's project-scoped JSON blob and its hash; both
// are empty when the module has stored nothing.
func (l *Local) ModuleData(_ context.Context, id, moduleID string) ([]byte, string, error) {
	meta, err := l.mem.GetProject(id)
	if err != nil {
		return nil, "", err
	}
	abs, _, err := moduleDataPath(meta.Dir, moduleID)
	if err != nil {
		return nil, "", err
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", nil
		}
		return nil, "", err
	}
	return b, hashBytes(b), nil
}

// PutModuleData replaces a module's project-scoped JSON blob with an expected-hash check.
func (l *Local) PutModuleData(_ context.Context, id, moduleID string, data []byte, expected string) (string, error) {
	meta, err := l.localWritable(id)
	if err != nil {
		return "", err
	}
	abs, rel, err := moduleDataPath(meta.Dir, moduleID)
	if err != nil {
		return "", err
	}
	if !json.Valid(data) {
		return "", errors.New("project: module data must be valid JSON")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := checkExpected(abs, rel, expected); err != nil {
		return "", err
	}
	if err := writeFileAtomic(abs, data); err != nil {
		return "", err
	}
	return hashBytes(data), nil
}

// Snapshots is empty for local projects.
func (l *Local) Snapshots(_ context.Context, id string) ([]SnapshotMeta, error) {
	if _, err := l.mem.GetProject(id); err != nil {
		return nil, err
	}
	return []SnapshotMeta{}, nil
}

// Snapshot never finds one in a local project.
func (l *Local) Snapshot(_ context.Context, id, snapID string) (Snapshot, error) {
	if _, err := l.mem.GetProject(id); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{}, fmt.Errorf("%w: snapshot %s", ErrNotFound, snapID)
}

// ShareSnapshot needs a Team Project; a vault project can never share.
func (l *Local) ShareSnapshot(ctx context.Context, id string, _ Snapshot) (SnapshotMeta, error) {
	inf, err := l.Info(ctx, id)
	if err != nil {
		return SnapshotMeta{}, err
	}
	if inf.EffScope == ScopeIsolated {
		return SnapshotMeta{}, ErrVault
	}
	return SnapshotMeta{}, ErrLocalOnly
}

// DeleteSnapshot is a Team Project operation.
func (l *Local) DeleteSnapshot(context.Context, string, string) error { return ErrLocalOnly }

// Proposals is empty for local projects.
func (l *Local) Proposals(_ context.Context, id, _ string) ([]Proposal, error) {
	if _, err := l.mem.GetProject(id); err != nil {
		return nil, err
	}
	return []Proposal{}, nil
}

// Propose is a Team Project operation.
func (l *Local) Propose(context.Context, string, Proposal) (Proposal, error) {
	return Proposal{}, ErrLocalOnly
}

// DecideProposal is a Team Project operation.
func (l *Local) DecideProposal(context.Context, string, string, string) (Proposal, error) {
	return Proposal{}, ErrLocalOnly
}

// Prefix returns the project's L2 block: the stored revision rev, or with
// rev == "" the current one, cut under the rules of EnsurePrefixRevision.
func (l *Local) Prefix(_ context.Context, id, rev string) (PrefixBlock, error) {
	meta, err := l.mem.GetProject(id)
	if err != nil {
		return PrefixBlock{}, err
	}
	if strings.TrimSpace(rev) != "" {
		return LoadPrefixRevision(meta.Dir, meta.ID, rev)
	}
	// The block states the scope the user sees, device-local label included.
	scope, _ := EffectiveScope(meta, l.bizScope(meta.ID))
	meta.Scope = string(scope)
	return EnsurePrefixRevision(meta.Dir, meta, false)
}

// localWritable resolves a project this store may write files into.
func (l *Local) localWritable(id string) (memory.ProjectMeta, error) {
	meta, err := l.mem.GetProject(id)
	if err != nil {
		return memory.ProjectMeta{}, err
	}
	if meta.Origin != nil {
		return memory.ProjectMeta{}, ErrOffline
	}
	if meta.Archived {
		return memory.ProjectMeta{}, fmt.Errorf("project %q is archived", meta.ID)
	}
	return meta, nil
}

// writableTarget resolves a file path callers may write or delete.
func (l *Local) writableTarget(id, relPath string) (memory.ProjectMeta, string, string, error) {
	meta, err := l.localWritable(id)
	if err != nil {
		return meta, "", "", err
	}
	rel, err := cleanRelPath(relPath)
	if err != nil {
		return meta, "", "", err
	}
	if first, _, _ := strings.Cut(rel, "/"); first == "_meta" || first == "_conflicts" {
		return meta, "", "", fmt.Errorf("%w: %s is managed by the app", ErrForbidden, rel)
	}
	abs, err := safeJoin(meta.Dir, rel)
	if err != nil {
		return meta, "", "", err
	}
	return meta, rel, abs, nil
}

func moduleDataPath(dir, moduleID string) (abs, rel string, err error) {
	slug := memory.SanitizeSlug(moduleID)
	if slug == "" {
		return "", "", fmt.Errorf("invalid module id %q", moduleID)
	}
	rel = "_meta/module_data/" + slug + ".json"
	return filepath.Join(dir, "_meta", "module_data", slug+".json"), rel, nil
}

// checkExpected enforces the optimistic hash rule on abs: expected == "" means
// the file must not exist; otherwise its current hash must equal expected.
func checkExpected(abs, rel, expected string) error {
	cur, err := os.ReadFile(abs)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		if expected == "" {
			return nil
		}
		return &ConflictError{Path: rel}
	}
	curHash := hashBytes(cur)
	if expected != "" && strings.EqualFold(expected, curHash) {
		return nil
	}
	ce := &ConflictError{Path: rel, CurrentHash: curHash}
	if fi, serr := os.Stat(abs); serr == nil {
		ce.CurrentAt = fi.ModTime()
	}
	return ce
}

// cleanRelPath normalizes a project-relative path and rejects anything that
// could leave the project directory.
func cleanRelPath(rel string) (string, error) {
	raw := rel
	rel = strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("invalid project file path %q", raw)
	}
	c := path.Clean(rel)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("invalid project file path %q", raw)
	}
	return c, nil
}

// safeJoin joins dir and a cleaned relative path, refusing a result that a
// symlink inside the project would carry outside it.
func safeJoin(dir, rel string) (string, error) {
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	// Resolve the deepest ancestor that exists; the rest will be created under it.
	probe := abs
	for {
		resolved, err := filepath.EvalSymlinks(probe)
		if err == nil {
			if resolved != realDir && !strings.HasPrefix(resolved, realDir+string(filepath.Separator)) {
				return "", fmt.Errorf("%w: %s resolves outside the project", ErrForbidden, rel)
			}
			return abs, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return "", fmt.Errorf("%w: %s resolves outside the project", ErrForbidden, rel)
		}
		probe = parent
	}
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeFileAtomic writes data beside path under a dot-prefixed temporary name
// (which every walker here skips) and renames it into place.
func writeFileAtomic(p string, data []byte) error {
	return writeFileAtomicMode(p, data, 0o600)
}

// Set the final permissions before the new version becomes visible.
func writeFileAtomicMode(p string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".prj-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err = tmp.Close(); err == nil {
		err = os.Rename(name, p)
	}
	if err != nil {
		_ = os.Chmod(name, 0o600) // Windows cannot remove a read-only temp file.
		_ = os.Remove(name)
	}
	return err
}

// isTransientName matches the "<name>.tmp.<nanos>" files memory's atomic
// writer leaves for an instant.
func isTransientName(name string) bool {
	i := strings.LastIndex(name, ".tmp.")
	if i < 0 {
		return false
	}
	digits := name[i+len(".tmp."):]
	if digits == "" {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
