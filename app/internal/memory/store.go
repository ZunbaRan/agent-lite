// Package memory implements Agent Lite's local-first, human-readable Markdown
// memory layer inside a single unified personal workspace (~/.agent_lite/workspace/).
//
// Tiered architecture (inspired by OpenClaw, Meta Muse & Claude Code):
//   - L1 Global Core: USER.md (stable profile & preferences) + MEMORY.md (<=200-line router index)
//   - L2 Scoped Memory: memory/projects/<slug>.md & memory/areas/<slug>.md (loaded on demand)
//   - L3 Episodic Logs: memory/daily/YYYY-MM-DD.md (append-only; today + yesterday injected)
//   - Cold Archive: memory/archives/<slug>.md
package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	MaxCoreLines       = 200
	DefaultPromptRunes = 2400
)

// Entry describes one Markdown memory file in the workspace.
type Entry struct {
	Scope     string    `json:"scope"` // "user" | "core" | "project" | "area" | "daily" | "archive"
	Name      string    `json:"name"`  // slug or date, empty for user/core
	Title     string    `json:"title"` // first heading or name
	Path      string    `json:"path"`
	Preview   string    `json:"preview"`
	UpdatedAt time.Time `json:"updated_at"`
	Lines     int       `json:"lines"`
}

// Summary is a point-in-time inventory of the workspace memory layer.
type Summary struct {
	Root     string  `json:"root"`
	User     Entry   `json:"user"`
	Core     Entry   `json:"core"`
	Projects []Entry `json:"projects"`
	Areas    []Entry `json:"areas"`
	Daily    []Entry `json:"daily"`
	Archives []Entry `json:"archives"`
}

// SearchHit is one ranked match returned by Store.Search.
type SearchHit struct {
	Scope   string `json:"scope"`
	Name    string `json:"name"`
	Title   string `json:"title"`
	Snippet string `json:"snippet"`
	Score   int    `json:"score"`
}

// Store manages the Markdown memory files and workspace directories under root.
type Store struct {
	root string
	mu   sync.RWMutex
	now  func() time.Time
}

// DefaultWorkspaceDir returns ~/.agent_lite/workspace.
func DefaultWorkspaceDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return filepath.Join(".", ".agent_lite", "workspace")
	}
	return filepath.Join(home, ".agent_lite", "workspace")
}

// Open opens or initializes a Markdown memory workspace at root.
func Open(root string) *Store {
	if strings.TrimSpace(root) == "" {
		root = DefaultWorkspaceDir()
	}
	s := &Store{root: root, now: time.Now}
	_ = s.EnsureInitialized()
	return s
}

// Root returns the workspace root path on disk.
func (s *Store) Root() string { return s.root }

// SetClock overrides the clock (used in tests).
func (s *Store) SetClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

func (s *Store) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// EnsureInitialized creates the workspace directory layout and clean starter
// USER.md / MEMORY.md files if they do not exist yet. Never overwrites existing files.
func (s *Store) EnsureInitialized() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dirs := []string{
		s.root,
		filepath.Join(s.root, "memory", "daily"),
		filepath.Join(s.root, "memory", "projects"),
		filepath.Join(s.root, "memory", "areas"),
		filepath.Join(s.root, "memory", "archives"),
		filepath.Join(s.root, "projects"),
		filepath.Join(s.root, "inbox"),
		filepath.Join(s.root, "artifacts"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	userPath := filepath.Join(s.root, "USER.md")
	if _, err := os.Stat(userPath); os.IsNotExist(err) {
		starter := "# 用户画像与偏好\n\n- 称呼与风格：简洁直接、少废话\n- 常用工具：\n- 长期偏好：\n"
		if err := writeAtomic(userPath, []byte(starter)); err != nil {
			return err
		}
	}
	corePath := filepath.Join(s.root, "MEMORY.md")
	if _, err := os.Stat(corePath); os.IsNotExist(err) {
		starter := "# 核心记忆索引\n\n> 这里是全局长期记忆路由（保持精简 <= 200 行）。具体项目细节存放在 `memory/projects/` 按需读取。\n\n## 长期事实与共识\n\n## 活跃项目\n"
		if err := writeAtomic(corePath, []byte(starter)); err != nil {
			return err
		}
	}
	return nil
}

var (
	secretPattern = regexp.MustCompile(`(?i)(sk-[a-z0-9]{16,}|-----BEGIN [A-Z ]*PRIVATE KEY-----)`)
	slugSafeRe    = regexp.MustCompile(`[^a-zA-Z0-9\p{Han}_-]+`)
)

// SanitizeSlug normalizes a project/area name into a safe single-segment filename stem.
func SanitizeSlug(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimSuffix(raw, ".md")
	raw = slugSafeRe.ReplaceAllString(raw, "-")
	raw = strings.Trim(raw, "-_.")
	if r := []rune(raw); len(r) > 48 {
		raw = string(r[:48])
	}
	return strings.ToLower(raw)
}

func validateContent(content string) error {
	if secretPattern.MatchString(content) {
		return fmt.Errorf("refusing to write potential API key or private key into Markdown memory")
	}
	return nil
}

func (s *Store) resolvePath(scope, name string) (string, string, error) {
	scope = strings.ToLower(strings.TrimSpace(scope))
	name = strings.TrimSpace(name)
	switch scope {
	case "user":
		return filepath.Join(s.root, "USER.md"), "", nil
	case "core", "memory", "global":
		return filepath.Join(s.root, "MEMORY.md"), "", nil
	case "daily", "day", "log":
		if name == "" || name == "today" {
			name = s.currentTime().Format("2006-01-02")
		} else if name == "yesterday" {
			name = s.currentTime().AddDate(0, 0, -1).Format("2006-01-02")
		}
		if !isValidDateName(name) {
			return "", "", fmt.Errorf("daily memory name must be YYYY-MM-DD, today, or yesterday; got %q", name)
		}
		return filepath.Join(s.root, "memory", "daily", name+".md"), name, nil
	case "project", "projects":
		slug := SanitizeSlug(name)
		if slug == "" {
			return "", "", fmt.Errorf("project name is required")
		}
		return filepath.Join(s.root, "memory", "projects", slug+".md"), slug, nil
	case "area", "areas":
		slug := SanitizeSlug(name)
		if slug == "" {
			return "", "", fmt.Errorf("area name is required")
		}
		return filepath.Join(s.root, "memory", "areas", slug+".md"), slug, nil
	case "archive", "archives":
		slug := SanitizeSlug(name)
		if slug == "" {
			return "", "", fmt.Errorf("archive name is required")
		}
		return filepath.Join(s.root, "memory", "archives", slug+".md"), slug, nil
	default:
		return "", "", fmt.Errorf("unknown memory scope %q (valid: user, core, project, area, daily, archive)", scope)
	}
}

func isValidDateName(s string) bool {
	if len(s) != 10 {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// Read returns the full Markdown content and resolved path for (scope, name).
func (s *Store) Read(scope, name string) (string, string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, _, err := s.resolvePath(scope, name)
	if err != nil {
		return "", "", err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return "", p, nil
		}
		return "", p, err
	}
	return string(b), p, nil
}

// Write atomically replaces a memory file's contents.
func (s *Store) Write(scope, name, content string) (string, error) {
	if err := validateContent(content); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, slug, err := s.resolvePath(scope, name)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	text := strings.TrimSpace(content)
	if text != "" {
		text += "\n"
	}
	if err := writeAtomic(p, []byte(text)); err != nil {
		return "", err
	}
	if (scope == "project" || scope == "projects") && slug != "" {
		_ = os.MkdirAll(filepath.Join(s.root, "projects", slug), 0o700)
		s.ensureProjectIndexedLocked(slug, firstHeading(text, slug))
	}
	return p, nil
}

// Append adds a clean Markdown note (with timestamp for daily logs) to a memory file.
func (s *Store) Append(scope, name, note string) (string, error) {
	note = strings.TrimSpace(note)
	if note == "" {
		return "", fmt.Errorf("note content cannot be empty")
	}
	if err := validateContent(note); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, slug, err := s.resolvePath(scope, name)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	existing := ""
	if b, err := os.ReadFile(p); err == nil {
		existing = string(b)
	}
	isDaily := scope == "daily" || scope == "day" || scope == "log"
	if strings.TrimSpace(existing) == "" {
		switch {
		case isDaily:
			existing = fmt.Sprintf("# %s 记忆日志\n", slug)
		case scope == "project" || scope == "projects":
			existing = fmt.Sprintf("# 项目：%s\n", name)
		case scope == "area" || scope == "areas":
			existing = fmt.Sprintf("# 领域：%s\n", name)
		}
	}
	var entryLine string
	if isDaily {
		ts := s.currentTime().Format("15:04")
		if strings.Contains(note, "\n") {
			entryLine = fmt.Sprintf("\n### %s\n%s\n", ts, note)
		} else {
			clean := strings.TrimPrefix(strings.TrimPrefix(note, "- "), "* ")
			entryLine = fmt.Sprintf("- [%s] %s\n", ts, clean)
		}
	} else {
		if strings.HasPrefix(note, "#") || strings.HasPrefix(note, "- ") || strings.HasPrefix(note, "* ") {
			entryLine = note + "\n"
		} else {
			entryLine = "- " + note + "\n"
		}
	}
	if !strings.HasSuffix(existing, "\n") {
		existing += "\n"
	}
	if err := writeAtomic(p, []byte(existing+entryLine)); err != nil {
		return "", err
	}
	if (scope == "project" || scope == "projects") && slug != "" {
		_ = os.MkdirAll(filepath.Join(s.root, "projects", slug), 0o700)
		s.ensureProjectIndexedLocked(slug, firstHeading(existing, slug))
	}
	return p, nil
}

// CreateProject initializes a new scoped project memory file + workspace folder
// and registers it in MEMORY.md.
func (s *Store) CreateProject(title, goal string) (Entry, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return Entry{}, fmt.Errorf("project title is required")
	}
	slug := SanitizeSlug(title)
	if slug == "" {
		slug = fmt.Sprintf("proj-%d", s.currentTime().Unix()%100000)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s\n\n", title)
	fmt.Fprintf(&sb, "- 创建时间：%s\n", s.currentTime().Format("2006-01-02"))
	if g := strings.TrimSpace(goal); g != "" {
		fmt.Fprintf(&sb, "- 目标：%s\n", g)
	}
	sb.WriteString("\n## 关键进展与决策\n")
	p, err := s.Write("project", slug, sb.String())
	if err != nil {
		return Entry{}, err
	}
	return s.readEntry("project", slug, p), nil
}

// ArchiveProject moves memory/projects/<slug>.md to memory/archives/<slug>.md.
func (s *Store) ArchiveProject(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	src, slug, err := s.resolvePath("project", name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("project memory %q not found", slug)
	}
	dst := filepath.Join(s.root, "memory", "archives", slug+".md")
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.Rename(src, dst)
}

// FlushCompactionSummary writes a deduplicated compaction checkpoint into
// today's daily episodic log so long Main Chat history never loses key facts.
func (s *Store) FlushCompactionSummary(sessionLabel, summary string) error {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return nil
	}
	if secretPattern.MatchString(summary) {
		summary = secretPattern.ReplaceAllString(summary, "[REDACTED]")
	}
	if r := []rune(summary); len(r) > 1600 {
		summary = string(r[:1600]) + "…"
	}
	header := "对话压缩自动沉淀"
	if strings.TrimSpace(sessionLabel) != "" {
		header += "（" + strings.TrimSpace(sessionLabel) + "）"
	}
	_, err := s.Append("daily", "today", fmt.Sprintf("**%s**\n%s", header, summary))
	return err
}

func (s *Store) ensureProjectIndexedLocked(slug, title string) {
	corePath := filepath.Join(s.root, "MEMORY.md")
	b, err := os.ReadFile(corePath)
	if err != nil {
		return
	}
	txt := string(b)
	needle := "memory/projects/" + slug + ".md"
	if strings.Contains(txt, needle) {
		return
	}
	if title == "" {
		title = slug
	}
	line := fmt.Sprintf("- **%s**：见 `%s`\n", title, needle)
	if !strings.HasSuffix(txt, "\n") {
		txt += "\n"
	}
	if !strings.Contains(txt, "## 活跃项目") {
		txt += "\n## 活跃项目\n"
	}
	txt += line
	_ = writeAtomic(corePath, []byte(txt))
}

// List returns the full inventory of all memory tiers sorted by recency.
func (s *Store) List() Summary {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sum := Summary{
		Root: s.root,
		User: s.readEntry("user", "", filepath.Join(s.root, "USER.md")),
		Core: s.readEntry("core", "", filepath.Join(s.root, "MEMORY.md")),
	}
	sum.Projects = s.listDirLocked("project", filepath.Join(s.root, "memory", "projects"))
	sum.Areas = s.listDirLocked("area", filepath.Join(s.root, "memory", "areas"))
	sum.Daily = s.listDirLocked("daily", filepath.Join(s.root, "memory", "daily"))
	sum.Archives = s.listDirLocked("archive", filepath.Join(s.root, "memory", "archives"))
	return sum
}

func (s *Store) listDirLocked(scope, dir string) []Entry {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Entry
	for _, de := range des {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".md") {
			continue
		}
		name := strings.TrimSuffix(de.Name(), ".md")
		out = append(out, s.readEntry(scope, name, filepath.Join(dir, de.Name())))
	}
	sort.Slice(out, func(i, j int) bool {
		if scope == "daily" {
			return out[i].Name > out[j].Name // newest date first
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

func (s *Store) readEntry(scope, name, path string) Entry {
	e := Entry{Scope: scope, Name: name, Title: name, Path: path}
	fi, err := os.Stat(path)
	if err == nil {
		e.UpdatedAt = fi.ModTime()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if e.Title == "" {
			if scope == "user" {
				e.Title = "用户画像 (USER.md)"
			} else {
				e.Title = "核心记忆 (MEMORY.md)"
			}
		}
		return e
	}
	txt := string(b)
	e.Lines = strings.Count(txt, "\n")
	if len(txt) > 0 && !strings.HasSuffix(txt, "\n") {
		e.Lines++
	}
	e.Title = firstHeading(txt, name)
	if e.Title == "" {
		e.Title = filepath.Base(path)
	}
	e.Preview = firstMeaningfulLine(txt)
	return e
}

// Search performs a fast, local keyword-scored search across active memory tiers.
func (s *Store) Search(query string, limit int) []SearchHit {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	if limit <= 0 {
		limit = 8
	}
	tokens := searchTokens(query)
	if len(tokens) == 0 {
		return nil
	}
	sum := s.List()
	candidates := make([]Entry, 0, 2+len(sum.Projects)+len(sum.Areas)+len(sum.Daily))
	candidates = append(candidates, sum.User, sum.Core)
	candidates = append(candidates, sum.Projects...)
	candidates = append(candidates, sum.Areas...)
	candidates = append(candidates, sum.Daily...)

	qLower := strings.ToLower(query)
	var hits []SearchHit
	for _, e := range candidates {
		b, err := os.ReadFile(e.Path)
		if err != nil || len(b) == 0 {
			continue
		}
		txt := string(b)
		lower := strings.ToLower(txt)
		score := 0
		if strings.Contains(lower, qLower) {
			score += 10
		}
		for _, tok := range tokens {
			if strings.Contains(lower, tok) {
				score += 3
			}
			if strings.Contains(strings.ToLower(e.Title), tok) || strings.Contains(strings.ToLower(e.Name), tok) {
				score += 4
			}
		}
		if score == 0 {
			continue
		}
		if e.Scope == "core" || e.Scope == "user" || e.Scope == "project" {
			score += 2
		}
		hits = append(hits, SearchHit{
			Scope:   e.Scope,
			Name:    e.Name,
			Title:   e.Title,
			Snippet: extractSnippet(txt, tokens, 260),
			Score:   score,
		})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Title < hits[j].Title
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

// PromptSnapshot returns a compact, budget-capped Markdown digest of the user's
// persistent memory (L1 USER.md + MEMORY.md index + today/yesterday daily logs
// + available project slugs) for injection into the system prompt.
func (s *Store) PromptSnapshot(maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = DefaultPromptRunes
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	var parts []string
	if b, err := os.ReadFile(filepath.Join(s.root, "USER.md")); err == nil {
		if u := trimStarterNoise(string(b)); u != "" {
			parts = append(parts, "### USER.md\n"+truncateLines(u, 40))
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.root, "MEMORY.md")); err == nil {
		if m := trimStarterNoise(string(b)); m != "" {
			parts = append(parts, "### MEMORY.md\n"+truncateLines(m, 140))
		}
	}
	// Progressive index of scoped project & area memories (just slugs + titles).
	projs := s.listDirLocked("project", filepath.Join(s.root, "memory", "projects"))
	if len(projs) > 0 {
		var items []string
		for _, p := range projs {
			items = append(items, fmt.Sprintf("%s (%s)", p.Name, p.Title))
		}
		parts = append(parts, "### Scoped project memories (load on demand via memory read)\n- "+strings.Join(items, ", "))
	}
	// Inject today's & yesterday's daily logs for effortless temporal continuity.
	now := s.currentTime()
	for _, d := range []string{now.Format("2006-01-02"), now.AddDate(0, 0, -1).Format("2006-01-02")} {
		p := filepath.Join(s.root, "memory", "daily", d+".md")
		if b, err := os.ReadFile(p); err == nil {
			if txt := strings.TrimSpace(string(b)); txt != "" {
				parts = append(parts, fmt.Sprintf("### Daily log (%s)\n%s", d, tailRunes(txt, 550)))
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	out := strings.Join(parts, "\n\n")
	if r := []rune(out); len(r) > maxRunes {
		out = string(r[:maxRunes]) + "\n…(more available via `memory` tool)"
	}
	return out
}

func trimStarterNoise(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// Keep even starter files concise; skip empty trailing bullet lines.
	var kept []string
	for _, ln := range strings.Split(s, "\n") {
		t := strings.TrimSpace(ln)
		if t == "- 常用工具：" || t == "- 长期偏好：" {
			continue
		}
		kept = append(kept, ln)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

func truncateLines(s string, maxLines int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= maxLines {
		return s
	}
	return strings.Join(lines[:maxLines], "\n") + "\n…"
}

func tailRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return "…" + string(r[len(r)-max:])
}

func firstHeading(md, fallback string) string {
	for _, ln := range strings.Split(md, "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "#") {
			h := strings.TrimSpace(strings.TrimLeft(t, "#"))
			if h != "" {
				return h
			}
		}
	}
	return fallback
}

func firstMeaningfulLine(md string) string {
	for _, ln := range strings.Split(md, "\n") {
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, ">") {
			continue
		}
		t = strings.TrimPrefix(strings.TrimPrefix(t, "- "), "* ")
		if r := []rune(t); len(r) > 84 {
			return string(r[:84]) + "…"
		}
		return t
	}
	return ""
}

func searchTokens(query string) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []string
	seen := map[string]bool{}
	addTok := func(t string) {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, t)
	}
	for _, f := range strings.FieldsFunc(q, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",.;:!?/\\()[]{}\"'，。；：！？、（）", r)
	}) {
		if len([]rune(f)) >= 2 {
			addTok(f)
		}
		// For CJK phrases without spaces, also add overlapping 2-rune bigrams.
		rs := []rune(f)
		if len(rs) > 2 && hasCJK(f) {
			for i := 0; i < len(rs)-1 && i < 12; i++ {
				if unicode.Is(unicode.Han, rs[i]) && unicode.Is(unicode.Han, rs[i+1]) {
					addTok(string(rs[i : i+2]))
				}
			}
		}
	}
	if len(out) == 0 && q != "" {
		addTok(q)
	}
	return out
}

func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func extractSnippet(md string, tokens []string, maxRunes int) string {
	lines := strings.Split(md, "\n")
	bestIdx := 0
	bestScore := -1
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		low := strings.ToLower(t)
		sc := 0
		for _, tok := range tokens {
			if strings.Contains(low, tok) {
				sc++
			}
		}
		if sc > bestScore {
			bestScore = sc
			bestIdx = i
		}
	}
	start := max(0, bestIdx-1)
	end := min(len(lines), bestIdx+3)
	snip := strings.TrimSpace(strings.Join(lines[start:end], " "))
	if r := []rune(snip); len(r) > maxRunes {
		return string(r[:maxRunes]) + "…"
	}
	return snip
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".mem-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}
