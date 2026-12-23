package project

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"agentlite/internal/memory"
)

const (
	// PrefixTokenBudget is the total estimated tokens of sources inlined in L2.
	PrefixTokenBudget = 24000
	// PrefixFileTokenCap is the largest single source that may be inlined.
	PrefixFileTokenCap = 8000
	// PrefixWindow is how long a revision stays current across content edits.
	PrefixWindow = 10 * time.Minute

	prefixRulesMaxLines    = 200
	prefixOverviewMaxLines = 120
	prefixWikiIndexLines   = 15
	prefixSummaryRunes     = 80
	// No file above this many bytes can fit PrefixFileTokenCap: ASCII costs a
	// quarter token per byte, and line-ending normalization at most halves a file.
	prefixMaxCandidateBytes = 2 * 4 * PrefixFileTokenCap
	prefixSummaryHeadBytes  = 64 << 10
	prefixRevLen            = 12
)

// PrefixBlock is one revision of a project's frozen L2 prompt block.
type PrefixBlock struct {
	ProjectID       string   `json:"project_id"`
	Rev             string   `json:"rev"`  // first 12 hex of SHA-256(Text)
	Text            string   `json:"text"` // the <project_context> block
	InContextTokens int      `json:"in_context_tokens"`
	InContextFiles  []string `json:"in_context_files,omitempty"` // inlined sources, sorted by path
	ManifestCount   int      `json:"manifest_count"`             // files listed but not inlined
}

// prefixNow is the clock of the revision window; tests replace it.
var prefixNow = time.Now

// prefixMu serializes revision cuts within this process.
var prefixMu sync.Mutex

// EstimateTokens is the fixed estimator of spec 9.3:
// ceil(asciiBytes / 4) + ceil(nonASCIIRunes × 1.5). No tokenizer is involved.
func EstimateTokens(s string) int {
	ascii, other := 0, 0
	for _, r := range s {
		if r < utf8.RuneSelf {
			ascii++
		} else {
			other++
		}
	}
	return (ascii+3)/4 + (other*3+1)/2
}

type prefixFile struct {
	rel    string // slash path relative to the project
	abs    string
	size   int64
	text   string // normalized text, set for in-context candidates
	tokens int
}

// BuildPrefix builds the L2 block for the project in dir. It is a pure
// function of the directory's bytes and of meta's ID, Title, Kind, Scope and
// Description: no timestamps, no absolute paths, no member names, no role.
func BuildPrefix(dir string, meta memory.ProjectMeta) (PrefixBlock, error) {
	block, _, err := buildPrefix(dir, meta)
	return block, err
}

// buildPrefix also returns a hash of the header inputs (title, description,
// kind, scope, rules) whose change cuts a revision immediately.
func buildPrefix(dir string, meta memory.ProjectMeta) (PrefixBlock, string, error) {
	id := memory.SanitizeSlug(meta.ID)
	if id == "" {
		return PrefixBlock{}, "", fmt.Errorf("project: prefix needs a project id (got %q)", meta.ID)
	}
	if fi, err := os.Stat(dir); err != nil {
		return PrefixBlock{}, "", fmt.Errorf("project: prefix for %q: %w", id, err)
	} else if !fi.IsDir() {
		return PrefixBlock{}, "", fmt.Errorf("project: prefix for %q: %s is not a directory", id, dir)
	}

	title := oneLine(meta.Title)
	if title == "" {
		title = id
	}
	kind := oneLine(meta.Kind)
	if kind == "" {
		kind = "unspecified"
	}
	scope, _ := EffectiveScope(meta, "")
	desc := oneLine(meta.Description)
	rules := capLines(readProjectText(filepath.Join(dir, "AGENTS.md")), prefixRulesMaxLines, "AGENTS.md")
	overview := capLines(readProjectText(filepath.Join(dir, "OVERVIEW.md")), prefixOverviewMaxLines, "OVERVIEW.md")

	files := listPrefixFiles(dir)
	selected, selectedTokens := selectInContext(files)
	inContext := make(map[string]bool, len(selected))
	for _, f := range selected {
		inContext[f.rel] = true
	}

	var sb strings.Builder
	sb.WriteString(`<project_context id="` + id + `">` + "\n")
	sb.WriteString("# Project: " + title + "\n")
	sb.WriteString("- id: `" + id + "` | kind: " + kind + " | scope: " + string(scope) + "\n")
	if desc != "" {
		sb.WriteString("- description: " + desc + "\n")
	}
	sb.WriteString("- files are under `projects/" + id + "/` in the workspace; the absolute path is in [member_profile]\n\n")

	section := func(heading, body string) {
		if strings.TrimSpace(body) == "" {
			return // empty sections are omitted
		}
		sb.WriteString(heading + "\n" + body + "\n\n")
	}

	section("## RULES.md (project rules; subordinate to global rules)", rules)
	section("## OVERVIEW.md", overview)
	section("## Subpages", strings.Join(listSubpages(dir), ", "))

	var links []string
	for _, ln := range readSourceLinks(filepath.Join(dir, "sources", "_links.json")) {
		from, rel := memory.SanitizeSlug(ln.FromProject), oneLine(ln.RelPath)
		if from == "" || rel == "" {
			continue
		}
		label := oneLine(ln.Label)
		if label == "" {
			label = rel
		}
		links = append(links, "- "+label+" -> projects/"+from+"/"+rel)
	}
	section("## Linked sources", strings.Join(links, "\n"))

	var inFiles []string
	var parts []string
	for _, f := range selected {
		inFiles = append(inFiles, f.rel)
		parts = append(parts, "### "+f.rel+"\n"+f.text)
	}
	section("## Sources in context", strings.Join(parts, "\n"))

	var rows []string
	for _, f := range files {
		if inContext[f.rel] {
			continue
		}
		name := filepath.Base(f.abs)
		rows = append(rows, "| "+tableCell(f.rel)+" | "+formatSize(f.size)+" | "+tableCell(fileType(name))+" | "+tableCell(summarizeFile(f.abs, name, f.size))+" |")
	}
	if len(rows) > 0 {
		section("## Source manifest (not in context; open with read / grep)",
			"| path | size | type | summary |\n|---|---|---|---|\n"+strings.Join(rows, "\n"))
	}

	section("## Wiki index", capLines(readProjectText(filepath.Join(dir, "wiki", "_index.md")), prefixWikiIndexLines, "wiki/_index.md"))
	sb.WriteString("</project_context>\n")

	text := sb.String()
	block := PrefixBlock{
		ProjectID:       id,
		Rev:             revOf(text),
		Text:            text,
		InContextTokens: selectedTokens,
		InContextFiles:  inFiles,
		ManifestCount:   len(rows),
	}
	header := sha256.Sum256([]byte(strings.Join([]string{id, title, kind, string(scope), desc, rules}, "\x00")))
	return block, hex.EncodeToString(header[:]), nil
}

func revOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:prefixRevLen]
}

// listPrefixFiles returns every regular file under sources/ and deliverables/
// (dot files and sources/_links.json excluded), sorted bytewise by path, with
// in-context candidates already read and measured.
func listPrefixFiles(dir string) []prefixFile {
	var files []prefixFile
	for _, top := range []string{"sources", "deliverables"} {
		root := filepath.Join(dir, top)
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if p == root {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if strings.HasPrefix(name, ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || strings.HasPrefix(name, ".") || isTransientName(name) {
				return nil
			}
			relOS, rerr := filepath.Rel(dir, p)
			if rerr != nil {
				return nil
			}
			rel := filepath.ToSlash(relOS)
			if rel == "sources/_links.json" {
				return nil
			}
			fi, ierr := d.Info()
			if ierr != nil {
				return nil
			}
			f := prefixFile{rel: rel, abs: p, size: fi.Size(), tokens: -1}
			// Candidates are the LoadProjectSources set: text files directly in sources/.
			if top == "sources" && filepath.Dir(relOS) == top && isTextName(name) && f.size <= prefixMaxCandidateBytes {
				if b, err := os.ReadFile(p); err == nil && isTextBytes(b) {
					if text := strings.Trim(normalizeText(string(b)), "\n"); strings.TrimSpace(text) != "" {
						if tok := EstimateTokens(text); tok <= PrefixFileTokenCap {
							f.text, f.tokens = text, tok
						}
					}
				}
			}
			files = append(files, f)
			return nil
		})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	return files
}

// selectInContext picks candidates smallest-first (estimated tokens, then
// path) while the running total stays within PrefixTokenBudget, and returns
// them sorted by path. Because larger files are considered later, adding a
// large file can never evict a smaller one.
func selectInContext(files []prefixFile) ([]prefixFile, int) {
	var cands []prefixFile
	for _, f := range files {
		if f.tokens >= 0 {
			cands = append(cands, f)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].tokens != cands[j].tokens {
			return cands[i].tokens < cands[j].tokens
		}
		return cands[i].rel < cands[j].rel
	})
	total := 0
	var picked []prefixFile
	for _, f := range cands {
		if total+f.tokens > PrefixTokenBudget {
			break
		}
		total += f.tokens
		picked = append(picked, f)
	}
	sort.Slice(picked, func(i, j int) bool { return picked[i].rel < picked[j].rel })
	return picked, total
}

// listSubpages returns the sorted topic subpages directly in the project directory.
func listSubpages(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if !e.Type().IsRegular() || strings.HasPrefix(n, ".") || !strings.HasSuffix(n, ".md") {
			continue
		}
		if n == "OVERVIEW.md" || n == "notes.md" || n == "AGENTS.md" {
			continue
		}
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func readSourceLinks(p string) []memory.SourceLink {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var out []memory.SourceLink
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

// readProjectText reads a text file, normalized and trimmed; "" when it is
// missing or not text.
func readProjectText(p string) string {
	b, err := os.ReadFile(p)
	if err != nil || !isTextBytes(b) {
		return ""
	}
	return strings.TrimSpace(normalizeText(string(b)))
}

// normalizeText drops a UTF-8 byte order mark and turns every line ending into "\n".
func normalizeText(s string) string {
	s = strings.TrimPrefix(s, "\uFEFF")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func isTextBytes(b []byte) bool {
	return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
}

// isTextName reports the text extensions LoadProjectSources reads, or no extension.
func isTextName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".md", ".txt", ".csv", ".json", ".log", ".eml", "":
		return true
	}
	return false
}

func fileType(name string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
	if ext == "" {
		return "file"
	}
	return ext
}

// capLines keeps the first limit lines and says how many were left out.
func capLines(text string, limit int, name string) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	if len(lines) <= limit {
		return text
	}
	return strings.Join(lines[:limit], "\n") + fmt.Sprintf("\n... (%d more lines; read %s)", len(lines)-limit, name)
}

// oneLine folds all whitespace, newlines included, into single spaces.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// tableCell makes a value safe inside one Markdown table cell.
func tableCell(s string) string {
	return strings.ReplaceAll(oneLine(s), "|", `\|`)
}

// formatSize renders a size in fixed units with integer arithmetic only:
// "812 B", "2.1 KB", "310.0 KB", "2.1 MB".
func formatSize(n int64) string {
	const kb, mb = int64(1024), int64(1024 * 1024)
	switch {
	case n < kb:
		return fmt.Sprintf("%d B", n)
	case n < mb:
		tenths := (n*10 + kb/2) / kb
		return fmt.Sprintf("%d.%d KB", tenths/10, tenths%10)
	default:
		tenths := (n*10 + mb/2) / mb
		return fmt.Sprintf("%d.%d MB", tenths/10, tenths%10)
	}
}

// summarizeFile is the manifest summary: for text, the first Markdown heading
// (in .md files) or the first non-empty line, trimmed to 80 runes; for
// anything else "(binary)". It reads at most the head of the file and never
// calls a model.
func summarizeFile(abs, name string, size int64) string {
	if !isTextName(name) {
		return "(binary)"
	}
	if size == 0 {
		return "(empty)"
	}
	f, err := os.Open(abs)
	if err != nil {
		return "(binary)"
	}
	defer f.Close()
	head, err := io.ReadAll(io.LimitReader(f, prefixSummaryHeadBytes))
	if err != nil {
		return "(binary)"
	}
	if len(head) == prefixSummaryHeadBytes {
		// The cut may fall inside a multi-byte rune; drop the broken tail.
		for i := 0; i < utf8.UTFMax && len(head) > 0 && !utf8.Valid(head); i++ {
			head = head[:len(head)-1]
		}
	}
	if !isTextBytes(head) {
		return "(binary)"
	}
	preferHeading := strings.EqualFold(filepath.Ext(name), ".md")
	first := ""
	for _, line := range strings.Split(normalizeText(string(head)), "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if first == "" {
			first = t
			if !preferHeading {
				break
			}
		}
		if preferHeading && strings.HasPrefix(t, "#") {
			if h := strings.TrimSpace(strings.TrimLeft(t, "#")); h != "" {
				first = h
				break
			}
		}
	}
	if first == "" {
		return "(empty)"
	}
	first = oneLine(first)
	if r := []rune(first); len(r) > prefixSummaryRunes {
		first = strings.TrimSpace(string(r[:prefixSummaryRunes]))
	}
	return first
}

// ---------- Revision store (spec 9.4) ----------

// prefixCurrent is _meta/prefix/current.json.
type prefixCurrent struct {
	ProjectID       string    `json:"project_id"`
	Rev             string    `json:"rev"`
	CreatedAt       time.Time `json:"created_at"`
	HeaderHash      string    `json:"header_hash"`
	InContextTokens int       `json:"in_context_tokens"`
	InContextFiles  []string  `json:"in_context_files,omitempty"`
	ManifestCount   int       `json:"manifest_count"`
}

func prefixDir(dir string) string { return filepath.Join(dir, "_meta", "prefix") }

func validRev(rev string) bool {
	if len(rev) != prefixRevLen {
		return false
	}
	for _, r := range rev {
		if !(r >= '0' && r <= '9') && !(r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func readPrefixCurrent(dir string) (prefixCurrent, bool) {
	b, err := os.ReadFile(filepath.Join(prefixDir(dir), "current.json"))
	if err != nil {
		return prefixCurrent{}, false
	}
	var cur prefixCurrent
	if json.Unmarshal(b, &cur) != nil || !validRev(cur.Rev) {
		return prefixCurrent{}, false
	}
	return cur, true
}

// readPrefixText returns a stored revision's text, verified against its name.
func readPrefixText(dir, rev string) (string, bool) {
	if !validRev(rev) {
		return "", false
	}
	b, err := os.ReadFile(filepath.Join(prefixDir(dir), rev+".txt"))
	if err != nil {
		return "", false
	}
	text := string(b)
	if revOf(text) != rev {
		return "", false
	}
	return text, true
}

// CurrentPrefixRev returns the project's current stored revision, or "".
func CurrentPrefixRev(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	cur, ok := readPrefixCurrent(dir)
	if !ok {
		return ""
	}
	return cur.Rev
}

// PrefixRevisionTime returns when the stored revision rev was cut. A project
// file modified after that time is not reflected in the revision's block.
func PrefixRevisionTime(dir, rev string) (time.Time, bool) {
	rev = strings.ToLower(strings.TrimSpace(rev))
	if strings.TrimSpace(dir) == "" || !validRev(rev) {
		return time.Time{}, false
	}
	fi, err := os.Stat(filepath.Join(prefixDir(dir), rev+".txt"))
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

// LoadPrefixRevision reads a stored revision. Threads keep the revision they
// started with for life, so old revisions are never deleted here.
func LoadPrefixRevision(dir, projectID, rev string) (PrefixBlock, error) {
	rev = strings.ToLower(strings.TrimSpace(rev))
	text, ok := readPrefixText(dir, rev)
	if !ok {
		return PrefixBlock{}, fmt.Errorf("%w: prefix revision %q", ErrNotFound, rev)
	}
	block := PrefixBlock{ProjectID: memory.SanitizeSlug(projectID), Rev: rev, Text: text}
	if cur, ok := readPrefixCurrent(dir); ok && cur.Rev == rev {
		block.InContextTokens = cur.InContextTokens
		block.InContextFiles = cur.InContextFiles
		block.ManifestCount = cur.ManifestCount
		if block.ProjectID == "" {
			block.ProjectID = cur.ProjectID
		}
	}
	return block, nil
}

// EnsurePrefixRevision returns the revision a thread created now must freeze,
// cutting a new one when the rules of spec 9.4 say so:
//
//   - No stored revision, or forceImmediate: cut now.
//   - Title, description, kind, scope or RULES.md changed: cut now.
//   - Anything else changed (overview, subpages, links, sources, wiki index):
//     the current revision stays for PrefixWindow from its creation, so a burst
//     of edits does not give every new thread a different prefix. After the
//     window the next call cuts a new revision.
//   - Nothing changed: the current revision, whatever its age.
//
// Revisions are stored as _meta/prefix/<rev>.txt with _meta/prefix/current.json
// naming the current one. A Team Project replica is never built here: its
// revisions come from the server, so only an already stored one is returned.
func EnsurePrefixRevision(dir string, meta memory.ProjectMeta, forceImmediate bool) (PrefixBlock, error) {
	prefixMu.Lock()
	defer prefixMu.Unlock()

	cur, haveCur := readPrefixCurrent(dir)
	var curText string
	if haveCur {
		curText, haveCur = readPrefixText(dir, cur.Rev)
	}
	stored := func() PrefixBlock {
		id := memory.SanitizeSlug(meta.ID)
		if id == "" {
			id = cur.ProjectID
		}
		return PrefixBlock{
			ProjectID:       id,
			Rev:             cur.Rev,
			Text:            curText,
			InContextTokens: cur.InContextTokens,
			InContextFiles:  cur.InContextFiles,
			ManifestCount:   cur.ManifestCount,
		}
	}

	if meta.Origin != nil {
		if haveCur {
			return stored(), nil
		}
		return PrefixBlock{}, fmt.Errorf("%w: no prefix revision of team project %q has been fetched yet", ErrOffline, meta.ID)
	}

	block, headerHash, err := buildPrefix(dir, meta)
	if err != nil {
		return PrefixBlock{}, err
	}
	if haveCur && !forceImmediate {
		if block.Rev == cur.Rev {
			return block, nil
		}
		age := prefixNow().Sub(cur.CreatedAt)
		if headerHash == cur.HeaderHash && age >= 0 && age < PrefixWindow {
			return stored(), nil
		}
	}

	if err := writeFileAtomic(filepath.Join(prefixDir(dir), block.Rev+".txt"), []byte(block.Text)); err != nil {
		return PrefixBlock{}, err
	}
	next := prefixCurrent{
		ProjectID:       block.ProjectID,
		Rev:             block.Rev,
		CreatedAt:       prefixNow().UTC(),
		HeaderHash:      headerHash,
		InContextTokens: block.InContextTokens,
		InContextFiles:  block.InContextFiles,
		ManifestCount:   block.ManifestCount,
	}
	if haveCur && block.Rev == cur.Rev {
		// A forced cut of unchanged content keeps the revision's creation time.
		next.CreatedAt = cur.CreatedAt
	}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return PrefixBlock{}, err
	}
	if err := writeFileAtomic(filepath.Join(prefixDir(dir), "current.json"), b); err != nil {
		return PrefixBlock{}, err
	}
	return block, nil
}
