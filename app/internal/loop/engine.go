package loop

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"agentlite/internal/project"
)

// ProjectProvider enumerates all projects currently accessible on this computer.
type ProjectProvider func() []ProjectRef

// RunDigestHook receives non-empty Loop run summaries so the host can publish a FeedPost.
type RunDigestHook func(l Loop, run RunRecord, metrics []MetricSpec, newInsights []Insight)

// Service orchestrates local-first cross-project Loop runs, hardware evidence
// verification, A/B solution generation, and staged internal ChangeSets.
type Service struct {
	store      *Store
	projectsFn ProjectProvider
	llmMu      sync.RWMutex
	llmFn      LLMFunc
	digestFn   RunDigestHook
	nowFn      func() time.Time

	runMu    sync.Mutex
	runLocks map[string]*sync.Mutex
}

func NewService(store *Store, projectsFn ProjectProvider) *Service {
	return &Service{
		store:      store,
		projectsFn: projectsFn,
		nowFn:      func() time.Time { return time.Now().UTC() },
		runLocks:   map[string]*sync.Mutex{},
	}
}

func (svc *Service) Store() *Store { return svc.store }
func (svc *Service) SetLLM(fn LLMFunc) {
	svc.llmMu.Lock()
	svc.llmFn = fn
	svc.llmMu.Unlock()
}
func (svc *Service) getLLM() LLMFunc {
	svc.llmMu.RLock()
	defer svc.llmMu.RUnlock()
	return svc.llmFn
}
func (svc *Service) SetDigestHook(fn RunDigestHook) { svc.digestFn = fn }
func (svc *Service) SetClock(fn func() time.Time)   { svc.nowFn = fn }

func (svc *Service) lockLoop(loopID string) *sync.Mutex {
	svc.runMu.Lock()
	defer svc.runMu.Unlock()
	m := svc.runLocks[loopID]
	if m == nil {
		m = &sync.Mutex{}
		svc.runLocks[loopID] = m
	}
	return m
}

func (svc *Service) AccessibleProjects() []ProjectRef {
	if svc.projectsFn == nil {
		return nil
	}
	return svc.projectsFn()
}

// NonVaultProjects returns accessible projects excluding isolated vaults (for default "all projects" scope).
func (svc *Service) NonVaultProjects() []ProjectRef {
	all := svc.AccessibleProjects()
	out := make([]ProjectRef, 0, len(all))
	for _, p := range all {
		if !p.Isolated {
			out = append(out, p)
		}
	}
	return out
}

// ListOverviews returns dashboard LoopOverview cards (optionally filtered to a single projectID).
func (svc *Service) ListOverviews(projectID string) ([]LoopOverview, error) {
	loops, err := svc.store.ListLoops()
	if err != nil {
		return nil, err
	}
	projects := svc.AccessibleProjects()
	projMap := map[string]ProjectRef{}
	for _, p := range projects {
		projMap[p.ID] = p
	}
	var out []LoopOverview
	for _, l := range loops {
		if projectID != "" {
			if p, ok := projMap[projectID]; ok {
				if !l.CoversProjectRef(p) {
					continue
				}
			} else if !l.CoversProject(projectID) {
				continue
			}
		}
		ov, err := svc.BuildOverview(l)
		if err != nil {
			continue
		}
		out = append(out, ov)
	}
	return out, nil
}

func (svc *Service) BuildOverview(l Loop) (LoopOverview, error) {
	metrics, _ := svc.store.ListMetricSpecs(l.ID)
	active, _ := svc.store.ListInsights(l.ID, InsightActive)
	counts, _ := svc.store.CountInsightsByStatus(l.ID)
	rubCard, _ := svc.store.PendingRubricSuggestion(l.ID)

	inReview := 0
	var top []Insight
	for _, ins := range active {
		hasReview := false
		for _, sol := range ins.Solutions {
			if sol.LatestChangeSet != nil && (sol.LatestChangeSet.Status == ChangeSetInReview || sol.LatestChangeSet.Status == ChangeSetProposed) {
				hasReview = true
				break
			}
		}
		if hasReview {
			inReview++
		}
		if len(top) < 3 {
			top = append(top, ins)
		}
	}

	// Dynamically keep Loop health & summary synchronized with current active insights
	// so archiving or resolving an insight never leaves contradictory card counters!
	if l.RunCount > 0 {
		var latestResults []MetricResult
		for _, sp := range metrics {
			if sp.LatestRes != nil {
				latestResults = append(latestResults, *sp.LatestRes)
			}
		}
		l.Health, l.HealthReason = synthesizeLiveOverviewHealth(l, active, metrics, latestResults)
	}

	return LoopOverview{
		Loop:              l,
		Metrics:           metrics,
		SuggestionsCount:  len(active),
		InReviewCount:     inReview,
		ResolvedCount:     counts[InsightResolved],
		DismissedCount:    counts[InsightDismissed],
		SnoozedCount:      counts[InsightSnoozed],
		QueuedCount:       max(counts[InsightQueued], l.QueuedCount),
		TopInsights:       top,
		PendingRubricCard: rubCard,
	}, nil
}

// RunDueLoops checks active scheduled Loops and runs any whose NextRunAt has arrived.
func (svc *Service) RunDueLoops(ctx context.Context) []RunRecord {
	loops, err := svc.store.ListLoops()
	if err != nil {
		return nil
	}
	now := svc.nowFn()
	var records []RunRecord
	for _, l := range loops {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		if l.Status != StatusActive || l.SchedulePreset == "manual" {
			continue
		}
		if l.NextRunAt != nil && l.NextRunAt.After(now) {
			continue
		}
		baseCtx := ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		loopCtx, cancel := context.WithTimeout(baseCtx, 45*time.Second)
		rec, err := svc.RunLoop(loopCtx, l.ID, false)
		cancel()
		if err != nil {
			errRec := RunRecord{
				ID:         "run_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""),
				LoopID:     l.ID,
				Kind:       "incremental",
				Status:     "error",
				Summary:    "巡检执行异常：" + err.Error(),
				StartedAt:  now,
				FinishedAt: svc.nowFn(),
			}
			_ = svc.commitErrorRun(l, errRec)
			records = append(records, errRec)
			continue
		}
		records = append(records, rec)
	}
	return records
}

func computeLoopConfigHash(l Loop, specs []MetricSpec) string {
	var sb strings.Builder
	sb.WriteString(l.Domain)
	sb.WriteByte('\n')
	sb.WriteString(l.Objective)
	sb.WriteByte('\n')
	sb.WriteString(l.RubricMD)
	sb.WriteByte('\n')
	sb.WriteString(strings.Join(l.MustReport, ","))
	sb.WriteByte('\n')
	for _, sp := range specs {
		b, _ := json.Marshal(sp.Def)
		sb.WriteString(sp.ID)
		sb.WriteByte(':')
		sb.WriteString(itoa(sp.Version))
		sb.WriteByte(':')
		sb.Write(b)
		sb.WriteByte('\n')
	}
	if semCfg := EffectiveSemanticConfig(l); semCfg.Enabled {
		sb.WriteString("sem:")
		sb.WriteString(semCfg.PromptHash)
		sb.WriteByte('\n')
	}
	return HashString(sb.String())
}

// RunLoop executes the 6-phase single-writer inspection pipeline for loopID.
func (svc *Service) RunLoop(ctx context.Context, loopID string, manual bool) (RunRecord, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return RunRecord{}, err
		}
	}
	mu := svc.lockLoop(loopID)
	mu.Lock()
	defer mu.Unlock()

	l, err := svc.store.GetLoop(loopID)
	if err != nil {
		return RunRecord{}, err
	}
	started := svc.nowFn()
	runKind := "incremental"
	if l.RunCount == 0 {
		runKind = "baseline"
	} else if manual {
		runKind = "manual"
	}
	runID := "run_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
	specs, _ := svc.store.ListMetricSpecs(l.ID)
	cfgHash := computeLoopConfigHash(l, specs)
	semCfg := EffectiveSemanticConfig(l)
	dueSemantic := semCfg.Enabled && svc.store.HasDueSemantic(l.ID, started)
	accessible := svc.AccessibleProjects()

	// Check time-based metrics against LastEvaluatedAt (NOT LastRunAt) so gate_closed skips never starve deadlines!
	evalBase := l.LastEvaluatedAt
	if evalBase == nil {
		evalBase = l.LastRunAt
	}
	timeSensitiveDue := hasTimeWindowMetric(specs) && (evalBase == nil || started.Sub(*evalBase) >= 6*time.Hour)

	// Fast 0-Token Stat Pre-Gate (<2ms for 300 unchanged files: zero file opens, zero regex passes!).
	if !manual && l.RunCount > 0 && !timeSensitiveDue && !dueSemantic {
		statEntries, missingRoots := QuickStatProjects(l, accessible)
		if missingRoots == 0 && svc.quickStatUnchanged(l.ID, cfgHash, statEntries) {
			rec := RunRecord{
				ID:         runID,
				LoopID:     l.ID,
				Kind:       runKind,
				Status:     "gate_closed",
				GateReason: "无新增或变更的项目文件、表格记录或规则配置，跳过巡检（消耗 0 Token）",
				TokensUsed: 0,
				Summary:    "0-Token 门禁休眠",
				StartedAt:  started,
				FinishedAt: svc.nowFn(),
			}
			_ = svc.commitGateClosed(l, rec)
			return rec, nil
		}
	}

	// Phase 0: Full read-only snapshot across covered projects + content-hash cursor verification.
	snap := ScanProjects(l, accessible, started)
	if ctx != nil && ctx.Err() != nil {
		return RunRecord{}, ctx.Err()
	}

	changedSources, err := svc.diffCursors(l.ID, cfgHash, snap)
	if err != nil {
		return RunRecord{}, err
	}
	if !manual && l.RunCount > 0 && changedSources == 0 && !timeSensitiveDue && !dueSemantic {
		rec := RunRecord{
			ID:         runID,
			LoopID:     l.ID,
			Kind:       runKind,
			Status:     "gate_closed",
			GateReason: "文件时间戳更新但内容哈希与规则未发生变化，跳过巡检（消耗 0 Token）",
			TokensUsed: 0,
			Summary:    "0-Token 门禁休眠",
			StartedAt:  started,
			FinishedAt: svc.nowFn(),
		}
		_ = svc.commitGateClosedAndRefreshStat(l, rec, cfgHash, snap)
		return rec, nil
	}

	// Phase 0.5 & Phase 1: Incremental Fact Register + Deterministic SQLite Metric Evaluation.
	tokensUsed, err := svc.store.RefreshFactRegister(ctx, l, snap, nil)
	if err != nil {
		return RunRecord{}, err
	}
	metricResults, err := svc.store.EvaluateMetrics(l, specs, snap, runID)
	if err != nil {
		return RunRecord{}, err
	}

	// Phase 2: Lead Discovery -> Optional On-Demand Flash Semantic Pass -> Hardware Go Evidence Verification -> Anti-Nag & Rubric Filtering.
	dismissedKeys := svc.loadDismissedKeys(l.ID)
	existingActive, _ := svc.store.ListInsights(l.ID, InsightActive)
	facts, _ := svc.store.listScopedFactsForSnapshot(l, snap)

	rawCandidates := discoverGroundedInsights(l, snap, facts, started)
	semCandidates, semRetainDocs, semStats := svc.runSemanticPass(ctx, l, snap, semCfg, started)
	tokensUsed += semStats.TokensUsed
	rawCandidates = append(rawCandidates, semCandidates...)

	var detVerified []Insight
	var semVerified []Insight
	filteredByRubric := 0

	for _, cand := range rawCandidates {
		if dismissedKeys[cand.DedupeKey] {
			continue
		}
		if isSuppressedByRubric(l, cand) {
			filteredByRubric++
			continue
		}
		if !VerifyInsightEvidence(cand, snap) {
			continue
		}
		if cand.RuleID == "ai-semantic-finding" {
			semVerified = append(semVerified, cand)
		} else {
			detVerified = append(detVerified, cand)
		}
	}

	sortInsightsByPriority(detVerified)
	sortInsightsByPriority(semVerified)

	maxNew := MaxIncrementalInsights
	semCap := 1
	if runKind == "baseline" {
		maxNew = MaxBaselineInsights
		semCap = 4
	}

	stillPresent := map[string]Insight{}
	var brandNew []Insight
	var queuedOverflow []Insight
	existingMap := map[string]Insight{}
	for _, ex := range existingActive {
		existingMap[ex.DedupeKey] = ex
	}

	// Deterministic findings take first claim so LLM semantic findings never crowd out deterministic alerts;
	// if semantic findings exist, reserve up to 1 slot (incremental) / 2 slots (baseline) when needed, queueing overflow.
	detBudget := maxNew
	if len(semVerified) > 0 && len(detVerified) >= maxNew {
		reserve := 1
		if runKind == "baseline" && len(semVerified) >= 2 {
			reserve = 2
		}
		detBudget = max(1, maxNew-reserve)
	}
	for _, cand := range detVerified {
		if _, exists := existingMap[cand.DedupeKey]; exists {
			stillPresent[cand.DedupeKey] = cand
		} else if len(brandNew) < detBudget {
			brandNew = append(brandNew, cand)
		} else {
			cand.Status = InsightQueued
			queuedOverflow = append(queuedOverflow, cand)
		}
	}
	semAdded := 0
	for _, cand := range semVerified {
		if _, exists := existingMap[cand.DedupeKey]; exists {
			stillPresent[cand.DedupeKey] = cand
		} else if len(brandNew) < maxNew && semAdded < max(semCap, maxNew-len(brandNew)) {
			brandNew = append(brandNew, cand)
			semAdded++
		} else {
			cand.Status = InsightQueued
			queuedOverflow = append(queuedOverflow, cand)
		}
	}
	// If deterministic overflowed earlier because we reserved room, backfill any unused slot from queuedOverflow!
	for len(brandNew) < maxNew && len(queuedOverflow) > 0 {
		next := queuedOverflow[0]
		queuedOverflow = queuedOverflow[1:]
		next.Status = InsightActive
		brandNew = append(brandNew, next)
	}

	// Combine active list (preserving insights whose source project is temporarily offline,
	// deferred in semantic retry, or un-rechecked because SemanticMode is currently off!)
	var finalActive []Insight
	for _, ex := range existingActive {
		if upd, ok := stillPresent[ex.DedupeKey]; ok {
			upd.ID = ex.ID
			upd.Liked = ex.Liked
			upd.CreatedAt = ex.CreatedAt
			upd.Solutions = ex.Solutions
			finalActive = append(finalActive, upd)
		} else if insightHasOfflineProject(ex, snap.OfflineProjectIDs) ||
			insightInRetainedSemanticDocs(ex, semRetainDocs) ||
			(!semCfg.Enabled && ex.RuleID == "ai-semantic-finding" && !dismissedKeys[ex.DedupeKey] && !isSuppressedByRubric(l, ex) && semanticInsightEvidenceStillPresent(ex, snap)) {
			stillPresent[ex.DedupeKey] = ex
			finalActive = append(finalActive, ex)
		}
	}
	finalActive = append(finalActive, brandNew...)
	sortInsightsByPriority(finalActive)
	for i := range finalActive {
		finalActive[i].Rank = i + 1
		// Pre-build pure-Go contrasting A/B Solutions (anchored with BaseHash & BaseContent)
		// for all active insights (<=8) so clicking any rank renders in <2ms with 0 disk scan!
		if len(finalActive[i].Solutions) == 0 {
			finalActive[i].Solutions = buildContrastingSolutions(finalActive[i], snap)
		}
	}

	// Phase 3: Compute Loop Health & concise diagnosis tooltip (respecting Metric Direction!).
	health, healthReason := synthesizeLoopHealth(l, finalActive, specs, metricResults, snap)

	// Phase 5: Single-Writer Atomic SQLite Commit.
	finished := svc.nowFn()
	summary := fmt.Sprintf("扫描 %d 个项目 / %d 份文件，发现 %d 项新建议（当前待处理 %d 项）",
		len(snap.Projects), len(snap.Files), len(brandNew), len(finalActive))
	if semCfg.Enabled && semStats.EligibleDocs > 0 {
		summary += fmt.Sprintf(" · AI 语义：%d 份模型核查 / %d 份命中缓存", semStats.LLMCalls, semStats.CacheHits)
		if len(semRetainDocs) > 0 {
			summary += fmt.Sprintf("（另有 %d 份待后续轮次续扫）", len(semRetainDocs))
		}
	}
	if len(queuedOverflow) > 0 {
		summary += fmt.Sprintf("，另有 %d 项候选排队待展示", len(queuedOverflow))
	}
	rec := RunRecord{
		ID:          runID,
		LoopID:      l.ID,
		Kind:        runKind,
		Status:      "completed",
		TokensUsed:  tokensUsed,
		NewInsights: len(brandNew),
		Summary:     summary,
		StartedAt:   started,
		FinishedAt:  finished,
	}

	persistedIDs, err := svc.commitFullRun(l, cfgHash, snap, rec, metricResults, existingActive, stillPresent, finalActive, queuedOverflow, health, healthReason, filteredByRubric)
	if err != nil {
		return RunRecord{}, err
	}
	for i := range brandNew {
		if pid, ok := persistedIDs[brandNew[i].DedupeKey]; ok {
			brandNew[i].ID = pid
		}
	}

	if svc.digestFn != nil && (len(brandNew) > 0 || hasMetricRegression(specs, metricResults)) {
		updatedLoop, _ := svc.store.GetLoop(l.ID)
		updatedMetrics, _ := svc.store.ListMetricSpecs(l.ID)
		svc.digestFn(updatedLoop, rec, updatedMetrics, brandNew)
	}
	return rec, nil
}

func insightHasOfflineProject(ins Insight, offline map[string]bool) bool {
	if len(offline) == 0 {
		return false
	}
	for _, pid := range ins.ProjectIDs {
		if offline[pid] {
			return true
		}
	}
	return false
}

func insightInRetainedSemanticDocs(ins Insight, retained map[string]bool) bool {
	if ins.RuleID != "ai-semantic-finding" || len(retained) == 0 {
		return false
	}
	for _, ev := range ins.Evidence {
		if retained[ev.ProjectID+"::"+ev.Path] {
			return true
		}
	}
	return false
}

// EnsureSolutions builds A/B Solutions lazily if an insight was imported or lacked solutions,
// using insert-only persistence so concurrent or human-edited solutions are never overwritten.
func (svc *Service) EnsureSolutions(insightID string) (Insight, error) {
	ins, err := svc.store.GetInsight(insightID)
	if err != nil {
		return Insight{}, err
	}
	if len(ins.Solutions) > 0 {
		return ins, nil
	}
	l, err := svc.store.GetLoop(ins.LoopID)
	if err != nil {
		return Insight{}, err
	}
	snap := ScanProjects(l, svc.AccessibleProjects(), svc.nowFn())
	sols := buildContrastingSolutions(ins, snap)
	if err := svc.store.InsertSolutionsIfAbsent(ins.ID, sols); err != nil {
		return Insight{}, err
	}
	return svc.store.GetInsight(ins.ID)
}

// StartSolution drafts a staged internal ChangeSet ("Business PR") anchored to the
// original base snapshot captured when DraftContent was generated, running 3-way
// Merge3Text against current live files so intermediate user edits are preserved!
func (svc *Service) StartSolution(solutionID string) (ChangeSet, error) {
	sol, err := svc.store.GetSolution(solutionID)
	if err != nil {
		return ChangeSet{}, err
	}
	ins, err := svc.store.GetInsight(sol.InsightID)
	if err != nil {
		return ChangeSet{}, err
	}
	l, err := svc.store.GetLoop(ins.LoopID)
	if err != nil {
		return ChangeSet{}, err
	}
	snap := ScanProjects(l, svc.AccessibleProjects(), svc.nowFn())

	rev := 1
	csID := ""
	if prev, err := svc.store.LatestChangeSet(sol.ID); err == nil {
		rev = prev.Rev + 1
		// Reuse row ONLY if still drafting/in_review/stale; never overwrite applied/proposed history!
		if prev.Status == ChangeSetInReview || prev.Status == ChangeSetDrafting || prev.Status == ChangeSetStale {
			csID = prev.ID
		}
	}

	copyMD := BuildActionPackForSolution(l, ins, sol)
	csStatus := ChangeSetInReview

	var items []ChangeItem
	if sol.TargetProjectID != "" && sol.TargetPath != "" && (sol.DraftContent != "" || sol.EditOpsJSON != "") {
		liveContent := ""
		liveHash := ""
		var liveSF ScannedFile
		hasLiveSF := false
		projTitle := sol.TargetProjectID
		for _, p := range snap.Projects {
			if p.ID == sol.TargetProjectID {
				projTitle = p.Title
				break
			}
		}
		for _, f := range snap.Files {
			if f.ProjectID == sol.TargetProjectID && f.RelPath == sol.TargetPath {
				liveContent = f.Content
				liveHash = f.ContentHash
				liveSF = f
				hasLiveSF = true
				break
			}
		}

		origBase := sol.BaseContent
		origBaseHash := sol.BaseHash
		if origBase == "" && origBaseHash == "" {
			origBase = liveContent
			origBaseHash = liveHash
		}

		isBinaryOffice := sol.DeliverableKind == DeliverOfficePatch ||
			(hasLiveSF && (liveSF.Ext == ".docx" || liveSF.Ext == ".xlsx" || liveSF.Ext == ".pptx"))
		isStudioSheets := hasLiveSF && liveSF.StudioKind == "sheets"

		proposedForLive := sol.DraftContent
		itemState := "staged"
		diffLabel := sol.TargetPath
		if isBinaryOffice || isStudioSheets {
			diffLabel = sol.TargetPath + " (结构化文本投影对比)"
		}
		diffText := BuildUnifiedDiffPreview(diffLabel, liveContent, proposedForLive)

		if isBinaryOffice || isStudioSheets {
			// Never run 3-way line merge on binary .docx/.xlsx archives!
			if origBaseHash != "" && liveHash != "" && liveHash != origBaseHash {
				itemState = "conflict"
				csStatus = ChangeSetStale
				diffText = "--- a/" + diffLabel + "\n+++ b/" + diffLabel + "\n@@ 文件已变更 @@\n! 目标 Office / Studio 表格文件在草稿生成后已被修改，请点击重新生成最新候选修订。\n"
			}
		} else if liveContent != "" && origBase != "" && liveContent != origBase {
			mergedNow, clean := project.Merge3Text(origBase, liveContent, sol.DraftContent)
			if clean {
				proposedForLive = mergedNow
				diffText = BuildUnifiedDiffPreview(sol.TargetPath, liveContent, proposedForLive)
			} else {
				itemState = "conflict"
				csStatus = ChangeSetStale
				diffText = mergedNow
			}
		}

		kind := sol.DeliverableKind
		if kind == "" || kind == DeliverCopyPack {
			kind = DeliverProposalDiff
		}
		if hasLiveSF && (liveSF.StudioKind == "docs" || liveSF.StudioKind == "sheets") {
			kind = DeliverStudioPatch
		} else if isBinaryOffice {
			kind = DeliverOfficePatch
		} else if strings.HasSuffix(sol.TargetPath, "doc.json") || strings.HasSuffix(sol.TargetPath, "sheet.json") || strings.HasSuffix(sol.TargetPath, "deck.json") {
			kind = DeliverStudioPatch
		}
		items = append(items, ChangeItem{
			Kind:            kind,
			Title:           fmt.Sprintf("修订 %s / %s", projTitle, sol.TargetPath),
			ProjectID:       sol.TargetProjectID,
			ProjectTitle:    projTitle,
			TargetPath:      sol.TargetPath,
			BaseHash:        liveHash,
			BaseContent:     liveContent,
			ProposedContent: proposedForLive,
			EditOpsJSON:     sol.EditOpsJSON,
			DiffPreview:     diffText,
			CopyPackMD:      copyMD,
			State:           itemState,
		})
	}

	if len(items) == 0 {
		items = append(items, ChangeItem{
			Kind:       DeliverCopyPack,
			Title:      "行动方案与成稿包（" + sol.Title + "）",
			ProjectID:  sol.TargetProjectID,
			CopyPackMD: copyMD,
			State:      "staged",
		})
	}

	cs := ChangeSet{
		ID:         csID,
		LoopID:     l.ID,
		InsightID:  ins.ID,
		SolutionID: sol.ID,
		Rev:        rev,
		Status:     csStatus,
		Items:      items,
	}
	return svc.store.SaveChangeSet(cs)
}

// ReproposeChangeSet creates a new rev+1 ChangeSet re-anchored on live files for a
// previously rejected, withdrawn, or partially applied ChangeSet without erasing
// the historical rejected decision record.
func (svc *Service) ReproposeChangeSet(csID string) (ChangeSet, error) {
	prev, err := svc.store.GetChangeSet(csID)
	if err != nil {
		return ChangeSet{}, err
	}
	if prev.Status == ChangeSetProposed {
		return ChangeSet{}, fmt.Errorf("当前已有待审批提案，请等待审批结果或先撤回原提案")
	}
	return svc.StartSolution(prev.SolutionID)
}

// BuildActionPackForSolution dynamically renders a fresh copyable Markdown action pack
// reflecting the latest Solution title, summary, SpecMD, draft, and verified Evidence.
func BuildActionPackForSolution(l Loop, ins Insight, sol Solution) string {
	if strings.TrimSpace(sol.CopyPackMD) != "" {
		return sol.CopyPackMD
	}
	return buildActionBriefMarkdown(l, ins, sol)
}

// MergeChangeItem applies 3-way project.Merge3Text against liveOnDiskContent
// (normalizing CRLF line endings so Windows/Excel files never trigger false conflicts).
func MergeChangeItem(it ChangeItem, liveOnDiskContent string) (merged string, conflict bool) {
	normBase := strings.ReplaceAll(it.BaseContent, "\r\n", "\n")
	normLive := strings.ReplaceAll(liveOnDiskContent, "\r\n", "\n")
	normProp := strings.ReplaceAll(it.ProposedContent, "\r\n", "\n")
	useCRLF := strings.Contains(liveOnDiskContent, "\r\n")

	restore := func(s string) string {
		if useCRLF {
			return strings.ReplaceAll(s, "\n", "\r\n")
		}
		return s
	}

	if normBase == "" && normLive == "" {
		return restore(normProp), false
	}
	if normLive == normBase {
		return restore(normProp), false
	}
	mergedText, clean := project.Merge3Text(normBase, normLive, normProp)
	return restore(mergedText), !clean
}

// VerifyInsightEvidence enforces hardware-level anti-hallucination: every cited
// Evidence item MUST exist in snap with matching ContentHash, SpanHash, and verbatim Excerpt.
func VerifyInsightEvidence(ins Insight, snap WorkspaceSnapshot) bool {
	if len(ins.Evidence) == 0 {
		return false
	}
	filesByKey := make(map[string]ScannedFile, len(snap.Files))
	for _, f := range snap.Files {
		filesByKey[f.ProjectID+"::"+f.RelPath] = f
	}
	for _, ev := range ins.Evidence {
		sf, ok := filesByKey[ev.ProjectID+"::"+ev.Path]
		if !ok || sf.ContentHash != ev.ContentHash {
			return false
		}
		if ev.State == "unreadable" {
			if sf.Readable {
				return false
			}
			continue
		}
		if !sf.Readable {
			return false
		}
		cleanExcerpt := strings.TrimSpace(ev.Excerpt)
		if cleanExcerpt == "" || cleanExcerpt == "(空文档)" {
			return false
		}
		if ev.SpanHash != "" && ev.SpanHash != HashString(ev.Excerpt) {
			return false
		}
		needle := strings.TrimSuffix(cleanExcerpt, "…")
		if needle == "" || !strings.Contains(sf.Content, needle) {
			return false
		}
		if ev.LocatorKind == "lines" && ev.LineStart > 0 && ev.LineStart <= len(sf.Lines) {
			lo := max(0, ev.LineStart-3)
			hi := min(len(sf.Lines), max(ev.LineEnd, ev.LineStart)+2)
			window := strings.Join(sf.Lines[lo:hi], "\n")
			if !strings.Contains(window, needle) {
				return false
			}
		}
	}
	return true
}

const configCursorKey = "__loop_config__"

func (svc *Service) quickStatUnchanged(loopID, cfgHash string, entries []QuickStatEntry) bool {
	rows, err := svc.store.db.Query("SELECT source_key, content_hash, mod_unix, file_size FROM cursors WHERE loop_id=?", loopID)
	if err != nil {
		return false
	}
	defer rows.Close()

	type curMeta struct {
		hash string
		mod  int64
		size int64
	}
	prev := map[string]curMeta{}
	for rows.Next() {
		var k, h string
		var mod, sz int64
		if rows.Scan(&k, &h, &mod, &sz) == nil {
			prev[k] = curMeta{hash: h, mod: mod, size: sz}
		}
	}
	cfgCur, ok := prev[configCursorKey]
	if !ok || cfgCur.hash != cfgHash {
		return false
	}
	delete(prev, configCursorKey)
	if len(prev) != len(entries) {
		return false
	}
	for _, e := range entries {
		c, exists := prev[e.SourceKey]
		if !exists || c.size < 0 || c.mod != e.ModUnix || c.size != e.Size {
			return false
		}
	}
	return true
}

func (svc *Service) diffCursors(loopID, cfgHash string, snap WorkspaceSnapshot) (int, error) {
	rows, err := svc.store.db.Query("SELECT source_key, content_hash FROM cursors WHERE loop_id=?", loopID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	prev := map[string]string{}
	for rows.Next() {
		var k, h string
		if err := rows.Scan(&k, &h); err == nil {
			prev[k] = h
		}
	}
	changed := 0
	if prev[configCursorKey] != cfgHash {
		changed++
	}
	delete(prev, configCursorKey)

	seen := map[string]bool{}
	for _, f := range snap.Files {
		seen[f.SourceKey] = true
		if oldH, ok := prev[f.SourceKey]; !ok || oldH != f.ContentHash {
			changed++
		}
	}
	for k := range prev {
		if !seen[k] {
			changed++
		}
	}
	return changed, nil
}

func hasTimeWindowMetric(specs []MetricSpec) bool {
	for _, sp := range specs {
		if sp.Def.Op == "stale_files" {
			return true
		}
		for _, flt := range sp.Def.Filters {
			if flt.Op == "older_than_days" || flt.Op == "within_days" {
				return true
			}
		}
	}
	return false
}

func (svc *Service) loadDismissedKeys(loopID string) map[string]bool {
	out := map[string]bool{}
	rows, err := svc.store.db.Query("SELECT dedupe_key FROM insights WHERE loop_id=? AND status IN ('dismissed','snoozed')", loopID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		if rows.Scan(&k) == nil {
			out[k] = true
		}
	}
	return out
}

func isSuppressedByRubric(l Loop, cand Insight) bool {
	for _, mr := range l.MustReport {
		if mr != "" && strings.EqualFold(mr, cand.RuleID) {
			return false
		}
	}
	ruleLabel := RuleDisplayName(cand.RuleID)
	for _, line := range strings.Split(l.RubricMD, "\n") {
		clean := strings.TrimSpace(line)
		for _, prefix := range []string{"忽略「", "针对「"} {
			idx := strings.Index(clean, prefix)
			if idx < 0 {
				continue
			}
			if prefix == "针对「" && !containsAny(clean, "忽略", "不报", "屏蔽", "跳过", "mute", "ignore") {
				continue
			}
			start := idx + len(prefix)
			end := strings.Index(clean[start:], "」")
			if end > 0 {
				pat := strings.TrimSpace(clean[start : start+end])
				if pat != "" && (strings.EqualFold(pat, cand.RuleID) ||
					(ruleLabel != "" && strings.EqualFold(pat, ruleLabel)) ||
					strings.Contains(cand.Title, pat)) {
					return true
				}
			}
		}
	}
	return false
}

func discoverGroundedInsights(l Loop, snap WorkspaceSnapshot, facts []Fact, now time.Time) []Insight {
	var out []Insight
	filesByKey := map[string]ScannedFile{}
	for _, f := range snap.Files {
		filesByKey[f.ProjectID+"::"+f.RelPath] = f
	}
	multiProj := len(snap.Projects) > 1

	// 1. Cross-project & cross-document numerical/pricing/SLA contradictions
	if l.Domain == "kb" || l.Domain == "custom" || l.Domain == "sales" || l.Domain == "legal" {
		for _, cp := range snap.Conflicts {
			dedupe := fmt.Sprintf("conflict::%s::%s::%s::%s::%s::%s",
				cp.Key, cp.Left.Unit, cp.Left.ProjectID, cp.Left.RelPath, cp.Right.ProjectID, cp.Right.RelPath)
			ev1 := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: cp.Left.ProjectID, ProjectTitle: cp.Left.ProjectTitle, Path: cp.Left.RelPath,
				LocatorKind: "lines", LocatorLabel: fmt.Sprintf("%s:L%d", cp.Left.RelPath, cp.Left.LineNum),
				LineStart: cp.Left.LineNum, LineEnd: cp.Left.LineNum,
				RowKey:      cp.Left.RawVal,
				ContentHash: cp.Left.ContentHash, SpanHash: HashString(cp.Left.LineExcerpt),
				Excerpt: cp.Left.LineExcerpt, State: "current", ObservedAt: now,
			}
			ev2 := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: cp.Right.ProjectID, ProjectTitle: cp.Right.ProjectTitle, Path: cp.Right.RelPath,
				LocatorKind: "lines", LocatorLabel: fmt.Sprintf("%s:L%d", cp.Right.RelPath, cp.Right.LineNum),
				LineStart: cp.Right.LineNum, LineEnd: cp.Right.LineNum,
				RowKey:      cp.Right.RawVal,
				ContentHash: cp.Right.ContentHash, SpanHash: HashString(cp.Right.LineExcerpt),
				Excerpt: cp.Right.LineExcerpt, State: "current", ObservedAt: now,
			}
			cat := CategoryPapercut
			prio := PriorityMedium
			if cp.Left.ProjectID != cp.Right.ProjectID {
				cat = CategoryBigIdea
				prio = PriorityHigh
			}
			pids := uniqueStrings(cp.Left.ProjectID, cp.Right.ProjectID)
			out = append(out, Insight{
				ID: "ins_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				DedupeKey: dedupe, RuleID: "cross-doc-number-conflict",
				Category: cat, Priority: prio,
				Title: fmt.Sprintf("「%s」跨文档口径不一致：%s vs %s", cp.Key, cp.Left.RawVal, cp.Right.RawVal),
				Body: fmt.Sprintf("在《%s / %s》中「%s」记录为 %s [1]，但在《%s / %s》中记录为 %s [2]，对外沟通或执行时易造成报价与承诺冲突。",
					cp.Left.ProjectTitle, cp.Left.RelPath, cp.Key, cp.Left.RawVal,
					cp.Right.ProjectTitle, cp.Right.RelPath, cp.Right.RawVal),
				TimelineMD: fmt.Sprintf("1. **提取跨项目关键数值指标**：扫描 %d 个关联项目的文档与表格。\n2. **核对同名业务字段**：定位到「%s」在两处现行文档中存在不同数值（`%s` vs `%s`）。\n3. **原文哈希复核**：两处行级摘录哈希校验通过。",
					len(snap.Projects), cp.Key, cp.Left.RawVal, cp.Right.RawVal),
				ProjectIDs: pids,
				Citations: []CitationRef{
					{Index: 1, EvidenceID: ev1.ID, Claim: cp.Left.LocatorSummary()},
					{Index: 2, EvidenceID: ev2.ID, Claim: cp.Right.LocatorSummary()},
				},
				Evidence:  []Evidence{ev1, ev2},
				Status:    InsightActive,
				CreatedAt: now, UpdatedAt: now,
			})
		}
	}

	// 2. Sales: Stalled late-stage deals
	if l.Domain == "sales" || l.Domain == "custom" {
		for _, row := range snap.Rows {
			stage := row.Fields["stage"]
			lastContact := firstNonEmpty(row.Fields["last_contact"], row.Fields["updated_at"])
			client := firstNonEmpty(row.Fields["client"], row.Fields["title"])
			if client == "" || stage == "" || strings.TrimSpace(row.RawExcerpt) == "" {
				continue
			}
			if !containsAny(strings.ToLower(stage), "报价", "谈判", "试用", "续约", "proposal", "negotiation") {
				continue
			}
			stalledDays := 0
			if dt, ok := parseFlexibleDate(lastContact); ok {
				stalledDays = int(now.Sub(dt).Hours() / 24.0)
			} else if lastContact == "" {
				stalledDays = 15
			}
			if stalledDays <= 14 {
				continue
			}
			ev := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: row.ProjectID, ProjectTitle: row.ProjectTitle, Path: row.RelPath,
				LocatorKind: "table_row", LocatorLabel: fmt.Sprintf("%s#%s", row.RelPath, row.RowKey),
				LineStart: row.LineNum, LineEnd: row.LineNum, RowKey: row.RowKey,
				ContentHash: row.ContentHash, SpanHash: HashString(row.RawExcerpt),
				Excerpt: row.RawExcerpt, State: "current", ObservedAt: now,
			}
			out = append(out, Insight{
				ID: "ins_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				DedupeKey: fmt.Sprintf("stalled-deal::%s::%s::%s::%s", row.ProjectID, row.RelPath, row.RowKey, client),
				RuleID:    "sales-stalled-deal", Category: CategoryBigIdea, Priority: PriorityHigh,
				Title: fmt.Sprintf("重点商机「%s」处于%s阶段已停滞 %d 天", client, stage, stalledDays),
				Body: fmt.Sprintf("台账《%s / %s》显示客户「%s」当前处于「%s」阶段，最近跟进记录停留在 %s（已超 %d 天未推进）[1]，存在商机降温与流失风险。",
					row.ProjectTitle, row.RelPath, client, stage, firstNonEmpty(lastContact, "未记录"), stalledDays),
				TimelineMD: fmt.Sprintf("1. **扫描销售商机台账**：检查报价/谈判/续约阶段记录。\n2. **计算跟进停滞天数**：客户「%s」距今 %d 天无新跟进记录，触发 >14 天预警线。", client, stalledDays),
				ProjectIDs: []string{row.ProjectID},
				Citations:  []CitationRef{{Index: 1, EvidenceID: ev.ID, Claim: ev.LocatorLabel}},
				Evidence:   []Evidence{ev},
				Status:     InsightActive, CreatedAt: now, UpdatedAt: now,
			})
		}
	}

	// 3. Legal & Sales Facts: Missing contract liability caps, approaching renewal deadlines, open commitments
	for _, fc := range facts {
		if fc.Verification == VerifyRejected {
			continue
		}
		sf, ok := filesByKey[fc.ProjectID+"::"+fc.DocPath]
		if !ok || sf.ContentHash != fc.ContentHash {
			continue
		}
		docLabel := sf.RelPath
		if multiProj && sf.ProjectTitle != "" {
			docLabel = sf.ProjectTitle + " / " + sf.RelPath
		}

		switch {
		case (l.Domain == "legal" || l.Domain == "custom") && fc.FactType == "liability_cap_clause" && fc.Presence == FactAbsent:
			if strings.TrimSpace(fc.EvidenceExcerpt) == "" {
				continue
			}
			ev := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: sf.ProjectID, ProjectTitle: sf.ProjectTitle, Path: sf.RelPath,
				LocatorKind: "section", LocatorLabel: sf.RelPath + " (全文核查)",
				LineStart: 1, LineEnd: len(sf.Lines),
				ContentHash: sf.ContentHash, SpanHash: HashString(fc.EvidenceExcerpt),
				Excerpt: fc.EvidenceExcerpt, State: "current", ObservedAt: now,
			}
			out = append(out, Insight{
				ID: "ins_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				DedupeKey: "legal-no-cap::" + sf.ProjectID + "::" + sf.RelPath,
				RuleID:    "legal-missing-liability-cap", Category: CategoryBigIdea, Priority: PriorityCritical,
				Title: fmt.Sprintf("合同《%s》未约定违约赔偿责任上限", docLabel),
				Body: fmt.Sprintf("已完整扫描《%s / %s》（共 %d 行）[1]，未检出任何赔偿总额上限或间接损失免责条款，履约争议时面临敞口风险。",
					sf.ProjectTitle, sf.RelPath, len(sf.Lines)),
				TimelineMD: fmt.Sprintf("1. **合同全文可读性校验**：确认《%s》全部 %d 行文本可读。\n2. **责任限制条款盘点**：事实登记表核查结果为缺失赔偿上限条款。", docLabel, len(sf.Lines)),
				ProjectIDs: []string{sf.ProjectID},
				Citations:  []CitationRef{{Index: 1, EvidenceID: ev.ID, Claim: ev.LocatorLabel}},
				Evidence:   []Evidence{ev},
				Status:     InsightActive, CreatedAt: now, UpdatedAt: now,
			})

		case (l.Domain == "legal" || l.Domain == "sales") && fc.FactType == "renewal_notice_clause" && fc.Presence == FactPresent:
			exp := fc.Fields["expiry_date"]
			dt, ok := parseFlexibleDate(exp)
			if !ok || strings.TrimSpace(fc.EvidenceExcerpt) == "" {
				continue
			}
			daysLeft := int(dt.Sub(now).Hours() / 24.0)
			if daysLeft < -7 || daysLeft > 30 {
				continue
			}
			ev := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: sf.ProjectID, ProjectTitle: sf.ProjectTitle, Path: sf.RelPath,
				LocatorKind: "section", LocatorLabel: sf.RelPath,
				ContentHash: sf.ContentHash, SpanHash: HashString(fc.EvidenceExcerpt),
				Excerpt: fc.EvidenceExcerpt, State: "current", ObservedAt: now,
			}
			out = append(out, Insight{
				ID: "ins_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				DedupeKey: "renewal-window::" + sf.ProjectID + "::" + sf.RelPath,
				RuleID:    "contract-renewal-cutoff", Category: CategoryBigIdea, Priority: PriorityHigh,
				Title: fmt.Sprintf("《%s》距自动续期/到期窗口仅剩 %d 天", docLabel, daysLeft),
				Body: fmt.Sprintf("《%s / %s》约定续期/截止日期为 %s（剩余 %d 天）[1]，需在通知窗口关闭前拍板续签、重新议价或发送书面终止函。",
					sf.ProjectTitle, sf.RelPath, exp, daysLeft),
				TimelineMD: fmt.Sprintf("1. **抽取续期通知条款**：定位原文 `%s`。\n2. **核对当前日期窗口**：距 %s 仅 %d 天。", fc.EvidenceExcerpt, exp, daysLeft),
				ProjectIDs: []string{sf.ProjectID},
				Citations:  []CitationRef{{Index: 1, EvidenceID: ev.ID, Claim: sf.RelPath}},
				Evidence:   []Evidence{ev},
				Status:     InsightActive, CreatedAt: now, UpdatedAt: now,
			})

		case l.Domain == "sales" && fc.FactType == "client_commitment" && fc.Fields["status"] == "open":
			if strings.TrimSpace(fc.EvidenceExcerpt) == "" {
				continue
			}
			ev := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: sf.ProjectID, ProjectTitle: sf.ProjectTitle, Path: sf.RelPath,
				LocatorKind: "section", LocatorLabel: sf.RelPath,
				ContentHash: sf.ContentHash, SpanHash: HashString(fc.EvidenceExcerpt),
				Excerpt: fc.EvidenceExcerpt, State: "current", ObservedAt: now,
			}
			out = append(out, Insight{
				ID: "ins_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				DedupeKey: "commitment::" + sf.ProjectID + "::" + sf.RelPath + "::" + shortHash(fc.SpanHash, 12),
				RuleID:    "sales-commitment-overdue", Category: CategoryPapercut, Priority: PriorityMedium,
				Title:      "纪要待兑现承诺：" + firstChars(fc.Fields["commitment"], 28),
				Body:       fmt.Sprintf("在《%s / %s》中记录了待办客户承诺「%s」[1]，目前仍处于未闭环状态。", sf.ProjectTitle, sf.RelPath, fc.Fields["commitment"]),
				TimelineMD: "1. **扫描沟通纪要**：检出未勾选完成的客户承诺事项。\n2. **核对原文片段**：确认尚未标记闭环。",
				ProjectIDs: []string{sf.ProjectID},
				Citations:  []CitationRef{{Index: 1, EvidenceID: ev.ID, Claim: sf.RelPath}},
				Evidence:   []Evidence{ev},
				Status:     InsightActive, CreatedAt: now, UpdatedAt: now,
			})

		case l.Domain == "code" && fc.FactType == "debt_marker":
			if strings.TrimSpace(fc.EvidenceExcerpt) == "" {
				continue
			}
			ev := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: sf.ProjectID, ProjectTitle: sf.ProjectTitle, Path: sf.RelPath,
				LocatorKind: "section", LocatorLabel: fmt.Sprintf("%s:L%s", sf.RelPath, fc.Fields["line"]),
				ContentHash: sf.ContentHash, SpanHash: HashString(fc.EvidenceExcerpt),
				Excerpt: fc.EvidenceExcerpt, State: "current", ObservedAt: now,
			}
			out = append(out, Insight{
				ID: "ins_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				DedupeKey: "code-debt::" + sf.ProjectID + "::" + sf.RelPath + "::" + shortHash(fc.SpanHash, 12),
				RuleID:    "code-debt-marker", Category: CategoryPapercut, Priority: PriorityLow,
				Title:      fmt.Sprintf("待清理工程风险标记（%s:L%s）", docLabel, fc.Fields["line"]),
				Body:       fmt.Sprintf("文件 `%s` 第 %s 行遗留 `%s` 风险标记 [1]，建议排期收敛或补充防回归测试。", docLabel, fc.Fields["line"], fc.Fields["kind"]),
				TimelineMD: "1. **扫描源码与工程文档**：定位遗留的 TODO/FIXME 标记并核对原文哈希。",
				ProjectIDs: []string{sf.ProjectID},
				Citations:  []CitationRef{{Index: 1, EvidenceID: ev.ID, Claim: ev.LocatorLabel}},
				Evidence:   []Evidence{ev},
				Status:     InsightActive, CreatedAt: now, UpdatedAt: now,
			})
		}
	}

	// 4. Ops: Overdue receivables
	if l.Domain == "ops" || l.Domain == "custom" {
		for _, row := range snap.Rows {
			payStatus := strings.ToLower(row.Fields["payment_status"])
			due := row.Fields["due_date"]
			client := firstNonEmpty(row.Fields["client"], row.Fields["title"], row.Fields["issue"])
			if client != "" && due != "" && strings.TrimSpace(row.RawExcerpt) != "" && containsAny(payStatus, "未付", "逾期", "unpaid", "overdue") {
				if dt, ok := parseFlexibleDate(due); ok && now.Sub(dt).Hours()/24.0 > 30 {
					days := int(now.Sub(dt).Hours() / 24.0)
					ev := Evidence{
						ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
						ProjectID: row.ProjectID, ProjectTitle: row.ProjectTitle, Path: row.RelPath,
						LocatorKind: "table_row", LocatorLabel: fmt.Sprintf("%s#%s", row.RelPath, row.RowKey),
						LineStart: row.LineNum, LineEnd: row.LineNum, RowKey: row.RowKey,
						ContentHash: row.ContentHash, SpanHash: HashString(row.RawExcerpt),
						Excerpt: row.RawExcerpt, State: "current", ObservedAt: now,
					}
					out = append(out, Insight{
						ID: "ins_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
						DedupeKey: fmt.Sprintf("overdue-ar::%s::%s::%s::%s", row.ProjectID, row.RelPath, row.RowKey, client),
						RuleID:    "ops-overdue-receivable", Category: CategoryBigIdea, Priority: PriorityHigh,
						Title:      fmt.Sprintf("应收款项「%s」已逾期 %d 天未结清", client, days),
						Body:       fmt.Sprintf("《%s / %s》显示「%s」应付日期为 %s（已逾期 %d 天，金额 %s）[1]，建议尽快对账并发送分级催收通知。", row.ProjectTitle, row.RelPath, client, due, days, firstNonEmpty(row.Fields["amount"], "见台账")),
						TimelineMD: fmt.Sprintf("1. **核查应收台账**：筛选未付/逾期记录。\n2. **账龄核验**：距到期日 %s 已逾 %d 天。", due, days),
						ProjectIDs: []string{row.ProjectID},
						Citations:  []CitationRef{{Index: 1, EvidenceID: ev.ID, Claim: ev.LocatorLabel}},
						Evidence:   []Evidence{ev},
						Status:     InsightActive, CreatedAt: now, UpdatedAt: now,
					})
				}
			}
		}
	}

	return out
}

func (nf NamedFigure) LocatorSummary() string {
	return fmt.Sprintf("%s/%s:L%d (%s)", nf.ProjectTitle, nf.RelPath, nf.LineNum, nf.RawVal)
}

// replaceConflictingFigureInDoc replaces oldRawVal with newRawVal on targetLine (1-indexed),
// falling back to first matching line if line numbers shifted, so Option A truly fixes the figure!
func replaceConflictingFigureInDoc(content string, targetLine int, oldRawVal, newRawVal string) string {
	if content == "" || oldRawVal == "" || newRawVal == "" || oldRawVal == newRawVal {
		return content
	}
	lines := strings.Split(content, "\n")
	tryReplaceLine := func(idx int) bool {
		if idx < 0 || idx >= len(lines) {
			return false
		}
		if strings.Contains(lines[idx], oldRawVal) {
			lines[idx] = strings.Replace(lines[idx], oldRawVal, newRawVal, 1)
			return true
		}
		// Try compact whitespace variant ("1285000 元" vs "1285000元")
		compactOld := strings.ReplaceAll(oldRawVal, " ", "")
		if compactOld != "" && strings.Contains(lines[idx], compactOld) {
			lines[idx] = strings.Replace(lines[idx], compactOld, newRawVal, 1)
			return true
		}
		return false
	}

	replaced := false
	if targetLine > 0 {
		replaced = tryReplaceLine(targetLine - 1)
	}
	if !replaced {
		for i := range lines {
			if tryReplaceLine(i) {
				replaced = true
				break
			}
		}
	}
	return strings.Join(lines, "\n")
}

func buildContrastingSolutions(ins Insight, snap WorkspaceSnapshot) []Solution {
	filesByKey := map[string]ScannedFile{}
	for _, f := range snap.Files {
		filesByKey[f.ProjectID+"::"+f.RelPath] = f
	}

	var targetPID, targetPath, baseText, baseHash string
	if len(ins.Evidence) > 0 {
		targetPID = ins.Evidence[0].ProjectID
		targetPath = ins.Evidence[0].Path
		if sf, ok := filesByKey[targetPID+"::"+targetPath]; ok {
			baseText = sf.Content
			baseHash = sf.ContentHash
		}
	}
	scopeA := "Small"
	if len(ins.ProjectIDs) > 1 {
		scopeA = "Medium"
	}

	switch ins.RuleID {
	case "cross-doc-number-conflict":
		draftA := baseText
		baseTextB := baseText
		baseHashB := baseHash
		targetB := targetPath
		pidB := targetPID
		kindA := DeliverProposalDiff
		opsJSONA := ""
		if len(ins.Evidence) >= 2 {
			ev1, ev2 := ins.Evidence[0], ins.Evidence[1]
			pidB = ev2.ProjectID
			targetB = ev2.Path
			if sfB, ok := filesByKey[pidB+"::"+targetB]; ok {
				baseTextB = sfB.Content
				baseHashB = sfB.ContentHash
				draftA = replaceConflictingFigureInDoc(sfB.Content, ev2.LineStart, ev2.RowKey, ev1.RowKey)
				var hitUnit *ProjectedUnit
				for i := range sfB.Units {
					if sfB.Units[i].LineNum == ev2.LineStart {
						hitUnit = &sfB.Units[i]
						break
					}
				}
				if sfB.StudioKind == "docs" || sfB.StudioKind == "sheets" || sfB.Ext == ".docx" || sfB.Ext == ".xlsx" || sfB.Ext == ".pptx" {
					kindA, opsJSONA = buildStructuredSolutionPayload(sfB, hitUnit, ev2.RowKey, ev1.RowKey, ins.Title)
				} else if sfB.Ext == ".pdf" || sfB.StudioKind == "slides" {
					kindA = DeliverCopyPack
					draftA = ""
				}
			}
		}
		solA := Solution{
			InsightID: ins.ID, Label: "A", Recommended: true,
			Title:           "统一对齐两处文档数值口径（生成修订提案 Diff）",
			Summary:         "直接将偏差行的数值更新为主规范口径，消除跨项目对外报价或 SLA 参数打架。",
			SpecMD:          "### 方案 A（推荐）：原地统一现行数值口径\n1. 将目标文档冲突行原数值直接替换为核准口径数值；\n2. 通过三路合并或结构化候选修订保留文档其余修改。",
			ValueHypothesis: "消除该组跨文档数值冲突（重跑后冲突归零）",
			Scope:           scopeA, Risk: "Low",
			DeliverableKind: kindA,
			TargetProjectID: pidB, TargetPath: targetB,
			BaseHash: baseHashB, BaseContent: baseTextB, DraftContent: draftA, EditOpsJSON: opsJSONA,
		}

		draftB := baseText
		kindB := DeliverProposalDiff
		if sf0, ok := filesByKey[targetPID+"::"+targetPath]; ok && (sf0.Ext == ".docx" || sf0.Ext == ".xlsx" || sf0.Ext == ".pptx" || sf0.Ext == ".pdf" || sf0.StudioKind == "sheets" || sf0.StudioKind == "slides") {
			kindB = DeliverCopyPack
			draftB = ""
		} else if draftB != "" {
			draftB = "> ⚠️ **排他适用说明**：本文档仅适用于历史存量批次，新签业务请以最新标准手册为准。\n\n" + draftB
		}
		solB := Solution{
			InsightID: ins.ID, Label: "B", Recommended: false,
			Title:           "保留双轨数值，补充存量/增量适用范围排他说明",
			Summary:         "不改动历史数值，仅标注存量/增量适用边界批注，适合新老客群分档计费场景。",
			SpecMD:          "### 方案 B（备选）：标注新老客群适用边界\n1. 维持原文档数字不变；\n2. 增加排他适用提示，防止销售或客服误用。",
			ValueHypothesis: "明确新老口径边界，零历史数据改动风险",
			Scope:           "Small", Risk: "Low",
			DeliverableKind: kindB,
			TargetProjectID: targetPID, TargetPath: targetPath,
			BaseHash: baseHash, BaseContent: baseText, DraftContent: draftB,
		}
		return []Solution{solA, solB}

	case "legal-missing-liability-cap":
		const capClause = "## 违约责任限制条款（新增修订）\n双方确认，除因故意或重大过失造成的人身损害及保密义务违约外，任一方在本合同项下承担的累计赔偿责任总额不超过本合同已实际支付款项总额的 100%，且互不承担间接损失或预期利益损失。"
		draftA := baseText
		kindA := DeliverProposalDiff
		opsJSONA := ""
		if draftA != "" {
			draftA = strings.TrimRight(draftA, "\n") + "\n\n" + capClause + "\n"
		}
		if sf0, ok := filesByKey[targetPID+"::"+targetPath]; ok {
			if sf0.Ext == ".docx" {
				kindA = DeliverOfficePatch
				b, _ := json.Marshal([]StructuredEdit{{
					Op:          "append_paragraph",
					Replacement: capClause,
					Rationale:   ins.Title,
				}})
				opsJSONA = string(b)
			} else if sf0.Ext == ".pdf" || sf0.Ext == ".pptx" || sf0.StudioKind == "slides" {
				kindA = DeliverCopyPack
				draftA = ""
			} else if sf0.StudioKind == "docs" {
				kindA = DeliverStudioPatch
				lastLine := ""
				for i := len(sf0.Lines) - 1; i >= 0; i-- {
					if strings.TrimSpace(sf0.Lines[i]) != "" {
						lastLine = strings.TrimSpace(sf0.Lines[i])
						break
					}
				}
				if lastLine != "" {
					b, _ := json.Marshal([]StructuredEdit{{
						Op:             "replace",
						TabID:          sf0.StudioTab,
						Locator:        "tab:" + sf0.StudioTab,
						ExpectOriginal: lastLine,
						Replacement:    lastLine + "\n\n" + capClause,
						Rationale:      ins.Title,
					}})
					opsJSONA = string(b)
				}
			}
		}
		solA := Solution{
			InsightID: ins.ID, Label: "A", Recommended: true,
			Title:           "增补标准「累计赔偿总额 100% 封顶 + 间接损失免责」条款",
			Summary:         "在合同末尾生成标准双边对等责任上限修订提案，一步封堵无限连带赔偿敞口。",
			SpecMD:          "### 方案 A（推荐）：增补双边对等赔偿上限条款\n- 设定累计赔偿上限为已付款项总额 100%；\n- 明确排除间接损失与预期利润损失。",
			ValueHypothesis: "消除缺少赔偿责任上限的合同敞口（-1 份）",
			Scope:           "Small", Risk: "Low",
			DeliverableKind: kindA,
			TargetProjectID: targetPID, TargetPath: targetPath,
			BaseHash: baseHash, BaseContent: baseText, DraftContent: draftA, EditOpsJSON: opsJSONA,
		}

		solB := Solution{
			InsightID: ins.ID, Label: "B", Recommended: false,
			Title:           "生成《补充协议审同沟通要点包》（不直接改原合同正文）",
			Summary:         "导出法务审同谈判底线与可退让区间（100% ~ 150% 封顶话术），复制交商务沟通。",
			SpecMD:          "### 方案 B（备选）：商务审同沟通话术包\n- 首选争取已付金额 100% 封顶；\n- 若对方强势，底线可退让至合同总额 150% 封顶。",
			ValueHypothesis: "保持原件不动，为商务谈判提供标准化让步边界",
			Scope:           "Small", Risk: "Low",
			DeliverableKind: DeliverCopyPack,
			TargetProjectID: targetPID,
		}
		return []Solution{solA, solB}

	default:
		solA := Solution{
			InsightID: ins.ID, Label: "A", Recommended: true,
			Title:           "生成专项跟进方案与沟通成稿包（积极推进）",
			Summary:         "汇总原始证据链、关键卡点拆解与可直接复制发送的跟进话术 / 排期行动清单。",
			SpecMD:          "### 方案 A（推荐）：主动专项闭环\n1. 对照原始记录逐项落实责任人与时间节点；\n2. 使用附带的标准化沟通成稿立即触达相关方。",
			ValueHypothesis: "推动该逾期/卡点事项在 48 小时内闭环",
			Scope:           scopeA, Risk: "Low",
			DeliverableKind: DeliverCopyPack,
			TargetProjectID: targetPID, TargetPath: targetPath,
		}

		solB := Solution{
			InsightID: ins.ID, Label: "B", Recommended: false,
			Title:           "转入项目会话协同定制低打扰过渡方案",
			Summary:         "带着该条证据链拉起独立项目会话，结合最新线下进展微调分步过渡策略。",
			SpecMD:          "### 方案 B（备选）：会话内交互式定制\n1. 自动挂载原文引用至独立项目线程；\n2. 与项目助手共同推演最小成本过渡动作。",
			ValueHypothesis: "兼顾特殊背景上下文，避免机械触达",
			Scope:           "Small", Risk: "Low",
			DeliverableKind: DeliverThreadHandoff,
			TargetProjectID: targetPID, TargetPath: targetPath,
		}
		return []Solution{solA, solB}
	}
}

func buildActionBriefMarkdown(l Loop, ins Insight, sol Solution) string {
	var sb strings.Builder
	sb.WriteString("# 行动执行包：" + sol.Title + "\n\n")
	if l.Title != "" {
		sb.WriteString("- **所属 Loop**：" + l.Title + "\n")
	}
	sb.WriteString("- **针对问题**：" + ins.Title + "（优先级：" + strings.ToUpper(ins.Priority) + "）\n")
	sb.WriteString("- **选定路线**：方案 " + sol.Label + " · " + sol.Summary + "\n\n")
	sb.WriteString("## 原始核实证据\n")
	for i, ev := range ins.Evidence {
		sb.WriteString(fmt.Sprintf("%d. `%s / %s`（%s）：\n   > %s\n", i+1, ev.ProjectTitle, ev.Path, ev.LocatorLabel, ev.Excerpt))
	}
	sb.WriteString("\n## 执行步骤与成稿\n")
	sb.WriteString(sol.SpecMD + "\n")
	if sol.DraftContent != "" {
		sb.WriteString("\n## 建议修订文本预览\n```markdown\n" + firstChars(sol.DraftContent, 800) + "\n```\n")
	}
	return sb.String()
}

// BuildUnifiedDiffPreview builds a clean, readable +/- line diff preview between oldText and newText.
func BuildUnifiedDiffPreview(path, oldText, newText string) string {
	oldLines := strings.Split(strings.ReplaceAll(oldText, "\r\n", "\n"), "\n")
	newLines := strings.Split(strings.ReplaceAll(newText, "\r\n", "\n"), "\n")
	var sb strings.Builder
	sb.WriteString("--- a/" + path + "\n+++ b/" + path + "\n")

	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldEnd, newEnd := len(oldLines), len(newLines)
	for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}
	sb.WriteString(fmt.Sprintf("@@ -%d,%d +%d,%d @@\n", max(1, prefix+1), max(0, oldEnd-prefix), max(1, prefix+1), max(0, newEnd-prefix)))
	ctxStart := max(0, prefix-2)
	for i := ctxStart; i < prefix; i++ {
		sb.WriteString("  " + oldLines[i] + "\n")
	}
	for i := prefix; i < oldEnd; i++ {
		sb.WriteString("- " + oldLines[i] + "\n")
	}
	for i := prefix; i < newEnd; i++ {
		sb.WriteString("+ " + newLines[i] + "\n")
	}
	ctxEnd := min(len(newLines), newEnd+2)
	for i := newEnd; i < ctxEnd; i++ {
		sb.WriteString("  " + newLines[i] + "\n")
	}
	return sb.String()
}

func synthesizeLiveOverviewHealth(l Loop, active []Insight, specs []MetricSpec, metrics []MetricResult) (string, string) {
	crit, high := 0, 0
	for _, ins := range active {
		switch ins.Priority {
		case PriorityCritical:
			crit++
		case PriorityHigh:
			high++
		}
	}
	regressed := countMetricRegressions(specs, metrics)
	switch {
	case crit > 0:
		return HealthAtRisk, fmt.Sprintf("检出 %d 项高危风险与 %d 项高优待办需尽快拍板（共 %d 项待决建议）。", crit, high, len(active))
	case high > 0 || regressed > 0:
		return HealthAttention, fmt.Sprintf("当前共有 %d 项待决建议（含 %d 项高优先级事项）。", len(active), high)
	case len(active) > 0:
		return HealthHealthy, fmt.Sprintf("核心指标平稳，当前剩余 %d 项细节改进建议可按需处理。", len(active))
	default:
		if l.HealthReason != "" && strings.Contains(l.HealthReason, "暂无文档") {
			return HealthHealthy, l.HealthReason
		}
		return HealthHealthy, "当前待决风险已全部清零，各项指标均处于健康基线。"
	}
}

func synthesizeLoopHealth(l Loop, active []Insight, specs []MetricSpec, metrics []MetricResult, snap WorkspaceSnapshot) (string, string) {
	if len(snap.Files) == 0 {
		if snap.MissingRoots > 0 {
			return HealthAttention, "部分巡检目录暂不可达（外接盘或离线目录未就绪），已保留历史风险状态。"
		}
		return HealthHealthy, "当前巡检范围内暂无文档或台账数据。"
	}
	if len(active) == 0 && countMetricRegressions(specs, metrics) == 0 {
		return HealthHealthy, fmt.Sprintf("已核查 %d 个项目共 %d 份文件，各项指标均处于健康基线。", len(snap.Projects), len(snap.Files))
	}
	return synthesizeLiveOverviewHealth(l, active, specs, metrics)
}

func countMetricRegressions(specs []MetricSpec, results []MetricResult) int {
	dirByID := map[string]string{}
	for _, sp := range specs {
		dirByID[sp.ID] = sp.Def.Direction
	}
	n := 0
	for _, r := range results {
		if !r.HasDelta {
			continue
		}
		dir := dirByID[r.SpecID]
		if dir == "" {
			dir = "down"
		}
		if (dir == "down" && r.Delta > 0) || (dir == "up" && r.Delta < 0) {
			n++
		}
	}
	return n
}

func hasMetricRegression(specs []MetricSpec, results []MetricResult) bool {
	return countMetricRegressions(specs, results) > 0
}

func sortInsightsByPriority(list []Insight) {
	prioRank := func(p string) int {
		switch p {
		case PriorityCritical:
			return 0
		case PriorityHigh:
			return 1
		case PriorityMedium:
			return 2
		default:
			return 3
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		pi, pj := prioRank(list[i].Priority), prioRank(list[j].Priority)
		if pi != pj {
			return pi < pj
		}
		if list[i].Category != list[j].Category {
			return list[i].Category == CategoryBigIdea
		}
		return list[i].DedupeKey < list[j].DedupeKey
	})
}

func (svc *Service) commitErrorRun(l Loop, rec RunRecord) error {
	next := ComputeNextRunAt(l.SchedulePreset, max(l.IntervalSec, 900), rec.FinishedAt)
	return svc.store.write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(id,loop_id,kind,status,gate_reason,tokens_used,new_insights,summary,started_at,finished_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			rec.ID, rec.LoopID, rec.Kind, rec.Status, "", 0, 0, rec.Summary,
			rec.StartedAt.Unix(), rec.FinishedAt.Unix()); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE loops SET last_run_at=?, next_run_at=?, updated_at=? WHERE id=?`,
			rec.FinishedAt.Unix(), toUnix(next), rec.FinishedAt.Unix(), l.ID)
		return err
	})
}

func (svc *Service) commitGateClosed(l Loop, rec RunRecord) error {
	next := ComputeNextRunAt(l.SchedulePreset, l.IntervalSec, rec.FinishedAt)
	return svc.store.write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(id,loop_id,kind,status,gate_reason,tokens_used,new_insights,summary,started_at,finished_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			rec.ID, rec.LoopID, rec.Kind, rec.Status, rec.GateReason, 0, 0, rec.Summary,
			rec.StartedAt.Unix(), rec.FinishedAt.Unix()); err != nil {
			return err
		}
		// Note: last_evaluated_at is intentionally NOT updated here so 6h time-based metrics still fire on schedule!
		_, err := tx.Exec(`UPDATE loops SET run_count=run_count+1, last_run_at=?, next_run_at=?, updated_at=? WHERE id=?`,
			rec.FinishedAt.Unix(), toUnix(next), rec.FinishedAt.Unix(), l.ID)
		return err
	})
}

func (svc *Service) commitGateClosedAndRefreshStat(l Loop, rec RunRecord, cfgHash string, snap WorkspaceSnapshot) error {
	next := ComputeNextRunAt(l.SchedulePreset, l.IntervalSec, rec.FinishedAt)
	nowUnix := rec.FinishedAt.Unix()
	return svc.store.write(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM cursors WHERE loop_id=?", l.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO cursors(loop_id,source_key,content_hash,mod_unix,file_size,updated_at) VALUES (?,?,?,?,?,?)`,
			l.ID, configCursorKey, cfgHash, 0, 0, nowUnix); err != nil {
			return err
		}
		for _, f := range snap.Files {
			if _, err := tx.Exec(`INSERT INTO cursors(loop_id,source_key,content_hash,mod_unix,file_size,updated_at) VALUES (?,?,?,?,?,?)`,
				l.ID, f.SourceKey, f.ContentHash, f.ModTime.UTC().UnixNano(), f.FileSize, nowUnix); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO runs(id,loop_id,kind,status,gate_reason,tokens_used,new_insights,summary,started_at,finished_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			rec.ID, rec.LoopID, rec.Kind, rec.Status, rec.GateReason, 0, 0, rec.Summary,
			rec.StartedAt.Unix(), nowUnix); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE loops SET run_count=run_count+1, last_run_at=?, next_run_at=?, updated_at=? WHERE id=?`,
			nowUnix, toUnix(next), nowUnix, l.ID)
		return err
	})
}

func (svc *Service) commitFullRun(
	l Loop,
	cfgHash string,
	snap WorkspaceSnapshot,
	rec RunRecord,
	metrics []MetricResult,
	existingActive []Insight,
	stillPresent map[string]Insight,
	finalActive []Insight,
	queuedOverflow []Insight,
	health, healthReason string,
	filteredCount int,
) (map[string]string, error) {
	nowUnix := rec.FinishedAt.Unix()
	next := ComputeNextRunAt(l.SchedulePreset, l.IntervalSec, rec.FinishedAt)
	persistedIDs := map[string]string{}

	err := svc.store.write(func(tx *sql.Tx) error {
		// 1. Mark previously active insights whose root cause vanished as resolved (only if still active)!
		for _, ex := range existingActive {
			if _, ok := stillPresent[ex.DedupeKey]; !ok {
				if _, err := tx.Exec("UPDATE insights SET status=?, updated_at=? WHERE id=? AND status='active'", InsightResolved, nowUnix, ex.ID); err != nil {
					return err
				}
			}
		}
		// Clear old queued rows before writing the latest active + queued snapshot.
		if _, err := tx.Exec("DELETE FROM insights WHERE loop_id=? AND status='queued'", l.ID); err != nil {
			return err
		}

		// 2. Persist verified Evidence, Insights, and Solutions (for active + queued items).
		allToSave := make([]Insight, 0, len(finalActive)+len(queuedOverflow))
		allToSave = append(allToSave, finalActive...)
		for idx, q := range queuedOverflow {
			q.Rank = len(finalActive) + idx + 1
			q.Status = InsightQueued
			allToSave = append(allToSave, q)
		}

		for _, ins := range allToSave {
			targetStatus := ins.Status
			if targetStatus == "" {
				targetStatus = InsightActive
			}
			for _, ev := range ins.Evidence {
				if _, err := tx.Exec(`INSERT OR REPLACE INTO evidence(
					id,loop_id,project_id,project_title,path,locator_kind,locator_label,
					line_start,line_end,row_key,content_hash,span_hash,excerpt,state,observed_at
				) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
					ev.ID, l.ID, ev.ProjectID, ev.ProjectTitle, ev.Path, ev.LocatorKind, ev.LocatorLabel,
					ev.LineStart, ev.LineEnd, ev.RowKey, ev.ContentHash, ev.SpanHash, ev.Excerpt, ev.State, nowUnix,
				); err != nil {
					return err
				}
			}

			pidsRaw, _ := json.Marshal(ins.ProjectIDs)
			citesRaw, _ := json.Marshal(ins.Citations)
			// Respect concurrent user dismissal/snooze: never resurrect a dismissed/snoozed insight!
			if _, err := tx.Exec(`INSERT INTO insights(
				id,loop_id,dedupe_key,rule_id,category,priority,title,body,timeline_md,
				project_ids_json,citations_json,status,liked,rank,rev,created_at,updated_at
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,1,?,?)
			ON CONFLICT(loop_id,dedupe_key) DO UPDATE SET
				category=excluded.category, priority=excluded.priority, title=excluded.title,
				body=excluded.body, timeline_md=excluded.timeline_md,
				project_ids_json=excluded.project_ids_json, citations_json=excluded.citations_json,
				status=CASE WHEN insights.status IN ('dismissed','snoozed') THEN insights.status ELSE excluded.status END,
				rank=excluded.rank, rev=insights.rev+1, updated_at=excluded.updated_at`,
				ins.ID, l.ID, ins.DedupeKey, ins.RuleID, ins.Category, ins.Priority,
				ins.Title, ins.Body, ins.TimelineMD, string(pidsRaw), string(citesRaw),
				targetStatus, boolInt(ins.Liked), ins.Rank, nowUnix, nowUnix,
			); err != nil {
				return err
			}

			var persistedID string
			if err := tx.QueryRow("SELECT id FROM insights WHERE loop_id=? AND dedupe_key=?", l.ID, ins.DedupeKey).Scan(&persistedID); err != nil {
				return err
			}
			persistedIDs[ins.DedupeKey] = persistedID
			if _, err := tx.Exec("DELETE FROM insight_evidence WHERE insight_id=?", persistedID); err != nil {
				return err
			}
			for ord, ev := range ins.Evidence {
				if _, err := tx.Exec("INSERT INTO insight_evidence(insight_id,evidence_id,ord) VALUES (?,?,?)", persistedID, ev.ID, ord); err != nil {
					return err
				}
			}
			for _, sol := range ins.Solutions {
				if sol.ID == "" {
					sol.ID = "sol_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
				}
				if _, err := tx.Exec(`INSERT INTO solutions(
					id,insight_id,label,title,recommended,summary,spec_md,value_hypothesis,
					scope,risk,deliverable_kind,target_project_id,target_path,base_hash,base_content,draft_content,edit_ops_json,copy_pack_md,rev,origin,created_at,updated_at
				) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,1,'agent',?,?)
				ON CONFLICT(insight_id,label) DO NOTHING`,
					sol.ID, persistedID, sol.Label, sol.Title, boolInt(sol.Recommended), sol.Summary, sol.SpecMD,
					sol.ValueHypothesis, sol.Scope, sol.Risk, sol.DeliverableKind,
					sol.TargetProjectID, sol.TargetPath, sol.BaseHash, sol.BaseContent,
					sol.DraftContent, sol.EditOpsJSON, sol.CopyPackMD, nowUnix, nowUnix,
				); err != nil {
					return err
				}
			}
		}

		// 3. Prune unreferenced orphan evidence rows for this Loop (eliminating 92.9% DB bloat!).
		if _, err := tx.Exec(`DELETE FROM evidence WHERE loop_id=? AND id NOT IN (SELECT evidence_id FROM insight_evidence)`, l.ID); err != nil {
			return err
		}

		// 4. Persist deterministic MetricResults.
		if err := persistMetricResultsTx(tx, metrics); err != nil {
			return err
		}

		// 5. Atomically advance per-source + config cursors (storing nanosecond mtime & file_size for <2ms QuickStat!).
		if _, err := tx.Exec("DELETE FROM cursors WHERE loop_id=?", l.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO cursors(loop_id,source_key,content_hash,mod_unix,file_size,updated_at) VALUES (?,?,?,?,?,?)`,
			l.ID, configCursorKey, cfgHash, 0, 0, nowUnix); err != nil {
			return err
		}
		for _, f := range snap.Files {
			if _, err := tx.Exec(`INSERT INTO cursors(loop_id,source_key,content_hash,mod_unix,file_size,updated_at) VALUES (?,?,?,?,?,?)`,
				l.ID, f.SourceKey, f.ContentHash, f.ModTime.UTC().UnixNano(), f.FileSize, nowUnix); err != nil {
				return err
			}
		}

		// 6. Record RunRecord & update Loop health/counters/evaluation timestamp.
		if _, err := tx.Exec(`INSERT INTO runs(id,loop_id,kind,status,gate_reason,tokens_used,new_insights,summary,started_at,finished_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			rec.ID, l.ID, rec.Kind, rec.Status, rec.GateReason, rec.TokensUsed, rec.NewInsights, rec.Summary,
			rec.StartedAt.Unix(), nowUnix); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE loops SET
			health=?, health_reason=?, filtered_count=?, queued_count=?, run_count=run_count+1,
			last_run_at=?, last_evaluated_at=?, next_run_at=?, updated_at=?
			WHERE id=?`,
			health, healthReason, filteredCount, len(queuedOverflow), nowUnix, nowUnix, toUnix(next), nowUnix, l.ID,
		)
		return err
	})
	return persistedIDs, err
}

func uniqueStrings(vals ...string) []string {
	var out []string
	for _, v := range vals {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}
