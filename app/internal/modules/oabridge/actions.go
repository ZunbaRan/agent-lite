package oabridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// CheckResult summarizes project validation findings for an artifact folder.
type CheckResult struct {
	Problems int            `json:"problems"`
	Findings []CheckFinding `json:"findings"`
}

// Check validates an artifact folder (`design`, `design-system`, `slides`, `sheets`, `whiteboard`, `verify`).
func (s *Server) Check(root string) (CheckResult, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return CheckResult{}, err
	}
	artType := DetectType(absRoot)
	if artType == "" {
		return CheckResult{}, fmt.Errorf("no studio artifact marker found in %s", absRoot)
	}
	cores, err := getCoresVM()
	if err != nil {
		return CheckResult{}, err
	}
	proj := NewProjectStore(absRoot)

	if artType == TypeSheets {
		var findings []CheckFinding
		metaAbs, _ := proj.ResolveJailed(path.Join("sheet", "sheet.json"))
		if raw, rerr := os.ReadFile(metaAbs); rerr != nil {
			findings = append(findings, CheckFinding{File: "sheet/sheet.json", Level: "error", Message: "Missing sheet/sheet.json."})
		} else {
			var m SheetMeta
			if json.Unmarshal(raw, &m) != nil || m.ID == "" {
				findings = append(findings, CheckFinding{File: "sheet/sheet.json", Level: "error", Message: "sheet/sheet.json must contain a valid UUID id."})
			}
		}
		editsAbs, _ := proj.ResolveJailed(path.Join("sheet", "edits.jsonl"))
		if raw, rerr := os.ReadFile(editsAbs); rerr == nil {
			rev := 0
			for idx, line := range strings.Split(string(raw), "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				var e StoredEdit
				if json.Unmarshal([]byte(line), &e) != nil || e.Revision != rev+1 {
					findings = append(findings, CheckFinding{
						File:    "sheet/edits.jsonl",
						Level:   "error",
						Line:    idx + 1,
						Message: fmt.Sprintf("Corrupt edit at line %d.", idx+1),
					})
					break
				}
				rev++
			}
		}
		return summarizeFindings(findings), nil
	}

	var files map[string]string
	var allPaths []string
	if artType == TypeWhiteboard {
		db := NewDbStore(proj)
		files = db.ReadAllText()
	} else {
		var rerr error
		files, allPaths, rerr = proj.ReadTextFiles()
		if rerr != nil {
			return CheckResult{}, rerr
		}
	}
	findings, err := cores.CheckProject(artType, files, proj.ListBlobIDs(), allPaths)
	if err != nil {
		return CheckResult{}, err
	}
	return summarizeFindings(findings), nil
}

func summarizeFindings(findings []CheckFinding) CheckResult {
	if findings == nil {
		findings = []CheckFinding{}
	}
	problems := 0
	for _, f := range findings {
		if f.Level == "error" {
			problems++
		}
	}
	return CheckResult{
		Problems: problems,
		Findings: findings,
	}
}

// GenerateDesignSystem compiles `tokens.json` -> `tokens.css`, `manifest.json`,
// `api/*.md` cards, and updates `README.md` usage blocks for a `design-system` folder.
func (s *Server) GenerateDesignSystem(root string) ([]string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if DetectType(absRoot) != TypeDesignSystem {
		return nil, fmt.Errorf("%s is not a design-system artifact", absRoot)
	}
	cores, err := getCoresVM()
	if err != nil {
		return nil, err
	}
	proj := NewProjectStore(absRoot)
	files, _, err := proj.ReadTextFiles()
	if err != nil {
		return nil, err
	}
	generated, err := cores.GenerateDesignSystem(files, filepath.Base(absRoot))
	if err != nil {
		return nil, err
	}
	var written []string
	keys := make([]string, 0, len(generated))
	for k := range generated {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, relInner := range keys {
		contentPtr := generated[relInner]
		fullRel := path.Join("project", relInner)
		abs, rerr := proj.ResolveJailed(fullRel)
		if rerr != nil {
			continue
		}
		if contentPtr == nil {
			_ = os.Remove(abs)
			continue
		}
		if werr := writeFileAtomic(abs, []byte(*contentPtr), 0o644); werr != nil {
			return nil, werr
		}
		written = append(written, fullRel)
	}
	s.NotifyExternalChange(absRoot)
	return written, nil
}

// UploadFile stores a local file into `<root>/_blobs/` and returns its `/_blob/<32-hex>` URL.
// For `design-system`, if `group` is non-empty, it also registers the upload in `project/design-system.json`.
func (s *Server) UploadFile(root, filePath, group string) (map[string]any, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(filePath) == "" {
		return nil, errors.New("file path is required")
	}
	absFile, err := filepath.Abs(filePath)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(absFile)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", absFile, err)
	}
	proj := NewProjectStore(absRoot)
	blob, err := proj.PutBlob(data, mimeOfPath(absFile))
	if err != nil {
		return nil, err
	}
	baseName := filepath.Base(absFile)
	if DetectType(absRoot) == TypeDesignSystem && strings.TrimSpace(group) != "" {
		_ = registerDesignSystemUpload(proj, strings.TrimSpace(group), baseName, blob)
		s.NotifyExternalChange(absRoot)
	}
	return map[string]any{
		"id":          blob.ID,
		"url":         BlobPrefix + blob.ID,
		"contentType": blob.ContentType,
		"size":        blob.Size,
		"name":        baseName,
	}, nil
}

func registerDesignSystemUpload(proj *ProjectStore, group, fileName string, blob StoredBlob) error {
	raw, _, err := proj.Read("project/design-system.json")
	if err != nil {
		return err
	}
	var idx map[string]any
	if err := json.Unmarshal(raw, &idx); err != nil {
		return err
	}
	groups, _ := idx["groups"].([]any)
	hasGroup := false
	for _, g := range groups {
		if gs, _ := g.(string); gs == group {
			hasGroup = true
			break
		}
	}
	if !hasGroup {
		groups = append(groups, group)
		idx["groups"] = groups
	}
	assetGroups, _ := idx["assetGroups"].(map[string]any)
	if assetGroups == nil {
		assetGroups = map[string]any{}
	}
	grpObj, _ := assetGroups[group].(map[string]any)
	if grpObj == nil {
		grpObj = map[string]any{"name": group, "tile": "m", "order": []any{}, "files": map[string]any{}}
	}
	filesMap, _ := grpObj["files"].(map[string]any)
	if filesMap == nil {
		filesMap = map[string]any{}
	}
	filesMap[fileName] = map[string]any{
		"name":        fileName,
		"blob":        blob.ID,
		"contentType": blob.ContentType,
		"size":        blob.Size,
	}
	grpObj["files"] = filesMap
	orderArr, _ := grpObj["order"].([]any)
	hasInOrder := false
	for _, o := range orderArr {
		if os, _ := o.(string); os == fileName {
			hasInOrder = true
			break
		}
	}
	if !hasInOrder {
		orderArr = append(orderArr, fileName)
		grpObj["order"] = orderArr
	}
	assetGroups[group] = grpObj
	idx["assetGroups"] = assetGroups

	out, _ := json.MarshalIndent(idx, "", "  ")
	abs, err := proj.ResolveJailed("project/design-system.json")
	if err != nil {
		return err
	}
	return writeFileAtomic(abs, append(out, '\n'), 0o644)
}

// WriteProjectFiles writes or deletes multiple `project/...` files atomically and broadcasts live updates.
func (s *Server) WriteProjectFiles(root string, files map[string]*string) (map[string]*string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	proj := NewProjectStore(absRoot)
	batch := make(map[string]json.RawMessage, len(files))
	for k, v := range files {
		rel := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(k)), "/")
		if !strings.HasPrefix(rel, "project/") {
			rel = "project/" + rel
		}
		if v == nil {
			batch[rel] = json.RawMessage("null")
		} else {
			b, _ := json.Marshal(PublishFileInput{Content: v})
			batch[rel] = b
		}
	}
	hashes, err := proj.Publish(batch)
	if err != nil {
		return nil, err
	}
	s.NotifyExternalChange(absRoot)
	return hashes, nil
}

func (s *Server) ensureOpenForAction(root string) (*OpenArtifact, error) {
	if art, ok := s.GetByRoot(root); ok {
		return art, nil
	}
	if _, err := s.Open(OpenRequest{Root: root}); err != nil {
		return nil, err
	}
	art, ok := s.GetByRoot(root)
	if !ok {
		return nil, fmt.Errorf("failed opening artifact at %s", root)
	}
	return art, nil
}

// AgentDBRead reads one document or lists a collection in a `whiteboard` artifact.
func (s *Server) AgentDBRead(root, docOrCollection string) (any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.DB == nil {
		return nil, fmt.Errorf("%s is not a db-backed artifact", root)
	}
	p := strings.Trim(strings.TrimSpace(docOrCollection), "/")
	if p == "" {
		return art.DB.ReadAllText(), nil
	}
	if strings.Contains(p, "/") {
		return art.DB.Get(p)
	}
	_, _, docs, err := art.DB.List(p)
	return docs, err
}

// AgentDBWrite writes documents in a `whiteboard` artifact and broadcasts live `db` events to open pages.
func (s *Server) AgentDBWrite(root string, writes []DbWriteOp) (map[string]any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.DB == nil {
		return nil, fmt.Errorf("%s is not a db-backed artifact", root)
	}
	epoch, seq, changes, docs, err := art.DB.Write(writes)
	if err != nil {
		return nil, err
	}
	art.mu.Lock()
	art.lastDB = art.DB.ReadAllText()
	art.Title = ReadIndexTitle(art.Root, art.Type)
	art.mu.Unlock()
	if len(changes) > 0 {
		s.emit(art, "db", map[string]any{
			"changes": changes,
			"author":  "agent",
			"epoch":   epoch,
			"seq":     seq,
		}, "")
	}
	return map[string]any{
		"epoch":     epoch,
		"seq":       seq,
		"documents": docs,
	}, nil
}

// AgentSheetRead reads sheets/cells/formulas from a `sheets` workbook.
func (s *Server) AgentSheetRead(root string, payload any, atRev *int) (map[string]any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.Sheet == nil {
		return nil, fmt.Errorf("%s is not a sheets artifact", root)
	}
	return art.Sheet.AgentRead(payload, atRev)
}

// AgentSheetUpdate applies structured edits (`writeCells`, `addSheet`, `formatCells`, `addChart`, etc.) to a `sheets` workbook.
func (s *Server) AgentSheetUpdate(root string, payload map[string]any) (map[string]any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.Sheet == nil {
		return nil, fmt.Errorf("%s is not a sheets artifact", root)
	}
	return art.Sheet.AgentUpdate(payload)
}

// AgentSheetExport exports a `sheets` workbook to `.xlsx` or `.csv`.
func (s *Server) AgentSheetExport(root, format, sheetName, outFile string) (string, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return "", err
	}
	if art.Sheet == nil {
		return "", fmt.Errorf("%s is not a sheets artifact", root)
	}
	return art.Sheet.AgentExport(format, sheetName, outFile)
}

// AgentCommentsRead lists comment threads on an artifact.
func (s *Server) AgentCommentsRead(root string, includeResolved bool) ([]CommentThread, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	return art.Comments.List(includeResolved), nil
}

// AgentCommentsReply posts an Agent reply on a comment thread (optionally resolving it) and broadcasts live to open pages.
func (s *Server) AgentCommentsReply(root, threadID, text string, resolve bool) (CommentThread, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return CommentThread{}, err
	}
	t, err := art.Comments.Reply(threadID, text, CommentAuthor{Kind: "agent", Name: "Agent Lite"}, nil, nil, nil, resolve)
	if err != nil {
		return CommentThread{}, err
	}
	s.syncCommentsCacheAndBroadcast(art)
	return t, nil
}

// AgentCommentsResolve resolves or reopens a comment thread as Agent.
func (s *Server) AgentCommentsResolve(root, threadID string, resolved bool) (CommentThread, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return CommentThread{}, err
	}
	t, err := art.Comments.SetResolved(threadID, resolved, CommentAuthor{Kind: "agent", Name: "Agent Lite"})
	if err != nil {
		return CommentThread{}, err
	}
	s.syncCommentsCacheAndBroadcast(art)
	return t, nil
}
