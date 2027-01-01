package docscore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// BlockLockMarker is the canonical Markdown HTML comment marker for a finalized/locked block.
const BlockLockMarker = "<!-- al:lock -->"

// LocksRelPath stores optional sidecar block lock metadata per tab in Studio Docs.
const LocksRelPath = "project/locks.json"

// MarkdownBlock represents a single logical Markdown section or paragraph block.
type MarkdownBlock struct {
	Key       string `json:"key"`
	Index     int    `json:"index"`
	Title     string `json:"title"`
	Heading   string `json:"heading,omitempty"`
	Level     int    `json:"level,omitempty"`
	Locked    bool   `json:"locked"`
	Raw       string `json:"raw"`
	Body      string `json:"body"`
	StartByte int    `json:"-"`
	EndByte   int    `json:"-"`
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

// normalizeHeadingSlug normalizes heading text while preserving all Unicode letters
// (including CJK characters) and digits so headings like "2026 计划" and "2026 总结"
// never collide on an ASCII-only slug.
func normalizeHeadingSlug(s string) string {
	cleaned := cleanHeadingText(s)
	if cleaned == "" {
		return ""
	}
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(cleaned) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			lastDash = false
		case unicode.IsSpace(r) || r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '：' || r == '·':
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out != "" {
		return out
	}
	return strings.ToLower(strings.TrimSpace(cleaned))
}

func makeBlockKey(heading string, idx int) string {
	if slug := normalizeHeadingSlug(heading); slug != "" {
		return "sec:" + slug
	}
	return fmt.Sprintf("p:%d", idx)
}

func computeLineByteSpans(norm string) (lines []string, starts []int, ends []int) {
	lines = strings.Split(norm, "\n")
	starts = make([]int, len(lines))
	ends = make([]int, len(lines))
	off := 0
	for i, ln := range lines {
		starts[i] = off
		ends[i] = off + len(ln)
		off += len(ln) + 1
	}
	return lines, starts, ends
}

// ParseMarkdownParagraphBlocks splits Markdown into top-level paragraph/heading/code blocks
// separated by blank lines while preserving fenced code blocks, exact byte spans, and
// attaching preceding `<!-- al:lock -->` markers to the block immediately following them.
func ParseMarkdownParagraphBlocks(markdown string) []MarkdownBlock {
	norm := normalizeNewlines(markdown)
	if strings.TrimSpace(norm) == "" {
		return nil
	}
	lines, lineStarts, lineEnds := computeLineByteSpans(norm)
	var blocks []MarkdownBlock
	var buf []string
	var bufLineIdxs []int
	pendingLock := false
	pendingLockLine := -1
	inFence := false
	fenceTok := ""

	flush := func() {
		if len(buf) == 0 {
			return
		}
		rawBlock := strings.Join(buf, "\n")
		locked := pendingLock
		body := rawBlock
		startLine := bufLineIdxs[0]
		endLine := bufLineIdxs[len(bufLineIdxs)-1]
		if locked {
			rawBlock = BlockLockMarker + "\n" + rawBlock
			if pendingLockLine >= 0 && pendingLockLine < startLine {
				startLine = pendingLockLine
			}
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
			Key:       makeBlockKey(heading, idx),
			Index:     idx,
			Title:     makeBlockTitle(heading, body, idx),
			Heading:   heading,
			Level:     level,
			Locked:    locked,
			Raw:       rawBlock,
			Body:      body,
			StartByte: lineStarts[startLine],
			EndByte:   lineEnds[endLine],
		})
		buf = nil
		bufLineIdxs = nil
		pendingLock = false
		pendingLockLine = -1
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")) {
			inFence = true
			fenceTok = trimmed[:3]
			buf = append(buf, line)
			bufLineIdxs = append(bufLineIdxs, i)
			continue
		}
		if inFence {
			buf = append(buf, line)
			bufLineIdxs = append(bufLineIdxs, i)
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
			pendingLockLine = i
			continue
		}
		if len(buf) > 0 && isLockMarkerLine(line) {
			flush()
			pendingLock = true
			pendingLockLine = i
			continue
		}
		// ATX headings are always standalone single-line blocks in Markdown.
		if atxHeadingRe.MatchString(strings.TrimLeft(line, " \t")) {
			if len(buf) > 0 {
				flush()
			}
			buf = append(buf, line)
			bufLineIdxs = append(bufLineIdxs, i)
			flush()
			continue
		}
		buf = append(buf, line)
		bufLineIdxs = append(bufLineIdxs, i)
	}
	flush()
	return blocks
}

// ParseMarkdownSections splits Markdown into heading-anchored sections (or paragraph blocks
// when the document has no ATX headings). A `<!-- al:lock -->` immediately before or inline on
// a heading locks the entire section. Section keys preserve Unicode/CJK headings, include
// hierarchical parent heading paths, and disambiguate duplicate headings via occurrence index.
func ParseMarkdownSections(markdown string) []MarkdownBlock {
	norm := normalizeNewlines(markdown)
	if strings.TrimSpace(norm) == "" {
		return nil
	}
	lines, lineStarts, lineEnds := computeLineByteSpans(norm)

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

	type headingStackEntry struct {
		level int
		slug  string
	}
	var headingStack []headingStackEntry
	seenPathCount := map[string]int{}

	var sections []MarkdownBlock
	var curLines []string
	var curLineIdxs []int
	curHeading := ""
	curLevel := 0
	curLocked := false
	pendingLock := false
	pendingLockLine := -1

	flushSection := func() {
		// Trim leading/trailing blank lines inside section slice
		for len(curLines) > 0 && strings.TrimSpace(curLines[0]) == "" {
			curLines = curLines[1:]
			curLineIdxs = curLineIdxs[1:]
		}
		for len(curLines) > 0 && strings.TrimSpace(curLines[len(curLines)-1]) == "" {
			curLines = curLines[:len(curLines)-1]
			curLineIdxs = curLineIdxs[:len(curLineIdxs)-1]
		}
		if len(curLines) == 0 {
			return
		}
		raw := strings.Join(curLines, "\n")
		body, hasMarker := stripLeadingLockMarker(raw)
		locked := curLocked || hasMarker
		idx := len(sections)

		var secKey string
		if curHeading != "" {
			slug := normalizeHeadingSlug(curHeading)
			for len(headingStack) > 0 && headingStack[len(headingStack)-1].level >= curLevel {
				headingStack = headingStack[:len(headingStack)-1]
			}
			headingStack = append(headingStack, headingStackEntry{level: curLevel, slug: slug})
			parts := make([]string, len(headingStack))
			for k, e := range headingStack {
				parts[k] = e.slug
			}
			pathKey := strings.Join(parts, "/")
			occ := seenPathCount[pathKey]
			seenPathCount[pathKey] = occ + 1
			if occ == 0 {
				secKey = "sec:" + pathKey
			} else {
				secKey = fmt.Sprintf("sec:%s@%d", pathKey, occ+1)
			}
		} else {
			occ := seenPathCount["__preamble__"]
			seenPathCount["__preamble__"] = occ + 1
			if occ == 0 {
				secKey = "sec:preamble"
			} else {
				secKey = fmt.Sprintf("sec:preamble@%d", occ+1)
			}
		}

		sections = append(sections, MarkdownBlock{
			Key:       secKey,
			Index:     idx,
			Title:     makeBlockTitle(curHeading, body, idx),
			Heading:   curHeading,
			Level:     curLevel,
			Locked:    locked,
			Raw:       raw,
			Body:      body,
			StartByte: lineStarts[curLineIdxs[0]],
			EndByte:   lineEnds[curLineIdxs[len(curLineIdxs)-1]],
		})
		curLines = nil
		curLineIdxs = nil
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
			curLineIdxs = append(curLineIdxs, i)
			continue
		}
		if inFence {
			curLines = append(curLines, line)
			curLineIdxs = append(curLineIdxs, i)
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
					pendingLockLine = i
					continue
				}
			}
			curLines = append(curLines, line)
			curLineIdxs = append(curLineIdxs, i)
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
				curLineIdxs = append(curLineIdxs, pendingLockLine)
				pendingLock = false
				pendingLockLine = -1
			}
			curLines = append(curLines, line)
			curLineIdxs = append(curLineIdxs, i)
			continue
		}

		if pendingLock {
			curLines = append(curLines, BlockLockMarker)
			curLineIdxs = append(curLineIdxs, pendingLockLine)
			pendingLock = false
			pendingLockLine = -1
		}
		curLines = append(curLines, line)
		curLineIdxs = append(curLineIdxs, i)
	}
	if pendingLock {
		curLines = append(curLines, BlockLockMarker)
		curLineIdxs = append(curLineIdxs, pendingLockLine)
	}
	flushSection()
	return sections
}

func scopedParagraphKey(sectionKey string, paraOrdinal int) string {
	prefix := strings.TrimSpace(sectionKey)
	if prefix == "" {
		return fmt.Sprintf("p:%d", paraOrdinal)
	}
	if !strings.HasPrefix(prefix, "sec:") {
		prefix = "sec:" + prefix
	}
	return prefix + "#p:" + strconv.Itoa(paraOrdinal)
}

func parseSectionParagraphBlocks(sec MarkdownBlock, normMD string) []MarkdownBlock {
	src := sec.Raw
	baseOffset := 0
	if normMD != "" && sec.StartByte >= 0 && sec.EndByte > sec.StartByte && sec.EndByte <= len(normMD) {
		src = normMD[sec.StartByte:sec.EndByte]
		baseOffset = sec.StartByte
	}
	blocks := ParseMarkdownParagraphBlocks(src)
	bodyOrdinal := 0
	for i := range blocks {
		if baseOffset > 0 {
			blocks[i].StartByte += baseOffset
			blocks[i].EndByte += baseOffset
		}
		if blocks[i].Heading != "" {
			prefix := sec.Key
			if !strings.HasPrefix(prefix, "sec:") {
				prefix = "sec:" + prefix
			}
			blocks[i].Key = prefix + "#heading"
		} else {
			blocks[i].Key = scopedParagraphKey(sec.Key, bodyOrdinal)
			bodyOrdinal++
		}
	}
	return blocks
}

func sectionsHaveHeadings(secs []MarkdownBlock) bool {
	for _, s := range secs {
		if s.Heading != "" {
			return true
		}
	}
	return false
}

// LockedBlocksMap returns a map of locked section and section-qualified paragraph keys
// extracted from Markdown (e.g. "sec:legal" or "sec:legal#p:0").
func LockedBlocksMap(markdown string) map[string]bool {
	norm := normalizeNewlines(markdown)
	out := map[string]bool{}
	secs := ParseMarkdownSections(norm)
	hasHeadings := sectionsHaveHeadings(secs)
	for _, sec := range secs {
		if sec.Locked {
			out[sec.Key] = true
		}
		if !hasHeadings {
			continue
		}
		for _, p := range parseSectionParagraphBlocks(sec, norm) {
			if p.Locked && p.Heading == "" {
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

	origHasHeadings := sectionsHaveHeadings(origSecs)
	rewHasHeadings := sectionsHaveHeadings(rewSecs)

	titleCounts := map[string]int{}
	for _, s := range origSecs {
		if s.Title != "" {
			titleCounts[s.Title]++
		}
	}
	isSectionMetaLocked := func(sec MarkdownBlock) bool {
		if len(lockedMeta) == 0 {
			return false
		}
		if lockedMeta[sec.Key] {
			return true
		}
		if sec.Heading != "" && sec.Title != "" && titleCounts[sec.Title] == 1 && lockedMeta[sec.Title] {
			return true
		}
		return false
	}
	isParaMetaLocked := func(b MarkdownBlock) bool {
		if len(lockedMeta) == 0 {
			return false
		}
		return lockedMeta[b.Key]
	}

	// Short-circuit verbatim if the original document has zero locked sections or paragraphs.
	hasAnyLock := false
	for _, sec := range origSecs {
		if sec.Locked || isSectionMetaLocked(sec) {
			hasAnyLock = true
			break
		}
		if origHasHeadings {
			for _, p := range parseSectionParagraphBlocks(sec, origNorm) {
				if p.Locked || isParaMetaLocked(p) {
					hasAnyLock = true
					break
				}
			}
			if hasAnyLock {
				break
			}
		}
	}
	if !hasAnyLock {
		return rewritten, 0, nil
	}

	// For headingless documents, align paragraphs directly with LCS-based merge so inserting
	// paragraphs before a locked paragraph never drops or duplicates blocks.
	if !origHasHeadings && !rewHasHeadings {
		mergedBody, sc, st := mergeParagraphBlocksRespectingLocks(origSecs, rewSecs, isSectionMetaLocked)
		if trailingNL && mergedBody != "" && !strings.HasSuffix(mergedBody, "\n") {
			mergedBody += "\n"
		}
		return mergedBody, sc, st
	}

	// Match sections by exact hierarchical key first, then unique heading fallback.
	usedRew := make([]bool, len(rewSecs))
	matchedRew := make([]int, len(origSecs))
	for i := range matchedRew {
		matchedRew[i] = -1
	}
	for i, orig := range origSecs {
		for j, rs := range rewSecs {
			if !usedRew[j] && rs.Key == orig.Key {
				matchedRew[i] = j
				usedRew[j] = true
				break
			}
		}
	}
	for i, orig := range origSecs {
		if matchedRew[i] >= 0 {
			continue
		}
		if orig.Heading != "" {
			for j, rs := range rewSecs {
				if !usedRew[j] && rs.Heading != "" && strings.EqualFold(rs.Heading, orig.Heading) {
					matchedRew[i] = j
					usedRew[j] = true
					break
				}
			}
		} else if i < len(rewSecs) && !usedRew[i] && rewSecs[i].Heading == "" {
			matchedRew[i] = i
			usedRew[i] = true
		}
	}

	emittedRew := make([]bool, len(rewSecs))
	outParts := make([]string, 0, max(len(origSecs), len(rewSecs)))
	emitUnmatchedRewBefore := func(limit int) {
		for k := 0; k < limit; k++ {
			if !usedRew[k] && !emittedRew[k] {
				outParts = append(outParts, rewSecs[k].Raw)
				emittedRew[k] = true
			}
		}
	}

	for i, osec := range origSecs {
		secLocked := osec.Locked || isSectionMetaLocked(osec)
		j := matchedRew[i]
		if j >= 0 {
			emitUnmatchedRewBefore(j)
		}
		if secLocked {
			// Byte-identical preservation of the locked section.
			outParts = append(outParts, osec.Raw)
			if j >= 0 {
				emittedRew[j] = true
			}
			skippedCount++
			skippedTitles = append(skippedTitles, osec.Title)
			continue
		}

		subOrig := parseSectionParagraphBlocks(osec, origNorm)
		if j < 0 {
			// Unlocked section was intentionally removed in rewrite; check if it had locked sub-paragraphs.
			var preserved []string
			for _, p := range subOrig {
				if p.Locked || isParaMetaLocked(p) {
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

		emittedRew[j] = true
		hasLockedSub := false
		for _, p := range subOrig {
			if p.Locked || isParaMetaLocked(p) {
				hasLockedSub = true
				break
			}
		}
		if !hasLockedSub {
			outParts = append(outParts, rewSecs[j].Raw)
			continue
		}

		subRew := parseSectionParagraphBlocks(rewSecs[j], rewNorm)
		mergedSub, subSkipped, subTitles := mergeParagraphBlocksRespectingLocks(subOrig, subRew, isParaMetaLocked)
		outParts = append(outParts, mergedSub)
		skippedCount += subSkipped
		skippedTitles = append(skippedTitles, subTitles...)
	}

	// Append any remaining newly added sections from rewritten.
	for j, rs := range rewSecs {
		if !usedRew[j] && !emittedRew[j] {
			outParts = append(outParts, rs.Raw)
		}
	}

	out := strings.Join(outParts, "\n\n")
	if trailingNL && out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, skippedCount, skippedTitles
}

func normalizedBlockText(b MarkdownBlock) string {
	txt := strings.TrimSpace(normalizeNewlines(b.Body))
	if txt == "" {
		stripped, _ := stripLeadingLockMarker(b.Raw)
		txt = strings.TrimSpace(stripped)
	}
	return txt
}

func runeBigrams(s string) map[string]int {
	rs := []rune(strings.ToLower(strings.TrimSpace(s)))
	if len(rs) == 0 {
		return nil
	}
	if len(rs) == 1 {
		return map[string]int{string(rs): 1}
	}
	m := make(map[string]int, len(rs)-1)
	for i := 0; i < len(rs)-1; i++ {
		bg := string(rs[i : i+2])
		m[bg]++
	}
	return m
}

func blockTextSimilarity(a, b MarkdownBlock) float64 {
	if (a.Heading != "") != (b.Heading != "") {
		return 0
	}
	if a.Heading != "" && b.Heading != "" {
		if strings.EqualFold(a.Heading, b.Heading) {
			return 1.0
		}
	}
	ta := normalizedBlockText(a)
	tb := normalizedBlockText(b)
	if ta == "" && tb == "" {
		return 1.0
	}
	if ta == "" || tb == "" {
		return 0
	}
	if ta == tb {
		return 1.0
	}
	ba := runeBigrams(ta)
	bb := runeBigrams(tb)
	totalA := 0
	for _, c := range ba {
		totalA += c
	}
	totalB := 0
	for _, c := range bb {
		totalB += c
	}
	if totalA == 0 || totalB == 0 {
		return 0
	}
	inter := 0
	for k, ca := range ba {
		if cb, ok := bb[k]; ok {
			if ca < cb {
				inter += ca
			} else {
				inter += cb
			}
		}
	}
	return float64(2*inter) / float64(totalA+totalB)
}

type blockAnchor struct {
	origIdx int
	rewIdx  int
}

func alignParagraphBlocksLCS(origBlocks, rewBlocks []MarkdownBlock) []blockAnchor {
	m := len(origBlocks)
	n := len(rewBlocks)
	if m == 0 || n == 0 {
		return nil
	}
	const minSim = 0.25
	dp := make([][]float64, m+1)
	for i := range dp {
		dp[i] = make([]float64, n+1)
	}
	scores := make([][]float64, m)
	for i := 0; i < m; i++ {
		scores[i] = make([]float64, n)
		for j := 0; j < n; j++ {
			sim := blockTextSimilarity(origBlocks[i], rewBlocks[j])
			if sim >= 0.9999 {
				scores[i][j] = 2.0 // exact match gets decisive preference
			} else if sim >= minSim {
				scores[i][j] = sim
			}
		}
	}

	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			best := dp[i+1][j]
			if dp[i][j+1] > best {
				best = dp[i][j+1]
			}
			if scores[i][j] > 0 {
				cand := scores[i][j] + dp[i+1][j+1]
				if cand > best {
					best = cand
				}
			}
			dp[i][j] = best
		}
	}

	var anchors []blockAnchor
	i, j := 0, 0
	for i < m && j < n {
		if scores[i][j] > 0 && dp[i][j] <= scores[i][j]+dp[i+1][j+1]+1e-9 && dp[i][j] >= scores[i][j]+dp[i+1][j+1]-1e-9 {
			anchors = append(anchors, blockAnchor{origIdx: i, rewIdx: j})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			i++
		} else {
			j++
		}
	}
	return anchors
}

func mergeParagraphBlocksRespectingLocks(origBlocks, rewBlocks []MarkdownBlock, isMetaLocked func(MarkdownBlock) bool) (string, int, []string) {
	isLocked := func(b MarkdownBlock) bool {
		return b.Locked || (isMetaLocked != nil && isMetaLocked(b))
	}

	anchors := alignParagraphBlocksLCS(origBlocks, rewBlocks)
	// Sentinel anchor at the end to flush trailing gaps uniformly.
	anchors = append(anchors, blockAnchor{origIdx: len(origBlocks), rewIdx: len(rewBlocks)})

	var out []string
	skippedCount := 0
	var skippedTitles []string

	reconcileGap := func(oSlice, rSlice []MarkdownBlock) {
		hasLocked := false
		for _, ob := range oSlice {
			if isLocked(ob) {
				hasLocked = true
				break
			}
		}
		if !hasLocked {
			for _, rb := range rSlice {
				out = append(out, rb.Raw)
			}
			return
		}
		// 1-to-1 in-place replacement inside an aligned gap: preserve locked slots and
		// suppress the corresponding tampered rewrite block.
		if len(oSlice) == len(rSlice) {
			for k := range oSlice {
				if isLocked(oSlice[k]) {
					out = append(out, oSlice[k].Raw)
					skippedCount++
					skippedTitles = append(skippedTitles, oSlice[k].Title)
				} else {
					out = append(out, rSlice[k].Raw)
				}
			}
			return
		}
		// Unequal gap lengths: pair locked blocks with any partial-similarity tampered block
		// while preserving all genuinely inserted rewrite blocks AND all locked blocks.
		pairedRewForOrig := make([]int, len(oSlice))
		for k := range pairedRewForOrig {
			pairedRewForOrig[k] = -1
		}
		pairedOrigForRew := make([]int, len(rSlice))
		for k := range pairedOrigForRew {
			pairedOrigForRew[k] = -1
		}
		for oi, ob := range oSlice {
			if !isLocked(ob) {
				continue
			}
			bestJ := -1
			bestSim := 0.05
			for rj, rb := range rSlice {
				if pairedOrigForRew[rj] >= 0 {
					continue
				}
				if sim := blockTextSimilarity(ob, rb); sim > bestSim {
					bestSim = sim
					bestJ = rj
				}
			}
			if bestJ >= 0 {
				pairedRewForOrig[oi] = bestJ
				pairedOrigForRew[bestJ] = oi
			}
		}
		emittedOrig := make([]bool, len(oSlice))
		for rj, rb := range rSlice {
			if oi := pairedOrigForRew[rj]; oi >= 0 {
				out = append(out, oSlice[oi].Raw)
				emittedOrig[oi] = true
				skippedCount++
				skippedTitles = append(skippedTitles, oSlice[oi].Title)
			} else {
				out = append(out, rb.Raw)
			}
		}
		for oi, ob := range oSlice {
			if isLocked(ob) && !emittedOrig[oi] {
				out = append(out, ob.Raw)
				skippedCount++
				skippedTitles = append(skippedTitles, ob.Title)
			}
		}
	}

	prevO, prevR := 0, 0
	for _, anc := range anchors {
		reconcileGap(origBlocks[prevO:anc.origIdx], rewBlocks[prevR:anc.rewIdx])
		if anc.origIdx < len(origBlocks) && anc.rewIdx < len(rewBlocks) {
			ob := origBlocks[anc.origIdx]
			rb := rewBlocks[anc.rewIdx]
			if isLocked(ob) {
				out = append(out, ob.Raw)
				skippedCount++
				skippedTitles = append(skippedTitles, ob.Title)
			} else {
				out = append(out, rb.Raw)
			}
		}
		prevO = anc.origIdx + 1
		prevR = anc.rewIdx + 1
	}

	return strings.Join(out, "\n\n"), skippedCount, skippedTitles
}

func resolveReplacementByteRange(normMD, fragment string) (start, end int, ok bool) {
	orig := normalizeNewlines(fragment)
	if orig == "" {
		return 0, 0, false
	}
	if idx := strings.Index(normMD, orig); idx >= 0 {
		return idx, idx + len(orig), true
	}
	if trimmed := strings.TrimSpace(orig); trimmed != "" {
		if idx := strings.Index(normMD, trimmed); idx >= 0 {
			return idx, idx + len(trimmed), true
		}
	}
	return 0, 0, false
}

func byteRangesIntersect(aStart, aEnd, bStart, bEnd int) bool {
	return aStart < bEnd && bStart < aEnd
}

// SnippetOverlapLocked resolves the exact replacement byte range of fragment inside markdown
// and reports whether that range intersects ANY locked section or locked paragraph block
// (bidirectional range intersection, handling cross-paragraph spans and duplicate text).
func SnippetOverlapLocked(markdown, fragment string, lockedMeta map[string]bool) (bool, string) {
	normMD := normalizeNewlines(markdown)
	repStart, repEnd, ok := resolveReplacementByteRange(normMD, fragment)
	if !ok {
		return false, ""
	}
	secs := ParseMarkdownSections(normMD)
	hasHeadings := sectionsHaveHeadings(secs)
	titleCounts := map[string]int{}
	for _, s := range secs {
		if s.Title != "" {
			titleCounts[s.Title]++
		}
	}
	for _, sec := range secs {
		secLocked := sec.Locked || lockedMeta[sec.Key] ||
			(sec.Heading != "" && sec.Title != "" && titleCounts[sec.Title] == 1 && lockedMeta[sec.Title])
		if secLocked && byteRangesIntersect(repStart, repEnd, sec.StartByte, sec.EndByte) {
			return true, sec.Title
		}
		if !hasHeadings {
			continue
		}
		for _, p := range parseSectionParagraphBlocks(sec, normMD) {
			if (p.Locked || lockedMeta[p.Key]) && byteRangesIntersect(repStart, repEnd, p.StartByte, p.EndByte) {
				return true, p.Title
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

// ApplySafeRewrite applies an AI rewrite/polish pass to an existing tab while guaranteeing
// that all locked sections and paragraphs remain byte-identical.
func (h *Host) ApplySafeRewrite(tabID, rewritten, actor string) (DocState, int, []string, error) {
	return h.applySafeRewriteTab(tabID, "", rewritten, actor, false)
}

// WriteTabSafe creates a new tab or updates an existing tab while guaranteeing that all
// locked sections and paragraphs in an existing tab remain byte-identical.
func (h *Host) WriteTabSafe(tabID, tabTitle, markdown, actor string) (DocState, int, []string, error) {
	return h.applySafeRewriteTab(tabID, tabTitle, markdown, actor, true)
}

func (h *Host) applySafeRewriteTab(tabID, tabTitle, rewritten, actor string, createIfMissing bool) (DocState, int, []string, error) {
	_ = actor
	rawID := strings.TrimSpace(tabID)
	if hasPathTraversalToken(rawID) {
		return DocState{}, 0, nil, fmt.Errorf("invalid tab id %q", tabID)
	}

	h.mu.Lock()
	m, err := h.readManifestUnlocked()
	if err != nil {
		h.mu.Unlock()
		return DocState{}, 0, nil, err
	}

	var cleanID string
	if rawID == "" {
		if createIfMissing && strings.TrimSpace(tabTitle) != "" {
			cleanID = uniqueTabSlug(m.Tabs, tabTitle)
		} else if len(m.Tabs) > 0 {
			cleanID = m.Tabs[0].ID
		} else if createIfMissing {
			cleanID = "main"
		} else {
			h.mu.Unlock()
			return DocState{}, 0, nil, errors.New("document has no tabs")
		}
	} else if createIfMissing {
		cleanID, err = sanitizeOrSlugTabID(rawID)
		if err != nil {
			h.mu.Unlock()
			return DocState{}, 0, nil, err
		}
	} else {
		cleanID = rawID
	}

	tabIdx := slices.IndexFunc(m.Tabs, func(t TabEntry) bool { return t.ID == cleanID })
	if tabIdx < 0 && !createIfMissing {
		h.mu.Unlock()
		return DocState{}, 0, nil, fmt.Errorf("tab %q not found", cleanID)
	}

	declaredFile := "pages/" + cleanID + ".md"
	if tabIdx >= 0 {
		declaredFile = m.Tabs[tabIdx].File
	}
	pageAbs, _, err := resolveTabFileJailed(h.root, cleanID, declaredFile)
	if err != nil {
		h.mu.Unlock()
		return DocState{}, 0, nil, err
	}

	normalizedRew := normalizeNewlines(rewritten)
	merged := normalizedRew
	var skippedCount int
	var skippedTitles []string
	if tabIdx >= 0 {
		raw, _ := os.ReadFile(pageAbs)
		curMD := normalizeNewlines(string(raw))
		tabLocks := h.mergedLockedBlocksUnlocked(cleanID, curMD)
		merged, skippedCount, skippedTitles = ApplyRewriteRespectingLocksWithMap(curMD, normalizedRew, tabLocks)
	}

	if err := writeFileAtomic(pageAbs, []byte(merged), 0o644); err != nil {
		h.mu.Unlock()
		return DocState{}, 0, nil, err
	}

	trimmedTitle := strings.TrimSpace(tabTitle)
	if tabIdx >= 0 {
		if trimmedTitle != "" {
			m.Tabs[tabIdx].Title = trimmedTitle
		}
		m.Tabs[tabIdx].File = "pages/" + cleanID + ".md"
	} else {
		if trimmedTitle == "" {
			trimmedTitle = cleanID
		}
		m.Tabs = append(m.Tabs, TabEntry{
			ID:    cleanID,
			Title: trimmedTitle,
			File:  "pages/" + cleanID + ".md",
		})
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
