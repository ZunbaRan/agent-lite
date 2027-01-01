package oabridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	"agentlite/internal/lanhub"
	"agentlite/internal/modules/oabridge/canvascore"
	"agentlite/internal/modules/oabridge/designcore"
	"agentlite/internal/modules/oabridge/docscore"
	"agentlite/internal/modules/oabridge/dscore"
	"agentlite/internal/modules/oabridge/sheetscore"
	"agentlite/internal/modules/oabridge/slidescore"
	"agentlite/internal/modules/oabridge/wbcore"
)

func targetForStudioPath(artType, rel string) (targetKey, targetLabel string) {
	clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
	base := path.Base(clean)
	lowerBase := strings.ToLower(base)
	short := strings.TrimPrefix(clean, "project/")
	switch {
	case artType == TypeDocs && strings.HasPrefix(short, "pages/") && strings.HasSuffix(lowerBase, ".md"):
		tabID := strings.TrimSuffix(base, path.Ext(base))
		return "tab:" + tabID, tabID
	case artType == TypeDesign && (strings.HasSuffix(lowerBase, ".dc.html") || (strings.HasSuffix(lowerBase, ".html") && lowerBase != "index.html")):
		return "board:" + base, base
	case strings.HasSuffix(lowerBase, ".dc.html"):
		return "board:" + base, base
	case artType == TypeSlides && strings.HasSuffix(lowerBase, ".html") && lowerBase != "index.html":
		return "slide:" + strings.TrimSuffix(base, ".html"), base
	case artType == TypeVerify && strings.HasSuffix(lowerBase, "verify.json"):
		return "verify-pane:0", "verify.json"
	default:
		return "", short
	}
}

// EmitAgentTrajectory broadcasts a live AI Agent cursor movement & action badge
// to all open desktop WebViews and LAN collaborator browsers viewing this artifact.
func (a *OpenArtifact) EmitAgentTrajectory(actionKind, targetKey, targetLabel, summary, phase string) {
	a.EmitAgentTrajectoryAs("agent:host", "✦ Agent Lite", "创建者", actionKind, targetKey, targetLabel, summary, phase, 0, 0)
}

// EmitAgentTrajectoryAs broadcasts a live AI Agent cursor movement & action badge
// attributed to either the host Agent Lite or a LAN collaborator's personal Agent.
func (a *OpenArtifact) EmitAgentTrajectoryAs(actorID, actorName, ownerName, actionKind, targetKey, targetLabel, summary, phase string, nx, ny float64) {
	if a == nil || a.Collab == nil {
		return
	}
	seq := atomic.AddUint64(&a.trajSeq, 1)
	if nx <= 0 && ny <= 0 {
		// Deterministic multi-stop workspace coordinates so consecutive Agent actions
		// visibly glide across the canvas with a smooth comet trail even when no DOM anchor matches.
		waypoints := [][2]float64{
			{0.34, 0.32},
			{0.62, 0.36},
			{0.54, 0.62},
			{0.30, 0.58},
			{0.48, 0.44},
			{0.68, 0.52},
		}
		wp := waypoints[int((seq-1)%uint64(len(waypoints)))]
		nx, ny = wp[0], wp[1]
	}
	a.Collab.EmitAgentActivity(lanhub.AgentTrajectoryEvent{
		ActorID:     actorID,
		ActorName:   actorName,
		OwnerName:   ownerName,
		Color:       lanhub.AgentAccentColor,
		ActionKind:  actionKind,
		TargetKey:   targetKey,
		TargetLabel: targetLabel,
		Summary:     summary,
		NormX:       nx,
		NormY:       ny,
		Phase:       phase,
	})
}

// CheckResult summarizes project validation findings for an artifact folder.
type CheckResult struct {
	Problems int            `json:"problems"`
	Findings []CheckFinding `json:"findings"`
}

// Check validates an artifact folder (`docs`, `design`, `design-system`, `slides`, `sheets`, `whiteboard`, `verify`)
// using 100% pure-Go self-owned subpackage validators.
func (s *Server) Check(root string) (CheckResult, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return CheckResult{}, err
	}
	artType := DetectType(absRoot)
	if artType == "" {
		return CheckResult{}, fmt.Errorf("no studio artifact marker found in %s", absRoot)
	}
	proj := NewProjectStore(absRoot)
	var findings []CheckFinding

	switch artType {
	case TypeDocs:
		for _, f := range docscore.Check(absRoot) {
			findings = append(findings, CheckFinding{File: f.File, Level: f.Level, Message: f.Message, Line: f.Line})
		}
		res := summarizeFindings(findings)
		if art, ok := s.GetByRoot(absRoot); ok {
			art.EmitAgentTrajectory("check", "", art.Title, fmt.Sprintf("完成云文档校验（%d 项错误）", res.Problems), "done")
		}
		return res, nil

	case TypeSheets:
		for _, f := range sheetscore.Check(absRoot) {
			findings = append(findings, CheckFinding{File: f.File, Level: f.Level, Message: f.Message, Line: f.Line})
		}
		res := summarizeFindings(findings)
		if art, ok := s.GetByRoot(absRoot); ok {
			art.EmitAgentTrajectory("check", "", "workbook.xlsx", fmt.Sprintf("完成表格校验（%d 项错误）", res.Problems), "done")
		}
		return res, nil

	case TypeWhiteboard:
		db := NewDbStore(proj)
		for _, f := range wbcore.Check(db.ReadAllText()) {
			findings = append(findings, CheckFinding{File: f.File, Level: f.Level, Message: f.Message, Line: f.Line})
		}

	case TypeCanvas:
		db := NewCanvasDbStore(proj)
		for _, f := range canvascore.Check(db.ReadAllText()) {
			findings = append(findings, CheckFinding{File: f.File, Level: f.Level, Message: f.Message, Line: f.Line})
		}

	case TypeDesign:
		files, allPaths, rerr := proj.ReadTextFiles()
		if rerr != nil {
			return CheckResult{}, rerr
		}
		for _, f := range designcore.Check(files, proj.ListBlobIDs(), allPaths) {
			findings = append(findings, CheckFinding{File: f.File, Level: f.Level, Message: f.Message, Line: f.Line})
		}

	case TypeSlides:
		files, allPaths, rerr := proj.ReadTextFiles()
		if rerr != nil {
			return CheckResult{}, rerr
		}
		for _, f := range slidescore.Check(files, proj.ListBlobIDs(), allPaths) {
			findings = append(findings, CheckFinding{File: f.File, Level: f.Level, Message: f.Message, Line: f.Line})
		}

	case TypeDesignSystem:
		files, allPaths, rerr := proj.ReadTextFiles()
		if rerr != nil {
			return CheckResult{}, rerr
		}
		for _, f := range dscore.Check(files, proj.ListBlobIDs(), allPaths) {
			findings = append(findings, CheckFinding{File: f.File, Level: f.Level, Message: f.Message, Line: f.Line})
		}

	case TypeVerify:
		files, _, rerr := proj.ReadTextFiles()
		if rerr != nil {
			return CheckResult{}, rerr
		}
		findings = checkVerifyProject(files)
	}

	res := summarizeFindings(findings)
	if art, ok := s.GetByRoot(absRoot); ok {
		art.EmitAgentTrajectory("check", "", art.Title, fmt.Sprintf("完成产物校验（%d 项错误）", res.Problems), "done")
	}
	return res, nil
}

func checkVerifyProject(files map[string]string) []CheckFinding {
	raw, ok := files["verify.json"]
	if !ok {
		raw, ok = files["project/verify.json"]
	}
	if !ok {
		return []CheckFinding{{File: "project/verify.json", Level: "error", Message: "Missing project/verify.json."}}
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || doc == nil {
		msg := "project/verify.json must be a valid JSON object."
		if err != nil {
			msg = "project/verify.json is not valid JSON: " + err.Error()
		}
		return []CheckFinding{{File: "project/verify.json", Level: "error", Message: msg}}
	}
	return nil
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
// `api/*.md` cards, and updates `README.md` usage blocks for a `design-system` folder
// using the pure-Go `dscore.CompileDesignSystem` compiler.
func (s *Server) GenerateDesignSystem(root string) ([]string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if DetectType(absRoot) != TypeDesignSystem {
		return nil, fmt.Errorf("%s is not a design-system artifact", absRoot)
	}
	proj := NewProjectStore(absRoot)
	files, _, err := proj.ReadTextFiles()
	if err != nil {
		return nil, err
	}
	generated, err := dscore.CompileDesignSystem(files, filepath.Base(absRoot))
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
		cleanInner := strings.TrimPrefix(filepath.ToSlash(relInner), "project/")
		fullRel := path.Join("project", cleanInner)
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
	if art, ok := s.GetByRoot(absRoot); ok {
		art.MarkAgentDiskTouch()
		art.EmitAgentTrajectory("generate_ds", "", "tokens.css", fmt.Sprintf("编译生成设计规范（%d 个文件）", len(written)), "done")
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
		if art, ok := s.GetByRoot(absRoot); ok {
			art.MarkAgentDiskTouch()
		}
		s.NotifyExternalChange(absRoot)
	}
	if art, ok := s.GetByRoot(absRoot); ok {
		art.EmitAgentTrajectory("upload", "", baseName, "上传了素材 "+baseName, "done")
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
	if art, ok := s.GetByRoot(absRoot); ok {
		art.MarkAgentDiskTouch()
		keys := make([]string, 0, len(hashes))
		for k := range hashes {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		emitted := 0
		for i, rel := range keys {
			if strings.HasSuffix(rel, "/canvas.json") || strings.HasSuffix(rel, "/deck.json") {
				if len(keys) > 1 {
					continue
				}
			}
			tKey, tLabel := targetForStudioPath(art.Type, rel)
			phase := "move"
			if i == len(keys)-1 || emitted == 2 {
				phase = "done"
			}
			verb := "更新了 "
			if hashes[rel] == nil {
				verb = "移除了 "
			}
			art.EmitAgentTrajectory("write_files", tKey, tLabel, verb+tLabel, phase)
			emitted++
			if emitted >= 3 {
				break
			}
		}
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
		emitted := 0
		for i, wop := range writes {
			p := strings.Trim(wop.Path, "/")
			if strings.HasPrefix(p, "elements/") {
				elID := strings.TrimPrefix(p, "elements/")
				label := elID
				if wop.Data != nil {
					if txt, _ := wop.Data["text"].(string); strings.TrimSpace(txt) != "" {
						r := []rune(strings.TrimSpace(txt))
						if len(r) > 14 {
							r = append(r[:14], '…')
						}
						label = string(r)
					}
				}
				phase := "move"
				if i == len(writes)-1 || emitted == 2 {
					phase = "done"
				}
				verb := "绘制白板节点「" + label + "」"
				if wop.Op == "delete" {
					verb = "移除白板节点 " + elID
				}
				art.EmitAgentTrajectory("db_write", "node:"+elID, label, verb, phase)
				emitted++
				if emitted >= 3 {
					break
				}
			}
		}
		if emitted == 0 {
			art.EmitAgentTrajectory("db_write", "", art.Title, fmt.Sprintf("更新了 %d 处白板图元", len(changes)), "done")
		}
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
	res, err := art.Sheet.AgentUpdate(payload)
	if err != nil {
		return nil, err
	}
	summary := "更新了电子表格数据与公式"
	if edits, ok := payload["edits"].([]any); ok && len(edits) > 0 {
		if first, ok := edits[0].(map[string]any); ok {
			kind, _ := first["kind"].(string)
			sh, _ := first["sheet"].(string)
			tl, _ := first["topLeft"].(string)
			switch kind {
			case "writeCells":
				if sh != "" && tl != "" {
					summary = fmt.Sprintf("写入表格 %s!%s 数据与公式", sh, tl)
				} else if tl != "" {
					summary = fmt.Sprintf("写入单元格 %s 数据与公式", tl)
				}
			case "addChart":
				summary = "在表格中生成了数据图表"
			case "formatCells":
				summary = "调整了表格单元格样式与数字格式"
			case "addSheet":
				if name, _ := first["name"].(string); name != "" {
					summary = "新建工作表「" + name + "」"
				}
			}
		}
	}
	art.EmitAgentTrajectory("sheet_update", "", art.Sheet.Title(), summary, "done")
	return res, nil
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
	msg := fmt.Sprintf("回复了批注 #%d", t.N)
	if resolve {
		msg = fmt.Sprintf("回复并解决了批注 #%d", t.N)
	}
	art.EmitAgentTrajectory("comment_reply", "comment:"+strconv.Itoa(t.N), fmt.Sprintf("#%d %s", t.N, t.Label), msg, "done")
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
	verb := "标记解决批注 #" + strconv.Itoa(t.N)
	if !resolved {
		verb = "重新打开批注 #" + strconv.Itoa(t.N)
	}
	art.EmitAgentTrajectory("comment_resolve", "comment:"+strconv.Itoa(t.N), fmt.Sprintf("#%d", t.N), verb, "done")
	return t, nil
}

// AgentDocRead returns the full live DocState (tabs, Markdown content, outline, stats, and Track-Changes suggestions) for a `docs` artifact.
func (s *Server) AgentDocRead(root string) (any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.Doc == nil {
		return nil, fmt.Errorf("%s is not a docs artifact", root)
	}
	return art.Doc.ReadState()
}

// AgentDocWriteResult wraps DocState with lock-protection metadata returned when
// AI writes to a Studio Docs tab through lock-aware safe rewrite.
type AgentDocWriteResult struct {
	docscore.DocState
	SkippedLocked int      `json:"skippedLocked"`
	SkippedBlocks []string `json:"skippedBlocks,omitempty"`
	Notice        string   `json:"notice,omitempty"`
}

// AgentDocWrite creates or updates a Markdown sub-document tab in a `docs` artifact
// through lock-aware safe rewrite (preserving all `<!-- al:lock -->` locked blocks),
// returning skipped-lock metadata and broadcasting live updates + Agent trajectory.
func (s *Server) AgentDocWrite(root, tabID, tabTitle, markdown string) (any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.Doc == nil {
		return nil, fmt.Errorf("%s is not a docs artifact", root)
	}
	state, skippedCount, skippedTitles, err := art.Doc.WriteTabSafe(tabID, tabTitle, markdown, "✦ Agent Lite")
	if err != nil {
		return nil, err
	}
	art.MarkAgentDiskTouch()
	nextListing, _ := art.Proj.List()
	art.mu.Lock()
	art.lastFiles = nextListing
	art.Title = ReadIndexTitle(art.Root, art.Type)
	art.mu.Unlock()

	resolvedID := strings.TrimSpace(tabID)
	resolvedTitle := strings.TrimSpace(tabTitle)
	for _, tab := range state.Tabs {
		if (resolvedID != "" && tab.ID == resolvedID) || (resolvedTitle != "" && tab.Title == resolvedTitle) {
			resolvedID = tab.ID
			resolvedTitle = tab.Title
			break
		}
	}
	if resolvedTitle == "" && len(state.Tabs) > 0 {
		last := state.Tabs[len(state.Tabs)-1]
		if resolvedID == "" {
			resolvedID = last.ID
		}
		resolvedTitle = last.Title
	}
	if resolvedTitle == "" {
		resolvedTitle = "正文"
	}
	targetKey := ""
	if resolvedID != "" {
		targetKey = "tab:" + resolvedID
	}
	notice := docscore.FormatSkippedLocksNotice(skippedCount, skippedTitles)
	summary := fmt.Sprintf("更新了文档页签「%s」", resolvedTitle)
	if notice != "" {
		summary += "（" + notice + "）"
	}
	art.EmitAgentTrajectory("doc_write", targetKey, resolvedTitle, summary, "done")
	return AgentDocWriteResult{
		DocState:      state,
		SkippedLocked: skippedCount,
		SkippedBlocks: skippedTitles,
		Notice:        notice,
	}, nil
}

// AgentDocSuggest records an open Track-Changes suggestion card in `project/suggestions.json` and broadcasts live updates + Agent trajectory.
func (s *Server) AgentDocSuggest(root, tabID, anchorQuote, original, replacement, rationale string) (any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.Doc == nil {
		return nil, fmt.Errorf("%s is not a docs artifact", root)
	}
	sug, err := art.Doc.ProposeSuggestion(docscore.SuggestionInput{
		TabID:       tabID,
		AnchorQuote: anchorQuote,
		Original:    original,
		Replacement: replacement,
		Rationale:   rationale,
		Author:      "✦ Agent Lite",
	})
	if err != nil {
		return nil, err
	}
	art.MarkAgentDiskTouch()
	nextListing, _ := art.Proj.List()
	art.mu.Lock()
	art.lastFiles = nextListing
	art.mu.Unlock()

	art.EmitAgentTrajectory("doc_suggest", "suggestion:"+sug.ID, sug.TabID, "提交了修订建议", "done")
	return sug, nil
}

// AgentDocDecideSuggestion accepts or rejects a Studio Docs Track-Changes suggestion card
// and broadcasts live updates + Agent trajectory to all connected WebViews.
func (s *Server) AgentDocDecideSuggestion(root, suggestionID string, accept bool, actor string) (docscore.DocState, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return docscore.DocState{}, err
	}
	if art.Doc == nil {
		return docscore.DocState{}, fmt.Errorf("%s is not a docs artifact", root)
	}
	state, err := art.Doc.DecideSuggestion(suggestionID, accept, actor)
	if err != nil {
		return docscore.DocState{}, err
	}
	art.MarkAgentDiskTouch()
	nextListing, _ := art.Proj.List()
	art.mu.Lock()
	art.lastFiles = nextListing
	art.mu.Unlock()

	verb := "采纳并晋升了 Loops 修订建议"
	if !accept {
		verb = "驳回了 Loops 修订建议"
	}
	art.EmitAgentTrajectory("doc_decide_suggestion", "suggestion:"+suggestionID, art.Title, verb, "done")
	return state, nil
}

// AgentDocExport exports a `docs` artifact (or specific tab) to `.docx`, `.md`, or `.html`, writing to `outFile` or `<root>/exports/<name>`.
func (s *Server) AgentDocExport(root, format, tabID, outFile string) (string, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return "", err
	}
	if art.Doc == nil {
		return "", fmt.Errorf("%s is not a docs artifact", root)
	}
	fmtNorm := strings.ToLower(strings.TrimSpace(format))
	if fmtNorm == "" {
		fmtNorm = "docx"
	}
	var (
		fileName string
		data     []byte
		badge    string
	)
	switch fmtNorm {
	case "docx":
		fileName, data, err = art.Doc.ExportDOCX(tabID)
		badge = "导出了 Word 文档 " + fileName
	case "md", "markdown":
		fileName, data, err = art.Doc.ExportMarkdown(tabID)
		badge = "导出了 Markdown 文档 " + fileName
	case "html":
		fileName, data, err = art.Doc.ExportHTML(tabID)
		badge = "导出了 HTML 文档 " + fileName
	default:
		return "", fmt.Errorf("unsupported docs export format %q (expected docx, md, or html)", format)
	}
	if err != nil {
		return "", err
	}

	dst := strings.TrimSpace(outFile)
	if dst == "" {
		exportsDir, rerr := art.Proj.ResolveJailed("exports")
		if rerr != nil {
			return "", rerr
		}
		dst = filepath.Join(exportsDir, fileName)
	} else {
		if absDst, aerr := filepath.Abs(dst); aerr == nil {
			dst = absDst
		}
	}
	if err := writeFileAtomic(dst, data, 0o644); err != nil {
		return "", err
	}
	art.EmitAgentTrajectory("doc_export", "", fileName, badge, "done")
	return dst, nil
}

// AgentDocImportDOCX imports raw `.docx` bytes as a Markdown tab in a `docs` artifact.
func (s *Server) AgentDocImportDOCX(root, fileName string, raw []byte) (string, any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return "", nil, err
	}
	if art.Doc == nil {
		return "", nil, fmt.Errorf("%s is not a docs artifact", root)
	}
	tabID, state, err := art.Doc.ImportDOCX(fileName, raw)
	if err != nil {
		return "", nil, err
	}
	art.MarkAgentDiskTouch()
	nextListing, _ := art.Proj.List()
	art.mu.Lock()
	art.lastFiles = nextListing
	art.Title = ReadIndexTitle(art.Root, art.Type)
	art.mu.Unlock()
	art.EmitAgentTrajectory("doc_import", "tab:"+tabID, fileName, "导入了 Word 文档 "+fileName, "done")
	return tabID, state, nil
}

// AgentSlidesExport exports a `slides` deck to a native widescreen 16:9 OOXML PowerPoint
// `.pptx` archive (`slidescore.ExportPPTX`), writing to `outFile` or `<root>/exports/<name>`.
func (s *Server) AgentSlidesExport(root, outFile string) (string, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return "", err
	}
	if art.Type != TypeSlides {
		return "", fmt.Errorf("%s is not a slides artifact", root)
	}
	fileName, data, err := slidescore.ExportPPTX(art.Root)
	if err != nil {
		return "", err
	}
	dst := strings.TrimSpace(outFile)
	if dst == "" {
		exportsDir, rerr := art.Proj.ResolveJailed("exports")
		if rerr != nil {
			return "", rerr
		}
		dst = filepath.Join(exportsDir, fileName)
	} else {
		if absDst, aerr := filepath.Abs(dst); aerr == nil {
			dst = absDst
		}
	}
	if err := writeFileAtomic(dst, data, 0o644); err != nil {
		return "", err
	}
	art.EmitAgentTrajectory("slides_export", "", fileName, "导出了演示文稿 "+fileName, "done")
	return dst, nil
}

// AgentCanvasSummary returns a token-efficient semantic overview of a Velvet Canvas artifact.
func (s *Server) AgentCanvasSummary(root string) (map[string]any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.Type != TypeCanvas {
		return nil, fmt.Errorf("%s is not a canvas artifact", root)
	}
	return canvascore.Summarize(art.Root)
}

// AgentCanvasLint checks and optionally self-heals raw Agent-generated Velvet Canvas elements
// (auto-grouping overlapping card primitives, snapping arrows to 4-edge magnetic ports, etc.).
func (s *Server) AgentCanvasLint(root string, autoFix bool) (map[string]any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.Type != TypeCanvas {
		return nil, fmt.Errorf("%s is not a canvas artifact", root)
	}
	res, err := canvascore.LintAndFix(art.Root, autoFix)
	if err != nil {
		return nil, err
	}
	if autoFix {
		art.MarkAgentDiskTouch()
		s.NotifyExternalChange(art.Root)
		art.EmitAgentTrajectory("canvas_lint", "", art.Title, "完成 Velvet 画布自动编组与连线吸附自检", "done")
	}
	return res, nil
}

// AgentCanvasLayout builds or appends a declarative topological diagram on a Velvet Canvas.
func (s *Server) AgentCanvasLayout(root string, spec map[string]any, replace bool) (map[string]any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.Type != TypeCanvas {
		return nil, fmt.Errorf("%s is not a canvas artifact", root)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	res, err := canvascore.ApplyLayout(art.Root, raw, replace)
	if err != nil {
		return nil, err
	}
	art.MarkAgentDiskTouch()
	s.NotifyExternalChange(art.Root)
	art.EmitAgentTrajectory("canvas_layout", "", art.Title, "生成了 Velvet 拓扑架构画布", "done")
	return res, nil
}

// AgentCanvasBriefing builds an entity-card briefing diagram on a Velvet Canvas.
func (s *Server) AgentCanvasBriefing(root string, spec map[string]any, replace bool) (map[string]any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.Type != TypeCanvas {
		return nil, fmt.Errorf("%s is not a canvas artifact", root)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	res, err := canvascore.ApplyBriefing(art.Root, raw, replace)
	if err != nil {
		return nil, err
	}
	art.MarkAgentDiskTouch()
	s.NotifyExternalChange(art.Root)
	art.EmitAgentTrajectory("canvas_briefing", "", art.Title, "生成了 Velvet 实体关系简报图", "done")
	return res, nil
}

// AgentCanvasTimeline builds a chronological timeline exhibit on a Velvet Canvas.
func (s *Server) AgentCanvasTimeline(root string, spec map[string]any, replace bool) (map[string]any, error) {
	art, err := s.ensureOpenForAction(root)
	if err != nil {
		return nil, err
	}
	if art.Type != TypeCanvas {
		return nil, fmt.Errorf("%s is not a canvas artifact", root)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	res, err := canvascore.ApplyTimeline(art.Root, raw, replace)
	if err != nil {
		return nil, err
	}
	art.MarkAgentDiskTouch()
	s.NotifyExternalChange(art.Root)
	art.EmitAgentTrajectory("canvas_timeline", "", art.Title, "生成了 Velvet 时间轴演进图", "done")
	return res, nil
}
