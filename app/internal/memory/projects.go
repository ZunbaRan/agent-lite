package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// ProjectSuggestionCooldown is the 7-day anti-nag window (PRD 5.2) after a
	// user declines or ignores a "create Project?" prompt.
	ProjectSuggestionCooldown = 7 * 24 * time.Hour
)

var (
	// Notes rollover thresholds (PRD 5.3): when notes.md reaches
	// notesRolloverThreshold entries, older entries roll into
	// notes_archive/YYYY-QN.md while keeping the latest notesKeepTail entries hot.
	notesRolloverThreshold = 250
	notesKeepTail          = 50
)

// ProjectMeta describes a top-level mountable Project directory under
// <workspace>/projects/<id>/ (or projects_archive/<id>/ when archived).
type ProjectMeta struct {
	ID             string    `json:"id"`
	Title          string    `json:"title"`
	Kind           string    `json:"kind,omitempty"`  // e.g. "matter" | "deal" | "research" | "general"
	Scope          string    `json:"scope,omitempty"` // "personal" | "shared" | "isolated"
	Description    string    `json:"description,omitempty"`
	Dir            string    `json:"dir"`
	Archived       bool      `json:"archived,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	SourceCount    int       `json:"source_count"`
	WikiPages      int       `json:"wiki_pages"`
	HasRules       bool      `json:"has_rules,omitempty"`
	ExternalMounts int       `json:"external_mounts,omitempty"`
	LinkedSources  int       `json:"linked_sources,omitempty"`

	// Origin is output-only: loaded from _meta/replica.json when the directory is
	// the replica of a Team Project. It is never written to _meta/project.json.
	Origin *ProjectOrigin `json:"origin,omitempty"`
}

// ExternalMount records an external local folder bound to a Project via
// _meta/mounts.json without copying files into the workspace (PRD 5.3).
type ExternalMount struct {
	Path    string    `json:"path"`
	Label   string    `json:"label,omitempty"`
	AddedAt time.Time `json:"added_at"`
}

// SourceLink records a canonical cross-project source reference in
// sources/_links.json so shared files are never duplicated (PRD 5.6).
type SourceLink struct {
	FromProject string    `json:"from_project"`
	RelPath     string    `json:"rel_path"`
	Label       string    `json:"label,omitempty"`
	AddedAt     time.Time `json:"added_at"`
}

// PurgeReceipt is the compliance audit receipt returned by PurgeProject (PRD 5.7).
type PurgeReceipt struct {
	ProjectID          string    `json:"project_id"`
	Title              string    `json:"title,omitempty"`
	PurgedAt           time.Time `json:"purged_at"`
	RemovedDirs        []string  `json:"removed_dirs"`
	RedactedDBRows     int64     `json:"redacted_db_rows"`
	CleanedWikiPages   int       `json:"cleaned_wiki_pages"`
	CleanedSourceLinks int       `json:"cleaned_source_links"`
	AuditLogPath       string    `json:"audit_log_path"`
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
	return s.projectDirLocked(s.resolveProjectSlug(id))
}

// ProjectWiki returns the dedicated knowledge-wiki inside <workspace>/projects/<id>/wiki/.
func (s *Store) ProjectWiki(id string) (*WikiStore, error) {
	slug := s.resolveProjectSlug(id)
	if slug == "" {
		return nil, fmt.Errorf("invalid project id %q", id)
	}
	dir := s.projectDirLocked(slug)
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("project %q not found: %w", slug, err)
	}
	meta, _ := s.GetProject(slug)
	desc := fmt.Sprintf("Project knowledge wiki for %s (%s). Verify clauses and figures against sources/ before relying.", meta.Title, slug)
	if meta.Title == "" {
		desc = fmt.Sprintf("Project knowledge wiki for %s. Verify clauses and figures against sources/ before relying.", slug)
	}
	if b, ok := s.overlayMutator(slug); ok {
		if files, owns := b.(WikiFiles); owns {
			return openOwnedWiki(filepath.Join(dir, "wiki"), "project-"+slug, desc, slug, files), nil
		}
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

	dir := s.projectDirLocked(slug)
	for _, sub := range []string{"sources", "wiki", "deliverables", "_meta", "notes_archive"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return ProjectMeta{}, err
		}
	}
	now := s.currentTime()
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
			existing.Origin = loadProjectOrigin(dir, slug)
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
	s.clearCooldownLocked(slug, title)
	return meta, nil
}

// GetProject reads metadata for one active or archived project.
func (s *Store) GetProject(id string) (ProjectMeta, error) {
	slug := s.resolveProjectSlug(id)
	if slug == "" {
		return ProjectMeta{}, fmt.Errorf("invalid project id %q", id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	if dir, archived, ok := s.locateProjectLocked(slug); ok {
		return s.loadProjectMetaLocked(dir, slug, archived), nil
	}
	return ProjectMeta{}, fmt.Errorf("project %q not found", slug)
}

// ListProjects returns all active (or archived when includeArchived=true) projects.
func (s *Store) ListProjects(includeArchived bool) []ProjectMeta {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out []ProjectMeta
	ov := s.projectOverlay()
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
			if ov != nil {
				// A slug the overlay keeps elsewhere is listed once, from there.
				if odir, _, owned := ov.Dir(slug); owned && odir != "" && filepath.Clean(odir) != filepath.Join(pool, slug) {
					continue
				}
			}
			out = append(out, s.loadProjectMetaLocked(filepath.Join(pool, slug), slug, archived))
		}
	}
	readPool(filepath.Join(s.root, "projects"), false)
	if includeArchived {
		readPool(filepath.Join(s.root, "projects_archive"), true)
	}
	if ov != nil {
		out = s.appendOverlayProjectsLocked(out, ov, includeArchived)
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
	// Origin comes only from _meta/replica.json, whatever project.json says.
	meta.Origin = loadProjectOrigin(dir, slug)
	if ov, ok := s.projectOverlay().(ProjectOriginOverlay); ok && meta.Origin == nil {
		meta.Origin = ov.Origin(slug)
	}
	if meta.UpdatedAt.IsZero() {
		if info, err := os.Stat(filepath.Join(dir, "OVERVIEW.md")); err == nil {
			meta.UpdatedAt = info.ModTime()
		}
	}
	if srcs, err := os.ReadDir(filepath.Join(dir, "sources")); err == nil {
		for _, f := range srcs {
			if !f.IsDir() && !strings.HasPrefix(f.Name(), ".") && f.Name() != "_links.json" {
				meta.SourceCount++
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "AGENTS.md")); err == nil && strings.TrimSpace(string(b)) != "" {
		meta.HasRules = true
	}
	if mounts := readExternalMountsFile(filepath.Join(dir, "_meta", "mounts.json")); len(mounts) > 0 {
		meta.ExternalMounts = len(mounts)
	}
	if links := readSourceLinksFile(filepath.Join(dir, "sources", "_links.json")); len(links) > 0 {
		meta.LinkedSources = len(links)
	}
	pw := OpenWiki(filepath.Join(dir, "wiki"), "project-"+slug, "")
	meta.WikiPages = len(pw.ListPages())
	return meta
}

// SetProjectScope persists a project's isolation scope ("personal" | "shared" | "isolated")
// into _meta/project.json so memory recall, routing, and snapshots enforce strict isolation.
func (s *Store) SetProjectScope(projectID, scope string) error {
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return fmt.Errorf("invalid project id %q", projectID)
	}
	if b, ok := s.overlayMutator(slug); ok {
		return b.SetProjectScope(slug, scope)
	}
	scope = strings.ToLower(strings.TrimSpace(scope))
	if scope == "" {
		scope = "personal"
	}
	switch scope {
	case "personal", "shared", "isolated":
	default:
		return fmt.Errorf("invalid project scope %q", scope)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	dir, archived, found := s.locateProjectLocked(slug)
	if !found {
		return fmt.Errorf("project %q not found", slug)
	}

	meta := s.loadProjectMetaLocked(dir, slug, archived)
	meta.Origin = nil // replica state lives in _meta/replica.json only
	meta.Scope = scope
	meta.UpdatedAt = s.currentTime()
	metaDir := filepath.Join(dir, "_meta")
	if err := os.MkdirAll(metaDir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(metaDir, "project.json"), b)
}

// IsProjectIsolated reports whether projectID is marked with scope "isolated".
func (s *Store) IsProjectIsolated(projectID string) bool {
	if s == nil {
		return false
	}
	meta, err := s.GetProject(projectID)
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(meta.Scope), "isolated")
}

// IsolatedProjectIDs returns the set of all project IDs (active and archived)
// currently marked with scope "isolated".
func (s *Store) IsolatedProjectIDs() map[string]bool {
	out := map[string]bool{}
	if s == nil {
		return out
	}
	for _, p := range s.ListProjects(true) {
		if strings.EqualFold(strings.TrimSpace(p.Scope), "isolated") {
			out[p.ID] = true
		}
	}
	return out
}

// ArchiveProjectSpace moves <workspace>/projects/<id> to projects_archive/<id>.
func (s *Store) ArchiveProjectSpace(id string) error {
	slug := s.resolveProjectSlug(id)
	if slug == "" {
		return fmt.Errorf("invalid project id %q", id)
	}
	if b, ok := s.overlayMutator(slug); ok {
		return b.ArchiveProjectSpace(slug)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	src := s.projectDirLocked(slug)
	dstRoot := filepath.Join(s.root, "projects_archive")
	if err := os.MkdirAll(dstRoot, 0o700); err != nil {
		return err
	}
	return os.Rename(src, filepath.Join(dstRoot, slug))
}

// AddProjectSource drops an immutable source file into projects/<id>/sources/.
// Existing files with identical names are never silently overwritten.
func (s *Store) AddProjectSource(projectID, filename string, data []byte) (string, error) {
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return "", fmt.Errorf("invalid project id %q", projectID)
	}
	if b, ok := s.overlayMutator(slug); ok {
		return b.AddProjectSource(slug, filename, data)
	}
	base := filepath.Base(strings.TrimSpace(filename))
	if base == "" || base == "." || base == "/" {
		return "", errors.New("invalid source filename")
	}
	dir := filepath.Join(s.projectDirLocked(slug), "sources")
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
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return "", fmt.Errorf("invalid project id %q", projectID)
	}
	if b, ok := s.overlayMutator(slug); ok {
		return b.UpdateProjectOverview(slug, content, expectedHash)
	}
	if secretPattern.MatchString(content) {
		return "", ErrSecretRejected
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.editing["project:"+slug] {
		return "", ErrEditingLocked
	}
	p := filepath.Join(s.projectDirLocked(slug), "OVERVIEW.md")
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
// When notes.md crosses notesRolloverThreshold (250 entries), older entries are
// automatically rolled into notes_archive/YYYY-QN.md (PRD 5.3).
func (s *Store) AppendProjectNote(projectID, author, source, note string) error {
	slug := s.resolveProjectSlug(projectID)
	note = strings.TrimSpace(note)
	if slug == "" || note == "" {
		return errors.New("project id and note are required")
	}
	if b, ok := s.overlayMutator(slug); ok {
		return b.AppendProjectNote(slug, author, source, note)
	}
	if secretPattern.MatchString(note) {
		return ErrSecretRejected
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.projectDirLocked(slug)
	p := filepath.Join(dir, "notes.md")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if author == "" {
		author = "user"
	}
	if source == "" {
		source = "session"
	}
	now := s.currentTime()
	entry := fmt.Sprintf("\n## %s · %s · %s\n%s\n", now.Format("2006-01-02 15:04"), author, source, note)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(entry)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	_ = s.maybeRolloverNotesLocked(dir, now)
	return nil
}

func splitNoteEntries(raw string) (header string, entries []string) {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	var hdr []string
	var cur []string
	inEntry := false
	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			if inEntry {
				entries = append(entries, strings.TrimSpace(strings.Join(cur, "\n")))
			}
			cur = []string{line}
			inEntry = true
			continue
		}
		if inEntry {
			cur = append(cur, line)
		} else {
			hdr = append(hdr, line)
		}
	}
	if inEntry && len(cur) > 0 {
		entries = append(entries, strings.TrimSpace(strings.Join(cur, "\n")))
	}
	header = strings.TrimSpace(strings.Join(hdr, "\n"))
	return header, entries
}

func (s *Store) maybeRolloverNotesLocked(projDir string, now time.Time) error {
	p := filepath.Join(projDir, "notes.md")
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	hdr, entries := splitNoteEntries(string(b))
	threshold := notesRolloverThreshold
	keep := notesKeepTail
	if threshold <= 0 || len(entries) < threshold {
		return nil
	}
	if keep <= 0 || keep >= len(entries) {
		keep = max(1, len(entries)/5)
	}
	older := entries[:len(entries)-keep]
	hot := entries[len(entries)-keep:]

	archDir := filepath.Join(projDir, "notes_archive")
	if err := os.MkdirAll(archDir, 0o700); err != nil {
		return err
	}
	quarter := (int(now.Month())-1)/3 + 1
	archFile := filepath.Join(archDir, fmt.Sprintf("%04d-Q%d.md", now.Year(), quarter))
	var archPrefix string
	if existing, err := os.ReadFile(archFile); err == nil && len(existing) > 0 {
		archPrefix = strings.TrimRight(string(existing), "\n") + "\n\n"
	} else {
		archPrefix = fmt.Sprintf("# Notes Archive %04d-Q%d\n\n", now.Year(), quarter)
	}
	archBody := archPrefix + strings.Join(older, "\n\n") + "\n"
	if err := writeFileAtomic(archFile, []byte(archBody)); err != nil {
		return err
	}
	if hdr == "" {
		hdr = "# Notes"
	}
	hotBody := hdr + "\n\n" + strings.Join(hot, "\n\n") + "\n"
	return writeFileAtomic(p, []byte(hotBody))
}

// ReadRecentNotes reads projects/<id>/notes.md tail-first (PRD 5.3) so long
// chronological logs are never dumped wholesale into context. When query is
// non-empty, searches both notes.md and notes_archive/*.md for matching entries.
func (s *Store) ReadRecentNotes(projectID string, limit int, query string) (string, error) {
	slug := SanitizeSlug(projectID)
	if slug == "" {
		return "", fmt.Errorf("invalid project id %q", projectID)
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 80 {
		limit = 80
	}
	meta, err := s.GetProject(slug)
	if err != nil {
		return "", err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	q := strings.ToLower(strings.TrimSpace(query))
	var entries []string
	if q != "" {
		// Include archived quarterly notes when searching by keyword.
		if archs, err := filepath.Glob(filepath.Join(meta.Dir, "notes_archive", "*.md")); err == nil {
			sort.Strings(archs)
			for _, ap := range archs {
				if b, err := os.ReadFile(ap); err == nil {
					_, ae := splitNoteEntries(string(b))
					for _, e := range ae {
						if strings.Contains(strings.ToLower(e), q) {
							entries = append(entries, e)
						}
					}
				}
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(meta.Dir, "notes.md")); err == nil {
		_, hot := splitNoteEntries(string(b))
		for _, e := range hot {
			if q == "" || strings.Contains(strings.ToLower(e), q) {
				entries = append(entries, e)
			}
		}
	}
	total := len(entries)
	if total == 0 {
		if q != "" {
			return fmt.Sprintf("No notes in project %q matching %q.", slug, query), nil
		}
		return fmt.Sprintf("Project %q has no timeline notes yet.", slug), nil
	}
	start := 0
	if total > limit {
		start = total - limit
	}
	slice := entries[start:]
	var sb strings.Builder
	if q != "" {
		fmt.Fprintf(&sb, "Notes matching %q in #%s (showing latest %d of %d):\n\n", query, meta.Title, len(slice), total)
	} else {
		fmt.Fprintf(&sb, "Recent notes in #%s (showing latest %d of %d active entries; tail-first):\n\n", meta.Title, len(slice), total)
	}
	sb.WriteString(strings.Join(slice, "\n\n"))
	if archs, err := filepath.Glob(filepath.Join(meta.Dir, "notes_archive", "*.md")); err == nil && len(archs) > 0 && q == "" {
		fmt.Fprintf(&sb, "\n\n(%d quarterly archive file(s) in notes_archive/; pass query to search them)", len(archs))
	}
	return sb.String(), nil
}

// SetProjectRules writes optional project-scoped AGENTS.md rules (PRD 5.3).
// Project rules are subordinated to global rules (security, compliance, confirm gates).
func (s *Store) SetProjectRules(projectID, content string) (string, error) {
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return "", fmt.Errorf("invalid project id %q", projectID)
	}
	if b, ok := s.overlayMutator(slug); ok {
		return b.SetProjectRules(slug, content)
	}
	if secretPattern.MatchString(content) {
		return "", ErrSecretRejected
	}
	if conflicts := CheckRuleConflict(content); len(conflicts) > 0 {
		return "", fmt.Errorf("project rules conflict with locked mandatory redlines: %s", strings.Join(conflicts, "; "))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.projectDirLocked(slug)
	if _, err := os.Stat(dir); err != nil {
		return "", fmt.Errorf("project %q not found", slug)
	}
	p := filepath.Join(dir, "AGENTS.md")
	body := strings.TrimSpace(content)
	if body == "" {
		_ = os.Remove(p)
		return "", nil
	}
	body += "\n"
	if err := writeFileAtomic(p, []byte(body)); err != nil {
		return "", err
	}
	return p, nil
}

// ReadProjectRules returns projects/<id>/AGENTS.md if present.
func (s *Store) ReadProjectRules(projectID string) string {
	slug := SanitizeSlug(projectID)
	if slug == "" {
		return ""
	}
	meta, err := s.GetProject(slug)
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(meta.Dir, "AGENTS.md"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func normalizeSubpageName(name string) (string, error) {
	n := strings.TrimSpace(strings.ToLower(name))
	n = strings.TrimSuffix(n, ".md")
	slug := SanitizeSlug(n)
	if slug == "" || slug == "overview" || slug == "notes" || slug == "agents" {
		return "", fmt.Errorf("invalid subpage name %q (use e.g. issues, parties, timeline)", name)
	}
	return slug + ".md", nil
}

// WriteProjectSubpage creates or updates a topic subpage (e.g. issues.md, parties.md)
// inside projects/<id>/ with optional SHA-256 CAS optimistic lock (PRD 5.3).
func (s *Store) WriteProjectSubpage(projectID, name, content, expectedHash string) (string, error) {
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return "", fmt.Errorf("invalid project id %q", projectID)
	}
	if b, ok := s.overlayMutator(slug); ok {
		return b.WriteProjectSubpage(slug, name, content, expectedHash)
	}
	fname, err := normalizeSubpageName(name)
	if err != nil {
		return "", err
	}
	if secretPattern.MatchString(content) {
		return "", ErrSecretRejected
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.projectDirLocked(slug)
	if _, err := os.Stat(dir); err != nil {
		return "", fmt.Errorf("project %q not found", slug)
	}
	if s.editing["project:"+slug+":"+fname] {
		return "", ErrEditingLocked
	}
	p := filepath.Join(dir, fname)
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

// ReadProjectSubpage reads a topic subpage (e.g. issues.md, parties.md) and its SHA-256 hash.
func (s *Store) ReadProjectSubpage(projectID, name string) (string, string, error) {
	slug := SanitizeSlug(projectID)
	if slug == "" {
		return "", "", fmt.Errorf("invalid project id %q", projectID)
	}
	fname, err := normalizeSubpageName(name)
	if err != nil {
		return "", "", err
	}
	meta, err := s.GetProject(slug)
	if err != nil {
		return "", "", err
	}
	p := filepath.Join(meta.Dir, fname)
	b, err := os.ReadFile(p)
	if err != nil {
		return "", "", err
	}
	txt := string(b)
	return txt, sha256Hex(txt), nil
}

// NormalizeDeliverablePath normalizes a deliverable filename or relative path
// (e.g. "report.md", "deliverables/report.md", or "qa/summary.md") into a safe
// slash path rooted under "deliverables/".
func NormalizeDeliverablePath(raw string) (string, error) {
	p := filepath.ToSlash(strings.TrimSpace(raw))
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	p = strings.TrimPrefix(p, "deliverables/")
	if p == "" {
		return "", fmt.Errorf("deliverable filename is required")
	}
	parts := strings.Split(p, "/")
	var clean []string
	for _, seg := range parts {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." || strings.HasPrefix(seg, ".") || seg == "_meta" || seg == "_conflicts" {
			return "", fmt.Errorf("invalid deliverable path %q", raw)
		}
		clean = append(clean, seg)
	}
	if len(clean) == 0 {
		return "", fmt.Errorf("invalid deliverable path %q", raw)
	}
	return "deliverables/" + strings.Join(clean, "/"), nil
}

// WriteProjectDeliverable writes a shared deliverable file under
// projects/<id>/deliverables/<rel> (routing through DeliverableFiles overlay on
// Team Server or joined Team Project replicas, with optional CAS expectedHash).
func (s *Store) WriteProjectDeliverable(projectID, relPath string, data []byte, expectedHash string) (string, string, error) {
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return "", "", fmt.Errorf("invalid project id %q", projectID)
	}
	rel, err := NormalizeDeliverablePath(relPath)
	if err != nil {
		return "", "", err
	}
	if utf8.Valid(data) && secretPattern.MatchString(string(data)) {
		return "", "", ErrSecretRejected
	}
	if b, ok := s.overlayMutator(slug); ok {
		if df, ok := b.(DeliverableFiles); ok {
			h, err := df.WriteProjectDeliverable(slug, rel, data, expectedHash)
			return rel, h, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.projectDirLocked(slug)
	if _, err := os.Stat(dir); err != nil {
		return "", "", fmt.Errorf("project %q not found", slug)
	}
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if expectedHash = strings.TrimSpace(expectedHash); expectedHash != "" {
		if cur, err := os.ReadFile(abs); err == nil && sha256Hex(string(cur)) != expectedHash {
			return "", "", ErrVersionConflict
		}
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return "", "", err
	}
	if err := writeFileAtomic(abs, data); err != nil {
		return "", "", err
	}
	return rel, sha256Hex(string(data)), nil
}

// ReadProjectDeliverable reads projects/<id>/deliverables/<rel> and its SHA-256 hash.
func (s *Store) ReadProjectDeliverable(projectID, relPath string) (string, string, string, error) {
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return "", "", "", fmt.Errorf("invalid project id %q", projectID)
	}
	rel, err := NormalizeDeliverablePath(relPath)
	if err != nil {
		return "", "", "", err
	}
	meta, err := s.GetProject(slug)
	if err != nil {
		return "", "", "", err
	}
	b, err := os.ReadFile(filepath.Join(meta.Dir, filepath.FromSlash(rel)))
	if err != nil {
		return "", "", "", err
	}
	txt := string(b)
	return rel, txt, sha256Hex(txt), nil
}

// ListProjectDeliverables lists relative paths under projects/<id>/deliverables/.
func (s *Store) ListProjectDeliverables(projectID string) ([]string, error) {
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return nil, fmt.Errorf("invalid project id %q", projectID)
	}
	meta, err := s.GetProject(slug)
	if err != nil {
		return nil, err
	}
	root := filepath.Join(meta.Dir, "deliverables")
	var out []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if rel, rerr := filepath.Rel(meta.Dir, p); rerr == nil {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out, nil
}

// RemoveProjectDeliverable removes projects/<id>/deliverables/<rel>.
func (s *Store) RemoveProjectDeliverable(projectID, relPath, expectedHash string) (string, error) {
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return "", fmt.Errorf("invalid project id %q", projectID)
	}
	rel, err := NormalizeDeliverablePath(relPath)
	if err != nil {
		return "", err
	}
	if b, ok := s.overlayMutator(slug); ok {
		if df, ok := b.(DeliverableFiles); ok {
			return rel, df.RemoveProjectDeliverable(slug, rel, expectedHash)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.projectDirLocked(slug)
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if expectedHash = strings.TrimSpace(expectedHash); expectedHash != "" {
		if cur, err := os.ReadFile(abs); err == nil && sha256Hex(string(cur)) != expectedHash {
			return "", ErrVersionConflict
		}
	}
	if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return rel, nil
}

// ---------- External Local Folder Mounts (_meta/mounts.json, PRD 5.3) ----------

func readExternalMountsFile(p string) []ExternalMount {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var out []ExternalMount
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

// BindExternalFolder binds an existing local folder path to a Project via
// _meta/mounts.json without copying any files (PRD 5.3).
func (s *Store) BindExternalFolder(projectID, absPath, label string) ([]ExternalMount, error) {
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return nil, fmt.Errorf("invalid project id %q", projectID)
	}
	if b, ok := s.overlayMutator(slug); ok {
		return b.BindExternalFolder(slug, absPath, label)
	}
	clean := filepath.Clean(strings.TrimSpace(absPath))
	if strings.HasPrefix(clean, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			clean = filepath.Join(home, clean[2:])
		}
	}
	if !filepath.IsAbs(clean) {
		return nil, fmt.Errorf("external folder path must be absolute: %q", absPath)
	}
	info, err := os.Stat(clean)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("external folder does not exist or is not a directory: %q", clean)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.projectDirLocked(slug)
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("project %q not found", slug)
	}
	mp := filepath.Join(dir, "_meta", "mounts.json")
	mounts := readExternalMountsFile(mp)
	label = strings.TrimSpace(label)
	if label == "" {
		label = filepath.Base(clean)
	}
	updated := false
	for i := range mounts {
		if filepath.Clean(mounts[i].Path) == clean {
			mounts[i].Label = label
			updated = true
			break
		}
	}
	if !updated {
		mounts = append(mounts, ExternalMount{
			Path:    clean,
			Label:   label,
			AddedAt: s.currentTime(),
		})
	}
	b, err := json.MarshalIndent(mounts, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(mp, b); err != nil {
		return nil, err
	}
	return mounts, nil
}

// UnbindExternalFolder removes a local folder path from _meta/mounts.json.
func (s *Store) UnbindExternalFolder(projectID, absPath string) ([]ExternalMount, error) {
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return nil, fmt.Errorf("invalid project id %q", projectID)
	}
	if b, ok := s.overlayMutator(slug); ok {
		return b.UnbindExternalFolder(slug, absPath)
	}
	clean := filepath.Clean(strings.TrimSpace(absPath))
	if strings.HasPrefix(clean, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			clean = filepath.Join(home, clean[2:])
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	mp := filepath.Join(s.projectDirLocked(slug), "_meta", "mounts.json")
	cur := readExternalMountsFile(mp)
	var next []ExternalMount
	for _, m := range cur {
		if filepath.Clean(m.Path) != clean && !strings.EqualFold(m.Label, strings.TrimSpace(absPath)) {
			next = append(next, m)
		}
	}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(mp, b); err != nil {
		return nil, err
	}
	return next, nil
}

// ListExternalFolders returns all external folders bound to projectID.
func (s *Store) ListExternalFolders(projectID string) []ExternalMount {
	meta, err := s.GetProject(projectID)
	if err != nil {
		return nil
	}
	return readExternalMountsFile(filepath.Join(meta.Dir, "_meta", "mounts.json"))
}

// ---------- Cross-Project Source Links (sources/_links.json, PRD 5.6) ----------

func readSourceLinksFile(p string) []SourceLink {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var out []SourceLink
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

// LinkProjectSource adds a canonical reference in dstProjectID/sources/_links.json
// pointing to an existing file in srcProjectID without duplicating the file (PRD 5.6).
func (s *Store) LinkProjectSource(dstProjectID, srcProjectID, relPath, label string) ([]SourceLink, error) {
	dstSlug := s.resolveProjectSlug(dstProjectID)
	srcSlug := s.resolveProjectSlug(srcProjectID)
	if dstSlug == "" || srcSlug == "" {
		return nil, errors.New("destination and source project IDs are required")
	}
	if dstSlug == srcSlug {
		return nil, errors.New("cannot link a project source to the same project")
	}
	if b, ok := s.overlayMutator(dstSlug); ok {
		return b.LinkProjectSource(dstSlug, srcSlug, relPath, label)
	}
	rel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(relPath)))
	if rel == "" || rel == "." || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "..") {
		return nil, fmt.Errorf("invalid relative source path %q", relPath)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	dstDir := s.projectDirLocked(dstSlug)
	srcDir := s.projectDirLocked(srcSlug)
	if _, err := os.Stat(dstDir); err != nil {
		return nil, fmt.Errorf("destination project %q not found", dstSlug)
	}
	if _, err := os.Stat(srcDir); err != nil {
		return nil, fmt.Errorf("source project %q not found", srcSlug)
	}
	// Resolve relative path: allow passing bare filename in sources/ or explicit rel path.
	candidate := filepath.Join(srcDir, filepath.FromSlash(rel))
	if _, err := os.Stat(candidate); err != nil {
		if !strings.Contains(rel, "/") {
			altRel := "sources/" + rel
			if _, err2 := os.Stat(filepath.Join(srcDir, filepath.FromSlash(altRel))); err2 == nil {
				rel = altRel
				candidate = filepath.Join(srcDir, filepath.FromSlash(rel))
			}
		}
	}
	if info, err := os.Stat(candidate); err != nil || info.IsDir() {
		return nil, fmt.Errorf("source file %q not found in project %q", rel, srcSlug)
	}

	lp := filepath.Join(dstDir, "sources", "_links.json")
	links := readSourceLinksFile(lp)
	label = strings.TrimSpace(label)
	if label == "" {
		label = filepath.Base(rel)
	}
	exists := false
	for i := range links {
		if links[i].FromProject == srcSlug && links[i].RelPath == rel {
			links[i].Label = label
			exists = true
			break
		}
	}
	if !exists {
		links = append(links, SourceLink{
			FromProject: srcSlug,
			RelPath:     rel,
			Label:       label,
			AddedAt:     s.currentTime(),
		})
	}
	b, err := json.MarshalIndent(links, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(lp, b); err != nil {
		return nil, err
	}
	return links, nil
}

// ListSourceLinks lists cross-project canonical references for projectID.
func (s *Store) ListSourceLinks(projectID string) []SourceLink {
	meta, err := s.GetProject(projectID)
	if err != nil {
		return nil
	}
	return readSourceLinksFile(filepath.Join(meta.Dir, "sources", "_links.json"))
}

// ---------- 7-Day Suggestion Anti-Nag Cooldown (PRD 5.2) ----------

func (s *Store) cooldownFilePath() string {
	return filepath.Join(s.root, "projects", "_suggest_cooldowns.json")
}

func (s *Store) readCooldownsLocked() map[string]time.Time {
	out := map[string]time.Time{}
	if b, err := os.ReadFile(s.cooldownFilePath()); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

func (s *Store) saveCooldownsLocked(m map[string]time.Time) {
	if len(m) == 0 {
		_ = os.Remove(s.cooldownFilePath())
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.cooldownFilePath()), 0o700)
	if b, err := json.MarshalIndent(m, "", "  "); err == nil {
		_ = writeFileAtomic(s.cooldownFilePath(), b)
	}
}

func (s *Store) clearCooldownLocked(keys ...string) {
	m := s.readCooldownsLocked()
	changed := false
	for _, k := range keys {
		sl := SanitizeSlug(k)
		if sl != "" {
			if _, ok := m[sl]; ok {
				delete(m, sl)
				changed = true
			}
		}
	}
	if changed {
		s.saveCooldownsLocked(m)
	}
}

// RecordProjectSuggestionDismissed records that the user declined or ignored a
// "create Project?" prompt for topic, activating the 7-day anti-nag cooldown (PRD 5.2).
func (s *Store) RecordProjectSuggestionDismissed(topic string) {
	sl := SanitizeSlug(topic)
	if sl == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.readCooldownsLocked()
	m[sl] = s.currentTime()
	s.saveCooldownsLocked(m)
}

// IsProjectSuggestionCoolingDown reports whether topic is within the 7-day
// anti-nag window and returns the expiry time if so.
func (s *Store) IsProjectSuggestionCoolingDown(topic string) (bool, time.Time) {
	sl := SanitizeSlug(topic)
	if sl == "" {
		return false, time.Time{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	m := s.readCooldownsLocked()
	ts, ok := m[sl]
	if !ok {
		return false, time.Time{}
	}
	until := ts.Add(ProjectSuggestionCooldown)
	if s.currentTime().Before(until) {
		return true, until
	}
	return false, time.Time{}
}

// ---------- Main Chat Passive Project Hit & Ambiguity Guard (PRD 5.4) ----------

var genericProjectStopwords = map[string]bool{
	"project": true, "matter": true, "deal": true, "general": true, "research": true,
	"work": true, "task": true, "file": true, "docs": true, "plan": true,
	"项目": true, "专案": true, "案件": true, "工作": true, "任务": true, "文档": true, "资料": true,
	"方案": true, "报告": true, "合同": true, "协议": true, "记录": true, "事项": true, "测试": true,
}

func extractDistinctiveProjectTokens(title string) []string {
	low := strings.ToLower(strings.TrimSpace(title))
	if low == "" {
		return nil
	}
	// Strip common trailing project suffixes to expose the distinguishing entity name
	// (e.g. "星海并购案" -> also yields "星海并购", "星海").
	parts := strings.FieldsFunc(low, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	seen := map[string]bool{}
	var out []string
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" || genericProjectStopwords[tok] || seen[tok] {
			return
		}
		isCJK := false
		for _, r := range tok {
			if unicode.Is(unicode.Han, r) {
				isCJK = true
				break
			}
		}
		rlen := len([]rune(tok))
		if isCJK && rlen < 2 {
			return
		}
		if !isCJK && rlen < 4 {
			return
		}
		seen[tok] = true
		out = append(out, tok)
	}
	for _, p := range parts {
		add(p)
		// For CJK compound titles like "星海并购案", also add 2-rune prefix and suffix-stripped stem.
		rs := []rune(p)
		hasHan := false
		for _, r := range rs {
			if unicode.Is(unicode.Han, r) {
				hasHan = true
				break
			}
		}
		if hasHan && len(rs) >= 3 {
			for _, suf := range []string{"并购案", "融资案", "诉讼案", "仲裁案", "项目组", "项目", "专案", "案件", "计划", "合作"} {
				if strings.HasSuffix(p, suf) {
					stem := strings.TrimSuffix(p, suf)
					add(stem)
				}
			}
			if len(rs) >= 4 {
				add(string(rs[:2]))
			}
		}
	}
	return out
}

// MatchPassiveProjects matches active (non-archived) Projects not already in
// excludeIDs against userText for Main Chat passive routing (PRD 5.4).
// - Returns 1 item on a unique high-confidence match (passive hit).
// - Returns >=2 items when multiple projects match ambiguously (caller MUST ask, never guess).
func (s *Store) MatchPassiveProjects(userText string, excludeIDs []string) []ProjectMeta {
	q := strings.ToLower(strings.TrimSpace(userText))
	if q == "" || isTrivialChitchat(q) {
		return nil
	}
	excluded := map[string]bool{}
	for _, id := range excludeIDs {
		if sl := SanitizeSlug(id); sl != "" {
			excluded[sl] = true
		}
	}
	projects := s.ListProjects(false)
	if len(projects) == 0 {
		return nil
	}

	type scored struct {
		meta  ProjectMeta
		score int
	}
	var hits []scored
	for _, p := range projects {
		if excluded[p.ID] || strings.EqualFold(strings.TrimSpace(p.Scope), "isolated") {
			continue
		}
		sc := 0
		idLow := strings.ToLower(p.ID)
		titleLow := strings.ToLower(strings.TrimSpace(p.Title))
		if titleLow != "" && len([]rune(titleLow)) >= 2 && strings.Contains(q, titleLow) {
			sc = 10
		} else if idLow != "" && (len(idLow) >= 4 || strings.Contains(idLow, "-")) && strings.Contains(q, idLow) {
			sc = 10
		} else {
			for _, tok := range extractDistinctiveProjectTokens(p.Title) {
				if strings.Contains(q, tok) {
					if len([]rune(tok)) >= 3 {
						sc = max(sc, 6)
					} else {
						sc = max(sc, 4)
					}
				}
			}
		}
		if sc > 0 {
			hits = append(hits, scored{meta: p, score: sc})
		}
	}
	if len(hits) == 0 {
		return nil
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].meta.UpdatedAt.After(hits[j].meta.UpdatedAt)
	})
	// If exactly one project achieved a full exact title/ID match (score 10),
	// let that unambiguous exact match win over looser token overlaps.
	if hits[0].score >= 10 && (len(hits) == 1 || hits[1].score < 10) {
		return []ProjectMeta{hits[0].meta}
	}
	out := make([]ProjectMeta, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.meta)
	}
	return out
}

// ---------- Compliance One-Click Purge (PRD 5.7) ----------

// PurgeProject permanently deletes a Project directory (active and/or archived),
// removes broken cross-project source links in all other projects, redacts
// matching verbatim rows in state.db, cleans references from personal wiki/
// (NEVER touching USER.md), and writes an immutable entry to purge_audit.jsonl.
// Sessions remain uninterrupted; callers detach the project from sessions separately.
func (s *Store) PurgeProject(projectID string, sdb *SessionDB) (PurgeReceipt, error) {
	slug := s.resolveProjectSlug(projectID)
	if slug == "" {
		return PurgeReceipt{}, fmt.Errorf("invalid project id %q", projectID)
	}
	if b, ok := s.overlayMutator(slug); ok {
		return b.PurgeProject(slug, sdb)
	}
	meta, _ := s.GetProject(slug)
	title := strings.TrimSpace(meta.Title)

	s.mu.Lock()
	var removedDirs []string
	for _, candidate := range []string{
		s.projectDirLocked(slug),
		filepath.Join(s.root, "projects_archive", slug),
	} {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			if err := os.RemoveAll(candidate); err != nil {
				s.mu.Unlock()
				return PurgeReceipt{}, fmt.Errorf("remove %s: %w", candidate, err)
			}
			removedDirs = append(removedDirs, candidate)
		}
	}
	if len(removedDirs) == 0 {
		s.mu.Unlock()
		return PurgeReceipt{}, fmt.Errorf("project %q not found", slug)
	}
	// Clean broken cross-project references pointing to this purged project.
	cleanedLinks := s.cleanBrokenSourceLinksLocked(slug)
	s.clearCooldownLocked(slug, title)
	now := s.currentTime()
	s.mu.Unlock()

	// Redact verbatim transcript rows in state.db (if configured).
	var redactedRows int64
	if sdb != nil {
		if n, err := sdb.RedactByKeyword(slug); err == nil {
			redactedRows += n
		}
		if title != "" && !strings.EqualFold(title, slug) && len([]rune(title)) >= 2 {
			if n, err := sdb.RedactByKeyword(title); err == nil {
				redactedRows += n
			}
		}
	}

	// Scrub references from personal wiki/, daily/*.md, events/, and context_receipts.jsonl (NEVER touching USER.md).
	cleanedWiki := s.scrubPersonalWikiForProject(slug, title)
	s.scrubDailyForProject(slug, title)
	s.scrubEventsForProject(slug, title)
	s.scrubContextReceiptsForProject(slug, title)

	auditPath := filepath.Join(s.root, "purge_audit.jsonl")
	receipt := PurgeReceipt{
		ProjectID:          slug,
		Title:              title,
		PurgedAt:           now,
		RemovedDirs:        removedDirs,
		RedactedDBRows:     redactedRows,
		CleanedWikiPages:   cleanedWiki,
		CleanedSourceLinks: cleanedLinks,
		AuditLogPath:       auditPath,
	}
	if line, err := json.Marshal(receipt); err == nil {
		if f, err := os.OpenFile(auditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
	}
	return receipt, nil
}

func (s *Store) cleanBrokenSourceLinksLocked(purgedSlug string) int {
	cleaned := 0
	for _, pool := range []string{
		filepath.Join(s.root, "projects"),
		filepath.Join(s.root, "projects_archive"),
	} {
		entries, err := os.ReadDir(pool)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			lp := filepath.Join(pool, e.Name(), "sources", "_links.json")
			cur := readSourceLinksFile(lp)
			if len(cur) == 0 {
				continue
			}
			var keep []SourceLink
			removedHere := 0
			for _, l := range cur {
				if l.FromProject == purgedSlug {
					removedHere++
					continue
				}
				keep = append(keep, l)
			}
			if removedHere > 0 {
				cleaned += removedHere
				if len(keep) == 0 {
					_ = os.Remove(lp)
				} else if b, err := json.MarshalIndent(keep, "", "  "); err == nil {
					_ = writeFileAtomic(lp, b)
				}
			}
		}
	}
	return cleaned
}

func projectScrubNeedles(slug, title string) []string {
	needles := []string{
		"project:" + strings.ToLower(slug),
		"projects/" + strings.ToLower(slug),
		"[[" + strings.ToLower(slug) + "]]",
	}
	if len(slug) >= 4 || strings.Contains(slug, "-") {
		needles = append(needles, strings.ToLower(slug))
	}
	if tLow := strings.ToLower(strings.TrimSpace(title)); tLow != "" && len([]rune(tLow)) >= 2 && !genericProjectStopwords[tLow] {
		needles = append(needles, tLow)
	}
	return needles
}

func lineMatchesNeedles(line string, needles []string) bool {
	low := strings.ToLower(line)
	for _, nd := range needles {
		if nd != "" && strings.Contains(low, nd) {
			return true
		}
	}
	return false
}

func (s *Store) scrubDailyForProject(slug, title string) int {
	dailyDir := filepath.Join(s.root, "daily")
	entries, err := os.ReadDir(dailyDir)
	if err != nil {
		return 0
	}
	needles := projectScrubNeedles(slug, title)
	cleaned := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		p := filepath.Join(dailyDir, e.Name())
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		lines := strings.Split(string(b), "\n")
		var kept []string
		changed := false
		for _, l := range lines {
			if lineMatchesNeedles(l, needles) {
				changed = true
				continue
			}
			kept = append(kept, l)
		}
		if changed {
			cleaned++
			_ = writeFileAtomic(p, []byte(strings.Join(kept, "\n")))
		}
	}
	return cleaned
}

func (s *Store) scrubEventsForProject(slug, title string) int {
	eventsDir := filepath.Join(s.root, "events")
	entries, err := os.ReadDir(eventsDir)
	if err != nil {
		return 0
	}
	needles := projectScrubNeedles(slug, title)
	cleaned := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		evDir := filepath.Join(eventsDir, e.Name())
		if strings.EqualFold(e.Name(), slug) {
			if err := os.RemoveAll(evDir); err == nil {
				cleaned++
			}
			continue
		}
		files, rerr := os.ReadDir(evDir)
		if rerr != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".md") {
				continue
			}
			p := filepath.Join(evDir, f.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			lines := strings.Split(string(b), "\n")
			var kept []string
			changed := false
			for _, l := range lines {
				if lineMatchesNeedles(l, needles) {
					changed = true
					continue
				}
				kept = append(kept, l)
			}
			if changed {
				cleaned++
				_ = writeFileAtomic(p, []byte(strings.Join(kept, "\n")))
			}
		}
	}
	if cleaned > 0 {
		s.mu.Lock()
		_ = s.rebuildIndexLocked()
		s.mu.Unlock()
	}
	return cleaned
}

func (s *Store) scrubContextReceiptsForProject(slug, title string) int {
	p := filepath.Join(s.root, "context_receipts.jsonl")
	b, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	needles := projectScrubNeedles(slug, title)
	slugLow := strings.ToLower(slug)
	lines := strings.Split(string(b), "\n")
	var kept []string
	removed := 0
	for _, l := range lines {
		tr := strings.TrimSpace(l)
		if tr == "" {
			continue
		}
		if lineMatchesNeedles(tr, needles) || strings.Contains(strings.ToLower(tr), `"`+slugLow+`"`) {
			removed++
			continue
		}
		kept = append(kept, l)
	}
	if removed > 0 {
		out := ""
		if len(kept) > 0 {
			out = strings.Join(kept, "\n") + "\n"
		}
		_ = writeFileAtomic(p, []byte(out))
	}
	return removed
}

func (s *Store) scrubPersonalWikiForProject(slug, title string) int {
	wikiDir := filepath.Join(s.root, "wiki")
	entries, err := os.ReadDir(wikiDir)
	if err != nil {
		return 0
	}
	needles := projectScrubNeedles(slug, title)

	cleaned := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		if e.Name() == "_index.md" || e.Name() == "SKILL.md" {
			continue
		}
		p := filepath.Join(wikiDir, e.Name())
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		lines := strings.Split(string(b), "\n")
		var kept []string
		changed := false
		inFrontmatter := false
		for i, l := range lines {
			if i == 0 && strings.TrimSpace(l) == "---" {
				inFrontmatter = true
				kept = append(kept, l)
				continue
			}
			if inFrontmatter {
				if strings.TrimSpace(l) == "---" {
					inFrontmatter = false
					kept = append(kept, l)
					continue
				}
				low := strings.ToLower(l)
				if strings.HasPrefix(low, "description:") {
					hit := false
					for _, nd := range needles {
						if strings.Contains(low, nd) {
							hit = true
							break
						}
					}
					if hit {
						changed = true
						kept = append(kept, `description: ""`)
						continue
					}
				}
				kept = append(kept, l)
				continue
			}
			low := strings.ToLower(l)
			hit := false
			for _, nd := range needles {
				if strings.Contains(low, nd) {
					hit = true
					break
				}
			}
			if hit {
				changed = true
				continue
			}
			kept = append(kept, l)
		}
		if changed {
			cleaned++
			_ = writeFileAtomic(p, []byte(strings.Join(kept, "\n")))
		}
	}
	if cleaned > 0 {
		if pw := s.PersonalWiki(); pw != nil {
			_ = pw.RebuildIndex()
		}
	}
	return cleaned
}

// ReadProjectContextDigest builds a compact, KV-Cache-safe tail digest for one
// mounted or passively matched project (OVERVIEW.md, AGENTS.md, external folder
// mounts, cross-project source links, topic subpages, and wiki _index.md).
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
	if desc := collapseToOneLine(meta.Description); desc != "" {
		fmt.Fprintf(&sb, "  - Description: %s\n", desc)
	}
	if ov, err := os.ReadFile(filepath.Join(meta.Dir, "OVERVIEW.md")); err == nil {
		lines := strings.Split(strings.TrimSpace(string(ov)), "\n")
		if len(lines) > 16 {
			lines = append(lines[:16], "  ...")
		}
		for _, l := range lines {
			sb.WriteString("  " + l + "\n")
		}
	}
	if rules := s.ReadProjectRules(slug); rules != "" {
		sb.WriteString("  [project_rules] (subordinated to global rules)\n")
		rlines := strings.Split(rules, "\n")
		if len(rlines) > 10 {
			rlines = append(rlines[:10], "...")
		}
		for _, l := range rlines {
			sb.WriteString("  " + l + "\n")
		}
	}
	if mounts := s.ListExternalFolders(slug); len(mounts) > 0 {
		sb.WriteString("  [external_folders] (read directly from local path; do not duplicate)\n")
		for _, m := range mounts {
			fmt.Fprintf(&sb, "  - %s: `%s`\n", m.Label, m.Path)
		}
	}
	if links := s.ListSourceLinks(slug); len(links) > 0 {
		sb.WriteString("  [linked_sources] (canonical cross-project references)\n")
		for _, l := range links {
			fmt.Fprintf(&sb, "  - %s -> `projects/%s/%s`\n", l.Label, l.FromProject, l.RelPath)
		}
	}
	// List optional topic subpages (e.g. issues.md, parties.md).
	if des, err := os.ReadDir(meta.Dir); err == nil {
		var subpages []string
		for _, de := range des {
			if de.IsDir() || !strings.HasSuffix(de.Name(), ".md") {
				continue
			}
			n := de.Name()
			if n == "OVERVIEW.md" || n == "notes.md" || n == "AGENTS.md" {
				continue
			}
			subpages = append(subpages, n)
		}
		if len(subpages) > 0 {
			slices.Sort(subpages)
			fmt.Fprintf(&sb, "  subpages: %s\n", strings.Join(subpages, ", "))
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
