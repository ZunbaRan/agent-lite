package apps

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"agentlite/internal/card"
	"agentlite/internal/store"
)

// CardArtifact is a persisted standalone Interactive UI card produced in the
// conversation flow via show_card (not belonging to any App).
type CardArtifact struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	Tone       string    `json:"tone,omitempty"`
	BlockTypes []string  `json:"block_types,omitempty"`
	SessionID  string    `json:"session_id,omitempty"`
	ProjectID  string    `json:"project_id,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	Card       card.Card `json:"card"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// FileArtifact represents one formal deliverable file stored in
// <workspace>/projects/<id>/deliverables/ or <workspace>/artifacts/files/.
// Background worker scratch files (<workspace>/sessions/*/bg_artifacts/result.md)
// are STRICTLY EXCLUDED from Artifacts (PRD ART-01).
type FileArtifact struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	Ext       string    `json:"ext,omitempty"`
	Size      int64     `json:"size"`
	ProjectID string    `json:"project_id,omitempty"`
	Source    string    `json:"source"` // "project_deliverable" | "standalone_file"
	ModTime   time.Time `json:"mod_time"`
}

type artifactsDisk struct {
	Cards       []CardArtifact    `json:"cards"`
	AppProjects map[string]string `json:"app_projects,omitempty"`
}

// Artifacts manages persisted standalone Interactive UI cards, app-to-project
// tags, and formal deliverable files (strictly excluding bg_artifacts/).
type Artifacts struct {
	d    *Data
	dir  *store.Dir
	mu   sync.RWMutex
	disk artifactsDisk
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

// loadJSONWithBackup loads a JSON file from dir into dst; if parsing fails on a
// non-empty file, it logs a warning and preserves the raw file as <name>.corrupt
// so subsequent saves never silently destroy corrupt user data.
func loadJSONWithBackup(dir *store.Dir, name string, dst any) error {
	if dir == nil {
		return nil
	}
	err := dir.Load(name, dst)
	if err == nil {
		return nil
	}
	srcPath := filepath.Join(dir.Path(), name)
	if b, rerr := os.ReadFile(srcPath); rerr == nil && len(b) > 0 {
		bakPath := srcPath + ".corrupt"
		if _, serr := os.Stat(bakPath); serr == nil {
			bakPath = fmt.Sprintf("%s.corrupt.%d", srcPath, time.Now().UnixNano())
		}
		if werr := os.WriteFile(bakPath, b, 0o600); werr != nil {
			log.Printf("apps: failed to back up corrupt %s: %v (load err: %v)", name, werr, err)
		} else {
			log.Printf("apps: corrupt JSON in %s (%v); backed up to %s", name, err, bakPath)
		}
	} else {
		log.Printf("apps: failed to load %s: %v", name, err)
	}
	return err
}

func openArtifacts(d *Data, dir *store.Dir) (*Artifacts, error) {
	a := &Artifacts{
		d:    d,
		dir:  dir,
		disk: artifactsDisk{AppProjects: map[string]string{}},
	}
	if dir != nil {
		if err := loadJSONWithBackup(dir, "artifacts.json", &a.disk); err == nil {
			if a.disk.AppProjects == nil {
				a.disk.AppProjects = map[string]string{}
			}
		} else {
			a.disk = artifactsDisk{AppProjects: map[string]string{}}
		}
	}
	return a, nil
}

func (a *Artifacts) saveLocked() error {
	if a.dir == nil {
		return nil
	}
	return a.dir.Save("artifacts.json", a.disk)
}

func cardFingerprint(c card.Card) string {
	b, _ := json.Marshal(struct {
		Title  string       `json:"title"`
		Blocks []card.Block `json:"blocks"`
	}{Title: c.Title, Blocks: c.Blocks})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func extractBlockTypes(c card.Card) []string {
	seen := map[string]bool{}
	var out []string
	for _, b := range c.Blocks {
		t := strings.TrimSpace(strings.ToLower(b.Type))
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// RecordCard persists a substantive standalone Interactive UI card into
// artifacts.json. Operational receipts (CanPin() == false) are skipped.
func (a *Artifacts) RecordCard(c card.Card, sessionID, projectID string) (CardArtifact, bool) {
	if !c.CanPin() {
		return CardArtifact{}, false
	}
	title := strings.TrimSpace(c.Title)
	if title == "" {
		return CardArtifact{}, false
	}
	fp := cardFingerprint(c)
	now := a.d.Now()

	a.mu.Lock()
	// Deduplicate identical card re-shown cleanly (update timestamp & project if newly provided).
	for i := range a.disk.Cards {
		if a.disk.Cards[i].Fingerprint == fp {
			a.disk.Cards[i].UpdatedAt = now
			if projectID != "" && a.disk.Cards[i].ProjectID == "" {
				a.disk.Cards[i].ProjectID = strings.TrimSpace(projectID)
			}
			cp := a.disk.Cards[i]
			_ = a.saveLocked()
			a.mu.Unlock()
			a.d.changed("artifacts")
			return cp, false
		}
	}
	art := CardArtifact{
		ID:          NewID("art"),
		Title:       title,
		Tone:        c.Tone,
		BlockTypes:  extractBlockTypes(c),
		SessionID:   strings.TrimSpace(sessionID),
		ProjectID:   strings.TrimSpace(projectID),
		Fingerprint: fp,
		Card:        c,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	a.disk.Cards = append([]CardArtifact{art}, a.disk.Cards...)
	if len(a.disk.Cards) > 120 {
		a.disk.Cards = a.disk.Cards[:120]
	}
	_ = a.saveLocked()
	a.mu.Unlock()
	a.d.changed("artifacts")
	return art, true
}

// ListCards returns saved standalone Interactive UI cards filtered by optional
// projectID and search query (newest first).
func (a *Artifacts) ListCards(projectID, query string) []CardArtifact {
	pid := strings.TrimSpace(projectID)
	q := strings.ToLower(strings.TrimSpace(query))

	a.mu.RLock()
	all := slices.Clone(a.disk.Cards)
	a.mu.RUnlock()

	var out []CardArtifact
	for _, c := range all {
		if pid != "" && c.ProjectID != pid {
			continue
		}
		if q != "" {
			hay := strings.ToLower(c.Title + " " + c.ProjectID + " " + strings.Join(c.BlockTypes, " "))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

// GetCard returns one saved standalone Interactive UI card by ID.
func (a *Artifacts) GetCard(id string) (CardArtifact, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, c := range a.disk.Cards {
		if c.ID == id {
			return c, true
		}
	}
	return CardArtifact{}, false
}

// AssignCardProject associates (or clears) a standalone card's ProjectID.
func (a *Artifacts) AssignCardProject(id, projectID string) (CardArtifact, error) {
	a.mu.Lock()
	var found *CardArtifact
	for i := range a.disk.Cards {
		if a.disk.Cards[i].ID == id {
			a.disk.Cards[i].ProjectID = strings.TrimSpace(projectID)
			a.disk.Cards[i].UpdatedAt = a.d.Now()
			cp := a.disk.Cards[i]
			found = &cp
			break
		}
	}
	if found == nil {
		a.mu.Unlock()
		return CardArtifact{}, fmt.Errorf("card artifact %q not found", id)
	}
	err := a.saveLocked()
	a.mu.Unlock()
	if err == nil {
		a.d.changed("artifacts")
	}
	return *found, err
}

// DeleteCard removes a saved standalone Interactive UI card from artifacts.json.
func (a *Artifacts) DeleteCard(id string) error {
	a.mu.Lock()
	idx := slices.IndexFunc(a.disk.Cards, func(c CardArtifact) bool { return c.ID == id })
	if idx < 0 {
		a.mu.Unlock()
		return fmt.Errorf("card artifact %q not found", id)
	}
	a.disk.Cards = slices.Delete(a.disk.Cards, idx, idx+1)
	err := a.saveLocked()
	a.mu.Unlock()
	if err == nil {
		a.d.changed("artifacts")
	}
	return err
}

// AssignAppProject records an optional Project association for a custom App/Board.
func (a *Artifacts) AssignAppProject(appID, projectID string) error {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return errors.New("app id is required")
	}
	a.mu.Lock()
	if a.disk.AppProjects == nil {
		a.disk.AppProjects = map[string]string{}
	}
	if strings.TrimSpace(projectID) == "" {
		delete(a.disk.AppProjects, appID)
	} else {
		a.disk.AppProjects[appID] = strings.TrimSpace(projectID)
	}
	err := a.saveLocked()
	a.mu.Unlock()
	if err == nil {
		a.d.changed("artifacts")
	}
	return err
}

// AppProject returns the ProjectID tagged onto appID (or "").
func (a *Artifacts) AppProject(appID string) string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.disk.AppProjects[strings.TrimSpace(appID)]
}

// SaveFile formally writes a deliverable file into:
//   - <workspace>/projects/<projectID>/deliverables/<filename> (when projectID != "")
//   - <workspace>/artifacts/files/<filename> (when projectID == "")
// Background worker scratch files in sessions/*/bg_artifacts/ are NEVER used here.
func (a *Artifacts) SaveFile(workspaceRoot, projectID, filename string, data []byte) (FileArtifact, error) {
	wsRoot := strings.TrimSpace(workspaceRoot)
	if wsRoot == "" {
		return FileArtifact{}, errors.New("workspace root is required")
	}
	absRoot, err := filepath.Abs(wsRoot)
	if err != nil {
		return FileArtifact{}, fmt.Errorf("resolve workspace root: %w", err)
	}
	rawName := strings.TrimSpace(filename)
	if rawName == "" || strings.ContainsAny(rawName, "/\\\x00") {
		return FileArtifact{}, errors.New("valid filename is required")
	}
	base := filepath.Base(rawName)
	if base == "" || base == "." || base == ".." || base == "/" || base == `\` {
		return FileArtifact{}, errors.New("valid filename is required")
	}
	pid := strings.TrimSpace(projectID)
	var baseBoundary, targetDir, src string
	if pid != "" {
		if pid == "." || pid == ".." || strings.Contains(pid, "..") || strings.ContainsAny(pid, "/\\\x00") {
			return FileArtifact{}, fmt.Errorf("invalid project id %q: path traversal not allowed", projectID)
		}
		baseBoundary = filepath.Join(absRoot, "projects")
		targetDir = filepath.Join(baseBoundary, pid, "deliverables")
		src = "project_deliverable"
	} else {
		baseBoundary = filepath.Join(absRoot, "artifacts", "files")
		targetDir = baseBoundary
		src = "standalone_file"
	}
	dst := filepath.Join(targetDir, base)
	absDst, err := filepath.Abs(dst)
	if err != nil {
		return FileArtifact{}, fmt.Errorf("resolve destination path: %w", err)
	}
	rel, err := filepath.Rel(baseBoundary, absDst)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return FileArtifact{}, fmt.Errorf("refusing to write file outside %s", baseBoundary)
	}
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		return FileArtifact{}, err
	}
	if err := store.WriteAtomic(absDst, data); err != nil {
		return FileArtifact{}, err
	}
	dst = absDst
	fi, _ := os.Stat(dst)
	var sz int64
	mod := a.d.Now()
	if fi != nil {
		sz = fi.Size()
		mod = fi.ModTime()
	}
	a.d.changed("artifacts")
	return FileArtifact{
		ID:        fileArtifactID(dst),
		Name:      base,
		Path:      dst,
		Ext:       strings.ToLower(filepath.Ext(base)),
		Size:      sz,
		ProjectID: pid,
		Source:    src,
		ModTime:   mod,
	}, nil
}

// ListFiles aggregates formal deliverables from:
//  1. <workspace>/projects/*/deliverables/*
//  2. <workspace>/artifacts/files/*
// Strictly EXCLUDES <workspace>/sessions/*/bg_artifacts/ (worker scratch handoffs).
func (a *Artifacts) ListFiles(workspaceRoot, projectID, query string) []FileArtifact {
	if strings.TrimSpace(workspaceRoot) == "" {
		return nil
	}
	pidFilter := strings.TrimSpace(projectID)
	q := strings.ToLower(strings.TrimSpace(query))
	var out []FileArtifact

	scanDir := func(dir, pid, src string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			full := filepath.Join(dir, e.Name())
			fi, err := e.Info()
			if err != nil {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(e.Name()+" "+pid), q) {
				continue
			}
			out = append(out, FileArtifact{
				ID:        fileArtifactID(full),
				Name:      e.Name(),
				Path:      full,
				Ext:       strings.ToLower(filepath.Ext(e.Name())),
				Size:      fi.Size(),
				ProjectID: pid,
				Source:    src,
				ModTime:   fi.ModTime(),
			})
		}
	}

	// 1. Standalone formal artifact files (only when not filtering to a specific project)
	if pidFilter == "" {
		scanDir(filepath.Join(workspaceRoot, "artifacts", "files"), "", "standalone_file")
	}

	// 2. Active Projects' deliverables/ directories (NEVER sessions/*/bg_artifacts/)
	if projs, err := os.ReadDir(filepath.Join(workspaceRoot, "projects")); err == nil {
		for _, p := range projs {
			if !p.IsDir() || strings.HasPrefix(p.Name(), ".") {
				continue
			}
			if pidFilter != "" && p.Name() != pidFilter {
				continue
			}
			scanDir(filepath.Join(workspaceRoot, "projects", p.Name(), "deliverables"), p.Name(), "project_deliverable")
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		return out[i].ModTime.After(out[j].ModTime)
	})
	return out
}

// DeleteFile deletes a formal deliverable file ONLY if it resides inside
// <workspace>/projects/*/deliverables/ or <workspace>/artifacts/files/.
func (a *Artifacts) DeleteFile(workspaceRoot, absPath string) error {
	cleanRoot := filepath.Clean(workspaceRoot)
	cleanTarget := filepath.Clean(absPath)
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil || strings.HasPrefix(rel, "..") {
		return errors.New("refusing to delete file outside workspace deliverables")
	}
	slash := filepath.ToSlash(rel)
	allowed := strings.HasPrefix(slash, "artifacts/files/") ||
		(strings.HasPrefix(slash, "projects/") && strings.Contains(slash, "/deliverables/"))
	if !allowed {
		return errors.New("refusing to delete file outside formal deliverables directories")
	}
	if err := os.Remove(cleanTarget); err != nil {
		return err
	}
	a.d.changed("artifacts")
	return nil
}

func fileArtifactID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return "file-" + hex.EncodeToString(sum[:5])
}
