package docscore

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	// MarkerRelPath is the canonical manifest marker that identifies a Studio Docs folder.
	// Plain folders containing only .md files without project/doc.json are never matched.
	MarkerRelPath = "project/doc.json"

	// SuggestionsRelPath stores Agent and collaborator Track-Changes cards.
	SuggestionsRelPath = "project/suggestions.json"

	// PagesRelDir is the jailed directory under <root>/project/pages/ for standard .md files.
	PagesRelDir = "project/pages"

	SuggestionOpen     = "open"
	SuggestionAccepted = "accepted"
	SuggestionRejected = "rejected"

	maxImportBytes = 32 << 20
	maxJSONBytes   = 16 << 20
)

//go:embed docs_ui/index.html
var embeddedEditorHTML string

// EditorHTML returns the self-contained Studio Docs Chinese 4-skin web editor HTML.
func EditorHTML() string {
	return embeddedEditorHTML
}

// TabEntry describes one sub-document tab inside project/doc.json.
type TabEntry struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	File  string `json:"file"` // relative to project/, e.g. "pages/main.md"
}

// DocManifest is the on-disk schema of project/doc.json.
type DocManifest struct {
	V         int        `json:"v"`
	Title     string     `json:"title"`
	Tabs      []TabEntry `json:"tabs"`
	UpdatedAt string     `json:"updatedAt"`
}

// Suggestion represents one Track-Changes card stored in project/suggestions.json.
type Suggestion struct {
	ID          string `json:"id"`
	TabID       string `json:"tabId"`
	AnchorQuote string `json:"anchorQuote,omitempty"`
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
	Rationale   string `json:"rationale,omitempty"`
	Author      string `json:"author"`
	Status      string `json:"status"` // "open" | "accepted" | "rejected"
	CreatedAt   string `json:"createdAt"`
	DecidedBy   string `json:"decidedBy,omitempty"`
	DecidedAt   string `json:"decidedAt,omitempty"`
}

// SuggestionInput configures creating a new open Track-Changes suggestion.
type SuggestionInput struct {
	TabID       string `json:"tabId"`
	AnchorQuote string `json:"anchorQuote"`
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
	Rationale   string `json:"rationale"`
	Author      string `json:"author"`
}

type suggestionsDisk struct {
	V           int          `json:"v"`
	Suggestions []Suggestion `json:"suggestions"`
}

// OutlineItem represents an extracted H1-H4 Markdown heading.
type OutlineItem struct {
	ID       string `json:"id"`
	TabID    string `json:"tabId"`
	TabTitle string `json:"tabTitle,omitempty"`
	Level    int    `json:"level"` // 1..4
	Text     string `json:"text"`
	Line     int    `json:"line"` // 1-based line number in the tab's .md file
}

// DocStats holds Chinese/English mixed word and character statistics.
type DocStats struct {
	Chars      int `json:"chars"`
	Words      int `json:"words"`
	Lines      int `json:"lines"`
	Paragraphs int `json:"paragraphs"`
}

// TabState contains a tab's metadata, live Markdown content read from disk, outline, and stats.
type TabState struct {
	ID           string          `json:"id"`
	Title        string          `json:"title"`
	File         string          `json:"file"`
	Markdown     string          `json:"markdown"`
	Outline      []OutlineItem   `json:"outline"`
	Stats        DocStats        `json:"stats"`
	LockedBlocks map[string]bool `json:"lockedBlocks,omitempty"`
	UpdatedAt    string          `json:"updatedAt,omitempty"`
}

// DocState is the full live snapshot of a Studio Docs project.
type DocState struct {
	V           int           `json:"v"`
	Title       string        `json:"title"`
	Tabs        []TabState    `json:"tabs"`
	Outline     []OutlineItem `json:"outline"`
	Stats       DocStats      `json:"stats"`
	Suggestions []Suggestion  `json:"suggestions"`
	OpenCount   int           `json:"openCount"`
	UpdatedAt   string        `json:"updatedAt"`
}

// Finding reports a validation error or warning from Check.
type Finding struct {
	File    string `json:"file"`
	Level   string `json:"level"` // "error" | "warning"
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

// IsDocsFolder reports whether absRoot contains the explicit project/doc.json marker file.
func IsDocsFolder(absRoot string) bool {
	if strings.TrimSpace(absRoot) == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(absRoot, filepath.FromSlash(MarkerRelPath)))
	return err == nil && !st.IsDir()
}

// ReadTitle extracts the human-readable title from project/doc.json.
func ReadTitle(absRoot string) string {
	raw, err := os.ReadFile(filepath.Join(absRoot, filepath.FromSlash(MarkerRelPath)))
	if err == nil {
		var m struct {
			Title string `json:"title"`
		}
		if json.Unmarshal(raw, &m) == nil && strings.TrimSpace(m.Title) != "" {
			return strings.TrimSpace(m.Title)
		}
	}
	base := filepath.Base(strings.TrimSpace(absRoot))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "协作云文档"
	}
	return base
}

// Scaffold initializes a new Studio Docs project folder with project/doc.json,
// project/pages/main.md, and project/suggestions.json.
func Scaffold(absRoot, title string) error {
	root, err := filepath.Abs(strings.TrimSpace(absRoot))
	if err != nil {
		return err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		base := filepath.Base(root)
		if base != "" && base != "." && base != string(filepath.Separator) {
			title = base
		} else {
			title = "协作云文档"
		}
	}
	pagesDir := filepath.Join(root, filepath.FromSlash(PagesRelDir))
	if err := os.MkdirAll(pagesDir, 0o755); err != nil {
		return err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	mainMDPath := filepath.Join(pagesDir, "main.md")
	if _, err := os.Stat(mainMDPath); errors.Is(err, os.ErrNotExist) {
		starter := fmt.Sprintf("# %s\n\n在此开始编写文档内容。支持多页签章节管理、划词批注、Agent 修订建议与 Word (.docx) 双向导入导出。\n", title)
		if err := writeFileAtomic(mainMDPath, []byte(starter), 0o644); err != nil {
			return err
		}
	}

	markerPath := filepath.Join(root, filepath.FromSlash(MarkerRelPath))
	if _, err := os.Stat(markerPath); errors.Is(err, os.ErrNotExist) {
		manifest := DocManifest{
			V:     1,
			Title: title,
			Tabs: []TabEntry{
				{
					ID:    "main",
					Title: "正文",
					File:  "pages/main.md",
				},
			},
			UpdatedAt: now,
		}
		if err := writeJSONAtomic(markerPath, manifest); err != nil {
			return err
		}
	}

	sugPath := filepath.Join(root, filepath.FromSlash(SuggestionsRelPath))
	if _, err := os.Stat(sugPath); errors.Is(err, os.ErrNotExist) {
		if err := writeJSONAtomic(sugPath, suggestionsDisk{V: 1, Suggestions: []Suggestion{}}); err != nil {
			return err
		}
	}
	return nil
}

// Check validates project/doc.json, tab definitions, referenced project/pages/<id>.md files,
// and project/suggestions.json if present.
func Check(absRoot string) []Finding {
	findings := []Finding{}
	root, err := filepath.Abs(strings.TrimSpace(absRoot))
	if err != nil {
		return append(findings, Finding{
			File:    MarkerRelPath,
			Level:   "error",
			Message: fmt.Sprintf("Invalid root path: %v", err),
		})
	}

	markerPath := filepath.Join(root, filepath.FromSlash(MarkerRelPath))
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		return append(findings, Finding{
			File:    MarkerRelPath,
			Level:   "error",
			Message: "Missing project/doc.json.",
		})
	}

	var manifest DocManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return append(findings, Finding{
			File:    MarkerRelPath,
			Level:   "error",
			Message: fmt.Sprintf("project/doc.json is not valid JSON: %v", err),
		})
	}
	if strings.TrimSpace(manifest.Title) == "" {
		findings = append(findings, Finding{
			File:    MarkerRelPath,
			Level:   "warning",
			Message: "Document title in project/doc.json is empty.",
		})
	}
	if len(manifest.Tabs) == 0 {
		findings = append(findings, Finding{
			File:    MarkerRelPath,
			Level:   "error",
			Message: "project/doc.json must contain at least one tab.",
		})
		return findings
	}

	seenIDs := map[string]bool{}
	for idx, tab := range manifest.Tabs {
		cleanID, idErr := sanitizeStrictTabID(tab.ID)
		if idErr != nil || cleanID != tab.ID {
			findings = append(findings, Finding{
				File:    MarkerRelPath,
				Level:   "error",
				Message: fmt.Sprintf("Tab #%d has invalid id %q.", idx+1, tab.ID),
			})
			continue
		}
		if seenIDs[cleanID] {
			findings = append(findings, Finding{
				File:    MarkerRelPath,
				Level:   "error",
				Message: fmt.Sprintf("Duplicate tab id %q in project/doc.json.", cleanID),
			})
			continue
		}
		seenIDs[cleanID] = true

		pageAbs, relDisplay, pathErr := resolveTabFileJailed(root, cleanID, tab.File)
		if pathErr != nil {
			findings = append(findings, Finding{
				File:    MarkerRelPath,
				Level:   "error",
				Message: fmt.Sprintf("Tab %q file %q escapes project/pages/: %v", cleanID, tab.File, pathErr),
			})
			continue
		}
		st, statErr := os.Stat(pageAbs)
		if statErr != nil || st.IsDir() {
			findings = append(findings, Finding{
				File:    relDisplay,
				Level:   "error",
				Message: fmt.Sprintf("Referenced Markdown page %q does not exist.", relDisplay),
			})
		}
	}

	sugPath := filepath.Join(root, filepath.FromSlash(SuggestionsRelPath))
	if sugRaw, err := os.ReadFile(sugPath); err == nil {
		sugs, parseErr := parseSuggestionsBytes(sugRaw)
		if parseErr != nil {
			findings = append(findings, Finding{
				File:    SuggestionsRelPath,
				Level:   "error",
				Message: fmt.Sprintf("project/suggestions.json is not valid JSON: %v", parseErr),
			})
		} else {
			for _, s := range sugs {
				if s.Status == SuggestionOpen && s.TabID != "" && !seenIDs[s.TabID] {
					findings = append(findings, Finding{
						File:    SuggestionsRelPath,
						Level:   "warning",
						Message: fmt.Sprintf("Open suggestion %q references missing tab %q.", s.ID, s.TabID),
					})
				}
			}
		}
	}

	return findings
}

// Host manages a Studio Docs folder on disk and coordinates live SSE broadcasts.
type Host struct {
	mu          sync.Mutex
	root        string
	onBroadcast func(event string, payload any)
}

// NewHost opens an existing Studio Docs project rooted at absRoot.
func NewHost(absRoot string, onBroadcast func(event string, payload any)) (*Host, error) {
	root, err := filepath.Abs(strings.TrimSpace(absRoot))
	if err != nil {
		return nil, err
	}
	if !IsDocsFolder(root) {
		return nil, fmt.Errorf("docscore: %s is missing %s", root, MarkerRelPath)
	}
	if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(PagesRelDir)), 0o755); err != nil {
		return nil, err
	}
	return &Host{
		root:        root,
		onBroadcast: onBroadcast,
	}, nil
}

// Root returns the absolute root path of the Studio Docs folder.
func (h *Host) Root() string {
	return h.root
}

func (h *Host) broadcast(event string, payload any) {
	if h != nil && h.onBroadcast != nil {
		h.onBroadcast(event, payload)
	}
}

// ReadState reads project/doc.json, live Markdown files from project/pages/*.md,
// heading outlines (H1-H4), word/character statistics, and Track-Changes suggestions.
func (h *Host) ReadState() (DocState, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.readStateUnlocked()
}

func (h *Host) readManifestUnlocked() (DocManifest, error) {
	raw, err := os.ReadFile(filepath.Join(h.root, filepath.FromSlash(MarkerRelPath)))
	if err != nil {
		return DocManifest{}, err
	}
	var m DocManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return DocManifest{}, fmt.Errorf("invalid %s: %w", MarkerRelPath, err)
	}
	if m.V <= 0 {
		m.V = 1
	}
	if strings.TrimSpace(m.Title) == "" {
		m.Title = ReadTitle(h.root)
	}
	return m, nil
}

func (h *Host) writeManifestUnlocked(m DocManifest) error {
	if m.V <= 0 {
		m.V = 1
	}
	if m.UpdatedAt == "" {
		m.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return writeJSONAtomic(filepath.Join(h.root, filepath.FromSlash(MarkerRelPath)), m)
}

func (h *Host) readSuggestionsUnlocked() ([]Suggestion, error) {
	p := filepath.Join(h.root, filepath.FromSlash(SuggestionsRelPath))
	raw, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return []Suggestion{}, nil
	}
	if err != nil {
		return nil, err
	}
	return parseSuggestionsBytes(raw)
}

func (h *Host) writeSuggestionsUnlocked(list []Suggestion) error {
	if list == nil {
		list = []Suggestion{}
	}
	return writeJSONAtomic(filepath.Join(h.root, filepath.FromSlash(SuggestionsRelPath)), suggestionsDisk{
		V:           1,
		Suggestions: list,
	})
}

func parseSuggestionsBytes(raw []byte) ([]Suggestion, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []Suggestion{}, nil
	}
	if trimmed[0] == '[' {
		var list []Suggestion
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		if list == nil {
			list = []Suggestion{}
		}
		return normalizeSuggestions(list), nil
	}
	var disk suggestionsDisk
	if err := json.Unmarshal(trimmed, &disk); err != nil {
		return nil, err
	}
	return normalizeSuggestions(disk.Suggestions), nil
}

func normalizeSuggestions(in []Suggestion) []Suggestion {
	out := make([]Suggestion, 0, len(in))
	for _, s := range in {
		switch s.Status {
		case SuggestionAccepted, SuggestionRejected:
		default:
			s.Status = SuggestionOpen
		}
		out = append(out, s)
	}
	return out
}

func (h *Host) readStateUnlocked() (DocState, error) {
	m, err := h.readManifestUnlocked()
	if err != nil {
		return DocState{}, err
	}
	sugs, err := h.readSuggestionsUnlocked()
	if err != nil {
		sugs = []Suggestion{}
	}

	tabs := make([]TabState, 0, len(m.Tabs))
	allOutline := []OutlineItem{}
	var totalStats DocStats

	for _, entry := range m.Tabs {
		cleanID, idErr := sanitizeStrictTabID(entry.ID)
		if idErr != nil {
			continue
		}
		pageAbs, _, pathErr := resolveTabFileJailed(h.root, cleanID, entry.File)
		var md string
		var modAt string
		if pathErr == nil {
			if raw, rerr := os.ReadFile(pageAbs); rerr == nil {
				md = normalizeNewlines(string(raw))
			}
			if st, serr := os.Stat(pageAbs); serr == nil {
				modAt = st.ModTime().UTC().Format(time.RFC3339)
			}
		}
		tabTitle := strings.TrimSpace(entry.Title)
		if tabTitle == "" {
			tabTitle = cleanID
		}
		relFile := "pages/" + cleanID + ".md"
		outline := ExtractOutline(cleanID, tabTitle, md)
		stats := ComputeStats(md)
		totalStats.Chars += stats.Chars
		totalStats.Words += stats.Words
		totalStats.Lines += stats.Lines
		totalStats.Paragraphs += stats.Paragraphs
		allOutline = append(allOutline, outline...)

		tabs = append(tabs, TabState{
			ID:           cleanID,
			Title:        tabTitle,
			File:         relFile,
			Markdown:     md,
			Outline:      outline,
			Stats:        stats,
			LockedBlocks: h.mergedLockedBlocksUnlocked(cleanID, md),
			UpdatedAt:    modAt,
		})
	}

	openCount := 0
	for _, s := range sugs {
		if s.Status == SuggestionOpen {
			openCount++
		}
	}

	return DocState{
		V:           m.V,
		Title:       m.Title,
		Tabs:        tabs,
		Outline:     allOutline,
		Stats:       totalStats,
		Suggestions: sugs,
		OpenCount:   openCount,
		UpdatedAt:   m.UpdatedAt,
	}, nil
}

// SetTitle updates the document title in project/doc.json and broadcasts a "doc" event.
func (h *Host) SetTitle(title string) (DocState, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return DocState{}, errors.New("document title cannot be empty")
	}

	h.mu.Lock()
	m, err := h.readManifestUnlocked()
	if err != nil {
		h.mu.Unlock()
		return DocState{}, err
	}
	m.Title = title
	m.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := h.writeManifestUnlocked(m); err != nil {
		h.mu.Unlock()
		return DocState{}, err
	}
	state, err := h.readStateUnlocked()
	h.mu.Unlock()
	if err != nil {
		return DocState{}, err
	}
	h.broadcast("doc", state)
	return state, nil
}

// WriteTab creates or updates a tab's Markdown file under project/pages/<id>.md,
// updates project/doc.json atomically, and broadcasts a "doc" event.
func (h *Host) WriteTab(tabID, tabTitle, markdown, author string) (DocState, error) {
	_ = author
	rawID := strings.TrimSpace(tabID)
	if hasPathTraversalToken(rawID) {
		return DocState{}, fmt.Errorf("invalid tab id %q", tabID)
	}

	h.mu.Lock()
	m, err := h.readManifestUnlocked()
	if err != nil {
		h.mu.Unlock()
		return DocState{}, err
	}

	var cleanID string
	if rawID == "" {
		if strings.TrimSpace(tabTitle) != "" {
			cleanID = uniqueTabSlug(m.Tabs, tabTitle)
		} else if len(m.Tabs) > 0 {
			cleanID = m.Tabs[0].ID
		} else {
			cleanID = "main"
		}
	} else {
		cleanID, err = sanitizeOrSlugTabID(rawID)
		if err != nil {
			h.mu.Unlock()
			return DocState{}, err
		}
	}

	pageAbs, _, err := resolveTabFileJailed(h.root, cleanID, "pages/"+cleanID+".md")
	if err != nil {
		h.mu.Unlock()
		return DocState{}, err
	}

	normalizedMD := normalizeNewlines(markdown)
	if err := writeFileAtomic(pageAbs, []byte(normalizedMD), 0o644); err != nil {
		h.mu.Unlock()
		return DocState{}, err
	}
	if disk := h.readLocksDiskUnlocked(); disk[cleanID] != nil {
		disk[cleanID] = LockedBlocksMap(normalizedMD)
		_ = h.writeLocksDiskUnlocked(disk)
	}

	idx := slices.IndexFunc(m.Tabs, func(t TabEntry) bool { return t.ID == cleanID })
	trimmedTitle := strings.TrimSpace(tabTitle)
	if idx >= 0 {
		if trimmedTitle != "" {
			m.Tabs[idx].Title = trimmedTitle
		}
		m.Tabs[idx].File = "pages/" + cleanID + ".md"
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
		return DocState{}, err
	}
	state, err := h.readStateUnlocked()
	h.mu.Unlock()
	if err != nil {
		return DocState{}, err
	}
	h.broadcast("doc", state)
	return state, nil
}

// DeleteTab removes a tab and its Markdown file while ensuring at least 1 tab remains.
func (h *Host) DeleteTab(tabID string) (DocState, error) {
	rawID := strings.TrimSpace(tabID)
	if rawID == "" || hasPathTraversalToken(rawID) {
		return DocState{}, fmt.Errorf("invalid tab id %q", tabID)
	}

	h.mu.Lock()
	m, err := h.readManifestUnlocked()
	if err != nil {
		h.mu.Unlock()
		return DocState{}, err
	}
	if len(m.Tabs) <= 1 {
		h.mu.Unlock()
		return DocState{}, errors.New("至少需要保留一个文档页签，无法删除最后一个页签")
	}
	idx := slices.IndexFunc(m.Tabs, func(t TabEntry) bool { return t.ID == rawID })
	if idx < 0 {
		h.mu.Unlock()
		return DocState{}, fmt.Errorf("tab %q not found", rawID)
	}
	removed := m.Tabs[idx]
	m.Tabs = append(m.Tabs[:idx], m.Tabs[idx+1:]...)
	m.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := h.writeManifestUnlocked(m); err != nil {
		h.mu.Unlock()
		return DocState{}, err
	}
	if pageAbs, _, perr := resolveTabFileJailed(h.root, removed.ID, removed.File); perr == nil {
		_ = os.Remove(pageAbs)
	}
	state, err := h.readStateUnlocked()
	h.mu.Unlock()
	if err != nil {
		return DocState{}, err
	}
	h.broadcast("doc", state)
	return state, nil
}

// ProposeSuggestion records an open Track-Changes suggestion in project/suggestions.json
// and broadcasts the updated DocState.
func (h *Host) ProposeSuggestion(in SuggestionInput) (Suggestion, error) {
	orig := normalizeNewlines(in.Original)
	repl := normalizeNewlines(in.Replacement)
	if strings.TrimSpace(orig) == "" && strings.TrimSpace(repl) == "" {
		return Suggestion{}, errors.New("original and replacement cannot both be empty")
	}

	h.mu.Lock()
	m, err := h.readManifestUnlocked()
	if err != nil {
		h.mu.Unlock()
		return Suggestion{}, err
	}
	if len(m.Tabs) == 0 {
		h.mu.Unlock()
		return Suggestion{}, errors.New("document has no tabs")
	}

	targetTabID := strings.TrimSpace(in.TabID)
	if targetTabID == "" {
		targetTabID = m.Tabs[0].ID
	} else {
		if !slices.ContainsFunc(m.Tabs, func(t TabEntry) bool { return t.ID == targetTabID }) {
			h.mu.Unlock()
			return Suggestion{}, fmt.Errorf("tab %q not found", targetTabID)
		}
	}

	author := strings.TrimSpace(in.Author)
	if author == "" {
		author = "✦ Agent Lite"
	}
	anchor := strings.TrimSpace(normalizeNewlines(in.AnchorQuote))
	if anchor == "" && orig != "" {
		runes := []rune(strings.TrimSpace(orig))
		if len(runes) > 80 {
			anchor = string(runes[:80]) + "…"
		} else {
			anchor = string(runes)
		}
	}

	sugs, err := h.readSuggestionsUnlocked()
	if err != nil {
		h.mu.Unlock()
		return Suggestion{}, err
	}

	sug := Suggestion{
		ID:          "sug_" + randomHex(6),
		TabID:       targetTabID,
		AnchorQuote: anchor,
		Original:    orig,
		Replacement: repl,
		Rationale:   strings.TrimSpace(in.Rationale),
		Author:      author,
		Status:      SuggestionOpen,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	sugs = append(sugs, sug)
	if err := h.writeSuggestionsUnlocked(sugs); err != nil {
		h.mu.Unlock()
		return Suggestion{}, err
	}
	state, err := h.readStateUnlocked()
	h.mu.Unlock()
	if err != nil {
		return Suggestion{}, err
	}
	h.broadcast("doc", state)
	return sug, nil
}

// DecideSuggestion accepts or rejects an open Track-Changes suggestion.
// When accept is true, Original is replaced with Replacement in the target tab's .md
// (or Replacement is appended cleanly when Original == ""), and "doc" is broadcast.
func (h *Host) DecideSuggestion(id string, accept bool, actor string) (DocState, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return DocState{}, errors.New("suggestion id is required")
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "Owner"
	}

	h.mu.Lock()
	m, err := h.readManifestUnlocked()
	if err != nil {
		h.mu.Unlock()
		return DocState{}, err
	}
	sugs, err := h.readSuggestionsUnlocked()
	if err != nil {
		h.mu.Unlock()
		return DocState{}, err
	}
	idx := slices.IndexFunc(sugs, func(s Suggestion) bool { return s.ID == id })
	if idx < 0 {
		h.mu.Unlock()
		return DocState{}, fmt.Errorf("suggestion %q not found", id)
	}
	sug := sugs[idx]
	if sug.Status != SuggestionOpen {
		h.mu.Unlock()
		return DocState{}, fmt.Errorf("suggestion %q is already %s", id, sug.Status)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if accept {
		tabIdx := slices.IndexFunc(m.Tabs, func(t TabEntry) bool { return t.ID == sug.TabID })
		if tabIdx < 0 && len(m.Tabs) > 0 {
			tabIdx = 0
		}
		if tabIdx < 0 {
			h.mu.Unlock()
			return DocState{}, errors.New("target tab not found")
		}
		tab := m.Tabs[tabIdx]
		pageAbs, _, perr := resolveTabFileJailed(h.root, tab.ID, tab.File)
		if perr != nil {
			h.mu.Unlock()
			return DocState{}, perr
		}
		rawMD, _ := os.ReadFile(pageAbs)
		curMD := normalizeNewlines(string(rawMD))
		orig := normalizeNewlines(sug.Original)
		repl := normalizeNewlines(sug.Replacement)

		if orig != "" {
			tabLocks := h.mergedLockedBlocksUnlocked(tab.ID, curMD)
			if isLocked, title := SnippetOverlapLocked(curMD, orig, tabLocks); isLocked {
				h.mu.Unlock()
				return DocState{}, fmt.Errorf("段落「%s」已开启定稿锁，请先解锁后再应用修订建议", title)
			}
		}

		var nextMD string
		if orig == "" {
			trimmedCur := strings.TrimRight(curMD, "\n")
			if trimmedCur == "" {
				nextMD = repl
			} else {
				nextMD = trimmedCur + "\n\n" + strings.TrimLeft(repl, "\n")
			}
			if !strings.HasSuffix(nextMD, "\n") {
				nextMD += "\n"
			}
		} else {
			if strings.Contains(curMD, orig) {
				nextMD = strings.Replace(curMD, orig, repl, 1)
			} else if trimmedOrig := strings.TrimSpace(orig); trimmedOrig != "" && strings.Contains(curMD, trimmedOrig) {
				nextMD = strings.Replace(curMD, trimmedOrig, repl, 1)
			} else {
				h.mu.Unlock()
				return DocState{}, errors.New("原文片段已被修改，无法自动套用该修订建议")
			}
		}

		if err := writeFileAtomic(pageAbs, []byte(nextMD), 0o644); err != nil {
			h.mu.Unlock()
			return DocState{}, err
		}
		m.UpdatedAt = now
		if err := h.writeManifestUnlocked(m); err != nil {
			h.mu.Unlock()
			return DocState{}, err
		}
		sugs[idx].Status = SuggestionAccepted
	} else {
		sugs[idx].Status = SuggestionRejected
	}

	sugs[idx].DecidedBy = actor
	sugs[idx].DecidedAt = now
	if err := h.writeSuggestionsUnlocked(sugs); err != nil {
		h.mu.Unlock()
		return DocState{}, err
	}
	decidedSug := sugs[idx]
	state, err := h.readStateUnlocked()
	h.mu.Unlock()
	if err != nil {
		return DocState{}, err
	}
	h.broadcast("doc", state)
	h.broadcast("suggestion_decided", decidedSug)
	return state, nil
}

// ExportMarkdown exports a single tab (or all tabs when tabID == "") as clean Markdown bytes.
func (h *Host) ExportMarkdown(tabID string) (fileName string, mdBytes []byte, err error) {
	state, err := h.ReadState()
	if err != nil {
		return "", nil, err
	}
	if len(state.Tabs) == 0 {
		return "", nil, errors.New("document has no tabs")
	}

	tabID = strings.TrimSpace(tabID)
	if tabID != "" {
		idx := slices.IndexFunc(state.Tabs, func(t TabState) bool { return t.ID == tabID })
		if idx < 0 {
			return "", nil, fmt.Errorf("tab %q not found", tabID)
		}
		tab := state.Tabs[idx]
		name := sanitizeExportBaseName(state.Title)
		if len(state.Tabs) > 1 && strings.TrimSpace(tab.Title) != "" {
			name += "-" + sanitizeExportBaseName(tab.Title)
		}
		out := tab.Markdown
		if !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		return name + ".md", []byte(out), nil
	}

	name := sanitizeExportBaseName(state.Title) + ".md"
	if len(state.Tabs) == 1 {
		out := state.Tabs[0].Markdown
		if !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		return name, []byte(out), nil
	}

	var buf strings.Builder
	for i, tab := range state.Tabs {
		if i > 0 {
			buf.WriteString("\n\n---\n\n")
		}
		trimmed := strings.TrimSpace(tab.Markdown)
		if !markdownStartsWithHeading(trimmed, tab.Title) {
			buf.WriteString("# ")
			buf.WriteString(tab.Title)
			buf.WriteString("\n\n")
		}
		buf.WriteString(trimmed)
	}
	buf.WriteByte('\n')
	return name, []byte(buf.String()), nil
}

// ExportHTML renders a standalone offline-printable HTML document for a single tab or all tabs.
func (h *Host) ExportHTML(tabID string) (fileName string, htmlBytes []byte, err error) {
	mdName, mdRaw, err := h.ExportMarkdown(tabID)
	if err != nil {
		return "", nil, err
	}
	state, err := h.ReadState()
	if err != nil {
		return "", nil, err
	}
	baseName := strings.TrimSuffix(mdName, filepath.Ext(mdName)) + ".html"
	bodyHTML := renderSimpleMarkdownHTML(string(mdRaw))
	doc := `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` +
		html.EscapeString(state.Title) +
		`</title><style>` +
		`body{max-width:820px;margin:40px auto;padding:0 24px;font:15px/1.75 "PingFang SC","Microsoft YaHei",-apple-system,system-ui,sans-serif;color:#1A1C21;background:#FFFFFF}` +
		`h1,h2,h3,h4{line-height:1.35;margin:1.4em 0 0.6em}h1{font-size:28px;border-bottom:1px solid #E2E4EA;padding-bottom:10px}h2{font-size:22px}h3{font-size:18px}` +
		`pre{background:#F3F4F9;padding:14px 16px;border-radius:8px;overflow-x:auto;font:13px/1.55 Menlo,Consolas,monospace}` +
		`code{background:#EDEFF5;padding:2px 5px;border-radius:4px;font:0.9em Menlo,Consolas,monospace}pre code{background:none;padding:0}` +
		`blockquote{margin:1em 0;padding:8px 16px;border-left:4px solid #335CBD;background:#F8F9FC;color:#44474F}` +
		`table{width:100%;border-collapse:collapse;margin:1em 0}th,td{border:1px solid #D0D5DD;padding:8px 12px;text-align:left}th{background:#F3F4F9}` +
		`hr{border:0;border-top:1px solid #E2E4EA;margin:24px 0}` +
		`</style></head><body>` + bodyHTML + `</body></html>`
	return baseName, []byte(doc), nil
}

// ServeAPI handles `_api/doc/*` HTTP requests for Studio Docs.
func (h *Host) ServeAPI(route string, w http.ResponseWriter, r *http.Request, viewerID, viewerName string, canEdit bool) (handled bool, summary string, err error) {
	_ = viewerID
	cleanRoute := strings.TrimPrefix(strings.TrimSpace(route), "/")
	if !strings.HasPrefix(cleanRoute, "_api/doc/") {
		return false, "", nil
	}
	actor := strings.TrimSpace(viewerName)
	if actor == "" {
		actor = "Owner"
	}

	switch cleanRoute {
	case "_api/doc/state":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeDocError(w, http.StatusMethodNotAllowed, "invalid", "GET only.")
			return true, "", nil
		}
		state, serr := h.ReadState()
		if serr != nil {
			writeDocError(w, http.StatusInternalServerError, "unavailable", serr.Error())
			return true, "", nil
		}
		writeDocJSON(w, http.StatusOK, state)
		return true, "", nil

	case "_api/doc/export":
		if r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodHead {
			writeDocError(w, http.StatusMethodNotAllowed, "invalid", "GET or POST only.")
			return true, "", nil
		}
		q := r.URL.Query()
		format := strings.ToLower(strings.TrimSpace(q.Get("format")))
		tabID := strings.TrimSpace(q.Get("tab"))
		if tabID == "" {
			tabID = strings.TrimSpace(q.Get("tabId"))
		}
		if r.Method == http.MethodPost && (format == "" && tabID == "") && r.Body != nil {
			var body struct {
				Format string `json:"format"`
				Tab    string `json:"tab"`
				TabID  string `json:"tabId"`
			}
			if decodeJSONBody(r, 64<<10, &body) == nil {
				if format == "" {
					format = strings.ToLower(strings.TrimSpace(body.Format))
				}
				if tabID == "" {
					tabID = firstNonEmpty(body.Tab, body.TabID)
				}
			}
		}
		if format == "" {
			format = "docx"
		}

		var (
			fileName    string
			payload     []byte
			contentType string
			expErr      error
			expSummary  string
		)
		switch format {
		case "docx":
			fileName, payload, expErr = h.ExportDOCX(tabID)
			contentType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
			expSummary = "导出了 Word 文档 " + fileName
		case "md", "markdown":
			fileName, payload, expErr = h.ExportMarkdown(tabID)
			contentType = "text/markdown; charset=utf-8"
			expSummary = "导出了 Markdown 文档 " + fileName
		case "html":
			fileName, payload, expErr = h.ExportHTML(tabID)
			contentType = "text/html; charset=utf-8"
			expSummary = "导出了 HTML 文档 " + fileName
		default:
			writeDocError(w, http.StatusBadRequest, "invalid", fmt.Sprintf("Unsupported export format %q.", format))
			return true, "", nil
		}
		if expErr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", expErr.Error())
			return true, "", nil
		}
		setAttachmentHeaders(w, contentType, fileName, len(payload))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
		return true, expSummary, nil

	case "_api/doc/write":
		if r.Method != http.MethodPost {
			writeDocError(w, http.StatusMethodNotAllowed, "invalid", "POST only.")
			return true, "", nil
		}
		if !canEdit {
			writeDocForbidden(w)
			return true, "", nil
		}
		var body struct {
			TabID        string  `json:"tabId"`
			TabIDSnake   string  `json:"tab_id"`
			TabTitle     string  `json:"tabTitle"`
			TabTitleSnk  string  `json:"tab_title"`
			Title        string  `json:"title"`
			Markdown     *string `json:"markdown"`
			Content      *string `json:"content"`
		}
		if derr := decodeJSONBody(r, maxJSONBytes, &body); derr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", derr.Error())
			return true, "", nil
		}
		tID := firstNonEmpty(body.TabID, body.TabIDSnake)
		tTitle := firstNonEmpty(body.TabTitle, body.TabTitleSnk, body.Title)
		var md string
		if body.Markdown != nil {
			md = *body.Markdown
		} else if body.Content != nil {
			md = *body.Content
		}
		state, werr := h.WriteTab(tID, tTitle, md, actor)
		if werr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", werr.Error())
			return true, "", nil
		}
		label := tTitle
		if label == "" {
			for _, t := range state.Tabs {
				if t.ID == tID {
					label = t.Title
					break
				}
			}
		}
		if label == "" {
			label = firstNonEmpty(tID, "正文")
		}
		writeDocJSON(w, http.StatusOK, map[string]any{"ok": true, "state": state})
		return true, fmt.Sprintf("更新了文档页签「%s」", label), nil

	case "_api/doc/title":
		if r.Method != http.MethodPost {
			writeDocError(w, http.StatusMethodNotAllowed, "invalid", "POST only.")
			return true, "", nil
		}
		if !canEdit {
			writeDocForbidden(w)
			return true, "", nil
		}
		var body struct {
			Title string `json:"title"`
		}
		if derr := decodeJSONBody(r, 64<<10, &body); derr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", derr.Error())
			return true, "", nil
		}
		state, terr := h.SetTitle(body.Title)
		if terr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", terr.Error())
			return true, "", nil
		}
		writeDocJSON(w, http.StatusOK, map[string]any{"ok": true, "state": state})
		return true, fmt.Sprintf("更新了文档标题「%s」", state.Title), nil

	case "_api/doc/tab/delete":
		if r.Method != http.MethodPost {
			writeDocError(w, http.StatusMethodNotAllowed, "invalid", "POST only.")
			return true, "", nil
		}
		if !canEdit {
			writeDocForbidden(w)
			return true, "", nil
		}
		var body struct {
			TabID      string `json:"tabId"`
			TabIDSnake string `json:"tab_id"`
			ID         string `json:"id"`
		}
		if derr := decodeJSONBody(r, 64<<10, &body); derr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", derr.Error())
			return true, "", nil
		}
		tID := firstNonEmpty(body.TabID, body.TabIDSnake, body.ID)
		state, delErr := h.DeleteTab(tID)
		if delErr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", delErr.Error())
			return true, "", nil
		}
		writeDocJSON(w, http.StatusOK, map[string]any{"ok": true, "state": state})
		return true, fmt.Sprintf("删除了文档页签 %s", tID), nil

	case "_api/doc/suggest":
		if r.Method != http.MethodPost {
			writeDocError(w, http.StatusMethodNotAllowed, "invalid", "POST only.")
			return true, "", nil
		}
		if !canEdit {
			writeDocForbidden(w)
			return true, "", nil
		}
		var body struct {
			TabID            string `json:"tabId"`
			TabIDSnake       string `json:"tab_id"`
			AnchorQuote      string `json:"anchorQuote"`
			AnchorQuoteSnake string `json:"anchor_quote"`
			Original         string `json:"original"`
			Replacement      string `json:"replacement"`
			Rationale        string `json:"rationale"`
			Author           string `json:"author"`
		}
		if derr := decodeJSONBody(r, maxJSONBytes, &body); derr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", derr.Error())
			return true, "", nil
		}
		sug, serr := h.ProposeSuggestion(SuggestionInput{
			TabID:       firstNonEmpty(body.TabID, body.TabIDSnake),
			AnchorQuote: firstNonEmpty(body.AnchorQuote, body.AnchorQuoteSnake),
			Original:    body.Original,
			Replacement: body.Replacement,
			Rationale:   body.Rationale,
			Author:      firstNonEmpty(body.Author, actor),
		})
		if serr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", serr.Error())
			return true, "", nil
		}
		state, _ := h.ReadState()
		writeDocJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"suggestion": sug,
			"state":      state,
		})
		return true, "提交了修订建议", nil

	case "_api/doc/decide":
		if r.Method != http.MethodPost {
			writeDocError(w, http.StatusMethodNotAllowed, "invalid", "POST only.")
			return true, "", nil
		}
		if !canEdit {
			writeDocForbidden(w)
			return true, "", nil
		}
		var body struct {
			ID           string `json:"id"`
			SuggestionID string `json:"suggestionId"`
			Accept       *bool  `json:"accept"`
			Decision     string `json:"decision"`
		}
		if derr := decodeJSONBody(r, 64<<10, &body); derr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", derr.Error())
			return true, "", nil
		}
		id := firstNonEmpty(body.ID, body.SuggestionID)
		accept := false
		if body.Accept != nil {
			accept = *body.Accept
		} else if strings.EqualFold(strings.TrimSpace(body.Decision), "accept") || strings.EqualFold(strings.TrimSpace(body.Decision), "accepted") {
			accept = true
		}
		state, decErr := h.DecideSuggestion(id, accept, actor)
		if decErr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", decErr.Error())
			return true, "", nil
		}
		verb := "拒绝了修订建议"
		if accept {
			verb = "接受了修订建议"
		}
		writeDocJSON(w, http.StatusOK, map[string]any{"ok": true, "state": state})
		return true, verb, nil

	case "_api/doc/import":
		if r.Method != http.MethodPost {
			writeDocError(w, http.StatusMethodNotAllowed, "invalid", "POST only.")
			return true, "", nil
		}
		if !canEdit {
			writeDocForbidden(w)
			return true, "", nil
		}
		name, raw, rerr := readImportPayload(r)
		if rerr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", rerr.Error())
			return true, "", nil
		}
		isDOCX := strings.HasSuffix(strings.ToLower(name), ".docx") ||
			(len(raw) >= 4 && raw[0] == 'P' && raw[1] == 'K' && raw[2] == 0x03 && raw[3] == 0x04)

		var (
			newTabID string
			state    DocState
			impErr   error
		)
		if isDOCX {
			newTabID, state, impErr = h.ImportDOCX(name, raw)
		} else {
			baseTitle := strings.TrimSpace(strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)))
			if baseTitle == "" || baseTitle == "." {
				baseTitle = "导入文档"
			}
			curState, serr := h.ReadState()
			if serr != nil {
				writeDocError(w, http.StatusInternalServerError, "unavailable", serr.Error())
				return true, "", nil
			}
			existingEntries := make([]TabEntry, 0, len(curState.Tabs))
			for _, t := range curState.Tabs {
				existingEntries = append(existingEntries, TabEntry{ID: t.ID, Title: t.Title, File: t.File})
			}
			newTabID = uniqueTabSlug(existingEntries, baseTitle)
			state, impErr = h.WriteTab(newTabID, baseTitle, string(raw), actor)
		}
		if impErr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", impErr.Error())
			return true, "", nil
		}
		writeDocJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"tabId": newTabID,
			"state": state,
		})
		return true, fmt.Sprintf("导入了文档「%s」", firstNonEmpty(name, newTabID)), nil

	case "_api/doc/lock":
		if r.Method != http.MethodPost {
			writeDocError(w, http.StatusMethodNotAllowed, "invalid", "POST only.")
			return true, "", nil
		}
		if !canEdit {
			writeDocForbidden(w)
			return true, "", nil
		}
		var body struct {
			TabID      string `json:"tabId"`
			BlockIndex int    `json:"blockIndex"`
			BlockKey   string `json:"blockKey"`
			Locked     *bool  `json:"locked"`
		}
		if derr := decodeJSONBody(r, 64<<10, &body); derr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", derr.Error())
			return true, "", nil
		}
		state, nowLocked, lerr := h.SetBlockLock(body.TabID, body.BlockIndex, body.BlockKey, body.Locked)
		if lerr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", lerr.Error())
			return true, "", nil
		}
		writeDocJSON(w, http.StatusOK, map[string]any{"ok": true, "locked": nowLocked, "state": state})
		if nowLocked {
			return true, "开启了段落定稿锁", nil
		}
		return true, "解除了段落定稿锁", nil

	case "_api/doc/rewrite-safe":
		if r.Method != http.MethodPost {
			writeDocError(w, http.StatusMethodNotAllowed, "invalid", "POST only.")
			return true, "", nil
		}
		if !canEdit {
			writeDocForbidden(w)
			return true, "", nil
		}
		var body struct {
			TabID     string `json:"tabId"`
			Rewritten string `json:"rewritten"`
		}
		if derr := decodeJSONBody(r, maxJSONBytes, &body); derr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", derr.Error())
			return true, "", nil
		}
		state, skipped, titles, rerr := h.ApplySafeRewrite(body.TabID, body.Rewritten, actor)
		if rerr != nil {
			writeDocError(w, http.StatusBadRequest, "invalid", rerr.Error())
			return true, "", nil
		}
		writeDocJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"skippedCount":  skipped,
			"skippedTitles": titles,
			"notice":        FormatSkippedLocksNotice(skipped, titles),
			"state":         state,
		})
		return true, "执行了保留定稿锁的安全改写", nil

	default:
		writeDocError(w, http.StatusNotFound, "not_found", fmt.Sprintf("Unknown doc route %q.", cleanRoute))
		return true, "", nil
	}
}

// ---------- Markdown Outline & Word/Character Statistics ----------

var (
	atxHeadingRe = regexp.MustCompile(`^(#{1,4})\s+(.+?)\s*#*\s*$`)
	mdLinkTextRe = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
)

// ExtractOutline extracts H1-H4 headings outside fenced code blocks.
func ExtractOutline(tabID, tabTitle, markdown string) []OutlineItem {
	lines := strings.Split(normalizeNewlines(markdown), "\n")
	items := []OutlineItem{}
	inFence := false
	var fenceMarker string

	for i, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			marker := trimmed[:3]
			if !inFence {
				inFence = true
				fenceMarker = marker
			} else if marker == fenceMarker {
				inFence = false
				fenceMarker = ""
			}
			continue
		}
		if inFence {
			continue
		}
		m := atxHeadingRe.FindStringSubmatch(strings.TrimLeft(rawLine, " \t"))
		if m == nil {
			continue
		}
		level := len(m[1])
		text := cleanHeadingText(m[2])
		if text == "" {
			continue
		}
		items = append(items, OutlineItem{
			ID:       fmt.Sprintf("h-%s-%d", tabID, i+1),
			TabID:    tabID,
			TabTitle: tabTitle,
			Level:    level,
			Text:     text,
			Line:     i + 1,
		})
	}
	return items
}

func cleanHeadingText(s string) string {
	s = mdLinkTextRe.ReplaceAllString(s, "$1")
	replacer := strings.NewReplacer("**", "", "__", "", "`", "", "~~", "")
	s = replacer.Replace(s)
	s = strings.Trim(s, "*_ \t")
	return strings.TrimSpace(s)
}

// ComputeStats calculates Chinese/English mixed word count, non-whitespace character count,
// line count, and paragraph count.
func ComputeStats(markdown string) DocStats {
	norm := normalizeNewlines(markdown)
	if strings.TrimSpace(norm) == "" {
		return DocStats{Lines: countLines(norm)}
	}

	var chars, words, paragraphs int
	inLatinWord := false
	for _, r := range norm {
		if unicode.IsSpace(r) {
			inLatinWord = false
			continue
		}
		chars++
		if isCJKRune(r) {
			inLatinWord = false
			words++
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if !inLatinWord {
				words++
				inLatinWord = true
			}
		} else if r != '\'' && r != '-' && r != '_' {
			inLatinWord = false
		}
	}

	inPara := false
	for _, line := range strings.Split(norm, "\n") {
		if strings.TrimSpace(line) == "" {
			inPara = false
			continue
		}
		if !inPara {
			paragraphs++
			inPara = true
		}
	}

	return DocStats{
		Chars:      chars,
		Words:      words,
		Lines:      countLines(norm),
		Paragraphs: paragraphs,
	}
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	trimmed := strings.TrimSuffix(s, "\n")
	if trimmed == "" {
		return 0
	}
	return strings.Count(trimmed, "\n") + 1
}

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r)
}

// ---------- Path Jailing, Slugs & HTTP Helpers ----------

var validTabIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func hasPathTraversalToken(s string) bool {
	return strings.Contains(s, "..") || strings.ContainsAny(s, `/\`) || strings.ContainsRune(s, 0)
}

func sanitizeStrictTabID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" || hasPathTraversalToken(id) || !validTabIDRe.MatchString(id) {
		return "", fmt.Errorf("invalid tab id %q", raw)
	}
	return id, nil
}

func sanitizeOrSlugTabID(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || hasPathTraversalToken(raw) {
		return "", fmt.Errorf("invalid tab id %q", raw)
	}
	slug := slugifyASCII(raw)
	if slug == "" {
		sum := sha256.Sum256([]byte(raw))
		slug = "tab-" + hex.EncodeToString(sum[:4])
	}
	if len(slug) > 64 {
		slug = strings.TrimRight(slug[:64], "-_")
	}
	if !validTabIDRe.MatchString(slug) {
		return "", fmt.Errorf("invalid tab id %q", raw)
	}
	return slug, nil
}

func slugifyASCII(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		case r == '_' || r == '-' || r == ' ' || r == '.':
			if b.Len() > 0 && !lastDash {
				if r == '_' {
					b.WriteByte('_')
				} else {
					b.WriteByte('-')
				}
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-_")
}

func uniqueTabSlug(existing []TabEntry, title string) string {
	base := slugifyASCII(title)
	if base == "" {
		base = "page-" + randomHex(3)
	}
	if len(base) > 48 {
		base = strings.Trim(base[:48], "-_")
	}
	if !validTabIDRe.MatchString(base) {
		base = "page-" + randomHex(3)
	}
	used := map[string]bool{}
	for _, t := range existing {
		used[t.ID] = true
	}
	if !used[base] {
		return base
	}
	for n := 2; n < 1000; n++ {
		cand := fmt.Sprintf("%s-%d", base, n)
		if !used[cand] {
			return cand
		}
	}
	return "page-" + randomHex(4)
}

func resolveTabFileJailed(absRoot, cleanID, declaredFile string) (absPath string, relProjectPath string, err error) {
	if _, err := sanitizeStrictTabID(cleanID); err != nil {
		return "", "", err
	}
	rel := strings.TrimSpace(filepath.ToSlash(declaredFile))
	if rel == "" {
		rel = "pages/" + cleanID + ".md"
	}
	rel = strings.TrimPrefix(rel, "/")
	rel = strings.TrimPrefix(rel, "project/")
	cleaned := path.Clean(rel)
	if !strings.HasPrefix(cleaned, "pages/") || !strings.HasSuffix(strings.ToLower(cleaned), ".md") || strings.Contains(cleaned, "..") {
		return "", "", fmt.Errorf("invalid page path %q", declaredFile)
	}
	baseName := strings.TrimSuffix(path.Base(cleaned), path.Ext(cleaned))
	if path.Dir(cleaned) != "pages" || baseName == "" {
		return "", "", fmt.Errorf("page must live directly under project/pages/: %q", declaredFile)
	}
	pagesDir := filepath.Join(absRoot, "project", "pages")
	target := filepath.Join(pagesDir, path.Base(cleaned))
	relCheck, rerr := filepath.Rel(pagesDir, target)
	if rerr != nil || strings.HasPrefix(relCheck, "..") || strings.ContainsRune(relCheck, filepath.Separator) {
		return "", "", fmt.Errorf("page path escapes jail: %q", declaredFile)
	}
	return target, "project/" + cleaned, nil
}

func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func markdownStartsWithHeading(trimmedMD, title string) bool {
	if trimmedMD == "" {
		return false
	}
	firstLine, _, _ := strings.Cut(trimmedMD, "\n")
	m := atxHeadingRe.FindStringSubmatch(strings.TrimSpace(firstLine))
	if m == nil {
		return false
	}
	return strings.EqualFold(cleanHeadingText(m[2]), strings.TrimSpace(title))
}

func sanitizeExportBaseName(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '-'
		}
		return r
	}, s)
	s = strings.Trim(s, " .-_")
	if s == "" {
		return "协作云文档"
	}
	return s
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeJSONAtomic(dst string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(dst, raw, 0o644)
}

func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".docscore-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, dst)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func decodeJSONBody(r *http.Request, limit int64, dst any) error {
	if r.Body == nil {
		return json.Unmarshal([]byte("{}"), dst)
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return errors.New("failed to read request body")
	}
	if int64(len(raw)) > limit {
		return errors.New("request body too large")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func readImportPayload(r *http.Request) (fileName string, raw []byte, err error) {
	fileName = strings.TrimSpace(r.URL.Query().Get("name"))
	ct := r.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(ct)
	if strings.EqualFold(mediaType, "multipart/form-data") {
		if perr := r.ParseMultipartForm(maxImportBytes); perr != nil {
			return "", nil, fmt.Errorf("invalid multipart upload: %w", perr)
		}
		f, hdr, ferr := r.FormFile("file")
		if ferr != nil {
			return "", nil, fmt.Errorf("missing upload file field: %w", ferr)
		}
		defer f.Close()
		if fileName == "" && hdr != nil {
			fileName = hdr.Filename
		}
		data, rerr := io.ReadAll(io.LimitReader(f, maxImportBytes+1))
		if rerr != nil {
			return "", nil, rerr
		}
		if len(data) > maxImportBytes {
			return "", nil, errors.New("imported file exceeds 32 MB limit")
		}
		if len(data) == 0 {
			return "", nil, errors.New("imported file is empty")
		}
		return fileName, data, nil
	}

	if r.Body == nil {
		return "", nil, errors.New("empty import body")
	}
	defer r.Body.Close()
	data, rerr := io.ReadAll(io.LimitReader(r.Body, maxImportBytes+1))
	if rerr != nil {
		return "", nil, rerr
	}
	if len(data) > maxImportBytes {
		return "", nil, errors.New("imported file exceeds 32 MB limit")
	}
	if len(data) == 0 {
		return "", nil, errors.New("imported file is empty")
	}
	return fileName, data, nil
}

func writeDocJSON(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeDocError(w http.ResponseWriter, status int, code, msg string) {
	writeDocJSON(w, status, map[string]any{
		"code":    code,
		"message": msg,
	})
}

func writeDocForbidden(w http.ResponseWriter) {
	writeDocError(w, http.StatusForbidden, "not_writer", "当前角色为只读权限，无法修改文档内容。")
}

func setAttachmentHeaders(w http.ResponseWriter, contentType, fileName string, size int) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", fmt.Sprintf("%d", size))

	asciiFallback := slugifyASCII(strings.TrimSuffix(fileName, filepath.Ext(fileName)))
	if asciiFallback == "" {
		asciiFallback = "document"
	}
	asciiFallback += filepath.Ext(fileName)
	escapedUTF8 := url.PathEscape(fileName)
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, asciiFallback, escapedUTF8))
}
