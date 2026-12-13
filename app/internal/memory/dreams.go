package memory

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	// DreamStatusPending indicates a dream consolidation proposal awaiting review.
	DreamStatusPending = "pending"
	// DreamStatusApplied indicates a proposal whose changes were applied to live memory.
	DreamStatusApplied = "applied"
	// DreamStatusDiscarded indicates a proposal rejected without modifying live memory.
	DreamStatusDiscarded = "discarded"

	dreamProposalsDirName = ".dream_proposals"
	dreamBackupsDirName   = ".dream_backups"
	dreamMaxDailyScan     = 30
	dreamStaleDays        = 90
	dreamStaleDailyDays   = 30
)

// DreamTopic represents a recurring topic discovered across multiple daily
// notes that does not yet have a dedicated Knowledge-Wiki page.
type DreamTopic struct {
	Slug     string   `json:"slug"`
	Title    string   `json:"title"`
	Mentions int      `json:"mentions"`
	Snippets []string `json:"snippets,omitempty"`
}

// DreamProposal is a non-destructive, clone-first consolidation preview built
// from live USER.md, daily notes, and existing wiki pages without mutating any
// live memory file until ApplyDreamProposal is explicitly called.
type DreamProposal struct {
	ID                string       `json:"id"`
	CreatedAt         time.Time    `json:"created_at"`
	Status            string       `json:"status"` // "pending" | "applied" | "discarded"
	DuplicatesRemoved int          `json:"duplicates_removed"`
	StaleCount        int          `json:"stale_count"`
	PromotedTopics    []DreamTopic `json:"promoted_topics,omitempty"`
	OriginalUserMD    string       `json:"original_user_md"`
	ProposedUserMD    string       `json:"proposed_user_md"`
	Summary           string       `json:"summary"`
}

var (
	dreamHashTagRe    = regexp.MustCompile(`(?:^|[\s,(（\[;；])#([\p{L}\p{N}][\p{L}\p{N}_-]{1,47})`)
	dreamWikiLinkRe   = regexp.MustCompile(`\[\[([^\[\]\n]{2,64})\]\]`)
	dreamBoldPhraseRe = regexp.MustCompile(`\*\*([^\*\n]{2,48})\*\*`)
	dreamISODateRe    = regexp.MustCompile(`\b(20\d{2}-\d{2}-\d{2})\b`)
	dreamLeadTimeRe   = regexp.MustCompile(`^(?:\[\d{2}:\d{2}\]|\d{4}-\d{2}-\d{2}(?:\s+\d{2}:\d{2})?|\d{2}:\d{2})\s*(?:[·•:\-—]\s*)?`)
	dreamBulletRe     = regexp.MustCompile(`^(\s*(?:[-*•]|\d+[.)])\s+)(.*)$`)
)

// BuildDreamProposal runs a fast (<10ms), zero-LLM, non-destructive analysis
// over snapshots of USER.md, recent daily/*.md logs, and existing wiki/*.md
// pages. It never modifies any live memory file; it persists the proposal JSON
// under <root>/.dream_proposals/<id>.json and returns it.
func (s *Store) BuildDreamProposal() (*DreamProposal, error) {
	s.mu.RLock()
	now := s.currentTime().UTC()
	userBytes, err := os.ReadFile(filepath.Join(s.root, "USER.md"))
	if err != nil && !os.IsNotExist(err) {
		s.mu.RUnlock()
		return nil, fmt.Errorf("read USER.md: %w", err)
	}
	originalUserMD := string(userBytes)

	dailyDocs, staleDailyCount := s.snapshotRecentDailyLocked(now)
	existingWikiSlugs := s.snapshotExistingWikiSlugsLocked()
	profileBytes, _ := os.ReadFile(filepath.Join(s.root, "wiki", "profile.md"))
	s.mu.RUnlock()

	proposedUserMD, dupsRemoved, staleUserLines := deduplicateUserMarkdown(originalUserMD, now)
	proposedUserMD, profileSynced := mergeWikiProfileIntoUserMD(proposedUserMD, string(profileBytes))
	promoted := discoverPromotedTopics(dailyDocs, existingWikiSlugs)
	staleTotal := staleUserLines + staleDailyCount

	prop := &DreamProposal{
		ID:                newDreamProposalID(now),
		CreatedAt:         now,
		Status:            DreamStatusPending,
		DuplicatesRemoved: dupsRemoved,
		StaleCount:        staleTotal,
		PromotedTopics:    promoted,
		OriginalUserMD:    originalUserMD,
		ProposedUserMD:    proposedUserMD,
		Summary:           buildDreamSummary(dupsRemoved, staleTotal, len(promoted), profileSynced),
	}

	if err := s.saveDreamProposal(prop); err != nil {
		return nil, err
	}
	return prop, nil
}

// ListDreamProposals returns all saved dream proposals ordered newest-first.
func (s *Store) ListDreamProposals() ([]DreamProposal, error) {
	dir := filepath.Join(s.root, dreamProposalsDirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []DreamProposal{}, nil
		}
		return nil, err
	}
	proposals := make([]DreamProposal, 0, len(entries))
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		b, rerr := os.ReadFile(filepath.Join(dir, de.Name()))
		if rerr != nil {
			continue
		}
		var p DreamProposal
		if uerr := json.Unmarshal(b, &p); uerr != nil || p.ID == "" {
			continue
		}
		proposals = append(proposals, p)
	}
	sort.Slice(proposals, func(i, j int) bool {
		if !proposals[i].CreatedAt.Equal(proposals[j].CreatedAt) {
			return proposals[i].CreatedAt.After(proposals[j].CreatedAt)
		}
		return proposals[i].ID > proposals[j].ID
	})
	return proposals, nil
}

// GetDreamProposal loads a single saved dream proposal by ID.
func (s *Store) GetDreamProposal(id string) (*DreamProposal, error) {
	path, err := s.dreamProposalPath(id)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("dream proposal %q not found", id)
		}
		return nil, err
	}
	var p DreamProposal
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("parse dream proposal %q: %w", id, err)
	}
	return &p, nil
}

// ApplyDreamProposal backs up live USER.md to <root>/.dream_backups/USER-<ts>.md,
// atomically writes ProposedUserMD to USER.md, creates initial wiki/<slug>.md
// pages for each PromotedTopic that does not already exist, and marks the
// proposal as applied.
func (s *Store) ApplyDreamProposal(id string) (backupPath string, err error) {
	propPath, err := s.dreamProposalPath(id)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	rawProp, err := os.ReadFile(propPath)
	if err != nil {
		s.mu.Unlock()
		if os.IsNotExist(err) {
			return "", fmt.Errorf("dream proposal %q not found", id)
		}
		return "", err
	}
	var prop DreamProposal
	if err := json.Unmarshal(rawProp, &prop); err != nil {
		s.mu.Unlock()
		return "", fmt.Errorf("parse dream proposal %q: %w", id, err)
	}
	if prop.Status != DreamStatusPending {
		s.mu.Unlock()
		return "", fmt.Errorf("dream proposal %q cannot be applied (status=%s)", id, prop.Status)
	}
	if err := validateContent(prop.ProposedUserMD); err != nil {
		s.mu.Unlock()
		return "", err
	}
	if s.editing["user:"] {
		s.mu.Unlock()
		return "", fmt.Errorf("%w: USER.md is currently open in user editor", ErrEditingLocked)
	}

	now := s.currentTime().UTC()

	// 1. Verify live USER.md still matches prop.OriginalUserMD before mutating,
	// then write a timestamped backup copy of live USER.md.
	userPath := filepath.Join(s.root, "USER.md")
	liveUserBytes, rerr := os.ReadFile(userPath)
	if rerr != nil && !os.IsNotExist(rerr) {
		s.mu.Unlock()
		return "", fmt.Errorf("read live USER.md for backup: %w", rerr)
	}
	if string(liveUserBytes) != prop.OriginalUserMD {
		s.mu.Unlock()
		return "", fmt.Errorf("%w: USER.md changed since dream proposal %q was built", ErrVersionConflict, id)
	}
	backupPath = s.uniqueBackupPathLocked(now)
	if err := writeAtomic(backupPath, liveUserBytes); err != nil {
		s.mu.Unlock()
		return "", fmt.Errorf("write USER.md backup: %w", err)
	}

	// 2. Atomically write ProposedUserMD to USER.md.
	nextUser := prop.ProposedUserMD
	if strings.TrimSpace(nextUser) != "" && !strings.HasSuffix(nextUser, "\n") {
		nextUser += "\n"
	}
	if err := writeAtomic(userPath, []byte(nextUser)); err != nil {
		s.mu.Unlock()
		return backupPath, fmt.Errorf("write USER.md: %w", err)
	}

	// 3. Promote recurring topics into wiki/<slug>.md ONLY if not already existing.
	wikiDir := filepath.Join(s.root, "wiki")
	promotedCreated := 0
	for _, topic := range prop.PromotedTopics {
		slug := SanitizeSlug(topic.Slug)
		if slug == "" {
			slug = SanitizeSlug(topic.Title)
		}
		if slug == "" || slug == "_index" || slug == "skill" || slug == "_schema" {
			continue
		}
		pagePath := filepath.Join(wikiDir, slug+".md")
		if _, statErr := os.Stat(pagePath); statErr == nil {
			// Never overwrite an existing wiki page.
			continue
		}
		pageContent := renderPromotedWikiPage(slug, topic, now)
		if err := validateContent(pageContent); err != nil {
			continue
		}
		if err := writeAtomic(pagePath, []byte(pageContent)); err != nil {
			s.mu.Unlock()
			return backupPath, fmt.Errorf("write promoted wiki page %q: %w", slug, err)
		}
		promotedCreated++
	}

	// 4. Mark proposal applied and persist.
	prop.Status = DreamStatusApplied
	propJSON, err := json.MarshalIndent(prop, "", "  ")
	if err != nil {
		s.mu.Unlock()
		return backupPath, err
	}
	if err := writeAtomic(propPath, append(propJSON, '\n')); err != nil {
		s.mu.Unlock()
		return backupPath, fmt.Errorf("save applied proposal: %w", err)
	}
	s.mu.Unlock()

	// Refresh wiki _index.md if we created promoted pages or wiki index already exists.
	if promotedCreated > 0 {
		_ = s.PersonalWiki().RebuildIndex()
	} else if _, statErr := os.Stat(filepath.Join(wikiDir, "_index.md")); statErr == nil {
		_ = s.PersonalWiki().RebuildIndex()
	}

	return backupPath, nil
}

// DiscardDreamProposal marks a pending dream proposal as discarded while
// leaving all live memory files (USER.md, daily/*, wiki/*) completely untouched.
func (s *Store) DiscardDreamProposal(id string) error {
	propPath, err := s.dreamProposalPath(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rawProp, err := os.ReadFile(propPath)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("dream proposal %q not found", id)
		}
		return err
	}
	var prop DreamProposal
	if err := json.Unmarshal(rawProp, &prop); err != nil {
		return fmt.Errorf("parse dream proposal %q: %w", id, err)
	}
	if prop.Status == DreamStatusApplied {
		return fmt.Errorf("dream proposal %q is already applied and cannot be discarded", id)
	}
	prop.Status = DreamStatusDiscarded
	propJSON, err := json.MarshalIndent(prop, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(propPath, append(propJSON, '\n'))
}

func (s *Store) dreamProposalPath(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("dream proposal id is required")
	}
	if strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return "", fmt.Errorf("invalid dream proposal id %q", id)
	}
	return filepath.Join(s.root, dreamProposalsDirName, id+".json"), nil
}

func (s *Store) saveDreamProposal(p *DreamProposal) error {
	propPath, err := s.dreamProposalPath(p.ID)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(propPath, append(b, '\n'))
}

func (s *Store) uniqueBackupPathLocked(now time.Time) string {
	dir := filepath.Join(s.root, dreamBackupsDirName)
	base := fmt.Sprintf("USER-%s.md", now.Format("20060102-150405"))
	candidate := filepath.Join(dir, base)
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	return filepath.Join(dir, fmt.Sprintf("USER-%s-%s.md", now.Format("20060102-150405"), randomHex(3)))
}

type dailySnapshot struct {
	day     string
	content string
}

func (s *Store) snapshotRecentDailyLocked(now time.Time) (docs []dailySnapshot, staleCount int) {
	dailyDir := filepath.Join(s.root, "daily")
	entries, err := os.ReadDir(dailyDir)
	if err != nil {
		return nil, 0
	}
	var names []string
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".md") {
			continue
		}
		names = append(names, de.Name())
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))

	staleCutoff := now.AddDate(0, 0, -dreamStaleDailyDays)
	for _, fn := range names {
		day := strings.TrimSuffix(fn, ".md")
		if dt, perr := time.Parse("2006-01-02", day); perr == nil && dt.Before(staleCutoff) {
			staleCount++
		}
	}

	limit := min(len(names), dreamMaxDailyScan)
	docs = make([]dailySnapshot, 0, limit)
	for _, fn := range names[:limit] {
		b, rerr := os.ReadFile(filepath.Join(dailyDir, fn))
		if rerr != nil || len(b) == 0 {
			continue
		}
		docs = append(docs, dailySnapshot{
			day:     strings.TrimSuffix(fn, ".md"),
			content: string(b),
		})
	}
	return docs, staleCount
}

func (s *Store) snapshotExistingWikiSlugsLocked() map[string]bool {
	out := map[string]bool{}
	wikiDir := filepath.Join(s.root, "wiki")
	if _, err := os.Stat(wikiDir); err != nil {
		return out
	}
	_ = filepath.WalkDir(wikiDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".md") {
			return nil
		}
		if name == "_index.md" || name == "SKILL.md" || name == "_schema.md" {
			return nil
		}
		base := strings.TrimSuffix(name, ".md")
		if sl := SanitizeSlug(base); sl != "" {
			out[sl] = true
		}
		if rel, rerr := filepath.Rel(wikiDir, p); rerr == nil {
			relSlug := strings.TrimSuffix(filepath.ToSlash(rel), ".md")
			out[strings.ToLower(relSlug)] = true
		}
		return nil
	})
	return out
}

// deduplicateUserMarkdown removes exact and near-duplicate bullet lines from
// USER.md while preserving Markdown section headings, non-bullet prose, and
// original line ordering.
func deduplicateUserMarkdown(raw string, now time.Time) (proposed string, duplicatesRemoved int, staleCount int) {
	if raw == "" {
		return "", 0, 0
	}
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	hadTrailingNewline := strings.HasSuffix(norm, "\n")
	lines := strings.Split(strings.TrimSuffix(norm, "\n"), "\n")

	seenExact := map[string]bool{}
	var seenTokenSets []map[string]bool
	out := make([]string, 0, len(lines))

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			out = append(out, line)
			continue
		}
		if isStaleUserLine(trimmed, now) {
			staleCount++
		}
		m := dreamBulletRe.FindStringSubmatch(line)
		if len(m) != 3 {
			// Non-bullet line (e.g. blockquote or paragraph): keep verbatim.
			out = append(out, line)
			continue
		}
		body := strings.TrimSpace(m[2])
		canon := normalizeBulletKey(body)
		if canon == "" {
			// Preserve empty section placeholder bullets unless duplicated verbatim.
			rawKey := strings.ToLower(trimmed)
			if seenExact[rawKey] {
				duplicatesRemoved++
				continue
			}
			seenExact[rawKey] = true
			out = append(out, line)
			continue
		}
		if seenExact[canon] {
			duplicatesRemoved++
			continue
		}
		toks := semanticTokens(body)
		if isNearDuplicateTokens(toks, seenTokenSets) {
			duplicatesRemoved++
			continue
		}
		seenExact[canon] = true
		if len(toks) >= 6 {
			seenTokenSets = append(seenTokenSets, toks)
		}
		out = append(out, line)
	}

	result := strings.Join(out, "\n")
	if hadTrailingNewline {
		result += "\n"
	}
	return result, duplicatesRemoved, staleCount
}

// normalizeBulletKey strips markdown formatting, punctuation, case, and extra
// whitespace so formatting/punctuation/case variants match deterministically.
func normalizeBulletKey(s string) string {
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "`", "")
	s = strings.ReplaceAll(s, "~~", "")
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			lastSpace = false
		case unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r):
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func isNearDuplicateTokens(cand map[string]bool, existing []map[string]bool) bool {
	if len(cand) < 6 {
		return false
	}
	for _, prev := range existing {
		if len(prev) < 6 {
			continue
		}
		inter := 0
		for t := range cand {
			if prev[t] {
				inter++
			}
		}
		union := len(cand) + len(prev) - inter
		if union > 0 && float64(inter)/float64(union) >= 0.85 {
			return true
		}
	}
	return false
}

func isStaleUserLine(trimmed string, now time.Time) bool {
	low := strings.ToLower(trimmed)
	for _, marker := range []string{
		"~~", "[stale]", "[deprecated]", "[done]", "[x]", "(deprecated)", "(stale)",
		"已废弃", "已过期", "已取消", "已作废", "过期",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	if m := dreamISODateRe.FindStringSubmatch(trimmed); len(m) == 2 {
		if dt, err := time.Parse("2006-01-02", m[1]); err == nil {
			if dt.Before(now.AddDate(0, 0, -dreamStaleDays)) {
				return true
			}
		}
	}
	return false
}

type topicAccumulator struct {
	slug        string
	title       string
	days        map[string]bool
	mentions    int
	snippets    []string
	snippetSeen map[string]bool
}

func discoverPromotedTopics(docs []dailySnapshot, existingWiki map[string]bool) []DreamTopic {
	if len(docs) < 2 {
		return nil
	}
	acc := map[string]*topicAccumulator{}

	record := func(rawTitle, day, snippetLine string) {
		title := cleanTopicTitle(rawTitle)
		if title == "" || isBoilerplateTopic(title) {
			return
		}
		slug := SanitizeSlug(title)
		if slug == "" || len([]rune(slug)) < 2 || !hasLetterRune(slug) {
			return
		}
		if existingWiki[slug] {
			return
		}
		t, ok := acc[slug]
		if !ok {
			t = &topicAccumulator{
				slug:        slug,
				title:       title,
				days:        map[string]bool{},
				snippetSeen: map[string]bool{},
			}
			acc[slug] = t
		} else if len([]rune(title)) > len([]rune(t.title)) && strings.EqualFold(SanitizeSlug(title), slug) {
			// Prefer a nicer cased / fuller title variant when same slug.
			if hasUpperRune(title) && !hasUpperRune(t.title) {
				t.title = title
			}
		}
		t.days[day] = true
		t.mentions++

		snip := formatTopicSnippet(day, snippetLine)
		if snip != "" && !t.snippetSeen[snip] && len(t.snippets) < 5 {
			t.snippetSeen[snip] = true
			t.snippets = append(t.snippets, snip)
		}
	}

	for _, doc := range docs {
		lines := strings.Split(strings.ReplaceAll(doc.content, "\r\n", "\n"), "\n")
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			// Skip file-level H1 daily header ("# 2026-12-10 杂事与日志").
			if strings.HasPrefix(trimmed, "# ") {
				continue
			}

			seenOnLine := map[string]bool{}
			addOnce := func(candidate string) {
				sl := SanitizeSlug(cleanTopicTitle(candidate))
				if sl == "" || seenOnLine[sl] {
					return
				}
				seenOnLine[sl] = true
				record(candidate, doc.day, trimmed)
			}

			// 1. Explicit #tags (e.g. #kubernetes, #sqlite-wal, #性能优化).
			for _, m := range dreamHashTagRe.FindAllStringSubmatch(trimmed, -1) {
				if len(m) == 2 && hasLetterRune(m[1]) && !isHexColor(m[1]) {
					addOnce(m[1])
				}
			}

			// 2. Explicit [[wiki-links]] (e.g. [[Project Alpha]], [[sqlite-wal]]).
			for _, m := range dreamWikiLinkRe.FindAllStringSubmatch(trimmed, -1) {
				if len(m) == 2 {
					addOnce(m[1])
				}
			}

			// 3. Subheadings (## Topic / ### 14:30 · Topic).
			if strings.HasPrefix(trimmed, "##") {
				heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
				heading = strings.TrimSpace(dreamLeadTimeRe.ReplaceAllString(heading, ""))
				if heading != "" && len([]rune(heading)) <= 40 {
					addOnce(heading)
				}
				continue
			}

			// 4. Bold lead-in phrases (**Topic**).
			for _, m := range dreamBoldPhraseRe.FindAllStringSubmatch(trimmed, -1) {
				if len(m) == 2 {
					phrase := strings.TrimSpace(m[1])
					if len([]rune(phrase)) >= 2 && len([]rune(phrase)) <= 36 {
						addOnce(phrase)
					}
				}
			}

			// 5. Colon-delimited bullet subjects ("- [10:00] Release Checklist: ...").
			if bm := dreamBulletRe.FindStringSubmatch(line); len(bm) == 3 {
				body := strings.TrimSpace(dreamLeadTimeRe.ReplaceAllString(strings.TrimSpace(bm[2]), ""))
				if subj := extractSubjectPrefix(body); subj != "" {
					addOnce(subj)
				}
			}
		}
	}

	var promoted []DreamTopic
	for _, t := range acc {
		if len(t.days) < 2 {
			continue
		}
		promoted = append(promoted, DreamTopic{
			Slug:     t.slug,
			Title:    t.title,
			Mentions: t.mentions,
			Snippets: t.snippets,
		})
	}
	sort.Slice(promoted, func(i, j int) bool {
		if promoted[i].Mentions != promoted[j].Mentions {
			return promoted[i].Mentions > promoted[j].Mentions
		}
		return promoted[i].Slug < promoted[j].Slug
	})
	return promoted
}

func cleanTopicTitle(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "#*`\"'()（）[]【】:：,，。;；!！?？-—·")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if isValidDateName(s) {
		return ""
	}
	return s
}

func extractSubjectPrefix(body string) string {
	sepIdx := -1
	for i, r := range body {
		if r == ':' || r == '：' {
			sepIdx = i
			break
		}
	}
	if sepIdx <= 0 {
		return ""
	}
	// Skip URLs like http:// or https://.
	if strings.HasPrefix(body[sepIdx:], "://") {
		return ""
	}
	subj := strings.TrimSpace(strings.ReplaceAll(body[:sepIdx], "**", ""))
	if subj == "" {
		return ""
	}
	n := len([]rune(subj))
	if n < 2 || n > 28 {
		return ""
	}
	// Avoid long sentences before a colon (more than 4 English words).
	if len(strings.Fields(subj)) > 4 {
		return ""
	}
	return subj
}

func isBoilerplateTopic(title string) bool {
	low := strings.ToLower(strings.TrimSpace(title))
	switch low {
	case "todo", "note", "notes", "summary", "update", "status", "goal", "goals",
		"daily", "log", "misc", "general", "date", "time", "created", "updated",
		"状态", "目标", "备注", "总结", "待办", "进展", "创建时间", "更新时间",
		"杂事与日志", "对话压缩自动沉淀", "今日总结", "日志":
		return true
	}
	if strings.HasPrefix(low, "对话压缩自动沉淀") {
		return true
	}
	return false
}

func hasLetterRune(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

func hasUpperRune(s string) bool {
	for _, r := range s {
		if unicode.IsUpper(r) {
			return true
		}
	}
	return false
}

func isHexColor(s string) bool {
	if len(s) != 3 && len(s) != 6 && len(s) != 8 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func formatTopicSnippet(day, line string) string {
	clean := cleanMarkdownLine(line)
	if clean == "" {
		return ""
	}
	if rs := []rune(clean); len(rs) > 160 {
		clean = string(rs[:160]) + "…"
	}
	if day != "" {
		return fmt.Sprintf("[%s] %s", day, clean)
	}
	return clean
}

func renderPromotedWikiPage(slug string, topic DreamTopic, now time.Time) string {
	title := strings.TrimSpace(topic.Title)
	if title == "" {
		title = slug
	}
	desc := fmt.Sprintf("Promoted from %d daily-note mentions on %s.", topic.Mentions, now.Format("2006-01-02"))
	var body strings.Builder
	fmt.Fprintf(&body, "# %s\n\n", title)
	fmt.Fprintf(&body, "> Promoted via Memory Dream consolidation on %s (%d mentions across daily notes).\n", now.Format("2006-01-02"), topic.Mentions)
	if len(topic.Snippets) > 0 {
		body.WriteString("\n## Captured Notes\n")
		for _, snip := range topic.Snippets {
			fmt.Fprintf(&body, "- %s\n", snip)
		}
	}
	return formatWikiPage(slug, WikiFrontmatter{
		Name:        slug,
		Description: desc,
		Domain:      "Dreamed",
	}, body.String())
}

// mergeWikiProfileIntoUserMD syncs deduplicated, secret-free facts from
// wiki/profile.md into proposed USER.md without requiring >=2 daily files.
func mergeWikiProfileIntoUserMD(userMD, profileMD string) (string, int) {
	if strings.TrimSpace(profileMD) == "" {
		return userMD, 0
	}
	body := stripYAMLFrontmatter(profileMD)
	var toAdd []string
	curLines := 0
	if trimmed := strings.TrimSpace(userMD); trimmed != "" {
		curLines = strings.Count(trimmed, "\n") + 1
	}

	// Track existing bullets in userMD and newly accepted profile bullets for dedup.
	existingBody := userMD
	for _, rawLine := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		tr := strings.TrimSpace(rawLine)
		if tr == "" || strings.HasPrefix(tr, "#") || isConflictBullet(tr) {
			continue
		}
		fact := strings.TrimLeft(tr, "-*• ")
		fact = strings.TrimSpace(fact)
		if fact == "" || secretPattern.MatchString(fact) {
			continue
		}
		// Strip trailing provenance tag for crisp USER.md lines while keeping fact content.
		cleanFact := strings.TrimSpace(factProvenanceRe.ReplaceAllString(fact, ""))
		if cleanFact == "" {
			cleanFact = fact
		}
		bullet := "- " + cleanFact
		if containsLineFold(existingBody, bullet) || containsNearDuplicateFact(existingBody, bullet) {
			continue
		}
		if curLines+1 > MaxUserLines {
			break
		}
		toAdd = append(toAdd, bullet)
		existingBody += "\n" + bullet
		curLines++
	}
	if len(toAdd) == 0 {
		return userMD, 0
	}
	base := strings.TrimRight(strings.ReplaceAll(userMD, "\r\n", "\n"), "\n")
	if base == "" {
		return "# User Profile\n\n" + strings.Join(toAdd, "\n") + "\n", len(toAdd)
	}
	return base + "\n" + strings.Join(toAdd, "\n") + "\n", len(toAdd)
}

func stripYAMLFrontmatter(raw string) string {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		return norm
	}
	rest := norm[4:]
	if idx := strings.Index(rest, "\n---\n"); idx >= 0 {
		return rest[idx+5:]
	}
	if strings.HasSuffix(rest, "\n---") {
		return ""
	}
	return norm
}

func buildDreamSummary(dups, stale, promoted, profileSynced int) string {
	if dups == 0 && stale == 0 && promoted == 0 && profileSynced == 0 {
		return "Workspace memory is already clean; no duplicates, stale entries, or new wiki topics detected."
	}
	var parts []string
	if profileSynced > 0 {
		parts = append(parts, fmt.Sprintf("sync %d profile fact(s) from wiki/profile.md into USER.md", profileSynced))
	}
	if dups > 0 {
		parts = append(parts, fmt.Sprintf("remove %d duplicate bullet(s) from USER.md", dups))
	}
	if stale > 0 {
		parts = append(parts, fmt.Sprintf("flag %d stale item(s)", stale))
	}
	if promoted > 0 {
		parts = append(parts, fmt.Sprintf("promote %d recurring topic(s) to wiki/", promoted))
	}
	return "Dream proposal: " + strings.Join(parts, "; ") + "."
}

func newDreamProposalID(now time.Time) string {
	return fmt.Sprintf("dream-%s-%s", now.Format("20060102-150405"), randomHex(4))
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
