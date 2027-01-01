package oabridge

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/modules/oabridge/designcore"
	"agentlite/internal/modules/oabridge/docscore"
	"agentlite/internal/modules/oabridge/dscore"
	"agentlite/internal/modules/oabridge/sheetscore"
	"agentlite/internal/modules/oabridge/slidescore"
	"agentlite/internal/modules/oabridge/canvascore"
	"agentlite/internal/modules/oabridge/wbcore"
	"github.com/google/uuid"
)

const (
	TypeDocs         = "docs"
	TypeDesign       = "design"
	TypeDesignSystem = "design-system"
	TypeSlides       = "slides"
	TypeSheets       = "sheets"
	TypeWhiteboard   = "whiteboard"
	TypeCanvas       = "canvas"
	TypeVerify       = "verify"

	SHAHeader  = "x-open-artifacts-sha256"
	BlobPrefix = "/_blob/"

	maxFileBytes  = 16 << 20
	maxBatchFiles = 500
)

var validStudioTypes = map[string]bool{
	TypeDocs:         true,
	TypeDesign:       true,
	TypeDesignSystem: true,
	TypeSlides:       true,
	TypeSheets:       true,
	TypeWhiteboard:   true,
	TypeCanvas:       true,
	TypeVerify:       true,
}

func IsStudioType(t string) bool { return validStudioTypes[t] }

func StudioTypeTitle(t string) string {
	switch t {
	case TypeDocs:
		return "协作云文档 (Docs)"
	case TypeDesign:
		return "Design 无限画布"
	case TypeDesignSystem:
		return "Design System 设计系统"
	case TypeSlides:
		return "Slides 演示文稿"
	case TypeSheets:
		return "Sheets 公式工作簿"
	case TypeWhiteboard:
		return "Whiteboard 无限白板"
	case TypeCanvas:
		return "Velvet 自由画布 (Canvas)"
	case TypeVerify:
		return "Verify 设计与实现验收"
	default:
		return t
	}
}

// CheckFinding represents one project validation error/warning/info.
type CheckFinding struct {
	File    string `json:"file"`
	Level   string `json:"level"` // "error" | "warning" | "info"
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

// ScaffoldArtifact initializes a new Studio project folder on disk using the
// corresponding self-owned pure-Go subpackage engine.
func ScaffoldArtifact(absRoot, artType, title string) error {
	title = strings.TrimSpace(title)
	if title == "" {
		title = filepath.Base(absRoot)
	}
	switch artType {
	case TypeDocs:
		return docscore.Scaffold(absRoot, title)
	case TypeSheets:
		return sheetscore.Scaffold(absRoot, title)
	case TypeWhiteboard:
		return wbcore.Scaffold(absRoot, title)
	case TypeCanvas:
		return canvascore.Scaffold(absRoot, title)
	case TypeDesign:
		return designcore.Scaffold(absRoot, title)
	case TypeSlides:
		return slidescore.Scaffold(absRoot, title)
	case TypeDesignSystem:
		return dscore.Scaffold(absRoot, title)
	case TypeVerify:
		return scaffoldVerify(absRoot, title)
	default:
		return fmt.Errorf("unknown studio artifact type %q", artType)
	}
}

func scaffoldVerify(absRoot, title string) error {
	proj := NewProjectStore(absRoot)
	dst, err := proj.ResolveJailed(path.Join("project", "verify.json"))
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(dst); statErr == nil {
		return nil
	}
	doc := map[string]any{
		"v":     1,
		"title": title,
		"spec": map[string]any{
			"label": "设计定稿",
			"url":   "",
			"file":  "",
			"image": "",
		},
		"build": map[string]any{
			"label": "实现产物",
			"url":   "",
			"file":  "",
			"image": "",
		},
		"checks":   []any{},
		"evidence": []any{},
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(dst, append(raw, '\n'), 0o644)
}

// HTTPError carries an HTTP status, Open Artifacts error code, and optional extra payload.
type HTTPError struct {
	Status  int
	Code    string
	Message string
	Extra   map[string]any
}

func (e *HTTPError) Error() string { return e.Message }

func newHTTPError(status int, code, msg string, extra map[string]any) *HTTPError {
	return &HTTPError{Status: status, Code: code, Message: msg, Extra: extra}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".oa-tmp-*")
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

// DetectType inspects `root` for one of the 7 explicit studio marker files.
// Plain folders containing ordinary `.md` files without `project/doc.json` are never matched.
func DetectType(root string) string {
	if docscore.IsDocsFolder(root) {
		return TypeDocs
	}
	checks := []struct {
		typ    string
		marker string
	}{
		{TypeDesign, filepath.Join("project", "canvas.json")},
		{TypeDesignSystem, filepath.Join("project", "design-system.json")},
		{TypeSlides, filepath.Join("project", "deck.json")},
		{TypeVerify, filepath.Join("project", "verify.json")},
		{TypeSheets, filepath.Join("sheet", "sheet.json")},
		{TypeWhiteboard, filepath.Join("db", "board", "meta.json")},
		{TypeCanvas, filepath.Join("db", "canvas", "meta.json")},
	}
	for _, c := range checks {
		if st, err := os.Stat(filepath.Join(root, c.marker)); err == nil && !st.IsDir() {
			return c.typ
		}
	}
	return ""
}

// ReadIndexTitle extracts the human-readable title from an artifact folder's marker file.
func ReadIndexTitle(root, artType string) string {
	if artType == TypeDocs {
		return docscore.ReadTitle(root)
	}
	var marker string
	switch artType {
	case TypeDesign:
		marker = filepath.Join(root, "project", "canvas.json")
	case TypeDesignSystem:
		marker = filepath.Join(root, "project", "design-system.json")
	case TypeSlides:
		marker = filepath.Join(root, "project", "deck.json")
	case TypeVerify:
		marker = filepath.Join(root, "project", "verify.json")
	case TypeSheets:
		marker = filepath.Join(root, "sheet", "sheet.json")
	case TypeWhiteboard:
		marker = filepath.Join(root, "db", "board", "meta.json")
	case TypeCanvas:
		marker = filepath.Join(root, "db", "canvas", "meta.json")
	}
	if marker != "" {
		if raw, err := os.ReadFile(marker); err == nil {
			var m struct {
				Title string `json:"title"`
			}
			if json.Unmarshal(raw, &m) == nil && strings.TrimSpace(m.Title) != "" {
				return strings.TrimSpace(m.Title)
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(root, ".artifact.json")); err == nil {
		var m struct {
			Title string `json:"title"`
		}
		if json.Unmarshal(raw, &m) == nil && strings.TrimSpace(m.Title) != "" {
			return strings.TrimSpace(m.Title)
		}
	}
	base := filepath.Base(root)
	if base == "." || base == "/" || base == "" {
		return StudioTypeTitle(artType)
	}
	return base
}

// DetectedArtifact describes an artifact folder found inside a workspace.
type DetectedArtifact struct {
	Root      string    `json:"root"`
	Type      string    `json:"type"`
	Title     string    `json:"title"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ScanWorkspaceArtifacts discovers studio artifact folders inside `workspaceDir`
// (including `workspaceDir` itself and subdirectories up to depth 3).
func ScanWorkspaceArtifacts(workspaceDir string) []DetectedArtifact {
	workspaceDir = strings.TrimSpace(workspaceDir)
	if workspaceDir == "" {
		return nil
	}
	absRoot, err := filepath.Abs(workspaceDir)
	if err != nil {
		return nil
	}
	if st, err := os.Stat(absRoot); err != nil || !st.IsDir() {
		return nil
	}

	var found []DetectedArtifact
	seen := map[string]bool{}
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if seen[dir] {
			return
		}
		if typ := DetectType(dir); typ != "" {
			seen[dir] = true
			modTime := folderMarkerMtime(dir, typ)
			found = append(found, DetectedArtifact{
				Root:      dir,
				Type:      typ,
				Title:     ReadIndexTitle(dir, typ),
				UpdatedAt: modTime,
			})
			return
		}
		if depth >= 3 {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			name := ent.Name()
			if strings.HasPrefix(name, ".") || name == "node_modules" || name == "_blobs" || name == "vendor" {
				continue
			}
			walk(filepath.Join(dir, name), depth+1)
		}
	}
	walk(absRoot, 0)
	sort.Slice(found, func(i, j int) bool {
		return found[i].Root < found[j].Root
	})
	return found
}

func folderMarkerMtime(root, typ string) time.Time {
	if typ == TypeDocs {
		var latest time.Time
		if st, err := os.Stat(filepath.Join(root, filepath.FromSlash(docscore.MarkerRelPath))); err == nil {
			latest = st.ModTime()
		}
		if entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(docscore.PagesRelDir))); err == nil {
			for _, ent := range entries {
				if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
					continue
				}
				if info, ierr := ent.Info(); ierr == nil && info.ModTime().After(latest) {
					latest = info.ModTime()
				}
			}
		}
		return latest
	}
	var p string
	switch typ {
	case TypeDesign:
		p = filepath.Join(root, "project", "canvas.json")
	case TypeDesignSystem:
		p = filepath.Join(root, "project", "design-system.json")
	case TypeSlides:
		p = filepath.Join(root, "project", "deck.json")
	case TypeVerify:
		p = filepath.Join(root, "project", "verify.json")
	case TypeSheets:
		var latest time.Time
		for _, rel := range []string{
			sheetscore.WorkbookRelPath,
			filepath.FromSlash(sheetscore.MarkerRelPath),
			filepath.FromSlash(sheetscore.LegacyEditsRelPath),
		} {
			if st, err := os.Stat(filepath.Join(root, rel)); err == nil && st.ModTime().After(latest) {
				latest = st.ModTime()
			}
		}
		return latest
	case TypeWhiteboard:
		p = filepath.Join(root, "db", "board", "meta.json")
	case TypeCanvas:
		p = filepath.Join(root, "db", "canvas", "meta.json")
	}
	if st, err := os.Stat(p); err == nil {
		return st.ModTime()
	}
	return time.Time{}
}

// ---------- Jailed Project File & Blob Store ----------

type FileHashEntry struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type PublishFileInput struct {
	Content  *string `json:"content"`
	Encoding string  `json:"encoding,omitempty"`
	IfMatch  *string `json:"ifMatch,omitempty"`
}

type ConflictPath struct {
	Path     string  `json:"path"`
	Expected *string `json:"expected"`
	Actual   *string `json:"actual"`
}

type StoredBlob struct {
	ID          string `json:"id"`
	File        string `json:"-"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"sizeBytes"`
}

var tempFilePattern = regexp.MustCompile(`\.[0-9a-f]{8}\.tmp$|^\.oa-tmp-`)
var blobIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func validatePageProjectPath(rel string) string {
	if rel == "" {
		return "is empty"
	}
	if len(rel) > 512 {
		return "is longer than 512 characters"
	}
	if strings.ContainsAny(rel, "\\\x00") {
		return "contains a backslash or NUL"
	}
	parts := strings.Split(rel, "/")
	if parts[0] != "project" || len(parts) < 2 {
		return "must start with project/"
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return `has an empty, "." or ".." segment`
		}
		if strings.HasPrefix(p, ".") {
			return "has a hidden segment"
		}
	}
	return ""
}

type ProjectStore struct {
	mu   sync.Mutex
	root string
}

func NewProjectStore(root string) *ProjectStore {
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = filepath.Clean(root)
	}
	return &ProjectStore{root: abs}
}

func (s *ProjectStore) Root() string { return s.root }

// ResolveJailed guarantees `rel` stays strictly inside `s.root` (refusing symlinks out of root).
func (s *ProjectStore) ResolveJailed(rel string) (string, error) {
	if strings.ContainsAny(rel, "\x00") {
		return "", newHTTPError(400, "invalid", "invalid path", nil)
	}
	cleanRel := filepath.FromSlash(path.Clean("/" + strings.TrimPrefix(filepath.ToSlash(rel), "/")))
	cleanRel = strings.TrimPrefix(cleanRel, string(filepath.Separator))
	if cleanRel == "" || cleanRel == "." {
		return s.root, nil
	}
	target := filepath.Join(s.root, cleanRel)
	relCheck, err := filepath.Rel(s.root, target)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", newHTTPError(403, "not_granted", "path escapes artifact root", nil)
	}
	if realRoot, rerr := filepath.EvalSymlinks(s.root); rerr == nil {
		// Walk nearest existing ancestor to prevent symlink escape.
		cur := target
		for {
			if realCur, cerr := filepath.EvalSymlinks(cur); cerr == nil {
				rc, relErr := filepath.Rel(realRoot, realCur)
				if relErr != nil || rc == ".." || strings.HasPrefix(rc, ".."+string(filepath.Separator)) {
					return "", newHTTPError(403, "not_granted", "symlink escapes artifact root", nil)
				}
				break
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}
	return target, nil
}

func (s *ProjectStore) List() (map[string]FileHashEntry, error) {
	out := map[string]FileHashEntry{}
	projDir, err := s.ResolveJailed("project")
	if err != nil {
		return out, nil
	}
	if st, err := os.Stat(projDir); err != nil || !st.IsDir() {
		return out, nil
	}
	_ = filepath.WalkDir(projDir, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		name := d.Name()
		if name != "project" && (strings.HasPrefix(name, ".") || name == "node_modules" || tempFilePattern.MatchString(name)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(s.root, full)
		if rerr != nil {
			return nil
		}
		raw, rerr := os.ReadFile(full)
		if rerr != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		out[slashRel] = FileHashEntry{
			SHA256: sha256Hex(raw),
			Size:   int64(len(raw)),
		}
		return nil
	})
	return out, nil
}

func (s *ProjectStore) Read(rel string) ([]byte, string, error) {
	if prob := validatePageProjectPath(rel); prob != "" {
		return nil, "", newHTTPError(400, "invalid", fmt.Sprintf("Path %q %s.", rel, prob), nil)
	}
	abs, err := s.ResolveJailed(rel)
	if err != nil {
		return nil, "", err
	}
	info, err := os.Lstat(abs)
	if err != nil || !info.Mode().IsRegular() {
		return nil, "", newHTTPError(404, "not_found", fmt.Sprintf("%s does not exist.", rel), nil)
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return nil, "", newHTTPError(404, "not_found", fmt.Sprintf("%s does not exist.", rel), nil)
	}
	return raw, sha256Hex(raw), nil
}

// ReadTextFiles returns all text files under `project/` keyed by path relative to `project/`.
func (s *ProjectStore) ReadTextFiles() (map[string]string, []string, error) {
	listing, err := s.List()
	if err != nil {
		return nil, nil, err
	}
	files := make(map[string]string, len(listing))
	allPaths := make([]string, 0, len(listing))
	for rel := range listing {
		allPaths = append(allPaths, rel)
		inner := strings.TrimPrefix(rel, "project/")
		mt := mimeOfPath(rel)
		isText := strings.HasPrefix(mt, "text/") ||
			strings.Contains(mt, "json") ||
			strings.Contains(mt, "svg") ||
			strings.Contains(mt, "javascript") ||
			strings.HasSuffix(rel, ".dc.html") ||
			strings.HasSuffix(rel, ".jsx") ||
			strings.HasSuffix(rel, ".tsx") ||
			strings.HasSuffix(rel, ".mdx")
		if isText {
			if raw, _, rerr := s.Read(rel); rerr == nil {
				files[inner] = string(raw)
			}
		} else {
			files[inner] = ""
		}
	}
	sort.Strings(allPaths)
	return files, allPaths, nil
}

// Publish atomically validates all paths and `ifMatch` preconditions before writing.
func (s *ProjectStore) Publish(rawBatch map[string]json.RawMessage) (map[string]*string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(rawBatch) == 0 {
		return map[string]*string{}, nil
	}
	if len(rawBatch) > maxBatchFiles {
		return nil, newHTTPError(400, "invalid", fmt.Sprintf("At most %d files per publish.", maxBatchFiles), nil)
	}

	type stagedWrite struct {
		delete  bool
		bytes   []byte
		ifMatch *string
	}
	paths := make([]string, 0, len(rawBatch))
	for k := range rawBatch {
		paths = append(paths, k)
	}
	sort.Strings(paths)

	staged := make(map[string]stagedWrite, len(paths))
	for _, rel := range paths {
		if prob := validatePageProjectPath(rel); prob != "" {
			return nil, newHTTPError(400, "invalid", fmt.Sprintf("Path %q %s.", rel, prob), nil)
		}
		if _, err := s.ResolveJailed(rel); err != nil {
			return nil, err
		}
		rawEntry := bytes.TrimSpace(rawBatch[rel])
		if string(rawEntry) == "null" {
			staged[rel] = stagedWrite{delete: true}
			continue
		}
		var inp PublishFileInput
		if err := json.Unmarshal(rawEntry, &inp); err != nil || inp.Content == nil {
			return nil, newHTTPError(400, "invalid", fmt.Sprintf("%s: content must be a string.", rel), nil)
		}
		var data []byte
		if inp.Encoding == "base64" {
			dec, derr := base64.StdEncoding.DecodeString(*inp.Content)
			if derr != nil {
				return nil, newHTTPError(400, "invalid", fmt.Sprintf("%s: invalid base64 content.", rel), nil)
			}
			data = dec
		} else {
			data = []byte(*inp.Content)
		}
		if len(data) > maxFileBytes {
			return nil, newHTTPError(413, "invalid", fmt.Sprintf("%s is larger than 16 MB.", rel), nil)
		}
		staged[rel] = stagedWrite{
			bytes:   data,
			ifMatch: inp.IfMatch,
		}
	}

	var conflicts []ConflictPath
	for _, rel := range paths {
		sw := staged[rel]
		if sw.ifMatch == nil {
			continue
		}
		abs, _ := s.ResolveJailed(rel)
		var actual *string
		if raw, rerr := os.ReadFile(abs); rerr == nil {
			h := sha256Hex(raw)
			actual = &h
		}
		expected := *sw.ifMatch
		if actual == nil || *actual != expected {
			expCopy := expected
			conflicts = append(conflicts, ConflictPath{
				Path:     rel,
				Expected: &expCopy,
				Actual:   actual,
			})
		}
	}
	if len(conflicts) > 0 {
		return nil, newHTTPError(409, "conflict", fmt.Sprintf("%d file(s) changed since they were read.", len(conflicts)), map[string]any{
			"paths": conflicts,
		})
	}

	hashes := make(map[string]*string, len(paths))
	for _, rel := range paths {
		sw := staged[rel]
		abs, _ := s.ResolveJailed(rel)
		if sw.delete {
			_ = os.Remove(abs)
			hashes[rel] = nil
			continue
		}
		if err := writeFileAtomic(abs, sw.bytes, 0o644); err != nil {
			return nil, err
		}
		h := sha256Hex(sw.bytes)
		hashes[rel] = &h
	}
	return hashes, nil
}

func (s *ProjectStore) PutBlob(data []byte, contentType string) (StoredBlob, error) {
	if len(data) == 0 {
		return StoredBlob{}, newHTTPError(400, "invalid", "Empty upload.", nil)
	}
	id := sha256Hex(data)[:32]
	if existing, ok := s.FindBlob(id); ok {
		return existing, nil
	}
	ct := strings.TrimSpace(strings.Split(contentType, ";")[0])
	if ct == "" {
		ct = "application/octet-stream"
	}
	ext := extensionForContentType(ct)
	blobFile, err := s.ResolveJailed(path.Join("_blobs", id+"."+ext))
	if err != nil {
		return StoredBlob{}, err
	}
	if err := writeFileAtomic(blobFile, data, 0o644); err != nil {
		return StoredBlob{}, err
	}
	if ct == "application/octet-stream" {
		ct = mimeOfPath(blobFile)
	}
	return StoredBlob{
		ID:          id,
		File:        blobFile,
		ContentType: ct,
		Size:        int64(len(data)),
	}, nil
}

func (s *ProjectStore) FindBlob(id string) (StoredBlob, bool) {
	if !blobIDPattern.MatchString(id) {
		return StoredBlob{}, false
	}
	for _, sub := range []string{"_blobs", path.Join("project", "_blobs"), path.Join("project", "assets")} {
		dir, err := s.ResolveJailed(sub)
		if err != nil {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() || strings.HasSuffix(ent.Name(), ".json") {
				continue
			}
			if ent.Name() == id || strings.HasPrefix(ent.Name(), id+".") {
				full := filepath.Join(dir, ent.Name())
				if st, serr := os.Stat(full); serr == nil && st.Mode().IsRegular() {
					return StoredBlob{
						ID:          id,
						File:        full,
						ContentType: mimeOfPath(ent.Name()),
						Size:        st.Size(),
					}, true
				}
			}
		}
	}
	return StoredBlob{}, false
}

func (s *ProjectStore) ListBlobIDs() []string {
	var ids []string
	seen := map[string]bool{}
	for _, sub := range []string{"_blobs", path.Join("project", "_blobs")} {
		dir, err := s.ResolveJailed(sub)
		if err != nil {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			stem := ent.Name()
			if dot := strings.IndexByte(stem, '.'); dot > 0 {
				stem = stem[:dot]
			}
			if blobIDPattern.MatchString(stem) && !seen[stem] {
				seen[stem] = true
				ids = append(ids, stem)
			}
		}
	}
	sort.Strings(ids)
	return ids
}

// ---------- Whiteboard DB Document Store (`db/<collection>/<doc>.json`) ----------

type DbDocument struct {
	Path string         `json:"path"`
	Data map[string]any `json:"data"`
}

type DbWriteOp struct {
	Op      string         `json:"op"` // "set" | "update" | "delete"
	Path    string         `json:"path"`
	Data    map[string]any `json:"data,omitempty"`
	Patch   map[string]any `json:"patch,omitempty"`
	IfMatch *string        `json:"ifMatch,omitempty"`
}

type DbStore struct {
	mu            sync.Mutex
	proj          *ProjectStore
	epoch         string
	seq           int64
	rawElements   bool
	metaPath      string
	durableLoaded bool
	opLog         []DbOpLogEntry
	seenOps       map[string]int64
	focusLocks    map[string]ElementFocusLock
}

func NewDbStore(proj *ProjectStore) *DbStore {
	return &DbStore{
		proj:     proj,
		epoch:    uuid.NewString(),
		metaPath: "board/meta",
	}
}

func NewCanvasDbStore(proj *ProjectStore) *DbStore {
	return &DbStore{
		proj:        proj,
		epoch:       uuid.NewString(),
		rawElements: true,
		metaPath:    "canvas/meta",
	}
}

func (d *DbStore) normalizeElementDoc(docPath string, doc map[string]any) map[string]any {
	if doc == nil {
		return nil
	}
	if d.rawElements {
		if strings.HasPrefix(docPath, "elements/") {
			out := maps.Clone(doc)
			out["id"] = strings.TrimPrefix(docPath, "elements/")
			return out
		}
		return doc
	}
	return normalizeWhiteboardElementDoc(docPath, doc)
}

func (d *DbStore) metaDocPath() string {
	if d.metaPath != "" {
		return d.metaPath
	}
	return "board/meta"
}

func (d *DbStore) Order() (string, int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.initDurableLocked()
	return d.epoch, d.seq
}

func validateDbDocPath(p string, isCollection bool) ([]string, error) {
	p = strings.TrimSpace(p)
	if p == "" || strings.ContainsAny(p, "\\\x00") {
		return nil, newHTTPError(400, "invalid", "Invalid db path.", nil)
	}
	parts := strings.Split(p, "/")
	if !isCollection && len(parts) < 2 {
		return nil, newHTTPError(400, "invalid", fmt.Sprintf("Document path %q needs collection/id.", p), nil)
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return nil, newHTTPError(400, "invalid", fmt.Sprintf("Invalid db path segment in %q.", p), nil)
		}
	}
	return parts, nil
}

func docCanonicalSHA256(doc map[string]any) string {
	b, _ := json.Marshal(doc)
	return sha256Hex(b)
}

func applyMergePatch(target map[string]any, patch map[string]any) map[string]any {
	out := make(map[string]any, len(target)+len(patch))
	maps.Copy(out, target)
	for k, v := range patch {
		if k == "__proto__" {
			continue
		}
		if v == nil {
			delete(out, k)
			continue
		}
		if vm, ok := v.(map[string]any); ok {
			if del, _ := vm["__delete__"].(bool); del && len(vm) == 1 {
				delete(out, k)
				continue
			}
			prev, _ := out[k].(map[string]any)
			out[k] = applyMergePatch(prev, vm)
			continue
		}
		out[k] = v
	}
	return out
}

func normalizeWhiteboardFillColor(raw any, fallback string) string {
	s, _ := raw.(string)
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "yellow", "peach", "pink", "green", "blue", "purple", "white":
		return s
	case "orange":
		return "peach"
	case "gray", "grey":
		return "white"
	case "red":
		return "#f49090"
	case "teal", "cyan":
		return "#77ddc7"
	default:
		if len(s) == 7 && strings.HasPrefix(s, "#") {
			return s
		}
		return fallback
	}
}

func normalizeWhiteboardInkColor(raw any, fallback string) string {
	s, _ := raw.(string)
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "ink", "terracotta", "blue", "green", "purple":
		return s
	case "gray", "grey":
		return "#797979"
	case "red":
		return "#dc3c3d"
	case "orange":
		return "#d25f25"
	case "yellow":
		return "#f2a600"
	case "teal", "cyan":
		return "#019c7f"
	case "pink":
		return "#ce447d"
	default:
		if len(s) == 7 && strings.HasPrefix(s, "#") {
			return s
		}
		return fallback
	}
}

func normalizeArrowEndpoint(v any) any {
	switch e := v.(type) {
	case string:
		if strings.TrimSpace(e) != "" {
			return strings.TrimSpace(e)
		}
	case map[string]any:
		if id, ok := e["id"].(string); ok && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
		if x, xok := e["x"].(float64); xok {
			if y, yok := e["y"].(float64); yok {
				return []any{x, y}
			}
		}
	case []any:
		if len(e) == 2 {
			return e
		}
	}
	return nil
}

// normalizeWhiteboardElementDoc upgrades shorthand or legacy agent whiteboard element
// JSON (`type: "rectangle"`, `fill`, `start`/`end`/`points`/`text`) into the exact
// `@openartifactsai/whiteboard-core` schema so `whiteboard-editor` renders every element
// natively and never discards unrecognized items on save.
func normalizeWhiteboardElementDoc(docPath string, doc map[string]any) map[string]any {
	if doc == nil || !strings.HasPrefix(docPath, "elements/") {
		return doc
	}
	typ, _ := doc["type"].(string)
	typ = strings.ToLower(strings.TrimSpace(typ))
	shapeKinds := map[string]string{
		"rectangle":     "rect",
		"rect":          "rect",
		"rounded":       "rounded",
		"box":           "rect",
		"ellipse":       "ellipse",
		"circle":        "ellipse",
		"oval":          "ellipse",
		"diamond":       "diamond",
		"pill":          "pill",
		"hexagon":       "hexagon",
		"parallelogram": "parallelogram",
		"cylinder":      "cylinder",
	}
	if mappedKind, isShorthandShape := shapeKinds[typ]; isShorthandShape || typ == "shape" {
		out := maps.Clone(doc)
		delete(out, "id")
		out["type"] = "shape"
		k, _ := out["kind"].(string)
		k = strings.ToLower(strings.TrimSpace(k))
		if isShorthandShape && k == "" {
			k = mappedKind
		} else if mk, ok := shapeKinds[k]; ok {
			k = mk
		}
		if k == "" {
			k = "rect"
		}
		out["kind"] = k
		rawCol := out["color"]
		if rawCol == nil {
			rawCol = out["fill"]
		}
		delete(out, "fill")
		out["color"] = normalizeWhiteboardFillColor(rawCol, "blue")
		if _, ok := out["x"]; !ok {
			out["x"] = float64(100)
		}
		if _, ok := out["y"]; !ok {
			out["y"] = float64(100)
		}
		if _, ok := out["w"]; !ok {
			out["w"] = float64(200)
		}
		if _, ok := out["h"]; !ok {
			out["h"] = float64(84)
		}
		if _, ok := out["text"].(string); !ok {
			if lbl, lok := out["label"].(string); lok {
				out["text"] = lbl
			} else {
				out["text"] = ""
			}
		}
		delete(out, "label")
		return out
	}

	switch typ {
	case "note", "sticky":
		out := maps.Clone(doc)
		delete(out, "id")
		out["type"] = "note"
		rawCol := out["color"]
		if rawCol == nil {
			rawCol = out["fill"]
		}
		delete(out, "fill")
		out["color"] = normalizeWhiteboardFillColor(rawCol, "yellow")
		if _, ok := out["tilt"]; !ok {
			out["tilt"] = float64(0)
		}
		if _, ok := out["x"]; !ok {
			out["x"] = float64(100)
		}
		if _, ok := out["y"]; !ok {
			out["y"] = float64(100)
		}
		if _, ok := out["w"]; !ok {
			out["w"] = float64(200)
		}
		if _, ok := out["h"]; !ok {
			out["h"] = float64(160)
		}
		if _, ok := out["text"].(string); !ok {
			out["text"] = ""
		}
		return out

	case "container", "section", "frame":
		out := maps.Clone(doc)
		delete(out, "id")
		out["type"] = "container"
		rawCol := out["color"]
		if rawCol == nil {
			rawCol = out["fill"]
		}
		delete(out, "fill")
		out["color"] = normalizeWhiteboardFillColor(rawCol, "white")
		if _, ok := out["text"].(string); !ok {
			if lbl, lok := out["label"].(string); lok {
				out["text"] = lbl
			} else {
				out["text"] = ""
			}
		}
		delete(out, "label")
		return out

	case "arrow", "line", "edge":
		out := maps.Clone(doc)
		delete(out, "id")
		out["type"] = "arrow"
		from := normalizeArrowEndpoint(out["from"])
		if from == nil {
			from = normalizeArrowEndpoint(out["start"])
		}
		to := normalizeArrowEndpoint(out["to"])
		if to == nil {
			to = normalizeArrowEndpoint(out["end"])
		}
		if from == nil {
			x0, _ := out["x"].(float64)
			y0, _ := out["y"].(float64)
			from = []any{x0, y0}
		}
		if to == nil {
			x0, _ := out["x"].(float64)
			y0, _ := out["y"].(float64)
			to = []any{x0 + 120, y0}
		}
		out["from"] = from
		out["to"] = to
		if _, hasLabel := out["label"]; !hasLabel {
			if txt, tok := out["text"].(string); tok && txt != "" {
				out["label"] = txt
			}
		}
		delete(out, "start")
		delete(out, "end")
		delete(out, "points")
		delete(out, "text")
		delete(out, "x")
		delete(out, "y")
		delete(out, "w")
		delete(out, "h")
		delete(out, "fill")
		if _, ok := out["head"].(string); !ok {
			if typ == "line" {
				out["head"] = "none"
			} else {
				out["head"] = "end"
			}
		}
		if _, ok := out["dash"].(bool); !ok {
			out["dash"] = false
		}
		out["color"] = normalizeWhiteboardInkColor(out["color"], "ink")
		return out

	case "text":
		out := maps.Clone(doc)
		delete(out, "id")
		if _, ok := out["size"]; !ok {
			out["size"] = "body"
		}
		out["color"] = normalizeWhiteboardInkColor(out["color"], "ink")
		if _, ok := out["text"].(string); !ok {
			out["text"] = ""
		}
		return out
	}
	return doc
}

func (d *DbStore) readDocUnlocked(docPath string) (map[string]any, error) {
	parts, err := validateDbDocPath(docPath, false)
	if err != nil {
		return nil, err
	}
	normPath := strings.Join(parts, "/")
	rel := path.Join(append([]string{"db"}, parts...)...) + ".json"
	abs, err := d.proj.ResolveJailed(rel)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil
	}
	return d.normalizeElementDoc(normPath, doc), nil
}

func (d *DbStore) Get(docPath string) (map[string]any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.readDocUnlocked(docPath)
}

func (d *DbStore) List(collection string) (string, int64, []DbDocument, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.initDurableLocked()
	parts, err := validateDbDocPath(collection, true)
	if err != nil {
		return d.epoch, d.seq, nil, err
	}
	prefix := strings.Join(parts, "/")
	dir, err := d.proj.ResolveJailed(path.Join("db", prefix))
	if err != nil {
		return d.epoch, d.seq, []DbDocument{}, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return d.epoch, d.seq, []DbDocument{}, nil
	}
	docs := make([]DbDocument, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		id := strings.TrimSuffix(ent.Name(), ".json")
		raw, rerr := os.ReadFile(filepath.Join(dir, ent.Name()))
		if rerr != nil {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(raw, &obj) != nil || obj == nil {
			continue
		}
		docPath := prefix + "/" + id
		docs = append(docs, DbDocument{
			Path: docPath,
			Data: d.normalizeElementDoc(docPath, obj),
		})
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].Path < docs[j].Path })
	return d.epoch, d.seq, docs, nil
}

// ReadAllText reads every `db/**/*.json` document keyed by doc path without `.json` (for project checks).
func (d *DbStore) ReadAllText() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]string{}
	dbDir, err := d.proj.ResolveJailed("db")
	if err != nil {
		return out
	}
	_ = filepath.WalkDir(dbDir, func(full string, ent fs.DirEntry, walkErr error) error {
		if walkErr != nil || ent.IsDir() || !ent.Type().IsRegular() || !strings.HasSuffix(ent.Name(), ".json") || strings.HasPrefix(ent.Name(), ".") {
			return nil
		}
		rel, rerr := filepath.Rel(dbDir, full)
		if rerr != nil {
			return nil
		}
		docKey := strings.TrimSuffix(filepath.ToSlash(rel), ".json")
		if raw, rerr := os.ReadFile(full); rerr == nil {
			if strings.HasPrefix(docKey, "elements/") {
				var obj map[string]any
				if json.Unmarshal(raw, &obj) == nil && obj != nil {
					if nb, merr := json.Marshal(d.normalizeElementDoc(docKey, obj)); merr == nil {
						out[docKey] = string(nb)
						return nil
					}
				}
			}
			out[docKey] = string(raw)
		}
		return nil
	})
	return out
}

func (d *DbStore) Write(writes []DbWriteOp) (epoch string, seq int64, changes map[string]map[string]any, documents map[string]map[string]any, err error) {
	return d.WriteWithMeta("", "", "human", false, writes)
}

func (d *DbStore) WriteWithMeta(opID, actorID, actorKind string, force bool, writes []DbWriteOp) (epoch string, seq int64, changes map[string]map[string]any, documents map[string]map[string]any, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.initDurableLocked()

	if len(writes) == 0 {
		return "", 0, nil, nil, newHTTPError(400, "invalid", "writes is a non-empty array.", nil)
	}
	if len(writes) > 500 {
		return "", 0, nil, nil, newHTTPError(400, "invalid", "At most 500 writes in one batch.", nil)
	}
	opID = strings.TrimSpace(opID)
	if opID != "" {
		if prevSeq, dup := d.seenOps[opID]; dup {
			return d.epoch, prevSeq, map[string]map[string]any{}, map[string]map[string]any{}, nil
		}
	}
	if ferr := d.checkFocusConflictLocked(strings.TrimSpace(actorID), force, writes); ferr != nil {
		return "", 0, nil, nil, ferr
	}

	staged := map[string]map[string]any{}
	stagedSet := map[string]bool{}
	current := func(p string) (map[string]any, error) {
		if stagedSet[p] {
			return staged[p], nil
		}
		return d.readDocUnlocked(p)
	}

	var conflicts []ConflictPath
	for _, w := range writes {
		parts, verr := validateDbDocPath(w.Path, false)
		if verr != nil {
			return "", 0, nil, nil, verr
		}
		normPath := strings.Join(parts, "/")
		have, rerr := current(normPath)
		if rerr != nil {
			return "", 0, nil, nil, rerr
		}
		if w.IfMatch != nil && *w.IfMatch != "*" {
			var actual *string
			if have != nil {
				h := docCanonicalSHA256(have)
				actual = &h
			}
			exp := *w.IfMatch
			if (exp == "" && actual != nil) || (exp != "" && (actual == nil || *actual != exp)) {
				expCopy := exp
				conflicts = append(conflicts, ConflictPath{
					Path:     normPath,
					Expected: &expCopy,
					Actual:   actual,
				})
			}
		}
		switch w.Op {
		case "delete":
			staged[normPath] = nil
			stagedSet[normPath] = true
		case "set":
			if w.Data == nil {
				return "", 0, nil, nil, newHTTPError(400, "invalid", fmt.Sprintf("set %s: data is a JSON object.", normPath), nil)
			}
			staged[normPath] = d.normalizeElementDoc(normPath, maps.Clone(w.Data))
			stagedSet[normPath] = true
		case "update":
			if w.Patch == nil {
				return "", 0, nil, nil, newHTTPError(400, "invalid", fmt.Sprintf("update %s: patch is a JSON object.", normPath), nil)
			}
			staged[normPath] = d.normalizeElementDoc(normPath, applyMergePatch(have, w.Patch))
			stagedSet[normPath] = true
		default:
			return "", 0, nil, nil, newHTTPError(400, "invalid", fmt.Sprintf("Unknown op %q.", w.Op), nil)
		}
	}
	if len(conflicts) > 0 {
		return "", 0, nil, nil, newHTTPError(409, "conflict", "Documents changed since they were read.", map[string]any{"paths": conflicts})
	}

	// Auto-sync `<board|canvas>/meta.order` when `elements/<id>` documents are added or deleted
	// in a batch that did not explicitly write `<board|canvas>/meta`.
	metaKey := d.metaDocPath()
	if !stagedSet[metaKey] {
		if metaDoc, merr := d.readDocUnlocked(metaKey); merr == nil && metaDoc != nil {
			var orderList []string
			orderValid := false
			if rawOrder, exists := metaDoc["order"]; !exists || rawOrder == nil {
				orderValid = true
			} else if arr, ok := rawOrder.([]any); ok {
				orderValid = true
				for _, item := range arr {
					if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
						orderList = append(orderList, s)
					}
				}
			} else if sarr, ok := rawOrder.([]string); ok {
				orderValid = true
				orderList = append(orderList, sarr...)
			}
			if orderValid {
				metaChanged := false
				inOrder := make(map[string]bool, len(orderList))
				for _, id := range orderList {
					inOrder[id] = true
				}
				removed := map[string]bool{}
				for _, w := range writes {
					parts, verr := validateDbDocPath(w.Path, false)
					if verr != nil || len(parts) != 2 || parts[0] != "elements" {
						continue
					}
					elID := parts[1]
					normPath := "elements/" + elID
					if !stagedSet[normPath] {
						continue
					}
					if staged[normPath] == nil {
						if inOrder[elID] && !removed[elID] {
							removed[elID] = true
							metaChanged = true
						}
					} else {
						if removed[elID] {
							delete(removed, elID)
						}
						if !inOrder[elID] {
							inOrder[elID] = true
							orderList = append(orderList, elID)
							metaChanged = true
						}
					}
				}
				if metaChanged {
					nextOrder := make([]any, 0, len(orderList))
					for _, id := range orderList {
						if !removed[id] {
							nextOrder = append(nextOrder, id)
						}
					}
					clonedMeta := maps.Clone(metaDoc)
					clonedMeta["order"] = nextOrder
					staged[metaKey] = clonedMeta
					stagedSet[metaKey] = true
				}
			}
		}
	}

	changes = map[string]map[string]any{}
	documents = map[string]map[string]any{}
	keys := make([]string, 0, len(staged))
	for k := range staged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		doc := staged[k]
		documents[k] = doc
		rel := path.Join("db", k) + ".json"
		abs, rerr := d.proj.ResolveJailed(rel)
		if rerr != nil {
			return "", 0, nil, nil, rerr
		}
		prev, _ := d.readDocUnlocked(k)
		if doc == nil {
			_ = os.Remove(abs)
			if prev != nil {
				changes[k] = nil
			}
		} else {
			raw, _ := json.MarshalIndent(doc, "", "  ")
			if werr := writeFileAtomic(abs, append(raw, '\n'), 0o644); werr != nil {
				return "", 0, nil, nil, werr
			}
			if prev == nil || docCanonicalSHA256(prev) != docCanonicalSHA256(doc) {
				changes[k] = doc
			}
		}
	}
	if len(changes) > 0 {
		d.seq++
		d.appendOpLogLocked(DbOpLogEntry{
			Seq:         d.seq,
			Epoch:       d.epoch,
			OpID:        opID,
			Actor:       actorID,
			ActorKind:   actorKind,
			Changes:     changes,
			TimestampMs: time.Now().UnixMilli(),
		})
	} else if opID != "" {
		d.seenOps[opID] = d.seq
	}
	return d.epoch, d.seq, changes, documents, nil
}

// ---------- Comment Store (`comments.json` + `.oa-comments/` pictures) ----------

type CommentAuthor struct {
	Kind string `json:"kind"` // "person" | "agent" | "user"
	Name string `json:"name"`
}

type CommentReaction struct {
	Emoji   string          `json:"emoji"`
	Authors []CommentAuthor `json:"authors"`
}

type AnnotationPicture struct {
	File   string `json:"file"`
	Thumb  string `json:"thumb,omitempty"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type CommentAnnotation struct {
	Version         int                `json:"version,omitempty"`
	Space           any                `json:"space,omitempty"`
	Frame           any                `json:"frame,omitempty"`
	Anchor          string             `json:"anchor,omitempty"`
	Marks           any                `json:"marks,omitempty"`
	Targets         any                `json:"targets,omitempty"`
	Picture         *AnnotationPicture `json:"picture,omitempty"`
	CapturedAt      string             `json:"capturedAt,omitempty"`
	ArtifactVersion string             `json:"artifactVersion,omitempty"`
	PicturePath     string             `json:"-"`
}

// CommentReplyRef optionally points a reply at the message it answers, so the
// rail can render a "回复 @name：" prefix and jump to the target.
type CommentReplyRef struct {
	ID      string `json:"id"`
	Author  string `json:"author"`
	Excerpt string `json:"excerpt,omitempty"`
}

type CommentMessage struct {
	ID         string             `json:"id"`
	Author     CommentAuthor      `json:"author"`
	Text       string             `json:"text"`
	At         string             `json:"at"`
	ReplyTo    *CommentReplyRef   `json:"replyTo,omitempty"`
	EditedAt   string             `json:"editedAt,omitempty"`
	To         []string           `json:"to,omitempty"`
	Reactions  []CommentReaction  `json:"reactions,omitempty"`
	Assignee   *string            `json:"assignee,omitempty"`
	Annotation *CommentAnnotation `json:"annotation,omitempty"`
}

type CommentAgentState struct {
	Status  string `json:"status"` // "pending" | "delivered"
	Drafted bool   `json:"drafted,omitempty"`
}

type CommentThread struct {
	ID         string             `json:"id"`
	N          int                `json:"n,omitempty"`
	Anchor     string             `json:"anchor"`
	Label      string             `json:"label"`
	Detail     string             `json:"detail,omitempty"`
	Location   map[string]any     `json:"location"`
	Status     string             `json:"status"` // "open" | "resolved"
	Agent      *CommentAgentState `json:"agent,omitempty"`
	ResolvedBy *CommentAuthor     `json:"resolvedBy,omitempty"`
	Messages   []CommentMessage   `json:"messages"`
}

type commentsDiskFile struct {
	NextN   int             `json:"nextN"`
	Threads []CommentThread `json:"threads"`
}

type CommentStore struct {
	mu   sync.Mutex
	proj *ProjectStore
}

func NewCommentStore(proj *ProjectStore) *CommentStore {
	return &CommentStore{proj: proj}
}

func (c *CommentStore) loadUnlocked() commentsDiskFile {
	abs, err := c.proj.ResolveJailed("comments.json")
	if err != nil {
		return commentsDiskFile{NextN: 1, Threads: []CommentThread{}}
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return commentsDiskFile{NextN: 1, Threads: []CommentThread{}}
	}
	var disk commentsDiskFile
	if json.Unmarshal(raw, &disk) == nil && disk.Threads != nil {
		if disk.NextN <= 0 {
			disk.NextN = len(disk.Threads) + 1
		}
		return disk
	}
	var bare []CommentThread
	if json.Unmarshal(raw, &bare) == nil {
		return commentsDiskFile{NextN: len(bare) + 1, Threads: bare}
	}
	return commentsDiskFile{NextN: 1, Threads: []CommentThread{}}
}

func (c *CommentStore) saveUnlocked(disk commentsDiskFile) error {
	abs, err := c.proj.ResolveJailed("comments.json")
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(abs, append(raw, '\n'), 0o644)
}

func normalizePageAuthor(a CommentAuthor) CommentAuthor {
	if a.Kind == "agent" {
		if a.Name == "" {
			a.Name = "Agent"
		}
		return CommentAuthor{Kind: "agent", Name: a.Name}
	}
	if a.Name == "" {
		a.Name = "Owner"
	}
	return CommentAuthor{Kind: "person", Name: a.Name}
}

func (c *CommentStore) List(includeResolved bool) []CommentThread {
	c.mu.Lock()
	defer c.mu.Unlock()
	disk := c.loadUnlocked()
	out := make([]CommentThread, 0, len(disk.Threads))
	for _, t := range disk.Threads {
		if !includeResolved && t.Status == "resolved" {
			continue
		}
		t.AuthorNormalize()
		out = append(out, t)
	}
	return out
}

func (t *CommentThread) AuthorNormalize() {
	if t.Location == nil {
		t.Location = map[string]any{}
	}
	if t.Status != "resolved" {
		t.Status = "open"
	}
	if t.ResolvedBy != nil {
		na := normalizePageAuthor(*t.ResolvedBy)
		t.ResolvedBy = &na
	}
	for i := range t.Messages {
		t.Messages[i].Author = normalizePageAuthor(t.Messages[i].Author)
		if ann := t.Messages[i].Annotation; ann != nil {
			if ann.Version <= 0 {
				ann.Version = 1
			}
			if ann.Space == nil {
				ann.Space = map[string]any{"kind": "page", "unit": "px"}
			}
			if ann.Frame == nil {
				w, h := 800, 600
				if ann.Picture != nil && ann.Picture.Width > 0 && ann.Picture.Height > 0 {
					w, h = ann.Picture.Width, ann.Picture.Height
				}
				ann.Frame = map[string]any{"x": 0, "y": 0, "w": w, "h": h}
			}
			if ann.Marks == nil {
				ann.Marks = []any{}
			}
			if ann.CapturedAt == "" {
				ann.CapturedAt = t.Messages[i].At
			}
		}
	}
}

type CommentCreateInput struct {
	Anchor     string         `json:"anchor"`
	Label      string         `json:"label"`
	Detail     string         `json:"detail,omitempty"`
	Location   map[string]any `json:"location,omitempty"`
	Text       string         `json:"text"`
	To         []string       `json:"to,omitempty"`
	Assignee   *string        `json:"assignee,omitempty"`
	Annotation map[string]any `json:"annotation,omitempty"`
}

func (c *CommentStore) storeAnnotationUnlocked(threadID, msgID string, raw map[string]any) *CommentAnnotation {
	if len(raw) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	ver := 1
	if v, ok := asInt(raw["version"]); ok && v > 0 {
		ver = v
	}
	space := raw["space"]
	if space == nil {
		space = map[string]any{"kind": "page", "unit": "px"}
	}
	frame := raw["frame"]
	marks := raw["marks"]
	if marks == nil {
		marks = []any{}
	}
	anchor, _ := raw["anchor"].(string)
	artVer, _ := raw["artifactVersion"].(string)
	capAt, _ := raw["capturedAt"].(string)
	if capAt == "" {
		capAt = now
	}

	var picMeta *AnnotationPicture
	var picAbsPath string

	var pngB64, thumbB64 string
	var picW, picH int
	if w, ok := asInt(raw["width"]); ok {
		picW = w
	}
	if h, ok := asInt(raw["height"]); ok {
		picH = h
	}
	if picObj, ok := raw["picture"].(map[string]any); ok {
		pngB64, _ = picObj["png"].(string)
		thumbB64, _ = picObj["thumb"].(string)
		if w, wok := asInt(picObj["width"]); wok {
			picW = w
		}
		if h, hok := asInt(picObj["height"]); hok {
			picH = h
		}
		if existingFile, fok := picObj["file"].(string); fok && pngB64 == "" && existingFile != "" {
			thumbFile, _ := picObj["thumb"].(string)
			picMeta = &AnnotationPicture{File: existingFile, Thumb: thumbFile, Width: picW, Height: picH}
			if abs, rerr := c.proj.ResolveJailed(path.Join("_comments", msgID, existingFile)); rerr == nil {
				picAbsPath = abs
			}
		}
	} else if picStr, ok := raw["picture"].(string); ok && picStr != "" {
		pngB64 = picStr
		thumbB64, _ = raw["thumb"].(string)
	}

	if pngB64 != "" {
		if dec, err := decodeBase64Payload(pngB64); err == nil && len(dec) > 0 {
			rel := path.Join("_comments", msgID, "marked.png")
			if abs, rerr := c.proj.ResolveJailed(rel); rerr == nil {
				if writeFileAtomic(abs, dec, 0o644) == nil {
					if picW <= 0 {
						picW = 800
					}
					if picH <= 0 {
						picH = 600
					}
					picMeta = &AnnotationPicture{
						File:   "marked.png",
						Width:  picW,
						Height: picH,
					}
					picAbsPath = abs
				}
			}
		}
	}
	if thumbB64 != "" && picMeta != nil {
		if dec, err := decodeBase64Payload(thumbB64); err == nil && len(dec) > 0 {
			rel := path.Join("_comments", msgID, "thumb.webp")
			if abs, rerr := c.proj.ResolveJailed(rel); rerr == nil {
				if writeFileAtomic(abs, dec, 0o644) == nil {
					picMeta.Thumb = "thumb.webp"
				}
			}
		}
	}
	if frame == nil {
		fw, fh := 800, 600
		if picW > 0 && picH > 0 {
			fw, fh = picW, picH
		}
		frame = map[string]any{"x": 0, "y": 0, "w": fw, "h": fh}
	}
	return &CommentAnnotation{
		Version:         ver,
		Space:           space,
		Frame:           frame,
		Anchor:          anchor,
		Marks:           marks,
		Targets:         raw["targets"],
		Picture:         picMeta,
		CapturedAt:      capAt,
		ArtifactVersion: artVer,
		PicturePath:     picAbsPath,
	}
}

func decodeBase64Payload(s string) ([]byte, error) {
	if idx := strings.Index(s, ";base64,"); idx >= 0 {
		s = s[idx+8:]
	}
	return base64.StdEncoding.DecodeString(strings.TrimSpace(s))
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	}
	return 0, false
}

func (c *CommentStore) Create(inp CommentCreateInput, author CommentAuthor) (CommentThread, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.TrimSpace(inp.Anchor) == "" {
		return CommentThread{}, newHTTPError(400, "invalid", "anchor is required.", nil)
	}
	disk := c.loadUnlocked()
	tid := "t_" + randomHex(6)
	mid := "m_" + randomHex(6)
	now := time.Now().UTC().Format(time.RFC3339)
	label := strings.TrimSpace(inp.Label)
	if label == "" {
		label = inp.Anchor
	}
	loc := inp.Location
	if loc == nil {
		loc = map[string]any{}
	}
	ann := c.storeAnnotationUnlocked(tid, mid, inp.Annotation)
	n := disk.NextN
	if n <= 0 {
		n = len(disk.Threads) + 1
	}
	disk.NextN = n + 1
	thread := CommentThread{
		ID:       tid,
		N:        n,
		Anchor:   inp.Anchor,
		Label:    label,
		Detail:   inp.Detail,
		Location: loc,
		Status:   "open",
		Messages: []CommentMessage{
			{
				ID:         mid,
				Author:     normalizePageAuthor(author),
				Text:       inp.Text,
				At:         now,
				To:         inp.To,
				Assignee:   inp.Assignee,
				Annotation: ann,
			},
		},
	}
	disk.Threads = append(disk.Threads, thread)
	if err := c.saveUnlocked(disk); err != nil {
		return CommentThread{}, err
	}
	return thread, nil
}

func (c *CommentStore) Reply(threadID, text string, author CommentAuthor, to []string, assignee *string, annotation map[string]any, resolve bool) (CommentThread, error) {
	return c.ReplyTo(threadID, text, author, to, assignee, annotation, resolve, nil)
}

// ReplyTo appends a reply that may target an earlier message of the same thread.
// A target that is empty or no longer exists is dropped rather than rejected.
func (c *CommentStore) ReplyTo(threadID, text string, author CommentAuthor, to []string, assignee *string, annotation map[string]any, resolve bool, replyTo *CommentReplyRef) (CommentThread, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	disk := c.loadUnlocked()
	idx := slices.IndexFunc(disk.Threads, func(t CommentThread) bool { return t.ID == threadID })
	if idx < 0 {
		return CommentThread{}, newHTTPError(404, "not_found", "Thread not found.", nil)
	}
	mid := "m_" + randomHex(6)
	ann := c.storeAnnotationUnlocked(threadID, mid, annotation)
	na := normalizePageAuthor(author)
	msg := CommentMessage{
		ID:         mid,
		Author:     na,
		Text:       text,
		At:         time.Now().UTC().Format(time.RFC3339),
		To:         to,
		Assignee:   assignee,
		Annotation: ann,
	}
	if replyTo != nil && strings.TrimSpace(replyTo.ID) != "" &&
		slices.ContainsFunc(disk.Threads[idx].Messages, func(m CommentMessage) bool { return m.ID == replyTo.ID }) {
		ex := []rune(strings.TrimSpace(replyTo.Excerpt))
		if len(ex) > 80 {
			ex = ex[:80]
		}
		msg.ReplyTo = &CommentReplyRef{ID: replyTo.ID, Author: strings.TrimSpace(replyTo.Author), Excerpt: string(ex)}
	}
	disk.Threads[idx].Messages = append(disk.Threads[idx].Messages, msg)
	if resolve {
		disk.Threads[idx].Status = "resolved"
		disk.Threads[idx].ResolvedBy = &na
	}
	if err := c.saveUnlocked(disk); err != nil {
		return CommentThread{}, err
	}
	disk.Threads[idx].AuthorNormalize()
	return disk.Threads[idx], nil
}

func (c *CommentStore) Edit(threadID, msgID, text string, to []string) (CommentThread, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	disk := c.loadUnlocked()
	idx := slices.IndexFunc(disk.Threads, func(t CommentThread) bool { return t.ID == threadID })
	if idx < 0 {
		return CommentThread{}, newHTTPError(404, "not_found", "Thread not found.", nil)
	}
	midx := slices.IndexFunc(disk.Threads[idx].Messages, func(m CommentMessage) bool { return m.ID == msgID })
	if midx < 0 {
		return CommentThread{}, newHTTPError(404, "not_found", "Message not found.", nil)
	}
	disk.Threads[idx].Messages[midx].Text = text
	disk.Threads[idx].Messages[midx].EditedAt = time.Now().UTC().Format(time.RFC3339)
	if to != nil {
		disk.Threads[idx].Messages[midx].To = to
	}
	if err := c.saveUnlocked(disk); err != nil {
		return CommentThread{}, err
	}
	disk.Threads[idx].AuthorNormalize()
	return disk.Threads[idx], nil
}

func (c *CommentStore) React(threadID, msgID, emoji string, author CommentAuthor, on bool) (CommentThread, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	disk := c.loadUnlocked()
	idx := slices.IndexFunc(disk.Threads, func(t CommentThread) bool { return t.ID == threadID })
	if idx < 0 {
		return CommentThread{}, newHTTPError(404, "not_found", "Thread not found.", nil)
	}
	midx := slices.IndexFunc(disk.Threads[idx].Messages, func(m CommentMessage) bool { return m.ID == msgID })
	if midx < 0 {
		return CommentThread{}, newHTTPError(404, "not_found", "Message not found.", nil)
	}
	na := normalizePageAuthor(author)
	reactions := disk.Threads[idx].Messages[midx].Reactions
	rIdx := slices.IndexFunc(reactions, func(r CommentReaction) bool { return r.Emoji == emoji })
	if on {
		if rIdx < 0 {
			reactions = append(reactions, CommentReaction{Emoji: emoji, Authors: []CommentAuthor{na}})
		} else if !slices.ContainsFunc(reactions[rIdx].Authors, func(a CommentAuthor) bool { return a.Name == na.Name && a.Kind == na.Kind }) {
			reactions[rIdx].Authors = append(reactions[rIdx].Authors, na)
		}
	} else if rIdx >= 0 {
		reactions[rIdx].Authors = slices.DeleteFunc(reactions[rIdx].Authors, func(a CommentAuthor) bool { return a.Name == na.Name && a.Kind == na.Kind })
		if len(reactions[rIdx].Authors) == 0 {
			reactions = slices.Delete(reactions, rIdx, rIdx+1)
		}
	}
	disk.Threads[idx].Messages[midx].Reactions = reactions
	if err := c.saveUnlocked(disk); err != nil {
		return CommentThread{}, err
	}
	disk.Threads[idx].AuthorNormalize()
	return disk.Threads[idx], nil
}

func (c *CommentStore) SetResolved(threadID string, resolved bool, author CommentAuthor) (CommentThread, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	disk := c.loadUnlocked()
	idx := slices.IndexFunc(disk.Threads, func(t CommentThread) bool { return t.ID == threadID })
	if idx < 0 {
		return CommentThread{}, newHTTPError(404, "not_found", "Thread not found.", nil)
	}
	na := normalizePageAuthor(author)
	if resolved {
		disk.Threads[idx].Status = "resolved"
		disk.Threads[idx].ResolvedBy = &na
	} else {
		disk.Threads[idx].Status = "open"
		disk.Threads[idx].ResolvedBy = nil
	}
	if err := c.saveUnlocked(disk); err != nil {
		return CommentThread{}, err
	}
	disk.Threads[idx].AuthorNormalize()
	return disk.Threads[idx], nil
}

func (c *CommentStore) Move(threadID, anchor string, loc map[string]any, expectedFrom string) (CommentThread, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	disk := c.loadUnlocked()
	idx := slices.IndexFunc(disk.Threads, func(t CommentThread) bool { return t.ID == threadID })
	if idx < 0 {
		return CommentThread{}, newHTTPError(404, "not_found", "Thread not found.", nil)
	}
	if expectedFrom != "" && disk.Threads[idx].Anchor != expectedFrom {
		return CommentThread{}, newHTTPError(409, "conflict", "Comment moved meanwhile.", nil)
	}
	disk.Threads[idx].Anchor = anchor
	if loc != nil {
		disk.Threads[idx].Location = loc
	}
	if err := c.saveUnlocked(disk); err != nil {
		return CommentThread{}, err
	}
	disk.Threads[idx].AuthorNormalize()
	return disk.Threads[idx], nil
}

func (c *CommentStore) Remove(threadID, msgID string) ([]CommentThread, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	disk := c.loadUnlocked()
	idx := slices.IndexFunc(disk.Threads, func(t CommentThread) bool { return t.ID == threadID })
	if idx < 0 {
		return disk.Threads, nil
	}
	if msgID == "" || len(disk.Threads[idx].Messages) <= 1 {
		disk.Threads = slices.Delete(disk.Threads, idx, idx+1)
	} else {
		disk.Threads[idx].Messages = slices.DeleteFunc(disk.Threads[idx].Messages, func(m CommentMessage) bool { return m.ID == msgID })
	}
	if err := c.saveUnlocked(disk); err != nil {
		return nil, err
	}
	for i := range disk.Threads {
		disk.Threads[i].AuthorNormalize()
	}
	return disk.Threads, nil
}

func (c *CommentStore) MarkDelivered(threadID string, status string) (CommentThread, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	disk := c.loadUnlocked()
	idx := slices.IndexFunc(disk.Threads, func(t CommentThread) bool { return t.ID == threadID })
	if idx < 0 {
		return CommentThread{}, newHTTPError(404, "not_found", "Thread not found.", nil)
	}
	disk.Threads[idx].Agent = &CommentAgentState{Status: status}
	if err := c.saveUnlocked(disk); err != nil {
		return CommentThread{}, err
	}
	disk.Threads[idx].AuthorNormalize()
	return disk.Threads[idx], nil
}

func (c *CommentStore) ReadPicture(threadID, msgID, file string) ([]byte, string, error) {
	if file != "marked.png" && file != "thumb.webp" {
		return nil, "", newHTTPError(404, "not_found", "No such comment asset.", nil)
	}
	if msgID == "" || strings.ContainsAny(threadID, "/\\.") || strings.ContainsAny(msgID, "/\\.") {
		return nil, "", newHTTPError(400, "invalid", "Invalid comment asset parameters.", nil)
	}
	for _, rel := range []string{
		path.Join("_comments", msgID, file),
		path.Join(".oa-comments", threadID, msgID, file),
	} {
		abs, err := c.proj.ResolveJailed(rel)
		if err != nil {
			continue
		}
		if raw, rerr := os.ReadFile(abs); rerr == nil {
			return raw, mimeOfPath(file), nil
		}
	}
	return nil, "", newHTTPError(404, "not_found", "No such comment asset.", nil)
}

func (c *CommentStore) PictureAbsPath(threadID, msgID string) string {
	if msgID == "" || strings.ContainsAny(msgID, "/\\.") {
		return ""
	}
	for _, rel := range []string{
		path.Join("_comments", msgID, "marked.png"),
		path.Join(".oa-comments", threadID, msgID, "marked.png"),
	} {
		if abs, err := c.proj.ResolveJailed(rel); err == nil {
			if st, serr := os.Stat(abs); serr == nil && st.Size() > 0 {
				return abs
			}
		}
	}
	return ""
}

// ---------- Lightweight Version History Store (`history/`) ----------

type HistoryAuthor struct {
	Kind string `json:"kind"` // "person" | "agent" | "system"
	ID   string `json:"id"`
	Name string `json:"name"`
}

type HistoryVersion struct {
	N            int                `json:"n"`
	First        string             `json:"first"`
	At           string             `json:"at"`
	Author       HistoryAuthor      `json:"author"`
	Changes      map[string]*string `json:"changes"`
	RestoredFrom int                `json:"restoredFrom,omitempty"`
	Note         string             `json:"note,omitempty"`
}

type historyDiskIndex struct {
	Format   int               `json:"format"`
	Next     int               `json:"next"`
	Base     map[string]string `json:"base"`
	Versions []HistoryVersion  `json:"versions"`
}

type HistoryStore struct {
	mu   sync.Mutex
	proj *ProjectStore
}

func NewHistoryStore(proj *ProjectStore) *HistoryStore {
	hs := &HistoryStore{proj: proj}
	hs.seedBaseIfEmpty()
	return hs
}

// seedBaseIfEmpty snapshots existing project/* files on disk before the first
// tracked mutation so restoring v1 never deletes untouched pre-existing slides/boards.
func (h *HistoryStore) seedBaseIfEmpty() {
	if h == nil || h.proj == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	idx := h.loadUnlocked()
	if len(idx.Versions) > 0 || len(idx.Base) > 0 {
		return
	}
	existing, err := h.proj.List()
	if err != nil || len(existing) == 0 {
		return
	}
	seeded := false
	for rel := range existing {
		if !strings.HasPrefix(rel, "project/") {
			continue
		}
		abs, rerr := h.proj.ResolveJailed(rel)
		if rerr != nil {
			continue
		}
		raw, ferr := os.ReadFile(abs)
		if ferr != nil {
			continue
		}
		if sha, oerr := h.putObjectUnlocked(raw); oerr == nil {
			idx.Base[rel] = sha
			seeded = true
		}
	}
	if seeded {
		_ = h.saveUnlocked(idx)
	}
}

func (h *HistoryStore) loadUnlocked() historyDiskIndex {
	abs, err := h.proj.ResolveJailed(path.Join("history", "index.json"))
	if err != nil {
		return historyDiskIndex{Format: 1, Next: 1, Base: map[string]string{}, Versions: []HistoryVersion{}}
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return historyDiskIndex{Format: 1, Next: 1, Base: map[string]string{}, Versions: []HistoryVersion{}}
	}
	var idx historyDiskIndex
	if json.Unmarshal(raw, &idx) != nil {
		return historyDiskIndex{Format: 1, Next: 1, Base: map[string]string{}, Versions: []HistoryVersion{}}
	}
	if idx.Base == nil {
		idx.Base = map[string]string{}
	}
	if idx.Next <= 0 {
		idx.Next = len(idx.Versions) + 1
	}
	return idx
}

func (h *HistoryStore) saveUnlocked(idx historyDiskIndex) error {
	abs, err := h.proj.ResolveJailed(path.Join("history", "index.json"))
	if err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(idx, "", "  ")
	return writeFileAtomic(abs, append(raw, '\n'), 0o644)
}

func (h *HistoryStore) putObjectUnlocked(data []byte) (string, error) {
	sha := sha256Hex(data)
	abs, err := h.proj.ResolveJailed(path.Join("history", "objects", sha))
	if err != nil {
		return "", err
	}
	if _, serr := os.Stat(abs); serr == nil {
		return sha, nil
	}
	if err := writeFileAtomic(abs, data, 0o644); err != nil {
		return "", err
	}
	return sha, nil
}

func (h *HistoryStore) RecordProjectFiles(paths []string, author HistoryAuthor, restoredFrom int) (int, bool) {
	if len(paths) == 0 {
		return 0, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	idx := h.loadUnlocked()
	head := h.stateAtUnlocked(idx, idx.Next)

	changes := map[string]*string{}
	for _, rel := range paths {
		abs, err := h.proj.ResolveJailed(rel)
		if err != nil {
			continue
		}
		raw, rerr := os.ReadFile(abs)
		if rerr != nil {
			if _, existed := head[rel]; existed {
				changes[rel] = nil
			}
			continue
		}
		sha, oerr := h.putObjectUnlocked(raw)
		if oerr != nil {
			continue
		}
		if head[rel] == sha {
			continue
		}
		s := sha
		changes[rel] = &s
	}
	if len(changes) == 0 {
		return 0, false
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)

	// Coalesce bursts within 30s from same author unless restored or noted.
	if restoredFrom == 0 && len(idx.Versions) > 0 {
		last := &idx.Versions[len(idx.Versions)-1]
		if last.RestoredFrom == 0 && last.Note == "" && last.Author.Kind == author.Kind && last.Author.ID == author.ID {
			if lastAt, perr := time.Parse(time.RFC3339, last.At); perr == nil && now.Sub(lastAt) <= 30*time.Second {
				maps.Copy(last.Changes, changes)
				last.At = nowStr
				_ = h.saveUnlocked(idx)
				return last.N, true
			}
		}
	}

	n := idx.Next
	idx.Next = n + 1
	idx.Versions = append(idx.Versions, HistoryVersion{
		N:            n,
		First:        nowStr,
		At:           nowStr,
		Author:       author,
		Changes:      changes,
		RestoredFrom: restoredFrom,
	})
	_ = h.saveUnlocked(idx)
	return n, true
}

func (h *HistoryStore) stateAtUnlocked(idx historyDiskIndex, targetN int) map[string]string {
	st := maps.Clone(idx.Base)
	for _, v := range idx.Versions {
		if v.N > targetN {
			break
		}
		for p, sha := range v.Changes {
			if sha == nil {
				delete(st, p)
			} else {
				st[p] = *sha
			}
		}
	}
	return st
}

func (h *HistoryStore) List() map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	idx := h.loadUnlocked()
	out := make([]map[string]any, 0, len(idx.Versions))
	for i := len(idx.Versions) - 1; i >= 0; i-- {
		v := idx.Versions[i]
		files := make([]map[string]any, 0, len(v.Changes))
		for p, sha := range v.Changes {
			action := "modified"
			if sha == nil {
				action = "deleted"
			}
			files = append(files, map[string]any{"path": p, "action": action})
		}
		sort.Slice(files, func(a, b int) bool { return files[a]["path"].(string) < files[b]["path"].(string) })
		entry := map[string]any{
			"n":      v.N,
			"first":  v.First,
			"at":     v.At,
			"author": v.Author,
			"files":  files,
		}
		if v.RestoredFrom > 0 {
			entry["restoredFrom"] = v.RestoredFrom
		}
		if v.Note != "" {
			entry["note"] = v.Note
		}
		out = append(out, entry)
	}
	return map[string]any{
		"versions": out,
		"notices":  []any{},
	}
}

func (h *HistoryStore) FilesAt(n int) map[string]FileHashEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	idx := h.loadUnlocked()
	st := h.stateAtUnlocked(idx, n)
	out := make(map[string]FileHashEntry, len(st))
	for p, sha := range st {
		var sz int64
		if abs, err := h.proj.ResolveJailed(path.Join("history", "objects", sha)); err == nil {
			if info, serr := os.Stat(abs); serr == nil {
				sz = info.Size()
			}
		}
		out[p] = FileHashEntry{SHA256: sha, Size: sz}
	}
	return out
}

func (h *HistoryStore) FileAt(n int, relPath string) ([]byte, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	idx := h.loadUnlocked()
	st := h.stateAtUnlocked(idx, n)
	sha, ok := st[relPath]
	if !ok {
		return nil, "", newHTTPError(404, "not_found", "File not in version.", nil)
	}
	abs, err := h.proj.ResolveJailed(path.Join("history", "objects", sha))
	if err != nil {
		return nil, "", err
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return nil, "", newHTTPError(404, "not_found", "Version object missing.", nil)
	}
	return raw, sha, nil
}

func (h *HistoryStore) SetNote(n int, note string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	idx := h.loadUnlocked()
	for i := range idx.Versions {
		if idx.Versions[i].N == n {
			idx.Versions[i].Note = strings.TrimSpace(note)
			return h.saveUnlocked(idx)
		}
	}
	return newHTTPError(404, "not_found", "Version not found.", nil)
}

func (h *HistoryStore) Restore(n int, filterPaths []string, author HistoryAuthor) (int, map[string]*string, error) {
	h.mu.Lock()
	idx := h.loadUnlocked()
	hasSeededBase := len(idx.Base) > 0
	targetState := h.stateAtUnlocked(idx, n)
	currentState := h.stateAtUnlocked(idx, idx.Next)
	h.mu.Unlock()

	allowed := map[string]bool{}
	for _, p := range filterPaths {
		allowed[p] = true
	}
	useFilter := len(allowed) > 0

	changes := map[string]*string{}
	var touched []string
	allKeys := map[string]bool{}
	for k := range targetState {
		allKeys[k] = true
	}
	for k := range currentState {
		allKeys[k] = true
	}
	for rel := range allKeys {
		if useFilter && !allowed[rel] {
			continue
		}
		if !strings.HasPrefix(rel, "project/") {
			continue
		}
		targetSha, existsInTarget := targetState[rel]
		abs, err := h.proj.ResolveJailed(rel)
		if err != nil {
			continue
		}
		if !existsInTarget {
			// Never delete untracked sibling files in legacy unseeded histories.
			if !hasSeededBase {
				continue
			}
			_ = os.Remove(abs)
			changes[rel] = nil
			touched = append(touched, rel)
			continue
		}
		objAbs, err := h.proj.ResolveJailed(path.Join("history", "objects", targetSha))
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(objAbs)
		if err != nil {
			continue
		}
		if err := writeFileAtomic(abs, raw, 0o644); err != nil {
			return 0, nil, err
		}
		s := targetSha
		changes[rel] = &s
		touched = append(touched, rel)
	}
	newN, _ := h.RecordProjectFiles(touched, author, n)
	return newN, changes, nil
}

// ---------- Sheet Workbook Host Aliases (`sheetscore`) ----------

// SheetViewer aliases sheetscore.Viewer for source compatibility across oabridge callers.
type SheetViewer = sheetscore.Viewer

// SheetHost aliases sheetscore.Host (100% pure-Go .xlsx & formula engine).
type SheetHost = sheetscore.Host

// ---------- Media Type Helpers ----------

var knownMimeByExt = map[string]string{
	".html":  "text/html; charset=utf-8",
	".htm":   "text/html; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".json":  "application/json; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".gif":   "image/gif",
	".webp":  "image/webp",
	".avif":  "image/avif",
	".ico":   "image/x-icon",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".ttf":   "font/ttf",
	".otf":   "font/otf",
	".wasm":  "application/wasm",
	".mp4":   "video/mp4",
	".webm":  "video/webm",
	".mp3":   "audio/mpeg",
	".wav":   "audio/wav",
	".pdf":   "application/pdf",
	".txt":   "text/plain; charset=utf-8",
	".md":    "text/markdown; charset=utf-8",
	".csv":   "text/csv; charset=utf-8",
	".xlsx":  "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".docx":  "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".pptx":  "application/vnd.openxmlformats-officedocument.presentationml.presentation",
}

func mimeOfPath(p string) string {
	ext := strings.ToLower(filepath.Ext(p))
	if mt, ok := knownMimeByExt[ext]; ok {
		return mt
	}
	if mt := mime.TypeByExtension(ext); mt != "" {
		return mt
	}
	return "application/octet-stream"
}

func extensionForContentType(ct string) string {
	base := strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	switch base {
	case "image/png":
		return "png"
	case "image/jpeg":
		return "jpg"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	case "image/svg+xml":
		return "svg"
	case "font/woff2":
		return "woff2"
	case "font/woff":
		return "woff"
	case "font/ttf":
		return "ttf"
	case "font/otf":
		return "otf"
	case "video/mp4":
		return "mp4"
	case "video/webm":
		return "webm"
	case "application/pdf":
		return "pdf"
	default:
		return "bin"
	}
}
