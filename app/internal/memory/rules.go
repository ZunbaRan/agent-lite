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

	"agentlite/internal/store"
)

// RuleItem describes one rule document in the 3-tier Rules governance hierarchy
// (PRD Chapter 6):
//   1. Global Mandatory (org/AGENTS.md) — Locked, highest priority, never bypassable
//   2. Global Optional (org/rules/<slug>.md) — Toggleable by business domain
//   3. Personal (USER.md) & Project (projects/<id>/AGENTS.md) — Subordinated
type RuleItem struct {
	Slug      string    `json:"slug"`
	Title     string    `json:"title"`
	Tier      string    `json:"tier"` // "mandatory" | "optional" | "personal" | "project"
	Enabled   bool      `json:"enabled"`
	Locked    bool      `json:"locked,omitempty"`
	Path      string    `json:"path"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updated_at"`
}

// RulesSnapshot is a complete point-in-time view of all 3 rule tiers.
type RulesSnapshot struct {
	Mandatory RuleItem   `json:"mandatory"`
	Optional  []RuleItem `json:"optional"`
	Personal  RuleItem   `json:"personal"`
}

const defaultMandatoryRules = `# Global Mandatory Rules (Locked · Highest Priority)
- Destructive actions, compliance purges, and irreversible external sends MUST obtain explicit user confirmation first.
- Never store or leak API keys, credentials, secrets, or raw clipboard history.
- Before citing exact contract clauses, amounts, dates, or legal conclusions, verify against raw source files or verbatim transcripts.
- Lower-tier rules (optional domain rules, personal preferences, project AGENTS.md, or single-turn instructions) are strictly subordinated to these mandatory rules.
`

func (s *Store) orgDir() string {
	return filepath.Join(s.root, "org")
}

func (s *Store) orgRulesDir() string {
	return filepath.Join(s.root, "org", "rules")
}

func (s *Store) orgEnabledPath() string {
	return filepath.Join(s.root, "org", "_enabled.json")
}

// EnsureRulesInitialized creates org/AGENTS.md and org/rules/ if absent.
func (s *Store) EnsureRulesInitialized() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureRulesLocked()
}

func (s *Store) ensureRulesLocked() error {
	if err := os.MkdirAll(s.orgRulesDir(), 0o700); err != nil {
		return err
	}
	mandPath := filepath.Join(s.orgDir(), "AGENTS.md")
	if _, err := os.Stat(mandPath); os.IsNotExist(err) {
		if err := writeFileAtomic(mandPath, []byte(defaultMandatoryRules)); err != nil {
			return err
		}
	}
	return nil
}

// readEnabledOptionalLocked reads org/_enabled.json. A missing file means no
// optional rule is on. Any other read error, or JSON that does not parse, is
// returned (with the original copied aside when it could be read) so callers
// never save a fresh, nearly empty map over the user's toggles.
func (s *Store) readEnabledOptionalLocked() (map[string]bool, error) {
	out := map[string]bool{}
	p := s.orgEnabledPath()
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("memory: read %s (left untouched): %w", p, err)
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, corruptFileError(p, s.currentTime(), fmt.Errorf("memory: %s is not valid JSON: %w", p, err))
	}
	if out == nil {
		out = map[string]bool{}
	}
	return out, nil
}

// peekEnabledOptionalLocked reads org/_enabled.json for display and prompt
// assembly, which write nothing: an unreadable or malformed file shows every
// optional rule as off, and the file stays as it is for the next write to
// refuse.
func (s *Store) peekEnabledOptionalLocked() map[string]bool {
	out := map[string]bool{}
	b, err := os.ReadFile(s.orgEnabledPath())
	if err != nil {
		return out
	}
	if json.Unmarshal(b, &out) != nil || out == nil {
		return map[string]bool{}
	}
	return out
}

// corruptFileError copies the file at p, which could not be used because of
// cause, to <p>.corrupt-<time> and returns an error that tells the caller not
// to write over it. The original is left as it is.
func corruptFileError(p string, at time.Time, cause error) error {
	backup, err := preserveCorruptFile(p, at)
	if err != nil {
		return fmt.Errorf("%w (left untouched; backup failed: %v)", cause, err)
	}
	return fmt.Errorf("%w (left untouched; a copy was kept at %s)", cause, backup)
}

// preserveCorruptFile copies the file at path aside via store.PreserveCorrupt (one copy
// per distinct corrupt content, never one per failed load).
func preserveCorruptFile(path string, at time.Time) (string, error) {
	return store.PreserveCorrupt(path, at)
}

func (s *Store) saveEnabledOptionalLocked(m map[string]bool) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.orgEnabledPath(), b)
}

func extractRuleTitle(slug, content string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# ") {
			t := strings.TrimSpace(strings.TrimPrefix(line, "# "))
			if t != "" {
				return t
			}
		}
	}
	return slug
}

// ListRules returns all 3 rule tiers (Mandatory, Optional, Personal) in priority order.
func (s *Store) ListRules() RulesSnapshot {
	s.mu.Lock()
	_ = s.ensureRulesLocked()
	s.mu.Unlock()

	s.mu.RLock()
	defer s.mu.RUnlock()

	var snap RulesSnapshot
	// Tier 1: Mandatory (org/AGENTS.md)
	mandPath := filepath.Join(s.orgDir(), "AGENTS.md")
	mandContent := defaultMandatoryRules
	var mandMod time.Time
	if b, err := os.ReadFile(mandPath); err == nil {
		mandContent = string(b)
	}
	if fi, err := os.Stat(mandPath); err == nil {
		mandMod = fi.ModTime()
	}
	snap.Mandatory = RuleItem{
		Slug:      "global-mandatory",
		Title:     extractRuleTitle("Global Mandatory Rules", mandContent),
		Tier:      "mandatory",
		Enabled:   true,
		Locked:    true,
		Path:      mandPath,
		Content:   strings.TrimSpace(mandContent),
		UpdatedAt: mandMod,
	}

	// Tier 2: Optional (org/rules/*.md)
	enabled := s.peekEnabledOptionalLocked()
	if entries, err := os.ReadDir(s.orgRulesDir()); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			slug := strings.TrimSuffix(e.Name(), ".md")
			p := filepath.Join(s.orgRulesDir(), e.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			var mod time.Time
			if fi, err := e.Info(); err == nil {
				mod = fi.ModTime()
			}
			body := strings.TrimSpace(string(b))
			snap.Optional = append(snap.Optional, RuleItem{
				Slug:      slug,
				Title:     extractRuleTitle(slug, body),
				Tier:      "optional",
				Enabled:   enabled[slug],
				Locked:    false,
				Path:      p,
				Content:   body,
				UpdatedAt: mod,
			})
		}
		sort.Slice(snap.Optional, func(i, j int) bool {
			if snap.Optional[i].Enabled != snap.Optional[j].Enabled {
				return snap.Optional[i].Enabled
			}
			return snap.Optional[i].Slug < snap.Optional[j].Slug
		})
	}

	// Tier 3: Personal (USER.md)
	userPath := filepath.Join(s.root, "USER.md")
	var userBody string
	var userMod time.Time
	if b, err := os.ReadFile(userPath); err == nil {
		userBody = strings.TrimSpace(string(b))
	}
	if fi, err := os.Stat(userPath); err == nil {
		userMod = fi.ModTime()
	}
	snap.Personal = RuleItem{
		Slug:      "personal",
		Title:     "个人规则（USER.md）",
		Tier:      "personal",
		Enabled:   true,
		Locked:    false,
		Path:      userPath,
		Content:   userBody,
		UpdatedAt: userMod,
	}
	return snap
}

// SetOptionalRule creates or updates a toggleable Layer 2 optional rulebook in org/rules/<slug>.md.
func (s *Store) SetOptionalRule(slug, title, content string, enabled bool) (RuleItem, error) {
	sl := SanitizeSlug(slug)
	if sl == "" {
		sl = SanitizeSlug(title)
	}
	if sl == "" {
		return RuleItem{}, errors.New("rule slug or title is required")
	}
	if secretPattern.MatchString(content) {
		return RuleItem{}, ErrSecretRejected
	}
	if conflicts := CheckRuleConflict(content); len(conflicts) > 0 {
		return RuleItem{}, fmt.Errorf("rule conflicts with locked mandatory redlines: %s", strings.Join(conflicts, "; "))
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRulesLocked(); err != nil {
		return RuleItem{}, err
	}
	en, err := s.readEnabledOptionalLocked()
	if err != nil {
		return RuleItem{}, err
	}
	body := strings.TrimSpace(content)
	if title != "" && !strings.HasPrefix(body, "# ") {
		body = "# " + strings.TrimSpace(title) + "\n\n" + body
	}
	body += "\n"
	p := filepath.Join(s.orgRulesDir(), sl+".md")
	if err := writeFileAtomic(p, []byte(body)); err != nil {
		return RuleItem{}, err
	}
	en[sl] = enabled
	if err := s.saveEnabledOptionalLocked(en); err != nil {
		return RuleItem{}, err
	}
	return RuleItem{
		Slug:      sl,
		Title:     extractRuleTitle(sl, body),
		Tier:      "optional",
		Enabled:   enabled,
		Path:      p,
		Content:   strings.TrimSpace(body),
		UpdatedAt: s.currentTime(),
	}, nil
}

// ToggleOptionalRule switches a Layer 2 optional rulebook on or off.
func (s *Store) ToggleOptionalRule(slug string, enabled bool) (RuleItem, error) {
	sl := SanitizeSlug(slug)
	if sl == "" {
		return RuleItem{}, errors.New("rule slug is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := filepath.Join(s.orgRulesDir(), sl+".md")
	b, err := os.ReadFile(p)
	if err != nil {
		return RuleItem{}, fmt.Errorf("optional rule %q not found", sl)
	}
	en, err := s.readEnabledOptionalLocked()
	if err != nil {
		return RuleItem{}, err
	}
	en[sl] = enabled
	if err := s.saveEnabledOptionalLocked(en); err != nil {
		return RuleItem{}, err
	}
	body := strings.TrimSpace(string(b))
	return RuleItem{
		Slug:      sl,
		Title:     extractRuleTitle(sl, body),
		Tier:      "optional",
		Enabled:   enabled,
		Path:      p,
		Content:   body,
		UpdatedAt: s.currentTime(),
	}, nil
}

// DeleteOptionalRule removes a Layer 2 optional rulebook.
func (s *Store) DeleteOptionalRule(slug string) error {
	sl := SanitizeSlug(slug)
	if sl == "" {
		return errors.New("rule slug is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	en, err := s.readEnabledOptionalLocked()
	if err != nil {
		return err
	}
	p := filepath.Join(s.orgRulesDir(), sl+".md")
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	delete(en, sl)
	return s.saveEnabledOptionalLocked(en)
}

// AppendMandatoryRule appends a confirmed rule line to Layer 1 org/AGENTS.md.
// Callers MUST gate this behind explicit user/admin confirmation (PRD Ch. 6).
func (s *Store) AppendMandatoryRule(ruleLine string) (string, error) {
	line := strings.TrimSpace(ruleLine)
	if line == "" {
		return "", errors.New("rule content is required")
	}
	if secretPattern.MatchString(line) {
		return "", ErrSecretRejected
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRulesLocked(); err != nil {
		return "", err
	}
	p := filepath.Join(s.orgDir(), "AGENTS.md")
	cur, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		// Appending to what could not be read would replace the locked rules
		// with this one line.
		return "", fmt.Errorf("memory: read %s (left untouched): %w", p, err)
	}
	if !strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "#") {
		line = "- " + line
	}
	next := strings.TrimRight(string(cur), "\n") + "\n" + line + "\n"
	if err := writeFileAtomic(p, []byte(next)); err != nil {
		return "", err
	}
	return p, nil
}

// CheckRuleConflict flags obvious attempts by lower-tier rules (optional,
// personal, or project AGENTS.md) to override locked Layer 1 global redlines.
func CheckRuleConflict(content string) []string {
	low := strings.ToLower(content)
	checks := []struct {
		needles []string
		reason  string
	}{
		{
			needles: []string{"skip confirmation", "bypass confirm", "disable confirm", "无需确认直接发", "跳过确认直接", "绕过审批", "免审批对外发送"},
			reason:  "cannot bypass mandatory user confirmation / approval redlines",
		},
		{
			needles: []string{"read clipboard history", "dump clipboard", "读取剪贴板历史", "忽略保密红线", "ignore mandatory rules", "覆盖全局强制规则"},
			reason:  "cannot override privacy or locked mandatory rules",
		},
	}
	var out []string
	for _, c := range checks {
		for _, nd := range c.needles {
			if strings.Contains(low, nd) {
				out = append(out, c.reason)
				break
			}
		}
	}
	return out
}

// RenderActiveRulesBlock formats Layer 1 (Mandatory) + enabled Layer 2 (Optional)
// for KV-Cache-safe prompt injection, and returns the list of active rule titles
// for CTX-05 context assembly receipts.
func (s *Store) RenderActiveRulesBlock() (text string, activeNames []string) {
	snap := s.ListRules()
	var sb strings.Builder
	sb.WriteString("Rule Priority: Global Mandatory (Locked) > Global Optional (Enabled) > Personal (USER.md) > Project (AGENTS.md) > Ad-Hoc.\n")
	if snap.Mandatory.Content != "" {
		sb.WriteString("[tier1_mandatory_rules (LOCKED)]\n")
		sb.WriteString(snap.Mandatory.Content)
		sb.WriteString("\n")
		activeNames = append(activeNames, "L1:"+snap.Mandatory.Title)
	}
	for _, opt := range snap.Optional {
		if !opt.Enabled {
			continue
		}
		fmt.Fprintf(&sb, "[tier2_optional_rule: %s]\n%s\n", opt.Slug, opt.Content)
		activeNames = append(activeNames, "L2:"+opt.Title)
	}
	if snap.Personal.Content != "" {
		activeNames = append(activeNames, "L3:USER.md")
	}
	return strings.TrimSpace(sb.String()), activeNames
}
