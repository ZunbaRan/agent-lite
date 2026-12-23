package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxWikiPageBytes enforces Anthropic knowledge-wiki's 100 KB per-page cap
	// so hot entity pages split into linked sub-pages instead of bloating context.
	MaxWikiPageBytes = 100 * 1024
	// MaxSkillBodyLines enforces the <=40 line SKILL.md navigation guide cap.
	MaxSkillBodyLines = 40
)

var (
	// ErrVersionConflict is returned when an optimistic-lock CAS write detects
	// that another agent or user modified the target page concurrently.
	ErrVersionConflict = errors.New("wiki version conflict: file changed since last read")
	// ErrEditingLocked is returned when a user actively holds the UI editor lock.
	ErrEditingLocked = errors.New("wiki file is currently open in the UI editor")
	// ErrPageTooLarge is returned when a write exceeds MaxWikiPageBytes.
	ErrPageTooLarge = errors.New("wiki page exceeds 100KB limit; split into linked pages")
	// ErrSecretRejected is returned when content contains likely secrets/tokens.
	ErrSecretRejected = errors.New("content rejected: possible API key, token, or password detected")
)

var (
	wikiLinkRe = regexp.MustCompile(`\[\[([a-z0-9][a-z0-9_-]*)\]\]`)
	movedToRe  = regexp.MustCompile(`(?i)^MOVED TO \[\[([a-z0-9][a-z0-9_-]*)\]\]$`)
)

// WikiFrontmatter holds the structured YAML frontmatter required on every
// knowledge-wiki page.
type WikiFrontmatter struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Domain      string `json:"domain,omitempty"`
	Metadata    string `json:"metadata,omitempty"`
}

// WikiPage describes one Markdown file inside a WikiStore.
type WikiPage struct {
	Slug        string          `json:"slug"`
	RelPath     string          `json:"rel_path"`
	Path        string          `json:"path"`
	Frontmatter WikiFrontmatter `json:"frontmatter"`
	Body        string          `json:"body"`
	Raw         string          `json:"raw"`
	Hash        string          `json:"hash"`
	Bytes       int             `json:"bytes"`
	Lines       int             `json:"lines"`
	UpdatedAt   time.Time       `json:"updated_at"`
	Conflicts   int             `json:"conflicts"`
	MovedTo     string          `json:"moved_to,omitempty"`
}

// WikiSearchHit is one ranked match returned by WikiStore.Search.
type WikiSearchHit struct {
	Slug        string `json:"slug"`
	Description string `json:"description"`
	Domain      string `json:"domain,omitempty"`
	Snippet     string `json:"snippet"`
	Score       int    `json:"score"`
	HasConflict bool   `json:"has_conflict,omitempty"`
}

// WikiStore implements Anthropic's knowledge-wiki protocol over any local
// directory (personal ~/.agent_lite/workspace/wiki/ OR per-project
// ~/.agent_lite/workspace/projects/<id>/wiki/).
//
// Key guarantees:
//   - Plain Markdown files with YAML frontmatter (name, description, domain).
//   - Per-file SHA-256 optimistic CAS locking + UI editor locks (fixes the ~5%
//     concurrent-write line-drop issue noted in Anthropic's quickstart).
//   - Hard 100 KB per-page cap and zero-secret guard.
//   - MOVED TO [[slug]] stub merging & link repointing during Organizer runs.
//   - Deterministic _index.md (grouped by domain) and <=40 line SKILL.md guide.
type WikiStore struct {
	root        string
	name        string // slug for SKILL.md frontmatter (lowercase, digits, hyphens, <=64 chars)
	description string // one-paragraph description for SKILL.md
	mu          sync.RWMutex
	now         func() time.Time
	editing     map[string]bool

	files WikiFiles // nil writes the directory directly
}

// WikiFiles performs the file changes of a wiki that somebody else owns: the
// wiki of a Team Project as a member on the team server sees it. rel is a
// slash path below the wiki's directory.
type WikiFiles interface {
	WriteWikiFile(projectID, rel string, data []byte) error
	RemoveWikiFile(projectID, rel string) error
}

// projectWikiFiles binds WikiFiles to one project.
type projectWikiFiles struct {
	WikiFiles
	projectID string
}

// openOwnedWiki opens a wiki whose changes go through files. Opening it, and
// so every read, changes nothing.
func openOwnedWiki(dir, name, description, projectID string, files WikiFiles) *WikiStore {
	return &WikiStore{
		root: dir, name: sanitizeWikiName(name), description: strings.TrimSpace(description),
		now: time.Now, editing: map[string]bool{},
		files: projectWikiFiles{WikiFiles: files, projectID: projectID},
	}
}

func (w *WikiStore) relFile(path string) (string, error) {
	rel, err := filepath.Rel(w.root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("wiki path %q leaves the wiki", path)
	}
	return filepath.ToSlash(rel), nil
}

func (w *WikiStore) writeFile(path string, data []byte) error {
	b, owned := w.files.(projectWikiFiles)
	if !owned {
		return writeFileAtomic(path, data)
	}
	rel, err := w.relFile(path)
	if err != nil {
		return err
	}
	if cur, rerr := os.ReadFile(path); rerr == nil && string(cur) == string(data) {
		return nil
	}
	return b.WriteWikiFile(b.projectID, rel, data)
}

func (w *WikiStore) removeFile(path string) error {
	b, owned := w.files.(projectWikiFiles)
	if !owned {
		return os.Remove(path)
	}
	rel, err := w.relFile(path)
	if err != nil {
		return err
	}
	return b.RemoveWikiFile(b.projectID, rel)
}

// OpenWiki opens or initializes a Knowledge-Wiki rooted at dir.
func OpenWiki(dir, name, description string) *WikiStore {
	slug := sanitizeWikiName(name)
	if slug == "" {
		slug = "workspace-wiki"
	}
	desc := strings.TrimSpace(description)
	if desc == "" {
		desc = "Compiled local Markdown knowledge wiki with provenance, conflict markers, and _index.md navigation."
	}
	w := &WikiStore{
		root:        dir,
		name:        slug,
		description: desc,
		now:         time.Now,
		editing:     map[string]bool{},
	}
	_ = w.EnsureInitialized()
	return w
}

// Root returns the directory root of this WikiStore.
func (w *WikiStore) Root() string { return w.root }

// SetClock overrides the clock (used in tests).
func (w *WikiStore) SetClock(fn func() time.Time) {
	if fn != nil {
		w.mu.Lock()
		w.now = fn
		w.mu.Unlock()
	}
}

// SetEditing marks a slug as actively open in the UI editor so background
// Analyzer/Organizer runs never clobber human edits.
func (w *WikiStore) SetEditing(slug string, locked bool) {
	_, key, err := w.resolvePath(slug)
	if err != nil || key == "" {
		key = SanitizeSlug(slug)
	}
	if key == "" {
		return
	}
	w.mu.Lock()
	if locked {
		w.editing[key] = true
	} else {
		delete(w.editing, key)
	}
	w.mu.Unlock()
}

// IsEditing reports whether a slug currently holds a UI editor lock.
func (w *WikiStore) IsEditing(slug string) bool {
	_, key, err := w.resolvePath(slug)
	if err != nil || key == "" {
		key = SanitizeSlug(slug)
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.editing[key]
}

// EnsureInitialized creates the wiki directory, _index.md, and SKILL.md if missing.
func (w *WikiStore) EnsureInitialized() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := os.MkdirAll(w.root, 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(w.root, "_index.md")); os.IsNotExist(err) {
		if err := w.rebuildIndexLocked(); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(w.root, "SKILL.md")); os.IsNotExist(err) {
		if err := w.ensureSkillDocLocked(); err != nil {
			return err
		}
	}
	return nil
}

// ReadPage reads a wiki page by slug (or special names "_index", "SKILL", "profile").
func (w *WikiStore) ReadPage(slug string) (WikiPage, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.readPageLocked(slug)
}

func (w *WikiStore) readPageLocked(slug string) (WikiPage, error) {
	p, cleanSlug, err := w.resolvePath(slug)
	if err != nil {
		return WikiPage{}, err
	}
	rawBytes, err := os.ReadFile(p)
	if err != nil {
		return WikiPage{}, err
	}
	info, _ := os.Stat(p)
	var mod time.Time
	if info != nil {
		mod = info.ModTime()
	}
	return parseWikiPage(cleanSlug, p, w.root, string(rawBytes), mod), nil
}

// WritePage writes a wiki page with optional SHA-256 optimistic CAS check
// (pass expectedHash="" to bypass CAS when creating or forcing). Enforces
// 100KB cap, secret guard, UI edit lock, and normalized YAML frontmatter.
func (w *WikiStore) WritePage(slug string, fm WikiFrontmatter, body, expectedHash string) (WikiPage, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	p, cleanSlug, err := w.resolvePath(slug)
	if err != nil {
		return WikiPage{}, err
	}
	if w.editing[cleanSlug] {
		return WikiPage{}, ErrEditingLocked
	}
	raw := formatWikiPage(cleanSlug, fm, body)
	if len(raw) > MaxWikiPageBytes {
		return WikiPage{}, fmt.Errorf("%w (%d bytes)", ErrPageTooLarge, len(raw))
	}
	if secretPattern.MatchString(raw) {
		return WikiPage{}, ErrSecretRejected
	}
	if expectedHash != "" {
		curBytes, err := os.ReadFile(p)
		if err == nil && sha256Hex(string(curBytes)) != expectedHash {
			return WikiPage{}, ErrVersionConflict
		}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return WikiPage{}, err
	}
	if err := w.writeFile(p, []byte(raw)); err != nil {
		return WikiPage{}, err
	}
	if cleanSlug != "_index" && cleanSlug != "SKILL" {
		_ = w.rebuildIndexLocked()
	}
	return parseWikiPage(cleanSlug, p, w.root, raw, w.now()), nil
}

// AppendFact appends a single provenance-bearing fact line to a page safely
// under lock (preventing concurrent Analyzer line drops), creating the page
// with valid frontmatter if it does not yet exist.
func (w *WikiStore) AppendFact(slug string, fm WikiFrontmatter, factLine string) (WikiPage, error) {
	factLine = strings.TrimSpace(factLine)
	if factLine == "" {
		return WikiPage{}, errors.New("empty fact line")
	}
	if secretPattern.MatchString(factLine) {
		return WikiPage{}, ErrSecretRejected
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	p, cleanSlug, err := w.resolvePath(slug)
	if err != nil {
		return WikiPage{}, err
	}
	if w.editing[cleanSlug] {
		return WikiPage{}, ErrEditingLocked
	}

	var curFM WikiFrontmatter
	var curBody string
	if rawBytes, err := os.ReadFile(p); err == nil {
		parsed := parseWikiPage(cleanSlug, p, w.root, string(rawBytes), w.now())
		curFM = parsed.Frontmatter
		curBody = strings.TrimRight(parsed.Body, "\n")
		// Deduplicate exact or near-duplicate fact lines (stripping provenance suffixes).
		if containsLineFold(curBody, factLine) || containsNearDuplicateFact(curBody, factLine) {
			return parsed, nil
		}
	}
	if curFM.Name == "" {
		curFM.Name = cleanSlug
	}
	if curFM.Description == "" {
		curFM.Description = strings.TrimSpace(fm.Description)
	}
	if curFM.Domain == "" {
		curFM.Domain = strings.TrimSpace(fm.Domain)
	}
	if curFM.Metadata == "" {
		curFM.Metadata = strings.TrimSpace(fm.Metadata)
	}

	line := factLine
	if !strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "## ") && !strings.HasPrefix(line, "# ") {
		line = "- " + line
	}
	nextBody := line
	if curBody != "" {
		nextBody = curBody + "\n" + line
	}
	raw := formatWikiPage(cleanSlug, curFM, nextBody)
	if len(raw) > MaxWikiPageBytes {
		return WikiPage{}, fmt.Errorf("%w (%d bytes)", ErrPageTooLarge, len(raw))
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return WikiPage{}, err
	}
	if err := w.writeFile(p, []byte(raw)); err != nil {
		return WikiPage{}, err
	}
	_ = w.rebuildIndexLocked()
	return parseWikiPage(cleanSlug, p, w.root, raw, w.now()), nil
}

// ResolveConflict clears all CONFLICT: markers on a wiki page and optionally
// records a dated resolution bullet so conflicts can be cleanly closed out.
func (w *WikiStore) ResolveConflict(slug, resolution string) (WikiPage, error) {
	resolution = strings.TrimSpace(resolution)
	if resolution != "" && secretPattern.MatchString(resolution) {
		return WikiPage{}, ErrSecretRejected
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	p, cleanSlug, err := w.resolvePath(slug)
	if err != nil {
		return WikiPage{}, err
	}
	if w.editing[cleanSlug] {
		return WikiPage{}, ErrEditingLocked
	}
	rawBytes, err := os.ReadFile(p)
	if err != nil {
		return WikiPage{}, err
	}
	parsed := parseWikiPage(cleanSlug, p, w.root, string(rawBytes), w.now())
	var kept []string
	for _, line := range strings.Split(parsed.Body, "\n") {
		tr := strings.TrimLeft(strings.TrimSpace(line), "-* ")
		if strings.HasPrefix(strings.ToUpper(tr), "CONFLICT:") {
			continue
		}
		kept = append(kept, line)
	}
	nextBody := strings.TrimRight(strings.Join(kept, "\n"), "\n")
	if resolution != "" {
		line := resolution
		if !strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "## ") && !strings.HasPrefix(line, "# ") {
			line = "- " + line
		}
		if !strings.Contains(strings.ToLower(line), "resolved:") {
			line += fmt.Sprintf(" (resolved: %s)", w.now().Format("2006-01-02"))
		}
		if nextBody != "" {
			nextBody += "\n" + line
		} else {
			nextBody = line
		}
	}
	raw := formatWikiPage(cleanSlug, parsed.Frontmatter, nextBody)
	if len(raw) > MaxWikiPageBytes {
		return WikiPage{}, fmt.Errorf("%w (%d bytes)", ErrPageTooLarge, len(raw))
	}
	if err := w.writeFile(p, []byte(raw)); err != nil {
		return WikiPage{}, err
	}
	_ = w.rebuildIndexLocked()
	return parseWikiPage(cleanSlug, p, w.root, raw, w.now()), nil
}

// MergeAndStub implements Organizer's safe merge/rename protocol:
// merges all non-duplicate fact lines from srcSlug into dstSlug, repoints all
// [[srcSlug]] links across the wiki to [[dstSlug]], writes a "MOVED TO [[dstSlug]]"
// stub, and optionally removes stubs during PruneStubs().
func (w *WikiStore) MergeAndStub(srcSlug, dstSlug string, pruneStub bool) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	srcPath, cleanSrc, err := w.resolvePath(srcSlug)
	if err != nil {
		return 0, err
	}
	dstPath, cleanDst, err := w.resolvePath(dstSlug)
	if err != nil {
		return 0, err
	}
	if cleanSrc == cleanDst {
		return 0, nil
	}
	if w.editing[cleanSrc] || w.editing[cleanDst] {
		return 0, ErrEditingLocked
	}
	srcBytes, err := os.ReadFile(srcPath)
	if err != nil {
		return 0, err
	}
	srcPage := parseWikiPage(cleanSrc, srcPath, w.root, string(srcBytes), w.now())

	var dstPage WikiPage
	if dstBytes, err := os.ReadFile(dstPath); err == nil {
		dstPage = parseWikiPage(cleanDst, dstPath, w.root, string(dstBytes), w.now())
	} else {
		dstPage.Slug = cleanDst
		dstPage.Frontmatter = srcPage.Frontmatter
		dstPage.Frontmatter.Name = cleanDst
	}

	mergedBody := strings.TrimRight(dstPage.Body, "\n")
	for _, line := range strings.Split(srcPage.Body, "\n") {
		tr := strings.TrimSpace(line)
		if tr == "" {
			continue
		}
		if containsLineFold(mergedBody, tr) {
			continue
		}
		if mergedBody != "" {
			mergedBody += "\n"
		}
		mergedBody += line
	}
	if dstPage.Frontmatter.Description == "" {
		dstPage.Frontmatter.Description = srcPage.Frontmatter.Description
	}
	if dstPage.Frontmatter.Domain == "" {
		dstPage.Frontmatter.Domain = srcPage.Frontmatter.Domain
	}

	mergedRaw := formatWikiPage(cleanDst, dstPage.Frontmatter, mergedBody)
	if len(mergedRaw) > MaxWikiPageBytes {
		return 0, fmt.Errorf("%w (%d bytes)", ErrPageTooLarge, len(mergedRaw))
	}
	if err := w.writeFile(dstPath, []byte(mergedRaw)); err != nil {
		return 0, err
	}

	// Write single-line stub at old path, then repoint links across all pages.
	stub := fmt.Sprintf("MOVED TO [[%s]]\n", cleanDst)
	if err := w.writeFile(srcPath, []byte(stub)); err != nil {
		return 0, err
	}
	repointed := w.repointLinksLocked(cleanSrc, cleanDst)
	if pruneStub {
		_ = w.removeFile(srcPath)
	}
	_ = w.rebuildIndexLocked()
	return repointed, nil
}

// PruneStubs removes all "MOVED TO [[...]]" stub files left after an Organizer
// run, repointing any stray links first, and rebuilds _index.md and SKILL.md.
func (w *WikiStore) PruneStubs() (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	pages := w.listPagesLocked(true)
	pruned := 0
	for _, pg := range pages {
		if pg.MovedTo != "" {
			w.repointLinksLocked(pg.Slug, pg.MovedTo)
			if err := w.removeFile(pg.Path); err == nil {
				pruned++
			}
		}
	}
	if err := w.rebuildIndexLocked(); err != nil {
		return pruned, err
	}
	if err := w.ensureSkillDocLocked(); err != nil {
		return pruned, err
	}
	return pruned, nil
}

// ListPages returns all content pages in this wiki (excluding _index.md,
// SKILL.md, and MOVED TO stubs).
func (w *WikiStore) ListPages() []WikiPage {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.listPagesLocked(false)
}

func (w *WikiStore) listPagesLocked(includeStubs bool) []WikiPage {
	var out []WikiPage
	_ = filepath.WalkDir(w.root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		base := d.Name()
		if base == "_index.md" || base == "SKILL.md" || base == "_schema.md" {
			return nil
		}
		rawBytes, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		info, _ := d.Info()
		var mod time.Time
		if info != nil {
			mod = info.ModTime()
		}
		rel, _ := filepath.Rel(w.root, p)
		slug := strings.TrimSuffix(filepath.ToSlash(rel), ".md")
		pg := parseWikiPage(slug, p, w.root, string(rawBytes), mod)
		if pg.MovedTo != "" && !includeStubs {
			return nil
		}
		out = append(out, pg)
		return nil
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].Frontmatter.Domain != out[j].Frontmatter.Domain {
			return out[i].Frontmatter.Domain < out[j].Frontmatter.Domain
		}
		return out[i].Slug < out[j].Slug
	})
	return out
}

// RebuildIndex regenerates _index.md and SKILL.md deterministically.
func (w *WikiStore) RebuildIndex() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.rebuildIndexLocked(); err != nil {
		return err
	}
	return w.ensureSkillDocLocked()
}

func (w *WikiStore) rebuildIndexLocked() error {
	pages := w.listPagesLocked(false)
	groups := map[string][]WikiPage{}
	var domains []string
	for _, pg := range pages {
		dom := strings.TrimSpace(pg.Frontmatter.Domain)
		if dom == "" {
			dom = "General"
		}
		if _, ok := groups[dom]; !ok {
			domains = append(domains, dom)
		}
		groups[dom] = append(groups[dom], pg)
	}
	sort.Strings(domains)

	var sb strings.Builder
	sb.WriteString("# Knowledge Wiki Index\n\n")
	if len(pages) == 0 {
		sb.WriteString("_No compiled pages yet._\n")
	} else {
		for _, dom := range domains {
			fmt.Fprintf(&sb, "## %s\n", dom)
			for _, pg := range groups[dom] {
				desc := strings.TrimSpace(pg.Frontmatter.Description)
				if desc == "" {
					desc = firstBodySummary(pg.Body)
				}
				if desc == "" {
					desc = "Compiled knowledge page."
				}
				line := fmt.Sprintf("- [[%s]] — %s", pg.Slug, desc)
				if pg.Conflicts > 0 {
					line += fmt.Sprintf(" [CONFLICT:%d]", pg.Conflicts)
				}
				sb.WriteString(line + "\n")
			}
			sb.WriteByte('\n')
		}
	}
	return w.writeFile(filepath.Join(w.root, "_index.md"), []byte(sb.String()))
}

func (w *WikiStore) ensureSkillDocLocked() error {
	desc := strings.NewReplacer("<", "", ">", "", "\n", " ").Replace(strings.TrimSpace(w.description))
	desc = truncateUTF8Bytes(desc, 950)
	var sb strings.Builder
	fmt.Fprintf(&sb, "---\nname: %s\ndescription: %s\n---\n\n", w.name, desc)
	sb.WriteString("# How to Use This Knowledge Wiki\n\n")
	sb.WriteString("1. **Start at `_index.md`**: scan domains and `[[slug]]` summaries before opening individual pages.\n")
	sb.WriteString("2. **Follow `[[slug]]` links**: open only the 1–3 pages relevant to the question.\n")
	sb.WriteString("3. **Provenance & staleness**: every fact cites its date and source. Superseded facts read `was X until <date>, per <source>`.\n")
	sb.WriteString("4. **Conflict markers**: `CONFLICT:` marks an unresolved disagreement between sources (not an exhaustive guarantee). Never guess which side wins; cite both or verify raw sources.\n")
	sb.WriteString("5. **Verify before relying**: compiled wiki pages may lag behind live changes. Before quoting exact figures, dates, or clauses, re-check raw `sources/` or `session_search`.\n")
	return w.writeFile(filepath.Join(w.root, "SKILL.md"), []byte(sb.String()))
}

// ReadNavigationDigest returns a compact read-only digest of SKILL.md + _index.md
// suitable for tail dynamic context injection without mutating static prefixes.
func (w *WikiStore) ReadNavigationDigest(maxLines int) string {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if maxLines <= 0 {
		maxLines = 40
	}
	idxBytes, err := os.ReadFile(filepath.Join(w.root, "_index.md"))
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(idxBytes)), "\n")
	if len(lines) > maxLines {
		lines = append(lines[:maxLines], fmt.Sprintf("... (%d more lines; read _index.md for full list)", len(lines)-maxLines))
	}
	return strings.Join(lines, "\n")
}

// Search performs ranked keyword + CJK bigram search across all wiki pages.
func (w *WikiStore) Search(query string, limit int) []WikiSearchHit {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	if limit <= 0 {
		limit = 8
	}
	terms := wikiSearchTerms(query)
	if len(terms) == 0 {
		return nil
	}
	pages := w.ListPages()
	var hits []WikiSearchHit
	for _, pg := range pages {
		score, snippet := scoreWikiPage(pg, terms)
		if score <= 0 {
			continue
		}
		hits = append(hits, WikiSearchHit{
			Slug:        pg.Slug,
			Description: pg.Frontmatter.Description,
			Domain:      pg.Frontmatter.Domain,
			Snippet:     snippet,
			Score:       score,
			HasConflict: pg.Conflicts > 0,
		})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Slug < hits[j].Slug
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

func (w *WikiStore) repointLinksLocked(oldSlug, newSlug string) int {
	oldTag := "[[" + oldSlug + "]]"
	newTag := "[[" + newSlug + "]]"
	count := 0
	for _, pg := range w.listPagesLocked(false) {
		if !strings.Contains(pg.Raw, oldTag) {
			continue
		}
		updated := strings.ReplaceAll(pg.Raw, oldTag, newTag)
		if err := w.writeFile(pg.Path, []byte(updated)); err == nil {
			count++
		}
	}
	return count
}

func (w *WikiStore) resolvePath(slug string) (string, string, error) {
	trimmed := strings.TrimSpace(slug)
	switch trimmed {
	case "_index", "_index.md":
		return filepath.Join(w.root, "_index.md"), "_index", nil
	case "SKILL", "SKILL.md":
		return filepath.Join(w.root, "SKILL.md"), "SKILL", nil
	case "profile", "profile.md":
		return filepath.Join(w.root, "profile.md"), "profile", nil
	}
	parts := strings.Split(filepath.ToSlash(strings.TrimSuffix(trimmed, ".md")), "/")
	var cleanParts []string
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			continue
		}
		s := SanitizeSlug(part)
		if s != "" {
			cleanParts = append(cleanParts, s)
		}
	}
	if len(cleanParts) == 0 {
		return "", "", fmt.Errorf("invalid wiki slug %q", slug)
	}
	cleanSlug := strings.Join(cleanParts, "/")
	fullPath := filepath.Join(append([]string{w.root}, cleanParts...)...) + ".md"
	return fullPath, cleanSlug, nil
}

func parseWikiPage(slug, fullPath, root, raw string, mod time.Time) WikiPage {
	pg := WikiPage{
		Slug:      slug,
		Path:      fullPath,
		Raw:       raw,
		Hash:      sha256Hex(raw),
		Bytes:     len(raw),
		Lines:     countNonEmptyLines(raw),
		UpdatedAt: mod,
	}
	if rel, err := filepath.Rel(root, fullPath); err == nil {
		pg.RelPath = filepath.ToSlash(rel)
	}
	trimmed := strings.TrimSpace(raw)
	if m := movedToRe.FindStringSubmatch(trimmed); len(m) == 2 {
		pg.MovedTo = m[1]
		return pg
	}
	fm, body := splitFrontmatter(raw)
	if fm.Name == "" {
		fm.Name = slug
	}
	pg.Frontmatter = fm
	pg.Body = body
	pg.Conflicts = strings.Count(strings.ToUpper(body), "CONFLICT:")
	return pg
}

func splitFrontmatter(raw string) (WikiFrontmatter, string) {
	var fm WikiFrontmatter
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		return fm, strings.TrimSpace(norm)
	}
	rest := norm[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return fm, strings.TrimSpace(norm)
	}
	header := rest[:end]
	body := strings.TrimLeft(rest[end+4:], "\n")
	for _, line := range strings.Split(header, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "name":
			fm.Name = v
		case "description":
			fm.Description = v
		case "domain":
			fm.Domain = v
		case "metadata":
			fm.Metadata = v
		}
	}
	return fm, strings.TrimSpace(body)
}

func formatWikiPage(slug string, fm WikiFrontmatter, body string) string {
	if slug == "_index" || slug == "SKILL" {
		return strings.TrimRight(body, "\n") + "\n"
	}
	name := strings.TrimSpace(fm.Name)
	if name == "" {
		name = slug
	}
	desc := strings.ReplaceAll(strings.TrimSpace(fm.Description), "\n", " ")
	if desc == "" {
		desc = firstBodySummary(body)
	}
	var sb strings.Builder
	sb.WriteString("---\n")
	fmt.Fprintf(&sb, "name: %s\n", name)
	if desc != "" {
		fmt.Fprintf(&sb, "description: %s\n", desc)
	}
	if dom := strings.TrimSpace(fm.Domain); dom != "" {
		fmt.Fprintf(&sb, "domain: %s\n", dom)
	}
	if meta := strings.TrimSpace(fm.Metadata); meta != "" {
		fmt.Fprintf(&sb, "metadata: %s\n", meta)
	}
	sb.WriteString("---\n\n")
	sb.WriteString(strings.TrimSpace(body))
	sb.WriteByte('\n')
	return sb.String()
}

func sanitizeWikiName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	// Anthropic SKILL.md rule: lowercase letters, digits, hyphens only, <=64 chars, no "claude"/"anthropic".
	s = strings.ReplaceAll(s, "claude", "agent")
	s = strings.ReplaceAll(s, "anthropic", "local")
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 64 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func firstBodySummary(body string) string {
	for _, line := range strings.Split(body, "\n") {
		tr := strings.TrimSpace(line)
		if tr == "" || strings.HasPrefix(tr, "#") {
			continue
		}
		tr = strings.TrimLeft(tr, "-* ")
		if rs := []rune(tr); len(rs) > 100 {
			return string(rs[:100]) + "…"
		}
		return tr
	}
	return ""
}

// truncateUTF8Bytes trims s to at most maxBytes without splitting a multi-byte UTF-8 rune.
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

var (
	factProvenanceRe = regexp.MustCompile(`\s*[\(（]\s*(?:source|来源|resolved|updated|per|date|from)\s*[:：][^\)）]*[\)）]\s*$`)
	wikiLinkSlugRe   = regexp.MustCompile(`\[\[([^\[\]]+)\]\]`)
)

func isConflictBullet(line string) bool {
	tr := strings.TrimLeft(strings.TrimSpace(line), "-* ")
	return strings.HasPrefix(strings.ToUpper(tr), "CONFLICT:")
}

func normalizeFactCore(line string) string {
	s := strings.TrimLeft(strings.TrimSpace(line), "-* ")
	for {
		next := strings.TrimSpace(factProvenanceRe.ReplaceAllString(s, ""))
		if next == s {
			break
		}
		s = next
	}
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Han, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func factRuneBigrams(norm string) map[string]struct{} {
	rs := []rune(norm)
	out := make(map[string]struct{}, len(rs))
	if len(rs) < 2 {
		if len(rs) == 1 {
			out[string(rs)] = struct{}{}
		}
		return out
	}
	for i := 0; i < len(rs)-1; i++ {
		out[string(rs[i:i+2])] = struct{}{}
	}
	return out
}

func isNearDuplicateFact(existing, candidate string) bool {
	if isConflictBullet(existing) != isConflictBullet(candidate) {
		return false
	}
	a := normalizeFactCore(existing)
	b := normalizeFactCore(candidate)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) < 8 || len(rb) < 8 {
		return false
	}
	// Containment check when lengths are close (e.g. minor qualifier added).
	shorter, longer := len(ra), len(rb)
	if shorter > longer {
		shorter, longer = longer, shorter
	}
	if float64(shorter)/float64(longer) >= 0.8 && (strings.Contains(a, b) || strings.Contains(b, a)) {
		return true
	}
	ba := factRuneBigrams(a)
	bb := factRuneBigrams(b)
	inter := 0
	for k := range ba {
		if _, ok := bb[k]; ok {
			inter++
		}
	}
	union := len(ba) + len(bb) - inter
	if union == 0 {
		return false
	}
	return float64(inter)/float64(union) >= 0.78
}

func containsNearDuplicateFact(body, target string) bool {
	for _, l := range strings.Split(body, "\n") {
		tr := strings.TrimSpace(l)
		if tr == "" || strings.HasPrefix(tr, "#") {
			continue
		}
		if isNearDuplicateFact(tr, target) {
			return true
		}
	}
	return false
}

func containsLineFold(body, target string) bool {
	want := strings.ToLower(strings.TrimLeft(strings.TrimSpace(target), "-* "))
	if want == "" {
		return false
	}
	for _, l := range strings.Split(body, "\n") {
		got := strings.ToLower(strings.TrimLeft(strings.TrimSpace(l), "-* "))
		if got == want {
			return true
		}
	}
	return false
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func wikiSearchTerms(q string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	var word []rune
	var cjk []rune
	flushWord := func() {
		if len(word) > 0 {
			add(string(word))
			word = word[:0]
		}
	}
	flushCJK := func() {
		if len(cjk) == 1 {
			add(string(cjk))
		} else if len(cjk) >= 2 {
			add(string(cjk))
			for i := 0; i < len(cjk)-1; i++ {
				add(string(cjk[i : i+2]))
			}
		}
		cjk = cjk[:0]
	}
	for _, r := range q {
		switch {
		case r >= 0x4E00 && r <= 0x9FFF:
			flushWord()
			if isCJKStopRune(r) {
				flushCJK()
			} else {
				cjk = append(cjk, r)
			}
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			flushCJK()
			word = append(word, r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return out
}

func scoreWikiPage(pg WikiPage, terms []string) (int, string) {
	lowSlug := strings.ToLower(pg.Slug)
	lowDesc := strings.ToLower(pg.Frontmatter.Description)
	lowBody := strings.ToLower(pg.Body)
	score := 0
	for _, t := range terms {
		if strings.Contains(lowSlug, t) {
			score += 6
		}
		if strings.Contains(lowDesc, t) {
			score += 4
		}
		if strings.Contains(lowBody, t) {
			score += 2
		}
	}
	if score == 0 {
		return 0, ""
	}
	snippet := firstBodySummary(pg.Body)
	for _, line := range strings.Split(pg.Body, "\n") {
		lowLine := strings.ToLower(line)
		for _, t := range terms {
			if strings.Contains(lowLine, t) {
				tr := strings.TrimSpace(line)
				if rs := []rune(tr); len(rs) > 160 {
					tr = string(rs[:160]) + "…"
				}
				return score, tr
			}
		}
	}
	return score, snippet
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
