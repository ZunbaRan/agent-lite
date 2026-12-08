package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ProjectMeta describes a top-level mountable Project directory under
// <workspace>/projects/<id>/ (or projects_archive/<id>/ when archived).
type ProjectMeta struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Kind        string    `json:"kind,omitempty"` // e.g. "matter" | "deal" | "research" | "general"
	Description string    `json:"description,omitempty"`
	Dir         string    `json:"dir"`
	Archived    bool      `json:"archived,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	SourceCount int       `json:"source_count"`
	WikiPages   int       `json:"wiki_pages"`
}

// PersonalWiki returns the personal global knowledge-wiki at <workspace>/wiki/
// (replacing OpenViking for cross-project personal memory & transcript dreaming).
func (s *Store) PersonalWiki() *WikiStore {
	return OpenWiki(
		filepath.Join(s.root, "wiki"),
		"personal-memory-wiki",
		"Personal long-term memory wiki compiled from main-session transcripts (preferences, entities, ongoing decisions).",
	)
}

// ProjectDir returns the canonical directory path for a project ID.
func (s *Store) ProjectDir(id string) string {
	return filepath.Join(s.root, "projects", SanitizeSlug(id))
}

// ProjectWiki returns the dedicated knowledge-wiki inside <workspace>/projects/<id>/wiki/.
func (s *Store) ProjectWiki(id string) (*WikiStore, error) {
	slug := SanitizeSlug(id)
	if slug == "" {
		return nil, fmt.Errorf("invalid project id %q", id)
	}
	dir := filepath.Join(s.root, "projects", slug)
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("project %q not found: %w", slug, err)
	}
	meta, _ := s.GetProject(slug)
	desc := fmt.Sprintf("Project knowledge wiki for %s (%s). Verify clauses and figures against sources/ before relying.", meta.Title, slug)
	if meta.Title == "" {
		desc = fmt.Sprintf("Project knowledge wiki for %s. Verify clauses and figures against sources/ before relying.", slug)
	}
	return OpenWiki(filepath.Join(dir, "wiki"), "project-"+slug, desc), nil
}

// SessionDir returns the isolated directory for a session ("main" or "side-*")
// under <workspace>/sessions/<id>/, creating it and its bg_artifacts/ subdir.
func (s *Store) SessionDir(sessionID string) (string, error) {
	slug := SanitizeSlug(sessionID)
	if slug == "" {
		slug = "main"
	}
	dir := filepath.Join(s.root, "sessions", slug)
	if err := os.MkdirAll(filepath.Join(dir, "bg_artifacts"), 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// InboxDir returns <workspace>/inbox/ for incoming emails/unassigned documents.
func (s *Store) InboxDir() string {
	dir := filepath.Join(s.root, "inbox")
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

// CreateProjectSpace explicitly creates a top-level mountable Project directory
// with standard subdirectories: sources/, wiki/, deliverables/, _meta/.
func (s *Store) CreateProjectSpace(id, title, kind, description string) (ProjectMeta, error) {
	slug := SanitizeSlug(id)
	if slug == "" {
		slug = SanitizeSlug(title)
	}
	if slug == "" {
		return ProjectMeta{}, errors.New("project id or title is required")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = slug
	}
	if kind == "" {
		kind = "general"
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	dir := filepath.Join(s.root, "projects", slug)
	for _, sub := range []string{"sources", "wiki", "deliverables", "_meta"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return ProjectMeta{}, err
		}
	}
	now := s.now()
	meta := ProjectMeta{
		ID:          slug,
		Title:       title,
		Kind:        kind,
		Description: strings.TrimSpace(description),
		Dir:         dir,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	metaPath := filepath.Join(dir, "_meta", "project.json")
	if b, err := os.ReadFile(metaPath); err == nil {
		var existing ProjectMeta
		if json.Unmarshal(b, &existing) == nil && existing.ID != "" {
			existing.Dir = dir
			return existing, nil
		}
	}
	if b, err := json.MarshalIndent(meta, "", "  "); err == nil {
		if err := writeFileAtomic(metaPath, b); err != nil {
			return ProjectMeta{}, err
		}
	}
	ovPath := filepath.Join(dir, "OVERVIEW.md")
	if _, err := os.Stat(ovPath); os.IsNotExist(err) {
		var sb strings.Builder
		fmt.Fprintf(&sb, "# %s\n- Project ID: `%s` | Kind: %s\n\n## Status\n- Created %s\n", title, slug, kind, now.Format("2006-01-02"))
		if meta.Description != "" {
			fmt.Fprintf(&sb, "\n## Overview\n%s\n", meta.Description)
		}
		_ = writeFileAtomic(ovPath, []byte(sb.String()))
	}
	notesPath := filepath.Join(dir, "notes.md")
	if _, err := os.Stat(notesPath); os.IsNotExist(err) {
		_ = writeFileAtomic(notesPath, []byte(fmt.Sprintf("# %s — Notes\n", title)))
	}
	// Initialize project-scoped knowledge-wiki.
	pw := OpenWiki(filepath.Join(dir, "wiki"), "project-"+slug,
		fmt.Sprintf("Compiled project wiki for %s (%s).", title, slug))
	_ = pw.EnsureInitialized()
	return meta, nil
}

// GetProject reads metadata for one active or archived project.
func (s *Store) GetProject(id string) (ProjectMeta, error) {
	slug := SanitizeSlug(id)
	if slug == "" {
		return ProjectMeta{}, fmt.Errorf("invalid project id %q", id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, pair := range []struct {
		base     string
		archived bool
	}{
		{filepath.Join(s.root, "projects", slug), false},
		{filepath.Join(s.root, "projects_archive", slug), true},
	} {
		if info, err := os.Stat(pair.base); err == nil && info.IsDir() {
			return s.loadProjectMetaLocked(pair.base, slug, pair.archived), nil
		}
	}
	return ProjectMeta{}, fmt.Errorf("project %q not found", slug)
}

// ListProjects returns all active (or archived when includeArchived=true) projects.
func (s *Store) ListProjects(includeArchived bool) []ProjectMeta {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out []ProjectMeta
	readPool := func(pool string, archived bool) {
		entries, err := os.ReadDir(pool)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			slug := e.Name()
			out = append(out, s.loadProjectMetaLocked(filepath.Join(pool, slug), slug, archived))
		}
	}
	readPool(filepath.Join(s.root, "projects"), false)
	if includeArchived {
		readPool(filepath.Join(s.root, "projects_archive"), true)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Archived != out[j].Archived {
			return !out[i].Archived
		}
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (s *Store) loadProjectMetaLocked(dir, slug string, archived bool) ProjectMeta {
	meta := ProjectMeta{
		ID:       slug,
		Title:    slug,
		Dir:      dir,
		Archived: archived,
	}
	if b, err := os.ReadFile(filepath.Join(dir, "_meta", "project.json")); err == nil {
		_ = json.Unmarshal(b, &meta)
		meta.ID = slug
		meta.Dir = dir
		meta.Archived = archived
	}
	if meta.UpdatedAt.IsZero() {
		if info, err := os.Stat(filepath.Join(dir, "OVERVIEW.md")); err == nil {
			meta.UpdatedAt = info.ModTime()
		}
	}
	if srcs, err := os.ReadDir(filepath.Join(dir, "sources")); err == nil {
		for _, f := range srcs {
			if !f.IsDir() && !strings.HasPrefix(f.Name(), ".") {
				meta.SourceCount++
			}
		}
	}
	pw := OpenWiki(filepath.Join(dir, "wiki"), "project-"+slug, "")
	meta.WikiPages = len(pw.ListPages())
	return meta
}

// ArchiveProjectSpace moves <workspace>/projects/<id> to projects_archive/<id>.
func (s *Store) ArchiveProjectSpace(id string) error {
	slug := SanitizeSlug(id)
	if slug == "" {
		return fmt.Errorf("invalid project id %q", id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	src := filepath.Join(s.root, "projects", slug)
	dstRoot := filepath.Join(s.root, "projects_archive")
	if err := os.MkdirAll(dstRoot, 0o700); err != nil {
		return err
	}
	return os.Rename(src, filepath.Join(dstRoot, slug))
}

// AddProjectSource drops an immutable source file into projects/<id>/sources/.
// Existing files with identical names are never silently overwritten.
func (s *Store) AddProjectSource(projectID, filename string, data []byte) (string, error) {
	slug := SanitizeSlug(projectID)
	if slug == "" {
		return "", fmt.Errorf("invalid project id %q", projectID)
	}
	base := filepath.Base(strings.TrimSpace(filename))
	if base == "" || base == "." || base == "/" {
		return "", errors.New("invalid source filename")
	}
	dir := filepath.Join(s.root, "projects", slug, "sources")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, base)
	if _, err := os.Stat(dst); err == nil {
		ext := filepath.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		dst = filepath.Join(dir, fmt.Sprintf("%s_%d%s", stem, s.now().Unix(), ext))
	}
	if err := writeFileAtomic(dst, data); err != nil {
		return "", err
	}
	return dst, nil
}

// UpdateProjectOverview updates projects/<id>/OVERVIEW.md with SHA-256
// optimistic locking (pass expectedHash="" to skip CAS) and UI edit lock check.
func (s *Store) UpdateProjectOverview(projectID, content, expectedHash string) (string, error) {
	slug := SanitizeSlug(projectID)
	if slug == "" {
		return "", fmt.Errorf("invalid project id %q", projectID)
	}
	if secretPattern.MatchString(content) {
		return "", ErrSecretRejected
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.editing["project:"+slug] {
		return "", ErrEditingLocked
	}
	p := filepath.Join(s.root, "projects", slug, "OVERVIEW.md")
	if expectedHash != "" {
		if cur, err := os.ReadFile(p); err == nil && sha256Hex(string(cur)) != expectedHash {
			return "", ErrVersionConflict
		}
	}
	body := strings.TrimRight(content, "\n") + "\n"
	if err := writeFileAtomic(p, []byte(body)); err != nil {
		return "", err
	}
	return sha256Hex(body), nil
}

// AppendProjectNote appends a timestamped attribution line to projects/<id>/notes.md.
func (s *Store) AppendProjectNote(projectID, author, source, note string) error {
	slug := SanitizeSlug(projectID)
	note = strings.TrimSpace(note)
	if slug == "" || note == "" {
		return errors.New("project id and note are required")
	}
	if secretPattern.MatchString(note) {
		return ErrSecretRejected
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := filepath.Join(s.root, "projects", slug, "notes.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if author == "" {
		author = "user"
	}
	if source == "" {
		source = "session"
	}
	entry := fmt.Sprintf("\n## %s · %s · %s\n%s\n", s.now().Format("2006-01-02 15:04"), author, source, note)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(entry)
	return err
}

// ReadProjectContextDigest builds a compact, KV-Cache-safe tail digest for one
// mounted project (its directory path, OVERVIEW.md headline, and wiki _index.md).
func (s *Store) ReadProjectContextDigest(projectID string) string {
	slug := SanitizeSlug(projectID)
	if slug == "" {
		return ""
	}
	meta, err := s.GetProject(slug)
	if err != nil {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "- Project `%s` (%s) | dir: `%s`\n", meta.ID, meta.Title, meta.Dir)
	if ov, err := os.ReadFile(filepath.Join(meta.Dir, "OVERVIEW.md")); err == nil {
		lines := strings.Split(strings.TrimSpace(string(ov)), "\n")
		if len(lines) > 12 {
			lines = append(lines[:12], "  ...")
		}
		for _, l := range lines {
			sb.WriteString("  " + l + "\n")
		}
	}
	if pw, err := s.ProjectWiki(slug); err == nil {
		if nav := strings.TrimSpace(pw.ReadNavigationDigest(15)); nav != "" {
			sb.WriteString("  [project_wiki_index]\n")
			for _, l := range strings.Split(nav, "\n") {
				sb.WriteString("  " + l + "\n")
			}
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}
