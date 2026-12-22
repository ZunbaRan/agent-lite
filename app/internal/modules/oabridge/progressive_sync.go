package oabridge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// StudioWatermark records the last seen state of an Artifacts Studio folder for one reader session.
type StudioWatermark struct {
	ReaderID        string            `json:"reader_id"`
	FileHashes      map[string]string `json:"file_hashes"`
	CommentMsgCount int               `json:"comment_msg_count"`
	LastCommentTS   string            `json:"last_comment_ts,omitempty"`
	UpdatedAtMs     int64             `json:"updated_at_ms"`
}

// StudioCheckResult is the ultra-compact Layer 1 change beacon for any of the 7 Studio Artifact types.
type StudioCheckResult struct {
	ArtifactID       string   `json:"artifact_id"`
	Token            string   `json:"token"`
	Type             string   `json:"type"`
	Title            string   `json:"title"`
	Root             string   `json:"root"`
	ReaderID         string   `json:"reader_id,omitempty"`
	Status           string   `json:"status"` // "CLEAN" | "DIRTY"
	FilesChanged     int      `json:"files_changed"`
	ChangedFiles     []string `json:"changed_files,omitempty"`
	CommentsChanged  int      `json:"comments_changed"`
	OpenThreadsTotal int      `json:"open_threads_total"`
	SummaryLine      string   `json:"summary_line"`
}

// StudioFileChange describes a modified or added text file inside an Artifact Studio directory.
type StudioFileChange struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"` // "added" | "modified" | "deleted"
	Size    int64  `json:"size,omitempty"`
	Excerpt string `json:"excerpt,omitempty"`
}

// StudioDeltaResult is the Layer 2 selective delta slice for a Studio Artifact.
type StudioDeltaResult struct {
	ArtifactID      string             `json:"artifact_id"`
	Type            string             `json:"type"`
	Title           string             `json:"title"`
	Root            string             `json:"root"`
	ReaderID        string             `json:"reader_id,omitempty"`
	Scope           string             `json:"scope"`
	Status          string             `json:"status"` // "CLEAN" | "DIRTY"
	MarkedRead      bool               `json:"marked_read"`
	ChangedFiles    []StudioFileChange `json:"changed_files,omitempty"`
	ChangedComments []CommentThread    `json:"changed_comments,omitempty"`
}

// StudioInspectResult is the Layer 3 targeted search result inside a Studio Artifact.
type StudioInspectResult struct {
	ArtifactID string             `json:"artifact_id"`
	Type       string             `json:"type"`
	Title      string             `json:"title"`
	Root       string             `json:"root"`
	Query      string             `json:"query,omitempty"`
	Files      []StudioFileChange `json:"files,omitempty"`
	Comments   []CommentThread    `json:"comments,omitempty"`
}

// SetWatermarksPath configures persistent disk storage for Studio per-reader watermarks.
func (s *Server) SetWatermarksPath(p string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watermarksPath = p
	if raw, err := os.ReadFile(p); err == nil {
		var saved map[string]map[string]StudioWatermark
		if json.Unmarshal(raw, &saved) == nil && saved != nil {
			s.watermarks = saved
		}
	}
}

func (s *Server) saveWatermarksLocked() {
	if s.watermarksPath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.watermarksPath), 0o755)
	if b, err := json.MarshalIndent(s.watermarks, "", "  "); err == nil {
		tmp := s.watermarksPath + ".tmp"
		if os.WriteFile(tmp, b, 0o644) == nil {
			_ = os.Rename(tmp, s.watermarksPath)
		}
	}
}

func scanArtifactFiles(root string) map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") || name == "node_modules" || name == "_comments" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || name == "comments.json" {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(raw)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:8])
		return nil
	})
	return out
}

func summarizeCommentsState(threads []CommentThread) (totalMsgs int, openThreads int, latestTS string) {
	for _, th := range threads {
		if th.Status != "resolved" {
			openThreads++
		}
		totalMsgs += len(th.Messages)
		for _, m := range th.Messages {
			ts := m.EditedAt
			if ts == "" {
				ts = m.At
			}
			if ts > latestTS {
				latestTS = ts
			}
		}
	}
	return
}

func isTextLikeFile(rel string) bool {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".json", ".jsonl", ".html", ".css", ".js", ".ts", ".md", ".txt", ".svg", ".xml", ".csv", ".yaml", ".yml":
		return true
	default:
		return false
	}
}

func readFileExcerpt(fullPath string, maxChars int) (int64, string) {
	info, err := os.Stat(fullPath)
	if err != nil {
		return 0, ""
	}
	if !isTextLikeFile(fullPath) {
		return info.Size(), ""
	}
	raw, err := os.ReadFile(fullPath)
	if err != nil {
		return info.Size(), ""
	}
	r := []rune(strings.TrimSpace(string(raw)))
	if len(r) > maxChars {
		return info.Size(), string(r[:maxChars]) + "…"
	}
	return info.Size(), string(r)
}

func (s *Server) getStudioWatermark(artID, readerID string) (StudioWatermark, bool) {
	readerID = strings.TrimSpace(readerID)
	if readerID == "" {
		return StudioWatermark{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m, ok := s.watermarks[artID]; ok {
		if wm, ok2 := m[readerID]; ok2 {
			return wm, true
		}
	}
	return StudioWatermark{}, false
}

func (s *Server) setStudioWatermark(artID, readerID string, hashes map[string]string, msgCount int, lastTS string) {
	readerID = strings.TrimSpace(readerID)
	if readerID == "" {
		return
	}
	s.mu.Lock()
	if s.watermarks[artID] == nil {
		s.watermarks[artID] = map[string]StudioWatermark{}
	}
	s.watermarks[artID][readerID] = StudioWatermark{
		ReaderID:        readerID,
		FileHashes:      hashes,
		CommentMsgCount: msgCount,
		LastCommentTS:   lastTS,
		UpdatedAtMs:     time.Now().UnixMilli(),
	}
	s.saveWatermarksLocked()
	s.mu.Unlock()
}

func diffArtifactFiles(oldHashes, newHashes map[string]string) []string {
	var changed []string
	for k, h := range newHashes {
		if oldHashes[k] != h {
			changed = append(changed, k)
		}
	}
	for k := range oldHashes {
		if _, ok := newHashes[k]; !ok {
			changed = append(changed, k)
		}
	}
	sort.Strings(changed)
	return changed
}

func filterThreadsAfterTS(threads []CommentThread, lastTS string) []CommentThread {
	if lastTS == "" {
		return threads
	}
	var out []CommentThread
	for _, th := range threads {
		hit := false
		for _, m := range th.Messages {
			ts := m.EditedAt
			if ts == "" {
				ts = m.At
			}
			if ts > lastTS {
				hit = true
				break
			}
		}
		if hit {
			out = append(out, th)
		}
	}
	return out
}

// CheckStudioChanges returns the Layer 1 ultra-lightweight change beacon for a Studio Artifact.
func (s *Server) CheckStudioChanges(art *OpenArtifact, readerID string) StudioCheckResult {
	curHashes := scanArtifactFiles(art.Root)
	threads := art.Comments.List(true)
	totalMsgs, openThreads, latestTS := summarizeCommentsState(threads)
	title := ReadIndexTitle(art.Root, art.Type)

	wm, hasWM := s.getStudioWatermark(art.ID, readerID)
	var changedFiles []string
	commentsDelta := 0
	if !hasWM {
		// First time checking: only flag open comments if any, baseline files count as clean once marked
		if totalMsgs > 0 {
			commentsDelta = len(threads)
		}
	} else {
		changedFiles = diffArtifactFiles(wm.FileHashes, curHashes)
		if totalMsgs != wm.CommentMsgCount || latestTS > wm.LastCommentTS {
			commentsDelta = len(filterThreadsAfterTS(threads, wm.LastCommentTS))
			if commentsDelta == 0 && totalMsgs != wm.CommentMsgCount {
				commentsDelta = 1
			}
		}
	}

	res := StudioCheckResult{
		ArtifactID:       art.ID,
		Token:            art.Token,
		Type:             art.Type,
		Title:            title,
		Root:             art.Root,
		ReaderID:         readerID,
		Status:           "CLEAN",
		FilesChanged:     len(changedFiles),
		ChangedFiles:     changedFiles,
		CommentsChanged:  commentsDelta,
		OpenThreadsTotal: openThreads,
	}

	if len(changedFiles) > 0 || commentsDelta > 0 {
		res.Status = "DIRTY"
		var parts []string
		if commentsDelta > 0 {
			parts = append(parts, fmt.Sprintf("comments=%d", commentsDelta))
		}
		if len(changedFiles) > 0 {
			parts = append(parts, fmt.Sprintf("files=%d %v", len(changedFiles), changedFiles))
		}
		res.SummaryLine = fmt.Sprintf("DIRTY studio=%s (%s) (%s)", title, art.Type, strings.Join(parts, ", "))
	} else {
		res.SummaryLine = fmt.Sprintf("CLEAN studio=%s (%s) (0 changes)", title, art.Type)
	}
	return res
}

// BuildStudioDelta returns the Layer 2 selective delta slice (comments | body/files | all) for a Studio Artifact.
func (s *Server) BuildStudioDelta(art *OpenArtifact, readerID, scope string, markRead bool) StudioDeltaResult {
	curHashes := scanArtifactFiles(art.Root)
	threads := art.Comments.List(true)
	totalMsgs, _, latestTS := summarizeCommentsState(threads)
	title := ReadIndexTitle(art.Root, art.Type)
	wm, hasWM := s.getStudioWatermark(art.ID, readerID)

	scope = strings.ToLower(strings.TrimSpace(scope))
	if scope == "" {
		scope = "all"
	}
	wantComments := scope == "all" || strings.Contains(scope, "comment")
	wantFiles := scope == "all" || strings.Contains(scope, "body") || strings.Contains(scope, "file")

	res := StudioDeltaResult{
		ArtifactID: art.ID,
		Type:       art.Type,
		Title:      title,
		Root:       art.Root,
		ReaderID:   readerID,
		Scope:      scope,
		Status:     "CLEAN",
	}

	if wantComments {
		if hasWM {
			res.ChangedComments = filterThreadsAfterTS(threads, wm.LastCommentTS)
		} else {
			res.ChangedComments = threads
		}
	}
	if wantFiles {
		var changed []string
		if hasWM {
			changed = diffArtifactFiles(wm.FileHashes, curHashes)
		} else {
			for k := range curHashes {
				changed = append(changed, k)
			}
			sort.Strings(changed)
		}
		for _, rel := range changed {
			full := filepath.Join(art.Root, filepath.FromSlash(rel))
			if _, exists := curHashes[rel]; !exists {
				res.ChangedFiles = append(res.ChangedFiles, StudioFileChange{Path: rel, Kind: "deleted"})
				continue
			}
			kind := "modified"
			if !hasWM || wm.FileHashes[rel] == "" {
				kind = "added"
			}
			sz, ex := readFileExcerpt(full, 1200)
			res.ChangedFiles = append(res.ChangedFiles, StudioFileChange{Path: rel, Kind: kind, Size: sz, Excerpt: ex})
		}
	}
	if len(res.ChangedComments) > 0 || len(res.ChangedFiles) > 0 {
		res.Status = "DIRTY"
	}
	if markRead && strings.TrimSpace(readerID) != "" {
		s.setStudioWatermark(art.ID, readerID, curHashes, totalMsgs, latestTS)
		res.MarkedRead = true
	}
	return res
}

// InspectStudio performs Layer 3 targeted search across Studio files & comment threads.
func (s *Server) InspectStudio(art *OpenArtifact, query string, includeComments bool) StudioInspectResult {
	query = strings.TrimSpace(query)
	qLower := strings.ToLower(query)
	res := StudioInspectResult{
		ArtifactID: art.ID,
		Type:       art.Type,
		Title:      ReadIndexTitle(art.Root, art.Type),
		Root:       art.Root,
		Query:      query,
	}
	if includeComments || query != "" {
		for _, th := range art.Comments.List(true) {
			if qLower == "" {
				res.Comments = append(res.Comments, th)
				continue
			}
			hit := strings.Contains(strings.ToLower(th.Label+" "+th.Anchor), qLower)
			if !hit {
				for _, m := range th.Messages {
					if strings.Contains(strings.ToLower(m.Text+" "+m.Author.Name), qLower) {
						hit = true
						break
					}
				}
			}
			if hit {
				res.Comments = append(res.Comments, th)
			}
		}
	}
	files := scanArtifactFiles(art.Root)
	var keys []string
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		full := filepath.Join(art.Root, filepath.FromSlash(rel))
		sz, ex := readFileExcerpt(full, 2400)
		if qLower == "" || strings.Contains(strings.ToLower(rel), qLower) || strings.Contains(strings.ToLower(ex), qLower) {
			res.Files = append(res.Files, StudioFileChange{Path: rel, Kind: "file", Size: sz, Excerpt: ex})
		}
	}
	return res
}
