package memory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ProjectOrigin marks a local project directory as the replica of a Team
// Project. It lives in <projectDir>/_meta/replica.json and is surfaced on
// ProjectMeta.Origin at load time; it is never written to _meta/project.json.
type ProjectOrigin struct {
	ServerID  string    `json:"server_id"`
	ServerURL string    `json:"server_url"`
	ProjectID string    `json:"project_id"` // equals the local slug
	Role      string    `json:"role"`       // caller's role at last sync
	Seq       uint64    `json:"seq"`        // last applied change sequence
	SyncedAt  time.Time `json:"synced_at"`
	Pinned    bool      `json:"pinned"` // "keep for offline": hydrate every file
}

// ProjectBackend is the per-project surface *Store already implements. It is
// extracted from the existing methods; no signature differs.
type ProjectBackend interface {
	GetProject(id string) (ProjectMeta, error)
	SetProjectScope(projectID, scope string) error
	ArchiveProjectSpace(id string) error
	AddProjectSource(projectID, filename string, data []byte) (string, error)
	LoadProjectSources(projectID string) (map[string]string, error)
	UpdateProjectOverview(projectID, content, expectedHash string) (string, error)
	AppendProjectNote(projectID, author, source, note string) error
	ReadRecentNotes(projectID string, limit int, query string) (string, error)
	SetProjectRules(projectID, content string) (string, error)
	ReadProjectRules(projectID string) string
	WriteProjectSubpage(projectID, name, content, expectedHash string) (string, error)
	ReadProjectSubpage(projectID, name string) (string, string, error)
	BindExternalFolder(projectID, absPath, label string) ([]ExternalMount, error)
	UnbindExternalFolder(projectID, absPath string) ([]ExternalMount, error)
	ListExternalFolders(projectID string) []ExternalMount
	LinkProjectSource(dstProjectID, srcProjectID, relPath, label string) ([]SourceLink, error)
	ListSourceLinks(projectID string) []SourceLink
	ProjectWiki(id string) (*WikiStore, error)
	ReadProjectContextDigest(projectID string) string
	PurgeProject(projectID string, sdb *SessionDB) (PurgeReceipt, error)
}

var _ ProjectBackend = (*Store)(nil)

// DeliverableFiles is an optional extension implemented by overlay-owned
// ProjectBackends (MemberOverlay on agent-lite serve, Remote on connected
// clients) so deliverables/* files in a shared Team Project can be written,
// listed, and deleted cleanly through the overlay (respecting CAS and viewer
// proposals).
type DeliverableFiles interface {
	WriteProjectDeliverable(projectID, relPath string, data []byte, expectedHash string) (string, error)
	RemoveProjectDeliverable(projectID, relPath, expectedHash string) error
}

// ProjectOverlay lets another component own some projects. A nil overlay (the
// default) means v0.10.1 behaviour.
//
// Dir and List are called while the store's lock is held: an implementation
// must not call back into the same *Store from them. Mutator is called with no
// lock held, and the backend it returns may call back into the store for other
// slugs. A Mutator that returns the store itself is treated as "not owned", so a
// pass-through overlay cannot recurse.
type ProjectOverlay interface {
	// Dir returns the directory of an overlay-owned project that lives outside
	// <root>/projects (server side: <data>/shared/projects/<id>).
	Dir(slug string) (dir string, archived bool, ok bool)
	// List returns overlay-owned slugs visible to this store's principal.
	List(includeArchived bool) []string
	// Mutator returns the backend that must perform writes for slug.
	// ok == false means "not overlay-owned; use the local code path".
	Mutator(slug string) (b ProjectBackend, ok bool)
}

// ProjectOriginOverlay is a ProjectOverlay that also says which of its
// projects are Team Projects whose directory carries no replica.json: on the
// team server a member's store sees the shared directory itself. Origin is
// called while the store's lock is held, like Dir.
type ProjectOriginOverlay interface {
	ProjectOverlay
	Origin(slug string) *ProjectOrigin
}

// openHook, when set, runs on every store Open creates. Tests use it to run
// the whole suite behind a pass-through overlay.
var openHook func(*Store)

// SetProjectOverlay installs (or, with nil, removes) the project overlay.
func (s *Store) SetProjectOverlay(o ProjectOverlay) {
	s.overlayMu.Lock()
	s.overlay = o
	s.overlayMu.Unlock()
}

// SetProjectAliasResolver installs a function that maps a retired project ID to
// its current one (for example after a local project was published and
// re-keyed). It is asked only for IDs that have no project directory. Returning
// "" means "no alias". With no resolver, <root>/project_aliases.json is read.
func (s *Store) SetProjectAliasResolver(fn func(id string) string) {
	s.overlayMu.Lock()
	s.aliasResolver = fn
	s.overlayMu.Unlock()
}

// ResolveProjectAlias returns the slug a project ID resolves to: the sanitized
// ID itself when that project exists or no alias is known, otherwise the
// existing project its alias points at.
func (s *Store) ResolveProjectAlias(id string) string {
	if s == nil {
		return SanitizeSlug(id)
	}
	return s.resolveProjectSlug(id)
}

func (s *Store) projectOverlay() ProjectOverlay {
	s.overlayMu.RLock()
	defer s.overlayMu.RUnlock()
	return s.overlay
}

// overlayMutator returns the backend that must perform writes for slug, when an
// overlay owns it. Call it before taking s.mu.
func (s *Store) overlayMutator(slug string) (ProjectBackend, bool) {
	ov := s.projectOverlay()
	if ov == nil || slug == "" {
		return nil, false
	}
	b, ok := ov.Mutator(slug)
	if !ok || b == nil {
		return nil, false
	}
	if same, isStore := b.(*Store); isStore && (same == nil || same == s) {
		return nil, false
	}
	return b, true
}

// overlayDir asks the overlay for a directory it keeps for slug.
func (s *Store) overlayDir(slug string) (dir string, archived bool, ok bool) {
	ov := s.projectOverlay()
	if ov == nil || slug == "" {
		return "", false, false
	}
	dir, archived, ok = ov.Dir(slug)
	if !ok || strings.TrimSpace(dir) == "" {
		return "", false, false
	}
	return dir, archived, true
}

// projectDirLocked returns the directory of an active project: the overlay's
// when it owns slug, otherwise <root>/projects/<slug>. It does not touch s.mu,
// so it is safe with or without that lock held.
func (s *Store) projectDirLocked(slug string) string {
	if dir, _, ok := s.overlayDir(slug); ok {
		return dir
	}
	return filepath.Join(s.root, "projects", slug)
}

// locateProjectLocked finds an existing project directory, active or archived.
func (s *Store) locateProjectLocked(slug string) (dir string, archived bool, found bool) {
	if slug == "" {
		return "", false, false
	}
	if odir, oarch, ok := s.overlayDir(slug); ok {
		if info, err := os.Stat(odir); err == nil && info.IsDir() {
			return odir, oarch, true
		}
		return "", false, false
	}
	for _, pair := range []struct {
		base     string
		archived bool
	}{
		{filepath.Join(s.root, "projects", slug), false},
		{filepath.Join(s.root, "projects_archive", slug), true},
	} {
		if info, err := os.Stat(pair.base); err == nil && info.IsDir() {
			return pair.base, pair.archived, true
		}
	}
	return "", false, false
}

// appendOverlayProjectsLocked adds the overlay's listed projects to out,
// skipping any slug already present.
func (s *Store) appendOverlayProjectsLocked(out []ProjectMeta, ov ProjectOverlay, includeArchived bool) []ProjectMeta {
	seen := make(map[string]bool, len(out))
	for _, p := range out {
		seen[p.ID] = true
	}
	for _, raw := range ov.List(includeArchived) {
		slug := SanitizeSlug(raw)
		if slug == "" || seen[slug] {
			continue
		}
		dir, archived, found := s.locateProjectLocked(slug)
		if !found || (archived && !includeArchived) {
			continue
		}
		seen[slug] = true
		out = append(out, s.loadProjectMetaLocked(dir, slug, archived))
	}
	return out
}

// resolveProjectSlug sanitizes id and, when no project directory has that
// slug, follows the alias table to an existing project.
func (s *Store) resolveProjectSlug(id string) string {
	slug := SanitizeSlug(id)
	if slug == "" {
		return ""
	}
	if _, _, found := s.locateProjectLocked(slug); found {
		return slug
	}
	s.overlayMu.RLock()
	resolver := s.aliasResolver
	s.overlayMu.RUnlock()

	var table map[string]string
	tableLoaded := false
	next := func(cur string) string {
		if resolver != nil {
			if t := SanitizeSlug(resolver(cur)); t != "" {
				return t
			}
		}
		if !tableLoaded {
			table = readProjectAliases(filepath.Join(s.root, "project_aliases.json"))
			tableLoaded = true
		}
		return table[cur]
	}
	cur := slug
	for hop := 0; hop < 8; hop++ {
		target := next(cur)
		if target == "" || target == cur || target == slug {
			break
		}
		cur = target
		if _, _, found := s.locateProjectLocked(cur); found {
			return cur
		}
	}
	return slug
}

// readProjectAliases reads an {"old-id": "new-id"} table with sanitized keys and values.
func readProjectAliases(path string) map[string]string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var raw map[string]string
	if json.Unmarshal(b, &raw) != nil {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		ks, vs := SanitizeSlug(k), SanitizeSlug(v)
		if ks != "" && vs != "" && ks != vs {
			out[ks] = vs
		}
	}
	return out
}

// loadProjectOrigin reads <dir>/_meta/replica.json. The file's presence is what
// marks a replica, so an unreadable body still yields a non-nil origin.
func loadProjectOrigin(dir, slug string) *ProjectOrigin {
	b, err := os.ReadFile(filepath.Join(dir, "_meta", "replica.json"))
	if err != nil {
		return nil
	}
	var o ProjectOrigin
	if json.Unmarshal(b, &o) != nil {
		o = ProjectOrigin{}
	}
	if strings.TrimSpace(o.ProjectID) == "" {
		o.ProjectID = slug
	}
	return &o
}

// collapseToOneLine folds all whitespace runs, newlines included, into single spaces.
func collapseToOneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// TextMentionsProject reports whether text names the project by slug or title,
// using the same matcher PurgeProject uses to scrub project references.
func TextMentionsProject(text, slug, title string) bool {
	slug = SanitizeSlug(slug)
	if strings.TrimSpace(text) == "" || (slug == "" && strings.TrimSpace(title) == "") {
		return false
	}
	var needles []string
	if slug != "" {
		needles = projectScrubNeedles(slug, title)
	} else if tLow := strings.ToLower(strings.TrimSpace(title)); len([]rune(tLow)) >= 2 && !genericProjectStopwords[tLow] {
		needles = []string{tLow}
	}
	return lineMatchesNeedles(text, needles)
}
