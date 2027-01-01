package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/artifact"
	"agentlite/internal/loop"
	"agentlite/internal/modelbroker"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/modules/oabridge/docscore"
	"agentlite/internal/modules/oabridge/sheetscore"
	"agentlite/internal/project"
	"agentlite/internal/theme"
)

// ==================== FEATURE 1: ON-DEMAND FLASH LLM BROKER BRIDGE ====================

func (s *Shell) loopsLLMFunc(ctx context.Context, tier, system, prompt string, maxTokens int) (string, int, error) {
	if s == nil {
		return "", 0, loop.ErrLLMUnavailable
	}
	broker := s.ModelBroker()
	if broker == nil {
		return "", 0, loop.ErrLLMUnavailable
	}
	brokerTier := modelbroker.TierFast
	if strings.EqualFold(strings.TrimSpace(tier), "default") {
		brokerTier = modelbroker.TierDefault
	}
	if maxTokens <= 0 || maxTokens > 1200 {
		maxTokens = 900
	}
	caller := modelbroker.Caller{
		ModuleID:        "builtin:loops",
		CallerKind:      "native",
		AllowedTiers:    []modelbroker.Tier{modelbroker.TierFast, modelbroker.TierDefault},
		MaxOutputTokens: 1200,
		DailyTokenLimit: 250_000,
	}
	zero := 0.0
	resp, err := broker.Complete(ctx, caller, modelbroker.ChatRequest{
		Tier:            brokerTier,
		System:          system,
		Messages:        []modelbroker.Message{{Role: "user", Content: prompt}},
		MaxOutputTokens: maxTokens,
		Temperature:     &zero,
		ResponseFormat:  &modelbroker.ResponseFormat{Type: "json_object"},
	})
	if err != nil {
		switch {
		case errors.Is(err, modelbroker.ErrModelUnavailable):
			return "", 0, fmt.Errorf("%w: %v", loop.ErrLLMUnavailable, err)
		case errors.Is(err, modelbroker.ErrQuotaExceeded), errors.Is(err, modelbroker.ErrRateLimited):
			return "", 0, fmt.Errorf("%w: %v", loop.ErrLLMBudget, err)
		default:
			return "", 0, err
		}
	}
	toks := resp.Usage.TotalTokens
	if toks <= 0 {
		toks = resp.Usage.InputTokens + resp.Usage.OutputTokens
	}
	return resp.Text, toks, nil
}

// ==================== CANONICAL TARGET RESOLUTION & STUDIO CLASSIFICATION ====================

func canonicalTargetKey(p string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if clean == "" || clean == "." {
		return ""
	}
	if eval, err := filepath.EvalSymlinks(clean); err == nil {
		if abs, aerr := filepath.Abs(eval); aerr == nil {
			return abs
		}
		return eval
	}
	if abs, err := filepath.Abs(clean); err == nil {
		return abs
	}
	return clean
}

type resolvedLoopTarget struct {
	absFile    string
	isMounted  bool
	studioKind string // "" | "docs" | "sheets"
	studioRoot string
	studioTab  string
}

func (s *Shell) resolveLoopItemDiskPath(projectID, targetPath string) (resolvedLoopTarget, error) {
	if strings.TrimSpace(projectID) == "" || strings.TrimSpace(targetPath) == "" {
		return resolvedLoopTarget{}, errors.New("missing target project or path")
	}
	if mountRoot, absMounted, isMounted, merr := s.resolveMountedTarget(projectID, targetPath); isMounted {
		if merr != nil {
			return resolvedLoopTarget{}, merr
		}
		sk, sr, stTab := detectStudioWorkspaceFromAbs(mountRoot, absMounted)
		return resolvedLoopTarget{
			absFile:    canonicalTargetKey(absMounted),
			isMounted:  true,
			studioKind: sk,
			studioRoot: sr,
			studioTab:  stTab,
		}, nil
	}

	var projDir string
	for _, pref := range s.collectAccessibleLoopProjects() {
		if pref.ID == projectID {
			projDir = pref.Dir
			break
		}
	}
	if projDir == "" && s.mem != nil {
		if p, err := s.mem.GetProject(projectID); err == nil {
			projDir = p.Dir
			if strings.TrimSpace(projDir) == "" {
				projDir = filepath.Join(s.mem.Root(), "projects", p.ID)
			}
		}
	}
	if strings.TrimSpace(projDir) == "" {
		return resolvedLoopTarget{}, fmt.Errorf("project %q directory unavailable", projectID)
	}
	canonRoot := canonicalTargetKey(projDir)
	relClean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(targetPath))))
	if relClean == "." || relClean == ".." || strings.HasPrefix(relClean, "../") || strings.HasPrefix(relClean, "/") || strings.HasPrefix(relClean, "_") || strings.Contains(relClean, "/_") {
		return resolvedLoopTarget{}, errors.New("forbidden project relative path")
	}
	candidate := filepath.Join(canonRoot, filepath.FromSlash(relClean))
	parentCanon, perr := filepath.EvalSymlinks(filepath.Dir(candidate))
	if perr != nil {
		parentCanon = filepath.Clean(filepath.Dir(candidate))
	}
	relCheck, rerr := filepath.Rel(canonRoot, parentCanon)
	if rerr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return resolvedLoopTarget{}, errors.New("path escapes project root")
	}
	absTarget := filepath.Join(parentCanon, filepath.Base(candidate))
	if lst, lerr := os.Lstat(absTarget); lerr == nil {
		if lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
			return resolvedLoopTarget{}, errors.New("target is not a regular file")
		}
	}
	sk, sr, stTab := detectStudioWorkspaceFromAbs(canonRoot, absTarget)
	return resolvedLoopTarget{
		absFile:    absTarget,
		isMounted:  false,
		studioKind: sk,
		studioRoot: sr,
		studioTab:  stTab,
	}, nil
}

func detectStudioWorkspaceFromAbs(canonProjRoot, absFile string) (kind, studioRoot, studioTab string) {
	norm := filepath.ToSlash(absFile)
	if strings.Contains(norm, "/project/pages/") && strings.HasSuffix(strings.ToLower(norm), ".md") {
		candRoot := filepath.Dir(filepath.Dir(filepath.Dir(absFile)))
		if isPathWithinRoot(canonProjRoot, candRoot) && docscore.IsDocsFolder(candRoot) {
			tab := strings.TrimSuffix(filepath.Base(absFile), filepath.Ext(absFile))
			return "docs", canonicalTargetKey(candRoot), tab
		}
	}
	if strings.EqualFold(filepath.Base(absFile), "workbook.xlsx") {
		candRoot := filepath.Dir(absFile)
		if isPathWithinRoot(canonProjRoot, candRoot) && sheetscore.IsSheetsFolder(candRoot) {
			return "sheets", canonicalTargetKey(candRoot), ""
		}
	}
	return "", "", ""
}

func isPathWithinRoot(canonRoot, target string) bool {
	rel, err := filepath.Rel(canonRoot, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func artifactKindAndMIMEForExt(ext string) (kind, mime string) {
	switch strings.ToLower(ext) {
	case ".docx":
		return "docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".xlsx":
		return "xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".pptx":
		return "pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case ".pdf":
		return "pdf", "application/pdf"
	case ".csv":
		return "csv", "text/csv"
	case ".md", ".markdown":
		return "markdown", "text/markdown"
	default:
		return "text", "text/plain"
	}
}

// ==================== FEATURE 2: NON-DESTRUCTIVE CANDIDATE STAGING & PROMOTION ====================

// StageChangeSetCandidates stages non-destructive candidate revisions in ArtifactService
// (.docx/.xlsx/.md) or Artifacts Studio (Docs Track-Changes / Sheets revision-checked edits)
// whenever a ChangeSet enters in_review, without modifying live working files.
func (s *Shell) StageChangeSetCandidates(cs loop.ChangeSet) {
	if s == nil || cs.ID == "" || cs.Status != loop.ChangeSetInReview {
		return
	}
	svc := s.LoopsService()
	if svc == nil {
		return
	}
	l, _ := svc.Store().GetLoop(cs.LoopID)
	ins, _ := svc.Store().GetInsight(cs.InsightID)

	for _, it := range cs.Items {
		if it.State != "staged" || it.ProjectID == "" || it.TargetPath == "" {
			continue
		}
		if it.Kind == loop.DeliverCopyPack || it.Kind == loop.DeliverThreadHandoff {
			continue
		}
		rt, err := s.resolveLoopItemDiskPath(it.ProjectID, it.TargetPath)
		if err != nil || rt.absFile == "" {
			continue
		}
		liveBytes, rerr := os.ReadFile(rt.absFile)
		if rerr != nil {
			continue
		}
		liveHash := loop.HashBytes(liveBytes)

		var ops []loop.StructuredEdit
		if it.EditOpsJSON != "" {
			_ = json.Unmarshal([]byte(it.EditOpsJSON), &ops)
		}

		switch {
		case rt.studioKind == "docs" && rt.studioRoot != "":
			sugID := ""
			// Reuse existing open suggestion if already staged for this item.
			if prev, gerr := svc.Store().GetLoopCandidateByItem(it.ID); gerr == nil && prev.SuggestionID != "" && prev.BaseHash == liveHash {
				sugID = prev.SuggestionID
			}
			if sugID == "" && s.isArtifactStudioEnabled() && len(ops) > 0 {
				ed := ops[0]
				tabID := firstNonEmptyLoopStr(ed.TabID, rt.studioTab)
				if sugAny, serr := s.ArtifactStudioServer().AgentDocSuggest(rt.studioRoot, tabID, "", ed.ExpectOriginal, ed.Replacement, "Loops 巡检修订："+ins.Title); serr == nil {
					if sug, ok := sugAny.(docscore.Suggestion); ok {
						sugID = sug.ID
					}
				}
			}
			resHash := ""
			if it.ProposedContent != "" {
				resHash = loop.HashString(it.ProposedContent)
			}
			_, _ = svc.Store().UpsertLoopCandidate(loop.LoopCandidate{
				LoopID:       cs.LoopID,
				LoopTitle:    l.Title,
				InsightID:    cs.InsightID,
				InsightTitle: ins.Title,
				ChangeSetID:  cs.ID,
				ItemID:       it.ID,
				Surface:      loop.CandidateSurfaceStudioDocs,
				TargetKey:    rt.studioRoot,
				ProjectID:    it.ProjectID,
				TargetPath:   it.TargetPath,
				SuggestionID: sugID,
				BaseHash:     liveHash,
				ResultHash:   resHash,
				Summary:      it.Title,
				DiffPreview:  it.DiffPreview,
				EditsJSON:    it.EditOpsJSON,
				State:        loop.CandidateStatePending,
			})

		case rt.studioKind == "sheets" && rt.studioRoot != "":
			if len(ops) == 0 {
				continue
			}
			patched, perr := loop.PatchXLSXBytes(liveBytes, ops)
			if perr != nil {
				continue
			}
			baseRev := readStudioSheetsManifestRev(rt.studioRoot)
			_, _ = svc.Store().UpsertLoopCandidate(loop.LoopCandidate{
				LoopID:       cs.LoopID,
				LoopTitle:    l.Title,
				InsightID:    cs.InsightID,
				InsightTitle: ins.Title,
				ChangeSetID:  cs.ID,
				ItemID:       it.ID,
				Surface:      loop.CandidateSurfaceStudioSheets,
				TargetKey:    rt.studioRoot,
				ProjectID:    it.ProjectID,
				TargetPath:   it.TargetPath,
				BaseHash:     liveHash,
				BaseRevision: baseRev,
				ResultHash:   loop.HashBytes(patched),
				Summary:      it.Title,
				DiffPreview:  it.DiffPreview,
				EditsJSON:    it.EditOpsJSON,
				State:        loop.CandidateStatePending,
			})

		default:
			if s.artifactSvc == nil {
				continue
			}
			art, aerr := s.ensureArtifactForWorkingPath(rt.absFile, it.ProjectID, liveBytes)
			if aerr != nil {
				continue
			}
			// Fast pre-patch idempotency: if a pending candidate already exists against this exact
			// base file hash, head revision, and edit specification, never mint a duplicate candidate revision!
			if prev, gerr := svc.Store().GetLoopCandidateByItem(it.ID); gerr == nil &&
				prev.ArtifactID == art.ID && prev.RevisionID != "" &&
				prev.BaseHash == liveHash && prev.EditsJSON == it.EditOpsJSON &&
				prev.State == loop.CandidateStatePending {
				if it.ProposedContent == "" || prev.ResultHash == loop.HashString(it.ProposedContent) {
					continue
				}
			}

			ext := strings.ToLower(filepath.Ext(rt.absFile))
			var candBytes []byte
			switch ext {
			case ".docx":
				if len(ops) == 0 {
					continue
				}
				var perr error
				candBytes, perr = loop.PatchDOCXBytes(liveBytes, ops)
				if perr != nil {
					continue
				}
			case ".xlsx":
				if len(ops) == 0 {
					continue
				}
				var perr error
				candBytes, perr = loop.PatchXLSXBytes(liveBytes, ops)
				if perr != nil {
					continue
				}
			case ".pptx":
				if len(ops) == 0 {
					continue
				}
				var perr error
				candBytes, perr = loop.PatchPPTXBytes(liveBytes, ops)
				if perr != nil {
					continue
				}
			default:
				if it.ProposedContent == "" {
					continue
				}
				candBytes = []byte(it.ProposedContent)
			}

			// Post-patch idempotency check by deterministic content hash.
			resHash := loop.HashBytes(candBytes)
			if prev, gerr := svc.Store().GetLoopCandidateByItem(it.ID); gerr == nil &&
				prev.ArtifactID == art.ID && prev.RevisionID != "" && prev.ResultHash == resHash && prev.State == loop.CandidateStatePending {
				continue
			}
			candRev, serr := s.artifactSvc.StageCandidate(artifact.CandidateInput{
				ArtifactID:     art.ID,
				BaseRevisionID: art.HeadRevisionID,
				Author:         "loops",
				Note:           "Loops 候选修订：" + ins.Title,
				Content:        candBytes,
			})
			if serr != nil {
				continue
			}
			delete(s.loopsState().recentPromotedByTarget, canonicalTargetKey(rt.absFile))
			_, _ = svc.Store().UpsertLoopCandidate(loop.LoopCandidate{
				LoopID:       cs.LoopID,
				LoopTitle:    l.Title,
				InsightID:    cs.InsightID,
				InsightTitle: ins.Title,
				ChangeSetID:  cs.ID,
				ItemID:       it.ID,
				Surface:      loop.CandidateSurfaceArtifact,
				TargetKey:    rt.absFile,
				ProjectID:    it.ProjectID,
				TargetPath:   it.TargetPath,
				ArtifactID:   art.ID,
				RevisionID:   candRev.ID,
				BaseHash:     liveHash,
				ResultHash:   resHash,
				Summary:      it.Title,
				DiffPreview:  it.DiffPreview,
				EditsJSON:    it.EditOpsJSON,
				State:        loop.CandidateStatePending,
			})
		}
	}
}

func (s *Shell) ensureArtifactForWorkingPath(canonPath, projectID string, liveBytes []byte) (artifact.Artifact, error) {
	if s.artifactSvc == nil {
		return artifact.Artifact{}, errors.New("artifact service unavailable")
	}
	list, err := s.artifactSvc.List(artifact.ListFilter{})
	if err != nil {
		return artifact.Artifact{}, err
	}
	var matched artifact.Artifact
	for _, a := range list {
		if a.WorkingPath != "" && canonicalTargetKey(a.WorkingPath) == canonPath {
			matched = a
			// Prefer unscoped artifact (`SessionID == ""`) so all sessions can open it.
			if a.SessionID == "" {
				break
			}
		}
	}
	if matched.ID == "" {
		ext := filepath.Ext(canonPath)
		kind, mime := artifactKindAndMIMEForExt(ext)
		return s.artifactSvc.Create(artifact.CreateInput{
			Kind:        kind,
			Title:       filepath.Base(canonPath),
			MIME:        mime,
			SessionID:   "",
			ProjectID:   projectID,
			WorkingPath: canonPath,
			Author:      "user",
			Content:     liveBytes,
		})
	}
	curContent, rerr := s.artifactSvc.ReadContent(matched.ID)
	if rerr == nil && !bytes.Equal(curContent, liveBytes) {
		if upd, ierr := s.artifactSvc.ImportWorkingRevision(matched.ID, matched.HeadRevisionID, liveBytes); ierr == nil {
			matched = upd
		}
	}
	return matched, nil
}

func readStudioSheetsManifestRev(studioRoot string) int {
	raw, err := os.ReadFile(filepath.Join(studioRoot, "sheet", "sheet.json"))
	if err != nil {
		return 1
	}
	var m struct {
		Revision int `json:"revision"`
	}
	if json.Unmarshal(raw, &m) == nil && m.Revision >= 1 {
		return m.Revision
	}
	return 1
}

// PromoteLoopCandidate atomically promotes a staged candidate revision from either
// ArtifactViewer (.docx/.xlsx/.md) or Artifacts Studio (Docs/Sheets), enforcing CAS
// conflict checks and writing back ChangeSet=Applied + Insight=Resolved.
func (s *Shell) PromoteLoopCandidate(candID string) error {
	svc := s.LoopsService()
	if svc == nil {
		return errors.New("loops service unavailable")
	}
	cand, err := svc.Store().GetLoopCandidate(candID)
	if err != nil {
		return err
	}
	won, cerr := svc.Store().ClaimLoopCandidate(cand.ID, loop.CandidateStatePending, loop.CandidateStatePromoting)
	if cerr != nil {
		return cerr
	}
	if !won {
		return errors.New("该候选修订已处于处理中或状态已变更")
	}

	revertState := func(next string) {
		_ = svc.Store().MarkLoopCandidateState(cand.ID, next, "")
		s.bumpLoopsRevOnUI()
	}

	finalResultHash := ""
	switch cand.Surface {
	case loop.CandidateSurfaceStudioDocs:
		if !s.isArtifactStudioEnabled() {
			revertState(loop.CandidateStatePending)
			return errors.New(studioDisabledFallbackMessage)
		}
		srv := s.ArtifactStudioServer()
		if cand.SuggestionID != "" {
			if _, derr := srv.AgentDocDecideSuggestion(cand.TargetKey, cand.SuggestionID, true, "Loops 审阅采纳"); derr != nil {
				// If suggestion was already accepted in WebView, complete promotion cleanly; otherwise mark stale on conflict.
				if strings.Contains(derr.Error(), "already accepted") {
					_ = svc.Store().CompleteLoopCandidatePromotion(cand.ID, "studio", time.Now())
					s.bumpLoopsRevOnUI()
					return nil
				}
				revertState(loop.CandidateStateStale)
				return derr
			}
		} else {
			var ops []loop.StructuredEdit
			_ = json.Unmarshal([]byte(cand.EditsJSON), &ops)
			if len(ops) == 0 {
				revertState(loop.CandidateStateStale)
				return errors.New("缺少结构化文档修订参数")
			}
			sugAny, serr := srv.AgentDocSuggest(cand.TargetKey, ops[0].TabID, "", ops[0].ExpectOriginal, ops[0].Replacement, cand.InsightTitle)
			if serr != nil {
				revertState(loop.CandidateStateStale)
				return serr
			}
			sug := sugAny.(docscore.Suggestion)
			if _, derr := srv.AgentDocDecideSuggestion(cand.TargetKey, sug.ID, true, "Loops 审阅采纳"); derr != nil {
				revertState(loop.CandidateStateStale)
				return derr
			}
		}

	case loop.CandidateSurfaceStudioSheets:
		if !s.isArtifactStudioEnabled() {
			revertState(loop.CandidateStatePending)
			return errors.New(studioDisabledFallbackMessage)
		}
		var ops []loop.StructuredEdit
		if err := json.Unmarshal([]byte(cand.EditsJSON), &ops); err != nil || len(ops) == 0 {
			revertState(loop.CandidateStateStale)
			return errors.New("无效的电子表格候选修订指令")
		}
		if err := s.applyStudioSheetsEditsCAS(cand.TargetKey, cand.BaseRevision, ops); err != nil {
			revertState(loop.CandidateStateStale)
			return err
		}
		if wbRaw, rerr := os.ReadFile(filepath.Join(cand.TargetKey, "workbook.xlsx")); rerr == nil && len(wbRaw) > 0 {
			finalResultHash = loop.HashBytes(wbRaw)
		}

	case loop.CandidateSurfaceArtifact:
		if s.artifactSvc == nil || cand.ArtifactID == "" || cand.RevisionID == "" {
			revertState(loop.CandidateStatePending)
			return errors.New("产物服务未就绪")
		}
		art, gerr := s.artifactSvc.Get(cand.ArtifactID)
		if gerr != nil {
			revertState(loop.CandidateStateStale)
			return gerr
		}
		// Team replica path: route through projectStore().PutFile to respect Team RBAC & server CAS!
		if cand.ProjectID != "" && s.isTeamProject(cand.ProjectID) && !strings.HasPrefix(cand.TargetPath, "mounted_") {
			candBytes, rerr := s.artifactSvc.ReadContent(cand.ArtifactID, cand.RevisionID)
			if rerr != nil {
				revertState(loop.CandidateStatePending)
				return rerr
			}
			ctxR, cancelR := teamCtx(10 * time.Second)
			_, expectedHash, lerr := s.projectStore().ReadFile(ctxR, cand.ProjectID, cand.TargetPath)
			cancelR()
			if lerr != nil && !errors.Is(lerr, project.ErrNotFound) {
				revertState(loop.CandidateStatePending)
				return lerr
			}
			if cand.BaseHash != "" && expectedHash != "" && expectedHash != cand.BaseHash {
				revertState(loop.CandidateStateStale)
				return errors.New("远端或本地文件已更新，此候选基于旧版本，请重新生成")
			}
			ctxW, cancelW := teamCtx(10 * time.Second)
			_, werr := s.projectStore().PutFile(ctxW, cand.ProjectID, cand.TargetPath, candBytes, expectedHash)
			cancelW()
			var propErr *project.ProposedError
			var confErr *project.ConflictError
			switch {
			case errors.As(werr, &propErr):
				if propErr.Proposal.ID != "" {
					_, _ = svc.Store().UpdateChangeItemOutcome(cand.ItemID, "proposed", propErr.Proposal.ID, cand.ArtifactID, cand.RevisionID)
					_ = svc.Store().MarkLoopCandidateState(cand.ID, loop.CandidateStatePromoted, "@proposal")
					s.KickLoopProposalSync(cand.ProjectID)
					s.bumpLoopsRevOnUI()
					s.loopsToast(s.tr("只读成员已提交项目修订提案 #"+propErr.Proposal.ID, "Submitted as project proposal"))
					return nil
				}
			case errors.As(werr, &confErr) && confErr.ProposalID != "":
				_, _ = svc.Store().UpdateChangeItemOutcome(cand.ItemID, "proposed", confErr.ProposalID, cand.ArtifactID, cand.RevisionID)
				_ = svc.Store().MarkLoopCandidateState(cand.ID, loop.CandidateStatePromoted, "@proposal")
				s.KickLoopProposalSync(cand.ProjectID)
				s.bumpLoopsRevOnUI()
				s.loopsToast(s.tr("存在并发改动，已转为项目提案 #"+confErr.ProposalID, "Saved as conflict proposal"))
				return nil
			case werr != nil:
				revertState(loop.CandidateStateStale)
				return werr
			}
			_, _ = s.artifactSvc.AdoptCandidate(cand.ArtifactID, cand.RevisionID, art.HeadRevisionID)
		} else {
			if _, perr := s.artifactSvc.PromoteCandidate(cand.ArtifactID, cand.RevisionID, art.HeadRevisionID); perr != nil {
				if errors.Is(perr, artifact.ErrCandidateStale) || errors.Is(perr, artifact.ErrRevisionConflict) {
					revertState(loop.CandidateStateStale)
					return errors.New("目标文件在候选生成后已被修改，请点击基于最新版重新生成")
				}
				revertState(loop.CandidateStatePending)
				return perr
			}
		}
		s.reloadOpenArtifactViewers(cand.ArtifactID)
	}

	if err := svc.Store().CompleteLoopCandidatePromotionWithHash(cand.ID, "@user", finalResultHash, time.Now()); err != nil {
		return err
	}
	if tKey := canonicalTargetKey(cand.TargetKey); tKey != "" {
		st := s.loopsState()
		if st.recentPromotedByTarget == nil {
			st.recentPromotedByTarget = map[string]loop.LoopCandidate{}
		}
		st.recentPromotedByTarget[tKey] = cand
	}
	s.bumpLoopsRevOnUI()
	s.loopsToast(s.tr("已采纳并晋升 Loops 候选修订", "Promoted Loops candidate revision"))
	return nil
}

func (s *Shell) applyStudioSheetsEditsCAS(studioRoot string, baseRev int, ops []loop.StructuredEdit) error {
	srv := s.ArtifactStudioServer()
	var editMaps []any
	for _, op := range ops {
		sheetName := strings.TrimSpace(op.Sheet)
		if sheetName == "" {
			sheetName = "Sheet1"
		}
		cellRef := strings.TrimSpace(op.Cell)
		if cellRef == "" {
			// Resolve cell coordinate dynamically by matching ExpectOriginal in live sheet state!
			foundSh, foundCell, ferr := locateStudioSheetCellByText(srv, studioRoot, op.ExpectOriginal)
			if ferr != nil {
				return ferr
			}
			sheetName, cellRef = foundSh, foundCell
		} else if op.ExpectOriginal != "" {
			// Verify live cell still matches ExpectOriginal (allowing safe rebase if non-conflicting cells changed!).
			if err := verifyStudioSheetCellText(srv, studioRoot, sheetName, cellRef, op.ExpectOriginal); err != nil {
				return err
			}
		}
		valAny := parseSheetCellReplacement(op.Replacement)
		editMaps = append(editMaps, map[string]any{
			"kind":    "writeCells",
			"sheet":   sheetName,
			"topLeft": cellRef,
			"values":  [][]any{{valAny}},
		})
	}
	payload := map[string]any{
		"edits": editMaps,
	}
	if baseRev >= 1 {
		// Re-read current revision right after ExpectOriginal verification so non-overlapping edits rebase once cleanly!
		curRev := readStudioSheetsManifestRev(studioRoot)
		if curRev >= 1 {
			payload["base"] = curRev
		} else {
			payload["base"] = baseRev
		}
	}
	_, err := srv.AgentSheetUpdate(studioRoot, payload)
	return err
}

func locateStudioSheetCellByText(srv *oabridge.Server, studioRoot, expect string) (string, string, error) {
	rawPath := filepath.Join(studioRoot, "workbook.xlsx")
	raw, err := os.ReadFile(rawPath)
	if err != nil {
		return "", "", err
	}
	wb, err := sheetscore.ReadXLSXBytes(raw)
	if err != nil {
		return "", "", err
	}
	_ = srv
	var hitSh, hitCell string
	hits := 0
	for _, sh := range wb.Sheets {
		for coord, c := range sh.Cells {
			if c == nil || strings.TrimSpace(c.Formula) != "" {
				continue
			}
			if strings.Contains(strings.TrimSpace(c.EffectiveValue().RawString()), strings.TrimSpace(expect)) {
				hitSh = sh.Name
				hitCell = sheetscore.FormatCellRef(coord.Row, coord.Col)
				hits++
			}
		}
	}
	if hits == 0 {
		return "", "", errors.New("目标单元格内容已被修改，候选修订已过期")
	}
	if hits > 1 {
		return "", "", errors.New("匹配到多处同名单元格，无法唯一定位")
	}
	return hitSh, hitCell, nil
}

func verifyStudioSheetCellText(srv *oabridge.Server, studioRoot, sheetName, cellRef, expect string) error {
	_ = srv
	raw, err := os.ReadFile(filepath.Join(studioRoot, "workbook.xlsx"))
	if err != nil {
		return err
	}
	wb, err := sheetscore.ReadXLSXBytes(raw)
	if err != nil {
		return err
	}
	sh := wb.SheetByName(sheetName)
	r, c, ok := sheetscore.ParseCellRef(cellRef)
	if sh == nil || !ok {
		return errors.New("目标工作表或单元格不存在")
	}
	cell := sh.Cells[sheetscore.CellCoord{Row: r, Col: c}]
	if cell != nil && strings.TrimSpace(cell.Formula) != "" {
		return errors.New("目标单元格为公式单元格，拒绝直接覆盖")
	}
	cur := ""
	if cell != nil {
		cur = strings.TrimSpace(cell.EffectiveValue().RawString())
	}
	exp := strings.TrimSpace(expect)
	if exp != "" && cur != exp && !strings.Contains(cur, exp) {
		return errors.New("目标单元格已被修改，候选修订已过期")
	}
	return nil
}

func parseSheetCellReplacement(repl string) any {
	clean := strings.TrimSpace(strings.ReplaceAll(repl, ",", ""))
	var f float64
	if _, err := fmt.Sscanf(clean, "%f", &f); err == nil && fmt.Sprint(f) == clean {
		return f
	}
	return strings.TrimSpace(repl)
}

func (s *Shell) RejectLoopCandidate(candID string) error {
	svc := s.LoopsService()
	if svc == nil {
		return errors.New("loops service unavailable")
	}
	cand, err := svc.Store().GetLoopCandidate(candID)
	if err != nil {
		return err
	}
	switch cand.Surface {
	case loop.CandidateSurfaceStudioDocs:
		if cand.SuggestionID != "" && s.isArtifactStudioEnabled() {
			_, _ = s.ArtifactStudioServer().AgentDocDecideSuggestion(cand.TargetKey, cand.SuggestionID, false, "Loops 驳回候选")
		}
	case loop.CandidateSurfaceArtifact:
		if s.artifactSvc != nil && cand.ArtifactID != "" && cand.RevisionID != "" {
			_ = s.artifactSvc.RejectCandidate(cand.ArtifactID, cand.RevisionID)
		}
	}
	if err := svc.Store().MarkLoopCandidateState(cand.ID, loop.CandidateStateRejected, "@user"); err != nil {
		return err
	}
	s.bumpLoopsRevOnUI()
	s.loopsToast(s.tr("已驳回该候选修订（原 Loop 建议仍保留在待办中）", "Rejected candidate revision"))
	return nil
}

// handleStudioSuggestionDecided keeps Loops synchronized when a user clicks Accept or
// Reject inside the Studio Docs WebView's own Track-Changes card!
func (s *Shell) handleStudioSuggestionDecided(root string, sug docscore.Suggestion) {
	if s == nil || sug.ID == "" {
		return
	}
	svc := s.LoopsService()
	if svc == nil {
		return
	}
	canonRoot := canonicalTargetKey(root)
	cands, err := svc.Store().ListActiveLoopCandidates()
	if err != nil {
		return
	}
	for _, c := range cands {
		if c.SuggestionID == sug.ID || (c.Surface == loop.CandidateSurfaceStudioDocs && c.TargetKey == canonRoot && c.SuggestionID == sug.ID) {
			switch sug.Status {
			case docscore.SuggestionAccepted:
				_ = svc.Store().CompleteLoopCandidatePromotion(c.ID, firstNonEmptyLoopStr(sug.DecidedBy, "studio"), time.Now())
			case docscore.SuggestionRejected:
				_ = svc.Store().MarkLoopCandidateState(c.ID, loop.CandidateStateRejected, firstNonEmptyLoopStr(sug.DecidedBy, "studio"))
			}
			s.bumpLoopsRevFromBG()
			return
		}
	}
}

func (s *Shell) reloadOpenArtifactViewers(artifactID string) {
	if s == nil || artifactID == "" || s.artifactUI == nil {
		return
	}
	s.onMain(func() {
		c := s.artifacts()
		activeSess := s.activeSessID()
		if c.board != nil && c.board.doc != nil && c.board.doc.meta.ID == artifactID {
			_ = c.Open(OpenArtifactIntent{SessionID: activeSess, ArtifactID: artifactID, Host: HostBoard, Origin: "reload"})
		}
		reloadedFloating := false
		for k, d := range c.docs {
			if k.id == artifactID && d != nil && d.host != nil && d.host.where == HostFloatingCard && !reloadedFloating {
				reloadedFloating = true
				_ = c.Open(OpenArtifactIntent{SessionID: activeSess, ArtifactID: artifactID, Host: HostFloatingCard, Origin: "reload"})
			}
		}
		s.invalidate()
	})
}

// OpenChangeItemInPreviewOrStudio jumps directly from a Loops ChangeSet item into
// Artifacts Studio (for Docs/Sheets) or the native Artifact Viewer (for .docx/.xlsx/.md)
// so the user can review and promote via the in-editor candidate banner!
func (s *Shell) OpenChangeItemInPreviewOrStudio(cs loop.ChangeSet, it loop.ChangeItem) error {
	rt, err := s.resolveLoopItemDiskPath(it.ProjectID, it.TargetPath)
	if err != nil {
		return err
	}
	// Ensure candidate is staged before jumping!
	s.StageChangeSetCandidates(cs)
	s.bumpLoopsRevOnUI()

	if (rt.studioKind == "docs" || rt.studioKind == "sheets") && rt.studioRoot != "" && s.isArtifactStudioEnabled() {
		res, oerr := s.ArtifactStudioServer().Open(oabridge.OpenRequest{
			Root:      rt.studioRoot,
			SessionID: s.activeSessID(),
		})
		if oerr != nil {
			return oerr
		}
		if rt.studioKind == "sheets" {
			if focusAddr := s.resolveLoopStudioSheetsFocusCell(rt.studioRoot, it); focusAddr != "" {
				s.setStudioSheetsFocusCell(res.Root, focusAddr)
			}
		}
		st := s.studioState()
		st.mu.Lock()
		st.boardRoot = res.Root
		st.boardDetailOpen = true
		st.boardGalleryForced = false
		st.mu.Unlock()
		s.openModuleBoardPage(artifactStudioModuleID, artifactStudioPageID)
		s.invalidate()
		return nil
	}

	// Open in native ArtifactViewer (Board / Floating card)
	snap := s.getLoopsSnapshot()
	if cand, ok := snap.candidatesByItem[it.ID]; ok && cand.ArtifactID != "" {
		if err := s.artifacts().Open(OpenArtifactIntent{
			ArtifactID: cand.ArtifactID,
			Host:       HostFloatingCard,
			Origin:     "library",
		}); err == nil {
			s.invalidate()
			return nil
		}
	}
	return s.artifacts().Open(OpenArtifactIntent{
		Path:   rt.absFile,
		Host:   HostFloatingCard,
		Origin: "library",
	})
}

func (s *Shell) resolveLoopStudioSheetsFocusCell(studioRoot string, it loop.ChangeItem) string {
	var ops []loop.StructuredEdit
	if it.EditOpsJSON != "" {
		_ = json.Unmarshal([]byte(it.EditOpsJSON), &ops)
	}
	if len(ops) > 0 {
		sh := strings.TrimSpace(ops[0].Sheet)
		cl := strings.TrimSpace(ops[0].Cell)
		if cl != "" {
			if sh != "" {
				return sh + "!" + cl
			}
			return cl
		}
		if strings.TrimSpace(ops[0].ExpectOriginal) != "" {
			if hitSh, hitCl, err := locateStudioSheetCellByText(s.ArtifactStudioServer(), studioRoot, ops[0].ExpectOriginal); err == nil && hitCl != "" {
				if hitSh != "" {
					return hitSh + "!" + hitCl
				}
				return hitCl
			}
		}
	}
	// Fallback: parse "[Sheet!Cell]" projection prefix from unified diff lines (e.g. "- [费率明细!B2] ...")
	for _, ln := range strings.Split(it.DiffPreview, "\n") {
		trim := strings.TrimSpace(strings.TrimLeft(ln, "+- "))
		if strings.HasPrefix(trim, "[") {
			if end := strings.IndexByte(trim, ']'); end > 1 {
				inside := trim[1:end]
				if bang := strings.IndexByte(inside, '!'); bang > 0 && bang+1 < len(inside) {
					ref := inside[bang+1:]
					if _, _, ok := sheetscore.ParseCellRef(ref); ok {
						return inside
					}
				}
			}
		}
	}
	return ""
}

// ==================== CANDIDATE BANNER UI (ZERO SQLITE QUERIES PER FRAME) ====================

func (s *Shell) pendingLoopCandidatesForTarget(targetPath string) []loop.LoopCandidate {
	if s == nil || strings.TrimSpace(targetPath) == "" || !s.isLoopsEnabled() {
		return nil
	}
	st := s.loopsState()
	cur := st.snap.Load()
	if cur == nil {
		st.mu.Lock()
		initialized := st.svc != nil
		closed := st.closed
		st.mu.Unlock()
		if closed {
			return nil
		}
		if !initialized {
			if s.dir == nil || strings.TrimSpace(s.dir.Path()) == "" {
				return nil
			}
			if _, err := os.Stat(filepath.Join(s.dir.Path(), "loops", "loops.db")); err != nil {
				return nil
			}
		}
		cur = s.getLoopsSnapshot()
	}
	key := canonicalTargetKey(targetPath)
	if key == "" {
		return nil
	}
	return cur.candidatesByTarget[key]
}

func (s *Shell) renderArtifactViewerCandidateBanners(h *artifactHost) {
	if s == nil || h == nil || h.doc == nil {
		return
	}
	wp := strings.TrimSpace(h.doc.meta.WorkingPath)
	if wp == "" {
		return
	}
	cands := s.pendingLoopCandidatesForTarget(wp)
	if len(cands) == 0 {
		s.renderRecentPromotedLoopBanner("av-lp-done-"+h.doc.meta.ID, wp)
		return
	}
	blockReason := ""
	if h.doc.dirty() {
		blockReason = s.tr("当前有未保存的手工编辑，请先保存或放弃草稿后再采纳", "Save or discard unsaved edits before promoting")
	}
	s.renderLoopCandidateBannerList("av-lc-"+h.doc.meta.ID, cands, false, blockReason)
}

func (s *Shell) renderStudioCandidateBanners(res oabridge.OpenResult, compact bool) {
	if s == nil || strings.TrimSpace(res.Root) == "" {
		return
	}
	cands := s.pendingLoopCandidatesForTarget(res.Root)
	if len(cands) == 0 {
		if recent, ok := s.loopsState().recentPromotedByTarget[canonicalTargetKey(res.Root)]; ok && recent.ID != "" {
			ui.Column().Style(style.Width(style.Fill), style.Padding(6, 10), style.NoShrink(true)).Children(func() {
				s.renderRecentPromotedLoopBanner("st-lp-done-"+res.ID, res.Root)
			})
		}
		return
	}
	ui.Column().Style(style.Width(style.Fill), style.Padding(6, 10), style.NoShrink(true)).Children(func() {
		s.renderLoopCandidateBannerList("st-lc-"+res.ID, cands, compact, "")
	})
}

func (s *Shell) renderRecentPromotedLoopBanner(keyPrefix, rawTarget string) {
	tKey := canonicalTargetKey(rawTarget)
	if tKey == "" {
		return
	}
	st := s.loopsState()
	recent, ok := st.recentPromotedByTarget[tKey]
	if !ok || recent.ID == "" {
		return
	}
	moss := theme.Seed(theme.SeedMoss)
	ui.Row().Key(keyPrefix+"-bar").Style(
		style.Width(style.Fill), style.Padding(7, 12), style.Radius(10), style.Gap(8),
		style.Align(style.Center), style.Wrap(true), style.NoShrink(true),
		style.Background(moss.Container.Alpha(0.5)),
		style.BorderWidth(1), style.BorderColor(moss.Primary.Alpha(0.4)),
	).Children(func() {
		ui.Text("✓ 已采纳并晋升 Loops 候选修订：" + firstNonEmptyLoopStr(recent.InsightTitle, recent.Summary)).Style(
			style.FontSize(12), style.FontWeight(600), style.TextColor(moss.OnContainer), style.Grow(1), style.MinWidth(140),
		)
		s.consoleQuietBtn(keyPrefix+"-back-loops", "返回 Loops ↗", func() {
			delete(st.recentPromotedByTarget, tKey)
			st.setActiveIDs(recent.LoopID, recent.InsightID)
			s.openModuleBoardPage(loopsModuleID, loopsPageID)
			s.invalidate()
		})
		s.consoleQuietBtn(keyPrefix+"-dismiss", "关闭", func() {
			delete(st.recentPromotedByTarget, tKey)
			s.touchLoopsUI()
			s.invalidateRight()
			s.invalidate()
		})
	})
}

func (s *Shell) renderLoopCandidateBannerList(prefix string, cands []loop.LoopCandidate, compact bool, blockReason string) {
	accent := theme.Seed(theme.SeedTeal)
	st := s.loopsState()
	total := len(cands)

	ui.Column().Key(prefix+"-wrap").Style(style.Width(style.Fill), style.Gap(6), style.NoShrink(true)).Children(func() {
		for idx, cand := range cands {
			cand := cand
			idxLabel := ""
			if total > 1 {
				idxLabel = fmt.Sprintf(" (%d/%d)", idx+1, total)
			}
			diffOpen := st.expandedCandDiff[cand.ID]

			ui.Column().Key(prefix+"-card-"+cand.ID).Style(
				style.Width(style.Fill), style.Padding(8, 12), style.Radius(10), style.Gap(6),
				style.Background(accent.Container.Alpha(0.55)),
				style.BorderWidth(1), style.BorderColor(accent.Primary.Alpha(0.45)),
			).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
					ui.Icon(lucide.RefreshCw()).Style(style.FontSize(13), style.TextColor(accent.OnContainer), style.NoShrink(true))
					title := fmt.Sprintf("来自 Loops 的待审候选修订%s：%s", idxLabel, firstNonEmptyLoopStr(cand.InsightTitle, cand.Summary))
					ui.Text(title).Style(
						style.FontSize(12), style.FontWeight(700), style.TextColor(accent.OnContainer),
						style.Grow(1), style.MinWidth(140),
					)

					switch cand.State {
					case loop.CandidateStatePromoting:
						ui.Text("正在晋升写入…").Style(style.FontSize(11.5), style.TextColor(theme.Ink2))

					case loop.CandidateStateStale:
						ui.Text("文件已更新，此候选基于旧版本").Style(style.FontSize(11.5), style.TextColor(theme.WaitFg))
						s.loopsPrimaryBtn(prefix+"-regen-"+cand.ID, "基于最新版重生成", func() {
							svc := s.LoopsService()
							if svc == nil {
								return
							}
							if cs, err := svc.Store().GetChangeSet(cand.ChangeSetID); err == nil {
								if nextCS, serr := svc.StartSolution(cs.SolutionID); serr == nil {
									s.StageChangeSetCandidates(nextCS)
									s.bumpLoopsRevOnUI()
									s.invalidateRight()
									s.invalidate()
									s.loopsToast("已基于最新文件内容重新生成候选修订")
								} else {
									s.loopsToast(serr.Error())
								}
							}
						})
						s.consoleQuietBtn(prefix+"-close-"+cand.ID, "关闭", func() {
							_ = s.RejectLoopCandidate(cand.ID)
							s.invalidateRight()
							s.invalidate()
						})

					default:
						if cand.DiffPreview != "" && !compact {
							diffLbl := "预览差异"
							if diffOpen {
								diffLbl = "收起差异"
							}
							s.consoleQuietBtn(prefix+"-diff-"+cand.ID, diffLbl, func() {
								if st.expandedCandDiff == nil {
									st.expandedCandDiff = map[string]bool{}
								}
								st.expandedCandDiff[cand.ID] = !diffOpen
								s.touchLoopsUI()
								s.invalidateRight()
								s.invalidate()
							})
						}
						if blockReason == "" {
							s.loopsPrimaryBtn(prefix+"-prom-"+cand.ID, "采纳并晋升", func() {
								if err := s.PromoteLoopCandidate(cand.ID); err != nil {
									s.loopsToast(err.Error())
								}
								s.invalidateRight()
								s.invalidate()
							})
						}
						s.consoleQuietBtn(prefix+"-rej-"+cand.ID, "驳回", func() {
							if err := s.RejectLoopCandidate(cand.ID); err != nil {
								s.loopsToast(err.Error())
							}
							s.invalidateRight()
							s.invalidate()
						})
						s.consoleQuietBtn(prefix+"-jump-"+cand.ID, "去 Loops ↗", func() {
							st.setActiveIDs(cand.LoopID, cand.InsightID)
							s.openModuleBoardPage(loopsModuleID, loopsPageID)
							s.touchLoopsUI()
							s.invalidate()
						})
					}
				})

				if blockReason != "" {
					ui.Text(blockReason).Style(style.FontSize(11.5), style.TextColor(theme.WaitFg))
				}
				if diffOpen && cand.DiffPreview != "" {
					s.renderSyntaxUnifiedDiff(prefix+"-udiff-"+cand.ID, cand.DiffPreview)
				}
			})
		}
	})
}

// ==================== FEATURE 3: NON-BLOCKING TEAM PROPOSAL RECONCILER ====================

type loopProposalReconciler struct {
	mu          sync.Mutex
	dirty       map[string]bool
	lastCheckAt map[string]time.Time
	running     bool
	lastSweepAt time.Time
}

func (s *Shell) loopReconciler() *loopProposalReconciler {
	st := s.loopsState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.reconciler == nil {
		st.reconciler = &loopProposalReconciler{
			dirty:       map[string]bool{},
			lastCheckAt: map[string]time.Time{},
		}
	}
	return st.reconciler
}

// KickLoopProposalSync schedules a non-blocking background proposal status check
// ONLY when loops.db actually holds pending proposed ChangeItems for projectID (O(1) check!).
func (s *Shell) KickLoopProposalSync(projectID string) {
	if s == nil || strings.TrimSpace(projectID) == "" || !s.isLoopsEnabled() {
		return
	}
	st := s.loopsState()
	st.mu.Lock()
	svc := st.svc
	closed := st.closed
	st.mu.Unlock()
	if closed {
		return
	}
	if svc == nil {
		// Avoid opening loops.db unless it already exists on disk.
		if s.dir == nil || strings.TrimSpace(s.dir.Path()) == "" {
			return
		}
		if _, err := os.Stat(filepath.Join(s.dir.Path(), "loops", "loops.db")); err != nil {
			return
		}
		svc = s.LoopsService()
	}
	if svc == nil || svc.Store().PendingProposalCount(projectID) == 0 {
		return
	}

	if s.team.inline || s.panel == nil {
		s.reconcileOneProjectProposals(svc, projectID)
		return
	}

	rec := s.loopReconciler()
	rec.mu.Lock()
	rec.dirty[projectID] = true
	if rec.running {
		rec.mu.Unlock()
		return
	}
	rec.running = true
	rec.mu.Unlock()

	go s.drainLoopProposalReconciler()
}

// KickAllPendingLoopProposals reconciles all projects that currently have pending Loop proposals
// (throttled to at most once every 20 seconds when called from UI refresh/open).
func (s *Shell) KickAllPendingLoopProposals(force bool) {
	if s == nil || !s.isLoopsEnabled() {
		return
	}
	svc := s.LoopsService()
	if svc == nil {
		return
	}
	pids := svc.Store().ProjectsWithPendingProposals()
	if len(pids) == 0 {
		return
	}
	rec := s.loopReconciler()
	rec.mu.Lock()
	if !force && time.Since(rec.lastSweepAt) < 3*time.Second {
		rec.mu.Unlock()
		return
	}
	rec.lastSweepAt = time.Now()
	rec.mu.Unlock()

	for _, pid := range pids {
		s.KickLoopProposalSync(pid)
	}
}

func (s *Shell) drainLoopProposalReconciler() {
	rec := s.loopReconciler()
	for {
		// Coalesce burst notifications briefly without blocking any caller.
		time.Sleep(350 * time.Millisecond)

		rec.mu.Lock()
		if len(rec.dirty) == 0 {
			rec.running = false
			rec.mu.Unlock()
			return
		}
		batch := make([]string, 0, len(rec.dirty))
		for pid := range rec.dirty {
			delete(rec.dirty, pid)
			batch = append(batch, pid)
		}
		rec.mu.Unlock()

		svc := s.LoopsService()
		if svc == nil {
			continue
		}
		for _, pid := range batch {
			if svc.Store().PendingProposalCount(pid) == 0 {
				continue
			}
			s.reconcileOneProjectProposals(svc, pid)
		}
	}
}

func (s *Shell) reconcileOneProjectProposals(svc *loop.Service, projectID string) {
	if svc == nil || projectID == "" || svc.Store().PendingProposalCount(projectID) == 0 {
		return
	}
	ctx, cancel := teamCtx(15 * time.Second)
	props, err := s.projectStore().Proposals(ctx, projectID, "")
	cancel()
	if err != nil || len(props) == 0 {
		return
	}
	decisions := make([]loop.ProposalDecision, 0, len(props))
	for _, pr := range props {
		if pr.ID == "" || pr.Status == project.ProposalPending {
			continue
		}
		decisions = append(decisions, loop.ProposalDecision{
			ProposalID: pr.ID,
			Status:     pr.Status,
			DecidedBy:  pr.DecidedBy,
			DecidedAt:  pr.DecidedAt,
		})
	}
	if len(decisions) == 0 {
		return
	}
	touched, aerr := svc.Store().ApplyProposalDecisions(projectID, decisions)
	if aerr != nil || len(touched) == 0 {
		return
	}
	s.notifyLoopProposalWriteBack(svc, touched)
}

// ObserveLoopProposalDecision immediately writes back an already-decided project.Proposal
// returned by local DecideProposal calls without an extra network round-trip.
func (s *Shell) ObserveLoopProposalDecision(projectID string, pr project.Proposal) {
	if s == nil || projectID == "" || pr.ID == "" || pr.Status == "" || pr.Status == project.ProposalPending {
		return
	}
	st := s.loopsState()
	st.mu.Lock()
	svc := st.svc
	st.mu.Unlock()
	if svc == nil {
		if s.dir == nil || strings.TrimSpace(s.dir.Path()) == "" {
			return
		}
		if _, err := os.Stat(filepath.Join(s.dir.Path(), "loops", "loops.db")); err != nil {
			return
		}
		svc = s.LoopsService()
	}
	if svc == nil || svc.Store().PendingProposalCount(projectID) == 0 {
		return
	}
	touched, err := svc.Store().ApplyProposalDecisions(projectID, []loop.ProposalDecision{{
		ProposalID: pr.ID,
		Status:     pr.Status,
		DecidedBy:  pr.DecidedBy,
		DecidedAt:  pr.DecidedAt,
	}})
	if err != nil || len(touched) == 0 {
		return
	}
	s.notifyLoopProposalWriteBack(svc, touched)
}

func (s *Shell) notifyLoopProposalWriteBack(svc *loop.Service, touchedCSIDs []string) {
	resolvedCnt, rejectedCnt := 0, 0
	for _, csID := range touchedCSIDs {
		if cs, err := svc.Store().GetChangeSet(csID); err == nil {
			switch cs.Status {
			case loop.ChangeSetApplied:
				resolvedCnt++
			case loop.ChangeSetRejected, loop.ChangeSetPartiallyApplied:
				rejectedCnt++
			}
		}
	}
	snap := s.buildLoopsSnapshot()
	st := s.loopsState()
	st.snap.Store(snap)
	s.onMain(func() {
		st.revSig.Set(st.revSig.Peek() + 1)
		switch {
		case resolvedCnt > 0:
			s.loopsToast(s.tr("团队提案已审批通过，对应 Loop 建议已自动流转为「已解决」", "Proposal approved; Loop insight marked resolved"))
		case rejectedCnt > 0:
			s.loopsToast(s.tr("团队提案已被驳回，可在 Loops 建议详情中修订草稿并重新提交", "Proposal rejected; revise and re-propose in Loops"))
		}
		s.invalidate()
	})
}

func (s *Shell) rekeyLoopsProject(oldID, newID string) {
	if s == nil || oldID == "" || newID == "" || oldID == newID {
		return
	}
	st := s.loopsState()
	st.mu.Lock()
	svc := st.svc
	st.mu.Unlock()
	if svc == nil {
		if s.dir == nil || strings.TrimSpace(s.dir.Path()) == "" {
			return
		}
		if _, err := os.Stat(filepath.Join(s.dir.Path(), "loops", "loops.db")); err != nil {
			return
		}
		svc = s.LoopsService()
	}
	if svc == nil {
		return
	}
	if err := svc.Store().RekeyProject(oldID, newID); err == nil {
		s.bumpLoopsRevFromBG()
	}
}

var _ = slices.Contains[[]string, string]
