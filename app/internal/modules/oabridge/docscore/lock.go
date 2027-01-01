package docscore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// BlockLockMarker is the canonical Markdown HTML comment marker for a finalized/locked block.
const BlockLockMarker = "<!-- al:lock -->"

// LocksRelPath stores optional sidecar block lock metadata per tab in Studio Docs.
const LocksRelPath = "project/locks.json"

// MarkdownBlock represents a single logical Markdown section or paragraph block.
type MarkdownBlock struct {
	Key     string `json:"key"`
	Index   int    `json:"index"`
	Title   string `json:"title"`
	Heading string `json:"heading,omitempty"`
	Level   int    `json:"level,omitempty"`
	Locked  bool   `json:"locked"`
	Raw     string `json:"raw"`
	Body    string `json:"body"`
}

func isLockMarkerLine(line string) bool {
	t := strings.TrimSpace(line)
	return strings.EqualFold(t, BlockLockMarker) || strings.EqualFold(t, "<!--al:lock-->")
}

func stripInlineLockMarker(line string) (string, bool) {
	lower := strings.ToLower(line)
	for _, tok := range []string{"<!-- al:lock -->", "<!--al:lock-->"} {
		if idx := strings.Index(lower, tok); idx >= 0 {
			cleaned := strings.TrimRight(line[:idx], " \t") + line[idx+len(tok):]
			return strings.TrimRight(cleaned, " \t"), true
		}
	}
	return line, false
}

func stripLeadingLockMarker(raw string) (string, bool) {
	lines := strings.Split(normalizeNewlines(raw), "\n")
	if len(lines) == 0 {
		return raw, false
	}
	if isLockMarkerLine(lines[0]) {
		return strings.Join(lines[1:], "\n"), true
	}
	cleaned, found := stripInlineLockMarker(lines[0])
	if found {
		lines[0] = cleaned
		return strings.Join(lines, "\n"), true
	}
	return raw, false
}

func makeBlockTitle(heading, body string, idx int) string {
	if strings.TrimSpace(heading) != "" {
		return cleanHeadingText(heading)
	}
	for _, ln := range strings.Split(normalizeNewlines(body), "\n") {
		t := strings.TrimSpace(ln)
		if t == "" || isLockMarkerLine(t) {
			continue
		}
		t, _ = stripInlineLockMarker(t)
		t = strings.TrimLeft(t, "#>-*• \t")
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		rs := []rune(t)
		if len(rs) > 28 {
			return string(rs[:28]) + "…"
		}
		return t
	}
	return fmt.Sprintf("段落 %d", idx+1)
}

func makeBlockKey(heading string, idx int) string {
	if h := cleanHeadingText(heading); h != "" {
		if slug := slugifyASCII(h); slug != "" {
			return "sec:" + slug
		}
		return "sec:" + strings.ToLower(h)
	}
	return fmt.Sprintf("p:%d", idx)
}

// ParseMarkdownParagraphBlocks splits Markdown into top-level paragraph/heading/code blocks
// separated by blank lines while preserving fenced code blocks and attaching preceding
// `<!-- al:lock -->` markers to the block immediately following them.
func ParseMarkdownParagraphBlocks(markdown string) []MarkdownBlock {
	norm := normalizeNewlines(markdown)
	if strings.TrimSpace(norm) == "" {
		return nil
	}
	lines := strings.Split(norm, "\n")
	var blocks []MarkdownBlock
	var buf []string
	pendingLock := false
	inFence := false
	fenceTok := ""

	flush := func() {
		if len(buf) == 0 {
			return
		}
		rawBlock := strings.Join(buf, "\n")
		locked := pendingLock
		body := rawBlock
		if locked {
			rawBlock = BlockLockMarker + "\n" + rawBlock
		} else {
			if stripped, ok := stripLeadingLockMarker(rawBlock); ok {
				locked = true
				body = stripped
			}
		}
		heading := ""
		level := 0
		firstNonEmpty := ""
		for _, ln := range strings.Split(body, "\n") {
			if strings.TrimSpace(ln) != "" {
				firstNonEmpty = ln
				break
			}
		}
		if m := atxHeadingRe.FindStringSubmatch(strings.TrimLeft(firstNonEmpty, " \t")); m != nil {
			level = len(m[1])
			heading = cleanHeadingText(m[2])
		}
		idx := len(blocks)
		blocks = append(blocks, MarkdownBlock{
			Key:     makeBlockKey(heading, idx),
			Index:   idx,
			Title:   makeBlockTitle(heading, body, idx),
			Heading: heading,
			Level:   level,
			Locked:  locked,
			Raw:     rawBlock,
			Body:    body,
		})
		buf = nil
		pendingLock = false
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")) {
			inFence = true
			fenceTok = trimmed[:3]
			buf = append(buf, line)
			continue
		}
		if inFence {
			buf = append(buf, line)
			if strings.HasPrefix(trimmed, fenceTok) {
				inFence = false
				fenceTok = ""
			}
			continue
		}
		if trimmed == "" {
			flush()
			continue
		}
		if len(buf) == 0 && isLockMarkerLine(line) {
			pendingLock = true
			continue
		}
		if len(buf) > 0 && isLockMarkerLine(line) {
			flush()
			pendingLock = true
			continue
		}
		// ATX headings are always standalone single-line blocks in Markdown.
		if atxHeadingRe.MatchString(strings.TrimLeft(line, " \t")) {
			if len(buf) > 0 {
				flush()
			}
			buf = append(buf, line)
			flush()
			continue
		}
		buf = append(buf, line)
	}
	flush()
	return blocks
}

// ParseMarkdownSections splits Markdown into heading-anchored sections (or paragraph blocks
// when the document has no ATX headings). A `<!-- al:lock -->` immediately before or inline on
// a heading locks the entire section.
func ParseMarkdownSections(markdown string) []MarkdownBlock {
	norm := normalizeNewlines(markdown)
	if strings.TrimSpace(norm) == "" {
		return nil
	}
	lines := strings.Split(norm, "\n")

	hasHeading := false
	inFence := false
	fenceTok := ""
	for _, line := range lines {
		tr := strings.TrimSpace(line)
		if strings.HasPrefix(tr, "```") || strings.HasPrefix(tr, "~~~") {
			tok := tr[:3]
			if !inFence {
				inFence = true
				fenceTok = tok
			} else if tok == fenceTok {
				inFence = false
				fenceTok = ""
			}
			continue
		}
		if !inFence {
			cleaned, _ := stripInlineLockMarker(line)
			if atxHeadingRe.MatchString(strings.TrimLeft(cleaned, " \t")) {
				hasHeading = true
				break
			}
		}
	}
	if !hasHeading {
		return ParseMarkdownParagraphBlocks(markdown)
	}

	var sections []MarkdownBlock
	var curLines []string
	curHeading := ""
	curLevel := 0
	curLocked := false
	pendingLock := false

	flushSection := func() {
		// Trim leading/trailing blank lines inside section slice
		for len(curLines) > 0 && strings.TrimSpace(curLines[0]) == "" {
			curLines = curLines[1:]
		}
		for len(curLines) > 0 && strings.TrimSpace(curLines[len(curLines)-1]) == "" {
			curLines = curLines[:len(curLines)-1]
		}
		if len(curLines) == 0 {
			return
		}
		raw := strings.Join(curLines, "\n")
		body, hasMarker := stripLeadingLockMarker(raw)
		locked := curLocked || hasMarker
		idx := len(sections)
		sections = append(sections, MarkdownBlock{
			Key:     makeBlockKey(curHeading, idx),
			Index:   idx,
			Title:   makeBlockTitle(curHeading, body, idx),
			Heading: curHeading,
			Level:   curLevel,
			Locked:  locked,
			Raw:     raw,
			Body:    body,
		})
		curLines = nil
		curHeading = ""
		curLevel = 0
		curLocked = false
	}

	inFence = false
	fenceTok = ""
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		tr := strings.TrimSpace(line)
		if strings.HasPrefix(tr, "```") || strings.HasPrefix(tr, "~~~") {
			tok := tr[:3]
			if !inFence {
				inFence = true
				fenceTok = tok
			} else if tok == fenceTok {
				inFence = false
				fenceTok = ""
			}
			curLines = append(curLines, line)
			continue
		}
		if inFence {
			curLines = append(curLines, line)
			continue
		}
		// Check if this is a lock marker directly preceding a heading.
		if isLockMarkerLine(line) {
			nextIdx := i + 1
			for nextIdx < len(lines) && strings.TrimSpace(lines[nextIdx]) == "" {
				nextIdx++
			}
			if nextIdx < len(lines) {
				nextCleaned, _ := stripInlineLockMarker(lines[nextIdx])
				if atxHeadingRe.MatchString(strings.TrimLeft(nextCleaned, " \t")) {
					flushSection()
					pendingLock = true
					continue
				}
			}
			curLines = append(curLines, line)
			continue
		}

		cleaned, inlineLock := stripInlineLockMarker(line)
		if m := atxHeadingRe.FindStringSubmatch(strings.TrimLeft(cleaned, " \t")); m != nil {
			flushSection()
			curLevel = len(m[1])
			curHeading = cleanHeadingText(m[2])
			curLocked = pendingLock || inlineLock
			if pendingLock {
				curLines = append(curLines, BlockLockMarker)
				pendingLock = false
			}
			curLines = append(curLines, line)
			continue
		}

		if pendingLock {
			curLines = append(curLines, BlockLockMarker)
			pendingLock = false
		}
		curLines = append(curLines, line)
	}
	if pendingLock {
		curLines = append(curLines, BlockLockMarker)
	}
	flushSection()
	return sections
}

// LockedBlocksMap returns a map of locked block keys/titles extracted from Markdown.
func LockedBlocksMap(markdown string) map[string]bool {
	out := map[string]bool{}
	for _, sec := range ParseMarkdownSections(markdown) {
		if sec.Locked {
			out[sec.Key] = true
		}
		for _, p := range ParseMarkdownParagraphBlocks(sec.Body) {
			if p.Locked {
				out[p.Key] = true
			}
		}
	}
	return out
}

// ToggleBlockLock toggles `<!-- al:lock -->` on the block at blockIndex in ParseMarkdownSections(md).
func ToggleBlockLock(markdown string, blockIndex int) (updated string, locked bool) {
	secs := ParseMarkdownSections(markdown)
	if blockIndex < 0 || blockIndex >= len(secs) {
		return markdown, false
	}
	target := &secs[blockIndex]
	if target.Locked {
		target.Raw = target.Body
		target.Locked = false
		locked = false
	} else {
		target.Raw = BlockLockMarker + "\n" + target.Body
		target.Locked = true
		locked = true
	}
	parts := make([]string, len(secs))
	for i, s := range secs {
		parts[i] = s.Raw
	}
	out := strings.Join(parts, "\n\n")
	if strings.HasSuffix(normalizeNewlines(markdown), "\n") && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, locked
}

// ApplyRewriteRespectingLocks merges a rewritten Markdown document against original while
// guaranteeing that every locked section or locked paragraph (`<!-- al:lock -->`) remains
// byte-identical to original. It returns the merged Markdown, count of skipped locked blocks,
// and their human-readable titles.
func ApplyRewriteRespectingLocks(original, rewritten string) (merged string, skippedCount int, skippedTitles []string) {
	return ApplyRewriteRespectingLocksWithMap(original, rewritten, nil)
}

// ApplyRewriteRespectingLocksWithMap behaves like ApplyRewriteRespectingLocks while also
// honoring externally persisted locked block keys (e.g. from project/locks.json).
func ApplyRewriteRespectingLocksWithMap(original, rewritten string, lockedMeta map[string]bool) (merged string, skippedCount int, skippedTitles []string) {
	origNorm := normalizeNewlines(original)
	rewNorm := normalizeNewlines(rewritten)
	trailingNL := strings.HasSuffix(origNorm, "\n") || strings.HasSuffix(rewNorm, "\n")

	origSecs := ParseMarkdownSections(origNorm)
	rewSecs := ParseMarkdownSections(rewNorm)
	if len(origSecs) == 0 {
		return rewritten, 0, nil
	}

	isMetaLocked := func(b MarkdownBlock) bool {
		if len(lockedMeta) == 0 {
			return false
		}
		return lockedMeta[b.Key] || (b.Title != "" && lockedMeta[b.Title])
	}

	// Build lookup from rewritten sections by normalized heading key.
	usedRew := make([]bool, len(rewSecs))
	findRewFor := func(orig MarkdownBlock, ordinal int) int {
		if orig.Heading != "" {
			for j, rs := range rewSecs {
				if !usedRew[j] && rs.Heading != "" && strings.EqualFold(rs.Heading, orig.Heading) {
					return j
				}
			}
		}
		if ordinal < len(rewSecs) && !usedRew[ordinal] {
			if orig.Heading == "" || rewSecs[ordinal].Heading == "" {
				return ordinal
			}
		}
		return -1
	}

	outParts := make([]string, 0, max(len(origSecs), len(rewSecs)))
	for i, osec := range origSecs {
		secLocked := osec.Locked || isMetaLocked(osec)
		j := findRewFor(osec, i)
		if j >= 0 {
			usedRew[j] = true
		}
		if secLocked {
			// Byte-identical preservation of the locked section.
			outParts = append(outParts, osec.Raw)
			skippedCount++
			skippedTitles = append(skippedTitles, osec.Title)
			continue
		}

		// Unlocked section: check if any individual paragraph inside this section is locked.
		if j < 0 {
			// Unlocked section was intentionally removed in rewrite; check if it had locked sub-paragraphs.
			subOrig := ParseMarkdownParagraphBlocks(osec.Raw)
			var preserved []string
			for _, p := range subOrig {
				if p.Locked || isMetaLocked(p) {
					preserved = append(preserved, p.Raw)
					skippedCount++
					skippedTitles = append(skippedTitles, p.Title)
				}
			}
			if len(preserved) > 0 {
				outParts = append(outParts, strings.Join(preserved, "\n\n"))
			}
			continue
		}

		subOrig := ParseMarkdownParagraphBlocks(osec.Raw)
		hasLockedSub := false
		for _, p := range subOrig {
			if p.Locked || isMetaLocked(p) {
				hasLockedSub = true
				break
			}
		}
		if !hasLockedSub {
			outParts = append(outParts, rewSecs[j].Raw)
			continue
		}

		subRew := ParseMarkdownParagraphBlocks(rewSecs[j].Raw)
		mergedSub, subSkipped, subTitles := mergeParagraphBlocksRespectingLocks(subOrig, subRew, isMetaLocked)
		outParts = append(outParts, mergedSub)
		skippedCount += subSkipped
		skippedTitles = append(skippedTitles, subTitles...)
	}

	// Append any newly added sections from rewritten that weren't matched.
	for j, rs := range rewSecs {
		if !usedRew[j] {
			outParts = append(outParts, rs.Raw)
		}
	}

	out := strings.Join(outParts, "\n\n")
	if trailingNL && out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, skippedCount, skippedTitles
}

func mergeParagraphBlocksRespectingLocks(origBlocks, rewBlocks []MarkdownBlock, isMetaLocked func(MarkdownBlock) bool) (string, int, []string) {
	skippedCount := 0
	var skippedTitles []string
	usedRew := make([]bool, len(rewBlocks))
	var out []string

	for i, ob := range origBlocks {
		locked := ob.Locked || isMetaLocked(ob)
		matchIdx := -1
		if i < len(rewBlocks) && !usedRew[i] {
			matchIdx = i
		}
		if matchIdx >= 0 {
			usedRew[matchIdx] = true
		}
		if locked {
			out = append(out, ob.Raw)
			skippedCount++
			skippedTitles = append(skippedTitles, ob.Title)
			continue
		}
		if matchIdx >= 0 {
			out = append(out, rewBlocks[matchIdx].Raw)
		}
	}
	for j, rb := range rewBlocks {
		if !usedRew[j] {
			out = append(out, rb.Raw)
		}
	}
	return strings.Join(out, "\n\n"), skippedCount, skippedTitles
}

// SnippetOverlapLocked reports whether a target text fragment lies inside a locked block.
func SnippetOverlapLocked(markdown, fragment string, lockedMeta map[string]bool) (bool, string) {
	frag := strings.TrimSpace(normalizeNewlines(fragment))
	if frag == "" {
		return false, ""
	}
	for _, sec := range ParseMarkdownSections(markdown) {
		if sec.Locked || lockedMeta[sec.Key] || lockedMeta[sec.Title] {
			if strings.Contains(sec.Raw, frag) || strings.Contains(sec.Body, frag) {
				return true, sec.Title
			}
		}
		for _, p := range ParseMarkdownParagraphBlocks(sec.Raw) {
			if p.Locked || lockedMeta[p.Key] || lockedMeta[p.Title] {
				if strings.Contains(p.Raw, frag) || strings.Contains(p.Body, frag) {
					return true, p.Title
				}
			}
		}
	}
	return false, ""
}

// FormatSkippedLocksNotice builds the standard Chinese UI notice after a lock-respecting rewrite.
func FormatSkippedLocksNotice(skippedCount int, skippedTitles []string) string {
	if skippedCount <= 0 {
		return ""
	}
	if len(skippedTitles) == 0 {
		return fmt.Sprintf("🛡 已跳过 %d 个定稿锁定段", skippedCount)
	}
	shown := skippedTitles
	if len(shown) > 3 {
		shown = shown[:3]
	}
	names := strings.Join(shown, "、")
	if utf8.RuneCountInString(names) > 48 {
		rs := []rune(names)
		names = string(rs[:48]) + "…"
	}
	return fmt.Sprintf("🛡 已跳过 %d 个定稿锁定段（%s）", skippedCount, names)
}

type locksDisk struct {
	V    int                        `json:"v"`
	Tabs map[string]map[string]bool `json:"tabs"`
}

func (h *Host) readLocksDiskUnlocked() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	raw, err := os.ReadFile(filepath.Join(h.root, filepath.FromSlash(LocksRelPath)))
	if err != nil {
		return out
	}
	var disk locksDisk
	if json.Unmarshal(raw, &disk) != nil || disk.Tabs == nil {
		return out
	}
	return disk.Tabs
}

func (h *Host) writeLocksDiskUnlocked(tabs map[string]map[string]bool) error {
	if tabs == nil {
		tabs = map[string]map[string]bool{}
	}
	return writeJSONAtomic(filepath.Join(h.root, filepath.FromSlash(LocksRelPath)), locksDisk{V: 1, Tabs: tabs})
}

func (h *Host) mergedLockedBlocksUnlocked(tabID, md string) map[string]bool {
	merged := LockedBlocksMap(md)
	if disk := h.readLocksDiskUnlocked(); disk[tabID] != nil {
		for k, v := range disk[tabID] {
			if v {
				merged[k] = true
			}
		}
	}
	if len(merged) == 0 {
		return nil
	}
	return merged
}

// SetBlockLock toggles or sets the finalized lock (`<!-- al:lock -->` + sidecar locks.json)
// on a section/paragraph inside a Studio Docs tab.
func (h *Host) SetBlockLock(tabID string, blockIndex int, blockKey string, locked *bool) (DocState, bool, error) {
	h.mu.Lock()
	m, err := h.readManifestUnlocked()
	if err != nil {
		h.mu.Unlock()
		return DocState{}, false, err
	}
	if len(m.Tabs) == 0 {
		h.mu.Unlock()
		return DocState{}, false, errors.New("document has no tabs")
	}
	tabIdx := 0
	if tid := strings.TrimSpace(tabID); tid != "" {
		tabIdx = slices.IndexFunc(m.Tabs, func(t TabEntry) bool { return t.ID == tid })
		if tabIdx < 0 {
			h.mu.Unlock()
			return DocState{}, false, fmt.Errorf("tab %q not found", tid)
		}
	}
	tab := m.Tabs[tabIdx]
	pageAbs, _, err := resolveTabFileJailed(h.root, tab.ID, tab.File)
	if err != nil {
		h.mu.Unlock()
		return DocState{}, false, err
	}
	raw, _ := os.ReadFile(pageAbs)
	curMD := normalizeNewlines(string(raw))
	secs := ParseMarkdownSections(curMD)
	if len(secs) == 0 {
		h.mu.Unlock()
		return DocState{}, false, errors.New("tab has no lockable blocks")
	}
	targetIdx := blockIndex
	if bk := strings.TrimSpace(blockKey); bk != "" {
		for i, sec := range secs {
			if sec.Key == bk || strings.EqualFold(sec.Title, bk) {
				targetIdx = i
				break
			}
		}
	}
	if targetIdx < 0 || targetIdx >= len(secs) {
		h.mu.Unlock()
		return DocState{}, false, fmt.Errorf("block index %d out of range", targetIdx)
	}

	wantLocked := !secs[targetIdx].Locked
	if locked != nil {
		wantLocked = *locked
	}
	nextMD := curMD
	if secs[targetIdx].Locked != wantLocked {
		nextMD, _ = ToggleBlockLock(curMD, targetIdx)
	}
	if err := writeFileAtomic(pageAbs, []byte(nextMD), 0o644); err != nil {
		h.mu.Unlock()
		return DocState{}, false, err
	}
	disk := h.readLocksDiskUnlocked()
	disk[tab.ID] = LockedBlocksMap(nextMD)
	if err := h.writeLocksDiskUnlocked(disk); err != nil {
		h.mu.Unlock()
		return DocState{}, false, err
	}
	m.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := h.writeManifestUnlocked(m); err != nil {
		h.mu.Unlock()
		return DocState{}, false, err
	}
	state, err := h.readStateUnlocked()
	h.mu.Unlock()
	if err != nil {
		return DocState{}, false, err
	}
	h.broadcast("doc", state)
	return state, wantLocked, nil
}

// ApplySafeRewrite applies an AI rewrite/polish pass to a tab while guaranteeing that all
// locked sections and paragraphs remain byte-identical.
func (h *Host) ApplySafeRewrite(tabID, rewritten, actor string) (DocState, int, []string, error) {
	_ = actor
	h.mu.Lock()
	m, err := h.readManifestUnlocked()
	if err != nil {
		h.mu.Unlock()
		return DocState{}, 0, nil, err
	}
	if len(m.Tabs) == 0 {
		h.mu.Unlock()
		return DocState{}, 0, nil, errors.New("document has no tabs")
	}
	tabIdx := 0
	if tid := strings.TrimSpace(tabID); tid != "" {
		tabIdx = slices.IndexFunc(m.Tabs, func(t TabEntry) bool { return t.ID == tid })
		if tabIdx < 0 {
			h.mu.Unlock()
			return DocState{}, 0, nil, fmt.Errorf("tab %q not found", tid)
		}
	}
	tab := m.Tabs[tabIdx]
	pageAbs, _, err := resolveTabFileJailed(h.root, tab.ID, tab.File)
	if err != nil {
		h.mu.Unlock()
		return DocState{}, 0, nil, err
	}
	raw, _ := os.ReadFile(pageAbs)
	curMD := normalizeNewlines(string(raw))
	tabLocks := h.mergedLockedBlocksUnlocked(tab.ID, curMD)
	merged, skippedCount, skippedTitles := ApplyRewriteRespectingLocksWithMap(curMD, rewritten, tabLocks)

	if err := writeFileAtomic(pageAbs, []byte(merged), 0o644); err != nil {
		h.mu.Unlock()
		return DocState{}, 0, nil, err
	}
	m.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := h.writeManifestUnlocked(m); err != nil {
		h.mu.Unlock()
		return DocState{}, 0, nil, err
	}
	state, err := h.readStateUnlocked()
	h.mu.Unlock()
	if err != nil {
		return DocState{}, 0, nil, err
	}
	h.broadcast("doc", state)
	return state, skippedCount, skippedTitles, nil
}
